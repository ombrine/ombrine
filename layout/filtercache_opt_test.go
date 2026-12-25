package layout

import (
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

func TestFilterIdentitySkipAndFuse(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 180, 90, 40, 255
	}
	identities := []css.FilterFunc{
		{Kind: css.FilterBlur, Amount: 0},
		{Kind: css.FilterBrightness, Amount: 1},
		{Kind: css.FilterContrast, Amount: 1},
		{Kind: css.FilterGrayscale, Amount: 0},
		{Kind: css.FilterSepia, Amount: 0},
		{Kind: css.FilterSaturate, Amount: 1},
		{Kind: css.FilterHueRotate, Amount: 0},
		{Kind: css.FilterHueRotate, Amount: 360},
		{Kind: css.FilterInvert, Amount: 0},
		{Kind: css.FilterOpacity, Amount: 1},
		{Kind: css.FilterDropShadow, Shadow: css.Shadow{OffsetX: 2, OffsetY: 2, Blur: 4, Color: css.Color{A: 0}}},
	}
	if stages := buildFilterStages(identities, geom.Identity); len(stages) != 0 {
		t.Fatalf("expected 0 stages for identity filters, got %d", len(stages))
	}
	if out := runFilters(img, img.Rect, identities, geom.Identity, filter.EdgeNone); out != img {
		t.Fatalf("expected identity filters to return input image without copying")
	}
	// brightness(0) invert(1) fuses into a single color matrix stage.
	fused := []css.FilterFunc{
		{Kind: css.FilterBrightness, Amount: 0},
		{Kind: css.FilterInvert, Amount: 1},
	}
	stages := buildFilterStages(fused, geom.Identity)
	if len(stages) != 1 || stages[0].kind != stageColorMatrix {
		t.Fatalf("expected 1 fused ColorMatrix stage, got %d", len(stages))
	}
	out := runFilters(img, img.Rect, fused, geom.Identity, filter.EdgeNone)
	if out == nil || out.Pix[0] != 255 || out.Pix[1] != 255 || out.Pix[2] != 255 || out.Pix[3] != 255 {
		t.Fatalf("brightness(0) invert(1) = %v, want white", out.Pix[:4])
	}
}

// ColorMatrix filtered layers reuse cached entries across integer scroll
// offsets and partial damage clips, and invalidate when content changes.
func TestFilterCacheTranslationAndPartialDamage(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `<div id=card style="position:absolute;left:20px;top:30px;width:200px;height:120px;background:linear-gradient(45deg,#c33,#36c);filter:saturate(1.8) brightness(0.9)"><p style="margin:8px;color:#fff">Hello</p></div>`
	p := layoutHTML(t, src, 400, 300)
	full := geom.RectXYWH(0, 0, 400, 300)
	paintWith(t, p, 400, 300, geom.Identity, full)
	n0 := filterEntries(p)
	if n0 != 1 {
		t.Fatalf("expected 1 cached filter layer (200x120 < 64K px), got %d", n0)
	}
	// Scroll by whole device pixels: must reuse the same entry!
	for _, dy := range []float64{-20, -40, 15} {
		m := geom.Translate(0, dy)
		dirty := geom.RectXYWH(0, -dy, 400, 300)
		useFilterCache = false
		ref := paintWith(t, p, 400, 300, m, dirty)
		useFilterCache = true
		got := paintWith(t, p, 400, 300, m, dirty)
		if md, n, box := diffBox(ref, got, 0); n > 0 {
			t.Errorf("scroll dy=%v: %d pixels differ (max %d) in %v", dy, n, md, box)
		}
		if gotN := filterEntries(p); gotN != n0 {
			t.Errorf("scroll dy=%v: created new cache entry (%d -> %d), want reuse", dy, n0, gotN)
		}
	}
	// Partial damage clip touching half the card: must reuse the cached full layer
	// and match the full-frame pixels inside dmg identically!
	fullRef := paintWith(t, p, 400, 300, geom.Identity, full)
	dmg := geom.RectXYWH(100, 60, 140, 100)
	paintDmg := func(cached bool) *image.RGBA {
		useFilterCache = cached
		img := image.NewRGBA(image.Rect(0, 0, 400, 300))
		c := gfx.NewCanvas(img)
		c.ClipRect(dmg)
		p.tr.Paint(c, dmg)
		return img
	}
	got := paintDmg(true)
	// Compare inside dmg against fullRef (exact) and against uncached clipped (<= 2 for gradient stepping).
	dmgI := image.Rect(100, 60, 240, 160)
	if md, n := diffRect(fullRef, got, dmgI, 0); n > 0 {
		t.Errorf("partial damage vs full frame: %d pixels differ (max %d) in %v", n, md, dmgI)
	}
	ref := paintDmg(false)
	if md, n, box := diffBox(ref, got, 2); n > 0 {
		t.Errorf("partial damage vs clipped uncached: %d pixels differ (max %d) in %v", n, md, box)
	}
	if gotN := filterEntries(p); gotN != n0 {
		t.Errorf("partial damage: created new cache entry (%d -> %d), want reuse", n0, gotN)
	}
	// Mutating the card invalidates the entry.
	p.doc.GetElementByID("card").SetAttribute("style", "position:absolute;left:20px;top:30px;width:200px;height:120px;background:#0a0;filter:saturate(1.8) brightness(0.9)")
	p.tr = Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, p.tr.Viewport())
	useFilterCache = false
	ref2 := paintWith(t, p, 400, 300, geom.Identity, full)
	useFilterCache = true
	got2 := paintWith(t, p, 400, 300, geom.Identity, full)
	if md, n, box := diffBox(ref2, got2, 0); n > 0 {
		t.Errorf("after mutation: %d pixels differ (max %d) in %v", n, md, box)
	}
	if filterEntries(p) != n0+1 {
		t.Errorf("after mutation: entries=%d, want %d", filterEntries(p), n0+1)
	}
}

