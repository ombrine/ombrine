package flex

import (
	"math"
	"sync"
	"testing"
	"time"

	"browser/css"
	"browser/layout/fc"
)

// fake is a test item. Its content box has min/max-content widths minW/maxW
// and a height of h, or area/innerWidth when area > 0 (text-like).
type fake struct {
	cs         *css.ComputedStyle
	minW, maxW float64
	h          float64
	area       float64
	bl         float64 // baseline from the content-box top; NaN = none
	ratio      float64

	// recorded
	w, hh, x, y float64
	forcedH     float64
	layouts     int
	cwCalls     int
}

func (f *fake) Style() *css.ComputedStyle { return f.cs }
func (f *fake) AspectRatio() float64      { return f.ratio }
func (f *fake) IsReplaced() bool          { return false }
func (f *fake) SetPosition(x, y float64)  { f.x, f.y = x, y }

func (f *fake) ContentWidths(cbW float64) (float64, float64) {
	f.cwCalls++
	bp := fc.BorderPadding(f.cs, cbW).H()
	return f.minW + bp, f.maxW + bp
}

func (f *fake) Layout(w, h, cbW, cbH float64) fc.Result {
	f.layouts++
	bp := fc.BorderPadding(f.cs, cbW)
	f.w = w
	f.forcedH = h
	var hh float64
	if h >= 0 {
		hh = h
	} else {
		if v, ok := fc.Height(f.cs, cbH, bp.V()); ok {
			hh = v
		} else if f.area > 0 {
			hh = f.area/math.Max(w-bp.H(), 1) + bp.V()
		} else {
			hh = f.h + bp.V()
		}
		lo, hi := fc.MinMaxHeight(f.cs, cbH, bp.V())
		hh = fc.ClampSize(hh, lo, hi)
	}
	f.hh = hh
	b := math.NaN()
	if !math.IsNaN(f.bl) {
		b = f.bl + bp.Top
	}
	return fc.Result{Height: hh, Baseline: b, LastBaseline: b}
}

// baseStyle is the initial style with computed border widths (style none
// → 0; InitialStyle keeps the "medium" widths).
func baseStyle() *css.ComputedStyle {
	cs := css.InitialStyle()
	cs.BorderTopWidth, cs.BorderRightWidth, cs.BorderBottomWidth, cs.BorderLeftWidth = 0, 0, 0, 0
	return cs
}

func newFake(minW, maxW, h float64, mods ...func(*css.ComputedStyle)) *fake {
	cs := baseStyle()
	for _, m := range mods {
		m(cs)
	}
	return &fake{cs: cs, minW: minW, maxW: maxW, h: h, bl: math.NaN()}
}

func container(w, h float64, mods ...func(*css.ComputedStyle)) fc.Container {
	cs := baseStyle()
	cs.Display = css.DisplayFlex
	for _, m := range mods {
		m(cs)
	}
	return fc.Container{Style: cs, ContentW: w, ContentH: h, MinH: 0, MaxH: math.Inf(1)}
}

func items(fs ...*fake) []fc.Item {
	out := make([]fc.Item, len(fs))
	for i, f := range fs {
		out[i] = f
	}
	return out
}

