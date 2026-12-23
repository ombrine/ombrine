package grid

import (
	"math"
	"testing"
	"time"

	"browser/css"
	"browser/layout/fc"
)

// ---------------------------------------------------------------------------
// test helpers

// fakeEl is a minimal css.Element so tests can compute real styles from
// declaration text through the css engine.
type fakeEl struct{}

func (fakeEl) LocalName() string               { return "div" }
func (fakeEl) Namespace() string               { return "http://www.w3.org/1999/xhtml" }
func (fakeEl) ID() string                      { return "" }
func (fakeEl) HasClass(string) bool            { return false }
func (fakeEl) Attr(string) (string, bool)      { return "", false }
func (fakeEl) Parent() css.Element             { return nil }
func (fakeEl) PrevElementSibling() css.Element { return nil }
func (fakeEl) NextElementSibling() css.Element { return nil }
func (fakeEl) FirstElementChild() css.Element  { return nil }
func (fakeEl) LastElementChild() css.Element   { return nil }
func (fakeEl) IsRoot() bool                    { return false }
func (fakeEl) IsEmpty() bool                   { return true }
func (fakeEl) State(css.ElementState) bool     { return false }
func (fakeEl) Lang() string                    { return "" }

var engine = css.NewEngine(nil)

func style(decls string) *css.ComputedStyle {
	return engine.Compute(fakeEl{}, css.ParseDeclarations(decls), nil, css.PseudoNone)
}

// item is a fake fc.Item. Its content is either a fixed height (h) or a
// text-like run (text > 0: total text width; word: widest word; lines of
// height lineH wrap at the content width).
type item struct {
	st         *css.ComputedStyle
	minW, maxW float64
	h          float64
	text, word float64
	lineH      float64
	baseline   float64
	replaced   bool
	ratio      float64

	// recorded
	w, hh, x, y float64
	layouts     int
	cw          int
}

func newItem(decls string, minW, maxW, h float64) *item {
	return &item{st: style(decls), minW: minW, maxW: maxW, h: h, baseline: math.NaN()}
}

func (f *item) Style() *css.ComputedStyle { return f.st }
func (f *item) ContentWidths(cbW float64) (float64, float64) {
	f.cw++
	bp := fc.BorderPadding(f.st, cbW).H()
	if f.text > 0 {
		return f.word + bp, f.text + bp
	}
	return f.minW + bp, f.maxW + bp
}
func (f *item) Layout(w, h, cbW, cbH float64) fc.Result {
	f.layouts++
	f.w = w
	bp := fc.BorderPadding(f.st, cbW)
	if h >= 0 {
		f.hh = h
	} else {
		ch := f.h
		if f.text > 0 {
			cw := math.Max(w-bp.H(), f.word)
			ch = math.Ceil(f.text/cw-1e-9) * f.lineH
		}
		hh := ch + bp.V()
		if v, ok := fc.Height(f.st, cbH, bp.V()); ok {
			hh = v
		}
		lo, hi := fc.MinMaxHeight(f.st, cbH, bp.V())
		f.hh = fc.ClampSize(hh, lo, hi)
	}
	return fc.Result{Height: f.hh, Baseline: f.baseline, LastBaseline: f.baseline}
}
func (f *item) SetPosition(x, y float64) { f.x, f.y = x, y }
func (f *item) AspectRatio() float64     { return f.ratio }
func (f *item) IsReplaced() bool         { return f.replaced }

func container(decls string, w, h float64) fc.Container {
	return fc.Container{Style: style(decls), ContentW: w, ContentH: h, MinH: 0, MaxH: math.Inf(1)}
}

