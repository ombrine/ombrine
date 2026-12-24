package layout

import "testing"

// A column flex item with a specified height shrinks below it: its
// automatic minimum size is min(content size, specified size), and the
// content size suggestion ignores the item's own height (css-flexbox §4.5).
// impots.gouv.fr result cards (DSFR .fr-card__content height:100%).
func TestFlexColumnItemSpecifiedHeightShrinks(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
.b{display:flex;flex-direction:column;height:200px;width:300px}
#c1{height:100%;padding:32px 0 4px} #c2{height:200px;padding:32px 0 4px} #c3{height:200px;min-height:190px}
.f{height:16px;padding:4px 0 32px}</style>
<div class="b"><div id="c1">A</div><div class="f"></div></div>
<div class="b"><div id="c2">B</div><div class="f"></div></div>
<div class="b"><div id="c3">C</div><div class="f"></div></div>`
	p := layoutHTML(t, src, 800, 600)
	h := func(id string) float64 {
		r, ok := p.tr.BorderBox(p.doc.GetElementByID(id))
		if !ok {
			t.Fatalf("no box for #%s", id)
		}
		return r.H()
	}
	foot := func(id string) float64 {
		r, _ := p.tr.BorderBox(p.doc.GetElementByID(id).NextSibling)
		return r.H()
	}
	for _, id := range []string{"c1", "c2"} {
		// both shrink in proportion to their flex base sizes: the
		// content is about 55px, the footer's padding 36px
		if c, f := h(id), foot(id); c > 160 || c < 140 || c+f < 199.9 || c+f > 200.1 {
			t.Errorf("#%s height %v + footer %v, want about 155 + 45", id, c, f)
		}
	}
	if c := h("c3"); c != 190 {
		t.Errorf("#c3 height %v, want its min-height 190", c)
	}
}

// Outside markers sit beside the inline-start edge of the content box:
// the right in RTL (they were laid out right-aligned in a huge box and
// ended up a million px away). text-align does not move them either.
func TestOutsideMarkerRTLAndAligned(t *testing.T) {
	src := `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} ol{margin:0;padding:0 40px}</style>
<ol id="r" dir="rtl"><li>שלום</li></ol><ol id="c"><li style="text-align:center">c</li></ol><ol id="e" dir="rtl"><li style="text-align:left">e</li></ol>`
	p := layoutHTML(t, src, 800, 600)
	marker := func(id string) (*Box, *Box) {
		b := p.tr.boxOf[p.doc.GetElementByID(id).FirstElementChild()]
		if b == nil || b.marker() == nil || len(b.marker().lines) == 0 || len(b.marker().lines[0].frags) == 0 {
			t.Fatalf("#%s: no marker", id)
		}
		return b, b.marker()
	}
	for _, id := range []string{"r", "e"} {
		b, m := marker(id)
		fr := m.lines[0].frags[0]
		x0, x1 := m.X+fr.x, m.X+m.W
		if x0 < b.contentX()+b.contentW()-0.5 || x1 > b.contentX()+b.contentW()+40 {
			t.Errorf("#%s RTL marker spans x %v..%v, want right of the content box (%v)", id, x0, x1, b.contentX()+b.contentW())
		}
	}
	b, m := marker("c")
	if x0, x1 := m.X+m.lines[0].frags[0].x, m.X+m.W; x1 > b.contentX()+0.5 || x0 < b.contentX()-40 {
		t.Errorf("centred LTR marker spans x %v..%v, want left of the content box (%v)", x0, x1, b.contentX())
	}
}

// RTL multi-column containers place the first column at the right, and a
// forced break (break-before: column) starts a new column.
func TestMulticolRTLAndForcedBreak(t *testing.T) {
	src := `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} p{margin:0} .m{column-count:3;column-gap:20px;width:640px}</style>
