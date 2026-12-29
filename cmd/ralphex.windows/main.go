// Package main provides ralphex - autonomous plan execution with Claude Code.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jessevdk/go-flags"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/design"
	"github.com/svtlv/ralphex/pkg/git"
	"github.com/svtlv/ralphex/pkg/input"
	"github.com/svtlv/ralphex/pkg/notify"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/processor"
	"github.com/svtlv/ralphex/pkg/progress"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
	"github.com/svtlv/ralphex/pkg/web"
)

// opts holds all command-line options.
type opts struct {
	MaxIterations           int           `short:"m" long:"max-iterations" description:"maximum task iterations (default: 50)"`
	MaxExternalIterations   int           `long:"max-external-iterations" default:"0" description:"override external review iteration limit (0 = auto)"`
	ReviewPatience          int           `long:"review-patience" default:"0" description:"terminate external review after N unchanged rounds (0 = disabled)"`
	PlanModel               string        `long:"plan-model" description:"model for plan creation as model[:effort] (falls back to --task-model)"`
	DesignModel             string        `long:"design-model" description:"model for design creation and design review as model[:effort] (falls back to --plan-model, then --task-model)"`
	TaskModel               string        `long:"task-model" description:"model for task execution as model[:effort] (e.g., opus, opus:high, :medium)"`
	ReviewModel             string        `long:"review-model" description:"model for review phases as model[:effort] (falls back to --task-model)"`
	ClaudeCommand           string        `long:"claude-command" description:"override claude-compatible command for this run"`
	ClaudeArgs              string        `long:"claude-args" description:"override claude-compatible command args for this run"`
	ExternalReviewTool      string        `long:"external-review-tool" choice:"codex" choice:"custom" choice:"none" description:"override external review tool for this run"`
	CustomReviewScript      string        `long:"custom-review-script" description:"override custom external review script for this run"`
	Review                  bool          `short:"r" long:"review" description:"skip task execution, run full review pipeline"`
	ExternalOnly            bool          `short:"e" long:"external-only" description:"skip tasks and first review, run only external review loop"`
	CodexOnly               bool          `short:"c" long:"codex-only" description:"alias for --external-only (deprecated)"`
	TasksOnly               bool          `short:"t" long:"tasks-only" description:"run only task phase, skip all reviews"`
	BaseRef                 string        `short:"b" long:"base-ref" description:"override default branch for review diffs (branch name or commit hash)"`
	Wait                    time.Duration `long:"wait" description:"wait duration on rate limit before retry (e.g. 1h, 30m)"`
	SessionTimeout          time.Duration `long:"session-timeout" description:"per-session timeout for task/review executor (e.g. 30m, 1h); external review in Claude mode excluded"`
	IdleTimeout             time.Duration `long:"idle-timeout" description:"kill claude/codex executor session after no output for this duration (e.g. 5m, 10m)"`
	SkipFinalize            bool          `long:"skip-finalize" description:"skip finalize step even if enabled in config"`
	PreserveAnthropicAPIKey bool          `long:"preserve-anthropic-api-key" description:"pass ANTHROPIC_API_KEY through to claude (for users authenticating Claude Code via API key rather than OAuth/keychain)"`
	Codex                   bool          `long:"codex" description:"use codex CLI as the executor for plan and design creation, task, review, and finalize phases (skips external review)"`
	PassClaudeMd            bool          `long:"pass-claude-md" description:"pass project CLAUDE.md to codex via project_doc_fallback_filenames; user-level ~/.claude/CLAUDE.md is NOT auto-passed but a one-time setup hint is shown (codex executor only)"`
	Worktree                bool          `long:"worktree" description:"run in isolated git worktree"`
	Branch                  string        `long:"branch" description:"override branch name for worktree/branch creation (default: derived from plan filename)"`
	PlanDescription         string        `long:"plan" description:"create plan interactively (enter plan description)"`
	PlanReview              bool          `long:"plan-review" description:"review an existing plan file before implementation (plan file as argument, optional)"`
	Story                   string        `long:"story" description:"plan one story of an epic (story id; epic file as argument, optional)"`
	Design                  string        `long:"design" description:"write a design epic interactively (enter the task)"`
	DesignReview            bool          `long:"design-review" description:"review an existing design epic (epic file as argument, optional)"`
	Debug                   bool          `short:"d" long:"debug" description:"enable debug logging"`
	NoColor                 bool          `long:"no-color" description:"disable color output"`
	Version                 bool          `short:"v" long:"version" description:"print version and exit"`
	Serve                   bool          `short:"s" long:"serve" description:"start web dashboard for real-time streaming"`
	Port                    int           `short:"p" long:"port" default:"8080" description:"web dashboard port"`
	Host                    string        `long:"host" default:"127.0.0.1" env:"RALPHEX_WEB_HOST" description:"web dashboard listen address"`
	Watch                   []string      `short:"w" long:"watch" description:"directories to watch for progress files (repeatable)"`
	Init                    bool          `long:"init" description:"initialize local .ralphex/ config directory in current project"`
	Reset                   bool          `long:"reset" description:"interactively reset global config to embedded defaults"`
	DumpDefaults            string        `long:"dump-defaults" description:"extract raw embedded defaults to specified directory"`
	ConfigDir               string        `long:"config-dir" env:"RALPHEX_CONFIG_DIR" description:"custom config directory"`

	PlanFile string `positional-arg-name:"plan-file" description:"path to plan file (optional, uses fzf if omitted); the epic file with --story or --design-review"`

	// set by markFlagsSet after parsing; true when the flag was explicitly provided on the CLI
	waitSet           bool
	sessionTimeoutSet bool
	idleTimeoutSet    bool

	claudeCommandSet      bool
	claudeArgsSet         bool
	externalReviewToolSet bool
	customReviewScriptSet bool
	storySet              bool
	designSet             bool
}

// markFlagsSet detects which duration flags were explicitly provided on the CLI
// so that --flag 0 can override a non-zero config value.
func (o *opts) markFlagsSet(parser *flags.Parser) {
	if parser == nil {
		return
	}
	o.waitSet = isFlagSet(parser, "wait")
	o.sessionTimeoutSet = isFlagSet(parser, "session-timeout")
	o.idleTimeoutSet = isFlagSet(parser, "idle-timeout")
	o.claudeCommandSet = isFlagSet(parser, "claude-command")
	o.claudeArgsSet = isFlagSet(parser, "claude-args")
	o.externalReviewToolSet = isFlagSet(parser, "external-review-tool")
	o.customReviewScriptSet = isFlagSet(parser, "custom-review-script")
	o.storySet = isFlagSet(parser, "story")
	o.designSet = isFlagSet(parser, "design")
}

var revision = "unknown"

// resolveVersion returns the best available version string.
// priority: ldflags revision → module version from go install → VCS commit hash → "unknown".
func resolveVersion() string {
	if revision != "unknown" {
		return revision
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return revision
	}
	// go install sets module version to the tag (e.g. v0.10.0)
	if bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	// local build without ldflags — try VCS revision
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:7]
		}
	}
	return revision
}

// stderrLog is a simple logger that writes to stderr.
// satisfies notify.logger interface for use before progress logger is available.
type stderrLog struct{}

