package processor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/design"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/processor/mocks"
	"github.com/svtlv/ralphex/pkg/processor/phase"
	phasemocks "github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/progress"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

// newMockExecutor creates a mock executor with predefined results.
func newMockExecutor(results []executor.Result) *mocks.ExecutorMock {
	idx := 0
	return &mocks.ExecutorMock{
		RunFunc: func(_ context.Context, _ string) executor.Result {
			if idx >= len(results) {
				return executor.Result{Error: errors.New("no more mock results")}
			}
			result := results[idx]
			idx++
			return result
		},
	}
}

// openPlan has one unchecked task. TaskPhase.Run starts no session for a plan whose tasks are all
// ticked, so a test that expects a task session writes this plan and uses newTickingExecutor.
const openPlan = "# Plan\n### Task 1: first\n- [ ] todo"

// newTickingExecutor is newMockExecutor, except that its first call ticks every checkbox of planFile
// before it returns, like a task session that finished its work. An empty planFile ticks nothing.
func newTickingExecutor(t *testing.T, planFile string, results []executor.Result) *mocks.ExecutorMock {
	t.Helper()
	m := newMockExecutor(results)
	next := m.RunFunc
	ticked := false
	m.RunFunc = func(ctx context.Context, prompt string) executor.Result {
		if !ticked && planFile != "" {
			ticked = true
			data, err := os.ReadFile(planFile) //nolint:gosec // test-controlled path
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(planFile, []byte(strings.ReplaceAll(string(data), "- [ ]", "- [x]")), 0o600))
		}
		return next(ctx, prompt)
	}
	return m
}

// newMockLogger creates a mock logger with no-op implementations.
func newRunnerMockLogger(path string) *mocks.LoggerMock {
	return &mocks.LoggerMock{
		PrintFunc:          func(_ string, _ ...any) {},
		PrintRawFunc:       func(_ string, _ ...any) {},
		PrintSectionFunc:   func(_ status.Section) {},
		PrintAlignedFunc:   func(_ string) {},
		LogQuestionFunc:    func(_ string, _ []string) {},
		LogAnswerFunc:      func(_ string) {},
		LogDraftReviewFunc: func(_, _ string) {},
		PathFunc:           func() string { return path },
	}
}

type testTaskPhase struct {
	runFunc                  func(ctx context.Context) error
	validatePlanHasTasksFunc func() error
}

func (p testTaskPhase) Run(ctx context.Context) error {
	if p.runFunc == nil {
		return nil
	}
	return p.runFunc(ctx)
}

func (p testTaskPhase) ValidatePlanHasTasks() error {
	if p.validatePlanHasTasksFunc == nil {
		return nil
	}
	return p.validatePlanHasTasksFunc()
}

type testReviewPhase struct {
	firstFunc       func(ctx context.Context) error
	firstUnfinished bool // the first pass ends with no error and not completed, like a timed-out session
	loopFunc        func(ctx context.Context, prefix string) error
}

func (p testReviewPhase) FirstOutcome(ctx context.Context) (bool, error) {
	if p.firstFunc == nil {
		return !p.firstUnfinished, nil
	}
	if err := p.firstFunc(ctx); err != nil {
		return false, err
	}
	return !p.firstUnfinished, nil
}

func (p testReviewPhase) Loop(ctx context.Context, prefix string) error {
	if p.loopFunc == nil {
		return nil
	}
	return p.loopFunc(ctx, prefix)
}

type testExternalReviewPhase struct {
	toolValue   string
	hadFindings bool
	unfinished  bool // the loop ended without a normal finish, like a manual break
	runErr      error
	runFunc     func(ctx context.Context) error
}

func (p testExternalReviewPhase) Tool() string {
	if p.toolValue == "" {
		return "codex"
	}
	return p.toolValue
}

func (p testExternalReviewPhase) Run(ctx context.Context) (phase.ExternalReviewOutcome, error) {
	if p.runFunc != nil {
		if err := p.runFunc(ctx); err != nil {
			return phase.ExternalReviewOutcome{}, err
		}
	}
	return phase.ExternalReviewOutcome{HadFindings: p.hadFindings, Completed: !p.unfinished}, p.runErr
}

type testFinalizePhase struct {
	runFunc    func(ctx context.Context) error
	unfinished bool // finalize returns no error but did not complete, like a disabled step
}

func (p testFinalizePhase) RunOutcome(ctx context.Context) (phase.FinalizeOutcome, error) {
	if p.runFunc == nil {
		return phase.FinalizeOutcome{Completed: !p.unfinished}, nil
	}
	if err := p.runFunc(ctx); err != nil {
		return phase.FinalizeOutcome{}, err
	}
	return phase.FinalizeOutcome{Completed: !p.unfinished}, nil
}

type testPlanCreationPhase struct {
	runFunc  func(ctx context.Context) error
	planFile string
}

func (p testPlanCreationPhase) PlanFile() string { return p.planFile }

func (p testPlanCreationPhase) Run(ctx context.Context) error {
	if p.runFunc == nil {
		return nil
	}
	return p.runFunc(ctx)
}

func TestRunner_Run_UnknownMode(t *testing.T) {
	log := newRunnerMockLogger("")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	r := NewWithExecutors(Config{Mode: "invalid"}, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown mode")
}

func TestRunner_RunFull_NoPlanFile(t *testing.T) {
	log := newRunnerMockLogger("")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	r := NewWithExecutors(Config{Mode: ModeFull}, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "plan file required")
}

func TestRunner_NewWithExecutors_NilPhaseHolder(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	task := newTickingExecutor(t, planFile, []executor.Result{{Output: "done", Signal: status.Completed}})
	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 1, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: task}, nil)

	require.NotNil(t, r.phaseHolder)
	require.NoError(t, r.Run(t.Context()))
	assert.Equal(t, status.PhaseTask, r.phaseHolder.Get())
}

func TestRunner_RunFull_Success(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	// all tasks complete - no [ ] checkboxes
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},    // task phase completes
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
		{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue in foo.go"}, // codex iteration 1 — finds issues
		{Output: "no issues found"},       // codex iteration 2 — clean
	})

	cfg := Config{
		Mode: ModeFull, PlanFile: planFile, MaxIterations: 50,
		IterationDelayMs: 1, CodexEnabled: true, AppConfig: testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codex.RunCalls(), 2)
}

func TestRunner_RunFull_NoCodexFindings(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		// codex returns empty → no findings → post-codex review skipped
	})
	codex := newMockExecutor([]executor.Result{
		{Output: ""}, // codex finds nothing
	})

	cfg := Config{Mode: ModeFull, PlanFile: planFile, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
}

func TestRunner_RunFull_CodexExecutor_SkipsExternalReview(t *testing.T) {
	// when --codex is in effect, cfg.AppConfig.Executor == ExecutorCodex and
	// cfg.AppConfig.ExternalReviewTool is forced to "none" by the CLI layer.
	// runFull must route through the external phase tool=="none" skip
	// so the external executor is never invoked.
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	task := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},    // task phase
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
	})
	external := newMockExecutor(nil) // must never be called

	appCfg := testAppConfig(t)
	appCfg.Executor = config.ExecutorCodex
	appCfg.ExternalReviewTool = "none"

	cfg := Config{
		Mode:          ModeFull,
		PlanFile:      planFile,
		MaxIterations: 50,
		CodexEnabled:  true, // would normally enable external review, but ExternalReviewTool="none" wins
		AppConfig:     appCfg,
	}
	r := NewWithExecutors(cfg, log, Executors{Task: task, External: external}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, task.RunCalls(), 3, "task executor should run for task phase, first review, and pre-codex review loop")
	assert.Empty(t, external.RunCalls(), "external executor must never be called when --codex forces ExternalReviewTool=none")
}

func TestRunner_RunReviewOnly_Success(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
		{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue"},     // codex iteration 1
		{Output: "no issues found"}, // codex iteration 2
	})

	cfg := Config{Mode: ModeReview, MaxIterations: 50, IterationDelayMs: 1, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codex.RunCalls(), 2)
}

func TestRunner_RunCodexOnly_Success(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
		{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue"},     // codex iteration 1
		{Output: "no issues found"}, // codex iteration 2
	})

	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, IterationDelayMs: 1, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codex.RunCalls(), 2)
}

func TestRunner_RunCodexOnly_NoFindings(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	// codex returns empty → no findings → post-codex review skipped
	claude := newMockExecutor(nil)
	codex := newMockExecutor([]executor.Result{
		{Output: ""}, // no findings
	})

	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
}

func TestRunner_MaxExternalIterations_ExplicitLimit(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	// codex loop: 2 iterations (each = codex + claude eval), then post-codex review
	claude := newMockExecutor([]executor.Result{
		{Output: "still issues"},                           // codex eval iter 1 (no CodexDone)
		{Output: "still issues"},                           // codex eval iter 2 (no CodexDone)
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue 1"},
		{Output: "found issue 2"},
	})

	cfg := Config{
		Mode: ModeCodexOnly, MaxIterations: 50, IterationDelayMs: 1,
		MaxExternalIterations: 2, CodexEnabled: true, AppConfig: testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codex.RunCalls(), 2, "codex should be called exactly MaxExternalIterations times")
}

func TestRunner_MaxExternalIterations_DerivedFormula(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	// with MaxIterations=15 and MaxExternalIterations=0 (auto): derived = max(3, 15/5) = 3
	claude := newMockExecutor([]executor.Result{
		{Output: "still issues"},                           // codex eval iter 1
		{Output: "still issues"},                           // codex eval iter 2
		{Output: "still issues"},                           // codex eval iter 3
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue 1"},
		{Output: "found issue 2"},
		{Output: "found issue 3"},
	})

	cfg := Config{
		Mode: ModeCodexOnly, MaxIterations: 15, IterationDelayMs: 1,
		MaxExternalIterations: 0, CodexEnabled: true, AppConfig: testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codex.RunCalls(), 3, "codex should use derived formula: max(3, 15/5) = 3")
}

func TestRunner_CodexDisabled_SkipsCodexPhase(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	// codex disabled → no findings → post-codex review skipped
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: false, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, codex.RunCalls(), "codex should not be called when disabled")
}

func TestRunner_RunTasksOnly_Success(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	// all tasks complete - no [ ] checkboxes
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed}, // task phase completes
	})
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 50, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, codex.RunCalls(), "codex should not be called in tasks-only mode")
	assert.Len(t, claude.RunCalls(), 1)
}

func TestRunner_RunTasksOnly_AllTasksTicked_StartsNoSession(t *testing.T) {
	// a restarted run of a plan whose tasks are all ticked must not pay for a task session
	planFile := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [x] done"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor(nil)

	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 50, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, claude.RunCalls(), "no task session starts when every task is ticked")
}

func TestRunner_RunTasksOnly_NoPlanFile(t *testing.T) {
	log := newRunnerMockLogger("")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	r := NewWithExecutors(Config{Mode: ModeTasksOnly}, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "plan file required")
}

func TestRunner_RunTasksOnly_TaskPhaseError(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "error", Signal: status.Failed}, // first try
		{Output: "error", Signal: status.Failed}, // retry
	})
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
}

func TestRunner_RunTasksOnly_NoReviews(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo\n### Task 2: second\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},
	})
	codex := newMockExecutor(nil)

	cfg := Config{
		Mode:          ModeTasksOnly,
		PlanFile:      planFile,
		MaxIterations: 50,
		CodexEnabled:  true, // enabled but should not run in tasks-only mode
		AppConfig:     testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	// verify no review or codex phases ran - only task phase
	assert.Len(t, claude.RunCalls(), 1, "only task phase should run")
	assert.Empty(t, codex.RunCalls(), "codex should not run in tasks-only mode")
}

