package phase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/svtlv/ralphex/pkg/status"
)

// step keys of the session record, one for each place where the review phase runs a session round.
// the loop key has no iteration number on purpose: after a restart the loop starts at iteration 1, and
// the HEAD match already separates iterations (an earlier iteration that fixed issues moved HEAD).
const (
	stepFirstPass        = "first-pass"
	stepLoop             = "loop"
	stepLoopPostExternal = "loop-post-external"
)

// loopStep returns the step key of a review loop: the post-external loop passes a prefix, the loop
// before the external review passes none.
func loopStep(prefix string) string {
	if prefix == "" {
		return stepLoop
	}
	return stepLoopPostExternal
}

// ReviewPhase runs internal review passes.
type ReviewPhase struct {
	cfg            Config
	log            ReviewLogger
	exec           Executor
	policy         Policy
	prompts        ReviewPrompts
	git            *GitState
	phaseHolder    *status.PhaseHolder
	iterationDelay time.Duration
	deps           *Deps
	locator        Locator
}

// ReviewPhaseOpts contains dependencies for ReviewPhase.
type ReviewPhaseOpts struct {
	Cfg            Config
	Log            ReviewLogger
	Exec           Executor
	Policy         Policy
	Prompts        ReviewPrompts
	Git            *GitState
	PhaseHolder    *status.PhaseHolder
	IterationDelay time.Duration
	Deps           *Deps   // late-bound shared deps, the session store and branch reader come from here
	Locator        Locator // resolves the plan file whose hash a session record keeps
}

// NewReviewPhase creates an internal review phase engine.
func NewReviewPhase(opts ReviewPhaseOpts) *ReviewPhase {
	return &ReviewPhase{
		cfg: opts.Cfg, log: opts.Log, exec: opts.Exec, policy: opts.Policy,
		prompts: opts.Prompts, git: opts.Git, phaseHolder: opts.PhaseHolder,
		iterationDelay: opts.IterationDelay, deps: opts.Deps, locator: opts.Locator,
	}
}

// First runs the comprehensive first review pass and applies first-review timeout semantics.
func (p *ReviewPhase) First(ctx context.Context) error {
	_, err := p.FirstOutcome(ctx)
	return err
}

// FirstOutcome runs the first review pass like First and reports whether it finished. a claude session
// that timed out returns no error and no completion, because the run goes on but the pass did not finish.
// a pass without a review-done signal is a finish: the first review prompt stays silent after fixes.
func (p *ReviewPhase) FirstOutcome(ctx context.Context) (completed bool, err error) {
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseReview)
	}
	p.log.PrintSection(p.section(0, ": all findings"))
	return p.run(ctx, p.prompts.FirstReviewPrompt(), "first review pass")
}

// Loop runs critical/major review iterations until review completion or no changed HEAD.
func (p *ReviewPhase) Loop(ctx context.Context, prefix string) error {
	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhaseReview)
	}
	maxReviewIterations := max(minReviewIterations, p.cfg.MaxIterations/reviewIterationDivisor)

	execName := p.cfg.executorName()
	step := loopStep(prefix)

	// one round per review iteration. a timed-out iteration that did not move HEAD keeps its round,
	// so the retry iteration resumes the same session instead of repeating the research.
	// every place where a round ends calls Done, which deletes its session record. a round that is
	// kept after a timeout, an executor error, a canceled context and an interrupted sleep keep the
	// record, so a restarted ralphex can resume the session.
	var round *sessionRound
	var roundHead string
	for i := 1; i <= maxReviewIterations; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("review: %w", ctx.Err())
		default:
		}

		p.log.PrintSection(p.section(i, ": critical/major"))
		// head can move while the retry backoff sleeps (a commit from another terminal), and the old
		// session would then judge the old commit. a moved or unreadable head starts a new round.
		if round != nil && (roundHead == "" || p.headHash() != roundHead) {
			round.Done()
			round = nil
		}
		if round == nil {
			round = p.newRound(ctx, step)
			roundHead = p.headHash()
			round.startHead = roundHead
		}

		execResult := p.policy.Run(ctx, round.Run, p.prompts.SecondReviewPrompt(prefix), execName)
		result := execResult.Result
		// a rate-limit wait retry can replace the session inside the policy call after HEAD moved, so
		// compare against the HEAD the final session started at, not the one the round began with
		roundHead = round.startHead
		if err := wrapExecutorError(p.policy, result.Error, execName); err != nil {
			return err
		}

		if result.Signal == SignalFailed {
			round.Done()
			return errors.New("review failed (FAILED signal received)")
		}

		if IsReviewDone(result.Signal) {
			round.Done()
			p.log.Print("%s review complete - no more findings", execName)
			return nil
		}

		// a wrapper can exit 0 with no result after a SIGTERM, so a canceled phase context is not an
		// ended round: Done would delete the record that the restart needs
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("review: %w", err)
		}

		if execResult.TimedOut {
			round = p.afterTimeout(round, roundHead)
			p.log.Print("session timed out, retrying review iteration after %s...", retryBackoff)
			if err := p.policy.Sleep(ctx, retryBackoff); err != nil {
				return fmt.Errorf("interrupted: %w", err)
			}
			continue
		}

		// the iteration ended without a timeout, the next one starts a new round
		round.Done()
		round = nil
		if roundHead != "" {
			if headAfter := p.headHash(); headAfter == roundHead {
				p.log.Print("%s review complete - no changes detected", execName)
				return nil
			}
		}

		p.log.Print("issues fixed, running another review iteration...")
		if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
			return fmt.Errorf("interrupted: %w", err)
		}
	}

	if round != nil {
		// the last iteration timed out and kept its round, which would leave the record behind
		round.Done()
	}
	p.log.Print("max %s review iterations reached, continuing...", execName)
	return nil
}