func run(c fc.Container, its ...*item) fc.ContainerResult {
	l := make([]fc.Item, len(its))
	for i, it := range its {
		l[i] = it
	}
	return Layout(c, l)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func checkBox(t *testing.T, name string, it *item, x, y, w, h float64) {
	t.Helper()
	if !near(it.x, x) || !near(it.y, y) || !near(it.w, w) || !near(it.hh, h) {
		t.Errorf("%s: got x=%g y=%g w=%g h=%g, want x=%g y=%g w=%g h=%g", name, it.x, it.y, it.w, it.hh, x, y, w, h)
	}
}

func checkF(t *testing.T, name string, got, want float64) {
	t.Helper()
	if !near(got, want) && !(math.IsNaN(got) && math.IsNaN(want)) {
		t.Errorf("%s: got %g, want %g", name, got, want)
	}
}

// ---------------------------------------------------------------------------
// tests

func TestFrWithGap(t *testing.T) {
	c := container("display:grid; grid-template-columns: 1fr 2fr 1fr; column-gap: 10px", 430, -1)
	a, b, d := newItem("", 0, 0, 20), newItem("", 0, 0, 20), newItem("", 0, 0, 20)
	r := run(c, a, b, d)
	checkBox(t, "a", a, 0, 0, 102.5, 20)
	checkBox(t, "b", b, 112.5, 0, 205, 20)
	checkBox(t, "c", d, 327.5, 0, 102.5, 20)
	checkF(t, "contentH", r.ContentH, 20)
}

func TestFrMinContentFloor(t *testing.T) {
	// 1fr = minmax(auto, 1fr): a wide unbreakable item floors its track.
	c := container("grid-template-columns: 1fr 1fr", 300, -1)
	a, b := newItem("", 200, 200, 10), newItem("", 0, 0, 10)
	run(c, a, b)
	checkBox(t, "a", a, 0, 0, 200, 10)
	checkBox(t, "b", b, 200, 0, 100, 10)
	// minmax(0, 1fr) ignores content.
	c = container("grid-template-columns: minmax(0,1fr) minmax(0,1fr)", 300, -1)
	run(c, a, b)
	checkBox(t, "a0", a, 0, 0, 150, 10)
	checkBox(t, "b0", b, 150, 0, 150, 10)
}

func TestFixedAndFr(t *testing.T) {
	c := container("grid-template-columns: 200px 1fr", 500, -1)
	a, b := newItem("", 10, 10, 30), newItem("", 10, 10, 50)
	r := run(c, a, b)
	checkBox(t, "a", a, 0, 0, 200, 50)
	checkBox(t, "b", b, 200, 0, 300, 50)
	checkF(t, "contentH", r.ContentH, 50)
}

func TestRepeatCount(t *testing.T) {
	c := container("grid-template-columns: repeat(3, 1fr); row-gap: 5px", 300, -1)
	var its []*item
	for i := 0; i < 6; i++ {
		its = append(its, newItem("", 0, 0, float64(10+10*i)))
	}
	r := run(c, its...)
	checkBox(t, "0", its[0], 0, 0, 100, 30)
	checkBox(t, "2", its[2], 200, 0, 100, 30)
	checkBox(t, "3", its[3], 0, 35, 100, 60)
	checkBox(t, "5", its[5], 200, 35, 100, 60)
	checkF(t, "contentH", r.ContentH, 95)
}

func TestAutoFill(t *testing.T) {
	c := container("grid-template-columns: repeat(auto-fill, minmax(150px, 1fr))", 1000, -1)
	var its []*item
	for i := 0; i < 7; i++ {
		its = append(its, newItem("", 0, 0, 10))
	}
	run(c, its...)
	w := 1000.0 / 6
	for i := 0; i < 6; i++ {
		checkBox(t, "fill", its[i], float64(i)*w, 0, w, 10)
	}
	checkBox(t, "wrap", its[6], 0, 10, w, 10)

	// With a gap: 6*150 + 5*10 = 950 <= 1000 < 7*150+6*10.
	c = container("grid-template-columns: repeat(auto-fill, minmax(150px, 1fr)); column-gap: 10px", 1000, -1)
	run(c, its[:2]...)
	w = 950.0 / 6
	checkBox(t, "gap0", its[0], 0, 0, w, 10)
	checkBox(t, "gap1", its[1], w+10, 0, w, 10)

	// auto-fill keeps empty tracks; auto-fit collapses them.
	c = container("grid-template-columns: repeat(auto-fill, minmax(150px, 1fr))", 1000, -1)
	a, b := newItem("", 0, 0, 10), newItem("", 0, 0, 10)
	run(c, a, b)
	checkBox(t, "fill-a", a, 0, 0, 1000.0/6, 10)
	checkBox(t, "fill-b", b, 1000.0/6, 0, 1000.0/6, 10)
	c = container("grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); column-gap: 10px", 1000, -1)
	run(c, a, b)
	checkBox(t, "fit-a", a, 0, 0, 495, 10)
	checkBox(t, "fit-b", b, 505, 0, 495, 10)

	// auto-fit with fixed sizes and centered content: collapsed tracks
	// take no space and no gutters.
	c = container("grid-template-columns: repeat(auto-fit, 100px); column-gap: 10px; justify-content: center", 1000, -1)
	run(c, a, b)
	checkBox(t, "fitc-a", a, 395, 0, 100, 10)
	checkBox(t, "fitc-b", b, 505, 0, 100, 10)
}

func TestAutoFillRowsWithMaxHeight(t *testing.T) {
	c := container("grid-template-rows: repeat(auto-fill, 30px); grid-auto-flow: column; grid-auto-columns: 50px", 500, -1)
	c.MaxH = 100
	var its []*item
	for i := 0; i < 4; i++ {
		its = append(its, newItem("", 0, 0, 5))
	}
	r := run(c, its...)
	// floor(100/30) = 3 rows; the 4th item starts a new column.
	checkBox(t, "3", its[3], 50, 0, 50, 30)
	checkF(t, "contentH", r.ContentH, 90)
}

func TestMinmaxMaxContent(t *testing.T) {
	c := container("grid-template-columns: minmax(100px, max-content) 1fr", 600, -1)
	a, b := newItem("", 50, 250, 10), newItem("", 0, 0, 10)
	run(c, a, b)
	checkBox(t, "a", a, 0, 0, 250, 10)
	checkBox(t, "b", b, 250, 0, 350, 10)
	a.maxW = 50
	run(c, a, b)
	checkBox(t, "a-small", a, 0, 0, 100, 10)
	checkBox(t, "b-small", b, 100, 0, 500, 10)
}

func TestAutoTracksContent(t *testing.T) {
	a, b := newItem("", 50, 200, 10), newItem("", 80, 300, 10)
	// Plenty of space: grow to max-content, then stretch auto tracks.
	run(container("grid-template-columns: auto auto", 1000, -1), a, b)
	checkBox(t, "a", a, 0, 0, 450, 10)
	checkBox(t, "b", b, 450, 0, 550, 10)
	// justify-content:start disables stretching.
	run(container("grid-template-columns: auto auto; justify-content: start", 1000, -1), a, b)
	checkBox(t, "a-start", a, 0, 0, 200, 10)
	checkBox(t, "b-start", b, 200, 0, 300, 10)
	// Constrained: start from min-content, share free space equally.
	run(container("grid-template-columns: auto auto", 300, -1), a, b)
	checkBox(t, "a-narrow", a, 0, 0, 135, 10)
	checkBox(t, "b-narrow", b, 135, 0, 165, 10)
	// min-content / max-content tracks.
	run(container("grid-template-columns: min-content max-content; justify-content: start", 1000, -1), a, b)
	checkBox(t, "a-min", a, 0, 0, 50, 10)
	checkBox(t, "b-max", b, 50, 0, 300, 10)
	// fit-content(): clamp(min-content, arg, max-content).
	run(container("grid-template-columns: fit-content(120px) fit-content(20px); justify-content: start", 1000, -1), a, b)
	checkBox(t, "a-fit", a, 0, 0, 120, 10)
	checkBox(t, "b-fit", b, 120, 0, 80, 10)
}

func TestTextRowHeight(t *testing.T) {
	// Row heights come from laying out items at their column width.
	c := container("grid-template-columns: 100px 200px", 300, -1)
	a := &item{st: style(""), text: 300, word: 40, lineH: 10, baseline: math.NaN()}
	b := newItem("", 0, 0, 15)
	r := run(c, a, b)
	checkBox(t, "a", a, 0, 0, 100, 30)
	checkBox(t, "b", b, 100, 0, 200, 30)
	checkF(t, "contentH", r.ContentH, 30)
}

func TestNamedAreas(t *testing.T) {
	c := container(`grid-template-areas: "header header" "sidebar main" "footer footer";
		grid-template-columns: 200px 1fr; grid-template-rows: 50px 1fr 30px`, 800, 500)
	h := newItem("grid-area: header", 0, 0, 10)
	s := newItem("grid-area: sidebar", 0, 0, 10)
	m := newItem("grid-area: main", 0, 0, 10)
	f := newItem("grid-area: footer", 0, 0, 10)
	// DOM order differs from visual order.
	r := run(c, f, m, s, h)
	checkBox(t, "header", h, 0, 0, 800, 50)
	checkBox(t, "sidebar", s, 0, 50, 200, 420)
	checkBox(t, "main", m, 200, 50, 600, 420)
	checkBox(t, "footer", f, 0, 470, 800, 30)
	checkF(t, "contentH", r.ContentH, 500)

	// Named lines derived from areas, and explicit line names.
	c = container(`grid-template-areas: "a b"; grid-template-columns: [left] 100px [mid] 100px [right]`, 200, -1)
	x := newItem("grid-column: b-start / right", 0, 0, 10)
	y := newItem("grid-column: left / b-start; grid-row: 2", 0, 0, 10)
	run(c, x, y)
	checkBox(t, "x", x, 100, 0, 100, 10)
	checkBox(t, "y", y, 0, 10, 100, 10)
}

func TestLineNamesInRepeat(t *testing.T) {
	c := container("grid-template-columns: repeat(3, [col] 50px [gap] 10px) [end]", 500, -1)
	a := newItem("grid-column: col 2 / span gap 2", 0, 0, 10)
	b := newItem("grid-column: col -1 / end", 0, 0, 10)
	run(c, a, b)
	// col 2 = line index 2 (x=60); span gap 2 → second "gap" line after it: index 5.
	checkBox(t, "a", a, 60, 0, 110, 10)
	checkBox(t, "b", b, 120, 10, 60, 10) // overlaps a → next row
	// A name that doesn't exist: every implicit line carries it, so the
	// first such line is the first implicit line (after one implicit track).
	c = container("grid-template-columns: 50px 50px; grid-auto-columns: 20px", 500, -1)
	d := newItem("grid-column: nosuch", 0, 0, 10)
	run(c, d)
	checkBox(t, "nosuch", d, 120, 0, 20, 10)
}

func TestSpanningItems(t *testing.T) {
	c := container("grid-template-columns: auto auto; justify-content: start", 1000, -1)
	a := newItem("", 50, 50, 10)
	b := newItem("", 50, 50, 10)
	s := newItem("grid-column: span 2", 300, 300, 10)
	run(c, a, b, s)
	checkBox(t, "a", a, 0, 0, 150, 10)
	checkBox(t, "b", b, 150, 0, 150, 10)
	checkBox(t, "span", s, 0, 10, 300, 10)

	// Only the intrinsic track grows.
	c = container("grid-template-columns: 100px auto; justify-content: start", 1000, -1)
	s2 := newItem("grid-column: 1 / span 2", 400, 400, 10)
	run(c, s2)
	checkBox(t, "fixed+auto", s2, 0, 0, 400, 10)
	x := newItem("grid-column: 2", 0, 0, 10)
	run(c, s2, x)
	checkBox(t, "auto col", x, 100, 10, 300, 10) // row 1 is taken by s2

	// Row spans: a tall item spanning two auto rows.
	c = container("grid-template-columns: 100px 100px", 200, -1)
	t1 := newItem("grid-row: span 2", 0, 0, 100)
	r1 := newItem("", 0, 0, 20)
	r2 := newItem("", 0, 0, 20)
	run(c, t1, r1, r2)
	checkBox(t, "tall", t1, 0, 0, 100, 100)
	checkBox(t, "r1", r1, 100, 0, 100, 50)
	checkBox(t, "r2", r2, 100, 50, 100, 50)
}

func TestNegativeLines(t *testing.T) {
	c := container("grid-template-columns: 100px 100px 100px", 300, -1)
	a := newItem("grid-column: -2 / -1", 0, 0, 10)
	b := newItem("grid-column: 1 / -1; grid-row: 2", 0, 0, 10)
	d := newItem("grid-column: span 2 / -1; grid-row: 3", 0, 0, 10)
	run(c, a, b, d)
	checkBox(t, "a", a, 200, 0, 100, 10)
	checkBox(t, "b", b, 0, 10, 300, 10)
	checkBox(t, "d", d, 100, 20, 200, 10)
	// Lines before the explicit grid create implicit tracks at the start.
	c = container("grid-template-columns: 100px; grid-auto-columns: 30px", 300, -1)
	e := newItem("grid-column: -3 / -2", 0, 0, 10)
	f := newItem("grid-column: 1", 0, 0, 10)
	run(c, e, f)
	checkBox(t, "implicit-before", e, 0, 0, 30, 10)
	checkBox(t, "explicit", f, 30, 0, 100, 10)
}

func autoItems() []*item {
	return []*item{
		newItem("", 0, 0, 20),
		newItem("", 0, 0, 20),
		newItem("grid-column: span 2", 0, 0, 20),
		newItem("", 0, 0, 20),
	}
}

func TestAutoPlacement(t *testing.T) {
	its := autoItems()
	run(container("grid-template-columns: repeat(3, 100px)", 300, -1), its...)
	checkBox(t, "sparse-span", its[2], 0, 20, 200, 20)
	checkBox(t, "sparse-4", its[3], 200, 20, 100, 20)

	its = autoItems()
	run(container("grid-template-columns: repeat(3, 100px); grid-auto-flow: row dense", 300, -1), its...)
	checkBox(t, "dense-span", its[2], 0, 20, 200, 20)
	checkBox(t, "dense-4", its[3], 200, 0, 100, 20)

	its = []*item{newItem("", 0, 0, 5), newItem("", 0, 0, 5), newItem("", 0, 0, 5), newItem("", 0, 0, 5)}
	run(container("grid-template-rows: repeat(3, 20px); grid-auto-flow: column; grid-auto-columns: 100px", 300, -1), its...)
	checkBox(t, "col-2", its[2], 0, 40, 100, 20)
	checkBox(t, "col-3", its[3], 100, 0, 100, 20)

	// order-modified document order.
	a := newItem("order: 2", 0, 0, 10)
	b := newItem("", 0, 0, 10)
	run(container("grid-template-columns: 100px 100px", 200, -1), a, b)
	checkBox(t, "order-a", a, 100, 0, 100, 10)
	checkBox(t, "order-b", b, 0, 0, 100, 10)

	// Items locked to a row, and items with a definite column.
	x := newItem("grid-row: 2", 0, 0, 10)
	y := newItem("grid-row: 2", 0, 0, 10)
	z := newItem("grid-column: 2", 0, 0, 10)
	w := newItem("", 0, 0, 10)
	run(container("grid-template-columns: 100px 100px", 200, -1), x, y, z, w)
	checkBox(t, "row-locked-x", x, 0, 10, 100, 10)
	checkBox(t, "row-locked-y", y, 100, 10, 100, 10)
	checkBox(t, "col-def-z", z, 100, 0, 100, 10)
	checkBox(t, "auto-w", w, 0, 20, 100, 10)
}

func TestImplicitRows(t *testing.T) {
	c := container("grid-template-columns: 100px; grid-auto-rows: 30px 50px", 100, -1)
	a, b, d := newItem("", 0, 0, 5), newItem("", 0, 0, 5), newItem("", 0, 0, 5)
	r := run(c, a, b, d)
	checkBox(t, "a", a, 0, 0, 100, 30)
	checkBox(t, "b", b, 0, 30, 100, 50)
	checkBox(t, "c", d, 0, 80, 100, 30)
	checkF(t, "contentH", r.ContentH, 110)

	// Implicit tracks before the explicit grid cycle backwards.
	c = container("grid-template-columns: 100px; grid-template-rows: 40px; grid-auto-rows: 30px 50px", 100, -1)
	e := newItem("grid-row: -3", 0, 0, 5)
	f, g := newItem("", 0, 0, 5), newItem("", 0, 0, 5)
	r = run(c, e, f, g)
	checkBox(t, "before", e, 0, 0, 100, 50)
	checkBox(t, "explicit", f, 0, 50, 100, 40)
	checkBox(t, "after", g, 0, 90, 100, 30)
	checkF(t, "contentH2", r.ContentH, 120)
}

func TestSelfAlignment(t *testing.T) {
	c := container("grid-template-columns: 200px; grid-template-rows: 100px; justify-items: center; align-items: center", 200, -1)
	a := newItem("", 10, 50, 20)
	run(c, a)
	checkBox(t, "center", a, 75, 40, 50, 20)

	c = container("grid-template-columns: 200px; grid-template-rows: 100px", 200, -1)
	run(c, a)
	checkBox(t, "stretch", a, 0, 0, 200, 100)

	c = container("grid-template-columns: 200px; grid-template-rows: 100px; justify-items: end; align-items: end", 200, -1)
	run(c, a)
	checkBox(t, "end", a, 150, 80, 50, 20)

	// Self overrides items; margins; definite size.
	b := newItem("justify-self: start; align-self: stretch; margin: 5px 10px", 10, 50, 20)
	run(c, b)
	checkBox(t, "self", b, 10, 5, 50, 90)
	d := newItem("width: 80px; height: 30px; justify-self: stretch; align-self: stretch", 0, 0, 0)
	run(c, d)
	checkBox(t, "definite", d, 0, 0, 80, 30)

	// Auto margins center the item.
	e := newItem("margin: auto", 10, 60, 20)
	run(c, e)
	checkBox(t, "auto margins", e, 70, 40, 60, 20)

	// Replaced items default to start (normal → start).
	img := newItem("", 40, 40, 30)
	img.replaced = true
	run(container("grid-template-columns: 200px; grid-template-rows: 100px", 200, -1), img)
	checkBox(t, "replaced", img, 0, 0, 40, 30)
}

func TestBaselineAlignment(t *testing.T) {
	c := container("grid-template-columns: 100px 100px; align-items: baseline", 200, -1)
	a, b := newItem("", 0, 0, 20), newItem("", 0, 0, 40)
	a.baseline, b.baseline = 10, 30
	r := run(c, a, b)
	checkBox(t, "a", a, 0, 20, 100, 20)
	checkBox(t, "b", b, 100, 0, 100, 40)
	checkF(t, "baseline", r.Baseline, 30)

	// Baseline shims make the row tall enough for the aligned items.
	a2, b2 := newItem("", 0, 0, 20), newItem("", 0, 0, 25)
	a2.baseline, b2.baseline = 10, 24
	r = run(container("grid-template-columns: 100px 100px; align-items: baseline", 200, -1), a2, b2)
	checkF(t, "shim row", r.ContentH, 34)
	checkBox(t, "shim a", a2, 0, 14, 100, 20)
	checkBox(t, "shim b", b2, 100, 0, 100, 25)

	// Without baseline alignment the first item in the first row is used.
	c = container("grid-template-columns: 100px 100px; row-gap: 10px", 200, -1)
	x, y, z := newItem("", 0, 0, 20), newItem("", 0, 0, 20), newItem("", 0, 0, 20)
	x.baseline, y.baseline, z.baseline = 15, 5, 12
	r = run(c, y, x, z)
	checkF(t, "first", r.Baseline, 5)
	checkF(t, "last", r.LastBaseline, 42)
}

func TestContentDistribution(t *testing.T) {
	cases := []struct {
		jc     string
		x0, x1 float64
		x2     float64
	}{
		{"space-between", 0, 200, 400},
		{"space-around", 100.0 / 3, 200, 400 - 100.0/3},
		{"space-evenly", 50, 200, 350},
		{"center", 100, 200, 300},
		{"end", 200, 300, 400},
		{"start", 0, 100, 200},
		{"right", 200, 300, 400},
	}
	for _, tc := range cases {
		c := container("grid-template-columns: 100px 100px 100px; justify-content: "+tc.jc, 500, -1)
		a, b, d := newItem("", 0, 0, 10), newItem("", 0, 0, 10), newItem("", 0, 0, 10)
		run(c, a, b, d)
		checkF(t, tc.jc+" 0", a.x, tc.x0)
		checkF(t, tc.jc+" 1", b.x, tc.x1)
		checkF(t, tc.jc+" 2", d.x, tc.x2)
	}
	// align-content in a definite-height container; spanning items include
	// the distributed space.
	c := container("grid-template-columns: 100px; grid-template-rows: 50px 50px; align-content: space-between", 100, 300)
	a := newItem("grid-row: 1 / 3", 0, 0, 10)
	run(c, a)
	checkBox(t, "span distributed", a, 0, 0, 100, 300)
	c = container("grid-template-columns: 100px; grid-template-rows: 50px 50px; align-content: center", 100, 300)
	b := newItem("grid-row: 2", 0, 0, 10)
	run(c, b)
	checkBox(t, "align center", b, 0, 150, 100, 50)
}

func TestPercentTracks(t *testing.T) {
	c := container("grid-template-columns: 25% 75%; grid-template-rows: 50% 20px", 400, -1)
	a, b := newItem("", 0, 0, 30), newItem("grid-row: 2", 0, 0, 5)
	r := run(c, a, b)
	// indefinite height: the 50% row behaves as auto for the intrinsic
	// height (30+20), then resolves against it (CSS Grid §7.2.1, Blink)
	checkBox(t, "a", a, 0, 0, 100, 25)
	checkBox(t, "b", b, 0, 25, 100, 20)
	checkF(t, "h", r.ContentH, 50)
	c = container("grid-template-columns: 25% 75%; grid-template-rows: 50% 20px; column-gap: 10%", 400, 200)
	d := newItem("grid-column: 2", 0, 0, 30)
	run(c, a, d)
	checkBox(t, "definite a", a, 0, 0, 100, 100)
	checkBox(t, "definite d", d, 140, 0, 300, 100)
}

func TestRTL(t *testing.T) {
	c := container("grid-template-columns: 100px 200px; direction: rtl; justify-content: start", 500, -1)
	a, b := newItem("", 0, 0, 10), newItem("", 0, 0, 10)
	run(c, a, b)
	checkBox(t, "a", a, 400, 0, 100, 10)
	checkBox(t, "b", b, 200, 0, 200, 10)
	c = container("grid-template-columns: 100px 200px; direction: rtl; justify-content: left", 500, -1)
	run(c, a, b)
	checkBox(t, "left-a", a, 200, 0, 100, 10)
	checkBox(t, "left-b", b, 0, 0, 200, 10)
}

func TestOffsetsAndHeights(t *testing.T) {
	c := container("grid-template-columns: 100px", 100, -1)
	c.OffsetX, c.OffsetY = 7, 9
	c.MinH = 50
	a := newItem("", 0, 0, 10)
	r := run(c, a)
	checkF(t, "minH", r.ContentH, 50)
	// The single auto row stretches to the min height.
	checkBox(t, "offset", a, 7, 9, 100, 50)
	c.MinH, c.MaxH = 0, 5
	r = run(c, newItem("", 0, 0, 10))
	checkF(t, "maxH", r.ContentH, 5)
	// Flexible rows in an indefinite-height container size to content.
	c = container("grid-template-columns: 100px; grid-template-rows: 1fr 2fr", 100, -1)
	x, y := newItem("", 0, 0, 30), newItem("", 0, 0, 10)
	r = run(c, x, y)
	checkF(t, "fr rows", r.ContentH, 90)
	checkBox(t, "fr row 2", y, 0, 30, 100, 60)
	// Empty grid.
	r = Layout(container("grid-template-columns: 100px", 100, -1), nil)
	checkF(t, "empty", r.ContentH, 0)
	if !math.IsNaN(r.Baseline) {
		t.Errorf("empty baseline = %g", r.Baseline)
	}
}

func TestIntrinsicWidths(t *testing.T) {
	c := container("grid-template-columns: auto auto; column-gap: 10px", 0, -1)
	l := []fc.Item{newItem("", 50, 200, 10), newItem("", 80, 300, 10)}
	mn, mx := IntrinsicWidths(c, l)
	checkF(t, "auto min", mn, 140)
	checkF(t, "auto max", mx, 510)

	c = container("grid-template-columns: 100px 1fr", 0, -1)
	l = []fc.Item{newItem("", 0, 0, 10), newItem("", 30, 120, 10)}
	mn, mx = IntrinsicWidths(c, l)
	checkF(t, "fr min", mn, 130)
	checkF(t, "fr max", mx, 220)

	// Flexible tracks share the max-content size proportionally.
	c = container("grid-template-columns: 1fr 2fr", 0, -1)
	l = []fc.Item{newItem("", 10, 100, 10), newItem("", 10, 50, 10)}
	_, mx = IntrinsicWidths(c, l)
	checkF(t, "fr ratio max", mx, 300)

	// Percent tracks behave as auto; auto-repeat repeats once.
	c = container("grid-template-columns: 50% repeat(auto-fill, 40px)", 0, -1)
	l = []fc.Item{newItem("", 20, 70, 10)}
	mn, mx = IntrinsicWidths(c, l)
	checkF(t, "pct min", mn, 60)
	checkF(t, "pct max", mx, 110)
}

func TestGarbage(t *testing.T) {
	start := time.Now()
	nan := math.NaN()
	cs := style("grid-template-columns: repeat(10000, 1px) repeat(auto-fill, 0px); grid-template-rows: repeat(10000, minmax(1px, 1fr)); gap: 1e30px")
	var its []*item
	for i := 0; i < 50; i++ {
		it := newItem("", nan, math.Inf(1), nan)
		// Compute's result may share the initial style's rare group
		// (grid placement lives there): modify a clone.
		it.st = it.st.Clone()
		it.st.GridColumnStart = css.GridLine{Line: 100000}
		it.st.GridRowStart = css.GridLine{Line: -1000000000}
		it.st.GridRowEnd = css.GridLine{Span: true, Line: 1 << 40}
		it.st.MarginLeft = css.Px(nan)
		it.st.Width = css.Px(math.Inf(1))
		its = append(its, it)
	}
	for i := 0; i < 50; i++ {
		it := newItem("grid-column: span 100000", 1e300, nan, 1e300)
		its = append(its, it)
	}
	for i := 0; i < 50; i++ {
		it := newItem("grid-column: nosuch -100000 / span nosuch 100000", 0, 0, 1)
		its = append(its, it)
	}
	c := fc.Container{Style: cs, ContentW: nan, ContentH: math.Inf(1), MinH: nan, MaxH: nan, OffsetX: nan}
	r := run(c, its...)
	if math.IsNaN(r.ContentH) || math.IsInf(r.ContentH, 0) {
		t.Errorf("bad ContentH %g", r.ContentH)
	}
	for _, it := range its {
		for _, v := range []float64{it.x, it.y, it.w, it.hh} {
			if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > fc.MaxSize*10 {
				t.Fatalf("bad geometry %+v", it)
			}
		}
	}
	l := make([]fc.Item, len(its))
	for i := range its {
		l[i] = its[i]
	}
	IntrinsicWidths(c, l)

	// Hand-built hostile track lists.
	cs2 := css.InitialStyle()
	cs2.GridTemplateColumns = css.GridTrackList{Entries: []css.GridTrackEntry{
		{Repeat: css.RepeatCount, Count: 1 << 30, Tracks: []css.TrackSize{{Kind: css.TrackMinMax, Min: css.Px(nan), Max: css.Length{Value: nan, Unit: css.UnitFr}}}},
		{Repeat: css.RepeatAutoFit, Tracks: []css.TrackSize{{Kind: css.TrackBreadth, Min: css.Px(0), Max: css.Px(0)}}},
		{Repeat: css.RepeatAutoFill, Tracks: nil},
	}}
	cs2.GridAutoRows = []css.TrackSize{{Kind: css.TrackFitContent, Min: css.LengthAuto, Max: css.Pct(nan)}}
	cs2.GridTemplateAreas = css.GridTemplateAreas{NumRows: 1 << 30, NumCols: 1 << 30, Areas: map[string]css.GridArea{"x": {RowStart: -5, RowEnd: 1 << 30, ColStart: 3, ColEnd: 1}}}
	cs2.GridAutoFlow = css.GridAutoFlow{Column: true, Dense: true}
	x := newItem("grid-area: x", 10, 20, 30)
	y := newItem("", 10, 20, 30)
	c2 := fc.Container{Style: cs2, ContentW: 1e300, ContentH: -5, MaxH: math.Inf(1)}
	run(c2, x, y)
	IntrinsicWidths(c2, []fc.Item{x, y})
	Layout(fc.Container{}, []fc.Item{nil, x})

	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("garbage took %v", d)
	}
}

