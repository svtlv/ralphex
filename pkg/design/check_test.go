package design

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validEpic is the smallest epic without problems. the tests change one part of it at a time.
const validEpic = `# Epic

| | |
|---|---|
| Status | draft |

## Goal

## Non-goals

## Today

## Target architecture

## Implementation steps

~~~
1 --> 2
~~~

**Note:** story 2 needs story 1.

### Story 1 — First

**Depends on:** none
**Done when:** one

### Story 2 — Second

**Depends on:** 1
**Done when:** two

## Open questions

## Decision log
`

const (
	statusProblem = `missing the status table: add a "| | |" table under the title with a "| Status | ... |" row`
	graphProblem  = "Implementation steps has no graph: draw the step dependencies in a code block"
	noteProblem   = `Implementation steps has no **Note:** under the graph: add one "**Note:** ..." line ` +
		"that explains the graph in plain words"
	noStepsProblem = `no steps: add one "### Story <id> — <title>" section per step under Implementation steps`
)

func missing(name string) string {
	return `missing section: ` + name + ` (add a "## ` + name + `" heading)`
}

func cycle(pairs string) string {
	return "dependency cycle: " + pairs + ": remove one of these dependencies"
}

// mutate returns validEpic with each old text replaced by the new one. the old texts must exist.
func mutate(t *testing.T, oldNew ...string) string {
	t.Helper()
	text := validEpic
	for pair := range slices.Chunk(oldNew, 2) {
		require.Len(t, pair, 2)
		require.Contains(t, text, pair[0])
		text = strings.Replace(text, pair[0], pair[1], 1)
	}
	return text
}

func TestEpicCheck(t *testing.T) {
	story2 := "### Story 2 — Second\n\n**Depends on:** 1\n**Done when:** two\n"
	tests := []struct {
		name   string
		oldNew []string
		want   []string
	}{
		{name: "valid"},
		{name: "no title is no problem", oldNew: []string{"# Epic\n", ""}},
		{name: "no status table", oldNew: []string{"| Status | draft |", "| Owner | me |"}, want: []string{statusProblem}},
		{name: "status row after the first section", oldNew: []string{"| Status | draft |\n", "", "## Goal\n",
			"## Goal\n| Status | draft |\n"}, want: []string{statusProblem}},
		{name: "no goal", oldNew: []string{"## Goal\n", ""}, want: []string{missing("Goal")}},
		{name: "no non-goals", oldNew: []string{"## Non-goals\n", ""}, want: []string{missing("Non-goals")}},
		{name: "no today", oldNew: []string{"## Today\n", ""}, want: []string{missing("Today")}},
		{name: "no target architecture", oldNew: []string{"## Target architecture\n", ""},
			want: []string{missing("Target architecture")}},
		{name: "no implementation steps", oldNew: []string{"## Implementation steps\n", "## Work\n"},
			want: []string{missing("Implementation steps")}},
		{name: "no open questions", oldNew: []string{"## Open questions\n", ""}, want: []string{missing("Open questions")}},
		{name: "no decision log", oldNew: []string{"## Decision log\n", ""}, want: []string{missing("Decision log")}},
		{name: "no graph", oldNew: []string{"~~~\n1 --> 2\n~~~\n", ""}, want: []string{graphProblem}},
		{name: "graph after the section", oldNew: []string{"~~~\n1 --> 2\n~~~\n", "", "## Decision log\n",
			"## Decision log\n~~~\n~~~\n**Note:** x\n"}, want: []string{graphProblem}},
		{name: "no note", oldNew: []string{"**Note:** story 2 needs story 1.\n", ""}, want: []string{noteProblem}},
		{name: "note above the graph", oldNew: []string{"**Note:** story 2 needs story 1.\n", "", "~~~\n1 --> 2",
			"**Note:** early\n~~~\n1 --> 2"}, want: []string{noteProblem}},
		{name: "indented note", oldNew: []string{"**Note:**", " **Note:**"}, want: []string{noteProblem}},
		{name: "no stories", oldNew: []string{"### Story 1 — First\n\n**Depends on:** none\n**Done when:** one\n", "",
			story2, ""}, want: []string{noStepsProblem}},
		{name: "bad story heading", oldNew: []string{story2, story2 + "\n### Story two\n"},
			want: []string{`line 33: "### Story two" is not a step heading: write "### Story <id> — <title>" ` +
				"(id: a number with an optional letter, for example 6a)"}},
		{name: "no depends on", oldNew: []string{"**Depends on:** 1\n", ""},
			want: []string{`Story 2 has no **Depends on:** line: add "**Depends on:** none" or the ids of the steps ` +
				`it needs, for example "**Depends on:** 2, 3" (take them from the graph in Implementation steps)`}},
		{name: "unreadable depends on", oldNew: []string{"**Depends on:** 1", "**Depends on:** one"},
			want: []string{`Story 2: cannot read "one" in "**Depends on:** one": write "none" or step ids ` +
				`separated by commas, for example "2, 3"`}},
		{name: "two done when lines", oldNew: []string{"**Done when:** two", "**Done when:** two\n**Done when:** three"},
			want: []string{"Story 2 has 2 **Done when:** lines: keep one"}},
		{name: "no done when", oldNew: []string{"**Done when:** two\n", ""},
			want: []string{`Story 2 has no **Done when:** line: add one "**Done when:** <a result someone can check>" ` +
				"line to the step"}},
		{name: "duplicate id", oldNew: []string{story2, story2 + "\n" + story2},
			want: []string{"duplicate step id 2 (lines 28, 33): give each step its own id"}},
		{name: "unknown dependency", oldNew: []string{"**Depends on:** 1", "**Depends on:** 1, 7"},
			want: []string{"Story 2 depends on 7, which is not a step of this design"}},
		{name: "self cycle", oldNew: []string{"**Depends on:** 1", "**Depends on:** 2"},
			want: []string{cycle("2 needs 2")}},
		{name: "two story cycle", oldNew: []string{"**Depends on:** none", "**Depends on:** 2"},
			want: []string{cycle("1 needs 2, 2 needs 1")}},
		{name: "unclosed graph hides every heading after it", oldNew: []string{"~~~\n\n**Note:**", "\n**Note:**"},
			want: []string{missing("Open questions"), missing("Decision log"), noStepsProblem}},
		{name: "problem order", oldNew: []string{"## Goal\n", "", "**Done when:** one\n", "", story2,
			story2 + "\n### Story 2 — Again\n\n**Depends on:** 9\n**Done when:** x\n\n### Story 3 — C\n\n" +
				"**Depends on:** 3\n**Done when:** y\n"},
			want: []string{
				missing("Goal"),
				`Story 1 has no **Done when:** line: add one "**Done when:** <a result someone can check>" ` +
					"line to the step",
				"duplicate step id 2 (lines 26, 31): give each step its own id",
				"Story 2 depends on 9, which is not a step of this design",
				cycle("3 needs 3"),
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Parse([]byte(mutate(t, tt.oldNew...))).Check())
		})
	}
}

