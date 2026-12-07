package phase

import (
	"fmt"

	"github.com/svtlv/ralphex/pkg/design"
	"github.com/svtlv/ralphex/pkg/session"
)

// PlanKind selects what a PlanCreationPhase produces.
type PlanKind int

const (
	// KindPlan creates an implementation plan, which the planner session writes.
	KindPlan PlanKind = iota
	// KindDesign creates a design epic, which ralphex writes from the accepted draft.
	KindDesign
)

// maxDesignSendBacks is how many times the check problems of a design draft go back to the session
// before the user sees a draft that still has problems.
const maxDesignSendBacks = 2

// creationKind holds what differs between a plan creation and a design creation. both ask questions,
// show drafts, continue one session and restart in the same way.
type creationKind struct {
	design bool // ralphex writes the accepted draft itself, and PLAN_READY means nothing

	noun    string // "plan" or "design": the word for the creation in log lines and errors
	product string // "plan" or "epic": the word for the file that the creation makes

	title    string // header of a draft in the terminal
	question string // question of the draft menu
	accepted string // log line after the user accepted a draft
	step     string // step key of the session record
	resume   string // prompt for an interrupted session

	// prompt returns the full prompt of a new session, with the revision that it must apply
	prompt func(reply planUserReply, pending *session.PlanRevision) string
	// continuation returns the prompt for the session that goes on, "" to send the resume prompt
	continuation func(reply planUserReply, pending *session.PlanRevision) string
	answer       func(question, answer string) string // continuation of the reply to a question
	find         func(name string) string             // path of the written file with this base name, "" when none
	check        func(draft string) []string          // problems of a draft, nil when a draft has no check
}

// newCreationKind returns the settings of kind. the deps are late bound, so only the functions of the
// result read their fields.
func newCreationKind(kind PlanKind, prompts PlanCreationPrompts, deps *Deps) creationKind {
	if kind == KindDesign {
		return designCreationKind(prompts, deps)
	}
	return planCreationKind(prompts, deps)
}

func planCreationKind(prompts PlanCreationPrompts, deps *Deps) creationKind {
	return creationKind{
		noun: "plan", product: "plan",
		title: "Plan Draft", question: "Review the plan draft",
		accepted: "draft accepted, continuing to write plan file...",
		step:     stepPlanIteration, resume: resumePlanPrompt,
		prompt: func(reply planUserReply, _ *session.PlanRevision) string {
			prompt := prompts.PlanPrompt()
			if reply.feedback != "" {
				prompt = fmt.Sprintf("%s\n\n---\nPREVIOUS DRAFT FEEDBACK:\nUser requested revisions with this feedback:\n%s\n\nPlease revise the plan accordingly and present a new PLAN_DRAFT.", prompt, reply.feedback)
			}
			return prompt
		},
		continuation: func(reply planUserReply, _ *session.PlanRevision) string { return reply.continuation },
		answer:       planAnswerPrompt,
		find: func(name string) string {
			if deps.PlanFinder == nil {
				return ""
			}
			return deps.PlanFinder.Find(name)
		},
	}
}

func designCreationKind(prompts PlanCreationPrompts, deps *Deps) creationKind {
	return creationKind{
		design: true,
		noun:   "design", product: "epic",
		title: "Design Draft", question: "Review the design draft",
		accepted: "draft accepted, writing the epic...",
		step:     stepDesignIteration, resume: resumeDesignPrompt,
		prompt: func(_ planUserReply, pending *session.PlanRevision) string {
			if pending == nil {
				return prompts.DesignPrompt()
			}
			return prompts.DesignPrompt() + designRevisionBlock(pending)
		},
		continuation: func(reply planUserReply, pending *session.PlanRevision) string {
			return designContinuation(reply.continuation, pending)
		},
		answer: designAnswer,
		find:   func(name string) string { return deps.Epics.Find(name) },
		check:  func(draft string) []string { return design.Parse([]byte(draft)).Check() },
	}
}
