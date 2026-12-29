package phase

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

// sessionCall records one RunSession call made by the round under test.
type sessionCall struct {
	prompt      string
	spec        executor.SessionSpec // OnStart is always nil here: hasOnStart tells whether the round set one
	hasOnStart  bool
	ctxErr      error
	hasDeadline bool
	deadline    time.Time
}

// scriptedSessions builds a SessionExecutorMock that returns the given results in order and
// records every call. newIDs are handed out by NewSessionID in order ("" once exhausted).
// like the real executors it reports the session id through spec.OnStart: claude reports spec.ID,
// codex (no spec.ID) reports the id of the result.
func scriptedSessions(t *testing.T, canResume bool, newIDs []string, results ...executor.Result) (*mocks.SessionExecutorMock, *[]sessionCall) {
	t.Helper()
	var calls []sessionCall
	idIdx := 0
	mock := &mocks.SessionExecutorMock{
		CanResumeFunc: func() bool { return canResume },
		NewSessionIDFunc: func() string {
			if idIdx >= len(newIDs) {
				return ""
			}
			idIdx++
			return newIDs[idIdx-1]
		},
		RunSessionFunc: func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
			deadline, hasDeadline := ctx.Deadline()
			onStart := spec.OnStart
			spec.OnStart = nil
			calls = append(calls, sessionCall{prompt: prompt, spec: spec, hasOnStart: onStart != nil, ctxErr: ctx.Err(),
				hasDeadline: hasDeadline, deadline: deadline})
			require.LessOrEqual(t, len(calls), len(results), "unexpected extra RunSession call")
			res := results[len(calls)-1]
			if res.SessionID == "" && spec.ID != "" {
				res.SessionID = spec.ID
			}
			if onStart != nil && res.SessionID != "" {
				onStart(res.SessionID)
			}
			return res
		},
		RunFunc: func(context.Context, string) executor.Result {
			t.Fatal("RunSession executor must not be called through Run")
			return executor.Result{}
		},
	}
	return mock, &calls
}

func TestSessionRound_PassthroughWithoutSessions(t *testing.T) {
	t.Run("executor is not a session executor", func(t *testing.T) {
		var prompts []string
		exec := &fakeExecutor{run: func(_ context.Context, prompt string) executor.Result {
			prompts = append(prompts, prompt)
			return executor.Result{Output: "ok"}
		}}
		round := newSessionRound(t.Context(), exec, 0, resumeReviewPrompt, nil, status.PhaseReview)
		round.Run(t.Context(), "full")
		round.Run(t.Context(), "full")
		round.noteTimedOut()
		round.Run(t.Context(), "full")
		assert.Equal(t, []string{"full", "full", "full"}, prompts)
	})

	t.Run("can not resume", func(t *testing.T) {
		mock, calls := scriptedSessions(t, false, nil)
		var prompts []string
		mock.RunFunc = func(_ context.Context, prompt string) executor.Result {
			prompts = append(prompts, prompt)
			return executor.Result{}
		}
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
		round.Run(t.Context(), "full")
		round.Run(t.Context(), "full")
		assert.Equal(t, []string{"full", "full"}, prompts)
		assert.Empty(t, *calls)
		assert.Empty(t, mock.NewSessionIDCalls())
	})
}

func TestSessionRound_FirstAndResumeCalls(t *testing.T) {
	tests := []struct {
		name      string
		newIDs    []string
		firstRes  executor.Result
		wantFirst executor.SessionSpec
		wantNext  executor.SessionSpec // zero value means the second call starts a new session
		wantNewID string               // id expected for the second call's new session
	}{
		{
			name:      "claude style id from NewSessionID",
			newIDs:    []string{"id-1"},
			wantFirst: executor.SessionSpec{ID: "id-1"},
			wantNext:  executor.SessionSpec{ID: "id-1", Resume: true},
		},
		{
			name:      "codex style id assigned by the executor",
			firstRes:  executor.Result{SessionID: "thread-9"},
			wantFirst: executor.SessionSpec{},
			wantNext:  executor.SessionSpec{ID: "thread-9", Resume: true},
		},
		{
			name:      "codex run that reported no id starts a new session again",
			wantFirst: executor.SessionSpec{},
			wantNext:  executor.SessionSpec{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, tt.newIDs, tt.firstRes, executor.Result{})
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

			round.Run(t.Context(), "full prompt")
			round.Run(t.Context(), "full prompt")

			require.Len(t, *calls, 2)
			assert.Equal(t, "full prompt", (*calls)[0].prompt)
			assert.Equal(t, tt.wantFirst, (*calls)[0].spec)
			assert.Equal(t, tt.wantNext, (*calls)[1].spec)
			if tt.wantNext.Resume {
				assert.Equal(t, resumeReviewPrompt, (*calls)[1].prompt)
			} else {
				assert.Equal(t, "full prompt", (*calls)[1].prompt)
			}
		})
	}
}

// a resume can answer with another id (codex wrapper that started a new session). the next retry
// must resume the session that did the latest work.
func TestSessionRound_ResumeAdoptsNewSessionID(t *testing.T) {
	mock, calls := scriptedSessions(t, true, nil,
		executor.Result{SessionID: "thread-a"},
		executor.Result{SessionID: "thread-b"},
		executor.Result{},
	)
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

	for range 3 {
		round.Run(t.Context(), "full")
	}

	require.Len(t, *calls, 3)
	assert.Equal(t, executor.SessionSpec{ID: "thread-a", Resume: true}, (*calls)[1].spec)
	assert.Equal(t, executor.SessionSpec{ID: "thread-b", Resume: true}, (*calls)[2].spec)
}

// runs a retried round through a real CodexExecutor and a wrapper command, so the resume gate, the
// banner id, the wrapper arguments, the prompt on stdin and the missing-session fallback are checked
// together.
func TestSessionRound_CodexWrapperResume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake wrapper is a shell script")
	}
	const sessionID = "019e3bbe-9788-79f1-b668-abcdefabcdef"
	tests := []struct {
		name       string
		onResume   string   // shell commands the wrapper runs when it gets a resume
		wantStdins []string // one entry per wrapper run
	}{
		{name: "resume succeeds", onResume: ":", wantStdins: []string{"full", resumeReviewPrompt}},
		{
			name:       "missing session falls back to a new session",
			onResume:   "echo 'ERROR: no rollout found for thread id " + sessionID + "' >&2; exit 1",
			wantStdins: []string{"full", resumeReviewPrompt, "full"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("USERPROFILE", dir)
			t.Setenv("RALPHEX_DOCKER", "")
			argsFile := filepath.Join(dir, "args")
			t.Setenv("WRAPPER_ARGS_FILE", argsFile)
			wrapper := filepath.Join(dir, "codex-wrapper.sh")
			// each run appends its arguments to argsFile and saves its stdin to argsFile.<run number>
			script := "#!/bin/sh\necho \"$*\" >>\"$WRAPPER_ARGS_FILE\"\n" +
				"cat >\"$WRAPPER_ARGS_FILE.$(wc -l <\"$WRAPPER_ARGS_FILE\" | tr -d ' ')\"\n" +
				"case \"$*\" in *' resume '*) " + tt.onResume + " ;; esac\n" +
				"echo 'session id: " + sessionID + "' >&2\necho done\n"
			require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // test script must be executable

			round := newSessionRound(t.Context(), &executor.CodexExecutor{Command: wrapper}, 0, resumeReviewPrompt, nil, status.PhaseReview)
			require.NoError(t, round.Run(t.Context(), "full").Error)
			require.NoError(t, round.Run(t.Context(), "full").Error)

			data, err := os.ReadFile(argsFile) //nolint:gosec // test temp file
			require.NoError(t, err)
			runs := strings.Split(strings.TrimSpace(string(data)), "\n")
			require.Len(t, runs, len(tt.wantStdins))
			assert.NotContains(t, runs[0], " resume ")
			assert.True(t, strings.HasSuffix(runs[1], " resume "+sessionID+" -"), "second run args: %s", runs[1])
			for _, fallback := range runs[2:] {
				assert.NotContains(t, fallback, " resume ")
			}

			for i, want := range tt.wantStdins {
				stdin, err := os.ReadFile(fmt.Sprintf("%s.%d", argsFile, i+1))
				require.NoError(t, err)
				assert.Equal(t, want, string(stdin), "stdin of run %d", i+1)
			}
		})
	}
}

func TestSessionRound_ResumeKeepsResultAndErrors(t *testing.T) {
	patternErr := &executor.PatternMatchError{Pattern: "boom", HelpCmd: "claude /usage"}
	mock, calls := scriptedSessions(t, true, []string{"id-1"},
		executor.Result{Output: "first", Error: &executor.LimitPatternError{Pattern: "limit"}},
		executor.Result{Output: "second", Signal: "REVIEW_DONE"},
		executor.Result{Error: patternErr},
	)
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

	first := round.Run(t.Context(), "full")
	require.Error(t, first.Error)
	second := round.Run(t.Context(), "full")
	assert.Equal(t, "second", second.Output)
	assert.Equal(t, "REVIEW_DONE", second.Signal)
	third := round.Run(t.Context(), "full")
	assert.Same(t, patternErr, third.Error)
	assert.Len(t, *calls, 3)
}

func TestSessionRound_FallbackOnMissingSession(t *testing.T) {
	tests := []struct {
		name   string
		result executor.Result
	}{
		{name: "claude message in diagnostic text", result: executor.Result{
			DiagnosticText: "No conversation found with session ID: id-1", Error: errors.New("exit status 1")}},
		{name: "claude message is case-insensitive", result: executor.Result{
			DiagnosticText: "NO CONVERSATION FOUND", Error: errors.New("exit status 1")}},
		{name: "codex message in diagnostic text", result: executor.Result{
			DiagnosticText: "ERROR: no rollout found for thread id abc", Error: errors.New("codex exited with error: exit status 1")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
				executor.Result{}, tt.result, executor.Result{Output: "fresh", Signal: "REVIEW_DONE"})
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

			round.Run(t.Context(), "full prompt")
			got := round.Run(t.Context(), "full prompt")

			require.Len(t, *calls, 3)
			assert.Equal(t, executor.SessionSpec{ID: "id-1", Resume: true}, (*calls)[1].spec)
			assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[2].spec)
			assert.Equal(t, "full prompt", (*calls)[2].prompt)
			assert.Equal(t, "fresh", got.Output)
			assert.NoError(t, got.Error)
		})
	}
}

// a fallback session starts at the current HEAD, so startHead must follow it. otherwise a fallback
// that times out without a commit looks like a round that moved HEAD and gets dropped.
func TestSessionRound_FallbackUpdatesStartHead(t *testing.T) {
	tests := []struct {
		name     string
		head     func() string // nil leaves the round without a HEAD reader
		wantHead string
	}{
		{name: "moved head becomes the start head", head: func() string { return "new" }, wantHead: "new"},
		{name: "unreadable head becomes unknown", head: func() string { return "" }, wantHead: ""},
		{name: "no head reader keeps the start head", head: nil, wantHead: "old"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
				executor.Result{},
				executor.Result{DiagnosticText: "No conversation found with session ID: id-1", Error: errors.New("exit status 1")},
				executor.Result{Output: "fresh"})
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
			round.head = tt.head
			round.startHead = "old"

			round.Run(t.Context(), "full prompt")
			round.Run(t.Context(), "full prompt")

			require.Len(t, *calls, 3)
			assert.Equal(t, tt.wantHead, round.startHead)
		})
	}
}

// a rate-limit retry after a first attempt that kept no session id starts a new session without any
// HEAD comparison. startHead must still follow the HEAD that session starts at, or a retry that times
// out without a commit looks like a round that moved HEAD and gets dropped.
func TestSessionRound_NewSessionAfterLimitWithoutIDUpdatesStartHead(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{"", ""},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}},
		executor.Result{Output: "second"})
	head := "old"
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
	round.head = func() string { return head }
	round.startHead = head

	round.Run(t.Context(), "full prompt")
	head = "new" // a commit landed while the policy waited out the limit
	round.Run(t.Context(), "full prompt")

	require.Len(t, *calls, 2)
	assert.Equal(t, "full prompt", (*calls)[1].prompt)
	assert.False(t, (*calls)[1].spec.Resume)
	assert.Equal(t, "new", round.startHead)
}

