package phase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/status"
)

const testHeadA = "aaaa00000000000000000000000000000000aaaa"
const testHeadB = "bbbb00000000000000000000000000000000bbbb"

type reviewPhaseTestOpts struct {
	cfg  Config
	exec Executor
	log  *mockLogger
}

func reviewPhaseFromRunner(t *testing.T, opts reviewPhaseTestOpts) (*reviewPhase, *mockLogger) {
	t.Helper()
	if opts.cfg.AppConfig == nil {
		opts.cfg.AppConfig = testAppConfig(t)
	}
	if opts.log == nil {
		opts.log = newMockLogger("progress.txt")
	}
	if opts.exec == nil {
		opts.exec = newTaskPhaseMockExecutor(nil)
	}
	r := newTestRunner(testRunnerOpts{cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.exec, Review: opts.exec}, holder: &status.PhaseHolder{}})
	phase, ok := r.phases.review.(*reviewPhase)
	require.True(t, ok)
	return phase, opts.log
}

func TestNewReviewPhase_KeepsDepsAndLocator(t *testing.T) {
	deps := &Deps{}
	locator := testLocator{path: "docs/plans/p.md"}

	p := NewReviewPhase(ReviewPhaseOpts{Deps: deps, Locator: locator})

	assert.Same(t, deps, p.deps)
	assert.Equal(t, locator, p.locator)

	// the deps are late bound: a setter that runs after construction reaches the phase
	deps.Sessions = &mocks.SessionStoreMock{}
	deps.Branch = branchFunc(func() (string, error) { return "feature", nil })
	assert.NotNil(t, newRoundStore(p.cfg, p.deps, p.locator, "first-pass"))
}

func TestReviewPhase_First_FailedSignal(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "error", Signal: status.Failed}})
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})

	err := phase.First(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
}

func TestReviewPhase_First_PatternMatchError(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: &executor.PatternMatchError{Pattern: "limit", HelpCmd: "usage"}}})
	phase, log := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})

	err := phase.First(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit")
	assertLogContains(t, log, "detected")
}

func TestReviewPhase_Loop_PatternMatchError(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: &executor.PatternMatchError{Pattern: "boom", HelpCmd: "usage"}}})
	phase, log := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})

	err := phase.Loop(t.Context(), "")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	assertLogContains(t, log, "detected")
}

func TestWrapExecutorError(t *testing.T) {
	t.Run("nil error returns nil", func(t *testing.T) {
		assert.NoError(t, wrapExecutorError(newScriptedTestPolicy(newMockLogger("")), nil, "claude"))
	})

	t.Run("pattern match wraps as pattern handling", func(t *testing.T) {
		policy := newScriptedTestPolicy(newMockLogger(""))
		patternErr := &executor.PatternMatchError{Pattern: "rate limit", HelpCmd: "usage"}
		err := wrapExecutorError(policy, patternErr, "codex")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "codex pattern handling:")
		assert.Contains(t, err.Error(), "rate limit")
	})

	t.Run("plain error wraps as execution", func(t *testing.T) {
		err := wrapExecutorError(newScriptedTestPolicy(newMockLogger("")), errors.New("boom"), "claude")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "claude execution:")
		assert.Contains(t, err.Error(), "boom")
	})
}

func TestReviewPhase_Loop_NoCommitExit(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "looked at code, nothing to fix"}})
	phase, log := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})
	phase.git.deps.Git = &gitCheckerMock{
		HeadHashFunc:        func() (string, error) { return "abc123def456abc123def456abc123def456abcd", nil },
		DiffFingerprintFunc: func() (string, error) { return "unchanged-diff", nil },
	}

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertLogContains(t, log, "no changes detected")
}

func TestReviewPhase_Loop_CommitDetectedContinues(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "fixed issues"}, {Output: "review done", Signal: status.ReviewDone}})
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})
	hashes := []string{
		"aaaa00000000000000000000000000000000aaaa",
		"bbbb00000000000000000000000000000000bbbb",
		"bbbb00000000000000000000000000000000bbbb",
	}
	idx := 0
	gitMock := &gitCheckerMock{HeadHashFunc: func() (string, error) {
		require.Less(t, idx, len(hashes), "unexpected extra HeadHash call #%d", idx)
		hash := hashes[idx]
		idx++
		return hash, nil
	}}
	phase.git.deps.Git = gitMock

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assert.Len(t, gitMock.HeadHashCalls(), 3)
}

func TestReviewPhase_Loop_GitCheckerNilSkipsNoCommitCheck(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "looking"}, {Output: "looking"}, {Output: "looking"}})
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 30}, exec: exec})

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 3)
}

