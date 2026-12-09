package design

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBrief_Golden(t *testing.T) {
	data, err := os.ReadFile("testdata/epic.md")
	require.NoError(t, err)
	want, err := os.ReadFile("testdata/story-2-brief.txt")
	require.NoError(t, err)

	epic := Parse(data)
	assert.Empty(t, epic.Check(), "the fixture must be a valid epic")

	brief, ok := epic.Brief("2", "docs/designs/epic.md")
	require.True(t, ok)
	assert.Equal(t, strings.TrimRight(string(want), "\r\n"), brief)
}

func TestBrief(t *testing.T) {
	const head = `Story 1 — T, one story of the epic e.md: read its section "### Story 1" and the parts of the epic it names.`
	const scopeCut = " ... (the rest is in the epic)"
	tests := []struct {
		name, doc, id, want string
	}{
		{name: "no scope, dependencies, done when or questions",
			doc: "### Story 1 — T", id: "1", want: head + " Depends on: none."},
		{name: "none as dependency", id: "1",
			doc:  "### Story 1 — T\n**Depends on:** none\n**Done when:** a  works...",
			want: head + " Depends on: none. Done when: a works."},
		{name: "unreadable dependencies count as none", id: "1",
			doc: "### Story 1 — T\n**Depends on:** later", want: head + " Depends on: none."},
		{name: "two dependencies", id: "1",
			doc: "### Story 1 — T\n**Depends on:** 2 and 3", want: head + " Depends on: 2, 3 (merged before this story starts)."},
		{name: "scope at the limit stays whole", id: "1",
			doc:  "### Story 1 — T\n" + strings.Repeat("é", briefScopeLimit),
			want: head + " Scope: " + strings.Repeat("é", briefScopeLimit) + " Depends on: none."},
		{name: "long scope is cut by runes", id: "1",
			doc:  "### Story 1 — T\n" + strings.Repeat("é", briefScopeLimit+1),
			want: head + " Scope: " + strings.Repeat("é", briefScopeLimit) + scopeCut + " Depends on: none."},
		{name: "no space before the cut mark", id: "1",
			doc:  "### Story 1 — T\n" + strings.Repeat("x", briefScopeLimit-1) + " tail",
			want: head + " Scope: " + strings.Repeat("x", briefScopeLimit-1) + scopeCut + " Depends on: none."},
		{name: "id ignores case and the step keyword stays", id: "6A",
			doc:  "### Step 6a — T",
			want: `Step 6a — T, one story of the epic e.md: read its section "### Step 6a" and the parts of the epic it names. Depends on: none.`},
		{name: "the result is one line", id: "1",
			doc:  "### Story 1 — T\nfirst\r\nsecond\rthird\n## Open questions\n| Q\u2028Q | Story |\n|-|-|\n| a\vb | 1 |",
			want: head + " Scope: first second third Depends on: none. Open questions assigned to this story (settle each one in the plan and record the answer): (1) Q Q: a b; Story: 1."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			brief, ok := Parse([]byte(tt.doc)).Brief(tt.id, "e.md")
			require.True(t, ok)
			assert.Equal(t, tt.want, brief)
		})
	}
}

func TestBrief_UnknownID(t *testing.T) {
	brief, ok := Parse([]byte("### Story 1 — T")).Brief("2", "e.md")
	assert.False(t, ok)
	assert.Empty(t, brief)
}

func TestOpenQuestions(t *testing.T) {
	const section = "## Open questions\n"
	tests := []struct {
		name, doc, id string
		want          []string
	}{
		{name: "no section", doc: "| Q | Story |\n|-|-|\n| a | 1 |", id: "1"},
		{name: "no table", doc: section + "Story 1 has a question.", id: "1"},
		{name: "table without a delimiter row", doc: section + "| Q | Story |\n| a | 1 |\n| b | 1 |", id: "1"},
		{name: "table after the section", doc: section + "## Decision log\n| Q | Story |\n|-|-|\n| a | 1 |", id: "1"},
		{name: "table under a subsection", doc: section + "### Later\n| Q | Story |\n|-|-|\n| a | 1 |", id: "1",
			want: []string{"Q: a; Story: 1"}},
		{name: "table in a code block", doc: section + "```\n| Q | Story |\n|-|-|\n| a | 1 |\n```", id: "1"},
		{name: "story column with several ids", id: "6b",
			doc:  section + "| Q | Step |\n|-|-|\n| a | 1 / 6B |\n| b | 6 |\n| c | 16b |\n| d | 6b2 |",
			want: []string{"Q: a; Step: 1 / 6B"}},
		{name: "story column ignores mentions in other cells", id: "1",
			doc: section + "| Q | Story |\n|-|-|\n| as in story 1 | 2 |"},
		{name: "row without the story cell", id: "1", doc: section + "| Q | Story |\n|-|-|\n| story 1 |"},
		{name: "no story column", id: "1",
			doc:  section + "| Q | Notes |\n|-|-|\n| a | Story 1 |\n| b | STEP 1. |\n| c | 1 |\n| d | story 12 |\n| e | substep 1 |\n| story 1x | |",
			want: []string{"Q: a; Notes: Story 1", "Q: b; Notes: STEP 1."}},
		{name: "a header word that only starts with story is no story column", id: "1",
			doc: section + "| Q | Storyboard |\n|-|-|\n| a | 1 |"},
		{name: "escaped pipes stay in the cell", id: "1",
			doc:  section + "| Q | Story |\n|-|-|\n| a \\| b\\|| 1 |",
			want: []string{"Q: a | b|; Story: 1"}},
		{name: "empty cells, empty header and extra cells", id: "1",
			doc:  section + "| | Q | Story |\n|-|-|-|\n| x | | 1 | extra |",
			want: []string{"column 1: x; Story: 1"}},
		{name: "repeated header keeps its place and takes the last value", id: "1",
			doc:  section + "| Q | Story | Q |\n|-|-|-|\n| a | 1 | b |",
			want: []string{"Q: b; Story: 1"}},
		{name: "rows of two tables in file order", id: "1",
			doc:  section + "|Q|Story|\n|:-|-:|\n|a|1|\n\n|Q|Story|\n|---|---|\n|b|1|",
			want: []string{"Q: a; Story: 1", "Q: b; Story: 1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, openQuestions(splitLines(tt.doc), tt.id))
		})
	}
}

func TestSplitRow(t *testing.T) {
	tests := []struct {
		name, line string
		want       []string
	}{
		{name: "outer pipes", line: "  | a | b |  ", want: []string{"a", "b"}},
		{name: "no outer pipes", line: "a | b", want: []string{"a", "b"}},
		{name: "only a pipe", line: "|", want: []string{""}},
		{name: "empty cells", line: "|||", want: []string{"", ""}},
		{name: "escaped pipe at the end", line: `| a \|`, want: []string{"a |"}},
		{name: "escaped pipe at the start", line: `\| a`, want: []string{"| a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, splitRow(tt.line))
		})
	}
}
