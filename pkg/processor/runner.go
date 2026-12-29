// Package processor provides the main orchestration loop for ralphex execution.
package processor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/design"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/processor/phase"
	"github.com/svtlv/ralphex/pkg/status"
)

// DefaultIterationDelay is the pause between iterations to allow system to settle.
const DefaultIterationDelay = 2 * time.Second

// Mode represents the execution mode.
type Mode string

const (
	ModeFull         Mode = "full"          // full execution: tasks + reviews + codex
	ModeReview       Mode = "review"        // skip tasks, run full review pipeline
	ModeCodexOnly    Mode = "codex-only"    // skip tasks and first review, run only codex loop
	ModeTasksOnly    Mode = "tasks-only"    // run only task phase, skip all reviews
	ModePlan         Mode = "plan"          // interactive plan creation mode
	ModePlanReview   Mode = "plan-review"   // review an existing plan file (standalone --plan-review)
	ModeDesign       Mode = "design"        // interactive design creation, which writes and reviews an epic
	ModeDesignReview Mode = "design-review" // review an existing epic (standalone --design-review)
)

// Config holds runner configuration.
type Config struct {
	PlanFile              string         // path to plan file (required for full mode), or to the epic of a design review
	PlanDescription       string         // plan description for plan creation, task text for design creation
	ProgressPath          string         // path to progress file
	Mode                  Mode           // execution mode
	MaxIterations         int            // maximum iterations for task phase
	MaxExternalIterations int            // override external review iteration limit (0 = auto)
	ReviewPatience        int            // terminate external review after N unchanged rounds (0 = disabled)
	Debug                 bool           // enable debug output
	NoColor               bool           // disable color output
	IterationDelayMs      int            // delay between iterations in milliseconds
	TaskRetryCount        int            // number of times to retry failed tasks
	TaskModel             string         // model[:effort] spec for task execution; parsed by executor setup (empty = CLI defaults)
	ReviewModel           string         // model[:effort] spec for review phases; empty falls back to TaskModel
	CodexEnabled          bool           // whether codex review is enabled
	ExternalReviewToolSet bool           // when true, AppConfig.ExternalReviewTool is an explicit choice that overrides codex_enabled=false back-compat
	FinalizeEnabled       bool           // whether finalize step is enabled
	DefaultBranch         string         // default branch name (detected from repo)
	AppConfig             *config.Config // full application config (for executors and prompts)
}

// isCodexExecutor reports whether the configured task/review executor is codex
// (the --codex first-class mode). returns false when AppConfig is nil or the
// executor is anything else (claude is the default).
func (c Config) isCodexExecutor() bool {
	return c.AppConfig != nil && c.AppConfig.Executor == config.ExecutorCodex
}

// baseRef returns the review base of the diff: DefaultBranch, or "master" when it is empty.
// the prompts and the session resume check both read it, so they always see the same range.
func (c Config) baseRef() string {
	if c.DefaultBranch == "" {
		return "master"
	}
	return c.DefaultBranch
}

func toPhaseConfig(c Config) phase.Config {
	return phase.Config{
		PlanDescription:       c.PlanDescription,
		MaxIterations:         c.MaxIterations,
		MaxExternalIterations: c.MaxExternalIterations,
		ReviewPatience:        c.ReviewPatience,
		CodexEnabled:          c.CodexEnabled,
		ExternalReviewToolSet: c.ExternalReviewToolSet,
		FinalizeEnabled:       c.FinalizeEnabled,
		BaseRef:               c.baseRef(),
		AppConfig:             c.AppConfig,
	}
}

//go:generate moq -out mocks/executor.go -pkg mocks -skip-ensure -fmt goimports . Executor
//go:generate moq -out mocks/logger.go -pkg mocks -skip-ensure -fmt goimports . Logger
//go:generate moq -out mocks/input_collector.go -pkg mocks -skip-ensure -fmt goimports . InputCollector
//go:generate moq -out mocks/git_checker.go -pkg mocks -skip-ensure -fmt goimports . GitChecker

// Executor runs CLI commands and returns results.
type Executor interface {
	Run(ctx context.Context, prompt string) executor.Result
}

// Logger provides logging functionality.
type Logger interface {
	Print(format string, args ...any)
	PrintRaw(format string, args ...any)
	PrintSection(section status.Section)
	PrintAligned(text string)
	LogQuestion(question string, options []string)
	LogAnswer(answer string)
	LogDraftReview(action string, feedback string)
	Path() string
}

