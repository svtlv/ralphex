package phase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

type taskPhaseTestOpts struct {
	cfg        Config
	exec       Executor
	log        *mockLogger
	planFile   string
	retryCount int
}

func taskPhaseFromRunner(t *testing.T, opts taskPhaseTestOpts) *taskPhase {
	t.Helper()
	if opts.cfg.AppConfig == nil {
		opts.cfg.AppConfig = testAppConfig(t)
	}
	r := newTestRunner(testRunnerOpts{
		cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.exec, External: newTaskPhaseMockExecutor(nil)},
		holder: &status.PhaseHolder{}, planFile: opts.planFile, retryCount: opts.retryCount,
	})
	phase, ok := r.phases.task.(*taskPhase)
	require.True(t, ok)
	return phase
}

func newTaskPhaseMockExecutor(results []executor.Result) *executorMock {
	callNum := 0
	return &executorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		if callNum < len(results) {
			result := results[callNum]
			callNum++
			return result
		}
		callNum++
		return executor.Result{}
	}}
}

func TestTaskPhase_Run_FailedSignal(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor([]executor.Result{{Signal: status.Failed}, {Signal: status.Failed}})
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: exec, log: log})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
}

func TestTaskPhase_Run_MaxIterations(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "working"}, {Output: "still working"}, {Output: "more work"}})
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 3}, planFile: planFile, exec: exec, log: log})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "max iterations")
}

func TestTaskPhase_Run_ContextCanceled(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

	err := phase.Run(ctx)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestTaskPhase_PlanState(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		wantOpen bool
		wantPos  int
	}{
		{name: "all tasks completed", content: "# Plan\n### Task 1: first\n- [x] done", wantOpen: false, wantPos: 0},
		{name: "has uncompleted task", content: "# Plan\n### Task 1: first\n- [x] done\n### Task 2: second\n- [ ] todo", wantOpen: true, wantPos: 2},
		{name: "success criteria ignored", content: "# Plan\n## Success criteria\n- [ ] Manual\n### Task 1: first\n- [x] done", wantOpen: false, wantPos: 0},
		{name: "malformed plan has open checkbox", content: "# Plan\n- [x] done\n- [ ] todo", wantOpen: true, wantPos: 0},
		{name: "checkbox mentioning a marker counts", content: "# Plan\n### Task 1: format\n- [x] done\n- [ ] use [ ] example\n### Task 2: build\n- [ ] build", wantOpen: true, wantPos: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			planFile := writeTaskPhasePlan(t, tc.content)
			phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{}, planFile: planFile, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

			assert.Equal(t, tc.wantOpen, phase.HasUncompletedTasks())
			assert.Equal(t, tc.wantPos, phase.NextPlanTaskPosition())
		})
	}
}

func TestTaskPhase_ValidatePlanHasTasks(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "task section", content: "# Plan\n### Task 1: first\n- [ ] todo", wantErr: false},
		{name: "iteration section", content: "# Plan\n### Iteration 1: first\n- [ ] todo", wantErr: false},
		{name: "no task sections", content: "# Overview\n## Goals\n- describe architecture", wantErr: true},
		{name: "empty file", content: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			planFile := writeTaskPhasePlan(t, tc.content)
			phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{}, planFile: planFile, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

			err := phase.ValidatePlanHasTasks()
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "no executable task sections")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestTaskPhase_PlanState_CompletedDir(t *testing.T) {
	tmpDir := t.TempDir()
	planDir := filepath.Join(tmpDir, "docs", "plans")
	completedDir := filepath.Join(planDir, "completed")
	require.NoError(t, os.MkdirAll(completedDir, 0o700))
	originalPath := filepath.Join(planDir, "20260525-foo.md")
	completedPath := filepath.Join(completedDir, "20260525-foo.md")
	require.NoError(t, os.WriteFile(completedPath, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{}, planFile: originalPath, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

	assert.True(t, phase.HasUncompletedTasks())
}

func TestTaskPhase_PlanState_MissingFile(t *testing.T) {
	missingFile := filepath.Join(t.TempDir(), "missing.md")
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{}, planFile: missingFile, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

	assert.False(t, phase.HasUncompletedTasks())
	assert.Equal(t, 0, phase.NextPlanTaskPosition())
}

func TestTaskPhase_NextPlanTaskPosition_EmptyPlanFile(t *testing.T) {
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{}, exec: newTaskPhaseMockExecutor(nil), log: newMockLogger("")})

	assert.Equal(t, 0, phase.NextPlanTaskPosition())
}

func TestTaskPhase_Run_TaskRetryCount(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: "error", Signal: status.Failed},
		{Output: "error", Signal: status.Failed},
		{Output: "error", Signal: status.Failed},
	})
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{
		cfg:        Config{MaxIterations: 10},
		exec:       exec,
		log:        newMockLogger(""),
		planFile:   planFile,
		retryCount: 2,
	})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
	assert.Len(t, exec.RunCalls(), 3)
}

func TestTaskPhase_Run_NoUncompletedTasksStartsNoSession(t *testing.T) {
	archived := filepath.Join(t.TempDir(), "completed", "gone.md") // fs.ErrNotExist: the plan is already archived
	tests := []struct {
		name     string
		planFile func(t *testing.T) string
	}{
		{name: "every task ticked", planFile: func(t *testing.T) string {
			return writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [x] done\n### Task 2: second\n- [x] done")
		}},
		{name: "unchecked box outside task sections", planFile: func(t *testing.T) string {
			return writeTaskPhasePlan(t, "# Plan\n## Success criteria\n- [ ] Manual\n### Task 1: first\n- [x] done")
		}},
		{name: "plan file already archived", planFile: func(*testing.T) string { return archived }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			log := newMockLogger("progress.txt")
			exec := newTaskPhaseMockExecutor(nil)
			phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: tc.planFile(t), exec: exec, log: log})

			err := phase.Run(t.Context())

			require.NoError(t, err)
			assert.Empty(t, exec.RunCalls(), "no session starts when no task is open")
			assert.Empty(t, log.PrintSectionCalls(), "no task iteration section is printed")
			var logged bool
			for _, call := range log.PrintCalls() {
				logged = logged || strings.Contains(call.Format, "all tasks already completed")
			}
			assert.True(t, logged, "the skip is logged")
		})
	}
}

func TestTaskPhase_Run_UnparseablePlanStillRunsLoop(t *testing.T) {
	// a plan path that cannot be read as a file (a directory) is not a missing plan: it counts as open
	planFile := t.TempDir()
	log := newMockLogger("progress.txt")
	exec := newTaskPhaseMockExecutor([]executor.Result{{Signal: status.Failed}, {Signal: status.Failed}})
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: exec, log: log})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
	assert.NotEmpty(t, exec.RunCalls(), "the loop runs when the plan cannot be parsed")
}

func TestTaskPhase_Run_OpenTaskRunsLoopUntilCompleted(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	log := newMockLogger("progress.txt")
	exec := &executorMock{RunFunc: func(context.Context, string) executor.Result {
		tickPlan(t, planFile)
		return executor.Result{Output: "task done", Signal: status.Completed}
	}}
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: exec, log: log})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertTaskSectionPrinted(t, log, 1)
	for _, call := range log.PrintCalls() {
		assert.NotContains(t, call.Format, "all tasks already completed", "an open plan is not skipped")
	}
}