func (stderrLog) Print(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// startupInfo holds parameters for printing startup information.
type startupInfo struct {
	PlanFile                string
	PlanDescription         string // used for plan and design mode instead of PlanFile
	DesignModel             string // model[:effort] spec of the design session; empty outside the design modes
	Branch                  string
	Mode                    processor.Mode
	MaxIterations           int
	ProgressPath            string
	Executor                string
	PassClaudeMd            bool
	PreserveAnthropicAPIKey bool   // when true, surfaced in the banner so users can spot wrong-context runs before claude bills the wrong account
	CodexModel              string // resolved model for codex plan/task phase; "" means codex picks from ~/.codex/config.toml
	CodexEffort             string // resolved reasoning effort for codex plan/task phase; "" means codex default
	CodexReviewModel        string // resolved model for codex review phase; shown only when it differs from CodexModel
	CodexReviewEffort       string // resolved reasoning effort for codex review phase; shown only when it differs from CodexEffort
	CodexSandbox            string // resolved sandbox for codex executor; always non-empty when Executor == codex
}

// executePlanRequest holds parameters for plan execution.
type executePlanRequest struct {
	PlanFile       string
	Mode           processor.Mode
	GitSvc         *git.Service
	Config         *config.Config
	Colors         *progress.Colors
	DefaultBranch  string // actual default branch for branch/worktree creation (config or auto-detect)
	BaseRef        string // base reference for review diffs and templates (--base-ref override or DefaultBranch)
	NotifySvc      *notify.Service
	BranchOverride string              // branch name override (--branch flag); empty = derive from plan filename
	WtCleanup      *worktreeCleanupFn  // worktree cleanup for interrupt handler; nil when not in worktree mode
	WtPreserve     *atomic.Bool        // set on archive failure to keep the worktree; nil when not in worktree mode
	ProgressLog    *progress.Logger    // pre-created logger (worktree mode); nil in normal mode
	PhaseHolder    *status.PhaseHolder // pre-created holder (worktree mode); nil in normal mode
	EpicFile       string              // absolute path of the epic of a --story run; empty without one or outside the repository
	ProgressStem   string              // progress filename stem of plan creation; empty = derive from the description
}

// worktreeCleanupFn holds a worktree cleanup function with mutex for safe cross-goroutine access.
// the interrupt watcher goroutine calls cleanup on force-exit, while the main goroutine populates it.
type worktreeCleanupFn struct {
	mu sync.Mutex
	fn func()
}

func (c *worktreeCleanupFn) set(fn func()) {
	c.mu.Lock()
	c.fn = fn
	c.mu.Unlock()
}

func (c *worktreeCleanupFn) call() {
	c.mu.Lock()
	fn := c.fn
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func main() {
	if os.Getenv("GO_FLAGS_COMPLETION") == "" {
		fmt.Printf("ralphex %s\n", resolveVersion())
	}

	var o opts
	parser := flags.NewParser(&o, flags.Default)
	parser.Usage = "[OPTIONS] [plan-file]"

	args, err := parser.Parse()
	if err != nil {
		var flagsErr *flags.Error
		if errors.As(err, &flagsErr) && flagsErr.Type == flags.ErrHelp {
			os.Exit(0)
		}
		os.Exit(1)
	}

	if o.Version {
		os.Exit(0)
	}

	// handle positional argument
	if len(args) > 0 {
		o.PlanFile = args[0]
	}

	// setup context with signal handling
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// detect explicitly-set zero values for duration flags so --flag 0 can disable config values.
	// go-flags can't distinguish "not provided" from "set to zero" via the field alone.
	o.markFlagsSet(parser)

	if err := run(ctx, o); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o opts) error {
	// suppress ^C echo in terminal before setting up interrupt watcher
	restoreTerminal := disableCtrlCEcho()
	defer restoreTerminal()

	// worktree cleanup function, populated after worktree creation.
	// synchronized for safe access from the interrupt watcher goroutine.
	wtCleanup := &worktreeCleanupFn{}

	// print immediate feedback when context is canceled (Ctrl+C).
	// returned cleanup ensures goroutine exits when run() returns, avoiding leaks in tests.
	defer startInterruptWatcher(ctx, func() {
		restoreTerminal()
		wtCleanup.call()
	})()

	// validate conflicting flags
	if err := validateFlags(o); err != nil {
		return err
	}

	// handle early-exit flags (before full config load)
	if done, err := handleEarlyFlags(o); err != nil || done {
		return err
	}

	// load config first to get custom command paths
	cfg, err := config.Load(o.ConfigDir)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := applyCLIOverrides(o, cfg); err != nil { //nolint:govet // intentional shadow: scoped err for early return
		return err
	}

	// create colors from config (all colors guaranteed populated via fallback)
	colors := progress.NewColors(cfg.Colors)

	// create notification service (nil if no channels configured)
	notifySvc, err := notify.New(cfg.NotifyParams, stderrLog{})
	if err != nil {
		return fmt.Errorf("create notification service: %w", err)
	}

	// watch-only mode: --serve with watch dirs (CLI or config) and no plan file
	// runs web dashboard without plan execution, can run from any directory
	if isWatchOnlyMode(o, cfg.WatchDirs) {
		return runWatchOnly(ctx, o, cfg, colors)
	}

	// check dependencies using configured command (or default "claude").
	// when executor=codex, claude is not used for any phase, so its absence is fine;
	// codex itself is checked here so absence is reported up-front rather than
	// as a cryptic exec failure on the first task.
	depCheck := checkClaudeDep
	if cfg.Executor == config.ExecutorCodex {
		depCheck = checkCodexDep
	}
	if depErr := depCheck(cfg); depErr != nil {
		return depErr
	}

	// require running from repo root.
	// when using a non-git vcs command, skip the .git check — rely on NewService's
	// rev-parse --show-toplevel for repo validation instead (pure hg repos have no .git).
	if cfg.VcsCommand == "" || cfg.VcsCommand == "git" {
		if _, statErr := os.Stat(".git"); statErr != nil {
			return errors.New("must run from repository root (no .git directory found); run from the repo root or 'git init' for a new project")
		}
	}

	// open git repository via Service
	gitSvc, err := openGitService(colors, cfg.VcsCommand)
	if err != nil {
		return fmt.Errorf("open git repo: %w", err)
	}
	gitSvc.SetCommitTrailer(cfg.CommitTrailer)

	// ensure repository has commits (prompts to create initial commit if empty)
	if ensureErr := ensureRepoHasCommits(ctx, gitSvc, os.Stdin, os.Stdout); ensureErr != nil {
		return ensureErr
	}

	autoDetected := gitSvc.GetDefaultBranch()
	// defaultBranch is for branch/worktree creation (no --base-ref, it can be a commit hash)
	defaultBranch := resolveDefaultBranch("", cfg.DefaultBranch, autoDetected)
	// baseRef is for review diffs and {{DEFAULT_BRANCH}} template variable (--base-ref override)
	baseRef := resolveDefaultBranch(o.BaseRef, cfg.DefaultBranch, autoDetected)

	mode := determineMode(o)

	// create plan selector for use by plan selection and plan mode
	selector := plan.NewSelector(cfg.PlansDir, colors)

	req := executePlanRequest{
		Mode:           mode,
		GitSvc:         gitSvc,
		Config:         cfg,
		Colors:         colors,
		DefaultBranch:  defaultBranch,
		BaseRef:        baseRef,
		NotifySvc:      notifySvc,
		WtCleanup:      wtCleanup,
		BranchOverride: o.Branch,
	}

	if runMode := documentModeRunner(o, mode); runMode != nil {
		return runMode(ctx, o, req, selector)
	}
	return selectAndExecutePlan(ctx, o, req, selector)
}

// documentModeRunner returns the run function of a mode that creates or reviews a document and has
// its own flow, with no plan to execute selected first. it returns nil for every other mode.
func documentModeRunner(o opts, mode processor.Mode) func(context.Context, opts, executePlanRequest, *plan.Selector) error {
	switch mode {
	case processor.ModePlan:
		// --story is plan mode too: it only builds the plan description from an epic
		if o.Story != "" {
			return runStoryMode
		}
		return runPlanMode
	case processor.ModeDesign:
		return runDesignMode
	case processor.ModeDesignReview:
		return runDesignReviewMode
	case processor.ModePlanReview:
		// reviews an existing plan without a branch or worktree
		return runPlanReviewMode
	default:
		return nil
	}
}

// selectAndExecutePlan selects a plan file, sets up branch or worktree, and runs execution.
func selectAndExecutePlan(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	// plan is optional only for review modes (ModeReview, ModeCodexOnly)
	planOptional := req.Mode == processor.ModeReview || req.Mode == processor.ModeCodexOnly
	planFile, err := selector.Select(ctx, o.PlanFile, planOptional)
	if err != nil {
		// check for auto-plan-mode: no plans found on default branch
		handled, autoPlanErr := tryAutoPlanMode(ctx, err, o, req, selector)
		if handled {
			return autoPlanErr
		}
		return fmt.Errorf("select plan: %w", err)
	}

	req.PlanFile = planFile

	// worktree mode: create worktree, chdir into it, run execution from there.
	if req.Config.WorktreeEnabled && planFile != "" && modeRequiresBranch(req.Mode) {
		return runWithWorktree(ctx, o, req)
	}

	if err := req.GitSvc.EnsureLocalGitignore(); err != nil {
		return fmt.Errorf("ensure gitignore: %w", err)
	}
	if planFile != "" && modeRequiresBranch(req.Mode) {
		if err := req.GitSvc.CreateBranchForPlan(planFile, req.DefaultBranch, req.BranchOverride); err != nil {
			return fmt.Errorf("create branch for plan: %w", err)
		}
	}

	return executePlan(ctx, o, req)
}

// getCurrentBranch returns the current git branch name or "unknown" if unavailable.
func getCurrentBranch(gitSvc *git.Service) string {
	branch, err := gitSvc.CurrentBranch()
	if err != nil || branch == "" {
		return "unknown"
	}
	return branch
}

// tryAutoPlanMode attempts to switch to plan mode when no plans are found on the default branch.
// when no plans are found but auto-plan-mode does not apply, it returns (true, err) with an
// explanatory error so the user always learns why interactive plan creation was not offered.
// returns (true, nil) if the user canceled, (true, err) if plan mode was attempted or refused
// with a reason, or (false, nil) if the selection error is unrelated to missing plans.
func tryAutoPlanMode(ctx context.Context, err error, o opts, req executePlanRequest,
	selector *plan.Selector) (bool, error) {
	// only a missing-plans error is a candidate for auto-plan-mode; other errors propagate as-is.
	if !errors.Is(err, plan.ErrNoPlansFound) {
		return false, nil
	}

	// interactive plan creation only runs in full execution mode; explain when another mode suppresses it.
	if o.Review || o.ExternalOnly || o.CodexOnly || o.TasksOnly {
		return true, fmt.Errorf("interactive plan creation is not available in this mode; provide an existing plan file: %w", err)
	}

	isDefault, branchErr := req.GitSvc.IsDefaultBranch(req.DefaultBranch)
	if branchErr != nil {
		return true, fmt.Errorf(
			"cannot offer interactive plan creation: failed to determine current branch (%v); "+
				"pass a plan file or use --plan: %w", branchErr, err)
	}
	if !isDefault {
		// normalize the default-branch name for display the same way matchesDefaultBranch compares it:
		// strip the origin/ prefix and fall back to main/master when unset, so the hint names the
		// local branch the user can actually switch to rather than "origin/main" or an empty string.
		defaultName := strings.TrimPrefix(req.DefaultBranch, "origin/")
		if defaultName == "" {
			defaultName = "main/master"
		}
		return true, fmt.Errorf(
			"interactive plan creation is only offered on the default branch %q (currently on %q); "+
				"switch to %q, pass a plan file, or use --plan: %w",
			defaultName, getCurrentBranch(req.GitSvc), defaultName, err)
	}

	description := plan.PromptDescription(ctx, os.Stdin, req.Colors)
	if description == "" {
		return true, nil // user canceled
	}

	o.PlanDescription = description
	req.Mode = processor.ModePlan
	return true, runPlanMode(ctx, o, req, selector)
}

// progressLogResult holds the result of progress logger setup.
type progressLogResult struct {
	holder   *status.PhaseHolder
	baseLog  *progress.Logger
	closeLog func()
}

// setupProgressLogger creates or reuses a progress logger and phase holder.
// when req.ProgressLog and req.PhaseHolder are pre-created (worktree mode), uses them directly.
func setupProgressLogger(o opts, req executePlanRequest, branch string) (progressLogResult, error) {
	holder := req.PhaseHolder
	if holder == nil {
		holder = &status.PhaseHolder{}
	}

	var baseLog *progress.Logger
	var closeOnce sync.Once
	closeLog := func() {} // no-op default for externally-owned logger
	if req.ProgressLog != nil {
		baseLog = req.ProgressLog
	} else {
		var err error
		baseLog, err = progress.NewLogger(progress.Config{
			PlanFile:       req.PlanFile,
			Mode:           string(req.Mode),
			Branch:         branch,
			BranchOverride: req.BranchOverride,
			Params:         runHeaderParams(o, req.Config, req.Mode),
			NoColor:        o.NoColor,
		}, req.Colors, holder)
		if err != nil {
			return progressLogResult{}, fmt.Errorf("create progress logger: %w", err)
		}
		closeLog = func() {
			closeOnce.Do(func() {
				if closeErr := baseLog.Close(); closeErr != nil {
					fmt.Fprintf(os.Stderr, "warning: failed to close progress log: %v\n", closeErr)
				}
			})
		}
	}
	return progressLogResult{holder: holder, baseLog: baseLog, closeLog: closeLog}, nil
}

// sendNotification sends a completion or failure notification.
// uses context.Background() because the parent ctx may be canceled (e.g. SIGINT),
// and the notification timeout is applied inside Send() independently.
func sendNotification(req executePlanRequest, branch, elapsed string, stats git.DiffStats, runErr error) {
	req.NotifySvc.Send(context.Background(), buildNotifyResult(req, branch, elapsed, stats, runErr))
}

// buildNotifyResult constructs a notify.Result from execution parameters.
func buildNotifyResult(req executePlanRequest, branch, elapsed string, stats git.DiffStats, runErr error) notify.Result {
	result := notify.Result{
		Mode:     string(req.Mode),
		PlanFile: req.PlanFile,
		Branch:   branch,
		Duration: elapsed,
	}
	if runErr != nil {
		result.Status = "failure"
		result.Error = runErr.Error()
	} else {
		result.Status = "success"
		result.Files = stats.Files
		result.Additions = stats.Additions
		result.Deletions = stats.Deletions
	}
	return result
}

// displayStats prints completion summary with optional diff statistics and paths.
// mirrors the startup header format using displayMeta for plan/branch/progress.
// shows archivedPlan, the path in completed/, when the archive succeeded; original path when it was
// skipped or failed. a failed archive can still have moved the file on disk, which is
// what the planMoveErr note points at: it is non-nil only when the archive was attempted
// and failed, and it goes last because the warning at the failure site is well above the
// completion line.
func displayStats(req executePlanRequest, baseLog *progress.Logger, runnerLog processor.Logger, stats git.DiffStats, elapsed, branch string,
	archivedPlan string, planMoveErr error) {
	if stats.Files > 0 {
		// under --serve the runner logger is the BroadcastLogger, which also publishes the line
		if w, ok := runnerLog.(interface{ LogDiffStats(int, int, int) }); ok {
			w.LogDiffStats(stats.Files, stats.Additions, stats.Deletions)
		} else {
			baseLog.LogDiffStats(stats.Files, stats.Additions, stats.Deletions)
		}
		req.Colors.Info().Printf("\ncompleted in %s (%d files, +%d/-%d lines)\n",
			elapsed, stats.Files, stats.Additions, stats.Deletions)
	} else {
		req.Colors.Info().Printf("\ncompleted in %s\n", elapsed)
	}

	planPath, planNote := "", ""
	if req.PlanFile != "" {
		planPath = req.PlanFile
		if archivedPlan != "" {
			planPath = archivedPlan
			// in worktree mode the archive exists only in the branch's history: the worktree is
			// deleted moments later and the main checkout keeps the user's own untouched copy,
			// so an unqualified path names a file that is about to resolve to nothing.
			// a worktree still marked for retention means the move is not known to be committed.
			if req.WtPreserve != nil && !req.WtPreserve.Load() {
				planNote = " (committed on branch " + branch + ")"
			}
		}
	}
	displayMeta(req.Colors, 2, planPath, planNote, branch, baseLog.Path())
	wtKept := req.WtPreserve != nil && req.WtPreserve.Load()
	if planMoveErr == nil {
		// git status may show nothing for this copy, and git worktree remove then deletes it without a warning
		if wtKept {
			req.Colors.Warn().Printf("  plan moved without a commit, worktree kept at %s - copy the plan before removing it\n",
				req.GitSvc.Root())
		}
		return
	}
	// a retained worktree is about to stop being the working directory, so name it explicitly:
	// a bare "git status" after the chdir back would inspect the main checkout instead.
	if wtKept {
		root := req.GitSvc.Root()
		req.Colors.Warn().Printf("  plan archive did not complete: %v\n"+
			"  worktree kept at %s - inspect with git -C %s status --ignored and copy anything you need, "+
			"then git worktree remove %s before retrying\n",
			planMoveErr, root, root, root)
		return
	}
	req.Colors.Warn().Printf("  plan archive did not complete: %v (check git status)\n", planMoveErr)
}

// displayMeta prints plan (if set), branch, and progress log path with the given indent.
// file paths are converted to relative for readability.
// planNote, when non-empty, is appended after the plan path and is not a path itself.
func displayMeta(colors *progress.Colors, indent int, planFile, planNote, branch, progressPath string) {
	pad := strings.Repeat(" ", indent)
	if planFile != "" {
		colors.Info().Printf("%splan: %s%s\n", pad, toRelPath(planFile), planNote)
	}
	colors.Info().Printf("%sbranch: %s\n", pad, branch)
	colors.Info().Printf("%sprogress log: %s\n", pad, toRelPath(progressPath))
}

// keepDashboardAlive keeps the web dashboard running after execution completes.
// blocks until context is canceled (Ctrl+C). no-op if --serve is not enabled.
func keepDashboardAlive(ctx context.Context, o opts, req executePlanRequest, closeLog func()) {
	if !o.Serve {
		return
	}
	closeLog()
	req.Colors.Info().Printf("web dashboard still running at http://%s:%d (press Ctrl+C to exit)\n",
		web.ConnectHost(o.Host), o.Port)
	<-ctx.Done()
}

// executePlan runs the main execution loop for a plan file.
// handles progress logging, web dashboard, runner execution, and post-execution tasks.
// when req.ProgressLog and req.PhaseHolder are pre-created (worktree mode), uses them directly.
func executePlan(ctx context.Context, o opts, req executePlanRequest) error {
	branch := getCurrentBranch(req.GitSvc)

	// set up progress logger and phase holder
	plr, err := setupProgressLogger(o, req, branch)
	if err != nil {
		return err
	}
	defer plr.closeLog()

	// wrap logger with broadcast logger if --serve is enabled
	var runnerLog processor.Logger = plr.baseLog
	if o.Serve {
		params := runHeaderParams(o, req.Config, req.Mode)
		dashboard := web.NewDashboard(web.DashboardConfig{
			BaseLog:  plr.baseLog,
			Port:     o.Port,
			Host:     o.Host,
			PlanFile: req.PlanFile,
			Branch:   branch,
			RunParams: web.FormatRunParams(params.Executor, params.DesignModel, params.PlanModel,
				params.TaskModel, params.ReviewModel),
			WatchDirs:       o.Watch,
			ConfigWatchDirs: req.Config.WatchDirs,
			Colors:          req.Colors,
		}, plr.holder)
		var dashErr error
		runnerLog, dashErr = dashboard.Start(ctx)
		if dashErr != nil {
			wrapped := fmt.Errorf("start dashboard: %w", dashErr)
			plr.baseLog.SetFailed(wrapped)
			return wrapped
		}
	}

	// resolve effective codex model/effort for the banner so it reflects what
	// the codex task and review executors actually receive (--task-model /
	// --review-model resolved against codex_model / codex_reasoning_effort).
	// only under the codex executor — in claude mode the banner codex lines are
	// not shown and the max-effort warning would be a false positive (max is a
	// valid claude effort).
	var codex codexBannerInfo
	if req.Config.Executor == config.ExecutorCodex {
		codex = codexModelBanner(o, req.Config)
	}

	// print startup info
	printStartupInfo(startupInfo{
		PlanFile:                req.PlanFile,
		Branch:                  branch,
		Mode:                    req.Mode,
		MaxIterations:           resolveMaxIterations(o.MaxIterations, req.Config),
		ProgressPath:            plr.baseLog.Path(),
		Executor:                req.Config.Executor,
		PassClaudeMd:            req.Config.PassClaudeMd,
		PreserveAnthropicAPIKey: req.Config.PreserveAnthropicAPIKey,
		CodexModel:              codex.taskModel,
		CodexEffort:             codex.taskEffort,
		CodexReviewModel:        codex.reviewModel,
		CodexReviewEffort:       codex.reviewEffort,
		CodexSandbox:            req.Config.CodexExecutorSandbox(),
	}, req.Colors)
	if codex.maxDropped {
		req.Colors.Warn().Printf("codex does not support 'max' reasoning effort; ignoring (valid: low, medium, high, xhigh)\n")
	}

	// create and run the runner
	r := createRunner(req, o, runnerLog, plr.holder)

	// listen for SIGQUIT (Ctrl+\) for manual break during task and review loops
	if breakCh := startBreakSignal(); breakCh != nil {
		r.SetBreakCh(breakCh)
		r.SetPauseHandler(makePauseHandler(os.Stdin, os.Stdout))
	}

	if runErr := r.Run(ctx); runErr != nil {
		// mark logger as failed so Close writes "Failed:" footer, preserving history
		// for restart. Applies to ErrUserAborted too — user aborts are not completions.
		// abort keeps the raw error in the footer (self-descriptive); real failures
		// use the wrapped error so the footer matches what the caller sees.
		if errors.Is(runErr, processor.ErrUserAborted) {
			plr.baseLog.SetFailed(runErr)
			fmt.Fprintln(os.Stderr, "aborted by user, plan left in place")
			return nil
		}
		wrapped := fmt.Errorf("runner: %w", runErr)
		plr.baseLog.SetFailed(wrapped)
		sendNotification(req, branch, plr.baseLog.Elapsed(), git.DiffStats{}, runErr)
		return wrapped
	}

	elapsed := plr.baseLog.Elapsed()

	// stats are taken before the archive: afterwards the plan is a rename whose sides differ by
	// every ticked checkbox, so under diff.renames=false git counts its content at both paths.
	// get diff stats for completion message (optional - errors logged but don't block).
	// use worktree GitSvc (has correct HEAD with committed changes).
	stats, statsErr := req.GitSvc.DiffStats(req.BaseRef)
	if statsErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to get diff stats: %v\n", statsErr)
	}

	// track actual success so the completion summary reflects where the plan really lives
	archivedPlan, planMoveErr := archivePlan(req, runnerLog)

	// notify after the archive so a retained worktree is already recorded when the message goes out
	sendNotification(req, branch, elapsed, stats, nil)

	displayStats(req, plr.baseLog, runnerLog, stats, elapsed, branch, archivedPlan, planMoveErr)
	keepDashboardAlive(ctx, o, req, plr.closeLog)

	return nil
}

// runWithWorktree creates a worktree, creates the progress logger (before chdir so it lands
// in the main repo), chdirs into the worktree, and runs executePlan. On return CWD is always
// restored; the worktree is removed unless the plan archive left state behind in it, in which
// case it is kept for recovery. req.WtCleanup is populated for interrupt handler use.
func runWithWorktree(ctx context.Context, o opts, req executePlanRequest) (err error) {
	wtPath, planNeedsCommit, err := req.GitSvc.CreateWorktreeForPlan(req.PlanFile, req.DefaultBranch,
		req.BranchOverride, req.EpicFile)
	if err != nil {
		return fmt.Errorf("create worktree: %w", err)
	}

	// register early cleanup so the interrupt handler's force-exit path (os.Exit after 5s)
	// can remove the worktree even during setup. overwritten with full cleanup after chdir.
	// RemoveWorktree is idempotent, so double-call from both early and safety-net defer is safe.
	req.WtCleanup.set(func() {
		if rmErr := req.GitSvc.RemoveWorktree(wtPath); rmErr != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to remove worktree: %v\n", rmErr)
		}
	})

	// safety net: remove worktree if setup fails before main cleanup is registered.
	// once main cleanup takes over (setupDone=true), this defer becomes a no-op.
	setupDone := false
	defer func() {
		if !setupDone {
			if rmErr := req.GitSvc.RemoveWorktree(wtPath); rmErr != nil {
				fmt.Fprintf(os.Stderr, "warning: failed to remove worktree after setup error: %v\n", rmErr)
			}
		}
	}()

	if igErr := req.GitSvc.EnsureLocalGitignore(); igErr != nil {
		fmt.Fprintf(os.Stderr, "warning: gitignore setup: %v\n", igErr)
	}

	origDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}

	// resolve the plan copy inside the worktree - the file the run actually ticks. computed here
	// rather than after the chdir so the progress header can record it for the dashboard.
	wtPlanFile := worktreePlanFile(req.PlanFile, req.GitSvc.Root(), wtPath)

	// create progress logger BEFORE chdir so progress files land in main repo's .ralphex/progress/.
	// use branch name derived from plan file since gitSvc still points at the main repo (on master).
	holder := &status.PhaseHolder{}
	branch := req.GitSvc.EffectiveBranchName(req.PlanFile, req.BranchOverride)
	baseLog, err := progress.NewLogger(progress.Config{
		PlanFile:         req.PlanFile,
		WorktreePlanFile: wtPlanFile,
		Mode:             string(req.Mode),
		Branch:           branch,
		BranchOverride:   req.BranchOverride,
		Params:           runHeaderParams(o, req.Config, req.Mode),
		NoColor:          o.NoColor,
	}, req.Colors, holder)
	if err != nil {
		return fmt.Errorf("create progress logger: %w", err)
	}
	defer func() {
		// mark failure on any error return so Close writes "Failed:" instead of "Completed:",
		// preserving progress history across restart (issue #288)
		if err != nil {
			baseLog.SetFailed(err)
		}
		if closeErr := baseLog.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to close progress log: %v\n", closeErr)
		}
	}()

	// chdir into worktree
	if err = os.Chdir(wtPath); err != nil {
		return fmt.Errorf("chdir to worktree: %w", err)
	}

	// register cleanup: restore CWD and remove worktree.
	// sync.Once prevents double-execution between defer and interrupt handler's force-exit path.
	// wtPreserve is written by archivePlan and read here from the interrupt watcher's goroutine.
	wtPreserve := &atomic.Bool{}
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() { cleanupWorktree(req.GitSvc, origDir, wtPath, wtPreserve) })
	}
	setupDone = true // disable safety-net defer, main cleanup takes over
	req.WtCleanup.set(cleanup)
	defer cleanup()

	// open git service inside worktree
	wtGitSvc, err := git.NewService(".", req.Colors.Info(), req.Config.VcsCommand)
	if err != nil {
		return fmt.Errorf("open worktree git service: %w", err)
	}
	wtGitSvc.SetCommitTrailer(req.Config.CommitTrailer)

	// commit plan file on the feature branch (inside worktree), not on the default branch
	if planNeedsCommit {
		if commitErr := wtGitSvc.CommitPlanFile(req.PlanFile, req.GitSvc.Root(), req.EpicFile); commitErr != nil {
			return fmt.Errorf("commit plan in worktree: %w", commitErr)
		}
	}

	// a relative plan path leaves wtPlanFile empty; it still resolves correctly from inside
	// the worktree, so run with it unchanged.
	runPlanFile := wtPlanFile
	if runPlanFile == "" {
		runPlanFile = req.PlanFile
	}

	return executePlan(ctx, o, executePlanRequest{
		PlanFile:      runPlanFile,
		Mode:          req.Mode,
		GitSvc:        wtGitSvc,
		Config:        req.Config,
		Colors:        req.Colors,
		DefaultBranch: req.DefaultBranch,
		BaseRef:       req.BaseRef,
		NotifySvc:     req.NotifySvc,
		WtPreserve:    wtPreserve,
		ProgressLog:   baseLog,
		PhaseHolder:   holder,
	})
}