func TestRunner_CodexPhase_Error(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Error: errors.New("codex error")},
	})

	cfg := Config{Mode: ModeReview, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "codex")
	assert.Len(t, codex.RunCalls(), 1, "codex should be called once")
}

func TestRunner_ClaudeExecution_Error(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Error: errors.New("claude error")},
	})
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeFull, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude execution")
}

func TestRunner_RunFull_NoTaskSections(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Overview\n## Goals\n- describe architecture"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeFull, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no executable task sections")
	assert.Empty(t, claude.RunCalls(), "claude must not be invoked when plan has no task sections")
	assert.Empty(t, codex.RunCalls(), "codex must not be invoked when plan has no task sections")
}

func TestRunner_RunTasksOnly_NoTaskSections(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Overview\n## Goals\n- describe architecture"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no executable task sections")
	assert.Empty(t, claude.RunCalls(), "claude must not be invoked when plan has no task sections")
}

func TestRunner_BuildCodexPrompt_CompletedDir(t *testing.T) {
	tmpDir := t.TempDir()
	plansDir := filepath.Join(tmpDir, "docs", "plans")
	completedDir := filepath.Join(plansDir, "completed")
	require.NoError(t, os.MkdirAll(completedDir, 0o700))

	// file is in completed/, but config references original path
	originalPath := filepath.Join(plansDir, "plan.md")
	completedPath := filepath.Join(completedDir, "plan.md")
	require.NoError(t, os.WriteFile(completedPath, []byte("# Plan"), 0o600))

	log := newRunnerMockLogger("")
	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	cfg := Config{PlanFile: originalPath, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})

	locator := newPlanLocator(r.cfg)
	prompts := newPromptBuilder(promptBuilderOpts{cfg: r.cfg, log: r.log, locator: locator})
	prompt := prompts.CodexReviewPrompt(true, "")

	assert.Contains(t, prompt, completedPath)
	assert.NotContains(t, prompt, originalPath)
}

func TestRunner_ErrorPatternMatch_ClaudeInTaskPhase(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "You've hit your limit", Error: &executor.PatternMatchError{Pattern: "You've hit your limit", HelpCmd: "claude /usage"}},
	})
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeFull, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	var patternErr *executor.PatternMatchError
	require.ErrorAs(t, err, &patternErr)
	assert.Equal(t, "You've hit your limit", patternErr.Pattern)
	assert.Equal(t, "claude /usage", patternErr.HelpCmd)

	// verify logging
	var foundErrorLog, foundHelpLog bool
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, "error: detected") && strings.Contains(call.Format, "%s output") {
			foundErrorLog = true
		}
		if strings.Contains(call.Format, "for more information") {
			foundHelpLog = true
		}
	}
	assert.True(t, foundErrorLog, "should log error message with detected pattern")
	assert.True(t, foundHelpLog, "should log help command")
}

func TestRunner_LimitPatternMatch_ClaudeInTaskPhase_NoWait(t *testing.T) {
	// verifies that LimitPatternError is handled gracefully by retryPolicy
	// when waitOnLimit == 0, same as PatternMatchError (logs error + help, returns error)
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "You've hit your limit", Error: &executor.LimitPatternError{Pattern: "You've hit your limit", HelpCmd: "claude /usage"}},
	})
	codex := newMockExecutor(nil)

	cfg := Config{Mode: ModeFull, PlanFile: planFile, MaxIterations: 10, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.Error(t, err)
	var limitErr *executor.LimitPatternError
	require.ErrorAs(t, err, &limitErr)
	assert.Equal(t, "You've hit your limit", limitErr.Pattern)
	assert.Equal(t, "claude /usage", limitErr.HelpCmd)

	// verify retryPolicy logging
	var foundErrorLog, foundHelpLog bool
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, "error: detected") && strings.Contains(call.Format, "%s output") {
			foundErrorLog = true
		}
		if strings.Contains(call.Format, "for more information") {
			foundHelpLog = true
		}
	}
	assert.True(t, foundErrorLog, "should log error message with detected pattern")
	assert.True(t, foundHelpLog, "should log help command")
}

func TestRunner_CodexAndPostReview_ShortCircuitWhenCodexExecutorDisablesExternal(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	codexTask := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},
		{Output: "review done", Signal: status.ReviewDone},
		{Output: "review done", Signal: status.ReviewDone},
	})

	appCfg := testAppConfig(t)
	appCfg.Executor = config.ExecutorCodex
	appCfg.ExternalReviewTool = "none"
	cfg := Config{
		Mode:          ModeFull,
		PlanFile:      planFile,
		MaxIterations: 50,
		CodexEnabled:  false,
		AppConfig:     appCfg,
	}
	r := NewWithExecutors(cfg, log, Executors{Task: codexTask}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)

	for _, call := range log.PrintSectionCalls() {
		assert.NotContains(t, call.Section.Label, "codex external review",
			"codex executor mode should not print the external review section when external review is disabled")
	}

	var foundDisabledMsg bool
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, "external review disabled") {
			foundDisabledMsg = true
			break
		}
	}
	assert.True(t, foundDisabledMsg, "should log 'external review disabled' message")
}

func TestRunner_CodexAndPostReview_ShortCircuitWhenClaudeModeDisablesExternal(t *testing.T) {
	// the short-circuit at runExternalAndPostReview must fire for claude mode too when
	// external review is disabled — otherwise dashboards briefly show PhaseCodex and an
	// external review section header followed by contradictory log lines.
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")
	claude := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},    // task phase
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
	})
	codex := newMockExecutor(nil)

	holder := &status.PhaseHolder{}
	cfg := Config{
		Mode:          ModeFull,
		PlanFile:      planFile,
		MaxIterations: 50,
		CodexEnabled:  false, // makes the external review phase return tool "none"
		AppConfig:     testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, holder)
	err := r.Run(t.Context())

	require.NoError(t, err)

	for _, call := range log.PrintSectionCalls() {
		assert.NotContains(t, call.Section.Label, "codex external review",
			"claude mode with external review disabled must not print the codex section header")
	}

	var foundDisabledMsg bool
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, "external review disabled") {
			foundDisabledMsg = true
			break
		}
	}
	assert.True(t, foundDisabledMsg, "should log 'external review disabled' message")
}

func TestRunner_Finalize_RunsInReviewOnlyMode(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		// codex disabled → no findings → post-codex review skipped
		{Output: "finalize done"}, // finalize step
	})
	codex := newMockExecutor(nil)

	cfg := Config{
		Mode:            ModeReview,
		MaxIterations:   50,
		CodexEnabled:    false,
		FinalizeEnabled: true,
		AppConfig:       testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	// verify finalize ran (3 claude calls: first review + pre-codex loop + finalize)
	assert.Len(t, claude.RunCalls(), 3)
}

func TestRunner_Finalize_RunsInCodexOnlyMode(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	claude := newMockExecutor([]executor.Result{
		// codex disabled → no findings → post-codex review skipped
		{Output: "finalize done"}, // finalize step
	})
	codex := newMockExecutor(nil)

	cfg := Config{
		Mode:            ModeCodexOnly,
		MaxIterations:   50,
		CodexEnabled:    false,
		FinalizeEnabled: true,
		AppConfig:       testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	// verify finalize ran (1 claude call: finalize only)
	assert.Len(t, claude.RunCalls(), 1)
}

func TestRunner_Finalize_CodexExecutor_RunsAllPhasesThroughSharedInstance(t *testing.T) {
	// under --codex, task / review / finalize all run through a single shared codex
	// executor with MultiAgent=true. pin the call sequence so a future split into
	// distinct instances would regress visibly.
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))

	log := newRunnerMockLogger("progress.txt")

	// one shared codex mock for task + both reviews + finalize.
	codexExec := newTickingExecutor(t, planFile, []executor.Result{
		{Output: "task done", Signal: status.Completed},    // task phase
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // second review
		{Output: "finalize done"},                          // finalize step
	})

	appCfg := testAppConfig(t)
	appCfg.Executor = config.ExecutorCodex
	appCfg.ExternalReviewTool = "none" // codex mode disables external review
	cfg := Config{
		Mode:                  ModeFull,
		PlanFile:              planFile,
		MaxIterations:         50,
		FinalizeEnabled:       true,
		ExternalReviewToolSet: true,
		AppConfig:             appCfg,
	}
	r := NewWithExecutors(cfg, log,
		Executors{Task: codexExec, Review: codexExec, External: nil},
		&status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, codexExec.RunCalls(), 4, "shared codex executor must be invoked for task + both reviews + finalize")
}

func TestRunner_CodexAndPostReview_PipelineOrder(t *testing.T) {
	tests := []struct {
		name          string
		mode          Mode
		planFile      bool
		claudeResults []executor.Result
		codexResults  []executor.Result
		expClaude     int // expected claude call count
		expCodex      int // expected codex call count
		expPhases     []status.Phase
	}{
		{
			name: "codex-only runs codex then review then finalize",
			mode: ModeCodexOnly,
			claudeResults: []executor.Result{
				{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
				{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
				{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
				{Output: "finalize done"},                          // finalize step
			},
			codexResults: []executor.Result{
				{Output: "found issue"},     // codex iteration 1
				{Output: "no issues found"}, // codex iteration 2
			},
			expClaude: 4,
			expCodex:  2,
			expPhases: []status.Phase{
				status.PhaseCodex, // initial codex phase
				status.PhaseClaudeEval,
				status.PhaseCodex,
				status.PhaseClaudeEval,
				status.PhaseReview, status.PhaseFinalize,
			},
		},
		{
			name: "review-only runs first review then codex then review then finalize",
			mode: ModeReview,
			claudeResults: []executor.Result{
				{Output: "review done", Signal: status.ReviewDone}, // first review
				{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
				{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
				{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
				{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
				{Output: "finalize done"},                          // finalize step
			},
			codexResults: []executor.Result{
				{Output: "found issue"},     // codex iteration 1
				{Output: "no issues found"}, // codex iteration 2
			},
			expClaude: 6,
			expCodex:  2,
			// review phase set once at start (covers first review + pre-codex loop),
			// then codex loop (2 iterations), then review, then finalize
			expPhases: []status.Phase{
				status.PhaseReview, // first review + pre-codex loop
				status.PhaseCodex,  // initial codex phase
				status.PhaseClaudeEval,
				status.PhaseCodex,
				status.PhaseClaudeEval,
				status.PhaseReview, status.PhaseFinalize,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var phases []status.Phase
			holder := &status.PhaseHolder{}
			holder.OnChange(func(_, newPhase status.Phase) {
				phases = append(phases, newPhase)
			})

			log := newRunnerMockLogger("progress.txt")

			var planFile string
			if tc.planFile {
				tmpDir := t.TempDir()
				planFile = filepath.Join(tmpDir, "plan.md")
				require.NoError(t, os.WriteFile(planFile, []byte(openPlan), 0o600))
			}
			claude := newTickingExecutor(t, planFile, tc.claudeResults)
			codex := newMockExecutor(tc.codexResults)

			cfg := Config{
				Mode:             tc.mode,
				PlanFile:         planFile,
				MaxIterations:    50,
				IterationDelayMs: 1,
				CodexEnabled:     true,
				FinalizeEnabled:  true,
				AppConfig:        testAppConfig(t),
			}
			r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, holder)
			err := r.Run(t.Context())

			require.NoError(t, err)
			assert.Len(t, claude.RunCalls(), tc.expClaude)
			assert.Len(t, codex.RunCalls(), tc.expCodex)
			assert.Equal(t, tc.expPhases, phases, "phase transitions should match expected order")
		})
	}
}

func TestRunner_CodexAndPostReview_InjectedExternalNoFindingsSkipsPostReview(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})

	var reviewCalled, finalizeCalled bool
	r.phases.external = testExternalReviewPhase{toolValue: "codex"}
	r.phases.review = testReviewPhase{loopFunc: func(context.Context, string) error {
		reviewCalled = true
		return nil
	}}
	r.phases.finalize = testFinalizePhase{runFunc: func(context.Context) error {
		finalizeCalled = true
		return nil
	}}

	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, reviewCalled)
	assert.True(t, finalizeCalled)
}

func TestRunner_ExternalAndPostReview_UsesToolSpecificSectionLabel(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})

	r.phases.external = testExternalReviewPhase{toolValue: "custom"}
	r.phases.finalize = testFinalizePhase{}

	err := r.Run(t.Context())

	require.NoError(t, err)
	sectionCalls := log.PrintSectionCalls()
	labels := make([]string, 0, len(sectionCalls))
	for _, call := range sectionCalls {
		labels = append(labels, call.Section.Label)
	}
	assert.Contains(t, labels, "custom external review")
}

func TestRunner_CodexAndPostReview_InjectedExternalFindingsRunsPostReview(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})

	var reviewPrefix string
	var finalizeCalled bool
	r.phases.external = testExternalReviewPhase{toolValue: "codex", hadFindings: true}
	r.phases.review = testReviewPhase{loopFunc: func(_ context.Context, prefix string) error {
		reviewPrefix = prefix
		return nil
	}}
	r.phases.finalize = testFinalizePhase{runFunc: func(context.Context) error {
		finalizeCalled = true
		return nil
	}}

	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Contains(t, reviewPrefix, "fix: address code review findings")
	assert.True(t, finalizeCalled)
}

