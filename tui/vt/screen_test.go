package vt

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// checkOutput verifies that out consists only of the escape sequences the
// Screen itself writes (CSI with digits/;/? parameters and one of the finals
// H J m h l, OSC 0 titles ended by BEL) and safe text: no other C0, no DEL,
// no C1, no format characters, no line separators, valid UTF-8.
func checkOutput(out []byte) error {
	for i := 0; i < len(out); {
		c := out[i]
		if c == 0x1b {
			if i+1 >= len(out) {
				return fmt.Errorf("trailing ESC at %d", i)
			}
			switch out[i+1] {
			case '[':
				j := i + 2
				for j < len(out) && (out[j] >= '0' && out[j] <= '9' || out[j] == ';' || out[j] == '?') {
					j++
				}
				if j >= len(out) || !strings.ContainsRune("HJmhl", rune(out[j])) {
					return fmt.Errorf("bad CSI at %d: %q", i, out[i:min(j+1, len(out))])
				}
				i = j + 1
			case ']':
				if !bytes.HasPrefix(out[i:], []byte("\x1b]0;")) {
					return fmt.Errorf("bad OSC at %d", i)
				}
				end := bytes.IndexByte(out[i:], '\a')
				if end < 0 {
					return fmt.Errorf("unterminated OSC at %d", i)
				}
				if err := checkText(out[i+4 : i+end]); err != nil {
					return fmt.Errorf("title: %v", err)
				}
				i += end + 1
			default:
				return fmt.Errorf("bad escape at %d: %q", i, out[i:i+2])
			}
			continue
		}
		n := i + 1
		for n < len(out) && out[n] != 0x1b {
			n++
		}
		if err := checkText(out[i:n]); err != nil {
			return err
		}
		i = n
	}
	return nil
}

func checkText(b []byte) error {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		switch {
		case r == utf8.RuneError && size <= 1:
			return fmt.Errorf("invalid UTF-8 %q", b[:1])
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return fmt.Errorf("control %U", r)
		case r == 0x2028, r == 0x2029, isFormat(r):
			return fmt.Errorf("format/separator %U", r)
		}
		b = b[size:]
	}
	return nil
}

func newTest(cols, rows int, p Profile) (*Screen, *bytes.Buffer) {
	var buf bytes.Buffer
	return NewScreen(&buf, cols, rows, p), &buf
}

func flushOut(t *testing.T, s *Screen, buf *bytes.Buffer) string {
	t.Helper()
	buf.Reset()
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := checkOutput(buf.Bytes()); err != nil {
		t.Fatalf("unsafe output %q: %v", buf.String(), err)
	}
	return buf.String()
}

const repaint = "\x1b[?2026h\x1b[0m\x1b[H\x1b[2J"

func TestScreenBasic(t *testing.T) {
	s, buf := newTest(10, 3, TrueColor)
	if n := s.Text(0, 0, "hi", Default, Default, 0); n != 2 {
		t.Fatalf("Text returned %d", n)
	}
	got := flushOut(t, s, buf)
	want := repaint + "\x1b[?25l\x1b[1;1Hhi\x1b[?2026l"
	if got != want {
		t.Fatalf("first flush\n got %q\nwant %q", got, want)
	}
	if got := flushOut(t, s, buf); got != "" {
		t.Fatalf("idle flush wrote %q", got)
	}
	s.Text(1, 0, "o", Default, Default, 0)
	s.Text(5, 2, "ab", Default, Default, 0)
	if got, want := flushOut(t, s, buf), "\x1b[?2026h\x1b[1;2Ho\x1b[3;6Hab\x1b[?2026l"; got != want {
		t.Fatalf("diff\n got %q\nwant %q", got, want)
	}
	s.Invalidate()
	if got := flushOut(t, s, buf); !strings.HasPrefix(got, repaint) || !strings.Contains(got, "ho") {
		t.Fatalf("invalidate: %q", got)
	}
}

