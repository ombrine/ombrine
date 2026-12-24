package layout

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/css"
	"browser/gfx/text"
)

// unitShape is a font-free shaper for WrapFieldLines tests: every rune is
// one glyph of advance 1 (combining marks 0), cluster = its byte offset.
// It counts the bytes it shaped.
type unitShape struct{ bytes int }

func (u *unitShape) shape(s string) text.Glyphs {
	u.bytes += len(s)
	out := make(text.Glyphs, 0, len(s))
	for i, r := range s {
		adv := 1.0
		if r >= 0x300 && r < 0x370 {
			adv = 0
		}
		out = append(out, text.Glyph{Cluster: i, Advance: adv})
	}
	return out
}

func lineStrings(s string, ls [][2]int) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = s[l[0]:l[1]]
	}
	return out
}

func TestWrapFieldLinesBasics(t *testing.T) {
	bw := FieldWrap{BreakWord: true}
	cases := []struct {
		s    string
		w    float64
		fw   FieldWrap
		want []string
	}{
		{"", 5, bw, []string{""}},
		{"ab cd ef", 5, bw, []string{"ab cd ", "ef"}},
		{"abcdefghij", 4, bw, []string{"abcd", "efgh", "ij"}},
		{"abcdefghij", 4, FieldWrap{}, []string{"abcdefghij"}},
		{"ab abcdefghij x", 4, bw, []string{"ab ", "abcd", "efgh", "ij x"}},
		{"ab abcdefghij x", 4, FieldWrap{}, []string{"ab ", "abcdefghij ", "x"}},
		{"abcdefghij", 4, FieldWrap{NoWrap: true, BreakWord: true}, []string{"abcdefghij"}},
		{"a\n\nbcdef", 2, bw, []string{"a", "", "bc", "de", "f"}},
		{"ab\n", 5, bw, []string{"ab", ""}},
		// grapheme clusters stay whole: e + combining acute
		{"ee\u0301e\u0301e", 2, bw, []string{"ee\u0301", "e\u0301e"}},
		// trailing spaces hang
		{"abcd    efgh", 4, bw, []string{"abcd    ", "efgh"}},
		// break-all breaks letters where the line fills
		{"ab abcdef", 4, FieldWrap{WordBreak: text.WordBreakBreakAll}, []string{"ab a", "bcde", "f"}},
	}
	for _, c := range cases {
		u := &unitShape{}
		got := lineStrings(c.s, WrapFieldLines(c.s, c.w, c.fw, 100, u.shape))
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("WrapFieldLines(%q, %v, %+v) = %q, want %q", c.s, c.w, c.fw, got, c.want)
		}
	}
	// maxLines keeps the first lines
	u := &unitShape{}
	if got := WrapFieldLines(strings.Repeat("a", 100), 10, bw, 3, u.shape); len(got) != 3 || got[2] != [2]int{20, 30} {
		t.Errorf("maxLines 3: %v", got)
	}
	// hostile widths terminate
	for _, w := range []float64{0, -1, 1e300} {
		WrapFieldLines(strings.Repeat("ab ", 50), w, bw, 1000, u.shape)
	}
}

// A long unbroken line is wrapped in linear time: shaped about once, at
// window seams resuming at the unfinished line, with every line full.
func TestWrapFieldLinesLongWordLinear(t *testing.T) {
	for _, n := range []int{10000, 100000, 300000} {
		for _, s := range []string{strings.Repeat("a", n), strings.Repeat("abcdefg ", n/8)} {
			u := &unitShape{}
			t0 := time.Now()
			lines := WrapFieldLines(s, 37, FieldWrap{BreakWord: true}, 1<<30, u.shape)
			el := time.Since(t0)
			if u.bytes > 2*len(s)+fieldWrapWindow {
				t.Errorf("n=%d: shaped %d bytes for %d", n, u.bytes, len(s))
			}
			if el > 2*time.Second {
				t.Errorf("n=%d: %v", n, el)
			}
			at := 0
			for i, l := range lines {
				if l[0] != at {
					t.Fatalf("n=%d: line %d starts at %d, want %d", n, i, l[0], at)
				}
				at = l[1]
				w := utf8.RuneCountInString(strings.TrimRight(s[l[0]:l[1]], " "))
				if w > 37 || (i < len(lines)-1 && w < 37-8) {
					t.Fatalf("n=%d: line %d width %d", n, i, w)
				}
			}
			if at != len(s) {
				t.Fatalf("n=%d: lines end at %d of %d", n, at, len(s))
			}
		}
	}
	// without break-word, a word longer than a window still ends lines
	u := &unitShape{}
	s := strings.Repeat("a", 3*fieldWrapWindow+5)
	lines := WrapFieldLines(s, 10, FieldWrap{}, 1<<30, u.shape)
	if len(lines) == 0 || lines[len(lines)-1][1] != len(s) || len(lines) > 5 {
		t.Errorf("unbreakable long word: %d lines", len(lines))
	}
}

func TestFieldWrapOfTextareaDefault(t *testing.T) {
	p := layoutHTML(t, reset+`<textarea id=a></textarea><textarea id=b wrap=off></textarea><textarea id=c style="word-break:break-all;overflow-wrap:normal"></textarea>`, 400, 300)
	fw := func(id string) FieldWrap { return FieldWrapOf(p.tr.BoxOf(p.doc.GetElementByID(id)).Style) }
	if got := fw("a"); got != (FieldWrap{BreakWord: true}) {
		t.Errorf("textarea: %+v", got)
	}
	if got := fw("b"); !got.NoWrap || got.BreakWord {
		t.Errorf("textarea wrap=off: %+v", got)
	}
	if got := fw("c"); got != (FieldWrap{WordBreak: text.WordBreakBreakAll}) {
		t.Errorf("break-all: %+v", got)
	}
	_ = css.OverflowWrapNormal
}

// Painting a textarea holding one 10,000-character unbroken line wraps
// it into many lines quickly (it used to stay one clipped line; the
// engine's caret geometry was quadratic, see engine TestTextareaLongUnbrokenLine).
func TestTextareaLongWordWrapPaint(t *testing.T) {
	long := strings.Repeat("a", 10000)
	pt := layoutHTML(t, reset+`<textarea id=t style="width:200px;height:100px">`+long+`</textarea>`, 400, 300)
	b := pt.tr.BoxOf(pt.doc.GetElementByID("t"))
	p := &painter{t: pt.tr}
	t0 := time.Now()
	lines := wrapText(p, b.Style, long, 196, maxWrapLines)
	el := time.Since(t0)
	t.Logf("10k-char word: %d lines in %v", len(lines), el)
	if len(lines) < 50 || strings.Join(lines, "") != long {
		t.Errorf("%d lines", len(lines))
	}
	for i, l := range lines[:len(lines)-1] {
		if w := p.labelWidth(b.Style, l); w > 196+0.01 || w < 196-20 {
			t.Fatalf("line %d width %v", i, w)
		}
	}
	if el > 2*time.Second {
		t.Errorf("too slow: %v", el)
	}
}