func TestTaskPhase_Run_UsesPlanTaskPosition(t *testing.T) {
	planContent := "# Plan\n### Task 1: setup\n- [x] done\n### Task 2: build\n- [ ] build it"
	planFile := writeTaskPhasePlan(t, planContent)
	log := newMockLogger("progress.txt")
	callCount := 0
	exec := &executorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		callCount++
		if callCount == 1 {
			updated := strings.ReplaceAll(planContent, "- [ ] build it", "- [x] build it")
			require.NoError(t, os.WriteFile(planFile, []byte(updated), 0o600))
			return executor.Result{Output: "task done", Signal: status.Completed}
		}
		return executor.Result{Error: errors.New("no more mock results")}
	}}
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 50}, planFile: planFile, exec: exec, log: log})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertTaskSectionPrinted(t, log, 2)
}

func TestTaskPhase_Run_BreakWithPauseResume(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1:\n- [ ] something")
	breakCh := make(chan struct{}, 1)
	pauseCalls := 0
	exec := &executorMock{RunFunc: func(ctx context.Context, _ string) executor.Result {
		if pauseCalls == 0 {
			breakCh <- struct{}{}
			<-ctx.Done()
			return executor.Result{Error: ctx.Err()}
		}
		tickPlan(t, planFile)
		return executor.Result{Output: "done", Signal: status.Completed}
	}}
	log := newMockLogger("progress.txt")
	runner := newTestRunner(testRunnerOpts{
		cfg:      Config{MaxIterations: 10, AppConfig: testAppConfig(t)},
		log:      log,
		execs:    Executors{Task: exec, External: newTaskPhaseMockExecutor(nil)},
		holder:   &status.PhaseHolder{},
		planFile: planFile,
	})
	phase, ok := runner.phases.task.(*taskPhase)
	require.True(t, ok)
	runner.SetBreakCh(breakCh)
	runner.SetPauseHandler(func(_ context.Context) bool { pauseCalls++; return true })

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Equal(t, 1, pauseCalls)
	assert.Len(t, exec.RunCalls(), 2)
}

func TestTaskPhase_Run_StickySignalDrainAfterPause(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1:\n- [ ] something")
	breakCh := make(chan struct{}, 1)
	pauseCalls := 0
	runCalls := 0
	exec := &executorMock{RunFunc: func(ctx context.Context, _ string) executor.Result {
		runCalls++
		if runCalls == 1 {
			breakCh <- struct{}{}
			<-ctx.Done()
			return executor.Result{Error: ctx.Err()}
		}
		tickPlan(t, planFile)
		return executor.Result{Output: "done", Signal: status.Completed}
	}}
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: exec, log: newMockLogger("")})
	phase.deps.BreakCh = breakCh
	phase.deps.PauseHandler = func(_ context.Context) bool {
		pauseCalls++
		breakCh <- struct{}{}
		return true
	}

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Equal(t, 1, pauseCalls)
	assert.Len(t, exec.RunCalls(), 2)
}

func TestTaskPhase_Run_BreakAbort(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1:\n- [ ] something")
	breakCh := make(chan struct{}, 1)
	exec := &executorMock{RunFunc: func(ctx context.Context, _ string) executor.Result {
		breakCh <- struct{}{}
		<-ctx.Done()
		return executor.Result{Error: ctx.Err()}
	}}
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: planFile, exec: exec, log: newMockLogger("")})
	phase.deps.BreakCh = breakCh

	err := phase.Run(t.Context())

	require.ErrorIs(t, err, ErrUserAborted)
	assert.Len(t, exec.RunCalls(), 1)
}

func TestTaskPhase_Run_TimeoutBacksOffThenContinues(t *testing.T) {
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	calls := 0
	// the scripted policy still calls the executor; the second session finishes the task
	exec := &executorMock{RunFunc: func(context.Context, string) executor.Result {
		calls++
		if calls == 2 {
			tickPlan(t, planFile)
		}
		return executor.Result{}
	}}
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{
		cfg:      Config{MaxIterations: 10},
		exec:     exec,
		log:      newMockLogger(""),
		planFile: planFile,
	})
	policy := newScriptedTestPolicy(phase.log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "task done", Signal: status.Completed}},
	)
	phase.policy = policy

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assert.Equal(t, []time.Duration{retryBackoff}, policy.sleepCalls, "timeout retry waits the backoff once")
}

// tickPlan ticks every checkbox of the plan file, like a task session that finished its work.
func tickPlan(t *testing.T, planFile string) {
	t.Helper()
	data, err := os.ReadFile(planFile) //nolint:gosec // test-controlled path
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(planFile, []byte(strings.ReplaceAll(string(data), "- [ ]", "- [x]")), 0o600))
}

func TestTaskPhase_SessionTimeout(t *testing.T) {
	appCfg := testAppConfig(t)
	appCfg.SessionTimeout = 3 * time.Minute
	planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
	phase := taskPhaseFromRunner(t, taskPhaseTestOpts{
		cfg: Config{MaxIterations: 5, AppConfig: appCfg}, planFile: planFile, exec: newTaskPhaseMockExecutor(nil),
	})

	t.Run("configured timeout", func(t *testing.T) {
		assert.Equal(t, 3*time.Minute, phase.sessionTimeout())
	})

	t.Run("no app config", func(t *testing.T) {
		phase.cfg.AppConfig = nil
		assert.Zero(t, phase.sessionTimeout())
	})
}

func TestTaskPhase_AfterTimeout(t *testing.T) {
	tests := []struct {
		name        string
		roundHead   string
		headNow     *gitCheckerMock // nil: no git checker wired
		wantKept    bool
		wantTimeout bool // the kept round marks the session as timed out once
	}{
		{name: "unchanged head keeps the round", roundHead: testHeadA, headNow: headSequence(testHeadA), wantKept: true, wantTimeout: true},
		{name: "moved head drops the round", roundHead: testHeadA, headNow: headSequence(testHeadB)},
		{name: "unknown head now drops the round", roundHead: testHeadA, headNow: nil},
		{name: "unknown head at round start drops the round", roundHead: "", headNow: headSequence(testHeadA)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			planFile := writeTaskPhasePlan(t, "# Plan\n### Task 1: first\n- [ ] todo")
			sessions, _ := scriptedSessions(t, true, []string{"id-1"}, executor.Result{})
			phase := taskPhaseFromRunner(t, taskPhaseTestOpts{cfg: Config{MaxIterations: 5}, planFile: planFile, exec: sessions})
			if tc.headNow != nil {
				phase.git.deps.Git = tc.headNow
			}
			round := newSessionRound(t.Context(), sessions, 0, resumeTaskPrompt, phase.log, status.PhaseTask)
			round.Run(t.Context(), "full prompt") // gives the round a session id

			got := phase.afterTimeout(round, tc.roundHead)

			if !tc.wantKept {
				assert.Nil(t, got)
				return
			}
			require.Same(t, round, got)
			assert.Equal(t, tc.wantTimeout, got.timedOut)
			assert.Equal(t, "id-1", got.id, "the first timeout keeps the session for a resume")
		})
	}
}