func TestRunner_CodexAndPostReview_CommitPendingPrefix(t *testing.T) {
	t.Run("prefix applied when external review had findings", func(t *testing.T) {
		log := newRunnerMockLogger("progress.txt")

		var capturedPrompts []string
		claude := &mocks.ExecutorMock{
			RunFunc: func(_ context.Context, prompt string) executor.Result {
				capturedPrompts = append(capturedPrompts, prompt)
				switch len(capturedPrompts) {
				case 1: // codex eval iter 1 — findings fixed
					return executor.Result{Output: "fixed issues"}
				case 2: // codex eval iter 2 — no more findings
					return executor.Result{Output: "done", Signal: status.CodexDone}
				case 3: // post-codex review loop
					return executor.Result{Output: "review done", Signal: status.ReviewDone}
				default:
					return executor.Result{Error: errors.New("unexpected call")}
				}
			},
		}
		codex := newMockExecutor([]executor.Result{
			{Output: "found issue"},     // codex iteration 1
			{Output: "no issues found"}, // codex iteration 2
		})

		cfg := Config{
			Mode: ModeCodexOnly, MaxIterations: 50, IterationDelayMs: 1,
			CodexEnabled: true, AppConfig: testAppConfig(t),
		}
		r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
		err := r.Run(t.Context())

		require.NoError(t, err)
		require.Len(t, capturedPrompts, 3)
		assert.Contains(t, capturedPrompts[2], "IMPORTANT: Before starting the review, run `git status`")
		assert.Contains(t, capturedPrompts[2], "fix: address code review findings")
	})

	t.Run("no prefix when external review disabled", func(t *testing.T) {
		log := newRunnerMockLogger("progress.txt")

		// codex disabled → no findings → post-codex review skipped → claude not called
		claude := newMockExecutor(nil)
		codex := newMockExecutor(nil)

		cfg := Config{Mode: ModeCodexOnly, MaxIterations: 50, CodexEnabled: false, AppConfig: testAppConfig(t)}
		r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
		err := r.Run(t.Context())

		require.NoError(t, err)
		assert.Empty(t, claude.RunCalls(), "claude should not be called when codex disabled")
	})
}

func TestRunner_PlanModePreservesRejectedPlanSentinel(t *testing.T) {
	r := NewWithExecutors(
		Config{Mode: ModePlan, AppConfig: testAppConfig(t)},
		newRunnerMockLogger("progress.txt"),
		Executors{},
		&status.PhaseHolder{},
	)
	r.phases.planCreation = testPlanCreationPhase{runFunc: func(_ context.Context) error {
		return ErrUserRejectedPlan
	}}

	err := r.Run(t.Context())

	require.Error(t, err)
	assert.Equal(t, ErrUserRejectedPlan, err)
}

func TestRunner_SetInputCollector_ReachesConcretePlanPhase(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")
	exec := newMockExecutor([]executor.Result{
		{Output: `<<<RALPHEX:QUESTION>>>
{"question":"Choose storage","options":["sqlite","postgres"]}
<<<RALPHEX:END>>>`},
		{Signal: status.PlanReady},
	})
	collector := &mocks.InputCollectorMock{
		AskQuestionFunc: func(_ context.Context, question string, options []string) (string, error) {
			assert.Equal(t, "Choose storage", question)
			assert.Equal(t, []string{"sqlite", "postgres"}, options)
			return "sqlite", nil
		},
		AskDraftReviewFunc: func(_ context.Context, _ string, _ string, _ string) (string, string, error) {
			return "accept", "", nil
		},
	}

	cfg := Config{Mode: ModePlan, PlanDescription: "create plan", MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{Task: exec}, &status.PhaseHolder{})
	r.SetInputCollector(collector)

	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, collector.AskQuestionCalls(), 1)
}

func TestRunner_SetPlanFinder_StoresInDeps(t *testing.T) {
	cfg := Config{Mode: ModePlan, PlanDescription: "x", MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
	require.NotNil(t, r.deps)
	assert.Nil(t, r.deps.PlanFinder)

	finder := &phasemocks.PlanFinderMock{FindRecentFunc: func(_ time.Time) string { return "plan.md" }}
	r.SetPlanFinder(finder)

	require.NotNil(t, r.deps.PlanFinder)
	assert.Equal(t, "plan.md", r.deps.PlanFinder.FindRecent(time.Time{}))
}

func TestRunner_SetRepoState_StoresInDeps(t *testing.T) {
	cfg := Config{Mode: ModePlan, PlanDescription: "x", MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
	require.NotNil(t, r.deps)
	assert.Nil(t, r.deps.RepoState)

	reader := &phasemocks.RepoStateReaderMock{RootFunc: func() string { return "/repo" }}
	r.SetRepoState(reader)

	require.NotNil(t, r.deps.RepoState)
	assert.Equal(t, "/repo", r.deps.RepoState.Root())
}

func TestRunner_SetSessionStore_StoresInDeps(t *testing.T) {
	cfg := Config{Mode: ModeReview, MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
	require.NotNil(t, r.deps)
	assert.Nil(t, r.deps.Sessions)

	store := &phasemocks.SessionStoreMock{ClearFunc: func() error { return nil }}
	r.SetSessionStore(store)

	require.NotNil(t, r.deps.Sessions)
	require.NoError(t, r.deps.Sessions.Clear())
	assert.Len(t, store.ClearCalls(), 1)
}

// branchReaderFunc adapts a function to phase.BranchReader.
type branchReaderFunc func() (string, error)

func (f branchReaderFunc) CurrentBranch() (string, error) { return f() }

func (f branchReaderFunc) MergeBase(string) (string, error) { return "base-1", nil }

func TestRunner_SetBranchReader_StoresInDeps(t *testing.T) {
	cfg := Config{Mode: ModeReview, MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
	require.NotNil(t, r.deps)
	assert.Nil(t, r.deps.Branch)

	r.SetBranchReader(branchReaderFunc(func() (string, error) { return "feature", nil }))

	require.NotNil(t, r.deps.Branch)
	branch, err := r.deps.Branch.CurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "feature", branch)
}

func TestRunner_Setters_NilDeps(t *testing.T) {
	r := &Runner{}

	r.SetPlanFinder(&phasemocks.PlanFinderMock{})
	r.SetRepoState(&phasemocks.RepoStateReaderMock{})
	r.SetSessionStore(&phasemocks.SessionStoreMock{})
	r.SetBranchReader(branchReaderFunc(func() (string, error) { return "", nil }))
	r.SetPlanStateStore(&phasemocks.PlanStateStoreMock{})
	r.SetEpicStore(&phasemocks.EpicStoreMock{})

	require.NotNil(t, r.deps)
	assert.NotNil(t, r.deps.PlanState)
	assert.NotNil(t, r.deps.PlanFinder)
	assert.NotNil(t, r.deps.RepoState)
	assert.NotNil(t, r.deps.Sessions)
	assert.NotNil(t, r.deps.Branch)
	assert.NotNil(t, r.deps.Epics)
}

// the setters run after NewWithExecutors built the phases, so each phase that keeps a session record
// must share the runner's Deps pointer and get the plan locator and the HEAD reader. the phase fields
// are unexported, so the test reads them through reflection (Value.Pointer and IsNil work on unexported fields).
func TestNewWithExecutors_PassesDepsAndLocatorToPhases(t *testing.T) {
	cfg := Config{Mode: ModeReview, PlanFile: "docs/plans/p.md", MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})

	tests := []struct {
		name  string
		phase any
	}{
		{name: "review", phase: r.phases.review},
		{name: "external review", phase: r.phases.external},
		{name: "finalize", phase: r.phases.finalize},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			value := reflect.ValueOf(tc.phase)
			require.Equal(t, reflect.Pointer, value.Kind(), "%s phase is %T", tc.name, tc.phase)
			fields := value.Elem()

			depsField := fields.FieldByName("deps")
			require.True(t, depsField.IsValid())
			assert.Equal(t, reflect.ValueOf(r.deps).Pointer(), depsField.Pointer(), "the phase must share the runner deps")

			locatorField := fields.FieldByName("locator")
			require.True(t, locatorField.IsValid())
			require.False(t, locatorField.IsNil(), "the phase must get the plan locator")
			assert.Equal(t, reflect.TypeOf(newPlanLocator(cfg)), locatorField.Elem().Type())

			gitField := fields.FieldByName("git")
			require.True(t, gitField.IsValid())
			assert.False(t, gitField.IsNil(), "the phase must get the HEAD reader")
		})
	}
	_, ok := r.phases.review.(*phase.ReviewPhase)
	assert.True(t, ok)
	_, ok = r.phases.external.(*phase.ExternalReviewPhase)
	assert.True(t, ok)
	_, ok = r.phases.finalize.(*phase.FinalizePhase)
	assert.True(t, ok)
}

func TestNewWithExecutors_PassesDepsLocatorAndGitToTaskPhase(t *testing.T) {
	cfg := Config{Mode: ModeTasksOnly, PlanFile: "docs/plans/p.md", MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})

	task, ok := r.phases.task.(*phase.TaskPhase)
	require.True(t, ok, "task phase is %T", r.phases.task)
	fields := reflect.ValueOf(task).Elem()

	depsField := fields.FieldByName("deps")
	require.True(t, depsField.IsValid())
	assert.Equal(t, reflect.ValueOf(r.deps).Pointer(), depsField.Pointer(), "task phase must share the runner deps")

	locatorField := fields.FieldByName("locator")
	require.True(t, locatorField.IsValid())
	require.False(t, locatorField.IsNil(), "task phase must get the plan locator")
	assert.Equal(t, reflect.TypeOf(newPlanLocator(cfg)), locatorField.Elem().Type())

	gitField := fields.FieldByName("git")
	require.True(t, gitField.IsValid())
	require.False(t, gitField.IsNil(), "task phase must get the git state reader")

	// both phases read git through the one state built over the shared deps, so a checker set after
	// construction (SetGitChecker) reaches the task phase too
	review, ok := r.phases.review.(*phase.ReviewPhase)
	require.True(t, ok, "review phase is %T", r.phases.review)
	reviewGit := reflect.ValueOf(review).Elem().FieldByName("git")
	require.True(t, reviewGit.IsValid())
	assert.Equal(t, reviewGit.Pointer(), gitField.Pointer(), "task and review phases share one git state")
}

