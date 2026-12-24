package layout

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/resource"
)

// Regression tests for layout work and memory that a hostile page could
// make super-linear or unbounded.

var boundsVP = Viewport{W: 1280, H: 800, DPR: 1}

// heapAfterGC returns the live heap.
func heapAfterGC() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// Grid containers at the track clamp keep their track data within the
// document's grid memory budget (gridmem.go): 400 x 10000 columns would
// otherwise be ~100 MB of estimate (and much more of real heap).
func TestGridRetainBudget(t *testing.T) {
	src := `<style>body{margin:0}p{display:grid;grid-template-columns:repeat(10000,1px);margin:0}
#a{position:relative}#a>u{position:absolute;grid-column:2/4;left:0;right:0}</style><p id=a><i>x</i><u>y</u></p>` +
		strings.Repeat("<p><i>x</i></p>", 400)
	doc, r := incrDoc(src)
	tr := Layout(doc, r, resource.Null{}, boundsVP)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	if tr.gridBytes > gridRetainBudget {
		t.Fatalf("grid bytes %d over the budget %d", tr.gridBytes, gridRetainBudget)
	}
	n, kept := 0, 0
	walkBoxes(tr.Root, func(b *Box) bool {
		if b.kind == kindGrid {
			n += gridResBytes(b)
			if b.grid() != nil && b.grid().cols != nil {
				kept++
			}
		}
		return true
	})
	if n > gridRetainBudget {
		t.Fatalf("grid boxes keep %d bytes, budget %d", n, gridRetainBudget)
	}
	if kept == 0 || kept > 200 {
		t.Fatalf("%d grids kept their tracks, want some but not all 401", kept)
	}
	// the first grid is within the budget: its abspos child is placed in
	// its grid area (columns 2 to 4: x = 1px, width 2px)
	u := doc.GetElementByID("a").LastChild
	if b := tr.boxOf[u]; b == nil || b.X != 1 || b.W != 2 {
		t.Fatalf("abspos grid child box = %+v", b)
	}
}

// Grids nested in each other's items share a track meter: the live
// heap stays far from depth x 10000 tracks.
func TestGridNestedTrackMeter(t *testing.T) {
	src := `<style>*{display:grid;grid-template-columns:repeat(10000,1px)}</style>` + strings.Repeat("<b>", 300)
	doc, r := incrDoc(src)
	h0 := heapAfterGC()
	tr := Layout(doc, r, resource.Null{}, boundsVP)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	if l := tr.lc; l != nil && l.tracks != nil && l.tracks.Live != 0 {
		t.Fatalf("track meter not released: %d", l.tracks.Live)
	}
	h1 := heapAfterGC()
	if d := int64(h1) - int64(h0); d > 160<<20 {
		t.Fatalf("live heap +%d MB after laying out 300 nested grids", d>>20)
	}
	runtime.KeepAlive(tr)
}

