package engine

import (
	"image"
	"sync"
	"time"

	"browser/imagecodec"
	"browser/internal/geom"
)

// Animation frames decoded on demand.
//
// Composed frames are large (width x height x 4 bytes each) and an
// animation may have hundreds of them, so only small animations keep them
// all (animKeepBytes each, animKeepDocBytes per document). A larger one
// keeps its encoded data and an incremental decoder
// (imagecodec.AnimDecoder) that composes the frames in order on one
// canvas, exactly as the decode on arrival did (anim.go), and holds:
//
//   - its display buffer (what layout, paint and canvas read), always;
//   - while it plays near the viewport, the decoder's canvas (and the
//     saved canvas of an animation with a frame disposed to the previous
//     one): two or three frames in all.
//
// The frame timeline does not change: frames are due by their delays
// whatever the decoder does (advanceAnimations). The decoder runs ahead of
// it on a worker goroutine, one job at a time per animation, admitted by
// the decode scheduler (decodesched.go): when a frame is copied into the
// display buffer (syncAnimBuffers, right before painting), the next one
// is decoded, so it is ready when it is due. A frame that is not ready
// when it is due leaves the previous one shown, and is painted when its
// job ends; a decoder slower than the timeline shows the frames it gets
// to. When the animation starts over, so does the decoder.
//
// An animation that shows nowhere near the viewport for animIdle, or
// whose page is hidden or in the back/forward cache, gives its canvas
// back (its display buffer keeps the frame shown); when it shows again
// the decoder starts from the first frame and catches up with the
// timeline on the worker.

const (
	// animKeepDocBytes bounds the frames kept by the small animations of
	// one document; further animations decode on demand.
	animKeepDocBytes = 8 << 20
)

var (
	// animKeepBytes: an animation whose composed frames take at most this
	// keeps them all (tests change it).
	animKeepBytes = newAtomicInt64(1 << 20)
	// animIdle: how long after its last frame change near the viewport
	// an animation keeps its decoder's canvas (ns; tests change it).
	animIdle = newAtomicInt64(int64(2 * time.Second))
)

// animNearAgain is how long a paint trusts the last check that an
// animation shows near the viewport.
const animNearAgain = 200 * time.Millisecond

// animDecoder is the frame source of an animation decoded on demand.
type animDecoder struct {
	size   int64 // canvas memory the decoder holds while it works
	work   int64 // working memory admitted per job (decodesched.go)
	orient int   // EXIF orientation (1..8) applied when copying into buf

	// loop goroutine
	charged int64 // bytes charged to the image budget for the canvas
	// seen: when a frame change of the animation last showed near the
	// viewport (zero: never, so an animation that arrives away from it
	// gives its canvas back at its first frame change)
	seen time.Time
	// used: when script last read the pixels (canvas drawImage,
	// createImageBitmap, texImage2D): for animIdle after it the
	// animation counts as showing, wherever its elements are
	used   time.Time
	failed bool // a frame failed to decode: the frame shown stays

	// mu guards the fields below. A job (worker goroutine) works on d
	// and on the pixels of its canvas without the lock while busy is
	// set; the loop touches them only when it is not. The job publishes
	// canvas and have when it ends.
	mu     sync.Mutex
	busy   bool        // a job runs
	wake   bool        // the loop waits for the job: it posts a task when it ends
	drop   bool        // the canvas is to be released when the job ends
	bad    bool        // a job could not decode a frame
	canvas *image.RGBA // d's canvas, showing frame have
	have   int         // -1: nothing decoded

	d *imagecodec.AnimDecoder
}

// chargedBytes is what the animation is charged in the image budget: the
// display buffer and its frames, or its decoder's canvas.
func (a *animState) chargedBytes() int64 {
	n := int64(len(a.buf.Pix))
	if a.dec != nil {
		return n + a.dec.charged
	}
	return n * int64(len(a.frames)+1)
}

// nextFrame returns the frame that follows the current one on the
// timeline (ok is false when the animation ends on the current one).
func (a *animState) nextFrame() (int, bool) {
	if a.done {
		return 0, false
	}
	if a.cur+1 < a.n {
		return a.cur + 1, true
	}
	if a.loops != 0 && (a.loops < 0 || a.plays+1 >= a.loops) {
		return 0, false
	}
	return 0, true
}

// animNearRect reports whether document rectangle r is within a viewport
// height of what ds shows (its frame element likewise in the documents
// that embed it): where an animation is worth decoding ahead.
func (ds *docState) animNearRect(r geom.Rect) bool {
	if r.Empty() {
		return false
	}
	for d, depth := ds, 0; d != nil && depth < 64; depth++ {
		vp := d.viewport()
		if r.Max.Y < d.scrollY-vp.H || r.Min.Y > d.scrollY+2*vp.H || r.Max.X < d.scrollX-vp.W || r.Min.X > d.scrollX+2*vp.W {
			return false
		}
		par := d.parent
		if par == nil || par.tree == nil || d.frameEl == nil {
			break
		}
		fr, ok := par.tree.BorderBox(d.frameEl)
		if !ok {
			break
		}
		r, d = fr, par
	}
	return true
}

