package engine

import (
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	"browser/internal/geom"
)

// skeletonPage animates placeholders forever (background-position
// shimmer, opacity pulse, a moving bar) between static content, like the
// amazon.fr product page's skeleton loaders.
func skeletonPage() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>
body{margin:0;font:14px sans-serif}
@keyframes sh{from{background-position:-200px 0}to{background-position:200px 0}}
@keyframes pu{from{opacity:.3}to{opacity:.9}}
@keyframes mv{from{transform:translateX(0)}to{transform:translateX(40px)}}
.ske{height:14px;margin:6px 8px;border-radius:4px;background:linear-gradient(90deg,#eee,#ccc,#eee);background-size:400px 100%;animation:sh .7s linear infinite}
.pu{animation:pu .5s ease-in-out infinite alternate;opacity:.5}
.mv{width:30px;height:8px;background:#c00;animation:mv .9s linear infinite;transform:translateX(1px)}
.card{margin:8px;padding:6px;border:1px solid #ccc;border-radius:6px;box-shadow:0 1px 3px rgba(0,0,0,.2)}
#hdr{position:sticky;top:0;background:#234;color:#fff;padding:6px}
</style><div id=hdr>header <span class=pu>loading</span></div>`)
	for i := 0; i < 14; i++ {
		fmt.Fprintf(&b, `<div class=card><b>Card %d</b> text that wraps around in a narrow viewport<div class=ske></div><div class="ske pu" style="width:%d%%"></div><div class=mv></div></div>`, i, 30+i*4)
	}
	return b.String()
}

// TestDamageAnimations renders frames of running CSS animations, tiled
// and painted directly with damage tracking, comparing each frame with a
// full paint of the same state.
func TestDamageAnimations(t *testing.T) {
	s := newServer(t, map[string]string{"/s": skeletonPage()})
	for _, direct := range []bool{false, true} {
		for _, dpr := range []float64{1, 2} {
			t.Run(fmt.Sprintf("direct=%v@%v", direct, dpr), func(t *testing.T) {
				tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
				forceDirectPaint = direct
				defer func() { forceDirectPaint = false }()
				tp.load(s.URL + "/s")
				for i := 0; i < 24 && !t.Failed(); i++ {
					if i == 12 {
						tp.do(func(d *Doc) { d.ds.scrollTo(0, 120) })
					}
					time.Sleep(25 * time.Millisecond)
					tp.do(func(d *Doc) { tileStep(t, d, fmt.Sprintf("frame %d", i), false) })
				}
				var st tileStats
				tp.do(func(d *Doc) { st = d.ds.p.tiles.stats })
				t.Logf("tiled %d, direct %d, damaged %d, regions %d, region pixels %d", st.frames, st.direct, st.damaged, st.regionsPainted, st.regionPixels)
				if direct && st.damaged == 0 {
					t.Error("no frame repainted only what changed")
				}
			})
		}
	}
}

// TestAnimatedBackgroundGIF: an animated image used as a CSS background
// repaints the boxes using it (not the whole viewport, nor the tile
// cache), offscreen animations ask for no frames, and every frame matches
// a full paint, tiled and painted directly.
func TestAnimatedBackgroundGIF(t *testing.T) {
	g := testGIF(t, []color.RGBA{red, green, blue}, 2, 0)
	page := `<!DOCTYPE html><body style="margin:0;font:14px sans-serif">
<div id=bg style="width:120px;height:40px;background:url(/a.gif) 3px 2px;border:2px solid #333"></div>
<p>text <span style="background:url(/a.gif) repeat-x;padding:4px">inline</span> more text</p>
<img src="/a.gif" style="width:30px;height:30px">
<div style="height:3000px"></div>
<div id=off style="width:60px;height:60px;background:url(/b.gif)"></div>
<img src="/b.gif"></body>`
	s := animServer(t, map[string][]byte{"/a.gif": g, "/b.gif": testGIF(t, []color.RGBA{blue, red}, 2, 0)}, page)
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%v", direct), func(t *testing.T) {
			tp := newTestPage(t, false)
			forceDirectPaint = direct
			defer func() { forceDirectPaint = false }()
			tp.load(s.URL + "/")
			tp.waitFor("animations", func(d *Doc) bool { return len(d.ds.anims) == 2 })
			var resets int
			for i := 0; i < 16 && !t.Failed(); i++ {
				time.Sleep(15 * time.Millisecond)
				tp.do(func(d *Doc) {
					ds := d.ds
					ds.advanceAnimations(time.Now())
					if ds.animFull {
						t.Errorf("frame %d: full repaint requested", i)
					}
					bands := ds.p.tiles.bands
					tileStep(t, d, fmt.Sprintf("frame %d", i), false)
					if !direct && bands != nil && fmt.Sprintf("%p", bands) != fmt.Sprintf("%p", ds.p.tiles.bands) {
						resets++
					}
				})
			}
			if resets > 0 {
				t.Errorf("the tile cache was dropped %d times", resets)
			}
			// the offscreen animation alone asks for no frame
			tp.do(func(d *Doc) {
				ds := d.ds
				ds.animRect, ds.animPending, ds.animFull = geom.Rect{}, false, false
				for _, e := range ds.anims {
					if strings.HasSuffix(e.url, "/b.gif") {
						ds.markAnimDirty(e)
					}
				}
				if ds.animPending || ds.animFull || len(ds.animOff) == 0 {
					t.Errorf("offscreen animation: pending %v full %v off %d", ds.animPending, ds.animFull, len(ds.animOff))
				}
				// scrolled into view, the stale tiles are repainted
				ds.scrollTo(0, 2900)
				tileStep(t, d, "scrolled to the offscreen animation", false)
			})
		})
	}
}