func TestResumeTaskPrompt_DoesNotDemandSignal(t *testing.T) {
	assert.NotContains(t, resumeTaskPrompt, "<<<RALPHEX:")
	assert.Contains(t, resumeTaskPrompt, "read it again", "the plan file may show boxes the session already ticked")
}

// memTaskWorld is a task phase with an in-memory round: a HEAD reader and a branch reader, no session
// store. a test changes head, branch or the plan between two calls of the executor to simulate the
// outside changes that the guard of a kept round must see.
type memTaskWorld struct {
	t         *testing.T
	planFile  string
	head      string
	branch    string
	branchErr error
	log       *mockLogger
}

const memTaskPlan = "# Plan\n### Task 1: first\n- [ ] a\n- [ ] b\n### Task 2: second\n- [ ] c\n"

func newMemTaskWorld(t *testing.T, planContent string) *memTaskWorld {
	t.Helper()
	return &memTaskWorld{
		t: t, planFile: writeTaskPhasePlan(t, planContent), head: testHeadA, branch: "feature",
		log: newMockLogger("progress.txt"),
	}
}

// phase builds the task phase. scripted results, when given, replace what the executor returns, which
// is how a test makes an iteration time out.
func (w *memTaskWorld) phase(exec Executor, scripted ...ExecutionResult) *TaskPhase {
	w.t.Helper()
	phase := taskPhaseFromRunner(w.t, taskPhaseTestOpts{cfg: Config{MaxIterations: 10}, planFile: w.planFile, exec: exec, log: w.log})
	phase.deps.Git = &gitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }}
	phase.deps.Branch = branchFunc(func() (string, error) { return w.branch, w.branchErr })
	if len(scripted) > 0 {
		phase.policy = newScriptedTestPolicy(w.log, scripted...)
	}
	return phase
}

// edit replaces text in the plan file, like a session that ticks a box or a user who edits the plan.
func (w *memTaskWorld) edit(oldText, newText string) {
	w.t.Helper()
	editPlanFile(w.t, w.planFile, oldText, newText)
}

// tickAll ticks every open box of the plan, like a session that finishes all its work.
func (w *memTaskWorld) tickAll() {
	w.t.Helper()
	tickAllPlanBoxes(w.t, w.planFile)
}

// editPlanFile replaces the first occurrence of oldText in the plan file at path.
func editPlanFile(t *testing.T, path, oldText, newText string) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // the test passes the path of the plan file it created
	require.NoError(t, err)
	require.Contains(t, string(data), oldText)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), oldText, newText, 1)), 0o600))
}

// tickAllPlanBoxes ticks every open box of the plan file at path.
func tickAllPlanBoxes(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // the test passes the path of the plan file it created
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(string(data), "[ ]", "[x]")), 0o600))
}

// beforeCall runs fn at the start of the RunSession call with the given zero-based index.
func beforeCall(mock *mocks.SessionExecutorMock, index int, fn func()) {
	mock.RunSessionFunc = wrapRunSession(mock.RunSessionFunc, index, func(context.Context) { fn() })
}

// assertSessionCalls checks the session spec and the prompt kind of every call. a resumed call must
// carry the short task resume prompt, any other call the full task prompt.
func assertSessionCalls(t *testing.T, calls *[]sessionCall, want ...executor.SessionSpec) {
	t.Helper()
	require.Len(t, *calls, len(want))
	for i, spec := range want {
		assert.Equal(t, spec, (*calls)[i].spec, "call %d", i)
		if spec.Resume {
			assert.Equal(t, resumeTaskPrompt, (*calls)[i].prompt, "call %d", i)
		} else {
			assert.Equal(t, "task prompt", (*calls)[i].prompt, "call %d", i)
		}
	}
}

func TestTaskPhase_Run_InMemoryRound(t *testing.T) {
	failed := executor.Result{Signal: status.Failed}
	done := executor.Result{Signal: status.Completed}

	t.Run("FAILED retry resumes the same session", func(t *testing.T) {
		w := newMemTaskWorld(t, memTaskPlan)
		sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, failed, done)
		beforeCall(sessions, 1, w.tickAll)

		require.NoError(t, w.phase(sessions).Run(t.Context()))

		assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-1", Resume: true})
	})

	t.Run("two timeouts resume once and then start a new session", func(t *testing.T) {
		w := newMemTaskWorld(t, memTaskPlan)
		sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, executor.Result{}, executor.Result{})
		beforeCall(sessions, 2, w.tickAll)

		phase := w.phase(sessions, ExecutionResult{TimedOut: true}, ExecutionResult{TimedOut: true}, ExecutionResult{Result: done})
		require.NoError(t, phase.Run(t.Context()))

		assertSessionCalls(t, calls,
			executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-1", Resume: true}, executor.SessionSpec{ID: "id-2"})
	})

	t.Run("timeout with a moved HEAD starts a new session", func(t *testing.T) {
		w := newMemTaskWorld(t, memTaskPlan)
		sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{}, executor.Result{})
		beforeCall(sessions, 0, func() { w.head = testHeadB }) // the timed-out session committed
		beforeCall(sessions, 1, w.tickAll)

		phase := w.phase(sessions, ExecutionResult{TimedOut: true}, ExecutionResult{Result: done})
		require.NoError(t, phase.Run(t.Context()))

		assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-2"})
	})

	t.Run("a normal end starts a new session for the next iteration", func(t *testing.T) {
		tests := []struct {
			name string
			tick func(w *memTaskWorld) // what the first session did to the plan
		}{
			{name: "box ticked, same task", tick: func(w *memTaskWorld) { w.edit("- [ ] a", "- [x] a") }},
			{name: "task finished, next task", tick: func(w *memTaskWorld) { w.edit("- [ ] a", "- [x] a"); w.edit("- [ ] b", "- [x] b") }},
			{name: "nothing ticked", tick: func(*memTaskWorld) {}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				w := newMemTaskWorld(t, memTaskPlan)
				sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{Output: "worked"}, done)
				beforeCall(sessions, 0, func() { tc.tick(w) })
				beforeCall(sessions, 1, w.tickAll) // the second session finishes every box

				require.NoError(t, w.phase(sessions).Run(t.Context()))

				assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-2"})
			})
		}
	})

	t.Run("completion signal with boxes left starts a new session", func(t *testing.T) {
		w := newMemTaskWorld(t, memTaskPlan)
		sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, done, done)
		beforeCall(sessions, 1, w.tickAll)

		require.NoError(t, w.phase(sessions).Run(t.Context()))

		assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-2"})
		assert.Contains(t, logLines(w.log), "warning: completion signal received but plan still has [ ] items, continuing...")
	})

	t.Run("exhausted FAILED retries return the error", func(t *testing.T) {
		w := newMemTaskWorld(t, memTaskPlan)
		sessions, calls := scriptedSessions(t, true, []string{"id-1"}, failed, failed)

		err := w.phase(sessions).Run(t.Context())

		require.ErrorContains(t, err, "FAILED signal")
		assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-1", Resume: true})
	})
}

