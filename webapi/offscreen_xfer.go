package webapi

// OffscreenCanvas transfer and placeholder presentation.
//
// canvas.transferControlToOffscreen() returns an OffscreenCanvas whose
// frames show in the <canvas> (the placeholder). The two are joined by an
// offscreenLink, a goroutine-safe mailbox: whoever owns the
// OffscreenCanvas (the placeholder's window, a dedicated worker it was
// transferred to, or a worker that one passed it on to) commits frames
// into it, and the placeholder's window paints the latest committed frame.
//
// Commits happen after the task, timer pass or animation frame callbacks
// that drew (or resized the canvas): a worker's event loop calls
// flushOffscreen after each of them (worker_scope.go runLoop), so a
// worker drawing in requestAnimationFrame presents once per worker frame;
// a window queues one flush task. A commit copies the context's bitmap
// (2D, ImageBitmapRenderingContext) or presents the WebGL drawing buffer
// (webgl Present: preserveDrawingBuffer semantics) into a link buffer, so
// the owner never shares memory it keeps drawing into. The placeholder's
// window gets a task that applies a new size to the element's width and
// height attributes (as Chromium does: layout sizes it from them) and
// asks for a repaint; CanvasBitmap then returns the latest frame. The
// frame carries the origin-clean flag of the context that drew it:
// reading the placeholder (drawImage, createImageBitmap, toDataURL) taints
// or throws like reading the OffscreenCanvas would.
//
// Buffers: at most maxLinkBuffers per link (one being written, the latest
// frame and one per reader still using an older frame), reused while the
// size stays, charged to the page's canvas budget (canvasShared). A
// buffer handed to a reader stays untouched until that reader grabs again
// (the paint contract of CanvasBitmap: valid for the current paint).
// Closing the placeholder's window frees every buffer and drops later
// commits; closing the owner (worker terminate/close, navigation) frees
// the spare buffers and keeps the last frame on screen, as Chromium does.
//
// Transfer (structured clone with a transfer list, clone.go): an
// OffscreenCanvas with a rendering context cannot be transferred
// (InvalidStateError) and a detached one is a DataCloneError; the
// transferred one is detached (width and height 0, getContext and the
// other methods throw InvalidStateError). The receiving realm must be in
// the sender's agent cluster (else messageerror), with or without a
// placeholder.
//
// PlaceholderFeed is the hook for a compositor that wants to show new
// frames without the page's event loop: see its comment.

import (
	"image"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"weak"

	"browser/canvas"
	"browser/dom"
	"browser/js"
)

// Readers of a link's frames: the placeholder window's goroutine (paint
// through CanvasBitmap and synchronous readers) and an optional
// compositor (PlaceholderFeed).
const (
	linkReaderPage = iota
	linkReaderCompositor
	linkReaders
)

// maxLinkBuffers bounds a link's buffers: one being written, the latest
// frame and one older frame per reader.
const maxLinkBuffers = linkReaders + 2

// canvasShared is a page's canvas budget, shared by its window and the
// dedicated workers it starts (nested ones included): each realm publishes
// the pixels of its live canvas bitmaps (reservePixels), placeholder link
// buffers and temporary filter/shadow layers reserve/release directly, and
// ImageData backing stores hold a canvasCharge released by runtime.AddCleanup.
// Goroutine-safe.
type canvasShared struct {
	px        atomic.Int64
	cleanupPx atomic.Int64 // subset held by runtime.AddCleanup charges

	mu      sync.Mutex
	changed chan struct{} // closed and replaced when a cleanup releases pixels
}

// reserve charges n pixels if they fit in the budget.
func (b *canvasShared) reserve(n int64) bool {
	if b == nil || n <= 0 {
		return true
	}
	limit := canvasBudget.Load()
	if n > limit {
		return false
	}
	if b.px.Add(n) > limit {
		b.px.Add(-n)
		return false
	}
	return true
}

// release returns n pixels.
func (b *canvasShared) release(n int64) {
	if b != nil && n != 0 {
		b.px.Add(-n)
	}
}

func (b *canvasShared) notify() {
	b.mu.Lock()
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	b.mu.Unlock()
}

func (b *canvasShared) changeChan() <-chan struct{} {
	b.mu.Lock()
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	ch := b.changed
	b.mu.Unlock()
	return ch
}