// the first attempt can commit before it hits the rate limit, so HEAD is already new when the limit
// is recorded and the retry sees no further move. the replacement session still starts at that HEAD,
// so startHead must follow it or a retry that times out without a commit gets dropped.
func TestSessionRound_NewSessionAfterLimitWithoutIDRefreshesStaleStartHead(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{"", ""},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}},
		executor.Result{Output: "second"})
	head := "old"
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
	round.head = func() string { return head }
	round.startHead = head

	head = "new" // the first attempt committed before the limit was recorded
	round.Run(t.Context(), "full prompt")
	round.Run(t.Context(), "full prompt")

	require.Len(t, *calls, 2)
	assert.False(t, (*calls)[1].spec.Resume)
	assert.Equal(t, "new", round.startHead)
}

func TestSessionRound_NoFallback(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name   string
		parent context.Context
		result executor.Result
	}{
		{name: "empty output with plain error", parent: context.Background(),
			result: executor.Result{Error: errors.New("exit status 1")}},
		{name: "unrelated error text", parent: context.Background(),
			result: executor.Result{Output: "something else", Error: errors.New("exit status 1")}},
		{name: "marker without error", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found"}},
		{name: "model output quotes the marker", parent: context.Background(),
			result: executor.Result{Output: "round.go matches No conversation found", Error: errors.New("exit status 1")}},
		{name: "codex stderr tail in the error quotes the marker", parent: context.Background(),
			result: executor.Result{Error: errors.New("codex exited with error: exit status 1\nstderr: no rollout found for thread id abc")}},
		{name: "recent model text quotes the marker", parent: context.Background(),
			result: executor.Result{RecentText: "no rollout found for thread id", Error: errors.New("signal: killed")}},
		{name: "pattern error", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found", Error: &executor.PatternMatchError{Pattern: "x"}}},
		{name: "limit error", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found", Error: &executor.LimitPatternError{Pattern: "x"}}},
		{name: "retry error", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found", Error: &executor.RetryPatternError{Pattern: "x"}}},
		{name: "phase context canceled", parent: canceled,
			result: executor.Result{DiagnosticText: "No conversation found", Error: errors.New("context canceled")}},
		{name: "error wraps deadline exceeded", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found", Error: fmt.Errorf("claude: %w", context.DeadlineExceeded)}},
		{name: "error wraps canceled", parent: context.Background(),
			result: executor.Result{DiagnosticText: "No conversation found", Error: fmt.Errorf("claude: %w", context.Canceled)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, tt.result)
			round := newSessionRound(tt.parent, mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

			round.Run(context.Background(), "full")
			got := round.Run(context.Background(), "full")

			assert.Len(t, *calls, 2, "no fallback session may start")
			assert.Equal(t, tt.result.Error, got.Error)
			assert.Len(t, mock.NewSessionIDCalls(), 1)
		})
	}
}

func TestSessionRound_NoFallbackWhenAttemptContextExpired(t *testing.T) {
	expired, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-expired.Done()

	// the attempt expired while the CLI printed the message: the policy handles it as a timeout
	mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")})
	round := newSessionRound(t.Context(), mock, time.Minute, resumeReviewPrompt, nil, status.PhaseReview)

	round.Run(t.Context(), "full")
	got := round.Run(expired, "full")

	assert.Len(t, *calls, 2, "no fallback session may start")
	require.Error(t, got.Error)
	assert.False(t, got.Fallback)
	assert.Len(t, mock.NewSessionIDCalls(), 1)
}

func TestSessionRound_FallbackRunsUnderFreshTimeout(t *testing.T) {
	t.Run("timeout configured", func(t *testing.T) {
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
			executor.Result{},
			executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
			executor.Result{Output: "fresh"})
		round := newSessionRound(t.Context(), mock, time.Hour, resumeReviewPrompt, nil, status.PhaseReview)

		round.Run(t.Context(), "full")
		attempt, cancel := context.WithTimeout(t.Context(), 5*time.Minute) // the policy deadline of this attempt
		defer cancel()
		attemptDeadline, _ := attempt.Deadline()
		got := round.Run(attempt, "full")

		require.Len(t, *calls, 3)
		require.NoError(t, (*calls)[2].ctxErr)
		require.True(t, (*calls)[2].hasDeadline, "fallback gets its own session timeout")
		assert.True(t, (*calls)[2].deadline.After(attemptDeadline), "fallback deadline is not the attempt deadline")
		assert.Equal(t, "fresh", got.Output)
		assert.True(t, got.Fallback)
		assert.False(t, got.FallbackTimedOut)
	})

	t.Run("no timeout configured", func(t *testing.T) {
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
			executor.Result{},
			executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
			executor.Result{})
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

		round.Run(t.Context(), "full")
		got := round.Run(t.Context(), "full")

		require.Len(t, *calls, 3)
		require.NoError(t, (*calls)[2].ctxErr)
		assert.False(t, (*calls)[2].hasDeadline)
		assert.True(t, got.Fallback)
		assert.False(t, got.FallbackTimedOut)
	})
}

func TestSessionRound_FallbackTimeoutVerdict(t *testing.T) {
	t.Run("fallback hits its own timeout", func(t *testing.T) {
		mock, _ := scriptedSessions(t, true, []string{"id-1", "id-2"},
			executor.Result{},
			executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
			executor.Result{Error: errors.New("signal: killed")})
		mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, 2, func(ctx context.Context) { <-ctx.Done() })
		round := newSessionRound(t.Context(), mock, 20*time.Millisecond, resumeReviewPrompt, nil, status.PhaseReview)

		round.Run(t.Context(), "full")
		got := round.Run(t.Context(), "full")

		assert.True(t, got.Fallback)
		assert.True(t, got.FallbackTimedOut)
	})

	t.Run("phase context canceled during fallback is not a timeout", func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		mock, _ := scriptedSessions(t, true, []string{"id-1", "id-2"},
			executor.Result{},
			executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
			executor.Result{Error: errors.New("signal: killed")})
		mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, 2, func(ctx context.Context) {
			cancel()
			<-ctx.Done()
		})
		round := newSessionRound(parent, mock, time.Hour, resumeReviewPrompt, nil, status.PhaseReview)

		round.Run(parent, "full")
		got := round.Run(parent, "full")

		assert.True(t, got.Fallback)
		assert.False(t, got.FallbackTimedOut)
	})
}

func TestSessionRound_FallbackStopsWithCallContext(t *testing.T) {
	missing := executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")}

	t.Run("call context canceled stops the fallback", func(t *testing.T) {
		// Ctrl+\ cancels the iteration context that the policy passes to Run, not the phase context
		callCtx, cancelCall := context.WithCancel(t.Context())
		defer cancelCall()
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, missing, executor.Result{Error: errors.New("signal: killed")})
		var fbErr error
		mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, 2, func(ctx context.Context) {
			cancelCall()
			select {
			case <-ctx.Done():
				fbErr = ctx.Err()
			case <-time.After(5 * time.Second):
				fbErr = errors.New("fallback session kept running after the call context was canceled")
			}
		})
		round := newSessionRound(t.Context(), mock, time.Hour, resumeTaskPrompt, nil, status.PhaseTask)

		round.Run(t.Context(), "full")
		got := round.Run(callCtx, "full")

		require.Len(t, *calls, 3)
		require.True(t, (*calls)[2].hasDeadline, "the fallback keeps its own fresh timeout")
		require.ErrorIs(t, fbErr, context.Canceled)
		require.NoError(t, t.Context().Err(), "the phase context stays alive")
		assert.True(t, got.Fallback)
		assert.False(t, got.FallbackTimedOut, "a break is not a timeout")
	})

	t.Run("call context canceled stops the fallback without a session timeout", func(t *testing.T) {
		callCtx, cancelCall := context.WithCancel(t.Context())
		defer cancelCall()
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, missing, executor.Result{Error: errors.New("signal: killed")})
		var fbErr error
		mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, 2, func(ctx context.Context) {
			cancelCall()
			select {
			case <-ctx.Done():
				fbErr = ctx.Err()
			case <-time.After(5 * time.Second):
				fbErr = errors.New("fallback session kept running after the call context was canceled")
			}
		})
		round := newSessionRound(t.Context(), mock, 0, resumeTaskPrompt, nil, status.PhaseTask)

		round.Run(t.Context(), "full")
		got := round.Run(callCtx, "full")

		require.Len(t, *calls, 3)
		assert.False(t, (*calls)[2].hasDeadline)
		require.ErrorIs(t, fbErr, context.Canceled)
		assert.False(t, got.FallbackTimedOut)
	})

	t.Run("expired call context does not stop the fallback", func(t *testing.T) {
		// the call context carries the deadline of the earlier session, which the fallback replaces
		callCtx, cancelCall := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancelCall()
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, missing, executor.Result{Output: "fresh"})
		var fbErr error
		mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, 2, func(ctx context.Context) {
			<-callCtx.Done()
			time.Sleep(100 * time.Millisecond) // time for a wrongly registered cancel to arrive
			fbErr = ctx.Err()
		})
		round := newSessionRound(t.Context(), mock, time.Hour, resumeTaskPrompt, nil, status.PhaseTask)

		round.Run(t.Context(), "full")
		got := round.Run(callCtx, "full")

		require.Len(t, *calls, 3)
		require.NoError(t, fbErr, "the expired call context must not cancel the fallback")
		assert.Equal(t, "fresh", got.Output)
		assert.True(t, got.Fallback)
		assert.False(t, got.FallbackTimedOut)
	})

	t.Run("the watcher is released when the fallback ends", func(t *testing.T) {
		// canceling the call context after the fallback finished must not touch a later round state
		callCtx, cancelCall := context.WithCancel(t.Context())
		mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, missing, executor.Result{Output: "fresh"}, executor.Result{})
		round := newSessionRound(t.Context(), mock, time.Hour, resumeTaskPrompt, nil, status.PhaseTask)

		round.Run(t.Context(), "full")
		got := round.Run(callCtx, "full")
		cancelCall()
		next := round.Run(t.Context(), "full")

		require.Len(t, *calls, 4)
		assert.Equal(t, "fresh", got.Output)
		require.NoError(t, next.Error)
		assert.Equal(t, executor.SessionSpec{ID: "id-2", Resume: true}, (*calls)[3].spec)
	})
}

// wrapRunSession runs before on the call with the given zero-based index, then delegates to inner.
func wrapRunSession(inner func(context.Context, string, executor.SessionSpec) executor.Result, index int,
	before func(context.Context)) func(context.Context, string, executor.SessionSpec) executor.Result {
	n := 0
	return func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		if n == index {
			before(ctx)
		}
		n++
		return inner(ctx, prompt, spec)
	}
}

func TestSessionRound_FallbackFollowedByResume(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{},
		executor.Result{})
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

	round.Run(t.Context(), "full")
	round.Run(t.Context(), "full") // resume fails, fallback starts id-2
	round.Run(t.Context(), "full") // resumes id-2

	require.Len(t, *calls, 4)
	assert.Equal(t, executor.SessionSpec{ID: "id-2", Resume: true}, (*calls)[3].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[3].prompt)
}

func TestSessionRound_FallbackSessionTimesOutThenResumes(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{Error: errors.New("signal: killed")}, // fallback session id-2 times out
		executor.Result{})
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

	round.Run(t.Context(), "full")
	round.Run(t.Context(), "full") // resume fails, fallback starts id-2 and times out
	round.noteTimedOut()           // first timeout of id-2 keeps it
	round.Run(t.Context(), "full") // resumes id-2

	require.Len(t, *calls, 4)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[2].spec)
	assert.Equal(t, executor.SessionSpec{ID: "id-2", Resume: true}, (*calls)[3].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[3].prompt)
}

func TestSessionRound_NoteTimedOut(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2", "id-3"},
		executor.Result{}, executor.Result{}, executor.Result{}, executor.Result{}, executor.Result{})
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)

	round.Run(t.Context(), "full") // new session id-1
	round.noteTimedOut()           // first timeout keeps the session
	round.Run(t.Context(), "full") // resumes id-1
	round.noteTimedOut()           // second timeout drops it
	round.Run(t.Context(), "full") // new session id-2, full prompt
	round.Run(t.Context(), "full") // resumes id-2
	round.noteTimedOut()
	round.Run(t.Context(), "full") // resumes id-2: the timeout count restarted with the new session

	require.Len(t, *calls, 5)
	want := []struct {
		prompt string
		spec   executor.SessionSpec
	}{
		{"full", executor.SessionSpec{ID: "id-1"}},
		{resumeReviewPrompt, executor.SessionSpec{ID: "id-1", Resume: true}},
		{"full", executor.SessionSpec{ID: "id-2"}},
		{resumeReviewPrompt, executor.SessionSpec{ID: "id-2", Resume: true}},
		{resumeReviewPrompt, executor.SessionSpec{ID: "id-2", Resume: true}},
	}
	for i, w := range want {
		assert.Equal(t, w.prompt, (*calls)[i].prompt, "call %d prompt", i)
		assert.Equal(t, w.spec, (*calls)[i].spec, "call %d spec", i)
	}
}