// InputCollector provides interactive input collection for plan creation.
type InputCollector interface {
	AskQuestion(ctx context.Context, question string, options []string) (string, error)
	AskDraftReview(ctx context.Context, title, question, draft string) (action string, feedback string, err error)
}

// GitChecker provides git state inspection for the review loop.
type GitChecker interface {
	HeadHash() (string, error)
	DiffFingerprint() (string, error)
}

// Executors groups the executor dependencies for the Runner.
// Role-named: Task is used for the task phase, Review for review phases (nil = use Task),
// External for the external review phase (nil = no external review), Custom is the
// custom external review script executor.
type Executors struct {
	Task     Executor
	Review   Executor // optional: separate executor for review phases (nil = use Task)
	External Executor // external review executor (codex or wrapper); nil when Executor=codex or external review disabled
	Custom   *executor.CustomExecutor
}

// Runner orchestrates the execution loop.
type Runner struct {
	cfg         Config
	log         Logger
	phaseHolder *status.PhaseHolder
	deps        *phase.Deps
	phases      runnerPhases
	finished    *phase.FinishedPhases // skips the phases that a previous run finished, records the ones this run finishes
}

type taskPhaseRunner interface {
	Run(ctx context.Context) error
}

type taskPlanValidator interface {
	ValidatePlanHasTasks() error
}

type reviewPhaseRunner interface {
	FirstOutcome(ctx context.Context) (completed bool, err error)
	Loop(ctx context.Context, prefix string) error
}

type externalReviewPhaseRunner interface {
	Tool() string
	Run(ctx context.Context) (phase.ExternalReviewOutcome, error)
}

type finalizePhaseRunner interface {
	RunOutcome(ctx context.Context) (phase.FinalizeOutcome, error)
}

type planCreationPhaseRunner interface {
	Run(ctx context.Context) error
	PlanFile() string
}

type planReviewPhaseRunner interface {
	Run(ctx context.Context, req phase.PlanReviewRequest) error
}

type runnerPhases struct {
	task          taskPhaseRunner
	taskValidator taskPlanValidator
	review        reviewPhaseRunner
	external      externalReviewPhaseRunner
	finalize      finalizePhaseRunner
	planCreation  planCreationPhaseRunner
	planReview    planReviewPhaseRunner
}

// New creates a new Runner with the given configuration and shared phase holder.
// If codex is enabled but the binary is not found in PATH, it is automatically disabled with a warning.
func New(cfg Config, log Logger, holder *status.PhaseHolder) *Runner {
	factory := &executorFactory{}
	resolvedCfg, execs := factory.Build(cfg, log)
	return NewWithExecutors(resolvedCfg, log, execs, holder)
}

