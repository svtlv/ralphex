// Package design reads epic documents: the stories of a design and their fields.
// the format and the parsing rules are those of the autopilot design check, so a file that
// ralphex accepts is also ready for autopilot.
package design

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Dir is the folder of the epics, relative to the repository root.
const Dir = "docs/designs"

// Story is one story section of an epic.
type Story struct {
	ID        string   // lower case, a number with an optional letter, for example "6a"
	Keyword   string   // "Story" or "Step", as the heading has it
	Title     string   // heading text after the dash
	Line      int      // line number of the heading, from 1
	DependsOn []string // ids of the needed stories; empty for "none", a missing line or an unreadable one
	DoneWhen  string   // empty when the line is missing
	Scope     string   // the rest of the story section
}

// Epic is a parsed epic document. Check returns its problems.
type Epic struct {
	Title   string  // text of the first level 1 heading, empty when there is none
	Stories []Story // in file order, duplicate ids included

	lines         []string // the document, one entry per line
	storyProblems []string // problems of the story headings and fields
}

// Story returns the first story with the given id, ignoring case.
func (e *Epic) Story(id string) (Story, bool) {
	want := lower(id)
	i := slices.IndexFunc(e.Stories, func(s Story) bool { return s.ID == want })
	if i < 0 {
		return Story{}, false
	}
	return e.Stories[i], true
}

// FirstStory returns the first story in the file that depends on nothing. ok is false when each
// story needs another one. a story with a missing or unreadable Depends on line also counts, so use
// the result only for an epic that Check accepts.
func (e *Epic) FirstStory() (Story, bool) {
	i := slices.IndexFunc(e.Stories, func(s Story) bool { return len(s.DependsOn) == 0 })
	if i < 0 {
		return Story{}, false
	}
	return e.Stories[i], true
}

// Parse reads the title and the stories of an epic. it never fails: what it cannot read is
// reported by Epic.Check.
func Parse(data []byte) *Epic {
	lines := splitLines(decode(data))
	stories, problems := parseStories(lines)
	return &Epic{Title: titleOf(lines), Stories: stories, lines: lines, storyProblems: problems}
}

var (
	// fencePattern matches a code-fence line. unlike the plan parser, an indent of more than 3 spaces
	// is no fence and a closer can have an info string, as in the autopilot driver.
	fencePattern = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	// headingPattern captures the level and the title of a heading, without closing "#" marks.
	headingPattern = regexp.MustCompile(`^(#{1,6})` + ws + `+(.*?)` + ws + `*#*` + ws + `*$`)
	titlePattern   = regexp.MustCompile(`^#` + ws)
	// storyBreakPattern matches a heading of level 1 to 3, which ends the story section before it.
	storyBreakPattern = regexp.MustCompile(`^#{1,3}` + ws)
	// storyPattern matches "### Story 3 — Title" or "### Step 6a — Title" with an em dash,
	// an en dash or a hyphen.
	storyPattern = regexp.MustCompile(`^###` + ws + `+(Story|Step)` + ws + `+(\p{Nd}+[A-Za-z]?)` + ws +
		`*[\x{2014}\x{2013}-]` + ws + `*(` + nonWS + `.*?)` + ws + `*#*` + ws + `*$`)
	// nearStoryPattern needs a word boundary after the match, see isNearStory.
	nearStoryPattern = regexp.MustCompile(`(?i)^###` + ws + `+(?:story|step)`)
	fieldPattern     = regexp.MustCompile(`(?i)^` + ws + `*(?:[-*+]` + ws + `+)?\*\*(depends on|done when)` +
		`(?::\*\*|\*\*` + ws + `*:)` + ws + `*(.*?)` + ws + `*$`)
	listItemPattern  = regexp.MustCompile(`^` + ws + `*(?:[-*+]|\p{Nd}+[.)])` + ws + `+`)
	numberingPattern = regexp.MustCompile(`^(?:§` + ws + `*)?\p{Nd}+(?:\.\p{Nd}+)*\.?` + ws + `+`)
	parensPattern    = regexp.MustCompile(`\([^)]*\)`)
	// depPattern matches one dependency. Python's case-insensitive [a-z] also matches U+0130 and U+0131.
	depPattern = regexp.MustCompile(`(?i)^(?:(?:story|step)` + ws + `+)?(\p{Nd}+[a-z\x{130}\x{131}]?)$`)
)

