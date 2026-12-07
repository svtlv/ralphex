package phase

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/svtlv/ralphex/pkg/status"
)

// planOpenItem is the output of a plan session that waits for the user: a question or a plan draft.
type planOpenItem struct {
	question *QuestionPayload // nil for a draft
	draft    string           // empty for a question
}

// planUserReply is what the user said about an open item.
type planUserReply struct {
	continuation string // prompt that carries the reply to the session which waits for it
	feedback     string // revision feedback, also appended to the full prompt of a new session
}

type planIterationOutcome struct {
	done         bool
	feedback     string
	continuation string // reply of the user for the session of the next iteration
	keepRound    bool   // the session timed out, so the retry of the iteration resumes it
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

	state    *planState // loaded by Run, because the store is late bound
	planFile string     // plan file of the last Run, empty when none is known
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

// PlanFile returns the plan file of the last Run: the one the planner wrote, in this run or in an
// earlier one. it is empty when Run failed or no file was found.
func (p *PlanCreationPhase) PlanFile() string {
	return p.planFile
}

// Run executes interactive plan creation until PLAN_READY, user rejection, or iteration exhaustion.
// a restarted run first uses what the previous run saved: a written plan ends it at once, and an open
// question or draft is shown again before any session runs.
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

	p.planFile = ""
	p.state = loadPlanState(p.deps.PlanState, p.log, p.cfg.PlanDescription)
	if p.useWrittenPlan() {
		return nil
	}
	reply, err := p.replayOpenItem(ctx)
	if err != nil {
		return err
	}

	maxPlanIterations := max(minPlanIterations, p.cfg.MaxIterations/planIterationDivisor)
	lastRevisionFeedback := reply.feedback

	// one round per plan iteration. a timed-out iteration keeps its round, so the retry resumes the
	// same session instead of repeating the research. after a question or a draft the session record
	// stays, and the round of the next iteration restores it and sends the reply of the user. an
	// executor error, a canceled context, an input error and an interrupted sleep also keep the
	// record, so a restarted ralphex can resume the session.
	var round *sessionRound
	continuation := reply.continuation
	var keepRound bool
	for i := 1; i <= maxPlanIterations; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("plan creation: %w", ctx.Err())
		default:
		}

		p.log.PrintSection(status.NewPlanIterationSection(i))

		if !keepRound {
			round = p.newRound(ctx, continuation)
		}
		outcome, err := p.runIteration(ctx, round, lastRevisionFeedback)
		if err != nil {
			return err
		}
		if outcome.done {
			return nil
		}
		lastRevisionFeedback = outcome.feedback
		continuation, keepRound = outcome.continuation, outcome.keepRound

		if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
			return fmt.Errorf("interrupted: %w", err)
		}
	}

	if round != nil {
		// no iteration is left to continue the session, so a record must not stay behind
		round.Done()
	}
	return fmt.Errorf("max plan iterations (%d) reached without completion", maxPlanIterations)
}

// useWrittenPlan reports whether an earlier run already wrote the plan. a saved plan file that no
// longer exists starts the plan creation again.
func (p *PlanCreationPhase) useWrittenPlan() bool {
	name := p.state.data.PlanFile
	if name == "" {
		return false
	}
	if p.deps.PlanFinder != nil {
		if path := p.deps.PlanFinder.Find(name); path != "" {
			p.planFile = path
			p.log.Print("plan already written by the previous run: %s", path)
			return true
		}
	}
	p.state.reset()
	return false
}

// replayOpenItem shows the question or draft that the previous run saved and did not get a reply to.
// no session runs for it. the zero reply means that there was none.
func (p *PlanCreationPhase) replayOpenItem(ctx context.Context) (planUserReply, error) {
	item, ok := p.state.openItem()
	if !ok {
		return planUserReply{}, nil
	}
	reply, err := p.askUser(ctx, item)
	if err != nil {
		if errors.Is(err, ErrUserRejectedPlan) {
			// no round ran yet, so one is built only to delete the record of the session that asked
			p.reject(p.newRound(ctx, ""))
		}
		return planUserReply{}, err
	}
	p.state.closeOpenItem()
	return reply, nil
}

// reject ends a plan creation with no plan: the session record and the saved state are deleted.
func (p *PlanCreationPhase) reject(round *sessionRound) {
	round.Done()
	p.state.clear()
}

// recordPlanFile finds the plan that the planner wrote and saves its name. the search starts at the
// first start of this plan creation, so a plan written by a run that died before PLAN_READY is found.
func (p *PlanCreationPhase) recordPlanFile() {
	if p.deps.PlanFinder == nil {
		return
	}
	path := p.deps.PlanFinder.FindRecent(p.state.data.Started)
	if path == "" {
		return
	}
	p.planFile = path
	p.state.setPlanFile(filepath.Base(path))
}

