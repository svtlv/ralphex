package phase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/status"
)

// ExternalReviewOutcome reports whether external review found issues and whether it ended normally.
type ExternalReviewOutcome struct {
	HadFindings bool
	// Completed is true only when the loop ended normally: the tool reported no more findings, the
	// stalemate rule stopped it, or the iteration limit was reached. it stays false after a manual break
	// (which Run reports as a nil error), after an error and when the tool is "none", so a restarted run
	// does not take an unfinished review for a finished one.
	Completed bool
}

// ExternalReviewPhase runs codex or custom external review loops.
type ExternalReviewPhase struct {
	cfg            Config
	log            ExternalReviewLogger
	external       Executor
	custom         *executor.CustomExecutor
	review         Executor
	policy         Policy
	prompts        ExternalReviewPrompts
	breaks         *BreakController
	git            *GitState
	phaseHolder    *status.PhaseHolder
	iterationDelay time.Duration
}

// ExternalReviewPhaseOpts contains dependencies for ExternalReviewPhase.
type ExternalReviewPhaseOpts struct {
	Cfg            Config
	Log            ExternalReviewLogger
	External       Executor
	Custom         *executor.CustomExecutor
	Review         Executor
	Policy         Policy
	Prompts        ExternalReviewPrompts
	Breaks         *BreakController
	Git            *GitState
	PhaseHolder    *status.PhaseHolder
	IterationDelay time.Duration
}

// NewExternalReviewPhase creates an external review phase engine.
func NewExternalReviewPhase(opts ExternalReviewPhaseOpts) *ExternalReviewPhase {
	return &ExternalReviewPhase{
		cfg: opts.Cfg, log: opts.Log, external: opts.External, custom: opts.Custom,
		review: opts.Review, policy: opts.Policy, prompts: opts.Prompts, breaks: opts.Breaks,
		git: opts.Git, phaseHolder: opts.PhaseHolder, iterationDelay: opts.IterationDelay,
	}
}

// Tool returns the effective external review tool after config and back-compat rules.
func (p *ExternalReviewPhase) Tool() string {
	return ResolveExternalReviewTool(p.cfg)
}

// external review tool names, as returned by ResolveExternalReviewTool.
const (
	externalToolCodex    = "codex"
	externalToolCustom   = "custom"
	externalToolDisabled = "none"
)

// ResolveExternalReviewTool returns the effective external review tool (codex, custom or none)
// after config and codex_enabled back-compat rules. shared by the external review phase and the plan review phase.
func ResolveExternalReviewTool(cfg Config) string {
	if cfg.ExternalReviewToolSet && cfg.AppConfig != nil && cfg.AppConfig.ExternalReviewTool != "" {
		return cfg.AppConfig.ExternalReviewTool
	}
	if !cfg.CodexEnabled {
		return externalToolDisabled
	}
	if cfg.AppConfig != nil && cfg.AppConfig.ExternalReviewTool != "" {
		return cfg.AppConfig.ExternalReviewTool
	}
	return externalToolCodex
}

// Run executes the configured external review loop and reports whether fixes need post-review.
func (p *ExternalReviewPhase) Run(ctx context.Context) (ExternalReviewOutcome, error) {
	switch p.Tool() {
	case externalToolDisabled:
		p.log.Print("external review disabled, skipping...")
		return ExternalReviewOutcome{}, nil
	case externalToolCustom:
		return p.runCustom(ctx)
	default:
		return p.runCodex(ctx)
	}
}

func (p *ExternalReviewPhase) runCodex(ctx context.Context) (ExternalReviewOutcome, error) {
	if p.external == nil {
		return ExternalReviewOutcome{}, errors.New("codex review executor not configured")
	}
	return p.runLoop(ctx, externalToolCodex)
}

func (p *ExternalReviewPhase) runCustom(ctx context.Context) (ExternalReviewOutcome, error) {
	if p.custom == nil {
		return ExternalReviewOutcome{}, errors.New("custom review script not configured")
	}
	return p.runLoop(ctx, "custom")
}

func (p *ExternalReviewPhase) showSummary(toolName, output string) {
	summary := output
	if idx := strings.Index(summary, "```"); idx > 0 {
		summary = summary[:idx]
	}
	if runes := []rune(summary); len(runes) > maxCodexSummaryLen {
		summary = string(runes[:maxCodexSummaryLen]) + "..."
	}

	summary = strings.TrimSpace(summary)
	if summary == "" {
		return
	}

	p.log.Print("%s findings:", toolName)
	for line := range strings.SplitSeq(summary, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		p.log.PrintAligned("  " + line)
	}
}