// noneDeps are the Depends on values that mean no dependency.
var noneDeps = []string{"none", "nothing", "n/a", "-", "—", "–"}

// field names of a story section, in lower case.
const fieldDoneWhen = "done when"

// scanLine is one line of a document with its code-fence state.
type scanLine struct {
	number int // from 1
	text   string
	fenced bool // inside a code block; a fence line itself counts as inside
}

// scan marks each line that is part of a fenced code block.
func scan(lines []string) []scanLine {
	out := make([]scanLine, 0, len(lines))
	fence := "" // the opening run while inside a block
	for i, line := range lines {
		m := fencePattern.FindStringSubmatch(line)
		fenced := fence != "" || m != nil
		switch {
		case fence == "" && m != nil:
			fence = m[1]
		case fence != "" && m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence):
			fence = ""
		}
		out = append(out, scanLine{number: i + 1, text: line, fenced: fenced})
	}
	return out
}

// heading is a markdown heading outside the code blocks.
type heading struct {
	index int // line index, from 0
	level int
	title string
}

// headings returns the headings with a title that are outside the code blocks.
func headings(lines []string) []heading {
	var out []heading
	for _, l := range scan(lines) {
		if l.fenced {
			continue
		}
		if m := headingPattern.FindStringSubmatch(l.text); len(m) > 2 && m[2] != "" {
			out = append(out, heading{index: l.number - 1, level: len(m[1]), title: m[2]})
		}
	}
	return out
}

// plainTitle returns a heading title without its numbering ("1.", "11.2", "§3") and bold marks,
// in lower case.
func plainTitle(title string) string {
	title = trim(strings.ReplaceAll(title, "**", ""))
	return lower(numberingPattern.ReplaceAllString(title, ""))
}

// titleOf returns the text of the first level 1 heading outside the code blocks.
func titleOf(lines []string) string {
	for _, l := range scan(lines) {
		if l.fenced || !titlePattern.MatchString(l.text) {
			continue
		}
		if m := headingPattern.FindStringSubmatch(l.text); m != nil {
			return m[2]
		}
	}
	return ""
}

// parseDeps reads a Depends on value: "none", or ids separated by commas or "and".
// when it cannot read the value, ok is false and bad is the part that it cannot read.
func parseDeps(raw string) (ids []string, bad string, ok bool) {
	value := parensPattern.ReplaceAllString(strings.ReplaceAll(raw, "`", ""), "")
	value = trim(strings.TrimRight(trim(value), "."))
	if slices.Contains(noneDeps, lower(value)) {
		return nil, "", true
	}
	for _, part := range splitDeps(value) {
		part = trim(part)
		if part == "" {
			continue
		}
		m := depPattern.FindStringSubmatch(part)
		if m == nil {
			return nil, part, false
		}
		if id := lower(m[1]); !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, value, false
	}
	return ids, "", true
}

// splitDeps splits a Depends on value at ",", ";", "&" and the word "and".
// the parts keep their surrounding spaces.
func splitDeps(value string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(value); i++ {
		var size int
		switch {
		case strings.IndexByte(",;&", value[i]) >= 0:
			size = 1
		case i+3 <= len(value) && strings.EqualFold(value[i:i+3], "and") &&
			wordBoundary(value, i) && wordBoundary(value, i+3):
			size = 3
		default:
			continue
		}
		parts = append(parts, value[start:i])
		start = i + size
		i = start - 1
	}
	return append(parts, value[start:])
}

// storyDraft collects the lines of one story section.
type storyDraft struct {
	story      Story
	scope      []string
	dependsRaw string
	fields     []string       // field names in the order of their first line
	counts     map[string]int // number of lines per field name
}

// storyParser walks the lines of an epic and collects the story sections.
type storyParser struct {
	drafts     []*storyDraft
	problems   []string
	current    *storyDraft // nil outside a story section
	inDoneWhen bool        // the next plain line continues the Done when text
}

