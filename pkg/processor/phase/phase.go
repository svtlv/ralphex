package phase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

const (
	minReviewIterations    = 3
	reviewIterationDivisor = 10
	minCodexIterations     = 3
	codexIterationDivisor  = 5
	maxCodexSummaryLen     = 5000
	minPlanIterations      = 5
	planIterationDivisor   = 5
)

//go:generate moq -out mocks/plan_review_logger.go -pkg mocks -skip-ensure -fmt goimports . PlanReviewLogger
//go:generate moq -out mocks/plan_review_prompts.go -pkg mocks -skip-ensure -fmt goimports . PlanReviewPrompts
//go:generate moq -out mocks/plan_finder.go -pkg mocks -skip-ensure -fmt goimports . PlanFinder
//go:generate moq -out mocks/session_executor.go -pkg mocks -skip-ensure -fmt goimports . SessionExecutor
//go:generate moq -out mocks/session_store.go -pkg mocks -skip-ensure -fmt goimports . SessionStore
//go:generate moq -out mocks/phases_store.go -pkg mocks -skip-ensure -fmt goimports . PhasesStore
//go:generate moq -out mocks/plan_state_store.go -pkg mocks -skip-ensure -fmt goimports . PlanStateStore
//go:generate moq -out mocks/epic_store.go -pkg mocks -skip-ensure -fmt goimports . EpicStore

// retryBackoff is the pause before re-running an iteration that timed out or hit
// a transient retry pattern, applied in the task and review retry loops.
const retryBackoff = 5 * time.Second

// Config contains the runner settings consumed by phase engines.
type Config struct {
	PlanDescription       string
	MaxIterations         int
	MaxExternalIterations int
	ReviewPatience        int
	CodexEnabled          bool
	ExternalReviewToolSet bool
	FinalizeEnabled       bool
	BaseRef               string // review base of the diff, matched by a session record
	AppConfig             *config.Config
}

func (c Config) isCodexExecutor() bool {
	return c.AppConfig != nil && c.AppConfig.Executor == config.ExecutorCodex
}

func (c Config) executorName() string {
	if c.isCodexExecutor() {
		return "codex"
	}
	return "claude"
}

// sessionTimeout returns the configured per-session timeout, 0 when none applies. a session round
// gives the same value to the replacement session it starts after a refused resume, so the policy's
// executor gating must hold for the phase that uses it: claude, or every call under --codex.
func (c Config) sessionTimeout() time.Duration {
	if c.AppConfig == nil {
		return 0
	}
	return c.AppConfig.SessionTimeout
}

// wrapExecutorError wraps a phase executor error, routing through pattern-match handling first.
// shared by task, review, and plan-creation phases (distinct from external_review's break-aware variant).
func wrapExecutorError(policy Policy, err error, execName string) error {
	if err == nil {
		return nil
	}
	if patternErr := policy.HandlePatternMatchError(err, execName); patternErr != nil {
		return fmt.Errorf("%s pattern handling: %w", execName, patternErr)
	}
	return fmt.Errorf("%s execution: %w", execName, err)
}

// Executor runs a phase prompt and returns the executor result.
type Executor interface {
	Run(ctx context.Context, prompt string) executor.Result
}