func TestEpicCheckEmptyDocument(t *testing.T) {
	want := make([]string, 0, len(requiredSections)+2)
	want = append(want, statusProblem)
	for _, s := range requiredSections {
		want = append(want, missing(s.name))
	}
	want = append(want, noStepsProblem)
	assert.Equal(t, want, Parse(nil).Check())
}

func TestEpicCheckAcceptedForms(t *testing.T) {
	tests := []struct {
		name     string
		old, new string
	}{
		{name: "bold status", old: "| Status |", new: "|**STATUS**|"},
		{name: "status with non-ascii space and long s", old: "| Status |", new: "|\u00a0\u017ftatus\u3000|"},
		{name: "status row inside a code block", old: "| Status | draft |", new: "```\n| Status | draft |\n```"},
		{name: "crlf", old: validEpic, new: strings.ReplaceAll(validEpic, "\n", "\r\n")},
		{name: "singular goal", old: "## Goal", new: "## Goal: ship it"},
		{name: "goals", old: "## Goal", new: "## GOALS"},
		{name: "numbered and bold", old: "## Goal", new: "## §1. **Goal**"},
		{name: "any heading level", old: "## Goal", new: "#### Goal"},
		{name: "nongoals", old: "## Non-goals", new: "## Nongoal"},
		{name: "non goals", old: "## Non-goals", new: "## Non goals"},
		{name: "current state", old: "## Today", new: "## Current state"},
		{name: "implementation stories", old: "## Implementation steps", new: "## 5 Implementation stories"},
		{name: "backtick graph", old: "~~~\n1 --> 2\n~~~", new: "```text\n1 --> 2\n```"},
		{name: "note inside the graph", old: "~~~\n\n**Note:** story 2 needs story 1.", new: "**Note:** inside\n~~~"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Empty(t, Parse([]byte(mutate(t, tt.old, tt.new))).Check())
		})
	}
}

func TestSectionWordBoundary(t *testing.T) {
	tests := []struct {
		heading, name string
	}{
		{heading: "## Goalsx", name: "Goal"},
		{heading: "## Goalé", name: "Goal"},
		{heading: "## Goal_1", name: "Goal"},
		{heading: "## Our goal", name: "Goal"},
		{heading: "## Todays", name: "Today"},
		{heading: "## Decision logs", name: "Decision log"},
	}
	for _, tt := range tests {
		t.Run(tt.heading, func(t *testing.T) {
			e := Parse([]byte(mutate(t, "## "+tt.name+"\n", tt.heading+"\n")))
			assert.Equal(t, []string{missing(tt.name)}, e.Check())
		})
	}
}

func TestDepGraphCycles(t *testing.T) {
	tests := []struct {
		name string
		deps []string // "id:dep,dep", in file order
		want [][]string
	}{
		{name: "none", deps: []string{"1:", "2:1", "3:1,2"}},
		{name: "self", deps: []string{"1:1"}, want: [][]string{{"1", "1"}}},
		{name: "long", deps: []string{"1:2", "2:3", "3:1"}, want: [][]string{{"1", "2", "3", "1"}}},
		{name: "tail is not part of the cycle", deps: []string{"1:2", "2:3", "3:2"},
			want: [][]string{{"2", "3", "2"}}},
		{name: "two cycles", deps: []string{"1:2", "2:1", "3:3"}, want: [][]string{{"1", "2", "1"}, {"3", "3"}}},
		{name: "every back edge gives one cycle", deps: []string{"1:2,3", "2:3,1", "3:1,2"},
			want: [][]string{{"1", "2", "3", "1"}, {"2", "3", "2"}, {"1", "2", "1"}}},
		{name: "only the first story of an id counts", deps: []string{"1:", "1:1"}},
		{name: "unknown ids are ignored", deps: []string{"1:9"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stories []Story
			for _, d := range tt.deps {
				id, deps, _ := strings.Cut(d, ":")
				stories = append(stories, Story{ID: id, DependsOn: strings.FieldsFunc(deps, func(r rune) bool { return r == ',' })})
			}
			assert.Equal(t, tt.want, newDepGraph(stories).cycles())
		})
	}
}

func TestEpicCheckRepositoryEpic(t *testing.T) {
	data, err := os.ReadFile("../../docs/designs/completed/20261203-persistent-session-resume.md")
	require.NoError(t, err)
	e := Parse(data)
	assert.NotEmpty(t, e.Stories)
	assert.Empty(t, e.Check())
}