// the CLI applies SetGitChecker, SetSessionStore and SetBranchReader after NewWithExecutors built the
// phases (createRunner in cmd/ralphex.windows/main.go, which cannot be read back from a test), so the task
// phase must read all three through the shared deps. this test makes the same three calls. a first runner
// ends with an executor error and leaves a record, and a second runner over the same store resumes the
// session. leaving out any one setter must leave the task unpersisted, which proves the phase reads it.
func TestRunner_TaskPhaseReadsLateBoundSessionWiring(t *testing.T) {
	const sessionID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	type sessionCall struct {
		prompt string
		spec   executor.SessionSpec
	}

	tests := []struct {
		name string
		skip string // the setter that the test leaves out
	}{
		{name: "all three setters"},
		{name: "no git checker", skip: "git"},
		{name: "no session store", skip: "store"},
		{name: "no branch reader", skip: "branch"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			planFile := filepath.Join(t.TempDir(), "plan.md")
			require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] a\n"), 0o600))
			store := session.NewStore(filepath.Join(t.TempDir(), "progress-plan.txt"))
			cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 5, IterationDelayMs: 1, AppConfig: testAppConfig(t)}

			var lines []string
			log := newRunnerMockLogger("progress.txt")
			log.PrintFunc = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

			var calls []sessionCall
			sessions := func(results ...executor.Result) *phasemocks.SessionExecutorMock {
				var seen int
				return &phasemocks.SessionExecutorMock{
					CanResumeFunc:    func() bool { return true },
					NewSessionIDFunc: func() string { return sessionID },
					RunSessionFunc: func(_ context.Context, prompt string, spec executor.SessionSpec) executor.Result {
						onStart := spec.OnStart
						spec.OnStart = nil // a function value cannot be compared
						calls = append(calls, sessionCall{prompt: prompt, spec: spec})
						if onStart != nil {
							onStart(spec.ID) // the claude executor reports the id of its session at the start
						}
						seen++
						return results[seen-1]
					},
				}
			}
			newRunner := func(exec Executor) *Runner {
				r := NewWithExecutors(cfg, log, Executors{Task: exec}, &status.PhaseHolder{})
				// the same three calls as createRunner
				if tc.skip != "git" {
					r.SetGitChecker(&mocks.GitCheckerMock{HeadHashFunc: func() (string, error) { return "head-1", nil }})
				}
				if tc.skip != "store" {
					r.SetSessionStore(store)
				}
				if tc.skip != "branch" {
					r.SetBranchReader(branchReaderFunc(func() (string, error) { return "feature", nil }))
				}
				return r
			}

			// process one: the session dies with an error
			err := newRunner(sessions(executor.Result{Error: errors.New("signal: killed")})).Run(t.Context())
			require.ErrorContains(t, err, "signal: killed")
			rec, persisted, readErr := store.Read()
			require.NoError(t, readErr)
			assert.Equal(t, tc.skip == "", persisted, "the record exists only when the phase got all three")

			// process two: a new runner over the same store, its session finishes the plan
			finish := sessions(executor.Result{Output: "done", Signal: status.Completed})
			finishRun := finish.RunSessionFunc
			finish.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [x] a\n"), 0o600))
				return finishRun(ctx, prompt, spec)
			}
			require.NoError(t, newRunner(finish).Run(t.Context()))

			require.Len(t, calls, 2)
			assert.Equal(t, executor.SessionSpec{ID: sessionID}, calls[0].spec)
			if tc.skip != "" {
				assert.Equal(t, executor.SessionSpec{ID: sessionID}, calls[1].spec, "an unpersisted task starts a new session")
				assert.Equal(t, calls[0].prompt, calls[1].prompt)
				assert.NotContains(t, lines, "resuming the interrupted task session of the previous run")
				return
			}
			assert.Equal(t, "task-1", rec.Step)
			assert.Equal(t, status.PhaseTask, rec.Phase)
			assert.Equal(t, executor.SessionSpec{ID: sessionID, Resume: true}, calls[1].spec)
			assert.NotEqual(t, calls[0].prompt, calls[1].prompt, "the resumed session gets the short resume prompt")
			assert.Contains(t, lines, "resuming the interrupted task session of the previous run")
			_, left, readErr := store.Read()
			require.NoError(t, readErr)
			assert.False(t, left, "the completion signal deletes the record")
			for _, line := range lines {
				assert.NotContains(t, line, sessionID, "the progress log never holds a session id")
			}
		})
	}
}

func TestToPhaseConfig_PassesBaseRef(t *testing.T) {
	tests := []struct {
		name, defaultBranch, want string
	}{
		{name: "explicit branch", defaultBranch: "develop", want: "develop"},
		{name: "empty falls back to the prompt default", defaultBranch: "", want: "master"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{DefaultBranch: tc.defaultBranch}
			assert.Equal(t, tc.want, toPhaseConfig(cfg).BaseRef)
			// the review prompt must name the same ref the resume check uses
			assert.Equal(t, toPhaseConfig(cfg).BaseRef, (&promptBuilder{cfg: cfg}).getDefaultBranch())
		})
	}
}

func TestRunner_SetPauseHandler_ReachesConcreteTaskPhase(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	breakCh := make(chan struct{}, 1)
	pauseCalled := make(chan struct{}, 1)
	exec := &mocks.ExecutorMock{RunFunc: func(ctx context.Context, _ string) executor.Result {
		breakCh <- struct{}{}
		<-ctx.Done()
		return executor.Result{Error: ctx.Err()}
	}}

	cfg := Config{Mode: ModeTasksOnly, PlanFile: planFile, MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: exec}, &status.PhaseHolder{})
	r.SetBreakCh(breakCh)
	r.SetPauseHandler(func(context.Context) bool {
		pauseCalled <- struct{}{}
		return false
	})

	err := r.Run(t.Context())

	require.ErrorIs(t, err, ErrUserAborted)
	assert.Len(t, pauseCalled, 1)
}

func TestRunner_SleepWithContext_CancelDuringDelay(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	// use a long iteration delay to make the difference obvious
	const longDelay = 5000 // 5 seconds

	// executor returns no signal (no completion), so runner will loop and hit sleepWithContext
	var cancel context.CancelFunc
	claude := &mocks.ExecutorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		cancel()
		return executor.Result{Output: "working on it"}
	}}
	codex := newMockExecutor(nil)
	log := newRunnerMockLogger("progress.txt")

	cfg := Config{
		Mode:             ModeFull,
		PlanFile:         planFile,
		MaxIterations:    50,
		IterationDelayMs: longDelay,
		AppConfig:        testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})

	ctx, cancelFunc := context.WithCancel(t.Context())
	cancel = cancelFunc
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("runner did not exit promptly on cancellation")
	}
}

func TestRunner_FullMode_ErrUserAborted_SkipsReview(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")

	claude := newMockExecutor(nil) // should not be called for review
	codex := newMockExecutor(nil)  // should not be called

	cfg := Config{
		Mode: ModeFull, MaxIterations: 50, CodexEnabled: true,
		PlanFile: planFile, AppConfig: testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	taskPhase := testTaskPhase{runFunc: func(_ context.Context) error {
		return ErrUserAborted
	}}
	r.phases.task = taskPhase
	r.phases.taskValidator = taskPhase

	err := r.Run(t.Context())
	require.ErrorIs(t, err, ErrUserAborted, "ErrUserAborted should propagate to caller")

	// verify no executor was called (task phase was overridden, review phase skipped)
	assert.Empty(t, claude.RunCalls(), "claude should not run when task phase aborts")
	assert.Empty(t, codex.RunCalls(), "codex should not run when task phase aborts")

	// verify abort log message
	var foundAbort bool
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, "aborted by user") {
			foundAbort = true
			break
		}
	}
	assert.True(t, foundAbort, "should log abort message")
}

func TestRunner_TasksOnly_ErrUserAborted_CleanExit(t *testing.T) {
	tmpDir := t.TempDir()
	planFile := filepath.Join(tmpDir, "plan.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n### Task 1: first\n- [ ] todo"), 0o600))

	log := newRunnerMockLogger("progress.txt")

	claude := newMockExecutor(nil)
	codex := newMockExecutor(nil)

	cfg := Config{
		Mode: ModeTasksOnly, MaxIterations: 50,
		PlanFile: planFile, AppConfig: testAppConfig(t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: claude, External: codex}, &status.PhaseHolder{})
	taskPhase := testTaskPhase{runFunc: func(_ context.Context) error {
		return ErrUserAborted
	}}
	r.phases.task = taskPhase
	r.phases.taskValidator = taskPhase

	err := r.Run(t.Context())
	require.ErrorIs(t, err, ErrUserAborted, "ErrUserAborted should propagate to caller in tasks-only mode")
}

func TestRunner_ReviewClaude_UsedForReviewPhases(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")

	// task executor should NOT be called in review-only mode
	taskClaude := newMockExecutor(nil)

	// review executor handles all review phases
	reviewClaude := newMockExecutor([]executor.Result{
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
		{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue"},     // codex iteration 1 — findings trigger eval + post-codex review
		{Output: "no issues found"}, // codex iteration 2 — clean
	})

	cfg := Config{Mode: ModeReview, MaxIterations: 50, IterationDelayMs: 1, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{
		Task: taskClaude, Review: reviewClaude, External: codex,
	}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, taskClaude.RunCalls(), "task executor should not be called in review-only mode")
	assert.Len(t, reviewClaude.RunCalls(), 5, "review executor should handle all review phases including codex eval")
}

func TestRunner_ReviewClaude_NilFallsBackToTaskExecutor(t *testing.T) {
	log := newRunnerMockLogger("progress.txt")

	// when Review is nil, all review calls should go to Task executor
	claude := newMockExecutor([]executor.Result{
		{Output: "review done", Signal: status.ReviewDone}, // first review
		{Output: "review done", Signal: status.ReviewDone}, // pre-codex review loop
		{Output: "fixed issues"},                           // codex eval iter 1 — findings fixed
		{Output: "done", Signal: status.CodexDone},         // codex eval iter 2 — no more findings
		{Output: "review done", Signal: status.ReviewDone}, // post-codex review loop
	})
	codex := newMockExecutor([]executor.Result{
		{Output: "found issue"},     // codex iteration 1 — findings trigger eval + post-codex review
		{Output: "no issues found"}, // codex iteration 2 — clean
	})

	cfg := Config{Mode: ModeReview, MaxIterations: 50, IterationDelayMs: 1, CodexEnabled: true, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, log, Executors{
		Task: claude, Review: nil, External: codex,
	}, &status.PhaseHolder{})
	err := r.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, claude.RunCalls(), 5, "task executor should handle all review phases when ReviewClaude is nil")
}

func TestRunner_ReviewPromptIsSharedAcrossExecutors(t *testing.T) {
	// both claude and codex executors read the same ReviewFirstPrompt / ReviewSecondPrompt.
	// per-executor invocation syntax is handled by formatAgentExpansion at expansion time,
	// not by maintaining duplicate prompt files.
	tests := []struct {
		name     string
		executor string
	}{
		{name: "claude executor", executor: config.ExecutorClaude},
		{name: "codex executor", executor: config.ExecutorCodex},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			appCfg := testAppConfig(t)
			appCfg.Executor = tc.executor
			appCfg.ReviewFirstPrompt = "FIRST_REVIEW_PROMPT"
			appCfg.ReviewSecondPrompt = "SECOND_REVIEW_PROMPT"

			log := newRunnerMockLogger("progress.txt")
			task := newMockExecutor([]executor.Result{
				{Output: "review done", Signal: status.ReviewDone}, // first review
				{Output: "review done", Signal: status.ReviewDone}, // pre-external review loop
				{Output: "done", Signal: status.CodexDone},         // claude eval (only hit in claude mode)
			})
			external := newMockExecutor([]executor.Result{
				{Output: ""}, // empty output → external loop exits without claude eval (claude mode only)
			})

			cfg := Config{
				Mode: ModeReview, MaxIterations: 50, IterationDelayMs: 1,
				CodexEnabled: tc.executor == config.ExecutorClaude, AppConfig: appCfg,
			}
			r := NewWithExecutors(cfg, log,
				Executors{Task: task, External: external},
				&status.PhaseHolder{})
			require.NoError(t, r.Run(t.Context()))

			calls := task.RunCalls()
			require.GreaterOrEqual(t, len(calls), 2, "expected at least 2 review calls")
			assert.Contains(t, calls[0].Prompt, "FIRST_REVIEW_PROMPT", "first review must use shared prompt")
			assert.Contains(t, calls[1].Prompt, "SECOND_REVIEW_PROMPT", "second review must use shared prompt")
		})
	}
}