// NewWithExecutors creates a new Runner with custom executors (for testing).
func NewWithExecutors(cfg Config, log Logger, execs Executors, holder *status.PhaseHolder) *Runner {
	if holder == nil {
		holder = &status.PhaseHolder{}
	}

	// determine iteration delay from config or default
	iterDelay := DefaultIterationDelay
	if cfg.IterationDelayMs > 0 {
		iterDelay = time.Duration(cfg.IterationDelayMs) * time.Millisecond
	}

	// determine task retry count from config
	// appConfig.TaskRetryCountSet means user explicitly set it (even to 0 for no retries)
	retryCount := 1
	if cfg.AppConfig != nil && cfg.AppConfig.TaskRetryCountSet {
		retryCount = cfg.TaskRetryCount
	} else if cfg.TaskRetryCount > 0 {
		retryCount = cfg.TaskRetryCount
	}

	// determine wait-on-limit duration from config
	var waitOnLimit time.Duration
	if cfg.AppConfig != nil {
		waitOnLimit = cfg.AppConfig.WaitOnLimit
	}

	// if no separate review executor, use the same as task executor
	review := execs.Review
	if review == nil {
		review = execs.Task
	}

	locator := newPlanLocator(cfg)
	policy := newRetryPolicy(retryPolicyOpts{cfg: cfg, log: log, waitOnLimit: waitOnLimit})
	prompts := newPromptBuilder(promptBuilderOpts{cfg: cfg, log: log, locator: locator})
	phaseCfg := toPhaseConfig(cfg)
	deps := &phase.Deps{}
	breaks := phase.NewBreakController(deps)
	git := phase.NewGitState(deps, log)
	taskPhase := phase.NewTaskPhase(phase.TaskPhaseOpts{
		Cfg: phaseCfg, Log: log, Exec: execs.Task, Policy: policy, Prompts: prompts,
		Locator: locator, Deps: deps, Breaks: breaks, Git: git, IterationDelay: iterDelay, RetryCount: retryCount,
	})
	reviewPhase := phase.NewReviewPhase(phase.ReviewPhaseOpts{
		Cfg: phaseCfg, Log: log, Exec: review, Policy: policy, Prompts: prompts,
		Git: git, PhaseHolder: holder, IterationDelay: iterDelay, Deps: deps, Locator: locator,
	})
	externalPhase := phase.NewExternalReviewPhase(phase.ExternalReviewPhaseOpts{
		Cfg: phaseCfg, Log: log, External: execs.External, Custom: execs.Custom, Review: review,
		Policy: policy, Prompts: prompts, Breaks: breaks, Git: git, PhaseHolder: holder, IterationDelay: iterDelay,
		Deps: deps, Locator: locator,
	})
	finalizePhase := phase.NewFinalizePhase(phase.FinalizePhaseOpts{
		Cfg: phaseCfg, Log: log, Exec: review, Policy: policy, Prompts: prompts, PhaseHolder: holder,
		Git: git, Deps: deps, Locator: locator,
	})
	// the design modes create and review an epic, every other mode a plan
	kind := phase.KindPlan
	if cfg.Mode == ModeDesign || cfg.Mode == ModeDesignReview {
		kind = phase.KindDesign
	}
	planCreationPhase := phase.NewPlanCreationPhase(phase.PlanCreationPhaseOpts{
		Kind: kind, Cfg: phaseCfg, Log: log, Exec: execs.Task, Policy: policy, Prompts: prompts,
		Deps: deps, PhaseHolder: holder, IterationDelay: iterDelay,
	})
	planReviewPhase := phase.NewPlanReviewPhase(phase.PlanReviewPhaseOpts{
		Kind: kind, Cfg: phaseCfg, Log: log, Planner: execs.Task, External: execs.External, Custom: execs.Custom,
		Policy: policy, Prompts: prompts, Deps: deps, PhaseHolder: holder,
	})
	phases := runnerPhases{
		task: taskPhase, taskValidator: taskPhase, review: reviewPhase,
		external: externalPhase, finalize: finalizePhase, planCreation: planCreationPhase,
		planReview: planReviewPhase,
	}

	finished := phase.NewFinishedPhases(phase.FinishedPhasesOpts{
		Cfg: phaseCfg, Mode: string(cfg.Mode), Log: log, Deps: deps, Locator: locator,
	})

	return &Runner{
		cfg:         cfg,
		log:         log,
		phaseHolder: holder,
		deps:        deps,
		phases:      phases,
		finished:    finished,
	}
}

// SetInputCollector sets the input collector for plan creation mode.
func (r *Runner) SetInputCollector(c InputCollector) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.InputCollector = c
}

// SetGitChecker sets the git checker for no-commit detection in review loops.
func (r *Runner) SetGitChecker(g GitChecker) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.Git = g
}

// SetPlanFinder sets the finder used to locate the plan file written during plan creation.
func (r *Runner) SetPlanFinder(f phase.PlanFinder) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.PlanFinder = f
}

// SetSessionStore sets the store that keeps the session record beside the progress file,
// so a restarted run can resume an interrupted session.
func (r *Runner) SetSessionStore(s phase.SessionStore) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.Sessions = s
}

// SetPhasesStore sets the store that keeps the phases file beside the progress file, so a restarted
// run can skip the phases that this run finished.
func (r *Runner) SetPhasesStore(s phase.PhasesStore) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.Phases = s
}

// SetPlanStateStore sets the store that keeps the plan state beside the progress file, so a restarted
// plan creation shows the saved question or draft and finds the plan that is already written.
func (r *Runner) SetPlanStateStore(s phase.PlanStateStore) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.PlanState = s
}

// SetEpicStore sets the store that writes and finds the epic of a design creation.
func (r *Runner) SetEpicStore(s phase.EpicStore) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.Epics = s
}

// PlanFile returns the plan file of the plan creation, or the epic of the design creation, written in
// this run or in an earlier one. it is empty in every other mode and when no file was found.
func (r *Runner) PlanFile() string {
	return r.phases.planCreation.PlanFile()
}