// cleanupWorktree restores the original working directory and removes the worktree.
// removal is skipped when preserve is set, which covers the whole archive attempt: removal is
// forced, so anything the attempt left in the worktree - a rename staged by a rejected commit
// most of all, or a plan moved without a commit - would go with it. the message is deliberately generic
// about what is there, since an archive that failed before touching the tree leaves nothing to recover.
func cleanupWorktree(gitSvc *git.Service, origDir, wtPath string, preserve *atomic.Bool) {
	if chdirErr := os.Chdir(origDir); chdirErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to restore working directory: %v\n", chdirErr)
	}
	if preserve.Load() {
		fmt.Fprintf(os.Stderr, "worktree kept at %s: the plan archive is not committed\n"+
			"inspect with git -C %s status --ignored and copy anything you need, "+
			"then git worktree remove %s before retrying this plan\n",
			wtPath, wtPath, wtPath)
		return
	}
	if rmErr := gitSvc.RemoveWorktree(wtPath); rmErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to remove worktree: %v\n", rmErr)
	}
}

// worktreePlanFile maps an absolute plan path from the main repo onto its copy inside wtPath.
// It resolves symlinks on the plan path to match the repo root (macOS: /tmp -> /private/tmp),
// then joins the repo-relative remainder onto the worktree root, mirroring the layout
// copyToWorktree writes to. A plan outside repoRoot therefore maps to a path outside wtPath
// too, which is where the copy really lands. Returns "" only when planFile is relative or
// filepath.Rel cannot relate the two, leaving the caller to keep the original path.
func worktreePlanFile(planFile, repoRoot, wtPath string) string {
	if !filepath.IsAbs(planFile) {
		return ""
	}
	resolved := planFile
	if r, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = r
	}
	rel, err := filepath.Rel(repoRoot, resolved)
	if err != nil {
		return ""
	}
	return filepath.Join(wtPath, rel)
}