<div class="m" dir="rtl"><p id="r1">a</p><p id="r2" style="break-before:column">b</p><p id="r3" style="break-before:column">c<br>d<br>e</p></div>
<div class="m"><p id="l1">a</p><p id="l2" style="break-after:column">b</p><p id="l3">c<br>d<br>e</p></div>`
	p := layoutHTML(t, src, 800, 600)
	x := func(id string) float64 {
		r, ok := p.tr.BorderBox(p.doc.GetElementByID(id))
		if !ok {
			t.Fatalf("no box for #%s", id)
		}
		return r.X()
	}
	if a, b, c := x("r1"), x("r2"), x("r3"); a != 440 || b != 220 || c != 0 {
		t.Errorf("RTL columns at x %v %v %v, want 440 220 0", a, b, c)
	}
	if a, b, c := x("l1"), x("l2"), x("l3"); a != 0 || b != 0 || c != 220 {
		t.Errorf("LTR columns at x %v %v %v, want 0 0 220 (break after #l2)", a, b, c)
	}
}

// An abspos box whose containing block is the scroller (the initial
// containing block, for the viewport) and that lies wholly
// above or left of the scroll origin adds no scrollable overflow (skip
// links moved up with translateY(-100%)); nested in a positioned body it
// still counts, as in browsers.
func TestUnreachableOverflowDropped(t *testing.T) {
	const skip = `<div style="position:absolute;top:0;left:600px;width:1200px;height:40px;transform:translateY(-100%)">skip</div>` +
		`<div style="position:absolute;left:-1500px;top:2000px;width:1000px;height:100px"></div>`
	p := layoutHTML(t, `<!doctype html><body style="margin:0">`+skip+`<div id="s" style="overflow:auto;width:300px;height:200px;position:relative">`+
		`<div style="position:absolute;top:-80px;width:900px;height:80px"></div><div style="margin-top:-60px;height:50px;width:700px"></div>x</div>`, 800, 600)
	if sw, sh, _, _ := p.tr.ScrollInfo(nil); sw != 800 || sh != 600 {
		t.Errorf("viewport scroll size %vx%v, want 800x600", sw, sh)
	}
	if sw, _, _, _ := p.tr.ScrollInfo(p.doc.GetElementByID("s")); sw != 700 {
		t.Errorf("scroller scrollWidth %v, want 700 (the abspos box dropped, in-flow content kept)", sw)
	}
	p = layoutHTML(t, `<!doctype html><body style="margin:0;position:relative">`+skip, 800, 600)
	if sw, _, _, _ := p.tr.ScrollInfo(nil); sw != 1800 {
		t.Errorf("positioned body: viewport scrollWidth %v, want 1800", sw)
	}
}

// An abspos box whose containing block lies outside a scroll container
// or clipper above it does not count in that box's scrollable overflow
// (it neither scrolls nor is clipped by it), but in its containing
// block's: the gradient ::before/::after of a search filter bar gave it a
// spurious horizontal scrollbar.
func TestAbsposEscapingScrollerOverflow(t *testing.T) {
	src := `<!doctype html><style>body{margin:0;font:16px/20px sans-serif}
.wrap{position:relative;width:700px;margin-left:50px}
nav{display:flex;white-space:nowrap;overflow:auto;padding:8px;height:20px}
nav::before,nav::after{content:"";position:absolute;height:35px;width:19px}
nav::before{left:0} nav::after{right:0}
#far{position:absolute;left:1500px;top:30px;width:100px;height:2000px}</style>
<div class="wrap"><nav id="n"><a href="#">Private</a> <a href="#">France</a></nav><div id="c" style="overflow:hidden;height:50px"><div id="far"></div></div></div>`
	p := layoutHTML(t, src, 800, 600)
	if sw, sh, cw, ch := p.tr.ScrollInfo(p.doc.GetElementByID("n")); sw != cw || sh != ch || cw != 700 {
		t.Errorf("nav scroll size %vx%v client %vx%v, want 700x36 both", sw, sh, cw, ch)
	}
	if sw, sh, _, _ := p.tr.ScrollInfo(p.doc.GetElementByID("c")); sw != 700 || sh != 50 {
		t.Errorf("clipper scroll size %vx%v, want 700x50", sw, sh)
	}
	if sw, sh, _, _ := p.tr.ScrollInfo(nil); sw != 1650 || sh != 2030 {
		t.Errorf("viewport scroll size %vx%v, want 1650x2030", sw, sh)
	}
}
