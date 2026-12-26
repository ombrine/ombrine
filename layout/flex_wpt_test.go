package layout

import (
	"math"
	"strings"
	"testing"

	"browser/html"
	"browser/resource"
	"browser/style"
)

func TestFlexVerticalWritingModeAndAbspos(t *testing.T) {
	const reset = `<style>*{margin:0;padding:0;box-sizing:content-box}</style>`
	// Vertical-rl flex container with relative positioning and orthogonal abspos children.
	p := layoutHTML(t, reset+`
		<div id=c style="display:flex;position:relative;flex-flow:row;writing-mode:vertical-rl;padding:1px 2px;border:1px solid;width:16px;height:10px">
			<div id=a style="position:absolute;writing-mode:horizontal-tb;width:8px;height:6px;align-self:self-start"></div>
			<div id=b style="position:absolute;writing-mode:horizontal-tb;width:8px;height:6px;align-self:self-end"></div>
		</div>`, 400, 400)
	_, ra := p.tr.Offset(p.doc.GetElementByID("a"))
	_, rb := p.tr.Offset(p.doc.GetElementByID("b"))
	if math.Abs(ra.Min.X-2) > 0.5 || math.Abs(ra.Min.Y-1) > 0.5 || math.Abs(ra.W()-8) > 0.5 || math.Abs(ra.H()-6) > 0.5 {
		t.Errorf("self-start abspos = %+v, want (2,1,8x6)", ra)
	}
	if math.Abs(rb.Min.X-10) > 0.5 || math.Abs(rb.Min.Y-1) > 0.5 {
		t.Errorf("self-end abspos = %+v, want x=10 y=1", rb)
	}

	// Vertical-lr flex container with abspos child whose CB is an outer relpos box.
	p2 := layoutHTML(t, reset+`
		<div id=p style="position:relative">
			<div style="display:flex;writing-mode:vertical-lr;flex-direction:row;align-items:flex-end;width:100px;height:100px">
				<div id=k style="position:absolute;width:50px;height:50px"></div>
			</div>
		</div>`, 400, 400)
	_, rk := p2.tr.Offset(p2.doc.GetElementByID("k"))
	if math.Abs(rk.Min.X-50) > 0.5 || math.Abs(rk.Min.Y-0) > 0.5 {
		t.Errorf("outer-CB vertical-lr abspos = %+v, want (50,0)", rk)
	}
}

func TestFlexNegativeScrollOverflow(t *testing.T) {
	const reset = `<style>*{margin:0;padding:0;box-sizing:content-box}</style>`
	p := layoutHTML(t, reset+`
		<div id=r style="display:inline-flex;overflow:scroll;width:100px;height:100px;padding:10px;gap:10px;flex-flow:row-reverse nowrap">
			<div style="min-width:110px;min-height:110px"></div>
			<div style="min-width:110px;min-height:110px"></div>
			<div style="min-width:110px;min-height:110px"></div>
		</div>
		<div id=v style="display:inline-flex;overflow:scroll;width:100px;height:100px;padding:10px;gap:10px;writing-mode:vertical-rl;flex-flow:row nowrap">
			<div style="min-width:110px;min-height:110px"></div>
			<div style="min-width:110px;min-height:110px"></div>
			<div style="min-width:110px;min-height:110px"></div>
		</div>`, 600, 600)
	sw, sh, _, _ := p.tr.ScrollInfo(p.doc.GetElementByID("r"))
	if math.Abs(sw-370) > 0.5 || math.Abs(sh-130) > 0.5 {
		t.Errorf("row-reverse scroll = (%g, %g), want (370, 130)", sw, sh)
	}
	sw, sh, _, _ = p.tr.ScrollInfo(p.doc.GetElementByID("v"))
	if math.Abs(sw-130) > 0.5 || math.Abs(sh-370) > 0.5 {
		t.Errorf("vertical-rl scroll = (%g, %g), want (130, 370)", sw, sh)
	}
}

