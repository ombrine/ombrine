package table

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

// colCons is the intrinsic constraint of one column (automatic layout).
type colCons struct {
	min, max float64
	fixed    bool    // has a specified px width (from a cell or <col>)
	pct      float64 // percentage width, 0 = none
}

func (c *colCons) isPct() bool { return c.pct > 0 }

// encompass merges a cell (or <col>) constraint into the column, Chrome
// style: a constrained (px width) cell overrides the max of unconstrained
// content.
func (c *colCons) encompass(mn, mx float64, fixed bool, pct float64) {
	if mn > c.min {
		c.min = mn
	}
	switch {
	case c.fixed && fixed:
		c.max = math.Max(c.max, mx)
	case c.fixed:
		// content of unconstrained cells only contributes its minimum
	case fixed:
		c.max = mx
	default:
		c.max = math.Max(c.max, mx)
	}
	if c.max < c.min {
		c.max = c.min
	}
	c.fixed = c.fixed || fixed
	if pct > c.pct {
		c.pct = pct
	}
}

// pctOf returns the percentage of a width-like length (0 if not a plain
// percentage), clamped to [0, 100].
func pctOf(l css.Length) float64 {
	if l.Unit != css.UnitPercent || !finite(l.Value) || l.Value <= 0 {
		return 0
	}
	return math.Min(l.Value, 100)
}

// measure computes (once per call) a cell's intrinsic width constraint.
func (g *grid) measure(c *cellRec) {
	if c.measured {
		return
	}
	c.measured = true
	mn, mx := c.cell.ContentWidths(fc.Indefinite)
	mn, mx = nonNeg(mn), nonNeg(mx)
	if mx < mn {
		mx = mn
	}
	bpH := c.border.H() + fc.Padding(c.cs, fc.Indefinite).H()
	lo, hi := fc.MinMaxWidth(c.cs, fc.Indefinite, bpH)
	lo = nonNeg(lo)
	min := math.Max(mn, lo)
	cmax := mx
	if w, ok := fc.Width(c.cs, fc.Indefinite, bpH); ok {
		cmax = nonNeg(w)
		c.fixed = true
	}
	if hi < cmax {
		cmax = nonNeg(hi)
	}
	c.minW = min
	c.maxW = math.Max(min, cmax)
	c.pct = pctOf(c.cs.Width)
	if c.pct > 0 {
		c.fixed = false
	}
}

// constraints computes the per-column constraints for automatic layout.
func (g *grid) constraints() []colCons {
	n := g.ncols
	cols := make([]colCons, n)
	for c := 0; c < n; c++ {
		s := g.colWidthStyle(c)
		if s == nil {
			continue
		}
		if s.Width.Unit == css.UnitPercent {
			cols[c].encompass(0, 0, false, pctOf(s.Width))
		} else if w, ok := fc.Length(s.Width, fc.Indefinite); ok && !s.Width.IsKeyword() {
			// css-tables-3: a column's min-content width is max(min-width, width)
			w = nonNeg(w)
			cols[c].encompass(w, w, true, 0)
		}
	}
	var spans []int
	for i := range g.cells {
		c := &g.cells[i]
		g.measure(c)
		if c.cspan == 1 {
			cols[c.col].encompass(c.minW, c.maxW, c.fixed, c.pct)
		} else {
			spans = append(spans, i)
		}
	}
	sort.SliceStable(spans, func(a, b int) bool {
		ca, cb := &g.cells[spans[a]], &g.cells[spans[b]]
		if ca.cspan != cb.cspan {
			return ca.cspan < cb.cspan
		}
		return ca.col < cb.col
	})
	for _, i := range spans {
		c := &g.cells[i]
		g.distributeSpan(cols[c.col:c.col+c.cspan], c)
	}
	for i := range cols {
		cols[i].min = nonNeg(cols[i].min)
		cols[i].max = math.Max(cols[i].min, nonNeg(cols[i].max))
	}
	return cols
}

