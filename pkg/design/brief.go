package design

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// briefScopeLimit is the most runes of a story scope in a task text. the text goes to a command as
// one argument, and Windows command lines are short.
const briefScopeLimit = 2000

var (
	// delimiterCellPattern matches a cell of the row under a table header.
	delimiterCellPattern = regexp.MustCompile(`^:?-+:?$`)
	// storyWordPattern and storyMentionPattern need word boundaries around the match.
	storyWordPattern = regexp.MustCompile(`(?i)(?:step|story)`)
	// storyMentionPattern captures the id of "Story 3". Python's case-insensitive [a-z] also matches
	// U+0130 and U+0131.
	storyMentionPattern = regexp.MustCompile(`(?i)(?:step|story)` + ws + `+(\p{Nd}+[a-z\x{130}\x{131}]?)`)
	cellIDPattern       = regexp.MustCompile(`^\p{Nd}+[a-z]?$`)
)

// Brief returns the task text of the story with the given id, ignoring case: the scope, the
// dependencies, the Done when text and the open questions of the story. epicPath is the name of the
// epic in the text. the text is one line, because a newline does not reach a command that starts
// through a .cmd file on Windows. ok is false when the epic has no story with the id.
func (e *Epic) Brief(id, epicPath string) (brief string, ok bool) {
	s, ok := e.Story(id)
	if !ok {
		return "", false
	}
	label := s.Keyword + " " + s.ID
	parts := []string{fmt.Sprintf("%s — %s, one story of the epic %s: read its section \"### %s\" "+
		"and the parts of the epic it names.", label, flat(s.Title), epicPath, label)}

	if scope := flat(s.Scope); scope != "" {
		if cut := cutRunes(scope, briefScopeLimit); cut != scope {
			scope = strings.TrimRightFunc(cut, isSpace) + " ... (the rest is in the epic)"
		}
		parts = append(parts, "Scope: "+scope)
	}

	deps := "none."
	if len(s.DependsOn) > 0 {
		deps = strings.Join(s.DependsOn, ", ") + " (merged before this story starts)."
	}
	parts = append(parts, "Depends on: "+deps)

	if s.DoneWhen != "" {
		parts = append(parts, "Done when: "+strings.TrimRight(flat(s.DoneWhen), ".")+".")
	}

	if questions := openQuestions(e.lines, s.ID); len(questions) > 0 {
		numbered := make([]string, 0, len(questions))
		for i, q := range questions {
			numbered = append(numbered, fmt.Sprintf("(%d) %s", i+1, q))
		}
		parts = append(parts, "Open questions assigned to this story (settle each one in the plan and "+
			"record the answer): "+strings.Join(numbered, " ")+".")
	}
	return strings.Join(parts, " "), true
}

// openQuestions returns the rows of the Open questions tables that belong to the story id.
// a table with a Step or Story column gives the rows that name the id in that column. a table
// without one gives the rows that mention "Step <id>" or "Story <id>".
func openQuestions(lines []string, id string) []string {
	heads := headings(lines)
	i := slices.IndexFunc(heads, openQuestionsSection.matches)
	if i < 0 {
		return nil
	}
	var out []string
	for _, t := range tables(sectionLines(lines, heads, i)) {
		column := slices.IndexFunc(t.header, isStoryColumn)
		for _, cells := range t.rows {
			if slices.Contains(rowStoryIDs(cells, column), id) {
				out = append(out, rowText(t.header, cells))
			}
		}
	}
	return out
}

// isStoryColumn reports whether a table header has the word "step" or "story".
func isStoryColumn(header string) bool {
	return slices.ContainsFunc(storyWordPattern.FindAllStringIndex(header, -1), func(loc []int) bool {
		return wordBoundary(header, loc[0]) && wordBoundary(header, loc[1])
	})
}

// rowStoryIDs returns the story ids of a table row. column is the index of the story column,
// or -1 when the table has none.
func rowStoryIDs(cells []string, column int) []string {
	var ids []string
	if column >= 0 {
		if column >= len(cells) {
			return nil
		}
		// each whole word of the cell can be an id: "6a", "Step 3", "1 / 6b"
		for _, word := range strings.FieldsFunc(lower(cells[column]), func(r rune) bool { return !isWord(r) }) {
			if cellIDPattern.MatchString(word) {
				ids = append(ids, word)
			}
		}
		return ids
	}
	for _, c := range cells {
		for _, loc := range storyMentionPattern.FindAllStringSubmatchIndex(c, -1) {
			if wordBoundary(c, loc[0]) && wordBoundary(c, loc[1]) {
				ids = append(ids, lower(c[loc[2]:loc[3]]))
			}
		}
	}
	return ids
}

// rowText returns the filled cells of a table row as "header: cell" pairs on one line.
// a repeated header keeps its first place and takes the last value.
func rowText(header, cells []string) string {
	var names []string
	values := map[string]string{}
	for i := range min(len(header), len(cells)) {
		if cells[i] == "" {
			continue
		}
		name := header[i]
		if name == "" {
			name = "column " + strconv.Itoa(i+1)
		}
		if _, seen := values[name]; !seen {
			names = append(names, name)
		}
		values[name] = cells[i]
	}
	pairs := make([]string, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, flat(name)+": "+flat(values[name]))
	}
	return strings.Join(pairs, "; ")
}

// table is a markdown table.
type table struct {
	header []string
	rows   [][]string
}

// tables returns the tables that are outside the code blocks.
func tables(lines []string) []table {
	var found []table
	var block [][]string // the rows of the table that the scan is in
	closeBlock := func() {
		if len(block) >= 2 && isDelimiterRow(block[1]) {
			found = append(found, table{header: block[0], rows: block[2:]})
		}
		block = nil
	}
	for _, l := range scan(lines) {
		if !l.fenced && strings.HasPrefix(trimLeft(l.text), "|") {
			block = append(block, splitRow(l.text))
			continue
		}
		closeBlock()
	}
	closeBlock()
	return found
}

// isDelimiterRow reports whether a row can separate a table header from the rows. empty cells pass.
func isDelimiterRow(cells []string) bool {
	return !slices.ContainsFunc(cells, func(c string) bool { return c != "" && !delimiterCellPattern.MatchString(c) })
}

// splitRow returns the cells of one table row. an escaped pipe stays in its cell.
func splitRow(line string) []string {
	row := strings.TrimPrefix(trim(line), "|")
	if !strings.HasSuffix(row, `\|`) {
		row = strings.TrimSuffix(row, "|")
	}
	var cells []string
	start := 0
	for i := 0; i <= len(row); i++ {
		if i < len(row) && (row[i] != '|' || (i > 0 && row[i-1] == '\\')) {
			continue
		}
		cells = append(cells, strings.ReplaceAll(trim(row[start:i]), `\|`, "|"))
		start = i + 1
	}
	return cells
}
