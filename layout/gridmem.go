package layout

import "browser/layout/fc"

// Grid memory budget.
//
// A grid container keeps data sized by its number of tracks for as long as
// its box lives: the used track sizes and line names (GridTracks /
// GridLineNames, the resolved value of grid-template-*), the track edges
// for its abspos children (gridData.abs) and, for a subgrid, the parent
// tracks it adopts (gridData.subgrid). Up to 10000 explicit tracks per axis are
// allowed per container (layout/grid), so a few bytes of CSS such as
// `*{display:grid;grid-template-columns:repeat(10000,1px)}` would make
// every element keep hundreds of KB.
//
// Tree.gridBytes estimates what the document's grid boxes keep alive. It
// is updated as grid containers are laid out and given subgrid tracks; it
// can only overestimate (boxes that leave the tree are not subtracted),
// so when it exceeds the budget it is recounted from the tree once per
// layout pass. Beyond the budget a grid container keeps no track data (its
// abspos children are positioned against its padding box, and
// getComputedStyle reports the computed track list) and further grid
// items are not subgrids (as for nesting beyond the subgrid depth limit).

// gridRetainBudget bounds Tree.gridBytes.
const gridRetainBudget = 32 << 20

// gridLiveTracks bounds the tracks of the grid containers being laid out
// at the same time (fc.TrackMeter: grids nested in grid items); a grid
// beyond it is laid out with a smaller line clamp.
const gridLiveTracks = 1 << 19

type trackMeter = fc.TrackMeter

// gridMeter returns the track meter of the layout pass.
func (l *lctx) gridMeter() *fc.TrackMeter {
	if l.tracks == nil {
		l.tracks = &fc.TrackMeter{Max: gridLiveTracks}
	}
	return l.tracks
}

// gridResBytes estimates the memory the grid layout result of b keeps.
func gridResBytes(b *Box) int {
	g := b.grid
	if g == nil {
		return 0
	}
	return gridTrackBytes(g.cols, g.rows, g.colNames, g.rowNames)
}

func gridTrackBytes(cols, rows []float64, colNames, rowNames [][]string) int {
	// used sizes, plus track start and end positions in gridAbs
	return 24*(len(cols)+len(rows)) + 24*(len(colNames)+len(rowNames))
}

// subgridBytes estimates the memory of subgrid tracks s.
func subgridBytes(s *fc.Subgrid) int {
	if s == nil {
		return 0
	}
	n := 0
	for _, ax := range [2]*fc.SubgridAxis{s.Cols, s.Rows} {
		if ax != nil {
			n += 24*len(ax.Names) + 8*(len(ax.Start)+len(ax.End)+len(ax.BaseFirst)+len(ax.BaseLast))
			for _, ns := range ax.Names {
				n += 16 * len(ns)
			}
		}
	}
	return n
}

// gridRoom reports whether the document's grid data can grow by delta
// bytes, recounting it when the estimate says no.
func (l *lctx) gridRoom(delta int) bool {
	t := l.t
	if delta <= 0 || t.gridBytes+delta <= gridRetainBudget {
		return true
	}
	if t.gridRecount != l.pass {
		t.gridRecount = l.pass
		n := 0
		walkBoxes(t.Root, func(b *Box) bool {
			if b.kind == kindGrid {
				n += gridResBytes(b) + subgridBytes(b.subgridOf())
			}
			return true
		})
		t.gridBytes = n
	}
	return t.gridBytes+delta <= gridRetainBudget
}

// setGridResult stores the track data of grid container b's layout,
// within the budget.
func (l *lctx) setGridResult(b *Box, res fc.ContainerResult) {
	l.t.gridBytes -= gridResBytes(b)
	if g := b.grid; g != nil {
		g.abs, g.cols, g.rows, g.colNames, g.rowNames = nil, nil, nil, nil, nil
	}
	nb := gridTrackBytes(res.Columns, res.Rows, res.ColumnNames, res.RowNames)
	if !l.gridRoom(nb) {
		return
	}
	l.t.gridBytes += nb
	if b.grid == nil {
		b.grid = &gridData{}
	}
	g := b.grid
	g.abs = res.AbsArea
	g.cols, g.rows = res.Columns, res.Rows
	g.colNames, g.rowNames = res.ColumnNames, res.RowNames
}

// setSubgrid stores the subgrid tracks s of b and reports whether they
// changed.
//
// Beyond the budget b gets none: it lays out its own tracks as for
// `grid-template-*: none`, although its parent sized the tracks with its
// items (wrong geometry, for a document that holds far more grid tracks
// than any real page).
func (l *lctx) setSubgrid(b *Box, s *fc.Subgrid) bool {
	old := b.subgridOf()
	if s != nil && !l.gridRoom(subgridBytes(s)-subgridBytes(old)) {
		s = nil
	}
	if old.Equal(s) {
		return false
	}
	l.t.gridBytes += subgridBytes(s) - subgridBytes(old)
	if b.grid == nil {
		b.grid = &gridData{}
	}
	b.grid.subgrid = s
	return true
}