// openGitService creates a git.Service for the current directory.
// vcsCmd specifies the vcs command to use (e.g. "git" or path to a wrapper script).
func openGitService(colors *progress.Colors, vcsCmd string) (*git.Service, error) {
	svc, err := git.NewService(".", colors.Info(), vcsCmd)
	if err != nil {
		return nil, fmt.Errorf("new git service: %w", err)
	}
	return svc, nil
}

// checkClaudeDep checks that the claude command is available in PATH.
func checkClaudeDep(cfg *config.Config) error {
	claudeCmd := cfg.ClaudeCommand
	if claudeCmd == "" {
		claudeCmd = "claude"
	}
	if _, err := exec.LookPath(claudeCmd); err != nil {
		return fmt.Errorf("%s not found in PATH; install Claude Code or set claude_command in config to a compatible CLI", claudeCmd)
	}
	return nil
}

// checkCodexDep checks that the codex command is available in PATH.
// used when executor=codex (--codex) so codex absence is reported up-front
// with a clean message rather than a cryptic exec error on the first task.
func checkCodexDep(cfg *config.Config) error {
	codexCmd := cfg.CodexCommand
	if codexCmd == "" {
		codexCmd = "codex"
	}
	if _, err := exec.LookPath(codexCmd); err != nil {
		return fmt.Errorf("%s not found in PATH; install the codex CLI or set codex_command in config", codexCmd)
	}
	return nil
}

// isWatchOnlyMode returns true if running in watch-only mode.
// watch-only mode runs the web dashboard without executing any plan.
func isWatchOnlyMode(o opts, configWatchDirs []string) bool {
	return o.Serve && o.PlanFile == "" && o.PlanDescription == "" && o.Story == "" && o.Design == "" &&
		!o.DesignReview && !o.PlanReview && (len(o.Watch) > 0 || len(configWatchDirs) > 0)
}

// runWatchOnly starts the web dashboard in watch-only mode without plan execution.
func runWatchOnly(ctx context.Context, o opts, cfg *config.Config, colors *progress.Colors) error {
	dirs := web.ResolveWatchDirs(o.Watch, cfg.WatchDirs)
	dashboard := web.NewDashboard(web.DashboardConfig{
		Port:   o.Port,
		Host:   o.Host,
		Colors: colors,
	}, nil)
	if watchErr := dashboard.RunWatchOnly(ctx, dirs); watchErr != nil {
		return fmt.Errorf("run watch-only mode: %w", watchErr)
	}
	return nil
}

// determineMode returns the execution mode based on CLI flags.
func determineMode(o opts) processor.Mode {
	switch {
	case o.Design != "":
		return processor.ModeDesign
	case o.DesignReview:
		return processor.ModeDesignReview
	case o.PlanDescription != "" || o.Story != "":
		return processor.ModePlan
	case o.PlanReview:
		return processor.ModePlanReview
	case o.TasksOnly:
		return processor.ModeTasksOnly
	case o.ExternalOnly || o.CodexOnly:
		return processor.ModeCodexOnly
	case o.Review:
		return processor.ModeReview
	default:
		return processor.ModeFull
	}
}

// modeRequiresBranch returns true if the mode requires creating a feature branch.
// ModeFull and ModeTasksOnly both execute tasks that make commits, requiring a branch.
func modeRequiresBranch(mode processor.Mode) bool {
	return mode == processor.ModeFull || mode == processor.ModeTasksOnly
}

// makePauseHandler returns a context-aware pause handler for task loop breaks.
// on break, prints a message and waits for Enter to resume or context cancellation to abort.
// stdin read runs in a goroutine so the handler responds to Ctrl+C (SIGINT) promptly.
func makePauseHandler(stdin io.Reader, stdout io.Writer) func(ctx context.Context) bool {
	return func(ctx context.Context) bool {
		fmt.Fprintln(stdout, "\nsession interrupted. press Enter to continue, Ctrl+C to abort")

		resultCh := make(chan bool, 1)
		go func() {
			buf := make([]byte, 1)
			n, _ := stdin.Read(buf) // blocks until Enter or EOF
			resultCh <- n > 0       // true = Enter (resume), false = EOF (abort)
		}()

		select {
		case resume := <-resultCh:
			return resume
		case <-ctx.Done():
			return false
		}
	}
}

// archivePlan moves a completed plan into completed/ and reports a failure through the runner
// logger, so the progress file holds it - a bare stderr write left no trace in the run's own record.
// the archive always runs against req.GitSvc, so in worktree mode the move and its commit land
// on the feature branch alongside the ticked plan rather than in the user's main checkout.
// it returns the path of the archived plan, empty when there is none; displayStats prints it, and repeats the
// error at the end of the summary.
func archivePlan(req executePlanRequest, log processor.Logger) (archived string, err error) {
	if !shouldMovePlan(req) {
		return "", nil
	}

	// armed before the move rather than on failure: a hook that hangs until the interrupt
	// watcher's force-exit fires would otherwise have cleanup delete the worktree mid-archive,
	// taking the staged rename with it. cleared again only once the archive has committed: after a
	// move without a commit the worktree holds the only archived copy.
	if req.WtPreserve != nil {
		req.WtPreserve.Store(true)
	}

	archived, movedOnly, moveErr := req.GitSvc.MovePlanToCompleted(req.PlanFile)
	if moveErr != nil {
		// under --serve the runner logger is the BroadcastLogger, which also publishes the warning
		if w, ok := log.(web.WarnWriter); ok {
			w.Warn("failed to move plan to completed: %v", moveErr)
		} else {
			log.Print("WARN: failed to move plan to completed: %v", moveErr)
		}
		return "", fmt.Errorf("move %s: %w", filepath.Base(req.PlanFile), moveErr)
	}
	if req.WtPreserve != nil && !movedOnly {
		req.WtPreserve.Store(false)
	}
	return archived, nil
}

// shouldMovePlan returns true when a completed plan file should be moved to the
// completed/ directory: plan file is set, mode requires a branch, and the user
// has not opted out via move_plan_on_completion=false.
func shouldMovePlan(req executePlanRequest) bool {
	return req.PlanFile != "" && modeRequiresBranch(req.Mode) && req.Config.MovePlanOnCompletion
}

// validateFlags checks for conflicting CLI flags.
func validateFlags(o opts) error {
	if err := validateDesignReviewFlags(o); err != nil {
		return err
	}
	if err := validateDesignFlags(o); err != nil {
		return err
	}
	if err := validateStoryFlags(o); err != nil {
		return err
	}
	if o.PlanDescription != "" && o.PlanFile != "" {
		return errors.New("--plan flag conflicts with plan file argument; use one or the other")
	}
	if err := validatePlanReviewFlags(o); err != nil {
		return err
	}
	if o.Wait < 0 {
		return fmt.Errorf("--wait must be non-negative, got %s", o.Wait)
	}
	if o.SessionTimeout < 0 {
		return fmt.Errorf("--session-timeout must be non-negative, got %s", o.SessionTimeout)
	}
	if o.IdleTimeout < 0 {
		return fmt.Errorf("--idle-timeout must be non-negative, got %s", o.IdleTimeout)
	}
	// --codex / --pass-claude-md / --external-only / --codex-only / --external-review-tool
	// mutual-exclusion checks are deferred to applyCodexOverrides, which runs after the
	// config-file merge so that executor=codex coming from config is also enforced.
	return nil
}

// flagConflict is a flag or argument that a mode flag cannot be combined with.
type flagConflict struct {
	set  bool
	flag string
}

// checkFlagConflicts returns an error for the first set conflict of the mode flag name.
func checkFlagConflicts(name string, conflicts []flagConflict) error {
	for _, c := range conflicts {
		if c.set {
			return fmt.Errorf("%s flag conflicts with %s; use one or the other", name, c.flag)
		}
	}
	return nil
}

// validateDesignFlags checks --design for an empty value, and for conflicts with other mode flags and
// with a file argument.
func validateDesignFlags(o opts) error {
	if !o.designSet && o.Design == "" {
		return nil
	}
	if strings.TrimSpace(o.Design) == "" {
		return errors.New(`--design needs a task, for example --design="add data export"`)
	}
	return checkFlagConflicts("--design", []flagConflict{
		{o.PlanDescription != "", "--plan"},
		{o.storySet || o.Story != "", "--story"},
		{o.PlanReview, "--plan-review"},
		{o.Review, "--review"},
		{o.ExternalOnly, "--external-only"},
		{o.CodexOnly, "--codex-only"},
		{o.TasksOnly, "--tasks-only"},
		{o.PlanFile != "", "a file argument"},
	})
}

// validateDesignReviewFlags checks --design-review for conflicts with other mode flags.
func validateDesignReviewFlags(o opts) error {
	if !o.DesignReview {
		return nil
	}
	return checkFlagConflicts("--design-review", []flagConflict{
		{o.designSet || o.Design != "", "--design"},
		{o.PlanDescription != "", "--plan"},
		{o.storySet || o.Story != "", "--story"},
		{o.PlanReview, "--plan-review"},
		{o.Review, "--review"},
		{o.ExternalOnly, "--external-only"},
		{o.CodexOnly, "--codex-only"},
		{o.TasksOnly, "--tasks-only"},
	})
}

// validatePlanReviewFlags checks --plan-review for conflicts with other mode flags.
func validatePlanReviewFlags(o opts) error {
	if !o.PlanReview {
		return nil
	}
	return checkFlagConflicts("--plan-review", []flagConflict{
		{o.PlanDescription != "", "--plan"},
		{o.Review, "--review"},
		{o.ExternalOnly, "--external-only"},
		{o.CodexOnly, "--codex-only"},
		{o.TasksOnly, "--tasks-only"},
	})
}

// validateStoryFlags checks --story for an empty value and for conflicts with other mode flags.
func validateStoryFlags(o opts) error {
	if !o.storySet && o.Story == "" {
		return nil
	}
	if strings.TrimSpace(o.Story) == "" {
		return errors.New("--story needs a story id, for example --story=1")
	}
	return checkFlagConflicts("--story", []flagConflict{
		{o.PlanDescription != "", "--plan"},
		{o.PlanReview, "--plan-review"},
		{o.Review, "--review"},
		{o.ExternalOnly, "--external-only"},
		{o.CodexOnly, "--codex-only"},
		{o.TasksOnly, "--tasks-only"},
	})
}

