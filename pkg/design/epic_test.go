package design

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// story returns a story section with both fields, for tests of one other aspect.
func story(heading string) string {
	return heading + "\n**Depends on:** none\n**Done when:** it works\n"
}

func TestParse(t *testing.T) {
	data := "# My epic ##\n\n## 6. Implementation stories\n\n" +
		"### Story 1 — First\n**Depends on:** none\n\n- do a thing\n- do more\n- **Done when:** a test shows it\n\n" +
		"### Step 6A – Second ###\n- **Depends on**: 1\n\nText.\n\n#### Detail\nmore\n**Done when**: it works\n\n" +
		"## 7. Open questions\nnot in a story\n"

	e := Parse([]byte(data))

	assert.Equal(t, "My epic", e.Title)
	assert.Empty(t, e.storyProblems)
	assert.Equal(t, []Story{
		{ID: "1", Keyword: "Story", Title: "First", Line: 5, DoneWhen: "a test shows it",
			Scope: "- do a thing\n- do more"},
		{ID: "6a", Keyword: "Step", Title: "Second", Line: 12, DependsOn: []string{"1"}, DoneWhen: "it works",
			Scope: "Text.\n\n#### Detail\nmore"},
	}, e.Stories)
}

func TestParseTitle(t *testing.T) {
	tests := []struct{ name, data, want string }{
		{name: "no heading", data: "text\n## Sub"},
		{name: "first level 1 heading", data: "## Sub\n# One\n# Two", want: "One"},
		{name: "fenced heading is skipped", data: "```\n# code\n```\n# Real", want: "Real"},
		{name: "closing marks removed", data: "# A #", want: "A"},
		{name: "non-ascii space after the mark", data: "#\u00a0A\u00a0", want: "A"},
		{name: "bom hides the heading", data: "\ufeff# A"},
		{name: "empty title of the first heading wins", data: "# \n# B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Parse([]byte(tt.data)).Title)
		})
	}
}

func TestParseStoryHeadings(t *testing.T) {
	tests := []struct {
		name, heading     string
		keyword, id, text string // expected story, empty id for no story
		problem           bool   // expected near-miss problem
	}{
		{name: "em dash", heading: "### Story 1 — T", keyword: "Story", id: "1", text: "T"},
		{name: "en dash", heading: "### Story 2 – T", keyword: "Story", id: "2", text: "T"},
		{name: "hyphen", heading: "### Step 3 - T", keyword: "Step", id: "3", text: "T"},
		{name: "no spaces around the dash", heading: "### Story 4a-T x", keyword: "Story", id: "4a", text: "T x"},
		{name: "closing marks", heading: "### Story 5 — T ###  ", keyword: "Story", id: "5", text: "T"},
		{name: "non-ascii spaces", heading: "###\u00a0Story\u20035\v—\x1cT\u00a0", keyword: "Story", id: "5", text: "T"},
		{name: "non-ascii digit", heading: "### Story \u0663 — T", keyword: "Story", id: "\u0663", text: "T"},
		{name: "lone carriage return", heading: "### Story 1 — T\r", keyword: "Story", id: "1", text: "T"},
		{name: "lower case keyword", heading: "### story 1 — T", problem: true},
		{name: "no dash", heading: "### Story 1: T", problem: true},
		{name: "no title", heading: "### Story 1 —", problem: true},
		{name: "no id", heading: "### Step one — T", problem: true},
		{name: "two letters", heading: "### Story 1ab — T", problem: true},
		{name: "bare keyword", heading: "### Step", problem: true},
		{name: "long s folds to s", heading: "### \u017ftory 1 — T", problem: true},
		{name: "plural is no near miss", heading: "### Stories"},
		{name: "word that starts with step", heading: "### Stepwise plan"},
		{name: "non-ascii letter continues the word", heading: "### Stepé"},
		{name: "level 2", heading: "## Story 1 — T"},
		{name: "level 4", heading: "#### Story 1 — T"},
		{name: "indented", heading: " ### Story 1 — T"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := Parse([]byte(story(tt.heading)))
			switch {
			case tt.id != "":
				require.Len(t, e.Stories, 1)
				assert.Equal(t, tt.keyword, e.Stories[0].Keyword)
				assert.Equal(t, tt.id, e.Stories[0].ID)
				assert.Equal(t, tt.text, e.Stories[0].Title)
				assert.Empty(t, e.storyProblems)
			case tt.problem:
				assert.Empty(t, e.Stories)
				require.Len(t, e.storyProblems, 1)
				assert.Contains(t, e.storyProblems[0], "line 1: ")
				assert.Contains(t, e.storyProblems[0], "is not a step heading")
			default:
				assert.Empty(t, e.Stories)
				assert.Empty(t, e.storyProblems)
			}
		})
	}
}

