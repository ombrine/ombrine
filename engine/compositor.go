package engine

import (
	"bytes"
	"fmt"
	"image"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

// Threaded (compositor-side) scrolling of the top-level root scroller.
//
// The event loop (the "main thread") may be busy for a long time: parser
// and XHR insertions restyling a large document, timers forcing style and
// layout, long scripts. As in Chromium, a wheel or scrollbar scroll of the
// root scroller does not wait for it: SendInput (on the caller's
// goroutine, the ui goroutine in the browser) moves the compositor's
// scroll offset at once and a compositor goroutine composites the bands
// the tile cache already rasterized (tiles.go) at the new offset and
// presents the frame (OnFrame). The loop learns about the scroll on its
// next turn (syncCompositorScroll, before every task, timer pass and
// rendering step): it applies the delta to the document, which queues the
// scroll event, and its next rendering step runs IntersectionObserver,
// lazy loading and rasterizes the newly exposed bands. The wheel event
// itself is dispatched to the page afterwards, non-cancelable (Chromium's
// non-blocking wheel events), as a coalesced input task.
//
// Commit. After every tiled frame the loop publishes what the compositor
// needs (compCommit): the band images (immutable from then on: the tile
// cache copies a shared band before repainting it), the viewport layer
// (position:fixed content) painted into a transparent image, a model of
// the viewport scrollbar (repainted by the compositor at each offset: see
// compBar), the scroll range, and the regions where a wheel event must go
// through the loop. Any frame the loop paints without the tile cache, a
// scroll the loop makes itself (script, a wheel it handles), a resize,
// zoom or navigation drops the commit; the next tiled frame makes a new
// one.
//
// What still goes through the loop (as in Chromium, observable behaviour
// matched):
//   - wheel events over a region with a non-passive wheel or mousewheel
//     listener on the target chain (listeners on window, document, root
//     and body are passive by default; an explicit passive:false there
//     sends every wheel event to the loop): the page may cancel them;
//   - wheel events over nested scroll containers and frames (the loop
//     picks the scroller and applies scroll chaining and
//     overscroll-behavior), horizontal deltas, Ctrl+wheel (zoom);
//   - offsets where viewport-sticky content would move relative to the
//     viewport (the commit carries the range of offsets around its own
//     where every such box stays put: stickyRange), engine overlays
//     (text field caret, IME, select popups), fractional device offsets;
//   - everything while discrete input (clicks, keys) is still queued, so
//     that it is hit-tested at the offset it was aimed at.
//
// Smooth scrolling. As in Chromium, a mouse wheel notch the compositor
// scrolls can be animated (scrollAnim: Chromium's ease-in-out curve and
// inverse-delta duration, about 200 ms for a notch; notches arriving
// during the animation retarget it, keeping its speed). It is controlled
// by the Smooth scrolling preference (off by default in a profile;
// Page.SetSmoothScroll), ORed with Config.NoSmoothScroll and
// prefers-reduced-motion. The compositor goroutine presents a frame per
// frame interval at the animated offset (whole device pixels) and the
// loop takes each step like any compositor scroll. Small (touchpad)
// deltas are not animated. Wheel scrolls the loop makes itself are not
// animated yet.
//
// The engine has no scroll snapping, scroll-driven animations or
// scroll anchoring yet; when those land, the commit must decline (or
// model them) like the sticky range. Keyboard scrolling
// stays on the loop, as in Chromium (keydown must be dispatched, and
// may be canceled, before the scroll).
//
// Missing bands (scrolled past what the loop rasterized) are shown as
// white checkerboard until the loop paints them; the tile cache
// pre-rasterizes bands around the viewport (prepaintBands) to make that
// rare.
//
// Presentation. Every frame, from the loop (deliver) or the compositor,
// is presented under compositor.mu, so OnFrame calls never overlap and
// the offsets shown never go back: a loop frame is replaced by a
// compositor frame of the same commit when the compositor has scrolled
// further meanwhile.

// compositor is the page's compositor-side scrolling state.
type compositor struct {
	p  *Page
	mu sync.Mutex

	c   *compCommit // nil: no fast path
	gen uint64      // bumped by every commit and invalidation
	// using: the commit the compositor goroutine is compositing (its
	// band images are read outside mu); see releasedLocked
	using *compCommit

	// pend: root scroll (CSS px, vertical) applied by the compositor and
	// not yet taken by the loop; infl: taken by the loop, not yet in a
	// commit. The compositor shows c.sy + infl + pend. endDS is set when
	// a compositor scroll finishes (scrollend event).
	pend, infl float64
	pendDS     *docState // document pend belongs to
	endDS      *docState // document whose compositor scroll finished
	has        atomic.Bool

	drag *compDrag // viewport scrollbar thumb drag handled here

	// latch: until then, wheel events continue a scroll sequence whose
	// first (blocking) event the page did not cancel, in latchDS: they
	// are not cancelable and scroll here (ackedWheel)
	latch   time.Time
	latchDS *docState

	// anim: the running smooth scroll of wheel scrolls (scrollAnim);
	// smoothReduced (MediaPrefs.ReducedMotion) and smoothPrefOff
	// (Smooth scrolling preference off) are ORed with Config.NoSmoothScroll
	// into noSmooth (under mu).
	anim          scrollAnim
	smoothReduced bool
	smoothPrefOff bool
	noSmooth      atomic.Bool
	// lastSY: the offset shown by the last dropped commit (without pend),
	// where a smooth scroll that loses its commit continues from
	lastSY struct {
		ds *docState
		y  float64
	}

	// compositor goroutine
	started bool
	wake    chan struct{}
	buf     *image.RGBA // compositor frame buffer
	want    bool        // a frame at the current offset is wanted

	// presentation (guarded by mu)
	prev *image.RGBA // last presented frame (dirty rectangles)
	// prevLoop: prev is the loop's frame buffer as last delivered (a
	// partial repaint since then changed it only inside Page.frameDmg)
	prevLoop bool
	prevSeq  uint64 // Page.paintSeq of that frame
	// readDirty: the part of prev changed since the last Page.ReadFrame
	readDirty image.Rectangle

	stats compStats
	lat   wheelLat
	// touchAt: the last touch scroll (touchScroll), which counts as
	// scrolling like a wheel event (wheelActive)
	touchAt time.Time
	// lastDecline: why scrollWheelLocked last declined (statistics)
	lastDecline string
	// compShown: prev is a compositor frame of compDS at offset compY
	// (compComplete: zero missing/low/stale rows; compGen: commit gen)
	compShown    bool
	compComplete bool
	compGen      uint64
	compDS       *docState // identity only
	compY        float64
	// vel: velocity of the compositor's own scrolls (device px/s,
	// positive downwards, smoothed), for the raster priorities of a
	// fling (tiles.go flingPlan); velAcc: device px moved since velAt;
	// movedAt: the last move
	vel            float64
	velAcc         float64
	velAt, movedAt time.Time
	// compAnims drives eligible CSS transform animations on the compositor
	// goroutine while the event loop is blocked in long tasks (companim.go).
	compAnims     *compAnimState
	compAnimsGen  uint64    // prevGen that compAnims was captured for
	compAnimArmed bool      // compositor.run()'s timer is armed for compAnims
	prevGen       uint64    // bumped whenever prev is replaced by loop or scroll
	hidden        bool      // page hidden (SetVisible); stops compositor animations immediately
	lastLoopAt    time.Time // last main-loop frame presentation (present)
	lastAnimAt    time.Time // last compositor animation frame presentation
}

// noteMoveLocked records a compositor scroll by d device px (cp.mu
// held): the velocity is measured over steps of at least velStep.
func (cp *compositor) noteMoveLocked(d float64, now time.Time) {
	const velStep = 12 * time.Millisecond
	if math.IsNaN(d) || math.IsInf(d, 0) {
		return
	}
	if cp.movedAt.IsZero() || now.Sub(cp.movedAt) > velIdle {
		// a new scroll: no velocity until a step was measured
		cp.vel, cp.velAcc, cp.velAt = 0, 0, now
	}
	cp.movedAt = now
	cp.velAcc += d
	if dt := now.Sub(cp.velAt); dt >= velStep {
		v := cp.velAcc / dt.Seconds()
		if cp.vel == 0 || (v > 0) != (cp.vel > 0) {
			cp.vel = v
		} else {
			cp.vel = 0.5*cp.vel + 0.5*v
		}
		cp.velAcc, cp.velAt = 0, now
	}
}

// velIdle: a compositor scroll this long after the previous one starts
// a new movement (its velocity is not the old one's).
const velIdle = 100 * time.Millisecond

// scrollVelocity returns the velocity of the compositor's current
// scroll (device px/s, positive downwards; 0 when it is not moving).
func (cp *compositor) scrollVelocity(now time.Time) float64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.movedAt.IsZero() || now.Sub(cp.movedAt) > velIdle {
		return 0
	}
	return cp.vel
}

// compStats are counters for tests and benchmarks.
type compStats struct {
	fast     int            // wheel events scrolled by the compositor
	acked    int            // blocking wheel events scrolled here after the loop dispatched them, and the rest of their scroll sequences
	declined map[string]int // reasons the fast path was not taken
	frames   int            // frames presented by the compositor goroutine
	checker  int            // compositor frames with missing bands
	stale    int            // compositor frames showing stale bands
	replaced int            // loop frames replaced by a compositor frame
	// loop frames presented by comparing only their damage (Page.frameDmg)
	partialPresents int
	drags           int            // scrollbar drag moves handled here
	animated        int            // wheel scrolls animated (smooth scrolling)
	animFrames      int            // compositor frames of smooth scroll animations
	commits         map[string]int // commits by reason the fast path is declined ("" usable)
	touchDeclined   map[string]int // touch scrolls left to the loop, by reason (touch.go)
	drops           int            // commits dropped (invalidate)
	swaps           int            // compositor frames presented without a diff (scrolled)
	loopScrolls     int            // root scrolls made by the loop (mainScrolled)
	// device rows composed by compositor frames, and those of them
	// shown without a current band: missing (background fill), from
	// low bands, from stale bands
	rows, missRows, lowRows, staleRows int64
	// blank: viewport-seconds of missing area on screen (each presented
	// frame's missing fraction times how long it stayed up), and the
	// longest time the screen kept missing area
	blank        float64
	blankLongest time.Duration
	shownFrac    float64   // missing fraction of the frame on screen
	shownAt      time.Time // when it was presented
	blankSince   time.Time // since when missing area has been on screen (zero: none)
}

// noteShown records a presented frame whose missing (unrasterized)
// area is frac of the viewport (cp.mu held).
func (s *compStats) noteShown(frac float64, now time.Time) {
	if !s.shownAt.IsZero() && s.shownFrac > 0 {
		s.blank += s.shownFrac * now.Sub(s.shownAt).Seconds()
	}
	switch {
	case frac > 0 && s.blankSince.IsZero():
		s.blankSince = now
	case frac <= 0 && !s.blankSince.IsZero():
		s.blankLongest = max(s.blankLongest, now.Sub(s.blankSince))
		s.blankSince = time.Time{}
	}
	s.shownFrac, s.shownAt = frac, now
}

func (s *compStats) decline(why string) {
	if s.declined == nil {
		s.declined = map[string]int{}
	}
	s.declined[why]++
}

// wheelLat measures wheel input to presented frame: the time from a
// wheel event reaching SendInput to the first frame presented (by the
// loop or the compositor) at another root scroll offset (cp.mu held).
// Events still unanswered after wheelLatLost (scrolled at the end of
// the document, canceled) are dropped. Samples are grouped in bursts
// (events less than a second apart) for ScrollStats.
type wheelLat struct {
	pend   []time.Time
	shown  float64
	shownD *docState
	last   time.Time
	bursts []WheelBurst
	cur    []float64 // ms, current burst
	loop   int       // current burst: answered by loop frames
}

const wheelLatLost = 5 * time.Second

func (l *wheelLat) wheel(now time.Time) {
	for len(l.pend) > 0 && now.Sub(l.pend[0]) > wheelLatLost {
		l.pend = l.pend[1:]
	}
	if !l.last.IsZero() && now.Sub(l.last) > time.Second && len(l.pend) == 0 {
		l.flush()
	}
	l.last = now
	if len(l.pend) < 256 {
		l.pend = append(l.pend, now)
	}
}

// presented notes a frame presented at root offset y of ds.
func (l *wheelLat) presented(ds *docState, y float64, loop bool) {
	if ds == l.shownD && y == l.shown {
		return
	}
	l.shownD, l.shown = ds, y
	if len(l.pend) == 0 {
		return
	}
	now := time.Now()
	for _, t := range l.pend {
		if len(l.cur) < 4096 {
			l.cur = append(l.cur, float64(now.Sub(t))/float64(time.Millisecond))
			if loop {
				l.loop++
			}
		}
	}
	l.pend = l.pend[:0]
}

func (l *wheelLat) flush() {
	if len(l.cur) > 0 && len(l.bursts) < 64 {
		v := slices.Clone(l.cur)
		slices.Sort(v)
		q := func(f float64) float64 { return v[min(len(v)-1, int(f*float64(len(v))))] }
		l.bursts = append(l.bursts, WheelBurst{N: len(v), Loop: l.loop, P50: q(0.5), P95: q(0.95), Max: v[len(v)-1]})
	}
	l.cur, l.loop = l.cur[:0], 0
}