func TestTaskPhase_Run_InMemoryRoundGuard(t *testing.T) {
	failed := executor.Result{Signal: status.Failed}
	done := executor.Result{Signal: status.Completed}
	// a change made while the first session ran, and whether the retry that follows may still resume
	changes := []struct {
		name       string
		change     func(w *memTaskWorld)
		wantResume bool
	}{
		{name: "only a checkbox tick", change: func(w *memTaskWorld) { w.edit("- [ ] a", "- [x] a") }, wantResume: true},
		{name: "plan text edited", change: func(w *memTaskWorld) { w.edit("- [ ] b", "- [ ] b changed") }},
		{name: "branch changed", change: func(w *memTaskWorld) { w.branch = "other" }},
		{name: "branch unreadable", change: func(w *memTaskWorld) { w.branchErr = errors.New("no branch") }},
		{name: "HEAD moved", change: func(w *memTaskWorld) { w.head = testHeadB }},
		{name: "task finished, position changed", change: func(w *memTaskWorld) { w.edit("- [ ] a", "- [x] a"); w.edit("- [ ] b", "- [x] b") }},
		{name: "plan file gone", change: func(w *memTaskWorld) { require.NoError(t, os.Remove(w.planFile)) }},
	}
	retries := []struct {
		name string
		// scripted results of the first and the second iteration, nil lets the executor results decide
		scripted []ExecutionResult
		first    executor.Result
	}{
		{name: "FAILED retry", first: failed},
		{name: "timeout retry", scripted: []ExecutionResult{{TimedOut: true}, {Result: done}}, first: executor.Result{}},
	}

	for _, rt := range retries {
		for _, ch := range changes {
			t.Run(rt.name+" after "+ch.name, func(t *testing.T) {
				w := newMemTaskWorld(t, memTaskPlan)
				sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, rt.first, done)
				beforeCall(sessions, 0, func() { ch.change(w) })
				beforeCall(sessions, 1, func() {
					// the retry finishes the plan, whatever state the first session left
					if _, err := os.Stat(w.planFile); err != nil {
						require.NoError(t, os.WriteFile(w.planFile, []byte("# Plan\n### Task 1: first\n- [x] a\n"), 0o600))
						return
					}
					w.tickAll()
				})

				require.NoError(t, w.phase(sessions, rt.scripted...).Run(t.Context()))

				second := executor.SessionSpec{ID: "id-2"}
				if ch.wantResume {
					second = executor.SessionSpec{ID: "id-1", Resume: true}
				}
				assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, second)
			})
		}
	}
}

func TestTaskPhase_Run_NonSessionExecutorKeepsOldBehavior(t *testing.T) {
	w := newMemTaskWorld(t, memTaskPlan)
	exec := newTaskPhaseMockExecutor([]executor.Result{{Signal: status.Failed}, {Signal: status.Failed}})

	require.Error(t, w.phase(exec).Run(t.Context()))

	calls := exec.RunCalls()
	require.Len(t, calls, 2)
	assert.Equal(t, "task prompt", calls[0].Prompt)
	assert.Equal(t, "task prompt", calls[1].Prompt, "an executor that cannot resume gets the full prompt on a retry")
}

func TestTaskPhase_Run_SessionExecutorThatCannotResumeKeepsOldBehavior(t *testing.T) {
	w := newMemTaskWorld(t, memTaskPlan)
	exec := &mocks.SessionExecutorMock{
		CanResumeFunc: func() bool { return false },
		RunFunc:       func(context.Context, string) executor.Result { return executor.Result{Signal: status.Failed} },
	}
	phase := w.phase(exec)
	phase.deps.Sessions = &mocks.SessionStoreMock{} // fails on any call

	require.Error(t, phase.Run(t.Context()))

	assert.Len(t, exec.RunCalls(), 2)
	assert.Empty(t, exec.RunSessionCalls())
	for _, call := range exec.RunCalls() {
		assert.Equal(t, "task prompt", call.Prompt)
	}
}

func TestTaskPhase_Run_UnknownPositionPersistsNothing(t *testing.T) {
	// a plan without task sections has no task position: every session is new and no record is touched
	w := newMemTaskWorld(t, "# Plan\n- [ ] todo\n")
	sessions, calls := scriptedSessions(t, true, []string{"id-1", "id-2"}, executor.Result{Signal: status.Failed}, executor.Result{Signal: status.Completed})
	beforeCall(sessions, 1, func() { w.edit("- [ ] todo", "- [x] todo") })
	phase := w.phase(sessions)
	phase.deps.Sessions = &mocks.SessionStoreMock{} // fails on any call

	require.NoError(t, phase.Run(t.Context()))

	assertSessionCalls(t, calls, executor.SessionSpec{ID: "id-1"}, executor.SessionSpec{ID: "id-2"})
}

// task 1 is finished in this plan, so the first open task is task 2.
const taskPlanTask1Done = "# Plan\n### Task 1: first\n- [x] a\n- [x] b\n### Task 2: second\n- [ ] c\n"

// taskWorld is the state a restarted ralphex finds again for the task phase: the record file, the plan
// file, the branch and HEAD. a test builds one task phase for each simulated process on the same world.
// the phases share only the world, and the real session store keeps the record between them.
type taskWorld struct {
	*roundWorld
	t        *testing.T
	planFile string
	appCfg   *config.Config
	sessions SessionStore // the store the phases get: the real one, unless a test swaps or removes it
	noGit    bool         // the phases get no git checker, so HEAD is unknown
	noBranch bool         // the phases get no branch reader
	maxIter  int
	breakCh  chan struct{}                  // Ctrl+\ arrives here
	pause    func(ctx context.Context) bool // the pause handler of the phases, nil for none
	scripted []ExecutionResult              // scripted policy verdicts, for a session that times out
}

func newTaskWorld(t *testing.T, planContent string) *taskWorld {
	t.Helper()
	w := &taskWorld{
		roundWorld: newRoundWorld(t), t: t, planFile: writeTaskPhasePlan(t, planContent),
		appCfg: testAppConfig(t), maxIter: 10, breakCh: make(chan struct{}, 1),
	}
	w.sessions = w.store
	return w
}

// phase builds the task phase of one simulated process.
func (w *taskWorld) phase(exec Executor, log *mockLogger) *TaskPhase {
	w.t.Helper()
	deps := &Deps{Sessions: w.sessions, BreakCh: w.breakCh, PauseHandler: w.pause}
	if !w.noBranch {
		deps.Branch = branchFunc(func() (string, error) { return w.branch, nil })
	}
	if !w.noGit {
		deps.Git = &gitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }}
	}
	return NewTaskPhase(TaskPhaseOpts{
		Cfg: Config{MaxIterations: w.maxIter, AppConfig: w.appCfg}, Log: log, Exec: exec,
		Policy: newScriptedTestPolicy(log, w.scripted...), Prompts: testPrompts{}, Locator: testLocator{path: w.planFile},
		Deps: deps, Breaks: NewBreakController(deps), Git: NewGitState(deps, log), RetryCount: 1,
	})
}