func TestManyItems(t *testing.T) {
	for _, flow := range []string{"row", "row dense", "column"} {
		start := time.Now()
		decl := "grid-template-columns: repeat(auto-fill, minmax(100px, 1fr)); gap: 4px; grid-auto-flow: " + flow
		if flow == "column" {
			decl = "grid-template-rows: repeat(20, auto); grid-auto-flow: column"
		}
		c := container(decl, 1000, -1)
		var its []*item
		for i := 0; i < 2000; i++ {
			span := ""
			if i%7 == 0 {
				span = "grid-column: span 2;"
			}
			if i%11 == 0 {
				span += "grid-row: span 2;"
			}
			it := &item{st: style(span), text: float64(50 + i%300), word: 30, lineH: 10, baseline: math.NaN()}
			its = append(its, it)
		}
		run(c, its...)
		for _, it := range its {
			if it.layouts > 2 {
				t.Fatalf("%s: item laid out %d times", flow, it.layouts)
			}
			if it.cw > 2 {
				t.Fatalf("%s: ContentWidths called %d times", flow, it.cw)
			}
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: 2000 items took %v", flow, d)
		}
	}
	// Overlap check for the dense case: no two auto-placed items share a cell.
	c := container("grid-template-columns: repeat(9, 10px); grid-auto-flow: dense; grid-auto-rows: 10px", 90, -1)
	var its []*item
	for i := 0; i < 500; i++ {
		d := ""
		if i%3 == 0 {
			d = "grid-column: span 4"
		}
		its = append(its, newItem(d, 0, 0, 1))
	}
	run(c, its...)
	type cell struct{ x, y int }
	seen := map[cell]bool{}
	for _, it := range its {
		for x := int(it.x + 0.5); x < int(it.x+it.w+0.5); x += 10 {
			k := cell{x, int(it.y + 0.5)}
			if seen[k] {
				t.Fatalf("overlap at %v", k)
			}
			seen[k] = true
		}
	}
}

