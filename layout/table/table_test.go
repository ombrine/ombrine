package table

import (
	"math"
	"testing"
	"time"

	"browser/css"
	"browser/layout/fc"
)

// ---------------------------------------------------------------------------
// fakes

type fakeCell struct {
	style      *css.ComputedStyle
	minC, maxC float64 // content widths excluding border+padding
	contentH   float64 // fixed content height (when area == 0)
	area       float64 // text-like: height = ceil(area/contentW)*lineH
	lineH      float64
	baseline   float64 // from content-box top; NaN = none

	collapsed    *fc.Edges
	w, h, x, y   float64
	shift        float64
	layouts, cws int
	lastForced   float64
}

func (f *fakeCell) Style() *css.ComputedStyle { return f.style }
func (f *fakeCell) bp(cbW float64) fc.Edges {
	b := fc.Border(f.style)
	if f.collapsed != nil {
		b = *f.collapsed
	}
	return b.Add(fc.Padding(f.style, cbW))
}
func (f *fakeCell) ContentWidths(cbW float64) (float64, float64) {
	f.cws++
	bp := f.bp(cbW).H()
	return f.minC + bp, f.maxC + bp
}
func (f *fakeCell) Layout(w, h, cbW, cbH float64) fc.Result {
	f.layouts++
	bp := f.bp(cbW)
	ch := f.contentH
	if f.area > 0 {
		cw := math.Max(1, w-bp.H())
		ch = math.Ceil(f.area/cw) * f.lineH
	}
	nat := ch + bp.V()
	f.w = w
	f.lastForced = h
	if h >= 0 {
		f.h = h
	} else {
		f.h = nat
	}
	base := math.NaN()
	if !math.IsNaN(f.baseline) {
		base = bp.Top + f.baseline
	}
	return fc.Result{Height: nat, Baseline: base, LastBaseline: base}
}
func (f *fakeCell) SetPosition(x, y float64)                       { f.x, f.y = x, y }
func (f *fakeCell) AspectRatio() float64                           { return 0 }
func (f *fakeCell) IsReplaced() bool                               { return false }
func (f *fakeCell) SetCollapsedBorder(e fc.Edges)                  { f.collapsed = &e }
func (f *fakeCell) ShiftContent(dy float64)                        { f.shift = dy }
func (f *fakeCell) slot() Slot                                     { return Slot{Cell: f, ColSpan: 1, RowSpan: 1} }
func (f *fakeCell) span(c, r int) Slot                             { return Slot{Cell: f, ColSpan: c, RowSpan: r} }
func (f *fakeCell) withStyle(m func(*css.ComputedStyle)) *fakeCell { m(f.style); return f }

type rect struct{ x, y, w, h float64 }
type fakePos struct {
	r   rect
	set bool
}

func (p *fakePos) SetRect(x, y, w, h float64) { p.r, p.set = rect{x, y, w, h}, true }

func style(m func(*css.ComputedStyle)) *css.ComputedStyle {
	s := css.InitialStyle()
	noBorders(s)
	if m != nil {
		m(s)
	}
	return s
}

func noBorders(s *css.ComputedStyle) {
	s.BorderTopWidth, s.BorderRightWidth, s.BorderBottomWidth, s.BorderLeftWidth = 0, 0, 0, 0
	s.BorderTopStyle, s.BorderRightStyle, s.BorderBottomStyle, s.BorderLeftStyle = 0, 0, 0, 0
}

func cell(minC, maxC, h float64) *fakeCell {
	return &fakeCell{style: style(nil), minC: minC, maxC: maxC, contentH: h, baseline: math.NaN()}
}

func tableStyle(spacing float64, m func(*css.ComputedStyle)) *css.ComputedStyle {
	return style(func(s *css.ComputedStyle) {
		s.BorderSpacing = css.Spacing{H: spacing, V: spacing}
		if m != nil {
			m(s)
		}
	})
}

func body(rows ...[]Slot) RowGroup {
	g := RowGroup{Kind: Body}
	for _, r := range rows {
		g.Rows = append(g.Rows, Row{Style: style(nil), Cells: r})
	}
	return g
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func eq(t *testing.T, what string, got, want float64) {
	t.Helper()
	if !near(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func eqs(t *testing.T, what string, got []float64, want ...float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
		return
	}
	for i := range got {
		if !near(got[i], want[i]) {
			t.Errorf("%s = %v, want %v", what, got, want)
			return
		}
	}
}

func setBorder(s *css.ComputedStyle, w float64, st css.BorderStyle, c css.Color) {
	s.BorderTopWidth, s.BorderRightWidth, s.BorderBottomWidth, s.BorderLeftWidth = w, w, w, w
	s.BorderTopStyle, s.BorderRightStyle, s.BorderBottomStyle, s.BorderLeftStyle = st, st, st, st
	s.BorderTopColor, s.BorderRightColor, s.BorderBottomColor, s.BorderLeftColor = c, c, c, c
}

// ---------------------------------------------------------------------------
// automatic layout

// 3x3 table: column mins 20,30,50 and maxes 50,100,150.
func grid3x3() (*Table, [][]*fakeCell) {
	mins := [3][3]float64{{10, 30, 50}, {20, 5, 40}, {5, 10, 20}}
	maxs := [3][3]float64{{50, 100, 150}, {30, 60, 100}, {40, 20, 150}}
	cells := make([][]*fakeCell, 3)
	g := RowGroup{Kind: Body}
	for r := 0; r < 3; r++ {
		var row []Slot
		for c := 0; c < 3; c++ {
			fcl := cell(mins[r][c], maxs[r][c], 20)
			cells[r] = append(cells[r], fcl)
			row = append(row, fcl.slot())
		}
		g.Rows = append(g.Rows, Row{Style: style(nil), Cells: row})
	}
	return &Table{Style: tableStyle(2, nil), Groups: []RowGroup{g}}, cells
}

func TestAuto3x3(t *testing.T) {
	tb, cells := grid3x3()
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 308)
	eqs(t, "ColW", res.ColW, 50, 100, 150)
	eqs(t, "ColX", res.ColX, 2, 54, 156)
	eqs(t, "RowY", res.RowY, 2, 24, 46)
	eqs(t, "RowH", res.RowH, 20, 20, 20)
	eq(t, "height", res.Height, 68)
	c := cells[1][2]
	eq(t, "cell x", c.x, 156)
	eq(t, "cell y", c.y, 24)
	eq(t, "cell w", c.w, 150)
	eq(t, "cell h", c.h, 20)
	if len(res.Borders) != 0 {
		t.Errorf("separated model produced borders")
	}
	for _, row := range cells {
		for _, c := range row {
			if c.layouts > 2 || c.cws > 1 {
				t.Fatalf("too many calls: layouts=%d contentWidths=%d", c.layouts, c.cws)
			}
		}
	}
}

func TestAutoBorderPadding(t *testing.T) {
	tb, cells := grid3x3()
	setBorder(tb.Style, 1, css.BorderStyleSolid, css.Black)
	tb.Style.PaddingTop, tb.Style.PaddingRight, tb.Style.PaddingBottom, tb.Style.PaddingLeft = css.Px(3), css.Px(3), css.Px(3), css.Px(3)
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 316)
	eqs(t, "ColX", res.ColX, 6, 58, 160)
	eq(t, "height", res.Height, 76)
	eq(t, "cell y", cells[0][0].y, 6)
	min, max := IntrinsicWidths(tb, 1000)
	eq(t, "min", min, 116)
	eq(t, "max", max, 316)
}