// edit replaces text in the plan file, like a session that ticks a box or a user who edits the plan.
func (w *taskWorld) edit(oldText, newText string) {
	w.t.Helper()
	editPlanFile(w.t, w.planFile, oldText, newText)
}

// tickAll ticks every open box of the plan, like a session that finishes all its work.
func (w *taskWorld) tickAll() {
	w.t.Helper()
	tickAllPlanBoxes(w.t, w.planFile)
}

// interrupted runs process one: its session changes the plan with tick (nil for no change) and then dies
// with an error. the record stays (id idA) and is returned.
func (w *taskWorld) interrupted(t *testing.T, tick func(w *taskWorld)) session.Record {
	t.Helper()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	if tick != nil {
		beforeCall(sessions, 0, func() { tick(w) })
	}
	require.Error(t, w.phase(sessions, newMockLogger("")).Run(t.Context()))
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	return rec
}

// afterCall runs fn at the end of the RunSession call with the given zero-based index, before the
// result goes back to the phase.
func afterCall(mock *mocks.SessionExecutorMock, index int, fn func()) {
	inner := mock.RunSessionFunc
	n := 0
	mock.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		call := n
		n++
		res := inner(ctx, prompt, spec)
		if call == index {
			fn()
		}
		return res
	}
}

// breakDuringCall makes the RunSession call with the given zero-based index end like a Ctrl+\ break:
// the session starts and reports its id, the break arrives, and the call returns once the iteration
// context is canceled, with the context error as the executor does.
func breakDuringCall(mock *mocks.SessionExecutorMock, index int, breakCh chan<- struct{}) {
	inner := mock.RunSessionFunc
	n := 0
	mock.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		call := n
		n++
		res := inner(ctx, prompt, spec)
		if call != index {
			return res
		}
		breakCh <- struct{}{}
		<-ctx.Done()
		res.Error = ctx.Err()
		return res
	}
}

// finishRestart runs process two over the world: the session starts, checks the record with check (when
// set) at its start, ticks every box and ends with the completion signal.
func (w *taskWorld) finishRestart(t *testing.T, log *mockLogger, check func()) (*mocks.SessionExecutorMock, *[]sessionCall) {
	t.Helper()
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "done", Signal: status.Completed})
	beforeCall(sessions, 0, func() {
		if check != nil {
			check()
		}
		w.tickAll()
	})
	require.NoError(t, w.phase(sessions, log).Run(t.Context()))
	return sessions, calls
}

func TestTaskPhase_RestartResumesInterruptedTask(t *testing.T) {
	tests := []struct {
		name string
		tick func(w *taskWorld) // what the first session did to the plan before it died
	}{
		{name: "plan unchanged"},
		{name: "after a partial tick", tick: func(w *taskWorld) { w.edit("- [ ] a", "- [x] a") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			rec := w.interrupted(t, tc.tick)
			require.Equal(t, "task-1", rec.Step)

			log := newMockLogger("")
			sessions, calls := w.finishRestart(t, log, nil)

			assertSessionCalls(t, calls, executor.SessionSpec{ID: idA, Resume: true})
			assert.Empty(t, sessions.NewSessionIDCalls(), "a resumed task starts no new session")
			assertLine(t, log, "resuming the interrupted task session of the previous run")
			assertNoLineWith(t, log, "not resumed")
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t) // the completion signal deletes the record
		})
	}
}

func TestTaskPhase_RestartMismatchStartsFresh(t *testing.T) {
	changes := []struct {
		name       string
		plan       string // the plan of the world, memTaskPlan when empty
		recordStep string // the step of the record that process one leaves, task-1 when empty
		change     func(w *taskWorld)
		reason     string
	}{
		{name: "plan text edited", change: func(w *taskWorld) { w.edit("- [ ] b", "- [ ] b changed") }, reason: "plan changed"},
		{name: "branch changed", change: func(w *taskWorld) { w.branch = "other-branch" }, reason: "branch changed"},
		{name: "HEAD moved", change: func(w *taskWorld) { w.head = "head-2" }, reason: "HEAD changed"},
		{
			name: "record of task 2, task 1 is current", plan: taskPlanTask1Done, recordStep: "task-2",
			change: func(w *taskWorld) { w.edit("- [x] a", "- [ ] a"); w.edit("- [x] b", "- [ ] b") }, reason: "step changed",
		},
		{
			name:   "task 1 finished since the record",
			change: func(w *taskWorld) { w.edit("- [ ] a", "- [x] a"); w.edit("- [ ] b", "- [x] b") }, reason: "step changed",
		},
		{name: "another executor", change: func(w *taskWorld) { w.appCfg.Executor = config.ExecutorCodex }, reason: "executor changed"},
		{name: "another command", change: func(w *taskWorld) { w.appCfg.ClaudeCommand = "agrouter" }, reason: "command changed"},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, cmp.Or(tc.plan, memTaskPlan))
			rec := w.interrupted(t, nil)
			require.Equal(t, cmp.Or(tc.recordStep, "task-1"), rec.Step)
			tc.change(w)

			log := newMockLogger("")
			sessions, calls := w.finishRestart(t, log, func() { w.noRecord(t) }) // the old record is gone before the new session starts

			assertSessionCalls(t, calls, executor.SessionSpec{ID: idB})
			assert.Len(t, sessions.NewSessionIDCalls(), 1)
			assertLine(t, log, "previous task session not resumed: "+tc.reason)
			assertNoLineWith(t, log, "resuming")
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t)
		})
	}
}

func TestTaskPhase_Run_PauseResumesOrStartsFresh(t *testing.T) {
	tests := []struct {
		name   string
		change func(w *taskWorld) // what the pause handler does while the phase is paused
		reason string             // why the session is not resumed, empty when it resumes
	}{
		{name: "plan unchanged"},
		{name: "handler only ticks a box", change: func(w *taskWorld) { w.edit("- [ ] a", "- [x] a") }},
		{name: "handler edits the plan text", change: func(w *taskWorld) { w.edit("- [ ] b", "- [ ] b changed") }, reason: "plan changed"},
		{name: "handler switches the branch", change: func(w *taskWorld) { w.branch = "other-branch" }, reason: "branch changed"},
		{name: "handler commits", change: func(w *taskWorld) { w.head = "head-2" }, reason: "HEAD changed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			pauses := 0
			w.pause = func(context.Context) bool {
				pauses++
				if tc.change != nil {
					tc.change(w)
				}
				return true
			}
			sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.Completed})
			breakDuringCall(sessions, 0, w.breakCh)
			second := executor.SessionSpec{ID: idA, Resume: true}
			if tc.reason != "" {
				second = executor.SessionSpec{ID: idB}
			}
			beforeCall(sessions, 1, func() {
				if tc.reason != "" {
					w.noRecord(t) // the old record is gone before the new session starts
				}
				w.tickAll()
			})
			log := newMockLogger("")

			require.NoError(t, w.phase(sessions, log).Run(t.Context()))

			assert.Equal(t, 1, pauses)
			assertSessionCalls(t, calls, executor.SessionSpec{ID: idA}, second)
			assertLine(t, log, "session interrupted by break signal")
			if tc.reason == "" {
				assertLine(t, log, "resuming the interrupted task session of the previous run")
				assertNoLineWith(t, log, "not resumed")
			} else {
				assertLine(t, log, "previous task session not resumed: "+tc.reason)
				assertNoLineWith(t, log, "resuming")
			}
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t)
		})
	}
}