func TestSessionRound_NoteTimedOutWithoutSession(t *testing.T) {
	round := newSessionRound(t.Context(), &fakeExecutor{run: func(context.Context, string) executor.Result {
		return executor.Result{}
	}}, 0, resumeReviewPrompt, nil, status.PhaseReview)
	assert.NotPanics(t, round.noteTimedOut)

	mock, calls := scriptedSessions(t, true, []string{"id-1"}, executor.Result{})
	fresh := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
	fresh.noteTimedOut() // nothing has run yet
	fresh.Run(t.Context(), "full")
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
}

func TestResumePrompts_KeepOriginalCompletionRules(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		extra  []string // further lowercase text the prompt must hold
	}{
		{name: "review", prompt: resumeReviewPrompt},
		{name: "plan iteration", prompt: resumePlanPrompt, extra: []string{"progress file", "answers", "review feedback"}},
		{name: "codex review", prompt: resumeCodexReviewPrompt, extra: []string{"format of the original instructions"}},
		{name: "claude evaluation", prompt: resumeEvalPrompt},
		{name: "finalize", prompt: resumeFinalizePrompt},
		{name: "plan answer", prompt: planAnswerPrompt("Which store?", "A JSON file"),
			extra: []string{"which store?", "a json file"}},
		{name: "plan draft accepted", prompt: planAcceptPrompt,
			extra: []string{"accepted your plan draft", "write the plan file", "do not write a second one"}},
		{name: "plan draft revision", prompt: planRevisePrompt("split task 2, keep 100% coverage"),
			extra: []string{"revision", "split task 2, keep 100% coverage", "present the new draft"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lower := strings.ToLower(tt.prompt)
			assert.Contains(t, lower, "continue where you stopped")
			assert.Contains(t, lower, "do not repeat")
			assert.Contains(t, lower, "completion rules of the original instructions exactly")
			assert.Contains(t, lower, "only where those instructions require one")
			for _, text := range tt.extra {
				assert.Contains(t, lower, text)
			}
			assert.NotContains(t, tt.prompt, "<<<RALPHEX:", "the continue prompt must not demand a signal on its own")
			assert.NotContains(t, lower, "signal_", "the continue prompt must not name a signal")
			for _, name := range []string{"ALL_TASKS_DONE", "REVIEW_DONE", "PLAN_READY", "CODEX_REVIEW_DONE", "COMPLETED"} {
				assert.NotContains(t, tt.prompt, name, "the continue prompt must not name a signal")
			}
		})
	}
}

func TestEvalStep(t *testing.T) {
	assert.Equal(t, stepClaudeEval, evalStep(externalToolCodex))
	assert.Equal(t, stepClaudeEvalCustom, evalStep(externalToolCustom))
	assert.NotEqual(t, evalStep(externalToolCodex), evalStep(externalToolCustom))
}

// the step keys of all phases must differ: Pending tells steps apart by the key alone.
func TestStepKeysAreUnique(t *testing.T) {
	keys := []string{stepFirstPass, stepLoop, stepLoopPostExternal, stepPlanIteration, stepCodexReview,
		stepClaudeEval, stepClaudeEvalCustom, stepFinalize}
	seen := map[string]bool{}
	for _, key := range keys {
		assert.False(t, seen[key], "duplicate step key %q", key)
		seen[key] = true
	}
}

// fakeExecutor is a plain Executor without session support.
type fakeExecutor struct {
	run func(ctx context.Context, prompt string) executor.Result
}

func (f *fakeExecutor) Run(ctx context.Context, prompt string) executor.Result {
	return f.run(ctx, prompt)
}

func TestSessionRound_HeadCheckAfterRateLimit(t *testing.T) {
	limited := executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}
	tests := []struct {
		name       string
		first      executor.Result
		heads      []string // values returned by head(): after the limited run, then before the resume
		wantResume bool
	}{
		{name: "same head resumes", first: limited, heads: []string{"a", "a"}, wantResume: true},
		{name: "moved head starts a new session", first: limited, heads: []string{"a", "b"}, wantResume: false},
		{name: "unreadable head after the run starts a new session", first: limited, heads: []string{"", ""}, wantResume: false},
		{name: "unreadable head before the resume starts a new session", first: limited, heads: []string{"a", ""}, wantResume: false},
		{name: "run without a limit error does not read head", first: executor.Result{}, heads: nil, wantResume: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, tt.first, executor.Result{})
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
			idx := 0
			round.head = func() string {
				require.Less(t, idx, len(tt.heads), "unexpected extra head read")
				idx++
				return tt.heads[idx-1]
			}

			round.Run(t.Context(), "full")
			round.Run(t.Context(), "full")

			require.Len(t, *calls, 2)
			if tt.wantResume {
				assert.Equal(t, executor.SessionSpec{ID: "id-1", Resume: true}, (*calls)[1].spec)
				assert.Equal(t, resumeReviewPrompt, (*calls)[1].prompt)
			} else {
				assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[1].spec)
				assert.Equal(t, "full", (*calls)[1].prompt)
			}
			assert.Equal(t, len(tt.heads), idx)
		})
	}
}

func TestSessionRound_Continuation(t *testing.T) {
	const cont = "the user replied"
	tests := []struct {
		name         string
		continuation string
		timedOut     bool // the record says that the earlier turn timed out
		change       func(*roundWorld)
		wantSpec     executor.SessionSpec
		wantPrompt   string
		wantLog      string
		wantTimedOut bool
	}{
		{name: "matched record gets the continuation", continuation: cont,
			wantSpec: executor.SessionSpec{ID: idA, Resume: true}, wantPrompt: cont,
			wantLog: "continuing the review session"},
		{name: "continuation resets the timeout flag", continuation: cont, timedOut: true,
			wantSpec: executor.SessionSpec{ID: idA, Resume: true}, wantPrompt: cont,
			wantLog: "continuing the review session"},
		{name: "empty continuation changes nothing", timedOut: true,
			wantSpec: executor.SessionSpec{ID: idA, Resume: true}, wantPrompt: resumeReviewPrompt,
			wantLog: "resuming the interrupted review session of the previous run", wantTimedOut: true},
		{name: "mismatch starts a new session with the full prompt", continuation: cont,
			change:   func(w *roundWorld) { w.head = "head-2" },
			wantSpec: executor.SessionSpec{ID: idB}, wantPrompt: "full",
			wantLog: "previous review session not resumed: HEAD changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			w.interrupted(t)
			if tt.timedOut {
				rec := w.record(t)
				rec.TimedOut = true
				require.NoError(t, w.store.Write(rec))
			}
			if tt.change != nil {
				tt.change(w)
			}
			mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
			log := newMockLogger("")

			w.round(mock, log, withContinuation(tt.continuation)).Run(t.Context(), "full")

			require.Len(t, *calls, 1)
			assert.Equal(t, tt.wantSpec, (*calls)[0].spec)
			assert.Equal(t, tt.wantPrompt, (*calls)[0].prompt)
			assert.Equal(t, []string{tt.wantLog}, logLines(log))
			assert.Equal(t, tt.wantTimedOut, w.record(t).TimedOut)
		})
	}
}

// the new turn has its own allowance: one timeout keeps the session and the retry sends the reply again.
func TestSessionRound_ContinuationTimeoutRetry(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)
	rec := w.record(t)
	rec.TimedOut = true
	require.NoError(t, w.store.Write(rec))

	mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{}, executor.Result{})
	round := w.round(mock, newMockLogger(""), withContinuation("reply"))

	round.Run(t.Context(), "full")
	round.noteTimedOut()
	assert.True(t, w.record(t).TimedOut)
	round.Run(t.Context(), "full")

	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[1].spec)
	assert.Equal(t, "reply", (*calls)[1].prompt)
}

// a session that replaces a refused one never saw the first turn, so its retry sends the resume prompt.
func TestSessionRound_ContinuationDroppedAfterRefusedResume(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)
	mock, calls := scriptedSessions(t, true, []string{idB},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{Error: errors.New("signal: killed")},
		executor.Result{})
	round := w.round(mock, newMockLogger(""), withContinuation("reply"))

	round.Run(t.Context(), "full")
	round.noteTimedOut()
	round.Run(t.Context(), "full")

	require.Len(t, *calls, 3)
	assert.Equal(t, "reply", (*calls)[0].prompt)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec)
	assert.Equal(t, "full", (*calls)[1].prompt)
	assert.Equal(t, executor.SessionSpec{ID: idB, Resume: true}, (*calls)[2].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[2].prompt)
}

func TestSessionRound_ContinuationAfterRateLimit(t *testing.T) {
	limited := executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}
	tests := []struct {
		name        string
		moveHead    bool
		wantSpecs   []executor.SessionSpec // the retry after the limit, then the retry of that call
		wantPrompts []string
	}{
		{name: "same head sends the reply again",
			wantSpecs:   []executor.SessionSpec{{ID: idA, Resume: true}, {ID: idA, Resume: true}},
			wantPrompts: []string{"reply", "reply"}},
		{name: "moved head drops the reply", moveHead: true,
			wantSpecs:   []executor.SessionSpec{{ID: idB}, {ID: idB, Resume: true}},
			wantPrompts: []string{"full", resumeReviewPrompt}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			w.interrupted(t)
			mock, calls := scriptedSessions(t, true, []string{idB}, limited, executor.Result{}, executor.Result{})
			round := w.round(mock, newMockLogger(""), withContinuation("reply"))

			round.Run(t.Context(), "full")
			if tt.moveHead {
				w.head = "head-2"
			}
			round.Run(t.Context(), "full")
			round.Run(t.Context(), "full")

			require.Len(t, *calls, 3)
			assert.Equal(t, "reply", (*calls)[0].prompt)
			for i, call := range (*calls)[1:] {
				assert.Equal(t, tt.wantSpecs[i], call.spec, "retry %d", i)
				assert.Equal(t, tt.wantPrompts[i], call.prompt, "retry %d", i)
			}
		})
	}
}

// without a record there is no session to continue, so the round sends the full prompt.
func TestSessionRound_ContinuationWithoutSessionSendsFullPrompt(t *testing.T) {
	t.Run("no record", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, calls := scriptedSessions(t, true, []string{idA}, executor.Result{})

		w.round(mock, newMockLogger(""), withContinuation("reply")).Run(t.Context(), "full")

		require.Len(t, *calls, 1)
		assert.Equal(t, executor.SessionSpec{ID: idA}, (*calls)[0].spec)
		assert.Equal(t, "full", (*calls)[0].prompt)
	})

	t.Run("executor cannot resume", func(t *testing.T) {
		var prompts []string
		exec := &fakeExecutor{run: func(_ context.Context, prompt string) executor.Result {
			prompts = append(prompts, prompt)
			return executor.Result{}
		}}
		round := newSessionRound(t.Context(), exec, 0, resumeReviewPrompt, nil, status.PhaseReview, withContinuation("reply"))

		round.Run(t.Context(), "full")

		assert.Equal(t, []string{"full"}, prompts)
	})
}

