package phase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/design"
	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

// validDesign is the smallest epic that the check accepts.
const validDesign = `# Cache design

| | |
|---|---|
| Status | Not started. |

## 1. Goal

Faster reads.

### Non-goals

- A distributed cache.

## 2. Today

Each read goes to the store.

## 3. Target architecture

A cache in front of the store.

## 4. Implementation stories

` + "```\n1 ──▶ 2\n```" + `
**Note:** story 2 needs story 1.

### Story 1 — Add the cache
**Depends on:** none
- **Done when:** a second read does not reach the store

### Story 2 — Expire entries
**Depends on:** 1
- **Done when:** an old entry is read again

## 5. Open questions

| # | Story | Question | Proposed default |
|---|---|---|---|

## 6. Decision log

| Decision | Alternatives considered | Why | Decided by |
|---|---|---|---|`

// invalidDesign has one problem, designProblem.
var invalidDesign = strings.Replace(validDesign, "## 6. Decision log", "## 6. Notes", 1)

const designProblem = `missing section: Decision log (add a "## Decision log" heading)`

// designOutput is a session output that presents draft.
func designOutput(draft string) executor.Result {
	return executor.Result{Output: "<<<RALPHEX:PLAN_DRAFT>>>\n" + draft + "\n<<<RALPHEX:END>>>"}
}

// designWorld is a planWorld whose phases create a design and write it to epicsDir.
type designWorld struct {
	*planWorld
	epicsDir string
}

func newDesignWorld(t *testing.T) *designWorld {
	t.Helper()
	w := &designWorld{planWorld: newPlanWorld(t), epicsDir: filepath.Join(t.TempDir(), "docs", "designs")}
	w.kind, w.epics = KindDesign, design.NewStore(w.epicsDir)
	return w
}

// epic returns the path and the content of the only epic.
func (w *designWorld) epic(t *testing.T) (path, content string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(w.epicsDir, "*.md"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	return files[0], string(data)
}

func (w *designWorld) noEpic(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(w.epicsDir, "*.md"))
	require.NoError(t, err)
	assert.Empty(t, files)
}

// stopAfter runs a design creation whose session returns results and then dies, with the given
// replies to its drafts. the run leaves its state and record behind.
func (w *designWorld) stopAfter(t *testing.T, reviews []planDraftReply, results ...executor.Result) {
	t.Helper()
	results = append(results, executor.Result{Error: errors.New("signal: killed")})
	sessions, calls := scriptedSessions(t, true, []string{idA}, results...)
	err := w.phase(t, sessions, newMockLogger(""), planCollector(nil, reviews...)).Run(t.Context())
	require.ErrorContains(t, err, "claude execution")
	require.Len(t, *calls, len(results))
}

func assertDesignContinuation(t *testing.T, call sessionCall, answer string, rev *session.PlanRevision) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, call.spec)
	assert.Equal(t, designContinuation(answer, rev), call.prompt)
}

func TestDesignCreation_QuestionDraftAccept(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	revised := strings.Replace(validDesign, "Faster reads.", "Fast reads.", 1)
	sessions, calls := scriptedSessions(t, true, []string{idA},
		executor.Result{Output: planQuestionSignal}, designOutput(validDesign), designOutput(revised))
	collector := planCollector(nil, planDraftReply{action: "revise", feedback: "shorter goal"},
		planDraftReply{action: "accept"})
	phase := w.phase(t, sessions, log, collector)

	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 3, "no session runs after the accept")
	assertNewSession(t, (*calls)[0], idA, "design prompt")
	assertDesignContinuation(t, (*calls)[1], designAnswer("Which cache backend?", "Redis"), nil)
	assertDesignContinuation(t, (*calls)[2], "", &session.PlanRevision{Draft: validDesign, Feedback: "shorter goal"})
	assert.Contains(t, (*calls)[2].prompt, "shorter goal")
	assert.NotContains(t, (*calls)[2].prompt, "problems")

	require.Len(t, collector.AskDraftReviewCalls(), 2)
	assert.Equal(t, "Design Draft", collector.AskDraftReviewCalls()[0].Title)
	assert.Equal(t, "Review the design draft", collector.AskDraftReviewCalls()[0].Question)

	path, content := w.epic(t)
	assert.Equal(t, revised+"\n", content)
	assert.Empty(t, design.Parse([]byte(content)).Check())
	assert.Equal(t, path, phase.PlanFile())
	st := readPlanState(t, w.states)
	assert.Equal(t, filepath.Base(path), st.PlanFile)
	assert.Empty(t, st.Draft)
	assert.Nil(t, st.Revision)
	w.noRecord(t)
	assertLine(t, log, "design request: add caching layer")
	assertLine(t, log, "design draft ready for review")
	assertLine(t, log, "design epic written: "+path)
	assertNoLineWith(t, log, "check problems")
	assertNoSessionID(t, log, idA)
}