// canvasCharge tracks a pixel charge in a page's canvasShared budget
// until released explicitly or by runtime.AddCleanup when its backing
// buffer is collected.
type canvasCharge struct {
	b       *canvasShared
	n       int64
	cleanup bool
	done    atomic.Bool
}

func (c *canvasCharge) release() {
	if c == nil || !c.done.CompareAndSwap(false, true) {
		return
	}
	b := c.b
	if b == nil || c.n == 0 {
		return
	}
	b.px.Add(-c.n)
	if c.cleanup {
		b.cleanupPx.Add(-c.n)
		b.notify()
	}
}

// attach binds the lifetime of c to buf's backing array.
func (c *canvasCharge) attach(buf []byte) {
	if c == nil {
		return
	}
	if len(buf) == 0 {
		c.release()
		return
	}
	runtime.AddCleanup(&buf[0], (*canvasCharge).release, c)
}

// offscreenLink joins a placeholder <canvas> and its OffscreenCanvas.
type offscreenLink struct {
	page    *Window   // the placeholder's window (only Post is used off its goroutine)
	node    *dom.Node // the placeholder (page goroutine only)
	cluster string    // the page's agent cluster
	budget  *canvasShared

	mu     sync.Mutex
	frame  *image.RGBA // latest committed pixels; nil: transparent
	fw, fh int         // committed canvas size
	clean  bool        // origin-clean flag of the committed frame
	seq    uint64      // commits so far
	inUse  [linkReaders]*image.RGBA
	pool   []*image.RGBA // free buffers
	nbuf   int           // buffers allocated
	px     int64         // their pixels (charged to budget)
	pw, ph int           // size last applied to the placeholder
	dead   bool          // the page closed: commits are dropped
	posted bool          // a present task is queued on the page
	notify func()        // PlaceholderFeed.SetNotify
}

// newOffscreenLink links the placeholder n of window w (w's goroutine).
func (w *Window) newOffscreenLink(n *dom.Node, width, height int) *offscreenLink {
	l := &offscreenLink{page: w, node: n, cluster: w.agentClusterKey(), budget: w.cv.shared,
		fw: width, fh: height, pw: width, ph: height, clean: true}
	cv := w.cv
	if len(cv.links) >= 64 {
		live := cv.links[:0]
		for _, wp := range cv.links {
			if wp.Value() != nil {
				live = append(live, wp)
			}
		}
		clear(cv.links[len(live):])
		cv.links = live
	}
	cv.links = append(cv.links, weak.Make(l))
	return l
}

// takeLocked returns a buffer of the given size for the next frame: a
// free one, or a new one within the buffer cap and the budget. ok is
// false when every buffer is busy (the frame is skipped).
func (l *offscreenLink) takeLocked(w, h int) (buf *image.RGBA, ok bool) {
	for len(l.pool) > 0 {
		b := l.pool[len(l.pool)-1]
		l.pool[len(l.pool)-1] = nil
		l.pool = l.pool[:len(l.pool)-1]
		if b.Rect.Dx() == w && b.Rect.Dy() == h {
			return b, true
		}
		l.freeLocked(b)
	}
	if l.nbuf >= maxLinkBuffers {
		return nil, false
	}
	n := int64(w) * int64(h)
	if bitmapPixels(w, h) == 0 || !l.budget.reserve(n) {
		return nil, true // over budget: the frame shows transparent
	}
	l.nbuf++
	l.px += n
	return image.NewRGBA(image.Rect(0, 0, w, h)), true
}

// freeLocked drops a buffer.
func (l *offscreenLink) freeLocked(b *image.RGBA) {
	n := int64(b.Rect.Dx()) * int64(b.Rect.Dy())
	l.nbuf--
	l.px -= n
	l.budget.release(n)
}

// usedLocked reports whether a reader still uses b.
func (l *offscreenLink) usedLocked(b *image.RGBA) bool {
	for _, u := range l.inUse {
		if u == b {
			return true
		}
	}
	return false
}

// releaseLocked returns a buffer no longer the latest frame to the pool
// unless a reader still uses it.
func (l *offscreenLink) releaseLocked(b *image.RGBA) {
	if b == nil || b == l.frame || l.usedLocked(b) {
		return
	}
	l.pool = append(l.pool, b)
}