func TestParseNearMissProblemText(t *testing.T) {
	e := Parse([]byte("x\n###  Story " + strings.Repeat("é", 100) + "  "))
	require.Len(t, e.storyProblems, 1)
	want := `line 2: "###  Story ` + strings.Repeat("é", 69) + `" is not a step heading: ` +
		`write "### Story <id> — <title>" (id: a number with an optional letter, for example 6a)`
	assert.Equal(t, want, e.storyProblems[0])
}

func TestParseStorySectionEnds(t *testing.T) {
	for _, next := range []string{"# Top", "## Next", "### Notes", "###\u00a0Notes"} {
		t.Run(next, func(t *testing.T) {
			e := Parse([]byte(story("### Story 1 — T") + "\nkept\n" + next + "\n**Depends on:** 9\ndropped"))
			require.Len(t, e.Stories, 1)
			assert.Equal(t, "kept", e.Stories[0].Scope)
			assert.Empty(t, e.Stories[0].DependsOn)
			assert.Empty(t, e.storyProblems)
		})
	}
}

func TestParseFences(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		stories []string // ids
	}{
		{name: "heading in a backtick block", body: "```\n### Story 9 — X\n```", stories: []string{"1"}},
		{name: "heading in a tilde block", body: "~~~\n### Story 9 — X\n~~~", stories: []string{"1"}},
		{name: "other character does not close", body: "```\n~~~\n### Story 9 — X\n```", stories: []string{"1"}},
		{name: "shorter run does not close", body: "````\n```\n### Story 9 — X\n````", stories: []string{"1"}},
		{name: "closer with an info string", body: "```\n```go\n### Story 9 — X", stories: []string{"1", "9"}},
		{name: "longer closer", body: "```\n`````\n### Story 9 — X", stories: []string{"1", "9"}},
		{name: "three spaces still open", body: "   ```\n### Story 9 — X", stories: []string{"1"}},
		{name: "four spaces open nothing", body: "    ```\n### Story 9 — X", stories: []string{"1", "9"}},
		{name: "unclosed block runs to the end", body: "```\n### Story 9 — X", stories: []string{"1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := Parse([]byte(story("### Story 1 — T") + tt.body))
			ids := make([]string, 0, len(e.Stories))
			for _, s := range e.Stories {
				ids = append(ids, s.ID)
			}
			assert.Equal(t, tt.stories, ids)
		})
	}
}

func TestParseFencedFieldsStayInScope(t *testing.T) {
	data := "### Story 1 — T\n**Depends on:** none\n**Done when:** real\n```\n**Done when:** code\n```\nafter"
	e := Parse([]byte(data))
	require.Len(t, e.Stories, 1)
	assert.Equal(t, "real", e.Stories[0].DoneWhen)
	assert.Equal(t, "```\n**Done when:** code\n```\nafter", e.Stories[0].Scope)
	assert.Empty(t, e.storyProblems)
}