func TestDesignCreation_RecordIdentity(t *testing.T) {
	w := newDesignWorld(t)
	w.stopAfter(t, nil)

	rec := w.record(t)
	assert.Equal(t, stepDesignIteration, rec.Step)
	assert.Equal(t, status.PhasePlan, rec.Phase)
	assert.Equal(t, textHash([]byte(w.description)), rec.PlanHash)
	assert.Empty(t, rec.BaseRef)

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, nil, designOutput(validDesign))
	require.NoError(t, w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"})).Run(t.Context()))
	require.Len(t, *calls, 1)
	assert.Equal(t, executor.SessionSpec{ID: idA, Resume: true}, (*calls)[0].spec)
	assert.Equal(t, resumeDesignPrompt, (*calls)[0].prompt)
	w.noRecord(t)
}

func TestDesignCreation_ProblemsGoBackTwoTimes(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA},
		designOutput(invalidDesign), designOutput(invalidDesign), designOutput(invalidDesign))
	collector := planCollector(func() {
		st := readPlanState(t, w.states)
		assert.Equal(t, invalidDesign, st.Draft, "the draft that the user sees is the open item")
		assert.Nil(t, st.Revision)
		assertLine(t, log, "design draft still has check problems:")
	}, planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, sessions, log, collector).Run(t.Context()))

	require.Len(t, *calls, 3)
	for i, sent := range []int{1, 2} {
		assertDesignContinuation(t, (*calls)[i+1], "",
			&session.PlanRevision{Draft: invalidDesign, Problems: []string{designProblem}, SendBacks: sent})
		assert.Contains(t, (*calls)[i+1].prompt, designProblem)
	}
	assert.Len(t, collector.AskDraftReviewCalls(), 1)
	assertLine(t, log, "design draft has check problems, sending them back to the session (1 of 2)")
	assertLine(t, log, "design draft has check problems, sending them back to the session (2 of 2)")
	assertLine(t, log, "- "+designProblem)
	_, content := w.epic(t) // the user can accept a draft with problems
	assert.Equal(t, invalidDesign+"\n", content)
}

// each draft that the user sees has its own two send-backs, and a revision of a draft with problems
// gives the problems to the session with the feedback
func TestDesignCreation_RevisionStartsNewSendBacks(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	bad := designOutput(invalidDesign)
	sessions, calls := scriptedSessions(t, true, []string{idA}, bad, bad, bad, bad, bad, designOutput(validDesign))
	collector := planCollector(nil, planDraftReply{action: "revise", feedback: "add a log"},
		planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, sessions, log, collector).Run(t.Context()))

	require.Len(t, *calls, 6)
	assertDesignContinuation(t, (*calls)[3], "",
		&session.PlanRevision{Draft: invalidDesign, Feedback: "add a log", Problems: []string{designProblem}})
	assertDesignContinuation(t, (*calls)[4], "",
		&session.PlanRevision{Draft: invalidDesign, Feedback: "add a log", Problems: []string{designProblem}, SendBacks: 1})
	assert.Len(t, collector.AskDraftReviewCalls(), 2)
}

func TestDesignCreation_LastIterationSendsNothingBack(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	quiet := executor.Result{Output: "still reading"}
	sessions, calls := scriptedSessions(t, true, []string{idA, idA, idA, idA, idA},
		quiet, quiet, quiet, quiet, designOutput(invalidDesign))
	collector := planCollector(nil, planDraftReply{action: "accept"})
	phase := w.phase(t, sessions, log, collector)
	phase.cfg.MaxIterations = 0 // the minimum of 5 iterations

	require.NoError(t, phase.Run(t.Context()))

	assert.Len(t, *calls, 5)
	assert.Len(t, collector.AskDraftReviewCalls(), 1)
	assertNoLineWith(t, log, "sending them back")
	w.epic(t)
}

