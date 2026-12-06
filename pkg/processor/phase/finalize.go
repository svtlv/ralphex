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
}

// FinalizePhaseOpts contains dependencies for FinalizePhase.
type FinalizePhaseOpts struct {
	Cfg         Config
	Log         FinalizeLogger
	Exec        Executor
	Policy      Policy
	Prompts     FinalizePrompts
	PhaseHolder *status.PhaseHolder
}

// NewFinalizePhase creates a finalize phase engine.
func NewFinalizePhase(opts FinalizePhaseOpts) *FinalizePhase {
	return &FinalizePhase{
		cfg: opts.Cfg, log: opts.Log, exec: opts.Exec,
		policy: opts.Policy, prompts: opts.Prompts, phaseHolder: opts.PhaseHolder,
	}
}

// FinalizeOutcome reports whether the finalize step ran to a clean end.
type FinalizeOutcome struct {
	// Completed is true only when finalize is enabled, the executor returned no error, no pattern
	// error was handled and the signal is not FAILED. finalize is best effort, so the pipeline continues
	// in every other case too, but a restarted run must not take such a step for a finished one.
	Completed bool
}

// Run executes the optional finalize step; ordinary executor failures are logged and do not fail the pipeline.
func (p *FinalizePhase) Run(ctx context.Context) error {
	_, err := p.RunOutcome(ctx)
	return err
}

// RunOutcome executes the optional finalize step like Run and also reports whether it completed.
func (p *FinalizePhase) RunOutcome(ctx context.Context) (FinalizeOutcome, error) {
	if !p.cfg.FinalizeEnabled {
		return FinalizeOutcome{}, nil
	}

	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseFinalize)
	}
	p.log.PrintSection(status.NewGenericSection("finalize step"))

	execName := p.cfg.executorName()
	execResult := p.policy.Run(ctx, p.exec.Run, p.prompts.FinalizePrompt(), execName)
	result := execResult.Result

	if result.Error != nil {
		if errors.Is(result.Error, context.Canceled) || errors.Is(result.Error, context.DeadlineExceeded) {
			return FinalizeOutcome{}, fmt.Errorf("finalize step: %w", result.Error)
		}
		if p.policy.HandlePatternMatchError(result.Error, execName) != nil {
			return FinalizeOutcome{}, nil //nolint:nilerr // intentional: best-effort semantics, log but don't propagate
		}
		p.log.Print("finalize step failed: %v", result.Error)
		return FinalizeOutcome{}, nil
	}

	if result.Signal == SignalFailed {
		p.log.Print("finalize step reported failure (non-blocking)")
		return FinalizeOutcome{}, nil
	}

	p.log.Print("finalize step completed")
	return FinalizeOutcome{Completed: true}, nil
}