func TestParseDoneWhenContinuation(t *testing.T) {
	tests := []struct{ name, body, doneWhen, scope string }{
		{name: "plain lines continue", body: "**Done when:** a\n  b  \nc", doneWhen: "a b c"},
		{name: "value on the next line", body: "**Done when:**\nb", doneWhen: "b"},
		{name: "blank line ends", body: "**Done when:** a\n\nb", doneWhen: "a", scope: "b"},
		{name: "list item ends", body: "**Done when:** a\n- b\nc", doneWhen: "a", scope: "- b\nc"},
		{name: "numbered item ends", body: "**Done when:** a\n2) b", doneWhen: "a", scope: "2) b"},
		{name: "heading ends", body: "**Done when:** a\n #### b", doneWhen: "a", scope: " #### b"},
		{name: "bold ends", body: "**Done when:** a\n**Note:** b", doneWhen: "a", scope: "**Note:** b"},
		{name: "table ends", body: "**Done when:** a\n | b |", doneWhen: "a", scope: " | b |"},
		{name: "no space after the number mark is text", body: "**Done when:** a\n2.5 times", doneWhen: "a 2.5 times"},
		{name: "list marker and colon outside bold", body: "  * **done WHEN** : a", doneWhen: "a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := Parse([]byte("### Story 1 — T\n**Depends on:** none\n" + tt.body))
			require.Len(t, e.Stories, 1)
			assert.Equal(t, tt.doneWhen, e.Stories[0].DoneWhen)
			assert.Equal(t, tt.scope, e.Stories[0].Scope)
			assert.Empty(t, e.storyProblems)
		})
	}
}

func TestParseDependsOnHasNoContinuation(t *testing.T) {
	e := Parse([]byte("### Story 1 — T\n**Done when:** a\n**Depends on:** 2\nb"))
	require.Len(t, e.Stories, 1)
	assert.Equal(t, "a", e.Stories[0].DoneWhen)
	assert.Equal(t, []string{"2"}, e.Stories[0].DependsOn)
	assert.Equal(t, "b", e.Stories[0].Scope)
	assert.Empty(t, e.storyProblems)
}

func TestParseFieldProblems(t *testing.T) {
	noDepends := `Story 1 has no **Depends on:** line: add "**Depends on:** none" or the ids of the steps it ` +
		`needs, for example "**Depends on:** 2, 3" (take them from the graph in Implementation steps)`
	noDoneWhen := `Story 1 has no **Done when:** line: add one "**Done when:** <a result someone can check>" ` +
		`line to the step`
	tests := []struct {
		name, body string
		want       []string
	}{
		{name: "both missing", want: []string{noDepends, noDoneWhen}},
		{name: "empty values", body: "**Depends on:**\n**Done when:**", want: []string{noDepends, noDoneWhen}},
		{name: "unreadable dependency", body: "**Depends on:** the parser\n**Done when:** x", want: []string{
			`Story 1: cannot read "the parser" in "**Depends on:** the parser": write "none" or step ids ` +
				`separated by commas, for example "2, 3"`}},
		{name: "only a comment is unreadable", body: "**Depends on:** (later)\n**Done when:** x", want: []string{
			`Story 1: cannot read "" in "**Depends on:** (later)": write "none" or step ids separated by ` +
				`commas, for example "2, 3"`}},
		{name: "repeated lines in the order of their first line",
			body: "**Done when:** x\n**Depends on:** none\n**Depends on:** none\n**Done when:** y\n**Done when:** z",
			want: []string{
				"Story 1 has 3 **Done when:** lines: keep one",
				"Story 1 has 2 **Depends on:** lines: keep one",
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Parse([]byte("### Story 1 — T\n"+tt.body)).storyProblems)
		})
	}
}

func TestParseProblemOrder(t *testing.T) {
	e := Parse([]byte("### Story 1 — T\n### Story x\n" + story("### Story 2 — T")))
	require.Len(t, e.storyProblems, 3, "heading problems come first, then the field problems per story")
	assert.Contains(t, e.storyProblems[0], "line 2:")
	assert.Contains(t, e.storyProblems[1], "Story 1 has no **Depends on:**")
	assert.Contains(t, e.storyProblems[2], "Story 1 has no **Done when:**")
}