// commit publishes a frame (owner goroutine): src (may be nil: a
// transparent frame) for a canvas of size w×h.
func (l *offscreenLink) commit(src *image.RGBA, w, h int, clean bool) {
	sw, sh := 0, 0
	if src != nil {
		sw, sh = src.Rect.Dx(), src.Rect.Dy()
	}
	l.mu.Lock()
	if l.dead {
		l.mu.Unlock()
		return
	}
	var buf *image.RGBA
	if sw > 0 && sh > 0 {
		var ok bool
		if buf, ok = l.takeLocked(sw, sh); !ok {
			l.mu.Unlock()
			return
		}
	}
	l.mu.Unlock()
	if buf != nil {
		copyRGBA(buf, src)
	}
	l.mu.Lock()
	if l.dead { // close released every buffer, this one included
		l.mu.Unlock()
		return
	}
	old := l.frame
	l.frame, l.fw, l.fh, l.clean = buf, w, h, clean
	l.seq++
	l.releaseLocked(old)
	notify := l.notify
	post := !l.posted && (notify == nil || w != l.pw || h != l.ph)
	if post {
		l.posted = true
	}
	l.mu.Unlock()
	if notify != nil {
		notify()
	}
	if post {
		l.page.Post("canvas", l.present)
	}
}

// grab returns the latest frame for a reader and marks it in use until
// that reader's next grab (goroutine-safe).
func (l *offscreenLink) grab(reader int) (img *image.RGBA, w, h int, clean bool, seq uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	prev := l.inUse[reader]
	l.inUse[reader] = l.frame
	if prev != nil && prev != l.frame && !l.dead {
		l.releaseLocked(prev)
	}
	return l.frame, l.fw, l.fh, l.clean, l.seq
}

// snapshot returns a copy of the latest frame (nil when transparent), its
// canvas size and origin-clean flag.
func (l *offscreenLink) snapshot() (img *image.RGBA, w, h int, clean bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frame != nil {
		img = cloneRGBA(l.frame)
	}
	return img, l.fw, l.fh, l.clean
}

// present runs on the placeholder's window after a commit: the element
// takes the committed size (its width and height attributes) and is
// repainted.
func (l *offscreenLink) present() {
	l.mu.Lock()
	l.posted = false
	w, h, dead := l.fw, l.fh, l.dead
	l.pw, l.ph = w, h
	l.mu.Unlock()
	p := l.page
	if dead || p.closed || p.cv == nil {
		return
	}
	n := l.node
	s := p.surfaceOf(n, true)
	if canvasDim(n, "width", 300) != w || canvasDim(n, "height", 150) != h {
		s.inSetter = true
		n.SetAttribute("width", strconv.Itoa(w))
		n.SetAttribute("height", strconv.Itoa(h))
		s.inSetter = false
	}
	s.width, s.height = w, h
	s.markDirty()
}

// ownerClosed runs when the realm owning the OffscreenCanvas closes: the
// spare buffers go, the last frame stays on screen.
func (l *offscreenLink) ownerClosed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range l.pool {
		l.freeLocked(b)
	}
	l.pool = nil
}

// close runs when the placeholder's window closes: everything is freed
// and later commits are dropped.
func (l *offscreenLink) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dead = true
	l.budget.release(l.px)
	l.px, l.nbuf = 0, 0
	l.pool, l.frame, l.notify = nil, nil, nil
	l.inUse = [linkReaders]*image.RGBA{}
}

// copyRGBA copies src into dst (same size, dst at origin (0, 0)).
func copyRGBA(dst, src *image.RGBA) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if src.Rect.Min == (image.Point{}) && src.Stride == dst.Stride && len(src.Pix) >= len(dst.Pix) {
		copy(dst.Pix, src.Pix[:len(dst.Pix)])
		return
	}
	for y := 0; y < h; y++ {
		si := src.PixOffset(src.Rect.Min.X, src.Rect.Min.Y+y)
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+4*w], src.Pix[si:si+4*w])
	}
}

// PlaceholderFeed gives a compositor the frames committed to a
// placeholder <canvas> (transferControlToOffscreen) without going through
// the page's event loop. Goroutine-safe.
type PlaceholderFeed struct{ l *offscreenLink }

// PlaceholderFeed returns the feed of a placeholder canvas element, or
// nil when n is not one (window goroutine).
func (w *Window) PlaceholderFeed(n *dom.Node) *PlaceholderFeed {
	s := w.surfaceOf(n, false)
	if s == nil || s.phLink == nil {
		return nil
	}
	return &PlaceholderFeed{l: s.phLink}
}

