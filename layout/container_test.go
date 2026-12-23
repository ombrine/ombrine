package layout

import (
	"testing"

	"browser/dom"
	"browser/resource"
	"browser/style"

	"browser/html"
)

// Container queries: styles of a container's descendants depend on the
// container's laid-out size (two-pass layout, container.go).
func TestContainerQueryLayout(t *testing.T) {
	p := layoutHTML(t, reset+`<style>
.wrap { width: 600px; container: card / inline-size; padding: 0 50px }
.half { width: 300px; container-type: inline-size }
.t { height: 10px }
@container card (min-width: 500px) { .t { height: 30px } }
@container (max-width: 400px) { .t { height: 20px } }
.u { width: 50cqw; height: 5cqi }
.f { font-size: 4cqi; line-height: 1; height: 1em }
.ar { container-type: size; width: 200px; height: 100px } .l { height: 1px }
@container (orientation: landscape) and (aspect-ratio > 1.5) { #land { height: 7px } }
</style>
<div class=wrap id=w>
  <div class=t id=a></div>
  <div class=u id=u></div>
  <div class=f id=f></div>
  <div class=half><div class=t id=b></div><div class=u id=u2></div>
    <div style="width:100px;container-type:inline-size"><div class=t id=c></div><div class=u id=u3></div></div>
  </div>
</div>
<div class=ar><div id=land class=l></div></div>
<div class=t id=out></div>
<div class=u id=uv></div>`, 800, 600)
	p.expect("a", 50, 0, 600, 30)          // card is 600px wide (content box)
	p.expect("u", 50, 30, 300, 30)         // 50cqw x 5cqi of 600
	if r := p.box("f"); !near(r.H(), 24) { // 4cqi of 600
		t.Errorf("#f height %.2f want 24", r.H())
	}
	if r := p.box("b"); !near(r.H(), 20) { // nearest container: .half (300)
		t.Errorf("#b height %.2f want 20", r.H())
	}
	if r := p.box("u2"); !near(r.W(), 150) || !near(r.H(), 15) {
		t.Errorf("#u2 %.2fx%.2f want 150x15", r.W(), r.H())
	}
	if r := p.box("c"); !near(r.H(), 20) { // nested container of 100px
		t.Errorf("#c height %.2f want 20", r.H())
	}
	if r := p.box("u3"); !near(r.W(), 50) {
		t.Errorf("#u3 width %.2f want 50", r.W())
	}
	if r := p.box("land"); !near(r.H(), 7) {
		t.Errorf("#land height %.2f want 7", r.H())
	}
	if r := p.box("out"); !near(r.H(), 10) { // no container
		t.Errorf("#out height %.2f want 10", r.H())
	}
	if r := p.box("uv"); !near(r.W(), 512) { // no container: viewport (the resolver's media, 1024)
		t.Errorf("#uv width %.2f want 512", r.W())
	}
}

// A container whose width comes from a query result inside an outer
// container converges (nested containers), and re-layout with unchanged
// sizes reuses them in a single pass.
func TestContainerQueryNestedAndStable(t *testing.T) {
	src := reset + `<style>
.o { container-type: inline-size; width: 700px }
.i { container-type: inline-size; width: 100px }
@container (min-width: 600px) { .i { width: 500px } }
.leaf { height: 4px }
@container (min-width: 400px) { .leaf { height: 40px } }
</style><div class=o><div class=i id=i><div class=leaf id=leaf></div></div></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	p := &page{t: t, doc: doc, tr: tr}
	if b := p.box("i"); !near(b.W(), 500) {
		t.Errorf("#i width %.2f want 500", b.W())
	}
	if b := p.box("leaf"); !near(b.H(), 40) {
		t.Errorf("#leaf height %.2f want 40", b.H())
	}
	// a second layout with the same sizes: no extra pass needed
	tr2 := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	p2 := &page{t: t, doc: doc, tr: tr2}
	if b := p2.box("leaf"); !near(b.H(), 40) {
		t.Errorf("relayout #leaf height %.2f want 40", b.H())
	}
	if r.SetContainerSizes(r.ContainerSizes()) {
		t.Errorf("unchanged sizes reported as changed")
	}
}

// Inline-size containment: a container in a shrink-to-fit context does not
// take its width from its content.
func TestContainerInlineSizeContainment(t *testing.T) {
	p := layoutHTML(t, reset+`<style>
.row { display: flex; width: 500px }
.c { container-type: inline-size; padding: 0 5px }
.n { padding: 0 5px }
.fill { width: 200px; height: 10px }
</style><div class=row><div class=c id=c><div class=fill></div></div><div class=n id=n><div class=fill></div></div></div>
<div style="float:left" class=c id=fl><div class=fill></div></div>`, 800, 600)
	if r := p.box("c"); !near(r.W(), 10) {
		t.Errorf("contained flex item width %.2f want 10", r.W())
	}
	if r := p.box("n"); !near(r.W(), 210) {
		t.Errorf("normal flex item width %.2f want 210", r.W())
	}
	if r := p.box("fl"); !near(r.W(), 10) {
		t.Errorf("contained float width %.2f want 10", r.W())
	}
}

// Oscillation is bounded: a query that changes its own container's size.
func TestContainerQueryOscillationBounded(t *testing.T) {
	p := layoutHTML(t, reset+`<style>
.p { width: 300px }
.c { container-type: inline-size; width: 50% }
@container (min-width: 100px) { .k { width: 10px } }
.k { width: 400px; height: 5px }
.p:has(.k) { width: auto }
</style><div class=p><div class=c><div class=k id=k></div></div></div>`, 800, 600)
	_ = p.box("k")
}

// The block size of an inline-size container cannot be queried: content
// that changes the height of a page-wide inline-size container (notion puts
// one on <html>) must not drop the styles of every descendant.
func TestContainerInlineSizeHeightChangeKeepsStyles(t *testing.T) {
	src := reset + `<style>
html { container-type: inline-size }
.leaf { height: 4px }
@container (min-width: 400px) { .leaf { height: 40px } }
</style><div id=grow></div><div class=leaf id=leaf></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	leaf := doc.GetElementByID("leaf")
	before := r.Style(leaf)
	sizes := map[*dom.Node][2]float64{}
	for n, s := range r.ContainerSizes() {
		sizes[n] = s
	}
	if len(sizes) != 1 {
		t.Fatalf("container sizes %v, want the root only", sizes)
	}
	for n, s := range sizes {
		if s[1] != 0 {
			t.Errorf("inline-size container records block size %v", s)
		}
		s[1] = 0 // what a taller document records too
		sizes[n] = s
	}
	if r.SetContainerSizes(sizes) {
		t.Errorf("same inline size reported as a change")
	}
	if r.Style(leaf) != before {
		t.Errorf("leaf style dropped")
	}
	p := &page{t: t, doc: doc, tr: Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})}
	if b := p.box("leaf"); !near(b.H(), 40) {
		t.Errorf("#leaf height %.2f want 40", b.H())
	}
}