// afterTimeout handles the round of a timed-out iteration and returns the round the retry uses. the
// timed-out round may already have ended with a commit: HEAD moved or unknown means it cannot be proven
// unfinished, so it is dropped and the retry starts a new session. otherwise the round is kept.
func (p *ReviewPhase) afterTimeout(round *sessionRound, roundHead string) *sessionRound {
	if headAfter := p.headHash(); roundHead == "" || headAfter == "" || headAfter != roundHead {
		round.Done()
		return nil
	}
	round.noteTimedOut()
	return round
}

// newRound creates the session helper of one review round for the step key, wired to the phase's
// HEAD reader and, when the runner wired a session store and a branch reader, to the session record.
// the store option is built here, not in the constructor, because the deps are late bound.
func (p *ReviewPhase) newRound(ctx context.Context, step string) *sessionRound {
	round := newSessionRound(ctx, p.exec, p.sessionTimeout(), resumeReviewPrompt, p.log, status.PhaseReview,
		withRoundStore(newRoundStore(p.cfg, p.deps, p.locator, step)))
	if p.git.hasGit() {
		round.head = p.headHash
	}
	return round
}

func (p *ReviewPhase) headHash() string {
	return p.git.headHash()
}

// sessionTimeout returns the configured per-session timeout, 0 when none applies.
// the review phase always runs claude or codex, so the policy's executor gating always holds.
func (p *ReviewPhase) sessionTimeout() time.Duration {
	if p.cfg.AppConfig == nil {
		return 0
	}
	return p.cfg.AppConfig.SessionTimeout
}

func (p *ReviewPhase) section(iteration int, suffix string) status.Section {
	if p.cfg.isCodexExecutor() {
		return status.NewInternalReviewSection(iteration, suffix)
	}
	return status.NewClaudeReviewSection(iteration, suffix)
}

// run executes the first review pass in one round. an executor error and the codex timeout error
// leave the session record, so a restart can resume the session. every other end calls Done.
func (p *ReviewPhase) run(ctx context.Context, prompt, phaseLabel string) (completed bool, err error) {
	execName := p.cfg.executorName()
	round := p.newRound(ctx, stepFirstPass)
	execResult := p.policy.Run(ctx, round.Run, prompt, execName)
	result := execResult.Result
	if err := wrapExecutorError(p.policy, result.Error, execName); err != nil {
		return false, err
	}

	if result.Signal == SignalFailed {
		round.Done()
		return false, errors.New("review failed (FAILED signal received)")
	}

	// see Loop: a canceled phase context keeps the session record
	if err := ctx.Err(); err != nil && !IsReviewDone(result.Signal) {
		return false, fmt.Errorf("review: %w", err)
	}

	if execResult.TimedOut {
		if p.cfg.isCodexExecutor() {
			// the record then holds timed_out=true: a restart resumes this session once and drops it
			// after a second timeout, instead of resuming the same timed-out session on every restart
			round.noteTimedOut()
			return false, fmt.Errorf("%s timed out", phaseLabel)
		}
		round.Done()
		p.log.Print("warning: %s did not complete cleanly (session timed out), continuing...", phaseLabel)
		return false, nil
	}

	round.Done()
	if !IsReviewDone(result.Signal) {
		p.log.Print("warning: %s did not complete cleanly, continuing...", phaseLabel)
	}

	return true, nil
}