// session ids in UUID form: the record store refuses any other form.
const (
	idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	idC = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

// roundWorld is the state around a round that a restarted process finds again: the record file, the
// plan, the branch and HEAD. a test builds one round for each simulated process on the same world.
type roundWorld struct {
	store  *session.Store
	plan   string // plan hash that the fingerprint returns
	branch string
	head   string
	base   string // merge base of the review range that the round reads
	fpErr  error  // when set, the fingerprint fails
}

func newRoundWorld(t *testing.T) *roundWorld {
	t.Helper()
	return &roundWorld{
		store: session.NewStore(filepath.Join(t.TempDir(), "progress-plan.txt")),
		plan:  "sha256:plan-1", branch: "feature", head: "head-1", base: "base-1",
	}
}

// roundStore builds the record settings of a first-pass review round on the world.
func (w *roundWorld) roundStore() *roundStore {
	return &roundStore{
		store: w.store, step: "first-pass", executor: "claude", command: "claude", planFile: "docs/plans/p.md", baseRef: "main",
		baseCommit: func() string { return w.base },
		fingerprint: func() (string, string, error) {
			if w.fpErr != nil {
				return "", "", w.fpErr
			}
			return w.plan, w.branch, nil
		},
	}
}

// round builds a persistent review round on the world. tweak, when set, changes the round before it runs.
func (w *roundWorld) round(exec Executor, log Logger, tweak func(*sessionRound)) *sessionRound {
	round := newSessionRound(context.Background(), exec, 0, resumeReviewPrompt, log, status.PhaseReview, withRoundStore(w.roundStore()))
	round.head = func() string { return w.head }
	if tweak != nil {
		tweak(round)
	}
	return round
}

// record returns the stored record, failing the test when there is none.
func (w *roundWorld) record(t *testing.T) session.Record {
	t.Helper()
	rec, ok, err := w.store.Read()
	require.NoError(t, err)
	require.True(t, ok, "no session record")
	return rec
}

func (w *roundWorld) noRecord(t *testing.T) {
	t.Helper()
	_, ok, err := w.store.Read()
	require.NoError(t, err)
	assert.False(t, ok, "session record must not exist")
}

// interrupted runs a first round that dies with an error and leaves its record behind (claude style id idA).
func (w *roundWorld) interrupted(t *testing.T) {
	t.Helper()
	w.interruptedAt(t, "first-pass")
}

// interruptedAt is interrupted for a round of the given step key.
func (w *roundWorld) interruptedAt(t *testing.T, step string) {
	t.Helper()
	mock, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	w.round(mock, newMockLogger(""), func(r *sessionRound) { r.rs.step = step }).Run(t.Context(), "full")
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.Equal(t, step, rec.Step)
}

// logLines returns the formatted progress lines of a mock logger.
func logLines(log *mockLogger) []string {
	calls := log.PrintCalls()
	lines := make([]string, 0, len(calls))
	for _, c := range calls {
		lines = append(lines, fmt.Sprintf(c.Format, c.Args...))
	}
	return lines
}

// assertNoSessionID checks that no progress line holds a session id.
func assertNoSessionID(t *testing.T, log *mockLogger, ids ...string) {
	t.Helper()
	for _, line := range logLines(log) {
		for _, id := range ids {
			assert.NotContains(t, line, id)
		}
	}
}

func TestSessionRound_PersistWritesRecordOnStart(t *testing.T) {
	tests := []struct {
		name   string
		newIDs []string
		result executor.Result
	}{
		{name: "claude style id from NewSessionID", newIDs: []string{idA}},
		{name: "codex style id from the start report", result: executor.Result{SessionID: idA}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			mock, calls := scriptedSessions(t, true, tt.newIDs, tt.result)
			before := time.Now()

			w.round(mock, newMockLogger(""), nil).Run(t.Context(), "full")

			require.Len(t, *calls, 1)
			assert.True(t, (*calls)[0].hasOnStart)
			rec := w.record(t)
			assert.Equal(t, session.Version, rec.Version)
			assert.Equal(t, status.PhaseReview, rec.Phase)
			assert.Equal(t, "first-pass", rec.Step)
			assert.Equal(t, "claude", rec.Executor)
			assert.Equal(t, "claude", rec.Command)
			assert.Equal(t, idA, rec.SessionID)
			assert.Equal(t, "docs/plans/p.md", rec.PlanFile)
			assert.Equal(t, "sha256:plan-1", rec.PlanHash)
			assert.Equal(t, "feature", rec.Branch)
			assert.Equal(t, "main", rec.BaseRef)
			assert.Equal(t, "base-1", rec.BaseCommit)
			assert.Equal(t, "head-1", rec.Head)
			assert.False(t, rec.TimedOut)
			assert.False(t, rec.Started.Before(before.Truncate(time.Second)), "started is the time of the session start")
		})
	}
}

// the resume and fallback sessions of a round report their start too.
func TestSessionRound_EverySessionCallReportsStart(t *testing.T) {
	w := newRoundWorld(t)
	mock, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{})

	round := w.round(mock, newMockLogger(""), nil)
	round.Run(t.Context(), "full") // new session
	round.Run(t.Context(), "full") // resume that fails, then the fallback session
	require.Len(t, *calls, 3)
	for i, call := range *calls {
		assert.True(t, call.hasOnStart, "call %d", i)
	}
}

func TestSessionRound_RestartResumesRecordedSession(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)

	mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
	log := newMockLogger("")
	got := w.round(mock, log, nil).Run(t.Context(), "full")

	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[0].prompt)
	assert.Empty(t, mock.NewSessionIDCalls(), "a resumed round starts no new session")
	assert.Equal(t, "done", got.Output)
	assert.Equal(t, []string{"resuming the interrupted review session of the previous run"}, logLines(log))
	assert.Equal(t, idA, w.record(t).SessionID)
}

// a restart finds no record: the round starts fresh and logs nothing.
func TestSessionRound_RestartWithoutRecordStartsFresh(t *testing.T) {
	w := newRoundWorld(t)
	mock, calls := scriptedSessions(t, true, []string{idA}, executor.Result{})
	log := newMockLogger("")

	w.round(mock, log, nil).Run(t.Context(), "full")

	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idA}, (*calls)[0].spec)
	assert.Equal(t, "full", (*calls)[0].prompt)
	assert.Empty(t, logLines(log))
}

func TestSessionRound_MismatchDeletesRecordAndStartsFresh(t *testing.T) {
	tests := []struct {
		name     string
		world    func(w *roundWorld)
		tweak    func(r *sessionRound)
		logPhase string // phase named in the log line, "review" when empty
		reason   string
	}{
		{name: "phase", tweak: func(r *sessionRound) { r.phaseName = status.PhaseTask }, logPhase: "task", reason: "phase changed"},
		{name: "step", tweak: func(r *sessionRound) { r.rs.step = "loop" }, reason: "step changed"},
		{name: "executor", tweak: func(r *sessionRound) { r.rs.executor = "codex" }, reason: "executor changed"},
		{name: "command", tweak: func(r *sessionRound) { r.rs.command = "agrouter" }, reason: "command changed"},
		{name: "plan hash", world: func(w *roundWorld) { w.plan = "sha256:plan-2" }, reason: "plan changed"},
		{name: "branch", world: func(w *roundWorld) { w.branch = "other" }, reason: "branch changed"},
		{name: "base ref", tweak: func(r *sessionRound) { r.rs.baseRef = "develop" }, reason: "base ref changed"},
		{name: "base commit", world: func(w *roundWorld) { w.base = "base-2" }, reason: "base commit changed"},
		{name: "base commit unreadable", world: func(w *roundWorld) { w.base = "" }, reason: "base commit changed"},
		{name: "HEAD", world: func(w *roundWorld) { w.head = "head-2" }, reason: "HEAD changed"},
		{name: "unknown HEAD", world: func(w *roundWorld) { w.head = "" }, reason: "HEAD unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			w.interrupted(t)
			if tt.world != nil {
				tt.world(w)
			}

			mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
			log := newMockLogger("")
			w.round(mock, log, tt.tweak).Run(t.Context(), "full")

			require.Len(t, *calls, 1)
			assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec, "a new session starts")
			assert.Equal(t, "full", (*calls)[0].prompt)
			logPhase := cmp.Or(tt.logPhase, "review")
			assert.Equal(t, []string{"previous " + logPhase + " session not resumed: " + tt.reason}, logLines(log))
			assertNoSessionID(t, log, idA, idB)
			assert.Equal(t, idB, w.record(t).SessionID, "the old record is replaced by the new session")
		})
	}
}

// a commit made while the restart reads the record, the plan and the base does not leave a stale
// HEAD that still matches: HEAD is read again last, and the new session starts at the newer value.
func TestSessionRound_RestartRereadsHeadBeforeAcceptingMatch(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)
	mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
	log := newMockLogger("")

	reads := 0
	w.round(mock, log, func(r *sessionRound) {
		r.head = func() string {
			reads++
			if reads == 1 {
				return w.head // the first read still sees the HEAD of the record
			}
			return "head-2" // a commit landed while the round read the plan and the base
		}
	}).Run(t.Context(), "full")

	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec, "a new session starts")
	assert.Equal(t, []string{"previous review session not resumed: HEAD changed"}, logLines(log))
	assert.Equal(t, "head-2", w.record(t).Head, "the new session records the newer HEAD")
}

func TestSessionRound_CorruptRecordIsDiscarded(t *testing.T) {
	w := newRoundWorld(t)
	require.NoError(t, os.WriteFile(w.store.Path(), []byte("{not json"), 0o600))
	mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
	log := newMockLogger("")

	w.round(mock, log, nil).Run(t.Context(), "full")

	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
	assert.Equal(t, []string{"previous review session not resumed: unusable record"}, logLines(log))
	assert.Equal(t, idB, w.record(t).SessionID)
}

// a refused resume after a restart falls back once and persists the new id.
func TestSessionRound_RefusedResumeAfterRestartFallsBackOnce(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)

	mock, calls := scriptedSessions(t, true, []string{idB},
		executor.Result{DiagnosticText: "No conversation found with session ID: " + idA, Error: errors.New("exit status 1")},
		executor.Result{Output: "fresh"})
	log := newMockLogger("")
	got := w.round(mock, log, nil).Run(t.Context(), "full")

	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec)
	assert.Equal(t, "full", (*calls)[1].prompt)
	assert.Equal(t, "fresh", got.Output)
	assert.Equal(t, []string{
		"resuming the interrupted review session of the previous run",
		"previous review session no longer exists, starting a new session",
	}, logLines(log))
	assertNoSessionID(t, log, idA, idB)
	assert.Equal(t, idB, w.record(t).SessionID)
}

// the third log line also covers the in-process fallback, with or without a record store.
func TestSessionRound_FallbackLogsWithoutStore(t *testing.T) {
	mock, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{})
	log := newMockLogger("")
	round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, log, status.PhaseReview)

	round.Run(t.Context(), "full")
	round.Run(t.Context(), "full")

	require.Len(t, *calls, 3)
	assert.Equal(t, []string{"previous review session no longer exists, starting a new session"}, logLines(log))
	for _, call := range *calls {
		assert.False(t, call.hasOnStart, "no store, no start report")
	}
}

// a codex fallback session that reports no banner id never calls OnStart, so the round itself must
// delete the record of the refused session.
func TestSessionRound_FallbackWithoutStartReportLeavesNoRecord(t *testing.T) {
	w := newRoundWorld(t)
	w.interrupted(t)

	mock, calls := scriptedSessions(t, true, []string{idB},
		executor.Result{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")},
		executor.Result{})
	inner := mock.RunSessionFunc
	n := 0
	mock.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		n++
		if n == 2 { // the fallback session
			spec.OnStart = nil
		}
		return inner(ctx, prompt, spec)
	}

	w.round(mock, newMockLogger(""), nil).Run(t.Context(), "full")

	require.Len(t, *calls, 2)
	assert.False(t, (*calls)[1].hasOnStart)
	w.noRecord(t)
}

func TestSessionRound_TimedOutFlagSurvivesRestart(t *testing.T) {
	w := newRoundWorld(t)
	mock1, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	round1 := w.round(mock1, newMockLogger(""), nil)
	round1.Run(t.Context(), "full")
	assert.False(t, w.record(t).TimedOut)
	round1.noteTimedOut()
	assert.True(t, w.record(t).TimedOut, "the first timeout is written to the record")

	// the restart resumes once and keeps the flag
	mock2, calls2 := scriptedSessions(t, true, []string{idB}, executor.Result{Error: errors.New("signal: killed")}, executor.Result{})
	round2 := w.round(mock2, newMockLogger(""), nil)
	round2.Run(t.Context(), "full")
	require.Len(t, *calls2, 1)
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls2)[0].spec)
	assert.True(t, w.record(t).TimedOut, "the resume keeps the flag")

	// a second timeout drops the session and clears the record
	round2.noteTimedOut()
	w.noRecord(t)

	// the replacement session gets its own allowance
	round2.Run(t.Context(), "full")
	require.Len(t, *calls2, 2)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls2)[1].spec)
	rec := w.record(t)
	assert.Equal(t, idB, rec.SessionID)
	assert.False(t, rec.TimedOut)
}

func TestSessionRound_DoneClearsRecordAndForgetsSession(t *testing.T) {
	w := newRoundWorld(t)
	mock, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{})
	round := w.round(mock, newMockLogger(""), nil)

	round.Run(t.Context(), "full")
	require.Equal(t, idA, w.record(t).SessionID)
	round.Done()
	w.noRecord(t)

	round.Run(t.Context(), "full")
	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec, "the finished step is not resumed")
	assert.Equal(t, "full", (*calls)[1].prompt)
}

