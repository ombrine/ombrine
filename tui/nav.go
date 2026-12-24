package tui

import (
	"sort"

	"browser/textgrid"
	"browser/tui/vt"
)

// visualOrder returns the indices of the elements that have cells,
// sorted top to bottom, left to right.
func visualOrder(g *textgrid.Grid) []int {
	var out []int
	for i := range g.Elems {
		if len(g.Elems[i].Rects) > 0 {
			out = append(out, i)
		}
	}
	sort.SliceStable(out, func(x, y int) bool {
		a, b := g.Elems[out[x]].Rects[0], g.Elems[out[y]].Rects[0]
		if a.R0 != b.R0 {
			return a.R0 < b.R0
		}
		return a.C0 < b.C0
	})
	return out
}

func (a *app) elem(i int) *textgrid.Elem {
	if a.grid == nil || i < 0 || i >= len(a.grid.Elems) {
		return nil
	}
	return &a.grid.Elems[i]
}

func (a *app) setCur(i int) {
	a.scrollFocus = false
	a.hasWantCol = false
	if e := a.elem(i); e != nil {
		a.cur, a.curNode = i, e.Node
		return
	}
	a.cur, a.curNode = -1, nil
}

// visible reports whether element i has a cell in the page area.
func (a *app) visible(i int) bool {
	e := a.elem(i)
	if e == nil {
		return false
	}
	for _, r := range e.Rects {
		if r.R1 > a.top && r.R0 < a.top+a.pageRows() {
			return true
		}
	}
	return false
}

// firstVisible makes the first (dir > 0) or last visible element current
// (none: no current element).
func (a *app) firstVisible(dir int) {
	n := len(a.order)
	for k := 0; k < n; k++ {
		j := k
		if dir < 0 {
			j = n - 1 - k
		}
		if a.visible(a.order[j]) {
			a.setCur(a.order[j])
			return
		}
	}
	a.setCur(-1)
}

