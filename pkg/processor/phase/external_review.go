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
	deps           *Deps
	locator        Locator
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
	Deps           *Deps   // late-bound shared deps, the session store and branch reader come from here
	Locator        Locator // resolves the plan file whose hash a session record keeps
}

// NewExternalReviewPhase creates an external review phase engine.
func NewExternalReviewPhase(opts ExternalReviewPhaseOpts) *ExternalReviewPhase {
	return &ExternalReviewPhase{
		cfg: opts.Cfg, log: opts.Log, external: opts.External, custom: opts.Custom,
		review: opts.Review, policy: opts.Policy, prompts: opts.Prompts, breaks: opts.Breaks,
		git: opts.Git, phaseHolder: opts.PhaseHolder, iterationDelay: opts.IterationDelay,
		deps: opts.Deps, locator: opts.Locator,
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
		if result.pendingEval {
			// an evaluation left by an earlier run shows that its review had findings, and the killed
			// session may already have edited files, so the run counts as one with findings whatever the
			// resumed evaluation returned, a manual break included
			outcome.HadFindings = true
		}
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
	hadFindings    bool // counted by the stalemate check against before
	pendingEval    bool // the iteration found an evaluation that an earlier run left unfinished
}

// runIteration runs one external review iteration: the external review step, then the evaluation of
// its findings. at iteration 1 it first finishes an evaluation that an earlier run left unfinished.
func (p *ExternalReviewPhase) runIteration(ctx context.Context, opts externalReviewIterationOpts) (externalReviewIterationResult, error) {
	if err := p.checkLoopDone(ctx, opts.parent, opts.tool); err != nil {
		return externalReviewIterationResult{}, err
	}

	pending := false
	if opts.iteration == 1 {
		var round *sessionRound
		// a record of the evaluation step shows that an earlier run had findings, also when the record
		// no longer matches: its session may have committed fixes, which moves HEAD
		round, pending = p.pendingEvaluation(ctx, opts.tool)
		if round != nil {
			// no full prompt: the round only resumes, and the input of the evaluation died with the old process
			result, err := p.evaluate(ctx, opts, round, "")
			if !errors.Is(err, errSessionLost) {
				// no stalemate count: the killed session may have edited files before the restart, so no
				// snapshot shows the state before this evaluation. the next iteration counts again.
				result.hadFindings = false
				result.pendingEval = true
				return result, err
			}
			// the round logged why the session is lost. the findings are gone with the old process, so
			// the external review runs again, as in a run that found no record
		}
	}

	result, err := p.reviewAndEvaluate(ctx, opts)
	result.pendingEval = pending
	return result, err
}

// reviewAndEvaluate runs the external review step and the evaluation of its findings. the codex step runs
// in its own session round, so a restarted run resumes it. the custom script has no session.
func (p *ExternalReviewPhase) reviewAndEvaluate(ctx context.Context, opts externalReviewIterationOpts) (externalReviewIterationResult, error) {
	// phase changes only at section headers, so progress-file replay stays in step with live output
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseCodex)
	}
	p.log.PrintSection(p.section(opts.tool, opts.iteration))

	reviewExecResult, round := p.runReviewStep(ctx, opts.tool, p.reviewPrompt(opts.tool, !opts.firstCompleted, opts.claudeResponse))
	reviewResult := reviewExecResult.Result
	if reviewResult.Error != nil {
		// the record stays for a restart, unless the user ended the external review
		return externalReviewIterationResult{}, endOnBreak(p.handleExecutorError(ctx, opts.parent, opts.tool, reviewResult.Error), round)
	}
	// a canceled call can return partial output with no error. the evaluation must not start then: its
	// round would write its record over this one, and a restart would lose the external review step
	if err := p.checkLoopDone(ctx, opts.parent, opts.tool); err != nil {
		return externalReviewIterationResult{}, endOnBreak(err, round)
	}

	if reviewExecResult.TimedOut {
		// the record then holds timed_out=true: the retry iteration resumes this session once
		if round != nil {
			round.noteTimedOut()
		}
		p.log.Print("%s review session timed out, retrying on next iteration...", opts.tool)
		return externalReviewIterationResult{action: externalReviewRetry}, nil
	}
	if round != nil {
		round.Done()
	}

	if reviewResult.Output == "" {
		p.log.Print("%s review returned no output, skipping...", opts.tool)
		return externalReviewIterationResult{action: externalReviewBreakLoop}, nil
	}

	if opts.tool == externalToolCodex {
		p.showSummary(opts.tool, reviewResult.Output)
	}

	before := p.snapshotBeforeEval()
	result, err := p.evaluate(ctx, opts, p.newEvalRound(ctx, opts.tool), p.evalPrompt(opts.tool, reviewResult.Output))
	result.before = before
	return result, err
}

