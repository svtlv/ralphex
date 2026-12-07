package design

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// the epic check must accept exactly the files that the autopilot driver accepts, and the driver is
// written in Python. the helpers here give the Python meaning of the str methods and regex classes
// that differ from their Go counterparts.

// spaceSet is the body of a regex character class that matches what Python's \s matches.
// RE2's \s lacks \v and every non-ASCII space. isSpace is the same set as a function.
const spaceSet = `\x09-\x0d\x1c-\x20\x85\p{Z}`

const (
	ws    = "[" + spaceSet + "]"  // one space rune
	nonWS = "[^" + spaceSet + "]" // one rune that is not a space
)

// isSpace reports whether Python's str.isspace is true for r. unlike unicode.IsSpace, it includes
// the separators U+001C to U+001F.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// trim is Python's str.strip() without arguments.
func trim(s string) string {
	return strings.TrimFunc(s, isSpace)
}

// trimLeft is Python's str.lstrip() without arguments.
func trimLeft(s string) string {
	return strings.TrimLeftFunc(s, isSpace)
}

// flat is Python's " ".join(s.split()): one line with single spaces.
func flat(s string) string {
	return strings.Join(strings.FieldsFunc(s, isSpace), " ")
}

// lower is Python's str.lower(). U+0130 becomes two runes there, while strings.ToLower gives only "i".
func lower(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "\u0130", "i\u0307"))
}

// isWord reports whether r is a word rune for Python's \b: a letter, a number or "_".
func isWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// wordBoundary reports whether Python's \b matches at byte offset i of s. RE2's \b knows only
// ASCII word characters.
func wordBoundary(s string, i int) bool {
	before, after := false, false
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		before = isWord(r)
	}
	if i < len(s) {
		r, _ := utf8.DecodeRuneInString(s[i:])
		after = isWord(r)
	}
	return before != after
}

// cutRunes is Python's s[:n]: at most n runes, not bytes.
func cutRunes(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// decode is Python's data.decode("utf-8", errors="replace"): one U+FFFD for each broken sequence.
// strings.ToValidUTF8 gives only one for a whole run of bad bytes. a BOM stays in the text.
func decode(data []byte) string {
	var b strings.Builder
	b.Grow(len(data))
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			// the bytes that start a valid sequence but do not complete it are one broken sequence
			for i+size < len(data) && !utf8.FullRune(data[i:i+size+1]) {
				size++
			}
		}
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

// splitLines is Python's text.replace("\r\n", "\n").split("\n"). a lone "\r" stays in its line.
func splitLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}
