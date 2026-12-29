package phase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

type finalizePhaseTestOpts struct {
	cfg  Config
	exec Executor
	log  *mockLogger
}

func finalizePhaseFromRunner(t *testing.T, opts finalizePhaseTestOpts) (*finalizePhase, *mockLogger, *status.PhaseHolder) {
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
	holder := &status.PhaseHolder{}
	r := newTestRunner(testRunnerOpts{cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.exec, Review: opts.exec}, holder: holder})
	phase, ok := r.phases.finalize.(*finalizePhase)
	require.True(t, ok)
	return phase, opts.log, holder
}

func TestFinalizePhase_RunEnabled(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "finalize done"}})
	phase, log, holder := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assert.Equal(t, status.PhaseFinalize, holder.Get())
	assertFinalizeSectionPrinted(t, log)
}

func TestFinalizePhase_SkippedWhenDisabled(t *testing.T) {
	exec := newTaskPhaseMockExecutor(nil)
	phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: false}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, exec.RunCalls())
}

func TestFinalizePhase_FailureDoesNotBlockSuccess(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: errors.New("finalize error")}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "finalize step failed")
}

func TestFinalizePhase_FailedSignalDoesNotBlockSuccess(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "failed", Signal: status.Failed}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "finalize step reported failure")
}

func TestFinalizePhase_ContextCancellationPropagates(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: context.Canceled}})
	phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestFinalizePhase_LimitPatternWithoutWaitLogsAndContinues(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertLogContains(t, log, "detected")
}

func assertFinalizeSectionPrinted(t *testing.T, log *mockLogger) {
	t.Helper()
	for _, call := range log.PrintSectionCalls() {
		if strings.Contains(call.Section.Label, "finalize") {
			return
		}
	}
	assert.Fail(t, "finalize section header was not printed")
}

// finalizeWorld is the state a restarted finalize finds again. it adds a merge base for each ref to
// the review world, so a test sees which rebase target the record keeps.
type finalizeWorld struct {
	*reviewWorld
	bases map[string]string // merge base of each ref; a ref that is not here cannot be read
	asked []string          // refs passed to MergeBase, in order
}

func newFinalizeWorld(t *testing.T) *finalizeWorld {
	t.Helper()
	return &finalizeWorld{
		reviewWorld: newReviewWorld(t),
		bases:       map[string]string{"origin/main": "base-om", "origin/develop": "base-od"},
	}
}

// phase builds the finalize phase of one simulated process. its policy runs the executor and returns
// the executor result, a test sets phase.policy to script the timeout verdicts.
func (w *finalizeWorld) phase(exec Executor, log *mockLogger) *FinalizePhase {
	deps := &Deps{Sessions: w.sessions, Branch: baseBranches{
		branchFunc: func() (string, error) { return w.branch, nil },
		base: func(ref string) (string, error) {
			w.asked = append(w.asked, ref)
			if base, ok := w.bases[ref]; ok {
				return base, nil
			}
			return "", errors.New("unknown revision")
		},
	}}
	if !w.noGit {
		deps.Git = &gitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }}
	}
	return NewFinalizePhase(FinalizePhaseOpts{
		Cfg: Config{MaxIterations: 50, FinalizeEnabled: true, BaseRef: w.baseRef, AppConfig: w.appCfg},
		Log: log, Exec: exec, Policy: newScriptedTestPolicy(log), Prompts: testPrompts{},
		PhaseHolder: &status.PhaseHolder{}, Git: NewGitState(deps, log), Deps: deps, Locator: testLocator{path: w.planPath},
	})
}

// interrupted runs a finalize step that the user aborts while its session runs (claude style id idA).
// the record stays for the restart.
func (w *finalizeWorld) interrupted(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: context.Canceled})
	inner := sessions.RunSessionFunc
	sessions.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := inner(c, prompt, spec)
		cancel()
		return res
	}
	require.ErrorIs(t, w.phase(sessions, newMockLogger("")).Run(ctx), context.Canceled)
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.Equal(t, stepFinalize, rec.Step)
}

func TestFinalizePhase_RecordIdentity(t *testing.T) {
	w := newFinalizeWorld(t)
	w.interrupted(t)

	rec := w.record(t)
	assert.Equal(t, status.PhaseFinalize, rec.Phase)
	assert.Equal(t, stepFinalize, rec.Step)
	assert.Equal(t, "claude", rec.Executor)
	assert.Equal(t, session.CommandName(w.appCfg.ClaudeCommand, "claude"), rec.Command)
	assert.Equal(t, textHash([]byte("# plan\n")), rec.PlanHash)
	assert.Equal(t, w.planPath, rec.PlanFile)
	assert.Equal(t, "feature", rec.Branch)
	assert.Equal(t, "origin/main", rec.BaseRef, "the record keeps the rebase target of the finalize prompt")
	assert.Equal(t, "base-om", rec.BaseCommit)
	assert.Equal(t, "head-1", rec.Head)
	assert.False(t, rec.TimedOut)
	assert.Contains(t, w.asked, "origin/main")
	assert.NotContains(t, w.asked, "main", "the merge base is read for the rebase target only")
}

