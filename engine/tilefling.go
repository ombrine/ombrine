package engine

import (
	"math"
	"time"

	"browser/layout"
)

// Raster priorities during a fling.
//
// The compositor scrolls on its own goroutine (compositor.go), and a
// touch fling moves it by up to tens of thousands of device pixels per
// second, while the bands it shows are rasterized on the event loop, in
// rendering steps. A normal tiled frame paints every band visible at the
// loop's offset before anything else, and presents the frame: during a
// fast fling the compositor is several viewports further by the time
// that is done (the frame is replaced by a compositor frame anyway, see
// Page.present), and the next step again starts with the bands at an
// offset already left behind. On a phone the screen then stays mostly
// unrasterized for the whole fling, and for the length of a full
// viewport paint after it.
//
// As Chromium prioritises tiles by where the viewport is going (its
// skewport: the viewport extrapolated by the scroll velocity) and keeps
// a low-resolution tiling to show while the high-resolution one cannot
// keep up, a rendering step taken while the compositor moves faster
// than flingMinSpeed is a raster step for the compositor instead of a
// frame of its own (flingPlan):
//
//   - first, low bands (lowres.go: a sixteenth of the pixels) along the
//     way the scroll is going, up to flingLowAhead seconds ahead of the
//     compositor's offset, skipping what full bands cover;
//   - then the full bands visible from the compositor's offset to where
//     it will be once the step is done (its offset plus its velocity
//     times the measured duration of such steps), the leading edge
//     first, at most what flingBudget allows at the measured cost of a
//     band;
//   - the bands are committed (Page.commitCompositor), and the
//     compositor presents the frame (the loop presents none): bands not
//     painted yet show as stale or low bands, or the page background.
//
// Once the compositor slows down below flingMinSpeed, rendering steps
// are normal frames again, which paint what is still missing at the
// offset where the fling ends.

// flingRaster enables fling raster steps (a variable for tests).
var flingRaster = true

const (
	// flingMinSpeed: compositor scrolls faster than this (device px/s)
	// get fling raster steps
	flingMinSpeed = 1500.0
	// flingBudget: the full band painting a fling step aims for
	flingBudget = 40 * time.Millisecond
	// flingMaxBands bounds the full bands of a fling step
	flingMaxBands = 24
	// flingLowAhead: how far ahead (seconds at the current velocity)
	// low bands are painted, at most flingMaxLow per step
	flingLowAhead = 0.6
	flingMaxLow   = 3
)

// flingCosts are measured costs of fling steps (seconds, smoothed).
type flingCosts struct {
	band float64 // painting one full band
	low  float64 // painting one low band
	step float64 // a whole fling step's painting
}

// note smooths sample s (seconds) into *v.
func flingNote(v *float64, s float64) {
	if !(s >= 0) || s > 5 {
		return
	}
	if *v == 0 {
		*v = s
		return
	}
	*v = 0.7**v + 0.3*s
}

// flingStep describes the work of a fling raster step.
type flingStep struct {
	ycomp float64 // compositor offset (device px) when planned
	yp    float64 // predicted compositor offset when the step is done
	v     float64 // compositor velocity (device px/s)
	full  []int   // full bands to paint, by priority
	low   []int   // low bands to paint, by priority
}