func TestAutoInterpolation(t *testing.T) {
	tb, _ := grid3x3()
	// assignable 200: halfway between sum(min)=100 and sum(max)=300
	res := Layout(tb, 1000, -1, 208)
	eq(t, "width", res.Width, 208)
	eqs(t, "ColW", res.ColW, 35, 65, 100)
	// below the minimum: columns at min, table at min-content
	res = Layout(tb, 1000, -1, 50)
	eq(t, "width", res.Width, 108)
	eqs(t, "ColW", res.ColW, 20, 30, 50)
}

func TestIntrinsicWidths(t *testing.T) {
	tb, _ := grid3x3()
	min, max := IntrinsicWidths(tb, 1000)
	eq(t, "min", min, 108)
	eq(t, "max", max, 308)
	tb.Style.Width = css.Px(200)
	min, max = IntrinsicWidths(tb, 1000)
	eq(t, "spec min", min, 200)
	eq(t, "spec max", max, 200)
	tb.Style.Width = css.Px(50)
	min, max = IntrinsicWidths(tb, 1000)
	eq(t, "small spec", min, 108)
	eq(t, "small spec max", max, 108)
	// specified width is a minimum in Layout too
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "layout small spec", res.Width, 108)
}

func pctFixedTable() *Table {
	a := cell(10, 40, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Pct(50) })
	b := cell(20, 200, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(100) })
	c := cell(10, 300, 10)
	return &Table{Style: tableStyle(2, nil), Groups: []RowGroup{body([]Slot{a.slot(), b.slot(), c.slot()})}}
}

func TestPercentAndFixed(t *testing.T) {
	tb := pctFixedTable()
	tb.Style.Width = css.Px(408)
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 408)
	eqs(t, "ColW", res.ColW, 200, 100, 100)

	// squeezed: percent column at its percentage, fixed interpolated
	tb.Style.Width = css.Px(143)
	res = Layout(tb, 1000, -1, 1000)
	eqs(t, "ColW squeezed", res.ColW, 67.5, 57.5, 10)

	// auto width: max-content honours the percentage (300 auto px are 50%)
	tb.Style.Width = css.LengthAuto
	res = Layout(tb, 1000, -1, 10000)
	eq(t, "auto width", res.Width, 808)
	eqs(t, "ColW auto", res.ColW, 400, 100, 300)
	_, max := IntrinsicWidths(tb, -1)
	eq(t, "intrinsic max", max, 808)
}

func TestColspanDistribution(t *testing.T) {
	a := cell(112, 302, 10)
	b := cell(10, 50, 10)
	c := cell(10, 150, 10)
	tb := &Table{Style: tableStyle(2, nil), Groups: []RowGroup{body([]Slot{a.span(2, 1)}, []Slot{b.slot(), c.slot()})}}
	// cell A (min 112, max 302 incl. 2px inner spacing → 110/300 over the
	// columns) raises mins halfway toward max (30, 80) and spreads the max
	// excess 100 proportionally to the column maxes (50:150).
	min, max := IntrinsicWidths(tb, -1)
	eq(t, "min", min, 6+110)
	eq(t, "max", max, 6+300)
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 306)
	eqs(t, "ColW", res.ColW, 75, 225)
	eq(t, "spanning cell width", a.w, 302)
	res = Layout(tb, 1000, -1, 6+110)
	eqs(t, "ColW min", res.ColW, 30, 80)
	eq(t, "spanning cell x", a.x, 2)
}

func TestColspanMinSimple(t *testing.T) {
	a := cell(112, 112, 10)
	b := cell(10, 50, 10)
	c := cell(10, 150, 10)
	tb := &Table{Style: tableStyle(2, nil), Groups: []RowGroup{body([]Slot{a.span(2, 1)}, []Slot{b.slot(), c.slot()})}}
	min, max := IntrinsicWidths(tb, -1)
	// need 110 over min 20 / max 200: t = 0.5 → mins 30, 80
	eq(t, "min", min, 6+110)
	eq(t, "max", max, 206)
	res := Layout(tb, 1000, -1, 6+110)
	eqs(t, "ColW", res.ColW, 30, 80)
}