func TestFlexTableItemsAndIndefinitePctHeight(t *testing.T) {
	const reset = `<style>*{margin:0;padding:0;box-sizing:content-box}</style>`
	// Table flex item: flex: 0 0 100px overrides specified height: 500px;
	// stretched table with captions fills container height;
	// column flex item with indefinite flex-basis does not make % child height definite.
	p := layoutHTML(t, reset+`
		<div style="display:flex;flex-direction:column;width:100px">
			<div id=t1 style="display:table;width:100px;height:500px;flex:0 0 100px"></div>
		</div>
		<div style="display:flex;width:100px;height:100px">
			<table id=t2 style="border-spacing:0;flex-grow:1">
				<caption style="height:10px"></caption>
				<tr><td id=td2></td></tr>
			</table>
		</div>
		<div style="display:flex;flex-direction:column">
			<div style="flex:1 1 0%;height:100px;min-height:0">
				<div style="height:100px;width:100px"></div>
				<div id=red style="height:100%;width:100px"></div>
			</div>
		</div>`, 400, 400)
	if r := p.box("t1"); math.Abs(r.H()-100) > 0.5 {
		t.Errorf("t1 = %+v, want h=100", r)
	}
	if r := p.box("t2"); math.Abs(r.H()-100) > 0.5 {
		t.Errorf("t2 wrapper = %+v, want h=100", r)
	}
	if r := p.box("td2"); math.Abs(r.H()-90) > 0.5 {
		t.Errorf("td2 cell = %+v, want h=90 (100 - 10 caption)", r)
	}
	if r := p.box("red"); math.Abs(r.H()-0) > 0.5 {
		t.Errorf("indefinite pct child = %+v, want h=0", r)
	}
}

func TestFlexHostileLayoutAndRelayout(t *testing.T) {
	// Deeply nested column flex containers with indefinite flex-basis must
	// terminate within budget without panicking or hanging.
	var sb strings.Builder
	sb.WriteString(`<style>*{margin:0;padding:0}</style>`)
	const depth = 60
	for i := 0; i < depth; i++ {
		sb.WriteString(`<div style="display:flex;flex-direction:column;flex:1 1 0%;height:100px;min-height:0">`)
	}
	sb.WriteString(`<div style="height:100%;width:10px"></div>`)
	for i := 0; i < depth; i++ {
		sb.WriteString(`</div>`)
	}
	p := layoutHTML(t, sb.String(), 400, 400)
	w, h := p.tr.DocumentSize()
	if math.IsNaN(w) || math.IsInf(w, 0) || math.IsNaN(h) || math.IsInf(h, 0) {
		t.Fatalf("deep nested column flex DocumentSize = (%v, %v), want finite", w, h)
	}

	// Vertical flex containers with extreme aspect ratios, sideways-lr, and
	// incremental Relayout must stay stable without double-rotating styles.
	src := `<style>*{margin:0;padding:0;box-sizing:content-box}</style>
		<div id=v1 style="display:flex;position:relative;writing-mode:vertical-rl;aspect-ratio:1000000000/1;width:20px;height:20px">
			<div id=a1 style="position:absolute;writing-mode:horizontal-tb;width:8px;height:6px;align-self:self-end"></div>
		</div>
		<div id=v2 style="display:flex;position:relative;writing-mode:sideways-lr;aspect-ratio:0/1;width:20px;height:20px">
			<div id=a2 style="position:absolute;width:6px;height:6px;align-self:flex-end"></div>
		</div>
		<div style="display:flex;width:100px;height:80px">
			<table style="height:1000000000px;flex:0 0 50px">
				<caption style="height:10px">cap1</caption>
				<caption style="height:10px">cap2</caption>
				<tr><td>cell</td></tr>
			</table>
		</div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := Viewport{W: 400, H: 400, DPR: 1}
	tr1 := Layout(doc, r, resource.Null{}, vp)
	_, off1 := tr1.Offset(doc.GetElementByID("a1"))
	// Mutate an unrelated attribute to trigger incremental Relayout.
	doc.GetElementByID("v2").SetAttribute("data-t", "1")
	tr2 := Relayout(tr1, doc, r, resource.Null{}, vp)
	if tr2 == nil {
		t.Fatalf("Relayout returned nil")
	}
	_, off2 := tr2.Offset(doc.GetElementByID("a1"))
	if math.Abs(off1.Min.X-off2.Min.X) > 0.5 || math.Abs(off1.Min.Y-off2.Min.Y) > 0.5 ||
		math.Abs(off1.W()-off2.W()) > 0.5 || math.Abs(off1.H()-off2.H()) > 0.5 {
		t.Errorf("vertical flex abspos changed across Relayout: before=%+v after=%+v", off1, off2)
	}
}
