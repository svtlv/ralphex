package phase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/svtlv/ralphex/pkg/status"
)

type draftReviewResult struct {
	handled  bool
	feedback string
	err      error
}

type planIterationOutcome struct {
	done      bool
	feedback  string
	keepRound bool // the session timed out, so the retry of the iteration resumes it
}

// PlanCreationPhase runs interactive plan creation.
type PlanCreationPhase struct {
	cfg            Config
	log            PlanCreationLogger
	exec           Executor
	policy         Policy
	prompts        PlanCreationPrompts
	deps           *Deps
	git            *GitState // reads HEAD for the session record
	phaseHolder    *status.PhaseHolder
	iterationDelay time.Duration
}

// PlanCreationPhaseOpts contains dependencies for PlanCreationPhase.
type PlanCreationPhaseOpts struct {
	Cfg            Config
	Log            PlanCreationLogger
	Exec           Executor
	Policy         Policy
	Prompts        PlanCreationPrompts
	Deps           *Deps
	PhaseHolder    *status.PhaseHolder
	IterationDelay time.Duration
}

// NewPlanCreationPhase creates a plan creation phase engine.
func NewPlanCreationPhase(opts PlanCreationPhaseOpts) *PlanCreationPhase {
	return &PlanCreationPhase{
		cfg: opts.Cfg, log: opts.Log, exec: opts.Exec, policy: opts.Policy,
		prompts: opts.Prompts, deps: opts.Deps, git: NewGitState(opts.Deps, opts.Log), phaseHolder: opts.PhaseHolder,
		iterationDelay: opts.IterationDelay,
	}
}

// Run executes interactive plan creation until PLAN_READY, user rejection, or iteration exhaustion.
func (p *PlanCreationPhase) Run(ctx context.Context) error {
	if p.cfg.PlanDescription == "" {
		return errors.New("plan description required for plan mode")
	}
	if p.deps == nil || p.deps.InputCollector == nil {
		return errors.New("input collector required for plan mode")
	}

	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhasePlan)
	}
	p.log.PrintRaw("starting interactive plan creation\n")
	p.log.Print("plan request: %s", p.cfg.PlanDescription)

	maxPlanIterations := max(minPlanIterations, p.cfg.MaxIterations/planIterationDivisor)
	var lastRevisionFeedback string

	// one round per plan iteration. a timed-out iteration keeps its round, so the retry resumes the
	// same session instead of repeating the research. an executor error, a canceled context and an
	// interrupted sleep keep the session record, so a restarted ralphex can resume the session.
	var round *sessionRound
	for i := 1; i <= maxPlanIterations; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("plan creation: %w", ctx.Err())
		default:
		}

		p.log.PrintSection(status.NewPlanIterationSection(i))

		if round == nil {
			round = p.newRound(ctx)
		}
		outcome, err := p.runIteration(ctx, round, lastRevisionFeedback)
		if err != nil {
			return err
		}
		if outcome.done {
			return nil
		}
		lastRevisionFeedback = outcome.feedback
		if !outcome.keepRound {
			round = nil
		}

		if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
			return fmt.Errorf("interrupted: %w", err)
		}
	}

	if round != nil {
		// the last iteration timed out and kept its round, which would leave the record behind
		round.Done()
	}
	return fmt.Errorf("max plan iterations (%d) reached without completion", maxPlanIterations)
}

// newRound creates the session helper of one plan iteration. the record keeps the hash of the plan
// description, because no plan file exists yet, and no base ref, because plan creation has no review
// range. the deps are late bound, so the store is built here and not in the constructor.
func (p *PlanCreationPhase) newRound(ctx context.Context) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, nil, stepPlanIteration,
		withDescriptionHash(p.cfg.PlanDescription), withoutBaseRef())
	round := newSessionRound(ctx, p.exec, p.cfg.sessionTimeout(), resumePlanPrompt, p.log, status.PhasePlan,
		withRoundStore(store))
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}

