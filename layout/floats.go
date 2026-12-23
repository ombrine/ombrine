package layout

import (
	"math"

	"browser/css"
)

// bfc holds the floats of a block formatting context, in the BFC root's
// border-box coordinates (margin boxes).
//
// Queries are answered from a pruned list: floats are always placed at or
// below the top of every earlier float (§9.5.1 rule 5), so floats whose
// bottom is above that line (liveY) can only matter to queries above it.
// Without the pruning, n floats cost O(n²) (100k 1px floats: 22s).
type bfc struct {
	floats []fl

	// summaries of floats[:sumN] (see sync); truncate resets them
	sumN       int
	maxTop     float64 // highest float top edge (rule 5 floor); -Inf if none
	botL, botR float64 // lowest left / right float bottom edge; -Inf if none
	liveY      float64 // floats with bottom <= liveY are not in live
	live       []fl    // floats with bottom > liveY, in insertion order

	// qMin is the highest (smallest) y of the float queries made since
	// the innermost open layoutStart on this BFC (incremental.go: a
	// non-BFC box is cached when no float reaches down to its queries).
	qMin float64
}

// noteQuery records a float query at y (incremental layout, qMin): also
// made when the BFC has no floats, whose answer a cached layout reuses.
func (f *bfc) noteQuery(y float64) {
	if f != nil && y < f.qMin {
		f.qMin = y
	}
}

// maxBottom returns the lowest float bottom edge (-Inf without floats).
func (f *bfc) maxBottom() float64 {
	f.sync()
	return math.Max(f.botL, f.botR)
}

type fl struct {
	x, y, w, h float64 // margin box
	left       bool
}

const maxFloats = 10000

// truncate drops the floats added after the first n (layout retries).
func (f *bfc) truncate(n int) {
	if n < len(f.floats) {
		f.floats = f.floats[:n]
		f.sumN = -1
	}
}

// sync brings the summaries up to date with f.floats.
func (f *bfc) sync() {
	if f.sumN == len(f.floats) && f.sumN != 0 {
		return
	}
	if f.sumN <= 0 || f.sumN > len(f.floats) {
		f.sumN = 0
		f.maxTop, f.botL, f.botR = math.Inf(-1), math.Inf(-1), math.Inf(-1)
		f.liveY = math.Inf(-1)
		f.live = f.live[:0]
	}
	for _, p := range f.floats[f.sumN:] {
		f.maxTop = math.Max(f.maxTop, p.y)
		if p.left {
			f.botL = math.Max(f.botL, p.y+p.h)
		} else {
			f.botR = math.Max(f.botR, p.y+p.h)
		}
		if p.y+p.h > f.liveY {
			f.live = append(f.live, p)
		}
	}
	f.sumN = len(f.floats)
	// prune once the floor moved well past the pruned line
	if f.maxTop > f.liveY && len(f.live) > 64 {
		f.liveY = f.maxTop
		k := 0
		for _, p := range f.live {
			if p.y+p.h > f.liveY {
				f.live[k] = p
				k++
			}
		}
		f.live = f.live[:k]
	}
}

// candidates returns the floats that may matter to a query at or below y
// (exclusive of floats whose bottom is <= y).
func (f *bfc) candidates(y float64) []fl {
	f.sync()
	if y >= f.liveY {
		return f.live
	}
	return f.floats
}

func (f *bfc) bottom(clear css.Clear) float64 {
	f.sync()
	y := math.Inf(-1)
	if clear == css.ClearBoth || clear == css.ClearLeft {
		y = math.Max(y, f.botL)
	}
	if clear == css.ClearBoth || clear == css.ClearRight {
		y = math.Max(y, f.botR)
	}
	return y
}

// band returns the horizontal space [left, right] available at vertical
// band [y, y+h) within container edges [x0, x1].
func (f *bfc) band(y, h, x0, x1 float64) (float64, float64) {
	f.noteQuery(y)
	left, right := x0, x1
	if h <= 0 {
		h = 0.01
	}
	for _, p := range f.candidates(y) {
		if p.y+p.h <= y || p.y >= y+h || p.h <= 0 {
			continue
		}
		if p.left {
			left = math.Max(left, p.x+p.w)
		} else {
			right = math.Min(right, p.x)
		}
	}
	return left, right
}

// nextEdge returns the smallest float bottom edge > y (or +Inf).
func (f *bfc) nextEdge(y float64) float64 {
	f.noteQuery(y)
	best := math.Inf(1)
	for _, p := range f.candidates(y) {
		b := p.y + p.h
		if b > y && b < best {
			best = b
		}
	}
	return best
}

// hasFloatsBelow reports whether any float extends below y.
func (f *bfc) hasFloatsBelow(y float64) bool {
	f.noteQuery(y)
	f.sync()
	return math.Max(f.botL, f.botR) > y
}

// place positions a float with margin box w×h, never above minY nor above
// the top of earlier floats, within container edges [x0, x1]. Returns the
// margin-box origin.
func (f *bfc) place(w, h float64, left bool, minY, x0, x1 float64) (float64, float64) {
	f.sync()
	y := math.Max(minY, f.maxTop) // §9.5.1 rule 5
	for i := 0; i < len(f.floats)+2; i++ {
		l, r := f.band(y, h, x0, x1)
		if r-l >= w-0.01 || (l == x0 && r == x1) {
			x := l
			if !left {
				x = r - w
			}
			f.add(fl{x, y, w, h, left})
			return x, y
		}
		ny := f.nextEdge(y)
		if math.IsInf(ny, 1) {
			break
		}
		y = ny
	}
	x := x0
	if !left {
		x = x1 - w
	}
	f.add(fl{x, y, w, h, left})
	return x, y
}

func (f *bfc) add(p fl) {
	if len(f.floats) < maxFloats {
		f.floats = append(f.floats, p)
	}
}
