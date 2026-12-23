package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

const shadowCacheSrc = reset + `<style>div{position:absolute;width:40px;height:24px;background:#fff}</style>
<div style="left:20px;top:20px;box-shadow:0 2px 6px rgba(0,0,0,.5)"></div>
<div style="left:90.3px;top:20.6px;border-radius:12px;box-shadow:3px 4px 0 2px red, -5px -6px 10px 4px blue"></div>
<div style="left:170px;top:20px;width:150px;height:90px;border-radius:8px;box-shadow:0 1px 2px rgba(5,5,6,.1),0 4px 24px 2px rgba(5,5,6,.16)"></div>
<div style="left:20px;top:110px;transform:rotate(30deg);box-shadow:8px 8px 12px #333"></div>
<div style="left:120px;top:110px;transform:scale(3,.4);border-radius:5px 10px;box-shadow:4px 10px 6px #a0a"></div>
<div style="left:250px;top:150px;border-radius:50%;box-shadow:-10px 5px 4px 3px orange"></div>
<div style="left:300px;top:200px;background:transparent;box-shadow:0 0 50px 20px rgba(0,0,255,.4)"></div>
<div style="left:10px;top:240px;width:380px;height:40px;box-shadow:0 0 40px -6px rgba(0,128,0,.7)"></div>`

// The cached masks paint the same pixels as the uncached path, on a miss
// and on a hit, for every device scale, scroll offset and partial clip.
func TestShadowCacheMatchesUncached(t *testing.T) {
	defer func() { useShadowCache = true }()
	comparePaint(t, shadowCacheSrc, func(on bool) { useShadowCache = on }, 0)
	// second round: every mask comes from the cache now
	comparePaint(t, shadowCacheSrc, func(on bool) { useShadowCache = on }, 0)
	p := layoutHTML(t, shadowCacheSrc, 400, 300)
	paintWith(t, p, 800, 600, geom.Identity, geom.RectXYWH(0, 0, 400, 300))
	if sc := paintCacheOf(p.tr.doc); sc.lru.Len() == 0 || sc.bytes > paintCacheBudget {
		t.Fatalf("cache holds %d masks, %d bytes", sc.lru.Len(), sc.bytes)
	}
}

// Painting in bands (tile cache: same shadow or filtered layer, different
// clips) and through the deferred parallel raster gives the uncached
// pixels, from the caches too (each band is painted twice). Shadows also
// match the full paint; filtered layers do not (a blur fades at the clip
// edge, cached or not).
func TestShadowCacheBandsAndDeferred(t *testing.T) {
	defer func() { useShadowCache, useFilterCache = true, true }()
	for si, src := range []string{shadowCacheSrc, filterCacheSrc} {
		p := layoutHTML(t, src, 400, 300)
		for _, sc := range []float64{1, 1.25, 2} {
			m := geom.Scale(sc, sc)
			full := paintWith(t, p, 800, 600, m, geom.RectXYWH(0, 0, 400, 300))
			for _, band := range []float64{37, 64, 256} {
				banded := func() *image.RGBA {
					img := image.NewRGBA(image.Rect(0, 0, 800, 600))
					for y := 0.0; y < 600; y += band {
						c := gfx.NewCanvas(img)
						c.BeginParallel(4)
						c.ClipRect(geom.RectXYWH(0, y, 800, band))
						c.SetTransform(m)
						p.tr.Paint(c, geom.RectXYWH(0, y/sc, 400, band/sc))
						c.Flush()
					}
					return img
				}
				useShadowCache, useFilterCache = false, false
				ref := banded()
				useShadowCache, useFilterCache = true, true
				if si == 0 {
					if md, n, box := diffBox(full, ref, 0); n > 0 {
						t.Errorf("scale %v, band %v: uncached bands differ from the full paint: %d pixels (max %d) in %v", sc, band, n, md, box)
					}
				}
				for round := 0; round < 2; round++ {
					if md, n, box := diffBox(ref, banded(), 0); n > 0 {
						t.Errorf("src %d, scale %v, band %v, round %d: %d pixels differ (max %d) in %v", si, sc, band, round, n, md, box)
					}
				}
			}
		}
	}
}