// runIteration runs one plan iteration in round. an executor error and a canceled context keep the
// session record and a timeout keeps the round. every other end calls Done before the output is
// handled, so the record is gone when the user is asked: a process that dies during the answer starts
// a fresh session, which reads the answer and the draft feedback from the progress file.
func (p *PlanCreationPhase) runIteration(ctx context.Context, round *sessionRound, lastRevisionFeedback string) (planIterationOutcome, error) {
	prompt := p.prompts.PlanPrompt()
	if lastRevisionFeedback != "" {
		prompt = fmt.Sprintf("%s\n\n---\nPREVIOUS DRAFT FEEDBACK:\nUser requested revisions with this feedback:\n%s\n\nPlease revise the plan accordingly and present a new PLAN_DRAFT.", prompt, lastRevisionFeedback)
	}

	execName := p.cfg.executorName()
	execResult := p.policy.Run(ctx, round.Run, prompt, execName)
	result := execResult.Result
	if err := wrapExecutorError(p.policy, result.Error, execName); err != nil {
		return planIterationOutcome{}, err
	}

	if result.Signal == SignalFailed {
		round.Done()
		return planIterationOutcome{}, errors.New("plan creation failed (FAILED signal received)")
	}

	if IsPlanReady(result.Signal) {
		round.Done()
		p.log.Print("plan creation completed")
		return planIterationOutcome{done: true}, nil
	}

	// a wrapper can exit 0 with no result after a SIGTERM, so a canceled phase context is not an
	// ended iteration: Done would delete the record that the restart needs
	if err := ctx.Err(); err != nil {
		return planIterationOutcome{}, fmt.Errorf("plan creation: %w", err)
	}

	if execResult.TimedOut {
		// the record then holds timed_out=true: the retry, or a restart, resumes this session once
		round.noteTimedOut()
		p.log.Print("plan creation session timed out, retrying iteration...")
		return planIterationOutcome{feedback: lastRevisionFeedback, keepRound: true}, nil
	}

	round.Done()

	draftResult := p.handleDraft(ctx, result.Output)
	if draftResult.err != nil {
		return planIterationOutcome{}, draftResult.err
	}
	if draftResult.handled {
		return planIterationOutcome{feedback: draftResult.feedback}, nil
	}

	handled, err := p.handleQuestion(ctx, result.Output)
	if err != nil {
		return planIterationOutcome{}, err
	}
	if handled {
		return planIterationOutcome{}, nil
	}

	return planIterationOutcome{}, nil
}

func (p *PlanCreationPhase) handleDraft(ctx context.Context, output string) draftReviewResult {
	planContent, draftErr := ParsePlanDraftPayload(output)
	if draftErr != nil {
		if !errors.Is(draftErr, ErrNoPlanDraftSignal) {
			p.log.Print("warning: %v", draftErr)
		}
		return draftReviewResult{handled: false}
	}

	p.log.Print("plan draft ready for review")

	action, feedback, askErr := p.deps.InputCollector.AskDraftReview(ctx, "Review the plan draft", planContent)
	if askErr != nil {
		return draftReviewResult{handled: true, err: fmt.Errorf("collect draft review: %w", askErr)}
	}

	p.log.LogDraftReview(action, feedback)

	switch action {
	case "accept":
		p.log.Print("draft accepted, continuing to write plan file...")
		return draftReviewResult{handled: true}
	case "revise":
		p.log.Print("revision requested, re-running with feedback...")
		return draftReviewResult{handled: true, feedback: feedback}
	case "reject":
		p.log.Print("plan rejected by user")
		return draftReviewResult{handled: true, err: ErrUserRejectedPlan}
	}

	return draftReviewResult{handled: true}
}

func (p *PlanCreationPhase) handleQuestion(ctx context.Context, output string) (bool, error) {
	question, err := ParseQuestionPayload(output)
	if err != nil {
		if !errors.Is(err, ErrNoQuestionSignal) {
			p.log.Print("warning: %v", err)
		}
		return false, nil
	}

	p.log.LogQuestion(question.Question, question.Options)

	answer, askErr := p.deps.InputCollector.AskQuestion(ctx, question.Question, question.Options)
	if askErr != nil {
		return true, fmt.Errorf("collect answer: %w", askErr)
	}

	p.log.LogAnswer(answer)
	return true, nil
}