// SetBranchReader sets the reader of the current branch, which a session record is matched against.
func (r *Runner) SetBranchReader(b phase.BranchReader) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.Branch = b
}

// SetRepoState sets the repository state reader used by the plan review read-only guard.
func (r *Runner) SetRepoState(s phase.RepoStateReader) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.RepoState = s
}

// SetBreakCh sets the break channel for manual termination of review and task loops.
// each value sent on the channel triggers one break event (repeatable, not close-based).
func (r *Runner) SetBreakCh(ch <-chan struct{}) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.BreakCh = ch
}

// SetPauseHandler sets the callback invoked when a break signal is received during task iteration.
// the handler should prompt the user and return true to resume or false to abort.
// if nil, break during task phase returns ErrUserAborted immediately.
func (r *Runner) SetPauseHandler(fn func(ctx context.Context) bool) {
	if r.deps == nil {
		r.deps = &phase.Deps{}
	}
	r.deps.PauseHandler = fn
}

// Run executes the main loop based on configured mode.
func (r *Runner) Run(ctx context.Context) error {
	switch r.cfg.Mode {
	case ModeFull:
		return r.runFull(ctx)
	case ModeReview:
		return r.runReviewOnly(ctx)
	case ModeCodexOnly:
		return r.runCodexOnly(ctx)
	case ModeTasksOnly:
		return r.runTasksOnly(ctx)
	case ModePlan:
		return r.runPlan(ctx)
	case ModePlanReview:
		return r.runPlanReview(ctx)
	case ModeDesign:
		return r.runDesign(ctx)
	case ModeDesignReview:
		return r.runDesignReview(ctx)
	default:
		return fmt.Errorf("unknown mode: %s", r.cfg.Mode)
	}
}

// runPlan creates a plan interactively, then offers the plan review on the file the planner wrote.
func (r *Runner) runPlan(ctx context.Context) error {
	if err := r.phases.planCreation.Run(ctx); err != nil {
		if errors.Is(err, ErrUserRejectedPlan) {
			return ErrUserRejectedPlan
		}
		return fmt.Errorf("plan creation phase: %w", err)
	}

	planFile := r.PlanFile()
	if planFile == "" {
		r.log.Print("plan file not found, skipping plan review")
		return nil
	}

	req := phase.PlanReviewRequest{PlanFile: planFile, Description: r.cfg.PlanDescription}
	if err := r.phases.planReview.Run(ctx, req); err != nil {
		return fmt.Errorf("plan review phase: %w", err)
	}
	return nil
}

// runDesign creates a design epic interactively, then offers the design review on the written epic.
// a restart with a saved epic gets it from the creation phase with no session and goes to the review.
func (r *Runner) runDesign(ctx context.Context) error {
	if err := r.phases.planCreation.Run(ctx); err != nil {
		if errors.Is(err, ErrUserRejectedPlan) {
			return ErrUserRejectedPlan
		}
		return fmt.Errorf("design creation phase: %w", err)
	}
	return r.reviewDesign(ctx, r.PlanFile(), r.cfg.PlanDescription)
}

// runDesignReview reviews an existing epic without a design session. the title of the epic is the
// task of the review, because the task text of the design run is not known here.
func (r *Runner) runDesignReview(ctx context.Context) error {
	if r.cfg.PlanFile == "" {
		return errors.New("epic file required for design-review mode")
	}
	data, err := os.ReadFile(r.cfg.PlanFile)
	if err != nil {
		return fmt.Errorf("read epic: %w", err)
	}

	r.phaseHolder.Set(status.PhasePlan)
	return r.reviewDesign(ctx, r.cfg.PlanFile, design.Parse(data).Title)
}

// reviewDesign runs the review loop on an epic, for both design modes.
func (r *Runner) reviewDesign(ctx context.Context, epicFile, description string) error {
	req := phase.PlanReviewRequest{PlanFile: epicFile, Description: description}
	if err := r.phases.planReview.Run(ctx, req); err != nil {
		return fmt.Errorf("design review phase: %w", err)
	}
	return nil
}

