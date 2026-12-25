package grid

import (
	"math"
	"sort"
	"strings"

	"browser/css"
	"browser/layout/fc"
)

// Subgrids (CSS Grid 2 §9).
//
// A grid item whose grid-template-columns and/or -rows is `subgrid` adopts
// the tracks it spans in its parent grid along those axes. The parent
// decides: it treats an item as a subgrid when the item implements
// fc.SubgridItem, can be one (SubgridItems ok) and the nesting depth is
// below maxSubgridDepth; it then passes the subgrid its tracks through
// SetSubgrid before laying it out, and the subgrid's own grid.Layout gets
// them as fc.Container.Subgrid. Without that information `subgrid`
// behaves as `none`.
//
// For track sizing, the parent builds a nested grid for each subgrid
// (placement included, with the inherited line names) and adopts the
// nested grid's item contributions along the subgridded axes, adding the
// subgrid's margin, border and padding at its edges and half the gutter
// difference at interior lines as an extra layer of margin (§9). The
// subgrid itself contributes nothing along a subgridded axis. Columns are
// adopted while sizing columns; rows are adopted while sizing rows, once
// the columns (and so the nested items' widths) are known.

// maxSubgridDepth bounds subgrid nesting: deeper grids are not subgrids
// (their template behaves as none), which also bounds the recursion of
// nested grids built for track sizing.
const maxSubgridDepth = 16

// isSubgridList reports whether a track list is the subgrid keyword.
func isSubgridList(l css.GridTrackList) bool { return l.Subgrid && !l.None && !l.Masonry }

// subgridNames expands a subgrid's <line-name-list> for a subgrid with
// lines lines: repeat(n) is expanded and repeat(auto-fill) repeats as
// often as fits in the lines left by the other names (§7.2.4). At most
// lines names (and maxLine+1) are returned when lines > 0.
func subgridNames(l css.GridTrackList, lines int) [][]string {
	limit := maxLine + 1
	if lines > 0 {
		limit = min(lines, limit)
	}
	fixed, fill := 0, 0
	for _, e := range l.Entries {
		switch e.Repeat {
		case css.RepeatCount:
			fixed += min(e.Count, limit) * len(e.LineNames)
		case css.RepeatAutoFill:
			fill = len(e.LineNames)
		default:
			fixed++
		}
		fixed = min(fixed, limit)
	}
	fillReps := 0
	if fill > 0 && lines > fixed {
		fillReps = (lines - fixed) / fill
	}
	var out [][]string
	for _, e := range l.Entries {
		reps := 1
		switch e.Repeat {
		case css.RepeatCount:
			reps = e.Count
		case css.RepeatAutoFill:
			reps = fillReps
		}
		for r := 0; r < reps; r++ {
			for _, ns := range e.LineNames {
				if len(out) >= limit {
					return out
				}
				out = append(out, ns)
			}
		}
	}
	return out
}