func (p *ExternalReviewPhase) runLoop(ctx context.Context, tool string) (ExternalReviewOutcome, error) {
	outcome := ExternalReviewOutcome{}
	loopCtx, loopCancel := p.breaks.context(ctx)
	defer loopCancel()

	var claudeResponse string
	firstCompleted := false
	reachedVerdict := false // some iteration ended without a timeout
	stalemate := newStalemateState(p.cfg, p.log)

loop:
	for i := 1; i <= p.maxIterations(); i++ {
		result, err := p.runIteration(loopCtx, externalReviewIterationOpts{
			parent:         ctx,
			tool:           tool,
			iteration:      i,
			firstCompleted: firstCompleted,
			claudeResponse: claudeResponse,
		})
		if err != nil {
			if errors.Is(err, errExternalReviewBreak) {
				return outcome, nil
			}
			return outcome, err
		}

		if result.firstCompleted {
			firstCompleted = true
			claudeResponse = result.claudeResponse
		}
		if result.action != externalReviewRetry {
			reachedVerdict = true
		}
		if result.hadFindings {
			outcome.HadFindings = true
			if stalemate.Update(result.before, p.git.snapshot()) {
				outcome.Completed = true
				return outcome, nil
			}
		}

		switch result.action {
		case externalReviewContinue:
			// fall through to the sleep before the next iteration below
		case externalReviewStop:
			outcome.Completed = true
			return outcome, nil
		case externalReviewBreakLoop:
			break loop
		case externalReviewRetry:
			continue
		}

		if err := p.sleepBeforeNext(loopCtx, ctx); err != nil {
			if errors.Is(err, errExternalReviewBreak) {
				return outcome, nil
			}
			return outcome, err
		}
	}

	p.log.Print("max %s iterations reached, continuing to next phase...", tool)
	// a loop that only timed out never reviewed anything, so a restart must run it again
	outcome.Completed = reachedVerdict
	return outcome, nil
}

type externalReviewIterationAction int

const (
	externalReviewContinue externalReviewIterationAction = iota
	externalReviewRetry
	externalReviewStop
	externalReviewBreakLoop
)

type externalReviewIterationOpts struct {
	parent         context.Context
	tool           string
	iteration      int
	firstCompleted bool
	claudeResponse string
}

type externalReviewIterationResult struct {
	action         externalReviewIterationAction
	before         gitSnapshot
	claudeResponse string
	firstCompleted bool
	hadFindings    bool
}

func (p *ExternalReviewPhase) runIteration(ctx context.Context, opts externalReviewIterationOpts) (externalReviewIterationResult, error) {
	if err := p.checkLoopDone(ctx, opts.parent, opts.tool); err != nil {
		return externalReviewIterationResult{}, err
	}

	// phase changes only at section headers, so progress-file replay stays in step with live output
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseCodex)
	}
	p.log.PrintSection(p.section(opts.tool, opts.iteration))

	reviewExecResult := p.runReviewTool(ctx, opts.tool, p.reviewPrompt(opts.tool, !opts.firstCompleted, opts.claudeResponse))
	reviewResult := reviewExecResult.Result
	if reviewResult.Error != nil {
		if err := p.handleExecutorError(ctx, opts.parent, opts.tool, reviewResult.Error); err != nil {
			return externalReviewIterationResult{}, err
		}
		// handleExecutorError always returns non-nil for a non-nil error, so this
		// fall-through is intentionally unreachable; kept defensive against future changes.
	}

	if reviewExecResult.TimedOut {
		p.log.Print("%s review session timed out, retrying on next iteration...", opts.tool)
		return externalReviewIterationResult{action: externalReviewRetry}, nil
	}

	if reviewResult.Output == "" {
		p.log.Print("%s review returned no output, skipping...", opts.tool)
		return externalReviewIterationResult{action: externalReviewBreakLoop}, nil
	}

	if opts.tool == "codex" {
		p.showSummary(opts.tool, reviewResult.Output)
	}

	before := p.snapshotBeforeEval()
	claudeExecResult, err := p.runClaudeEvaluation(ctx, opts.parent, opts.tool, reviewResult.Output)
	if err != nil {
		return externalReviewIterationResult{}, err
	}

	if claudeExecResult.TimedOut {
		p.log.Print("claude eval session timed out, retrying %s iteration...", opts.tool)
		return externalReviewIterationResult{action: externalReviewRetry}, nil
	}

	claudeResult := claudeExecResult.Result
	result := externalReviewIterationResult{before: before, claudeResponse: claudeResult.Output, firstCompleted: true}
	if IsCodexDone(claudeResult.Signal) {
		p.log.Print("%s review complete - no more findings", opts.tool)
		result.action = externalReviewStop
		return result, nil
	}

	result.hadFindings = true
	return result, nil
}

