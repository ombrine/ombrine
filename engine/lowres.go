package engine

import (
	"image"

	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Low-resolution fill.
//
// The compositor can only show bands the loop rasterized: a fling past
// the bands prepainted ahead, while the loop runs a long script, used to
// show white (or stale bands, when there were some). As Chromium keeps a
// low-resolution tiling of a larger area, an idle page also rasterizes
// the scrolling content at a quarter of the device resolution in low
// bands (lowScale×tileBandDev device rows each, a sixteenth of the
// pixels), outward from the viewport, once the full-resolution prepaint
// is done, up to lowBudget bytes. The compositor shows a low band,
// scaled up, wherever it has neither a current nor a stale band (counted
// as stale frames). Low bands are not verified against later trees:
// they are repainted (an idle step at a time) when the tree changed, and
// are only ever shown in place of white.

const (
	lowScale   = 4                      // device pixels per low-band pixel, per axis
	lowBandDev = lowScale * tileBandDev // device rows of the document a low band covers
)

// lowBudget bounds the low band pixels of a page (bytes; a variable for
// tests).
var lowBudget = 16 << 20

// lowFill enables low bands (a variable for tests).
var lowFill = true

type lowBand struct {
	img  *image.RGBA // (0,0)-(ceil(w/lowScale), tileBandDev); immutable once painted
	tree *layout.Tree
}

// lowWidth is the width of the cache's low bands.
func (tc *tileCache) lowWidth() int { return (tc.w + lowScale - 1) / lowScale }

// lowWindow returns the low bands kept around the viewport (device rows
// syDev to syDev+h) for a document of lastDev device rows: as many as
// lowBudget allows, mostly ahead in the scroll direction.
func (tc *tileCache) lowWindow(syDev, h, lastDev int) (lo, hi int) {
	n := lowBudget / max(1, 4*tc.lowWidth()*tileBandDev)
	if n <= 0 {
		return 0, -1
	}
	first, last := syDev/lowBandDev, (syDev+h-1)/lowBandDev
	behind := n / 4
	ahead := n - behind - (last - first + 1)
	if tc.up {
		behind, ahead = ahead, behind
	}
	lo, hi = max(0, first-behind), min(lastDev/lowBandDev, last+max(0, ahead))
	return lo, hi
}

// nextLow returns the low band to paint next (nearest the viewport, ahead
// first), or -1; it drops low bands outside the window.
func (tc *tileCache) nextLow(tree *layout.Tree, syDev, h, lastDev int) int {
	lo, hi := tc.lowWindow(syDev, h, lastDev)
	for j := range tc.low {
		if j < lo || j > hi {
			delete(tc.low, j)
		}
	}
	first, last := syDev/lowBandDev, (syDev+h-1)/lowBandDev
	need := func(j int) bool {
		b := tc.low[j]
		return j >= lo && j <= hi && (b == nil || b.tree != tree)
	}
	for j := first; j <= last; j++ {
		if need(j) {
			return j
		}
	}
	for d := 1; d <= hi-lo+1; d++ {
		a, b := last+d, first-d
		if tc.up {
			a, b = first-d, last+d
		}
		if need(a) {
			return a
		}
		if need(b) {
			return b
		}
	}
	return -1
}

// paintLow paints low band j of the scrolling layers.
func (tc *tileCache) paintLow(ds *docState, tree *layout.Tree, j int) {
	lw := tc.lowWidth()
	img := image.NewRGBA(image.Rect(0, 0, lw, tileBandDev))
	fillWhite(img)
	dpr := tc.dpr
	c := gfx.NewCanvas(img)
	c.SetMipCache(ds.mipCache())
	c.SetTransform(geom.Matrix{A: dpr / lowScale, D: dpr / lowScale, E: -float64(tc.sxDev) / lowScale, F: -float64(j * tileBandDev)})
	top, bot := float64(j*lowBandDev)/dpr, float64((j+1)*lowBandDev)/dpr
	left, right := float64(tc.sxDev)/dpr, float64(tc.sxDev+tc.w)/dpr
	dirty := geom.Rect{Min: geom.Pt(left, top-layout.BandMargin), Max: geom.Pt(right, bot+layout.BandMargin)}
	c.BeginParallel(rasterWorkers())
	c.Save()
	if tc.nScroll > 1 {
		// (the scrolling layers in order: an approximation where a
		// viewport layer lies between them, shown only instead of white)
		for _, l := range tc.plan {
			if !l.Viewport {
				tree.PaintLayerTo(c, dirty, l, true)
			}
		}
	} else {
		tree.PaintScrollLayer(c, dirty)
	}
	c.Restore()
	c.Flush()
	if replayFailed(c) {
		return
	}
	if tc.low == nil {
		tc.low = map[int]*lowBand{}
	}
	tc.low[j] = &lowBand{img: img, tree: tree}
	tc.stats.lowPainted++
}

// composeLow paints the device rows [row, row+n) of a frame at device
// row sy from low band b (scaled up, nearest pixel) into dst. Rows from
// the same low band row are scaled once and copied.
func composeLow(dst *image.RGBA, b *image.RGBA, j, sy, row, n int) {
	w := dst.Rect.Dx()
	prev, prevLY := -1, -1
	for k := 0; k < n; k++ {
		ly := (sy + row + k - j*lowBandDev) / lowScale
		if ly < 0 || ly >= b.Rect.Dy() {
			continue
		}
		d := dst.Pix[(row+k)*dst.Stride : (row+k)*dst.Stride+4*w]
		if ly == prevLY && prev >= 0 {
			copy(d, dst.Pix[prev*dst.Stride:prev*dst.Stride+4*w])
			continue
		}
		src := b.Pix[ly*b.Stride:]
		x := 0
		for ; x < w; x++ {
			o := 4 * (x / lowScale)
			if o+4 > len(src) || o+4 > b.Stride {
				break
			}
			copy(d[4*x:4*x+4], src[o:o+4])
		}
		if x < w {
			prev, prevLY = -1, -1 // (a short source row: not reused)
			continue
		}
		prev, prevLY = row+k, ly
	}
}