type multiImgProvider struct {
	resource.Null
	imgs map[string]image.Image
}

func (m multiImgProvider) Image(_ *dom.Node, u string) (image.Image, bool) {
	for k, v := range m.imgs {
		if strings.HasSuffix(u, k) {
			return v, true
		}
	}
	return nil, false
}

// Filtered groups containing multiple still <img>s, CSS url() backgrounds,
// and static inline <svg> icons are cached and invalidated on change.
func TestFilterCacheStillImagesAndInlineSVG(t *testing.T) {
	defer func() { useFilterCache = true }()
	oldSVG := RenderSVG
	RenderSVG = func(c *gfx.Canvas, root *dom.Node, _ *style.Resolver, _ resource.Provider, dst geom.Rect) {
		col := gfx.Solid{R: 220, G: 40, B: 40, A: 255}
		if v, _ := root.GetAttribute("data-c"); v == "blue" {
			col = gfx.Solid{R: 40, G: 60, B: 230, A: 255}
		}
		c.FillRect(dst, col)
	}
	defer func() { RenderSVG = oldSVG }()

	imA, imB := pattern(48, 32), pattern(32, 32)
	prov := multiImgProvider{imgs: map[string]image.Image{"a.png": imA, "b.png": imB}}
	src := reset + `
<div id=g1 style="position:absolute;left:10px;top:10px;width:160px;height:100px;filter:brightness(0.85) saturate(1.4)">
  <img src="a.png" width=80 height=50><img src="b.png" width=50 height=50>
</div>
<div id=g2 style="position:absolute;left:190px;top:10px;width:120px;height:80px;background-image:url(a.png);filter:blur(4px)"></div>
<div id=g3 style="position:absolute;left:10px;top:130px;width:80px;height:80px;filter:drop-shadow(2px 3px 4px #000)">
  <svg id=ic width=60 height=60 data-c="red"></svg>
</div>`
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), prov, Viewport{W: 400, H: 300, DPR: 1})
	p := &page{t: t, doc: doc, tr: tr}
	paint := func(cached bool) *image.RGBA {
		useFilterCache = cached
		img := image.NewRGBA(image.Rect(0, 0, 400, 300))
		c := gfx.NewCanvas(img)
		c.SetMipCache(stillMips{true})
		r := geom.RectXYWH(0, 0, 400, 300)
		c.ClipRect(r)
		p.tr.Paint(c, r)
		return img
	}
	ref := paint(false)
	got1 := paint(true)
	if md, n, box := diffBox(ref, got1, 0); n > 0 {
		t.Fatalf("first cached paint differs: %d px (max %d) in %v", n, md, box)
	}
	n1 := filterEntries(p)
	if n1 != 3 {
		t.Fatalf("expected 3 cached filter groups (multi-img, url bg, inline svg), got %d", n1)
	}
	got2 := paint(true)
	if md, n, box := diffBox(ref, got2, 0); n > 0 {
		t.Fatalf("cache hit differs: %d px (max %d) in %v", n, md, box)
	}
	if filterEntries(p) != n1 {
		t.Fatalf("cache hit added entry: %d vs %d", filterEntries(p), n1)
	}
	// Mutating the inline SVG invalidates g3 only.
	doc.GetElementByID("ic").SetAttribute("data-c", "blue")
	p.tr = Layout(doc, style.NewResolver(doc), prov, Viewport{W: 400, H: 300, DPR: 1})
	ref3 := paint(false)
	got3 := paint(true)
	if md, n, box := diffBox(ref3, got3, 0); n > 0 {
		t.Fatalf("after svg mutation: %d px differ (max %d) in %v", n, md, box)
	}
	if filterEntries(p) != n1+1 {
		t.Fatalf("after svg mutation: entries=%d, want %d", filterEntries(p), n1+1)
	}
}