// testAppConfig loads config with embedded defaults for testing.
func testAppConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(t.TempDir())
	require.NoError(t, err)
	return cfg
}

// newMockLogger creates a moq-generated logger mock with no-op implementations.
func newMockLogger() *mocks.LoggerMock {
	return &mocks.LoggerMock{
		PrintFunc:          func(_ string, _ ...any) {},
		PrintRawFunc:       func(_ string, _ ...any) {},
		PrintSectionFunc:   func(_ status.Section) {},
		PrintAlignedFunc:   func(_ string) {},
		LogQuestionFunc:    func(_ string, _ []string) {},
		LogAnswerFunc:      func(_ string) {},
		LogDraftReviewFunc: func(_, _ string) {},
		PathFunc:           func() string { return "" },
	}
}

func assertLogContains(t *testing.T, log *mocks.LoggerMock, text string) {
	t.Helper()
	for _, call := range log.PrintCalls() {
		if strings.Contains(call.Format, text) {
			return
		}
	}
	t.Fatalf("expected log containing %q, got %#v", text, log.PrintCalls())
}

type testPlanReviewPhase struct {
	runFunc func(ctx context.Context, req phase.PlanReviewRequest) error
}

func (p testPlanReviewPhase) Run(ctx context.Context, req phase.PlanReviewRequest) error {
	if p.runFunc == nil {
		return nil
	}
	return p.runFunc(ctx, req)
}

func writeTestPlan(t *testing.T, overview string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.md")
	content := "# Plan\n\n## Overview\n" + overview + "\n\n## Context\nsome context\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestRunner_PlanMode_Review(t *testing.T) {
	t.Run("runs review after plan creation with found plan file", func(t *testing.T) {
		var order []string
		var got phase.PlanReviewRequest
		r := NewWithExecutors(Config{Mode: ModePlan, PlanDescription: "add feature", AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{planFile: "docs/plans/x.md", runFunc: func(context.Context) error {
			order = append(order, "create")
			return nil
		}}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(_ context.Context, req phase.PlanReviewRequest) error {
			order = append(order, "review")
			got = req
			return nil
		}}

		require.NoError(t, r.Run(t.Context()))

		assert.Equal(t, []string{"create", "review"}, order)
		assert.Equal(t, "docs/plans/x.md", r.PlanFile())
		assert.Equal(t, phase.PlanReviewRequest{PlanFile: "docs/plans/x.md", Description: "add feature"}, got)
	})

	t.Run("no review after rejection", func(t *testing.T) {
		called := false
		r := NewWithExecutors(Config{Mode: ModePlan, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{planFile: "x.md", runFunc: func(context.Context) error { return ErrUserRejectedPlan }}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(context.Context, phase.PlanReviewRequest) error {
			called = true
			return nil
		}}

		err := r.Run(t.Context())

		assert.Equal(t, ErrUserRejectedPlan, err)
		assert.False(t, called)
	})

	t.Run("no plan file found skips review", func(t *testing.T) {
		called := false
		r := NewWithExecutors(Config{Mode: ModePlan, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(context.Context, phase.PlanReviewRequest) error {
			called = true
			return nil
		}}

		require.NoError(t, r.Run(t.Context()))
		assert.False(t, called)
	})

	t.Run("plan creation error is wrapped", func(t *testing.T) {
		r := NewWithExecutors(Config{Mode: ModePlan, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{runFunc: func(context.Context) error { return errors.New("boom") }}

		err := r.Run(t.Context())

		require.ErrorContains(t, err, "plan creation phase: boom")
	})

	t.Run("review error is wrapped", func(t *testing.T) {
		r := NewWithExecutors(Config{Mode: ModePlan, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{planFile: "x.md"}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(context.Context, phase.PlanReviewRequest) error {
			return errors.New("limit")
		}}

		err := r.Run(t.Context())

		require.ErrorContains(t, err, "plan review phase: limit")
	})
}

// runnerDesign is a small epic that the design check accepts.
const runnerDesign = `# Cache design

| | |
|---|---|
| Status | Not started. |

## 1. Goal

Faster reads.

### Non-goals

- A distributed cache.

## 2. Today

Each read goes to the store.

## 3. Target architecture

A cache in front of the store.

## 4. Implementation stories

` + "```\n1\n```" + `
**Note:** one story.

### Story 1 — Add the cache
**Depends on:** none
- **Done when:** a second read does not reach the store

## 5. Open questions

| # | Story | Question | Proposed default |
|---|---|---|---|

## 6. Decision log

| Decision | Alternatives considered | Why | Decided by |
|---|---|---|---|`

func TestRunner_DesignMode(t *testing.T) {
	t.Run("writes the accepted epic and offers the design review", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "docs", "designs")
		exec := newMockExecutor([]executor.Result{{Output: "<<<RALPHEX:PLAN_DRAFT>>>\n" + runnerDesign + "\n<<<RALPHEX:END>>>"}})
		collector := &mocks.InputCollectorMock{
			AskQuestionFunc: func(context.Context, string, []string) (string, error) { return "Skip review", nil },
			AskDraftReviewFunc: func(context.Context, string, string, string) (string, string, error) {
				return "accept", "", nil
			},
		}
		cfg := Config{Mode: ModeDesign, PlanDescription: "add a read cache", MaxIterations: 5, AppConfig: testAppConfig(t)}
		holder := &status.PhaseHolder{}
		r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: exec}, holder)
		r.SetInputCollector(collector)
		r.SetEpicStore(design.NewStore(dir))

		require.NoError(t, r.Run(t.Context()))

		assert.Equal(t, dir, filepath.Dir(r.PlanFile()))
		written, err := os.ReadFile(r.PlanFile())
		require.NoError(t, err)
		assert.Equal(t, runnerDesign+"\n", string(written), "the draft passes the check and is written as is")
		require.Len(t, exec.RunCalls(), 1)
		assert.Contains(t, exec.RunCalls()[0].Prompt, "add a read cache")
		require.Len(t, collector.AskDraftReviewCalls(), 1)
		assert.Equal(t, "Design Draft", collector.AskDraftReviewCalls()[0].Title)
		require.Len(t, collector.AskQuestionCalls(), 1)
		assert.Equal(t, "Review the design before planning?", collector.AskQuestionCalls()[0].Question)
		assert.Equal(t, status.PhasePlan, holder.Get())
	})

	t.Run("reviews the written epic with the task text", func(t *testing.T) {
		var order []string
		var got phase.PlanReviewRequest
		r := NewWithExecutors(Config{Mode: ModeDesign, PlanDescription: "add a read cache", AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planCreation = testPlanCreationPhase{planFile: "docs/designs/x.md", runFunc: func(context.Context) error {
			order = append(order, "create")
			return nil
		}}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(_ context.Context, req phase.PlanReviewRequest) error {
			order = append(order, "review")
			got = req
			return nil
		}}

		require.NoError(t, r.Run(t.Context()))

		assert.Equal(t, []string{"create", "review"}, order)
		assert.Equal(t, phase.PlanReviewRequest{PlanFile: "docs/designs/x.md", Description: "add a read cache"}, got)
	})

	t.Run("a restart with a saved epic goes to the review with no session", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "docs", "designs")
		progressPath := filepath.Join(t.TempDir(), "progress.txt")
		exec := newMockExecutor([]executor.Result{{Output: "<<<RALPHEX:PLAN_DRAFT>>>\n" + runnerDesign + "\n<<<RALPHEX:END>>>"}})
		reviewErr := errors.New("stopped at the reviewer question")
		var questions []string
		newRun := func() *Runner {
			cfg := Config{Mode: ModeDesign, PlanDescription: "add a read cache", MaxIterations: 5, AppConfig: testAppConfig(t)}
			r := NewWithExecutors(cfg, newRunnerMockLogger(progressPath), Executors{Task: exec}, &status.PhaseHolder{})
			r.SetInputCollector(&mocks.InputCollectorMock{
				AskDraftReviewFunc: func(context.Context, string, string, string) (string, string, error) {
					return "accept", "", nil
				},
				AskQuestionFunc: func(_ context.Context, question string, _ []string) (string, error) {
					questions = append(questions, question)
					if len(questions) == 1 {
						return "", reviewErr
					}
					return "Skip review", nil
				},
			})
			r.SetEpicStore(design.NewStore(dir))
			r.SetPlanStateStore(session.NewPlanStateStore(progressPath))
			return r
		}

		first := newRun()
		err := first.Run(t.Context())
		require.ErrorIs(t, err, reviewErr)
		require.ErrorContains(t, err, "design review phase: ")

		second := newRun()
		require.NoError(t, second.Run(t.Context()))

		assert.Len(t, exec.RunCalls(), 1, "the restart starts no design session")
		assert.Equal(t, first.PlanFile(), second.PlanFile())
		assert.Equal(t, []string{"Review the design before planning?", "Review the design before planning?"}, questions)
	})

	errTests := []struct {
		name    string
		err     error
		wantErr string
	}{
		{name: "rejection keeps the sentinel", err: ErrUserRejectedPlan, wantErr: ErrUserRejectedPlan.Error()},
		{name: "creation error names the design", err: errors.New("boom"), wantErr: "design creation phase: boom"},
	}
	for _, tc := range errTests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewWithExecutors(Config{Mode: ModeDesign, AppConfig: testAppConfig(t)},
				newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
			r.phases.planCreation = testPlanCreationPhase{runFunc: func(context.Context) error { return tc.err }}

			err := r.Run(t.Context())

			require.ErrorIs(t, err, tc.err)
			assert.EqualError(t, err, tc.wantErr)
		})
	}
}

func TestRunner_DesignReviewMode(t *testing.T) {
	writeEpic := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "epic.md")
		require.NoError(t, os.WriteFile(path, []byte(runnerDesign), 0o600))
		return path
	}

	t.Run("reviews the epic with its title and without a design session", func(t *testing.T) {
		epicFile := writeEpic(t)
		var got phase.PlanReviewRequest
		creationCalled := false
		holder := &status.PhaseHolder{}
		r := NewWithExecutors(Config{Mode: ModeDesignReview, PlanFile: epicFile, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, holder)
		r.phases.planCreation = testPlanCreationPhase{runFunc: func(context.Context) error {
			creationCalled = true
			return nil
		}}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(_ context.Context, req phase.PlanReviewRequest) error {
			got = req
			return nil
		}}

		require.NoError(t, r.Run(t.Context()))

		assert.False(t, creationCalled)
		assert.Equal(t, phase.PlanReviewRequest{PlanFile: epicFile, Description: "Cache design"}, got)
		assert.Equal(t, status.PhasePlan, holder.Get())
	})

	t.Run("asks the design reviewer question", func(t *testing.T) {
		collector := &mocks.InputCollectorMock{
			AskQuestionFunc: func(context.Context, string, []string) (string, error) { return "Skip review", nil },
		}
		r := NewWithExecutors(Config{Mode: ModeDesignReview, PlanFile: writeEpic(t), AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.SetInputCollector(collector)

		require.NoError(t, r.Run(t.Context()))

		require.Len(t, collector.AskQuestionCalls(), 1)
		assert.Equal(t, "Review the design before planning?", collector.AskQuestionCalls()[0].Question)
	})

	errTests := []struct {
		name     string
		epicFile func(t *testing.T) string
		review   error
		wantErr  string
	}{
		{name: "no epic file option", epicFile: func(*testing.T) string { return "" },
			wantErr: "epic file required for design-review mode"},
		{name: "missing epic file", epicFile: func(t *testing.T) string { return filepath.Join(t.TempDir(), "nope.md") },
			wantErr: "read epic: "},
		{name: "review error", epicFile: writeEpic, review: errors.New("limit"), wantErr: "design review phase: limit"},
	}
	for _, tc := range errTests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewWithExecutors(Config{Mode: ModeDesignReview, PlanFile: tc.epicFile(t), AppConfig: testAppConfig(t)},
				newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
			r.phases.planReview = testPlanReviewPhase{runFunc: func(context.Context, phase.PlanReviewRequest) error {
				return tc.review
			}}

			require.ErrorContains(t, r.Run(t.Context()), tc.wantErr)
		})
	}
}