// runPlanReview reviews an existing plan file without planner questions or drafts.
func (r *Runner) runPlanReview(ctx context.Context) error {
	if r.cfg.PlanFile == "" {
		return errors.New("plan file required for plan-review mode")
	}
	description, err := plan.ExtractOverview(r.cfg.PlanFile)
	if err != nil {
		return fmt.Errorf("read plan overview: %w", err)
	}

	r.phaseHolder.Set(status.PhasePlan)
	req := phase.PlanReviewRequest{PlanFile: r.cfg.PlanFile, Description: description}
	if err := r.phases.planReview.Run(ctx, req); err != nil {
		return fmt.Errorf("plan review phase: %w", err)
	}
	return nil
}

// runFull executes the complete pipeline: tasks → review → codex → review.
func (r *Runner) runFull(ctx context.Context) error {
	if r.cfg.PlanFile == "" {
		return errors.New("plan file required for full mode")
	}
	if err := r.phases.taskValidator.ValidatePlanHasTasks(); err != nil {
		return fmt.Errorf("validate task plan: %w", err)
	}

	// phase 1: task execution
	if err := r.runTask(ctx); err != nil {
		return err
	}

	// phase 2 and 2.1: first review pass, then the review loop before external review
	if err := r.runInternalReview(ctx); err != nil {
		return err
	}

	// phase 2.5+3: external review → post-external review → finalize
	if err := r.runExternalAndPostReview(ctx); err != nil {
		return err
	}

	r.log.Print("all phases completed successfully")
	return nil
}

// runReviewOnly executes only the review pipeline: review → external review → review.
func (r *Runner) runReviewOnly(ctx context.Context) error {
	// phase 1 and 1.1: first review, then the review loop before external review
	if err := r.runInternalReview(ctx); err != nil {
		return err
	}

	// phase 2+3: external review → post-external review → finalize
	if err := r.runExternalAndPostReview(ctx); err != nil {
		return err
	}

	r.log.Print("review phases completed successfully")
	return nil
}

// runCodexOnly executes only the external-review pipeline: external review → review → finalize.
func (r *Runner) runCodexOnly(ctx context.Context) error {
	if err := r.runExternalAndPostReview(ctx); err != nil {
		return err
	}

	r.log.Print("codex phases completed successfully")
	return nil
}

// runExternalAndPostReview runs the shared external-review → post-review → finalize pipeline.
// used by runFull, runReviewOnly, and runCodexOnly to avoid duplicating this sequence.
func (r *Runner) runExternalAndPostReview(ctx context.Context) error {
	tool := r.phases.external.Tool()
	if tool == "none" {
		r.log.Print("external review disabled, skipping...")
		return r.runFinalize(ctx)
	}

	hadFindings, err := r.runExternalReview(ctx, tool)
	if err != nil {
		return err
	}

	if !hadFindings {
		r.log.Print("external review found no issues, skipping post-%s claude review", tool)
		return r.runFinalize(ctx)
	}

	err = r.runFinishable(ctx, phase.FinishedPostExternalReview, func() (bool, error) {
		r.phaseHolder.Set(status.PhaseReview)

		commitPrefix := "IMPORTANT: Before starting the review, run `git status`. " +
			"If there are uncommitted changes from previous review phases, " +
			"stage and commit them with message: " +
			"`fix: address code review findings`\n" +
			"Then continue with the sequence below.\n\n"
		if loopErr := r.phases.review.Loop(ctx, commitPrefix); loopErr != nil {
			return false, fmt.Errorf("post-external review loop: %w", loopErr)
		}
		return true, nil
	})
	if err != nil {
		return err
	}

	return r.runFinalize(ctx)
}

// runTasksOnly executes only task phase, skipping all reviews.
func (r *Runner) runTasksOnly(ctx context.Context) error {
	if r.cfg.PlanFile == "" {
		return errors.New("plan file required for tasks-only mode")
	}
	if err := r.phases.taskValidator.ValidatePlanHasTasks(); err != nil {
		return fmt.Errorf("validate task plan: %w", err)
	}

	if err := r.runTask(ctx); err != nil {
		return err
	}

	r.log.Print("task execution completed successfully")
	return nil
}

// runTask runs the task phase unless the previous run finished it.
func (r *Runner) runTask(ctx context.Context) error {
	return r.runFinishable(ctx, phase.FinishedTask, func() (bool, error) {
		r.phaseHolder.Set(status.PhaseTask)
		r.log.PrintRaw("starting task execution phase\n")

		if err := r.phases.task.Run(ctx); err != nil {
			if errors.Is(err, ErrUserAborted) {
				r.log.Print("task phase aborted by user")
				return false, ErrUserAborted
			}
			return false, fmt.Errorf("task phase: %w", err)
		}
		return true, nil
	})
}