// createRunner creates a processor.Runner with the given configuration.
func createRunner(req executePlanRequest, o opts, log processor.Logger, holder *status.PhaseHolder) *processor.Runner {
	// --codex-only mode forces codex enabled regardless of config
	codexEnabled := req.Config.CodexEnabled
	if req.Mode == processor.ModeCodexOnly {
		codexEnabled = true
	}
	// resolve max external iterations: CLI flag > config file > 0 (auto)
	maxExtIter := req.Config.MaxExternalIterations
	if o.MaxExternalIterations > 0 {
		maxExtIter = o.MaxExternalIterations
	}

	// resolve review patience: CLI flag > config file > 0 (disabled)
	reviewPatience := req.Config.ReviewPatience
	if o.ReviewPatience > 0 {
		reviewPatience = o.ReviewPatience
	}

	r := processor.New(processor.Config{
		PlanFile:              req.PlanFile,
		ProgressPath:          log.Path(),
		Mode:                  req.Mode,
		MaxIterations:         resolveMaxIterations(o.MaxIterations, req.Config),
		MaxExternalIterations: maxExtIter,
		ReviewPatience:        reviewPatience,
		Debug:                 o.Debug,
		NoColor:               o.NoColor,
		IterationDelayMs:      req.Config.IterationDelayMs,
		TaskRetryCount:        req.Config.TaskRetryCount,
		CodexEnabled:          codexEnabled,
		ExternalReviewToolSet: o.externalReviewToolSet,
		FinalizeEnabled:       req.Config.FinalizeEnabled,
		DefaultBranch:         req.BaseRef,
		TaskModel:             resolveSpec(o.TaskModel, req.Config.TaskModel),
		ReviewModel:           resolveReviewSpec(o, req.Config),
		AppConfig:             req.Config,
	}, log, holder)
	if req.GitSvc != nil {
		r.SetGitChecker(req.GitSvc)
		// the run holds the progress file lock, so the store needs no locking of its own
		r.SetSessionStore(session.NewStore(log.Path()))
		r.SetPhasesStore(session.NewPhasesStore(log.Path()))
		r.SetBranchReader(req.GitSvc)
	}
	return r
}

func printStartupInfo(info startupInfo, colors *progress.Colors) {
	if info.Mode == processor.ModePlan || info.Mode == processor.ModeDesign {
		// the mode names are the words for what the run creates
		colors.Info().Printf("starting interactive %s creation\n", info.Mode)
		colors.Info().Printf("request: %s\n", info.PlanDescription)
		colors.Info().Printf("branch: %s (max %d iterations)\n", info.Branch, info.MaxIterations)
		colors.Info().Printf("progress log: %s\n", toRelPath(info.ProgressPath))
		if info.DesignModel != "" {
			colors.Info().Printf("design model: %s\n", info.DesignModel)
		}
		printExecutorInfo(info, colors)
		if info.PreserveAnthropicAPIKey {
			colors.Warn().Printf("auth: ANTHROPIC_API_KEY passthrough enabled\n")
		}
		colors.Info().Printf("\n")
		return
	}

	// the review modes run a capped number of rounds, not max_iterations
	switch info.Mode {
	case processor.ModePlanReview:
		colors.Info().Printf("starting plan review\n")
		displayMeta(colors, 0, info.PlanFile, "", info.Branch, info.ProgressPath)
	case processor.ModeDesignReview:
		colors.Info().Printf("starting design review\n")
		colors.Info().Printf("epic: %s\n", toRelPath(info.PlanFile))
		displayMeta(colors, 0, "", "", info.Branch, info.ProgressPath)
		if info.DesignModel != "" {
			colors.Info().Printf("design model: %s\n", info.DesignModel)
		}
	default:
		modeStr := ""
		if info.Mode != processor.ModeFull {
			modeStr = fmt.Sprintf(" (%s mode)", info.Mode)
		}
		colors.Info().Printf("starting ralphex loop (max %d iterations)%s\n", info.MaxIterations, modeStr)
		displayMeta(colors, 0, info.PlanFile, "", info.Branch, info.ProgressPath)
	}
	printExecutorInfo(info, colors)
	if info.PreserveAnthropicAPIKey {
		colors.Warn().Printf("auth: ANTHROPIC_API_KEY passthrough enabled\n")
	}
	colors.Info().Printf("\n")
}

func printExecutorInfo(info startupInfo, colors *progress.Colors) {
	if info.Executor != config.ExecutorCodex {
		return
	}
	colors.Info().Printf("executor: codex (external review skipped)\n")
	// codex effective config: skip lines we don't know (ralphex did not
	// override them, so codex picks from ~/.codex/config.toml). sandbox is
	// always resolved via CodexExecutorSandbox so it's always present.
	if info.CodexModel != "" {
		colors.Info().Printf("  model: %s\n", info.CodexModel)
	}
	if info.CodexSandbox != "" {
		colors.Info().Printf("  sandbox: %s\n", info.CodexSandbox)
	}
	if info.CodexEffort != "" {
		colors.Info().Printf("  reasoning effort: %s\n", info.CodexEffort)
	}
	// review model/effort lines appear only when the review phase resolves to a
	// different model or effort than the task phase (separate --review-model). an
	// empty review value that still differs from a set task value means the review
	// executor inherits codex's own config — render that explicitly so the banner
	// does not imply the review phase reuses the task value.
	if info.CodexReviewModel != info.CodexModel {
		colors.Info().Printf("  review model: %s\n", codexBannerValue(info.CodexReviewModel))
	}
	if info.CodexReviewEffort != info.CodexEffort {
		colors.Info().Printf("  review reasoning effort: %s\n", codexBannerValue(info.CodexReviewEffort))
	}
	if info.PassClaudeMd {
		colors.Info().Printf("claude.md: project CLAUDE.md passthrough enabled\n")
	}
}

// codexBannerValue renders a resolved codex model/effort value for the startup
// banner. an empty value means the codex executor inherits that field from the
// user's ~/.codex/config.toml, so it is labeled explicitly rather than shown blank.
func codexBannerValue(v string) string {
	if v == "" {
		return "(inherits ~/.codex/config.toml)"
	}
	return v
}

// codexBannerInfo holds the resolved codex primary/review model and effort for
// the startup banner.
type codexBannerInfo struct {
	taskModel, taskEffort     string
	reviewModel, reviewEffort string
	maxDropped                bool // a claude-only "max" effort was requested and dropped
}

func resolveSpec(cliVal, cfgVal string) string {
	if cliVal != "" {
		return cliVal
	}
	return cfgVal
}

// runHeaderParams returns the user-set run parameters recorded in the progress
// file header (and shown in the web dashboard). only explicitly configured
// values are included: the review model is recorded only when set directly
// (not its task_model fallback), while the plan and design modes record the effective
// spec since plan_model and design_model have fallbacks by design.
func runHeaderParams(o opts, cfg *config.Config, mode processor.Mode) progress.RunParams {
	p := progress.RunParams{}
	if cfg == nil {
		return p
	}
	if cfg.Executor == config.ExecutorCodex {
		p.Executor = config.ExecutorCodex
	}
	if isDesignMode(mode) {
		p.DesignModel = resolveDesignSpec(o, cfg)
		return p
	}
	if mode == processor.ModePlan || mode == processor.ModePlanReview {
		p.PlanModel = resolvePlanSpec(o, cfg)
		return p
	}
	p.TaskModel = resolveSpec(o.TaskModel, cfg.TaskModel)
	p.ReviewModel = resolveSpec(o.ReviewModel, cfg.ReviewModel)
	return p
}

func resolvePlanSpec(o opts, cfg *config.Config) string {
	if planSpec := resolveSpec(o.PlanModel, cfg.PlanModel); planSpec != "" {
		return planSpec
	}
	return resolveSpec(o.TaskModel, cfg.TaskModel)
}

// isDesignMode reports whether mode creates or reviews an epic, so its session uses the design model.
func isDesignMode(mode processor.Mode) bool {
	return mode == processor.ModeDesign || mode == processor.ModeDesignReview
}

// resolveDesignSpec returns the model spec of the design modes: --design-model or design_model, then
// the plan spec. a spec such as ":" is set, so it stops the fallback and keeps the CLI defaults.
func resolveDesignSpec(o opts, cfg *config.Config) string {
	if designSpec := resolveSpec(o.DesignModel, cfg.DesignModel); designSpec != "" {
		return designSpec
	}
	return resolvePlanSpec(o, cfg)
}

// creationSpec returns the model spec of the session that creates or reviews the document of mode.
func creationSpec(o opts, cfg *config.Config, mode processor.Mode) string {
	if isDesignMode(mode) {
		return resolveDesignSpec(o, cfg)
	}
	return resolvePlanSpec(o, cfg)
}

func resolveReviewSpec(o opts, cfg *config.Config) string {
	if reviewSpec := resolveSpec(o.ReviewModel, cfg.ReviewModel); reviewSpec != "" {
		return reviewSpec
	}
	return resolveSpec(o.TaskModel, cfg.TaskModel)
}

func codexBannerForSpec(spec string, cfg *config.Config) codexBannerInfo {
	model, effort, maxDropped := processor.ResolveCodexModelEffort(spec, cfg.CodexModel, cfg.CodexReasoningEffort)
	return codexBannerInfo{
		taskModel: model, taskEffort: effort,
		reviewModel: model, reviewEffort: effort,
		maxDropped: maxDropped,
	}
}

// codexModelBanner resolves the codex task and review model/effort for the startup
// banner from the task/review model specs (--task-model / --review-model CLI flag >
// task_model / review_model config) against codex_model / codex_reasoning_effort. it
// mirrors the resolution buildCodexExecutors performs so the banner shows what the
// codex executors will actually receive. review fields equal the task fields unless a
// distinct review spec is given.
func codexModelBanner(o opts, cfg *config.Config) codexBannerInfo {
	taskSpec := resolveSpec(o.TaskModel, cfg.TaskModel)
	info := codexBannerForSpec(taskSpec, cfg)
	reviewSpec := resolveSpec(o.ReviewModel, cfg.ReviewModel)
	if reviewSpec != "" {
		reviewInfo := codexBannerForSpec(reviewSpec, cfg)
		info.reviewModel, info.reviewEffort = reviewInfo.taskModel, reviewInfo.taskEffort
		info.maxDropped = info.maxDropped || reviewInfo.maxDropped
	}
	return info
}

// codexPlanBanner resolves the codex model/effort of the creation session of mode. plan_model
// falls back to task_model, and design_model to plan_model first. an empty spec leaves the
// codex_model/codex_reasoning_effort defaults.
func codexPlanBanner(o opts, cfg *config.Config, mode processor.Mode) codexBannerInfo {
	return codexBannerForSpec(creationSpec(o, cfg, mode), cfg)
}

// runStoryMode plans one story of an epic (--story). it selects and checks the epic, builds the task
// text of the story and then runs plan mode with it. a bad epic or an unknown story id stops here,
// before a progress file or a model session exists.
func runStoryMode(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	// the path comes back absolute, so it stays valid after the chdir into a worktree
	epicFile, err := selector.SelectEpic(ctx, o.PlanFile, filepath.Join(req.GitSvc.Root(), design.Dir))
	if err != nil {
		return fmt.Errorf("select epic: %w", err)
	}
	data, err := os.ReadFile(epicFile) //nolint:gosec // the epic path is the user's own argument
	if err != nil {
		return fmt.Errorf("read epic: %w", err)
	}

	// an epic outside the repository keeps its absolute path in the task text and is never committed
	epicName := epicFile
	if rel, inside := repoRelPath(req.GitSvc.Root(), epicFile); inside {
		// the resolved path, so git and the worktree copy get the file that a symlink points to
		epicName, req.EpicFile = rel, filepath.Join(req.GitSvc.Root(), filepath.FromSlash(rel))
	}

	epic := design.Parse(data)
	if problems := epic.Check(); len(problems) > 0 {
		return fmt.Errorf("epic %s is not ready, fix these problems and run the command again:\n- %s",
			epicName, strings.Join(problems, "\n- "))
	}
	story, ok := epic.Story(o.Story)
	if !ok {
		ids := make([]string, 0, len(epic.Stories))
		for _, s := range epic.Stories {
			ids = append(ids, s.ID)
		}
		return fmt.Errorf("epic %s has no story %q, pass one of these ids with --story: %s",
			epicName, o.Story, strings.Join(ids, ", "))
	}

	// ralphex keeps no story states, so the dependencies are information only
	deps := "none"
	if len(story.DependsOn) > 0 {
		deps = strings.Join(story.DependsOn, ", ")
	}
	req.Colors.Info().Printf("story %s: %s\n", story.ID, story.Title)
	req.Colors.Info().Printf("depends on: %s\n", deps)
	printEpicCommitNote(req)

	o.PlanDescription, _ = epic.Brief(story.ID, epicName) // the story exists, checked above
	// the full epic file name keeps its date, so two epics with the same slug never share a file
	req.ProgressStem = fmt.Sprintf("story-%s-%s", strings.TrimSuffix(filepath.Base(epicFile), ".md"), story.ID)
	return runPlanMode(ctx, o, req, selector)
}

