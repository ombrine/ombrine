package grid

import (
	"sort"

	"browser/css"
)

// axisPos is the resolved placement of an item along one axis (§8.3).
// Definite placements use explicit-relative line coordinates [s, e).
type axisPos struct {
	def  bool
	s, e int
	span int // for auto placement
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// lineIndex resolves a non-span, non-auto grid line (§8.3.1).
func (t *axisTemplate) lineIndex(g css.GridLine, isStart bool) (int, bool) {
	n := g.Line
	if g.Name != "" && n == 0 {
		suffix := "-end"
		if isStart {
			suffix = "-start"
		}
		if l := t.names[g.Name+suffix]; len(l) > 0 {
			return l[0], true
		}
		n = 1
	}
	if n == 0 {
		return 0, false
	}
	n = clampInt(n, -4*maxLine, 4*maxLine)
	N := t.nExplicit
	if g.Name == "" {
		if n > 0 {
			return n - 1, true
		}
		return N + 1 + n, true
	}
	lines := t.names[g.Name]
	if n > 0 {
		if n <= len(lines) {
			return lines[n-1], true
		}
		return N + (n - len(lines)), true
	}
	k := -n
	if k <= len(lines) {
		return lines[len(lines)-k], true
	}
	return -(k - len(lines)), true
}

// searchName finds the n-th line named name strictly after (forward) or
// before (backward) line p; implicit lines outside the explicit grid are
// assumed to carry every name.
func (t *axisTemplate) searchName(p int, name string, n int, forward bool) int {
	lines := t.names[name]
	if forward {
		i := sort.SearchInts(lines, p+1)
		c := len(lines) - i
		if c >= n {
			return lines[i+n-1]
		}
		return max(p, t.nExplicit) + (n - c)
	}
	i := sort.SearchInts(lines, p) // lines[:i] are < p
	if i >= n {
		return lines[i-n]
	}
	return min(p, 0) - (n - i)
}

type lineKind int

const (
	lkAuto lineKind = iota
	lkSpan
	lkLine
)

func classify(g css.GridLine) lineKind {
	switch {
	case g.Auto:
		return lkAuto
	case g.Span:
		return lkSpan
	case g.Line == 0 && g.Name == "":
		return lkAuto
	}
	return lkLine
}

func spanCount(g css.GridLine) int {
	return clampInt(g.Line, 1, maxLine)
}

// resolveAxis resolves grid-*-start / grid-*-end into a placement,
// handling placement conflicts (§8.3.1).
func (t *axisTemplate) resolveAxis(sl, el css.GridLine) axisPos {
	sk, ek := classify(sl), classify(el)
	var p axisPos
	if sk == lkLine {
		s, ok := t.lineIndex(sl, true)
		if !ok {
			sk = lkAuto
		} else {
			p.s = s
		}
	}
	if ek == lkLine {
		e, ok := t.lineIndex(el, false)
		if !ok {
			ek = lkAuto
		} else {
			p.e = e
		}
	}
	switch {
	case sk == lkLine && ek == lkLine:
		if p.s > p.e {
			p.s, p.e = p.e, p.s
		}
		if p.s == p.e {
			p.e = p.s + 1
		}
		p.def = true
	case sk == lkLine && ek == lkSpan:
		if el.Name != "" {
			p.e = t.searchName(p.s, el.Name, spanCount(el), true)
		} else {
			p.e = p.s + spanCount(el)
		}
		p.def = true
	case sk == lkLine:
		p.e = p.s + 1
		p.def = true
	case ek == lkLine && sk == lkSpan:
		if sl.Name != "" {
			p.s = t.searchName(p.e, sl.Name, spanCount(sl), false)
		} else {
			p.s = p.e - spanCount(sl)
		}
		p.def = true
	case ek == lkLine:
		p.s = p.e - 1
		p.def = true
	default:
		p.span = 1
		if sk == lkSpan {
			if sl.Name == "" {
				p.span = spanCount(sl)
			}
		} else if ek == lkSpan && el.Name == "" {
			p.span = spanCount(el)
		}
		return p
	}
	// Limit the grid: clamp lines, keeping at least one track.
	maxLine := t.limit()
	p.s = clampInt(p.s, -maxLine, maxLine)
	p.e = clampInt(p.e, -maxLine, maxLine)
	if p.s >= p.e {
		if p.s >= maxLine {
			p.s, p.e = maxLine-1, maxLine
		} else {
			p.e = p.s + 1
		}
	}
	return p
}

// ---------------------------------------------------------------------------
// occupancy: per major-axis track, a sorted list of disjoint occupied
// minor-axis intervals (adjacent intervals are merged).

type iv struct{ a, b int }

type occupancy struct {
	base   int
	rows   [][]iv
	budget int // remaining overlap-check steps; when exhausted, checks pass
}

func (o *occupancy) row(m int) []iv {
	i := m - o.base
	if i < 0 || i >= len(o.rows) {
		return nil
	}
	return o.rows[i]
}

func (o *occupancy) mark(m0, m1, a, b int) {
	if b <= a {
		return
	}
	for m := m0; m < m1; m++ {
		i := m - o.base
		if i < 0 {
			continue
		}
		if i >= len(o.rows) {
			o.rows = append(o.rows, make([][]iv, i+1-len(o.rows))...)
		}
		o.rows[i] = insertIv(o.rows[i], a, b)
	}
}

func insertIv(l []iv, a, b int) []iv {
	i := sort.Search(len(l), func(k int) bool { return l[k].b >= a })
	j := i
	for j < len(l) && l[j].a <= b {
		if l[j].a < a {
			a = l[j].a
		}
		if l[j].b > b {
			b = l[j].b
		}
		j++
	}
	if i == j {
		l = append(l, iv{})
		copy(l[i+1:], l[i:])
		l[i] = iv{a, b}
		return l
	}
	l[i] = iv{a, b}
	return append(l[:i+1], l[j:]...)
}

// firstFree returns the smallest c' >= c such that [c', c'+s) is free in l.
func firstFree(l []iv, c, s int) int {
	k := sort.Search(len(l), func(k int) bool { return l[k].b > c })
	for k < len(l) && l[k].a < c+s {
		c = l[k].b
		k++
	}
	return c
}

// fit returns the smallest c' >= c such that the area of major tracks
// [m0, m0+ms) x minor [c', c'+s) is unoccupied.
func (o *occupancy) fit(m0, ms, c, s int) int {
	if ms <= 0 {
		return c
	}
	r, stable := m0, 0
	for stable < ms {
		o.budget--
		if o.budget < 0 {
			return c
		}
		nc := firstFree(o.row(r), c, s)
		if nc != c {
			c = nc
			stable = 1
		} else {
			stable++
		}
		r++
		if r >= m0+ms {
			r = m0
		}
	}
	return c
}

// conflictRow returns the first major track in [m0, m0+ms) where minor
// [c, c+s) is occupied, or -1 (lower bound m0-1 never returned).
func (o *occupancy) conflictRow(m0, ms, c, s int) (int, bool) {
	for r := m0; r < m0+ms; r++ {
		o.budget--
		if o.budget < 0 {
			return 0, false
		}
		if firstFree(o.row(r), c, s) != c {
			return r, true
		}
	}
	return 0, false
}

// place runs the grid item placement algorithm (§8.5), filling each item's
// r0/r1/c0/c1 with explicit-relative line coordinates.
func (g *grid) place() {
	flow := g.cs.GridAutoFlow
	colFlow, dense := flow.Column, flow.Dense
	minT := g.colT
	if colFlow {
		minT = g.rowT
	}
	n := len(g.items)
	maj := make([]axisPos, n)
	mnr := make([]axisPos, n)
	majorBase, minorBase := 0, 0
	for i, it := range g.items {
		rp := g.rowT.resolveAxis(it.cs.GridRowStart, it.cs.GridRowEnd)
		cp := g.colT.resolveAxis(it.cs.GridColumnStart, it.cs.GridColumnEnd)
		if g.subRows {
			rp = clampSubgridPos(rp, g.rowT.nExplicit)
		}
		if g.subCols {
			cp = clampSubgridPos(cp, g.colT.nExplicit)
		}
		if colFlow {
			maj[i], mnr[i] = cp, rp
		} else {
			maj[i], mnr[i] = rp, cp
		}
		if maj[i].def && maj[i].s < majorBase {
			majorBase = maj[i].s
		}
		if mnr[i].def && mnr[i].s < minorBase {
			minorBase = mnr[i].s
		}
	}
	maxLine := min(g.colT.limit(), g.rowT.limit())
	o := &occupancy{base: majorBase, budget: 20_000_000}
	placed := make([]bool, n)

	// 1. Items with definite positions in both axes.
	for i := range g.items {
		if maj[i].def && mnr[i].def {
			o.mark(maj[i].s, maj[i].e, mnr[i].s, mnr[i].e)
			placed[i] = true
		}
	}
	// 2. Items locked to a major-axis track.
	cursors := map[int]int{}
	for i := range g.items {
		if placed[i] || !maj[i].def {
			continue
		}
		s := min(mnr[i].span, 2*maxLine)
		c0 := minorBase
		if !dense {
			if c, ok := cursors[maj[i].s]; ok {
				c0 = c
			}
		}
		c := o.fit(maj[i].s, maj[i].e-maj[i].s, c0, s)
		if c+s > maxLine {
			c = max(maxLine-s, -maxLine)
			s = min(s, maxLine-c)
		}
		mnr[i] = axisPos{def: true, s: c, e: c + s}
		o.mark(maj[i].s, maj[i].e, c, c+s)
		cursors[maj[i].s] = c + s
		placed[i] = true
	}
	// 3. Minor-axis extent of the implicit grid.
	minorEnd := minT.nExplicit
	maxSpan := 0
	for i := range g.items {
		if mnr[i].def {
			minorEnd = max(minorEnd, mnr[i].e)
		} else {
			maxSpan = max(maxSpan, mnr[i].span)
		}
	}
	minorEnd = max(minorEnd, minorBase+maxSpan)
	minorEnd = min(minorEnd, maxLine)

	// 4. Remaining items.
	curMaj, curMin := majorBase, minorBase
	for i := range g.items {
		if placed[i] {
			continue
		}
		ms := min(maj[i].span, maxLine)
		if mnr[i].def {
			cs, s := mnr[i].s, mnr[i].e-mnr[i].s
			if dense {
				curMaj = majorBase
			} else if cs < curMin {
				curMaj++
			}
			curMin = cs
			m := curMaj
			for {
				if m+ms > maxLine {
					m = max(maxLine-ms, -maxLine)
					break
				}
				r, conflict := o.conflictRow(m, ms, cs, s)
				if !conflict {
					break
				}
				m = r + 1
			}
			curMaj = m
			maj[i] = axisPos{def: true, s: m, e: m + ms}
			o.mark(m, m+ms, cs, cs+s)
			continue
		}
		s := min(mnr[i].span, minorEnd-minorBase)
		if s < 1 {
			s = 1
		}
		if dense {
			curMaj, curMin = majorBase, minorBase
		}
		m, c := curMaj, curMin
		for {
			if m+ms > maxLine {
				m, c = max(maxLine-ms, -maxLine), minorBase
				break
			}
			c = o.fit(m, ms, c, s)
			if c+s <= minorEnd {
				break
			}
			m++
			c = minorBase
		}
		curMaj, curMin = m, c
		maj[i] = axisPos{def: true, s: m, e: m + ms}
		mnr[i] = axisPos{def: true, s: c, e: c + s}
		o.mark(m, m+ms, c, c+s)
	}

	for i, it := range g.items {
		if colFlow {
			it.c0, it.c1, it.r0, it.r1 = maj[i].s, maj[i].e, mnr[i].s, mnr[i].e
		} else {
			it.r0, it.r1, it.c0, it.c1 = maj[i].s, maj[i].e, mnr[i].s, mnr[i].e
		}
	}
}