func diffRect(a, b *image.RGBA, r image.Rectangle, tol int) (md, n int) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ao, bo := a.PixOffset(x, y), b.PixOffset(x, y)
			bad := false
			for k := 0; k < 4; k++ {
				d := int(a.Pix[ao+k]) - int(b.Pix[bo+k])
				if d < 0 {
					d = -d
				}
				if d > md {
					md = d
				}
				if d > tol {
					bad = true
				}
			}
			if bad {
				n++
			}
		}
	}
	return md, n
}

func backdropEntries(p *page) (n int, last backdropKey) {
	c := paintCacheOf(p.tr.doc)
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if bk, ok := k.(backdropKey); ok {
			n++
			last = bk
		}
	}
	return n, last
}

// backdrop-filter clips filtering work to the canvas damage rect and
// caches results keyed by the input pixels and filter parameters.
func TestBackdropDamageClippingAndCache(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `<style>html{background:#fff}
#bg{position:absolute;left:0;top:0;width:400px;height:200px;
  background:repeating-linear-gradient(90deg,#e23 0 8px,#28e 8px 16px)}
#hdr{position:absolute;left:0;top:0;width:400px;height:120px;
  backdrop-filter:blur(10px) saturate(1.8);border-radius:12px;opacity:.9}
</style><div id=bg></div><div id=hdr></div>`
	p := layoutHTML(t, src, 400, 200)
	full := paintWith(t, p, 400, 200, geom.Identity, geom.Rect{})
	n1, _ := backdropEntries(p)
	if n1 != 1 {
		t.Fatalf("expected 1 cached backdrop entry, got %d", n1)
	}
	// Second full paint reuses the cached backdrop identically.
	full2 := paintWith(t, p, 400, 200, geom.Identity, geom.Rect{})
	if md, n, box := diffBox(full, full2, 0); n > 0 {
		t.Fatalf("cached backdrop differs: %d px (max %d) in %v", n, md, box)
	}
	if n2, _ := backdropEntries(p); n2 != n1 {
		t.Fatalf("second backdrop paint added entry (%d -> %d)", n1, n2)
	}
	// Partial damage clip inside the backdrop (as when the compositor or layer
	// paint applies a backdrop over fresh unblurred background pixels): output
	// inside dmg must match full frame identically, and the cached backdrop rect
	// must be clipped to dmg!
	dmg := image.Rect(80, 20, 140, 60)
	bgOnly := reset + `<style>html{background:#fff}
#bg{position:absolute;left:0;top:0;width:400px;height:200px;
  background:repeating-linear-gradient(90deg,#e23 0 8px,#28e 8px 16px)}
</style><div id=bg></div>`
	part := paintWith(t, layoutHTML(t, bgOnly, 400, 200), 400, 200, geom.Identity, geom.Rect{})
	c := gfx.NewCanvas(part)
	r := geom.Rect{Min: geom.Pt(float64(dmg.Min.X), float64(dmg.Min.Y)), Max: geom.Pt(float64(dmg.Max.X), float64(dmg.Max.Y))}
	c.ClipRect(r)
	p.tr.Paint(c, geom.RectXYWH(0, 0, 400, 200))
	if md, n := diffRect(full, part, dmg, 0); n > 0 {
		t.Errorf("damage-clipped backdrop differs from full paint: %d px (max %d) in %v", n, md, dmg)
	}
	// Verify a damage-clipped backdrop key was stored with outRel == dmg (not 400x120).
	pc := paintCacheOf(p.tr.doc)
	pc.mu.Lock()
	foundClipped := false
	for k := range pc.m {
		if bk, ok := k.(backdropKey); ok && bk.outRel == dmg {
			foundClipped = true
		}
	}
	pc.mu.Unlock()
	if !foundClipped {
		t.Errorf("expected backdrop cache entry clipped to %v", dmg)
	}
	// Changing content behind the backdrop invalidates automatically.
	p.doc.GetElementByID("bg").SetAttribute("style", "position:absolute;left:0;top:0;width:400px;height:200px;background:#0a0")
	p.tr = Layout(p.doc, style.NewResolver(p.doc), resource.Null{}, p.tr.Viewport())
	useFilterCache = false
	refChanged := paintWith(t, p, 400, 200, geom.Identity, geom.Rect{})
	useFilterCache = true
	gotChanged := paintWith(t, p, 400, 200, geom.Identity, geom.Rect{})
	if md, n, box := diffBox(refChanged, gotChanged, 0); n > 0 {
		t.Errorf("changed backdrop content: %d px differ (max %d) in %v", n, md, box)
	}
}