// runInternalReview runs the first review pass and the review loop before external review, each
// unless the previous run finished it.
func (r *Runner) runInternalReview(ctx context.Context) error {
	err := r.runFinishable(ctx, phase.FinishedFirstReview, func() (bool, error) {
		completed, err := r.phases.review.FirstOutcome(ctx)
		if err != nil {
			return false, fmt.Errorf("first review: %w", err)
		}
		return completed, nil
	})
	if err != nil {
		return err
	}

	return r.runFinishable(ctx, phase.FinishedReviewLoop, func() (bool, error) {
		if err := r.phases.review.Loop(ctx, ""); err != nil {
			return false, fmt.Errorf("pre-external review loop: %w", err)
		}
		return true, nil
	})
}

// runExternalReview runs the external review unless the previous run finished it and reports whether
// the review found issues. a skipped review takes the answer from the entry that the previous run recorded.
// it is recorded only when the loop ended normally: a manual break returns no error but is unfinished.
func (r *Runner) runExternalReview(ctx context.Context, tool string) (hadFindings bool, err error) {
	entry, skipped, err := r.finished.Skip(phase.FinishedExternalReview, phase.WithTool(tool))
	if err != nil {
		return false, fmt.Errorf("finished phases: %w", err)
	}
	if skipped {
		return entry.HadFindings, nil
	}

	r.phaseHolder.Set(status.PhaseCodex)
	r.log.PrintSection(status.NewGenericSection(tool + " external review"))

	outcome, err := r.phases.external.Run(ctx)
	if err != nil {
		return false, fmt.Errorf("%s loop: %w", tool, err)
	}
	if outcome.Completed {
		r.recordFinished(ctx, phase.FinishedExternalReview, phase.WithTool(tool), phase.WithFindings(outcome.HadFindings))
	} else {
		r.finished.Unfinished()
	}
	return outcome.HadFindings, nil
}

// runFinalize runs the finalize step unless the previous run finished it. finalize is best effort,
// so a disabled, failed or FAILED step returns no error but is not recorded.
func (r *Runner) runFinalize(ctx context.Context) error {
	_, skipped, err := r.finished.Skip(phase.FinishedFinalize)
	if err != nil {
		return fmt.Errorf("finished phases: %w", err)
	}
	if skipped {
		return nil
	}

	outcome, err := r.phases.finalize.RunOutcome(ctx)
	if err != nil {
		return fmt.Errorf("finalize phase: %w", err)
	}
	if outcome.Completed {
		r.recordFinished(ctx, phase.FinishedFinalize)
	} else {
		r.finished.Unfinished()
	}
	return nil
}

// runFinishable runs a phase that reports no outcome beyond completed: a nil error with completed true
// means it finished, and a nil error with completed false (a soft skip such as a timed-out first review)
// leaves it unrecorded. a phase that the previous run finished is skipped. a failed cut of the stale
// entries stops the run before the phase, because an old entry left on disk could skip a phase that must run.
func (r *Runner) runFinishable(ctx context.Context, name string, run func() (completed bool, err error)) error {
	_, skipped, err := r.finished.Skip(name)
	if err != nil {
		return fmt.Errorf("finished phases: %w", err)
	}
	if skipped {
		return nil
	}
	completed, err := run()
	if err != nil {
		return err
	}
	if completed {
		r.recordFinished(ctx, name)
	} else {
		r.finished.Unfinished()
	}
	return nil
}

// recordFinished records a phase that ended cleanly. a canceled context records nothing: a child
// that a signal killed can exit with no error, and that is not a finished phase.
func (r *Runner) recordFinished(ctx context.Context, name string, opts ...phase.FinishedOption) {
	if ctx.Err() != nil {
		r.finished.Unfinished()
		return
	}
	r.finished.Done(name, opts...)
}

// ErrUserAborted is a sentinel error returned when the user aborts or declines to resume after a break
// signal (Ctrl+\). it is propagated as a non-nil error so that callers (including mode entrypoints) can
// detect it and treat it as a clean user-initiated exit, avoiding further review/finalize steps.
var ErrUserAborted = phase.ErrUserAborted

// ErrUserRejectedPlan is returned when user rejects the plan draft.
var ErrUserRejectedPlan = phase.ErrUserRejectedPlan