func TestReviewPhase_Loop_GitCheckerErrorSkipsNoCommitCheck(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "looking"}, {Output: "looking"}, {Output: "looking"}})
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 30}, exec: exec})
	phase.git.deps.Git = &gitCheckerMock{
		HeadHashFunc:        func() (string, error) { return "", errors.New("git HEAD error") },
		DiffFingerprintFunc: func() (string, error) { return "", errors.New("git diff error") },
	}

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 3)
}

func TestReviewPhase_First_TimeoutWarningStillLogged(t *testing.T) {
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor(nil)
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec, log: log})
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true})

	err := phase.First(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertLogContains(t, log, "session timed out")
}

func TestReviewPhase_FirstOutcome_Completed(t *testing.T) {
	tests := []struct {
		name          string
		result        ExecutionResult
		wantCompleted bool
	}{
		{name: "review done signal", result: ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}}, wantCompleted: true},
		{name: "no signal after fixes is a finish", result: ExecutionResult{Result: executor.Result{Output: "fixed"}}, wantCompleted: true},
		{name: "claude session timeout continues unfinished", result: ExecutionResult{TimedOut: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			log := newMockLogger("progress.txt")
			phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, log: log})
			phase.policy = newScriptedTestPolicy(log, tc.result)

			completed, err := phase.FirstOutcome(t.Context())

			require.NoError(t, err)
			assert.Equal(t, tc.wantCompleted, completed)
		})
	}

	t.Run("error is not completed", func(t *testing.T) {
		exec := newTaskPhaseMockExecutor([]executor.Result{{Signal: status.Failed}})
		phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec})

		completed, err := phase.FirstOutcome(t.Context())

		require.Error(t, err)
		assert.False(t, completed)
	})
}

func TestReviewPhase_Loop_TimeoutContinues(t *testing.T) {
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor(nil)
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec, log: log})
	policy := newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "review done", Signal: status.ReviewDone}},
	)
	phase.policy = policy

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assertLogContains(t, log, "retrying review iteration")
	assert.Equal(t, []time.Duration{retryBackoff}, policy.sleepCalls, "timeout retry waits the backoff once")
}

func TestReviewPhase_First_CodexTimeoutSurfacesAsError(t *testing.T) {
	exec := newTaskPhaseMockExecutor(nil)
	appCfg := testAppConfig(t)
	appCfg.Executor = config.ExecutorCodex
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50, AppConfig: appCfg}, exec: exec})
	phase.policy = newScriptedTestPolicy(newMockLogger(""), ExecutionResult{Result: executor.Result{Output: "partial output"}, TimedOut: true})

	err := phase.First(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "first review pass timed out")
}

func TestReviewPhase_Loop_DoneSignalStopsBeforeTimeoutHandling(t *testing.T) {
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor(nil)
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec, log: log})
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}, TimedOut: true})

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertLogNotContains(t, log, "retrying review iteration")
}

func assertLogContains(t *testing.T, log *mockLogger, text string) {
	t.Helper()
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, text) {
			return
		}
	}
	assert.Failf(t, "missing log", "expected log containing %q", text)
}

func assertLogNotContains(t *testing.T, log *mockLogger, text string) {
	t.Helper()
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, text) {
			assert.Failf(t, "unexpected log", "did not expect log containing %q", text)
		}
	}
}

// waitRetryPolicy simulates the wait retry of the real retry policy: Run calls run attempts
// times inside one Policy.Run call and returns the last result.
type waitRetryPolicy struct {
	*testPolicy
	attempts int
}

func (p *waitRetryPolicy) Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt, _ string) ExecutionResult {
	var res executor.Result
	for range p.attempts {
		res = run(ctx, prompt)
	}
	return ExecutionResult{Result: res}
}

// waitStep is one Policy.Run call of stepPolicy: attempts runs inside the call, then the result
// carries timedOut.
type waitStep struct {
	attempts int
	timedOut bool
}

// stepPolicy is a waitRetryPolicy whose attempts and timeout verdict differ per Policy.Run call.
type stepPolicy struct {
	*testPolicy
	steps []waitStep
	idx   int
}

func (p *stepPolicy) Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt, _ string) ExecutionResult {
	step := p.steps[p.idx]
	p.idx++
	var res executor.Result
	for range step.attempts {
		res = run(ctx, prompt)
	}
	return ExecutionResult{Result: res, TimedOut: step.timedOut}
}

// headSequence returns a GitChecker whose HeadHash walks the given hashes and then repeats the last one.
func headSequence(hashes ...string) *gitCheckerMock {
	idx := 0
	return &gitCheckerMock{HeadHashFunc: func() (string, error) {
		hash := hashes[min(idx, len(hashes)-1)]
		idx++
		return hash, nil
	}}
}