type mockPaintBudget struct {
	cap  int64
	used atomic.Int64
}

func (b *mockPaintBudget) ReservePaintBytes(n int64) bool {
	if b.used.Add(n) > b.cap {
		b.used.Add(-n)
		return false
	}
	return true
}

func (b *mockPaintBudget) ReleasePaintBytes(n int64) {
	b.used.Add(-n)
}

func TestPaintCacheEmbedderBudget(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `
<div style="position:absolute;left:0;top:0;width:200px;height:120px;background:#c33;filter:blur(6px)"></div>
<div style="position:absolute;left:0;top:140;width:200px;height:120px;background:#36c;filter:saturate(2)"></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	budget := &mockPaintBudget{cap: 1 << 20}
	BindPaintBudget(doc, budget)
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	p := &page{t: t, doc: doc, tr: tr}
	paintWith(t, p, 400, 300, geom.Identity, geom.RectXYWH(0, 0, 400, 300))
	used := budget.used.Load()
	if used <= 0 || used > budget.cap {
		t.Fatalf("budget used=%d, want (0, %d]", used, budget.cap)
	}
	freed := TrimPaintCache(doc, -1)
	if freed != used || budget.used.Load() != 0 {
		t.Fatalf("after trim: freed=%d want %d, remaining=%d", freed, used, budget.used.Load())
	}
}

func TestFilterNoOpNotCachedAndNonFiniteSafe(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `<div style="position:absolute;left:10px;top:10px;width:200px;height:120px;background:#c33;filter:brightness(1) contrast(1) saturate(1) blur(0px)"></div>`
	p := layoutHTML(t, src, 400, 300)
	full := geom.RectXYWH(0, 0, 400, 300)
	paintWith(t, p, 400, 300, geom.Identity, full)
	if n := filterEntries(p); n != 0 {
		t.Fatalf("no-op filter populated %d cache entries, want 0", n)
	}
	// Non-finite filter amounts must not panic or fuse into NaN matrices.
	bad := []css.FilterFunc{
		{Kind: css.FilterBrightness, Amount: 0.5},
		{Kind: css.FilterBrightness, Amount: math.Inf(1)},
		{Kind: css.FilterHueRotate, Amount: math.Inf(1)},
		{Kind: css.FilterDropShadow, Shadow: css.Shadow{OffsetX: math.NaN(), OffsetY: math.Inf(1), Blur: 4, Color: css.Color{A: 255}}},
	}
	stages := buildFilterStages(bad, geom.Identity)
	if len(stages) < 2 {
		t.Fatalf("expected non-finite stages not to be silently fused away, got %d", len(stages))
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	if out := runFilterStages(img, img.Rect, stages, filter.EdgeNone, false); out == nil {
		t.Fatal("runFilterStages returned nil on non-finite filter list")
	}
}

func TestFilterCachePaintExcludingNoPoison(t *testing.T) {
	defer func() { useFilterCache = true }()
	src := reset + `
<div id=box style="position:absolute;left:10px;top:10px;width:200px;height:120px;filter:saturate(1.6)">
  <div id=inner style="width:100px;height:100px;background:#e22"></div>
</div>`
	p := layoutHTML(t, src, 400, 300)
	inner := p.doc.GetElementByID("inner")
	full := geom.RectXYWH(0, 0, 400, 300)
	// PaintExcluding skips #inner; must neither store a poisoned entry nor hit the normal cache.
	exImg := image.NewRGBA(image.Rect(0, 0, 400, 300))
	p.tr.PaintExcluding(gfx.NewCanvas(exImg), full, map[*dom.Node]bool{inner: true})
	if n := filterEntries(p); n != 0 {
		t.Fatalf("PaintExcluding populated %d filter cache entries, want 0", n)
	}
	// Normal paint populates cache with #inner visible.
	norm := paintWith(t, p, 400, 300, geom.Identity, full)
	if filterEntries(p) != 1 {
		t.Fatalf("expected 1 cached filter entry after normal paint, got %d", filterEntries(p))
	}
	// PaintExcluding again must not hit the cached entry containing #inner.
	exImg2 := image.NewRGBA(image.Rect(0, 0, 400, 300))
	p.tr.PaintExcluding(gfx.NewCanvas(exImg2), full, map[*dom.Node]bool{inner: true})
	if md, n := diffRect(exImg, exImg2, image.Rect(10, 10, 110, 110), 0); n > 0 {
		t.Fatalf("PaintExcluding hit normal filter cache: %d pixels differ (max %d)", n, md)
	}
	if _, n := diffRect(norm, exImg2, image.Rect(10, 10, 110, 110), 0); n == 0 {
		t.Fatalf("expected PaintExcluding output to differ from normal paint")
	}
}

// Filtered layers containing background-attachment: fixed must not serve
// stale cached pixels when the viewport scrolls or resizes.
func TestFilterCacheFixedBackgroundScrollAndResize(t *testing.T) {
	defer func() { useFilterCache = true }()

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "saturate-self",
			src: reset + `<style>body{height:1000px}
#box{position:absolute;left:20px;top:120px;width:200px;height:120px;
  background-image:linear-gradient(180deg,#ff0000 50%,#0000ff 50%);
  background-attachment:fixed;filter:saturate(1.5)}</style><div id=box></div>`,
		},
		{
			name: "blur-self",
			src: reset + `<style>body{height:1000px}
#box{position:absolute;left:20px;top:120px;width:200px;height:120px;
  background-image:linear-gradient(180deg,#ff0000 50%,#0000ff 50%);
  background-attachment:fixed;filter:blur(4px)}</style><div id=box></div>`,
		},
		{
			name: "saturate-descendant-block-and-inline",
			src: reset + `<style>body{height:1000px}
#wrap{position:absolute;left:20px;top:120px;width:200px;height:120px;filter:saturate(1.5)}
#child{width:200px;height:60px;background-image:linear-gradient(180deg,#ff0000 50%,#0000ff 50%);background-attachment:fixed}
#inl{padding:12px 40px;background-image:linear-gradient(180deg,#00ff00 50%,#ffff00 50%);background-attachment:fixed}</style>
<div id=wrap><div id=child></div><span id=inl>text</span></div>`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := layoutHTML(t, tc.src, 400, 300)
			// Warm paint at scrollY=0.
			p.tr.SetScroll(nil, 0, 0)
			useFilterCache = true
			_ = paintWith(t, p, 400, 300, geom.Identity, geom.RectXYWH(0, 0, 400, 300))
			if got := filterEntries(p); got != 0 {
				t.Errorf("fixed-background filtered group cached %d entries, want 0", got)
			}
			// Scroll to scrollY=100 and compare cached vs uncached.
			p.tr.SetScroll(nil, 0, 100)
			m := geom.Translate(0, -100)
			dirty := geom.RectXYWH(0, 100, 400, 300)
			useFilterCache = false
			ref := paintWith(t, p, 400, 300, m, dirty)
			useFilterCache = true
			got := paintWith(t, p, 400, 300, m, dirty)
			if md, n, box := diffBox(ref, got, 0); n > 0 {
				t.Errorf("after scroll: %d pixels differ (max %d) in %v", n, md, box)
			}
		})
	}

	t.Run("viewport-resize", func(t *testing.T) {
		src := reset + `<div style="position:absolute;left:20px;top:20px;width:200px;height:120px;background-image:linear-gradient(180deg,#ff0000 50%,#0000ff 50%);background-attachment:fixed;filter:saturate(1.5)"></div>`
		doc := html.ParseString(src, html.ParseOptions{})
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
		p := &page{t: t, doc: doc, tr: tr}
		useFilterCache = true
		_ = paintWith(t, p, 400, 300, geom.Identity, geom.RectXYWH(0, 0, 400, 300))
		// Resize viewport to 400x100 on the same document (moving the 50% gradient stop from y=150 to y=50).
		p.tr = Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 100, DPR: 1})
		useFilterCache = false
		ref := paintWith(t, p, 400, 100, geom.Identity, geom.RectXYWH(0, 0, 400, 100))
		useFilterCache = true
		got := paintWith(t, p, 400, 100, geom.Identity, geom.RectXYWH(0, 0, 400, 100))
		if md, n, box := diffBox(ref, got, 0); n > 0 {
			t.Errorf("after resize: %d pixels differ (max %d) in %v", n, md, box)
		}
	})
}

func TestPaintCacheBudgetConcurrentRace(t *testing.T) {
	defer func() { useFilterCache = true }()
	oldDoc, oldProc := PaintCacheBudgets()
	defer SetPaintCacheBudgets(oldDoc, oldProc)

	src := reset + `<style>html{background:#fff}
#bg{position:absolute;left:0;top:0;width:240px;height:160px;background:linear-gradient(45deg,#c33,#36c)}
#hd{position:fixed;left:0;top:0;width:240px;height:80px;backdrop-filter:blur(6px)}
</style><div id=bg></div><div id=hd></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	budget := &mockPaintBudget{cap: 2 << 20}
	BindPaintBudget(doc, budget)
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 240, H: 160, DPR: 1})
	segs := tr.ViewportSegments(geom.Identity)
	var bd *Backdrop
	for _, s := range segs {
		if s.Backdrop != nil {
			bd = s.Backdrop
			break
		}
	}
	if bd == nil {
		t.Fatal("expected viewport backdrop")
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			img := image.NewRGBA(image.Rect(0, 0, 240, 160))
			for i := 0; i < 15; i++ {
				img.Pix[0] = uint8(id*17 + i)
				ApplyBackdrop(gfx.NewCanvas(img), bd)
				if i%3 == 0 {
					TrimPaintCache(doc, 64<<10)
				}
				if i%5 == 0 {
					SetPaintCacheBudgets(16<<20, 48<<20)
					_, _ = PaintCacheBudgets()
				}
			}
		}(g)
	}
	wg.Wait()
	UnbindPaintBudget(doc)
	if rem := budget.used.Load(); rem != 0 {
		t.Fatalf("residual budget after concurrent ops + unbind: %d", rem)
	}
}

