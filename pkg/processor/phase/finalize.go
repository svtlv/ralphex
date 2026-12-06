package phase

import (
	"context"
	"errors"
	"fmt"

	"github.com/svtlv/ralphex/pkg/status"
)

// FinalizePhase runs the optional finalize step.
type FinalizePhase struct {
	cfg         Config
	log         FinalizeLogger
	exec        Executor
	policy      Policy
	prompts     FinalizePrompts
	phaseHolder *status.PhaseHolder
	git         *GitState
	deps        *Deps
	locator     Locator
}

// FinalizePhaseOpts contains dependencies for FinalizePhase.
type FinalizePhaseOpts struct {
	Cfg         Config
	Log         FinalizeLogger
	Exec        Executor
	Policy      Policy
	Prompts     FinalizePrompts
	PhaseHolder *status.PhaseHolder
	Git         *GitState // reads HEAD, which a session record must match
	Deps        *Deps     // late-bound shared deps, the session store and branch reader come from here
	Locator     Locator   // resolves the plan file whose hash a session record keeps
}

// NewFinalizePhase creates a finalize phase engine.
func NewFinalizePhase(opts FinalizePhaseOpts) *FinalizePhase {
	return &FinalizePhase{
		cfg: opts.Cfg, log: opts.Log, exec: opts.Exec,
		policy: opts.Policy, prompts: opts.Prompts, phaseHolder: opts.PhaseHolder,
		git: opts.Git, deps: opts.Deps, locator: opts.Locator,
	}
}

// Run executes the optional finalize step; ordinary executor failures are logged and do not fail the pipeline.
// the session runs in a round that keeps a session record, so a restart resumes an interrupted finalize.
// a canceled or expired context keeps the record. every other end, a failure or a timeout too, finishes
// the step and clears it, because finalize runs once and is best effort.
func (p *FinalizePhase) Run(ctx context.Context) error {
	if !p.cfg.FinalizeEnabled {
		return nil
	}

	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseFinalize)
	}
	p.log.PrintSection(status.NewGenericSection("finalize step"))

	execName := p.cfg.executorName()
	round := p.newRound(ctx)
	execResult := p.policy.Run(ctx, round.Run, p.prompts.FinalizePrompt(), execName)
	result := execResult.Result

	// a wrapper can exit 0 with no result after a SIGTERM, so a canceled phase context is not an ended
	// step: Done would delete the record that the restart needs
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("finalize step: %w", err)
	}
	if errors.Is(result.Error, context.Canceled) || errors.Is(result.Error, context.DeadlineExceeded) {
		return fmt.Errorf("finalize step: %w", result.Error)
	}

	round.Done()

	if result.Error != nil {
		if p.policy.HandlePatternMatchError(result.Error, execName) != nil {
			return nil //nolint:nilerr // intentional: best-effort semantics, log but don't propagate
		}
		p.log.Print("finalize step failed: %v", result.Error)
		return nil
	}

	if execResult.TimedOut {
		p.log.Print("finalize step timed out (non-blocking)")
		return nil
	}

	if result.Signal == SignalFailed {
		p.log.Print("finalize step reported failure (non-blocking)")
		return nil
	}

	p.log.Print("finalize step completed")
	return nil
}

// newRound creates the session helper of the finalize step. the record keeps origin/<baseRef>, the
// rebase target of the default finalize prompt, and its merge base, so a session never resumes its
// work on an old target. cfg.BaseRef is the value that fills {{DEFAULT_BRANCH}} in the prompt.
// the deps are late bound, so the store is built here and not in the constructor.
func (p *FinalizePhase) newRound(ctx context.Context) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, p.locator, stepFinalize, withOriginBaseRef())
	round := newSessionRound(ctx, p.exec, p.cfg.sessionTimeout(), resumeFinalizePrompt, p.log, status.PhaseFinalize,
		withRoundStore(store))
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}