var errExternalReviewBreak = errors.New("external review interrupted by manual break")

func (p *ExternalReviewPhase) checkLoopDone(loopCtx, parent context.Context, tool string) error {
	select {
	case <-loopCtx.Done():
		if p.breaks.isBreak(loopCtx, parent) {
			p.log.Print("manual break requested, external review terminated early")
			return errExternalReviewBreak
		}
		return fmt.Errorf("%s loop: %w", tool, parent.Err())
	default:
		return nil
	}
}

func (p *ExternalReviewPhase) handleExecutorError(loopCtx, parent context.Context, tool string, err error) error {
	if p.breaks.isBreak(loopCtx, parent) {
		p.log.Print("manual break requested, external review terminated early")
		return errExternalReviewBreak
	}
	if patternErr := p.policy.HandlePatternMatchError(err, tool); patternErr != nil {
		return fmt.Errorf("%s pattern handling: %w", tool, patternErr)
	}
	return fmt.Errorf("%s execution: %w", tool, err)
}

func (p *ExternalReviewPhase) snapshotBeforeEval() gitSnapshot {
	if p.cfg.ReviewPatience <= 0 {
		return gitSnapshot{}
	}
	return p.git.snapshot()
}

func (p *ExternalReviewPhase) runClaudeEvaluation(loopCtx, parent context.Context, tool, output string) (ExecutionResult, error) {
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseClaudeEval)
	}
	p.log.PrintSection(status.NewClaudeEvalSection())
	result := p.policy.Run(loopCtx, p.review.Run, p.evalPrompt(tool, output), "claude")

	if result.Result.Error == nil {
		return result, nil
	}
	if err := p.handleExecutorError(loopCtx, parent, "claude", result.Result.Error); err != nil {
		return ExecutionResult{}, err
	}
	return result, nil
}

func (p *ExternalReviewPhase) sleepBeforeNext(loopCtx, parent context.Context) error {
	if err := p.policy.Sleep(loopCtx, p.iterationDelay); err != nil {
		if p.breaks.isBreak(loopCtx, parent) {
			p.log.Print("manual break requested, external review terminated early")
			return errExternalReviewBreak
		}
		return fmt.Errorf("interrupted: %w", err)
	}
	return nil
}

func (p *ExternalReviewPhase) maxIterations() int {
	maxIterations := max(minCodexIterations, p.cfg.MaxIterations/codexIterationDivisor)
	if p.cfg.MaxExternalIterations > 0 {
		maxIterations = p.cfg.MaxExternalIterations
	}
	return maxIterations
}

func (p *ExternalReviewPhase) runReviewTool(ctx context.Context, tool, prompt string) ExecutionResult {
	return runExternalTool(ctx, p.policy, externalTools{external: p.external, custom: p.custom}, tool, prompt)
}

// externalTools holds the executors behind the codex and custom external review tools.
type externalTools struct {
	external Executor
	custom   *executor.CustomExecutor
}

// runExternalTool runs one external review call through the retry policy. the custom tool goes through
// CustomExecutor.Run, which writes the prompt to a temp file and passes its path to the script.
// shared by the external review phase and the plan review phase.
func runExternalTool(ctx context.Context, policy Policy, tools externalTools, tool, prompt string) ExecutionResult {
	if tool == externalToolCustom {
		return policy.Run(ctx, tools.custom.Run, prompt, tool)
	}
	return policy.Run(ctx, tools.external.Run, prompt, tool)
}

func (p *ExternalReviewPhase) reviewPrompt(tool string, isFirst bool, claudeResponse string) string {
	if tool == externalToolCustom {
		return p.prompts.CustomReviewPrompt(isFirst, claudeResponse)
	}
	return p.prompts.CodexReviewPrompt(isFirst, claudeResponse)
}

func (p *ExternalReviewPhase) evalPrompt(tool, output string) string {
	if tool == externalToolCustom {
		return p.prompts.CustomEvaluationPrompt(output)
	}
	return p.prompts.CodexEvaluationPrompt(output)
}

func (p *ExternalReviewPhase) section(tool string, iteration int) status.Section {
	if tool == externalToolCustom {
		return status.NewCustomIterationSection(iteration)
	}
	return status.NewCodexIterationSection(iteration)
}