// style modifiers
func flex(grow, shrink float64, basis css.Length) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.FlexGrow, cs.FlexShrink, cs.FlexBasis = grow, shrink, basis }
}
func width(v float64) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.Width = css.Px(v) }
}
func height(v float64) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.Height = css.Px(v) }
}
func dir(d css.FlexDirection) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.FlexDirection = d }
}
func justify(k css.AlignKeyword) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.JustifyContent = css.Alignment{Keyword: k} }
}
func alignItems(k css.AlignKeyword) func(*css.ComputedStyle) {
	return func(cs *css.ComputedStyle) { cs.AlignItems = css.Alignment{Keyword: k} }
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func check(t *testing.T, what string, got, want float64) {
	t.Helper()
	if !near(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func checkBox(t *testing.T, name string, f *fake, x, y, w, h float64) {
	t.Helper()
	if !near(f.x, x) || !near(f.y, y) || !near(f.w, w) || !near(f.hh, h) {
		t.Errorf("%s: got x=%v y=%v w=%v h=%v, want x=%v y=%v w=%v h=%v", name, f.x, f.y, f.w, f.hh, x, y, w, h)
	}
}

func TestEqualFlexWithGap(t *testing.T) {
	c := container(320, fc.Indefinite, func(cs *css.ComputedStyle) { cs.ColumnGap = css.Px(10) })
	c.OffsetX, c.OffsetY = 5, 7
	a := newFake(10, 50, 20, flex(1, 1, css.Px(0)))
	b := newFake(10, 50, 30, flex(1, 1, css.Px(0)))
	d := newFake(10, 50, 20, flex(1, 1, css.Px(0)))
	res := Layout(c, items(a, b, d))
	checkBox(t, "a", a, 5, 7, 100, 30)
	checkBox(t, "b", b, 115, 7, 100, 30)
	checkBox(t, "d", d, 225, 7, 100, 30)
	check(t, "ContentH", res.ContentH, 30)
	// stretched items are re-laid out with a forced height
	check(t, "a forced", a.forcedH, 30)
	if !math.IsNaN(b.forcedH) && b.forcedH != 30 {
		t.Errorf("b forced height %v", b.forcedH)
	}
}

func TestGrowRatios(t *testing.T) {
	c := container(600, fc.Indefinite)
	a := newFake(0, 0, 10, width(100), flex(1, 1, css.LengthAuto))
	b := newFake(0, 0, 10, width(100), flex(2, 1, css.LengthAuto))
	d := newFake(0, 0, 10, width(100), flex(3, 1, css.LengthAuto))
	Layout(c, items(a, b, d))
	check(t, "a.w", a.w, 150)
	check(t, "b.w", b.w, 200)
	check(t, "d.w", d.w, 250)
	check(t, "b.x", b.x, 150)
	check(t, "d.x", d.x, 350)
}

func TestShrinkWithAutoMinimum(t *testing.T) {
	c := container(300, fc.Indefinite)
	a := newFake(250, 400, 10)
	b := newFake(20, 200, 10)
	Layout(c, items(a, b))
	check(t, "a.w", a.w, 250)
	check(t, "b.w", b.w, 50)
	check(t, "b.x", b.x, 250)

	// A scroll container has no automatic minimum.
	a2 := newFake(250, 400, 10, func(cs *css.ComputedStyle) { cs.OverflowX, cs.OverflowY = css.OverflowHidden, css.OverflowHidden })
	b2 := newFake(20, 200, 10)
	Layout(c, items(a2, b2))
	check(t, "a2.w", a2.w, 200)
	check(t, "b2.w", b2.w, 100)

	// min-width: 0 also disables it.
	a3 := newFake(250, 400, 10, func(cs *css.ComputedStyle) { cs.MinWidth = css.Px(0) })
	b3 := newFake(20, 200, 10)
	Layout(c, items(a3, b3))
	check(t, "a3.w", a3.w, 200)
}

func TestFlexBasisZeroVsAuto(t *testing.T) {
	c := container(400, fc.Indefinite)
	a := newFake(0, 100, 10, flex(1, 1, css.LengthAuto))
	b := newFake(0, 50, 10, flex(1, 1, css.LengthAuto))
	Layout(c, items(a, b))
	check(t, "auto a.w", a.w, 225)
	check(t, "auto b.w", b.w, 175)

	a = newFake(0, 100, 10, flex(1, 1, css.Px(0)))
	b = newFake(0, 50, 10, flex(1, 1, css.Px(0)))
	Layout(c, items(a, b))
	check(t, "zero a.w", a.w, 200)
	check(t, "zero b.w", b.w, 200)

	// flex-basis: content ignores width; percentages resolve against the
	// container main size.
	a = newFake(0, 100, 10, width(300), flex(0, 1, css.Length{Unit: css.UnitContent}))
	b = newFake(0, 50, 10, flex(0, 1, css.Pct(25)))
	Layout(c, items(a, b))
	check(t, "content a.w", a.w, 100)
	check(t, "pct b.w", b.w, 100)

	// flex-basis honors box-sizing and padding.
	pad := func(cs *css.ComputedStyle) { cs.PaddingLeft, cs.PaddingRight = css.Px(10), css.Px(10) }
	a = newFake(0, 0, 10, pad, flex(0, 1, css.Px(50)))
	b = newFake(0, 0, 10, pad, flex(0, 1, css.Px(50)), func(cs *css.ComputedStyle) { cs.BoxSizing = css.BoxSizingBorderBox })
	Layout(c, items(a, b))
	check(t, "content-box basis", a.w, 70)
	check(t, "border-box basis", b.w, 50)
}

func TestMaxWidthFreezing(t *testing.T) {
	c := container(500, fc.Indefinite)
	a := newFake(0, 0, 10, flex(1, 1, css.Px(0)), func(cs *css.ComputedStyle) { cs.MaxWidth = css.Px(50) })
	b := newFake(0, 0, 10, flex(1, 1, css.Px(0)))
	d := newFake(0, 0, 10, flex(1, 1, css.Px(0)))
	Layout(c, items(a, b, d))
	check(t, "a.w", a.w, 50)
	check(t, "b.w", b.w, 225)
	check(t, "d.w", d.w, 225)
	check(t, "d.x", d.x, 275)

	// min-width violation while shrinking
	a = newFake(0, 0, 10, width(200), func(cs *css.ComputedStyle) { cs.MinWidth = css.Px(180) })
	b = newFake(0, 0, 10, width(200))
	c = container(300, fc.Indefinite)
	Layout(c, items(a, b))
	check(t, "min a.w", a.w, 180)
	check(t, "min b.w", b.w, 120)
}

func TestWrapAlignContentSpaceBetween(t *testing.T) {
	c := container(200, 300, func(cs *css.ComputedStyle) {
		cs.FlexWrap = css.FlexWrapWrap
		cs.AlignContent = css.Alignment{Keyword: css.AlignKeywordSpaceBetween}
	})
	var fs []*fake
	for i := 0; i < 5; i++ {
		fs = append(fs, newFake(0, 0, 50, width(80)))
	}
	fs[2].h = 70
	res := Layout(c, items(fs...))
	check(t, "ContentH", res.ContentH, 300)
	checkBox(t, "0", fs[0], 0, 0, 80, 50)
	checkBox(t, "1", fs[1], 80, 0, 80, 50)
	// line 2 cross = 70 (fs[2]); fs[3] stretched to 70
	// lines: 50, 70, 50 → free 130 → gaps of 65
	checkBox(t, "2", fs[2], 0, 115, 80, 70)
	checkBox(t, "3", fs[3], 80, 115, 80, 70)
	checkBox(t, "4", fs[4], 0, 250, 80, 50)

	// wrap-reverse with default align-content (stretch) and indefinite height
	c = container(200, fc.Indefinite, func(cs *css.ComputedStyle) {
		cs.FlexWrap = css.FlexWrapWrapReverse
		cs.RowGap = css.Px(10)
	})
	a, b, d := newFake(0, 0, 20, width(120)), newFake(0, 0, 30, width(120)), newFake(0, 0, 10, width(50))
	res = Layout(c, items(a, b, d))
	check(t, "rev ContentH", res.ContentH, 60)
	checkBox(t, "rev a", a, 0, 40, 120, 20)
	checkBox(t, "rev b", b, 0, 0, 120, 30)
	checkBox(t, "rev d", d, 120, 0, 50, 30)
}

func TestJustifyContent(t *testing.T) {
	cases := []struct {
		kw     css.AlignKeyword
		x0, x1 float64
	}{
		{css.AlignKeywordNormal, 0, 50},
		{css.AlignKeywordFlexStart, 0, 50},
		{css.AlignKeywordFlexEnd, 200, 250},
		{css.AlignKeywordEnd, 200, 250},
		{css.AlignKeywordRight, 200, 250},
		{css.AlignKeywordCenter, 100, 150},
		{css.AlignKeywordSpaceBetween, 0, 250},
		{css.AlignKeywordSpaceAround, 50, 200},
		{css.AlignKeywordSpaceEvenly, 200.0 / 3, 50 + 400.0/3},
	}
	for _, tc := range cases {
		c := container(300, fc.Indefinite, justify(tc.kw))
		a, b := newFake(0, 0, 10, width(50)), newFake(0, 0, 10, width(50))
		Layout(c, items(a, b))
		if !near(a.x, tc.x0) || !near(b.x, tc.x1) {
			t.Errorf("%v: x = %v, %v; want %v, %v", tc.kw, a.x, b.x, tc.x0, tc.x1)
		}
	}
	// single item: space-between → flex-start; space-around → center
	c := container(300, fc.Indefinite, justify(css.AlignKeywordSpaceBetween))
	a := newFake(0, 0, 10, width(50))
	Layout(c, items(a))
	check(t, "single space-between", a.x, 0)
	c = container(300, fc.Indefinite, justify(css.AlignKeywordSpaceAround))
	Layout(c, items(a))
	check(t, "single space-around", a.x, 125)
	// overflow: center is unsafe by default, safe center falls back to start
	c = container(100, fc.Indefinite, justify(css.AlignKeywordCenter))
	a = newFake(0, 0, 10, width(200), flex(0, 0, css.LengthAuto))
	Layout(c, items(a))
	check(t, "unsafe center", a.x, -50)
	c = container(100, fc.Indefinite, func(cs *css.ComputedStyle) {
		cs.JustifyContent = css.Alignment{Keyword: css.AlignKeywordCenter, Safe: true}
	})
	Layout(c, items(a))
	check(t, "safe center", a.x, 0)
	// space-between with negative free space → flex-start
	c = container(100, fc.Indefinite, justify(css.AlignKeywordSpaceBetween))
	a, b := newFake(0, 0, 10, width(80), flex(0, 0, css.LengthAuto)), newFake(0, 0, 10, width(80), flex(0, 0, css.LengthAuto))
	Layout(c, items(a, b))
	check(t, "neg space-between b.x", b.x, 80)
}

func TestReverseDirections(t *testing.T) {
	c := container(300, fc.Indefinite, dir(css.FlexDirectionRowReverse))
	a, b := newFake(0, 0, 10, width(50)), newFake(0, 0, 10, width(60))
	Layout(c, items(a, b))
	check(t, "row-reverse a.x", a.x, 250)
	check(t, "row-reverse b.x", b.x, 190)

	// justify-content: start in row-reverse is the writing-mode start (left)
	c = container(300, fc.Indefinite, dir(css.FlexDirectionRowReverse), justify(css.AlignKeywordStart))
	Layout(c, items(a, b))
	check(t, "row-reverse start a.x", a.x, 60)
	check(t, "row-reverse start b.x", b.x, 0)

	c = container(100, 200, dir(css.FlexDirectionColumnReverse))
	a, b = newFake(0, 0, 30), newFake(0, 0, 40)
	res := Layout(c, items(a, b))
	check(t, "ContentH", res.ContentH, 200)
	checkBox(t, "col-rev a", a, 0, 170, 100, 30)
	checkBox(t, "col-rev b", b, 0, 130, 100, 40)
}

func TestAlignItems(t *testing.T) {
	mk := func(k css.AlignKeyword) *fake {
		c := container(300, 100, alignItems(k))
		a := newFake(0, 0, 20, width(50))
		Layout(c, items(a))
		return a
	}
	checkBox(t, "stretch", mk(css.AlignKeywordStretch), 0, 0, 50, 100)
	checkBox(t, "normal", mk(css.AlignKeywordNormal), 0, 0, 50, 100)
	checkBox(t, "center", mk(css.AlignKeywordCenter), 0, 40, 50, 20)
	checkBox(t, "flex-end", mk(css.AlignKeywordFlexEnd), 0, 80, 50, 20)
	checkBox(t, "end", mk(css.AlignKeywordEnd), 0, 80, 50, 20)
	checkBox(t, "flex-start", mk(css.AlignKeywordFlexStart), 0, 0, 50, 20)

	// stretch respects max-height and a definite height
	c := container(300, 100)
	a := newFake(0, 0, 20, width(50), func(cs *css.ComputedStyle) { cs.MaxHeight = css.Px(60) })
	b := newFake(0, 0, 20, width(50), height(30))
	d := newFake(0, 0, 20, width(50), func(cs *css.ComputedStyle) { cs.MarginTop = css.LengthAuto })
	Layout(c, items(a, b, d))
	check(t, "max-height stretch", a.hh, 60)
	check(t, "definite height", b.hh, 30)
	// auto cross margin: no stretch, pushed to the end
	checkBox(t, "auto margin-top", d, 100, 80, 50, 20)

	// align-self overrides align-items
	c = container(300, 100, alignItems(css.AlignKeywordCenter))
	a = newFake(0, 0, 20, width(50), func(cs *css.ComputedStyle) { cs.AlignSelf = css.Alignment{Keyword: css.AlignKeywordFlexEnd} })
	Layout(c, items(a))
	check(t, "align-self", a.y, 80)
}

func TestAlignBaseline(t *testing.T) {
	c := container(300, fc.Indefinite, alignItems(css.AlignKeywordBaseline))
	c.OffsetY = 3
	a := newFake(0, 0, 20, width(50))
	a.bl = 15
	b := newFake(0, 0, 50, width(50))
	b.bl = 30
	d := newFake(0, 0, 10, width(50)) // no baseline: synthesized from bottom (10)
	res := Layout(c, items(a, b, d))
	check(t, "ContentH", res.ContentH, 50)
	check(t, "a.y", a.y, 3+15)
	check(t, "b.y", b.y, 3)
	check(t, "d.y", d.y, 3+20)
	check(t, "container baseline", res.Baseline, 30)

	// last baseline groups at the line end
	c = container(300, 100, alignItems(css.AlignKeywordLastBaseline))
	a = newFake(0, 0, 20, width(50))
	a.bl = 15
	b = newFake(0, 0, 50, width(50))
	b.bl = 30
	res = Layout(c, items(a, b))
	// maxBL = max(5, 20) = 20 → baseline at 80
	check(t, "last a.y", a.y, 65)
	check(t, "last b.y", b.y, 50)
	check(t, "last baseline", res.LastBaseline, 80)
}

func TestAutoMargins(t *testing.T) {
	c := container(300, 200)
	a := newFake(0, 0, 50, width(100), func(cs *css.ComputedStyle) {
		cs.MarginTop, cs.MarginRight, cs.MarginBottom, cs.MarginLeft = css.LengthAuto, css.LengthAuto, css.LengthAuto, css.LengthAuto
	})
	Layout(c, items(a))
	checkBox(t, "centered", a, 100, 75, 100, 50)

	// navbar: margin-left:auto pushes the last item to the end
	c = container(400, fc.Indefinite, justify(css.AlignKeywordCenter))
	x, y, z := newFake(0, 0, 10, width(50)), newFake(0, 0, 10, width(50)), newFake(0, 0, 10, width(50), func(cs *css.ComputedStyle) { cs.MarginLeft = css.LengthAuto })
	Layout(c, items(x, y, z))
	check(t, "nav x", x.x, 0)
	check(t, "nav y", y.x, 50)
	check(t, "nav z", z.x, 350)
}

func TestColumnDefiniteHeightGrow(t *testing.T) {
	c := container(200, 300, dir(css.FlexDirectionColumn))
	a, b := newFake(0, 0, 50), newFake(0, 0, 50)
	d := newFake(0, 0, 50, flex(1, 1, css.LengthAuto))
	res := Layout(c, items(a, b, d))
	check(t, "ContentH", res.ContentH, 300)
	checkBox(t, "a", a, 0, 0, 200, 50)
	checkBox(t, "b", b, 0, 50, 200, 50)
	checkBox(t, "d", d, 0, 100, 200, 200)
	check(t, "d forced", d.forcedH, 200)
}

func TestColumnIndefiniteHeight(t *testing.T) {
	c := container(100, fc.Indefinite, dir(css.FlexDirectionColumn), func(cs *css.ComputedStyle) { cs.RowGap = css.Px(5) })
	a := newFake(10, 200, 0)
	a.area = 2000 // 20px tall at 100px wide
	b := newFake(0, 0, 30, flex(1, 1, css.Px(0)))
	res := Layout(c, items(a, b))
	check(t, "ContentH", res.ContentH, 55)
	checkBox(t, "a", a, 0, 0, 100, 20)
	checkBox(t, "b", b, 0, 25, 100, 30)

	// clamped by max-height: items shrink
	c.MaxH = 45
	a2, b2 := newFake(0, 0, 30), newFake(0, 0, 30, func(cs *css.ComputedStyle) { cs.MinHeight = css.Px(0) })
	res = Layout(c, items(a2, b2))
	check(t, "max ContentH", res.ContentH, 45)
	check(t, "a2 (auto min)", a2.hh, 30)
	check(t, "b2", b2.hh, 10)

	// fit-content widths when not stretched
	c = container(100, fc.Indefinite, dir(css.FlexDirectionColumn), alignItems(css.AlignKeywordFlexStart))
	p, q, r := newFake(30, 120, 10), newFake(30, 80, 10), newFake(30, 80, 10, func(cs *css.ComputedStyle) { cs.MaxWidth = css.Px(60) })
	Layout(c, items(p, q, r))
	check(t, "fit p", p.w, 100)
	check(t, "fit q", q.w, 80)
	check(t, "fit r", r.w, 60)
	check(t, "q.y", q.y, 10)
	// center in column
	c = container(100, fc.Indefinite, dir(css.FlexDirectionColumn), alignItems(css.AlignKeywordCenter))
	Layout(c, items(q))
	check(t, "center q.x", q.x, 10)
}

func TestOrder(t *testing.T) {
	c := container(300, fc.Indefinite)
	setOrder := func(o int) func(*css.ComputedStyle) { return func(cs *css.ComputedStyle) { cs.Order = o } }
	a := newFake(0, 0, 10, width(10), setOrder(2))
	b := newFake(0, 0, 10, width(20), setOrder(0))
	d := newFake(0, 0, 10, width(30), setOrder(1))
	e := newFake(0, 0, 10, width(40), setOrder(0))
	Layout(c, items(a, b, d, e))
	check(t, "b.x", b.x, 0)
	check(t, "e.x", e.x, 20)
	check(t, "d.x", d.x, 60)
	check(t, "a.x", a.x, 90)
}

func TestRTL(t *testing.T) {
	rtl := func(cs *css.ComputedStyle) { cs.Direction = css.DirectionRtl }
	c := container(300, fc.Indefinite, rtl)
	a, b := newFake(0, 0, 10, width(50)), newFake(0, 0, 10, width(60))
	Layout(c, items(a, b))
	check(t, "rtl a.x", a.x, 250)
	check(t, "rtl b.x", b.x, 190)

	c = container(300, fc.Indefinite, rtl, justify(css.AlignKeywordLeft))
	Layout(c, items(a, b))
	check(t, "rtl left a.x", a.x, 60)
	check(t, "rtl left b.x", b.x, 0)

	c = container(300, fc.Indefinite, rtl, dir(css.FlexDirectionRowReverse))
	Layout(c, items(a, b))
	check(t, "rtl row-reverse a.x", a.x, 0)
	check(t, "rtl row-reverse b.x", b.x, 50)

	// column + rtl: cross-start is the right edge
	c = container(300, fc.Indefinite, rtl, dir(css.FlexDirectionColumn), alignItems(css.AlignKeywordFlexStart))
	Layout(c, items(a, b))
	check(t, "rtl column a.x", a.x, 250)
	check(t, "rtl column b.x", b.x, 240)
	check(t, "rtl column b.y", b.y, 10)
}

func TestIntrinsicWidths(t *testing.T) {
	gap := func(cs *css.ComputedStyle) { cs.ColumnGap = css.Px(10) }
	a := newFake(10, 50, 10)
	b := newFake(20, 80, 10, func(cs *css.ComputedStyle) {
		cs.MarginLeft, cs.MarginRight = css.Px(5), css.Pct(50)
		cs.PaddingLeft = css.Px(5)
	})
	d := newFake(10, 300, 10, width(40))
	mn, mx := IntrinsicWidths(container(0, fc.Indefinite, gap), items(a, b, d))
	// contributions: a (10,50), b (30,90), d (40,40)
	check(t, "row min", mn, 10+30+40+20)
	check(t, "row max", mx, 50+90+40+20)

	mn, mx = IntrinsicWidths(container(0, fc.Indefinite, gap, func(cs *css.ComputedStyle) { cs.FlexWrap = css.FlexWrapWrap }), items(a, b, d))
	check(t, "wrap min", mn, 40)
	check(t, "wrap max", mx, 200)

	mn, mx = IntrinsicWidths(container(0, fc.Indefinite, gap, dir(css.FlexDirectionColumn)), items(a, b, d))
	check(t, "column min", mn, 40)
	check(t, "column max", mx, 90)

	// min/max-width clamp the contributions
	e := newFake(10, 500, 10, func(cs *css.ComputedStyle) { cs.MaxWidth = css.Px(100); cs.MinWidth = css.Px(20) })
	mn, mx = IntrinsicWidths(container(0, fc.Indefinite), items(e))
	check(t, "clamped min", mn, 20)
	check(t, "clamped max", mx, 100)

	mn, mx = IntrinsicWidths(container(0, fc.Indefinite), nil)
	check(t, "empty", mn+mx, 0)
}

// An item with width: fit-content contributes its min-content size as
// its min-content contribution (CSS Sizing 3 §5.1), so its container can
// shrink and the text wraps; min-content and max-content keep both
// contributions at one size.
func TestIntrinsicWidthsSizeKeywords(t *testing.T) {
	kw := func(u css.Unit) func(*css.ComputedStyle) {
		return func(cs *css.ComputedStyle) { cs.Width = css.Length{Unit: u} }
	}
	for _, dirn := range []css.FlexDirection{css.FlexDirectionRow, css.FlexDirectionColumn} {
		c := container(0, fc.Indefinite, dir(dirn))
		mn, mx := IntrinsicWidths(c, items(newFake(30, 240, 10, kw(css.UnitFitContent))))
		check(t, "fit-content min", mn, 30)
		check(t, "fit-content max", mx, 240)
		mn, mx = IntrinsicWidths(c, items(newFake(30, 240, 10, kw(css.UnitMinContent))))
		check(t, "min-content min", mn, 30)
		check(t, "min-content max", mx, 30)
		mn, mx = IntrinsicWidths(c, items(newFake(30, 240, 10, kw(css.UnitMaxContent))))
		check(t, "max-content min", mn, 240)
		check(t, "max-content max", mx, 240)
		// max-width still clamps the fit-content contributions
		mn, mx = IntrinsicWidths(c, items(newFake(30, 240, 10, kw(css.UnitFitContent), func(cs *css.ComputedStyle) { cs.MaxWidth = css.Px(100) })))
		check(t, "fit-content clamped min", mn, 30)
		check(t, "fit-content clamped max", mx, 100)
	}
}

// An empty auto-width item with aspect-ratio and a definite height
// contributes its transferred width (cdiscount.com header logo: 0 px wide
// inside content-sized flex wrappers).
func TestIntrinsicWidthsAspectRatio(t *testing.T) {
	ar := func(h float64, more ...func(*css.ComputedStyle)) *fake {
		return newFake(0, 0, 0, append([]func(*css.ComputedStyle){func(cs *css.ComputedStyle) {
			cs.AspectRatio = css.AspectRatio{Ratio: 4.6, W: 4.6, H: 1}
			cs.Height = css.Px(h)
		}}, more...)...)
	}
	mn, mx := IntrinsicWidths(container(0, fc.Indefinite), items(ar(38)))
	check(t, "ratio min", mn, 174.8)
	check(t, "ratio max", mx, 174.8)
	// content-box ratio plus horizontal padding; max-height clamps the height
	mn, _ = IntrinsicWidths(container(0, fc.Indefinite), items(ar(38, func(cs *css.ComputedStyle) {
		cs.PaddingLeft = css.Px(5)
		cs.MaxHeight = css.Px(20)
	})))
	check(t, "ratio padding", mn, 92+5)
	// percentage heights are indefinite here: content widths
	_, mx = IntrinsicWidths(container(0, fc.Indefinite), items(ar(38, func(cs *css.ComputedStyle) { cs.Height = css.Pct(50) })))
	check(t, "ratio pct height", mx, 0)
}

func TestGarbageInput(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	mods := []func(*css.ComputedStyle){
		func(cs *css.ComputedStyle) { cs.FlexGrow, cs.FlexShrink = nan, inf },
		func(cs *css.ComputedStyle) { cs.FlexGrow, cs.FlexShrink = inf, nan; cs.Width = css.Px(1e300) },
		func(cs *css.ComputedStyle) {
			cs.MarginLeft = css.Px(nan)
			cs.MaxWidth = css.Px(-5)
			cs.MinWidth = css.Px(inf)
		},
		func(cs *css.ComputedStyle) { cs.FlexBasis = css.Px(-1e308); cs.FlexGrow = 1e308 },
		func(cs *css.ComputedStyle) {
			cs.Height = css.Px(nan)
			cs.PaddingTop = css.Px(1e300)
			cs.BorderLeftWidth = nan
		},
		func(cs *css.ComputedStyle) { cs.AlignSelf = css.Alignment{Keyword: css.AlignKeywordBaseline} },
		func(cs *css.ComputedStyle) { cs.FlexBasis = css.Pct(nan); cs.MarginTop = css.LengthAuto },
	}
	containers := []fc.Container{
		{Style: css.InitialStyle(), ContentW: nan, ContentH: nan, MinH: nan, MaxH: nan},
		{Style: css.InitialStyle(), ContentW: inf, ContentH: -inf, MinH: inf, MaxH: -1},
		{Style: css.InitialStyle(), ContentW: -100, ContentH: 1e300, MaxH: inf, OffsetX: nan},
		{Style: nil, ContentW: 100, ContentH: fc.Indefinite, MaxH: inf},
	}
	for ci, c := range containers {
		for _, d := range []css.FlexDirection{css.FlexDirectionRow, css.FlexDirectionColumnReverse} {
			for _, w := range []css.FlexWrap{css.FlexWrapNowrap, css.FlexWrapWrapReverse} {
				if c.Style != nil {
					c.Style = css.InitialStyle()
					c.Style.FlexDirection, c.Style.FlexWrap = d, w
					c.Style.ColumnGap, c.Style.RowGap = css.Px(nan), css.Pct(1e300)
					c.Style.JustifyContent = css.Alignment{Keyword: css.AlignKeywordSpaceEvenly}
					c.Style.AlignContent = css.Alignment{Keyword: css.AlignKeywordSpaceAround}
				}
				var fs []*fake
				for i, m := range mods {
					f := newFake(nan, inf, -inf, m)
					if i%2 == 0 {
						f.minW, f.maxW, f.h = 1e300, -1, nan
						f.bl = inf
						f.ratio = nan
					}
					fs = append(fs, f)
				}
				res := Layout(c, items(fs...))
				if math.IsNaN(res.ContentH) || math.IsInf(res.ContentH, 0) || res.ContentH < 0 {
					t.Errorf("container %d: bad ContentH %v", ci, res.ContentH)
				}
				for i, f := range fs {
					for _, v := range []float64{f.x, f.y, f.w} {
						if math.IsNaN(v) || math.IsInf(v, 0) {
							t.Errorf("container %d item %d: non-finite geometry %v %v %v", ci, i, f.x, f.y, f.w)
						}
					}
				}
				mn, mx := IntrinsicWidths(c, items(fs...))
				if math.IsNaN(mn) || math.IsNaN(mx) || math.IsInf(mx, 0) {
					t.Errorf("intrinsic widths %v %v", mn, mx)
				}
			}
		}
	}
	// nil items are skipped
	Layout(container(100, fc.Indefinite), []fc.Item{nil, newFake(0, 0, 1)})
	Layout(container(100, fc.Indefinite), nil)
}

func TestManyItemsFast(t *testing.T) {
	const n = 5000
	for _, wrap := range []css.FlexWrap{css.FlexWrapNowrap, css.FlexWrapWrap} {
		for _, d := range []css.FlexDirection{css.FlexDirectionRow, css.FlexDirectionColumn} {
			c := container(1000, fc.Indefinite, dir(d), func(cs *css.ComputedStyle) { cs.FlexWrap = wrap })
			fs := make([]*fake, n)
			for i := range fs {
				fs[i] = newFake(float64(i%7), float64(10+i%13), float64(5+i%3), flex(float64(i%3), 1, css.LengthAuto), func(cs *css.ComputedStyle) {
					cs.MaxWidth = css.Px(float64(12 + i%5))
					cs.Order = i % 4
				})
			}
			start := time.Now()
			Layout(c, items(fs...))
			IntrinsicWidths(c, items(fs...))
			if el := time.Since(start); el > 2*time.Second {
				t.Errorf("wrap=%v dir=%v: %v items took %v", wrap, d, n, el)
			}
			for i, f := range fs {
				if f.layouts > 3 || f.layouts == 0 || f.cwCalls > 2 {
					t.Fatalf("item %d: %d Layout calls, %d ContentWidths calls", i, f.layouts, f.cwCalls)
				}
			}
		}
	}
}

// TestFreezeLoopWorstCase stresses the §9.7 freeze loop with thousands of
// max-width violations (the loop is bounded by len(items)+1 iterations).
func TestFreezeLoopWorstCase(t *testing.T) {
	const n = 5000
	const W = 1e6
	c := container(W, fc.Indefinite)
	fs := make([]*fake, n)
	remaining := float64(W)
	for k := 0; k < n; k++ {
		share := remaining / float64(n-k)
		mx := share * 0.999
		if k == n-1 {
			mx = math.Inf(1)
		}
		remaining -= mx
		m := mx
		fs[k] = newFake(0, 0, 1, flex(1, 1, css.Px(0)), func(cs *css.ComputedStyle) {
			if !math.IsInf(m, 1) {
				cs.MaxWidth = css.Px(m)
			}
		})
	}
	start := time.Now()
	Layout(c, items(fs...))
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("worst-case freeze loop took %v", el)
	}
	var sum float64
	for _, f := range fs {
		sum += f.w
	}
	if math.Abs(sum-W) > 1e-3 {
		t.Errorf("sum of widths %v, want %v", sum, W)
	}
}

func TestIntrinsicWidthsFlexBasisAndFactors(t *testing.T) {
	// CSS Flexbox §9.9.1: definite flex-basis with flex-shrink: 0 sets min-content.
	c := container(0, fc.Indefinite)
	a := newFake(0, 0, 10, flex(1, 0, css.Px(100)))
	mn, mx := IntrinsicWidths(c, items(a))
	check(t, "inflexible basis min", mn, 100)
	check(t, "inflexible basis max", mx, 100)

	// flex-grow: 0 caps contribution at flex-basis even when content is larger.
	b := newFake(200, 200, 10, flex(0, 1, css.Px(100)), func(cs *css.ComputedStyle) { cs.MinWidth = css.Px(0) })
	mn, mx = IntrinsicWidths(c, items(b))
	check(t, "no-grow min", mn, 100)
	check(t, "no-grow max", mx, 100)

	// Fractional flex-grow (< 1) and >= 1 (CSSWG #7189).
	cases := []struct {
		g1, g2, want float64
	}{
		{0, 0, 300},
		{0, 0.1, 310},
		{0.1, 0.1, 330},
		{0.4, 0.4, 420},
		{0.5, 0.5, 450},
		{0.75, 0.75, 637.5},
		{1, 1, 900},
		{0.2, 2, 432},
	}
	for _, tc := range cases {
		f1 := newFake(100, 100, 10, width(500), flex(tc.g1, 1, css.Px(200)))
		f2 := newFake(100, 100, 10, width(200), flex(tc.g2, 0, css.Px(100)))
		mn, _ := IntrinsicWidths(c, items(f1, f2))
		check(t, "flex-grow intrinsic", mn, tc.want)
	}

	// Content-based flex: 0 0 auto uses min-content for min-content sizing.
	d := newFake(10, 20, 10, flex(0, 0, css.LengthAuto))
	mn, mx = IntrinsicWidths(c, items(d))
	check(t, "0 0 auto min", mn, 10)
	check(t, "0 0 auto max", mx, 20)
}

func TestIntrinsicWidthsColumnWrap(t *testing.T) {
	// Multi-line column-wrap container with definite height sums line cross widths.
	c := container(0, 100, dir(css.FlexDirectionColumn), func(cs *css.ComputedStyle) {
		cs.FlexWrap = css.FlexWrapWrap
		cs.ColumnGap = css.Px(10)
	})
	a := newFake(50, 50, 10, width(50), flex(0, 0, css.Px(100)), func(cs *css.ComputedStyle) { cs.MinHeight = css.Px(0) })
	b := newFake(40, 40, 10, width(40), flex(0, 0, css.Px(100)), func(cs *css.ComputedStyle) { cs.MinHeight = css.Px(0) })
	mn, mx := IntrinsicWidths(c, items(a, b))
	check(t, "col-wrap min", mn, 100)
	check(t, "col-wrap max", mx, 100)

	// Respects order when breaking lines.
	c2 := container(0, 100, dir(css.FlexDirectionColumn), func(cs *css.ComputedStyle) {
		cs.FlexWrap = css.FlexWrapWrap
	})
	i1 := newFake(50, 50, 90, width(50), height(90), flex(0, 0, css.LengthAuto), func(cs *css.ComputedStyle) { cs.Order = 0 })
	i2 := newFake(50, 50, 100, width(50), height(100), flex(0, 0, css.LengthAuto), func(cs *css.ComputedStyle) { cs.Order = 2 })
	i3 := newFake(50, 50, 10, width(50), height(10), flex(0, 0, css.LengthAuto), func(cs *css.ComputedStyle) { cs.Order = 1 })
	_, mx = IntrinsicWidths(c2, items(i1, i2, i3))
	check(t, "col-wrap order", mx, 100)
}

func TestVisibilityCollapse(t *testing.T) {
	// Single-line: collapsed item preserves container cross height as a strut
	// while taking zero main size and contributing no gap.
	c := container(200, fc.Indefinite, func(cs *css.ComputedStyle) { cs.ColumnGap = css.Px(20) })
	a := newFake(0, 0, 20, width(50))
	mid := newFake(0, 0, 80, width(50), func(cs *css.ComputedStyle) { cs.Visibility = css.VisibilityCollapse })
	b := newFake(0, 0, 20, width(50))
	res := Layout(c, items(a, mid, b))
	check(t, "collapse ContentH", res.ContentH, 80)
	check(t, "a.x", a.x, 0)
	check(t, "b.x (only one gap)", b.x, 70)

	// Intrinsic width excludes collapsed item and its adjacent gap.
	mn, mx := IntrinsicWidths(c, items(a, mid, b))
	check(t, "collapse intrinsic min", mn, 120)
	check(t, "collapse intrinsic max", mx, 120)
}

func TestBaselinesSpecAndScroll(t *testing.T) {
	// row-reverse: first baseline is start-most item (item 1), last is item 0.
	c := container(200, fc.Indefinite, dir(css.FlexDirectionRowReverse))
	a := newFake(0, 0, 20, width(50))
	a.bl = 10
	b := newFake(0, 0, 40, width(50))
	b.bl = 30
	res := Layout(c, items(a, b))
	check(t, "row-reverse first baseline", res.Baseline, 30)
	check(t, "row-reverse last baseline", res.LastBaseline, 10)

	// Scroll container synthesizes baseline (returns NaN).
	c2 := container(200, 40, func(cs *css.ComputedStyle) { cs.OverflowY = css.OverflowHidden })
	res2 := Layout(c2, items(b))
	if !math.IsNaN(res2.Baseline) || !math.IsNaN(res2.LastBaseline) {
		t.Errorf("scroll container baseline = (%v, %v), want (NaN, NaN)", res2.Baseline, res2.LastBaseline)
	}

	// Column container baseline alignment aligns border-box left edges.
	c3 := container(50, 20, dir(css.FlexDirectionColumn), alignItems(css.AlignKeywordBaseline))
	s := newFake(0, 0, 10, width(10))
	big := newFake(0, 0, 10, width(30), func(cs *css.ComputedStyle) { cs.MarginLeft, cs.MarginRight = css.Px(2), css.Px(5) })
	Layout(c3, items(s, big))
	check(t, "col baseline small.x", s.x, 2)
	check(t, "col baseline big.x", big.x, 2)
}

type replacedFake struct{ fake }

func (r *replacedFake) IsReplaced() bool { return true }

type tableFake struct{ fake }

func (tf *tableFake) IsTable() bool { return true }

func TestReplacedBorderBoxTransferAndTableFloor(t *testing.T) {
	// Replaced element natural aspect ratio applies to content box even with
	// box-sizing: border-box (CSS Sizing 4 §5.1).
	c := container(40, 40, alignItems(css.AlignKeywordFlexStart))
	r := &replacedFake{fake: *newFake(16, 16, 16, func(cs *css.ComputedStyle) {
		cs.BoxSizing = css.BoxSizingBorderBox
		cs.PaddingTop, cs.PaddingRight, cs.PaddingBottom, cs.PaddingLeft = css.Px(1), css.Px(2), css.Px(3), css.Px(4)
		cs.MaxHeight = css.Px(16)
		cs.MinWidth, cs.MinHeight = css.Px(0), css.Px(0)
	})}
	r.ratio = 1
	Layout(c, []fc.Item{r})
	// content height = 16 - 4 = 12, content width = 12 * 1 = 12, border width = 12 + 6 = 18
	check(t, "replaced border-box transfer w", r.w, 18)
	check(t, "replaced border-box transfer h", r.hh, 16)

	// Table flex item cannot shrink below its min-content size even when
	// min-width: 0 and flex-basis: 0 are specified (CSS Tables 3).
	tf := &tableFake{fake: *newFake(80, 120, 20, flex(0, 1, css.Px(10)), func(cs *css.ComputedStyle) {
		cs.MinWidth = css.Px(0)
	})}
	Layout(container(50, 40), []fc.Item{tf})
	check(t, "table flex item min-content floor", tf.w, 80)
}

func TestFlexHostileInputs(t *testing.T) {
	// Extreme flex factors, basis, and aspect ratios must stay finite and bounded.
	c := container(200, 100)
	badItems := []fc.Item{
		newFake(10, 20, 10, flex(1e308, 1e308, css.Px(1e308))),
		newFake(10, 20, 10, flex(math.NaN(), math.Inf(1), css.Px(10)), func(cs *css.ComputedStyle) {
			cs.AspectRatio = css.AspectRatio{Ratio: math.Inf(1)}
		}),
		newFake(10, 20, 10, flex(1e-300, 1e-300, css.LengthAuto), func(cs *css.ComputedStyle) {
			cs.AspectRatio = css.AspectRatio{Ratio: 1e-308}
		}),
	}
	mn, mx := IntrinsicWidths(c, badItems)
	if math.IsNaN(mn) || math.IsInf(mn, 0) || math.IsNaN(mx) || math.IsInf(mx, 0) {
		t.Fatalf("hostile IntrinsicWidths = (%v, %v), want finite", mn, mx)
	}
	res := Layout(c, badItems)
	if math.IsNaN(res.ContentH) || math.IsInf(res.ContentH, 0) {
		t.Fatalf("hostile Layout ContentH = %v, want finite", res.ContentH)
	}

	// All items visibility: collapse must not divide by zero in distribute()
	// and must preserve the original line cross-size strut.
	cc := container(200, fc.Indefinite, func(cs *css.ComputedStyle) {
		cs.JustifyContent = css.Alignment{Keyword: css.AlignKeywordSpaceBetween}
		cs.ColumnGap = css.Px(10)
	})
	c1 := newFake(0, 0, 50, width(40), func(cs *css.ComputedStyle) { cs.Visibility = css.VisibilityCollapse })
	c2 := newFake(0, 0, 70, width(40), func(cs *css.ComputedStyle) { cs.Visibility = css.VisibilityCollapse })
	resC := Layout(cc, items(c1, c2))
	check(t, "all-collapsed strut ContentH", resC.ContentH, 70)
	if !math.IsNaN(resC.Baseline) {
		t.Errorf("all-collapsed Baseline = %v, want NaN", resC.Baseline)
	}
	mn, mx = IntrinsicWidths(cc, items(c1, c2))
	check(t, "all-collapsed intrinsic min", mn, 0)
	check(t, "all-collapsed intrinsic max", mx, 0)

	// Large multi-line column-wrap intrinsic sizing must finish quickly and bounded.
	colWrap := container(0, 10, dir(css.FlexDirectionColumn), func(cs *css.ComputedStyle) {
		cs.FlexWrap = css.FlexWrapWrap
		cs.MaxHeight = css.Px(10)
	})
	many := make([]*fake, 1000)
	for i := range many {
		many[i] = newFake(10, 10, 20, width(10), height(20))
	}
	start := time.Now()
	mn, mx = IntrinsicWidths(colWrap, items(many...))
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("column-wrap 1000 items took %v", el)
	}
	check(t, "column-wrap 1000 items width", mx, 10000)
}

func TestFlexConcurrentLayout(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c := container(200, 100, func(cs *css.ComputedStyle) {
				if id%2 == 0 {
					cs.FlexDirection = css.FlexDirectionColumn
					cs.FlexWrap = css.FlexWrapWrap
				}
			})
			a := newFake(20, 60, 40, flex(0.5, 1, css.Px(30)))
			b := newFake(30, 80, 60, flex(1, 0, css.LengthAuto), func(cs *css.ComputedStyle) {
				if id%3 == 0 {
					cs.Visibility = css.VisibilityCollapse
				}
			})
			mn, mx := IntrinsicWidths(c, items(a, b))
			res := Layout(c, items(a, b))
			if math.IsNaN(mn) || math.IsNaN(mx) || math.IsNaN(res.ContentH) {
				t.Errorf("goroutine %d produced NaN", id)
			}
		}(g)
	}
	wg.Wait()
}
