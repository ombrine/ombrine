package ui

import (
	"math"
	"strings"

	"browser/internal/geom"
)

// Chrome controls sized to their translated labels. A button or a label
// column has a minimum width (the English design) and grows with its
// label, so French, German or Russian text fits instead of being elided;
// a row of buttons that no longer fits its space stacks them, one per
// line, rather than cutting a label.

// fitW is the width of a control whose label is s: the label plus pad on
// each side, at least minW.
func fitW(p *painter, s string, minW, pad float64) float64 {
	return math.Max(minW, math.Ceil(p.measure(s)+2*pad))
}

// labelColW is the width of a label column holding labels: the widest
// label plus gap, at least minW and at most maxW.
func labelColW(p *painter, labels []string, minW, gap, maxW float64) float64 {
	w := minW
	for _, s := range labels {
		w = math.Max(w, math.Ceil(p.measure(s)+gap))
	}
	return math.Max(minW, math.Min(w, maxW))
}

// btnRow lays out a row of buttons between left and right with its top
// at y. labels[0] is the rightmost (primary) button, labels[1] the one
// left of it, and so on; each is fitW(label, minW, pad) wide, gap apart.
// When the row is wider than right-left, the buttons stack instead, each
// as wide as the space, labels[0] on top, vgap apart. It returns the
// rectangles in the order of labels and the y below the last one.
func btnRow(p *painter, labels []string, minW, h, pad, gap, vgap, left, right, y float64) ([]geom.Rect, float64) {
	mins := make([]float64, len(labels))
	for i := range mins {
		mins[i] = minW
	}
	return btnRowMin(p, labels, mins, h, pad, gap, vgap, left, right, y)
}

// btnRowMin is btnRow with a minimum width per button.
func btnRowMin(p *painter, labels []string, mins []float64, h, pad, gap, vgap, left, right, y float64) ([]geom.Rect, float64) {
	ws := make([]float64, len(labels))
	total := 0.0
	for i, s := range labels {
		ws[i] = fitW(p, s, mins[i], pad)
		total += ws[i]
		if i > 0 {
			total += gap
		}
	}
	rs := make([]geom.Rect, len(labels))
	if total <= right-left+0.5 || len(labels) < 2 {
		x := right
		for i, w := range ws {
			w = math.Min(w, right-left)
			rs[i] = geom.RectXYWH(x-w, y, w, h)
			x -= w + gap
		}
		return rs, y + h
	}
	for i := range labels {
		rs[i] = geom.RectXYWH(left, y, right-left, h)
		y += h + vgap
	}
	return rs, y - vgap
}

// wrapLines breaks s into lines at most w wide, at spaces (a word wider
// than a line, or a run of CJK text, is broken between characters), at
// most n lines (at least one); the last line of a longer text ends with
// "…". Newlines start new lines.
func wrapLines(p *painter, s string, w float64, n int) []string {
	n = max(n, 1)
	s = clipRunes(s, maxPaintRunes) // draw.go
	var out []string
	full := func() bool { return len(out) > n }
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			if full() {
				break
			}
			cand := word
			if line != "" {
				cand = line + " " + word
			}
			if p.measure(cand) <= w {
				line = cand
				continue
			}
			if line != "" {
				out = append(out, line)
				line = ""
			}
			// break a word wider than the line between characters
			r := []rune(word)
			for len(r) > 1 && p.measure(string(r)) > w && !full() {
				lo, hi := 1, len(r)-1 // the longest prefix that fits (at least a rune)
				for lo < hi {
					if mid := (lo + hi + 1) / 2; p.measure(string(r[:mid])) <= w {
						lo = mid
					} else {
						hi = mid - 1
					}
				}
				out = append(out, string(r[:lo]))
				r = r[lo:]
			}
			line = string(r)
		}
		if full() {
			break
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return []string{""}
	}
	if len(out) > n {
		out = out[:n]
		out[n-1] += " …"
	}
	return out
}

// textElided, when set (tests only), is called by painter.text for every
// string it elides to fit maxW: a label wider than its control.
var textElided func(s string, w, maxW float64)