func TestSessionRound_DoneWithoutPersistenceDoesNothing(t *testing.T) {
	t.Run("no store", func(t *testing.T) {
		mock, calls := scriptedSessions(t, true, []string{idA}, executor.Result{}, executor.Result{})
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview)
		round.Run(t.Context(), "full")
		round.Done()
		round.Run(t.Context(), "full")
		require.Len(t, *calls, 2)
		assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[1].spec)
	})

	t.Run("executor that cannot resume", func(t *testing.T) {
		store := &mocks.SessionStoreMock{}
		mock, _ := scriptedSessions(t, false, nil)
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview,
			withRoundStore(&roundStore{store: store}))
		round.head = func() string { return "head" }
		assert.NotPanics(t, round.Done)
		assert.Empty(t, store.ClearCalls())
	})
}

// the record needs a store, an executor that can resume and a HEAD reader.
func TestSessionRound_PersistenceIsOffWithoutItsParts(t *testing.T) {
	tests := []struct {
		name      string
		canResume bool
		head      func() string
	}{
		{name: "executor cannot resume", canResume: false, head: func() string { return "head" }},
		{name: "no HEAD reader", canResume: true, head: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &mocks.SessionStoreMock{}
			mock, calls := scriptedSessions(t, tt.canResume, []string{idA}, executor.Result{})
			mock.RunFunc = func(context.Context, string) executor.Result { return executor.Result{} }
			rs := &roundStore{store: store, step: "first-pass", executor: "claude", command: "claude",
				fingerprint: func() (string, string, error) { return "hash", "branch", nil }}
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview, withRoundStore(rs))
			round.head = tt.head

			round.Run(t.Context(), "full")
			round.noteTimedOut()
			round.Done()

			assert.Empty(t, store.ReadCalls())
			assert.Empty(t, store.WriteCalls())
			assert.Empty(t, store.ClearCalls())
			for _, call := range *calls {
				assert.False(t, call.hasOnStart)
			}
		})
	}
}

// a limit retry, a fallback and a drop after a second timeout each start a replacement session. the
// plan hash and branch are read again for it, so a change since the first session is recorded.
func TestSessionRound_ReplacementSessionReadsFingerprintAgain(t *testing.T) {
	limited := executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}}
	tests := []struct {
		name    string
		results []executor.Result
		// steps runs between the first and the last Run
		steps func(round *sessionRound)
	}{
		{name: "limit retry that starts a new session after HEAD moved", results: []executor.Result{limited, {}},
			steps: func(*sessionRound) {}},
		{name: "missing-session fallback", results: []executor.Result{{},
			{DiagnosticText: "No conversation found", Error: errors.New("exit status 1")}, {}},
			steps: func(*sessionRound) {}},
		{name: "drop after a second timeout", results: []executor.Result{{}, {}, {}},
			steps: func(round *sessionRound) {
				round.noteTimedOut()
				round.Run(t.Context(), "full") // resume
				round.noteTimedOut()           // dropped
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			mock, _ := scriptedSessions(t, true, []string{idA, idB, idC}, tt.results...)
			round := w.round(mock, newMockLogger(""), nil)

			round.Run(t.Context(), "full")
			// the plan, the branch and HEAD change before the replacement session starts
			w.plan, w.branch, w.head = "sha256:plan-2", "other", "head-2"
			tt.steps(round)
			round.Run(t.Context(), "full")

			rec := w.record(t)
			assert.Equal(t, "sha256:plan-2", rec.PlanHash)
			assert.Equal(t, "other", rec.Branch)
			assert.False(t, rec.TimedOut)
		})
	}
}

func TestSessionRound_UnreadablePlanOrBranchBlocksResume(t *testing.T) {
	t.Run("first call clears the record and starts fresh", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		w.fpErr = errors.New("cannot read plan")

		mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
		log := newMockLogger("")
		w.round(mock, log, nil).Run(t.Context(), "full")

		require.Len(t, *calls, 1)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
		assert.False(t, (*calls)[0].hasOnStart, "no record is written without a fingerprint")
		assert.Contains(t, logLines(log), "previous review session not resumed: plan or branch unreadable")
		w.noRecord(t)
	})

	t.Run("replacement session runs without persistence and clears the record", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, calls := scriptedSessions(t, true, []string{idA, idB},
			executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}}, executor.Result{})
		log := newMockLogger("")
		round := w.round(mock, log, nil)

		round.Run(t.Context(), "full")
		require.Equal(t, idA, w.record(t).SessionID)
		w.head = "head-2" // HEAD moved during the wait, so the retry starts a new session
		w.fpErr = errors.New("cannot read branch")
		round.Run(t.Context(), "full")

		require.Len(t, *calls, 2)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec)
		assert.False(t, (*calls)[1].hasOnStart)
		assert.Contains(t, logLines(log), "warning: review session not saved: plan or branch unreadable")
		w.noRecord(t)
	})
}

// the codex start report runs on the stderr reader goroutine. it must use only values captured
// before the session started, so the round can change its own fields at the same time (checked by -race).
func TestSessionRound_StartReportDoesNotReadRoundFields(t *testing.T) {
	w := newRoundWorld(t)
	mock, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA})
	var round *sessionRound
	inner := mock.RunSessionFunc
	mock.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		onStart := spec.OnStart
		spec.OnStart = nil
		done := make(chan struct{})
		go func() {
			defer close(done)
			onStart(idA)
		}()
		round.startHead = "changed" // the caller goroutine keeps working while the report runs
		round.timedOut = true
		round.id = "changed"
		<-done
		return inner(ctx, prompt, spec)
	}
	round = w.round(mock, newMockLogger(""), nil)

	round.Run(t.Context(), "full")

	rec := w.record(t)
	assert.Equal(t, "head-1", rec.Head)
	assert.False(t, rec.TimedOut)
}

func TestSessionRound_StoreFailuresOnlyWarn(t *testing.T) {
	errDisk := errors.New("disk failure")
	tests := []struct {
		name      string
		store     func() *mocks.SessionStoreMock
		run       func(round *sessionRound)
		wantLines []string
	}{
		{
			name: "read failure starts a fresh session",
			store: func() *mocks.SessionStoreMock {
				return &mocks.SessionStoreMock{
					ReadFunc:  func() (session.Record, bool, error) { return session.Record{}, false, errDisk },
					WriteFunc: func(session.Record) error { return nil },
				}
			},
			run:       func(round *sessionRound) { round.Run(context.Background(), "full") },
			wantLines: []string{"previous review session not resumed: unreadable record"},
		},
		{
			name: "discarded record starts a fresh session",
			store: func() *mocks.SessionStoreMock {
				return &mocks.SessionStoreMock{
					ReadFunc: func() (session.Record, bool, error) {
						return session.Record{}, false, fmt.Errorf("%w: bad", session.ErrDiscarded)
					},
					WriteFunc: func(session.Record) error { return nil },
				}
			},
			run:       func(round *sessionRound) { round.Run(context.Background(), "full") },
			wantLines: []string{"previous review session not resumed: unusable record"},
		},
		{
			name: "write failure warns once and the run continues",
			store: func() *mocks.SessionStoreMock {
				return &mocks.SessionStoreMock{
					ReadFunc:  func() (session.Record, bool, error) { return session.Record{}, false, nil },
					WriteFunc: func(session.Record) error { return errDisk },
				}
			},
			run:       func(round *sessionRound) { round.Run(context.Background(), "full") },
			wantLines: []string{"warning: could not save the review session record: disk failure"},
		},
		{
			name: "clear failure after a mismatch warns and the run continues",
			store: func() *mocks.SessionStoreMock {
				return &mocks.SessionStoreMock{
					ReadFunc: func() (session.Record, bool, error) {
						return session.Record{Version: session.Version, SessionID: idA, Phase: status.PhaseTask}, true, nil
					},
					WriteFunc: func(session.Record) error { return nil },
					ClearFunc: func() error { return errDisk },
				}
			},
			run: func(round *sessionRound) { round.Run(context.Background(), "full") },
			wantLines: []string{
				"warning: could not delete the review session record: disk failure",
				"previous review session not resumed: phase changed",
			},
		},
		{
			name: "clear failure in Done warns",
			store: func() *mocks.SessionStoreMock {
				return &mocks.SessionStoreMock{
					ReadFunc:  func() (session.Record, bool, error) { return session.Record{}, false, nil },
					WriteFunc: func(session.Record) error { return nil },
					ClearFunc: func() error { return errDisk },
				}
			},
			run: func(round *sessionRound) {
				round.Run(context.Background(), "full")
				round.Done()
			},
			wantLines: []string{"warning: could not delete the review session record: disk failure"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
			log := newMockLogger("")
			rs := &roundStore{store: tt.store(), step: "first-pass", executor: "claude", command: "claude",
				fingerprint: func() (string, string, error) { return "hash", "branch", nil }}
			round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, log, status.PhaseReview, withRoundStore(rs))
			round.head = func() string { return "head" }

			tt.run(round)

			require.Len(t, *calls, 1, "the run goes on after a store failure")
			assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
			assert.Equal(t, tt.wantLines, logLines(log))
			assertNoSessionID(t, log, idA, idB)
		})
	}
}

func TestSessionRound_LogNameInWarnings(t *testing.T) {
	errDisk := errors.New("disk failure")
	tests := []struct {
		name        string
		opts        []roundOption
		unreadable  bool
		wantLines   []string
		wantWritten status.Phase
	}{
		{
			name: "phase name by default", wantWritten: status.PhasePlan,
			wantLines: []string{"warning: could not save the plan session record: disk failure",
				"warning: could not delete the plan session record: disk failure"},
		},
		{
			name: "log name", opts: []roundOption{withLogName("design")}, wantWritten: status.PhasePlan,
			wantLines: []string{"warning: could not save the design session record: disk failure",
				"warning: could not delete the design session record: disk failure"},
		},
		{
			name: "unreadable state by default", unreadable: true,
			wantLines: []string{"warning: could not delete the plan session record: disk failure",
				"warning: plan session not saved: plan or branch unreadable",
				"warning: could not delete the plan session record: disk failure"},
		},
		{
			name: "unreadable state with a log name", unreadable: true, opts: []roundOption{withLogName("design")},
			wantLines: []string{"warning: could not delete the design session record: disk failure",
				"warning: design session not saved: design or branch unreadable",
				"warning: could not delete the design session record: disk failure"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var written status.Phase
			store := &mocks.SessionStoreMock{
				ReadFunc:  func() (session.Record, bool, error) { return session.Record{}, false, nil },
				WriteFunc: func(rec session.Record) error { written = rec.Phase; return errDisk },
				ClearFunc: func() error { return errDisk },
			}
			rs := &roundStore{store: store, step: "iteration", executor: "claude", command: "claude",
				fingerprint: func() (string, string, error) {
					if tc.unreadable {
						return "", "", errors.New("no branch")
					}
					return "hash", "branch", nil
				}}
			mock, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Output: "done"})
			log := newMockLogger("")
			round := newSessionRound(t.Context(), mock, 0, resumePlanPrompt, log, status.PhasePlan,
				append(tc.opts, withRoundStore(rs))...)
			round.head = func() string { return "head" }

			round.Run(t.Context(), "full")
			round.Done()

			assert.Equal(t, tc.wantLines, logLines(log))
			assert.Equal(t, tc.wantWritten, written, "the record keeps the phase")
		})
	}
}

// branchFunc adapts a function to BranchReader.
type branchFunc func() (string, error)

func (f branchFunc) CurrentBranch() (string, error) { return f() }

func (f branchFunc) MergeBase(string) (string, error) { return "base-1", nil }

// pathFunc adapts a function to Locator, so a test can change the plan path between calls.
type pathFunc func() string

func (f pathFunc) Path() string { return f() }