// distributeSpan spreads a spanning cell's min/max/percentage over the
// columns it spans.
func (g *grid) distributeSpan(cols []colCons, c *cellRec) {
	inner := float64(len(cols)-1) * g.hs

	// percentage
	if c.pct > 0 {
		sumPct, sumMax, nonPct := 0.0, 0.0, 0
		for i := range cols {
			if cols[i].isPct() {
				sumPct += cols[i].pct
			} else {
				sumMax += cols[i].max
				nonPct++
			}
		}
		if ex := c.pct - sumPct; ex > 0 && nonPct > 0 {
			for i := range cols {
				if cols[i].isPct() {
					continue
				}
				if sumMax > 0 {
					cols[i].pct = ex * cols[i].max / sumMax
				} else {
					cols[i].pct = ex / float64(nonPct)
				}
			}
		}
	}

	// minimum
	need := c.minW - inner
	sumMin, sumMax := 0.0, 0.0
	for i := range cols {
		sumMin += cols[i].min
		sumMax += cols[i].max
	}
	if need > sumMin {
		// Same algorithm as the table width distribution: percentage
		// columns first, then fixed ones toward their max, then auto ones,
		// then excess to auto columns proportionally to their max.
		w := distribute(need, cols)
		for i := range cols {
			cols[i].min = math.Max(cols[i].min, w[i])
			cols[i].max = math.Max(cols[i].max, cols[i].min)
		}
		sumMax = 0
		for i := range cols {
			sumMax += cols[i].max
		}
	}

	// maximum
	if need := c.maxW - inner; need > sumMax {
		add := spread(need-sumMax, cols)
		for i := range cols {
			cols[i].max += add[i]
		}
	}
}

// spread divides an excess width among columns: auto columns (neither
// fixed nor percentage) proportionally to their max widths, else equally
// among auto columns, else fixed columns proportionally to max, else
// percentage columns proportionally to their percentages, else all columns
// equally.
func spread(excess float64, cols []colCons) []float64 {
	out := make([]float64, len(cols))
	if excess <= 0 || len(cols) == 0 {
		return out
	}
	type class struct {
		in     func(c *colCons) bool
		weight func(c *colCons) float64
	}
	isAuto := func(c *colCons) bool { return !c.fixed && !c.isPct() }
	classes := []class{
		{isAuto, func(c *colCons) float64 { return c.max }},
		{isAuto, func(c *colCons) float64 { return 1 }},
		{func(c *colCons) bool { return c.fixed && !c.isPct() }, func(c *colCons) float64 { return c.max }},
		{func(c *colCons) bool { return c.isPct() }, func(c *colCons) float64 { return c.pct }},
		{func(c *colCons) bool { return true }, func(c *colCons) float64 { return c.max }},
		{func(c *colCons) bool { return true }, func(c *colCons) float64 { return 1 }},
	}
	for _, cl := range classes {
		sum := 0.0
		for i := range cols {
			if cl.in(&cols[i]) {
				if w := cl.weight(&cols[i]); w > 0 {
					sum += w
				}
			}
		}
		if sum <= 0 || !finite(sum) {
			continue
		}
		for i := range cols {
			if cl.in(&cols[i]) {
				if w := cl.weight(&cols[i]); w > 0 {
					out[i] = excess * w / sum
				}
			}
		}
		return out
	}
	return out
}

// effectivePct clamps percentages so that their running sum is <= 100.
func effectivePct(cols []colCons) []float64 {
	p := make([]float64, len(cols))
	run := 0.0
	for i := range cols {
		if cols[i].isPct() {
			v := math.Min(cols[i].pct, math.Max(0, 100-run))
			p[i] = v
			run += v
		}
	}
	return p
}

// gridMinMax returns the sum of column minimums and the max-content width
// of the columns (excluding spacing), with the percentage-based estimate.
func gridMinMax(cols []colCons) (mn, mx float64) {
	p := effectivePct(cols)
	pctMax, pctSum, nonPctMax := 0.0, 0.0, 0.0
	for i := range cols {
		mn += cols[i].min
		mx += cols[i].max
		if cols[i].isPct() {
			if p[i] > 0 && cols[i].max > 0 {
				pctMax = math.Max(pctMax, cols[i].max*100/p[i])
			}
			pctSum += p[i]
		} else {
			nonPctMax += cols[i].max
		}
	}
	if pctSum > 0 && pctSum < 100 && nonPctMax > 0 {
		pctMax = math.Max(pctMax, nonPctMax*100/(100-pctSum))
	}
	mx = math.Max(mx, pctMax)
	mn, mx = nonNeg(mn), nonNeg(mx)
	if mx < mn {
		mx = mn
	}
	return
}