func TestTableWiderThanMax(t *testing.T) {
	tb, _ := grid3x3()
	tb.Style.Width = css.Px(608)
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 608)
	eqs(t, "ColW", res.ColW, 100, 200, 300)

	// a fixed-width column does not grow; auto columns take the excess
	tb, cells := grid3x3()
	cells[0][1].style.Width = css.Px(100)
	tb.Style.Width = css.Px(608)
	res = Layout(tb, 1000, -1, 1000)
	eqs(t, "ColW fixed", res.ColW, 125, 100, 375)

	// percentage of the cb width
	tb, _ = grid3x3()
	tb.Style.Width = css.Pct(50)
	res = Layout(tb, 1216, -1, 1216)
	eqs(t, "ColW pct", res.ColW, 100, 200, 300)
}

func TestColElementWidth(t *testing.T) {
	tb, _ := grid3x3()
	tb.Columns = []Column{{Style: style(func(s *css.ComputedStyle) { s.Width = css.Px(80) })}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "ColW", res.ColW, 80, 100, 150)
	tb.Style.Width = css.Px(8 + 80 + 100 + 150 + 30)
	res = Layout(tb, 1000, -1, 1000)
	// excess 30 goes to the auto columns proportionally to max (100:150)
	eqs(t, "ColW grow", res.ColW, 80, 112, 168)
}

// ---------------------------------------------------------------------------
// fixed layout

func TestFixedLayout(t *testing.T) {
	a := cell(500, 500, 10)
	b := cell(500, 500, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(60) })
	c := cell(500, 500, 10)
	tb := &Table{
		Style:   tableStyle(0, func(s *css.ComputedStyle) { s.TableLayout = css.TableLayoutFixed; s.Width = css.Px(300) }),
		Columns: []Column{{Style: style(func(s *css.ComputedStyle) { s.Width = css.Px(100) })}},
		Groups:  []RowGroup{body([]Slot{a.slot(), b.slot(), c.slot()}, []Slot{cell(0, 0, 5).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(250) }).slot()})},
	}
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "width", res.Width, 300)
	eqs(t, "ColW", res.ColW, 100, 60, 140)
	if a.cws != 0 {
		t.Errorf("fixed layout measured content widths")
	}
	min, max := IntrinsicWidths(tb, 1000)
	eq(t, "intrinsic", min, 300)
	eq(t, "intrinsic max", max, 300)
}

func TestFixedLayoutSpanAndEqual(t *testing.T) {
	a := cell(0, 0, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(50) })
	b := cell(0, 0, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(104) })
	c := cell(0, 0, 10)
	d := cell(0, 0, 10)
	tb := &Table{
		Style:  tableStyle(2, func(s *css.ComputedStyle) { s.TableLayout = css.TableLayoutFixed; s.Width = css.Px(416) }),
		Groups: []RowGroup{body([]Slot{a.slot(), b.span(2, 1), c.slot(), d.slot()})},
	}
	res := Layout(tb, 1000, -1, 1000)
	// assignable 416-12=404; spanning 104 = 2*51 + 2 spacing; rest (404-152)/2
	eqs(t, "ColW", res.ColW, 50, 51, 51, 126, 126)
	eq(t, "span cell w", b.w, 104)

	// columns wider than the specified width: table grows
	tb.Style.Width = css.Px(100)
	tb.Columns = []Column{{Style: style(func(s *css.ComputedStyle) { s.Width = css.Px(300) })}, {Style: style(func(s *css.ComputedStyle) { s.Width = css.Px(300) })}}
	res = Layout(tb, 1000, -1, 1000)
	eq(t, "grown width", res.Width, 300+300+51+0+0+12)
}

// A fixed-layout table with a percentage width against an indefinite
// containing block (shrink-to-fit ancestor, e.g. a booking.com date-picker
// month in a flex row): min-content = fixed columns + spacing, content
// ignored; max-content = 1e6 like Blink, so the ancestor fills the space.
func TestFixedLayoutPercentWidthIntrinsic(t *testing.T) {
	a := cell(200, 300, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(50) })
	b := cell(200, 300, 10)
	tb := &Table{
		Style:  tableStyle(2, func(s *css.ComputedStyle) { s.TableLayout = css.TableLayoutFixed; s.Width = css.Pct(100) }),
		Groups: []RowGroup{body([]Slot{a.slot(), b.slot()})},
	}
	min, max := IntrinsicWidths(tb, -1)
	eq(t, "min", min, 50+6)
	eq(t, "max", max, pctFixedTableMax)
	// auto layout keeps the content-based widths
	tb.Style.TableLayout = css.TableLayoutAuto
	_, max = IntrinsicWidths(tb, -1)
	if max >= pctFixedTableMax {
		t.Errorf("auto layout max = %v", max)
	}
}