// WheelBurst summarises the wheel-to-presented-frame latency (ms) of a
// burst of wheel events: N answered events, Loop of them by frames the
// event loop painted.
type WheelBurst struct {
	N, Loop       int
	P50, P95, Max float64
}

// noteWheel records the arrival of a wheel event (SendInput).
func (cp *compositor) noteWheel() {
	cp.mu.Lock()
	cp.lat.wheel(time.Now())
	cp.mu.Unlock()
}

// compCommit is what the loop publishes for the compositor. Everything
// in it is immutable once published.
type compCommit struct {
	ds     *docState // identity only: never dereferenced off the loop
	gen    uint64
	w, h   int
	dpr    float64
	sx, sy float64 // committed viewport scroll offset (CSS px)
	maxY   float64 // largest root scroll offset
	vw, vh float64 // viewport size (CSS px)
	bands  map[int]*image.RGBA
	// stale: bands rasterized for an earlier layout tree or element
	// scroll state and not verified against this one (they hold what the
	// document looked like a few frames ago: shown instead of white
	// where bands has none, while the loop is too busy to paint)
	stale map[int]*image.RGBA
	// low: low-resolution bands (lowres.go), shown scaled up where there
	// is neither a current nor a stale band
	low map[int]*image.RGBA
	// bg: the page's background colour (RGBA, opaque), where there is
	// no band at all (tilefling.go canvasColor)
	bg   [4]uint8
	vl   *image.RGBA // viewport layer pixels (premultiplied), nil if empty
	vlAt image.Point // device position of vl in the frame
	// segs: the rest of the viewport layer when it has backdrop-filter
	// groups (layout/vpbackdrop.go): each applies its backdrop over the
	// frame composited so far, then its pixels are composited
	segs []compSeg
	// layers: with more than one scrolling layer (layers in paint order,
	// complayers.go), the layers above the first, composited in order
	// over its bands (vl and segs are then unused)
	layers  []compLayer
	bar     compBar
	regions []compRegion
	// lo, hi: the root offsets (CSS px) the commit's viewport layer is
	// valid for (viewport-sticky content stays put, or moves per sticky)
	lo, hi float64
	sticky vlSticky
	noFast string // non-empty: why the fast path is declined
	// blocking: a non-passive wheel listener on the window, document,
	// root or body: every wheel event is dispatched by the loop first,
	// which hands the scroll back here once it is not canceled
	// (ackedWheel)
	blocking bool
	// vlayers: active hardware video layers at committed offset c.sy
	vlayers []compVideoLayer
}

// compSeg is a viewport layer segment starting at a backdrop-filter
// group.
type compSeg struct {
	bd  *layout.Backdrop
	img *image.RGBA // nil if empty
	at  image.Point
}

// compRegion is a rectangle where wheel events go through the loop, in
// document coordinates (CSS px) or, for fixed content, viewport
// coordinates.
type compRegion struct {
	r        geom.Rect
	viewport bool
	// listener: the region of a non-passive wheel listener's subtree
	// (nothing to decline once the loop dispatched the event)
	listener bool
}

// compDrag is a viewport scrollbar thumb drag handled by the compositor.
type compDrag struct {
	ds                        *docState
	startPtr, startScr, ratio float64
	moved                     bool
}

// threadedScroll reports whether compositor-side scrolling is enabled.
func (p *Page) threadedScroll() bool { return !p.cfg.NoThreadedScroll && !p.cfg.NoTileCache }

// releasedLocked reports whether the compositor can no longer read band
// images published in commits of generation gen or older (cp.mu held):
// neither the current commit nor the one being composited is that old.
func (cp *compositor) releasedLocked(gen uint64) bool {
	return (cp.c == nil || cp.c.gen > gen) && (cp.using == nil || cp.using.gen > gen)
}

// invalidate drops the commit (loop goroutine): the next tiled frame
// makes a new one.
func (cp *compositor) invalidate() {
	cp.mu.Lock()
	if c := cp.c; c != nil {
		if cp.anim.on { // (only a running animation needs it: no stale document kept)
			cp.lastSY.ds, cp.lastSY.y = c.ds, c.sy+cp.infl
		}
		cp.c = nil
		cp.gen++
		cp.stats.drops++
	}
	cp.compShown, cp.compComplete, cp.compGen, cp.compDS = false, false, 0, nil
	wake := cp.compAnims != nil && cp.started
	cp.compAnims, cp.compAnimsGen = nil, 0
	d := cp.drag
	cp.drag = nil
	cp.mu.Unlock()
	if wake {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
	cp.handOver(d)
}

// handOver gives a scrollbar drag the compositor can no longer handle to
// the loop's own scrollbar dragging (loop goroutine): the following
// moves and the release go to the loop.
func (cp *compositor) handOver(d *compDrag) {
	if d == nil || cp.p.cur == nil || (d.ds != nil && d.ds != cp.p.cur) {
		return
	}
	cp.p.cur.in.drag = &scrollDrag{vertical: true, startPos: d.startPtr, startScr: d.startScr, ratio: d.ratio, moved: d.moved}
}

// ---------------------------------------------------------------------------
// Input (SendInput's goroutine, p.inputMu held)

// wheel scrolls the root scroller by e if the compositor can; it reports
// whether it did (then the wheel event must be dispatched to the page
// non-cancelable, by the caller).
func (cp *compositor) wheel(e platform.WheelEvent) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	switch {
	case c == nil:
		cp.stats.decline("no commit")
		return false
	case c.noFast != "":
		cp.stats.decline(c.noFast)
		return false
	case cp.drag != nil:
		cp.stats.decline("drag")
		return false
	}
	if c.ds == cp.latchDS && time.Now().Before(cp.latch) {
		// the rest of a scroll sequence the page let through: not
		// cancelable, so listeners no longer hold it
		if cp.scrollWheelLocked(c, e, true, false) {
			cp.latch = time.Now().Add(wheelLatch)
			return true
		}
		return false
	}
	if c.blocking {
		cp.stats.decline("blocking listener")
		return false
	}
	return cp.scrollWheelLocked(c, e, false, false)
}

// wheelLatch is how long after a wheel event the next one continues its
// scroll sequence (Chromium's mouse wheel latching transaction for
// wheels without phase information): only the first event of a sequence
// is dispatched blocking; once the page did not cancel it, the rest are
// dispatched non-cancelable while the compositor scrolls.
const wheelLatch = 500 * time.Millisecond

// ackedWheel is the compositor half of a blocking wheel event: the loop
// dispatched it at the top-level document and the page did not cancel
// it. As in Chromium, where the main thread acknowledges the event and
// the compositor scrolls, the scroll is presented at once from the
// commit's bands instead of waiting for the loop's next rendering step
// (which runs the page's animation frame callbacks first: a busy rAF
// page made each notch cost two frames). Listener regions no longer
// matter; nested scrollers, frames and the other declines still leave
// the scroll to the loop. It reports whether it scrolled (loop
// goroutine; ds must be p.cur with its compositor scroll synced).
func (cp *compositor) ackedWheel(ds *docState, e platform.WheelEvent) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	if c == nil || c.noFast != "" || cp.drag != nil || c.ds != ds || cp.pend != 0 || c.sy+cp.infl != ds.scrollY || c.sx != ds.scrollX {
		return false
	}
	if !cp.scrollWheelLocked(c, e, true, false) {
		return false
	}
	cp.latch, cp.latchDS = time.Now().Add(wheelLatch), ds
	return true
}

// scrollWheelLocked scrolls the root by wheel event e if the commit c
// can show it; acked: the loop already dispatched e (listener regions
// are ignored); fromTouch: touch scroll steps (interrupt a running
// wheel animation at the current offset rather than adding to its
// target). cp.mu is held.
func (cp *compositor) scrollWheelLocked(c *compCommit, e platform.WheelEvent, acked, fromTouch bool) bool {
	decline := func(why string) bool {
		if !acked { // (an acked event was counted when it was declined first)
			cp.stats.decline(why)
		}
		cp.lastDecline = why
		return false
	}
	dx, dy := e.DX, e.DY
	switch e.DeltaMode {
	case platform.DeltaLine:
		dx, dy = dx*lineScroll, dy*lineScroll
	case platform.DeltaPage:
		dx, dy = dx*c.vw, dy*c.vh
	}
	if dx != 0 || math.IsNaN(dy) || math.IsInf(dy, 0) {
		return decline("horizontal")
	}
	cur := c.sy + cp.infl + cp.pend
	vx, vy := float64(e.X)/c.dpr, float64(e.Y)/c.dpr
	if c.inRegion(vx, vy, c.sx+vx, cur+vy, acked) {
		return decline("region")
	}
	smooth := !fromTouch && cp.smoothLocked(dy)
	animOn := cp.anim.on && cp.anim.ds == c.ds
	base := cur
	if animOn && !fromTouch {
		// Any wheel event arriving during a running wheel smooth scroll
		// adds to its target so the remaining distance is never lost.
		base = cp.anim.to
	}
	ny := math.Max(0, math.Min(base+dy, c.maxY))
	if d := ny * c.dpr; d != math.Trunc(d) {
		// a page at a fractional offset (scrollTo with fractions, zoom):
		// the wheel lands on the nearest device pixel instead (at most
		// half a device pixel off the exact delta)
		if d = math.Round(d); d > c.maxY*c.dpr {
			d = math.Floor(c.maxY * c.dpr)
		}
		// (within the tolerance of wholeDev: the frame is painted at d)
		if ny = d / c.dpr; math.Abs(ny*c.dpr-d) > 1e-6 {
			return decline("fractional")
		}
	}
	if ny < c.lo || ny > c.hi {
		return decline("sticky range")
	}
	if acked {
		cp.stats.acked++
	} else {
		cp.stats.fast++
	}
	if smooth {
		if ny != base {
			cp.animateLocked(c, cur, ny)
		}
		return true
	}
	if animOn {
		cp.anim = scrollAnim{}
	}
	if ny != cur {
		cp.scrollLocked(c, ny-cur)
	} else if animOn {
		cp.endDS = c.ds
		cp.has.Store(true)
		cp.wakeLoop()
	}
	return true
}

// smoothMinDelta is the smallest wheel delta (CSS px) that is animated:
// mouse wheel notches (48 px on X11 and Wayland, 40 px a line) are,
// touchpad streams of small deltas are not (Chromium animates only
// non-precise wheel deltas).
const smoothMinDelta = 40

// smoothLocked reports whether a wheel scroll by dy is animated.
func (cp *compositor) smoothLocked(dy float64) bool {
	return !cp.p.cfg.NoSmoothScroll && !cp.noSmooth.Load() && math.Abs(dy) >= smoothMinDelta
}

func (cp *compositor) initSmooth(cfgNoSmooth, reducedMotion, prefOff bool) {
	cp.mu.Lock()
	cp.smoothReduced = reducedMotion
	cp.smoothPrefOff = prefOff
	cp.noSmooth.Store(cfgNoSmooth || reducedMotion || prefOff)
	cp.mu.Unlock()
}