func TestScreenWide(t *testing.T) {
	s, buf := newTest(10, 1, TrueColor)
	if n := s.Text(0, 0, "日本x", Default, Default, 0); n != 5 {
		t.Fatalf("Text returned %d", n)
	}
	got := flushOut(t, s, buf)
	want := repaint + "\x1b[?25l\x1b[1;1H日\x1b[1;3H本\x1b[1;5Hx\x1b[?2026l"
	if got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	if c := s.Get(1, 0); c.W != 0 {
		t.Fatalf("continuation cell %+v", c)
	}
	// Overwriting the continuation blanks the lead.
	s.Set(3, 0, Cell{R: 'z'})
	if c := s.Get(2, 0); c.R != ' ' || c.W != 1 {
		t.Fatalf("broken lead %+v", c)
	}
	// Overwriting the lead blanks the continuation.
	s.Set(0, 0, Cell{R: 'y'})
	if c := s.Get(1, 0); c.R != ' ' || c.W != 1 {
		t.Fatalf("broken continuation %+v", c)
	}
	// A wide cell at the last column becomes a blank.
	s.Set(9, 0, Cell{R: '日'})
	if c := s.Get(9, 0); c.R != ' ' || c.W != 1 {
		t.Fatalf("last column %+v", c)
	}
	// Text stops at the edge.
	if n := s.Text(8, 0, "日本", Default, Default, 0); n != 2 {
		t.Fatalf("clipped Text returned %d", n)
	}
	// Writing the continuation explicitly after a wide cell is ignored.
	s.Set(4, 0, Cell{R: '日'})
	s.Set(5, 0, Cell{})
	if c := s.Get(4, 0); c.R != '日' || s.Get(5, 0).W != 0 {
		t.Fatal("explicit continuation broke the wide cell")
	}
	// Wide over wide shifted by one blanks the old continuation.
	s.Set(5, 0, Cell{R: '本'})
	if s.Get(4, 0).R != ' ' || s.Get(5, 0).R != '本' || s.Get(6, 0).W != 0 || s.Get(7, 0).W != 1 {
		t.Fatal("wide over wide")
	}
	flushOut(t, s, buf)
}

func TestScreenNonASCIIRepositions(t *testing.T) {
	s, buf := newTest(10, 1, TrueColor)
	s.Text(0, 0, "aéb", Default, Default, 0)
	got := flushOut(t, s, buf)
	if !strings.Contains(got, "\x1b[1;1Haé\x1b[1;3Hb") {
		t.Fatalf("%q", got)
	}
}

func TestScreenSanitize(t *testing.T) {
	s, buf := newTest(40, 2, TrueColor)
	s.Text(0, 0, "a\x1b[31mb\x07c\u202ed\u0085e\u2028f\x00g\u200dh\u00adi\x9bj", Default, Default, 0)
	s.Set(0, 1, Cell{R: 0x1b})
	s.Set(1, 1, Cell{R: 0x9b})
	s.Set(2, 1, Cell{R: 0x202e})
	s.Set(3, 1, Cell{R: 0xd800})
	s.Set(4, 1, Cell{R: -5})
	s.Set(5, 1, Cell{R: 0x110000})
	s.Set(6, 1, Cell{R: 0xfffe})
	s.Set(7, 1, Cell{R: 'e', Comb: "\u0301\x1b[2J\u0302\u202e\u0303\u0304\u0305\u0306"})
	s.Set(8, 1, Cell{R: '\u0301'})
	s.Set(9, 1, Cell{R: 0xe000})
	got := flushOut(t, s, buf)
	for i := 0; i <= 6; i++ {
		if c := s.Get(i, 1); c.R != Replacement {
			t.Errorf("cell %d: %U", i, c.R)
		}
	}
	if c := s.Get(7, 1); c.Comb != "\u0301\u0302\u0303\u0304" {
		t.Errorf("comb %q", c.Comb)
	}
	if c := s.Get(8, 1); c.R != ' ' || c.Comb != "\u0301" {
		t.Errorf("mark as base: %+v", c)
	}
	if c := s.Get(9, 1); c.R != 0xe000 {
		t.Errorf("private use: %U", c.R)
	}
	// Row 0: format characters dropped, controls replaced.
	var row []rune
	for x := 0; x < 40; x++ {
		row = append(row, s.Get(x, 0).R)
	}
	if want := "a\uFFFD[31mb\uFFFDcd\uFFFDe\uFFFDf\uFFFDghi\uFFFDj"; !strings.HasPrefix(string(row), want) {
		t.Errorf("row %q", string(row))
	}
	_ = got
}

