package engine

import (
	"image"
	"time"
	"weak"
)

// Trimming the tile cache of quiet pages.
//
// The band cache may hold up to tileBudget of pixels per page (bands
// prepainted far ahead, bands kept from earlier scrolling), and they used
// to stay resident for as long as the page lived. Hidden pages drop
// everything (SetVisible). A visible page that has painted no tiled
// frame for tileTrimQuiet keeps only the bands the compositor needs to
// start scrolling at once: the viewport's, prepaintBands behind it and
// prepaintIdleAhead ahead in the last scroll direction (the bands an idle
// page prepaints anyway), in every scrolling layer. The images kept for
// reuse go too, and the compositor's commit is republished without the
// dropped bands so that their pixels can be freed. Nothing visible
// changes: the next frame and the compositor still have every band of the
// viewport and around it; bands further away are painted again (and
// prepainted ahead) as the page scrolls back to them.

// tileTrimQuiet is how long a page paints no tiled frame before its band
// cache is trimmed (a variable for tests).
var tileTrimQuiet = 30 * time.Second

// tileTrim is the trimming state of a page's tile cache (kept across
// tileCache resets).
type tileTrim struct {
	last  time.Time // the last tiled frame
	timer bool      // a trim check is scheduled
	// scratchTimer: a check that frees the multi-band paint scratch
	// (tileCache.scratch) is scheduled
	scratchTimer bool
}

// scratchQuiet is how long a page paints no tiled frame before the
// multi-band paint scratch is freed: it is as large as the bands painted
// at once (the viewport and the prepainted bands: 10-20 MB at phone
// DPRs), used for a frame and otherwise idle (framemem.go). 0: only with
// the band trim (tileTrimQuiet); phones set it (mobilemem.go), where
// the memory matters more than allocating it again at the next paint.
var scratchQuiet time.Duration

// noteTiledFrame records a tiled frame and schedules a trim check (loop
// goroutine).
func (p *Page) noteTiledFrame() {
	tt := &p.tiles.trim
	tt.last = time.Now()
	if !tt.timer {
		tt.timer = true
		p.scheduleTrim(tileTrimQuiet)
	}
	if !tt.scratchTimer && scratchQuiet > 0 {
		tt.scratchTimer = true
		p.scheduleScratchTrim(scratchQuiet)
	}
}

func (p *Page) scheduleScratchTrim(d time.Duration) {
	wp := weak.Make(p)
	time.AfterFunc(d, func() {
		if p := wp.Value(); p != nil {
			p.post("rendering", p.trimScratch)
		}
	})
}

// trimScratch frees the multi-band paint scratch once no tiled frame was
// painted for scratchQuiet (loop goroutine).
func (p *Page) trimScratch() {
	tt := &p.tiles.trim
	if since := time.Since(tt.last); since < scratchQuiet {
		p.scheduleScratchTrim(scratchQuiet - since)
		return
	}
	tt.scratchTimer = false
	p.tiles.scratch = nil
	p.comp.dropIdleBuf() // idlecomp.go
}

func (p *Page) scheduleTrim(d time.Duration) {
	// (a weak reference: a pending check must not keep a closed page)
	wp := weak.Make(p)
	time.AfterFunc(d, func() {
		if p := wp.Value(); p != nil {
			p.post("rendering", p.trimTiles)
		}
	})
}

// trimTiles trims the band cache if no tiled frame was painted for
// tileTrimQuiet (loop goroutine).
func (p *Page) trimTiles() {
	tc := &p.tiles
	tt := &tc.trim
	if since := time.Since(tt.last); since < tileTrimQuiet {
		p.scheduleTrim(tileTrimQuiet - since)
		return
	}
	tt.timer = false
	if len(tc.bands) == 0 || p.devH <= 0 {
		return
	}
	first, last := tc.syDev/tileBandDev, (tc.syDev+p.devH-1)/tileBandDev
	lo, hi := first-prepaintBands, last+prepaintIdleAhead
	if tc.up {
		lo, hi = first-prepaintIdleAhead, last+prepaintBands
	}
	keep := func(i int) bool { return i >= lo && i <= hi }
	dropped := false
	for key, b := range tc.bands {
		if _, i := bandOf(key); !keep(i) {
			tc.bytes -= len(b.img.Pix) + bandItemBytes(b.items)
			delete(tc.bands, key)
			dropped = true
		}
	}
	tc.free, tc.retired, tc.scratch = nil, nil, nil
	// the idle prepaint does not refill what was just dropped (bands
	// within prepaintIdleAhead are kept)
	tc.moreSteps = maxPrepaintSteps
	tc.stats.trims++
	if !dropped {
		return
	}
	cp := &p.comp
	cp.mu.Lock()
	if c := cp.c; c != nil {
		nc := *c
		nc.bands, nc.stale = trimBands(c.bands, keep), trimBands(c.stale, keep)
		nc.layers = append([]compLayer(nil), c.layers...)
		for i := range nc.layers {
			if l := &nc.layers[i]; l.scroll {
				l.bands, l.stale = trimBands(l.bands, keep), trimBands(l.stale, keep)
			}
		}
		cp.gen++
		nc.gen = cp.gen
		cp.c = &nc
	}
	cp.mu.Unlock()
}

// trimBands returns the bands of m whose index keep accepts (a new map:
// commits are immutable).
func trimBands(m map[int]*image.RGBA, keep func(int) bool) map[int]*image.RGBA {
	if m == nil {
		return nil
	}
	out := make(map[int]*image.RGBA, len(m))
	for i, b := range m {
		if keep(i) {
			out[i] = b
		}
	}
	return out
}

// scheduleFrame asks for a rendering step after d (a weak reference: a
// closed page is not kept for it).
func (p *Page) scheduleFrame(d time.Duration) {
	wp := weak.Make(p)
	time.AfterFunc(d, func() {
		if p := wp.Value(); p != nil {
			p.post("rendering", func() { p.dirty = true })
		}
	})
}