func (cp *compositor) setReducedMotion(on bool) {
	cp.mu.Lock()
	wake := false
	if on && !cp.smoothReduced && cp.compAnims != nil {
		cp.compAnims, cp.compAnimsGen = nil, 0
		wake = cp.started
	}
	cp.smoothReduced = on
	cp.noSmooth.Store(cp.p.cfg.NoSmoothScroll || cp.smoothReduced || cp.smoothPrefOff)
	cp.mu.Unlock()
	if wake {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
}

func (cp *compositor) setSmoothScroll(on bool) {
	cp.mu.Lock()
	cp.smoothPrefOff = !on
	cp.noSmooth.Store(cp.p.cfg.NoSmoothScroll || cp.smoothReduced || cp.smoothPrefOff)
	cp.mu.Unlock()
}

// SetSmoothScroll turns compositor smooth wheel scrolling on or off for
// the page (the Smooth scrolling setting). Config.NoSmoothScroll and
// MediaPrefs.ReducedMotion still disable animation while set. It does
// not alter prefers-reduced-motion or CSS/JS scroll-behavior.
// Goroutine-safe.
func (p *Page) SetSmoothScroll(on bool) {
	p.comp.setSmoothScroll(on)
}

// SmoothScroll reports whether compositor smooth wheel scrolling is
// currently active on the page (combining the preference,
// MediaPrefs.ReducedMotion and Config.NoSmoothScroll).
func (d *Doc) SmoothScroll() bool {
	return d.ds != nil && !d.ds.p.comp.noSmooth.Load()
}

// scrollAnim is a smooth scroll of the root scroller from shown offset
// from to to (CSS px), started at start. slope is the curve's initial
// slope (normalized: 0 for a scroll starting at rest), so that a
// retargeted animation keeps its speed.
type scrollAnim struct {
	on       bool
	ds       *docState
	from, to float64
	start    time.Time
	dur      time.Duration
	slope    float64
}

// Chromium's ScrollOffsetAnimationCurve for wheel scrolls (inverse-delta
// duration): 12 frames (60 Hz) up to 120 px, falling to 6 frames at
// 480 px and beyond.
func smoothDuration(delta float64) time.Duration {
	const rampStart, rampEnd, minFrames, maxFrames = 120.0, 480.0, 6.0, 12.0
	slope := (minFrames - maxFrames) / (rampEnd - rampStart)
	f := math.Max(minFrames, math.Min(maxFrames, maxFrames+(math.Abs(delta)-rampStart)*slope))
	return time.Duration(f / 60 * float64(time.Second))
}

// at returns the animated offset at time now and whether the animation
// has ended.
func (a *scrollAnim) at(now time.Time) (float64, bool) {
	t := float64(now.Sub(a.start)) / float64(a.dur)
	if !(t < 1) || a.dur <= 0 {
		return a.to, true
	}
	t = math.Max(0, t)
	var f float64
	if a.slope == 0 {
		f = cubicBezier(0.42, 0, 0.58, 1, t) // ease-in-out
	} else {
		// Hermite curve: initial slope a.slope, ends at rest
		f = (t*t*t-2*t*t+t)*a.slope + (-2*t*t*t + 3*t*t)
	}
	return a.from + (a.to-a.from)*f, false
}

// velocity is the animation's speed (CSS px/s) at now.
func (a *scrollAnim) velocity(now time.Time) float64 {
	const h = 4 * time.Millisecond
	y0, _ := a.at(now.Add(-h))
	y1, _ := a.at(now)
	return (y1 - y0) / h.Seconds()
}

// cubicBezier evaluates the CSS cubic-bezier(x1, y1, x2, y2) timing
// function at t (0..1).
func cubicBezier(x1, y1, x2, y2, t float64) float64 {
	bez := func(p1, p2, s float64) float64 {
		return 3*(1-s)*(1-s)*s*p1 + 3*(1-s)*s*s*p2 + s*s*s
	}
	lo, hi := 0.0, 1.0
	for i := 0; i < 40; i++ { // x is monotonic in s for 0 <= x1, x2 <= 1
		m := (lo + hi) / 2
		if bez(x1, x2, m) < t {
			lo = m
		} else {
			hi = m
		}
	}
	return bez(y1, y2, (lo+hi)/2)
}

// animateLocked starts (or retargets) the smooth scroll to shown offset
// to from the current shown offset cur. cp.mu is held.
func (cp *compositor) animateLocked(c *compCommit, cur, to float64) {
	now := time.Now()
	a := &cp.anim
	slope := 0.0
	if a.on && a.ds == c.ds && to != cur {
		// keep the current speed: the new curve's initial slope
		slope = a.velocity(now) * smoothDuration(to-cur).Seconds() / (to - cur)
		slope = math.Max(0, math.Min(slope, 3))
	}
	*a = scrollAnim{on: true, ds: c.ds, from: cur, to: to, start: now, dur: smoothDuration(to - cur), slope: slope}
	cp.endDS = nil
	cp.stats.animated++
	cp.compAnims, cp.compAnimsGen = nil, 0
	cp.want = true
	cp.startLocked()
	select {
	case cp.wake <- struct{}{}:
	default:
	}
}

// stepAnimLocked moves the compositor offset to the animation's offset
// now (whole device pixels) and reports how long until the next
// animation frame (0: the animation is over). Without a usable commit
// the rest of the scroll is left to the loop at once. cp.mu is held.
func (cp *compositor) stepAnimLocked(now time.Time) time.Duration {
	a := &cp.anim
	if !a.on {
		return 0
	}
	c := cp.c
	if c == nil || c.noFast != "" || c.ds != a.ds {
		// the commit is gone (the loop painted without the tile cache,
		// a resize, ...): the rest of the scroll jumps, applied by the
		// loop. The shown offset is the last commit's: what the loop
		// takes plus what it has not taken yet.
		if c != nil && c.ds == a.ds && (cp.pendDS == nil || cp.pendDS == a.ds) {
			if shown := c.sy + cp.infl + cp.pend; a.to != shown {
				cp.pend += a.to - shown
				cp.pendDS = a.ds
			}
			cp.endDS = a.ds
			cp.has.Store(true)
			cp.wakeLoop()
		} else if c == nil && cp.lastSY.ds == a.ds && (cp.pendDS == nil || cp.pendDS == a.ds) {
			if shown := cp.lastSY.y + cp.pend; a.to != shown {
				cp.pend += a.to - shown
				cp.pendDS = a.ds
			}
			cp.endDS = a.ds
			cp.has.Store(true)
			cp.wakeLoop()
		}
		*a = scrollAnim{}
		cp.lastSY.ds = nil
		return 0
	}
	cp.lastSY.ds = nil
	y, done := a.at(now)
	y = math.Round(y*c.dpr) / c.dpr
	y = math.Max(0, math.Min(y, c.maxY))
	if cur := c.sy + cp.infl + cp.pend; y != cur {
		cp.noteMoveLocked((y-cur)*c.dpr, now)
		cp.pend += y - cur
		cp.pendDS = c.ds
		cp.has.Store(true)
		cp.want = true
		cp.wakeLoop() // (scroll events, script: the loop takes each step)
	}
	if done {
		cp.endDS = c.ds
		cp.has.Store(true)
		cp.wakeLoop()
		*a = scrollAnim{}
		return 0
	}
	return frameInterval
}

// wakeLoop makes the event loop take the compositor's scroll
// (syncCompositorScroll) on its next turn.
func (cp *compositor) wakeLoop() {
	select {
	case cp.p.wake <- struct{}{}:
	default:
	}
}

// takeWheelAnimTarget atomically returns the viewport Y offset a
// loop-side wheel scroll should add to: if a compositor wheel smooth
// scroll is running for ds, its target (cancelling the animation and
// clearing any un-synced intermediate pend/endDS); otherwise, curY plus
// any un-synced pend that arrived since the last syncCompositorScroll.
// consumed reports whether compositor animation or pending scroll state
// was taken over.
func (cp *compositor) takeWheelAnimTarget(ds *docState, curY float64) (baseY float64, consumed bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.anim.on && cp.anim.ds == ds {
		baseY = cp.anim.to
		cp.anim = scrollAnim{}
		cp.lastSY.ds = nil
		if cp.pendDS == ds {
			cp.pend = 0
			cp.pendDS = nil
		}
		if cp.endDS == ds {
			cp.endDS = nil
		}
		cp.has.Store(cp.pendDS != nil || cp.endDS != nil)
		return baseY, true
	}
	if cp.pendDS == ds && cp.pend != 0 {
		baseY = curY + cp.pend
		cp.infl += cp.pend
		cp.pend = 0
		cp.pendDS = nil
		if cp.endDS == ds {
			cp.endDS = nil
		}
		cp.has.Store(cp.endDS != nil)
		return baseY, true
	}
	return curY, false
}

// cancelAnim stops a smooth scroll where it is (the loop scrolled the
// viewport itself: script scrolls cancel user scroll animations).
func (cp *compositor) cancelAnim() {
	cp.mu.Lock()
	cp.anim = scrollAnim{}
	cp.lastSY.ds = nil
	cp.mu.Unlock()
}

// animating reports whether a smooth scroll is running (idle detection).
func (cp *compositor) animating() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.anim.on
}

// scrollLocked moves the compositor offset by d (CSS px, already
// clamped) and asks for a frame. cp.mu is held.
func (cp *compositor) scrollLocked(c *compCommit, d float64) {
	cp.noteMoveLocked(d*c.dpr, time.Now())
	cp.pend += d
	cp.pendDS = c.ds
	if cp.drag == nil {
		cp.endDS = c.ds
	}
	cp.has.Store(true)
	cp.compAnims, cp.compAnimsGen = nil, 0
	cp.want = true
	cp.startLocked()
	select {
	case cp.wake <- struct{}{}:
	default:
	}
}

// mouse handles mouse events of a viewport scrollbar drag (press on the
// thumb or track, moves while dragging, release). It reports whether it
// consumed e (the loop never sees it: the loop's own scrollbar handling
// dispatches no page events for these either).
func (cp *compositor) mouse(e platform.MouseEvent) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	if d := cp.drag; d != nil {
		switch e.Kind {
		case platform.MouseMove:
			if c == nil {
				moved, ds := d.moved, d.ds
				cp.drag = nil
				cp.wakeCompAnimLocked()
				if moved && ds != nil {
					cp.endDS = ds
					cp.has.Store(true)
					cp.wakeLoop()
				}
				return true // the drag ends with the commit; swallow the move
			}
			v := d.startScr + (float64(e.Y)/c.dpr-d.startPtr)*d.ratio
			ny := math.Max(0, math.Min(v, c.maxY))
			ny = math.Round(ny*c.dpr) / c.dpr // whole device pixels: the bands stay usable
			if ny < c.lo || ny > c.hi {
				// sticky content would move: the loop drags from here
				// (queued before this move)
				cp.drag = nil
				cp.wakeCompAnimLocked()
				cp.p.post("user-interaction", func() { cp.handOver(d) })
				return false
			}
			if cur := c.sy + cp.infl + cp.pend; ny != cur {
				d.moved = true
				cp.scrollLocked(c, ny-cur)
				cp.stats.drags++
			}
			return true
		case platform.MouseUp:
			moved, ds := d.moved, d.ds
			cp.drag = nil
			cp.wakeCompAnimLocked()
			if moved && ds != nil {
				cp.endDS = ds
				cp.has.Store(true)
				cp.wakeLoop()
			}
			return true
		}
		return false
	}
	if e.Kind != platform.MouseDown || e.Button != platform.ButtonLeft || c == nil || c.noFast != "" || !c.bar.show {
		return false
	}
	vx, vy := float64(e.X)/c.dpr, float64(e.Y)/c.dpr
	if vx < c.vw-scrollbarHitW || vx > c.vw || vy < 0 || vy > c.vh {
		return false
	}
	// as docState.startScrollbarDrag and barPress for the viewport's
	// vertical bar
	cur := c.sy + cp.infl + cp.pend
	track, total := c.vh, c.maxY+c.vh
	if total <= track+0.5 {
		return false
	}
	th := math.Max(20, track*track/total)
	tpos := (track - th) * cur / (total - track)
	if vy >= tpos && vy <= tpos+th {
		cp.anim = scrollAnim{}
		cp.lastSY.ds = nil
		cp.drag = &compDrag{ds: c.ds, startPtr: vy, startScr: cur, ratio: (total - track) / math.Max(1, track-th)}
		return true
	}
	page := track * 0.875
	ny := cur + page
	if vy < tpos {
		ny = cur - page
	}
	ny = math.Max(0, math.Min(ny, c.maxY))
	if d := ny * c.dpr; d != math.Trunc(d) || ny < c.lo || ny > c.hi {
		return false
	}
	cp.anim = scrollAnim{}
	cp.lastSY.ds = nil
	if ny != cur {
		cp.scrollLocked(c, ny-cur)
		cp.wakeLoop()
	}
	return true
}

// dragging reports whether a compositor scrollbar drag is active.
func (cp *compositor) dragging() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.drag != nil
}