func TestNewRoundStore_ReturnsNilWithoutItsParts(t *testing.T) {
	branch := branchFunc(func() (string, error) { return "feature", nil })
	tests := []struct {
		name string
		deps *Deps
	}{
		{name: "nil deps", deps: nil},
		{name: "empty deps", deps: &Deps{}},
		{name: "no session store", deps: &Deps{Branch: branch}},
		{name: "no branch reader", deps: &Deps{Sessions: &mocks.SessionStoreMock{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Nil(t, newRoundStore(Config{}, tc.deps, testLocator{}, "first-pass"))
		})
	}
}

func TestNewRoundStore_BuildsIdentityAndFingerprint(t *testing.T) {
	planPath := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(planPath, []byte("# plan\n"), 0o600))
	wantHash := "sha256:" + fmt.Sprintf("%x", sha256.Sum256([]byte("# plan\n")))
	missingPlan := filepath.Join(t.TempDir(), "missing.md")
	errBranch := errors.New("detached")

	tests := []struct {
		name        string
		cfg         Config
		locator     Locator
		branch      func() (string, error)
		wantExec    string
		wantCommand string
		wantPlan    string // planFile of the store
		wantHash    string
		wantBranch  string
		wantErr     string
	}{
		{
			name: "claude without app config", locator: testLocator{path: planPath},
			branch:   func() (string, error) { return "feature", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: planPath, wantHash: wantHash, wantBranch: "feature",
		},
		{
			name: "claude command with wrapper path", cfg: Config{AppConfig: &config.Config{ClaudeCommand: "/opt/bin/Codex-As-Claude.sh"}},
			locator: testLocator{path: planPath}, branch: func() (string, error) { return "feature", nil },
			wantExec: "claude", wantCommand: "codex-as-claude.sh", wantPlan: planPath, wantHash: wantHash, wantBranch: "feature",
		},
		{
			name: "windows command path", cfg: Config{AppConfig: &config.Config{ClaudeCommand: `C:\Tools\Claude.CMD`}},
			locator: testLocator{path: planPath}, branch: func() (string, error) { return "main", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: planPath, wantHash: wantHash, wantBranch: "main",
		},
		{
			name: "empty claude command falls back to the executor name", cfg: Config{AppConfig: &config.Config{}},
			locator: testLocator{path: planPath}, branch: func() (string, error) { return "main", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: planPath, wantHash: wantHash, wantBranch: "main",
		},
		{
			name: "codex uses the codex command", locator: testLocator{path: planPath},
			cfg: Config{AppConfig: &config.Config{
				Executor: config.ExecutorCodex, ClaudeCommand: "claude", CodexCommand: "/usr/local/bin/codex-agrouter.sh",
			}},
			branch:   func() (string, error) { return "feature", nil },
			wantExec: "codex", wantCommand: "codex-agrouter.sh", wantPlan: planPath, wantHash: wantHash, wantBranch: "feature",
		},
		{
			name: "codex without a command", cfg: Config{AppConfig: &config.Config{Executor: config.ExecutorCodex, ClaudeCommand: "claude"}},
			locator: testLocator{path: planPath}, branch: func() (string, error) { return "feature", nil },
			wantExec: "codex", wantCommand: "codex", wantPlan: planPath, wantHash: wantHash, wantBranch: "feature",
		},
		{
			name: "empty plan path gives an empty hash", locator: testLocator{},
			branch:   func() (string, error) { return "feature", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: "", wantHash: "", wantBranch: "feature",
		},
		{
			name: "nil locator gives an empty hash", locator: nil,
			branch:   func() (string, error) { return "feature", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: "", wantHash: "", wantBranch: "feature",
		},
		{
			name: "configured plan that cannot be read is an error", locator: testLocator{path: missingPlan},
			branch:   func() (string, error) { return "feature", nil },
			wantExec: "claude", wantCommand: "claude", wantPlan: missingPlan, wantErr: "read plan file",
		},
		{
			name: "branch read error is an error", locator: testLocator{path: planPath},
			branch:   func() (string, error) { return "", errBranch },
			wantExec: "claude", wantCommand: "claude", wantPlan: planPath, wantErr: "read branch",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &mocks.SessionStoreMock{}
			deps := &Deps{Sessions: store, Branch: branchFunc(tc.branch)}

			rs := newRoundStore(tc.cfg, deps, tc.locator, "loop-post-external")

			require.NotNil(t, rs)
			assert.Same(t, store, rs.store)
			assert.Equal(t, "loop-post-external", rs.step)
			assert.Equal(t, tc.wantExec, rs.executor)
			assert.Equal(t, tc.wantCommand, rs.command)
			assert.Equal(t, tc.wantPlan, rs.planFile)
			hash, branch, err := rs.fingerprint()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Empty(t, hash)
				assert.Empty(t, branch)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantHash, hash)
			assert.Equal(t, tc.wantBranch, branch)
		})
	}
}

func TestNewRoundStore_KeepsBaseRef(t *testing.T) {
	deps := &Deps{Sessions: &mocks.SessionStoreMock{}, Branch: branchFunc(func() (string, error) { return "feature", nil })}
	rs := newRoundStore(Config{BaseRef: "develop"}, deps, testLocator{}, "first-pass")
	require.NotNil(t, rs)
	assert.Equal(t, "develop", rs.baseRef)
}

// baseBranches is a BranchReader whose merge base is scripted.
type baseBranches struct {
	branchFunc
	base func(ref string) (string, error)
}

func (b baseBranches) MergeBase(ref string) (string, error) { return b.base(ref) }

func TestNewRoundStore_BaseCommit(t *testing.T) {
	newStore := func(baseRef string, base func(string) (string, error)) *roundStore {
		deps := &Deps{
			Sessions: &mocks.SessionStoreMock{},
			Branch:   baseBranches{branchFunc: func() (string, error) { return "feature", nil }, base: base},
		}
		rs := newRoundStore(Config{BaseRef: baseRef}, deps, testLocator{}, "first-pass")
		require.NotNil(t, rs)
		return rs
	}

	t.Run("reads the merge base of the base ref", func(t *testing.T) {
		var asked string
		rs := newStore("develop", func(ref string) (string, error) { asked = ref; return "abc123", nil })
		assert.Equal(t, "abc123", rs.base())
		assert.Equal(t, "develop", asked)
	})
	t.Run("no base ref gives no base commit and no read", func(t *testing.T) {
		rs := newStore("", func(string) (string, error) { t.Fatal("must not read"); return "", nil })
		assert.Empty(t, rs.base())
	})
	t.Run("a failed read gives an empty value", func(t *testing.T) {
		rs := newStore("develop", func(string) (string, error) { return "", errors.New("no merge base") })
		assert.Empty(t, rs.base())
	})
}

func TestNewRoundStore_FingerprintReadsAgainOnEveryCall(t *testing.T) {
	dir := t.TempDir()
	planA, planB := filepath.Join(dir, "a.md"), filepath.Join(dir, "b.md")
	require.NoError(t, os.WriteFile(planA, []byte("one"), 0o600))
	require.NoError(t, os.WriteFile(planB, []byte("two"), 0o600))
	current, branch := planA, "feature"
	deps := &Deps{
		Sessions: &mocks.SessionStoreMock{},
		Branch:   branchFunc(func() (string, error) { return branch, nil }),
	}
	rs := newRoundStore(Config{}, deps, pathFunc(func() string { return current }), "first-pass")
	require.NotNil(t, rs)

	hashA, branchA, err := rs.fingerprint()
	require.NoError(t, err)

	// the plan content changes, then the path the locator reports changes, then the branch changes
	require.NoError(t, os.WriteFile(planA, []byte("one edited"), 0o600))
	hashEdited, _, err := rs.fingerprint()
	require.NoError(t, err)
	current = planB
	hashB, _, err := rs.fingerprint()
	require.NoError(t, err)
	branch = "other"
	_, branchOther, err := rs.fingerprint()
	require.NoError(t, err)

	assert.NotEqual(t, hashA, hashEdited)
	assert.NotEqual(t, hashEdited, hashB)
	assert.Equal(t, "feature", branchA)
	assert.Equal(t, "other", branchOther)
}

func TestPlanFileHash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plan.md")
	require.NoError(t, os.WriteFile(path, []byte("abc"), 0o600))

	hash, err := planFileHash(path)
	require.NoError(t, err)
	// sha256("abc")
	assert.Equal(t, "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", hash)

	hash, err = planFileHash("")
	require.NoError(t, err)
	assert.Empty(t, hash)

	_, err = planFileHash(filepath.Join(dir, "missing.md"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestTaskPlanHash(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	hashOf := func(path string) string {
		hash, err := taskPlanHash(path)
		require.NoError(t, err)
		return hash
	}
	open := "# plan\n\n### Task 1: a\n\n- [ ] one\n- [ ] two\n"

	t.Run("equals the hash of the text with every box unchecked", func(t *testing.T) {
		got := hashOf(write("ticked.md", "# plan\n\n### Task 1: a\n\n- [x] one\n- [X] two\n"))
		assert.Equal(t, "sha256:"+fmt.Sprintf("%x", sha256.Sum256([]byte(open))), got)
	})
	t.Run("tick state does not change the hash", func(t *testing.T) {
		want := hashOf(write("open.md", open))
		assert.Equal(t, want, hashOf(write("partial.md", "# plan\n\n### Task 1: a\n\n- [x] one\n- [ ] two\n")))
		assert.Equal(t, want, hashOf(write("done.md", "# plan\n\n### Task 1: a\n\n- [x] one\n- [x] two\n")))
	})
	t.Run("a text edit changes the hash", func(t *testing.T) {
		want := hashOf(write("base.md", open))
		assert.NotEqual(t, want, hashOf(write("edited.md", "# plan\n\n### Task 1: a\n\n- [ ] one\n- [ ] two, changed\n")))
		assert.NotEqual(t, want, hashOf(write("added.md", open+"- [ ] three\n")))
	})
	t.Run("the plan hash helper still hashes raw bytes", func(t *testing.T) {
		raw, err := planFileHash(write("raw.md", "- [x] one\n"))
		require.NoError(t, err)
		task := hashOf(filepath.Join(dir, "raw.md"))
		assert.NotEqual(t, raw, task)
	})
	t.Run("an empty path gives an empty hash and a missing file is an error", func(t *testing.T) {
		assert.Empty(t, hashOf(""))
		_, err := taskPlanHash(filepath.Join(dir, "missing.md"))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, "read plan file")
	})
}

func TestNewRoundStore_TaskIdentity(t *testing.T) {
	dir := t.TempDir()
	planPath := filepath.Join(dir, "plan.md")
	open := "### Task 1: a\n\n- [ ] one\n- [ ] two\n"
	require.NoError(t, os.WriteFile(planPath, []byte(open), 0o600))

	mergeBaseCalls := 0
	deps := &Deps{
		Sessions: &mocks.SessionStoreMock{},
		Branch: baseBranches{
			branchFunc: func() (string, error) { return "feature", nil },
			base:       func(string) (string, error) { mergeBaseCalls++; return "", errors.New("no merge-base") },
		},
	}
	cfg := Config{BaseRef: "develop", AppConfig: &config.Config{ClaudeCommand: "/opt/bin/claude"}}
	task := newRoundStore(cfg, deps, testLocator{path: planPath}, "task-1", withTaskIdentity())
	review := newRoundStore(cfg, deps, testLocator{path: planPath}, "first-pass")
	require.NotNil(t, task)
	require.NotNil(t, review)

	t.Run("ticking a box keeps the hash, editing text changes it", func(t *testing.T) {
		before, branch, err := task.fingerprint()
		require.NoError(t, err)
		assert.Equal(t, "feature", branch)

		require.NoError(t, os.WriteFile(planPath, []byte("### Task 1: a\n\n- [x] one\n- [ ] two\n"), 0o600))
		ticked, _, err := task.fingerprint()
		require.NoError(t, err)
		assert.Equal(t, before, ticked)

		require.NoError(t, os.WriteFile(planPath, []byte("### Task 1: a\n\n- [x] one\n- [ ] two edited\n"), 0o600))
		edited, _, err := task.fingerprint()
		require.NoError(t, err)
		assert.NotEqual(t, before, edited)

		require.NoError(t, os.WriteFile(planPath, []byte(open), 0o600))
	})
	t.Run("the record keeps no base ref and no base commit, and the merge base is never read", func(t *testing.T) {
		assert.Empty(t, task.baseRef)
		assert.Empty(t, task.base())
		assert.Zero(t, mergeBaseCalls)
	})
	t.Run("identity fields other than the plan hash and base are the common ones", func(t *testing.T) {
		assert.Equal(t, "task-1", task.step)
		assert.Equal(t, "claude", task.executor)
		assert.Equal(t, "claude", task.command)
		assert.Equal(t, planPath, task.planFile)
	})
	t.Run("the review default still hashes raw bytes and keeps the base ref", func(t *testing.T) {
		before, _, err := review.fingerprint()
		require.NoError(t, err)
		wantRaw, err := planFileHash(planPath)
		require.NoError(t, err)
		assert.Equal(t, wantRaw, before)

		require.NoError(t, os.WriteFile(planPath, []byte("### Task 1: a\n\n- [x] one\n- [ ] two\n"), 0o600))
		ticked, _, err := review.fingerprint()
		require.NoError(t, err)
		assert.NotEqual(t, before, ticked, "a tick changes the raw hash of the review identity")
		assert.Equal(t, "develop", review.baseRef)
		assert.Empty(t, review.base(), "the failing merge base gives an empty value")
		assert.Equal(t, 1, mergeBaseCalls)

		require.NoError(t, os.WriteFile(planPath, []byte(open), 0o600))
	})
	t.Run("an unreadable plan or branch is an error", func(t *testing.T) {
		missing := newRoundStore(cfg, deps, testLocator{path: filepath.Join(dir, "missing.md")}, "task-1", withTaskIdentity())
		_, _, err := missing.fingerprint()
		require.ErrorContains(t, err, "read plan file")

		noBranch := &Deps{Sessions: &mocks.SessionStoreMock{}, Branch: branchFunc(func() (string, error) { return "", errors.New("detached") })}
		rs := newRoundStore(cfg, noBranch, testLocator{path: planPath}, "task-1", withTaskIdentity())
		_, _, err = rs.fingerprint()
		require.ErrorContains(t, err, "read branch")
	})
	t.Run("a nil store stays nil with the option", func(t *testing.T) {
		assert.Nil(t, newRoundStore(cfg, &Deps{}, testLocator{path: planPath}, "task-1", withTaskIdentity()))
	})
}

// a task session ticks the boxes of its own plan, so a restart must still resume it, and a text edit or an
// unreadable merge base must decide the outcome the same way a review step does, except for the base.
func TestSessionRound_TaskIdentityRestart(t *testing.T) {
	planPath := filepath.Join(t.TempDir(), "plan.md")
	write := func(content string) { require.NoError(t, os.WriteFile(planPath, []byte(content), 0o600)) }
	write("### Task 1: a\n\n- [ ] one\n- [ ] two\n")

	store := session.NewStore(filepath.Join(t.TempDir(), "progress-plan.txt"))
	deps := &Deps{
		Sessions: store,
		Branch: baseBranches{
			branchFunc: func() (string, error) { return "feature", nil },
			base:       func(string) (string, error) { return "", errors.New("no merge-base") },
		},
	}
	// BaseRef is set on purpose: the task identity must ignore it
	cfg := Config{BaseRef: "main"}
	newRound := func(exec Executor, log Logger) *sessionRound {
		rs := newRoundStore(cfg, deps, testLocator{path: planPath}, "task-1", withTaskIdentity())
		round := newSessionRound(context.Background(), exec, 0, "resume task", log, status.PhaseTask, withRoundStore(rs))
		round.head = func() string { return "head-1" }
		return round
	}

	mock, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	newRound(mock, newMockLogger("")).Run(t.Context(), "full")
	rec, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, idA, rec.SessionID)
	assert.Equal(t, "task-1", rec.Step)
	assert.Equal(t, status.PhaseTask, rec.Phase)
	assert.Empty(t, rec.BaseRef)
	assert.Empty(t, rec.BaseCommit)

	t.Run("a tick between the processes still resumes", func(t *testing.T) {
		write("### Task 1: a\n\n- [x] one\n- [ ] two\n")
		mock2, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
		log := newMockLogger("")
		newRound(mock2, log).Run(t.Context(), "full")

		require.Len(t, *calls, 1)
		assert.Equal(t, "resume task", (*calls)[0].prompt)
		assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
		assert.Equal(t, []string{"resuming the interrupted task session of the previous run"}, logLines(log))
		assertNoSessionID(t, log, idA, idB)
	})
	t.Run("a text edit between the processes starts a new session", func(t *testing.T) {
		write("### Task 1: a\n\n- [x] one\n- [ ] two, edited\n")
		mock2, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
		log := newMockLogger("")
		newRound(mock2, log).Run(t.Context(), "full")

		require.Len(t, *calls, 1)
		assert.Equal(t, "full", (*calls)[0].prompt)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
		lines := logLines(log)
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "previous task session not resumed:")
		assertNoSessionID(t, log, idA, idB)
	})
}

// the record of a session keeps the plan hash and branch the session started with. a timeout flag
// rewrite or a resume must not pair the old id with a plan or branch that changed during the session.
func TestSessionRound_RecordKeepsStartFingerprintForSessionLife(t *testing.T) {
	t.Run("timeout flag rewrite", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
		round := w.round(mock, newMockLogger(""), nil)
		round.Run(t.Context(), "full")

		w.plan, w.branch = "sha256:plan-2", "other" // changed while the session ran
		round.noteTimedOut()

		rec := w.record(t)
		assert.True(t, rec.TimedOut)
		assert.Equal(t, "sha256:plan-1", rec.PlanHash)
		assert.Equal(t, "feature", rec.Branch)

		// a restart sees the changed plan and starts fresh
		mock2, calls2 := scriptedSessions(t, true, []string{idB}, executor.Result{})
		w.round(mock2, newMockLogger(""), nil).Run(t.Context(), "full")
		require.Len(t, *calls2, 1)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls2)[0].spec)
	})

	t.Run("resume start report", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")}, executor.Result{})
		round := w.round(mock, newMockLogger(""), nil)
		round.Run(t.Context(), "full")

		w.plan, w.branch = "sha256:plan-2", "other"
		round.Run(t.Context(), "full") // resume

		rec := w.record(t)
		assert.Equal(t, idA, rec.SessionID)
		assert.Equal(t, "sha256:plan-1", rec.PlanHash)
		assert.Equal(t, "feature", rec.Branch)
	})

	t.Run("restored session keeps the matched values", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Error: errors.New("signal: killed")})
		round := w.round(mock, newMockLogger(""), nil)
		round.Run(t.Context(), "full") // resumes idA from the record

		w.plan = "sha256:plan-2"
		round.noteTimedOut()
		assert.Equal(t, "sha256:plan-1", w.record(t).PlanHash)
	})
}

