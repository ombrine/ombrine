package table

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

// rowHeightSpec returns a row's specified height. Percentages resolve
// against pctBase (the table's definite content height, or < 0).
func rowHeightSpec(cs *css.ComputedStyle, pctBase float64) float64 {
	if cs == nil {
		return 0
	}
	v, ok := fc.Length(cs.Height, pctBase)
	if !ok {
		return 0
	}
	return nonNeg(v)
}

func isAutoHeight(cs *css.ComputedStyle) bool {
	return cs == nil || cs.Height.IsAuto()
}

// grow adds extra to the given rows proportionally to their heights (or
// all to the last row when they are all zero, or equally when equal is
// set).
func grow(h []float64, extra float64, equal bool) {
	if extra <= 0 || len(h) == 0 {
		return
	}
	sum := 0.0
	for _, v := range h {
		sum += v
	}
	switch {
	case sum > 0 && finite(sum):
		for i := range h {
			h[i] += extra * h[i] / sum
		}
	case equal:
		for i := range h {
			h[i] += extra / float64(len(h))
		}
	default:
		h[len(h)-1] += extra
	}
}

// layout performs row sizing, final cell layout and positioning, given the
// used border-box width W and the logical column widths.
func (g *grid) layout(W float64, colW []float64, cbH float64) Result {
	res := Result{Baseline: math.NaN()}
	nrows, n := len(g.rows), g.ncols
	contentW := nonNeg(W - g.bp.H())

	// 1. natural heights
	for i := range g.cells {
		c := &g.cells[i]
		c.w = nonNeg(g.spanW(colW, c.col, c.cspan))
		pad := fc.Padding(c.cs, contentW)
		c.bpTop = c.border.Top + pad.Top
		c.bpV = c.border.V() + pad.V()
		r := c.cell.Layout(c.w, fc.Indefinite, contentW, fc.Indefinite)
		c.natH = nonNeg(r.Height)
		if finite(r.Baseline) {
			c.base = fc.Clamp(r.Baseline)
		} else {
			c.base = nonNeg(c.natH - (c.border.Bottom + pad.Bottom))
		}
	}

	// 2. row heights
	rowH := make([]float64, nrows)
	rowBase := make([]float64, nrows)
	hasBase := make([]bool, nrows)
	// percentage row/cell heights resolve against the table's definite
	// height (minus borders, padding and spacing), as in browsers
	pctBase := fc.Indefinite
	if g.t.HasForcedHeight {
		pctBase = nonNeg(g.t.ForcedHeight - g.bp.V() - g.spacingV())
	} else if sh, ok := fc.Height(g.cs, cbH, g.bp.V()); ok {
		pctBase = nonNeg(sh - g.spacingV())
	}
	for r := range g.rows {
		rowH[r] = rowHeightSpec(g.rows[r].style, pctBase)
	}
	for i := range g.cells {
		c := &g.cells[i]
		if c.valign == vaBaseline && !g.rowCollapsed(c.row) {
			if !hasBase[c.row] || c.base > rowBase[c.row] {
				rowBase[c.row] = c.base
			}
			hasBase[c.row] = true
		}
	}
	cellNeed := func(c *cellRec) float64 {
		h := c.natH
		if c.valign == vaBaseline {
			h = math.Max(h, rowBase[c.row]-c.base+c.natH)
		}
		if sh, ok := fc.Height(c.cs, pctBase, c.bpV); ok {
			h = math.Max(h, nonNeg(sh))
		}
		return h
	}
	var spans []int
	for i := range g.cells {
		c := &g.cells[i]
		if c.rspan == 1 {
			if g.rowCollapsed(c.row) {
				continue
			}
			rowH[c.row] = math.Max(rowH[c.row], cellNeed(c))
		} else {
			spans = append(spans, i)
		}
	}
	sort.SliceStable(spans, func(a, b int) bool { return g.cells[spans[a]].rspan < g.cells[spans[b]].rspan })
	vis := make([]float64, 0, 8)
	for _, i := range spans {
		c := &g.cells[i]
		have := g.spanH(rowH, c.row, c.rspan)
		need := cellNeed(c)
		if need <= have {
			continue
		}
		if g.rowColl == nil {
			grow(rowH[c.row:c.row+c.rspan], need-have, false)
			continue
		}
		vis = vis[:0]
		for r := c.row; r < c.row+c.rspan; r++ {
			if !g.rowCollapsed(r) {
				vis = append(vis, rowH[r])
			}
		}
		grow(vis, need-have, false)
		k := 0
		for r := c.row; r < c.row+c.rspan; r++ {
			if !g.rowCollapsed(r) {
				rowH[r] = vis[k]
				k++
			}
		}
	}
	for r := range rowH {
		rowH[r] = nonNeg(rowH[r])
		if g.rowCollapsed(r) {
			rowH[r] = 0
		}
	}

	// 3. table height
	sum := 0.0
	for _, h := range rowH {
		sum += h
	}
	H := sum + g.spacingV() + g.bp.V()
	res.ContentHeight = nonNeg(H)
	target := H
	if g.t.HasForcedHeight {
		target = math.Max(target, nonNeg(g.t.ForcedHeight))
	} else {
		if sh, ok := fc.Height(g.cs, cbH, g.bp.V()); ok {
			target = math.Max(target, nonNeg(sh))
		}
		if lo, _ := fc.MinMaxHeight(g.cs, cbH, g.bp.V()); lo > target {
			target = nonNeg(lo)
		}
	}
	if target > H {
		if g.nVisRows > 0 {
			// extra height goes to rows with an auto height when there
			// are any (browsers keep fixed and percentage rows), else to
			// all rows
			rowAuto := make([]bool, nrows)
			for r := range rowAuto {
				rowAuto[r] = isAutoHeight(g.rows[r].style)
			}
			for i := range g.cells {
				if c := &g.cells[i]; c.rspan == 1 && !isAutoHeight(c.cs) {
					rowAuto[c.row] = false
				}
			}
			autoRows := false
			for r := range rowH {
				if !g.rowCollapsed(r) && rowAuto[r] {
					autoRows = true
					break
				}
			}
			take := func(r int) bool {
				return !g.rowCollapsed(r) && (!autoRows || rowAuto[r])
			}
			vis = vis[:0]
			for r := range rowH {
				if take(r) {
					vis = append(vis, rowH[r])
				}
			}
			grow(vis, target-H, true)
			k := 0
			for r := range rowH {
				if take(r) {
					rowH[r] = vis[k]
					k++
				}
			}
		}
		H = target
	}
	H = nonNeg(H)

	// 4. positions
	rowY := make([]float64, nrows)
	y := g.bp.Top + g.vs
	for r := range rowH {
		rowY[r] = y
		if !g.rowCollapsed(r) {
			y += rowH[r] + g.vs
		}
	}
	colX := make([]float64, n)
	lineX := make([]float64, n+1)
	x := g.bp.Left + g.hs
	if g.collapse {
		x = g.bp.Left
	}
	if n > 0 {
		for vc := 0; vc < n; vc++ {
			c := g.lc(vc)
			colX[c] = x
			lineX[vc] = x
			if !g.colCollapsed(c) {
				x += colW[c] + g.hs
			}
		}
		lineX[n] = x
		if g.nVisCols > 0 {
			lineX[n] -= g.hs
		}
	}
	innerX, innerW := g.bp.Left+g.hs, nonNeg(W-g.bp.H()-2*g.hs)

	// 5. final cell layout
	for i := range g.cells {
		c := &g.cells[i]
		h := nonNeg(g.spanH(rowH, c.row, c.rspan))
		c.cell.Layout(c.w, h, contentW, fc.Indefinite)
		avail, content := h-c.bpV, c.natH-c.bpV
		dy := 0.0
		switch c.valign {
		case vaMiddle:
			dy = (avail - content) / 2
		case vaBottom:
			dy = avail - content
		case vaBaseline:
			dy = rowBase[c.row] - c.base
		}
		c.cell.ShiftContent(nonNeg(dy))
		vc := c.col
		if g.rtl {
			vc = c.col + c.cspan - 1
		}
		c.cell.SetPosition(colX[vc], rowY[c.row])
	}
	for _, d := range g.dropped {
		if g.collapse {
			d.SetCollapsedBorder(fc.Edges{})
		}
		d.Layout(0, 0, contentW, fc.Indefinite)
		d.ShiftContent(0)
		d.SetPosition(g.bp.Left, g.bp.Top)
	}

	// 6. rows and groups
	for r := range g.rows {
		if b := g.rows[r].box; b != nil {
			b.SetRect(innerX, rowY[r], innerW, rowH[r])
		}
	}
	for gi := range g.groups {
		gr := &g.groups[gi]
		if gr.box == nil {
			continue
		}
		var gy, gh float64
		if gr.end > gr.start {
			gy = rowY[gr.start]
			gh = rowY[gr.end-1] + rowH[gr.end-1] - gy
		} else {
			// empty group: zero height at the following row (or the end)
			gy = g.bp.Top + g.vs
			if gr.start < nrows {
				gy = rowY[gr.start]
			} else if nrows > 0 {
				gy = rowY[nrows-1] + rowH[nrows-1]
			}
		}
		gr.box.SetRect(innerX, gy, innerW, gh)
	}

	// 7. collapsed borders
	if g.collapse {
		lineY := make([]float64, nrows+1)
		for r := range rowY {
			lineY[r] = rowY[r]
		}
		lineY[nrows] = g.bp.Top
		if nrows > 0 {
			lineY[nrows] = rowY[nrows-1] + rowH[nrows-1]
		}
		if n == 0 {
			lineX[0] = g.bp.Left
		}
		res.Borders = g.segments(lineX, lineY, W, H)
	}

	// 8. baseline
	if nrows > 0 {
		first := 0
		for first < nrows-1 && g.rowCollapsed(first) {
			first++
		}
		if hasBase[first] {
			res.Baseline = rowY[first] + rowBase[first]
		} else {
			b, any := 0.0, false
			for i := range g.cells {
				c := &g.cells[i]
				if c.row == first && c.rspan == 1 {
					b = math.Max(b, rowH[first]-(c.bpV-c.bpTop))
					any = true
				}
			}
			if !any {
				b = rowH[first]
			}
			res.Baseline = rowY[first] + b
		}
	}

	res.Width, res.Height = fc.Clamp(W), fc.Clamp(H)
	res.ColX, res.ColW = colX, colW
	res.RowY, res.RowH = rowY, rowH
	return res
}
