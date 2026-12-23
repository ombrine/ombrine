package layout

import (
	"strings"
	"testing"

	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

func bandPage(n int) string {
	var b strings.Builder
	b.WriteString(`<body style="margin:0">`)
	for i := 0; i < n; i++ {
		b.WriteString(`<div style="height:100px;background:#eee;border-bottom:1px solid red" id=d` + string(rune('a'+i)) + `>text</div>`)
	}
	return b.String()
}

func TestBandHashesStableAndLocal(t *testing.T) {
	p := layoutHTML(t, bandPage(10), 400, 300)
	if !p.tr.ScrollLayerSplit() {
		t.Fatal("simple page not splittable")
	}
	h1 := p.tr.BandHashes(256)
	// a fresh layout of the same document hashes the same
	tr2 := Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	h2 := tr2.BandHashes(256)
	if len(h1) != len(h2) {
		t.Fatalf("band count %d vs %d", len(h1), len(h2))
	}
	for i := range h1 {
		if h1[i] != h2[i] {
			t.Errorf("band %d changed across identical layouts", i)
		}
	}
	// a change in the 6th div (y 505-606) touches bands 1 and 2 only
	p.doc.GetElementByID("df").SetAttribute("style", "height:100px;background:#0f0;border-bottom:1px solid red")
	tr3 := Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	h3 := tr3.BandHashes(256)
	for i := range h1 {
		changed := h1[i] != h3[i]
		want := i == 1 || i == 2
		if changed != want {
			t.Errorf("band %d changed=%v, want %v", i, changed, want)
		}
	}
}

func TestScrollLayerSplit(t *testing.T) {
	fixedLast := `<body style="margin:0"><div style="height:2000px">x</div><div style="position:fixed;top:0;height:20px;width:100%;background:red;z-index:3"></div>`
	if p := layoutHTML(t, fixedLast, 400, 300); !p.tr.ScrollLayerSplit() {
		t.Error("fixed header on top: want splittable")
	}
	// positioned content painted above the fixed element
	interleaved := `<body style="margin:0"><div style="position:fixed;top:0;height:20px;width:100%;background:red"></div><div style="position:relative;height:2000px">x</div>`
	if p := layoutHTML(t, interleaved, 400, 300); p.tr.ScrollLayerSplit() {
		t.Error("fixed element below scrolling content: want unsplittable")
	}
	fixedBg := `<body style="margin:0;background:linear-gradient(red,blue) fixed"><div style="height:2000px"></div>`
	if p := layoutHTML(t, fixedBg, 400, 300); p.tr.ScrollLayerSplit() {
		t.Error("background-attachment: fixed: want unsplittable")
	}
}

func TestBandItemsDiff(t *testing.T) {
	p := layoutHTML(t, bandPage(10), 400, 300)
	hs, items := p.tr.BandItemsFor(256, []int{0, 1})
	if want := p.tr.BandHashesFor(256, []int{0, 1}); len(hs) != 2 || hs[0] != want[0] || hs[1] != want[1] {
		t.Fatalf("BandItemsFor hashes %v, BandHashesFor %v", hs, want)
	}
	if len(items[0]) == 0 {
		t.Fatal("no items in band 0")
	}
	// recolor the second div: only items of that box change, inside its rect
	p.doc.GetElementByID("db").SetAttribute("style", "height:100px;background:#0f0;border-bottom:1px solid red")
	tr2 := Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	hs2, items2 := tr2.BandItemsFor(256, []int{0, 1})
	if hs2[0] == hs[0] {
		t.Fatal("band 0 hash unchanged")
	}
	rects, ok := DiffBandItems(items[0], items2[0])
	if !ok || len(rects) == 0 {
		t.Fatalf("diff %v ok=%v", rects, ok)
	}
	for _, r := range rects {
		// the div spans y 101-202; its text's ink margin covers glyph
		// overhang (font size)
		if r.Min.Y < 101-30 || r.Max.Y > 202+30 {
			t.Errorf("changed rect %v outside the recolored div (y 101-202)", r)
		}
	}
	if r, ok := DiffBandItems(items[0], items[0]); !ok || len(r) != 0 {
		t.Errorf("identical lists: %v %v", r, ok)
	}
	// insertions, removals and reorders: every unmatched item is reported
	a := []BandItem{{1, geom.RectXYWH(0, 0, 1, 1)}, {2, geom.RectXYWH(0, 2, 1, 1)}, {3, geom.RectXYWH(0, 4, 1, 1)}, {4, geom.RectXYWH(0, 6, 1, 1)}}
	b := []BandItem{{1, geom.RectXYWH(0, 0, 1, 1)}, {3, geom.RectXYWH(0, 4, 1, 1)}, {2, geom.RectXYWH(0, 2, 1, 1)}, {5, geom.RectXYWH(0, 8, 1, 1)}, {4, geom.RectXYWH(0, 6, 1, 1)}}
	r, ok := DiffBandItems(a, b)
	// LCS 1,x,4 (x = 2 or 3): the other of 2/3 is reported where it was
	// removed and where it was inserted, and 5 as inserted
	if !ok || len(r) != 3 {
		t.Fatalf("diff %v ok=%v, want 3 rects", r, ok)
	}
	ys := map[float64]int{}
	for _, x := range r {
		ys[x.Min.Y]++
	}
	if ys[8] != 1 || ys[2]+ys[4] != 2 || ys[2] != 0 && ys[4] != 0 {
		t.Errorf("diff %v", r)
	}
	// too large to compare
	big := make([]BandItem, 1000)
	big2 := make([]BandItem, 1000)
	for i := range big {
		big[i].Hash, big2[i].Hash = uint64(i), uint64(i+5000)
	}
	if _, ok := DiffBandItems(big, big2); ok {
		t.Error("1000x1000 diff not refused")
	}
}