// distribute assigns column widths for an assignable width target
// (automatic layout): interpolate min → percentage guess → fixed (max)
// guess → auto (max) guess, then spread any excess.
func distribute(target float64, cols []colCons) []float64 {
	n := len(cols)
	w := make([]float64, n)
	if n == 0 {
		return w
	}
	target = nonNeg(target)
	sumMin := 0.0
	for i := range cols {
		w[i] = cols[i].min
		sumMin += cols[i].min
	}
	if target <= sumMin {
		return w
	}
	p := effectivePct(cols)
	pw := make([]float64, n) // percentage guess per percentage column
	g1, g2, g3 := sumMin, sumMin, sumMin
	for i := range cols {
		c := &cols[i]
		switch {
		case c.isPct():
			pw[i] = math.Max(c.min, p[i]*target/100)
			g1 += pw[i] - c.min
		case c.fixed:
			g2 += c.max - c.min
		default:
			g3 += c.max - c.min
		}
	}
	g2 += g1 - sumMin
	g3 += g2 - sumMin
	switch {
	case target <= g1:
		t := (target - sumMin) / (g1 - sumMin)
		for i := range cols {
			if cols[i].isPct() {
				w[i] = cols[i].min + t*(pw[i]-cols[i].min)
			}
		}
		return w
	case target <= g2:
		t := (target - g1) / (g2 - g1)
		for i := range cols {
			c := &cols[i]
			if c.isPct() {
				w[i] = pw[i]
			} else if c.fixed {
				w[i] = c.min + t*(c.max-c.min)
			}
		}
		return w
	case target <= g3:
		t := (target - g2) / (g3 - g2)
		for i := range cols {
			c := &cols[i]
			if c.isPct() {
				w[i] = pw[i]
			} else if c.fixed {
				w[i] = c.max
			} else {
				w[i] = c.min + t*(c.max-c.min)
			}
		}
		return w
	}
	for i := range cols {
		if cols[i].isPct() {
			w[i] = pw[i]
		} else {
			w[i] = cols[i].max
		}
	}
	// spread uses the guesses as weights for percentage columns' max
	tmp := make([]colCons, n)
	copy(tmp, cols)
	for i := range tmp {
		tmp[i].max = w[i]
		if tmp[i].isPct() {
			tmp[i].pct = p[i]
		}
	}
	add := spread(target-g3, tmp)
	for i := range w {
		w[i] = nonNeg(w[i] + add[i])
	}
	return w
}

// fixedColumns computes column widths for the fixed table layout algorithm
// given the assignable width target (table width minus borders, padding
// and spacing). As in Blink: percentage columns (from <col> or first-row
// cells) take their percentage of the target, scaled down so they never
// sum to more than 100%; calc() widths with a percentage count as auto; px
// columns take
// their width. When the two together exceed the target, the percentage
// columns shrink proportionally into what the px columns leave (down to
// 0), so the table only grows past its specified width for px columns
// (GitHub's file table: a 100% name column next to a 136px date column
// stays inside its box). Leftover space goes to the auto columns equally,
// else to the px columns, else to the percentage ones, proportionally.
func (g *grid) fixedColumns(target float64) []float64 {
	n := g.ncols
	w := make([]float64, n)
	set := make([]bool, n)
	pct := make([]float64, n) // percentage part of w
	isPct := make([]bool, n)
	target = nonNeg(target)
	calcPct := func(l css.Length) bool { return l.Unit == css.UnitCalc && l.HasPercent() }
	for c := 0; c < n; c++ {
		s := g.colWidthStyle(c)
		if s == nil || calcPct(s.Width) {
			continue
		}
		if v, ok := fc.Length(s.Width, target); ok {
			w[c], set[c] = nonNeg(v), true
			if s.Width.Unit == css.UnitPercent {
				isPct[c], pct[c] = true, w[c]
			}
		}
	}
	for i := range g.cells {
		c := &g.cells[i]
		if c.row != 0 {
			continue
		}
		if calcPct(c.cs.Width) {
			continue
		}
		bpH := c.border.H() + fc.Padding(c.cs, target).H()
		v, ok := fc.Width(c.cs, target, bpH)
		if !ok {
			continue
		}
		per := nonNeg((v - float64(c.cspan-1)*g.hs) / float64(c.cspan))
		perPct := 0.0
		p := c.cs.Width.Unit == css.UnitPercent
		if p {
			perPct = nonNeg(fc.Clamp(c.cs.Width.Value*target/100) / float64(c.cspan))
		}
		for k := c.col; k < c.col+c.cspan; k++ {
			if !set[k] {
				w[k], set[k] = per, true
				isPct[k], pct[k] = p, math.Min(perPct, per)
			}
		}
	}
	// percentages summing to more than 100%: scale them to 100%
	psum := 0.0
	for c := 0; c < n; c++ {
		psum += pct[c]
	}
	if psum > target && psum > 0 {
		k := target / psum
		for c := 0; c < n; c++ {
			w[c] = nonNeg(w[c] - pct[c]*(1-k))
		}
	}
	fixedSum, pctSum, nauto := 0.0, 0.0, 0
	for c := 0; c < n; c++ {
		switch {
		case !set[c]:
			nauto++
		case isPct[c]:
			pctSum += w[c]
		default:
			fixedSum += w[c]
		}
	}
	if fixedSum+pctSum > target && pctSum > 0 {
		k := nonNeg(target-fixedSum) / pctSum
		for c := 0; c < n; c++ {
			if set[c] && isPct[c] {
				w[c] *= k
			}
		}
		pctSum *= k
	}
	sum := fixedSum + pctSum
	if nauto > 0 {
		each := nonNeg((target - sum) / float64(nauto))
		for c := 0; c < n; c++ {
			if !set[c] {
				w[c] = each
			}
		}
	} else if sum < target && n > 0 {
		// to the px columns if any, else to the percentage ones
		grp, gsum, gn := func(c int) bool { return !isPct[c] }, fixedSum, 0
		for c := 0; c < n; c++ {
			if !isPct[c] {
				gn++
			}
		}
		if gn == 0 {
			grp, gsum, gn = func(int) bool { return true }, pctSum, n
		}
		ex := target - sum
		for c := 0; c < n; c++ {
			if !grp(c) {
				continue
			}
			if gsum > 0 {
				w[c] += ex * w[c] / gsum
			} else {
				w[c] += ex / float64(gn)
			}
		}
	}
	return w
}

