package tui

import (
	"strconv"
	"strings"

	"browser/dom"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

// Link hints (vimium style): f labels every link and field on the screen
// with letters from the home row; typing a label follows that link (or
// presses, toggles or edits the field). Typing a digit first switches to
// numbers (1, 2, ... in reading order; Enter or a number that no other
// starts with follows). F opens the link in a new background tab.
// Esc cancels, Backspace takes back a key.

const hintAlphabet = "asdfghjkl"

// maxHints bounds the labelled elements (the screen holds few more).
const maxHints = 2000

type hintMode struct {
	newTab  bool
	elems   []int       // element indices, reading order (-1: gone)
	nodes   []*dom.Node // their nodes: a new grid is mapped by node
	letters []string
	typed   string
	numeric bool
}

// hintLabels returns n labels of equal length over alphabet (no label
// is a prefix of another).
func hintLabels(n int, alphabet string) []string {
	k := len(alphabet)
	l := 1
	for p := k; p < n && l < 8; p *= k {
		l++
	}
	out := make([]string, n)
	for i := range out {
		b := make([]byte, l)
		v := i
		for j := l - 1; j >= 0; j-- {
			b[j] = alphabet[v%k]
			v /= k
		}
		out[i] = string(b)
	}
	return out
}

func (a *app) startHints(newTab bool) {
	elems, nodes := a.hintTargets(newTab)
	if len(elems) == 0 {
		a.setStatus(i18n.T("tui.hints.no_links", "no links on the screen"), true)
		return
	}
	a.hints = &hintMode{newTab: newTab, elems: elems, nodes: nodes, letters: hintLabels(len(elems), hintAlphabet)}
	msg := i18n.T("tui.hints.follow", "Hints: type a label to follow (digits: by number), Esc cancels")
	if newTab {
		msg = i18n.T("tui.hints.new_tab", "Hints: type a label to open in a new tab (digits: by number), Esc cancels")
	}
	a.status, a.statusErr, a.statusTill = msg, false, timeZero
}

// hintTargets returns the elements on the screen that get hints, in
// reading order, with their nodes.
func (a *app) hintTargets(newTab bool) (elems []int, nodes []*dom.Node) {
	if a.grid == nil {
		return nil, nil
	}
	for _, i := range a.order {
		if len(elems) >= maxHints {
			break
		}
		e := a.elem(i)
		if e == nil || newTab && e.Kind != textgrid.ElemLink {
			continue
		}
		if _, _, ok := a.hintSpot(e); !ok {
			continue // not on the screen (below, above, or right or left of it)
		}
		elems = append(elems, i)
		nodes = append(nodes, e.Node)
	}
	return elems, nodes
}

// refreshHints follows a new grid of the same document (scripts changed
// the page while the hints were up): a hint keeps its element, found by
// node, never the index it had (that may now be another element: a
// banner inserted before it). With nothing typed yet the hints are made
// again for what is on the screen now (a cookie banner that appeared
// gets labels); once a label is half typed, the hints stay and those
// whose element went away are dropped.
func (a *app) refreshHints(g *textgrid.Grid) {
	h := a.hints
	if h == nil {
		return
	}
	want := make(map[*dom.Node]int, len(h.nodes))
	for _, n := range h.nodes {
		if n != nil {
			want[n] = -1
		}
	}
	for i := range g.Elems {
		if n := g.Elems[i].Node; n != nil {
			if j, ok := want[n]; ok && j < 0 {
				want[n] = i
			}
		}
	}
	changed := false
	for k, n := range h.nodes {
		i := -1
		if n != nil {
			i = want[n]
		}
		if i != h.elems[k] {
			changed = true
		}
		h.elems[k] = i
	}
	if h.typed != "" {
		if len(h.matches()) == 0 {
			a.endHints()
			a.setStatus(i18n.T("tui.hints.gone", "the hinted links went away"), true)
		}
		return
	}
	elems, nodes := a.hintTargets(h.newTab)
	if !changed && len(elems) == len(h.elems) {
		same := true
		for k := range elems {
			if elems[k] != h.elems[k] {
				same = false
				break
			}
		}
		if same {
			return
		}
	}
	if len(elems) == 0 {
		a.endHints()
		a.setStatus(i18n.T("tui.hints.no_links", "no links on the screen"), true)
		return
	}
	// labels the user may be reading stay on their elements; new
	// elements get labels nobody had, of the same length
	old := make(map[*dom.Node]string, len(h.nodes))
	used := make(map[string]bool, len(h.nodes))
	for k, n := range h.nodes {
		if h.elems[k] >= 0 && n != nil {
			old[n] = h.letters[k]
			used[h.letters[k]] = true
		}
	}
	l := len(h.letters[0])
	room := 1
	for i := 0; i < l && room < maxHints; i++ {
		room *= len(hintAlphabet)
	}
	if len(elems) > room {
		a.endHints()
		a.setStatus(i18n.T("tui.hints.changed", "the page changed: press f again"), true)
		return
	}
	pool := hintLabels(room, hintAlphabet)
	letters := make([]string, len(elems))
	p := 0
	for k, n := range nodes {
		if lb, ok := old[n]; ok {
			letters[k] = lb
			delete(old, n) // (a node listed twice gets one label)
			continue
		}
		for p < len(pool) && used[pool[p]] {
			p++
		}
		if p == len(pool) {
			a.endHints()
			a.setStatus(i18n.T("tui.hints.changed", "the page changed: press f again"), true)
			return
		}
		letters[k] = pool[p]
		used[pool[p]] = true
	}
	h.elems, h.nodes, h.letters, h.numeric = elems, nodes, letters, false
}

// label returns the label of hint k.
func (h *hintMode) label(k int) string {
	if h.numeric {
		return strconv.Itoa(k + 1)
	}
	return h.letters[k]
}

// matches returns the hints whose label starts with what was typed (and
// whose element is still there).
func (h *hintMode) matches() []int {
	var out []int
	for k := range h.elems {
		if h.elems[k] >= 0 && strings.HasPrefix(h.label(k), h.typed) {
			out = append(out, k)
		}
	}
	return out
}

func (a *app) endHints() {
	a.hints = nil
	a.status = ""
}

func (a *app) hintEvent(ev vt.Event) {
	h := a.hints
	if ev.Kind == vt.EvMouse {
		a.endHints()
		a.mouse(ev)
		return
	}
	if ev.Kind != vt.EvKey {
		return
	}
	switch {
	case ev.Key == vt.KeyEscape, ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0:
		a.endHints()
		return
	case ev.Key == vt.KeyBackspace:
		if h.typed == "" {
			a.endHints()
			return
		}
		h.typed = h.typed[:len(h.typed)-1]
		if h.typed == "" {
			h.numeric = false
		}
		return
	case ev.Key == vt.KeyEnter:
		for k := range h.elems {
			if h.elems[k] >= 0 && h.label(k) == h.typed {
				a.followHint(k)
				return
			}
		}
		if m := h.matches(); len(m) > 0 {
			a.followHint(m[0])
		}
		return
	case ev.Key != vt.KeyRune || ev.Mod != 0:
		return
	}
	r := ev.Rune
	if r >= 'A' && r <= 'Z' {
		r += 'a' - 'A'
	}
	if h.typed == "" && r >= '0' && r <= '9' {
		h.numeric = true
	}
	if h.numeric && (r < '0' || r > '9') || !h.numeric && !strings.ContainsRune(hintAlphabet, r) {
		return
	}
	h.typed += string(r)
	m := h.matches()
	switch {
	case len(m) == 0:
		h.typed = h.typed[:len(h.typed)-1]
		if h.typed == "" {
			h.numeric = false // a first digit that matched nothing: letters again
		}
		a.setStatus(i18n.T("tui.hints.no_such", "no such hint"), true)
		a.statusTill = timeZero
	case len(m) == 1 && h.label(m[0]) == h.typed:
		a.followHint(m[0])
	}
}

func (a *app) followHint(k int) {
	h := a.hints
	i := h.elems[k]
	a.endHints()
	if e := a.elem(i); i < 0 || e == nil || e.Node != h.nodes[k] {
		a.setStatus(i18n.T("tui.hints.link_gone", "that link went away"), true)
		return
	}
	a.setCur(i)
	if h.newTab {
		a.openLinkInTab()
		return
	}
	a.activate()
}

// drawHints draws the labels that still match at the start of their
// elements (black on yellow; the typed part dimmed). A label never covers
// another one: it moves right past labels already drawn on its row (12
// one-cell links side by side), or left at the right edge.
func (a *app) drawHints() {
	h := a.hints
	top := a.pageTop()
	taken := map[int][]bool{}
	for _, k := range h.matches() {
		e := a.elem(h.elems[k])
		if e == nil {
			continue
		}
		row, col, ok := a.hintSpot(e)
		if !ok {
			continue
		}
		l := h.label(k)
		w := len(l)
		y := row - a.top + top
		occ := taken[y]
		if occ == nil {
			occ = make([]bool, a.cols)
			taken[y] = occ
		}
		x := max(0, min(col-a.left, a.cols-w))
		free := func(x int) bool {
			if x < 0 || x+w > a.cols {
				return false
			}
			for c := x; c < x+w; c++ {
				if occ[c] {
					return false
				}
			}
			return true
		}
		if !free(x) {
			nx := -1
			for c := x + 1; c+w <= a.cols; c++ {
				if free(c) {
					nx = c
					break
				}
			}
			for c := x - 1; nx < 0 && c >= 0; c-- {
				if free(c) {
					nx = c
				}
			}
			if nx < 0 {
				continue // a full row: typing the label still works
			}
			x = nx
		}
		for c := x; c < x+w; c++ {
			occ[c] = true
		}
		n := len(h.typed)
		x += a.scr.Text(x, y, l[:n], colBlack, colMatch, vt.AttrDim)
		a.scr.Text(x, y, l[n:], colBlack, colMatchCur, vt.AttrBold)
	}
}

// hintSpot returns the grid cell where element e's hint goes: the first
// cell with a character in its first rectangle on the screen (a tall
// flex link centres its words in blank rows), else the rectangle's
// visible corner. ok is false when no rectangle is on the screen.
func (a *app) hintSpot(e *textgrid.Elem) (row, col int, ok bool) {
	g := a.grid
	r0, r1 := a.top, a.top+a.pageRows()
	c0, c1 := a.left, a.left+a.cols
	for _, r := range e.Rects {
		rt, rb := max(r.R0, r0), min(r.R1, r1)
		cl, cr := max(r.C0, c0), min(r.C1, c1)
		if rt >= rb || cl >= cr {
			continue
		}
		if g != nil {
			for y := rt; y < rb && y < g.Rows && y-rt < 8; y++ {
				for x := cl; x < cr && x < g.Cols; x++ {
					if ch := g.Cells[y*g.Cols+x].R; ch != 0 && ch != ' ' {
						return y, x, true
					}
				}
			}
		}
		return rt, cl, true
	}
	return 0, 0, false
}