// a rate-limit retry that drops the old session (HEAD unreadable) must delete the old record before
// the replacement starts, because a codex replacement can fail before it reports any id.
func TestSessionRound_LimitRetryDropClearsOldRecord(t *testing.T) {
	w := newRoundWorld(t)
	mock, calls := scriptedSessions(t, true, []string{idA, ""},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}},
		executor.Result{Error: errors.New("exit status 1")}) // the replacement reports no id
	round := w.round(mock, newMockLogger(""), nil)

	round.Run(t.Context(), "full")
	require.Equal(t, idA, w.record(t).SessionID)
	w.head = "" // HEAD cannot be read during the retry, so the old session is dropped
	round.Run(t.Context(), "full")

	require.Len(t, *calls, 2)
	assert.False(t, (*calls)[1].spec.Resume)
	w.noRecord(t)
}

func TestTextHash(t *testing.T) {
	assert.Equal(t, "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", textHash([]byte("abc")))
	assert.Equal(t, "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", textHash(nil))

	// the plan file hash and the description hash share the form, so equal text gives an equal hash
	path := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(path, []byte("add caching"), 0o600))
	fileHash, err := planFileHash(path)
	require.NoError(t, err)
	assert.Equal(t, textHash([]byte("add caching")), fileHash)
}

// optionWorld builds stores with newRoundStore on a real record file, so the store options decide
// what a restarted process matches.
type optionWorld struct {
	store  *session.Store
	branch string
	head   string
	bases  map[string]string // merge base of each ref; a ref that is not here cannot be read
	asked  []string          // refs passed to MergeBase, in order
}

func newOptionWorld(t *testing.T) *optionWorld {
	t.Helper()
	return &optionWorld{
		store: session.NewStore(filepath.Join(t.TempDir(), "progress-plan.txt")), branch: "feature", head: "head-1",
		bases: map[string]string{"master": "base-m", "develop": "base-d", "origin/develop": "base-od", "origin/main": "base-om"},
	}
}

func (w *optionWorld) deps() *Deps {
	return &Deps{Sessions: w.store, Branch: baseBranches{
		branchFunc: func() (string, error) { return w.branch, nil },
		base: func(ref string) (string, error) {
			w.asked = append(w.asked, ref)
			if base, ok := w.bases[ref]; ok {
				return base, nil
			}
			return "", errors.New("unknown revision")
		},
	}}
}

// roundSetup is the config and the store options of one simulated process.
type roundSetup struct {
	cfg  Config
	opts []storeOption
}

// round builds a persistent finalize round on the world with the setup's store.
func (w *optionWorld) round(s roundSetup, exec Executor, log Logger) *sessionRound {
	round := newSessionRound(context.Background(), exec, 0, resumeFinalizePrompt, log, status.PhaseFinalize,
		withRoundStore(newRoundStore(s.cfg, w.deps(), nil, stepFinalize, s.opts...)))
	round.head = func() string { return w.head }
	return round
}

func TestNewRoundStore_Options(t *testing.T) {
	planPath := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(planPath, []byte("# plan\n"), 0o600))
	planHash := textHash([]byte("# plan\n"))
	appCfg := &config.Config{ClaudeCommand: "claude", CodexCommand: "/usr/local/bin/codex-agrouter.sh"}

	tests := []struct {
		name        string
		cfg         Config
		opts        []storeOption
		wantExec    string
		wantCommand string
		wantHash    string
		wantBaseRef string
		wantBase    string
		wantAsked   []string
	}{
		{
			name: "defaults", cfg: Config{BaseRef: "develop", AppConfig: appCfg},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "develop", wantBase: "base-d",
			wantAsked: []string{"develop"},
		},
		{
			name: "codex executor and command", cfg: Config{BaseRef: "develop", AppConfig: appCfg},
			opts:     []storeOption{withCodexExecutor()},
			wantExec: "codex", wantCommand: "codex-agrouter.sh", wantHash: planHash, wantBaseRef: "develop", wantBase: "base-d",
			wantAsked: []string{"develop"},
		},
		{
			name:     "codex executor without a command uses the executor name",
			cfg:      Config{BaseRef: "develop", AppConfig: &config.Config{ClaudeCommand: "claude"}},
			opts:     []storeOption{withCodexExecutor()},
			wantExec: "codex", wantCommand: "codex", wantHash: planHash, wantBaseRef: "develop", wantBase: "base-d",
			wantAsked: []string{"develop"},
		},
		{
			name: "description hash replaces the plan file hash", cfg: Config{BaseRef: "develop", AppConfig: appCfg},
			opts:     []storeOption{withDescriptionHash("add caching")},
			wantExec: "claude", wantCommand: "claude", wantHash: textHash([]byte("add caching")), wantBaseRef: "develop",
			wantBase: "base-d", wantAsked: []string{"develop"},
		},
		{
			name: "no base ref reads no merge base", cfg: Config{BaseRef: "master", AppConfig: appCfg},
			opts:     []storeOption{withoutBaseRef()},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "", wantBase: "",
		},
		{
			name: "origin base ref keeps origin/<ref> and its merge base", cfg: Config{BaseRef: "develop", AppConfig: appCfg},
			opts:     []storeOption{withOriginBaseRef()},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "origin/develop", wantBase: "base-od",
			wantAsked: []string{"origin/develop"},
		},
		{
			name: "origin base ref keeps one prefix for a detected origin/<ref>", cfg: Config{BaseRef: "origin/develop", AppConfig: appCfg},
			opts:     []storeOption{withOriginBaseRef()},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "origin/develop", wantBase: "base-od",
			wantAsked: []string{"origin/develop"},
		},
		{
			name: "origin base ref without a base ref", cfg: Config{AppConfig: appCfg},
			opts:     []storeOption{withOriginBaseRef()},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "", wantBase: "",
		},
		{
			name: "no base ref wins over the origin base ref", cfg: Config{BaseRef: "develop", AppConfig: appCfg},
			opts:     []storeOption{withoutBaseRef(), withOriginBaseRef()},
			wantExec: "claude", wantCommand: "claude", wantHash: planHash, wantBaseRef: "", wantBase: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newOptionWorld(t)
			rs := newRoundStore(tt.cfg, w.deps(), testLocator{path: planPath}, stepFinalize, tt.opts...)
			require.NotNil(t, rs)

			assert.Equal(t, stepFinalize, rs.step)
			assert.Equal(t, tt.wantExec, rs.executor)
			assert.Equal(t, tt.wantCommand, rs.command)
			assert.Equal(t, planPath, rs.planFile)
			assert.Equal(t, tt.wantBaseRef, rs.baseRef)
			assert.Equal(t, tt.wantBase, rs.base())
			assert.Equal(t, tt.wantAsked, w.asked)
			hash, branch, err := rs.fingerprint()
			require.NoError(t, err)
			assert.Equal(t, tt.wantHash, hash)
			assert.Equal(t, "feature", branch)
		})
	}
}