func TestPathologicalPerf(t *testing.T) {
	start := time.Now()
	// Many items spanning thousands of tracks, plus 10000 auto rows with
	// distinct contents in a tall definite container (maximize step).
	c := container("grid-template-columns: repeat(100, auto); grid-template-rows: repeat(10000, auto)", 1000, 1e6)
	var its []*item
	for i := 0; i < 300; i++ {
		its = append(its, newItem("grid-row: 1 / 10001; grid-column: span 3", float64(i), float64(2*i), float64(i)))
	}
	for i := 0; i < 2000; i++ {
		its = append(its, newItem("", float64(i%50), float64(i%97), float64(i%89)))
	}
	run(c, its...)
	// 10000 flexible tracks with distinct minimums.
	c = container("grid-template-columns: repeat(10000, 1fr)", 100, -1)
	its = its[:0]
	for i := 0; i < 3000; i++ {
		its = append(its, newItem("", float64(i%37), float64(i%37), 1))
	}
	run(c, its...)
	l := make([]fc.Item, len(its))
	for i := range its {
		l[i] = its[i]
	}
	IntrinsicWidths(c, l)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("pathological layouts took %v", d)
	}
}

// compressItem is a fake compressible replaced element (CSS Sizing 3
// §5.2.2): its min-content contribution is compressed to cmin.
type compressItem struct {
	*item
	cmin float64
}