// flingPlan decides whether this tiled frame of ds is a fling raster
// step and what it paints; h is the viewport height (device px) and
// docDev the document height (device px).
func (p *Page) flingPlan(ds *docState, tree *layout.Tree, h, docDev int, now time.Time) (fs flingStep, ok bool) {
	if !flingRaster || !prepaintOn || !p.threadedScroll() || ds.parent != nil || h <= 0 {
		return fs, false
	}
	cp := &p.comp
	v := cp.scrollVelocity(now)
	if math.Abs(v) < flingMinSpeed || !cp.touchActive(now) {
		return fs, false
	}
	cp.mu.Lock()
	c := cp.c
	usable := c != nil && c.noFast == "" && c.ds == ds && cp.drag == nil && (cp.pendDS == nil || cp.pendDS == ds)
	var y float64
	if usable {
		y = (c.sy + cp.infl + cp.pend) * c.dpr
	}
	cp.mu.Unlock()
	if !usable || math.IsNaN(y) {
		return fs, false
	}
	tc := &p.tiles
	maxDev := float64(max(0, docDev-h))
	clampY := func(y float64) float64 { return math.Max(0, math.Min(y, maxDev)) }
	fs.ycomp, fs.v = clampY(y), v
	est := tc.fling.step
	if est == 0 {
		est = 0.05
	}
	est = math.Max(frameInterval.Seconds(), math.Min(est, 0.25))
	fs.yp = clampY(y + v*est)

	// low bands ahead, from the leading edge of the viewport on
	if lowFill && tc.lowWidth() > 0 {
		up := v < 0
		saved := tc.up
		tc.up = up
		lo, hi := tc.lowWindow(int(fs.ycomp), h, docDev)
		tc.up = saved
		for j := range tc.low {
			if j < lo || j > hi {
				delete(tc.low, j)
			}
		}
		lead := fs.ycomp + float64(h) // leading edge, scrolling down
		far := lead + v*flingLowAhead
		if up {
			lead = fs.ycomp
			far = lead + v*flingLowAhead
		}
		j0, j1 := int(lead)/lowBandDev, int(math.Max(0, far))/lowBandDev
		step := 1
		if up {
			step = -1
		}
		nLow := flingMaxLow
		if tc.fling.low > 0 {
			nLow = max(1, min(flingMaxLow, int(flingBudget.Seconds()/2/tc.fling.low)))
		}
		for j := j0; len(fs.low) < nLow && j >= lo && j <= hi; j += step {
			if (j-j1)*step > 0 {
				break
			}
			if tc.low[j] == nil && !tc.lowCovered(j, docDev) {
				fs.low = append(fs.low, j)
			}
		}
	}

	// full bands visible from the compositor's offset to the predicted
	// one, leading edge first
	first := int(math.Min(fs.ycomp, fs.yp)) / tileBandDev
	last := (int(math.Max(fs.ycomp, fs.yp)) + h - 1) / tileBandDev
	nFull := 2
	if tc.fling.band > 0 {
		nFull = int(flingBudget.Seconds() / tc.fling.band)
	}
	nFull = max(1, min(nFull, flingMaxBands, last-first+1))
	for k := 0; k <= last-first && len(fs.full) < nFull; k++ {
		i := last - k
		if v < 0 {
			i = first + k
		}
		if !tc.verified(i, tree, ds.elemScrollGen) {
			fs.full = append(fs.full, i)
		}
	}
	return fs, true
}

// lowCovered reports whether the full bands of the first scrolling
// layer under low band j are all rasterized (current or stale: the
// compositor shows those before a low band).
func (tc *tileCache) lowCovered(j, docDev int) bool {
	for i := j * lowScale; i < (j+1)*lowScale; i++ {
		if i*tileBandDev >= docDev {
			break
		}
		if b := tc.bands[bandKey(0, i)]; b == nil || !b.valid || b.failed {
			return false
		}
	}
	return true
}

// requestFrame makes the compositor present a frame at its offset (a
// fling raster step presents none of its own).
func (cp *compositor) requestFrame() {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.c == nil || cp.c.noFast != "" {
		return
	}
	cp.want = true
	cp.startLocked()
	select {
	case cp.wake <- struct{}{}:
	default:
	}
}

