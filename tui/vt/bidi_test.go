package vt

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLogicalLine(t *testing.T) {
	for _, c := range []struct{ visual, logical string }{
		{"plain ascii (x)", "plain ascii (x)"},
		{"Hello ابحرم world", "Hello مرحبا world"},
		{" 123 ملاعلاب ابحرم", "\u200e 123 مرحبا بالعالم"}, // (digits are not strong: the mark keeps the line LTR)
		{"   (abc) םלוע םולש", "   (abc) שלום עולם"},
		{"[x] 1,000 (םלוע) םולש", "[x] 1,000 (שלום (עולם"},
		{"   םולש", "\u200e   שלום"},
		{"םולש 42", "\u200eשלום\u200e 42"},
		{"42 םולש", "\u200e42 שלום"},
	} {
		if got := LogicalLine(c.visual); got != c.logical {
			t.Errorf("LogicalLine(%q) = %q, want %q", c.visual, got, c.logical)
		}
	}
}

func TestParseBidi(t *testing.T) {
	for s, want := range map[string]BidiMode{"visual": BidiVisual, "Logical": BidiLogical, "auto": BidiVisual} {
		if m, _, ok := ParseBidiMode(s); !ok || m != want {
			t.Errorf("ParseBidiMode(%q) = %v %v", s, m, ok)
		}
	}
	if _, _, ok := ParseBidiMode("sideways"); ok {
		t.Error("bad mode accepted")
	}
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	if DetectBidi(env("TERM_PROGRAM", "Apple_Terminal")) != BidiLogical || DetectBidi(env("KONSOLE_VERSION", "230800")) != BidiLogical {
		t.Error("Terminal.app / Konsole not detected")
	}
	if DetectBidi(env("TERM_PROGRAM", "Apple_Terminal", "TMUX", "/tmp/x")) != BidiVisual || DetectBidi(env("TERM", "xterm-256color")) != BidiVisual {
		t.Error("tmux / xterm should be visual")
	}
}

// TestScreenBidi: visual mode asks the terminal not to reorder (BDSM
// explicit) and sends cells as they are; logical mode sends a line with
// Hebrew whole, from column 1, in logical order, and other lines as
// usual.
func TestScreenBidi(t *testing.T) {
	var out bytes.Buffer
	s := NewScreen(&out, 20, 3, Mono)
	s.Text(0, 0, "ab םולש", 0, 0, 0)
	s.Text(0, 1, "plain", 0, 0, 0)
	s.Enter()
	s.Flush()
	if o := out.String(); !strings.Contains(o, "\x1b[8l") || !strings.Contains(o, "ab ם\x1b[1;5Hו\x1b[1;6Hל\x1b[1;7Hש") {
		t.Fatalf("visual: %q", o)
	}
	out.Reset()
	s.SetBidi(BidiLogical)
	s.Enter()
	s.Flush()
	o := out.String()
	if !strings.Contains(o, "\x1b[1;1Hab שלום") || strings.Contains(o, "\x1b[8l") || !strings.Contains(o, "\x1b[8h") {
		t.Fatalf("logical: %q", o)
	}
	// a change in the RTL line resends it whole; an unchanged one is not sent
	out.Reset()
	s.Text(19, 0, "x", 0, 0, 0)
	s.Flush()
	if o := out.String(); !strings.Contains(o, "\x1b[1;1Hab שלום") || strings.Contains(o, "plain") {
		t.Fatalf("logical update: %q", o)
	}
	out.Reset()
	s.Leave()
	if !strings.HasPrefix(out.String(), "\x1b[8h") {
		t.Fatalf("leave: %q", out.String())
	}
}

func FuzzLogicalLine(f *testing.F) {
	for _, s := range []string{"Hello ابحرم world", "[x] 1,000 (םלוע) םולש", "םולש", "", "a\u05d0(1)\u05d1b", "\u0661\u0662 \u05d0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		l := LogicalLine(s)
		if !utf8.ValidString(s) {
			return
		}
		n, m := utf8.RuneCountInString(strings.ReplaceAll(s, "\u200e", "")), utf8.RuneCountInString(strings.ReplaceAll(l, "\u200e", ""))
		if n != m {
			t.Fatalf("rune count %d -> %d: %q -> %q", n, m, s, l)
		}
		if !strings.ContainsFunc(s, isRTL) && l != s {
			t.Fatalf("changed a line without RTL: %q -> %q", s, l)
		}
	})
}