// repoRelPath returns path relative to the repository root, with forward slashes. inside is false for
// a path outside the repository, which no git call accepts. all symlinks of path are resolved: the git
// service has a resolved root, and a link that points out of the repository must count as outside.
func repoRelPath(root, path string) (rel string, inside bool) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// epicUncommitted reports whether the run has an epic with uncommitted changes. a failed status check
// only warns, because the answer selects messages and nothing else.
func epicUncommitted(req executePlanRequest) bool {
	if req.EpicFile == "" {
		return false
	}
	changed, err := req.GitSvc.FileHasChanges(req.EpicFile)
	if err != nil {
		req.Colors.Warn().Printf("warning: check epic status: %v\n", err)
		return false
	}
	return changed
}

// printEpicCommitNote tells a user how an uncommitted epic reaches the repository.
func printEpicCommitNote(req executePlanRequest) {
	if epicUncommitted(req) {
		req.Colors.Info().Printf("the epic is not committed: the story run commits it with the plan on the story branch\n")
	}
}

// printEpicHint tells a user who did not continue with the implementation how the uncommitted epic of a
// story reaches the story branch. a later "ralphex <plan>" run knows nothing about the epic.
func printEpicHint(req executePlanRequest, planFile string) {
	if !epicUncommitted(req) {
		return
	}
	info := req.Colors.Info()
	planPath, epicPath := toRelPath(planFile), toRelPath(req.EpicFile)
	branch := req.GitSvc.EffectiveBranchName(planFile, req.BranchOverride)
	program := programName(os.Args[0])

	if req.Config.WorktreeEnabled {
		// the epic does not block a worktree run, so a hint is enough
		runFlags := "--worktree"
		if req.BranchOverride != "" {
			runFlags += " --branch=" + req.BranchOverride
		}
		info.Printf("\nthe epic %s is not committed, and a later \"%s %s %s\" run does not take it\n"+
			"commit the epic on the story branch %s by hand\n", epicPath, program, runFlags, planPath, branch)
		return
	}

	info.Printf("\nthe epic %s is not committed; before a later run, commit it with the plan on a story branch:\n", epicPath)
	// an existing feature branch is the story branch; the default branch and a detached HEAD are not
	current, curErr := req.GitSvc.CurrentBranch()
	isDefault, defErr := req.GitSvc.IsDefaultBranch(req.DefaultBranch)
	if curErr != nil || defErr != nil || current == "" || isDefault {
		info.Printf("  git checkout -b %s   # leave out -b if the branch exists\n", branch)
	} else {
		branch = current
	}
	info.Printf("  git add -- \"%s\" \"%s\"\n", planPath, epicPath)
	info.Printf("  git commit -m \"add plan: %s\" -- \"%s\" \"%s\"\n", branch, planPath, epicPath)
	info.Printf("  %s \"%s\"\n", program, planPath)
}

// runPlanMode executes interactive plan creation mode.
// creates input collector, progress logger, and runs the plan creation loop.
// after plan creation, prompts user to continue with implementation or exit.
func runPlanMode(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	if err := req.GitSvc.EnsureLocalGitignore(); err != nil {
		return fmt.Errorf("ensure gitignore: %w", err)
	}

	branch := getCurrentBranch(req.GitSvc)

	// create shared phase holder (single source of truth for current phase)
	holder := &status.PhaseHolder{}

	// create progress logger for plan mode
	baseLog, err := progress.NewLogger(progress.Config{
		PlanDescription: o.PlanDescription,
		Mode:            string(processor.ModePlan),
		Branch:          branch,
		Params:          runHeaderParams(o, req.Config, processor.ModePlan),
		NoColor:         o.NoColor,
		Stem:            req.ProgressStem,
	}, req.Colors, holder)
	if err != nil {
		return fmt.Errorf("create progress logger: %w", err)
	}
	// planCreationErr is scoped to the plan-creation phase only. If r.Run fails, the
	// deferred Close writes "Failed:" so restart preserves Q&A history (issue #288).
	// Follow-on execution errors (executePlan/runWithWorktree below) do not affect
	// this log since plan creation already succeeded by that point. an interrupted
	// continue question also sets it, so the restart keeps the plan state.
	var planCreationErr error
	defer func() { closePlanLog(baseLog, planCreationErr) }()

	maxIter := resolveMaxIterations(o.MaxIterations, req.Config)

	// print startup info for plan mode
	printPlanStartup(o, req, startupInfo{
		PlanDescription: o.PlanDescription,
		Branch:          branch,
		Mode:            processor.ModePlan,
		MaxIterations:   maxIter,
		ProgressPath:    baseLog.Path(),
	})

	// create input collector
	collector := newInputCollector(o.NoColor)

	r := newPlanRunner(o, req, processor.Config{
		PlanDescription: o.PlanDescription,
		ProgressPath:    baseLog.Path(),
		Mode:            processor.ModePlan,
		MaxIterations:   maxIter,
	}, baseLog, holder, collector, selector)
	setRestartStores(r, req, baseLog.Path())

	// run the plan creation loop
	if runErr := r.Run(ctx); runErr != nil {
		wrapped := fmt.Errorf("plan creation: %w", runErr)
		planCreationErr = wrapped
		return wrapped
	}

	planFile := r.PlanFile()
	elapsed := baseLog.Elapsed()

	// print completion message with plan file path if found
	if planFile != "" {
		req.Colors.Info().Printf("\nplan creation completed in %s, created %s\n", elapsed, toRelPath(planFile))
	} else {
		req.Colors.Info().Printf("\nplan creation completed in %s\n", elapsed)
	}

	// if no plan file found, can't continue to implementation
	if planFile == "" {
		return nil
	}

	// ask user if they want to continue with plan implementation
	if !confirmContinue(ctx) {
		// Ctrl+C is not a "no": a "Failed:" footer keeps the plan state, so the restart finds
		// the written plan and asks again
		if ctxErr := ctx.Err(); ctxErr != nil {
			planCreationErr = fmt.Errorf("continue question interrupted: %w", ctxErr)
		}
		printEpicHint(req, planFile)
		return nil
	}

	return runImplementation(ctx, o, req, planFile)
}

// setRestartStores gives a creation runner the stores that a restart reads. their files sit beside the
// progress file, whose lock the run holds. with the plan state, a restart shows the saved question or
// draft again, or finds the file that is already written. with git, it also resumes the session of an
// interrupted iteration. --plan-review keeps neither.
func setRestartStores(r *processor.Runner, req executePlanRequest, progressPath string) {
	r.SetPlanStateStore(session.NewPlanStateStore(progressPath))
	if req.GitSvc != nil {
		r.SetGitChecker(req.GitSvc)
		r.SetSessionStore(session.NewStore(progressPath))
		r.SetBranchReader(req.GitSvc)
	}
}

// the last question of a design run and its fixed answers
const (
	startStoryQuestion = "Start the first story now?"
	startNowAnswer     = "Start now"
	stopHereAnswer     = "Stop here"
)

// runDesignMode writes an epic for the task of --design. when the user starts a story at the end, it
// plans that story in this process. the design log is closed by then, so the result of the story
// never changes the result of the design.
func runDesignMode(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	epicFile, storyID, err := createDesign(ctx, o, req, selector)
	if err != nil || storyID == "" {
		return err
	}
	return startStory(ctx, o, req, selector, epicFile, storyID)
}

// runDesignReviewMode reviews an existing epic (--design-review). it ends as a design run does, and a
// started story never changes the result of the review.
func runDesignReviewMode(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	epicFile, storyID, err := reviewDesign(ctx, o, req, selector)
	if err != nil || storyID == "" {
		return err
	}
	return startStory(ctx, o, req, selector, epicFile, storyID)
}

// startStory plans a story of the epic that a design mode created or reviewed, as --story does. every
// flag applies to the story, except the design flags.
func startStory(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector,
	epicFile, storyID string) error {
	o.Design, o.DesignModel, o.designSet, o.DesignReview = "", "", false, false
	o.Story, o.PlanFile = storyID, epicFile
	req.Mode = processor.ModePlan
	return runStoryMode(ctx, o, req, selector)
}

// createDesign runs the interactive design creation, which writes the epic, and asks whether to start
// a story. storyID is empty when the run ends here. the function owns the design progress log: every
// error, an interrupted last question included, ends the log with "Failed:", so a restart keeps the
// saved state.
func createDesign(ctx context.Context, o opts, req executePlanRequest,
	selector *plan.Selector) (epicFile, storyID string, err error) {
	if ignoreErr := req.GitSvc.EnsureLocalGitignore(); ignoreErr != nil {
		return "", "", fmt.Errorf("ensure gitignore: %w", ignoreErr)
	}

	branch := getCurrentBranch(req.GitSvc)
	holder := &status.PhaseHolder{}
	baseLog, err := progress.NewLogger(progress.Config{
		PlanDescription: o.Design,
		Mode:            string(processor.ModeDesign),
		Branch:          branch,
		Params:          runHeaderParams(o, req.Config, processor.ModeDesign),
		NoColor:         o.NoColor,
	}, req.Colors, holder)
	if err != nil {
		return "", "", fmt.Errorf("create progress logger: %w", err)
	}
	defer func() { closePlanLog(baseLog, err) }()

	maxIter := resolveMaxIterations(o.MaxIterations, req.Config)
	printPlanStartup(o, req, startupInfo{
		PlanDescription: o.Design,
		Branch:          branch,
		Mode:            processor.ModeDesign,
		MaxIterations:   maxIter,
		ProgressPath:    baseLog.Path(),
	})

	collector := newInputCollector(o.NoColor)
	r := newPlanRunner(o, req, processor.Config{
		PlanDescription: o.Design,
		ProgressPath:    baseLog.Path(),
		Mode:            processor.ModeDesign,
		MaxIterations:   maxIter,
	}, baseLog, holder, collector, selector)
	setRestartStores(r, req, baseLog.Path())
	r.SetEpicStore(design.NewStore(filepath.Join(req.GitSvc.Root(), design.Dir)))

	if runErr := r.Run(ctx); runErr != nil {
		if errors.Is(runErr, processor.ErrUserRejectedPlan) {
			return "", "", errors.New("design creation: user rejected the design")
		}
		return "", "", fmt.Errorf("design creation: %w", runErr)
	}

	// the name is relative to the repository root, the form that --story and drivers read
	epicFile = r.PlanFile()
	req.Colors.Info().Printf("\ndesign creation completed in %s, created %s\n", baseLog.Elapsed(),
		design.Dir+"/"+filepath.Base(epicFile))

	storyID, err = finishDesign(ctx, req, collector, baseLog, epicFile)
	if err != nil {
		return "", "", err
	}
	return epicFile, storyID, nil
}