func TestParseDependsOn(t *testing.T) {
	tests := []struct {
		raw  string
		want []string
		bad  string
		fail bool
	}{
		{raw: "none"},
		{raw: "None."},
		{raw: "nothing"},
		{raw: "N/A"},
		{raw: "-"},
		{raw: "—"},
		{raw: "–"},
		{raw: "`none` (it ships alone)"},
		{raw: "1", want: []string{"1"}},
		{raw: "1, 2", want: []string{"1", "2"}},
		{raw: "1; 2 & 3 and 4.", want: []string{"1", "2", "3", "4"}},
		{raw: "1 AND 2", want: []string{"1", "2"}},
		{raw: "Story 1, step 6A", want: []string{"1", "6a"}},
		{raw: "STORY\u00a02", want: []string{"2"}},
		{raw: "\u017ftep 2", want: []string{"2"}},
		{raw: "`1` (the parser), `2`", want: []string{"1", "2"}},
		{raw: "1, 1, Step 1", want: []string{"1"}},
		{raw: ",1,,2,", want: []string{"1", "2"}},
		{raw: "\u0663", want: []string{"\u0663"}},
		{raw: "2\u0130", want: []string{"2i\u0307"}},
		{raw: "2\u0131", want: []string{"2\u0131"}},
		{raw: "2\u212a", want: []string{"2k"}},
		{raw: "1 and2", fail: true, bad: "1 and2"},
		{raw: "1andé", fail: true, bad: "1andé"},
		{raw: "1, the parser", fail: true, bad: "the parser"},
		{raw: "Story1", fail: true, bad: "Story1"},
		{raw: "1 2", fail: true, bad: "1 2"},
		{raw: ",", fail: true, bad: ","},
		{raw: "and", fail: true, bad: "and"},
		{raw: "()", fail: true},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			ids, bad, ok := parseDeps(tt.raw)
			assert.Equal(t, !tt.fail, ok)
			assert.Equal(t, tt.bad, bad)
			assert.Equal(t, tt.want, ids)
		})
	}
}

func TestParseCRLFAndInvalidUTF8(t *testing.T) {
	data := "# E\r\n### Story 1 — T\xff\r\n**Depends on:** none\r\n\r\none\r\ntwo\r\n**Done when:** x\r\n"
	e := Parse([]byte(data))
	assert.Equal(t, "E", e.Title)
	assert.Empty(t, e.storyProblems)
	require.Len(t, e.Stories, 1)
	assert.Equal(t, "T\ufffd", e.Stories[0].Title)
	assert.Equal(t, "one\ntwo", e.Stories[0].Scope)
	assert.Equal(t, "x", e.Stories[0].DoneWhen)
}

func TestEpicStory(t *testing.T) {
	e := Parse([]byte(story("### Story 6a — First") + story("### Story 6A — Second")))
	got, ok := e.Story("6A")
	require.True(t, ok)
	assert.Equal(t, "First", got.Title, "the first story of an id wins")

	_, ok = e.Story("7")
	assert.False(t, ok)
}

func TestEpicFirstStory(t *testing.T) {
	needs := func(id, deps string) string {
		return "### Story " + id + " — T\n**Depends on:** " + deps + "\n**Done when:** it works\n"
	}
	tests := []struct {
		name, data string
		want       string // id of the expected story, empty for none
	}{
		{name: "first story", data: needs("1", "none") + needs("2", "1"), want: "1"},
		{name: "later story needs nothing", data: needs("1", "2") + needs("2", "none"), want: "2"},
		{name: "first of two free stories", data: needs("3", "none") + needs("1", "none"), want: "3"},
		{name: "each story needs another", data: needs("1", "2") + needs("2", "1")},
		{name: "no story", data: "# Epic\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Parse([]byte(tt.data)).FirstStory()
			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, got.ID)
		})
	}
}

func TestHeadings(t *testing.T) {
	lines := []string{"# A", "text", "```", "## code", "```", "### B ##", "## ", "####### seven"}
	assert.Equal(t, []heading{{index: 0, level: 1, title: "A"}, {index: 5, level: 3, title: "B"}}, headings(lines))
}

func TestPlainTitle(t *testing.T) {
	tests := []struct{ in, want string }{
		{in: "Goal", want: "goal"},
		{in: "1. Goal", want: "goal"},
		{in: "11.2 Open Questions", want: "open questions"},
		{in: "§3 Today", want: "today"},
		{in: "§ 3. Today", want: "today"},
		{in: "**6.** Implementation stories", want: "implementation stories"},
		{in: "2024 plan", want: "plan"},
		{in: "3rd goal", want: "3rd goal"},
		{in: "\u0661.\u00a0Goal", want: "goal"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, plainTitle(tt.in))
		})
	}
}