// buildSubgridTemplate builds the explicit grid of a subgridded axis: the
// n tracks of the parent with their line names (inherited, n+1 entries),
// plus the subgrid's own <line-name-list> and its named areas. There are
// no implicit tracks: placement is clamped to the explicit grid.
func buildSubgridTemplate(list css.GridTrackList, inherited [][]string, areaLines map[string][2]int) *axisTemplate {
	n := max(len(inherited)-1, 1)
	t := &axisTemplate{names: map[string][]int{}, repStart: -1, repEnd: -1, nExplicit: n}
	add := func(line int, ns []string) {
		for _, nm := range ns {
			if nm != "" {
				t.names[nm] = append(t.names[nm], line)
			}
		}
	}
	for i, ns := range inherited {
		add(i, ns)
	}
	for i, ns := range subgridNames(list, n+1) { // names past the last line are ignored
		if len(ns) > 0 {
			for len(t.lines) <= i {
				t.lines = append(t.lines, nil)
			}
			if t.lines[i] == nil {
				t.lines[i] = ns[:len(ns):len(ns)] // shared with the style; an append copies
			} else {
				t.lines[i] = append(t.lines[i], ns...)
			}
		}
		add(i, ns)
	}
	t.areas = map[string][2]int{}
	for name, se := range areaLines { // areas are clamped to the explicit grid
		se = [2]int{min(se[0], n), min(se[1], n)}
		add(se[0], []string{name + "-start"})
		add(se[1], []string{name + "-end"})
		t.areas[name] = se
	}
	for nm, l := range t.names {
		sort.Ints(l)
		out := l[:0]
		for i, v := range l {
			if i == 0 || v != l[i-1] {
				out = append(out, v)
			}
		}
		t.names[nm] = out
	}
	// inherited names that pair up as X-start / X-end are areas too
	// (nested subgrids clamp them in turn)
	for nm, l := range t.names {
		if a, ok := strings.CutSuffix(nm, "-start"); ok && len(l) > 0 {
			if e := t.names[a+"-end"]; len(e) > 0 && e[len(e)-1] > l[0] {
				if _, own := t.areas[a]; !own {
					t.areas[a] = [2]int{l[0], e[len(e)-1]}
				}
			}
		}
	}
	return t
}

// lineNamesRange returns the names of the explicit lines lo..hi
// (inclusive; implicit lines have none), sorted per line.
func (t *axisTemplate) lineNamesRange(lo, hi int) [][]string {
	out := make([][]string, hi-lo+1)
	// one backing array for all the lines (exact capacities: an append
	// to a line copies it)
	cnt := make([]int32, len(out))
	total := 0
	for _, lines := range t.names {
		for i := sort.SearchInts(lines, lo); i < len(lines) && lines[i] <= hi; i++ {
			cnt[lines[i]-lo]++
			total++
		}
	}
	if total == 0 {
		return out
	}
	back := make([]string, total)
	off := 0
	for i, c := range cnt {
		if c > 0 {
			out[i] = back[off : off : off+int(c)]
			off += int(c)
		}
	}
	for nm, lines := range t.names {
		for i := sort.SearchInts(lines, lo); i < len(lines) && lines[i] <= hi; i++ {
			out[lines[i]-lo] = append(out[lines[i]-lo], nm)
		}
	}
	for _, l := range out {
		sort.Strings(l)
	}
	return out
}

// clampSubgridPos clamps a resolved placement along a subgridded axis
// with n tracks to the explicit grid before auto-placement.
func clampSubgridPos(p axisPos, n int) axisPos {
	if p.def {
		p.s = clampInt(p.s, 0, n-1)
		p.e = clampInt(p.e, p.s+1, n)
	} else {
		p.span = clampInt(p.span, 1, n)
	}
	return p
}

// clampToSubgrid clamps the items' placement along subgridded axes to the
// explicit grid (§9: no implicit tracks in a subgridded axis).
func (g *grid) clampToSubgrid() {
	clampAx := func(s, e *int, n int) {
		*s = clampInt(*s, 0, n-1)
		*e = clampInt(*e, *s+1, n)
	}
	for _, it := range g.items {
		if g.subCols {
			clampAx(&it.c0, &it.c1, g.colT.nExplicit)
		}
		if g.subRows {
			clampAx(&it.r0, &it.r1, g.rowT.nExplicit)
		}
	}
}

// subNames returns the parent line names a subgrid item inherits along
// one axis, in the subgrid's direction.
func (g *grid) subNames(it *gItem, cols bool) [][]string {
	t, base, s, e := g.rowT, g.rowBase, it.r0, it.r1
	if cols {
		t, base, s, e = g.colT, g.colBase, it.c0, it.c1
	}
	names := t.lineNamesRange(s+base, e+base)
	// named areas overlapping the subgrid give it their lines, clamped
	for nm, ar := range t.areas {
		as, ae := ar[0]-base, ar[1]-base
		if as < e && ae > s {
			if as < s {
				names[0] = append(names[0], nm+"-start")
			}
			if ae > e {
				names[e-s] = append(names[e-s], nm+"-end")
			}
		}
	}
	for _, l := range names {
		sort.Strings(l)
	}
	if cols && it.flip {
		for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
			names[i], names[j] = names[j], names[i]
		}
	}
	return names
}