// reviewDesign selects an epic, runs the design review on it and asks whether to start a story. it owns
// the review progress log, as createDesign does. the review keeps no restart state.
func reviewDesign(ctx context.Context, o opts, req executePlanRequest,
	selector *plan.Selector) (epicFile, storyID string, err error) {
	if ignoreErr := req.GitSvc.EnsureLocalGitignore(); ignoreErr != nil {
		return "", "", fmt.Errorf("ensure gitignore: %w", ignoreErr)
	}

	epicFile, err = selector.SelectEpic(ctx, o.PlanFile, filepath.Join(req.GitSvc.Root(), design.Dir))
	if err != nil {
		return "", "", fmt.Errorf("select epic: %w", err)
	}

	branch := getCurrentBranch(req.GitSvc)
	holder := &status.PhaseHolder{}
	baseLog, err := progress.NewLogger(progress.Config{
		PlanFile: epicFile,
		Mode:     string(processor.ModeDesignReview),
		Branch:   branch,
		Params:   runHeaderParams(o, req.Config, processor.ModeDesignReview),
		NoColor:  o.NoColor,
	}, req.Colors, holder)
	if err != nil {
		return "", "", fmt.Errorf("create progress logger: %w", err)
	}
	defer func() { closePlanLog(baseLog, err) }()

	maxIter := resolveMaxIterations(o.MaxIterations, req.Config)
	printPlanStartup(o, req, startupInfo{
		PlanFile:      epicFile,
		Branch:        branch,
		Mode:          processor.ModeDesignReview,
		MaxIterations: maxIter,
		ProgressPath:  baseLog.Path(),
	})

	collector := newInputCollector(o.NoColor)
	r := newPlanRunner(o, req, processor.Config{
		PlanFile:      epicFile,
		ProgressPath:  baseLog.Path(),
		Mode:          processor.ModeDesignReview,
		MaxIterations: maxIter,
	}, baseLog, holder, collector, selector)

	if runErr := r.Run(ctx); runErr != nil {
		return "", "", fmt.Errorf("design review: %w", runErr)
	}
	req.Colors.Info().Printf("\ndesign review completed in %s\n", baseLog.Elapsed())

	storyID, err = finishDesign(ctx, req, collector, baseLog, epicFile)
	if err != nil {
		return "", "", err
	}
	return epicFile, storyID, nil
}

// finishDesign is the common end of --design and --design-review. it checks the epic, prints the command
// that starts a story and asks whether to start one now. storyID is empty when the run ends here.
func finishDesign(ctx context.Context, req executePlanRequest, collector processor.InputCollector,
	log *progress.Logger, epicFile string) (storyID string, err error) {
	data, err := os.ReadFile(epicFile) //nolint:gosec // the epic that this run wrote or reviewed
	if err != nil {
		return "", fmt.Errorf("read epic: %w", err)
	}
	epic := design.Parse(data)
	// a user can accept a draft or keep a review result with problems. no story of such an epic can start
	if problems := epic.Check(); len(problems) > 0 {
		req.Colors.Warn().Printf("the epic has problems, fix them first, because no story of it can start:\n- %s\n",
			strings.Join(problems, "\n- "))
		return "", nil
	}

	// a printed command takes the path from the repository root. git gets only an epic inside it
	epicArg := epicFile
	if rel, inside := repoRelPath(req.GitSvc.Root(), epicFile); inside {
		epicArg, req.EpicFile = rel, filepath.Join(req.GitSvc.Root(), filepath.FromSlash(rel))
	}
	if strings.Contains(epicArg, " ") {
		epicArg = `"` + epicArg + `"`
	}
	first, _ := epic.FirstStory() // an epic without problems has a story that needs no other one
	req.Colors.Info().Printf("start a story: %s --story=%s %s\n", programName(os.Args[0]), first.ID, epicArg)

	storyID, err = askStartStory(ctx, collector, log, epic, first.ID)
	if err == nil && storyID == "" {
		printEpicCommitNote(req)
	}
	return storyID, err
}

// askStartStory asks whether to start a story of the epic now. it returns the id of the story to
// plan, or an empty string to stop. an Other answer can name any story of the epic. only an interrupt
// is an error: Ctrl+C, or a canceled fzf selection, which can leave the context active. every other
// answer and every input error stops with success.
func askStartStory(ctx context.Context, collector processor.InputCollector, log *progress.Logger,
	epic *design.Epic, firstID string) (string, error) {
	options := []string{startNowAnswer, stopHereAnswer}
	log.LogQuestion(startStoryQuestion, options)
	answer, err := collector.AskQuestion(ctx, startStoryQuestion, options)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", fmt.Errorf("start question interrupted: %w", ctxErr)
	}
	if errors.Is(err, input.ErrSelectionCanceled) {
		return "", fmt.Errorf("start question interrupted: %w", err)
	}
	if err != nil {
		log.Print("warning: no story started: %v", err)
		return "", nil
	}
	log.LogAnswer(answer)

	switch answer = strings.TrimSpace(answer); answer {
	case startNowAnswer:
		return firstID, nil
	case stopHereAnswer:
		return "", nil
	}
	story, ok := epic.Story(answer)
	if !ok {
		log.Print("the epic has no story %q, no story started", answer)
		return "", nil
	}
	return story.ID, nil
}

// programName returns the name of the running program, for a command that the user can copy.
func programName(path string) string {
	name := filepath.Base(path)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".exe") {
		return strings.TrimSuffix(name, ext)
	}
	return name
}

// newInputCollector creates the terminal input collector for plan questions. it is a variable so
// tests can answer the plan review questions without a terminal.
var newInputCollector = func(noColor bool) processor.InputCollector {
	return input.NewTerminalCollector(noColor)
}

// confirmContinue asks whether to continue with plan implementation. it is a variable so tests can
// answer without a terminal.
var confirmContinue = func(ctx context.Context) bool {
	return input.AskYesNo(ctx, "Continue with plan implementation?", os.Stdin, os.Stdout)
}

// printPlanStartup completes the startup banner of a plan or design mode (creation or review) with the executor settings and
// prints it. the codex model/effort is resolved only under the codex executor, so the max-effort warning
// is not a false positive in claude mode.
func printPlanStartup(o opts, req executePlanRequest, info startupInfo) {
	var codex codexBannerInfo
	if req.Config.Executor == config.ExecutorCodex {
		codex = codexPlanBanner(o, req.Config, info.Mode)
	}
	if isDesignMode(info.Mode) {
		info.DesignModel = resolveDesignSpec(o, req.Config)
	}
	info.Executor = req.Config.Executor
	info.PassClaudeMd = req.Config.PassClaudeMd
	info.PreserveAnthropicAPIKey = req.Config.PreserveAnthropicAPIKey
	info.CodexModel = codex.taskModel
	info.CodexEffort = codex.taskEffort
	info.CodexReviewModel = codex.reviewModel
	info.CodexReviewEffort = codex.reviewEffort
	info.CodexSandbox = req.Config.CodexExecutorSandbox()
	printStartupInfo(info, req.Colors)
	if codex.maxDropped {
		req.Colors.Warn().Printf("codex does not support 'max' reasoning effort; ignoring (valid: low, medium, high, xhigh)\n")
	}
}

// closePlanLog closes a plan or design mode progress log. a non-nil runErr is recorded as the failure
// first, so a restart keeps the history (issue #288).
func closePlanLog(log *progress.Logger, runErr error) {
	if runErr != nil {
		log.SetFailed(runErr)
	}
	if closeErr := log.Close(); closeErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to close progress log: %v\n", closeErr)
	}
}

// newPlanRunner builds the runner shared by plan creation, design creation and both review modes. base
// carries the mode-specific fields; the common settings are filled in here. CodexEnabled and
// ExternalReviewToolSet must be set so the plan review offers the External reviewer
// (ExternalReviewPhase.Tool() returns none when codex is disabled). the plan finder and repo state back
// plan review and its read-only guard.
func newPlanRunner(o opts, req executePlanRequest, base processor.Config, log processor.Logger,
	holder *status.PhaseHolder, collector processor.InputCollector, selector *plan.Selector) *processor.Runner {
	r := processor.New(planProcessorConfig(o, req, base), log, holder)
	r.SetInputCollector(collector)
	r.SetPlanFinder(selector)
	if req.GitSvc != nil {
		r.SetRepoState(req.GitSvc)
	}
	return r
}

// planProcessorConfig fills the processor settings that plan creation, design creation and both review
// modes share.
func planProcessorConfig(o opts, req executePlanRequest, base processor.Config) processor.Config {
	base.Debug = o.Debug
	base.NoColor = o.NoColor
	base.IterationDelayMs = req.Config.IterationDelayMs
	base.CodexEnabled = req.Config.CodexEnabled
	base.ExternalReviewToolSet = o.externalReviewToolSet
	base.DefaultBranch = req.BaseRef
	base.TaskModel = creationSpec(o, req.Config, base.Mode)
	base.AppConfig = req.Config
	return base
}

// runImplementation continues with plan implementation after a plan mode. it is a variable so
// tests can observe the call without running a full execution.
var runImplementation = continueWithImplementation

// continueWithImplementation runs full plan execution on a plan created or reviewed by a plan mode.
// it resolves the plan path to absolute before any chdir, then creates a worktree or branch and executes.
func continueWithImplementation(ctx context.Context, o opts, req executePlanRequest, planFile string) error {
	// resolve plan file to absolute path before potential chdir
	planFile, err := filepath.Abs(planFile)
	if err != nil {
		return fmt.Errorf("resolve plan file: %w", err)
	}

	// continue with plan implementation
	req.Colors.Info().Printf("\ncontinuing with plan implementation...\n")

	// worktree mode: create worktree and run from there
	if req.Config.WorktreeEnabled {
		return runWithWorktree(ctx, o, executePlanRequest{
			PlanFile:       planFile,
			Mode:           processor.ModeFull,
			GitSvc:         req.GitSvc,
			Config:         req.Config,
			Colors:         req.Colors,
			DefaultBranch:  req.DefaultBranch,
			BaseRef:        req.BaseRef,
			NotifySvc:      req.NotifySvc,
			WtCleanup:      req.WtCleanup,
			BranchOverride: req.BranchOverride,
			EpicFile:       req.EpicFile,
		})
	}

	// normal mode: create branch and run in place
	if err := req.GitSvc.CreateBranchForPlan(planFile, req.DefaultBranch, req.BranchOverride, req.EpicFile); err != nil {
		return fmt.Errorf("create branch for plan: %w", err)
	}

	// the branch override names the progress file, so a restart with --branch finds the restart state
	return executePlan(ctx, o, executePlanRequest{
		PlanFile:       planFile,
		Mode:           processor.ModeFull,
		GitSvc:         req.GitSvc,
		Config:         req.Config,
		Colors:         req.Colors,
		DefaultBranch:  req.DefaultBranch,
		BaseRef:        req.BaseRef,
		NotifySvc:      req.NotifySvc,
		BranchOverride: req.BranchOverride,
	})
}

// runPlanReviewMode reviews an existing plan file (--plan-review). it asks no planner questions,
// makes no drafts and creates no branch or worktree. after the review loop it asks whether to
// continue with plan implementation, the same as plan mode.
func runPlanReviewMode(ctx context.Context, o opts, req executePlanRequest, selector *plan.Selector) error {
	// ignore .ralphex/ before the progress file is created, as plan mode does
	if err := req.GitSvc.EnsureLocalGitignore(); err != nil {
		return fmt.Errorf("ensure gitignore: %w", err)
	}

	// no auto-plan-mode fallback: a missing plan is an error here
	planFile, err := selector.Select(ctx, o.PlanFile, false)
	if err != nil {
		return fmt.Errorf("select plan: %w", err)
	}
	planFile, err = filepath.Abs(planFile)
	if err != nil {
		return fmt.Errorf("resolve plan file: %w", err)
	}

	branch := getCurrentBranch(req.GitSvc)
	holder := &status.PhaseHolder{}

	baseLog, err := progress.NewLogger(progress.Config{
		PlanFile: planFile,
		Mode:     string(processor.ModePlanReview),
		Branch:   branch,
		Params:   runHeaderParams(o, req.Config, processor.ModePlanReview),
		NoColor:  o.NoColor,
	}, req.Colors, holder)
	if err != nil {
		return fmt.Errorf("create progress logger: %w", err)
	}
	// reviewErr covers the review loop only; the follow-on implementation has its own logger
	var reviewErr error
	defer func() { closePlanLog(baseLog, reviewErr) }()

	maxIter := resolveMaxIterations(o.MaxIterations, req.Config)

	printPlanStartup(o, req, startupInfo{
		PlanFile:      planFile,
		Branch:        branch,
		Mode:          processor.ModePlanReview,
		MaxIterations: maxIter,
		ProgressPath:  baseLog.Path(),
	})

	collector := newInputCollector(o.NoColor)
	r := newPlanRunner(o, req, processor.Config{
		PlanFile:      planFile,
		ProgressPath:  baseLog.Path(),
		Mode:          processor.ModePlanReview,
		MaxIterations: maxIter,
	}, baseLog, holder, collector, selector)

	if runErr := r.Run(ctx); runErr != nil {
		wrapped := fmt.Errorf("plan review: %w", runErr)
		reviewErr = wrapped
		return wrapped
	}
	req.Colors.Info().Printf("\nplan review completed in %s\n", baseLog.Elapsed())

	if !confirmContinue(ctx) {
		return nil
	}
	return runImplementation(ctx, o, req, planFile)
}