// animNear reports whether e shows near the viewport (true when where it
// shows is not known).
func (ds *docState) animNear(e *imgEntry) bool {
	if ds.tree == nil {
		return true
	}
	if e.bgUse {
		r, ok := ds.bgAnimRect(e)
		if !ok || ds.animNearRect(r) {
			return true
		}
	}
	for n := range ds.imgNodesOf(e.url) {
		if !n.IsConnected() {
			continue
		}
		if r, ok := ds.tree.BorderBox(n); ok && ds.animNearRect(r) {
			return true
		}
	}
	return false
}

// animFrameDue runs when the timeline moved e to a frame that is not
// shown yet (advanceAnimations): near the viewport its decoder is put to
// work, away from it the decoder's canvas is given back after a while.
func (ds *docState) animFrameDue(e *imgEntry, near bool, now time.Time) {
	d := e.anim.dec
	if near || now.Sub(d.used) < time.Duration(animIdle.Load()) {
		d.seen = now
		ds.pumpAnim(e)
		return
	}
	ds.animIdleCheck(e, now)
}

// animScriptUse records that script reads the pixels of e, an animation
// decoded on demand (imageFor). The frame it gets is the one shown at the
// last paint, as for every animation; one that was away from the viewport
// catches up with its timeline from here on.
func (ds *docState) animScriptUse(e *imgEntry) {
	d := e.anim.dec
	now := time.Now()
	idle := now.Sub(d.used) > animNearAgain
	d.used = now
	if idle {
		ds.pumpAnim(e)
	}
}

// animIdleCheck gives the decoder's canvas back when e has not shown near
// the viewport for animIdle.
func (ds *docState) animIdleCheck(e *imgEntry, now time.Time) {
	if d := e.anim.dec; d.charged > 0 && now.Sub(d.seen) > time.Duration(animIdle.Load()) {
		ds.releaseAnimCanvas(e)
	}
}

// animFinished drops the decoder of an animation that shows its last
// frame for good.
func (ds *docState) animFinished(e *imgEntry) {
	ds.releaseAnimCanvas(e)
	// (the encoded data goes with it; a job that still runs keeps its
	// own reference and frees the canvas when it ends)
	e.anim.dec = nil
}

// syncAnimDecoded copies the frame e's decoder holds into the display
// buffer if it is the one to show, and puts the decoder to work on the
// next (syncAnimBuffers: right before painting).
func (ds *docState) syncAnimDecoded(e *imgEntry) {
	a := e.anim
	d := a.dec
	if a.cur == a.shown {
		return
	}
	d.mu.Lock()
	if d.busy {
		d.wake = true // painted when the job ends (animJobDone)
		d.mu.Unlock()
		return
	}
	// the frame of the timeline; or, when the decoder is behind it, the
	// frame it got to (never one decoded ahead)
	if d.have >= 0 && d.have != a.shown && d.canvas != nil {
		if nx, ok := a.nextFrame(); d.have == a.cur || !ok || nx != d.have {
			src := d.canvas
			if d.orient > 1 {
				src = imagecodec.OrientRGBA(src, d.orient)
			}
			if len(src.Pix) == len(a.buf.Pix) {
				copy(a.buf.Pix, src.Pix)
				a.shown = d.have
			}
		}
	}
	d.mu.Unlock()
	if now := time.Now(); now.Sub(d.seen) > animNearAgain {
		if now.Sub(d.used) >= time.Duration(animIdle.Load()) && !ds.animNear(e) {
			return
		}
		d.seen = now
	}
	ds.pumpAnim(e)
}

// pumpAnim starts the decode job e needs, if any: the frame of the
// timeline when it is not shown and not decoded, else the frame after it.
func (ds *docState) pumpAnim(e *imgEntry) {
	a := e.anim
	d := a.dec
	if d == nil || d.failed || ds.unloaded || ds.p.hidden || ds.bf.frozen {
		return
	}
	d.mu.Lock()
	busy, have, canvas := d.busy, d.have, d.canvas
	d.mu.Unlock()
	if busy {
		return // (only this goroutine starts jobs)
	}
	target, wake := -1, false
	if a.cur != a.shown {
		if have == a.cur {
			return // waits for the paint that shows it
		}
		target, wake = a.cur, true
	} else if nx, ok := a.nextFrame(); ok && have != nx {
		target = nx
	}
	if target < 0 || target >= a.n {
		return
	}
	if d.charged == 0 {
		// the canvas was given back: charged again before it is made
		if !ds.reserveImageBytes(d.size) && !(ds.p.makeImageRoom(d.size, e) && ds.reserveImageBytes(d.size)) {
			return // no room: the frame shown stays; tried again at the next frame
		}
		d.charged = d.size
		e.cost += d.size
	}
	d.mu.Lock()
	d.busy, d.wake, d.drop = true, wake, false
	d.mu.Unlock()
	go ds.animJob(e, d, have, canvas, target, &ds.p.mem, ds.decodeStop(false))
}