// PLAN_READY has no meaning for a design: only an accepted draft ends it
func TestDesignCreation_IgnoresPlanReady(t *testing.T) {
	w := newDesignWorld(t)
	sessions, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{Signal: status.PlanReady}, designOutput(validDesign))
	collector := planCollector(nil, planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

	require.Len(t, *calls, 2)
	assertNewSession(t, (*calls)[1], idB, "design prompt")
	w.epic(t)
}

// the pending revision stays through a question, a timeout and an output with no signal
func TestDesignCreation_RevisionStaysUntilADraftReachesTheUser(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB}, make([]executor.Result, 5)...)
	collector := planCollector(nil, planDraftReply{action: "accept"})
	phase := w.phase(t, sessions, log, collector)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{Result: designOutput(invalidDesign)},
		ExecutionResult{Result: executor.Result{Output: planQuestionSignal}},
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "no signal"}},
		ExecutionResult{Result: designOutput(validDesign)})

	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 5)
	rev := &session.PlanRevision{Draft: invalidDesign, Problems: []string{designProblem}, SendBacks: 1}
	assertDesignContinuation(t, (*calls)[1], "", rev)
	answer := designAnswer("Which cache backend?", "Redis")
	assertDesignContinuation(t, (*calls)[2], answer, rev)
	assertDesignContinuation(t, (*calls)[3], answer, rev) // the retry of the timed-out turn
	assertNewSession(t, (*calls)[4], idB, "design prompt"+designRevisionBlock(rev))
}

// a run stops between a failed check and the next draft: the restart gives the problems to the session
func TestDesignCreation_RestartSendsPendingRevision(t *testing.T) {
	problems := &session.PlanRevision{Draft: invalidDesign, Problems: []string{designProblem}, SendBacks: 1}
	both := &session.PlanRevision{Draft: invalidDesign, Feedback: "shorter goal", Problems: []string{designProblem}, SendBacks: 1}
	tests := []struct {
		name    string
		reviews []planDraftReply
		results []executor.Result
		want    *session.PlanRevision
	}{
		{name: "failed check", results: []executor.Result{designOutput(invalidDesign)}, want: problems},
		{name: "revised draft fails the check", reviews: []planDraftReply{{action: "revise", feedback: "shorter goal"}},
			results: []executor.Result{designOutput(validDesign), designOutput(invalidDesign)}, want: both},
	}
	for _, tc := range tests {
		for _, newSession := range []bool{false, true} {
			name := tc.name + ", resumed session"
			if newSession {
				name = tc.name + ", new session"
			}
			t.Run(name, func(t *testing.T) {
				w := newDesignWorld(t)
				w.stopAfter(t, tc.reviews, tc.results...)
				st := readPlanState(t, w.states)
				require.Equal(t, tc.want, st.Revision)
				require.Empty(t, st.Draft, "the draft of a pending revision is not an open item")
				if newSession {
					w.head = "head-2"
				}

				sessions, calls := scriptedSessions(t, true, []string{idB}, designOutput(validDesign))
				collector := planCollector(func() { assert.Len(t, *calls, 1, "the draft of the revision is not shown") },
					planDraftReply{action: "accept"})
				require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

				require.Len(t, *calls, 1)
				if !newSession {
					assertDesignContinuation(t, (*calls)[0], "", tc.want)
					return
				}
				assertNewSession(t, (*calls)[0], idB, "design prompt"+designRevisionBlock(tc.want))
				assert.Contains(t, (*calls)[0].prompt, designProblem)
				assert.Contains(t, (*calls)[0].prompt, invalidDesign)
				assert.Contains(t, (*calls)[0].prompt, tc.want.Feedback)
			})
		}
	}
}

// a pending revision that a restart sends again is no new reply: a session that timed out before the
// restart gets no second resume, so one more timeout starts a new session.
func TestDesignCreation_RestartWithPendingRevisionKeepsTimeout(t *testing.T) {
	w := newDesignWorld(t)
	w.stopAfter(t, nil, designOutput(invalidDesign))
	pending := readPlanState(t, w.states).Revision
	require.NotNil(t, pending)
	rec := w.record(t)
	rec.TimedOut = true
	require.NoError(t, w.store.Write(rec))

	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idB}, executor.Result{}, designOutput(validDesign))
	phase := w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"}))
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true})
	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 2)
	assertDesignContinuation(t, (*calls)[0], "", pending)
	assertNewSession(t, (*calls)[1], idB, "design prompt"+designRevisionBlock(pending))
}

