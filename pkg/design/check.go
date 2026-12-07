package design

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// statusRowPattern matches the status row of the table under the title.
var statusRowPattern = regexp.MustCompile(`(?i)^\|` + ws + `*(?:\*\*)?status(?:\*\*)?` + ws + `*\|`)

// section is a section that every epic must have.
type section struct {
	name    string
	pattern *regexp.Regexp // start of the plain heading title; a word boundary must follow
}

// stepsSection is the section that holds the dependency graph and the stories.
const stepsSection = "Implementation steps"

// openQuestionsSection holds the tables of the questions that the stories must settle.
var openQuestionsSection = section{name: "Open questions", pattern: regexp.MustCompile(`^open questions`)}

// requiredSections are the sections of an epic, in the order of their problems.
var requiredSections = []section{
	{name: "Goal", pattern: regexp.MustCompile(`^goals?`)},
	{name: "Non-goals", pattern: regexp.MustCompile(`^non[- ]?goals?`)},
	{name: "Today", pattern: regexp.MustCompile(`^(?:today|current state)`)},
	{name: "Target architecture", pattern: regexp.MustCompile(`^target architecture`)},
	{name: stepsSection, pattern: regexp.MustCompile(`^implementation (?:steps|stories)`)},
	openQuestionsSection,
	{name: "Decision log", pattern: regexp.MustCompile(`^decision log`)},
}

// matches reports whether a heading starts this section.
func (s section) matches(h heading) bool {
	title := plainTitle(h.title)
	loc := s.pattern.FindStringIndex(title)
	return len(loc) == 2 && wordBoundary(title, loc[1])
}

// Check returns the problems that keep the epic from being ready: missing sections, bad story
// headings and fields, and bad dependencies. an epic without problems is valid.
func (e *Epic) Check() []string {
	problems := sectionProblems(e.lines)
	problems = append(problems, e.storyProblems...)
	if len(e.Stories) == 0 {
		problems = append(problems, "no steps: add one \"### Story <id> — <title>\" section per step "+
			"under Implementation steps")
	}
	graph := newDepGraph(e.Stories)
	problems = append(problems, graph.duplicateProblems()...)
	problems = append(problems, graph.unknownProblems(e.Stories)...)
	for _, loop := range graph.cycles() {
		pairs := make([]string, 0, len(loop)-1)
		for i := range len(loop) - 1 {
			pairs = append(pairs, loop[i]+" needs "+loop[i+1])
		}
		problems = append(problems, "dependency cycle: "+strings.Join(pairs, ", ")+
			": remove one of these dependencies")
	}
	return problems
}

// sectionProblems returns the missing parts of the document around the stories.
func sectionProblems(lines []string) []string {
	var problems []string
	heads := headings(lines)

	head := lines // the part before the first level 2 heading
	if i := slices.IndexFunc(heads, func(h heading) bool { return h.level == 2 }); i >= 0 {
		head = lines[:heads[i].index]
	}
	if !slices.ContainsFunc(head, statusRowPattern.MatchString) {
		problems = append(problems, `missing the status table: add a "| | |" table under the title `+
			`with a "| Status | ... |" row`)
	}

	for _, s := range requiredSections {
		i := slices.IndexFunc(heads, s.matches)
		if i < 0 {
			problems = append(problems, fmt.Sprintf(`missing section: %s (add a "## %s" heading)`, s.name, s.name))
			continue
		}
		if s.name == stepsSection {
			problems = append(problems, graphProblems(sectionLines(lines, heads, i))...)
		}
	}
	return problems
}

// sectionLines returns the lines under heads[i], up to the next heading of the same or a higher level.
func sectionLines(lines []string, heads []heading, i int) []string {
	start, end := heads[i].index+1, len(lines)
	for _, h := range heads[i+1:] {
		if h.level <= heads[i].level {
			end = h.index
			break
		}
	}
	return lines[start:end]
}

// graphProblems checks that the section has a code block and a Note line after the block starts.
func graphProblems(body []string) []string {
	fence := slices.IndexFunc(scan(body), func(l scanLine) bool { return l.fenced })
	if fence < 0 {
		return []string{"Implementation steps has no graph: draw the step dependencies in a code block"}
	}
	isNote := func(line string) bool { return strings.HasPrefix(line, "**Note:**") }
	if !slices.ContainsFunc(body[fence+1:], isNote) {
		return []string{`Implementation steps has no **Note:** under the graph: add one ` +
			`"**Note:** ..." line that explains the graph in plain words`}
	}
	return nil
}

// depGraph holds the dependencies between the story ids.
type depGraph struct {
	ids   []string            // each id once, in file order
	lines map[string][]int    // heading lines of the stories with this id
	deps  map[string][]string // known ids that the first story with this id depends on
}

func newDepGraph(stories []Story) depGraph {
	g := depGraph{lines: map[string][]int{}, deps: map[string][]string{}}
	var first []Story
	for _, s := range stories {
		if _, seen := g.lines[s.ID]; !seen {
			g.ids = append(g.ids, s.ID)
			first = append(first, s)
		}
		g.lines[s.ID] = append(g.lines[s.ID], s.Line)
	}
	for _, s := range first {
		for _, dep := range s.DependsOn {
			if _, known := g.lines[dep]; known {
				g.deps[s.ID] = append(g.deps[s.ID], dep)
			}
		}
	}
	return g
}

// duplicateProblems reports each id that more than one story has.
func (g depGraph) duplicateProblems() []string {
	var problems []string
	for _, id := range g.ids {
		if len(g.lines[id]) < 2 {
			continue
		}
		at := make([]string, 0, len(g.lines[id]))
		for _, line := range g.lines[id] {
			at = append(at, strconv.Itoa(line))
		}
		problems = append(problems, fmt.Sprintf("duplicate step id %s (lines %s): give each step its own id",
			id, strings.Join(at, ", ")))
	}
	return problems
}

// unknownProblems reports each dependency on an id that no story has.
func (g depGraph) unknownProblems(stories []Story) []string {
	var problems []string
	for _, s := range stories {
		for _, dep := range s.DependsOn {
			if _, known := g.lines[dep]; !known {
				problems = append(problems, fmt.Sprintf("%s %s depends on %s, which is not a step of this design",
					s.Keyword, s.ID, dep))
			}
		}
	}
	return problems
}

// cycles returns each dependency cycle once, as ids in order: [a b a] means a needs b and b needs a.
// the search looks at each dependency once, so it cannot find one cycle twice.
func (g depGraph) cycles() [][]string {
	var found [][]string
	var stack []string
	open := map[string]bool{} // true while the id is on the stack, false after its visit

	var visit func(id string)
	visit = func(id string) {
		open[id] = true
		stack = append(stack, id)
		for _, dep := range g.deps[id] {
			isOpen, visited := open[dep]
			switch {
			case isOpen:
				found = append(found, append(slices.Clone(stack[slices.Index(stack, dep):]), dep))
			case !visited:
				visit(dep)
			}
		}
		stack = stack[:len(stack)-1]
		open[id] = false
	}

	for _, id := range g.ids {
		if _, visited := open[id]; !visited {
			visit(id)
		}
	}
	return found
}
