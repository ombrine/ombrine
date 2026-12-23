package engine

import (
	"image"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/imagecodec"
	"browser/internal/geom"
)

// Animated images (GIF, APNG, animated WebP).
//
// Every frame is decoded up front (within a per-image and per-document
// pixel budget). The image handed to layout and canvas is a display buffer
// whose pixels are replaced with the current frame, so advancing a frame
// needs no relayout: the engine repaints only the boxes of the <img>
// elements showing the animation (the whole viewport if the image is also
// used as a CSS background). Frame timers follow browser behaviour: delays
// of 10ms or less play at 100ms, the loop count is honored, and animations
// pause while the page is hidden.

const (
	// maxAnimFramePixels bounds the composed frames of one animation
	// (4 bytes each); larger animations show their first frame only.
	maxAnimFramePixels = 40_000_000
	// maxDocAnimPixels bounds all animations of one document.
	maxDocAnimPixels = 100_000_000
	maxAnimFrames    = 2000
	minFrameDelay    = 10 * time.Millisecond
	defaultDelay     = 100 * time.Millisecond
)

type animState struct {
	frames []*image.RGBA
	delays []time.Duration
	loops  int // 0 forever, n > 0 play n times, -1 once
	buf    *image.RGBA

	cur     int       // frame index of the timeline
	shown   int       // frame index currently copied into buf
	plays   int       // completed iterations
	next    time.Time // when the next frame is due
	done    bool      // finished its loop count
	running bool
}

// frameDelay applies the browser rule for tiny delays.
func frameDelay(d time.Duration) time.Duration {
	if d <= minFrameDelay {
		return defaultDelay
	}
	return d
}

// decodeAnimated decodes all frames of an animated image. It returns nil
// for still images, unsupported formats or when the budget is exhausted
// (the caller then decodes the first frame only).
func decodeAnimated(b []byte, budget *atomic.Int64) *animState {
	return decodeAnimatedLimit(b, budget, maxAnimFramePixels)
}

// decodeAnimatedLimit is decodeAnimated with a smaller frame pixel limit
// (the decoded-memory budget, imagebudget.go).
func decodeAnimatedLimit(b []byte, budget *atomic.Int64, maxPixels int64) *animState {
	head := b
	if len(head) > 64 {
		head = head[:64]
	}
	switch imagecodec.Sniff(head) {
	case imagecodec.FormatGIF, imagecodec.FormatPNG, imagecodec.FormatWebP:
	default:
		return nil
	}
	if !maybeAnimated(b) {
		return nil
	}
	limit := min(int64(maxAnimFramePixels), maxPixels)
	if budget != nil {
		if left := maxDocAnimPixels - budget.Load(); left < limit {
			limit = left
		}
	}
	if limit <= 0 {
		return nil
	}
	a, _, err := imagecodec.DecodeAllBytes(b, imagecodec.Options{Limits: imagecodec.Limits{
		MaxPixels: maxImagePixels, MaxWidth: maxImageDim, MaxHeight: maxImageDim, MaxInputBytes: 64 << 20,
		MaxFrames: maxAnimFrames, MaxTotalFramePixels: limit,
	}})
	if err != nil || a == nil || len(a.Frames) < 2 || a.Width <= 0 || a.Height <= 0 {
		return nil
	}
	px := int64(a.Width) * int64(a.Height) * int64(len(a.Frames)+1)
	if budget != nil && budget.Add(px) > maxDocAnimPixels {
		budget.Add(-px)
		return nil
	}
	st := &animState{frames: a.Frames, loops: a.LoopCount}
	st.delays = make([]time.Duration, len(a.Frames))
	for i := range st.delays {
		var d time.Duration
		if i < len(a.Delays) {
			d = a.Delays[i]
		}
		st.delays[i] = frameDelay(d)
	}
	f0 := a.Frames[0]
	st.buf = image.NewRGBA(f0.Rect)
	copy(st.buf.Pix, f0.Pix)
	return st
}