func TestRunner_PlanReviewMode(t *testing.T) {
	t.Run("reviews plan file without plan creation", func(t *testing.T) {
		planFile := writeTestPlan(t, "overview text here")
		var got phase.PlanReviewRequest
		creationCalled := false
		holder := &status.PhaseHolder{}
		r := NewWithExecutors(Config{Mode: ModePlanReview, PlanFile: planFile, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, holder)
		r.phases.planCreation = testPlanCreationPhase{runFunc: func(context.Context) error {
			creationCalled = true
			return nil
		}}
		r.phases.planReview = testPlanReviewPhase{runFunc: func(_ context.Context, req phase.PlanReviewRequest) error {
			got = req
			return nil
		}}

		require.NoError(t, r.Run(t.Context()))

		assert.False(t, creationCalled)
		assert.Equal(t, planFile, got.PlanFile)
		assert.Equal(t, "overview text here", got.Description)
		assert.Equal(t, status.PhasePlan, holder.Get())
	})

	t.Run("missing plan file option is an error", func(t *testing.T) {
		r := NewWithExecutors(Config{Mode: ModePlanReview, AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})

		err := r.Run(t.Context())

		require.ErrorContains(t, err, "plan file required")
	})

	t.Run("unreadable plan file is an error", func(t *testing.T) {
		r := NewWithExecutors(Config{Mode: ModePlanReview, PlanFile: filepath.Join(t.TempDir(), "nope.md"), AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})

		err := r.Run(t.Context())

		require.ErrorContains(t, err, "read plan overview")
	})

	t.Run("review error is wrapped", func(t *testing.T) {
		r := NewWithExecutors(Config{Mode: ModePlanReview, PlanFile: writeTestPlan(t, "o"), AppConfig: testAppConfig(t)},
			newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.phases.planReview = testPlanReviewPhase{runFunc: func(context.Context, phase.PlanReviewRequest) error {
			return errors.New("limit")
		}}

		err := r.Run(t.Context())

		require.ErrorContains(t, err, "plan review phase: limit")
	})
}

// TestRunner_PlanReview_SameLoopInBothModes drives the concrete review phase from both modes
// and checks that the same reviewer question is asked and the same Skip review path ends the loop.
func TestRunner_PlanReview_SameLoopInBothModes(t *testing.T) {
	newCollector := func(questions *[]string) *mocks.InputCollectorMock {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, question string, _ []string) (string, error) {
				*questions = append(*questions, question)
				return "Skip review", nil
			},
		}
	}

	t.Run("plan mode", func(t *testing.T) {
		var questions []string
		cfg := Config{Mode: ModePlan, PlanDescription: "desc", AppConfig: testAppConfig(t)}
		r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.SetInputCollector(newCollector(&questions))
		r.phases.planCreation = testPlanCreationPhase{planFile: "x.md"}

		require.NoError(t, r.Run(t.Context()))
		assert.Equal(t, []string{"Review the plan before implementation?"}, questions)
	})

	t.Run("plan-review mode", func(t *testing.T) {
		var questions []string
		cfg := Config{Mode: ModePlanReview, PlanFile: writeTestPlan(t, "o"), AppConfig: testAppConfig(t)}
		r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{}, &status.PhaseHolder{})
		r.SetInputCollector(newCollector(&questions))

		require.NoError(t, r.Run(t.Context()))
		assert.Equal(t, []string{"Review the plan before implementation?"}, questions)
	})
}

func TestRunner_SetPhasesStore_StoresInDeps(t *testing.T) {
	cfg := Config{Mode: ModeReview, MaxIterations: 5, AppConfig: testAppConfig(t)}
	r := NewWithExecutors(cfg, newRunnerMockLogger("progress.txt"), Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
	require.NotNil(t, r.deps)
	assert.Nil(t, r.deps.Phases)

	store := &phasemocks.PhasesStoreMock{ClearFunc: func() error { return nil }}
	r.SetPhasesStore(store)

	require.NotNil(t, r.deps.Phases)
	require.NoError(t, r.deps.Phases.Clear())
	assert.Len(t, store.ClearCalls(), 1)

	empty := &Runner{}
	empty.SetPhasesStore(store)
	require.NotNil(t, empty.deps)
	assert.NotNil(t, empty.deps.Phases)
}

// restartWorld is the state that a restarted process finds again: the phases file beside the progress
// file, the plan, the branch, HEAD and the review range. each run builds a new Runner on the same
// world, like a new process.
type restartWorld struct {
	t        *testing.T
	store    *session.PhasesStore
	planFile string // "" for a planless run
	branch   string
	head     string
	base     string          // merge base of the base ref and HEAD
	baseRef  string          // review base ref of the run (--base-ref)
	ancestor map[string]bool // commits that MergeBase reports as ancestors of HEAD
	mode     Mode
}

const restartPlan = "# Plan\n### Task 1: first\n- [x] done\n"

// newRestartWorld creates a world with a plan file (planless false) or without one.
func newRestartWorld(t *testing.T, mode Mode, planless bool) *restartWorld {
	t.Helper()
	w := &restartWorld{
		t: t, store: session.NewPhasesStore(filepath.Join(t.TempDir(), "progress-plan.txt")),
		branch: "feature", head: "head-1", base: "base-1", baseRef: "main",
		ancestor: map[string]bool{}, mode: mode,
	}
	if !planless {
		w.planFile = w.newPlan("plan.md", restartPlan)
	}
	return w
}

// newPlan writes a plan file in a new directory and returns its path.
func (w *restartWorld) newPlan(name, content string) string {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), name)
	require.NoError(w.t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// restartBranches is the branch reader of a restartWorld.
type restartBranches struct{ w *restartWorld }

func (b restartBranches) CurrentBranch() (string, error) { return b.w.branch, nil }

func (b restartBranches) MergeBase(ref string) (string, error) {
	switch {
	case ref == b.w.baseRef:
		return b.w.base, nil
	case b.w.ancestor[ref]:
		return ref, nil // an ancestor of HEAD is its own merge base with HEAD
	}
	return "diverged-" + ref, nil
}

// restartRun describes one simulated process.
type restartRun struct {
	tool               string // effective external tool of the fake, default codex
	findings           bool   // the external review found issues
	failAt             string // name of the phase whose fake returns an error
	unfinishedFirst    bool   // the first review ends like a timed-out session: no error, not completed
	unfinishedExternal bool   // the external review ends like a manual break: no error, not completed
	unfinishedFinalize bool   // finalize returns no error and does not complete
	noStore            bool   // the runner gets no phases store
	store              phase.PhasesStore
	log                Logger // replaces the capturing logger, lines stays empty
	executor           Executor
	finalize           *realFinalize // the real finalize phase instead of the fake
}

// realFinalize makes a run use the real finalize phase, driven by the task executor results.
type realFinalize struct {
	enabled bool
	results []executor.Result
}

type restartResult struct {
	calls []string // phases that ran, in order
	lines []string // log lines
	err   error
}

func (r restartResult) hasLine(text string) bool {
	for _, line := range r.lines {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

// run builds a Runner for one simulated process and runs it.
func (w *restartWorld) run(o restartRun) restartResult {
	w.t.Helper()
	var res restartResult
	var log Logger = &mocks.LoggerMock{
		PrintFunc:        func(format string, args ...any) { res.lines = append(res.lines, fmt.Sprintf(format, args...)) },
		PrintRawFunc:     func(string, ...any) {},
		PrintSectionFunc: func(status.Section) {},
		PrintAlignedFunc: func(string) {},
		PathFunc:         func() string { return "progress.txt" },
	}
	if o.log != nil {
		log = o.log
	}

	appCfg := testAppConfig(w.t)
	cfg := Config{
		Mode: w.mode, PlanFile: w.planFile, MaxIterations: 5, IterationDelayMs: 1,
		CodexEnabled: true, DefaultBranch: w.baseRef, AppConfig: appCfg,
	}
	var execs Executors
	execs.Task = newMockExecutor(nil)
	if o.executor != nil {
		execs.Task = o.executor
	}
	if o.finalize != nil {
		cfg.FinalizeEnabled = o.finalize.enabled
		execs.Task = newMockExecutor(o.finalize.results)
	}
	r := NewWithExecutors(cfg, log, execs, &status.PhaseHolder{})

	rec := func(name string) error {
		res.calls = append(res.calls, name)
		if o.failAt == name {
			return errors.New(name + " failed")
		}
		return nil
	}
	r.phases.task = testTaskPhase{runFunc: func(context.Context) error { return rec(phase.FinishedTask) }}
	r.phases.review = testReviewPhase{
		firstFunc:       func(context.Context) error { return rec(phase.FinishedFirstReview) },
		firstUnfinished: o.unfinishedFirst,
		loopFunc: func(_ context.Context, prefix string) error {
			if prefix != "" {
				return rec(phase.FinishedPostExternalReview)
			}
			return rec(phase.FinishedReviewLoop)
		},
	}
	r.phases.external = testExternalReviewPhase{
		toolValue: o.tool, hadFindings: o.findings, unfinished: o.unfinishedExternal,
		runFunc: func(context.Context) error { return rec(phase.FinishedExternalReview) },
	}
	if o.finalize == nil {
		r.phases.finalize = testFinalizePhase{
			runFunc:    func(context.Context) error { return rec(phase.FinishedFinalize) },
			unfinished: o.unfinishedFinalize,
		}
	}

	switch {
	case o.noStore:
	case o.store != nil:
		r.SetPhasesStore(o.store)
	default:
		r.SetPhasesStore(w.store)
	}
	r.SetBranchReader(restartBranches{w: w})
	r.SetGitChecker(&mocks.GitCheckerMock{
		HeadHashFunc:        func() (string, error) { return w.head, nil },
		DiffFingerprintFunc: func() (string, error) { return "diff", nil },
	})

	res.err = r.Run(w.t.Context())
	return res
}

// entryNames returns the phase names that the phases file holds, nil when there is no file.
func (w *restartWorld) entryNames() []string {
	w.t.Helper()
	p, ok, err := w.store.Read()
	require.NoError(w.t, err)
	if !ok {
		return nil
	}
	var names []string
	for _, e := range p.Entries {
		names = append(names, e.Name)
	}
	return names
}

var (
	fullOrder = []string{
		phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop, phase.FinishedExternalReview,
		phase.FinishedPostExternalReview, phase.FinishedFinalize,
	}
	// the phases of a full run whose external review found nothing: no post-external review
	fullOrderNoFindings = []string{
		phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop, phase.FinishedExternalReview,
		phase.FinishedFinalize,
	}
)

// (a) a first run fails in the external review, the second run skips the finished phases and enters it.
func TestRunner_Restart_SkipsFinishedPhases(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)

	first := w.run(restartRun{failAt: phase.FinishedExternalReview})
	require.ErrorContains(t, first.err, "codex loop")
	assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop, phase.FinishedExternalReview}, first.calls)
	assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop}, w.entryNames())

	second := w.run(restartRun{})
	require.NoError(t, second.err)
	assert.Equal(t, []string{phase.FinishedExternalReview, phase.FinishedFinalize}, second.calls)
	assert.True(t, second.hasLine("skipping task: finished in the previous run"), "%v", second.lines)
	assert.True(t, second.hasLine("skipping first-review: finished in the previous run"))
	assert.True(t, second.hasLine("skipping review-loop: finished in the previous run"))
	assert.Equal(t, fullOrderNoFindings, w.entryNames())
}

