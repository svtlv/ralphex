package phase

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

// planOpenItem is the output of a plan session that waits for the user: a question or a draft.
type planOpenItem struct {
	question *QuestionPayload // nil for a draft
	draft    string           // empty for a question
}

// planUserReply is what the user said about an open item.
type planUserReply struct {
	continuation string                // carries the reply to the session which waits for it
	feedback     string                // plan revision feedback, also appended to the full prompt of a new session
	revision     *session.PlanRevision // design revision, which the plan state keeps until a new draft
	accepted     bool                  // design draft that ralphex must write now
}

type planIterationOutcome struct {
	done      bool
	reply     planUserReply // reply of the user, for the next iteration
	keepRound bool          // the session timed out, so the retry of the iteration resumes it
}

// PlanCreationPhase runs interactive creation of an implementation plan or of a design epic (see
// PlanKind). comments that say "plan" cover both unless they name the design.
type PlanCreationPhase struct {
	cfg            Config
	log            PlanCreationLogger
	exec           Executor
	policy         Policy
	kind           creationKind
	deps           *Deps
	git            *GitState // reads HEAD for the session record
	phaseHolder    *status.PhaseHolder
	iterationDelay time.Duration

	state    *planState // loaded by Run, because the store is late bound
	planFile string     // plan file or epic of the last Run, empty when none is known
}

// PlanCreationPhaseOpts contains dependencies for PlanCreationPhase.
type PlanCreationPhaseOpts struct {
	Kind           PlanKind // the zero value creates a plan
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
		kind: newCreationKind(opts.Kind, opts.Prompts, opts.Deps), deps: opts.Deps,
		git: NewGitState(opts.Deps, opts.Log), phaseHolder: opts.PhaseHolder,
		iterationDelay: opts.IterationDelay,
	}
}

// PlanFile returns the file of the last Run: the plan that the planner wrote or the epic that ralphex
// wrote, in this run or in an earlier one. it is empty when Run failed or no file was found.
func (p *PlanCreationPhase) PlanFile() string {
	return p.planFile
}

// Run executes interactive creation until the end of the creation, user rejection, or iteration
// exhaustion. a plan ends with PLAN_READY, a design ends when the user accepts a draft.
// a restarted run first uses what the previous run saved: a written file ends it at once, and an open
// question or draft is shown again before any session runs.
func (p *PlanCreationPhase) Run(ctx context.Context) error {
	noun := p.kind.noun
	if p.cfg.PlanDescription == "" {
		return fmt.Errorf("%s description required for %s mode", noun, noun)
	}
	if p.deps == nil || p.deps.InputCollector == nil {
		return fmt.Errorf("input collector required for %s mode", noun)
	}
	if p.kind.design && p.deps.Epics == nil {
		return errors.New("epic store required for design mode")
	}

	if p.phaseHolder != nil {
		p.phaseHolder.Set(status.PhasePlan)
	}
	p.log.PrintRaw("starting interactive %s creation\n", noun)
	p.log.Print("%s request: %s", noun, p.cfg.PlanDescription)

	p.planFile = ""
	p.state = loadPlanState(p.deps.PlanState, p.log, noun, p.cfg.PlanDescription)
	if p.useWrittenFile() {
		return nil
	}
	replayed, err := p.replayOpenItem(ctx)
	if err != nil || replayed.done {
		return err
	}
	reply := replayed.reply

	maxPlanIterations := max(minPlanIterations, p.cfg.MaxIterations/planIterationDivisor)

	// one round per plan iteration. a timed-out iteration keeps its round, so the retry resumes the
	// same session instead of repeating the research. after a question or a draft the session record
	// stays, and the round of the next iteration restores it and sends the reply of the user. an
	// executor error, a canceled context, an input error and an interrupted sleep also keep the
	// record, so a restarted ralphex can resume the session.
	var round *sessionRound
	var keepRound bool
	for i := 1; i <= maxPlanIterations; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s creation: %w", noun, ctx.Err())
		default:
		}

		p.log.PrintSection(status.NewPlanIterationSection(i))

		if !keepRound {
			round = p.newRound(ctx, p.kind.continuation(reply, p.state.data.Revision))
			// with no reply in the first iteration, a continuation holds only the revision that an earlier
			// process saved. that is no new turn, so the restart grants no second resume after a timeout
			round.keepTimedOut = i == 1 && reply == (planUserReply{})
		}
		outcome, err := p.runIteration(ctx, round, reply, i == maxPlanIterations)
		if err != nil {
			return err
		}
		if outcome.done {
			return nil
		}
		reply, keepRound = outcome.reply, outcome.keepRound

		if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
			return fmt.Errorf("interrupted: %w", err)
		}
	}

	// no iteration is left to continue the session, so a record must not stay behind
	round.Done()
	return fmt.Errorf("max %s iterations (%d) reached without completion", noun, maxPlanIterations)
}