// maybeAnimated is a cheap container check so still images skip the
// all-frames decoder: GIFs with more than one image descriptor, PNGs with
// an acTL chunk, WebPs with an ANIM chunk.
func maybeAnimated(b []byte) bool {
	if len(b) < 16 {
		return false
	}
	switch {
	case string(b[:3]) == "GIF":
		n := 0
		for i := 0; i+1 < len(b); i++ {
			// graphic control extension (21 F9) precedes each frame
			if b[i] == 0x21 && b[i+1] == 0xF9 {
				n++
				if n > 1 {
					return true
				}
			}
		}
		return false
	case string(b[1:4]) == "PNG":
		// acTL must appear before the first IDAT
		for i := 8; i+8 <= len(b); {
			l := int(b[i])<<24 | int(b[i+1])<<16 | int(b[i+2])<<8 | int(b[i+3])
			typ := string(b[i+4 : i+8])
			if typ == "acTL" {
				return true
			}
			if typ == "IDAT" || l < 0 || l > len(b) {
				return false
			}
			i += 12 + l
		}
		return false
	case string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		lim := len(b)
		if lim > 4096 {
			lim = 4096
		}
		for i := 12; i+4 <= lim; i++ {
			if string(b[i:i+4]) == "ANIM" {
				return true
			}
		}
	}
	return false
}

// startAnimation registers a decoded animation with the document.
func (ds *docState) startAnimation(e *imgEntry) {
	a := e.anim
	if a == nil || a.running {
		return
	}
	a.running = true
	a.next = time.Now().Add(a.delays[0])
	ds.anims = append(ds.anims, e)
}

// nextAnimation returns the time of the next due animation frame.
func (ds *docState) nextAnimation() (time.Time, bool) {
	if ds.p.hidden || len(ds.anims) == 0 {
		return time.Time{}, false
	}
	var t time.Time
	ok := false
	for _, e := range ds.anims {
		if a := e.anim; !a.done && (!ok || a.next.Before(t)) {
			t, ok = a.next, true
		}
	}
	return t, ok
}

// advanceAnimations moves every due animation to its next frame and
// records the region to repaint. It returns true if a frame changed.
func (ds *docState) advanceAnimations(now time.Time) bool {
	if ds.p.hidden || len(ds.anims) == 0 {
		return false
	}
	changed := false
	live := ds.anims[:0]
	for _, e := range ds.anims {
		a := e.anim
		if a.done {
			if a.cur != a.shown {
				live = append(live, e) // last frame not painted yet
			}
			continue
		}
		live = append(live, e)
		if a.next.After(now) {
			continue
		}
		steps := 0
		for !a.done && !a.next.After(now) && steps < len(a.frames) {
			steps++
			a.cur++
			if a.cur >= len(a.frames) {
				a.plays++
				if a.loops != 0 && (a.loops < 0 || a.plays >= a.loops) {
					// stay on the last frame
					a.cur = len(a.frames) - 1
					a.done = true
					break
				}
				a.cur = 0
			}
			a.next = a.next.Add(a.delays[a.cur])
		}
		if a.next.Before(now) {
			// fell behind (hidden, busy loop): resynchronize
			a.next = now.Add(a.delays[a.cur])
		}
		if a.cur != a.shown {
			changed = true
			ds.markAnimDirty(e)
		}
	}
	clear(ds.anims[len(live):])
	ds.anims = live
	return changed
}

// markAnimDirty adds what shows e to the repaint region: the boxes of
// the <img> elements, and the display items of the elements that use it
// as a CSS image (layout.Tree.NodeInk). A frame change outside the
// viewport only invalidates cached tiles (at the next frame, animOff):
// it asks for no frame, so offscreen and hidden animations cost no
// painting.
func (ds *docState) markAnimDirty(e *imgEntry) {
	if ds.tree == nil {
		ds.animFull = true
		return
	}
	if e.bgUse {
		r, ok := ds.bgAnimRect(e)
		if !ok {
			ds.animFull = true
			return
		}
		ds.addAnimRect(r)
	}
	for n := range ds.imgNodesOf(e.url) {
		if !n.IsConnected() {
			continue
		}
		if r, ok := ds.tree.BorderBox(n); ok && !r.Empty() {
			ds.addAnimRect(r)
		}
	}
}