// (b) a restart during the post-external review skips the external review and keeps its answer.
func TestRunner_Restart_DuringPostExternalReview(t *testing.T) {
	t.Run("findings run the post-external review", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		first := w.run(restartRun{findings: true, failAt: phase.FinishedPostExternalReview})
		require.Error(t, first.err)

		second := w.run(restartRun{findings: false}) // the fake would answer no findings, the entry must win
		require.NoError(t, second.err)
		assert.Equal(t, []string{phase.FinishedPostExternalReview, phase.FinishedFinalize}, second.calls)
		assert.True(t, second.hasLine("skipping external-review: finished in the previous run"))
		assert.Equal(t, fullOrder, w.entryNames())
	})

	t.Run("no findings skip it too", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		first := w.run(restartRun{findings: false, failAt: phase.FinishedFinalize})
		require.Error(t, first.err)

		second := w.run(restartRun{findings: true}) // the entry says no findings, so no post-external review
		require.NoError(t, second.err)
		assert.Equal(t, []string{phase.FinishedFinalize}, second.calls)
		assert.True(t, second.hasLine("external review found no issues, skipping post-codex claude review"))
		assert.Equal(t, fullOrderNoFindings, w.entryNames())
	})
}

// (c), (d), (e): a changed plan, another branch and a rewritten HEAD run every phase again.
func TestRunner_Restart_ChangedStateRunsEveryPhase(t *testing.T) {
	tests := []struct {
		name   string
		change func(w *restartWorld)
		reason string
	}{
		{name: "plan edit", reason: "plan changed", change: func(w *restartWorld) {
			require.NoError(t, os.WriteFile(w.planFile, []byte(restartPlan+"\nmore\n"), 0o600))
		}},
		{name: "another branch", reason: "branch changed", change: func(w *restartWorld) { w.branch = "other" }},
		{name: "rewritten HEAD", reason: "HEAD rewritten", change: func(w *restartWorld) { w.head = "head-2" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newRestartWorld(t, ModeFull, false)
			require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
			tc.change(w)

			second := w.run(restartRun{})

			require.NoError(t, second.err)
			assert.Equal(t, fullOrderNoFindings, second.calls)
			assert.True(t, second.hasLine("not skipping task: "+tc.reason), "%v", second.lines)
			assert.False(t, second.hasLine("skipping task: finished"))
		})
	}
}

// question 9: a commit made outside ralphex since the phase still skips it.
func TestRunner_Restart_OutsideCommitStillSkips(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)
	require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
	w.ancestor["head-1"] = true
	w.head = "head-2"

	second := w.run(restartRun{})

	require.NoError(t, second.err)
	assert.Equal(t, []string{phase.FinishedExternalReview, phase.FinishedFinalize}, second.calls)
}

// (f) a completed run followed by a new run on the same progress path runs every phase. the test goes
// through the real reopen path: the logger archives the completed log and deletes the phases file.
func TestRunner_Restart_CompletedRunThenNewRunRunsEveryPhase(t *testing.T) {
	t.Chdir(t.TempDir())
	appCfg := testAppConfig(t)
	colors := progress.NewColors(appCfg.Colors)
	logCfg := progress.Config{Mode: "review", Branch: "feature", NoColor: true}
	w := newRestartWorld(t, ModeReview, true)

	first, err := progress.NewLogger(logCfg, colors, &status.PhaseHolder{})
	require.NoError(t, err)
	w.store = session.NewPhasesStore(first.Path())
	res := w.run(restartRun{log: first})
	require.NoError(t, res.err)
	assert.Equal(t, []string{phase.FinishedFirstReview, phase.FinishedReviewLoop, phase.FinishedExternalReview, phase.FinishedFinalize}, res.calls)
	require.Equal(t, res.calls, w.entryNames())
	require.NoError(t, first.Close()) // writes the Completed: footer

	second, err := progress.NewLogger(logCfg, colors, &status.PhaseHolder{})
	require.NoError(t, err)
	defer second.Close()
	w.store = session.NewPhasesStore(second.Path())
	assert.Empty(t, w.entryNames(), "reusing a completed log deletes the phases file")

	res = w.run(restartRun{log: second})

	require.NoError(t, res.err)
	assert.Equal(t, []string{phase.FinishedFirstReview, phase.FinishedReviewLoop, phase.FinishedExternalReview, phase.FinishedFinalize}, res.calls)
	content, err := os.ReadFile(second.Path())
	require.NoError(t, err)
	assert.NotContains(t, string(content), "in the previous run")
	assert.NotContains(t, string(content), "not skipping")
}

// (g) tasks-only, review-only and codex-only runs skip their recorded phases too.
func TestRunner_Restart_Modes(t *testing.T) {
	t.Run("tasks-only", func(t *testing.T) {
		w := newRestartWorld(t, ModeTasksOnly, false)
		first := w.run(restartRun{})
		require.NoError(t, first.err)
		assert.Equal(t, []string{phase.FinishedTask}, first.calls)
		assert.Equal(t, []string{phase.FinishedTask}, w.entryNames())

		second := w.run(restartRun{})

		require.NoError(t, second.err)
		assert.Empty(t, second.calls)
		assert.True(t, second.hasLine("skipping task: finished in the previous run"))
		assert.True(t, second.hasLine("task execution completed successfully"))
	})

	t.Run("review-only without a plan", func(t *testing.T) {
		w := newRestartWorld(t, ModeReview, true)
		require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
		require.Equal(t, []string{phase.FinishedFirstReview, phase.FinishedReviewLoop}, w.entryNames())

		second := w.run(restartRun{})

		require.NoError(t, second.err)
		assert.Equal(t, []string{phase.FinishedExternalReview, phase.FinishedFinalize}, second.calls)
		assert.True(t, second.hasLine("skipping first-review: finished in the previous run"))
		assert.True(t, second.hasLine("skipping review-loop: finished in the previous run"))
	})

	t.Run("codex-only without a plan", func(t *testing.T) {
		w := newRestartWorld(t, ModeCodexOnly, true)
		require.Error(t, w.run(restartRun{findings: true, failAt: phase.FinishedPostExternalReview}).err)
		require.Equal(t, []string{phase.FinishedExternalReview}, w.entryNames())

		second := w.run(restartRun{})

		require.NoError(t, second.err)
		assert.Equal(t, []string{phase.FinishedPostExternalReview, phase.FinishedFinalize}, second.calls)
		assert.True(t, second.hasLine("skipping external-review: finished in the previous run"))
	})
}

// (h) without a phases store every phase runs and nothing is written.
func TestRunner_Restart_NoStoreRunsEveryPhase(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)
	require.Error(t, w.run(restartRun{noStore: true, failAt: phase.FinishedExternalReview}).err)

	second := w.run(restartRun{noStore: true})

	require.NoError(t, second.err)
	assert.Equal(t, fullOrderNoFindings, second.calls)
	assert.Empty(t, w.entryNames())
	assert.False(t, second.hasLine("in the previous run"))
	assert.False(t, second.hasLine("not skipping"))
}

// (j) a manual break ends the external review without an error, so it is not recorded, and neither is
// any phase behind it: the next run enters the external review again.
func TestRunner_Restart_ManualBreakInExternalReviewIsUnfinished(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)

	first := w.run(restartRun{findings: true, unfinishedExternal: true})

	require.NoError(t, first.err)
	assert.Equal(t, fullOrder, first.calls, "the pipeline goes on after a break")
	assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop}, w.entryNames())

	second := w.run(restartRun{findings: true})

	require.NoError(t, second.err)
	assert.Equal(t, []string{phase.FinishedExternalReview, phase.FinishedPostExternalReview, phase.FinishedFinalize}, second.calls)
	assert.Equal(t, fullOrder, w.entryNames())
}

// a first review that timed out returns no error and is not recorded, and neither is any phase behind it:
// the next run enters the first review again, while the finished task phase is still skipped.
func TestRunner_Restart_TimedOutFirstReviewIsUnfinished(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)

	first := w.run(restartRun{unfinishedFirst: true})

	require.NoError(t, first.err)
	assert.Equal(t, fullOrderNoFindings, first.calls, "the pipeline goes on after the soft skip")
	assert.Equal(t, []string{phase.FinishedTask}, w.entryNames())

	second := w.run(restartRun{})

	require.NoError(t, second.err)
	assert.Equal(t, fullOrderNoFindings[1:], second.calls)
	assert.Equal(t, fullOrderNoFindings, w.entryNames())
}

// (k) a disabled finalize, an executor error and a FAILED signal leave finalize unrecorded, a clean one records it.
func TestRunner_Restart_FinalizeRecording(t *testing.T) {
	tests := []struct {
		name       string
		fin        realFinalize
		wantRecord bool
	}{
		{name: "disabled", fin: realFinalize{enabled: false}},
		{name: "executor error", fin: realFinalize{enabled: true, results: []executor.Result{{Error: errors.New("boom")}}}},
		{name: "failed signal", fin: realFinalize{enabled: true, results: []executor.Result{{Output: "x", Signal: status.Failed}}}},
		{name: "clean", fin: realFinalize{enabled: true, results: []executor.Result{{Output: "done"}}}, wantRecord: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newRestartWorld(t, ModeFull, false)

			res := w.run(restartRun{finalize: &tc.fin})

			require.NoError(t, res.err, "finalize is best effort")
			want := fullOrderNoFindings[:4]
			if tc.wantRecord {
				want = fullOrderNoFindings
			}
			assert.Equal(t, want, w.entryNames())
		})
	}
}

// (l) another --base-ref, a moved merge base and another external tool run the affected phases again.
func TestRunner_Restart_ReviewRangeAndToolChanges(t *testing.T) {
	t.Run("another base ref", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
		w.baseRef = "develop"

		second := w.run(restartRun{})

		require.NoError(t, second.err)
		assert.Equal(t, fullOrderNoFindings[1:], second.calls, "the task phase has no review range and is skipped")
		assert.True(t, second.hasLine("skipping task: finished in the previous run"))
		assert.True(t, second.hasLine("not skipping first-review: base ref changed"))
	})

	t.Run("moved merge base", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
		w.base = "base-2"

		second := w.run(restartRun{})

		require.NoError(t, second.err)
		assert.Equal(t, fullOrderNoFindings[1:], second.calls)
		assert.True(t, second.hasLine("not skipping first-review: base commit changed"))
	})

	t.Run("external tool changed", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		require.Error(t, w.run(restartRun{tool: "codex", findings: true, failAt: phase.FinishedPostExternalReview}).err)
		require.Equal(t, fullOrder[:4], w.entryNames())

		second := w.run(restartRun{tool: "custom", findings: true})

		require.NoError(t, second.err)
		assert.Equal(t, fullOrder[3:], second.calls)
		assert.True(t, second.hasLine("skipping review-loop: finished in the previous run"))
		assert.True(t, second.hasLine("not skipping external-review: external tool changed"))
		assert.Equal(t, fullOrder, w.entryNames())
	})
}