func TestFinalizePhase_RestartResumesInterruptedSession(t *testing.T) {
	w := newFinalizeWorld(t)
	w.interrupted(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "rebased and tests pass"})
	err := w.phase(sessions, log).Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *calls, 1)
	assertResumedCall(t, (*calls)[0], idA, resumeFinalizePrompt)
	assert.Empty(t, sessions.NewSessionIDCalls(), "the resumed step starts no new session")
	assertLine(t, log, "resuming the interrupted finalize session of the previous run")
	assertLine(t, log, "finalize step completed")
	assertNoLineWith(t, log, "not resumed")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t)
}

func TestFinalizePhase_EveryEndClearsRecord(t *testing.T) {
	tests := []struct {
		name    string
		result  executor.Result
		verdict *ExecutionResult // the timeout verdict of the policy, nil passes the result through
		line    string
	}{
		{name: "success", result: executor.Result{Output: "done"}, line: "finalize step completed"},
		{name: "FAILED signal", result: executor.Result{Signal: status.Failed},
			line: "finalize step reported failure (non-blocking)"},
		{name: "executor error", result: executor.Result{Error: errors.New("exit status 1")},
			line: "finalize step failed: exit status 1"},
		{name: "limit pattern without wait", result: executor.Result{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}},
			line: `error: detected "limit" in claude output`},
		{name: "timeout", result: executor.Result{Output: "partial"}, verdict: &ExecutionResult{TimedOut: true},
			line: "finalize step timed out (non-blocking)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newFinalizeWorld(t)
			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idA}, tc.result)
			inner := sessions.RunSessionFunc
			sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				res := inner(ctx, prompt, spec)
				assert.Equal(t, idA, w.record(t).SessionID, "the session must be recorded while it runs")
				return res
			}
			phase := w.phase(sessions, log)
			if tc.verdict != nil {
				phase.policy = newScriptedTestPolicy(log, *tc.verdict)
			}

			err := phase.Run(t.Context())

			require.NoError(t, err, "finalize is best effort")
			require.Len(t, *calls, 1)
			assertNewSession(t, (*calls)[0], idA, "finalize prompt")
			assertLine(t, log, tc.line)
			if tc.line != "finalize step completed" {
				assertNoLineWith(t, log, "finalize step completed")
			}
			assertNoSessionID(t, log, idA)
			w.noRecord(t)
		})
	}
}

func TestFinalizePhase_RestartMismatchStartsFresh(t *testing.T) {
	tests := []struct {
		name   string
		change func(w *finalizeWorld)
		reason string
	}{
		{name: "HEAD moved", change: func(w *finalizeWorld) { w.head = "head-2" }, reason: "HEAD changed"},
		{name: "base ref changed", change: func(w *finalizeWorld) { w.baseRef = "develop" }, reason: "base ref changed"},
		{name: "rebase target unreadable", change: func(w *finalizeWorld) { delete(w.bases, "origin/main") },
			reason: "base commit changed"},
		{name: "rebase target moved", change: func(w *finalizeWorld) { w.bases["origin/main"] = "base-om-2" },
			reason: "base commit changed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newFinalizeWorld(t)
			w.interrupted(t)
			tc.change(w)

			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
			inner := sessions.RunSessionFunc
			sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				res := inner(ctx, prompt, spec)
				rec := w.record(t)
				assert.Equal(t, idB, rec.SessionID, "the new session replaces the old record")
				assert.Equal(t, "origin/"+w.baseRef, rec.BaseRef)
				return res
			}
			err := w.phase(sessions, log).Run(t.Context())

			require.NoError(t, err)
			require.Len(t, *calls, 1)
			assertNewSession(t, (*calls)[0], idB, "finalize prompt")
			assertLine(t, log, "previous finalize session not resumed: "+tc.reason)
			assertNoLineWith(t, log, "resuming")
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t)
		})
	}
}

// a rebase target that could not be read in either run gives no base commit on both sides, which
// cannot rule out a moved target, so the session is not resumed
func TestFinalizePhase_UnreadableRebaseTargetNeverResumes(t *testing.T) {
	w := newFinalizeWorld(t)
	delete(w.bases, "origin/main")
	w.interrupted(t)
	assert.Empty(t, w.record(t).BaseCommit)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done"})
	err := w.phase(sessions, log).Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *calls, 1)
	assertNewSession(t, (*calls)[0], idB, "finalize prompt")
	assertLine(t, log, "previous finalize session not resumed: base commit unknown")
	w.noRecord(t)
}