func (c compressItem) CompressedMinContent() (float64, bool) { return c.cmin, true }

func TestCompressibleContribution(t *testing.T) {
	// a 400px-wide replaced item with width:100%: its min-content
	// contribution (and content size suggestion) is compressed to 0
	c := container("grid-template-columns: min-content 1fr", 300, -1)
	img := compressItem{newItem("width: 100%", 400, 400, 20), 0}
	img.replaced = true
	other := newItem("", 10, 10, 20)
	mn, _ := IntrinsicWidths(c, []fc.Item{img, other})
	checkF(t, "min-content", mn, 10)
	Layout(c, []fc.Item{img, other})
	checkF(t, "min-content track", img.w, 0)
}

func TestFlexSpanningItemMinContribution(t *testing.T) {
	// an item spanning a flexible and an auto track contributes nothing
	// under a min-content constraint (its minimum contribution is used for
	// auto minimums, Blink/Gecko): the container's min-content width comes
	// from the other items only
	c := container("grid-template-columns: 1fr auto", 300, -1)
	wide := newItem("grid-column: 1 / 3; min-width: 0", 9000, 9000, 20)
	small := newItem("grid-row: 2; grid-column: 2", 50, 50, 20)
	mn, mx := IntrinsicWidths(c, []fc.Item{wide, small})
	checkF(t, "min-content", mn, 50)
	checkF(t, "max-content", mx, 9000)
}

