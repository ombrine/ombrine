package layout

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/gfx/text"
)

// FieldWrap says how a multi-line form control (textarea) soft-wraps its
// value. Painting (wrapText) and the engine's caret geometry share
// WrapFieldLines so the caret lands on the painted lines.
type FieldWrap struct {
	// NoWrap: text-wrap-mode nowrap (white-space: pre, textarea
	// wrap=off): lines end only at newlines.
	NoWrap bool
	// BreakWord: overflow-wrap break-word/anywhere or word-break
	// break-word (the UA default of textarea): a word wider than the
	// line is broken between grapheme clusters once it starts a line.
	BreakWord bool
	// WordBreak is the UAX #14 word-break option (break-all, keep-all).
	WordBreak text.WordBreak
}

// FieldWrapOf returns the wrapping of a field with computed style cs.
func FieldWrapOf(cs *css.ComputedStyle) FieldWrap {
	var fw FieldWrap
	if cs == nil {
		return fw
	}
	fw.NoWrap = cs.TextWrapMode != css.TextWrapModeWrap
	fw.BreakWord = cs.OverflowWrap != css.OverflowWrapNormal || cs.WordBreak == css.WordBreakBreakWord
	switch cs.WordBreak {
	case css.WordBreakBreakAll:
		fw.WordBreak = text.WordBreakBreakAll
	case css.WordBreakKeepAll:
		fw.WordBreak = text.WordBreakKeepAll
	}
	return fw
}

// fieldWrapWindow bounds the bytes of one paragraph shaped and segmented
// at once: a longer line is wrapped window by window (resuming at the
// start of the unfinished line), keeping memory bounded.
const fieldWrapWindow = 1 << 16

// WrapFieldLines splits s into the visual lines of a multi-line form
// control of content width w: byte ranges [start,end) of s, at most
// maxLines of them (the first ones). Lines end at newlines (not part of
// any line) and, greedily, at UAX #14 break opportunities, trailing
// spaces hanging; with fw.BreakWord a word that alone overflows the line
// is broken between grapheme clusters. shape shapes a piece of s; each
// paragraph is shaped once (per window) and line widths are sums of its
// glyph advances, so the cost is linear in len(s).
func WrapFieldLines(s string, w float64, fw FieldWrap, maxLines int, shape func(string) text.Glyphs) [][2]int {
	if maxLines < 1 {
		maxLines = 1
	}
	var out [][2]int
	start := 0
	for {
		end := len(s)
		nl := strings.IndexByte(s[start:], '\n')
		if nl >= 0 {
			end = start + nl
		}
		out = wrapFieldPara(out, s, start, end, w, fw, maxLines, shape)
		if len(out) >= maxLines || nl < 0 {
			if len(out) > maxLines {
				out = out[:maxLines]
			}
			return out
		}
		start = end + 1
	}
}

// wrapFieldPara appends the lines of the paragraph s[a:b] (no newline).
func wrapFieldPara(out [][2]int, s string, a, b int, w float64, fw FieldWrap, maxLines int, shape func(string) text.Glyphs) [][2]int {
	if a >= b || fw.NoWrap || shape == nil {
		return append(out, [2]int{a, b})
	}
	first := len(out)
	pos := a
	for pos < b && len(out) < maxLines {
		we := b
		if we-pos > fieldWrapWindow {
			we = fieldWrapSeam(s, pos, pos+fieldWrapWindow)
		}
		final := we == b
		next := wrapFieldWindow(&out, s[pos:we], pos, final, w, fw, maxLines, shape)
		if final {
			break
		}
		if next <= pos {
			// no line ended in the whole window (an overflowing word
			// without break-word): end one at the seam
			out = append(out, [2]int{pos, we})
			next = we
		}
		pos = next
	}
	if len(out) == first {
		out = append(out, [2]int{a, b})
	}
	return out
}