// animJob decodes up to frame target on a worker goroutine; the canvas
// shows frame have when it starts.
func (ds *docState) animJob(e *imgEntry, d *animDecoder, have int, canvas *image.RGBA, target int, pm *pageMem, stop func() bool) {
	bad := false
	func() {
		defer func() {
			if recover() != nil {
				bad, have, canvas = true, -1, nil
			}
		}()
		t, ok := acquireDecode(pm, d.work, stop)
		if !ok {
			return
		}
		defer t.release()
		have, canvas, ok = d.seek(have, canvas, target, stop)
		bad = !ok
	}()
	d.mu.Lock()
	if d.drop {
		// released while the job ran (releaseAnimCanvas gave the bytes
		// back; no task is needed, a frozen document would not run it)
		d.d.Release()
		have, canvas, d.drop = -1, nil, false
	}
	d.busy = false
	d.have, d.canvas = have, canvas
	if bad {
		d.bad = true
	}
	wake := d.wake || d.bad
	d.wake = false
	d.mu.Unlock()
	if wake {
		// (a task that cannot be queued is made up for by the next
		// frame of the timeline)
		ds.post("networking", func() { ds.animJobDone(e) })
	}
}

// seek composes the frames up to target on the canvas, which shows frame
// have: from the first frame when the canvas is past target (the
// animation started over) or empty. It returns the frame the canvas shows
// then; ok is false if a frame did not decode. A stopped seek (the
// document went away) just ends. Only the job that holds d calls it.
func (d *animDecoder) seek(have int, canvas *image.RGBA, target int, stop func() bool) (int, *image.RGBA, bool) {
	if have < 0 || target <= have {
		d.d.Rewind()
		have, canvas = -1, nil
	}
	for have < target {
		if stop() {
			break
		}
		f, _, err := d.d.Next()
		if f == nil || err != nil {
			// (every frame decoded when the image arrived: not expected)
			d.d.Release()
			return -1, nil, false
		}
		have++
		canvas = f
	}
	return have, canvas, true
}

// animJobDone runs on the loop after a job the loop waited for.
func (ds *docState) animJobDone(e *imgEntry) {
	a := e.anim
	if a == nil || a.dec == nil || ds.unloaded {
		return
	}
	d := a.dec
	d.mu.Lock()
	busy, bad, have := d.busy, d.bad, d.have
	d.mu.Unlock()
	if busy {
		return // a later job runs: its end is handled then
	}
	if bad {
		d.failed = true
	}
	if bad || ds.p.hidden || ds.bf.frozen {
		ds.releaseAnimCanvas(e)
		if a.done && a.cur == a.shown {
			a.dec = nil // finished while the job ran (animFinished)
		}
		return
	}
	if a.cur == a.shown {
		return
	}
	nx, ok := a.nextFrame()
	if have == a.cur || have >= 0 && have != a.shown && (!ok || nx != have) {
		ds.markAnimDirty(e) // the paint it asks for shows the frame
		return
	}
	ds.pumpAnim(e)
}

// releaseAnimCanvas gives back the canvas of e's decoder: its bytes in
// the budget at once, the memory when the job that runs (if one does)
// ends, within its admitted working memory. The display buffer keeps the
// frame shown; the decoder starts from the first frame when it is needed
// again.
func (ds *docState) releaseAnimCanvas(e *imgEntry) {
	a := e.anim
	if a == nil || a.dec == nil {
		return
	}
	d := a.dec
	d.mu.Lock()
	if d.busy {
		d.drop = true // the job frees the canvas when it ends (animJob)
	} else {
		d.d.Release()
		d.canvas, d.have, d.drop = nil, -1, false
	}
	d.mu.Unlock()
	if d.charged > 0 {
		ds.releaseImageBytes(d.charged)
		e.cost -= d.charged
		d.charged = 0
		ds.p.mem.relGen++
	}
}

// releaseAnimCanvases gives back the decoder canvases of every animation
// of ds: for a document that is not painted (hidden page, back/forward
// cache, memory pressure). Each animation keeps the frame it shows.
func (ds *docState) releaseAnimCanvases() {
	for _, e := range ds.anims {
		ds.releaseAnimCanvas(e)
	}
}

// animStats reports the animations of ds decoded on demand and the bytes
// their decoders are charged (tests, diagnostics).
func (ds *docState) animStats() (onDemand int, canvasBytes int64) {
	for _, e := range ds.anims {
		if a := e.anim; a != nil && a.dec != nil {
			onDemand++
			canvasBytes += a.dec.charged
		}
	}
	return
}