func TestScreenColors(t *testing.T) {
	red := RGB(255, 0, 0)
	tests := []struct {
		p    Profile
		fg   Color
		bg   Color
		want string
	}{
		{TrueColor, red, Default, "\x1b[38;2;255;0;0m"},
		{TrueColor, Default, RGB(1, 2, 3), "\x1b[48;2;1;2;3m"},
		{Colors256, red, Default, "\x1b[38;5;196m"},
		{Colors256, RGB(128, 128, 128), Default, "\x1b[38;5;244m"},
		{Colors16, red, Default, "\x1b[91m"},
		{Colors16, RGB(0, 0, 200), RGB(205, 205, 0), "\x1b[34;43m"},
		{Colors16, Indexed(3), Indexed(12), "\x1b[33;104m"},
		{Colors16, Indexed(196), Default, "\x1b[91m"},
		{Colors256, Indexed(200), Indexed(1), "\x1b[38;5;200;41m"},
		{TrueColor, Indexed(9), Default, "\x1b[91m"},
		{Mono, red, RGB(0, 0, 255), ""},
	}
	for _, tt := range tests {
		s, buf := newTest(4, 1, tt.p)
		s.Text(0, 0, "x", tt.fg, tt.bg, 0)
		got := flushOut(t, s, buf)
		want := repaint + "\x1b[?25l\x1b[1;1H" + tt.want + "x\x1b[?2026l"
		if got != want {
			t.Errorf("profile %d fg %x bg %x:\n got %q\nwant %q", tt.p, tt.fg, tt.bg, got, want)
		}
	}
}

func TestScreenColorCollision(t *testing.T) {
	// Dark gray on black maps to black on black in 16 colours; the
	// foreground must be nudged to stay visible.
	s, buf := newTest(4, 1, Colors16)
	s.Text(0, 0, "x", RGB(0x33, 0x33, 0x33), RGB(0, 0, 0), 0)
	got := flushOut(t, s, buf)
	if strings.Contains(got, "30;40m") || !strings.Contains(got, ";40m") {
		t.Fatalf("%q", got)
	}
	// Same colour on purpose stays the same.
	s.Text(0, 0, "x", RGB(0, 0, 0), RGB(0, 0, 0), 0)
	if got := flushOut(t, s, buf); !strings.Contains(got, "30;40m") && !strings.Contains(got, "30m") {
		t.Fatalf("same colour: %q", got)
	}
	s2, buf2 := newTest(4, 1, Colors256)
	s2.Text(0, 0, "x", RGB(0, 0, 1), RGB(0, 0, 0), 0)
	if got := flushOut(t, s2, buf2); strings.Contains(got, "38;5;16;48;5;16m") {
		t.Fatalf("256 collision: %q", got)
	}
}