// Fixed layout with percentage and px columns that do not fit (GitHub's
// repository file table on a phone: a colspan=2 width:100% name header
// next to a 136px date column overflowed its 380px box by 136px). As in
// Blink the percentage columns shrink into what the px columns leave and
// the table keeps its width; values checked against Chromium 156.
func TestFixedLayoutPercentShrink(t *testing.T) {
	pct := func(p float64) func(*css.ComputedStyle) {
		return func(s *css.ComputedStyle) { s.Width = css.Pct(p) }
	}
	px := func(v float64) func(*css.ComputedStyle) {
		return func(s *css.ComputedStyle) { s.Width = css.Px(v) }
	}
	fixed := func(m func(*css.ComputedStyle)) *css.ComputedStyle {
		return tableStyle(0, func(s *css.ComputedStyle) {
			s.TableLayout = css.TableLayoutFixed
			s.Width = css.Pct(100)
			if m != nil {
				m(s)
			}
		})
	}
	// the GitHub shape: 100% over two columns + 136px
	name := cell(300, 300, 10).withStyle(pct(100))
	tb := &Table{Style: fixed(nil), Groups: []RowGroup{body(
		[]Slot{name.span(2, 1), cell(0, 0, 10).withStyle(px(136)).slot()},
		[]Slot{cell(0, 0, 10).slot(), cell(0, 0, 10).slot(), cell(0, 0, 10).slot()})}}
	res := Layout(tb, 380, -1, 380)
	eq(t, "github width", res.Width, 380)
	eqs(t, "github ColW", res.ColW, 122, 122, 136)

	// 80% + 20% + 50px in 400: the percentages share the 350 left
	tb = &Table{Style: fixed(nil), Groups: []RowGroup{body([]Slot{
		cell(0, 0, 10).withStyle(pct(80)).slot(), cell(0, 0, 10).withStyle(pct(20)).slot(), cell(0, 0, 10).withStyle(px(50)).slot()})}}
	res = Layout(tb, 400, -1, 400)
	eq(t, "pct+px width", res.Width, 400)
	eqs(t, "pct+px ColW", res.ColW, 280, 70, 50)

	// px columns wider than the table: it grows to them, percentages get 0
	tb = &Table{Style: fixed(nil), Groups: []RowGroup{body([]Slot{
		cell(0, 0, 10).withStyle(pct(50)).slot(), cell(0, 0, 10).withStyle(px(450)).slot()})}}
	res = Layout(tb, 400, -1, 400)
	eq(t, "px overflow width", res.Width, 450)
	eqs(t, "px overflow ColW", res.ColW, 0, 450)

	// 90% + 20% (padding 40 on the first): the percentages are scaled to
	// 100% (327.27 + 40, 72.73), then the 440 to 400
	tb = &Table{Style: fixed(nil), Groups: []RowGroup{body([]Slot{
		cell(0, 0, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Pct(90); s.PaddingLeft = css.Px(40) }).slot(),
		cell(0, 0, 10).withStyle(pct(20)).slot()})}}
	res = Layout(tb, 400, -1, 400)
	eq(t, "over 100% width", res.Width, 400)
	eqs(t, "over 100% ColW", res.ColW, (3600.0/11+40)*400/440, 800.0/11*400/440)

	// <col> 60% 60% 100px, an auto column: percentages fill 300, auto 0
	tb = &Table{Style: fixed(nil),
		Columns: []Column{{Style: style(pct(60))}, {Style: style(pct(60))}, {Style: style(px(100))}},
		Groups:  []RowGroup{body([]Slot{cell(0, 0, 10).slot(), cell(0, 0, 10).slot(), cell(0, 0, 10).slot(), cell(0, 0, 10).slot()})}}
	res = Layout(tb, 400, -1, 400)
	eqs(t, "col ColW", res.ColW, 150, 150, 100, 0)

	// room to spare, no auto column: it goes to the px column
	tb = &Table{Style: fixed(nil), Groups: []RowGroup{body([]Slot{
		cell(0, 0, 10).withStyle(pct(20)).slot(), cell(0, 0, 10).withStyle(px(100)).slot()})}}
	res = Layout(tb, 400, -1, 400)
	eqs(t, "grow ColW", res.ColW, 80, 320)

	// min-content (width:100% against an indefinite block): percentage
	// columns count for nothing, their padding included
	tb = &Table{Style: fixed(nil), Groups: []RowGroup{body([]Slot{
		cell(0, 0, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Pct(50); s.PaddingLeft = css.Px(30) }).slot(),
		cell(0, 0, 10).withStyle(px(100)).slot()})}}
	min, _ := IntrinsicWidths(tb, -1)
	eq(t, "min-content", min, 100)
}

// ---------------------------------------------------------------------------
// heights