func TestReviewPhase_First_WaitRetryResumesSession(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1"},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}},
		executor.Result{Output: "done", Signal: status.ReviewDone})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	phase.git.deps.Git = headSequence(testHeadA)
	phase.policy = &waitRetryPolicy{testPolicy: newScriptedTestPolicy(log), attempts: 2}

	err := phase.First(t.Context())

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, "first review prompt", (*calls)[0].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[1].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-1", Resume: true}, (*calls)[1].spec)
}

func TestReviewPhase_First_WaitRetryNewSessionWhenHeadMoved(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}},
		executor.Result{Output: "done", Signal: status.ReviewDone})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	// first read: HEAD when the limited attempt returned, second read: HEAD after the wait
	phase.git.deps.Git = headSequence(testHeadA, testHeadB)
	phase.policy = &waitRetryPolicy{testPolicy: newScriptedTestPolicy(log), attempts: 2}

	err := phase.First(t.Context())

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, "first review prompt", (*calls)[1].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[1].spec)
}

func TestReviewPhase_Loop_WaitRetryResumesSession(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1"},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}},
		executor.Result{Output: "done", Signal: status.ReviewDone})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	phase.git.deps.Git = headSequence(testHeadA)
	phase.policy = &waitRetryPolicy{testPolicy: newScriptedTestPolicy(log), attempts: 2}

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, "second review prompt", (*calls)[0].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, resumeReviewPrompt, (*calls)[1].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-1", Resume: true}, (*calls)[1].spec)
}

func TestReviewPhase_Loop_WaitRetryReplacementSessionIsResumedAfterTimeout(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}},
		executor.Result{},
		executor.Result{Signal: status.ReviewDone})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	// round start A, A after the limited attempt, B after the wait (replacement session starts at B),
	// B after the timeout, B when the retry iteration starts
	phase.git.deps.Git = headSequence(testHeadA, testHeadA, testHeadB)
	phase.policy = &stepPolicy{testPolicy: newScriptedTestPolicy(log), steps: []waitStep{{attempts: 2, timedOut: true}, {attempts: 1}}}

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	require.Len(t, *calls, 3)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[1].spec, "moved HEAD during the wait starts a new session")
	assert.Equal(t, executor.SessionSpec{ID: "id-2", Resume: true}, (*calls)[2].spec, "the timed-out replacement session is resumed")
	assert.Equal(t, resumeReviewPrompt, (*calls)[2].prompt)
}

func TestReviewPhase_Loop_TimeoutResumesOnceThenNewSession(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"},
		executor.Result{}, executor.Result{}, executor.Result{}, executor.Result{Signal: status.ReviewDone})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	phase.git.deps.Git = headSequence(testHeadA) // HEAD never moves
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true}, ExecutionResult{TimedOut: true}, ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	require.Len(t, *calls, 4)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec, "first try starts a session")
	assert.Equal(t, "second review prompt", (*calls)[0].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-1", Resume: true}, (*calls)[1].spec, "first timeout is resumed")
	assert.Equal(t, resumeReviewPrompt, (*calls)[1].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[2].spec, "second timeout in the session starts a new one")
	assert.Equal(t, "second review prompt", (*calls)[2].prompt)
	assert.Equal(t, executor.SessionSpec{ID: "id-2", Resume: true}, (*calls)[3].spec)
}

func TestReviewPhase_Loop_TimeoutWithMovedHeadDoesNotResume(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, executor.Result{})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	// round start A, after the timeout B (the round ended with a commit), next round start B
	phase.git.deps.Git = headSequence(testHeadA, testHeadB, testHeadB)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[1].spec, "moved HEAD starts a new session")
	assert.Equal(t, "second review prompt", (*calls)[1].prompt)
}

func TestReviewPhase_Loop_HeadMovedDuringBackoffDoesNotResume(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, executor.Result{})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	// round start A, still A right after the timeout, B when the retry iteration starts
	phase.git.deps.Git = headSequence(testHeadA, testHeadA, testHeadB)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	err := phase.Loop(t.Context(), "")

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, executor.SessionSpec{ID: "id-1"}, (*calls)[0].spec)
	assert.Equal(t, executor.SessionSpec{ID: "id-2"}, (*calls)[1].spec, "head moved during the backoff starts a new session")
	assert.Equal(t, "second review prompt", (*calls)[1].prompt)
}

func TestReviewPhase_Loop_TimeoutWithUnknownHeadDoesNotResume(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, executor.Result{})
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions, log: log})
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	err := phase.Loop(t.Context(), "") // no git checker: HEAD is unknown

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.False(t, (*calls)[1].spec.Resume)
	assert.Equal(t, "id-2", (*calls)[1].spec.ID)
}

