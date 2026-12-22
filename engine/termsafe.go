package engine

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// TerminalSafe escapes page-controlled text (console messages, dialog
// text) before it is written to a terminal: C0 controls other than
// newline and tab, DEL, C1 controls, and bidirectional formatting
// characters are shown as \xNN / \u{NNNN}, and invalid UTF-8 becomes
// U+FFFD. Escape sequences (OSC 52 clipboard writes, title changes,
// cursor movement), carriage returns that overwrite a line and
// Trojan-Source style reordering therefore cannot reach the terminal.
// The result is at most about 10x the input size.
func TerminalSafe(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\n' && c != '\t' || c == 0x7f || c >= 0x80 {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size <= 1:
			b.WriteRune('\uFFFD')
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r <= 0x9f, isBidiControl(r):
			fmt.Fprintf(&b, `\u{%04x}`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isBidiControl reports Unicode bidirectional formatting characters.
func isBidiControl(r rune) bool {
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