// a send-back is a new turn: a timeout of the turn before does not count against it.
func TestDesignCreation_SendBackResetsTimeout(t *testing.T) {
	w := newDesignWorld(t)
	log := newMockLogger("")
	sessions, calls := scriptedSessions(t, true, []string{idA, idB},
		executor.Result{}, designOutput(invalidDesign), executor.Result{}, designOutput(validDesign))
	phase := w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"}))
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true},
		ExecutionResult{Result: designOutput(invalidDesign)}, ExecutionResult{TimedOut: true})
	require.NoError(t, phase.Run(t.Context()))

	require.Len(t, *calls, 4)
	pending := &session.PlanRevision{Draft: invalidDesign, Problems: []string{designProblem}, SendBacks: 1}
	assertDesignContinuation(t, (*calls)[2], "", pending)
	assertDesignContinuation(t, (*calls)[3], "", pending)
}

func TestDesignCreation_RestartShowsOpenItemWithoutASession(t *testing.T) {
	t.Run("question", func(t *testing.T) {
		w := newDesignWorld(t)
		w.leaveOpen(t, planQuestionSignal)

		sessions, calls := scriptedSessions(t, true, nil, designOutput(validDesign))
		asked := 0
		collector := planCollector(func() {
			asked++
			if asked == 1 {
				assert.Empty(t, *calls, "the saved question is shown with no executor call")
			}
		}, planDraftReply{action: "accept"})
		require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

		require.Len(t, *calls, 1)
		assertDesignContinuation(t, (*calls)[0], designAnswer("Which cache backend?", "Redis"), nil)
	})

	t.Run("draft with problems", func(t *testing.T) {
		w := newDesignWorld(t)
		bad := designOutput(invalidDesign)
		sessions, _ := scriptedSessions(t, true, []string{idA}, bad, bad, bad)
		require.ErrorContains(t, w.phase(t, sessions, newMockLogger(""), failingCollector()).Run(t.Context()), "EOF")

		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, nil)
		collector := planCollector(func() {
			assertLine(t, log, "design draft still has check problems:")
			assertLine(t, log, "- "+designProblem)
		}, planDraftReply{action: "accept"})
		phase := w.phase(t, sessions, log, collector)
		require.NoError(t, phase.Run(t.Context()))

		assert.Empty(t, *calls, "an accepted saved draft needs no session")
		assert.Len(t, collector.AskDraftReviewCalls(), 1)
		path, _ := w.epic(t)
		assert.Equal(t, path, phase.PlanFile())
		w.noRecord(t)
	})

	t.Run("revision of a saved draft", func(t *testing.T) {
		w := newDesignWorld(t)
		w.leaveOpen(t, designOutput(validDesign).Output)

		sessions, calls := scriptedSessions(t, true, nil, designOutput(validDesign))
		collector := planCollector(nil, planDraftReply{action: "revise", feedback: "shorter goal"},
			planDraftReply{action: "accept"})
		require.NoError(t, w.phase(t, sessions, newMockLogger(""), collector).Run(t.Context()))

		require.Len(t, *calls, 1)
		assertDesignContinuation(t, (*calls)[0], "", &session.PlanRevision{Draft: validDesign, Feedback: "shorter goal"})
	})
}

func TestDesignCreation_WrittenEpic(t *testing.T) {
	// firstRun accepts the draft of one session
	firstRun := func(t *testing.T, w *designWorld) string {
		t.Helper()
		sessions, _ := scriptedSessions(t, true, []string{idA}, designOutput(validDesign))
		phase := w.phase(t, sessions, newMockLogger(""), planCollector(nil, planDraftReply{action: "accept"}))
		require.NoError(t, phase.Run(t.Context()))
		return phase.PlanFile()
	}

	t.Run("restart ends at once", func(t *testing.T) {
		w := newDesignWorld(t)
		path := firstRun(t, w)

		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, nil)
		collector := newPlanInputCollector(nil)
		phase := w.phase(t, sessions, log, collector)
		require.NoError(t, phase.Run(t.Context()))

		assert.Empty(t, *calls)
		assert.Empty(t, collector.AskDraftReviewCalls())
		assert.Equal(t, path, phase.PlanFile())
		assertLine(t, log, "epic already written by the previous run: "+path)
	})

	t.Run("a missing saved epic starts the design again", func(t *testing.T) {
		w := newDesignWorld(t)
		path := firstRun(t, w)
		require.NoError(t, os.Remove(path))

		log := newMockLogger("")
		sessions, calls := scriptedSessions(t, true, []string{idB}, designOutput(validDesign))
		phase := w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"}))
		require.NoError(t, phase.Run(t.Context()))

		assertLine(t, log, "saved epic "+filepath.Base(path)+" no longer exists, starting design creation again")
		require.Len(t, *calls, 1)
		assertNewSession(t, (*calls)[0], idB, "design prompt")
		w.epic(t)
	})
}