func TestReviewPhase_SessionIDsNotReusedAcrossIterationsOrLoops(t *testing.T) {
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2", "id-3"},
		executor.Result{Output: "fixed issues"},
		executor.Result{Signal: status.ReviewDone},
		executor.Result{Signal: status.ReviewDone})
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: sessions})
	phase.git.deps.Git = headSequence(testHeadA, testHeadB, testHeadB, testHeadB)

	require.NoError(t, phase.Loop(t.Context(), ""))
	require.NoError(t, phase.Loop(t.Context(), ""))

	require.Len(t, *calls, 3)
	for i, want := range []string{"id-1", "id-2", "id-3"} {
		assert.Equal(t, executor.SessionSpec{ID: want}, (*calls)[i].spec)
		assert.Equal(t, "second review prompt", (*calls)[i].prompt)
	}
}

func TestReviewPhase_WrapperExecutorAlwaysGetsFullPrompt(t *testing.T) {
	var prompts []string
	exec := &fakeExecutor{run: func(_ context.Context, prompt string) executor.Result {
		prompts = append(prompts, prompt)
		return executor.Result{}
	}}
	log := newMockLogger("progress.txt")
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50}, exec: exec, log: log})
	phase.git.deps.Git = headSequence(testHeadA)
	phase.policy = &waitRetryPolicy{testPolicy: newScriptedTestPolicy(log), attempts: 2}

	require.NoError(t, phase.First(t.Context()))
	assert.Equal(t, []string{"first review prompt", "first review prompt"}, prompts)

	prompts = nil
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true}, ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})
	require.NoError(t, phase.Loop(t.Context(), ""))
	assert.Equal(t, []string{"second review prompt", "second review prompt"}, prompts)
}

func TestReviewPhase_SessionTimeoutFromConfig(t *testing.T) {
	appCfg := testAppConfig(t)
	appCfg.SessionTimeout = 3 * time.Minute
	phase, _ := reviewPhaseFromRunner(t, reviewPhaseTestOpts{cfg: Config{MaxIterations: 50, AppConfig: appCfg}})
	assert.Equal(t, 3*time.Minute, phase.sessionTimeout())

	phase.cfg.AppConfig = nil
	assert.Zero(t, phase.sessionTimeout())
}

// reviewWorld is the state a restarted ralphex finds again: the record file, the plan file, the branch
// and HEAD. a test builds one review phase for each simulated process on the same world, and the
// phases share nothing else.
type reviewWorld struct {
	*roundWorld
	planPath string
	appCfg   *config.Config
	sessions SessionStore // the store the phases get: the real one, unless a test swaps it
	noGit    bool         // the phases get no git checker, so HEAD is unknown
	baseRef  string       // review base of the phases (--base-ref)
}

// worldBranches is the BranchReader of a reviewWorld: it reads the branch and the merge base of the world.
type worldBranches struct{ w *reviewWorld }

func (b worldBranches) CurrentBranch() (string, error) { return b.w.branch, nil }
func (b worldBranches) MergeBase(string) (string, error) {
	if b.w.base == "" {
		return "", errors.New("no merge base")
	}
	return b.w.base, nil
}

func newReviewWorld(t *testing.T) *reviewWorld {
	t.Helper()
	w := &reviewWorld{
		roundWorld: newRoundWorld(t),
		planPath:   filepath.Join(t.TempDir(), "plan.md"),
		appCfg:     testAppConfig(t),
		baseRef:    "main",
	}
	require.NoError(t, os.WriteFile(w.planPath, []byte("# plan\n"), 0o600))
	w.sessions = w.store
	return w
}

// phase builds the review phase of one simulated process. its policy runs the executor and returns
// the executor result, a test sets phase.policy to script the timeout verdicts.
func (w *reviewWorld) phase(exec Executor, log *mockLogger) *ReviewPhase {
	deps := &Deps{
		Sessions: w.sessions,
		Branch:   worldBranches{w: w},
	}
	if !w.noGit {
		deps.Git = &gitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }}
	}
	return NewReviewPhase(ReviewPhaseOpts{
		Cfg: Config{MaxIterations: 30, BaseRef: w.baseRef, AppConfig: w.appCfg}, Log: log, Exec: exec,
		Policy: newScriptedTestPolicy(log), Prompts: testPrompts{},
		Git: NewGitState(deps, log), PhaseHolder: &status.PhaseHolder{}, Deps: deps, Locator: testLocator{path: w.planPath},
	})
}

// interruptedFirst runs a first review pass whose session dies with an error. the record stays (id idA).
func (w *reviewWorld) interruptedFirst(t *testing.T) {
	t.Helper()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	require.Error(t, w.phase(sessions, newMockLogger("")).First(t.Context()))
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.Equal(t, stepFirstPass, rec.Step)
}