func TestRowspanHeight(t *testing.T) {
	top := func(s *css.ComputedStyle) { s.VerticalAlign.Keyword = css.VerticalAlignKeywordTop }
	a := cell(10, 10, 100).withStyle(top)
	b := cell(10, 10, 20).withStyle(top)
	c := cell(10, 10, 30).withStyle(top)
	tb := &Table{Style: tableStyle(0, nil), Groups: []RowGroup{body([]Slot{a.span(1, 2), b.slot()}, []Slot{c.slot()})}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH", res.RowH, 40, 60)
	eq(t, "a h", a.h, 100)
	eq(t, "b h", b.h, 40)
	eq(t, "c y", c.y, 40)
	eq(t, "c x", c.x, 10)
	eq(t, "height", res.Height, 100)
}

func TestRowspanZeroAndClip(t *testing.T) {
	a := cell(10, 10, 10)
	b := cell(10, 10, 10)
	c := cell(10, 10, 10)
	d := cell(10, 10, 10)
	tb := &Table{Style: tableStyle(0, nil), Groups: []RowGroup{
		body([]Slot{a.span(1, 0), b.slot()}, []Slot{c.slot()}),
		body([]Slot{d.span(1, 5)}),
	}}
	Layout(tb, 1000, -1, 1000)
	eq(t, "a spans both rows", a.h, 20)
	eq(t, "c in column 1", c.x, 10)
	eq(t, "d clipped to its group", d.h, 10)
	eq(t, "d x", d.x, 0)
	eq(t, "d y", d.y, 20)
}

func TestOverlapClipped(t *testing.T) {
	a := cell(10, 10, 10)
	b := cell(10, 10, 10)
	c := cell(10, 10, 10)
	d := cell(10, 10, 10)
	tb := &Table{Style: tableStyle(0, nil), Groups: []RowGroup{
		body([]Slot{a.slot(), b.span(1, 2)}, []Slot{c.span(3, 1), d.slot()}),
	}}
	res := Layout(tb, 1000, -1, 1000)
	if len(res.ColW) != 3 {
		t.Fatalf("cols = %d", len(res.ColW))
	}
	eq(t, "c w", c.w, 10)
	eq(t, "d x", d.x, 20)
}

func TestTableHeightDistribution(t *testing.T) {
	a := cell(10, 10, 10)
	b := cell(10, 10, 30)
	tb := &Table{Style: tableStyle(0, func(s *css.ComputedStyle) { s.Height = css.Px(80) }), Groups: []RowGroup{body([]Slot{a.slot()}, []Slot{b.slot()})}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH", res.RowH, 20, 60)
	eq(t, "height", res.Height, 80)
	// row style height and cell style height
	tb = &Table{Style: tableStyle(0, nil), Groups: []RowGroup{body([]Slot{cell(1, 1, 5).withStyle(func(s *css.ComputedStyle) { s.Height = css.Px(33) }).slot()})}}
	tb.Groups[0].Rows = append(tb.Groups[0].Rows, Row{Style: style(func(s *css.ComputedStyle) { s.Height = css.Px(44) }), Cells: []Slot{cell(1, 1, 5).slot()}})
	res = Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH spec", res.RowH, 33, 44)
}

func TestVerticalAlign(t *testing.T) {
	va := func(k css.VerticalAlignKeyword) func(*css.ComputedStyle) {
		return func(s *css.ComputedStyle) { s.VerticalAlign = css.VerticalAlign{Keyword: k} }
	}
	a := cell(10, 10, 20).withStyle(va(css.VerticalAlignKeywordTop))
	b := cell(10, 10, 10).withStyle(va(css.VerticalAlignKeywordMiddle))
	b.style.PaddingTop, b.style.PaddingBottom = css.Px(5), css.Px(5)
	c := cell(10, 10, 10).withStyle(va(css.VerticalAlignKeywordBottom))
	d := cell(10, 10, 10)
	d.baseline = 8
	e := cell(10, 10, 30)
	e.baseline = 20
	tb := &Table{Style: tableStyle(0, nil), Groups: []RowGroup{body([]Slot{a.slot(), b.slot(), c.slot(), d.slot(), e.slot()})}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH", res.RowH, 30)
	eq(t, "top shift", a.shift, 0)
	eq(t, "middle shift", b.shift, 5)
	eq(t, "bottom shift", c.shift, 20)
	eq(t, "baseline shift d", d.shift, 12)
	eq(t, "baseline shift e", e.shift, 0)
	eq(t, "table baseline", res.Baseline, 20)
	eq(t, "forced height", d.lastForced, 30)

	// baseline alignment can grow the row
	d2 := cell(10, 10, 10)
	d2.baseline = 2
	e2 := cell(10, 10, 12)
	e2.baseline = 10
	tb = &Table{Style: tableStyle(4, nil), Groups: []RowGroup{body([]Slot{d2.slot(), e2.slot()})}}
	res = Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH grown", res.RowH, 18)
	eq(t, "d2 shift", d2.shift, 8)
	eq(t, "baseline", res.Baseline, 14)
}

func TestHeaderFooterOrder(t *testing.T) {
	mk := func(kind GroupKind, h float64) (RowGroup, *fakeCell, *fakePos, *fakePos) {
		c := cell(10, 10, h)
		rp, gp := &fakePos{}, &fakePos{}
		return RowGroup{Kind: kind, Box: gp, Style: style(nil), Rows: []Row{{Box: rp, Style: style(nil), Cells: []Slot{c.slot()}}}}, c, rp, gp
	}
	gb, cb, _, _ := mk(Body, 10)
	gf, cf, rf, _ := mk(Footer, 20)
	gh, ch, rh, ghp := mk(Header, 30)
	gh2, ch2, _, _ := mk(Header, 40)
	tb := &Table{Style: tableStyle(1, nil), Groups: []RowGroup{gb, gf, gh, gh2}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "RowH", res.RowH, 30, 10, 40, 20)
	eqs(t, "RowY", res.RowY, 1, 32, 43, 84)
	eq(t, "header y", ch.y, 1)
	eq(t, "body y", cb.y, 32)
	eq(t, "header2 y", ch2.y, 43)
	eq(t, "footer y", cf.y, 84)
	if rh.r != (rect{1, 1, 10, 30}) || rf.r != (rect{1, 84, 10, 20}) || ghp.r != (rect{1, 1, 10, 30}) {
		t.Errorf("rects: header row %v footer row %v header group %v", rh.r, rf.r, ghp.r)
	}
	eq(t, "height", res.Height, 105)
}

func TestRTL(t *testing.T) {
	tb, cells := grid3x3()
	tb.Style.Direction = css.DirectionRtl
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "ColX", res.ColX, 256, 154, 2)
	eq(t, "cell0 x", cells[0][0].x, 256)
	eq(t, "cell2 x", cells[0][2].x, 2)

	// spanning cell: x is its visually left-most column
	a := cell(0, 0, 10)
	b := cell(0, 50, 10)
	c := cell(0, 100, 10)
	tb = &Table{Style: tableStyle(0, func(s *css.ComputedStyle) { s.Direction = css.DirectionRtl }), Groups: []RowGroup{body([]Slot{a.span(2, 1)}, []Slot{b.slot(), c.slot()})}}
	res = Layout(tb, 1000, -1, 1000)
	eq(t, "span x", a.x, 0)
	eq(t, "b x", b.x, 100)
}

// ---------------------------------------------------------------------------
// collapsing borders

var (
	red   = css.RGB(255, 0, 0)
	blue  = css.RGB(0, 0, 255)
	green = css.RGB(0, 128, 0)
	gray  = css.RGB(128, 128, 128)
)

func collapseTable(cells ...*fakeCell) *Table {
	var row []Slot
	for _, c := range cells {
		row = append(row, c.slot())
	}
	return &Table{
		Style:  tableStyle(5, func(s *css.ComputedStyle) { s.BorderCollapse = css.BorderCollapseCollapse }),
		Groups: []RowGroup{body(row)},
	}
}

func TestCollapseWiderWins(t *testing.T) {
	c0 := cell(20, 20, 10)
	c1 := cell(20, 20, 10)
	setBorder(c0.style, 2, css.BorderStyleSolid, gray)
	setBorder(c1.style, 2, css.BorderStyleSolid, gray)
	c0.style.BorderRightWidth, c0.style.BorderRightColor = 6, red
	tb := collapseTable(c0, c1)
	setBorder(tb.Style, 4, css.BorderStyleSolid, css.Black)
	tb.Style.PaddingLeft = css.Px(50) // ignored in the collapsing model
	res := Layout(tb, 1000, -1, 1000)
	if *c0.collapsed != (fc.Edges{Top: 2, Right: 3, Bottom: 2, Left: 2}) || *c1.collapsed != (fc.Edges{Top: 2, Right: 2, Bottom: 2, Left: 3}) {
		t.Errorf("half widths: %v %v", *c0.collapsed, *c1.collapsed)
	}
	eq(t, "width", res.Width, 54)
	eqs(t, "ColW", res.ColW, 25, 25)
	eqs(t, "ColX", res.ColX, 2, 27)
	eq(t, "height", res.Height, 18)
	eq(t, "c1 x", c1.x, 27)
	eq(t, "c1 y", c1.y, 2)
	want := []BorderSegment{
		{2, 2, 2, 16, 4, css.BorderStyleSolid, css.Black},
		{27, 2, 27, 16, 6, css.BorderStyleSolid, red},
		{52, 2, 52, 16, 4, css.BorderStyleSolid, css.Black},
		{0, 2, 54, 2, 4, css.BorderStyleSolid, css.Black},
		{0, 16, 54, 16, 4, css.BorderStyleSolid, css.Black},
	}
	checkSegs(t, res.Borders, want)
}

func checkSegs(t *testing.T, got, want []BorderSegment) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("segments:\n got  %v\n want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("segment %d: got %v want %v", i, got[i], want[i])
		}
	}
}