// inRegion reports whether a wheel event at viewport (vx, vy), document
// (docX, docY) must go through the loop; skipListeners ignores the
// regions of blocking listeners (the loop dispatched the event).
func (c *compCommit) inRegion(vx, vy, docX, docY float64, skipListeners bool) bool {
	for i := range c.regions {
		r := &c.regions[i]
		if skipListeners && r.listener {
			continue
		}
		x, y := docX, docY
		if r.viewport {
			x, y = vx, vy
		}
		if x >= r.r.Min.X && x < r.r.Max.X && y >= r.r.Min.Y && y < r.r.Max.Y {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// The loop's side

// syncCompositorScroll applies the scroll the compositor made since the
// loop last looked (loop goroutine). Called before every task, timer
// pass and rendering step, so script, hit testing and painting see the
// offset the user sees.
func (p *Page) syncCompositorScroll() {
	cp := &p.comp
	if !cp.has.Load() {
		return
	}
	cp.mu.Lock()
	d, ds, endDS := cp.pend, cp.pendDS, cp.endDS
	cp.pend, cp.pendDS, cp.endDS = 0, nil, nil
	cp.has.Store(false)
	if ds == p.cur && ds != nil {
		cp.infl += d
	}
	cp.mu.Unlock()
	if d != 0 && ds != nil && ds == p.cur && !ds.unloaded {
		ds.applyCompositorScroll(d)
	}
	if endDS != nil && endDS == p.cur && !endDS.unloaded {
		endDS.pendingScrollEnd(nil)
	}
}

// applyCompositorScroll moves the viewport by dy CSS px without bringing
// layout up to date (the loop may be in the middle of loading: a later
// layout keeps the offset, clamped then).
func (ds *docState) applyCompositorScroll(dy float64) {
	ds.cancelRestoreScroll()          // the user scrolled
	ds.cancelSmoothScroll(nil, false) // user scroll interrupts programmatic smooth scroll
	t := ds.tree
	if t == nil {
		return
	}
	_, maxY := ds.viewportMaxScroll(t)
	y := clampScrollAxis(ds.scrollY+dy, maxY)
	t.SetScroll(nil, ds.scrollX, y)
	x, y := t.ScrollPosition(nil)
	if x == ds.scrollX && y == ds.scrollY {
		return
	}
	ds.scrollX, ds.scrollY = x, y
	ds.pendingScroll(nil)
	ds.p.scrolled = true
}

// mainScrolled is called when the loop scrolls the top-level viewport
// itself (script, a wheel event it handled, scroll restoration): the
// commit's offset is stale until the next tiled frame.
func (p *Page) mainScrolled() {
	p.comp.mu.Lock()
	p.comp.stats.loopScrolls++
	p.comp.mu.Unlock()
	p.comp.cancelAnim()
	p.comp.invalidate()
}

// asyncWheel dispatches a wheel event the compositor already scrolled
// for: non-cancelable, at the element under the pointer, nothing
// scrolls (loop goroutine).
func (ds *docState) asyncWheel(e platform.WheelEvent) {
	ds.cancelSmoothScroll(nil, true) // user wheel interrupts programmatic smooth scroll
	in := &ds.in
	dpr := ds.p.dpr
	in.mx, in.my = float64(e.X)/dpr, float64(e.Y)/dpr
	if in.popup != nil {
		in.popup = nil
		ds.p.dirty = true
	}
	target, local := ds.hit(in.mx, in.my)
	d := ds.mouseDetail(0, local)
	d.DeltaX, d.DeltaY, d.DeltaMode = e.DX, e.DY, e.DeltaMode
	ds.dispatch(target, mouseEvent("wheel", true, false, d, "WheelEvent"))
	if ds.current() {
		ds.updateCursorStatus()
	}
}

// prepaintBands is the number of bands kept rasterized above and below
// the viewport for the compositor (painted at most prepaintPerFrame per
// rendering step).
const (
	prepaintBands    = 3
	prepaintPerFrame = 2
	prepaintIdle     = 3 // when no task is queued
)

// prepaintMaxAhead bounds the bands prepainted ahead of a fast scroll.
const prepaintMaxAhead = 12

// prepaintIdleAhead is the number of bands prepainted ahead of the
// viewport while the page is idle, at most prepaintIdle per rendering
// step and maxPrepaintSteps steps in a row.
const (
	prepaintIdleAhead = prepaintMaxAhead
	maxPrepaintSteps  = 16
)

// prepaintAhead is the number of bands kept rasterized ahead of a scroll
// at speed (device px/s): prepaintBands, plus what the scroll covers in
// prepaintLead (Chromium grows its interest rect with the scroll
// velocity too).
func prepaintAhead(speed float64) int {
	const prepaintLead = 0.4 // s
	n := prepaintBands + int(math.Ceil(speed*prepaintLead/tileBandDev))
	return max(prepaintBands, min(n, prepaintMaxAhead))
}

// prepaintOn enables the bands painted ahead (a variable for tests that
// count band paints).
var prepaintOn = true

// vlCache remembers the last captured viewport layer: a frame that only
// scrolled the viewport (no content, animation or element scroll
// change) within the offsets it is valid for (lo, hi: viewport-sticky
// content stays put) keeps it; the scrollbar is modelled.
type vlCache struct {
	tree      *layout.Tree
	dgen      int
	escGen    uint64
	loadGen   uint64
	sx        float64
	w, h      int
	dpr       float64
	vl        *image.RGBA
	at        image.Point
	segs      []compSeg
	vls       []compLayer // viewport layer captures (layers in paint order)
	planID    uint64
	bar       compBar
	lo, hi    float64
	sticky    vlSticky
	captureY  float64 // scrollY at which vl/at were captured
	ok, valid bool
	seen      int // tileStats.frames of the last tiled frame it was the viewport layer of
	// stale: a capture skipped (churn) left this one out of date; cost:
	// what the last capture took; next: no capture of a churning layer
	// before then (vlChurnGap)
	stale bool
	cost  time.Duration
	next  time.Time
}

// A viewport layer whose content changes every frame (an animated image,
// a video or a frame in fixed content) and whose capture costs more than
// vlCaptureCheap is captured at most every vlChurnGap while the user is
// not scrolling (no wheel event for vlScrollIdle), every vlAnimGap while
// a CSS animation or transition of the document runs: the commits in
// between decline compositor scrolls ("viewport layer animating"). A
// wheel event then is scrolled by the loop, and the captures resume
// every frame until the wheel is idle again.
var vlCaptureCheap = 4 * time.Millisecond // (a variable for tests)

const (
	vlChurnGap   = 250 * time.Millisecond
	vlAnimGap    = time.Second // vlChurnGap while CSS animations run
	vlScrollIdle = time.Second
)

// wheelActive reports whether a wheel event (noteWheel) or a touch
// scroll reached the page less than vlScrollIdle before now.
func (cp *compositor) wheelActive(now time.Time) bool {
	cp.mu.Lock()
	last := cp.lat.last
	if cp.touchAt.After(last) {
		last = cp.touchAt
	}
	cp.mu.Unlock()
	return !last.IsZero() && now.Sub(last) < vlScrollIdle
}

// commitCompositor publishes the tiled frame just painted for the
// compositor (loop goroutine, end of paintTiled). scrollOnly reports
// that nothing but the viewport offset changed since the last frame.
func (p *Page) commitCompositor(ds *docState, tree *layout.Tree, scrollOnly bool) {
	cp := &p.comp
	if !p.threadedScroll() || ds.parent != nil {
		cp.invalidate()
		return
	}
	tc := &p.tiles
	w, h, dpr := p.devW, p.devH, p.dpr
	vp := ds.viewport()
	_, sh, _, ch := tree.ScrollInfo(nil)
	c := &compCommit{ds: ds, w: w, h: h, dpr: dpr, sx: ds.scrollX, sy: ds.scrollY,
		maxY: math.Max(0, sh-ch), vw: vp.W, vh: vp.H, bg: ds.canvasColor()}
	if len(p.vlayers.comm) > 0 {
		c.vlayers = append([]compVideoLayer(nil), p.vlayers.comm...)
	}
	if ds.overlaysActive() {
		c.noFast = "overlays"
	}
	if c.noFast == "" {
		// (before the wheel regions: a page that cannot scroll, e.g. one
		// whose consent dialog locks scrolling with a fixed body, never
		// walks its boxes for them)
		_, uy := ds.viewportUserScrollable(tree)
		if !uy || !(c.maxY > 0) {
			c.noFast = "not scrollable"
		}
	}
	if c.noFast == "" {
		wi := ds.wheelInfo(tree)
		c.regions = wi.regions
		c.blocking = wi.blockAll
		if wi.all {
			c.noFast = "blocking listener"
		}
	}
	if c.noFast == "" {
		vc := &p.vlLast
		// vpSame (vpcache.go): this frame recomposited the previous one
		// in place and no viewport item changed; the capture is still
		// the viewport layer if it was the previous frame's (seen) and
		// no sticky box can have moved (they are viewport items); their
		// range is computed again (the scrolling content may have changed)
		same := p.vpc.vpSame && vc.valid && !vc.stale && vc.seen == tc.stats.frames-1 && vc.planID == tc.planID &&
			vc.escGen == ds.elemScrollGen && vc.loadGen == ds.loadGen && vc.sx == ds.scrollX && vc.w == w && vc.h == h && vc.dpr == dpr &&
			ds.scrollY >= vc.lo && ds.scrollY <= vc.hi
		if same {
			vc.tree, vc.dgen = tree, tree.DisplayGen()
			if st := ds.wheel.sticky; len(st) > 0 {
				if sm, ok := ds.stickyModel(tree, &ds.wheel, vc.vl, vc.at, w, h, dpr, c.maxY, tc.nScroll, vc.segs, vc.captureY); ok {
					vc.sticky, vc.lo, vc.hi = sm, 0, c.maxY
				} else {
					vc.sticky = vlSticky{}
					vc.lo, vc.hi = ds.stickyRange(tree, st, c.maxY)
				}
			}
		}
		reuse := same || scrollOnly && vc.valid && !vc.stale && vc.tree == tree && vc.dgen == tree.DisplayGen() && vc.escGen == ds.elemScrollGen && vc.planID == tc.planID &&
			vc.loadGen == ds.loadGen && vc.sx == ds.scrollX && vc.w == w && vc.h == h && vc.dpr == dpr &&
			ds.scrollY >= vc.lo && ds.scrollY <= vc.hi
		// churn: the previous frame's capture is out of date already: a
		// stationary frame repainted viewport-layer content, or, once the
		// page has loaded, a new display list (while it loads, display
		// lists change for other reasons and the compositor is wanted)
		churn := !reuse && vc.valid && vc.seen == tc.stats.frames-1 && vc.planID == tc.planID && vc.w == w && vc.h == h && vc.dpr == dpr &&
			(p.vpc.vpChanged || ds.loadFired && (vc.tree != tree || vc.dgen != tree.DisplayGen()))
		p.vpc.vpChanged = false
		now := time.Now()
		switch {
		case reuse:
		case churn && vc.cost > vlCaptureCheap && (now.Before(vc.next) || ds.animationsRunning() && !vc.next.IsZero() && now.Before(vc.next.Add(vlAnimGap-vlChurnGap))) && !p.comp.wheelActive(now):
			// (while a CSS animation or transition runs, e.g. an
			// off-canvas menu sliding in, every frame churns: captured
			// at most every vlAnimGap; on a slow device each frame
			// outlasted vlChurnGap and was painted twice)
			if !vc.stale {
				// (a frame once the gap is over, should nothing else ask
				// for one)
				p.scheduleFrame(vc.next.Sub(now))
			}
			vc.stale = true
			vc.seen = tc.stats.frames
			c.noFast = "viewport layer animating"
		default:
			vl, at, segs, vls, bar, ok := p.captureViewportLayer(ds, tree)
			lo, hi := 0.0, c.maxY
			var sm vlSticky
			if st := ds.wheel.sticky; len(st) > 0 {
				if m, mok := ds.stickyModel(tree, &ds.wheel, vl, at, w, h, dpr, c.maxY, tc.nScroll, segs, ds.scrollY); mok {
					sm, lo, hi = m, 0, c.maxY
				} else {
					lo, hi = ds.stickyRange(tree, st, c.maxY)
				}
			}
			next := time.Time{}
			if churn {
				next = now.Add(vlChurnGap)
			}
			*vc = vlCache{tree: tree, dgen: tree.DisplayGen(), escGen: ds.elemScrollGen, loadGen: ds.loadGen, sx: ds.scrollX,
				w: w, h: h, dpr: dpr, vl: vl, at: at, segs: segs, vls: vls, planID: tc.planID, bar: bar,
				lo: lo, hi: hi, sticky: sm, captureY: ds.scrollY, ok: ok, valid: true,
				cost: time.Since(now), next: next}
		}
	}
	if c.noFast == "" {
		vc := &p.vlLast
		vc.seen = tc.stats.frames
		c.vl, c.vlAt, c.segs, c.bar, c.lo, c.hi, c.sticky = vc.vl, vc.at, vc.segs, vc.bar, vc.lo, vc.hi, vc.sticky
		// (the layers in paint order hold over the range paintTiled
		// planned them for: the whole scroll range, or a few viewports)
		c.lo, c.hi = math.Max(c.lo, tc.planLo), math.Min(c.hi, tc.planHi)
		if !vc.ok {
			c.noFast = "scrollbar"
		}
	}
	if c.noFast == "" {
		// scrolling layers above the first (layers in paint order)
		ups := make([]*compLayer, tc.nScroll)
		if tc.nScroll > 1 {
			v := 0
			for _, l := range tc.plan[1:] {
				if !l.Viewport {
					cl := compLayer{scroll: true, sl: l.Scroll, bands: map[int]*image.RGBA{}, blend: l.Blend}
					if l.HasBackdrop() {
						cl.bds = tree.LayerBackdrops(l, geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY)))
					}
					c.layers = append(c.layers, cl)
					continue
				}
				if v >= len(p.vlLast.vls) {
					c.noFast = "layers"
					break
				}
				c.layers = append(c.layers, p.vlLast.vls[v])
				v++
			}
			for i := range c.layers { // (pointers into c.layers: after the appends)
				if c.layers[i].scroll {
					if sl := c.layers[i].sl; sl > 0 && sl < len(ups) {
						ups[sl] = &c.layers[i]
					}
				}
			}
		}
		if len(tc.low) > 0 {
			c.low = make(map[int]*image.RGBA, len(tc.low))
			for j, lb := range tc.low {
				c.low[j] = lb.img
			}
		}
		c.bands = make(map[int]*image.RGBA, len(tc.bands))
		for key, b := range tc.bands {
			if !b.valid || b.failed {
				continue
			}
			sl, i := bandOf(key)
			bands, stale := &c.bands, &c.stale
			if sl > 0 {
				if sl >= len(ups) || ups[sl] == nil {
					continue
				}
				bands, stale = &ups[sl].bands, &ups[sl].stale
			}
			b.shared = true
			if len(b.dirty) == 0 && b.tree == tree && b.scrollGen == ds.elemScrollGen {
				(*bands)[i] = b.img
				continue
			}
			if *stale == nil {
				*stale = map[int]*image.RGBA{}
			}
			(*stale)[i] = b.img
		}
	}
	cp.mu.Lock()
	if cp.stats.commits == nil {
		cp.stats.commits = map[string]int{}
	}
	cp.stats.commits[c.noFast]++
	cp.gen++
	c.gen = cp.gen
	cp.c = c
	if cp.latchDS != ds {
		cp.latch, cp.latchDS = time.Time{}, nil // (no reference to a previous document)
	}
	cp.infl = 0
	var d *compDrag
	if cp.drag != nil && c.noFast != "" {
		d, cp.drag = cp.drag, nil
		cp.wakeCompAnimLocked()
	}
	cp.mu.Unlock()
	cp.handOver(d)
}

// present hands a frame painted by the loop to OnFrame (loop
// goroutine). When the compositor scrolled further since the loop took
// its delta, a compositor frame of the new commit is presented instead
// and presented is false. Otherwise it returns the frame's prevGen and true.
func (p *Page) present(frame *image.RGBA) (uint64, bool) {
	cp := &p.comp
	cp.mu.Lock()
	defer cp.mu.Unlock()
	dmg, dmgOK := p.frameDmg, p.frameDmgOK
	p.frameDmgOK = false
	if c := cp.c; c != nil && c.noFast == "" && cp.pend != 0 && cp.pendDS == c.ds && c.ds == p.cur {
		cp.want = true
		cp.stats.replaced++
		cp.prevLoop = false // (the loop frame is not presented)
		cp.compAnims, cp.compAnimsGen = nil, 0
		cp.startLocked()
		select {
		case cp.wake <- struct{}{}:
		default:
		}
		return 0, false
	}
	if dmgOK && cp.prevLoop && cp.prevSeq == p.paintSeq-1 && cp.prev != nil && cp.prev.Rect == frame.Rect {
		// the frame differs from the last presented one only inside dmg
		// (an unchanged stationary frame: nothing to compare)
		if dirty := cp.diffInLocked(frame, dmg); !dirty.Empty() && cp.p.cfg.OnFrame != nil {
			cp.p.cfg.OnFrame(frame, dirty)
		}
		if ds := p.cur; ds != nil {
			cp.lat.presented(ds, ds.scrollY, true)
		}
		now := time.Now()
		cp.lastLoopAt = now
		cp.stats.noteShown(0, now)
		cp.compShown = false
		cp.stats.partialPresents++
		cp.prevSeq = p.paintSeq
		cp.prevGen++
		return cp.prevGen, true
	}
	dirty := cp.diffLocked(frame)
	if !dirty.Empty() && cp.p.cfg.OnFrame != nil {
		cp.p.cfg.OnFrame(frame, dirty)
	}
	if ds := p.cur; ds != nil {
		cp.lat.presented(ds, ds.scrollY, true)
	}
	now := time.Now()
	cp.lastLoopAt = now
	cp.stats.noteShown(0, now)
	if !dirty.Empty() {
		cp.compShown, cp.compComplete = false, false
	}
	cp.prevLoop, cp.prevSeq = true, p.paintSeq
	cp.prevGen++
	return cp.prevGen, true
}

const (
	skipLoopAlreadyShown = 1
	skipLoopSuperseded   = 2
)

// trySkipLoopPresent reports whether paintTiled can skip composing into
// p.frame and presenting from the loop:
//   - skipLoopAlreadyShown: the compositor already presented the exact
//     complete frame for (ds, ds.scrollY) and no visible band or viewport
//     layer changed, so p.frame would be pixel-identical to cp.prev;
//   - skipLoopSuperseded: the compositor already scrolled past ds.scrollY,
//     so p.present would discard p.frame and ask the compositor to present.
func (p *Page) trySkipLoopPresent(ds *docState, tree *layout.Tree, scrollOnly, visDirty bool) int {
	if !scrollOnly || ds.parent != nil || len(ds.frames) > 0 || ds.overlaysActive() || len(p.tiles.sel) > 0 {
		return 0
	}
	cp := &p.comp
	cp.mu.Lock()
	defer cp.mu.Unlock()
	c := cp.c
	if c == nil || c.noFast != "" || c.ds != ds || c.w != p.devW || c.h != p.devH || c.dpr != p.dpr || c.sx != ds.scrollX {
		return 0
	}
	if cp.pend != 0 && cp.pendDS == ds {
		cp.stats.replaced++
		cp.prevLoop = false
		return skipLoopSuperseded
	}
	if visDirty || !cp.compShown || !cp.compComplete || cp.compDS != ds || cp.compY != ds.scrollY || cp.compGen != c.gen {
		return 0
	}
	vc := &p.vlLast
	if !vc.valid || vc.stale || !vc.ok || vc.tree != tree || vc.dgen != tree.DisplayGen() ||
		vc.escGen != ds.elemScrollGen || vc.planID != p.tiles.planID || vc.loadGen != ds.loadGen ||
		vc.sx != ds.scrollX || vc.w != p.devW || vc.h != p.devH || vc.dpr != p.dpr ||
		ds.scrollY < c.lo || ds.scrollY > c.hi {
		return 0
	}
	return skipLoopAlreadyShown
}

// setFrameDamage records that this rendering step changed the frame
// buffer only inside the device rectangles devs (loop goroutine).
func (p *Page) setFrameDamage(devs []image.Rectangle) {
	var u image.Rectangle
	for _, d := range devs {
		u = u.Union(d)
	}
	p.frameDmg, p.frameDmgOK = u, true
}

// presentLocked diffs frame against the last presented frame and calls
// OnFrame with the changed region (cp.mu held).
func (cp *compositor) presentLocked(frame *image.RGBA) {
	if dirty := cp.diffLocked(frame); !dirty.Empty() && cp.p.cfg.OnFrame != nil {
		cp.p.cfg.OnFrame(frame, dirty)
	}
}

// dropPresented forgets the last presented frame and frees the
// compositor's frame buffer (hidden pages: dropFrameBuffers). A frame
// the compositor goroutine is compositing meanwhile does not keep its
// buffer (frame: no commit).
func (cp *compositor) dropPresented() {
	cp.mu.Lock()
	cp.prev, cp.prevLoop, cp.compShown, cp.compComplete, cp.compGen = nil, false, false, false, 0
	cp.prevGen++
	wake := cp.compAnims != nil && cp.started
	cp.compAnims, cp.compAnimsGen = nil, 0
	if cp.using == nil { // (else the compositor goroutine is composing into it)
		frames.put(cp.buf) // framemem.go
	}
	cp.buf = nil
	cp.readDirty = image.Rectangle{}
	cp.mu.Unlock()
	if wake {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
}

// diffInLocked is diffLocked for a frame that differs from the last
// presented one only inside r (cp.prev valid, same bounds).
func (cp *compositor) diffInLocked(f *image.RGBA, r image.Rectangle) image.Rectangle {
	r = diffRectIn(cp.prev, f, r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := f.PixOffset(r.Min.X, y)
		copy(cp.prev.Pix[o:o+4*r.Dx()], f.Pix[o:o+4*r.Dx()])
	}
	cp.readDirty = cp.readDirty.Union(r)
	return r
}

// diffLocked returns the bounding box of the pixels of f that differ
// from the last presented frame and records f as presented.
func (cp *compositor) diffLocked(f *image.RGBA) image.Rectangle {
	if cp.prev == nil || cp.prev.Rect != f.Rect {
		cp.prev = image.NewRGBA(f.Rect)
		copy(cp.prev.Pix, f.Pix)
		cp.readDirty = f.Rect
		return f.Rect
	}
	r := diffRect(cp.prev, f)
	if r.Dx() == f.Rect.Dx() && f.Stride == cp.prev.Stride {
		copy(cp.prev.Pix[r.Min.Y*f.Stride:r.Max.Y*f.Stride], f.Pix[r.Min.Y*f.Stride:r.Max.Y*f.Stride])
	} else {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			o := y*f.Stride + 4*r.Min.X
			copy(cp.prev.Pix[o:o+4*r.Dx()], f.Pix[o:o+4*r.Dx()])
		}
	}
	cp.readDirty = cp.readDirty.Union(r)
	return r
}

// startLocked starts the compositor goroutine (cp.mu held).
func (cp *compositor) startLocked() {
	if cp.started {
		return
	}
	cp.started = true
	cp.wake = make(chan struct{}, 1)
	go cp.run()
}

// run is the compositor goroutine: it composites a frame whenever the
// offset moved or an active CSS transform animation needs a frame while
// the event loop is busy, until the page closes.
func (cp *compositor) run() {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		select {
		case <-cp.p.done:
			timer.Stop()
			return
		case <-cp.wake:
		case <-timer.C:
		}
		cp.mu.Lock()
		cp.compAnimArmed = false
		next := cp.stepAnimLocked(time.Now())
		cp.mu.Unlock()
		cp.frame()
		now := time.Now()
		cp.mu.Lock()
		animWait, drawAnim := cp.stepCompAnimLocked(now)
		if drawAnim {
			cp.mu.Unlock()
			if cp.presentCompAnim(now) {
				animWait = 0
			}
			cp.mu.Lock()
		}
		wait := next
		if animWait > 0 && (wait <= 0 || animWait < wait) {
			wait = animWait
		}
		if wait > 0 {
			cp.compAnimArmed = animWait > 0
			timer.Reset(wait)
		} else {
			cp.compAnimArmed = false
			timer.Stop()
		}
		cp.mu.Unlock()
	}
}