// Subgrids over 10000 parent columns with line names: their adopted tracks
// count in the budget too.
func TestSubgridRetainBudget(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<style>#g{display:grid;grid-template-columns:repeat(10000,auto)}
.s{display:grid;grid-template-columns:subgrid [a] repeat(auto-fill,[b c]) [d];grid-column:1/-1}</style><div id=g>`)
	for i := 0; i < 150; i++ {
		sb.WriteString(`<div class=s><i style="grid-column:b -1/span 9000">x</i><div class=s><i>z</i></div></div>`)
	}
	sb.WriteString(`</div>`)
	doc, r := incrDoc(sb.String())
	tr := Layout(doc, r, resource.Null{}, boundsVP)
	if tr.err != nil {
		t.Fatal(tr.err)
	}
	n := 0
	walkBoxes(tr.Root, func(b *Box) bool {
		if b.kind == kindGrid {
			n += gridResBytes(b) + subgridBytes(b.subgridOf())
		}
		return true
	})
	if n > gridRetainBudget+(4<<20) {
		t.Fatalf("grid boxes keep %d bytes, budget %d", n, gridRetainBudget)
	}
}

// growth times f(n) and f(4n) (best of three) and fails when the ratio
// says quadratic.
func growth(t *testing.T, name string, n int, f func(n int) time.Duration) {
	t.Helper()
	best := func(n int) time.Duration {
		b := time.Duration(1 << 62)
		for i := 0; i < 3; i++ {
			b = min(b, f(n))
		}
		return b
	}
	a, b := best(n), best(4*n)
	t.Logf("%s: n=%d %v, n=%d %v", name, n, a, 4*n, b)
	if a > 0 && b > 10*a && b > 50*time.Millisecond {
		t.Fatalf("%s: x%.1f for x4 elements (quadratic)", name, float64(b)/float64(a))
	}
}

// N absolutely positioned siblings: registering them with their
// containing block is linear (registerAbs).
func TestAbsSiblingsLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	growth(t, "abspos siblings", 5000, func(n int) time.Duration {
		doc, r := incrDoc(`<style>#g{position:relative}#g>div{position:absolute;width:5px;height:5px}</style><div id=g>` +
			strings.Repeat("<div></div>", n) + `</div>`)
		t0 := time.Now()
		tr := Layout(doc, r, resource.Null{}, boundsVP)
		d := time.Since(t0)
		if tr.err != nil {
			t.Fatal(tr.err)
		}
		return d
	})
}

// Replacing all N children of one element: matching the new boxes with
// the old ones is linear (carrier.find).
func TestReplaceChildrenLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	growth(t, "replace children", 5000, func(n int) time.Duration {
		doc, r := incrDoc(`<style>#g>div{width:5px;height:5px}</style><div id=g>` + strings.Repeat("<div></div>", n) + `</div>`)
		tr := Layout(doc, r, resource.Null{}, boundsVP)
		cur := tr
		doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
		g := doc.GetElementByID("g")
		for g.LastChild != nil {
			_ = g.RemoveChild(g.LastChild)
		}
		for i := 0; i < n; i++ {
			_ = g.AppendChild(doc.CreateElement("div"))
		}
		t0 := time.Now()
		ntr := Relayout(tr, doc, r, resource.Null{}, boundsVP)
		d := time.Since(t0)
		if ntr == nil || ntr.err != nil {
			t.Fatal("relayout failed")
		}
		return d
	})
}

// N anchored boxes before N abspos anchors of one name (no anchor is
// acceptable): the anchor lookups do linear work, and still find the
// right anchor where there is one.
func TestAnchorLookupLinear(t *testing.T) {
	page := func(n int) string {
		var sb strings.Builder
		sb.WriteString(`<style>body{margin:0}.a{anchor-name:--a;position:absolute;width:1px;height:1px}
.q{position:absolute;left:anchor(--a right,1px);top:anchor(--a bottom,1px);width:1px;height:1px}</style>`)
		sb.WriteString(strings.Repeat(`<i class=q></i>`, n))
		for i := 0; i < n; i++ {
			fmt.Fprintf(&sb, `<i class=a style="left:%dpx;top:0"></i>`, i)
		}
		sb.WriteString(`<i class=q id=last></i>`)
		return sb.String()
	}
	work := func(n int) int {
		doc, r := incrDoc(page(n))
		tr := Layout(doc, r, resource.Null{}, boundsVP)
		if tr.err != nil {
			t.Fatal(tr.err)
		}
		// the last box is after every anchor: it anchors to the last one
		// (right edge 1000+... = n px, bottom 1px)
		b := tr.boxOf[doc.GetElementByID("last")]
		if b == nil || b.X != float64(n) || b.Y != 1 {
			t.Fatalf("n=%d: anchored box %+v, want at (%d, 1)", n, b, n)
		}
		if tr.lc == nil || tr.lc.anchors == nil {
			t.Fatal("no anchor index")
		}
		return tr.lc.anchors.work
	}
	a, b := work(500), work(2000)
	t.Logf("anchor lookup work: n=500 %d, n=2000 %d", a, b)
	if b > 8*a {
		t.Fatalf("anchor lookup work x%.1f for x4 boxes (quadratic)", float64(b)/float64(a))
	}
}
