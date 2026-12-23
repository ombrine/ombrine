package engine

import (
	"runtime"
	"strings"
	"testing"

	"browser/gfx"
)

// A panic during parallel rasterization leaves a band partially painted:
// the band must not be cached as valid. The region is repainted directly,
// and the band painted again in the next frame (once).
func TestTileCacheReplayFailure(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs parallel rasterization")
	}
	oldPar, oldHook, oldPre := parallelRaster, replayFailed, prepaintOn
	parallelRaster, prepaintOn = true, false // (bands painted ahead would fail too)
	t.Cleanup(func() { parallelRaster, replayFailed, prepaintOn = oldPar, oldHook, oldPre })
	s := newServer(t, tilePages)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/plain")
	tp.do(func(d *Doc) {
		p := d.ds.p
		d.ds.scrollTo(0, 0)
		tileStep(t, d, "first frame", true)
		// from now on every parallel rasterization "fails" and leaves
		// garbage behind
		replayFailed = func(c *gfx.Canvas) bool {
			img := c.Image()
			for i := range img.Pix {
				img.Pix[i] = 0x7f
			}
			return true
		}
		p.tiles.reset()
		tileStep(t, d, "failed frame", true) // pixels compared with a direct paint
		b := p.tiles.bands[0]
		if b == nil {
			t.Fatal("no band 0")
		}
		if b.valid || !b.failed {
			t.Fatalf("band after a failed rasterization: valid=%v failed=%v", b.valid, b.failed)
		}
		st := p.tiles.stats
		tileStep(t, d, "retry", true)
		if p.tiles.stats.bandsPainted == st.bandsPainted {
			t.Error("failed band not painted again")
		}
		if !b.valid || b.failed {
			t.Errorf("band after a second failure: valid=%v failed=%v", b.valid, b.failed)
		}
		st = p.tiles.stats
		tileStep(t, d, "steady", true)
		if p.tiles.stats.bandsPainted != st.bandsPainted {
			t.Error("band repainted again after the retry")
		}
		// a mutation painting several regions at once (paintRegions)
		d.Document().GetElementByID("p0").SetAttribute("style", "color:red")
		d.Document().GetElementByID("p3").SetAttribute("style", "color:blue")
		tileStep(t, d, "regions", true)
	})
}

// The display items kept per band for partial repaints are bounded.
func TestTileCacheBandItemsBudget(t *testing.T) {
	page := `<style>body{margin:0}i{display:inline-block;width:1px;height:1px;background:#c00}</style><div style="line-height:0">` +
		strings.Repeat(`<i></i>`, 2*maxBandItems) + `</div>` + tileFiller(10, "")
	s := newServer(t, map[string]string{"/many": page})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/many")
	tp.do(func(d *Doc) {
		p := d.ds.p
		d.ds.scrollTo(0, 0)
		tileStep(t, d, "first frame", true)
		b := p.tiles.bands[0]
		if b == nil {
			t.Fatal("no band 0")
		}
		if _, its := d.ds.layoutTree().BandItemsFor(float64(tileBandDev)/p.dpr, []int{0}); len(its[0]) <= maxBandItems {
			t.Fatalf("test page has only %d items in band 0", len(its[0]))
		}
		if len(b.items) > maxBandItems {
			t.Errorf("band keeps %d items", len(b.items))
		}
		px := 0
		for _, b := range p.tiles.bands {
			px += len(b.img.Pix) + bandItemBytes(b.items)
		}
		if px != p.tiles.bytes {
			t.Errorf("tile cache accounts %d bytes, holds %d", p.tiles.bytes, px)
		}
		d.Document().GetElementByID("p0").SetAttribute("style", "color:red")
		tileStep(t, d, "mutation", true)
	})
}