// useWrittenFile reports whether an earlier run already wrote the plan or the epic. a saved file that
// no longer exists starts the creation again.
func (p *PlanCreationPhase) useWrittenFile() bool {
	name := p.state.data.PlanFile
	if name == "" {
		return false
	}
	if path := p.kind.find(name); path != "" {
		p.planFile = path
		p.log.Print("%s already written by the previous run: %s", p.kind.product, path)
		return true
	}
	// make_plan.txt and make_design.txt read this line: the draft decisions before it belong to the
	// removed file
	p.log.Print("saved %s %s no longer exists, starting %s creation again", p.kind.product, name, p.kind.noun)
	p.state.reset()
	return false
}

// replayOpenItem shows the question or draft that the previous run saved and did not get a reply to.
// no session runs for it. the zero outcome means that there was none, and done means that the user
// accepted a design draft, so the epic is written and the run ends.
func (p *PlanCreationPhase) replayOpenItem(ctx context.Context) (planIterationOutcome, error) {
	item, ok := p.state.openItem()
	if !ok {
		return planIterationOutcome{}, nil
	}
	// no session ran yet, so the round only deletes the record after a reject or an accept
	return p.answerItem(ctx, item, p.newRound(ctx, ""))
}

// answerItem shows a saved open item to the user and acts on the reply. round holds the session that
// produced the item: a rejected draft and an accepted design end it. done means that the epic is
// written, and every other reply goes to the next iteration.
func (p *PlanCreationPhase) answerItem(ctx context.Context, item planOpenItem,
	round *sessionRound) (planIterationOutcome, error) {
	reply, err := p.askUser(ctx, item)
	if err != nil {
		if errors.Is(err, ErrUserRejectedPlan) {
			p.reject(round)
		}
		return planIterationOutcome{}, err
	}
	if reply.accepted {
		if err := p.writeEpic(item.draft, round); err != nil {
			return planIterationOutcome{}, err
		}
		return planIterationOutcome{done: true}, nil
	}
	p.settle(reply)
	return planIterationOutcome{reply: reply}, nil
}

// settle removes the open item after the user replied to it. a design revision stays in the state
// until a new draft reaches the user.
func (p *PlanCreationPhase) settle(reply planUserReply) {
	if reply.revision != nil {
		p.state.revise(reply.revision)
		return
	}
	p.state.closeOpenItem()
}

