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

// orderPos returns the position of element i in the visual order (-1).
func (a *app) orderPos(i int) int {
	for k, j := range a.order {
		if j == i {
			return k
		}
	}
	return -1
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

// move goes to the next (dir 1) or previous (-1) element in visual
// order, lynx style: an element on screen or within half a page is
// selected (scrolling it into view); otherwise the page scrolls by half
// a page.
func (a *app) move(dir int) {
	if a.grid == nil {
		return
	}
	half := max(1, a.pageRows()/2)
	if a.cur < 0 || !a.visible(a.cur) {
		// nothing selected on screen: the first one in that direction
		a.firstVisible(dir)
		if a.cur >= 0 {
			return
		}
		a.scrollTo(a.top + dir*half)
		a.firstVisible(dir)
		return
	}
	k := a.orderPos(a.cur)
	next := k + dir
	if k < 0 || next < 0 || next >= len(a.order) {
		// no more elements: scroll
		a.scrollTo(a.top + dir*half)
		return
	}
	j := a.order[next]
	r := a.grid.Elems[j].Rects[0]
	switch {
	case a.visible(j):
		a.setCur(j)
	case dir > 0 && r.R0 < a.top+a.pageRows()+half:
		a.setCur(j)
		a.scrollTo(r.R1 - a.pageRows())
	case dir < 0 && r.R1 > a.top-half:
		a.setCur(j)
		a.scrollTo(r.R0)
	default:
		a.scrollTo(a.top + dir*half)
		if a.visible(j) {
			a.setCur(j)
		}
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