func TestCollapseHidden(t *testing.T) {
	c0 := cell(20, 20, 10)
	c1 := cell(20, 20, 10)
	setBorder(c0.style, 2, css.BorderStyleSolid, gray)
	setBorder(c1.style, 2, css.BorderStyleSolid, gray)
	c1.style.BorderTopStyle, c1.style.BorderTopWidth = css.BorderStyleHidden, 0
	tb := collapseTable(c0, c1)
	setBorder(tb.Style, 4, css.BorderStyleSolid, css.Black)
	res := Layout(tb, 1000, -1, 1000)
	eq(t, "c1 top half", c1.collapsed.Top, 0)
	eq(t, "c0 top half", c0.collapsed.Top, 2)
	// top line: only over column 0 (extended at the left outer edge)
	var tops []BorderSegment
	for _, s := range res.Borders {
		if s.Y0 == 2 && s.Y1 == 2 {
			tops = append(tops, s)
		}
	}
	checkSegs(t, tops, []BorderSegment{{0, 2, 25, 2, 4, css.BorderStyleSolid, css.Black}})
}

func TestCollapseStyleRankAndTies(t *testing.T) {
	cs := []*fakeCell{cell(10, 10, 10), cell(10, 10, 10), cell(10, 10, 10), cell(10, 10, 10)}
	for _, c := range cs {
		setBorder(c.style, 2, css.BorderStyleNone, gray)
		c.style.BorderTopWidth, c.style.BorderBottomWidth, c.style.BorderLeftWidth, c.style.BorderRightWidth = 0, 0, 0, 0
	}
	side := func(c *fakeCell, right bool, st css.BorderStyle, col css.Color) {
		if right {
			c.style.BorderRightWidth, c.style.BorderRightStyle, c.style.BorderRightColor = 2, st, col
		} else {
			c.style.BorderLeftWidth, c.style.BorderLeftStyle, c.style.BorderLeftColor = 2, st, col
		}
	}
	side(cs[0], true, css.BorderStyleDotted, red)
	side(cs[1], false, css.BorderStyleDashed, blue) // dashed > dotted
	side(cs[1], true, css.BorderStyleSolid, red)
	side(cs[2], false, css.BorderStyleDouble, blue) // double > solid
	side(cs[2], true, css.BorderStyleSolid, red)
	side(cs[3], false, css.BorderStyleSolid, blue) // tie: left-most wins
	tb := collapseTable(cs...)
	res := Layout(tb, 1000, -1, 1000)
	checkSegs(t, res.Borders, []BorderSegment{
		{11, 0, 11, 10, 2, css.BorderStyleDashed, blue},
		{23, 0, 23, 10, 2, css.BorderStyleDouble, blue},
		{35, 0, 35, 10, 2, css.BorderStyleSolid, red},
	})
	eqs(t, "ColW", res.ColW, 11, 12, 12, 11)

	// rtl: the right-most wins a tie. Visual order is c1 | c0; the line
	// between them has c1.right (blue) vs c0.left (red): c0 is right-most.
	c0, c1 := cell(10, 10, 10), cell(10, 10, 10)
	side(c0, false, css.BorderStyleSolid, red)
	side(c1, true, css.BorderStyleSolid, blue)
	tb = collapseTable(c0, c1)
	tb.Style.Direction = css.DirectionRtl
	res = Layout(tb, 1000, -1, 1000)
	checkSegs(t, res.Borders, []BorderSegment{{11, 0, 11, 10, 2, css.BorderStyleSolid, red}})
	eq(t, "c0 x (right)", c0.x, 11)
	eq(t, "c1 x (left)", c1.x, 0)
	eq(t, "c0 left half", c0.collapsed.Left, 1)
	eq(t, "c1 right half", c1.collapsed.Right, 1)
}