// frame composites and presents one frame at the compositor offset.
func (cp *compositor) frame() {
	defer func() {
		if r := recover(); r != nil {
			cp.mu.Lock()
			cp.c = nil // never retry a commit that panicked
			cp.gen++
			cp.using = nil
			cp.mu.Unlock()
		}
	}()
	for tries := 0; tries < 4; tries++ {
		cp.mu.Lock()
		c := cp.c
		if !cp.want || c == nil || c.noFast != "" {
			cp.want = false
			cp.mu.Unlock()
			return
		}
		y := c.sy + cp.infl + cp.pend
		gen := cp.gen
		if cp.compShown && cp.compComplete && cp.compDS == c.ds && cp.compY == y && cp.compGen == gen {
			// already presented this exact commit completely at offset y
			cp.want = false
			cp.mu.Unlock()
			return
		}
		buf := cp.buf
		cp.using = c
		cp.mu.Unlock()
		if buf == nil || buf.Rect.Dx() != c.w || buf.Rect.Dy() != c.h {
			buf = frames.get(c.w, c.h) // framemem.go
		}
		var cnt composeRows
		missing, stale := c.composeCount(buf, y, &cnt)
		cp.mu.Lock()
		cp.using = nil
		if cp.c != nil { // (else dropped, or about to be: dropPresented)
			cp.buf = buf
		}
		if cp.gen != gen || cp.c != c {
			cp.mu.Unlock()
			continue // a new commit arrived meanwhile: again
		}
		// the offset may have moved on meanwhile: the frame is presented
		// all the same and another one composed (retrying instead would
		// present nothing for as long as a fling outpaces composition)
		moved := c.sy+cp.infl+cp.pend != y
		cp.want = moved
		cp.stats.frames++
		if cp.anim.on {
			cp.stats.animFrames++
		}
		if missing {
			cp.stats.checker++
		}
		if stale {
			cp.stats.stale++
		}
		cp.stats.rows += int64(c.h)
		cp.stats.missRows += int64(cnt.missing)
		cp.stats.lowRows += int64(cnt.low)
		cp.stats.staleRows += int64(cnt.stale)
		cp.stats.noteShown(float64(cnt.missing)/float64(max(c.h, 1)), time.Now())
		if cp.compShown && cp.compDS == c.ds && cp.compY != y && cp.prev != nil && cp.prev.Rect == buf.Rect && cp.buf == buf {
			// scrolled since the last compositor frame: the whole frame
			// changed, so it becomes the presented frame as it is (no
			// diff, no copy) and the old one the next frame's buffer
			old := cp.prev
			cp.prev, cp.buf = buf, old
			cp.readDirty = buf.Rect
			if len(c.vlayers) > 0 {
				cp.p.emitVideoLayers(c.shiftedVideoLayers(y))
			}
			if cp.p.cfg.OnFrame != nil {
				cp.p.cfg.OnFrame(buf, buf.Rect)
			}
			cp.stats.swaps++
		} else {
			if len(c.vlayers) > 0 {
				cp.p.emitVideoLayers(c.shiftedVideoLayers(y))
			}
			cp.presentLocked(buf)
		}
		cp.compShown, cp.compComplete, cp.compGen, cp.compDS, cp.compY = true, !missing && !stale, gen, c.ds, y
		cp.lat.presented(c.ds, y, false)
		cp.prevLoop = false
		cp.prevGen++
		cp.compAnims, cp.compAnimsGen = nil, 0
		cp.mu.Unlock()
		if moved {
			select {
			case cp.wake <- struct{}{}:
			default:
			}
		}
		return
	}
	select { // still moving: try again
	case cp.wake <- struct{}{}:
	default:
	}
}

// compose paints the frame of commit c at root offset y (CSS px) into
// dst. It reports whether bands were missing (painted white) or stale.
func (c *compCommit) compose(dst *image.RGBA, y float64) (missing, stale bool) {
	return c.composeCount(dst, y, nil)
}

// composeRows counts the device rows of a composed frame shown without
// a current band of the first scrolling layer: missing (background
// fill), from a low band, or from a stale band.
type composeRows struct{ missing, low, stale int }

