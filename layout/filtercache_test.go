package layout

import (
	"image"
	"testing"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

const filterCacheSrc = reset + `<style>.b{position:absolute}</style>
<div class=b style="left:-20px;top:-20px;width:440px;height:240px;background:linear-gradient(45deg,#c33,#36c,#3c6,#cc3);filter:blur(12px)"></div>
<div class=b style="left:40px;top:150px;width:300px;height:120px;filter:blur(3px) saturate(2);opacity:.8"><p style="margin:0">blurred text <b>bold</b></p><div style="width:80px;height:30px;background:red;box-shadow:0 0 8px blue"></div></div>
<div class=b style="left:200px;top:20px;width:150px;height:100px;filter:drop-shadow(4px 4px 6px #000) blur(1.5px)"><div style="width:60px;height:60px;border-radius:30px;background:#0a0"></div></div>
<div class=b id=spin style="left:20px;top:20px;width:40px;height:40px;background:#fff"></div>`

func filterEntries(p *page) int {
	c := paintCacheOf(p.tr.doc)
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k := range c.m {
		switch k.(type) {
		case filterKey, isoKey: // (blurred groups are isolated: isolate.go)
			n++
		}
	}
	return n
}

// Cached filtered layers paint the same pixels as filtering again, for
// every device scale, scroll offset and partial clip, on a miss and a hit.
func TestFilterCacheMatchesUncached(t *testing.T) {
	defer func() { useFilterCache = true }()
	comparePaint(t, filterCacheSrc, func(on bool) { useFilterCache = on }, 0)
	p := layoutHTML(t, filterCacheSrc, 400, 300)
	for _, pc := range boundsCases {
		useFilterCache = false
		ref := paintWith(t, p, 800, 600, pc.m, pc.dirty)
		useFilterCache = true
		for i := 0; i < 3; i++ {
			got := paintWith(t, p, 800, 600, pc.m, pc.dirty)
			if md, n, box := diffBox(ref, got, 0); n > 0 {
				t.Errorf("%s paint %d: %d pixels differ (max %d) in %v", pc.name, i, n, md, box)
			}
		}
	}
	if filterEntries(p) == 0 {
		t.Fatal("no filtered layer was cached")
	}
}

// A change inside a filtered group repaints it; a change outside reuses it.
func TestFilterCacheInvalidation(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `<style>.b{position:absolute}</style>
<div class=b style="left:0;top:0;width:400px;height:250px;filter:blur(8px)"><div id=in style="width:300px;height:200px;background:#c33"></div></div>
<div class=b id=out style="left:300px;top:260px;width:40px;height:30px;background:#00f"></div>`
	p := layoutHTML(t, src, 400, 300)
	full := geom.RectXYWH(0, 0, 400, 300)
	paintWith(t, p, 400, 300, geom.Identity, full)
	n0 := filterEntries(p)
	if n0 != 1 {
		t.Fatalf("%d cached layers after the first paint, want 1", n0)
	}
	check := func(what string, wantNew bool) {
		t.Helper()
		before := filterEntries(p)
		useFilterCache = false
		ref := paintWith(t, p, 400, 300, geom.Identity, full)
		useFilterCache = true
		got := paintWith(t, p, 400, 300, geom.Identity, full)
		if md, n, box := diffBox(ref, got, 0); n > 0 {
			t.Errorf("%s: %d pixels differ (max %d) in %v", what, n, md, box)
		}
		if added := filterEntries(p) > before; added != wantNew {
			t.Errorf("%s: new cache entry %v, want %v", what, added, wantNew)
		}
	}
	p.doc.GetElementByID("out").SetAttribute("style", "left:310px;top:260px;width:40px;height:30px;background:#0f0")
	p.tr = Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, p.tr.Viewport())
	check("outside change", false)
	p.doc.GetElementByID("in").SetAttribute("style", "width:320px;height:200px;background:#3c3")
	p.tr = Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, p.tr.Viewport())
	check("inside change", true)
}

func TestFilterCacheSkipsFetchedImages(t *testing.T) {
	cs := css.InitialStyle()
	if usesURLImage(cs) {
		t.Fatal("initial style uses an image")
	}
	cs.BackgroundImage = []css.Image{&css.LinearGradient{}}
	if usesURLImage(cs) {
		t.Fatal("a gradient is not fetched")
	}
	cs.BackgroundImage = append(cs.BackgroundImage, &css.URLImage{URL: "a.png"})
	if !usesURLImage(cs) {
		t.Fatal("url() image not detected")
	}
}

// BenchmarkFilterLayerPaint repaints a page whose 1280x600 hero is blurred
// (the blur-repaint-input-latency repro without the animation).
func BenchmarkFilterLayerPaint(b *testing.B) {
	src := reset + `<div style="position:relative;height:600px;overflow:hidden"><div style="position:absolute;inset:-40px;background:linear-gradient(45deg,#c33,#36c,#3c6,#cc3);filter:blur(40px)"></div></div>`
	for _, mode := range []struct {
		name string
		on   bool
	}{{"uncached", false}, {"cached", true}} {
		b.Run(mode.name, func(b *testing.B) {
			defer func() { useFilterCache = true }()
			useFilterCache = mode.on
			p := layoutHTML(b, src, 1280, 800)
			img := image.NewRGBA(image.Rect(0, 0, 1280, 800))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				c := gfx.NewCanvas(img)
				p.tr.Paint(c, geom.RectXYWH(0, 0, 1280, 800))
			}
		})
	}
}