// a wrapper can exit 0 with an empty result after a SIGTERM: the record stays for the restart, and the
// step is not reported as completed
func TestFinalizePhase_CanceledContextKeepsRecord(t *testing.T) {
	tests := []struct {
		name   string
		result executor.Result
	}{
		{name: "clean exit after the abort", result: executor.Result{Output: "partial"}},
		{name: "canceled error", result: executor.Result{Error: context.Canceled}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newFinalizeWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			log := newMockLogger("")
			sessions, _ := scriptedSessions(t, true, []string{idA}, tc.result)
			inner := sessions.RunSessionFunc
			sessions.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				res := inner(c, prompt, spec)
				cancel()
				return res
			}

			err := w.phase(sessions, log).Run(ctx)

			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, idA, w.record(t).SessionID)
			assertNoLineWith(t, log, "finalize step completed")
		})
	}
}

// an error that wraps a cancel or a deadline keeps the record also while the phase context is live:
// the kill may have come from outside the phase, and the next run can resume
func TestFinalizePhase_CanceledErrorWithLiveContextKeepsRecord(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			w := newFinalizeWorld(t)
			log := newMockLogger("")
			sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: fmt.Errorf("claude: %w", cause)})

			err := w.phase(sessions, log).Run(t.Context())

			require.ErrorIs(t, err, cause)
			require.NoError(t, t.Context().Err())
			assert.Equal(t, idA, w.record(t).SessionID)
			assertNoLineWith(t, log, "finalize step failed")
		})
	}
}

// a refused resume starts the replacement session under the configured session timeout, not without one
func TestFinalizePhase_RefusedResumeRunsUnderSessionTimeout(t *testing.T) {
	w := newFinalizeWorld(t)
	w.appCfg.SessionTimeout = 30 * time.Minute
	w.interrupted(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB},
		executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID"},
		executor.Result{Output: "done"})
	err := w.phase(sessions, log).Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assertResumedCall(t, (*calls)[0], idA, resumeFinalizePrompt)
	assertNewSession(t, (*calls)[1], idB, "finalize prompt")
	assert.True(t, (*calls)[1].hasDeadline, "the replacement session must run under the session timeout")
	assertLine(t, log, "previous finalize session no longer exists, starting a new session")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t)
}

func TestFinalizePhase_DisabledTouchesNoRecord(t *testing.T) {
	w := newFinalizeWorld(t)
	store := &mocks.SessionStoreMock{}
	w.sessions = store
	sessions, calls := scriptedSessions(t, true, []string{idA})
	phase := w.phase(sessions, newMockLogger(""))
	phase.cfg.FinalizeEnabled = false

	require.NoError(t, phase.Run(t.Context()))

	assert.Empty(t, *calls)
	assert.Empty(t, store.ReadCalls())
	assert.Empty(t, store.WriteCalls())
	assert.Empty(t, store.ClearCalls())
	assert.Empty(t, w.asked)
}

func TestFinalizePhase_WithoutGitKeepsNoRecord(t *testing.T) {
	w := newFinalizeWorld(t)
	w.noGit = true
	sessions, calls := scriptedSessions(t, true, []string{idA}, executor.Result{Output: "done"})

	require.NoError(t, w.phase(sessions, newMockLogger("")).Run(t.Context()))

	require.Len(t, *calls, 1)
	assert.False(t, (*calls)[0].hasOnStart, "a round without HEAD does not persist")
	w.noRecord(t)
}

func TestFinalizePhase_RunOutcome(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		results       []executor.Result
		wantErr       error
		wantCompleted bool
		wantCalls     int
	}{
		{name: "clean finish", enabled: true, results: []executor.Result{{Output: "done"}}, wantCompleted: true, wantCalls: 1},
		{name: "disabled", enabled: false, wantCalls: 0},
		{name: "executor error", enabled: true, results: []executor.Result{{Error: errors.New("boom")}}, wantCalls: 1},
		{
			name: "failed signal", enabled: true, wantCalls: 1,
			results: []executor.Result{{Output: "failed", Signal: status.Failed}},
		},
		{
			name: "pattern error handled", enabled: true, wantCalls: 1,
			results: []executor.Result{{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}},
		},
		{
			name: "canceled context", enabled: true, wantCalls: 1,
			results: []executor.Result{{Error: context.Canceled}}, wantErr: context.Canceled,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exec := newTaskPhaseMockExecutor(tc.results)
			phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
				cfg: Config{MaxIterations: 50, FinalizeEnabled: tc.enabled}, exec: exec,
			})

			outcome, err := phase.RunOutcome(t.Context())

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantCompleted, outcome.Completed)
			assert.Len(t, exec.RunCalls(), tc.wantCalls)
		})
	}
}