// parseStories returns the stories in file order and the problems of their headings and fields.
func parseStories(lines []string) ([]Story, []string) {
	p := &storyParser{}
	for _, l := range scan(lines) {
		p.line(l)
	}
	stories := make([]Story, 0, len(p.drafts))
	for _, d := range p.drafts {
		stories = append(stories, p.finish(d))
	}
	return stories, p.problems
}

func (p *storyParser) line(l scanLine) {
	if !l.fenced && storyBreakPattern.MatchString(l.text) {
		p.heading(l)
		return
	}
	if p.current == nil {
		return
	}
	if !l.fenced {
		if m := fieldPattern.FindStringSubmatch(l.text); m != nil {
			p.field(lower(m[1]), m[2])
			return
		}
	}
	if p.inDoneWhen && !l.fenced && continuesField(l.text) {
		p.current.story.DoneWhen = trim(p.current.story.DoneWhen + " " + trim(l.text))
		return
	}
	p.inDoneWhen = false
	p.current.scope = append(p.current.scope, l.text)
}

// heading starts a story section, or ends the current one.
func (p *storyParser) heading(l scanLine) {
	p.inDoneWhen = false
	if m := storyPattern.FindStringSubmatch(l.text); m != nil {
		p.current = &storyDraft{
			story:  Story{ID: lower(m[2]), Keyword: m[1], Title: m[3], Line: l.number},
			counts: map[string]int{},
		}
		p.drafts = append(p.drafts, p.current)
		return
	}
	p.current = nil
	if isNearStory(l.text) {
		p.problems = append(p.problems, fmt.Sprintf(`line %d: "%s" is not a step heading: `+
			"write \"### Story <id> — <title>\" (id: a number with an optional letter, for example 6a)",
			l.number, cutRunes(trim(l.text), 80)))
	}
}

// field records a Depends on or Done when line of the current story.
func (p *storyParser) field(name, value string) {
	d := p.current
	if d.counts[name] == 0 {
		d.fields = append(d.fields, name)
	}
	d.counts[name]++
	p.inDoneWhen = name == fieldDoneWhen
	if p.inDoneWhen {
		d.story.DoneWhen = value
		return
	}
	d.dependsRaw = value
}

// finish checks the fields of one story and returns it.
func (p *storyParser) finish(d *storyDraft) Story {
	s := d.story
	label := s.Keyword + " " + s.ID
	for _, name := range d.fields {
		if count := d.counts[name]; count > 1 {
			p.problems = append(p.problems, fmt.Sprintf("%s has %d **%s:** lines: keep one",
				label, count, strings.ToUpper(name[:1])+name[1:]))
		}
	}
	if trim(d.dependsRaw) == "" {
		p.problems = append(p.problems, label+` has no **Depends on:** line: add "**Depends on:** none" `+
			`or the ids of the steps it needs, for example "**Depends on:** 2, 3" `+
			"(take them from the graph in Implementation steps)")
	} else {
		deps, bad, ok := parseDeps(d.dependsRaw)
		if !ok {
			p.problems = append(p.problems, fmt.Sprintf(`%s: cannot read "%s" in "**Depends on:** %s": `+
				`write "none" or step ids separated by commas, for example "2, 3"`, label, bad, d.dependsRaw))
		}
		s.DependsOn = deps
	}
	if s.DoneWhen == "" {
		p.problems = append(p.problems, label+` has no **Done when:** line: add one `+
			`"**Done when:** <a result someone can check>" line to the step`)
	}
	s.Scope = strings.Trim(strings.Join(d.scope, "\n"), "\n")
	return s
}

// continuesField reports whether a line belongs to the Done when text of the line before it.
func continuesField(line string) bool {
	if trim(line) == "" || listItemPattern.MatchString(line) {
		return false
	}
	rest := trimLeft(line)
	return !strings.HasPrefix(rest, "#") && !strings.HasPrefix(rest, "**") && !strings.HasPrefix(rest, "|")
}

// isNearStory reports whether a heading looks like a story heading.
func isNearStory(line string) bool {
	loc := nearStoryPattern.FindStringIndex(line)
	return len(loc) == 2 && wordBoundary(line, loc[1])
}