// composeCount is compose, counting the rows shown without a current
// band into cnt (if not nil).
func (c *compCommit) composeCount(dst *image.RGBA, y float64, cnt *composeRows) (missing, stale bool) {
	if cnt == nil {
		cnt = &composeRows{}
	}
	sy := int(math.Round(y * c.dpr))
	var lowRows map[int]bool // bands shown from a low band (which holds every scrolling layer)
	w, h := c.w, c.h
	for row := 0; row < h; {
		docRow := sy + row
		i := docRow / tileBandDev
		bandEnd := (i + 1) * tileBandDev
		n := min(bandEnd-docRow, h-row)
		b := c.bands[i]
		if b == nil {
			if b = c.stale[i]; b != nil {
				stale = true
				cnt.stale += n
			}
		}
		if b == nil {
			if lb := c.low[docRow/lowBandDev]; lb != nil {
				composeLow(dst, lb, docRow/lowBandDev, sy, row, n)
				stale = true
				cnt.low += n
				if lowRows == nil {
					lowRows = map[int]bool{}
				}
				lowRows[i] = true
				row += n
				continue
			}
		}
		if b != nil && dst.Stride == 4*w && b.Stride == 4*w {
			do := row * dst.Stride
			bo := (docRow - i*tileBandDev) * b.Stride
			copy(dst.Pix[do:do+n*dst.Stride], b.Pix[bo:bo+n*b.Stride])
		} else {
			for k := 0; k < n; k++ {
				do := (row + k) * dst.Stride
				if b != nil {
					bo := (docRow + k - i*tileBandDev) * b.Stride
					copy(dst.Pix[do:do+4*w], b.Pix[bo:bo+4*w])
				} else {
					fillRowColor(dst.Pix[do:do+4*w], c.bg)
				}
			}
		}
		if b == nil {
			missing = true
			cnt.missing += n
		}
		row += n
	}
	for i := range c.layers {
		l := &c.layers[i]
		if l.scroll {
			for _, bd := range l.bds {
				layout.ApplyBackdrop(gfx.NewCanvas(dst), bd.Translated(c.sy*c.dpr-float64(sy)))
			}
			m, st := composeBands(dst, l, sy, lowRows)
			missing, stale = missing || m, stale || st
			continue
		}
		for _, bd := range l.bds {
			layout.ApplyBackdrop(gfx.NewCanvas(dst), bd)
		}
		for _, cv := range c.vlayers {
			if cv.inViewport && cv.active && !cv.hole.Empty() {
				clearRectRGBA(dst, cv.hole)
			}
		}
		if l.img != nil {
			compositeOver(dst, l.img, l.at)
		}
	}
	for _, cv := range c.vlayers {
		if cv.inViewport && cv.active && !cv.hole.Empty() {
			// Punch fixed/sticky hardware video holes through scrolling
			// content before compositing the viewport layer (controls/overlays).
			clearRectRGBA(dst, cv.hole)
		}
	}
	if c.vl != nil {
		at := c.vlAt
		if c.sticky.on {
			at.Y += int(math.Round((c.sticky.vpY(y) - c.sticky.refY) * c.dpr))
		}
		compositeOver(dst, c.vl, at)
	}
	for i := range c.segs {
		sg := &c.segs[i]
		layout.ApplyBackdrop(gfx.NewCanvas(dst), sg.bd)
		if sg.img != nil {
			compositeOver(dst, sg.img, sg.at)
		}
	}
	if c.bar.show {
		cv := gfx.NewCanvas(dst)
		c.bar.paint(cv, c.dpr, c.sx, y)
	}
	if c.bar.hbar != nil { // (over the vertical bar: layout paints it after)
		compositeOver(dst, c.bar.hbar, c.bar.hbarAt)
	}
	return missing, stale
}

func fillRow(row []uint8) {
	for i := range row {
		row[i] = 0xff
	}
}

// fillRowColor fills a row of RGBA pixels with col (a zero col, as in
// commits made by tests, is white).
func fillRowColor(row []uint8, col [4]uint8) {
	if col == ([4]uint8{}) || col == [4]uint8{0xff, 0xff, 0xff, 0xff} {
		fillBytes(row, 0xff)
		return
	}
	if len(row) < 4 {
		return
	}
	copy(row, col[:])
	for n := 4; n < len(row); n *= 2 {
		copy(row[n:], row[:n])
	}
}

// compositeOver draws the premultiplied image src at at over dst
// (source-over).
func compositeOver(dst, src *image.RGBA, at image.Point) {
	r := src.Rect.Add(at).Intersect(dst.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := src.PixOffset(r.Min.X-at.X, y-at.Y)
		do := dst.PixOffset(r.Min.X, y)
		overRow(dst.Pix[do:do+4*r.Dx()], src.Pix[so:so+4*r.Dx()])
	}
}

// ---------------------------------------------------------------------------
// Viewport layer and scrollbar

// captureViewportLayer paints the viewport layer (fixed content and the
// viewport scrollbars) of the tiled frame just painted into a transparent
// image, and removes the vertical scrollbar from it after checking that
// the compositor's model paints it identically (ok false: it does not;
// the commit then declines). vl is nil when nothing else is painted.
// With backdrop-filter groups in the layer, vl is its first segment and
// segs the others (applied in order by compose).
//
// With layers in paint order (more than one scrolling layer), vls holds a
// capture of each viewport layer instead (vl and segs are nil).
func (p *Page) captureViewportLayer(ds *docState, tree *layout.Tree) (vl *image.RGBA, at image.Point, segs []compSeg, vls []compLayer, bar compBar, ok bool) {
	w, h, dpr := p.devW, p.devH, p.dpr
	img := frames.get(w, h) // framemem.go: borrowed for the capture (the results are cropped copies)
	defer frames.put(img)
	vw, vh := float64(w)/dpr, float64(h)/dpr
	c := gfx.NewCanvas(img)
	c.SetMipCache(ds.mipCache())
	base := geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY))
	c.SetTransform(base)
	// (without the viewport scrollbars, painted last over everything:
	// the compositor paints its model of them over the layer)
	dirty := geom.RectXYWH(ds.scrollX, ds.scrollY-layout.BandMargin, vw, vh+2*layout.BandMargin)
	vsegs := tree.ViewportSegments(base)
	if tc := &p.tiles; tc.nScroll > 1 {
		for _, l := range tc.plan {
			if !l.Viewport {
				continue
			}
			clear(img.Pix)
			lc := gfx.NewCanvas(img)
			lc.SetMipCache(ds.mipCache())
			lc.SetTransform(base)
			tree.PaintLayerTo(lc, dirty, l, false)
			limg, lat := cropAlpha(img)
			vls = append(vls, compLayer{img: limg, at: lat, bds: tree.LayerBackdrops(l, base)})
		}
		clear(img.Pix)
	} else if len(vsegs) <= 1 {
		c.Save()
		tree.PaintViewportLayerBar(c, dirty, false)
		c.Restore()
	} else {
		// backdrop-filter groups: a capture per segment
		if len(vsegs) > maxVLSegments {
			return nil, image.Point{}, nil, nil, bar, false
		}
		c.Save()
		tree.PaintViewportSegment(c, dirty, vsegs[0])
		c.Restore()
		for _, vs := range vsegs[1:] {
			buf := frames.get(w, h)
			sc := gfx.NewCanvas(buf)
			sc.SetMipCache(ds.mipCache())
			sc.SetTransform(base)
			tree.PaintViewportSegment(sc, dirty, vs)
			simg, sat := cropAlpha(sc.Image())
			frames.put(buf)
			segs = append(segs, compSeg{bd: vs.Backdrop, img: simg, at: sat})
		}
	}

	bar = viewportBar(ds, tree)
	// verify the model against layout's own scrollbars, both painted
	// alone on transparent pixels (they paint in a strip along the right
	// edge and one along the bottom edge: only those are compared)
	sbw := int(math.Ceil((math.Max(bar.vsb, overlayBarW)+2)*dpr)) + 1
	strips := [2]image.Rectangle{image.Rect(w-sbw, 0, w, h), image.Rect(0, h-sbw, w, h)}
	// layout's bars painted into an image per strip (refs[i]: device
	// coordinates; painted through a translation into its twin at 0,0)
	var refs [2]*image.RGBA
	for i := range strips {
		strips[i] = strips[i].Intersect(img.Rect)
		ref, paint := stripScratch(&p.barStrips[i], strips[i])
		refs[i] = ref
		lc := gfx.NewCanvas(paint)
		lc.SetTransform(geom.Translate(-float64(ref.Rect.Min.X), -float64(ref.Rect.Min.Y)).Mul(geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY))))
		tree.PaintViewportLayerBar(lc, dirty, true)
	}
	var dev image.Rectangle
	if bar.show {
		dev = bar.devRect(dpr, w, h)
		if !dev.In(strips[0]) {
			return nil, image.Point{}, nil, nil, bar, false
		}
	}
	hstrip := strips[1]
	hpix := false
	for i, sr := range strips {
		// nothing painted outside the modelled bar but a horizontal bar
		// (its pixels, along the bottom edge, are kept as they are)
		ref := refs[i]
		for y := sr.Min.Y; y < sr.Max.Y; y++ {
			for x := sr.Min.X; x < sr.Max.X; x++ {
				if ref.Pix[ref.PixOffset(x, y)+3] == 0 || image.Pt(x, y).In(dev) {
					continue
				}
				if !image.Pt(x, y).In(hstrip) {
					return nil, image.Point{}, nil, nil, bar, false
				}
				hpix = true
			}
		}
	}
	// the vertical bar's model (painted as layout painted it)
	// (over the right strip, which holds dev)
	var mod *image.RGBA
	if bar.show {
		var paint *image.RGBA
		mod, paint = stripScratch(&p.barStrips[2], strips[0])
		tx, ty := tree.ScrollPosition(nil) // what layout painted the bar for
		bar.paintAt(gfx.NewCanvas(paint), mod.Rect.Min, dpr, tx, ty)
	}
	if hpix {
		hb := image.NewRGBA(image.Rect(0, 0, hstrip.Dx(), hstrip.Dy()))
		ref := refs[1]
		for y := hstrip.Min.Y; y < hstrip.Max.Y; y++ {
			copy(hb.Pix[(y-hstrip.Min.Y)*hb.Stride:], ref.Pix[ref.PixOffset(hstrip.Min.X, y):ref.PixOffset(hstrip.Max.X, y)])
		}
		if d := dev.Intersect(hstrip); bar.show && !d.Empty() {
			x0 := d.Min.X - 1 - hstrip.Min.X
			for y := d.Min.Y; y < d.Max.Y; y++ {
				row := hb.Pix[(y-hstrip.Min.Y)*hb.Stride:]
				o := (d.Min.X - hstrip.Min.X) * 4
				if bar.classic {
					// (the vertical bar's model paints the corner)
					clear(row[o : o+d.Dx()*4])
					continue
				}
				// overlay bars: layout paints the horizontal one over the
				// vertical one, across the corner. Where the vertical one
				// painted nothing there, the pixels are the horizontal
				// bar's alone; else the horizontal bar alone is its track
				// (the thumb does not reach it: else decline)
				mrow := mod.Pix[mod.PixOffset(d.Min.X, y):mod.PixOffset(d.Max.X, y)]
				empty := true
				for x := 3; x < len(mrow); x += 4 {
					if mrow[x] != 0 {
						empty = false
						break
					}
				}
				if empty {
					continue
				}
				if x0 < 1 || string(row[x0*4:x0*4+4]) != string(row[x0*4-4:x0*4]) {
					return nil, image.Point{}, nil, nil, bar, false
				}
				for x := o; x < o+d.Dx()*4; x += 4 {
					copy(row[x:x+4], row[x0*4:x0*4+4])
				}
			}
		}
		img, at := cropAlpha(hb)
		bar.hbar, bar.hbarAt = img, at.Add(hstrip.Min)
	}
	if bar.show {
		if bar.hbar != nil {
			compositeOver(mod, bar.hbar, bar.hbarAt)
		}
		for y := dev.Min.Y; y < dev.Max.Y; y++ {
			a := refs[0].Pix[refs[0].PixOffset(dev.Min.X, y):refs[0].PixOffset(dev.Max.X, y)]
			b := mod.Pix[mod.PixOffset(dev.Min.X, y):mod.PixOffset(dev.Max.X, y)]
			if string(a) != string(b) {
				return nil, image.Point{}, nil, nil, bar, false
			}
		}
	}
	vl, at = cropAlpha(img)
	return vl, at, segs, vls, bar, true
}

// stripScratch returns a transparent image covering the device rectangle
// r (view: its Rect is r) and the same pixels as an image at 0,0 to
// paint into through a translation by -r.Min. The pixels live in *buf,
// reused while large enough (a strip along an edge of the viewport).
func stripScratch(buf **image.RGBA, r image.Rectangle) (view, paint *image.RGBA) {
	n := 4 * r.Dx() * r.Dy()
	b := *buf
	if b == nil || cap(b.Pix) < n {
		b = &image.RGBA{Pix: make([]uint8, n)}
		*buf = b
	}
	pix := b.Pix[:n:n]
	clear(pix)
	view = &image.RGBA{Pix: pix, Stride: 4 * r.Dx(), Rect: r}
	paint = &image.RGBA{Pix: pix, Stride: 4 * r.Dx(), Rect: image.Rect(0, 0, r.Dx(), r.Dy())}
	return view, paint
}

// maxVLSegments bounds the viewport layer segments of a commit (more
// backdrop-filter groups: the compositor declines).
const maxVLSegments = 8

// cropAlpha copies the part of img with non-zero alpha into a new image
// (origin at 0,0) and returns it with its position (nil if none).
func cropAlpha(img *image.RGBA) (*image.RGBA, image.Point) {
	r := alphaBounds(img)
	if r.Empty() {
		return nil, image.Point{}
	}
	vl := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(vl.Pix[(y-r.Min.Y)*vl.Stride:(y-r.Min.Y)*vl.Stride+4*r.Dx()], img.Pix[img.PixOffset(r.Min.X, y):img.PixOffset(r.Max.X, y)])
	}
	return vl, r.Min
}

