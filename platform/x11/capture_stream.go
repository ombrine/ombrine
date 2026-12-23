package x11

import (
	"errors"
	"image"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// capSession grabs frames of one source on one connection: the state
// shared by Thumbnail (one grab on the control connection) and a running
// capture (its own connection, see x11Capture).
type capSession struct {
	c      *conn
	src    capSource
	stream bool // dedicated connection: events selected, SHM used
	root   uint32
	depth  byte
	pf     *pixfmt

	mon image.Rectangle // monitor rectangle, root coordinates

	// Window geometry (DisplayWindow), updated from ConfigureNotify.
	ww, wh, bw int
	unmapped   bool

	comp       bool // XComposite redirection in place
	compMajor  byte
	pixmap     uint32 // named window pixmap (0: none)
	pixStale   bool   // name it again before the next grab
	redirected bool

	shm capShm

	cursor     bool
	fixesMajor byte

	lost bool // the window was destroyed

	buf    []byte // BGRA frame
	fw, fh int    // size of the frame in buf
}

// errCapSkip means no frame this time (window unmapped or off-screen).
var errCapSkip = errors.New("x11: source not viewable")

func newCapSession(c *conn, src capSource, stream, cursor bool) (*capSession, error) {
	s := &capSession{c: c, src: src, stream: stream, root: c.screen.Root}
	if !stream {
		s.shm.probed = true // thumbnails use GetImage: no segment to set up and tear down
	}
	switch src.kind {
	case ptypes.DisplayMonitor:
		r, idx, err := capMonitorRect(c, src.monitor)
		if err != nil {
			return nil, err
		}
		s.mon, s.src.monitor = r, idx
		v, depth, ok := capVisual(c.screen, c.screen.RootVisual)
		if !ok || depth != c.screen.RootDepth {
			return nil, errCapFormat
		}
		pf, err := capPixfmt(c.setup, depth, v)
		if err != nil {
			return nil, err
		}
		s.depth, s.pf = depth, pf
	case ptypes.DisplayWindow:
		w := src.win
		ack, err := c.send(newReq(capOpGetWindowAttributes, 0, 4).u32(w), nil, true)
		if err != nil {
			return nil, err
		}
		gck, err := c.send(newReq(opGetGeometry, 0, 4).u32(w), nil, true)
		if err != nil {
			return nil, err
		}
		adata, aerr := capWait(c, ack)
		gdata, gerr := capWait(c, gck)
		if aerr != nil || gerr != nil {
			if isXErr(aerr, capErrWindow) || isXErr(gerr, capErrWindow, capErrDrawable) {
				return nil, ptypes.ErrDeviceNotFound
			}
			return nil, errors.Join(aerr, gerr)
		}
		attr, err := parseWinAttrs(adata)
		if err != nil {
			return nil, err
		}
		g, err := parseGeometry(gdata)
		if err != nil {
			return nil, err
		}
		if attr.class != 1 || g.root != s.root {
			return nil, ptypes.ErrDeviceNotFound
		}
		v, vdepth, ok := capVisual(c.screen, attr.visual)
		if !ok || vdepth != g.depth {
			return nil, errCapFormat
		}
		pf, err := capPixfmt(c.setup, g.depth, v)
		if err != nil {
			return nil, err
		}
		s.depth, s.pf = g.depth, pf
		s.ww, s.wh, s.bw = g.w, g.h, g.border
		s.unmapped = attr.mapState != 2
		if stream {
			// Our own event mask on the window (each client has its
			// own): resize, map, unmap and destroy notifications.
			ck, err := c.sendChecked(newReq(opChangeWindowAttributes, 0, 8).u32(w).u32(cwEventMask).u32(maskStructureNotify), nil)
			if err != nil {
				return nil, err
			}
			if err := checkedResult(capWait(c, ck)); err != nil {
				if isXErr(err, capErrWindow) {
					return nil, ptypes.ErrDeviceNotFound
				}
				return nil, err
			}
		}
		s.setupComposite()
	}
	if cursor {
		s.setupCursor()
	}
	return s, nil
}

// capMonitorRect returns the root rectangle of monitor idx (-1: the
// primary one) and its index.
func capMonitorRect(c *conn, idx int) (image.Rectangle, int, error) {
	mons := capMonitors(c)
	if c.isClosed() {
		return image.Rectangle{}, 0, c.closeError()
	}
	if len(mons) == 0 {
		if idx > 0 {
			return image.Rectangle{}, 0, ptypes.ErrDeviceNotFound
		}
		return capRootRect(c), 0, nil
	}
	if idx < 0 {
		idx = 0
		for i, m := range mons {
			if m.primary {
				idx = i
				break
			}
		}
	}
	if idx >= len(mons) {
		return image.Rectangle{}, 0, ptypes.ErrDeviceNotFound
	}
	r := mons[idx].rect.Intersect(capRootRect(c))
	if r.Empty() {
		return image.Rectangle{}, 0, ptypes.ErrDeviceNotFound
	}
	return r, idx, nil
}

// setupComposite redirects the window (automatic mode) if XComposite
// 0.2+ is available.
func (s *capSession) setupComposite() {
	c := s.c
	e, err := capQueryExtension(c, "Composite")
	if err != nil || !e.present {
		return
	}
	data, err := capRoundTrip(c, newReq(e.major, compQueryVersion, 8).u32(0).u32(4))
	if err != nil || len(data) < 16 {
		return
	}
	if maj, min := le.Uint32(data[8:]), le.Uint32(data[12:]); maj == 0 && min < 2 {
		return
	}
	ck, err := c.sendChecked(newReq(e.major, compRedirectWindow, 8).u32(s.src.win).u8(0 /* Automatic */).zero(3), nil)
	if err != nil {
		return
	}
	if checkedResult(capWait(c, ck)) != nil {
		return
	}
	s.comp, s.compMajor, s.redirected, s.pixStale = true, e.major, true, true
}

// setupCursor enables cursor compositing if XFixes is available.
func (s *capSession) setupCursor() {
	c := s.c
	e, err := capQueryExtension(c, "XFIXES")
	if err != nil || !e.present {
		return
	}
	data, err := capRoundTrip(c, newReq(e.major, fixesQueryVersion, 8).u32(4).u32(0))
	if err != nil || len(data) < 16 || le.Uint32(data[8:]) < 1 {
		return
	}
	s.cursor, s.fixesMajor = true, e.major
}

// release undoes what the session did on a connection that stays open
// (Thumbnail on the control connection).
func (s *capSession) release() {
	c := s.c
	if c.isClosed() {
		s.shm.free(c, false)
		return
	}
	if s.pixmap != 0 {
		c.sendVoid(newReq(opFreePixmap, 0, 4).u32(s.pixmap))
		s.pixmap = 0
	}
	if s.redirected {
		c.sendVoid(newReq(s.compMajor, compUnredirectWindow, 8).u32(s.src.win).u8(0).zero(3))
		s.redirected = false
	}
	s.shm.free(c, true)
}

// handleEvents applies queued events (dedicated connection).
func (s *capSession) handleEvents() {
	for i := 0; i < maxQueuedEvts; i++ {
		ev, ok := s.c.peekEvent()
		if !ok {
			return
		}
		s.c.dropEvent()
		if s.src.kind != ptypes.DisplayWindow || le.Uint32(ev[8:]) != s.src.win {
			continue
		}
		switch ev[0] & 0x7f {
		case capEvDestroyNotify:
			s.lost = true
		case evUnmapNotify:
			s.unmapped = true
			s.pixStale = true
		case evMapNotify:
			s.unmapped = false
			s.pixStale = true
		case evConfigureNotify:
			w, h, bw := int(le.Uint16(ev[20:])), int(le.Uint16(ev[22:])), int(le.Uint16(ev[24:]))
			if w != s.ww || h != s.wh || bw != s.bw {
				s.ww, s.wh, s.bw = w, h, bw
				s.pixStale = true
			}
		}
	}
}

// grab captures one frame into s.buf (s.fw × s.fh BGRA). ok is false
// when there is no frame this time (not viewable); err is a lost source
// (ptypes.ErrDeviceLost) or a connection failure.
func (s *capSession) grab() (ok bool, err error) {
	c := s.c
	if s.stream {
		s.handleEvents()
	}
	if s.lost {
		return false, ptypes.ErrDeviceLost
	}
	var d uint32
	var r image.Rectangle // in d's coordinates
	var origin image.Point
	var transCk *cookie
	switch s.src.kind {
	case ptypes.DisplayMonitor:
		d, r, origin = s.root, s.mon, s.mon.Min
	case ptypes.DisplayWindow:
		if s.ww <= 0 || s.wh <= 0 {
			return false, nil
		}
		if s.comp {
			if s.pixStale || s.pixmap == 0 {
				if s.unmapped && s.stream {
					return false, nil
				}
				if err := s.nameWindowPixmap(); err != nil {
					if errors.Is(err, errCapSkip) {
						return false, nil
					}
					return false, err
				}
			}
			d = s.pixmap
			r = image.Rect(s.bw, s.bw, s.bw+s.ww, s.bw+s.wh)
		} else {
			if s.unmapped {
				return false, nil
			}
			d = s.src.win
			r = image.Rect(0, 0, s.ww, s.wh)
		}
		// The window's position on the root (for the cursor, and to clip
		// a non-composited window to the screen).
		transCk, err = c.send(newReq(capOpTranslateCoordinates, 0, 12).u32(s.src.win).u32(s.root).u16(0).u16(0), nil, true)
		if err != nil {
			return false, err
		}
	}
	var curCk *cookie
	if s.cursor {
		if curCk, err = c.send(newReq(s.fixesMajor, fixesGetCursorImage, 0), nil, true); err != nil {
			return false, err
		}
	}
	if transCk != nil {
		data, err := capWait(c, transCk)
		if err != nil {
			return false, s.drawableErr(err)
		}
		if origin, err = parseTranslate(data); err != nil {
			return false, err
		}
		if !s.comp {
			// GetImage of a window needs the region on screen.
			vis := image.Rect(0, 0, s.ww, s.wh).Intersect(capRootRect(c).Sub(origin))
			if vis.Empty() {
				return false, nil
			}
			r = vis
			origin = origin.Add(vis.Min)
		}
	}
	// Bound the frame.
	if r.Dx() > ptypes.MaxVideoDimension {
		r.Max.X = r.Min.X + ptypes.MaxVideoDimension
	}
	if r.Dy() > ptypes.MaxVideoDimension {
		r.Max.Y = r.Min.Y + ptypes.MaxVideoDimension
	}
	if r.Empty() || r.Min.X < -32768 || r.Min.Y < -32768 || r.Max.X > 32767 || r.Max.Y > 32767 {
		return false, nil
	}
	w, h := r.Dx(), r.Dy()
	if err := s.readImage(d, r); err != nil {
		if s.comp && s.src.kind == ptypes.DisplayWindow && isXErr(err, capErrDrawable, capErrPixmap, capErrMatch) {
			// The pixmap went away (unmapped or resized since): name it
			// again next time; the window's own fate comes as events.
			s.pixStale = true
			if !s.stream {
				return false, nil
			}
			return false, s.checkWindow()
		}
		if isXErr(err, capErrMatch) {
			if s.src.kind == ptypes.DisplayMonitor {
				// The screen changed (RandR): follow the monitor, or end
				// when it is gone.
				r, _, err := capMonitorRect(c, s.src.monitor)
				if err != nil {
					return false, ptypes.ErrDeviceLost
				}
				s.mon = r
			}
			return false, nil
		}
		return false, s.drawableErr(err)
	}
	s.fw, s.fh = w, h
	if curCk != nil {
		if data, err := capWait(c, curCk); err == nil {
			if cur, err := parseCursorImage(data); err == nil {
				blendCursor(s.buf, w, h, &cur, cur.x-cur.xhot-origin.X, cur.y-cur.yhot-origin.Y)
			}
		} else if c.isClosed() {
			return false, err
		}
	}
	return true, nil
}

// drawableErr maps a grab failure: the window or drawable is gone ->
// ErrDeviceLost; other errors pass through.
func (s *capSession) drawableErr(err error) error {
	if isXErr(err, capErrWindow, capErrDrawable) {
		s.lost = true
		return ptypes.ErrDeviceLost
	}
	return err
}

// checkWindow asks whether the captured window still exists.
func (s *capSession) checkWindow() error {
	_, err := capRoundTrip(s.c, newReq(opGetGeometry, 0, 4).u32(s.src.win))
	if err != nil {
		return s.drawableErr(err)
	}
	return nil
}

// nameWindowPixmap (re)names the composite pixmap of the window.
func (s *capSession) nameWindowPixmap() error {
	c := s.c
	if s.pixmap != 0 {
		c.sendVoid(newReq(opFreePixmap, 0, 4).u32(s.pixmap))
		s.pixmap = 0
	}
	id, err := c.newID()
	if err != nil {
		return err
	}
	ck, err := c.sendChecked(newReq(s.compMajor, compNameWindowPixmap, 8).u32(s.src.win).u32(id), nil)
	if err != nil {
		return err
	}
	// The geometry is read after naming, so it describes the pixmap.
	gck, err := c.send(newReq(opGetGeometry, 0, 4).u32(id), nil, true)
	if err != nil {
		return err
	}
	nerr := checkedResult(capWait(c, ck))
	gdata, gerr := capWait(c, gck)
	if nerr != nil {
		if isXErr(nerr, capErrMatch) {
			s.unmapped = true
			return errCapSkip
		}
		return s.drawableErr(nerr)
	}
	s.pixmap, s.pixStale = id, false
	if gerr != nil {
		return errCapSkip
	}
	g, err := parseGeometry(gdata)
	if err != nil {
		return err
	}
	// The pixmap covers the window and its border.
	if bw := s.bw; g.w >= 2*bw && g.h >= 2*bw {
		s.ww, s.wh = g.w-2*bw, g.h-2*bw
	}
	s.unmapped = false
	return nil
}

// readImage reads r of d into s.buf (BGRA) by ShmGetImage or chunked
// GetImage.
func (s *capSession) readImage(d uint32, r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	if s.stream {
		if handled, err := s.shm.grab(s.c, d, s.depth, s.pf, &s.buf, r.Min.X, r.Min.Y, w, h); handled {
			return err
		}
	}
	return capGetImage(s.c, d, s.depth, s.pf, &s.buf, r)
}

// capBuf resizes *buf to n bytes, reusing its memory when large enough.
func capBuf(buf *[]byte, n int) []byte {
	if cap(*buf) < n {
		*buf = make([]byte, n)
	}
	*buf = (*buf)[:n]
	return *buf
}

// capGetImage reads r of d with GetImage requests of at most
// maxCapGetImage bytes each (pipelined) and converts them into *buf.
// The buffer grows only with the rows that actually arrived, so a
// server claiming a huge drawable cannot make us allocate a frame it
// does not send.
func capGetImage(c *conn, d uint32, depth byte, pf *pixfmt, buf *[]byte, r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	stride := pf.stride(w)
	rows := max(1, maxCapGetImage/stride)
	type chunk struct {
		y0, n int
		ck    *cookie
	}
	var chunks []chunk
	for y := 0; y < h; y += rows {
		n := min(rows, h-y)
		ck, err := c.send(newReq(opGetImage, 2 /* ZPixmap */, 16).u32(d).i16(int16(r.Min.X)).i16(int16(r.Min.Y+y)).
			u16(uint16(w)).u16(uint16(n)).u32(0xffffffff), nil, true)
		if err != nil {
			return err
		}
		chunks = append(chunks, chunk{y, n, ck})
	}
	var firstErr error
	for _, ch := range chunks {
		data, err := capWait(c, ch.ck)
		if firstErr != nil {
			continue // drain the remaining replies
		}
		if err == nil {
			var px []byte
			if px, err = capImageReply(data, depth, stride, ch.n); err == nil {
				dst := *buf
				if need := 4 * w * (ch.y0 + ch.n); cap(dst) < need {
					// Grow geometrically, keeping the rows converted so far.
					nb := make([]byte, need, min(max(need, 2*cap(dst)), 4*w*h))
					copy(nb, dst[:4*w*ch.y0])
					dst = nb
				}
				*buf = dst[:4*w*(ch.y0+ch.n)]
				pf.toBGRA((*buf)[4*w*ch.y0:], px, stride, w, ch.n)
			}
		}
		firstErr = err
	}
	return firstErr
}

// --- the running capture ---

// x11Capture is a ptypes.VideoCapture of one source on its own
// connection.
type x11Capture struct {
	ss    *capSession
	fps   float64
	clock ptypes.CaptureClock

	mu      sync.Mutex
	started bool
	closed  bool
	err     error
	format  ptypes.VideoFormat
	stop    chan struct{}
	done    chan struct{}
	raw     ptypes.RawFrame
}

func newX11Capture(ss *capSession, fps float64) *x11Capture {
	x := &x11Capture{ss: ss, fps: fps, clock: captureClock, stop: make(chan struct{}), done: make(chan struct{})}
	w, h := ss.mon.Dx(), ss.mon.Dy()
	if ss.src.kind == ptypes.DisplayWindow {
		w, h = ss.ww, ss.wh
	}
	w, h = min(max(w, 1), ptypes.MaxVideoDimension), min(max(h, 1), ptypes.MaxVideoDimension)
	x.format = ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixBGRA}
	return x
}