// a failed write keeps the draft and the record, so a restart shows the draft again
func TestDesignCreation_WriteFailure(t *testing.T) {
	w := newDesignWorld(t)
	store := w.epics
	failing := &mocks.EpicStoreMock{WriteFunc: func(string) (string, error) { return "", errors.New("disk full") }}
	w.epics = failing
	sessions, _ := scriptedSessions(t, true, []string{idA}, designOutput(validDesign))
	phase := w.phase(t, sessions, newMockLogger(""), planCollector(nil, planDraftReply{action: "accept"}))

	require.ErrorContains(t, phase.Run(t.Context()), "save the accepted design: disk full")

	assert.Empty(t, phase.PlanFile())
	assert.Equal(t, validDesign, readPlanState(t, w.states).Draft)
	assert.Equal(t, idA, w.record(t).SessionID)

	// the saved draft fails the same way, then a repaired folder takes it
	replay := w.phase(t, sessions, newMockLogger(""), planCollector(nil, planDraftReply{action: "accept"}))
	require.ErrorContains(t, replay.Run(t.Context()), "disk full")
	assert.Equal(t, validDesign, readPlanState(t, w.states).Draft)
	assert.Len(t, failing.WriteCalls(), 2)

	w.epics = store
	sessions, calls := scriptedSessions(t, true, nil)
	require.NoError(t, w.phase(t, sessions, newMockLogger(""), planCollector(nil, planDraftReply{action: "accept"})).Run(t.Context()))
	assert.Empty(t, *calls)
	w.epic(t)
	w.noRecord(t)
}

func TestDesignCreation_Reject(t *testing.T) {
	for _, replayed := range []bool{false, true} {
		name := "new draft"
		if replayed {
			name = "saved draft"
		}
		t.Run(name, func(t *testing.T) {
			w := newDesignWorld(t)
			log := newMockLogger("")
			results := []executor.Result{designOutput(validDesign)}
			if replayed {
				w.leaveOpen(t, results[0].Output)
				results = nil
			}
			sessions, calls := scriptedSessions(t, true, []string{idA}, results...)

			err := w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "reject"})).Run(t.Context())

			require.ErrorIs(t, err, ErrUserRejectedPlan)
			assert.Len(t, *calls, len(results))
			assertLine(t, log, "design rejected by user")
			w.noEpic(t)
			w.noRecord(t)
			_, ok, readErr := w.states.Read()
			require.NoError(t, readErr)
			assert.False(t, ok)
		})
	}
}

func TestDesignCreation_Errors(t *testing.T) {
	tests := []struct {
		name    string
		change  func(w *designWorld, phase *PlanCreationPhase)
		result  executor.Result
		wantErr string
	}{
		{name: "no description", change: func(_ *designWorld, p *PlanCreationPhase) { p.cfg.PlanDescription = "" },
			wantErr: "design description required for design mode"},
		{name: "no input collector", change: func(_ *designWorld, p *PlanCreationPhase) { p.deps.InputCollector = nil },
			wantErr: "input collector required for design mode"},
		{name: "no epic store", change: func(_ *designWorld, p *PlanCreationPhase) { p.deps.Epics = nil },
			wantErr: "epic store required for design mode"},
		{name: "FAILED signal", result: executor.Result{Signal: status.Failed},
			wantErr: "design creation failed (FAILED signal received)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesignWorld(t)
			sessions, _ := scriptedSessions(t, true, []string{idA}, tc.result)
			phase := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil))
			if tc.change != nil {
				tc.change(w, phase)
			}
			require.EqualError(t, phase.Run(t.Context()), tc.wantErr)
		})
	}

	t.Run("max iterations", func(t *testing.T) {
		w := newDesignWorld(t)
		quiet := executor.Result{}
		sessions, _ := scriptedSessions(t, true, []string{idA, idA, idA, idA, idA}, quiet, quiet, quiet, quiet, quiet)
		phase := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil))
		phase.cfg.MaxIterations = 0
		require.EqualError(t, phase.Run(t.Context()), "max design iterations (5) reached without completion")
	})

	t.Run("canceled context", func(t *testing.T) {
		w := newDesignWorld(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		sessions, _ := scriptedSessions(t, true, nil)
		err := w.phase(t, sessions, newMockLogger(""), newPlanInputCollector(nil)).Run(ctx)
		require.ErrorIs(t, err, context.Canceled)
		assert.ErrorContains(t, err, "design creation")
	})
}