// subEdges returns the subgrid item's margin+border+padding at its start
// and end edges along one axis, in the subgrid's direction (percentages
// against cbW; auto margins are 0: a subgrid is stretched).
func subEdges(it *gItem, cols bool, cbW float64) (start, end float64) {
	m, _ := fc.Margins(it.cs, cbW)
	e := fc.BorderPadding(it.cs, cbW).Add(m)
	if !cols {
		return e.Top, e.Bottom
	}
	if it.cs.Direction == css.DirectionRtl {
		return e.Right, e.Left
	}
	return e.Left, e.Right
}

// nestedGrid builds the grid of a subgrid item for track sizing. With
// contentW < 0 it is built for intrinsic sizing (column pass), else for a
// layout at content width contentW. cols is the item's column geometry
// (nil: names only, for placement); rows inherits the row names.
func (g *grid) nestedGrid(it *gItem, contentW float64, cols *fc.SubgridAxis, rows bool) *grid {
	sg := &fc.Subgrid{Depth: g.depth + 1}
	if it.subCols {
		if cols == nil {
			cols = &fc.SubgridAxis{Names: g.subNames(it, true), Gap: g.colGap}
		}
		sg.Cols = cols
	}
	if rows && it.subRows {
		sg.Rows = &fc.SubgridAxis{Names: g.subNames(it, false), Gap: g.rowGap}
	}
	c := fc.Container{Style: it.cs, ContentW: math.Max(0, contentW), ContentH: fc.Indefinite, MaxH: inf, Subgrid: sg, CentralBaseline: g.c.CentralBaseline}
	return newGrid(c, it.subItems, contentW < 0)
}

// rowSubgridWidths returns the border-box min-/max-content widths of an
// item subgridded in rows only: its own columns, with its items placed in
// the rows it adopts (CSS Grid 2 §11.1 introspection).
func (g *grid) rowSubgridWidths(it *gItem, cbW float64) (float64, float64) {
	ng := g.nestedGrid(it, -1, nil, true)
	ax := ng.colAxItems()
	mn := ng.sizeCols(ax, cMinContent, -1, false)
	mx := ng.sizeCols(ax, cMaxContent, -1, false)
	bp := fc.BorderPadding(it.cs, cbW).H()
	mn = fc.Clamp(math.Max(0, mn))
	return mn + bp, fc.Clamp(math.Max(mn, mx)) + bp
}

// adoptItems appends to dst a subgrid's item contributions src along one
// subgridded axis (src track indices 0..n-1), mapped onto this grid's
// tracks [s0, s0+n) (reversed when flip), with the subgrid's edges
// (mStart, mEnd) and half the gutter difference d2 added as margin.
func adoptItems(dst, src []axItem, s0, n int, flip bool, mStart, mEnd, d2 float64) ([]axItem, []int) {
	idx := make([]int, len(src)) // src index -> dst index (-1: dropped)
	// hypothetical empty items in the edge tracks carry the edges even
	// when no item sits there
	hyp := func(t int, v float64) {
		if v > 0 {
			if flip {
				t = n - 1 - t
			}
			dst = append(dst, axItem{s: s0 + t, e: s0 + t + 1, minC: v, maxC: v, sugg: v, bpm: v, minSpec: -1, prefFixed: true})
		}
	}
	if n == 1 {
		hyp(0, mStart+mEnd)
	} else {
		hyp(0, mStart)
		hyp(n-1, mEnd)
	}
	for k, a := range src {
		idx[k] = -1
		if a.e <= a.s || a.s < 0 || a.e > n {
			continue // a nested subgrid's placeholder
		}
		extra := d2
		if a.s == 0 {
			extra = mStart
		}
		if a.e == n {
			extra += mEnd
		} else {
			extra += d2
		}
		a.minC += extra
		a.maxC += extra
		a.sugg += extra
		a.bpm += extra
		if a.minSpec >= 0 {
			a.minSpec += extra
		}
		if flip {
			a.s, a.e = s0+n-a.e, s0+n-a.s
		} else {
			a.s, a.e = s0+a.s, s0+a.e
		}
		idx[k] = len(dst)
		dst = append(dst, a)
	}
	return dst, idx
}