// Format returns the size of the latest frame (the source's size before
// the first) at the requested rate, in PixBGRA.
func (x *x11Capture) Format() ptypes.VideoFormat {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.format
}

func (x *x11Capture) Done() <-chan struct{} { return x.done }

func (x *x11Capture) Err() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.err
}

func (x *x11Capture) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		if x.err != nil {
			return x.err
		}
		return ptypes.ErrCaptureClosed
	}
	if x.started {
		return ptypes.ErrCaptureStarted
	}
	x.started = true
	go x.run(deliver)
	return nil
}

// end stops the capture with err (the first caller wins). The connection
// is closed at once, which unblocks a grab waiting for the server; the
// goroutine releases the shared segment after its deliver returned.
func (x *x11Capture) end(err error) {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return
	}
	x.closed = true
	x.err = err
	started := x.started
	close(x.stop)
	x.mu.Unlock()
	x.ss.c.close()
	if !started {
		x.ss.shm.free(x.ss.c, false)
		close(x.done)
	}
}

func (x *x11Capture) Close() error {
	x.end(ptypes.ErrCaptureClosed)
	return nil
}

func (x *x11Capture) run(deliver func(*ptypes.RawFrame)) {
	defer close(x.done)
	defer func() {
		if r := recover(); r != nil {
			x.end(ptypes.ErrDeviceLost) // defence in depth: a bug must not kill the browser
		}
		x.ss.shm.free(x.ss.c, false)
	}()
	start := x.clock.Now()
	period := float64(time.Second) / x.fps
	at := func(n int64) time.Time { return start.Add(time.Duration(float64(n) * period)) }
	for n := int64(0); ; n++ {
		if !x.clock.SleepUntil(at(n), x.stop) {
			return
		}
		if late := int64(float64(x.clock.Now().Sub(start)) / period); late > n {
			n = late // behind: skip to the newest due frame
		}
		captured := x.clock.Now()
		ok, err := x.ss.grab()
		if err != nil {
			select {
			case <-x.stop:
			default:
				x.end(ptypes.ErrDeviceLost)
			}
			return
		}
		if !ok {
			continue
		}
		w, h := x.ss.fw, x.ss.fh
		x.mu.Lock()
		if x.closed {
			x.mu.Unlock()
			return
		}
		x.format.Width, x.format.Height = w, h
		x.raw = ptypes.RawFrame{Format: x.format, Planes: [3][]byte{x.ss.buf[:4*w*h]}, Strides: [3]int{4 * w}, Captured: captured}
		x.mu.Unlock()
		deliver(&x.raw)
	}
}