// initialFocus selects the element a newly shown page starts on: the
// first visible one, passing over links marked aria-current="page"
// (a nav's item for the page itself; none when only those are visible).
// Moving with the keys may still select them.
func (a *app) initialFocus() {
	for _, i := range a.order {
		if a.visible(i) && !a.elem(i).Current {
			a.setCur(i)
			return
		}
	}
	a.setCur(-1)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// rectMid returns the horizontal midpoint column of r.
func rectMid(r textgrid.Rect) int {
	if r.C1 <= r.C0 {
		return r.C0
	}
	return r.C0 + (r.C1-r.C0-1)/2
}

// colDist returns the horizontal distance from col to [c0, c1) (0 inside).
func colDist(col, c0, c1 int) int {
	if col < c0 {
		return c0 - col
	}
	if c1 > c0 && col >= c1 {
		return col - (c1 - 1)
	}
	return 0
}

// edgeRect returns the rect of e closest to the exit edge in vertical
// direction dir (> 0: bottom-most row; < 0: top-most row).
func edgeRect(e *textgrid.Elem, dir int) textgrid.Rect {
	best := e.Rects[0]
	for _, r := range e.Rects[1:] {
		if dir > 0 {
			if r.R1 > best.R1 || (r.R1 == best.R1 && r.C0 < best.C0) {
				best = r
			}
		} else {
			if r.R0 < best.R0 || (r.R0 == best.R0 && r.C0 < best.C0) {
				best = r
			}
		}
	}
	return best
}

// revealHoriz scrolls horizontally if r is off screen.
func (a *app) revealHoriz(r textgrid.Rect) {
	if r.C0 < a.left {
		a.left = max(0, r.C0-a.cols/4)
		a.clampScroll()
	} else if r.C1 > a.left+a.cols {
		if r.C1-r.C0 <= a.cols {
			a.left = max(0, r.C1-a.cols)
		} else {
			a.left = max(0, r.C0-a.cols/4)
		}
		a.clampScroll()
	}
}

// moveHoriz moves focus to the nearest focusable element on the same row
// in direction dir (-1: left, +1: right). At the row's ends it does nothing.
func (a *app) moveHoriz(dir int) {
	if a.grid == nil || dir == 0 {
		return
	}
	cur := a.elem(a.cur)
	if cur == nil || len(cur.Rects) == 0 || !a.visible(a.cur) {
		return
	}
	best := -1
	var bestRect textgrid.Rect
	bestGap, bestSpan, bestRow := 0, 0, 0
	for _, j := range a.order {
		if j == a.cur {
			continue
		}
		e := &a.grid.Elems[j]
		for _, rc := range cur.Rects {
			for _, rj := range e.Rects {
				if rj.R0 >= rc.R1 || rc.R0 >= rj.R1 {
					continue // not on the same row
				}
				var gap, span int
				if dir > 0 {
					if rj.C0 <= rc.C0 {
						continue
					}
					gap = max(0, rj.C0-rc.C1)
					span = rj.C0 - rc.C0
				} else {
					if rj.C0 >= rc.C0 {
						continue
					}
					gap = max(0, rc.C0-rj.C1)
					span = rc.C0 - rj.C0
				}
				ovRow := max(rc.R0, rj.R0)
				if best < 0 || gap < bestGap || (gap == bestGap && (span < bestSpan || (span == bestSpan && ovRow < bestRow))) {
					best = j
					bestRect = rj
					bestGap, bestSpan, bestRow = gap, span, ovRow
				}
			}
		}
	}
	if best < 0 {
		return
	}
	a.setCur(best)
	a.revealHoriz(bestRect)
}

// findVert finds the nearest focusable element on the closest row above
// (dir < 0) or below (dir > 0) within [minRow, maxRow). When curIdx >= 0,
// only rows strictly beyond refRow are considered; otherwise any visible
// row is eligible (topmost for dir > 0, bottommost for dir < 0).
func (a *app) findVert(dir, curIdx, refRow, minRow, maxRow, want int, useWant bool) (int, textgrid.Rect) {
	best := -1
	var bestRect textgrid.Rect
	bestRow, bestDist, bestMid, bestC0 := 0, 0, 0, 0
	for _, j := range a.order {
		if j == curIdx {
			continue
		}
		e := &a.grid.Elems[j]
		for _, rj := range e.Rects {
			var row int
			if curIdx >= 0 {
				if dir > 0 {
					row = rj.R0
					if row <= refRow || row < minRow || row >= maxRow {
						continue
					}
				} else {
					row = rj.R1 - 1
					if row >= refRow || row < minRow || row >= maxRow {
						continue
					}
				}
			} else {
				if rj.R1 <= minRow || rj.R0 >= maxRow {
					continue
				}
				if dir > 0 {
					row = max(rj.R0, minRow)
				} else {
					row = min(rj.R1-1, maxRow-1)
				}
			}
			var closerRow, sameRow bool
			if best < 0 {
				closerRow = true
			} else if dir > 0 {
				closerRow = row < bestRow
				sameRow = row == bestRow
			} else {
				closerRow = row > bestRow
				sameRow = row == bestRow
			}
			if !closerRow && !sameRow {
				continue
			}
			dist, mid := 0, 0
			if useWant {
				dist = colDist(want, rj.C0, rj.C1)
				mid = absInt(want - rectMid(rj))
			}
			betterCol := false
			if sameRow {
				if useWant {
					betterCol = dist < bestDist || (dist == bestDist && (mid < bestMid || (mid == bestMid && rj.C0 < bestC0)))
				} else {
					betterCol = rj.C0 < bestC0
				}
			}
			if closerRow || betterCol {
				best = j
				bestRect = rj
				bestRow, bestDist, bestMid, bestC0 = row, dist, mid, rj.C0
			}
		}
	}
	return best, bestRect
}

func (a *app) focusVert(i int, r textgrid.Rect, want int, useWant bool) {
	a.setCur(i)
	if useWant {
		a.wantCol, a.hasWantCol = want, true
	}
	if e := a.elem(i); e != nil && len(e.Rects) > 0 {
		b := e.Bounds()
		rows := a.pageRows()
		if b.R1-b.R0 <= rows {
			if b.R0 < a.top {
				a.scrollTo(b.R0)
			} else if b.R1 > a.top+rows {
				a.scrollTo(b.R1 - rows)
			}
		}
	}
	a.revealHoriz(r)
}

// move moves focus vertically to the nearest focusable element on the
// closest row above (dir < 0) or below (dir > 0), keeping a desired
// column across consecutive vertical moves. When no target exists in
// that direction within the viewport, it scrolls by one line and
// focuses a newly revealed target if one appeared.
func (a *app) move(dir int) {
	if a.grid == nil || dir == 0 {
		return
	}
	rows := a.pageRows()
	want, useWant := a.wantCol, a.hasWantCol
	curIdx := -1
	refRow := 0
	if cur := a.elem(a.cur); cur != nil && len(cur.Rects) > 0 && a.visible(a.cur) {
		curIdx = a.cur
		b := cur.Bounds()
		if dir > 0 {
			refRow = b.R1 - 1
		} else {
			refRow = b.R0
		}
		if !useWant {
			want = rectMid(edgeRect(cur, dir))
			useWant = true
		}
	}

	if best, bestRect := a.findVert(dir, curIdx, refRow, a.top, a.top+rows, want, useWant); best >= 0 {
		a.focusVert(best, bestRect, want, useWant)
		return
	}

	oldTop := a.top
	a.scrollTo(a.top + dir)
	if a.top == oldTop {
		return
	}

	if best, bestRect := a.findVert(dir, curIdx, refRow, a.top, a.top+rows, want, useWant); best >= 0 {
		a.focusVert(best, bestRect, want, useWant)
		return
	}

	if a.cur >= 0 && !a.visible(a.cur) {
		a.cur, a.curNode = -1, nil
		a.scrollFocus = false
	}
	if useWant {
		a.wantCol, a.hasWantCol = want, true
	}
}

// tab goes to the next or previous element in document order and
// scrolls it into view.
func (a *app) tab(dir int) {
	if a.grid == nil || len(a.order) == 0 {
		return
	}
	n := len(a.grid.Elems)
	i := a.cur
	for k := 0; k < n; k++ {
		i += dir
		if i < 0 {
			i = n - 1
		} else if i >= n {
			i = 0
		}
		if len(a.grid.Elems[i].Rects) > 0 {
			a.setCur(i)
			a.reveal(i)
			return
		}
	}
}

// reveal scrolls element i into view.
func (a *app) reveal(i int) {
	e := a.elem(i)
	if e == nil || len(e.Rects) == 0 {
		return
	}
	r := e.Rects[0]
	if r.R0 < a.top {
		a.scrollTo(max(0, r.R0-a.pageRows()/3))
	} else if r.R0 >= a.top+a.pageRows() {
		a.scrollTo(r.R0 - a.pageRows()/3)
	}
	if r.C0 < a.left || r.C0 >= a.left+a.cols {
		a.left = max(0, r.C0-a.cols/4)
		a.clampScroll()
	}
}

// scrollBy scrolls by n rows; a current element that leaves the screen
// is replaced by the first visible one.
func (a *app) scrollBy(n int) {
	a.scrollTo(a.top + n)
	if a.cur >= 0 && !a.visible(a.cur) {
		if n > 0 {
			a.firstVisible(1)
		} else {
			a.firstVisible(-1)
		}
		if a.cur >= 0 {
			a.scrollFocus = true
		}
	}
}

// elemAt returns the element whose cells include screen cell (x, y).
func (a *app) elemAt(x, y int) int {
	top := a.pageTop()
	if a.grid == nil || y < top || y >= top+a.pageRows() {
		return -1
	}
	c := a.grid.At(x+a.left, y-top+a.top)
	return int(c.Elem) - 1
}

// mouse handles a mouse event.
func (a *app) mouse(ev vt.Event) {
	horiz := func(n int) {
		a.left = max(0, a.left+n)
		a.clampScroll()
	}
	switch {
	case ev.Button == vt.MouseWheelUp && ev.Mod&vt.ModShift != 0, ev.Button == vt.MouseWheelLeft:
		horiz(-8)
		return
	case ev.Button == vt.MouseWheelDown && ev.Mod&vt.ModShift != 0, ev.Button == vt.MouseWheelRight:
		horiz(8)
		return
	case ev.Button == vt.MouseWheelUp:
		a.scrollBy(-3)
		return
	case ev.Button == vt.MouseWheelDown:
		a.scrollBy(3)
		return
	}
	if ev.Action != vt.MousePress {
		return
	}
	if ev.Y == 1 && a.pageTop() == 2 {
		// the tab bar: left click switches, middle click closes
		if i := a.tabAt(ev.X); i >= 0 {
			if ev.Button == vt.MouseMiddle {
				a.closeTab(i)
			} else if ev.Button == vt.MouseLeft {
				a.switchTab(i)
			}
		}
		return
	}
	i := a.elemAt(ev.X, ev.Y)
	if i < 0 {
		return
	}
	switch ev.Button {
	case vt.MouseLeft:
		a.setCur(i)
		a.activate()
	case vt.MouseMiddle:
		// a link in a new background tab, as in graphical browsers
		a.setCur(i)
		if e := a.elem(i); e != nil && e.Kind == textgrid.ElemLink {
			a.openLinkInTab()
		}
	}
}