// A huge shadowed box seen through a small clip is blurred uncached the
// first time and cached on its second paint; both match the reference.
func TestShadowCacheMostlyClipped(t *testing.T) {
	defer func() { useShadowCache = true }()
	src := reset + `<div style="position:absolute;left:30px;top:30px;width:1200px;height:1500px;background:#fff;box-shadow:0 0 20px 4px #000"></div>`
	p := layoutHTML(t, src, 400, 300)
	m := geom.Translate(-10, -900)
	dirty := geom.RectXYWH(10, 900, 400, 300)
	useShadowCache = false
	ref := paintWith(t, p, 400, 300, m, dirty)
	useShadowCache = true
	sc := paintCacheOf(p.tr.doc)
	for i := 0; i < 2; i++ {
		got := paintWith(t, p, 400, 300, m, dirty)
		if md, n, box := diffBox(ref, got, 0); n > 0 {
			t.Errorf("paint %d: %d pixels differ (max %d) in %v", i, n, md, box)
		}
		if want := i; sc.lru.Len() != want {
			t.Errorf("after paint %d: %d cached masks, want %d", i, sc.lru.Len(), want)
		}
	}
}

func TestPaintCacheBudget(t *testing.T) {
	oldB := paintCacheBudget
	defer func() { paintCacheBudget = oldB }()
	paintCacheBudget = 10000
	var c paintCacheT
	mk := func(n int) *image.Alpha { return image.NewAlpha(image.Rect(0, 0, n, 1)) }
	for i := 0; i < 50; i++ {
		c.put(shadowKey{w: float64(i)}, mk(1000), 1000)
		if c.bytes > paintCacheBudget {
			t.Fatalf("cache holds %d bytes", c.bytes)
		}
		c.get(shadowKey{w: 0}) // keep the first one recent
	}
	if c.lru.Len() != paintCacheBudget/(1000+paintCacheEntryOverhead) || c.get(shadowKey{w: 0}) == nil || c.get(shadowKey{w: 49}) == nil || c.get(shadowKey{w: 40}) != nil {
		t.Fatalf("LRU state: %d entries", c.lru.Len())
	}
	c.put(shadowKey{w: -1}, mk(6000), 6000) // over half the budget: not cached
	if c.get(shadowKey{w: -1}) != nil || c.bytes > paintCacheBudget {
		t.Fatal("oversized entry cached")
	}
}

// BenchmarkShadowPanelPaint paints a 1030x740 panel with a large blurred
// shadow (gitlab's panels container), as each scroll frame does.
func BenchmarkShadowPanelPaint(b *testing.B) {
	src := reset + `<div style="position:absolute;left:220px;top:40px;width:1030px;height:740px;background:#fff;border-radius:8px;box-shadow:0 1px 2px rgba(5,5,6,.1),0 4px 24px 2px rgba(5,5,6,.16)"></div>`
	for _, mode := range []struct {
		name  string
		on    bool
		scale float64
	}{{"uncached", false, 1}, {"cached", true, 1}, {"uncached-dpr2", false, 2}, {"cached-dpr2", true, 2}} {
		b.Run(mode.name, func(b *testing.B) {
			defer func() { useShadowCache = true }()
			useShadowCache = mode.on
			p := layoutHTML(b, src, 1280, 800)
			img := image.NewRGBA(image.Rect(0, 0, int(1280*mode.scale), int(800*mode.scale)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				c := gfx.NewCanvas(img)
				c.SetTransform(geom.Scale(mode.scale, mode.scale))
				p.tr.Paint(c, geom.RectXYWH(0, 0, 1280, 800))
			}
		})
	}
}