// SessionExecutor is an optional Executor capability: running a prompt inside a named session
// so a retried review round can resume it. executors that do not implement it, and executors
// whose CanResume is false, behave as plain Executors.
type SessionExecutor interface {
	Executor
	// CanResume reports whether the configured command supports session resume.
	CanResume() bool
	// NewSessionID returns an id for a new session, or "" when the executor assigns its own id.
	NewSessionID() string
	// RunSession runs the prompt inside the session described by spec.
	RunSession(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result
}

// SessionStore keeps the session record that belongs to the current progress file, so a restarted
// run can resume the session that an earlier run did not finish. it does no locking: the run
// holds the progress file lock. *session.Store satisfies it.
type SessionStore interface {
	// Read returns the stored record. ok is false with a nil error when there is none. a file with
	// unusable content is deleted and the error wraps session.ErrDiscarded.
	Read() (rec session.Record, ok bool, err error)
	// Write replaces the stored record.
	Write(rec session.Record) error
	// Clear deletes the stored record. a missing record is not an error.
	Clear() error
}

// PhasesStore keeps the phases file that belongs to the current progress file: the phases that a run
// finished, so a restarted run can skip them. it does no locking: the run holds the progress file
// lock. *session.PhasesStore satisfies it.
type PhasesStore interface {
	// Read returns the stored phases. ok is false with a nil error when there is no file. a file with
	// unusable content is deleted and the error wraps session.ErrDiscarded.
	Read() (p session.Phases, ok bool, err error)
	// Write replaces the stored phases.
	Write(p session.Phases) error
	// Clear deletes the stored phases. a missing file is not an error.
	Clear() error
}

// PlanStateStore keeps the plan state file that belongs to the current progress file: the open
// question, the open draft or the written plan of a plan creation, so a restarted run can continue
// with it. it does no locking: the run holds the progress file lock. *session.PlanStateStore
// satisfies it.
type PlanStateStore interface {
	// Read returns the stored state. ok is false with a nil error when there is no file. a file with
	// unusable content is deleted and the error wraps session.ErrDiscarded.
	Read() (st session.PlanState, ok bool, err error)
	// Write replaces the stored state.
	Write(st session.PlanState) error
	// Clear deletes the stored state. a missing file is not an error.
	Clear() error
}

// BranchReader reports the current branch and the start of the review range. the session round
// compares them with the values of a stored session record. *git.Service satisfies it.
type BranchReader interface {
	CurrentBranch() (string, error)
	// MergeBase returns the commit where HEAD and ref diverge, the start of the `ref...HEAD` diff.
	MergeBase(ref string) (string, error)
}

// Logger records plain phase progress messages.
type Logger interface {
	Print(format string, args ...any)
}

// TaskLogger records task phase progress.
type TaskLogger interface {
	Logger
	PrintRaw(format string, args ...any)
	PrintSection(section status.Section)
}

// ReviewLogger records internal review phase progress.
type ReviewLogger interface {
	Logger
	PrintSection(section status.Section)
}

// ExternalReviewLogger records external review phase progress and summaries.
type ExternalReviewLogger interface {
	Logger
	PrintSection(section status.Section)
	PrintAligned(text string)
}

// FinalizeLogger records finalize phase progress.
type FinalizeLogger interface {
	Logger
	PrintSection(section status.Section)
}

// PlanCreationLogger records interactive plan creation progress and Q&A history.
type PlanCreationLogger interface {
	Logger
	PrintRaw(format string, args ...any)
	PrintSection(section status.Section)
	LogQuestion(question string, options []string)
	LogAnswer(answer string)
	LogDraftReview(action string, feedback string)
}

// InputCollector collects user input for interactive plan creation.
type InputCollector interface {
	AskQuestion(ctx context.Context, question string, options []string) (string, error)
	AskDraftReview(ctx context.Context, title, question, draft string) (action string, feedback string, err error)
}

// GitChecker reports git state used by review loops.
type GitChecker interface {
	HeadHash() (string, error)
	DiffFingerprint() (string, error)
}

// PlanReviewLogger records plan review phase progress, findings and Q&A history.
type PlanReviewLogger interface {
	Logger
	PrintSection(section status.Section)
	PrintAligned(text string)
	LogQuestion(question string, options []string)
	LogAnswer(answer string)
}

// PlanFinder locates the plan file written by the planner during plan creation.
type PlanFinder interface {
	// FindRecent returns the most recently modified plan file changed after the given time, or "" when none.
	FindRecent(startTime time.Time) string
	// Find returns the plan file with this base name in the plans directory, or "" when there is none.
	Find(name string) string
}

// Deps holds late-bound dependencies shared by phase engines.
type Deps struct {
	Git            GitChecker
	InputCollector InputCollector
	BreakCh        <-chan struct{}
	PauseHandler   func(ctx context.Context) bool
	PlanFinder     PlanFinder
	RepoState      RepoStateReader
	Sessions       SessionStore
	Phases         PhasesStore
	Branch         BranchReader
	PlanState      PlanStateStore
	Epics          EpicStore
}

// EpicStore writes and finds the epics that a design creation makes. *design.Store satisfies it.
type EpicStore interface {
	// Write puts an accepted draft in an epic file and returns its path.
	Write(draft string) (string, error)
	// Find returns the path of the epic with this base name, or "" when there is none.
	Find(name string) string
}

// ExecutionResult is the execution output plus phase-level timeout metadata.
type ExecutionResult struct {
	Result   executor.Result
	TimedOut bool
}

// Policy applies execution retry, timeout, and sleep behavior for phase engines.
type Policy interface {
	Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt string, toolName string) ExecutionResult
	HandlePatternMatchError(err error, tool string) error
	Sleep(ctx context.Context, d time.Duration) error
}

// TaskPrompts renders task phase prompts.
type TaskPrompts interface {
	TaskPrompt() string
}

// ReviewPrompts renders internal review prompts.
type ReviewPrompts interface {
	FirstReviewPrompt() string
	SecondReviewPrompt(prefix string) string
}

// ExternalReviewPrompts renders external review and evaluation prompts.
type ExternalReviewPrompts interface {
	CodexReviewPrompt(isFirst bool, claudeResponse string) string
	CodexEvaluationPrompt(codexOutput string) string
	CustomReviewPrompt(isFirst bool, claudeResponse string) string
	CustomEvaluationPrompt(customOutput string) string
}

// PlanCreationPrompts renders interactive plan and design creation prompts.
type PlanCreationPrompts interface {
	PlanPrompt() string
	DesignPrompt() string
}

// PlanReviewPrompts renders the review prompts and the revision prompts of plans and designs.
type PlanReviewPrompts interface {
	PlanReviewPrompt(planFile, description string) string
	PlanRevisionPrompt(planFile, description, findings string) string
	DesignReviewPrompt(epicFile, description string) string
	DesignRevisionPrompt(epicFile, description, findings string) string
}

// FinalizePrompts renders finalize prompts.
type FinalizePrompts interface {
	FinalizePrompt() string
}

// Locator resolves the current plan file path.
type Locator interface {
	Path() string
}

// ErrUserAborted is returned when a user aborts task execution after a break signal.
var ErrUserAborted = errors.New("user aborted")

// ErrUserRejectedPlan is returned when a user rejects a plan draft.
var ErrUserRejectedPlan = errors.New("user rejected plan")
