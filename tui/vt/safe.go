package vt

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

// Replacement is the visible stand-in SafeRune returns for runes that must
// not reach a terminal.
const Replacement = '\uFFFD'

// maxComb is the most combining marks drawn with one base character.
const maxComb = 4

// SafeRune returns r if it is safe to send to a terminal and Replacement
// (U+FFFD) otherwise. Unsafe are: C0 controls (U+0000-U+001F, including ESC,
// tab and newline), DEL, C1 controls (U+0080-U+009F), the line and paragraph
// separators U+2028/U+2029, every format character (Unicode category Cf:
// bidi embeddings, overrides, isolates and marks, ZWJ/ZWNJ, soft hyphen,
// tag characters, ...), surrogates, invalid runes and noncharacters.
// Private-use characters are allowed.
func SafeRune(r rune) rune {
	if r >= 0x20 && r < 0x7f {
		return r
	}
	if unsafeRune(r) {
		return Replacement
	}
	return r
}

func unsafeRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case !utf8.ValidRune(r): // negative, surrogates, > U+10FFFF
		return true
	case r == 0x2028, r == 0x2029:
		return true
	case r >= 0xfdd0 && r <= 0xfdef, r&0xfffe == 0xfffe:
		return true // noncharacters
	}
	return isFormat(r)
}

func isFormat(r rune) bool {
	if r < 0xad {
		return false
	}
	return unicode.Is(unicode.Cf, r)
}

// isMark reports a nonspacing or enclosing combining mark (Mn, Me).
func isMark(r rune) bool {
	if r < 0x300 {
		return false
	}
	return unicode.In(r, unicode.Mn, unicode.Me)
}

// SafeString returns s made safe for a terminal title or status line:
// format characters (Cf: bidi controls, zero-width joiners, soft hyphens,
// ...) are dropped since they are invisible anyway, every other rune goes
// through SafeRune (invalid UTF-8 becomes U+FFFD), and combining marks are
// kept only directly after a base character, at most four per base.
func SafeString(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	base, marks := false, 0
	for _, r := range s {
		if isFormat(r) {
			continue
		}
		r = SafeRune(r)
		if isMark(r) {
			if base && marks < maxComb {
				b.WriteRune(r)
				marks++
			}
			continue
		}
		b.WriteRune(r)
		base, marks = true, 0
	}
	return b.String()
}

// safeComb keeps the combining marks (Mn, Me) of s, at most maxComb.
func safeComb(s string) string {
	if s == "" {
		return ""
	}
	n, clean := 0, true
	for _, r := range s {
		if !isMark(r) || n == maxComb {
			clean = false
			break
		}
		n++
	}
	if clean {
		return s
	}
	var b strings.Builder
	n = 0
	for _, r := range s {
		if isMark(r) && n < maxComb {
			b.WriteRune(r)
			n++
		}
	}
	return b.String()
}

// RuneWidth returns the number of cells r occupies: 2 for East Asian Wide
// and Fullwidth characters, 0 for combining marks and format characters,
// 1 otherwise. Screen uses the same widths.
func RuneWidth(r rune) int {
	if r < 0x300 {
		return 1
	}
	if isMark(r) || isFormat(r) {
		return 0
	}
	if r < 0x1100 {
		return 1
	}
	if r >= 0x1160 && r <= 0x11ff {
		return 0 // Hangul medial vowels and final consonants (as wcwidth and text.CellWidth)
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}