// maxBgNodes bounds the elements tracked per image used as a CSS image.
const maxBgNodes = 64

// addAnimRect records document rectangle r as showing a changed
// animation frame: in the repaint region when it is in the viewport,
// else as tiles to invalidate.
func (ds *docState) addAnimRect(r geom.Rect) {
	if r.Empty() {
		return
	}
	vp := ds.viewport()
	view := geom.RectXYWH(ds.scrollX, ds.scrollY, vp.W, vp.H)
	if r.Max.X <= view.Min.X || r.Min.X >= view.Max.X || r.Max.Y <= view.Min.Y || r.Min.Y >= view.Max.Y {
		if len(ds.animOff) >= 64 {
			u := ds.animOff[0]
			for _, o := range ds.animOff[1:] {
				u = u.Union(o)
			}
			ds.animOff = append(ds.animOff[:0], u)
		}
		ds.animOff = append(ds.animOff, r)
		return
	}
	if ds.animRect.Empty() {
		ds.animRect = r
	} else {
		ds.animRect = ds.animRect.Union(r)
	}
	ds.animPending = true
}

// bgAnimRect returns the document region showing e as a CSS image (ok is
// false when it is not known: too many users, SVG content, which paints
// outside the display items, or elements with boxes but no items).
func (ds *docState) bgAnimRect(e *imgEntry) (geom.Rect, bool) {
	if e.bgMany {
		return geom.Rect{}, false
	}
	nodes := make(map[*dom.Node]bool, len(e.bgNodes))
	for n := range e.bgNodes {
		if !n.IsConnected() {
			delete(e.bgNodes, n)
			continue
		}
		for a, d := n, 0; a != nil; a, d = a.Parent, d+1 {
			if a.Namespace == dom.NamespaceSVG || d > 4096 {
				return geom.Rect{}, false // inline SVG, foreignObject content
			}
		}
		nodes[n] = true
	}
	if len(nodes) == 0 {
		return geom.Rect{}, true
	}
	u, found := ds.tree.NodeInk(nodes)
	for n := range nodes {
		if found[n] {
			continue
		}
		if _, ok := ds.tree.BorderBox(n); ok {
			return geom.Rect{}, false
		}
	}
	return u, true
}

// syncAnimBuffers copies the current frame of every animation into its
// display buffer (right before painting).
func (ds *docState) syncAnimBuffers() {
	for _, e := range ds.anims {
		a := e.anim
		if a.cur != a.shown && a.cur < len(a.frames) {
			f := a.frames[a.cur]
			if len(f.Pix) == len(a.buf.Pix) {
				copy(a.buf.Pix, f.Pix)
			}
			a.shown = a.cur
		}
	}
}

// resumeAnimations restarts frame timers after the page became visible.
func (ds *docState) resumeAnimations() {
	now := time.Now()
	for _, e := range ds.anims {
		if a := e.anim; !a.done {
			a.next = now.Add(a.delays[a.cur])
		}
	}
}

// takeAnimDirty returns the pending animation repaint: full reports that
// the whole viewport must be repainted, otherwise r (document
// coordinates) is the union of the animated boxes.
func (ds *docState) takeAnimDirty() (r geom.Rect, full, pending bool) {
	r, full, pending = ds.animRect, ds.animFull, ds.animPending || ds.animFull
	ds.animRect, ds.animFull, ds.animPending = geom.Rect{}, false, false
	if tc := &ds.p.tiles; tc.ds == ds {
		for _, o := range ds.animOff {
			tc.invalidate(o)
		}
	}
	ds.animOff = ds.animOff[:0]
	return
}