// interruptedLoop runs a review loop whose session dies with an error. the record stays (id idA).
func (w *reviewWorld) interruptedLoop(t *testing.T) {
	t.Helper()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	require.Error(t, w.phase(sessions, newMockLogger("")).Loop(t.Context(), ""))
	require.Equal(t, idA, w.record(t).SessionID)
}

// abortedLoop runs a review loop whose session times out, and the user aborts during the retry
// backoff. the round was kept, so the record stays with timed_out=true (id idA).
func (w *reviewWorld) abortedLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{})
	log := newMockLogger("")
	phase := w.phase(sessions, log)
	// the phase context is alive while the session times out, and the abort arrives during the backoff sleep
	phase.policy = &abortingSleepPolicy{testPolicy: newScriptedTestPolicy(log, ExecutionResult{TimedOut: true}), cancel: cancel}

	require.ErrorContains(t, phase.Loop(ctx, ""), "interrupted")
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.True(t, rec.TimedOut)
}

// abortingSleepPolicy cancels the phase context when the phase sleeps, like a user abort during the backoff.
type abortingSleepPolicy struct {
	*testPolicy
	cancel context.CancelFunc
}

func (p *abortingSleepPolicy) Sleep(ctx context.Context, d time.Duration) error {
	p.cancel()
	return p.testPolicy.Sleep(ctx, d)
}

// reviewPass is one place where the review phase runs a round, with its interrupted state.
type reviewPass struct {
	name      string
	interrupt func(t *testing.T, w *reviewWorld)
	run       func(ctx context.Context, p *ReviewPhase) error
	prompt    string // the full prompt of the pass
}

func reviewPasses() []reviewPass {
	return []reviewPass{
		{
			name: "first pass", prompt: "first review prompt",
			interrupt: func(t *testing.T, w *reviewWorld) { w.interruptedFirst(t) },
			run:       func(ctx context.Context, p *ReviewPhase) error { return p.First(ctx) },
		},
		{
			name: "loop", prompt: "second review prompt",
			interrupt: func(t *testing.T, w *reviewWorld) { w.interruptedLoop(t) },
			run:       func(ctx context.Context, p *ReviewPhase) error { return p.Loop(ctx, "") },
		},
	}
}

func assertResumedSession(t *testing.T, call sessionCall, id string) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: id, Resume: true}, call.spec)
	assert.Equal(t, resumeReviewPrompt, call.prompt)
}

func assertNewSession(t *testing.T, call sessionCall, id, prompt string) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: id}, call.spec)
	assert.Equal(t, prompt, call.prompt)
}

// assertLine checks that the progress log has a line with exactly this text.
func assertLine(t *testing.T, log *mockLogger, want string) {
	t.Helper()
	assert.Contains(t, logLines(log), want)
}

// assertNoLineWith checks that no progress line contains text.
func assertNoLineWith(t *testing.T, log *mockLogger, text string) {
	t.Helper()
	for _, line := range logLines(log) {
		assert.NotContains(t, line, text)
	}
}

func TestReviewPhase_RestartResumesInterruptedSession(t *testing.T) {
	for _, pass := range reviewPasses() {
		t.Run(pass.name, func(t *testing.T) {
			w := newReviewWorld(t)
			pass.interrupt(t, w)

			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done", Signal: status.ReviewDone})
			require.NoError(t, pass.run(t.Context(), w.phase(sessions, log)))

			require.Len(t, *calls, 1)
			assertResumedSession(t, (*calls)[0], idA)
			assertLine(t, log, "resuming the interrupted review session of the previous run")
			assertNoLineWith(t, log, "not resumed")
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t) // the normal end deletes the record
		})
	}
}

// a wrapper can exit 0 with an empty result after the phase context was canceled (SIGTERM). that is
// not an ended round, so the record stays for the restart.
func TestReviewPhase_CanceledContextKeepsRecord(t *testing.T) {
	for _, pass := range reviewPasses() {
		t.Run(pass.name, func(t *testing.T) {
			w := newReviewWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{})
			inner := sessions.RunSessionFunc
			sessions.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				res := inner(c, prompt, spec)
				cancel() // the user aborted while the session ran, the wrapper still exits 0
				return res
			}

			err := pass.run(ctx, w.phase(sessions, newMockLogger("")))

			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, idA, w.record(t).SessionID, "the record stays for the restart")
		})
	}
}

func TestReviewPhase_Loop_RestartResumesAfterAbortedBackoff(t *testing.T) {
	w := newReviewWorld(t)
	w.abortedLoop(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.ReviewDone})
	require.NoError(t, w.phase(sessions, log).Loop(t.Context(), ""))

	require.Len(t, *calls, 1)
	assertResumedSession(t, (*calls)[0], idA)
	assertLine(t, log, "resuming the interrupted review session of the previous run")
	w.noRecord(t)
}

