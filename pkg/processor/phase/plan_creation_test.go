package phase

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/progress"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

type planCreationPhaseTestOpts struct {
	cfg  Config
	exec Executor
	log  *mockLogger
}

func planCreationPhaseFromRunner(t *testing.T, opts planCreationPhaseTestOpts) (*planCreationPhase, *Runner, *mockLogger) {
	t.Helper()
	if opts.cfg.AppConfig == nil {
		opts.cfg.AppConfig = testAppConfig(t)
	}
	if opts.log == nil {
		opts.log = newMockLogger("progress-plan.txt")
	}
	if opts.exec == nil {
		opts.exec = newTaskPhaseMockExecutor(nil)
	}
	r := newTestRunner(testRunnerOpts{cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.exec}, holder: &status.PhaseHolder{}})
	phase, ok := r.phases.planCreation.(*planCreationPhase)
	require.True(t, ok)
	return phase, r, opts.log
}

func newPlanInputCollector(answers []string) *inputCollectorMock {
	idx := 0
	return &inputCollectorMock{
		AskQuestionFunc: func(_ context.Context, _ string, _ []string) (string, error) {
			if idx >= len(answers) {
				return "", errors.New("no more mock answers")
			}
			answer := answers[idx]
			idx++
			return answer, nil
		},
	}
}

func newPlanInputCollectorWithDraftReview(answers []string, draftResponses []struct {
	action   string
	feedback string
	err      error
}) *inputCollectorMock {
	answerIdx := 0
	draftIdx := 0
	return &inputCollectorMock{
		AskQuestionFunc: func(_ context.Context, _ string, _ []string) (string, error) {
			if answerIdx >= len(answers) {
				return "", errors.New("no more mock answers")
			}
			answer := answers[answerIdx]
			answerIdx++
			return answer, nil
		},
		AskDraftReviewFunc: func(_ context.Context, _ string, _ string) (string, string, error) {
			if draftIdx >= len(draftResponses) {
				return "", "", errors.New("no more mock draft responses")
			}
			resp := draftResponses[draftIdx]
			draftIdx++
			return resp.action, resp.feedback, resp.err
		},
	}
}

func TestPlanCreationPhase_Run_Success(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "plan created", Signal: status.PlanReady}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add health check endpoint", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
}

func TestPlanCreationPhase_Run_WithQuestion(t *testing.T) {
	questionSignal := `Let me ask a question.

<<<RALPHEX:QUESTION>>>
{"question": "Which cache backend?", "options": ["Redis", "In-memory", "File-based"]}
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: questionSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	inputCollector := newPlanInputCollector([]string{"Redis"})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add caching layer", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assert.Len(t, inputCollector.AskQuestionCalls(), 1)
	assert.Equal(t, "Which cache backend?", inputCollector.AskQuestionCalls()[0].Question)
	assert.Equal(t, []string{"Redis", "In-memory", "File-based"}, inputCollector.AskQuestionCalls()[0].Options)
}

func TestPlanCreationPhase_Run_NoPlanDescription(t *testing.T) {
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{cfg: Config{}})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "plan description required")
}

func TestPlanCreationPhase_Run_NoInputCollector(t *testing.T) {
	phase, _, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{cfg: Config{PlanDescription: "test"}})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "input collector required")
}

func TestPlanCreationPhase_Run_FailedSignal(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "error", Signal: status.Failed}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED signal")
}

func TestPlanCreationPhase_Run_MaxIterations(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: "exploring..."},
		{Output: "still exploring..."},
		{Output: "more exploring..."},
		{Output: "continuing..."},
		{Output: "still going..."},
	})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 10},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "max plan iterations")
}

func TestPlanCreationPhase_Run_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg: Config{PlanDescription: "test", MaxIterations: 50},
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(ctx)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestPlanCreationPhase_Run_ExecutionError(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: errors.New("claude error")}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude execution")
}

func TestPlanCreationPhase_Run_InputCollectorError(t *testing.T) {
	questionSignal := `<<<RALPHEX:QUESTION>>>
{"question": "Which backend?", "options": ["A", "B"]}
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: questionSignal}})
	inputCollector := &inputCollectorMock{AskQuestionFunc: func(_ context.Context, _ string, _ []string) (string, error) {
		return "", errors.New("input error")
	}}
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "collect answer")
}

func TestPlanCreationPhase_Run_PatternMatchError(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: "hit limit", Error: &executor.PatternMatchError{Pattern: "hit limit", HelpCmd: "claude /usage"}},
	})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.Error(t, err)
	var patternErr *executor.PatternMatchError
	require.ErrorAs(t, err, &patternErr)
}

func TestPlanCreationPhase_Run_PlanDraftAcceptFlow(t *testing.T) {
	planDraftSignal := `Let me create a plan for you.

<<<RALPHEX:PLAN_DRAFT>>>
# Test Plan

## Overview
This is a test plan.

## Tasks
- [ ] Task 1
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: planDraftSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	inputCollector := newPlanInputCollectorWithDraftReview(nil, []struct {
		action   string
		feedback string
		err      error
	}{{action: "accept", feedback: "", err: nil}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add health endpoint", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assert.Len(t, inputCollector.AskDraftReviewCalls(), 1)
	assert.Contains(t, inputCollector.AskDraftReviewCalls()[0].PlanContent, "# Test Plan")
	// drivers such as autopilot read these two texts
	assert.Equal(t, "Plan Draft", inputCollector.AskDraftReviewCalls()[0].Title)
	assert.Equal(t, "Review the plan draft", inputCollector.AskDraftReviewCalls()[0].Question)
}

func TestPlanCreationPhase_Run_PlanDraftReviseFlow(t *testing.T) {
	planDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Initial Plan
## Tasks
- [ ] Task 1
<<<RALPHEX:END>>>`
	revisedDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Revised Plan
## Tasks
- [ ] Task 1
- [ ] Task 2 (added per feedback)
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: planDraftSignal},
		{Output: revisedDraftSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	inputCollector := newPlanInputCollectorWithDraftReview(nil, []struct {
		action   string
		feedback string
		err      error
	}{
		{action: "revise", feedback: "please add a second task", err: nil},
		{action: "accept", feedback: "", err: nil},
	})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add health endpoint", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 3)
	assert.Len(t, inputCollector.AskDraftReviewCalls(), 2)
	assert.Contains(t, exec.RunCalls()[1].Prompt, "please add a second task")
	assert.Contains(t, exec.RunCalls()[1].Prompt, "PREVIOUS DRAFT FEEDBACK")
}

