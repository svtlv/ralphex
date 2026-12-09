package phase

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
)

func newTestPlanStateStore(t *testing.T) *session.PlanStateStore {
	t.Helper()
	return session.NewPlanStateStore(filepath.Join(t.TempDir(), "progress-plan.txt"))
}

func readPlanState(t *testing.T, store *session.PlanStateStore) session.PlanState {
	t.Helper()
	st, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok, "the plan state file must exist")
	return st
}

func TestLoadPlanState(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name      string
		saved     string // description of the saved state, "" for no file
		wantSaved bool   // the saved state is used
	}{
		{name: "no file starts a new state"},
		{name: "same task", saved: "add cache", wantSaved: true},
		{name: "another task is ignored and replaced", saved: "add auth"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPlanStateStore(t)
			if tc.saved != "" {
				require.NoError(t, store.Write(session.PlanState{TaskHash: textHash([]byte(tc.saved)), Started: started, Draft: "# draft"}))
			}
			before := time.Now()

			log := newMockLogger("")
			s := loadPlanState(store, log, "plan", "add cache")

			logged := make([]string, 0, len(log.PrintCalls()))
			for _, c := range log.PrintCalls() {
				logged = append(logged, fmt.Sprintf(c.Format, c.Args...))
			}
			if tc.saved != "" && !tc.wantSaved {
				// the prompts ignore the draft decisions before this text
				assert.Contains(t, strings.Join(logged, "\n"), "starting plan creation again")
			} else {
				assert.Empty(t, logged)
			}

			item, open := s.openItem()
			st := readPlanState(t, store)
			assert.Equal(t, textHash([]byte("add cache")), st.TaskHash)
			if tc.wantSaved {
				require.True(t, open)
				assert.Equal(t, "# draft", item.draft)
				assert.True(t, started.Equal(st.Started), "the first start time stays")
				return
			}
			assert.False(t, open)
			assert.Empty(t, st.Draft)
			assert.False(t, st.Started.Before(before), "a new state starts now")
		})
	}
}

func TestPlanState_Transitions(t *testing.T) {
	store := newTestPlanStateStore(t)
	s := loadPlanState(store, newMockLogger(""), "plan", "add cache")
	started := readPlanState(t, store).Started

	s.setOpenItem(planOpenItem{question: &QuestionPayload{Question: "which?", Options: []string{"a", "b"}}})
	st := readPlanState(t, store)
	assert.Equal(t, "which?", st.Question)
	assert.Equal(t, []string{"a", "b"}, st.Options)
	item, ok := loadPlanState(store, newMockLogger(""), "plan", "add cache").openItem()
	require.True(t, ok)
	assert.Equal(t, &QuestionPayload{Question: "which?", Options: []string{"a", "b"}}, item.question)

	s.setOpenItem(planOpenItem{draft: "# draft"})
	st = readPlanState(t, store)
	assert.Equal(t, "# draft", st.Draft)
	assert.Empty(t, st.Question)
	assert.Empty(t, st.Options)

	s.closeOpenItem()
	st = readPlanState(t, store)
	assert.Empty(t, st.Draft)
	assert.True(t, started.Equal(st.Started))

	s.setPlanFile("x.md")
	assert.Equal(t, "x.md", readPlanState(t, store).PlanFile)

	s.clear()
	_, ok, err := store.Read()
	require.NoError(t, err)
	assert.False(t, ok)
}

// a pending revision stays until a draft reaches the user, the file is written or the creation starts again
func TestPlanState_Revision(t *testing.T) {
	rev := &session.PlanRevision{Draft: "# old", Feedback: "shorter", SendBacks: 1}
	tests := []struct {
		name     string
		change   func(s *planState)
		wantKept bool
	}{
		{name: "a question keeps it", wantKept: true, change: func(s *planState) {
			s.setOpenItem(planOpenItem{question: &QuestionPayload{Question: "which?", Options: []string{"a"}}})
		}},
		{name: "the reply to a question keeps it", wantKept: true, change: func(s *planState) { s.closeOpenItem() }},
		{name: "a draft ends it", change: func(s *planState) { s.setOpenItem(planOpenItem{draft: "# new"}) }},
		{name: "a written file ends it", change: func(s *planState) { s.setPlanFile("x.md") }},
		{name: "a new start ends it", change: func(s *planState) { s.reset() }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPlanStateStore(t)
			s := loadPlanState(store, newMockLogger(""), "plan", "add cache")
			s.setOpenItem(planOpenItem{draft: "# old"})

			s.revise(rev)

			st := readPlanState(t, store)
			assert.Equal(t, rev, st.Revision)
			assert.Empty(t, st.Draft, "the revised draft is no open item")
			_, open := s.openItem()
			assert.False(t, open)

			tc.change(s)

			st = readPlanState(t, store)
			if tc.wantKept {
				assert.Equal(t, rev, st.Revision)
				return
			}
			assert.Nil(t, st.Revision)
		})
	}
}

func TestPlanState_NilStoreKeepsMemoryOnly(t *testing.T) {
	log := newMockLogger("")
	s := loadPlanState(nil, log, "plan", "add cache")

	s.setOpenItem(planOpenItem{draft: "# draft"})
	item, ok := s.openItem()
	require.True(t, ok)
	assert.Equal(t, "# draft", item.draft)
	assert.False(t, s.data.Started.IsZero())
	s.clear()
	assert.Empty(t, log.PrintCalls())
}

func TestPlanState_StoreFailuresOnlyWarn(t *testing.T) {
	fail := errors.New("disk full")
	store := &mocks.PlanStateStoreMock{
		ReadFunc:  func() (session.PlanState, bool, error) { return session.PlanState{}, false, fail },
		WriteFunc: func(session.PlanState) error { return fail },
		ClearFunc: func() error { return fail },
	}
	log := newMockLogger("")

	s := loadPlanState(store, log, "plan", "add cache")
	s.setOpenItem(planOpenItem{draft: "# draft"})
	s.clear()

	assertLine(t, log, "warning: saved plan state not used: disk full")
	assertLine(t, log, "warning: could not save the plan state: disk full")
	assertLine(t, log, "warning: could not delete the plan state: disk full")
}