// Grab returns the latest committed frame (nil: transparent; premultiplied
// RGBA, never written while it is the compositor's latest grab) and its
// commit sequence number. The image stays valid until the next Grab.
func (f *PlaceholderFeed) Grab() (img *image.RGBA, seq uint64) {
	img, _, _, _, seq = f.l.grab(linkReaderCompositor)
	return img, seq
}

// SetNotify installs fn (nil removes it), called on the committing
// goroutine after each commit; it must not block or call back into the
// page. While it is set, commits that keep the canvas size do not queue a
// repaint task on the page: the compositor shows them.
func (f *PlaceholderFeed) SetNotify(fn func()) {
	f.l.mu.Lock()
	f.l.notify = fn
	f.l.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Owner side: dirty tracking and commits

// noteLinkDirty records that s (an OffscreenCanvas with a placeholder)
// has a frame to commit.
func (w *Window) noteLinkDirty(s *surface) {
	if s.linkDirty || w.cv == nil {
		return
	}
	s.linkDirty = true
	w.cv.dirty = append(w.cv.dirty, s)
	if (w.wk == nil || w.wk.sw != nil) && !w.cv.flushPosted {
		// windows (and realms without a dedicated worker loop) commit
		// from a task; dedicated workers after each task, timer pass and
		// animation frame (runLoop)
		w.cv.flushPosted = true
		w.Post("canvas", w.flushOffscreen)
	}
}

// flushOffscreen commits the frames of the OffscreenCanvases with a
// placeholder drawn since the last flush.
func (w *Window) flushOffscreen() {
	cv := w.cv
	if cv == nil {
		return
	}
	cv.flushPosted = false
	if len(cv.dirty) == 0 {
		return
	}
	list := cv.dirty
	cv.dirty = nil
	for _, s := range list {
		s.linkDirty = false
		w.commitLink(s)
	}
}

// commitLink commits the current frame of s to its placeholder.
func (w *Window) commitLink(s *surface) {
	l := s.link
	if l == nil || s.detached {
		return
	}
	var img *image.RGBA
	clean := true
	switch {
	case s.gl != nil:
		img = s.gl.ctx.Present() // nil when lost
		if img != nil {
			w.trackBitmap(img)
		}
	case s.ctx != nil:
		img, clean = s.ctx.Bitmap(), s.ctx.OriginClean()
	case s.bmr != nil:
		img, clean = s.bmr.img, s.bmr.clean
	}
	l.commit(img, s.width, s.height, clean)
}

// ---------------------------------------------------------------------------
// Transfer

// offscreenXfer is a transferred OffscreenCanvas (structured clone data).
type offscreenXfer struct {
	width, height int
	link          *offscreenLink // nil without a placeholder
	cluster       string         // the sender's agent cluster
	used          atomic.Bool    // deserialized (a transfer is received once)
}

func (*offscreenXfer) notForStorage() {}

// offTransfer is an OffscreenCanvas in a transfer list (serializeMessage).
type offTransfer struct {
	o   *js.Object
	s   *surface
	x   *offscreenXfer
	idx int
}

// offscreenTransferable checks that the OffscreenCanvas of s at index i
// of a transfer list may be transferred.
func offscreenTransferable(s *surface, i int) error {
	if s.detached {
		return DOMErr("DataCloneError", "OffscreenCanvas at index "+strconv.Itoa(i)+" is detached and could not be transferred.")
	}
	if s.ctx != nil || s.gl != nil || s.bmr != nil {
		return DOMErr("InvalidStateError", "OffscreenCanvas at index "+strconv.Itoa(i)+" has an associated context and cannot be transferred.")
	}
	return nil
}

// offscreenTransfer handles an OffscreenCanvas at index i of a transfer
// list: ok is false for other objects.
func (w *Window) offscreenTransfer(t *js.Object, i int, st *serState, offs []offTransfer) ([]offTransfer, bool, error) {
	oh, ok := t.Host().(*offscreenHost)
	if !ok || !w.isClass(t, "OffscreenCanvas") {
		return offs, false, nil
	}
	for _, x := range offs {
		if x.o == t {
			return offs, true, DOMErr("DataCloneError", "OffscreenCanvas at index "+strconv.Itoa(i)+" is a duplicate of an earlier OffscreenCanvas.")
		}
	}
	if err := offscreenTransferable(oh.s, i); err != nil {
		return offs, true, err
	}
	x := &offscreenXfer{}
	st.memo[t] = &sval{kind: svHost, host: x}
	return append(offs, offTransfer{o: t, s: oh.s, x: x, idx: i}), true, nil
}

// detachOffscreen completes the transfer of an OffscreenCanvas once the
// message is serialized: the data moves into the message and the object
// is detached.
func (w *Window) detachOffscreen(x offTransfer) {
	s := x.s
	x.x.width, x.x.height = s.width, s.height
	x.x.cluster = w.agentClusterKey()
	x.x.link = s.link
	s.link = nil
	s.detached = true
	s.width, s.height = 0, 0
	if s.linkDirty {
		s.linkDirty = false
		for i, d := range w.cv.dirty {
			if d == s {
				w.cv.dirty = append(w.cv.dirty[:i], w.cv.dirty[i+1:]...)
				break
			}
		}
	}
}

// deserializeOffscreen recreates a transferred OffscreenCanvas in this
// realm (RegisterCloneable): undefined for other values, another agent
// cluster (messageerror) or a second deserialization.
func (w *Window) deserializeOffscreen(v any) js.Value {
	x, ok := v.(*offscreenXfer)
	if !ok || w.cv == nil || w.classes["OffscreenCanvas"] == nil || x.cluster != w.agentClusterKey() {
		return js.Undefined
	}
	if w.wk != nil && w.wk.sw != nil { // a service worker is an agent cluster of its own
		return js.Undefined
	}
	if x.used.Swap(true) {
		return js.Undefined
	}
	t := &surface{w: w, width: x.width, height: x.height, link: x.link}
	o := w.rt.NewHostObject(w.classes["OffscreenCanvas"].JS, &offscreenHost{s: t})
	t.offObj = o
	if t.link != nil {
		cv := w.cv
		if len(cv.owned) >= 64 {
			live := cv.owned[:0]
			for _, s := range cv.owned {
				if s.link != nil {
					live = append(live, s)
				}
			}
			clear(cv.owned[len(live):])
			cv.owned = live
		}
		cv.owned = append(cv.owned, t)
	}
	return o.Value()
}

// offscreenClose releases a realm's placeholder links and canvas budget
// share (Window.Close).
func (w *Window) offscreenClose() {
	cv := w.cv
	if cv == nil {
		return
	}
	for _, s := range cv.owned {
		if s.link != nil {
			s.link.ownerClosed()
			s.link = nil
		}
	}
	cv.owned, cv.dirty = nil, nil
	for _, wp := range cv.links {
		if l := wp.Value(); l != nil {
			l.close()
		}
	}
	cv.links = nil
	if cv.shared != nil && cv.published != 0 {
		cv.shared.release(cv.published)
		cv.published = 0
	}
}

// placeholderImage is a placeholder canvas as an image source
// (drawImage, createImageBitmap): its latest committed frame, or
// transparent black of its size.
func (w *Window) placeholderImage(c *Call, s *surface) imgSrc {
	img, fw, fh, clean := s.phLink.snapshot()
	if img == nil {
		if fw == 0 || fh == 0 {
			c.DOMError("InvalidStateError", "The image argument is a canvas element with a width or height of 0.")
		}
		if bitmapPixels(fw, fh) == 0 || !w.reservePixels(int64(fw)*int64(fh), nil) {
			c.DOMError("InvalidStateError", "The canvas has no bitmap.")
		}
		img = image.NewRGBA(image.Rect(0, 0, fw, fh))
	}
	w.trackBitmap(img)
	return imgSrc{img: img, clean: clean}
}

// placeholderReadContext returns a 2D context holding a placeholder's
// latest frame (toDataURL, toBlob), tainted like it.
func (w *Window) placeholderReadContext(s *surface) *canvas.Context2D {
	img, bw, bh, clean := s.phLink.snapshot()
	if img != nil {
		bw, bh = img.Rect.Dx(), img.Rect.Dy()
	}
	if !w.reservePixels(bitmapPixels(bw, bh), nil) {
		bw, bh = 0, 0
	}
	ctx := canvas.NewContext2D(bw, bh, w.host.Fonts(), canvas.DefaultOptions())
	if b := ctx.Bitmap(); b != nil && img != nil && b.Rect.Size() == img.Rect.Size() {
		copyRGBA(b, img)
	}
	if !clean {
		ctx.Taint()
	}
	return ctx
}