func TestReviewPhase_RestartMismatchStartsFresh(t *testing.T) {
	changes := []struct {
		name   string
		change func(t *testing.T, w *reviewWorld)
		reason string
	}{
		{name: "branch changed", change: func(_ *testing.T, w *reviewWorld) { w.branch = "other-branch" }, reason: "branch changed"},
		{name: "HEAD changed", change: func(_ *testing.T, w *reviewWorld) { w.head = "head-2" }, reason: "HEAD changed"},
		{name: "base commit changed", change: func(_ *testing.T, w *reviewWorld) { w.base = "base-2" }, reason: "base commit changed"},
		{name: "base ref changed", change: func(_ *testing.T, w *reviewWorld) { w.baseRef = "develop" }, reason: "base ref changed"},
		{
			name: "plan changed",
			change: func(t *testing.T, w *reviewWorld) {
				t.Helper()
				require.NoError(t, os.WriteFile(w.planPath, []byte("# plan, edited\n"), 0o600))
			},
			reason: "plan changed",
		},
	}
	for _, pass := range reviewPasses() {
		for _, tc := range changes {
			t.Run(pass.name+"/"+tc.name, func(t *testing.T) {
				w := newReviewWorld(t)
				pass.interrupt(t, w)
				tc.change(t, w)

				log := newMockLogger("")
				sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done", Signal: status.ReviewDone})
				require.NoError(t, pass.run(t.Context(), w.phase(sessions, log)))

				require.Len(t, *calls, 1)
				assertNewSession(t, (*calls)[0], idB, pass.prompt)
				assertLine(t, log, "previous review session not resumed: "+tc.reason)
				assertNoLineWith(t, log, "resuming")
				assertNoSessionID(t, log, idA, idB)
				w.noRecord(t)
			})
		}
	}
}

func TestReviewPhase_RestartRefusedResumeFallsBackOnce(t *testing.T) {
	for _, pass := range reviewPasses() {
		t.Run(pass.name, func(t *testing.T) {
			w := newReviewWorld(t)
			pass.interrupt(t, w)

			log := newMockLogger("")
			// the CLI refuses the resume, then the fallback session dies, so its record stays
			sessions, calls := scriptedSessions(t, true, []string{idB},
				executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID"},
				executor.Result{Error: errors.New("signal: killed")})
			require.Error(t, pass.run(t.Context(), w.phase(sessions, log)))

			require.Len(t, *calls, 2)
			assertResumedSession(t, (*calls)[0], idA)
			assertNewSession(t, (*calls)[1], idB, pass.prompt)
			assertLine(t, log, "previous review session no longer exists, starting a new session")
			assertNoSessionID(t, log, idA, idB)
			assert.Equal(t, idB, w.record(t).SessionID, "the fallback session writes its own id")
		})
	}
}

func TestReviewPhase_First_EndsClearTheRecord(t *testing.T) {
	tests := []struct {
		name     string
		result   executor.Result
		wantErr  string
		wantLine string // a progress line the end must log, "" for none
	}{
		{name: "review done signal", result: executor.Result{Signal: status.ReviewDone}},
		{
			name: "missing signal warning", result: executor.Result{Output: "fixed issues"},
			wantLine: "warning: first review pass did not complete cleanly, continuing...",
		},
		{name: "FAILED signal", result: executor.Result{Signal: status.Failed}, wantErr: "FAILED signal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.interruptedFirst(t)

			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idB}, tc.result)
			err := w.phase(sessions, log).First(t.Context())

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, *calls, 1)
			assertResumedSession(t, (*calls)[0], idA)
			if tc.wantLine != "" {
				assertLine(t, log, tc.wantLine)
			}
			w.noRecord(t)
		})
	}
}

// a claude first pass that timed out continues with the loop, so it must not leave its record: the
// loop would find a record of another step.
func TestReviewPhase_First_ClaudeTimeoutThatContinuesClearsRecord(t *testing.T) {
	w := newReviewWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.ReviewDone})
	phase := w.phase(sessions, log)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	require.NoError(t, phase.First(t.Context()))
	w.noRecord(t)
	assertLine(t, log, "warning: first review pass did not complete cleanly (session timed out), continuing...")

	require.NoError(t, phase.Loop(t.Context(), ""))

	require.Len(t, *calls, 2)
	assertNewSession(t, (*calls)[0], idA, "first review prompt")
	assertNewSession(t, (*calls)[1], idB, "second review prompt")
	assertNoLineWith(t, log, "not resumed")
	w.noRecord(t)
}