func TestScreenAttrs(t *testing.T) {
	s, buf := newTest(10, 1, TrueColor)
	s.Text(0, 0, "a", Default, Default, AttrBold)
	s.Text(1, 0, "b", Default, Default, AttrBold|AttrUnderline)
	s.Text(2, 0, "c", Default, Default, 0)
	s.Text(3, 0, "d", Default, Default, AttrReverse|AttrItalic|AttrStrike|AttrDim)
	got := flushOut(t, s, buf)
	want := repaint + "\x1b[?25l\x1b[1;1H\x1b[1ma\x1b[4mb\x1b[0mc\x1b[2;3;7;9md\x1b[?2026l"
	if got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

func TestScreenCursor(t *testing.T) {
	s, buf := newTest(10, 5, TrueColor)
	flushOut(t, s, buf)
	s.ShowCursor(3, 2)
	if got, want := flushOut(t, s, buf), "\x1b[3;4H\x1b[?25h"; got != want {
		t.Fatalf("show: %q", got)
	}
	if got := flushOut(t, s, buf); got != "" {
		t.Fatalf("idle: %q", got)
	}
	s.Text(0, 0, "a", Default, Default, 0)
	if got, want := flushOut(t, s, buf), "\x1b[?2026h\x1b[?25l\x1b[1;1Ha\x1b[3;4H\x1b[?25h\x1b[?2026l"; got != want {
		t.Fatalf("draw with cursor: %q", got)
	}
	s.HideCursor()
	if got := flushOut(t, s, buf); got != "\x1b[?25l" {
		t.Fatalf("hide: %q", got)
	}
	s.ShowCursor(50, 50) // out of range: stays hidden
	if got := flushOut(t, s, buf); got != "" {
		t.Fatalf("out of range: %q", got)
	}
}

type failWriter struct{ fail bool }

func (w *failWriter) Write(p []byte) (int, error) {
	if w.fail {
		return 0, errors.New("boom")
	}
	return len(p), nil
}

func TestScreenWriteError(t *testing.T) {
	w := &failWriter{}
	s := NewScreen(w, 5, 1, TrueColor)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	w.fail = true
	s.Text(0, 0, "a", Default, Default, 0)
	if err := s.Flush(); err == nil {
		t.Fatal("no error")
	}
	if s.valid {
		t.Fatal("state not invalidated")
	}
}

func TestScreenResize(t *testing.T) {
	s, buf := newTest(-3, 5, TrueColor)
	if c, r := s.Size(); c != 0 || r != 5 {
		t.Fatalf("size %d %d", c, r)
	}
	flushOut(t, s, buf)
	s.Text(0, 0, "abc", Default, Default, 0) // no-op on zero width
	s.Resize(100000, 100000)
	if c, r := s.Size(); c != MaxCols || c*r > maxCells {
		t.Fatalf("clamped %d %d", c, r)
	}
	s.Resize(20, 4)
	s.Set(-1, 0, Cell{R: 'x'})
	s.Set(20, 0, Cell{R: 'x'})
	s.Set(0, 4, Cell{R: 'x'})
	if n := s.Text(-1, 0, "日a", Default, Default, 0); n != 3 || s.Get(0, 0).R != ' ' || s.Get(1, 0).R != 'a' {
		t.Fatalf("left clip: %d %+v", n, s.Get(1, 0))
	}
	if s.Get(-1, -1) != blank {
		t.Fatal("Get out of range")
	}
	if got := flushOut(t, s, buf); !strings.HasPrefix(got, repaint) {
		t.Fatalf("resize must repaint: %q", got)
	}
	s.SetProfile(Mono)
	if got := flushOut(t, s, buf); !strings.HasPrefix(got, repaint) || s.Profile() != Mono {
		t.Fatalf("profile change must repaint: %q", got)
	}
}

func TestScreenEnterLeaveTitle(t *testing.T) {
	s, buf := newTest(5, 1, TrueColor)
	if err := s.Enter(); err != nil || !strings.Contains(buf.String(), "\x1b[?1049h") || !strings.Contains(buf.String(), "\x1b[?2004h") {
		t.Fatalf("enter %q", buf.String())
	}
	buf.Reset()
	if err := s.Leave(); err != nil || !strings.HasSuffix(buf.String(), "\x1b[?1049l") {
		t.Fatalf("leave %q", buf.String())
	}
	buf.Reset()
	s.SetTitle("evil\x1b]0;x\x07\x9c\u202etitle\u200f")
	if got, want := buf.String(), "\x1b]0;evil\uFFFD]0;x\uFFFD\uFFFDtitle\a"; got != want {
		t.Fatalf("title\n got %q\nwant %q", got, want)
	}
	buf.Reset()
	s.SetTitle(strings.Repeat("é", 500))
	if got := buf.String(); utf8.RuneCountInString(got) != MaxTitle+5 {
		t.Fatalf("title length %d", utf8.RuneCountInString(got))
	}
	if err := checkOutput(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
}

func TestDetectProfile(t *testing.T) {
	tests := []struct {
		env  map[string]string
		want Profile
	}{
		{map[string]string{}, Colors16},
		{map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, Mono},
		{map[string]string{"TERM": "xterm-256color", "NO_COLOR": ""}, Colors256},
		{map[string]string{"TERM": "dumb", "COLORTERM": "truecolor"}, Mono},
		{map[string]string{"TERM": "xterm", "COLORTERM": "truecolor"}, TrueColor},
		{map[string]string{"TERM": "screen", "COLORTERM": "24bit"}, TrueColor},
		{map[string]string{"WT_SESSION": "abc"}, TrueColor},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM": "xterm"}, TrueColor},
		{map[string]string{"TERM": "xterm-kitty"}, TrueColor},
		{map[string]string{"TERM": "foot"}, TrueColor},
		{map[string]string{"TERM": "screen-256color"}, Colors256},
		{map[string]string{"TERM": "xterm"}, Colors256},
		{map[string]string{"TERM": "linux"}, Colors16},
		{map[string]string{"TERM": "vt100"}, Colors16},
	}
	for _, tt := range tests {
		if got := DetectProfile(func(k string) string { return tt.env[k] }); got != tt.want {
			t.Errorf("%v: got %d want %d", tt.env, got, tt.want)
		}
	}
	if DetectProfile(nil) != Colors16 {
		t.Error("nil getenv")
	}
}

func TestColor(t *testing.T) {
	c := RGB(1, 2, 3)
	if r, g, b, ok := c.RGB(); !ok || r != 1 || g != 2 || b != 3 || c.IsDefault() {
		t.Fatal("RGB")
	}
	if _, ok := c.Index(); ok {
		t.Fatal("RGB has index")
	}
	if i, ok := Indexed(77).Index(); !ok || i != 77 {
		t.Fatal("Indexed")
	}
	if !Default.IsDefault() || RGB(0, 0, 0).IsDefault() || Indexed(0).IsDefault() {
		t.Fatal("IsDefault")
	}
	for _, tt := range []struct {
		r, g, b uint8
		want    uint8
	}{
		{0, 0, 0, 16}, {255, 255, 255, 231}, {128, 128, 128, 244}, {95, 135, 175, 67},
		{255, 0, 0, 196}, {8, 8, 8, 232}, {238, 238, 238, 255}, {3, 3, 3, 16},
	} {
		if got := nearest256(tt.r, tt.g, tt.b); got != tt.want {
			t.Errorf("nearest256(%d,%d,%d) = %d want %d", tt.r, tt.g, tt.b, got, tt.want)
		}
	}
	for i := 0; i < 256; i++ {
		r, g, b := paletteRGB(uint8(i))
		if got := nearest256(r, g, b); i >= 16 && got != uint8(i) {
			t.Errorf("palette %d -> %d", i, got)
		}
		if i < 16 && nearest16(r, g, b, -1) != uint8(i) {
			t.Errorf("ansi %d -> %d", i, nearest16(r, g, b, -1))
		}
	}
}

func TestSafeRune(t *testing.T) {
	bad := []rune{0, 0x1b, '\n', '\t', 0x7f, 0x80, 0x85, 0x9b, 0x9f, 0x2028, 0x2029,
		0x061c, 0x200e, 0x200f, 0x202a, 0x202e, 0x2066, 0x2069, 0x200b, 0x200d, 0xad,
		0xfeff, 0xe0001, 0xd800, 0xdfff, -1, 0x110000, 0xfffe, 0xffff, 0x1fffe, 0xfdd0, 0xfdef}
	for _, r := range bad {
		if SafeRune(r) != Replacement {
			t.Errorf("SafeRune(%U) passed", r)
		}
	}
	good := []rune{' ', 'a', '~', 0xa0, 'é', 0x301, '日', 0x1f600, 0xe000, 0xf8ff, 0x10fffd - 0, Replacement}
	for _, r := range good {
		if SafeRune(r) != r {
			t.Errorf("SafeRune(%U) replaced", r)
		}
	}
}

func TestSafeString(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"", ""},
		{"a\x1b[2Jb", "a\uFFFD[2Jb"},
		{"x\u202ey\u2066z\u200fw", "xyzw"},
		{"zw\u200dj\u00adh", "zwjh"},
		{"\u0301start", "start"},
		{"e\u0301\u0302\u0303\u0304\u0305\u0306", "e\u0301\u0302\u0303\u0304"},
		{"bad\xffutf8", "bad\uFFFDutf8"},
		{"c1\u0085\u009b", "c1\uFFFD\uFFFD"},
		{"tab\there\nnl", "tab\uFFFDhere\uFFFDnl"},
		{"日本", "日本"},
	}
	for _, tt := range tests {
		if got := SafeString(tt.in); got != tt.want {
			t.Errorf("SafeString(%q) = %q want %q", tt.in, got, tt.want)
		}
	}
}