// alphaBounds returns the bounding box of the pixels of img with a
// non-zero alpha.
func alphaBounds(img *image.RGBA) image.Rectangle {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	y0, y1, x0, x1 := -1, -1, w, 0
	zero := make([]byte, 4*w)
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride : y*img.Stride+4*w]
		if bytes.Equal(row, zero) { // (most rows: a fast compare)
			continue
		}
		first := -1
		for i := 3; i < len(row); i += 4 {
			if row[i] != 0 {
				first = i / 4
				break
			}
		}
		if first < 0 {
			continue
		}
		if y0 < 0 {
			y0 = y
		}
		y1 = y + 1
		x0 = min(x0, first)
		for i := len(row) - 1; i >= 3; i -= 4 {
			if row[i] != 0 {
				x1 = max(x1, i/4+1)
				break
			}
		}
	}
	if y0 < 0 {
		return image.Rectangle{}
	}
	return image.Rect(x0, y0, x1, y1)
}

// compBar models the viewport's vertical scrollbar as layout paints it
// (layout/paintrepl.go paintViewportScrollbars: classic bars in a
// gutter, or overlay bars). captureViewportLayer verifies the model
// against layout's own pixels at every commit, so a change in layout's
// scrollbar painting makes the compositor decline instead of drawing a
// wrong bar.
type compBar struct {
	show    bool
	classic bool    // gutter bar of width vsb (else an overlay bar)
	vsb     float64 // classic gutter width
	vw, vh  float64 // viewport size
	cvh     float64 // client height
	docH    float64
	dark    bool                // dark palette (the root's color-scheme, layout/colorscheme.go)
	ticks   []layout.ScrollTick // find-in-page match marks (layout.Tree.ViewportTicks)
	// hbar: layout's pixels of the viewport's horizontal scrollbar
	// (premultiplied, at device position hbarAt), the vertical bar's
	// rectangle left out; they do not depend on the vertical offset
	hbar   *image.RGBA
	hbarAt image.Point
}

// Overlay scrollbar width (layout/paintrepl.go scrollbarW); the bars are
// painted by layout.PaintClassicScrollbar / PaintOverlayScrollbar.
const overlayBarW = 8.0

// viewportBar returns the model of the viewport's vertical scrollbar.
func viewportBar(ds *docState, t *layout.Tree) compBar {
	if t.Root == nil || t.Root.Style == nil {
		return compBar{}
	}
	cs := t.Root.Style
	vp := ds.viewport()
	if cs.ScrollbarWidth == css.ScrollbarWidthNone || vp.NoScrollbars {
		return compBar{}
	}
	_, docH, cvw, cvh := t.ScrollInfo(nil)
	vsb := vp.W - cvw
	showY := docH > cvh+0.5 && cs.OverflowY != css.OverflowHidden && cs.OverflowY != css.OverflowClip
	if cs.OverflowY == css.OverflowScroll {
		showY = true
	}
	b := compBar{vw: vp.W, vh: vp.H, cvh: cvh, docH: docH, vsb: vsb, dark: t.ViewportScrollbarDark(), ticks: t.ViewportTicks()}
	if vsb > 0 {
		b.show, b.classic = true, true
		return b
	}
	b.show = showY && vp.H > 2*overlayBarW
	return b
}

// devRect is the device rectangle the bar paints in.
func (b *compBar) devRect(dpr float64, w, h int) image.Rectangle {
	x0 := b.vw - overlayBarW
	if b.classic {
		x0 = b.vw - b.vsb
	}
	r := image.Rect(int(math.Floor(x0*dpr)), 0, w, h)
	return r.Intersect(image.Rect(0, 0, w, h))
}

// paint paints the bar for root offset (sx, sy) as layout does: the
// same transform (the canvas base matrix times the fixed spatial node's
// translation) and the same drawing calls.
func (b *compBar) paint(c *gfx.Canvas, dpr, sx, sy float64) {
	b.paintAt(c, image.Point{}, dpr, sx, sy)
}

// paintAt is paint into a canvas whose pixel 0,0 is device pixel org.
func (b *compBar) paintAt(c *gfx.Canvas, org image.Point, dpr, sx, sy float64) {
	m := geom.Translate(-float64(org.X), -float64(org.Y)).Mul(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)).Mul(geom.Translate(sx, sy)))
	c.SetTransform(m)
	if b.classic {
		track := geom.Rect{Min: geom.Pt(b.vw-b.vsb, 0), Max: geom.Pt(b.vw, b.vh)}
		layout.PaintClassicScrollbar(c, track, true, b.cvh, b.docH, sy, b.dark, b.ticks)
		return
	}
	layout.PaintOverlayScrollbar(c, geom.RectXYWH(0, 0, b.vw, b.vh), b.docH, sy, b.dark, b.ticks)
}

// ---------------------------------------------------------------------------
// Wheel regions

// wheelState caches the wheel regions of a tree (docState.wheelInfo).
// They depend on the boxes (tree, geometry: GeometryGen stays the same
// across paint-only patches such as offscreen CSS animations), the wheel
// listeners (dom.WheelListenerGen), the frames and the element scroll
// offsets; wheelRefresh bounds what none of these keys covers.
type wheelState struct {
	tree    *layout.Tree
	geo     int
	wgen    uint64
	escGen  uint64
	frames  int
	at      time.Time
	regions []compRegion
	all     bool // wheel events must all go through the loop (limits)
	// blockAll: a blocking listener on the window, document, root or
	// body (compCommit.blocking)
	blockAll     bool
	sticky       []*dom.Node // viewport-sticky elements
	hasFixed     bool        // any position:fixed, top-layer, or anchored box
	stickyRegion bool        // a wheel region lies inside a viewport-sticky box
	anyWheel     bool
}

// wheelRefresh bounds how long a change the cache keys do not cover can
// go unnoticed by the regions.
const wheelRefresh = time.Second

// wheelScrollRefresh bounds how long element scrolls go unnoticed by the
// regions.
const wheelScrollRefresh = 250 * time.Millisecond

// maxWheelRegions bounds the regions of a commit; past it every wheel
// event goes through the loop.
const maxWheelRegions = 2048

// maxRegionBoxes bounds the boxes walked per refresh.
const maxRegionBoxes = 400000

// wheelInfo returns the wheel regions of tree (cached).
func (ds *docState) wheelInfo(t *layout.Tree) *wheelState {
	ws := &ds.wheel
	geo, wgen := t.GeometryGen(), dom.WheelListenerGen()
	if ws.tree == t && ws.geo == geo && geo != 0 && ws.wgen == wgen && ws.frames == len(ds.frames) {
		// element scrolls move the regions inside scrollers only: at
		// most every wheelScrollRefresh (script-driven carousels scroll
		// every frame)
		if age := time.Since(ws.at); age < wheelRefresh && (ws.escGen == ds.elemScrollGen || age < wheelScrollRefresh) {
			return ws
		}
	}
	// a fresh regions slice: published commits keep the old one
	*ws = wheelState{tree: t, geo: geo, wgen: wgen, escGen: ds.elemScrollGen, frames: len(ds.frames), at: time.Now()}
	ds.computeWheelRegions(t, ws)
	return ws
}

// wheelListeners reports whether l has wheel listeners, and whether one
// of them is blocking (not passive).
func wheelListeners(l *dom.ListenerList) (any, blocking bool) {
	if l == nil || l.Len() == 0 {
		return false, false
	}
	if !l.HasType("wheel") && !l.HasType("mousewheel") {
		return false, false
	}
	for _, x := range l.All() {
		if x.Removed || x.Type != "wheel" && x.Type != "mousewheel" {
			continue
		}
		any = true
		if !x.Passive {
			blocking = true
		}
	}
	return any, blocking
}

type listenerTarget interface{ Listeners() *dom.ListenerList }

// computeWheelRegions walks the box tree: nested scroll containers,
// frames and the boxes below elements with blocking wheel listeners are
// regions; viewport-sticky boxes are noted.
func (ds *docState) computeWheelRegions(t *layout.Tree, ws *wheelState) {
	if lt, ok := ds.win.(listenerTarget); ok {
		a, b := wheelListeners(lt.Listeners())
		ws.anyWheel = ws.anyWheel || a
		ws.blockAll = ws.blockAll || b
	}
	for _, n := range []*dom.Node{&ds.doc.Node, ds.doc.DocumentElement(), ds.doc.Body()} {
		if n != nil {
			a, b := wheelListeners(n.ListenersIfAny())
			ws.anyWheel = ws.anyWheel || a
			ws.blockAll = ws.blockAll || b
		}
	}
	if ws.all || t.Root == nil {
		return
	}
	if len(ws.sticky) >= maxSticky {
		ws.all = true
	}
	root, body := ds.doc.DocumentElement(), ds.doc.Body()
	type entry struct {
		b        *layout.Box
		scroller bool // inside a nested scroll container
		fixed    bool // inside position:fixed content
		inSticky bool // inside a viewport-sticky box
		block    int  // region index of the blocking-listener subtree, -1
	}
	if len(ds.doc.ModalDialogs()) > 0 {
		ws.hasFixed = true
	}
	stack := []entry{{b: t.Root, block: -1}}
	boxes := 0
	// add appends a region and returns its index; fixed content gets a
	// second region with its viewport position right after it (and keeps
	// the document one, in case it is fixed to a transformed ancestor)
	add := func(r geom.Rect, fixed, inSticky, listener bool) int {
		if r.Empty() || !finiteRectE(r) {
			return -1
		}
		if inSticky {
			ws.stickyRegion = true
		}
		ws.regions = append(ws.regions, compRegion{r: r, listener: listener})
		i := len(ws.regions) - 1
		if fixed {
			ws.regions = append(ws.regions, compRegion{r: shiftRect(r, -ds.scrollX, -ds.scrollY), viewport: true, listener: listener})
		}
		return i
	}
	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if boxes++; boxes > maxRegionBoxes || len(ws.regions) > maxWheelRegions {
			ws.all = true
			return
		}
		b, n := e.b, e.b.Node
		scroller, fixed, inSticky, block := e.scroller, e.fixed, e.inSticky, e.block
		if n != nil && n.Type == dom.ElementNode && b.Style != nil {
			cs := b.Style
			// (overflow visible both ways: never a scroll container;
			// saves the box lookup for most elements)
			isSC := (cs.OverflowX != css.OverflowVisible || cs.OverflowY != css.OverflowVisible) && t.IsScrollContainer(n)
			if cs.Position == css.PositionFixed || (cs.PositionAnchor.Kind != css.PositionAnchorNormal && cs.PositionAnchor.Kind != css.PositionAnchorNone) {
				ws.hasFixed = true
			}
			if cs.Position == css.PositionFixed {
				fixed = true
			}
			if cs.Position == css.PositionSticky && !scroller {
				inSticky = true
				if len(ws.sticky) < maxSticky {
					ws.sticky = append(ws.sticky, n)
				}
			}
			var bb geom.Rect
			var bbOK bool
			border := func() (geom.Rect, bool) {
				if !bbOK {
					bb, bbOK = t.BorderBox(n)
					if !bbOK {
						bb = geom.Rect{}
					}
					bbOK = true
				}
				return bb, !bb.Empty()
			}
			if n != root {
				// blocking listeners on n, or on elements between n and
				// its parent box (display: contents, slots)
				blocking := false
				stop := (*dom.Node)(nil)
				if b.Parent != nil {
					stop = b.Parent.Node
				}
				for x, k := n, 0; x != nil && x != stop && x.Type == dom.ElementNode && x != root && x != body && k < 32; x, k = x.FlatTreeParent(), k+1 {
					// (root and body listeners are passive by default and
					// were checked above)
					a, bl := wheelListeners(x.ListenersIfAny())
					ws.anyWheel = ws.anyWheel || a
					if bl {
						blocking = true
						break
					}
				}
				if blocking && block < 0 {
					if r, ok := border(); ok {
						block = add(r, fixed, inSticky, true)
					}
				}
				if _, isFrame := ds.frames[n]; isFrame {
					if r, ok := border(); ok {
						add(r, fixed, inSticky, false)
					}
				}
				if !isSC && n.IsHTMLElement("select") && isListBox(n) {
					// a list box scrolls its rows on the loop (listbox.go)
					if r, ok := border(); ok {
						add(r, fixed, inSticky, false)
					}
				}
				if isSC {
					// the compositor scrolls vertical deltas only: a
					// scroller that cannot scroll vertically (a horizontal
					// carousel) chains them to the root (scrollBy), unless
					// its vertical overscroll-behavior contains them
					_, sh, _, ch := t.ScrollInfo(n)
					userY := scrollableStyle(cs.OverflowY) && sh > ch+0.5
					containY := cs.OverscrollBehaviorY != css.OverscrollBehaviorAuto
					if userY || containY {
						if r, ok := border(); ok {
							add(r, fixed, inSticky, false)
						}
					}
				}
			}
			if block >= 0 && n != root && n != body {
				// grow the subtree's region over this box
				if r, ok := border(); ok {
					reg := &ws.regions[block]
					reg.r = reg.r.Union(r)
					if fixed && block+1 < len(ws.regions) && ws.regions[block+1].viewport {
						ws.regions[block+1].r = ws.regions[block+1].r.Union(shiftRect(r, -ds.scrollX, -ds.scrollY))
					}
				}
			}
			if isSC {
				scroller = true
			}
		}
		for i := len(b.Kids) - 1; i >= 0; i-- {
			if k := b.Kids[i]; k != nil {
				stack = append(stack, entry{b: k, scroller: scroller, fixed: fixed, inSticky: inSticky, block: block})
			}
		}
	}
}