// each session line of a design run says "design", and the record keeps the plan phase
func TestDesignCreation_SessionLogLines(t *testing.T) {
	restarts := []struct {
		name   string
		change func(w *designWorld)
		want   string
	}{
		{name: "resume", change: func(*designWorld) {}, want: "resuming the interrupted design session of the previous run"},
		{name: "description changed", change: func(w *designWorld) { w.description = "add a queue" },
			want: "previous design session not resumed: design changed"},
		{name: "branch changed", change: func(w *designWorld) { w.branch = "other-branch" },
			want: "previous design session not resumed: branch changed"},
	}
	for _, tc := range restarts {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesignWorld(t)
			w.stopAfter(t, nil)
			require.Equal(t, status.PhasePlan, w.record(t).Phase)
			tc.change(w)

			log := newMockLogger("")
			sessions, _ := scriptedSessions(t, true, []string{idB}, designOutput(validDesign))
			require.NoError(t, w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"})).Run(t.Context()))

			assertLine(t, log, tc.want)
			assertNoLineWith(t, log, "plan session")
		})
	}

	t.Run("reply to a session that no longer exists", func(t *testing.T) {
		w := newDesignWorld(t)
		log := newMockLogger("")
		refused := executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID"}
		sessions, _ := scriptedSessions(t, true, []string{idA, idB},
			executor.Result{Output: planQuestionSignal}, refused, designOutput(validDesign))

		require.NoError(t, w.phase(t, sessions, log, planCollector(nil, planDraftReply{action: "accept"})).Run(t.Context()))

		assertLine(t, log, "continuing the design session")
		assertLine(t, log, "previous design session no longer exists, starting a new session")
		assertNoLineWith(t, log, "plan session")
	})
}

// without a session record, each reply starts a new session that gets the whole pending revision
func TestDesignCreation_ExecutorThatCannotResume(t *testing.T) {
	w := newDesignWorld(t)
	var prompts []string
	outputs := []executor.Result{designOutput(validDesign), designOutput(validDesign)}
	exec := &fakeExecutor{run: func(_ context.Context, prompt string) executor.Result {
		prompts = append(prompts, prompt)
		return outputs[len(prompts)-1]
	}}
	collector := planCollector(nil, planDraftReply{action: "revise", feedback: "shorter goal"},
		planDraftReply{action: "accept"})

	require.NoError(t, w.phase(t, exec, newMockLogger(""), collector).Run(t.Context()))

	require.Len(t, prompts, 2)
	assert.Equal(t, "design prompt", prompts[0])
	assert.Equal(t, "design prompt"+designRevisionBlock(&session.PlanRevision{Draft: validDesign, Feedback: "shorter goal"}), prompts[1])
}

func TestDesignContinuation(t *testing.T) {
	rev := &session.PlanRevision{Draft: "# draft", Feedback: "more detail", Problems: []string{"first", "second"}}
	answer := designAnswer("which?", "this one")

	assert.Empty(t, designContinuation("", nil), "a resume then sends the resume prompt")

	got := designContinuation(answer, rev)
	// a restart sends this prompt in place of the resume prompt, so it also names the progress file
	for _, want := range []string{"which?", "this one", "more detail", "- first\n- second", "PLAN_DRAFT", "progress file",
		resumeCompletionRules} {
		assert.Contains(t, got, want)
	}
	assert.NotContains(t, got, "# draft", "a session that goes on has the draft")
	assert.NotContains(t, got, "<<<RALPHEX:")

	block := designRevisionBlock(rev)
	assert.Contains(t, block, "# draft")
	assert.Contains(t, block, "more detail")
	assert.Contains(t, block, "- second")

	assert.NotContains(t, designContinuation(answer, nil), "PLAN_DRAFT")
	assert.NotContains(t, designRevision(&session.PlanRevision{Feedback: "x"}), "found these problems")
	assert.NotContains(t, designRevision(&session.PlanRevision{Problems: []string{"x"}}), "The user asked")
}