// (m) a store that cannot cut the stale entries stops the run before the phase.
func TestRunner_Restart_FailingStoreStopsTheRun(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)
	require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
	require.NoError(t, os.WriteFile(w.planFile, []byte(restartPlan+"\nmore\n"), 0o600))
	failing := &phasemocks.PhasesStoreMock{
		ReadFunc:  w.store.Read,
		WriteFunc: func(session.Phases) error { return errors.New("disk full") },
		ClearFunc: func() error { return errors.New("disk full") },
	}

	second := w.run(restartRun{store: failing})

	require.ErrorContains(t, second.err, "finished phases")
	assert.Empty(t, second.calls, "no phase runs when the stale entries cannot be cut")
	assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop}, w.entryNames(),
		"the failed run keeps the file as it was")
}

// the external review stops the run with its own error when the stale entries cannot be cut.
func TestRunner_Restart_FailingCutStopsTheExternalReview(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)
	require.NoError(t, w.run(restartRun{}).err)
	failing := &phasemocks.PhasesStoreMock{
		ReadFunc:  w.store.Read,
		WriteFunc: func(session.Phases) error { return errors.New("disk full") },
		ClearFunc: func() error { return errors.New("disk full") },
	}

	// the external tool changed, so the external entry no longer matches and must be cut
	second := w.run(restartRun{store: failing, tool: "custom"})

	require.ErrorContains(t, second.err, "finished phases")
	assert.Empty(t, second.calls, "the earlier phases are skipped and the external review stops before it runs")
	assert.Equal(t, fullOrderNoFindings, w.entryNames(), "the failed run keeps the file as it was")
}

// (n) two plans with the same basename and the same content must not skip each other's phases.
func TestRunner_Restart_SameBasenamePlansDoNotSkipEachOther(t *testing.T) {
	w := newRestartWorld(t, ModeFull, false)
	require.Error(t, w.run(restartRun{failAt: phase.FinishedExternalReview}).err)
	w.planFile = w.newPlan("plan.md", restartPlan)

	second := w.run(restartRun{})

	require.NoError(t, second.err)
	assert.Equal(t, fullOrderNoFindings, second.calls)
	assert.True(t, second.hasLine("not skipping task: plan path changed"), "%v", second.lines)
}

// a failed phase is never recorded: an error, an abort and a canceled context.
func TestRunner_Restart_FailedPhasesAreNotRecorded(t *testing.T) {
	t.Run("task error", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		require.Error(t, w.run(restartRun{failAt: phase.FinishedTask}).err)
		assert.Empty(t, w.entryNames())
	})

	t.Run("first review error", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		require.Error(t, w.run(restartRun{failAt: phase.FinishedFirstReview}).err)
		assert.Equal(t, []string{phase.FinishedTask}, w.entryNames())
	})

	t.Run("user abort in the task phase", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		log := newRunnerMockLogger("progress.txt")
		cfg := Config{Mode: ModeFull, PlanFile: w.planFile, MaxIterations: 5, AppConfig: testAppConfig(t)}
		r := NewWithExecutors(cfg, log, Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
		r.phases.task = testTaskPhase{runFunc: func(context.Context) error { return ErrUserAborted }}
		r.SetPhasesStore(w.store)
		r.SetBranchReader(restartBranches{w: w})
		r.SetGitChecker(&mocks.GitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }})

		require.ErrorIs(t, r.Run(t.Context()), ErrUserAborted)
		assert.Empty(t, w.entryNames())
	})

	t.Run("canceled context", func(t *testing.T) {
		w := newRestartWorld(t, ModeFull, false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		log := newRunnerMockLogger("progress.txt")
		cfg := Config{Mode: ModeFull, PlanFile: w.planFile, MaxIterations: 5, AppConfig: testAppConfig(t)}
		r := NewWithExecutors(cfg, log, Executors{Task: newMockExecutor(nil)}, &status.PhaseHolder{})
		// a wrapper killed by a signal can exit 0, so the phase returns no error while the context is canceled
		r.phases.task = testTaskPhase{runFunc: func(context.Context) error { cancel(); return nil }}
		r.phases.review = testReviewPhase{firstFunc: func(context.Context) error { return ctx.Err() }}
		r.SetPhasesStore(w.store)
		r.SetBranchReader(restartBranches{w: w})
		r.SetGitChecker(&mocks.GitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }})

		require.Error(t, r.Run(ctx))
		assert.Empty(t, w.entryNames(), "a phase that ended while the context was canceled is not finished")
	})
}

// sessionCall is one RunSession call of a scripted session executor. the spec is split into the
// fields that a test compares, because SessionSpec holds a callback.
type sessionCall struct {
	prompt string
	id     string
	resume bool
}

// scriptedSessionExecutor returns a session executor that can resume. NewSessionID hands out ids from
// ids, RunSession records each call, reports the session id through OnStart like the real executors do
// (the session record is written from it) and returns the results in order, the last one repeats. Run
// fails the test, because the runs under test start no plain session.
func scriptedSessionExecutor(t *testing.T, ids []string, results ...executor.Result) (*phasemocks.SessionExecutorMock, *[]sessionCall) {
	t.Helper()
	var calls []sessionCall
	nextID := 0
	return &phasemocks.SessionExecutorMock{
		CanResumeFunc: func() bool { return true },
		NewSessionIDFunc: func() string {
			id := ids[min(nextID, len(ids)-1)]
			nextID++
			return id
		},
		RunFunc: func(context.Context, string) executor.Result {
			t.Error("a plain executor call, the run must use sessions only")
			return executor.Result{Error: errors.New("unexpected plain call")}
		},
		RunSessionFunc: func(_ context.Context, prompt string, spec executor.SessionSpec) executor.Result {
			calls = append(calls, sessionCall{prompt: prompt, id: spec.ID, resume: spec.Resume})
			if spec.OnStart != nil {
				spec.OnStart(spec.ID)
			}
			return results[min(len(calls)-1, len(results)-1)]
		},
	}, &calls
}

// (i) a restart that was interrupted in the pre-external review loop resumes the recorded session.
// the phases file lets the restart skip the task phase and the first review, so ReviewPhase.First never
// runs and never clears the session record of the loop step.
func TestRunner_Restart_InterruptedReviewLoopResumesRecordedSession(t *testing.T) {
	const (
		firstID    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		loopID     = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		unusedID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		resumeText = "Your previous session for this review round was interrupted"
	)

	// interrupted builds the world of a first run that finished the task phase and the first review, then died in the loop
	interrupted := func(t *testing.T) (*restartWorld, *session.Store) {
		t.Helper()
		w := newRestartWorld(t, ModeFull, false)
		sessions := session.NewStore(filepath.Join(filepath.Dir(w.store.Path()), "progress-plan.txt"))
		exec, calls := scriptedSessionExecutor(t, []string{firstID, loopID},
			executor.Result{Output: "done", Signal: status.ReviewDone}, executor.Result{Error: errors.New("signal: killed")})

		res := w.runRealReview(restartRealReview{exec: exec, sessions: sessions})

		require.Error(t, res.err, "the loop session died")
		require.Len(t, *calls, 2)
		assert.Equal(t, sessionCall{prompt: (*calls)[0].prompt, id: firstID}, (*calls)[0])
		assert.Equal(t, sessionCall{prompt: (*calls)[1].prompt, id: loopID}, (*calls)[1])
		assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview}, w.entryNames())
		rec, ok, err := sessions.Read()
		require.NoError(t, err)
		require.True(t, ok, "the interrupted loop keeps its session record")
		require.Equal(t, loopID, rec.SessionID)
		require.Equal(t, "loop", rec.Step)
		return w, sessions
	}

	t.Run("with a phases store the loop resumes", func(t *testing.T) {
		w, sessions := interrupted(t)
		exec, calls := scriptedSessionExecutor(t, []string{unusedID}, executor.Result{Output: "done", Signal: status.ReviewDone})

		res := w.runRealReview(restartRealReview{exec: exec, sessions: sessions})

		require.NoError(t, res.err)
		assert.True(t, res.hasLine("skipping task: finished in the previous run"), "%v", res.lines)
		assert.True(t, res.hasLine("skipping first-review: finished in the previous run"))
		assert.True(t, res.hasLine("resuming the interrupted review session of the previous run"))
		require.Len(t, *calls, 1, "no session for the task phase or the first review")
		assert.Equal(t, loopID, (*calls)[0].id)
		assert.True(t, (*calls)[0].resume)
		assert.True(t, strings.HasPrefix((*calls)[0].prompt, resumeText), "the loop gets the short resume prompt")
		assert.Zero(t, res.taskCalls, "the task phase did not run")
		_, ok, err := sessions.Read()
		require.NoError(t, err)
		assert.False(t, ok, "the finished loop clears the record")
		assert.Equal(t, []string{phase.FinishedTask, phase.FinishedFirstReview, phase.FinishedReviewLoop}, w.entryNames())
	})

	t.Run("control: without a phases store the first review clears the record", func(t *testing.T) {
		w, sessions := interrupted(t)
		exec, calls := scriptedSessionExecutor(t, []string{unusedID}, executor.Result{Output: "done", Signal: status.ReviewDone})

		res := w.runRealReview(restartRealReview{exec: exec, sessions: sessions, noPhasesStore: true})

		require.NoError(t, res.err)
		assert.Equal(t, 1, res.taskCalls, "the task phase runs again")
		assert.True(t, res.hasLine("previous review session not resumed"), "%v", res.lines)
		require.Len(t, *calls, 2, "the first review and the loop each start a session")
		for _, call := range *calls {
			assert.False(t, call.resume, "no call resumes")
			assert.Equal(t, unusedID, call.id, "every call starts a new session")
			assert.False(t, strings.HasPrefix(call.prompt, resumeText))
		}
	})
}

// restartRealReview configures runRealReview.
type restartRealReview struct {
	exec          *phasemocks.SessionExecutorMock
	sessions      *session.Store
	noPhasesStore bool
}

// realReviewResult is the result of runRealReview.
type realReviewResult struct {
	restartResult
	taskCalls int // calls of the task phase fake
}

// runRealReview runs a full-mode Runner with the real review phase on a session executor, a real
// session store and the world's real phases store. the task phase is a counting fake, and the external
// review is off (codex disabled), so the run ends after the review loop.
func (w *restartWorld) runRealReview(o restartRealReview) realReviewResult {
	w.t.Helper()
	var res realReviewResult
	log := &mocks.LoggerMock{
		PrintFunc:        func(format string, args ...any) { res.lines = append(res.lines, fmt.Sprintf(format, args...)) },
		PrintRawFunc:     func(string, ...any) {},
		PrintSectionFunc: func(status.Section) {},
		PrintAlignedFunc: func(string) {},
		PathFunc:         func() string { return "progress.txt" },
	}
	cfg := Config{
		Mode: w.mode, PlanFile: w.planFile, MaxIterations: 5, IterationDelayMs: 1,
		DefaultBranch: w.baseRef, AppConfig: testAppConfig(w.t),
	}
	r := NewWithExecutors(cfg, log, Executors{Task: o.exec}, &status.PhaseHolder{})
	r.phases.task = testTaskPhase{runFunc: func(context.Context) error {
		res.taskCalls++
		return nil
	}}
	r.SetSessionStore(o.sessions)
	if !o.noPhasesStore {
		r.SetPhasesStore(w.store)
	}
	r.SetBranchReader(restartBranches{w: w})
	r.SetGitChecker(&mocks.GitCheckerMock{
		HeadHashFunc:        func() (string, error) { return w.head, nil },
		DiffFingerprintFunc: func() (string, error) { return "diff", nil },
	})

	res.err = r.Run(w.t.Context())
	return res
}