func TestRuneWidth(t *testing.T) {
	for _, tt := range []struct {
		r rune
		w int
	}{{'a', 1}, {'é', 1}, {0x301, 0}, {0x200d, 0}, {'日', 2}, {'ｱ', 1}, {'Ａ', 2}, {0x1f600, 2}, {0xac00, 2}} {
		if got := RuneWidth(tt.r); got != tt.w {
			t.Errorf("RuneWidth(%U) = %d want %d", tt.r, got, tt.w)
		}
	}
}

func TestScreenGapFill(t *testing.T) {
	s, buf := newTest(30, 1, TrueColor)
	s.Text(0, 0, "a b  c       d", Default, Default, 0)
	got := flushOut(t, s, buf)
	if want := repaint + "\x1b[?25l\x1b[1;1Ha b  c\x1b[1;14Hd\x1b[?2026l"; got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
	// A gap drawn with other attributes is not rewritten.
	s.Text(0, 0, "x", Default, Default, AttrBold)
	s.Text(2, 0, "y", Default, Default, AttrBold)
	if got, want := flushOut(t, s, buf), "\x1b[?2026h\x1b[1;1H\x1b[1mx\x1b[1;3Hy\x1b[?2026l"; got != want {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

// TestScreenTextZeroWidth: a zero-width character that is not a mark
// (Hangul medial vowel) joins the previous cell instead of overwriting
// the next one (review nx4 #14.3).
func TestScreenTextZeroWidth(t *testing.T) {
	s, _ := newTest(10, 1, Mono)
	s.Text(0, 0, "AB", 0, 0, 0)
	if n := s.Text(0, 0, "X\u1160", 0, 0, 0); n != 1 {
		t.Fatalf("advance %d", n)
	}
	if c := s.Get(1, 0); c.R != 'B' {
		t.Fatalf("cell 1 clobbered: %q", c.R)
	}
	if c := s.Get(0, 0); c.R != 'X' || c.Comb != "\u1160" {
		t.Fatalf("cell 0: %q %q", c.R, c.Comb)
	}
}