func TestTaskPhase_Run_PauseThenAbortKeepsRecord(t *testing.T) {
	tests := []struct {
		name  string
		pause func(context.Context) bool
	}{
		{name: "handler declines", pause: func(context.Context) bool { return false }},
		{name: "no handler"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			w.pause = tc.pause
			sessions, calls := scriptedSessions(t, true, []string{idA}, executor.Result{})
			breakDuringCall(sessions, 0, w.breakCh)

			err := w.phase(sessions, newMockLogger("")).Run(t.Context())

			require.ErrorIs(t, err, ErrUserAborted)
			assertSessionCalls(t, calls, executor.SessionSpec{ID: idA})
			rec := w.record(t)
			assert.Equal(t, idA, rec.SessionID)
			assert.Equal(t, "task-1", rec.Step)

			// the next process picks the aborted task up again
			w.pause = nil
			log := newMockLogger("")
			_, resumed := w.finishRestart(t, log, nil)
			assertSessionCalls(t, resumed, executor.SessionSpec{ID: idA, Resume: true})
			assertLine(t, log, "resuming the interrupted task session of the previous run")
		})
	}
}

// ends of a task iteration: a pause, an abort and the errors keep the record for a restart, and the ends
// that finish a session delete it.
func TestTaskPhase_Run_EndsKeepOrClearRecord(t *testing.T) {
	failed := executor.Result{Signal: status.Failed}
	tests := []struct {
		name     string
		results  []executor.Result
		scripted []ExecutionResult
		maxIter  int
		setup    func(t *testing.T, w *taskWorld, sessions *mocks.SessionExecutorMock, cancel context.CancelFunc)
		wantErr  string // substring of the error, empty for no error
		errIs    error
		kept     bool // the record stays
		timedOut bool // the kept record is marked as timed out
	}{
		{
			name: "canceled phase context", results: []executor.Result{{}}, kept: true, errIs: context.Canceled,
			setup: func(_ *testing.T, _ *taskWorld, sessions *mocks.SessionExecutorMock, cancel context.CancelFunc) {
				afterCall(sessions, 0, cancel) // a wrapper can still exit 0 with an empty result after a SIGTERM
			},
		},
		{name: "executor error", results: []executor.Result{{Error: errors.New("signal: killed")}}, kept: true, wantErr: "claude execution"},
		{
			name: "pattern error", kept: true, wantErr: "pattern handling",
			results: []executor.Result{{Error: &executor.PatternMatchError{Pattern: "usage limit", HelpCmd: "claude /usage"}}},
		},
		{
			name: "limit pattern error", kept: true, wantErr: "pattern handling",
			results: []executor.Result{{Error: &executor.LimitPatternError{Pattern: "rate limit", HelpCmd: "claude /usage"}}},
		},
		{
			name: "timeout", results: []executor.Result{{}}, scripted: []ExecutionResult{{TimedOut: true}}, maxIter: 1,
			wantErr: "max iterations", kept: true, timedOut: true,
		},
		{name: "normal iteration end", results: []executor.Result{{Output: "worked"}}, maxIter: 1, wantErr: "max iterations"},
		{
			name: "completion signal", results: []executor.Result{{Signal: status.Completed}},
			setup: func(_ *testing.T, w *taskWorld, sessions *mocks.SessionExecutorMock, _ context.CancelFunc) {
				beforeCall(sessions, 0, w.tickAll)
			},
		},
		{
			name: "exhausted FAILED retry", results: []executor.Result{failed, failed}, wantErr: "FAILED signal",
			setup: func(t *testing.T, w *taskWorld, sessions *mocks.SessionExecutorMock, _ context.CancelFunc) {
				// while the retry is pending the record stays, so a restart during the backoff could resume
				beforeCall(sessions, 1, func() { assert.Equal(t, idA, w.record(t).SessionID) })
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			w.scripted = tc.scripted
			if tc.maxIter > 0 {
				w.maxIter = tc.maxIter
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sessions, _ := scriptedSessions(t, true, []string{idA, idB}, tc.results...)
			if tc.setup != nil {
				tc.setup(t, w, sessions, cancel)
			}

			err := w.phase(sessions, newMockLogger("")).Run(ctx)

			if tc.wantErr == "" && tc.errIs == nil {
				require.NoError(t, err)
			}
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			}
			if tc.errIs != nil {
				require.ErrorIs(t, err, tc.errIs)
			}
			if !tc.kept {
				w.noRecord(t)
				return
			}
			rec := w.record(t)
			assert.Equal(t, idA, rec.SessionID)
			assert.Equal(t, "task-1", rec.Step)
			assert.Equal(t, tc.timedOut, rec.TimedOut)
		})
	}
}

// a user abort during the backoff sleep keeps the record when the task is not finished (timeout retry,
// FAILED retry), and finds no record when the iteration already ended normally (Done runs before the sleep).
func TestTaskPhase_Run_InterruptedSleepKeepsOrClearsRecord(t *testing.T) {
	tests := []struct {
		name     string
		results  []executor.Result
		scripted []ExecutionResult
		kept     bool
		timedOut bool
	}{
		{name: "timeout retry sleep", results: []executor.Result{{}}, scripted: []ExecutionResult{{TimedOut: true}}, kept: true, timedOut: true},
		{name: "FAILED retry sleep", results: []executor.Result{{Signal: status.Failed}}, kept: true},
		{name: "normal end sleep", results: []executor.Result{{Output: "worked"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			w.scripted = tc.scripted
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sessions, _ := scriptedSessions(t, true, []string{idA, idB}, tc.results...)
			log := newMockLogger("")
			phase := w.phase(sessions, log)
			phase.policy = &abortingSleepPolicy{testPolicy: newScriptedTestPolicy(log, tc.scripted...), cancel: cancel}

			require.ErrorContains(t, phase.Run(ctx), "interrupted")

			if !tc.kept {
				w.noRecord(t)
				return
			}
			rec := w.record(t)
			assert.Equal(t, idA, rec.SessionID)
			assert.Equal(t, "task-1", rec.Step)
			assert.Equal(t, tc.timedOut, rec.TimedOut)
		})
	}
}

// task 1 ends normally and the plan shows it ticked: task 2 starts a new session with the full prompt,
// and the record holds the step of task 2.
func TestTaskPhase_Run_NextTaskAfterTickStartsNewSession(t *testing.T) {
	w := newTaskWorld(t, memTaskPlan)
	sessions, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{Output: "task 1 done"}, executor.Result{Error: errors.New("signal: killed")})
	beforeCall(sessions, 0, func() { w.edit("- [ ] a", "- [x] a"); w.edit("- [ ] b", "- [x] b") })
	beforeCall(sessions, 1, func() { w.noRecord(t) }) // the finished task left no record behind
	log := newMockLogger("")

	require.Error(t, w.phase(sessions, log).Run(t.Context())) // the second session dies

	assertSessionCalls(t, calls, executor.SessionSpec{ID: idA}, executor.SessionSpec{ID: idB})
	rec := w.record(t)
	assert.Equal(t, idB, rec.SessionID)
	assert.Equal(t, "task-2", rec.Step)
	assertNoLineWith(t, log, "resuming")
	assertNoSessionID(t, log, idA, idB)
}