// fieldWrapSeam returns a cut point near i (lo < result <= i) for a
// window: after a space if one is close, else at a rune start that does
// not begin with a combining mark or joiner.
func fieldWrapSeam(s string, lo, i int) int {
	if k := strings.LastIndexByte(s[max(lo, i-1024):i], ' '); k >= 0 {
		return max(lo, i-1024) + k + 1
	}
	for j := 0; j < 64 && i > lo+1; j++ {
		for i > lo+1 && !utf8.RuneStart(s[i]) {
			i--
		}
		r, _ := utf8.DecodeRuneInString(s[i:])
		pr, _ := utf8.DecodeLastRuneInString(s[lo:i])
		if !unicode.Is(unicode.M, r) && r != 0x200D && pr != 0x200D && !(r >= 0xFE00 && r <= 0xFE0F) {
			break
		}
		i--
	}
	for i > lo+1 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// wrapFieldWindow wraps seg (at byte offset base in the value), appending
// the finished lines to *out. In the last window of a paragraph the last
// line is appended too; otherwise the start (absolute) of the unfinished
// line is returned for the next window to resume from.
func wrapFieldWindow(out *[][2]int, seg string, base int, final bool, w float64, fw FieldWrap, maxLines int, shape func(string) text.Glyphs) int {
	n := len(seg)
	// cum[i] = advance of seg[:i]: glyph advances summed per cluster
	cum := make([]float64, n+1)
	for _, g := range shape(seg) {
		c := g.Cluster
		if c < 0 {
			c = 0
		} else if c >= n {
			c = n - 1
		}
		cum[c+1] += g.Advance
	}
	for i := 1; i <= n; i++ {
		cum[i] += cum[i-1]
	}
	const eps = 1e-6
	fits := func(i, j int) bool { // seg[i:j] without trailing spaces fits
		for j > i && seg[j-1] == ' ' {
			j--
		}
		return cum[j]-cum[i] <= w+eps
	}
	full := func() bool { return len(*out) >= maxLines }
	emit := func(i, j int) { *out = append(*out, [2]int{base + i, base + j}) }
	// split breaks seg[i:j] (trailing spaces excluded) between grapheme
	// clusters into full lines, at least one cluster each, and returns
	// the start of the last piece (which fits, unless one cluster is
	// wider than the line)
	split := func(i, j int) int {
		for j > i && seg[j-1] == ' ' {
			j--
		}
		cur, prev := i, i
		for _, g := range text.GraphemeBoundaries(seg[i:j]) {
			g += i
			if g <= cur {
				continue
			}
			if cum[g]-cum[cur] > w+eps && prev > cur {
				emit(cur, prev)
				cur = prev
				if full() {
					break
				}
			}
			prev = g
		}
		return cur
	}
	ls, lastFit := 0, -1
	bs := text.LineBreaks(seg, text.LineBreakOptions{WordBreak: fw.WordBreak})
	for bi := 0; bi < len(bs) && !full(); {
		o := bs[bi].Pos
		if !final && o >= n {
			// the window's end is not a break opportunity: finish the
			// lines a long word fills before the next window resumes
			if fw.BreakWord && !fits(ls, n) {
				if lastFit > ls {
					emit(ls, lastFit)
					ls = lastFit
				}
				if !full() && !fits(ls, n) {
					ls = split(ls, n)
				}
			}
			break
		}
		if o <= ls {
			bi++
			continue
		}
		if fits(ls, o) {
			lastFit = o
			bi++
			continue
		}
		if lastFit > ls {
			emit(ls, lastFit)
			ls, lastFit = lastFit, -1
			continue // o again, from the new line start
		}
		// seg[ls:o] alone overflows the line
		bi++
		if !fw.BreakWord {
			emit(ls, o)
			ls = o
			continue
		}
		ls, lastFit = split(ls, o), o
	}
	if !final || full() {
		return base + ls
	}
	// the last opportunity (n) was handled: seg[ls:n] fits or cannot break
	if ls < n {
		emit(ls, n)
	}
	return base + n
}