// flingFinish paints the bands of fling step fs (their hashes are up to
// date), keeps the bands around the loop's visible bands first..last
// and the compositor's way, and commits them for the compositor, which
// presents the frame (end of paintTiled).
func (p *Page) flingFinish(ds *docState, tree *layout.Tree, fs flingStep, scrollOnly bool, first, last, h, nAhead int, start time.Time) {
	tc := &p.tiles
	for _, j := range fs.low {
		t := time.Now()
		tc.paintLow(ds, tree, j)
		flingNote(&tc.fling.low, time.Since(t).Seconds())
	}
	if len(fs.full) > 0 {
		t := time.Now()
		tc.ensureAll(ds, tree, 0, -1, fs.full)
		flingNote(&tc.fling.band, time.Since(t).Seconds()/float64(len(fs.full)))
	}
	for sl := 0; sl < max(tc.nScroll, 1); sl++ {
		for _, i := range fs.full {
			if b := tc.bands[bandKey(sl, i)]; b != nil {
				b.used = tc.clock
			}
		}
	}
	pf, pl := int(fs.yp)/tileBandDev, (int(fs.yp)+h-1)/tileBandDev
	ef, el := min(first, pf)-prepaintBands, max(last, pl)+prepaintBands
	if fs.v < 0 {
		ef = min(first, pf) - nAhead
	} else {
		el = max(last, pl) + nAhead
	}
	tc.evict(ef, el)
	tc.stats.frames++
	tc.stats.flingSteps++
	p.noteTiledFrame()
	p.direct.valid = false // (the frame buffer was not painted)
	p.vpc.invalidate()
	p.commitCompositor(ds, tree, scrollOnly)
	if scrollOnly && p.comp.shownCompleteAtCurrent(ds) {
		tc.skipPresent = true
	} else {
		tc.noPresent = true
	}
	if c := p.comp.current(); c == nil || c.noFast != "" {
		// the compositor cannot show it: a normal frame next
		p.scrolled = true
	}
	flingNote(&tc.fling.step, time.Since(start).Seconds())
}

// shownCompleteAtCurrent reports whether the compositor has already
// presented a complete frame (no missing, low-res, or stale rows) for ds
// at the compositor's current offset.
func (cp *compositor) shownCompleteAtCurrent(ds *docState) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	if c == nil || c.noFast != "" || c.ds != ds || !cp.compShown || !cp.compComplete || cp.compDS != ds {
		return false
	}
	return cp.compY == c.sy+cp.infl+cp.pend
}

// current returns the commit (nil: none).
func (cp *compositor) current() *compCommit {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.c
}

// canvasColor returns the colour of the document's canvas background
// (RGBA, opaque): the root element's background colour, else the
// body's (CSS background propagation), over white. The compositor fills
// rows it has no band for with it, as Chromium shows unrasterized tiles
// in the page's background colour.
func (ds *docState) canvasColor() [4]uint8 {
	white := [4]uint8{0xff, 0xff, 0xff, 0xff}
	if ds == nil || ds.doc == nil || ds.res == nil {
		return white
	}
	root := ds.doc.DocumentElement()
	if root == nil {
		return white
	}
	cs := ds.res.Style(root)
	if (cs == nil || cs.BackgroundColor.A == 0) && root.LocalName == "html" {
		if body := ds.doc.Body(); body != nil {
			cs = ds.res.Style(body)
		}
	}
	if cs == nil || cs.BackgroundColor.A == 0 {
		return white
	}
	b := cs.BackgroundColor
	over := func(c uint8) uint8 { return uint8((int(c)*int(b.A) + 255*(255-int(b.A)) + 127) / 255) }
	return [4]uint8{over(b.R), over(b.G), over(b.B), 0xff}
}

// softDecline reports whether the compositor declines scrolls only
// until the loop's next tiled frame: no commit (dropped by a scroll the
// loop made), or one whose viewport layer was animating while the page
// was not scrolled (a scroll makes the next commit capture it).
func (cp *compositor) softDecline() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.c == nil || cp.c.noFast == "viewport layer animating"
}

// rasterized reports whether band i holds pixels in every scrolling
// layer (current, stale or dirty: what the compositor can show).
func (tc *tileCache) rasterized(i int) bool {
	for sl := 0; sl < max(tc.nScroll, 1); sl++ {
		b := tc.bands[bandKey(sl, i)]
		if b == nil || !b.valid || b.failed {
			return false
		}
	}
	return true
}

// touchActive reports whether the compositor scrolled for touch input
// lately (fling raster steps are for touch flings: wheel scrolls move a
// notch at a time and keep their loop frames).
func (cp *compositor) touchActive(now time.Time) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return !cp.touchAt.IsZero() && now.Sub(cp.touchAt) < velIdle
}