// newRound creates the session helper of one plan iteration. continuation is the reply of the user
// to the previous iteration, empty when there is none (see withContinuation). the record keeps the
// hash of the plan description, because no plan file exists yet, and no base ref, because plan
// creation has no review range. the deps are late bound, so the store is built here and not in the
// constructor.
func (p *PlanCreationPhase) newRound(ctx context.Context, continuation string) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, nil, stepPlanIteration,
		withDescriptionHash(p.cfg.PlanDescription), withoutBaseRef())
	round := newSessionRound(ctx, p.exec, p.cfg.sessionTimeout(), resumePlanPrompt, p.log, status.PhasePlan,
		withRoundStore(store), withContinuation(continuation))
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}

// runIteration runs one plan iteration in round. an executor error and a canceled context keep the
// session record and a timeout keeps the round. a question or a draft also keeps the record, because
// the session waits for the reply of the user. PLAN_READY, a FAILED signal, a rejected draft and an
// output with no signal end the session, so they call Done.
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
		p.reject(round)
		return planIterationOutcome{}, errors.New("plan creation failed (FAILED signal received)")
	}

	if IsPlanReady(result.Signal) {
		round.Done()
		p.log.Print("plan creation completed")
		p.recordPlanFile()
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

	item, ok := p.parseOpenItem(result.Output)
	if !ok {
		round.Done()
		return planIterationOutcome{}, nil
	}

	// saved before the user is asked, so a restart shows it again
	p.state.setOpenItem(item)
	reply, err := p.askUser(ctx, item)
	if err != nil {
		if errors.Is(err, ErrUserRejectedPlan) {
			p.reject(round)
		}
		return planIterationOutcome{}, err
	}
	p.state.closeOpenItem()
	return planIterationOutcome{feedback: reply.feedback, continuation: reply.continuation}, nil
}

// parseOpenItem reads the plan draft or the question from the session output. a draft wins over a
// question. a malformed signal only warns, and ok is false when the output holds neither.
func (p *PlanCreationPhase) parseOpenItem(output string) (item planOpenItem, ok bool) {
	draft, err := ParsePlanDraftPayload(output)
	if err == nil {
		return planOpenItem{draft: draft}, true
	}
	if !errors.Is(err, ErrNoPlanDraftSignal) {
		p.log.Print("warning: %v", err)
	}

	question, err := ParseQuestionPayload(output)
	if err == nil {
		return planOpenItem{question: question}, true
	}
	if !errors.Is(err, ErrNoQuestionSignal) {
		p.log.Print("warning: %v", err)
	}
	return planOpenItem{}, false
}

// askUser shows the open item to the user and logs the reply. a rejected draft returns
// ErrUserRejectedPlan.
func (p *PlanCreationPhase) askUser(ctx context.Context, item planOpenItem) (planUserReply, error) {
	if item.question != nil {
		return p.askQuestion(ctx, item.question)
	}
	return p.askDraftReview(ctx, item.draft)
}

func (p *PlanCreationPhase) askDraftReview(ctx context.Context, draft string) (planUserReply, error) {
	p.log.Print("plan draft ready for review")

	action, feedback, err := p.deps.InputCollector.AskDraftReview(ctx, "Review the plan draft", draft)
	if err != nil {
		return planUserReply{}, fmt.Errorf("collect draft review: %w", err)
	}

	p.log.LogDraftReview(action, feedback)

	switch action {
	case "accept":
		p.log.Print("draft accepted, continuing to write plan file...")
		return planUserReply{continuation: planAcceptPrompt}, nil
	case "revise":
		p.log.Print("revision requested, re-running with feedback...")
		return planUserReply{continuation: planRevisePrompt(feedback), feedback: feedback}, nil
	case "reject":
		p.log.Print("plan rejected by user")
		return planUserReply{}, ErrUserRejectedPlan
	}

	return planUserReply{}, nil
}

func (p *PlanCreationPhase) askQuestion(ctx context.Context, question *QuestionPayload) (planUserReply, error) {
	p.log.LogQuestion(question.Question, question.Options)

	answer, err := p.deps.InputCollector.AskQuestion(ctx, question.Question, question.Options)
	if err != nil {
		return planUserReply{}, fmt.Errorf("collect answer: %w", err)
	}

	p.log.LogAnswer(answer)
	return planUserReply{continuation: planAnswerPrompt(question.Question, answer)}, nil
}