func TestReviewPhase_First_CodexTimeoutKeepsRecordWithFlag(t *testing.T) {
	w := newReviewWorld(t)
	w.appCfg.Executor = config.ExecutorCodex
	timedOut := ExecutionResult{Result: executor.Result{Output: "partial output"}, TimedOut: true}

	// process 1: the timeout surfaces as an error, and the record keeps the session with timed_out=true
	log1 := newMockLogger("")
	sessions1, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA}) // codex assigns its own id
	phase1 := w.phase(sessions1, log1)
	phase1.policy = newScriptedTestPolicy(log1, timedOut)
	require.ErrorContains(t, phase1.First(t.Context()), "first review pass timed out")
	rec := w.record(t)
	assert.Equal(t, idA, rec.SessionID)
	assert.Equal(t, "codex", rec.Executor)
	assert.True(t, rec.TimedOut)

	// process 2: resumes once, times out again, and the second timeout drops the session and its record
	log2 := newMockLogger("")
	sessions2, calls2 := scriptedSessions(t, true, nil, executor.Result{})
	phase2 := w.phase(sessions2, log2)
	phase2.policy = newScriptedTestPolicy(log2, timedOut)
	require.ErrorContains(t, phase2.First(t.Context()), "first review pass timed out")
	require.Len(t, *calls2, 1)
	assertResumedSession(t, (*calls2)[0], idA)
	assertLine(t, log2, "resuming the interrupted review session of the previous run")
	w.noRecord(t)

	// process 3: nothing to resume, a new session starts with the full prompt
	log3 := newMockLogger("")
	sessions3, calls3 := scriptedSessions(t, true, nil, executor.Result{SessionID: idB, Signal: status.ReviewDone})
	require.NoError(t, w.phase(sessions3, log3).First(t.Context()))
	require.Len(t, *calls3, 1)
	assert.Equal(t, executor.SessionSpec{}, (*calls3)[0].spec)
	assert.Equal(t, "first review prompt", (*calls3)[0].prompt)
	assertNoLineWith(t, log3, "resuming")
	assertNoLineWith(t, log3, "not resumed")
	w.noRecord(t)
}

func TestReviewPhase_LoopStepKeysDifferByPrefix(t *testing.T) {
	const prefix = "external findings: "
	w := newReviewWorld(t)
	w.interruptedLoop(t)
	assert.Equal(t, stepLoop, w.record(t).Step)

	// the post-external loop does not resume the session of the pre-external loop
	log2 := newMockLogger("")
	sessions2, calls2 := scriptedSessions(t, true, []string{idB}, executor.Result{Error: errors.New("signal: killed")})
	require.Error(t, w.phase(sessions2, log2).Loop(t.Context(), prefix))
	require.Len(t, *calls2, 1)
	assertNewSession(t, (*calls2)[0], idB, prefix+"second review prompt")
	assertLine(t, log2, "previous review session not resumed: step changed")
	rec := w.record(t)
	assert.Equal(t, stepLoopPostExternal, rec.Step)
	assert.Equal(t, idB, rec.SessionID)

	// a restart of the post-external loop resumes its own session
	log3 := newMockLogger("")
	sessions3, calls3 := scriptedSessions(t, true, []string{idC}, executor.Result{Signal: status.ReviewDone})
	require.NoError(t, w.phase(sessions3, log3).Loop(t.Context(), prefix))
	require.Len(t, *calls3, 1)
	assertResumedSession(t, (*calls3)[0], idB)
	w.noRecord(t)
}

// a phase that cannot persist never reads, writes or deletes a record: the store mock panics on any call.
func TestReviewPhase_NoPersistenceNeverTouchesStore(t *testing.T) {
	tests := []struct {
		name  string
		noGit bool
		exec  func(t *testing.T) Executor
	}{
		{
			name: "executor is not a session executor",
			exec: func(*testing.T) Executor {
				return &fakeExecutor{run: func(context.Context, string) executor.Result { return executor.Result{} }}
			},
		},
		{
			name: "session executor that can not resume",
			exec: func(t *testing.T) Executor {
				mock, _ := scriptedSessions(t, false, nil)
				mock.RunFunc = func(context.Context, string) executor.Result { return executor.Result{} }
				return mock
			},
		},
		{
			name: "no git checker, so HEAD is unknown", noGit: true,
			exec: func(t *testing.T) Executor {
				mock, _ := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.ReviewDone})
				return mock
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.noGit = tc.noGit
			store := &mocks.SessionStoreMock{}
			w.sessions = store
			phase := w.phase(tc.exec(t), newMockLogger(""))

			require.NoError(t, phase.First(t.Context()))
			require.NoError(t, phase.Loop(t.Context(), ""))

			assert.Empty(t, store.ReadCalls())
			assert.Empty(t, store.WriteCalls())
			assert.Empty(t, store.ClearCalls())
		})
	}
}