func TestPercentRowsIndefiniteResolve(t *testing.T) {
	// auto-height grid: 20% resolves against the intrinsic height (100)
	c := container("grid-template-rows: 20% 100px", 100, -1)
	a := newItem("", 0, 0, 0)
	r := run(c, a)
	checkF(t, "height", r.ContentH, 100)
	checkBox(t, "a", a, 0, 0, 100, 20)
}

func TestAreasNullCellsExplicitGrid(t *testing.T) {
	// grid-template-areas made only of null cells still sizes the explicit
	// grid: the item placed after it goes to the first implicit column
	c := container("grid-template-areas: '. . .'; grid-auto-columns: 5px; justify-content: start", 200, -1)
	a := newItem("grid-column: -1", 0, 0, 10) // line 4: the first implicit column
	run(c, a)
	checkBox(t, "a", a, 15, 0, 5, 10)
}

func TestResultLineNames(t *testing.T) {
	c := container("grid-template-columns: [a] 10px repeat(2, [b] 20px) [c]", 200, -1)
	a := newItem("grid-column: -6", 0, 0, 10) // two implicit columns before
	r := run(c, a)
	want := [][]string{nil, nil, {"a"}, {"b"}, {"b"}, {"c"}}
	if len(r.ColumnNames) != len(want) {
		t.Fatalf("ColumnNames = %q, want %q", r.ColumnNames, want)
	}
	for i := range want {
		if len(r.ColumnNames[i]) != len(want[i]) || len(want[i]) > 0 && r.ColumnNames[i][0] != want[i][0] {
			t.Errorf("ColumnNames = %q, want %q", r.ColumnNames, want)
			break
		}
	}
}

// TestGarbage modifies item styles from css.Engine.Compute; a write that
// reached the initial style's shared rare group (grid placement, grid
// templates) would break every later style in the process.
func TestGarbageLeavesSharedStylesIntact(t *testing.T) {
	init := css.InitialStyle()
	for i := 0; i < 2; i++ {
		TestGarbage(t)
		s := style("")
		if s.GridColumnStart != init.GridColumnStart || s.GridRowStart != init.GridRowStart || s.GridRowEnd != init.GridRowEnd {
			t.Fatalf("run %d: shared initial grid placement modified: %+v %+v %+v", i, s.GridColumnStart, s.GridRowStart, s.GridRowEnd)
		}
		a, b := newItem("", 10, 10, 20), newItem("", 10, 10, 20)
		run(container("grid-template-columns: 1fr 2fr", 300, -1), a, b)
		checkBox(t, "a", a, 0, 0, 100, 20)
		checkBox(t, "b", b, 100, 0, 200, 20)
	}
}