// runReset runs the interactive config reset flow.
func runReset(configDir string, stdin io.Reader, stdout io.Writer) error {
	_, err := config.Reset(configDir, stdin, stdout)
	if err != nil {
		return fmt.Errorf("reset config: %w", err)
	}
	return nil
}

// handleEarlyFlags processes flags that should run before full config load (--reset, --dump-defaults).
// returns (true, nil) if an early exit occurred, (true, err) on error, or (false, nil) to continue.
func handleEarlyFlags(o opts) (bool, error) {
	if o.Reset {
		if err := runReset(o.ConfigDir, os.Stdin, os.Stdout); err != nil {
			return true, err
		}
		if isResetOnly(o) {
			return true, nil
		}
	}

	if o.Init {
		return true, initLocal(o.ConfigDir)
	}

	if o.DumpDefaults != "" {
		return true, dumpDefaults(o.DumpDefaults)
	}

	return false, nil
}

// initLocal creates .ralphex/ config directory in current project.
// requires running from repository root to avoid creating config in a subdirectory
// that would never be found during normal execution.
func initLocal(configDir string) error {
	// check for repository root markers (.git or .hg) to prevent creating
	// config in subdirectories where ralphex won't find it during normal execution.
	// when a custom VCS backend is configured (not "git"), validate the repo
	// by running the configured command with rev-parse --show-toplevel.
	hasGit := fileExists(".git")
	hasHg := fileExists(".hg")
	if !hasGit && !hasHg {
		cfg, loadErr := config.LoadReadOnly(configDir)
		if loadErr != nil || cfg.VcsCommand == "" || cfg.VcsCommand == "git" {
			return errors.New("must run from repository root (no .git or .hg directory found); cd to the repository root before running --init")
		}
		// custom VCS backend configured — validate repo root using the backend command
		if validErr := validateRepoRoot(cfg.VcsCommand); validErr != nil {
			return fmt.Errorf("must run from repository root (%w)", validErr)
		}
	}

	const localDir = ".ralphex"
	if err := config.InitLocal(localDir); err != nil {
		return fmt.Errorf("init local config: %w", err)
	}
	fmt.Printf("local config initialized in %s/\n", localDir)
	return nil
}

// fileExists returns true if the path exists (file or directory).
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// validateRepoRoot runs the configured VCS command to check we're at the repo root.
// stricter than newExternalBackend (which only validates "inside a repo"):
// here we require cwd == repo root so .ralphex/ is created at the right level.
func validateRepoRoot(vcsCommand string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, vcsCommand, "rev-parse", "--show-toplevel")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stdout.String() + stderr.String())
		return fmt.Errorf("custom VCS backend %q cannot validate repository: %w\n%s", vcsCommand, err, msg)
	}
	root := strings.TrimSpace(stdout.String())
	if root == "" {
		return errors.New("VCS returned empty repository root")
	}
	// resolve symlinks for consistent comparison (macOS /var -> /private/var)
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve repo root: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	if root != cwd {
		return fmt.Errorf("not at repository root (root is %s); cd %q and re-run", root, root)
	}
	return nil
}

// dumpDefaults extracts raw embedded defaults to the specified directory.
func dumpDefaults(dir string) error {
	if err := config.DumpDefaults(dir); err != nil {
		return fmt.Errorf("dump defaults: %w", err)
	}
	fmt.Printf("defaults extracted to %s\n", dir)
	return nil
}

// toRelPath converts an absolute path to relative (from cwd). returns original on error.
func toRelPath(p string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return p
	}
	rel, err := filepath.Rel(cwd, p)
	if err != nil {
		return p
	}
	// if relative path escapes too far (e.g. worktree -> main repo), use absolute path instead
	if strings.HasPrefix(rel, "../../") {
		return p
	}
	return rel
}

// isResetOnly returns true if --reset was the only meaningful flag/arg specified.
// this allows reset to work standalone (exit after reset) while also supporting
// combined usage like "ralphex --reset docs/plans/feature.md".
func isResetOnly(o opts) bool {
	return o.PlanFile == "" &&
		!o.Review &&
		!o.ExternalOnly &&
		!o.CodexOnly &&
		!o.TasksOnly &&
		!o.PlanReview &&
		!o.DesignReview &&
		o.Story == "" &&
		o.Design == "" &&
		!o.Serve &&
		o.PlanDescription == "" &&
		len(o.Watch) == 0 &&
		o.DumpDefaults == "" &&
		!o.Init
}

// startInterruptWatcher prints immediate feedback when context is canceled.
// if graceful shutdown doesn't complete within 5 seconds, force exits.
// cleanup, if not nil, is called only on the force-exit (5s timeout) path before
// os.Exit; it gets an additional bounded wait (2s, via runCleanupBounded) so a
// stuck cleanup cannot prevent the exit — worst-case total is ~7s after cancel.
// returns a cleanup function that must be called (via defer) to prevent goroutine leaks.
func startInterruptWatcher(ctx context.Context, cleanup func()) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			fmt.Fprintf(os.Stderr, "\ninterrupting... (force exit in 5s)\n")
			select {
			case <-time.After(5 * time.Second):
				fmt.Fprintf(os.Stderr, "force exit\n")
				runCleanupBounded(cleanup, 2*time.Second)
				os.Exit(1)
			case <-done:
			}
		case <-done:
		}
	}()
	return func() { close(done) }
}

// runCleanupBounded runs cleanup in a separate goroutine and waits for it to
// finish, but no longer than timeout. this bounds the force-exit path: cleanup
// shares a sync.Once with the graceful shutdown's deferred worktree cleanup, so
// when that cleanup is already in flight and stuck (e.g. a hanging git worktree
// remove), calling it directly would block inside Once.Do forever and os.Exit
// would never be reached.
func runCleanupBounded(cleanup func(), timeout time.Duration) {
	if cleanup == nil {
		return
	}
	doneCh := make(chan struct{})
	go func() {
		cleanup()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(timeout):
		fmt.Fprintf(os.Stderr, "cleanup did not finish in time, exiting anyway\n")
	}
}

// applyCLIOverrides applies CLI flag overrides to config.
// uses opts.*Set bools (populated by markFlagsSet) to detect explicitly-set zero values
// so that e.g. --idle-timeout 0 can disable a non-zero config value.
// returns an error if a post-merge validation fails (e.g. --pass-claude-md requires
// codex executor, which may come from config file rather than CLI).
func applyCLIOverrides(o opts, cfg *config.Config) error {
	if o.SkipFinalize {
		cfg.FinalizeEnabled = false
	}
	if o.PreserveAnthropicAPIKey {
		cfg.PreserveAnthropicAPIKey = true
	}
	if o.Worktree {
		cfg.WorktreeEnabled = true
	}
	if o.Wait > 0 || (o.Wait == 0 && o.waitSet) {
		cfg.WaitOnLimit = o.Wait
		cfg.WaitOnLimitSet = true
	}
	if o.SessionTimeout > 0 || (o.SessionTimeout == 0 && o.sessionTimeoutSet) {
		cfg.SessionTimeout = o.SessionTimeout
		cfg.SessionTimeoutSet = true
	}
	if o.IdleTimeout > 0 || (o.IdleTimeout == 0 && o.idleTimeoutSet) {
		cfg.IdleTimeout = o.IdleTimeout
		cfg.IdleTimeoutSet = true
	}
	if o.claudeCommandSet {
		cfg.ClaudeCommand = o.ClaudeCommand
	}
	if o.claudeArgsSet {
		cfg.ClaudeArgs = o.ClaudeArgs
		cfg.ClaudeArgsSet = true
	}
	if o.externalReviewToolSet {
		cfg.ExternalReviewTool = o.ExternalReviewTool
	}
	if o.customReviewScriptSet {
		cfg.CustomReviewScript = o.CustomReviewScript
	}
	return applyCodexOverrides(o, cfg, os.Stderr)
}

// applyCodexOverrides applies --codex / --pass-claude-md CLI flags and resolves config-file precedence.
// when executor is codex (CLI flag or config), force external review off.
// CLI-flag conflicts with the codex executor (--external-only, --codex-only,
// --external-review-tool=<non-none>) are hard-errored here post-merge so the
// config-only case (executor=codex in config + CLI external-review request) is
// also caught. config-file conflict (executor=codex + external_review_tool=<not-none>
// without a CLI override) is silently resolved with a warning written to warnW.
// returns an error when --pass-claude-md is set without a codex executor (from CLI or config).
func applyCodexOverrides(o opts, cfg *config.Config, warnW io.Writer) error {
	if o.Codex {
		cfg.Executor = config.ExecutorCodex
	}
	if o.PassClaudeMd {
		cfg.PassClaudeMd = true
	}
	if cfg.PassClaudeMd && cfg.Executor != config.ExecutorCodex {
		return errors.New("--pass-claude-md requires --codex (or executor = codex in config)")
	}
	if cfg.Executor != config.ExecutorCodex {
		return nil
	}
	// post-merge mutex checks: explicit CLI external-review requests conflict with codex executor
	// whether the executor came from --codex on the CLI or from executor=codex in the config file.
	if o.ExternalOnly {
		return errors.New("--external-only is incompatible with codex executor (external review is skipped in codex mode)")
	}
	if o.CodexOnly {
		return errors.New("--codex-only is incompatible with codex executor (external review is skipped in codex mode)")
	}
	if o.externalReviewToolSet && o.ExternalReviewTool != "none" {
		return errors.New("--external-review-tool is incompatible with codex executor (external review is skipped)")
	}
	// warn only when the user explicitly set external_review_tool in their config file to
	// something non-"none" (embedded default doesn't count — that case is silent).
	if cfg.ExternalReviewToolSet && cfg.ExternalReviewTool != "none" && !o.externalReviewToolSet {
		fmt.Fprintf(warnW, "warning: config-file external_review_tool=%q overridden to \"none\" because executor=codex\n", cfg.ExternalReviewTool)
	}
	cfg.ExternalReviewTool = "none"
	return nil
}

// isFlagSet returns true if the named CLI flag was explicitly provided on the command line.
func isFlagSet(parser *flags.Parser, name string) bool {
	if parser == nil {
		return false
	}
	opt := parser.FindOptionByLongName(name)
	return opt != nil && opt.IsSet()
}

// resolveMaxIterations returns the effective max iterations value.
// precedence: explicit CLI flag > config file > built-in default (50).
// CLI value of 0 means "not set" (go-flags default when no default tag).
func resolveMaxIterations(cliValue int, cfg *config.Config) int {
	if cliValue > 0 {
		return cliValue
	}
	if cfg.MaxIterationsSet {
		return cfg.MaxIterations
	}
	return 50
}

// resolveDefaultBranch returns the default branch using precedence: CLI flag > config > auto-detect.
func resolveDefaultBranch(cliRef, configBranch, autoDetected string) string {
	if cliRef != "" {
		return cliRef
	}
	if configBranch != "" {
		return configBranch
	}
	return autoDetected
}

// ensureRepoHasCommits checks that the repository has at least one commit.
// If the repository is empty, prompts the user to create an initial commit.
func ensureRepoHasCommits(ctx context.Context, gitSvc *git.Service, stdin io.Reader, stdout io.Writer) error {
	// track if we actually created a commit
	createdCommit := false
	promptFn := func() bool {
		fmt.Fprintln(stdout, "repository has no commits")
		fmt.Fprintln(stdout, "ralphex needs at least one commit to create feature branches.")
		fmt.Fprintln(stdout)
		if !input.AskYesNo(ctx, "create initial commit?", stdin, stdout) {
			return false
		}
		createdCommit = true
		return true
	}

	if err := gitSvc.EnsureHasCommits(promptFn); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("create initial commit: %w", ctx.Err())
		}
		return fmt.Errorf("ensure has commits: %w", err)
	}
	if createdCommit {
		fmt.Fprintln(stdout, "created initial commit")
	}
	return nil
}