// writeEpic writes the accepted design draft, ends the session and saves the file name. a failed write
// keeps the draft open and the session record, so a restart shows the draft again.
func (p *PlanCreationPhase) writeEpic(draft string, round *sessionRound) error {
	path, err := p.deps.Epics.Write(draft)
	if err != nil {
		return fmt.Errorf("save the accepted design: %w", err)
	}
	round.Done()
	p.planFile = path
	p.state.setPlanFile(filepath.Base(path))
	p.log.Print("design epic written: %s", path)
	p.log.Print("design creation completed")
	return nil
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

// newRound creates the session helper of one plan iteration. continuation carries what the session
// has not received yet, empty when there is nothing (see withContinuation). the record keeps the
// hash of the plan description, because no plan file exists yet, and no base ref, because plan
// creation has no review range. the deps are late bound, so the store is built here and not in the
// constructor.
func (p *PlanCreationPhase) newRound(ctx context.Context, continuation string) *sessionRound {
	store := newRoundStore(p.cfg, p.deps, nil, p.kind.step,
		withDescriptionHash(p.cfg.PlanDescription), withoutBaseRef())
	round := newSessionRound(ctx, p.exec, p.cfg.sessionTimeout(), p.kind.resume, p.log, status.PhasePlan,
		withRoundStore(store), withContinuation(continuation), withLogName(p.kind.noun))
	if p.git.hasGit() {
		round.head = p.git.headHash
	}
	return round
}

// runIteration runs one plan iteration in round. an executor error and a canceled context keep the
// session record and a timeout keeps the round. a question or a draft also keeps the record, because
// the session waits for the reply of the user, and so does a design draft that goes back to the
// session with check problems. PLAN_READY of a plan, an accepted design, a FAILED signal, a rejected
// draft and an output with no signal end the session, so they call Done. last is true for the last
// iteration, which sends no draft back.
func (p *PlanCreationPhase) runIteration(ctx context.Context, round *sessionRound, previous planUserReply,
	last bool) (planIterationOutcome, error) {
	prompt := p.kind.prompt(previous, p.state.data.Revision)

	execName := p.cfg.executorName()
	execResult := p.policy.Run(ctx, round.Run, prompt, execName)
	result := execResult.Result
	if err := wrapExecutorError(p.policy, result.Error, execName); err != nil {
		return planIterationOutcome{}, err
	}

	if result.Signal == SignalFailed {
		p.reject(round)
		return planIterationOutcome{}, fmt.Errorf("%s creation failed (FAILED signal received)", p.kind.noun)
	}

	if !p.kind.design && IsPlanReady(result.Signal) {
		round.Done()
		p.log.Print("plan creation completed")
		p.recordPlanFile()
		return planIterationOutcome{done: true}, nil
	}

	// a wrapper can exit 0 with no result after a SIGTERM, so a canceled phase context is not an
	// ended iteration: Done would delete the record that the restart needs
	if err := ctx.Err(); err != nil {
		return planIterationOutcome{}, fmt.Errorf("%s creation: %w", p.kind.noun, err)
	}

	if execResult.TimedOut {
		// the record then holds timed_out=true: the retry, or a restart, resumes this session once
		round.noteTimedOut()
		p.log.Print("%s creation session timed out, retrying iteration...", p.kind.noun)
		return planIterationOutcome{reply: planUserReply{feedback: previous.feedback}, keepRound: true}, nil
	}

	item, ok := p.parseOpenItem(result.Output)
	if !ok {
		round.Done()
		return planIterationOutcome{}, nil
	}
	if !last && p.sendBack(item) {
		return planIterationOutcome{}, nil
	}

	// saved before the user is asked, so a restart shows it again
	p.state.setOpenItem(item)
	return p.answerItem(ctx, item, round)
}

// sendBack keeps a draft with check problems from the user: it saves the problems as the pending
// revision, which the next iteration gives to the session. it reports false when the item goes to the
// user: a question, a draft without problems, or a draft that already went back the allowed times.
func (p *PlanCreationPhase) sendBack(item planOpenItem) bool {
	if p.kind.check == nil || item.draft == "" {
		return false
	}
	rev := session.PlanRevision{Draft: item.draft}
	if pending := p.state.data.Revision; pending != nil {
		// the feedback of the user stays until a draft reaches the user
		rev.Feedback, rev.SendBacks = pending.Feedback, pending.SendBacks
	}
	if rev.SendBacks >= maxDesignSendBacks {
		return false
	}
	rev.Problems = p.kind.check(item.draft)
	if len(rev.Problems) == 0 {
		return false
	}
	rev.SendBacks++
	p.state.revise(&rev)
	p.log.Print("%s draft has check problems, sending them back to the session (%d of %d)",
		p.kind.noun, rev.SendBacks, maxDesignSendBacks)
	p.logProblems(rev.Problems)
	return true
}

// logProblems writes the check problems of a draft to the terminal and the progress log.
func (p *PlanCreationPhase) logProblems(problems []string) {
	for _, problem := range problems {
		p.log.Print("- %s", problem)
	}
}

// parseOpenItem reads the draft or the question from the session output. a draft wins over a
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

// askDraftReview shows a draft and logs the action of the user. the check problems of a design draft
// are printed first, so the user knows them before a decision.
func (p *PlanCreationPhase) askDraftReview(ctx context.Context, draft string) (planUserReply, error) {
	var problems []string
	if p.kind.check != nil {
		problems = p.kind.check(draft)
	}
	if len(problems) > 0 {
		p.log.Print("%s draft still has check problems:", p.kind.noun)
		p.logProblems(problems)
	}
	p.log.Print("%s draft ready for review", p.kind.noun)

	action, feedback, err := p.deps.InputCollector.AskDraftReview(ctx, p.kind.title, p.kind.question, draft)
	if err != nil {
		return planUserReply{}, fmt.Errorf("collect draft review: %w", err)
	}

	p.log.LogDraftReview(action, feedback)

	switch action {
	case "accept":
		p.log.Print("%s", p.kind.accepted)
		if p.kind.design {
			return planUserReply{accepted: true}, nil
		}
		return planUserReply{continuation: planAcceptPrompt}, nil
	case "revise":
		p.log.Print("revision requested, re-running with feedback...")
		if p.kind.design {
			return planUserReply{revision: &session.PlanRevision{Draft: draft, Feedback: feedback, Problems: problems}}, nil
		}
		return planUserReply{continuation: planRevisePrompt(feedback), feedback: feedback}, nil
	case "reject":
		p.log.Print("%s rejected by user", p.kind.noun)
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
	return planUserReply{continuation: p.kind.answer(question.Question, answer)}, nil
}