func TestCollapseOrigin(t *testing.T) {
	c0 := cell(10, 10, 10)
	c1 := cell(10, 10, 10)
	c0.style.BorderTopWidth, c0.style.BorderTopStyle, c0.style.BorderTopColor = 2, css.BorderStyleSolid, red
	tb := collapseTable(c0, c1)
	row := &tb.Groups[0].Rows[0]
	row.Style.BorderTopWidth, row.Style.BorderTopStyle, row.Style.BorderTopColor = 2, css.BorderStyleSolid, green
	colStyle := style(func(s *css.ComputedStyle) {
		s.BorderTopWidth, s.BorderTopStyle, s.BorderTopColor = 2, css.BorderStyleSolid, blue
		s.BorderBottomWidth, s.BorderBottomStyle, s.BorderBottomColor = 2, css.BorderStyleSolid, blue
	})
	tb.Columns = []Column{{Style: colStyle}, {Style: colStyle}}
	tb.Style.BorderBottomWidth, tb.Style.BorderBottomStyle, tb.Style.BorderBottomColor = 2, css.BorderStyleSolid, css.Black
	res := Layout(tb, 1000, -1, 1000)
	// top: cell (red) beats row (green) over column 0; row beats column over column 1.
	// bottom: column (blue) beats table (black).
	checkSegs(t, res.Borders, []BorderSegment{
		{0, 1, 10, 1, 2, css.BorderStyleSolid, red},
		{10, 1, 20, 1, 2, css.BorderStyleSolid, green},
		{0, 13, 20, 13, 2, css.BorderStyleSolid, blue},
	})
	eq(t, "height", res.Height, 14)
	eq(t, "c0 y", c0.y, 1)
	eq(t, "c0 h", c0.h, 12)
}

func TestCollapseSpansAndGroups(t *testing.T) {
	// 2x2 with a rowspanning cell; uniform 2px cell borders, groups with a
	// 4px top border on the second group.
	a := cell(10, 10, 10)
	b := cell(10, 10, 10)
	c := cell(10, 10, 10)
	d := cell(10, 10, 10)
	for _, x := range []*fakeCell{a, b, c, d} {
		setBorder(x.style, 2, css.BorderStyleSolid, gray)
	}
	g2 := body([]Slot{d.slot()})
	g2.Style = style(func(s *css.ComputedStyle) {
		s.BorderTopWidth, s.BorderTopStyle, s.BorderTopColor = 4, css.BorderStyleSolid, red
	})
	tb := &Table{
		Style:  tableStyle(0, func(s *css.ComputedStyle) { s.BorderCollapse = css.BorderCollapseCollapse }),
		Groups: []RowGroup{body([]Slot{a.span(1, 2), b.slot()}, []Slot{c.slot()}), g2},
	}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "ColW", res.ColW, 12, 12)
	// a spans rows 0-1: no border between them inside a.
	for _, s := range res.Borders {
		if s.Y0 == s.Y1 && s.Y0 == res.RowY[1] && s.X0 < 12 {
			t.Errorf("border inside spanning cell: %v", s)
		}
	}
	// group boundary: red 4px over both columns
	found := false
	for _, s := range res.Borders {
		if s.Y0 == s.Y1 && s.Y0 == res.RowY[2] && s.Width == 4 && s.Color == red && s.X0 == 0 && s.X1 == 26 {
			found = true
		}
	}
	if !found {
		t.Errorf("group border missing: %v", res.Borders)
	}
	eq(t, "d top half", d.collapsed.Top, 2)
	eq(t, "a bottom half", a.collapsed.Bottom, 2)
	eq(t, "c bottom half", c.collapsed.Bottom, 2)
}

// ---------------------------------------------------------------------------
// robustness

func TestGarbage(t *testing.T) {
	nan := math.NaN()
	inf := math.Inf(1)
	// nil / empty
	_ = Layout(nil, 100, 100, 100)
	r := Layout(&Table{}, nan, nan, nan)
	if !math.IsNaN(r.Baseline) || r.Width != 0 {
		t.Errorf("empty table: %+v", r)
	}
	r = Layout(&Table{Style: tableStyle(3, nil), Groups: []RowGroup{{Kind: Body}}}, 100, -1, 100)
	eq(t, "empty width", r.Width, 0)
	_, _ = IntrinsicWidths(&Table{}, nan)

	// NaN/Inf everywhere
	c := cell(nan, inf, nan)
	c.style.Width = css.Px(nan)
	c.style.PaddingLeft = css.Px(inf)
	c.style.BorderLeftWidth, c.style.BorderLeftStyle = nan, css.BorderStyleSolid
	tb := &Table{Style: tableStyle(nan, func(s *css.ComputedStyle) { s.Width = css.Px(inf); s.Height = css.Px(nan) }), Groups: []RowGroup{body([]Slot{c.slot(), cell(-5, -10, inf).slot()})}}
	for _, collapse := range []bool{false, true} {
		if collapse {
			tb.Style.BorderCollapse = css.BorderCollapseCollapse
		}
		r = Layout(tb, inf, nan, -inf)
		checkFinite(t, r)
		IntrinsicWidths(tb, nan)
		tb.Style.TableLayout = css.TableLayoutFixed
		r = Layout(tb, inf, nan, nan)
		checkFinite(t, r)
	}

	// colspan 1000 x rowspan 65534 in a 1-row table
	big := cell(10, 10, 10)
	tb = &Table{Style: tableStyle(2, nil), Groups: []RowGroup{body([]Slot{big.span(1000, 65534), cell(1, 1, 1).slot()})}}
	r = Layout(tb, 1000, -1, 1000)
	if len(r.ColW) != 1001 || len(r.RowH) != 1 {
		t.Errorf("cols=%d rows=%d", len(r.ColW), len(r.RowH))
	}
	tb.Style.BorderCollapse = css.BorderCollapseCollapse
	checkFinite(t, Layout(tb, 1000, -1, 1000))

	// negative / zero spans
	tb = &Table{Style: tableStyle(2, nil), Groups: []RowGroup{body([]Slot{cell(1, 1, 1).span(-5, -3), cell(1, 1, 1).span(0, 0), {Cell: nil}})}}
	checkFinite(t, Layout(tb, 1000, -1, 1000))
}

