package design

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestSpaceClassMatchesIsSpace(t *testing.T) {
	space := regexp.MustCompile("^" + ws + "$")
	notSpace := regexp.MustCompile("^" + nonWS + "$")
	var differ []rune
	for r := range rune(unicode.MaxRune + 1) {
		if !utf8.ValidRune(r) {
			continue
		}
		s := string(r)
		if space.MatchString(s) != isSpace(r) || notSpace.MatchString(s) == isSpace(r) {
			differ = append(differ, r)
		}
	}
	assert.Empty(t, differ, "regex class and isSpace must agree on every rune")
}

func TestIsSpace(t *testing.T) {
	for _, r := range []rune{' ', '\t', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x2003, 0x3000} {
		assert.True(t, isSpace(r), "%U", r)
	}
	for _, r := range []rune{'a', 0x1b, 0x200b, 0xfeff} {
		assert.False(t, isSpace(r), "%U", r)
	}
}

func TestTrimAndFlat(t *testing.T) {
	tests := []struct {
		name, in, trimmed, left, flattened string
	}{
		{name: "empty"},
		{name: "unicode spaces", in: "\u00a0 a\u2003\u2003b \x1c", trimmed: "a\u2003\u2003b",
			left: "a\u2003\u2003b \x1c", flattened: "a b"},
		{name: "vertical tab and newlines", in: "\va\n\nb\f", trimmed: "a\n\nb", left: "a\n\nb\f", flattened: "a b"},
		{name: "bom is not a space", in: "\ufeffa", trimmed: "\ufeffa", left: "\ufeffa", flattened: "\ufeffa"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.trimmed, trim(tt.in))
			assert.Equal(t, tt.left, trimLeft(tt.in))
			assert.Equal(t, tt.flattened, flat(tt.in))
		})
	}
}

func TestLower(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{name: "ascii", in: "Story 6A", want: "story 6a"},
		{name: "dotted capital i", in: "\u0130d", want: "i\u0307d"},
		{name: "dotless i stays", in: "\u0131", want: "\u0131"},
		{name: "long s stays", in: "\u017f", want: "\u017f"},
		{name: "kelvin", in: "\u212a", want: "k"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, lower(tt.in))
		})
	}
}

func TestWordBoundary(t *testing.T) {
	tests := []struct {
		name string
		s    string
		at   int
		want bool
	}{
		{name: "empty string", s: "", at: 0},
		{name: "start of a word", s: "a", at: 0, want: true},
		{name: "end of a word", s: "a", at: 1, want: true},
		{name: "inside a word", s: "ab", at: 1},
		{name: "before a space", s: "a b", at: 1, want: true},
		{name: "non-ascii letter is a word rune", s: "aé", at: 1},
		{name: "number letter is a word rune", s: "a\u2163", at: 1},
		{name: "superscript is a word rune", s: "a\u00b2", at: 1},
		{name: "underscore is a word rune", s: "a_", at: 1},
		{name: "combining mark is no word rune", s: "a\u0301", at: 1, want: true},
		{name: "between two non-word runes", s: "- ", at: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, wordBoundary(tt.s, tt.at))
		})
	}
}

func TestCutRunes(t *testing.T) {
	assert.Equal(t, "éé", cutRunes("ééé", 2))
	assert.Equal(t, "ééé", cutRunes("ééé", 3))
	assert.Equal(t, "ab", cutRunes("ab", 10))
	assert.Empty(t, cutRunes("ab", 0))
}

func TestDecodeAndSplitLines(t *testing.T) {
	assert.Equal(t, "\ufeffa\ufffdb", decode([]byte("\ufeffa\xffb")))
	assert.Equal(t, []string{"a", "b\rc", "d\r"}, splitLines("a\r\nb\rc\nd\r"))
	assert.Equal(t, []string{""}, splitLines(""))
}

func TestDecodeBrokenSequences(t *testing.T) {
	tests := []struct {
		name, in string
		want     int // number of U+FFFD runes, as Python gives them
	}{
		{name: "two bad bytes", in: "\xff\xff", want: 2},
		{name: "cut sequence is one", in: "\xe2\x82", want: 1},
		{name: "cut sequence before text", in: "\xf0\x9f\x92x", want: 1},
		{name: "surrogate", in: "\xed\xa0\x80", want: 3},
		{name: "overlong", in: "\xc0\xaf", want: 2},
		{name: "above the last rune", in: "\xf4\x90\x80\x80", want: 4},
		{name: "a real U+FFFD stays one", in: "\ufffd", want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decode([]byte(tt.in))
			assert.Equal(t, tt.want, strings.Count(got, "\ufffd"), "%q", got)
			assert.True(t, utf8.ValidString(got))
		})
	}
}