// adoptCols appends the column contributions of the items of column
// subgrids.
func (g *grid) adoptCols(out []axItem) []axItem {
	for _, it := range g.items {
		if !it.subCols {
			continue
		}
		ng := g.nestedGrid(it, -1, nil, false)
		ms, me := subEdges(it, true, fc.Indefinite)
		out, _ = adoptItems(out, ng.colAxItems(), it.c0, it.c1-it.c0, it.flip, ms, me, (ng.colGap-g.colGap)/2)
	}
	return out
}

// subAxis computes the geometry of a subgrid item's tracks along one axis
// from this grid's track positions pos (logical) and the item's area.
func (g *grid) subAxis(it *gItem, cols bool, pos []float64) *fc.SubgridAxis {
	tr, a, b, gap := g.rows, it.r0, it.r1, g.rowGap
	if cols {
		tr, a, b, gap = g.cols, it.c0, it.c1, g.colGap
	}
	areaW := fc.Indefinite
	if len(g.colPos) == len(g.cols) {
		areaW = areaSize(g.cols, g.colPos, it.c0, it.c1)
	}
	n := b - a
	ms, me := subEdges(it, cols, areaW)
	flip := cols && it.flip
	if flip {
		ms, me = me, ms // in our direction
	}
	area0 := pos[a]
	cs0 := area0 + ms
	cs1 := math.Max(cs0, area0+areaSize(tr, pos, a, b)-me)
	ax := &fc.SubgridAxis{Names: g.subNames(it, cols), Gap: gap, Start: make([]float64, n), End: make([]float64, n)}
	for t := 0; t < n; t++ {
		p := a + t
		if flip {
			p = b - 1 - t
		}
		P, S := pos[p], tr[p].base
		if flip {
			ax.Start[t], ax.End[t] = cs1-(P+S), cs1-P
		} else {
			ax.Start[t], ax.End[t] = P-cs0, P+S-cs0
		}
	}
	ax.Start[0], ax.End[n-1] = 0, cs1-cs0
	if !cols && len(g.baseMax) > 0 {
		// our baseline-sharing groups, relative to the tracks' edges
		ax.BaseFirst, ax.BaseLast = make([]float64, n), make([]float64, n)
		for t := 0; t < n; t++ {
			ax.BaseFirst[t], ax.BaseLast[t] = math.NaN(), math.NaN()
			if v, ok := g.baseMax[bkey{a + t, false}]; ok {
				if t == 0 {
					v -= ms
				}
				ax.BaseFirst[t] = v
			}
			if v, ok := g.baseMax[bkey{a + t, true}]; ok {
				if t == n-1 {
					v -= me
				}
				ax.BaseLast[t] = v
			}
		}
	}
	for t := range ax.Start {
		ax.Start[t], ax.End[t] = fc.Clamp(ax.Start[t]), fc.Clamp(ax.End[t])
	}
	return ax
}

// adoptTracks sets the tracks of a subgridded axis from the parent's
// geometry, applying the subgrid's own gap (half the difference on each
// side of interior lines), and returns their positions.
func adoptTracks(tr []track, ax *fc.SubgridAxis, gap float64) []float64 {
	n := len(tr)
	d := (gap - ax.Gap) / 2
	pos := make([]float64, n)
	for i := range tr {
		s, e := ax.Start[i], ax.End[i]
		if i > 0 {
			s += d
		}
		if i < n-1 {
			e -= d
		}
		// a gutter wider than the track leaves it with a negative size,
		// so that an area ending there still ends at the track's end
		// (areas: pos[a] to pos[b-1]+base[b-1]; the used size is >= 0)
		s, e = fc.Clamp(s), fc.Clamp(e)
		pos[i] = s
		tr[i].base = e - s
		tr[i].limit = tr[i].base
	}
	return pos
}