func TestPlanCreationPhase_Run_PlanDraftRejectFlow(t *testing.T) {
	planDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Test Plan
## Tasks
- [ ] Task 1
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: planDraftSignal}})
	inputCollector := newPlanInputCollectorWithDraftReview(nil, []struct {
		action   string
		feedback string
		err      error
	}{{action: "reject", feedback: "", err: nil}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add health endpoint", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.Error(t, err)
	require.ErrorIs(t, err, ErrUserRejectedPlan)
	assert.Len(t, exec.RunCalls(), 1)
	assert.Len(t, inputCollector.AskDraftReviewCalls(), 1)
}

func TestPlanCreationPhase_Run_PlanDraftAskDraftReviewError(t *testing.T) {
	planDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Test Plan
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: planDraftSignal}})
	inputCollector := newPlanInputCollectorWithDraftReview(nil, []struct {
		action   string
		feedback string
		err      error
	}{{err: errors.New("draft review error")}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "collect draft review")
}

func TestPlanCreationPhase_Run_PlanDraftMalformedSignal(t *testing.T) {
	malformedDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Test Plan
This content has no END marker`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: malformedDraftSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	phase, runner, log := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollectorWithDraftReview(nil, nil))

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "warning")
}

func TestPlanCreationPhase_Run_MalformedQuestionSignal(t *testing.T) {
	malformedQuestionSignal := `<<<RALPHEX:QUESTION>>>
{"question": "Which backend?"`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: malformedQuestionSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	phase, runner, log := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "test", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(newPlanInputCollector(nil))

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "warning")
}

func TestPlanCreationPhase_Run_PlanDraftWithQuestionThenDraft(t *testing.T) {
	questionSignal := `<<<RALPHEX:QUESTION>>>
{"question": "Which framework?", "options": ["Gin", "Chi", "Echo"]}
<<<RALPHEX:END>>>`
	planDraftSignal := `<<<RALPHEX:PLAN_DRAFT>>>
# Plan with Gin
## Tasks
- [ ] Set up Gin router
<<<RALPHEX:END>>>`
	exec := newTaskPhaseMockExecutor([]executor.Result{
		{Output: questionSignal},
		{Output: planDraftSignal},
		{Output: "plan created", Signal: status.PlanReady},
	})
	inputCollector := newPlanInputCollectorWithDraftReview([]string{"Gin"}, []struct {
		action   string
		feedback string
		err      error
	}{{action: "accept", feedback: "", err: nil}})
	phase, runner, _ := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add API endpoints", MaxIterations: 50},
		exec: exec,
	})
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 3)
	assert.Len(t, inputCollector.AskQuestionCalls(), 1)
	assert.Len(t, inputCollector.AskDraftReviewCalls(), 1)
}

func TestPlanCreationPhase_Run_TimeoutSkipsOutputParsing(t *testing.T) {
	questionSignal := "<<<RALPHEX:QUESTION>>>\n" +
		`{"question": "Which backend?", "options": ["Redis", "Memcached"]}` + "\n<<<RALPHEX:END>>>"
	exec := newTaskPhaseMockExecutor(nil)
	inputCollector := newPlanInputCollector(nil)
	phase, runner, log := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add caching", MaxIterations: 50},
		exec: exec,
	})
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{Result: executor.Result{Output: questionSignal}, TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "plan created", Signal: status.PlanReady}},
	)
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 2)
	assert.Empty(t, inputCollector.AskQuestionCalls())
	assertLine(t, log, "plan creation session timed out, retrying iteration...")
}

func TestPlanCreationPhase_Run_TimeoutPreservesRevisionFeedback(t *testing.T) {
	planDraftSignal := "<<<RALPHEX:PLAN_DRAFT>>>\n# Test Plan\n## Tasks\n- [ ] Task 1\n<<<RALPHEX:END>>>"
	exec := newTaskPhaseMockExecutor(nil)
	inputCollector := newPlanInputCollectorWithDraftReview(nil, []struct {
		action   string
		feedback string
		err      error
	}{{action: "revise", feedback: "please add error handling task", err: nil}})
	phase, runner, log := planCreationPhaseFromRunner(t, planCreationPhaseTestOpts{
		cfg:  Config{PlanDescription: "add caching", MaxIterations: 50},
		exec: exec,
	})
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{Result: executor.Result{Output: planDraftSignal}},
		ExecutionResult{Result: executor.Result{Output: "partial revision"}, TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "plan created", Signal: status.PlanReady}},
	)
	runner.SetInputCollector(inputCollector)

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 3)
	assert.Contains(t, exec.RunCalls()[1].Prompt, "please add error handling task")
	assert.Contains(t, exec.RunCalls()[2].Prompt, "please add error handling task")
	assert.Contains(t, exec.RunCalls()[2].Prompt, "PREVIOUS DRAFT FEEDBACK")
}

// planWorld is the state a restarted plan creation finds again: the record file, the branch and HEAD.
// a test builds one plan creation phase for each simulated process on the same world, and the phases
// share nothing else.
type planWorld struct {
	*roundWorld
	appCfg      *config.Config
	description string
	noStore     bool // the phases get no session store
	states      *session.PlanStateStore
	plansDir    string
	kind        PlanKind  // kind of the phases, a plan by default
	epics       EpicStore // epic store of the phases of a design world
}

func newPlanWorld(t *testing.T) *planWorld {
	t.Helper()
	return &planWorld{roundWorld: newRoundWorld(t), appCfg: testAppConfig(t), description: "add caching layer",
		states: newTestPlanStateStore(t), plansDir: t.TempDir()}
}

// planBranches is the BranchReader of a planWorld. plan creation keeps no base ref, so it must never
// ask for a merge base.
type planBranches struct {
	t *testing.T
	w *planWorld
}

func (b planBranches) CurrentBranch() (string, error) { return b.w.branch, nil }

func (b planBranches) MergeBase(string) (string, error) {
	b.t.Error("plan creation must not read a merge base")
	return "", errors.New("unexpected merge base read")
}

// phase builds the plan creation phase of one simulated process. its policy runs the executor and
// returns the executor result, a test sets phase.policy to script the timeout verdicts.
func (w *planWorld) phase(t *testing.T, exec Executor, log PlanCreationLogger, collector InputCollector) *PlanCreationPhase {
	t.Helper()
	deps := &Deps{
		Branch: planBranches{t: t, w: w}, InputCollector: collector,
		PlanState: w.states, PlanFinder: plan.NewSelector(w.plansDir, nil), Epics: w.epics,
		Git: &gitCheckerMock{HeadHashFunc: func() (string, error) { return w.head, nil }},
	}
	if !w.noStore {
		deps.Sessions = w.store
	}
	return NewPlanCreationPhase(PlanCreationPhaseOpts{
		Kind: w.kind,
		// the base ref is set on purpose: plan creation must keep none in its record
		Cfg: Config{PlanDescription: w.description, MaxIterations: 50, BaseRef: "main", AppConfig: w.appCfg},
		Log: log, Exec: exec, Policy: newScriptedTestPolicy(log), Prompts: testPrompts{}, Deps: deps,
		PhaseHolder: &status.PhaseHolder{},
	})
}

// interrupted runs a plan iteration whose session dies with an error. the record stays (id idA).
func (w *planWorld) interrupted(t *testing.T) {
	t.Helper()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Error: errors.New("signal: killed")})
	err := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil)).Run(t.Context())
	require.ErrorContains(t, err, "claude execution")
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.Equal(t, stepPlanIteration, rec.Step)
}

const planQuestionSignal = "<<<RALPHEX:QUESTION>>>\n" +
	`{"question": "Which cache backend?", "options": ["Redis", "In-memory"]}` + "\n<<<RALPHEX:END>>>"

const planDraftSignal = "<<<RALPHEX:PLAN_DRAFT>>>\n# Cache plan\n## Tasks\n- [ ] Task 1\n<<<RALPHEX:END>>>"

func assertResumedPlanSession(t *testing.T, call sessionCall, id string) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: id, Resume: true}, call.spec)
	assert.Equal(t, resumePlanPrompt, call.prompt)
}

func assertContinuedPlanSession(t *testing.T, call sessionCall, prompt string) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, call.spec)
	assert.Equal(t, prompt, call.prompt)
}

func TestPlanCreationPhase_RecordIdentity(t *testing.T) {
	w := newPlanWorld(t)
	w.interrupted(t)

	rec := w.record(t)
	assert.Equal(t, status.PhasePlan, rec.Phase)
	assert.Equal(t, stepPlanIteration, rec.Step)
	assert.Equal(t, "claude", rec.Executor)
	assert.Equal(t, session.CommandName(w.appCfg.ClaudeCommand, "claude"), rec.Command)
	assert.Equal(t, textHash([]byte(w.description)), rec.PlanHash, "the plan hash is the hash of the description")
	assert.Empty(t, rec.PlanFile, "plan creation has no plan file yet")
	assert.Equal(t, "feature", rec.Branch)
	assert.Empty(t, rec.BaseRef, "plan creation has no review range")
	assert.Empty(t, rec.BaseCommit)
	assert.Equal(t, "head-1", rec.Head)
	assert.False(t, rec.TimedOut)
}

func TestPlanCreationPhase_RestartResumesInterruptedSession(t *testing.T) {
	w := newPlanWorld(t)
	w.interrupted(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "plan written", Signal: status.PlanReady})
	require.NoError(t, w.phase(t, sessions, log, newPlanInputCollector(nil)).Run(t.Context()))

	require.Len(t, *calls, 1)
	assertResumedPlanSession(t, (*calls)[0], idA)
	assertLine(t, log, "resuming the interrupted plan session of the previous run")
	assertNoLineWith(t, log, "not resumed")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t) // PLAN_READY deletes the record
}

func TestPlanCreationPhase_RestartMismatchStartsFresh(t *testing.T) {
	changes := []struct {
		name   string
		change func(w *planWorld)
		reason string
	}{
		{name: "description changed", change: func(w *planWorld) { w.description = "add caching layer with redis" }, reason: "plan changed"},
		{name: "branch changed", change: func(w *planWorld) { w.branch = "other-branch" }, reason: "branch changed"},
		{name: "HEAD changed", change: func(w *planWorld) { w.head = "head-2" }, reason: "HEAD changed"},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t)
			w.interrupted(t)
			tc.change(w)

			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
			require.NoError(t, w.phase(t, sessions, log, newPlanInputCollector(nil)).Run(t.Context()))

			require.Len(t, *calls, 1)
			assertNewSession(t, (*calls)[0], idB, "plan prompt")
			assertLine(t, log, "previous plan session not resumed: "+tc.reason)
			assertNoLineWith(t, log, "resuming")
			assertNoSessionID(t, log, idA, idB)
			w.noRecord(t)
		})
	}
}

// a question and a draft keep the record while the user answers, and the next iteration continues that
// session. every other end of an iteration deletes the record.
func TestPlanCreationPhase_IterationEndsClearTheRecord(t *testing.T) {
	ready := executor.Result{Output: "plan written", Signal: status.PlanReady}
	tests := []struct {
		name      string
		results   []executor.Result
		action    string // reply to a draft
		continues string // prompt of the second call when it continues the session, "" for a new session
		wantAsked bool
		wantErr   string
	}{
		{name: "question", results: []executor.Result{{Output: planQuestionSignal}, ready},
			continues: planAnswerPrompt("Which cache backend?", "Redis"), wantAsked: true},
		{name: "plan draft", results: []executor.Result{{Output: planDraftSignal}, ready}, action: "accept",
			continues: planAcceptPrompt, wantAsked: true},
		{name: "rejected draft", results: []executor.Result{{Output: planDraftSignal}}, action: "reject",
			wantAsked: true, wantErr: "rejected"},
		{name: "no signal", results: []executor.Result{{Output: "still exploring"}, ready}},
		{name: "plan ready", results: []executor.Result{ready}},
		{name: "FAILED signal", results: []executor.Result{{Signal: status.Failed}}, wantErr: "FAILED signal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t)
			asked := false
			collector := &inputCollectorMock{
				AskQuestionFunc: func(context.Context, string, []string) (string, error) {
					assert.Equal(t, idA, w.record(t).SessionID, "the record stays while the user answers")
					assert.Equal(t, "Which cache backend?", readPlanState(t, w.states).Question, "saved before the user is asked")
					asked = true
					return "Redis", nil
				},
				AskDraftReviewFunc: func(context.Context, string, string) (string, string, error) {
					assert.Equal(t, idA, w.record(t).SessionID, "the record stays while the user reviews")
					assert.NotEmpty(t, readPlanState(t, w.states).Draft, "saved before the user is asked")
					asked = true
					return tc.action, "", nil
				},
			}
			sessions, calls := scriptedSessions(t, true, []string{idA, idB}, tc.results...)
			inner := sessions.RunSessionFunc
			sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
				res := inner(ctx, prompt, spec)
				assert.Equal(t, res.SessionID, w.record(t).SessionID, "the session writes its record while it runs")
				return res
			}

			err := w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context())

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantAsked, asked)
			require.Len(t, *calls, len(tc.results))
			assertNewSession(t, (*calls)[0], idA, "plan prompt")
			if len(*calls) > 1 {
				if tc.continues != "" {
					assertContinuedPlanSession(t, (*calls)[1], tc.continues)
				} else {
					assertNewSession(t, (*calls)[1], idB, "plan prompt")
				}
			}
			w.noRecord(t)
		})
	}
}

// planCollector answers a question with "Redis" and a draft with the next review reply. onAsk, when
// set, runs before each reply, so a test can change the world while the user thinks.
func planCollector(onAsk func(), reviews ...planDraftReply) *inputCollectorMock {
	idx := 0
	asked := func() {
		if onAsk != nil {
			onAsk()
		}
	}
	return &inputCollectorMock{
		AskQuestionFunc: func(context.Context, string, []string) (string, error) {
			asked()
			return "Redis", nil
		},
		AskDraftReviewFunc: func(context.Context, string, string) (string, string, error) {
			asked()
			if idx >= len(reviews) {
				return "", "", errors.New("no more mock draft responses")
			}
			idx++
			return reviews[idx-1].action, reviews[idx-1].feedback, nil
		},
	}
}

type planDraftReply struct {
	action   string
	feedback string
}

func TestPlanCreationPhase_RepliesContinueTheSameSession(t *testing.T) {
	w := newPlanWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA},
		executor.Result{Output: planQuestionSignal}, executor.Result{Output: planDraftSignal},
		executor.Result{Output: planDraftSignal}, executor.Result{Signal: status.PlanReady})
	collector := planCollector(nil, planDraftReply{action: "revise", feedback: "add a test task"},
		planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, sessions, log, collector).Run(t.Context()))

	require.Len(t, *calls, 4)
	assertNewSession(t, (*calls)[0], idA, "plan prompt")
	assertContinuedPlanSession(t, (*calls)[1], planAnswerPrompt("Which cache backend?", "Redis"))
	assertContinuedPlanSession(t, (*calls)[2], planRevisePrompt("add a test task"))
	assertContinuedPlanSession(t, (*calls)[3], planAcceptPrompt)
	assertLine(t, log, "continuing the plan session")
	assertNoLineWith(t, log, "resuming")
	assertNoLineWith(t, log, "not resumed")
	assertNoSessionID(t, log, idA)
	w.noRecord(t)
}

func TestPlanCreationPhase_ReplyStartsNewSessionWhenResumeIsNotPossible(t *testing.T) {
	const feedback = "add a test task"
	draft := executor.Result{Output: planDraftSignal}
	ready := executor.Result{Signal: status.PlanReady}
	revise := planDraftReply{action: "revise", feedback: feedback}
	assertFullPrompt := func(t *testing.T, prompt string) {
		t.Helper()
		assert.True(t, strings.HasPrefix(prompt, "plan prompt"), "full prompt, got %q", prompt)
		assert.Contains(t, prompt, "PREVIOUS DRAFT FEEDBACK")
		assert.Contains(t, prompt, feedback)
	}

	t.Run("HEAD moved while the user replied", func(t *testing.T) {
		w := newPlanWorld(t)
		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, []string{idA, idB}, draft, ready)
		collector := planCollector(func() { w.head = "head-2" }, revise)

		require.NoError(t, w.phase(t, sessions, log, collector).Run(t.Context()))

		require.Len(t, *calls, 2)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec)
		assertFullPrompt(t, (*calls)[1].prompt)
		assertLine(t, log, "previous plan session not resumed: HEAD changed")
		assertNoSessionID(t, log, idA, idB)
		w.noRecord(t)
	})

	t.Run("refused resume", func(t *testing.T) {
		w := newPlanWorld(t)
		log := newMockLogger("")
		refused := executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID"}
		sessions, calls := scriptedSessions(t, true, []string{idA, idB}, draft, refused, ready)

		require.NoError(t, w.phase(t, sessions, log, planCollector(nil, revise)).Run(t.Context()))

		require.Len(t, *calls, 3)
		assertContinuedPlanSession(t, (*calls)[1], planRevisePrompt(feedback))
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[2].spec)
		assertFullPrompt(t, (*calls)[2].prompt)
		assertLine(t, log, "previous plan session no longer exists, starting a new session")
		assertNoSessionID(t, log, idA, idB)
		w.noRecord(t)
	})

	t.Run("no session store", func(t *testing.T) {
		w := newPlanWorld(t)
		w.noStore = true
		sessions, calls := scriptedSessions(t, true, []string{idA, idB}, draft, ready)

		require.NoError(t, w.phase(t, sessions, newMockLogger(""), planCollector(nil, revise)).Run(t.Context()))

		require.Len(t, *calls, 2)
		assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[1].spec)
		assertFullPrompt(t, (*calls)[1].prompt)
	})

	t.Run("executor cannot resume", func(t *testing.T) {
		w := newPlanWorld(t)
		sessions, calls := scriptedSessions(t, false, nil)
		results := []executor.Result{draft, ready}
		var prompts []string
		sessions.RunFunc = func(_ context.Context, prompt string) executor.Result {
			prompts = append(prompts, prompt)
			return results[len(prompts)-1]
		}

		require.NoError(t, w.phase(t, sessions, newMockLogger(""), planCollector(nil, revise)).Run(t.Context()))

		assert.Empty(t, *calls)
		require.Len(t, prompts, 2)
		assertFullPrompt(t, prompts[1])
		w.noRecord(t)
	})
}

// the retry of a timed-out continuation sends the reply again. a second timeout drops the session, and
// the new session gets the full prompt with the revision feedback.
func TestPlanCreationPhase_TimedOutContinuation(t *testing.T) {
	w := newPlanWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{Output: planDraftSignal}, executor.Result{}, executor.Result{}, executor.Result{Signal: status.PlanReady})
	phase := w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "revise", feedback: "add a test task"}))
	timedOut := ExecutionResult{TimedOut: true}
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{Result: executor.Result{Output: planDraftSignal}}, timedOut, timedOut)

	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 4)
	assertContinuedPlanSession(t, (*calls)[1], planRevisePrompt("add a test task"))
	assertContinuedPlanSession(t, (*calls)[2], planRevisePrompt("add a test task"))
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[3].spec)
	assert.Contains(t, (*calls)[3].prompt, "PREVIOUS DRAFT FEEDBACK")
	w.noRecord(t)
}

// a failed input keeps the record: a restart resumes the session that asked
func TestPlanCreationPhase_InputErrorKeepsRecord(t *testing.T) {
	for name, output := range map[string]string{"question": planQuestionSignal, "draft": planDraftSignal} {
		t.Run(name, func(t *testing.T) {
			w := newPlanWorld(t)
			sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Output: output})
			collector := &inputCollectorMock{
				AskQuestionFunc: func(context.Context, string, []string) (string, error) { return "", errors.New("EOF") },
				AskDraftReviewFunc: func(context.Context, string, string) (string, string, error) {
					return "", "", errors.New("EOF")
				},
			}

			require.ErrorContains(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()), "EOF")

			assert.Equal(t, idA, w.record(t).SessionID)
		})
	}
}

func TestPlanCreationPhase_MaxIterationsAfterQuestionClearsRecord(t *testing.T) {
	w := newPlanWorld(t)
	question := executor.Result{Output: planQuestionSignal}
	sessions, calls := scriptedSessions(t, true, []string{idA}, question, question, question, question, question)
	phase := w.phase(t, sessions, newMockLogger(""), planCollector(nil))
	phase.cfg.MaxIterations = 10

	require.ErrorContains(t, phase.Run(t.Context()), "max plan iterations (5)")

	require.Len(t, *calls, 5)
	w.noRecord(t)
}

// the process dies after the user answered a QUESTION and before the next iteration. the record stays,
// so the restart resumes the session, and the answer is in the progress file that the session reads.
func TestPlanCreationPhase_DeathAfterAnswerResumesSession(t *testing.T) {
	t.Chdir(t.TempDir())
	w := newPlanWorld(t)
	newLog := func() *progress.Logger {
		log, err := progress.NewLogger(progress.Config{PlanDescription: w.description, Mode: "plan", Branch: w.branch, NoColor: true},
			progress.NewColors(w.appCfg.Colors), &status.PhaseHolder{})
		require.NoError(t, err)
		return log
	}

	// first process: the user answers, and the process stops before the next executor call
	log1 := newLog()
	w.store = session.NewStore(log1.Path())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	collector := &inputCollectorMock{AskQuestionFunc: func(context.Context, string, []string) (string, error) {
		cancel()
		return "Redis", nil
	}}
	sessions1, calls1 := scriptedSessions(t, true, []string{idA}, executor.Result{Output: planQuestionSignal})
	err := w.phase(t, sessions1, log1, collector).Run(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, *calls1, 1)
	log1.SetFailed(err)
	require.NoError(t, log1.Close())
	assert.Equal(t, idA, w.record(t).SessionID)

	// second process on the same progress file and store
	log2 := newLog()
	require.Equal(t, log1.Path(), log2.Path())
	sessions2, calls2 := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
	require.NoError(t, w.phase(t, sessions2, log2, newPlanInputCollector(nil)).Run(t.Context()))
	require.NoError(t, log2.Close())

	require.Len(t, *calls2, 1)
	assertResumedPlanSession(t, (*calls2)[0], idA)
	data, readErr := os.ReadFile(log2.Path())
	require.NoError(t, readErr)
	assert.Contains(t, string(data), "ANSWER: Redis", "the resumed session reads the answer from the progress file")
	assert.Contains(t, string(data), "resuming the interrupted plan session of the previous run")
	assert.NotContains(t, string(data), idA)
	assert.NotContains(t, string(data), idB)
	w.noRecord(t)
}

// a wrapper can exit 0 with a result after the phase context was canceled (SIGTERM). that is not an
// ended iteration: the record stays for the restart, and the output goes to no user question.
func TestPlanCreationPhase_CanceledContextKeepsRecord(t *testing.T) {
	w := newPlanWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Output: planQuestionSignal})
	inner := sessions.RunSessionFunc
	sessions.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := inner(c, prompt, spec)
		cancel() // the user aborted while the session ran, the wrapper still exits 0
		return res
	}
	collector := newPlanInputCollector(nil)

	err := w.phase(t, sessions, newMockLogger(""), collector).Run(ctx)

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, collector.AskQuestionCalls(), "a canceled iteration asks no question")
	assert.Equal(t, idA, w.record(t).SessionID, "the record stays for the restart")
}

func TestPlanCreationPhase_TimeoutRetryResumesSession(t *testing.T) {
	for _, noStore := range []bool{false, true} {
		t.Run(fmt.Sprintf("no store %v", noStore), func(t *testing.T) {
			w := newPlanWorld(t)
			w.noStore = noStore
			log := newMockLogger("")
			sessions, calls := scriptedSessions(t, true, []string{idA, idB}, executor.Result{}, executor.Result{Signal: status.PlanReady})
			phase := w.phase(t, sessions, log, newPlanInputCollector(nil))
			phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true})

			require.NoError(t, phase.Run(t.Context()))

			require.Len(t, *calls, 2)
			assertNewSession(t, (*calls)[0], idA, "plan prompt")
			assertResumedPlanSession(t, (*calls)[1], idA)
			assertLine(t, log, "plan creation session timed out, retrying iteration...")
			w.noRecord(t)
		})
	}
}

// a timed-out session is resumed once, also across a restart: the record keeps timed_out=true, so a
// second timeout drops the session and the retry starts a new one with the full prompt.
func TestPlanCreationPhase_TimeoutThenRestartResumesOnce(t *testing.T) {
	w := newPlanWorld(t)

	// first process: the session times out, and the user aborts during the sleep before the retry
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log1 := newMockLogger("")
	sessions1, _ := scriptedSessions(t, true, []string{idA}, executor.Result{})
	phase1 := w.phase(t, sessions1, log1, newPlanInputCollector(nil))
	phase1.policy = &abortingSleepPolicy{testPolicy: newScriptedTestPolicy(log1, ExecutionResult{TimedOut: true}), cancel: cancel}
	require.ErrorContains(t, phase1.Run(ctx), "interrupted")
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.True(t, rec.TimedOut)

	// second process: the resumed session times out again, so the retry starts a new session
	log2 := newMockLogger("")
	sessions2, calls := scriptedSessions(t, true, []string{idB}, executor.Result{}, executor.Result{Signal: status.PlanReady})
	phase2 := w.phase(t, sessions2, log2, newPlanInputCollector(nil))
	phase2.policy = newScriptedTestPolicy(log2, ExecutionResult{TimedOut: true})
	require.NoError(t, phase2.Run(t.Context()))

	require.Len(t, *calls, 2)
	assertResumedPlanSession(t, (*calls)[0], idA)
	assertNewSession(t, (*calls)[1], idB, "plan prompt")
	assertLine(t, log2, "resuming the interrupted plan session of the previous run")
	assertNoSessionID(t, log2, idA, idB)
	w.noRecord(t)
}

// the replacement session after a refused resume runs under its own deadline from session_timeout
func TestPlanCreationPhase_RefusedResumeRunsUnderSessionTimeout(t *testing.T) {
	w := newPlanWorld(t)
	w.appCfg.SessionTimeout = 3 * time.Minute
	w.interrupted(t)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB},
		executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID"},
		executor.Result{Signal: status.PlanReady})
	before := time.Now()
	require.NoError(t, w.phase(t, sessions, log, newPlanInputCollector(nil)).Run(t.Context()))

	require.Len(t, *calls, 2)
	assertResumedPlanSession(t, (*calls)[0], idA)
	assertNewSession(t, (*calls)[1], idB, "plan prompt")
	require.True(t, (*calls)[1].hasDeadline, "the replacement session must run under session_timeout")
	assert.WithinDuration(t, before.Add(3*time.Minute), (*calls)[1].deadline, time.Minute)
	assertLine(t, log, "previous plan session no longer exists, starting a new session")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t)
}

// the last iteration timed out and kept its round: running out of iterations must not leave its record
func TestPlanCreationPhase_MaxIterationsAfterTimeoutClearsRecord(t *testing.T) {
	w := newPlanWorld(t)
	log := newMockLogger("")
	// 5 iterations: a new session times out, its resume times out (dropped), and so on
	sessions, calls := scriptedSessions(t, true, []string{idA, idB, idC},
		executor.Result{}, executor.Result{}, executor.Result{}, executor.Result{}, executor.Result{})
	phase := w.phase(t, sessions, log, newPlanInputCollector(nil))
	phase.cfg.MaxIterations = 10
	timedOut := ExecutionResult{TimedOut: true}
	phase.policy = newScriptedTestPolicy(log, timedOut, timedOut, timedOut, timedOut, timedOut)

	require.ErrorContains(t, phase.Run(t.Context()), "max plan iterations (5)")

	require.Len(t, *calls, 5)
	assertNewSession(t, (*calls)[0], idA, "plan prompt")
	assertResumedPlanSession(t, (*calls)[1], idA)
	assertNewSession(t, (*calls)[2], idB, "plan prompt")
	assertResumedPlanSession(t, (*calls)[3], idB)
	assertNewSession(t, (*calls)[4], idC, "plan prompt")
	w.noRecord(t)
}

// writePlan writes a plan file in the plans directory, as the planner does.
func (w *planWorld) writePlan(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(w.plansDir, name)
	require.NoError(t, os.WriteFile(path, []byte("# Plan\n"), 0o600))
	return path
}

// failingCollector is a user who leaves before the reply.
func failingCollector() *inputCollectorMock {
	return &inputCollectorMock{
		AskQuestionFunc: func(context.Context, string, []string) (string, error) { return "", errors.New("EOF") },
		AskDraftReviewFunc: func(context.Context, string, string) (string, string, error) {
			return "", "", errors.New("EOF")
		},
	}
}

// leaveOpen runs a plan creation that stops while output waits for the user.
func (w *planWorld) leaveOpen(t *testing.T, output string) {
	t.Helper()
	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Output: output})
	require.ErrorContains(t, w.phase(t, sessions, newMockLogger(""), failingCollector()).Run(t.Context()), "EOF")
}

func TestPlanCreationPhase_RestartShowsSavedItem(t *testing.T) {
	tests := []struct {
		name         string
		output       string
		continuation string
	}{
		{name: "question", output: planQuestionSignal, continuation: planAnswerPrompt("Which cache backend?", "Redis")},
		{name: "draft", output: planDraftSignal, continuation: planRevisePrompt("add a test task")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t)
			w.leaveOpen(t, tc.output)

			sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
			asked := 0
			collector := planCollector(func() {
				asked++
				assert.Empty(t, *calls, "the saved item is shown with no executor call")
			}, planDraftReply{action: "revise", feedback: "add a test task"})

			require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

			assert.Equal(t, 1, asked)
			require.Len(t, *calls, 1)
			assertContinuedPlanSession(t, (*calls)[0], tc.continuation)
			st := readPlanState(t, w.states)
			assert.Empty(t, st.Question)
			assert.Empty(t, st.Draft)
		})
	}
}

// a reply to a saved question is a new turn, also after a restart: the timeout of the earlier turn
// does not count, so a timed-out reply still resumes the same session.
func TestPlanCreationPhase_RestartReplyResetsTimeout(t *testing.T) {
	w := newPlanWorld(t)
	w.leaveOpen(t, planQuestionSignal)
	rec := w.record(t)
	rec.TimedOut = true
	require.NoError(t, w.store.Write(rec))

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{}, executor.Result{Signal: status.PlanReady})
	phase := w.phase(t, sessions, log, planCollector(nil))
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true})
	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 2)
	answer := planAnswerPrompt("Which cache backend?", "Redis")
	assertContinuedPlanSession(t, (*calls)[0], answer)
	assertContinuedPlanSession(t, (*calls)[1], answer)
}

// the reply to a saved draft also reaches a session that cannot be continued, in the full prompt
func TestPlanCreationPhase_RestartReplyStartsNewSessionAfterMismatch(t *testing.T) {
	w := newPlanWorld(t)
	w.leaveOpen(t, planDraftSignal)
	w.head = "head-2"

	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
	collector := planCollector(nil, planDraftReply{action: "revise", feedback: "add a test task"})
	require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idB}, (*calls)[0].spec)
	assert.Contains(t, (*calls)[0].prompt, "PREVIOUS DRAFT FEEDBACK")
	assert.Contains(t, (*calls)[0].prompt, "add a test task")
}

func TestPlanCreationPhase_RestartRejectClearsRecordAndState(t *testing.T) {
	w := newPlanWorld(t)
	w.leaveOpen(t, planDraftSignal)

	sessions, calls := scriptedSessions(t, true, nil)
	phase := w.phase(t, sessions, newMockLogger(""), planCollector(nil, planDraftReply{action: "reject"}))
	require.ErrorIs(t, phase.Run(t.Context()), ErrUserRejectedPlan)

	assert.Empty(t, *calls)
	w.noRecord(t)
	_, ok, err := w.states.Read()
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestPlanCreationPhase_StateOfAnotherTaskIsIgnored(t *testing.T) {
	w := newPlanWorld(t)
	w.leaveOpen(t, planQuestionSignal)
	w.description = "add auth"

	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
	collector := newPlanInputCollector(nil)
	require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

	assert.Empty(t, collector.AskQuestionCalls())
	require.Len(t, *calls, 1)
	assertNewSession(t, (*calls)[0], idB, "plan prompt")
	assert.Equal(t, textHash([]byte("add auth")), readPlanState(t, w.states).TaskHash)
}

func TestPlanCreationPhase_EndsOfAnIterationUpdateTheState(t *testing.T) {
	tests := []struct {
		name       string
		result     executor.Result
		wantErr    string
		wantNoFile bool
		wantDraft  bool
		reject     bool // the user rejects the draft
	}{
		{name: "rejected draft deletes the state", result: executor.Result{Output: planDraftSignal},
			reject: true, wantErr: "rejected", wantNoFile: true},
		{name: "FAILED signal deletes the state", result: executor.Result{Signal: status.Failed}, wantErr: "FAILED signal", wantNoFile: true},
		{name: "executor error changes nothing", result: executor.Result{Error: errors.New("boom")}, wantErr: "boom"},
		{name: "input error keeps the draft", result: executor.Result{Output: planDraftSignal}, wantErr: "EOF", wantDraft: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t)
			sessions, _ := scriptedSessions(t, true, []string{idA}, tc.result)

			collector := failingCollector()
			if tc.reject {
				collector = planCollector(nil, planDraftReply{action: "reject"})
			}

			require.ErrorContains(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()), tc.wantErr)

			st, ok, err := w.states.Read()
			require.NoError(t, err)
			assert.Equal(t, !tc.wantNoFile, ok)
			assert.Equal(t, tc.wantDraft, st.Draft != "")
		})
	}
}

// the planner wrote the plan and the process died before PLAN_READY: the restarted run searches from
// the first start time, so it finds the file although this process did not write it.
func TestPlanCreationPhase_PlanWrittenBeforePlanReady(t *testing.T) {
	w := newPlanWorld(t)
	w.interrupted(t)
	path := w.writePlan(t, "cache.md")
	st := readPlanState(t, w.states)
	st.Started = time.Now().Add(-time.Hour)
	require.NoError(t, w.states.Write(st))
	written := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(path, written, written))

	sessions, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
	phase := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil))
	require.NoError(t, phase.Run(t.Context()))

	assert.Equal(t, path, phase.PlanFile())
	assert.Equal(t, "cache.md", readPlanState(t, w.states).PlanFile)
}

func TestPlanCreationPhase_WrittenPlan(t *testing.T) {
	// firstRun writes the plan and ends with PLAN_READY
	firstRun := func(t *testing.T, w *planWorld) string {
		t.Helper()
		var path string
		sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Signal: status.PlanReady})
		inner := sessions.RunSessionFunc
		sessions.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
			path = w.writePlan(t, "cache.md")
			later := time.Now().Add(time.Second) // the file system clock can run behind time.Now
			require.NoError(t, os.Chtimes(path, later, later))
			return inner(ctx, prompt, spec)
		}
		phase := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil))
		require.NoError(t, phase.Run(t.Context()))
		require.Equal(t, path, phase.PlanFile())
		return path
	}

	t.Run("restart skips creation", func(t *testing.T) {
		w := newPlanWorld(t)
		path := firstRun(t, w)

		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, nil)
		phase := w.phase(t, sessions, log, newPlanInputCollector(nil))
		require.NoError(t, phase.Run(t.Context()))

		assert.Empty(t, *calls)
		assert.Equal(t, path, phase.PlanFile())
		assertLine(t, log, "plan already written by the previous run: "+path)
	})

	t.Run("a missing saved plan runs plan creation again", func(t *testing.T) {
		w := newPlanWorld(t)
		require.NoError(t, os.Remove(firstRun(t, w)))
		old := time.Now().Add(-time.Hour)
		st := readPlanState(t, w.states)
		st.Started = old
		require.NoError(t, w.states.Write(st))

		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.PlanReady})
		phase := w.phase(t, sessions, log, newPlanInputCollector(nil))
		require.NoError(t, phase.Run(t.Context()))

		assertLine(t, log, "saved plan cache.md no longer exists, starting plan creation again")
		assert.True(t, readPlanState(t, w.states).Started.After(old), "the new plan creation has a new start time")

		require.Len(t, *calls, 1)
		assertNewSession(t, (*calls)[0], idB, "plan prompt")
		assert.Empty(t, phase.PlanFile())
		assert.Empty(t, readPlanState(t, w.states).PlanFile)
	})
}

// the user leaves again at the replayed item, so the next restart must still show it
func TestPlanCreationPhase_SecondStopAtReplayedItemKeepsIt(t *testing.T) {
	for name, output := range map[string]string{"question": planQuestionSignal, "draft": planDraftSignal} {
		t.Run(name, func(t *testing.T) {
			w := newPlanWorld(t)
			w.leaveOpen(t, output)
			before := readPlanState(t, w.states)

			sessions, calls := scriptedSessions(t, true, nil)
			err := w.phase(t, sessions, newMockLogger(""), failingCollector()).Run(t.Context())

			require.ErrorContains(t, err, "EOF")
			assert.Empty(t, *calls)
			assert.Equal(t, before, readPlanState(t, w.states))
			assert.Equal(t, idA, w.record(t).SessionID)
		})
	}
}

// PLAN_READY with no new file must not select a plan that is older than this plan creation
func TestPlanCreationPhase_OlderPlanIsNotSelected(t *testing.T) {
	w := newPlanWorld(t)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(w.writePlan(t, "other.md"), old, old))

	sessions, _ := scriptedSessions(t, true, []string{idA}, executor.Result{Signal: status.PlanReady})
	phase := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil))
	require.NoError(t, phase.Run(t.Context()))

	assert.Empty(t, phase.PlanFile())
	assert.Empty(t, readPlanState(t, w.states).PlanFile)
}

func TestPlanCreationPhase_DraftWinsOverQuestion(t *testing.T) {
	w := newPlanWorld(t)
	sessions, _ := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{Output: planQuestionSignal + "\n" + planDraftSignal}, executor.Result{Signal: status.PlanReady})
	collector := planCollector(nil, planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

	assert.Len(t, collector.AskDraftReviewCalls(), 1)
	assert.Empty(t, collector.AskQuestionCalls())
}