func shiftRect(r geom.Rect, dx, dy float64) geom.Rect {
	return geom.Rect{Min: geom.Pt(r.Min.X+dx, r.Min.Y+dy), Max: geom.Pt(r.Max.X+dx, r.Max.Y+dy)}
}

// vlSticky models a viewport layer whose only non-scrollbar content is
// one vertical viewport-sticky box (e.g. a sticky sidebar or sticky
// sub-header below a top banner). Its document Y is clamp(y + stickY,
// minDocY, maxDocY), so its viewport Y is docY(y) - y. Translating the
// cached vl bitmap by (vpY(y) - refY)*dpr lets the compositor scroll
// smoothly across the entire page including the unstuck-to-stuck range.
type vlSticky struct {
	on      bool
	refY    float64 // vpY at captureY
	minDocY float64 // doc Y before sticking
	maxDocY float64 // doc Y at bottom of containing block
	stickY  float64 // viewport Y while stuck
}

func (s vlSticky) vpY(y float64) float64 {
	docY := y + s.stickY
	if docY < s.minDocY {
		docY = s.minDocY
	}
	if docY > s.maxDocY {
		docY = s.maxDocY
	}
	return docY - y
}

// stickyModel checks whether the viewport layer vl is fully described by
// one unclipped vertical viewport-sticky box whose motion matches
// vlSticky over [0, maxY].
func (ds *docState) stickyModel(t *layout.Tree, ws *wheelState, vl *image.RGBA, vlAt image.Point, w, h int, dpr, maxY float64, nScroll int, segs []compSeg, captureY float64) (vlSticky, bool) {
	if ws == nil || ws.hasFixed || ws.stickyRegion || len(ws.sticky) != 1 || nScroll > 1 || len(segs) > 0 ||
		vl == nil || vl.Rect.Empty() || !(maxY > 0) || dpr != math.Trunc(dpr) {
		return vlSticky{}, false
	}
	// vl must not have been clipped by the top or bottom viewport edges
	// when captured, so translating it never reveals missing pixels
	if vlAt.Y <= 0 || vlAt.Y+vl.Rect.Dy() >= h {
		return vlSticky{}, false
	}
	n := ws.sticky[0]
	root, body := ds.doc.DocumentElement(), ds.doc.Body()
	for p, d := n.Parent, 0; p != nil && d < 1000; p, d = p.Parent, d+1 {
		if p.Type != dom.ElementNode || p == root || p == body {
			continue
		}
		if cs := ds.res.Style(p); cs != nil &&
			(cs.OverflowX != css.OverflowVisible || cs.OverflowY != css.OverflowVisible || cs.ClipPath.Kind != css.ShapeNone) {
			return vlSticky{}, false
		}
	}
	sx, sy := t.ScrollPosition(nil)
	defer t.SetScroll(nil, sx, sy)
	boxAt := func(y float64) (geom.Rect, float64, bool) {
		t.SetScroll(nil, sx, y)
		_, ay := t.ScrollPosition(nil)
		r, ok := t.BorderBox(n)
		return r, ay, ok && !r.Empty() && finiteRectE(r)
	}
	r0, _, ok0 := boxAt(0)
	r1, _, ok1 := boxAt(maxY)
	rRef, ayRef, okRef := boxAt(captureY)
	if !ok0 || !ok1 || !okRef {
		return vlSticky{}, false
	}
	minDocY, maxDocY := r0.Min.Y, r1.Min.Y
	if maxDocY < minDocY {
		return vlSticky{}, false
	}
	stickY := rRef.Min.Y - ayRef
	if maxDocY > minDocY {
		found := false
		for _, cy := range [...]float64{captureY, maxY / 2, min(maxY, 100), max(0, maxY-100), 0, maxY} {
			r, ay, ok := boxAt(cy)
			if ok && r.Min.Y > minDocY+0.5 && r.Min.Y < maxDocY-0.5 {
				stickY = r.Min.Y - ay
				found = true
				break
			}
		}
		if !found {
			return vlSticky{}, false
		}
	}
	m := vlSticky{on: true, refY: rRef.Min.Y - ayRef, minDocY: minDocY, maxDocY: maxDocY, stickY: stickY}
	clampY := func(y float64) float64 { return math.Max(0, math.Min(maxY, y)) }
	sStart := clampY(minDocY - stickY)
	sEnd := clampY(maxDocY - stickY)
	probes := [...]float64{
		0, maxY, captureY, maxY / 2,
		sStart, clampY(sStart / 2), clampY(sStart - 1), clampY(sStart + 1),
		sEnd, clampY((sEnd + maxY) / 2), clampY(sEnd - 1), clampY(sEnd + 1),
		(sStart + sEnd) / 2,
	}
	for _, ty := range probes {
		r, ay, ok := boxAt(ty)
		if !ok || math.Abs(r.Min.X-rRef.Min.X) > 1e-6 || math.Abs(r.W()-rRef.W()) > 1e-6 || math.Abs(r.H()-rRef.H()) > 1e-6 {
			return vlSticky{}, false
		}
		if math.Abs((r.Min.Y-ay)-m.vpY(ay)) > 1e-4 {
			return vlSticky{}, false
		}
	}
	return m, true
}

// maxSticky bounds the viewport-sticky elements a commit probes; past it
// every wheel event goes through the loop.
const maxSticky = 64

// stickyRange returns the root scroll offsets around the current one
// for which every viewport-sticky element stays put relative to the
// viewport or stays out of it (loop goroutine; the viewport layer
// captured at the current offset is then valid). A sticky box's
// viewport position never increases as the offset grows (it scrolls
// up, sticks, then scrolls up with the end of its containing block), so
// an element in the same state (at the same position, or below the
// viewport, or above it) at two offsets is in that state in between:
// the range is found by probing offsets (layout.Tree.SetScroll, restored
// afterwards) at doubling distances, then bisecting to half a band.
func (ds *docState) stickyRange(t *layout.Tree, nodes []*dom.Node, maxY float64) (lo, hi float64) {
	sx, sy := t.ScrollPosition(nil)
	defer t.SetScroll(nil, sx, sy)
	vh := ds.viewport().H
	const ink = float64(layout.BandMargin) // shadows and outlines around the box
	// state of an element at an offset: 1 below the viewport, 2 above
	// it, else 0 and its viewport position
	type pos struct {
		state int
		y, x  float64
	}
	at := func(y float64) []pos {
		t.SetScroll(nil, sx, y)
		_, ay := t.ScrollPosition(nil)
		out := make([]pos, len(nodes))
		for i, n := range nodes {
			r, ok := t.BorderBox(n)
			switch {
			case !ok:
				out[i] = pos{state: 3, y: math.NaN()} // never equal: no range
			case r.Min.Y-ay-ink > vh:
				out[i] = pos{state: 1}
			case r.Max.Y-ay+ink < 0:
				out[i] = pos{state: 2}
			default:
				out[i] = pos{y: r.Min.Y - ay, x: r.Min.X}
			}
		}
		return out
	}
	ref := at(sy)
	same := func(y float64) bool {
		ps := at(y)
		for i := range ps {
			if ps[i] != ref[i] {
				return false
			}
		}
		return true
	}
	const step = float64(tileBandDev) / 2
	search := func(dir float64, limit float64) float64 {
		if limit <= 0 {
			return 0
		}
		good, bad := 0.0, limit
		for d := step; ; d *= 2 {
			if d >= limit {
				if same(sy + dir*limit) {
					return limit
				}
				break
			}
			if !same(sy + dir*d) {
				bad = d
				break
			}
			good = d
		}
		for bad-good > step {
			mid := math.Round((good + bad) / 2) // whole CSS px
			if same(sy + dir*mid) {
				good = mid
			} else {
				bad = mid
			}
		}
		return good
	}
	hi = sy + search(1, maxY-sy)
	lo = sy - search(-1, sy)
	return lo, hi
}

// ScrollStats are counters of the page's threaded scrolling, for
// debugging fallbacks to the event loop (Doc.ScrollStats).
type ScrollStats struct {
	TiledFrames, DirectFrames int
	// Fallback: frames not painted from the tile cache, by reason (a
	// blur filter, fixed content overlapped by scrolling content, ...):
	// while they are, the compositor cannot scroll
	Fallback map[string]int
	// CompositorScrolls: wheel events scrolled by the compositor;
	// Declined: wheel events left to the loop, by reason
	CompositorScrolls int
	Declined          map[string]int
	// CompositorFrames presented by the compositor, Checkerboard of them
	// with bands missing (white), Stale of them showing bands of an
	// earlier layout, Animated smooth scrolls
	CompositorFrames, Checkerboard, Stale, Animated int
	// device rows composed by compositor frames, and of them the rows
	// shown with no current band: CheckerRows missing (background
	// fill), LowRows from low-resolution bands, StaleRows from bands of
	// an earlier layout
	ComposedRows, CheckerRows, LowRows, StaleRows int64
	// BlankSecs: viewport-seconds of missing area on screen (a frame's
	// missing fraction times how long it was shown); LongestBlank: the
	// longest stretch with missing area on screen
	BlankSecs    float64
	LongestBlank time.Duration
	// FlingSteps: fling raster steps (tilefling.go), with their
	// measured costs (ms): a full band, a low band, a whole step
	FlingSteps                       int
	FlingBandMS, FlingLowMS, FlingMS float64
	// Drops: commits dropped (the loop scrolled, painted without the
	// tile cache, resized, ...); LoopScrolls: root scrolls the loop made
	Drops, LoopScrolls int
	// Commits: tiled frames published for the compositor, by the reason
	// its fast path is declined ("" usable); TouchDeclined: touch
	// scrolls (Page.TouchScroll) left to the loop, by reason
	Commits, TouchDeclined map[string]int
	// Latency: wheel event to presented frame, per burst of wheel events
	Latency []WheelBurst
}

// String formats the counters on one line.
func (s ScrollStats) String() string {
	m := func(x map[string]int) string {
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var b strings.Builder
		for i, k := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s: %d", k, x[k])
		}
		return "{" + b.String() + "}"
	}
	var lat strings.Builder
	for i, b := range s.Latency {
		if i > 0 {
			lat.WriteString(", ")
		}
		fmt.Fprintf(&lat, "n%d loop%d p50 %.0f p95 %.0f max %.0f", b.N, b.Loop, b.P50, b.P95, b.Max)
	}
	return fmt.Sprintf("tiled %d direct %d fallback %s compositor scrolls %d declined %s frames %d checkerboard %d stale %d animated %d rows %d missing %d low %d stale %d blank %.3fs longest %s latency [%s]",
		s.TiledFrames, s.DirectFrames, m(s.Fallback), s.CompositorScrolls, m(s.Declined), s.CompositorFrames, s.Checkerboard, s.Stale, s.Animated,
		s.ComposedRows, s.CheckerRows, s.LowRows, s.StaleRows, s.BlankSecs, s.LongestBlank.Round(time.Millisecond), lat.String()) +
		fmt.Sprintf(" commits %s touch declined %s fling steps %d (band %.1f ms, low %.1f ms, step %.1f ms) drops %d loop scrolls %d",
			m(s.Commits), m(s.TouchDeclined), s.FlingSteps, s.FlingBandMS, s.FlingLowMS, s.FlingMS, s.Drops, s.LoopScrolls)
}

// ScrollStats returns the threaded scrolling counters of the page (loop
// goroutine: use Page.Do).
func (d *Doc) ScrollStats() ScrollStats {
	if d.ds == nil {
		return ScrollStats{}
	}
	p := d.ds.p
	ts := &p.tiles.stats
	st := ScrollStats{TiledFrames: ts.frames, DirectFrames: ts.direct, Fallback: maps.Clone(ts.fallback)}
	fc := p.tiles.fling
	st.FlingSteps, st.FlingBandMS, st.FlingLowMS, st.FlingMS = ts.flingSteps, fc.band*1000, fc.low*1000, fc.step*1000
	cp := &p.comp
	cp.mu.Lock()
	st.CompositorScrolls = cp.stats.fast + cp.stats.acked
	st.Declined = maps.Clone(cp.stats.declined)
	st.CompositorFrames, st.Checkerboard, st.Stale, st.Animated = cp.stats.frames, cp.stats.checker, cp.stats.stale, cp.stats.animated
	st.ComposedRows, st.CheckerRows, st.LowRows, st.StaleRows = cp.stats.rows, cp.stats.missRows, cp.stats.lowRows, cp.stats.staleRows
	st.BlankSecs, st.LongestBlank = cp.stats.blank, cp.stats.blankLongest
	st.Commits, st.TouchDeclined = maps.Clone(cp.stats.commits), maps.Clone(cp.stats.touchDeclined)
	st.Drops, st.LoopScrolls = cp.stats.drops, cp.stats.loopScrolls
	if s := &cp.stats; s.shownFrac > 0 && !s.shownAt.IsZero() {
		// (missing area still on screen)
		now := time.Now()
		st.BlankSecs += s.shownFrac * now.Sub(s.shownAt).Seconds()
		st.LongestBlank = max(st.LongestBlank, now.Sub(s.blankSince))
	}
	cp.lat.flush()
	st.Latency = slices.Clone(cp.lat.bursts)
	cp.mu.Unlock()
	return st
}