// the store options change what a restarted process compares, so each one is checked on a real record.
func TestNewRoundStore_OptionsDecideRestartMatch(t *testing.T) {
	noBase := roundSetup{cfg: Config{BaseRef: "trunk"}, opts: []storeOption{withoutBaseRef()}}
	rebase := func(ref string) roundSetup {
		return roundSetup{cfg: Config{BaseRef: ref}, opts: []storeOption{withOriginBaseRef()}}
	}
	described := func(text string) roundSetup {
		return roundSetup{opts: []storeOption{withDescriptionHash(text), withoutBaseRef()}}
	}
	codexStep := roundSetup{cfg: Config{BaseRef: "develop"}, opts: []storeOption{withCodexExecutor()}}

	tests := []struct {
		name       string
		first      roundSetup
		change     func(w *optionWorld) // runs between the two processes, nil for none
		second     roundSetup
		wantFirst  func(t *testing.T, rec session.Record) // checks the record of the first process, nil for none
		wantReason string                                 // reason of the log line when the restart starts fresh, "" to resume
	}{
		{
			name: "no base ref matches without a merge base", first: noBase, second: noBase,
			wantFirst: func(t *testing.T, rec session.Record) {
				t.Helper()
				assert.Empty(t, rec.BaseRef)
				assert.Empty(t, rec.BaseCommit)
			},
		},
		{
			name: "without the option an unreadable merge base never matches", first: roundSetup{cfg: Config{BaseRef: "trunk"}},
			second: roundSetup{cfg: Config{BaseRef: "trunk"}}, wantReason: "base commit unknown",
		},
		{
			name: "same description resumes", first: described("add caching"), second: described("add caching"),
			wantFirst: func(t *testing.T, rec session.Record) {
				t.Helper()
				assert.Equal(t, textHash([]byte("add caching")), rec.PlanHash)
			},
		},
		{
			name: "changed description starts fresh", first: described("add caching"), second: described("add logging"),
			wantReason: "plan changed",
		},
		{
			name: "same rebase target resumes", first: rebase("develop"), second: rebase("develop"),
			wantFirst: func(t *testing.T, rec session.Record) {
				t.Helper()
				assert.Equal(t, "origin/develop", rec.BaseRef)
				assert.Equal(t, "base-od", rec.BaseCommit)
			},
		},
		{
			name: "changed base ref starts fresh", first: rebase("develop"), second: rebase("main"),
			wantReason: "base ref changed",
		},
		{
			name: "moved rebase target starts fresh", first: rebase("develop"), second: rebase("develop"),
			change:     func(w *optionWorld) { w.bases["origin/develop"] = "base-od-2" },
			wantReason: "base commit changed",
		},
		{
			name: "unreadable rebase target starts fresh", first: rebase("develop"), second: rebase("develop"),
			change:     func(w *optionWorld) { delete(w.bases, "origin/develop") },
			wantReason: "base commit changed",
		},
		{
			name: "same executor override resumes", first: codexStep, second: codexStep,
			wantFirst: func(t *testing.T, rec session.Record) {
				t.Helper()
				assert.Equal(t, "codex", rec.Executor)
				assert.Equal(t, "codex", rec.Command)
			},
		},
		{
			name: "phase executor in place of the override starts fresh", first: codexStep,
			second: roundSetup{cfg: Config{BaseRef: "develop"}}, wantReason: "executor changed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newOptionWorld(t)
			first, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
			w.round(tt.first, first, newMockLogger("")).Run(t.Context(), "full")
			rec, ok, err := w.store.Read()
			require.NoError(t, err)
			require.True(t, ok, "the first process leaves its record")
			if tt.wantFirst != nil {
				tt.wantFirst(t, rec)
			}
			if tt.change != nil {
				tt.change(w)
			}

			second, calls := scriptedSessions(t, true, []string{idB}, executor.Result{})
			log := newMockLogger("")
			w.round(tt.second, second, log).Run(t.Context(), "full")

			require.Len(t, *calls, 1)
			if tt.wantReason == "" {
				assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
				assert.Equal(t, resumeFinalizePrompt, (*calls)[0].prompt)
				assert.Equal(t, []string{"resuming the interrupted finalize session of the previous run"}, logLines(log))
				return
			}
			assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
			assert.Equal(t, "full", (*calls)[0].prompt)
			assert.Equal(t, []string{"previous finalize session not resumed: " + tt.wantReason}, logLines(log))
		})
	}
}

func TestRoundStore_HoldsStep(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, w *roundWorld)
		want     bool
		wantGone bool // the store deletes the file, as it does for every unusable record
	}{
		{name: "no record", setup: func(*testing.T, *roundWorld) {}, want: false},
		{name: "record of this step", setup: func(t *testing.T, w *roundWorld) { t.Helper(); w.interrupted(t) }, want: true},
		{name: "record of another step", setup: func(t *testing.T, w *roundWorld) { t.Helper(); w.interruptedAt(t, stepLoop) }},
		{name: "corrupt record", wantGone: true, setup: func(t *testing.T, w *roundWorld) {
			t.Helper()
			require.NoError(t, os.WriteFile(w.store.Path(), []byte("{not json"), 0o600))
		}},
		{name: "record that does not match the state", want: true, setup: func(t *testing.T, w *roundWorld) {
			t.Helper()
			w.interrupted(t)
			w.head = "head-2" // holdsStep looks at the step only, restore judges the rest
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRoundWorld(t)
			tt.setup(t, w)
			before, beforeErr := os.ReadFile(w.store.Path())

			assert.Equal(t, tt.want, w.roundStore().holdsStep())

			after, afterErr := os.ReadFile(w.store.Path())
			if tt.wantGone {
				require.NoError(t, beforeErr)
				require.ErrorIs(t, afterErr, os.ErrNotExist)
				return
			}
			assert.Equal(t, beforeErr == nil, afterErr == nil, "holdsStep deletes no readable record")
			assert.Equal(t, before, after, "holdsStep changes no record")
		})
	}

	t.Run("read failure", func(t *testing.T) {
		store := &mocks.SessionStoreMock{ReadFunc: func() (session.Record, bool, error) {
			return session.Record{}, false, errors.New("disk failure")
		}}
		rs := &roundStore{store: store, step: "first-pass"}
		assert.False(t, rs.holdsStep())
		assert.Empty(t, store.ClearCalls())
	})
}

func TestSessionRound_Pending(t *testing.T) {
	t.Run("matching record of this step", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
		log := newMockLogger("")
		round := w.round(mock, log, nil)

		assert.True(t, round.Pending())
		assert.True(t, round.Pending(), "a second call reports the same session")
		round.Run(t.Context(), "full")

		require.Len(t, *calls, 1)
		assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
		assert.Empty(t, mock.NewSessionIDCalls())
		assert.Equal(t, []string{"resuming the interrupted review session of the previous run"}, logLines(log))
	})

	t.Run("record of another step is left alone", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interruptedAt(t, stepLoop)
		mock, calls := scriptedSessions(t, true, []string{idB})
		log := newMockLogger("")

		assert.False(t, w.round(mock, log, nil).Pending())

		assert.Empty(t, *calls)
		assert.Empty(t, logLines(log))
		rec := w.record(t)
		assert.Equal(t, stepLoop, rec.Step, "the record of the other step stays")
		assert.Equal(t, idA, rec.SessionID)
	})

	t.Run("mismatching record of this step is deleted", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		w.head = "head-2"
		mock, calls := scriptedSessions(t, true, []string{idB})
		log := newMockLogger("")

		assert.False(t, w.round(mock, log, nil).Pending())

		assert.Empty(t, *calls)
		assert.Equal(t, []string{"previous review session not resumed: HEAD changed"}, logLines(log))
		w.noRecord(t)
	})

	t.Run("corrupt record", func(t *testing.T) {
		w := newRoundWorld(t)
		require.NoError(t, os.WriteFile(w.store.Path(), []byte("{not json"), 0o600))
		mock, calls := scriptedSessions(t, true, []string{idB})

		assert.False(t, w.round(mock, newMockLogger(""), nil).Pending())

		assert.Empty(t, *calls)
		w.noRecord(t)
	})

	t.Run("no record", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, _ := scriptedSessions(t, true, []string{idB})
		log := newMockLogger("")
		assert.False(t, w.round(mock, log, nil).Pending())
		assert.Empty(t, logLines(log))
	})

	t.Run("round that does not persist", func(t *testing.T) {
		store := &mocks.SessionStoreMock{}
		mock, _ := scriptedSessions(t, false, nil)
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview,
			withRoundStore(&roundStore{store: store, step: "first-pass"}))
		round.head = func() string { return "head" }
		assert.False(t, round.Pending())
		assert.Empty(t, store.ReadCalls())

		noStore, _ := scriptedSessions(t, true, nil)
		assert.False(t, newSessionRound(t.Context(), noStore, 0, resumeReviewPrompt, nil, status.PhaseReview).Pending())
	})
}

func TestSessionRound_ResumeOnly(t *testing.T) {
	resumeOnly := func(r *sessionRound) { withResumeOnly()(r) }

	t.Run("resumes the restored session", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
		round := w.round(mock, newMockLogger(""), resumeOnly)

		require.True(t, round.Pending())
		got := round.Run(t.Context(), "")

		require.NoError(t, got.Error)
		assert.Equal(t, "done", got.Output)
		require.Len(t, *calls, 1)
		assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
		assert.Equal(t, resumeReviewPrompt, (*calls)[0].prompt)
		assert.Empty(t, mock.NewSessionIDCalls())
		assert.Equal(t, idA, w.record(t).SessionID)
	})

	t.Run("refused resume starts no session", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, calls := scriptedSessions(t, true, []string{idB},
			executor.Result{DiagnosticText: "No conversation found with session ID: " + idA, Error: errors.New("exit status 1")})
		log := newMockLogger("")
		round := w.round(mock, log, resumeOnly)

		require.True(t, round.Pending())
		got := round.Run(t.Context(), "")

		require.ErrorIs(t, got.Error, errSessionLost)
		assert.False(t, got.Fallback)
		require.Len(t, *calls, 1, "no new session may start")
		assert.Empty(t, mock.NewSessionIDCalls())
		w.noRecord(t)
		assert.Equal(t, []string{
			"resuming the interrupted review session of the previous run",
			"previous review session no longer exists",
		}, logLines(log))
		assertNoSessionID(t, log, idA, idB)

		// the round forgot the session, so another call starts nothing either
		again := round.Run(t.Context(), "")
		require.ErrorIs(t, again.Error, errSessionLost)
		assert.Len(t, *calls, 1)
	})

	t.Run("HEAD moved during a rate-limit wait", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, calls := scriptedSessions(t, true, []string{idB},
			executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}})
		log := newMockLogger("")
		round := w.round(mock, log, resumeOnly)

		require.True(t, round.Pending())
		first := round.Run(t.Context(), "")
		require.Error(t, first.Error)
		require.NotErrorIs(t, first.Error, errSessionLost)
		w.head = "head-2" // a commit landed while the policy waited out the limit
		got := round.Run(t.Context(), "")

		require.ErrorIs(t, got.Error, errSessionLost)
		require.Len(t, *calls, 1, "no new session may start")
		assert.Empty(t, mock.NewSessionIDCalls())
		w.noRecord(t)
		assert.Equal(t, []string{
			"resuming the interrupted review session of the previous run",
			"previous review session not resumed: HEAD changed",
		}, logLines(log))
	})

	t.Run("same HEAD after a rate-limit wait resumes again", func(t *testing.T) {
		w := newRoundWorld(t)
		w.interrupted(t)
		mock, calls := scriptedSessions(t, true, []string{idB},
			executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}}, executor.Result{Output: "done"})
		round := w.round(mock, newMockLogger(""), resumeOnly)

		require.True(t, round.Pending())
		round.Run(t.Context(), "")
		got := round.Run(t.Context(), "")

		require.NoError(t, got.Error)
		require.Len(t, *calls, 2)
		assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[1].spec)
		assert.Empty(t, mock.NewSessionIDCalls())
	})

	t.Run("no session to resume", func(t *testing.T) {
		w := newRoundWorld(t)
		mock, calls := scriptedSessions(t, true, []string{idB})
		log := newMockLogger("")

		got := w.round(mock, log, resumeOnly).Run(t.Context(), "")

		require.ErrorIs(t, got.Error, errSessionLost)
		assert.Empty(t, *calls)
		assert.Empty(t, mock.NewSessionIDCalls())
		assert.Equal(t, []string{"previous review session not resumed: session id unknown"}, logLines(log))
		w.noRecord(t)
	})

	t.Run("executor that cannot resume", func(t *testing.T) {
		mock, calls := scriptedSessions(t, false, nil)
		round := newSessionRound(t.Context(), mock, 0, resumeReviewPrompt, nil, status.PhaseReview, withResumeOnly())

		got := round.Run(t.Context(), "")

		require.ErrorIs(t, got.Error, errSessionLost)
		assert.Empty(t, *calls)
		assert.Empty(t, mock.RunCalls())
	})
}