func checkFinite(t *testing.T, r Result) {
	t.Helper()
	all := []float64{r.Width, r.Height}
	all = append(all, r.ColX...)
	all = append(all, r.ColW...)
	all = append(all, r.RowY...)
	all = append(all, r.RowH...)
	for _, s := range r.Borders {
		all = append(all, s.X0, s.Y0, s.X1, s.Y1, s.Width)
	}
	for _, v := range all {
		if math.IsNaN(v) || math.IsInf(v, 0) || v > 1e12 || v < -1e12 {
			t.Fatalf("non-finite result: %+v", r)
		}
	}
}

func TestHugeGrid(t *testing.T) {
	// 10k rows each with a colspan-1000 rowspan-0 cell plus more cells: the
	// grid is clamped (rows*cols <= maxSlots).
	g := RowGroup{Kind: Body}
	for i := 0; i < 10000; i++ {
		g.Rows = append(g.Rows, Row{Cells: []Slot{cell(1, 1, 1).span(1000, 0), cell(1, 1, 1).span(1000, 65534)}})
	}
	tb := &Table{Style: tableStyle(1, func(s *css.ComputedStyle) { s.BorderCollapse = css.BorderCollapseCollapse }), Groups: []RowGroup{g}}
	start := time.Now()
	r := Layout(tb, 1000, -1, 1000)
	checkFinite(t, r)
	if len(r.ColW)*len(r.RowH) > maxSlots {
		t.Errorf("grid too large: %d x %d", len(r.RowH), len(r.ColW))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("huge grid took %v", d)
	}
}

func TestPerformance1000x5(t *testing.T) {
	g := RowGroup{Kind: Body}
	var all []*fakeCell
	for i := 0; i < 1000; i++ {
		var row []Slot
		for j := 0; j < 5; j++ {
			c := &fakeCell{style: style(nil), minC: 20, maxC: 200, area: 2000, lineH: 10, baseline: 8}
			all = append(all, c)
			row = append(row, c.slot())
		}
		g.Rows = append(g.Rows, Row{Style: style(nil), Cells: row})
	}
	for _, collapse := range []bool{false, true} {
		tb := &Table{Style: tableStyle(2, nil), Groups: []RowGroup{g}}
		if collapse {
			tb.Style.BorderCollapse = css.BorderCollapseCollapse
		}
		for _, c := range all {
			c.layouts, c.cws = 0, 0
		}
		start := time.Now()
		r := Layout(tb, 800, -1, 512)
		if d := time.Since(start); d > time.Second {
			t.Errorf("1000x5 took %v", d)
		}
		for _, c := range all {
			if c.layouts > 2 || c.cws > 1 {
				t.Fatalf("calls: layouts=%d cws=%d", c.layouts, c.cws)
			}
		}
		if !collapse {
			// 512 - 12 spacing = 500 → 100 per column; text 2000/100 → 20 lines
			eqs(t, "ColW", r.ColW, 100, 100, 100, 100, 100)
			eq(t, "row h", r.RowH[999], 200)
			eq(t, "height", r.Height, 1000*202+2)
		}
	}
}

func TestVisibilityCollapse(t *testing.T) {
	tb, cells := grid3x3()
	tb.Groups[0].Rows[1].Style.Visibility = css.VisibilityCollapse
	tb.Columns = []Column{{}, {Style: style(func(s *css.ComputedStyle) { s.Visibility = css.VisibilityCollapse })}}
	res := Layout(tb, 1000, -1, 1000)
	eqs(t, "ColW", res.ColW, 50, 0, 150)
	eqs(t, "ColX", res.ColX, 2, 54, 54)
	eq(t, "width", res.Width, 206)
	eqs(t, "RowH", res.RowH, 20, 0, 20)
	eqs(t, "RowY", res.RowY, 2, 24, 24)
	eq(t, "height", res.Height, 46)
	eq(t, "collapsed cell h", cells[1][0].h, 0)
	eq(t, "cell after collapsed row", cells[2][2].y, 24)
}

func TestColspanPrefersFixedThenAuto(t *testing.T) {
	a := cell(60, 60, 10)
	b := cell(10, 10, 10).withStyle(func(s *css.ComputedStyle) { s.Width = css.Px(60) })
	c := cell(10, 100, 10)
	tb := &Table{Style: tableStyle(0, nil), Groups: []RowGroup{body([]Slot{a.span(2, 1)}, []Slot{b.slot(), c.slot()})}}
	min, max := IntrinsicWidths(tb, -1)
	// need 60 over mins 10+10: the fixed column grows toward its 60px first
	eq(t, "min", min, 60)
	eq(t, "max", max, 160)
	res := Layout(tb, 1000, -1, 60)
	eqs(t, "ColW", res.ColW, 50, 10)
}