// evaluate runs the evaluation of external review findings in round and turns its result into the
// iteration result. a normal iteration and the restart of an unfinished evaluation share it. a
// resume-only round that cannot continue its session returns errSessionLost.
func (p *ExternalReviewPhase) evaluate(ctx context.Context, opts externalReviewIterationOpts, round *sessionRound,
	prompt string) (externalReviewIterationResult, error) {
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseClaudeEval)
	}
	p.log.PrintSection(status.NewClaudeEvalSection())
	execResult := p.policy.Run(ctx, round.Run, prompt, "claude")
	claudeResult := execResult.Result
	if claudeResult.Error != nil {
		if errors.Is(claudeResult.Error, errSessionLost) {
			return externalReviewIterationResult{}, errSessionLost
		}
		// the record stays for a restart, unless the user ended the external review
		return externalReviewIterationResult{}, endOnBreak(p.handleExecutorError(ctx, opts.parent, "claude", claudeResult.Error), round)
	}
	// a wrapper can exit 0 with a result after a SIGTERM, so a canceled phase context is not an ended
	// evaluation: Done would delete the record that the restart needs. a manual break keeps its old
	// handling: the result counts, and the loop stops before the next step.
	if err := opts.parent.Err(); err != nil {
		return externalReviewIterationResult{}, fmt.Errorf("%s loop: %w", opts.tool, err)
	}

	// a timed-out evaluation ends its round too: the retry runs the external review again, and a resumed
	// session would never see the new findings
	round.Done()
	if execResult.TimedOut {
		p.log.Print("claude eval session timed out, retrying %s iteration...", opts.tool)
		return externalReviewIterationResult{action: externalReviewRetry}, nil
	}

	result := externalReviewIterationResult{claudeResponse: claudeResult.Output, firstCompleted: true}
	if IsCodexDone(claudeResult.Signal) {
		p.log.Print("%s review complete - no more findings", opts.tool)
		result.action = externalReviewStop
		return result, nil
	}

	result.hadFindings = true
	return result, nil
}

// pendingEvaluation returns a resume-only round that holds the session of an evaluation an earlier run
// left unfinished, nil when there is none. found reports whether a record of the evaluation step
// existed, also one that no longer matches and that the round deleted. it must run before the external
// review step: that step would find the evaluation record and delete it as the record of another step.
// the external review output is lost with the old process, so the round can only resume and never
// start a new evaluation.
func (p *ExternalReviewPhase) pendingEvaluation(ctx context.Context, tool string) (round *sessionRound, found bool) {
	round = p.newEvalRound(ctx, tool, withResumeOnly())
	if !round.persistent() || !round.rs.holdsStep() {
		return nil, false
	}
	if !round.Pending() {
		return nil, true
	}
	return round, true
}

// newCodexRound creates the session helper of one external codex review call. the record keeps the
// codex executor and command, because this step runs codex whatever the phase executor is. external
// codex review runs with no session timeout, so the round has none either.
func (p *ExternalReviewPhase) newCodexRound(ctx context.Context) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, p.locator, stepCodexReview, withCodexExecutor())
	round := newSessionRound(ctx, p.external, 0, resumeCodexReviewPrompt, p.log, status.PhaseCodex, withRoundStore(store))
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}

// newEvalRound creates the session helper of one evaluation of external review findings. the step key
// depends on the tool, so a session that judged the output of one tool never resumes after the tool
// changed. the deps are late bound, so the store is built here and not in the constructor.
func (p *ExternalReviewPhase) newEvalRound(ctx context.Context, tool string, opts ...roundOption) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, p.locator, evalStep(tool))
	round := newSessionRound(ctx, p.review, p.cfg.sessionTimeout(), resumeEvalPrompt, p.log, status.PhaseClaudeEval,
		append([]roundOption{withRoundStore(store)}, opts...)...)
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}

// endOnBreak ends round when err is a manual break: the user ended the external review on purpose, so
// no later run may resume its session. any other error keeps the record for a restart. it returns err.
func endOnBreak(err error, round *sessionRound) error {
	if round != nil && errors.Is(err, errExternalReviewBreak) {
		round.Done()
	}
	return err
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

// runReviewStep runs the external review tool and returns the round of the call, nil for the custom
// script: it has no session and is called fresh every time. codex runs in a session round.
func (p *ExternalReviewPhase) runReviewStep(ctx context.Context, tool, prompt string) (ExecutionResult, *sessionRound) {
	if tool == externalToolCustom {
		return runExternalTool(ctx, p.policy, externalTools{external: p.external, custom: p.custom}, tool, prompt), nil
	}
	round := p.newCodexRound(ctx)
	return p.policy.Run(ctx, round.Run, prompt, tool), round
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
