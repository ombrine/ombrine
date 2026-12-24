package engine

import (
	"strings"
	"testing"
)

// TestTerminalSafeFormatChars: line/paragraph separators, zero-width
// characters and invisible tag characters are escaped like bidi controls
// (review nx4 #12); ordinary text is unchanged.
func TestTerminalSafeFormatChars(t *testing.T) {
	got := terminalSafe("a\u2028b\u2029c\U000e0041\U000e0042\u200bd\u200de\ufefff", false)
	for _, raw := range []string{"\u2028", "\u2029", "\U000e0041", "\u200b", "\u200d", "\ufeff"} {
		if strings.Contains(got, raw) {
			t.Fatalf("%q passes: %q", raw, got)
		}
	}
	if !strings.Contains(got, `\u{2028}`) || !strings.Contains(got, `\u{e0041}`) {
		t.Fatalf("not escaped: %q", got)
	}
	if s := "héllo wörld 日本 😀"; terminalSafe(s, false) != s {
		t.Fatalf("text changed: %q", terminalSafe(s, false))
	}
}