// isFixed reports whether the fixed table layout algorithm applies, and
// the resolved specified border-box width.
func (g *grid) specWidth(cbW float64) (float64, bool) {
	w, ok := fc.Width(g.cs, cbW, g.bp.H())
	if !ok {
		return 0, false
	}
	return nonNeg(w), true
}

// widths computes the used border-box width of the grid box and the column
// widths. availW < 0 means unconstrained.
func (g *grid) widths(cbW, availW float64) (float64, []float64) {
	bpH := g.bp.H()
	sp := g.spacingH()
	if g.t.HasForcedWidth {
		w := nonNeg(g.t.ForcedWidth)
		if mw := g.t.MinWidth; finite(mw) && mw > w {
			w = fc.Clamp(mw)
		}
		if g.cs.TableLayout == css.TableLayoutFixed {
			w = math.Max(w, bpH)
			cols := g.fixedColumns(w - bpH - sp)
			sum := 0.0
			for _, v := range cols {
				sum += v
			}
			return g.collapseCols(nonNeg(math.Max(w, sum+sp+bpH)), cols)
		}
		cons := g.visConstraints()
		mn, _ := gridMinMax(cons)
		tmin := mn + sp + bpH
		if w < tmin {
			w = tmin
		}
		return g.collapseCols(w, distribute(w-bpH-sp, cons))
	}
	spec, hasSpec := g.specWidth(cbW)
	if hasSpec && g.cs.TableLayout == css.TableLayoutFixed {
		lo, hi := fc.MinMaxWidth(g.cs, cbW, bpH)
		spec = math.Max(fc.ClampSize(spec, lo, hi), bpH)
		if mw := g.t.MinWidth; finite(mw) && mw > spec {
			spec = fc.Clamp(mw)
		}
		cols := g.fixedColumns(spec - bpH - sp)
		sum := 0.0
		for _, v := range cols {
			sum += v
		}
		return g.collapseCols(nonNeg(math.Max(spec, sum+sp+bpH)), cols)
	}
	cons := g.visConstraints()
	mn, mx := gridMinMax(cons)
	tmin, tmax := mn+sp+bpH, mx+sp+bpH
	var w float64
	if hasSpec {
		w = spec
	} else {
		w = tmax
		if finite(availW) && availW >= 0 && availW < w {
			w = availW
		}
	}
	lo, hi := fc.MinMaxWidth(g.cs, cbW, bpH)
	w = fc.ClampSize(w, lo, hi)
	w = nonNeg(math.Max(w, tmin))
	if mw := g.t.MinWidth; finite(mw) && mw > w {
		w = fc.Clamp(mw)
	}
	return g.collapseCols(w, distribute(w-bpH-sp, cons))
}

// visConstraints is constraints() with collapsed columns zeroed.
func (g *grid) visConstraints() []colCons {
	cons := g.constraints()
	for c := range cons {
		if g.colCollapsed(c) {
			cons[c] = colCons{fixed: true}
		}
	}
	return cons
}

// collapseCols removes the width of visibility:collapse columns.
func (g *grid) collapseCols(w float64, cols []float64) (float64, []float64) {
	for c := range cols {
		if g.colCollapsed(c) {
			w -= cols[c]
			cols[c] = 0
		}
	}
	return nonNeg(w), cols
}