// youtubeFilterPage reproduces m.youtube.com's CSS filter patterns:
// blurred saturated ambient thumbnail, translucent backdrop-filter header,
// drop-shadowed player control SVG icons, and brightness/contrast cards.
func youtubeFilterPage() string {
	var b strings.Builder
	b.WriteString(reset + `<style>
body{margin:0;background:#0f0f0f;color:#fff;font:14px sans-serif}
#ambient{position:absolute;left:0;top:0;width:390px;height:260px;overflow:hidden}
#ambient img{width:100%;height:100%;filter:blur(28px) saturate(1.6) brightness(0.75)}
#player{position:absolute;left:0;top:48px;width:390px;height:220px;background:#111}
#controls{position:absolute;left:10px;top:210px;width:370px;height:44px;display:flex;gap:12px}
.ico{width:36px;height:36px;filter:drop-shadow(0 1px 3px rgba(0,0,0,0.85))}
#hdr{position:fixed;left:0;top:0;width:390px;height:48px;background:rgba(15,15,15,0.65);backdrop-filter:blur(14px) saturate(1.8);z-index:10}
#prog{position:absolute;left:0;top:264px;width:120px;height:4px;background:#f00}
.feed{position:absolute;left:0;top:280px;width:390px}
.card{position:relative;margin:10px 12px;height:110px;border-radius:8px;background:#1e1e1e;filter:brightness(0.96) contrast(1.04)}
.thumb{position:absolute;left:8px;top:8px;width:160px;height:94px;border-radius:6px;filter:drop-shadow(0 2px 4px rgba(0,0,0,0.45))}
.noop{position:absolute;right:12px;top:12px;width:60px;height:24px;background:#333;filter:brightness(1) contrast(1) saturate(1) blur(0px)}
</style>
<div id=ambient><img src="thumb.png"></div>
<div id=player></div>
<div id=controls>`)
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&b, `<div class=ico><svg width=32 height=32></svg></div>`)
	}
	b.WriteString(`</div><div id=prog></div><div id=hdr>YouTube Mobile</div><div class=feed>`)
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&b, `<div class=card><img class=thumb src="thumb.png"><div class=noop></div></div>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// BenchmarkYouTubeFilterPage repaints a mobile YouTube-like page (390x844 @ DPR 2)
// with unchanged filtered content on every frame (full frame and progress-bar damage).
func BenchmarkYouTubeFilterPage(b *testing.B) {
	oldSVG := RenderSVG
	RenderSVG = func(c *gfx.Canvas, _ *dom.Node, _ *style.Resolver, _ resource.Provider, dst geom.Rect) {
		c.FillRect(dst, gfx.Solid{R: 255, G: 255, B: 255, A: 255})
	}
	defer func() { RenderSVG = oldSVG }()

	thumb := pattern(160, 90)
	prov := multiImgProvider{imgs: map[string]image.Image{"thumb.png": thumb}}
	src := youtubeFilterPage()
	doc := html.ParseString(src, html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), prov, Viewport{W: 390, H: 844, DPR: 2})
	full := geom.RectXYWH(0, 0, 390, 844)
	img := image.NewRGBA(image.Rect(0, 0, 780, 1688))

	for _, mode := range []struct {
		name  string
		cache bool
		dmg   bool
	}{
		{"uncached-full", false, false},
		{"cached-full", true, false},
		{"cached-damage", true, true},
	} {
		b.Run(mode.name, func(b *testing.B) {
			defer func() { useFilterCache = true }()
			useFilterCache = mode.cache
			// Warm cache once before measuring steady-state repaints.
			if mode.cache {
				c := gfx.NewCanvas(img)
				c.SetMipCache(stillMips{true})
				c.SetTransform(geom.Scale(2, 2))
				tr.Paint(c, full)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				c := gfx.NewCanvas(img)
				c.SetMipCache(stillMips{true})
				if mode.dmg {
					// Progress bar tick: small dirty region at top=260..272 CSS px (520..544 dev px).
					c.ClipRect(geom.RectXYWH(0, 520, 780, 24))
					c.SetTransform(geom.Scale(2, 2))
					tr.Paint(c, geom.RectXYWH(0, 260, 390, 12))
				} else {
					c.SetTransform(geom.Scale(2, 2))
					tr.Paint(c, full)
				}
			}
		})
	}
}