// givenCols / givenRows report whether the parent passed the geometry of
// a subgridded axis (so its track sizing is skipped).
func (g *grid) givenCols() bool {
	return g.subCols && len(g.sg.Cols.Start) == len(g.cols) && len(g.sg.Cols.End) == len(g.cols)
}

func (g *grid) givenRows() bool {
	return g.subRows && len(g.sg.Rows.Start) == len(g.rows) && len(g.sg.Rows.End) == len(g.rows)
}

// setSubgrid passes an item its subgrid tracks (or nil) before a layout.
func (g *grid) setSubgrid(it *gItem, colPos, rowPos []float64) {
	si, ok := it.it.(fc.SubgridItem)
	if !ok || !(isSubgridList(it.cs.GridTemplateColumns) || isSubgridList(it.cs.GridTemplateRows)) {
		return
	}
	if it.sub == nil {
		si.SetSubgrid(nil)
		return
	}
	sg := &fc.Subgrid{Depth: g.depth + 1}
	if it.subCols && colPos != nil {
		sg.Cols = g.subAxis(it, true, colPos)
	}
	if it.subRows && rowPos != nil {
		sg.Rows = g.subAxis(it, false, rowPos)
	}
	si.SetSubgrid(sg)
}

// adoptRows appends the row contributions of the items of a row subgrid,
// measured at their widths in the nested grid (whose columns are the
// item's own or adopted from colPos).
func (g *grid) adoptRows(out []axItem, ents []bEntry, it *gItem, colPos []float64) ([]axItem, []bEntry) {
	areaW := areaSize(g.cols, colPos, it.c0, it.c1)
	var cols *fc.SubgridAxis
	var w float64
	if it.subCols {
		cols = g.subAxis(it, true, colPos)
		m, _ := fc.Margins(it.cs, areaW)
		w = math.Max(0, areaW-m.H())
	} else {
		w = g.itemWidth(it, areaW, fc.Indefinite)
	}
	cw := math.Max(0, w-fc.BorderPadding(it.cs, areaW).H())
	ng := g.nestedGrid(it, cw, cols, true)
	ncol := ng.resolveCols()
	rax, nents := ng.rowAxItems(ncol)
	ms, me := subEdges(it, false, areaW)
	n, d2 := it.r1-it.r0, (ng.rowGap-g.rowGap)/2
	out, idx := adoptItems(out, rax, it.r0, n, false, ms, me, d2)
	// the subgrid's items join our baseline-sharing groups
	for _, e := range nents {
		if e.idx < 0 || e.idx >= len(idx) || idx[e.idx] < 0 || e.key.row < 0 || e.key.row >= n {
			continue
		}
		off := d2
		if !e.key.last && e.key.row == 0 {
			off = ms
		} else if e.key.last && e.key.row == n-1 {
			off = me
		}
		ents = append(ents, bEntry{idx[e.idx], bkey{it.r0 + e.key.row, e.key.last}, e.v + off})
	}
	return out, ents
}

// inheritBaselines takes a row subgrid's baseline-sharing groups from the
// parent (BaseFirst / BaseLast, relative to the adopted tracks' edges).
func (g *grid) inheritBaselines() {
	ax := g.sg.Rows
	n := len(g.rows)
	if len(ax.BaseFirst) != n || len(ax.BaseLast) != n {
		return
	}
	d := (g.rowGap - ax.Gap) / 2
	g.baseMax = map[bkey]float64{}
	for t := 0; t < n; t++ {
		if v := ax.BaseFirst[t]; !math.IsNaN(v) {
			if t > 0 {
				v -= d
			}
			g.baseMax[bkey{t, false}] = v
		}
		if v := ax.BaseLast[t]; !math.IsNaN(v) {
			if t < n-1 {
				v -= d
			}
			g.baseMax[bkey{t, true}] = v
		}
	}
}