// a phase that cannot persist never reads, writes or deletes a record, and a pause there starts a fresh
// session. a SessionStoreMock without functions fails the test on any call.
func TestTaskPhase_Run_WithoutPersistenceTouchesNoRecord(t *testing.T) {
	tests := []struct {
		name  string
		setup func(w *taskWorld)
	}{
		{name: "no session store", setup: func(w *taskWorld) { w.sessions = nil }},
		{name: "no branch reader", setup: func(w *taskWorld) { w.noBranch = true; w.sessions = &mocks.SessionStoreMock{} }},
		{name: "no git checker", setup: func(w *taskWorld) { w.noGit = true; w.sessions = &mocks.SessionStoreMock{} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTaskWorld(t, memTaskPlan)
			tc.setup(w)
			w.pause = func(context.Context) bool { return true }
			sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.Completed})
			breakDuringCall(sessions, 0, w.breakCh)
			beforeCall(sessions, 1, w.tickAll)
			log := newMockLogger("")

			require.NoError(t, w.phase(sessions, log).Run(t.Context()))

			assertSessionCalls(t, calls, executor.SessionSpec{ID: idA}, executor.SessionSpec{ID: idB})
			assertNoLineWith(t, log, "resuming")
			assertNoLineWith(t, log, "not resumed")
			w.noRecord(t) // the real store of the world was never written
		})
	}
}

// a process without git cannot match a record, so it leaves the record of an earlier process alone.
func TestTaskPhase_RestartWithoutGitLeavesRecordAlone(t *testing.T) {
	w := newTaskWorld(t, memTaskPlan)
	w.interrupted(t, nil)
	w.noGit = true

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.Completed})
	beforeCall(sessions, 0, w.tickAll)
	require.NoError(t, w.phase(sessions, log).Run(t.Context()))

	assertSessionCalls(t, calls, executor.SessionSpec{ID: idB})
	assertNoLineWith(t, log, "resuming")
	assertNoLineWith(t, log, "not resumed")
	assert.Equal(t, idA, w.record(t).SessionID, "the record was neither read nor deleted")
}

func writeTaskPhasePlan(t *testing.T, content string) string {
	t.Helper()
	planFile := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(content), 0o600))
	return planFile
}

func assertTaskSectionPrinted(t *testing.T, log *mockLogger, iteration int) {
	t.Helper()
	for _, call := range log.PrintSectionCalls() {
		if call.Section.Iteration == iteration && strings.Contains(call.Section.Label, "task iteration") {
			return
		}
	}
	t.Fatalf("task section %d was not printed", iteration)
}

type taskPhase = TaskPhase
type reviewPhase = ReviewPhase
type externalReviewPhase = ExternalReviewPhase
type finalizePhase = FinalizePhase
type planCreationPhase = PlanCreationPhase

type Executors struct {
	Task     Executor
	Review   Executor
	External Executor
	Custom   *executor.CustomExecutor
}

type Runner struct {
	phases runnerPhases
	deps   *Deps
}

type runnerPhases struct {
	task         any
	review       any
	external     any
	finalize     any
	planCreation any
}

type testRunnerOpts struct {
	cfg            Config
	log            *mockLogger
	execs          Executors
	holder         *status.PhaseHolder
	planFile       string
	iterationDelay time.Duration
	retryCount     int
}

func newTestRunner(opts testRunnerOpts) *Runner {
	iterDelay := opts.iterationDelay
	retryCount := 1
	if opts.retryCount > 0 {
		retryCount = opts.retryCount
	}
	review := opts.execs.Review
	if review == nil {
		review = opts.execs.Task
	}
	deps := &Deps{}
	breaks := NewBreakController(deps)
	git := NewGitState(deps, opts.log)
	policy := newTestPolicy(opts.cfg, opts.log)
	prompts := testPrompts{}
	locator := testLocator{path: opts.planFile}

	task := NewTaskPhase(TaskPhaseOpts{
		Cfg: opts.cfg, Log: opts.log, Exec: opts.execs.Task, Policy: policy, Prompts: prompts,
		Locator: locator, Deps: deps, Breaks: breaks, Git: git, IterationDelay: iterDelay, RetryCount: retryCount,
	})
	reviewPhase := NewReviewPhase(ReviewPhaseOpts{
		Cfg: opts.cfg, Log: opts.log, Exec: review, Policy: policy, Prompts: prompts,
		Git: git, PhaseHolder: opts.holder, IterationDelay: iterDelay, Deps: deps, Locator: locator,
	})
	external := NewExternalReviewPhase(ExternalReviewPhaseOpts{
		Cfg: opts.cfg, Log: opts.log, External: opts.execs.External, Custom: opts.execs.Custom, Review: review,
		Policy: policy, Prompts: prompts, Breaks: breaks, Git: git, PhaseHolder: opts.holder, IterationDelay: iterDelay,
		Deps: deps, Locator: locator,
	})
	finalize := NewFinalizePhase(FinalizePhaseOpts{
		Cfg: opts.cfg, Log: opts.log, Exec: review, Policy: policy, Prompts: prompts, PhaseHolder: opts.holder,
		Git: git, Deps: deps, Locator: locator,
	})
	planCreation := NewPlanCreationPhase(PlanCreationPhaseOpts{
		Cfg: opts.cfg, Log: opts.log, Exec: opts.execs.Task, Policy: policy, Prompts: prompts,
		Deps: deps, PhaseHolder: opts.holder, IterationDelay: iterDelay,
	})

	return &Runner{phases: runnerPhases{task: task, review: reviewPhase, external: external, finalize: finalize, planCreation: planCreation}, deps: deps}
}

func (r *Runner) SetInputCollector(c InputCollector) {
	r.deps.InputCollector = c
}

func (r *Runner) SetGitChecker(g GitChecker) {
	r.deps.Git = g
}

func (r *Runner) SetBreakCh(ch <-chan struct{}) {
	r.deps.BreakCh = ch
}

func (r *Runner) SetPauseHandler(fn func(context.Context) bool) {
	r.deps.PauseHandler = fn
}

func testAppConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(t.TempDir())
	require.NoError(t, err)
	return cfg
}

type printCall struct {
	Format string
	Args   []any
}

type printSectionCall struct {
	Section status.Section
}

type printAlignedCall struct {
	Text string
}

type mockLogger struct {
	mu                sync.Mutex
	path              string
	printCalls        []printCall
	printSectionCalls []printSectionCall
	printAlignedCalls []printAlignedCall
}

func newMockLogger(path string) *mockLogger {
	return &mockLogger{path: path}
}

func (l *mockLogger) Print(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.printCalls = append(l.printCalls, printCall{Format: format, Args: append([]any(nil), args...)})
}

func (l *mockLogger) PrintRaw(_ string, _ ...any) {}

func (l *mockLogger) PrintSection(section status.Section) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.printSectionCalls = append(l.printSectionCalls, printSectionCall{Section: section})
}

