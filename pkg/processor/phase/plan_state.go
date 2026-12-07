package phase

import (
	"time"

	"github.com/svtlv/ralphex/pkg/session"
)

// planState is the plan state of one plan creation, mirrored to the store. it keeps what a restarted
// run must show the user again: the open question, the open draft or the written plan, and for a
// design the revision that no draft has applied yet. persistence is best effort, so a failure only
// warns and the state stays in memory.
type planState struct {
	store PlanStateStore // nil keeps the state in memory only
	log   Logger
	data  session.PlanState
}

// loadPlanState returns the saved state of the plan creation with this description. when there is none,
// or the saved one belongs to another description, it starts a new state and saves it at once: a run
// that dies after the planner wrote the plan needs the first start time to find that file. noun is the
// word for the creation, "plan" or "design".
func loadPlanState(store PlanStateStore, log Logger, noun, description string) *planState {
	s := &planState{store: store, log: log, data: session.PlanState{TaskHash: textHash([]byte(description))}}
	if store != nil {
		saved, ok, err := store.Read()
		switch {
		case err != nil:
			log.Print("warning: saved plan state not used: %v", err)
		case ok && saved.TaskHash == s.data.TaskHash:
			s.data = saved
			return s
		case ok:
			// make_plan.txt and make_design.txt read this line: a progress file that was kept can hold
			// the draft decisions of the other task text, for example of a story that was edited
			log.Print("saved %s state belongs to another task text, starting %s creation again", noun, noun)
		}
	}
	s.reset()
	return s
}

// openItem returns the question or draft that still waits for the user.
func (s *planState) openItem() (item planOpenItem, ok bool) {
	switch {
	case s.data.Draft != "":
		return planOpenItem{draft: s.data.Draft}, true
	case s.data.Question != "":
		return planOpenItem{question: &QuestionPayload{Question: s.data.Question, Options: s.data.Options}}, true
	}
	return planOpenItem{}, false
}

// setOpenItem saves the question or draft that ralphex is about to show the user. a draft that
// reaches the user ends the pending revision, a question keeps it.
func (s *planState) setOpenItem(item planOpenItem) {
	s.empty()
	if item.question != nil {
		s.data.Question, s.data.Options = item.question.Question, item.question.Options
	} else {
		s.data.Draft, s.data.Revision = item.draft, nil
	}
	s.save()
}

// closeOpenItem removes the question or draft after the user replied.
func (s *planState) closeOpenItem() {
	s.empty()
	s.save()
}

// revise replaces the open item with a revision that the next draft must apply, in one write.
func (s *planState) revise(rev *session.PlanRevision) {
	s.empty()
	s.data.Revision = rev
	s.save()
}

// setPlanFile saves the base name of the plan file or epic that was written.
func (s *planState) setPlanFile(name string) {
	s.empty()
	s.data.PlanFile, s.data.Revision = name, nil
	s.save()
}

// reset starts the plan creation again: nothing is open or pending and the start time is now.
func (s *planState) reset() {
	s.empty()
	s.data.Started, s.data.Revision = time.Now(), nil
	s.save()
}

// clear deletes the saved state, for a plan creation that ended with no plan.
func (s *planState) clear() {
	if s.store == nil {
		return
	}
	if err := s.store.Clear(); err != nil {
		s.log.Print("warning: could not delete the plan state: %v", err)
	}
}

// empty removes the open item and the plan file, at most one of which is set.
func (s *planState) empty() {
	s.data.Question, s.data.Options, s.data.Draft, s.data.PlanFile = "", nil, "", ""
}

func (s *planState) save() {
	if s.store == nil {
		return
	}
	if err := s.store.Write(s.data); err != nil {
		s.log.Print("warning: could not save the plan state: %v", err)
	}
}