func TestReviewPhase_Loop_IterationLimitClearsRecord(t *testing.T) {
	w := newReviewWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{}, executor.Result{})
	phase := w.phase(sessions, log)
	// MaxIterations 30 gives three iterations, and every one of them times out
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true}, ExecutionResult{TimedOut: true}, ExecutionResult{TimedOut: true})

	require.NoError(t, phase.Loop(t.Context(), ""))

	require.Len(t, *calls, 3)
	assertNewSession(t, (*calls)[0], idA, "second review prompt")
	assertResumedSession(t, (*calls)[1], idA)
	assertNewSession(t, (*calls)[2], idB, "second review prompt") // the second timeout dropped the first session
	assertLine(t, log, "max claude review iterations reached, continuing...")
	w.noRecord(t) // the last iteration kept its round, and the limit clears its record
}

func TestReviewPhase_Loop_EndsClearTheRecord(t *testing.T) {
	tests := []struct {
		name     string
		result   executor.Result
		wantErr  string
		wantLine string
	}{
		{name: "FAILED signal", result: executor.Result{Signal: status.Failed}, wantErr: "FAILED signal"},
		{name: "review done signal", result: executor.Result{Signal: status.ReviewDone}, wantLine: "claude review complete - no more findings"},
		{
			name: "iteration without a timeout and without changes", result: executor.Result{Output: "nothing to fix"},
			wantLine: "claude review complete - no changes detected",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newReviewWorld(t)
			w.interruptedLoop(t)

			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idB}, tc.result)
			err := w.phase(sessions, log).Loop(t.Context(), "")

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, *calls, 1)
			assertResumedSession(t, (*calls)[0], idA)
			if tc.wantLine != "" {
				assertLine(t, log, tc.wantLine)
			}
			w.noRecord(t)
		})
	}
}

// an iteration that fixed issues ends its round, so the next iteration finds no record of the old one.
func TestReviewPhase_Loop_FixedIterationClearsRecordBeforeNextRound(t *testing.T) {
	w := newReviewWorld(t)
	w.interruptedLoop(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "fixed issues"}, executor.Result{Signal: status.ReviewDone})
	run := sessions.RunSessionFunc
	n := 0
	sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := run(ctx, prompt, spec)
		n++
		if n == 1 {
			w.head = "head-2" // the resumed session committed its fixes
		}
		return res
	}

	require.NoError(t, w.phase(sessions, log).Loop(t.Context(), ""))

	require.Len(t, *calls, 2)
	assertResumedSession(t, (*calls)[0], idA)
	assertNewSession(t, (*calls)[1], idB, "second review prompt")
	assertLine(t, log, "issues fixed, running another review iteration...")
	assertNoLineWith(t, log, "not resumed")
	w.noRecord(t)
}

// a timed-out round whose HEAD moved is dropped, and dropping it clears its record.
func TestReviewPhase_Loop_RoundDroppedAfterTimeoutClearsRecord(t *testing.T) {
	w := newReviewWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.ReviewDone})
	run := sessions.RunSessionFunc
	n := 0
	sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := run(ctx, prompt, spec)
		n++
		if n == 1 {
			w.head = "head-2" // the round committed before it timed out
		}
		return res
	}
	phase := w.phase(sessions, log)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}})

	require.NoError(t, phase.Loop(t.Context(), ""))

	require.Len(t, *calls, 2)
	assertNewSession(t, (*calls)[0], idA, "second review prompt")
	assertNewSession(t, (*calls)[1], idB, "second review prompt")
	assertNoLineWith(t, log, "not resumed")
	w.noRecord(t)
}

// sleepHookPolicy runs a hook when the phase sleeps, so a test can change the world during a backoff.
type sleepHookPolicy struct {
	*testPolicy
	onSleep func()
}

func (p *sleepHookPolicy) Sleep(ctx context.Context, d time.Duration) error {
	p.onSleep()
	return p.testPolicy.Sleep(ctx, d)
}

// HEAD that moves while the retry backoff sleeps drops the kept round at the top of the next
// iteration, and dropping it clears its record.
func TestReviewPhase_Loop_HeadMovedDuringBackoffClearsRecord(t *testing.T) {
	w := newReviewWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.ReviewDone})
	phase := w.phase(sessions, log)
	phase.policy = &sleepHookPolicy{
		testPolicy: newScriptedTestPolicy(log,
			ExecutionResult{TimedOut: true},
			ExecutionResult{Result: executor.Result{Signal: status.ReviewDone}}),
		onSleep: func() { w.head = "head-2" },
	}

	require.NoError(t, phase.Loop(t.Context(), ""))

	require.Len(t, *calls, 2)
	assertNewSession(t, (*calls)[0], idA, "second review prompt")
	assertNewSession(t, (*calls)[1], idB, "second review prompt")
	assertNoLineWith(t, log, "not resumed")
	w.noRecord(t)
}