func (l *mockLogger) PrintAligned(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.printAlignedCalls = append(l.printAlignedCalls, printAlignedCall{Text: text})
}

func (l *mockLogger) LogQuestion(_ string, _ []string) {}

func (l *mockLogger) LogAnswer(_ string) {}

func (l *mockLogger) LogDraftReview(_, _ string) {}

func (l *mockLogger) Path() string { return l.path }

func (l *mockLogger) PrintCalls() []printCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]printCall(nil), l.printCalls...)
}

func (l *mockLogger) PrintSectionCalls() []printSectionCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]printSectionCall(nil), l.printSectionCalls...)
}

func (l *mockLogger) PrintAlignedCalls() []printAlignedCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]printAlignedCall(nil), l.printAlignedCalls...)
}

type executorRunCall struct {
	Ctx    context.Context
	Prompt string
}

type executorMock struct {
	mu       sync.Mutex
	RunFunc  func(context.Context, string) executor.Result
	runCalls []executorRunCall
}

func (m *executorMock) Run(ctx context.Context, prompt string) executor.Result {
	m.mu.Lock()
	m.runCalls = append(m.runCalls, executorRunCall{Ctx: ctx, Prompt: prompt})
	fn := m.RunFunc
	m.mu.Unlock()

	if fn == nil {
		return executor.Result{}
	}
	return fn(ctx, prompt)
}

func (m *executorMock) RunCalls() []executorRunCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]executorRunCall(nil), m.runCalls...)
}

type askQuestionCall struct {
	Ctx      context.Context
	Question string
	Options  []string
}

type askDraftReviewCall struct {
	Ctx         context.Context
	Title       string
	Question    string
	PlanContent string
}

type gitCheckerMock struct {
	mu                  sync.Mutex
	HeadHashFunc        func() (string, error)
	DiffFingerprintFunc func() (string, error)
	headHashCalls       int
}

func (m *gitCheckerMock) HeadHash() (string, error) {
	m.mu.Lock()
	m.headHashCalls++
	fn := m.HeadHashFunc
	m.mu.Unlock()

	if fn == nil {
		return "", nil
	}
	return fn()
}

func (m *gitCheckerMock) DiffFingerprint() (string, error) {
	m.mu.Lock()
	fn := m.DiffFingerprintFunc
	m.mu.Unlock()

	if fn == nil {
		return "", nil
	}
	return fn()
}

func (m *gitCheckerMock) HeadHashCalls() []struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return make([]struct{}, m.headHashCalls)
}

type inputCollectorMock struct {
	mu                 sync.Mutex
	AskQuestionFunc    func(context.Context, string, []string) (string, error)
	AskDraftReviewFunc func(context.Context, string, string) (string, string, error)
	askQuestionCalls   []askQuestionCall
	askDraftCalls      []askDraftReviewCall
}

func (m *inputCollectorMock) AskQuestion(ctx context.Context, question string, options []string) (string, error) {
	m.mu.Lock()
	m.askQuestionCalls = append(m.askQuestionCalls, askQuestionCall{
		Ctx: ctx, Question: question, Options: append([]string(nil), options...),
	})
	fn := m.AskQuestionFunc
	m.mu.Unlock()

	if fn == nil {
		return "", nil
	}
	return fn(ctx, question, options)
}

func (m *inputCollectorMock) AskDraftReview(ctx context.Context, title, question, planContent string) (string, string, error) {
	m.mu.Lock()
	m.askDraftCalls = append(m.askDraftCalls, askDraftReviewCall{Ctx: ctx, Title: title, Question: question, PlanContent: planContent})
	fn := m.AskDraftReviewFunc
	m.mu.Unlock()

	if fn == nil {
		return "", "", nil
	}
	return fn(ctx, question, planContent)
}

func (m *inputCollectorMock) AskQuestionCalls() []askQuestionCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]askQuestionCall(nil), m.askQuestionCalls...)
}

func (m *inputCollectorMock) AskDraftReviewCalls() []askDraftReviewCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]askDraftReviewCall(nil), m.askDraftCalls...)
}

type testPolicy struct {
	log        Logger
	results    []ExecutionResult
	sleepCalls []time.Duration
}

func newTestPolicy(_ Config, log Logger) *testPolicy {
	return &testPolicy{log: log}
}

func newScriptedTestPolicy(log Logger, results ...ExecutionResult) *testPolicy {
	return &testPolicy{log: log, results: results}
}

func (p *testPolicy) Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt, _ string) ExecutionResult {
	actual := run(ctx, prompt)
	if len(p.results) == 0 {
		return ExecutionResult{Result: actual}
	}

	result := p.results[0]
	p.results = p.results[1:]
	return result
}

func (p *testPolicy) HandlePatternMatchError(err error, tool string) error {
	if patternErr, ok := errors.AsType[*executor.PatternMatchError](err); ok {
		p.log.Print("error: detected %q in %s output", patternErr.Pattern, tool)
		p.log.Print("run '%s' for more information", patternErr.HelpCmd)
		return err
	}
	if limitErr, ok := errors.AsType[*executor.LimitPatternError](err); ok {
		p.log.Print("error: detected %q in %s output", limitErr.Pattern, tool)
		p.log.Print("run '%s' for more information", limitErr.HelpCmd)
		return err
	}
	return nil
}

func (p *testPolicy) Sleep(ctx context.Context, d time.Duration) error {
	p.sleepCalls = append(p.sleepCalls, d)
	if ctx.Err() != nil {
		return fmt.Errorf("sleep interrupted: %w", ctx.Err())
	}
	return nil
}

type testPrompts struct{}

func (testPrompts) TaskPrompt() string                         { return "task prompt" }
func (testPrompts) FirstReviewPrompt() string                  { return "first review prompt" }
func (testPrompts) SecondReviewPrompt(prefix string) string    { return prefix + "second review prompt" }
func (testPrompts) CodexReviewPrompt(_ bool, _ string) string  { return "git diff\ncodex review prompt" }
func (testPrompts) CodexEvaluationPrompt(output string) string { return "codex eval: " + output }
func (testPrompts) CustomReviewPrompt(_ bool, _ string) string {
	return "git diff\ncustom review prompt"
}
func (testPrompts) CustomEvaluationPrompt(output string) string { return "custom eval: " + output }
func (testPrompts) PlanPrompt() string                          { return "plan prompt" }
func (testPrompts) DesignPrompt() string                        { return "design prompt" }
func (testPrompts) FinalizePrompt() string                      { return "finalize prompt" }

type testLocator struct {
	path string
}

func (l testLocator) Path() string {
	if l.path == "" {
		return ""
	}
	if _, err := os.Stat(l.path); err == nil {
		return l.path
	}

	dir := filepath.Dir(l.path)
	base := filepath.Base(l.path)
	altBase := plan.AltDateBasename(base)
	if altBase != "" {
		path := filepath.Join(dir, altBase)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}

	completedPath := filepath.Join(dir, "completed", base)
	if _, err := os.Stat(completedPath); err == nil {
		return completedPath
	}
	if altBase != "" {
		path := filepath.Join(dir, "completed", altBase)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return l.path
}
