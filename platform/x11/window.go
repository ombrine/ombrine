package x11

import (
	"errors"
	"fmt"
	"image"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"browser/platform/internal/compose"
	"browser/platform/internal/ptypes"
)

// Window is an X11 top-level window implementing platform.Window and
// platform.Clipboard.
type Window struct {
	c      *conn
	id     uint32
	gc     uint32
	depth  byte
	visual uint32
	cmap   uint32 // colormap we created (0 if CopyFromParent)
	pf     *pixfmt

	atoms atomSet

	kmMu       sync.Mutex
	km         *keymap
	detectable bool // XKB detectable auto-repeat enabled
	// XKB map-change events (core MappingNotify is not sent to XKB clients).
	xkbEvents    bool
	xkbEventBase byte

	mu      sync.Mutex
	w, h    int
	title   string
	cursor  ptypes.Cursor
	cursors [ptypes.NumCursors]uint32
	curFont uint32
	closed  bool

	presentMu sync.Mutex
	buf       []byte
	shm       shmState // MIT-SHM (shm.go), guarded by presentMu

	events  chan ptypes.Event
	closing chan struct{}
	done    chan struct{}

	// Event-goroutine state.
	pressed      [256]bool
	repeatNext   [256]bool
	extraButtons int // DOM buttons for back/forward (not in core state)
	exposeAcc    image.Rectangle
	lastTime     atomic.Uint32

	clip clipState

	compose *compose.State // event goroutine only

	// HiDPI scale (guarded by mu).
	scale float64

	// Fullscreen state (guarded by fsMu).
	fsMu       sync.Mutex
	fullscreen bool
	fsFallback bool            // fullscreen applied by ConfigureWindow (no WM)
	fsSaved    image.Rectangle // geometry restored when leaving fallback fullscreen
}

type atomSet struct {
	wmProtocols, wmDeleteWindow, netWMPing, netWMName, netWMIconName, utf8String,
	netWMPid, netWMWindowType, netWMWindowTypeNormal, wmHints,
	clipboard, targets, text, incr, timestamp, clipProp uint32
	resourceManager, netWMIcon, netWMState, netWMStateFullscreen, netSupportingWMCheck uint32
}

var atomNames = []string{"WM_PROTOCOLS", "WM_DELETE_WINDOW", "_NET_WM_PING", "_NET_WM_NAME",
	"_NET_WM_ICON_NAME", "UTF8_STRING", "_NET_WM_PID", "_NET_WM_WINDOW_TYPE",
	"_NET_WM_WINDOW_TYPE_NORMAL", "WM_HINTS", "CLIPBOARD", "TARGETS", "TEXT", "INCR", "TIMESTAMP",
	"_BROWSER_GO_SELECTION", "RESOURCE_MANAGER", "_NET_WM_ICON", "_NET_WM_STATE",
	"_NET_WM_STATE_FULLSCREEN", "_NET_SUPPORTING_WM_CHECK"}

// useXKBAutoRepeat enables XKB detectable auto-repeat (tests turn it off
// to exercise the Release+Press folding fallback).
var useXKBAutoRepeat = true

// Open creates a window on $DISPLAY.
func Open(title string, w, h int) (*Window, error) {
	return OpenDisplay("", title, w, h)
}

// OpenDisplay creates a window on the named display ("" for $DISPLAY).
func OpenDisplay(display, title string, w, h int) (*Window, error) {
	if w <= 0 || h <= 0 || w > 32767 || h > 32767 {
		return nil, fmt.Errorf("x11: bad window size %dx%d", w, h)
	}
	c, err := dial(display)
	if err != nil {
		return nil, err
	}
	win, err := newWindow(c, title, w, h)
	if err != nil {
		c.close()
		return nil, err
	}
	return win, nil
}

// chooseVisual picks a TrueColor visual: the root visual if suitable,
// else any 24-bit (then 32-bit) TrueColor visual.
func chooseVisual(s *Setup, sc *Screen) (depth byte, v VisualType, isRoot bool, err error) {
	ok := func(d byte, vt VisualType) bool {
		if vt.Class != visualTrueColor && vt.Class != visualDirectColor {
			return false
		}
		_, e := newPixfmt(d, vt, s.Formats, s.ImageByteOrder == 1)
		return e == nil
	}
	for _, d := range sc.Depths {
		for _, vt := range d.Visuals {
			if vt.ID == sc.RootVisual && d.Depth == sc.RootDepth && ok(d.Depth, vt) {
				return d.Depth, vt, true, nil
			}
		}
	}
	for _, want := range []byte{24, 32, 16, 15} {
		for _, d := range sc.Depths {
			if d.Depth != want {
				continue
			}
			for _, vt := range d.Visuals {
				if vt.Class == visualTrueColor && ok(d.Depth, vt) {
					return d.Depth, vt, false, nil
				}
			}
		}
	}
	return 0, VisualType{}, false, errors.New("x11: no TrueColor visual available")
}

func newWindow(c *conn, title string, w, h int) (*Window, error) {
	c.enableBigRequests()
	win := &Window{c: c, w: w, h: h, title: title,
		events: make(chan ptypes.Event, 256), closing: make(chan struct{}), done: make(chan struct{})}
	win.clip.notify = make(chan [32]byte, 4)
	win.clip.propNotify = make(chan [32]byte, 16)
	win.compose = compose.NewState(loadCompose())

	depth, vt, isRoot, err := chooseVisual(c.setup, c.screen)
	if err != nil {
		return nil, err
	}
	win.pf, err = newPixfmt(depth, vt, c.setup.Formats, c.setup.ImageByteOrder == 1)
	if err != nil {
		return nil, err
	}
	win.depth, win.visual = depth, vt.ID

	atoms, err := c.internAtoms(atomNames, false)
	if err != nil {
		return nil, err
	}
	a := &win.atoms
	for i, p := range []*uint32{&a.wmProtocols, &a.wmDeleteWindow, &a.netWMPing, &a.netWMName,
		&a.netWMIconName, &a.utf8String, &a.netWMPid, &a.netWMWindowType, &a.netWMWindowTypeNormal,
		&a.wmHints, &a.clipboard, &a.targets, &a.text, &a.incr, &a.timestamp, &a.clipProp,
		&a.resourceManager, &a.netWMIcon, &a.netWMState, &a.netWMStateFullscreen, &a.netSupportingWMCheck} {
		*p = atoms[i]
	}

	if km, err := c.loadKeymap(); err == nil {
		win.km = km
	} else {
		c.logf("x11: keyboard mapping unavailable: %v", err)
	}
	if useXKBAutoRepeat {
		win.detectable = c.xkbDetectableAutoRepeat()
		c.extMu.Lock()
		win.xkbEvents, win.xkbEventBase = c.xkbEvents, c.xkbEventBase
		c.extMu.Unlock()
	}

	if win.id, err = c.newID(); err != nil {
		return nil, err
	}
	const evmask = maskKeyPress | maskKeyRelease | maskButtonPress | maskButtonRelease |
		maskEnterWindow | maskLeaveWindow | maskPointerMotion | maskExposure |
		maskStructureNotify | maskFocusChange | maskPropertyChange
	root := c.screen.Root
	var mask uint32
	var vals []uint32
	visual := uint32(0) // CopyFromParent
	wdepth := byte(0)
	if !isRoot {
		// A non-default visual needs its own colormap and a border pixel.
		if win.cmap, err = c.newID(); err != nil {
			return nil, err
		}
		if err := c.sendVoid(newReq(opCreateColormap, 0, 12).u32(win.cmap).u32(root).u32(vt.ID)); err != nil {
			return nil, err
		}
		visual, wdepth = vt.ID, depth
		mask = cwBorderPixel | cwBitGravity | cwEventMask | cwColormap
		vals = []uint32{0, 1 /* NorthWest */, evmask, win.cmap}
	} else {
		// Background None (the default): exposures never flash a
		// background colour over our content.
		mask = cwBitGravity | cwEventMask
		vals = []uint32{1 /* NorthWest */, evmask}
	}
	r := newReq(opCreateWindow, wdepth, 28+4*len(vals)).
		u32(win.id).u32(root).i16(0).i16(0).u16(uint16(w)).u16(uint16(h)).
		u16(0). /* border */ u16(1). /* InputOutput */ u32(visual).u32(mask)
	for _, v := range vals {
		r.u32(v)
	}
	if err := c.sendVoid(r); err != nil {
		return nil, err
	}
	if win.gc, err = c.newID(); err != nil {
		return nil, err
	}
	const gcGraphicsExposures = 1 << 16
	if err := c.sendVoid(newReq(opCreateGC, 0, 16).u32(win.gc).u32(win.id).u32(gcGraphicsExposures).u32(0)); err != nil {
		return nil, err
	}

	win.setTitleProps(title)
	c.changeProperty(propModeReplace, win.id, atomWMClass, atomString, 8, []byte("browser-go\x00Browser-go\x00"))
	c.changeProperty(propModeReplace, win.id, a.wmProtocols, atomAtom, 32, u32list(a.wmDeleteWindow, a.netWMPing))
	c.changeProperty(propModeReplace, win.id, a.netWMPid, atomCardinal, 32, u32list(uint32(os.Getpid())))
	if host, err := os.Hostname(); err == nil && len(host) < 256 {
		c.changeProperty(propModeReplace, win.id, atomWMClientMachine, atomString, 8, []byte(host))
	}
	c.changeProperty(propModeReplace, win.id, a.netWMWindowType, atomAtom, 32, u32list(a.netWMWindowTypeNormal))
	// WM_NORMAL_HINTS: PSize | PMinSize.
	hints := make([]uint32, 18)
	hints[0] = 1<<3 | 1<<4
	hints[3], hints[4] = uint32(w), uint32(h)
	hints[5], hints[6] = 32, 32
	c.changeProperty(propModeReplace, win.id, atomWMNormHints, atomWMSizeHints, 32, u32list(hints...))
	// WM_HINTS: InputHint | StateHint, input=True, NormalState.
	c.changeProperty(propModeReplace, win.id, a.wmHints, a.wmHints, 32, u32list(1|2, 1, 1, 0, 0, 0, 0, 0, 0))

	if err := c.sendVoid(newReq(opMapWindow, 0, 4).u32(win.id)); err != nil {
		return nil, err
	}
	c.setIntercept(win.routeSelectionEvent)
	win.initScale()
	win.setDefaultIcon()
	go win.eventLoop()
	return win, nil
}

func latin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r < 0x100 && r != utf8.RuneError {
			b = append(b, byte(r))
		} else {
			b = append(b, '?')
		}
	}
	return b
}

func (w *Window) setTitleProps(title string) {
	if len(title) > 4096 {
		title = title[:4096]
		for !utf8.ValidString(title) {
			title = title[:len(title)-1]
		}
	}
	c, a := w.c, &w.atoms
	c.changeProperty(propModeReplace, w.id, atomWMName, atomString, 8, latin1(title))
	c.changeProperty(propModeReplace, w.id, a.netWMName, a.utf8String, 8, []byte(title))
	c.changeProperty(propModeReplace, w.id, atomWMIconName, atomString, 8, latin1(title))
	c.changeProperty(propModeReplace, w.id, a.netWMIconName, a.utf8String, 8, []byte(title))
}

// ID returns the X window id.
func (w *Window) ID() uint32 { return w.id }

// Size returns the current window size.
func (w *Window) Size() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w, w.h
}

// SetTitle sets WM_NAME and _NET_WM_NAME.
func (w *Window) SetTitle(title string) {
	w.mu.Lock()
	w.title = title
	w.mu.Unlock()
	w.setTitleProps(title)
}

// Events returns the event channel.
func (w *Window) Events() <-chan ptypes.Event { return w.events }

// Close destroys the window and closes the connection.
func (w *Window) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()
	close(w.closing)
	if !w.c.isClosed() {
		// Best effort and bounded: with a stalled server (or another
		// goroutine stuck in a write) this would otherwise hold Close up
		// for the full write and reply timeouts. Closing the connection
		// below releases the goroutine in every case.
		flushed := make(chan struct{})
		go func() {
			defer close(flushed)
			w.c.sendVoid(newReq(opDestroyWindow, 0, 4).u32(w.id))
			w.c.sync()
		}()
		t := time.NewTimer(closeFlushTimeout)
		select {
		case <-flushed:
		case <-t.C:
		}
		t.Stop()
	}
	w.c.close()
	<-w.done
	w.shmRelease()
	return nil
}

// Present copies the dirty region of img (image coordinates are window
// coordinates) to the window: through MIT-SHM shared memory when the
// server allows it (shm.go), else with PutImage, split into chunks that
// fit the maximum request length.
func (w *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("x11: nil image")
	}
	r := dirty.Intersect(img.Rect).Intersect(image.Rect(0, 0, 32767, 32767))
	if r.Empty() {
		return nil
	}
	w.presentMu.Lock()
	defer w.presentMu.Unlock()
	if handled, err := w.shmPresent(img, r); handled {
		return err
	}
	c := w.c
	// PutImage header (+4 for big request), and up to 3 bytes of request
	// padding when rows are not multiples of 4 bytes (scanline pad 8/16).
	maxData := c.maxRequestBytes() - 28 - 4
	if maxData > 16<<20 {
		maxData = 16 << 20 // keep individual writes reasonable
	}
	bytesPP := w.pf.bpp / 8
	// Choose tile width: whole rows if a single row fits.
	tileW := r.Dx()
	if w.pf.stride(tileW) > maxData {
		tileW = (maxData - 4) / bytesPP
		if tileW < 1 {
			return errRequestTooLarge
		}
	}
	for x0 := r.Min.X; x0 < r.Max.X; x0 += tileW {
		x1 := min(x0+tileW, r.Max.X)
		stride := w.pf.stride(x1 - x0)
		rows := maxData / stride
		if rows < 1 {
			rows = 1
		}
		for y0 := r.Min.Y; y0 < r.Max.Y; y0 += rows {
			y1 := min(y0+rows, r.Max.Y)
			tile := image.Rect(x0, y0, x1, y1)
			w.buf = w.pf.encode(w.buf, img, tile)
			// Requests are multiples of 4 bytes whatever the scanline pad.
			for len(w.buf)%4 != 0 {
				w.buf = append(w.buf, 0)
			}
			hdr := newReq(opPutImage, 2 /* ZPixmap */, 20).
				u32(w.id).u32(w.gc).u16(uint16(tile.Dx())).u16(uint16(tile.Dy())).
				i16(int16(x0)).i16(int16(y0)).u8(0).u8(w.depth).zero(2)
			if _, err := c.send(hdr, w.buf, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// Capture reads back a region of the window with GetImage (the window
// must be mapped and visible). Intended for tests and screenshots.
func (w *Window) Capture(r image.Rectangle) (*image.RGBA, error) {
	if r.Empty() || r.Min.X < -32768 || r.Min.Y < -32768 || r.Dx() > 32767 || r.Dy() > 32767 {
		return nil, errors.New("x11: bad capture rectangle")
	}
	req := newReq(opGetImage, 2, 16).u32(w.id).i16(int16(r.Min.X)).i16(int16(r.Min.Y)).
		u16(uint16(r.Dx())).u16(uint16(r.Dy())).u32(0xffffffff)
	data, err := w.c.roundTrip(req)
	if err != nil {
		return nil, err
	}
	if len(data) < 32 {
		return nil, errors.New("x11: short GetImage reply")
	}
	if data[1] != w.depth {
		return nil, fmt.Errorf("x11: GetImage depth %d, want %d", data[1], w.depth)
	}
	return w.pf.decode(data[32:], r.Dx(), r.Dy())
}

// Bell rings the keyboard bell.
func (w *Window) Bell() {
	w.c.sendVoid(newReq(opBell, 0, 0))
}

// --- cursors ---

// Glyph indices in the standard "cursor" font.
var cursorGlyphs = [ptypes.NumCursors]int{
	ptypes.CursorDefault:    68,  // left_ptr
	ptypes.CursorPointer:    60,  // hand2
	ptypes.CursorText:       152, // xterm
	ptypes.CursorWait:       150, // watch
	ptypes.CursorCrosshair:  34,  // crosshair
	ptypes.CursorMove:       52,  // fleur
	ptypes.CursorProgress:   150, // watch
	ptypes.CursorHelp:       92,  // question_arrow
	ptypes.CursorNotAllowed: 0,   // X_cursor
	ptypes.CursorEWResize:   108, // sb_h_double_arrow
	ptypes.CursorNSResize:   116, // sb_v_double_arrow
	ptypes.CursorNESWResize: 136, // top_right_corner
	ptypes.CursorNWSEResize: 134, // top_left_corner
	ptypes.CursorGrab:       58,  // hand1
	ptypes.CursorNone:       -1,  // blank
}

func (w *Window) cursorID(cur ptypes.Cursor) (uint32, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if id := w.cursors[cur]; id != 0 {
		return id, nil
	}
	c := w.c
	id, err := c.newID()
	if err != nil {
		return 0, err
	}
	if g := cursorGlyphs[cur]; g >= 0 {
		if w.curFont == 0 {
			fid, err := c.newID()
			if err != nil {
				return 0, err
			}
			name := "cursor"
			if err := c.sendVoid(newReq(opOpenFont, 0, 8+len(name)).u32(fid).u16(uint16(len(name))).zero(2).str(name).pad()); err != nil {
				return 0, err
			}
			w.curFont = fid
		}
		r := newReq(opCreateGlyphCursor, 0, 28).u32(id).u32(w.curFont).u32(w.curFont).
			u16(uint16(g)).u16(uint16(g + 1)).u16(0).u16(0).u16(0).u16(0xffff).u16(0xffff).u16(0xffff)
		if err := c.sendVoid(r); err != nil {
			return 0, err
		}
	} else {
		// Invisible cursor: 1x1 depth-1 pixmap cleared to 0 as source and mask.
		pix, err := c.newID()
		if err != nil {
			return 0, err
		}
		gc, err := c.newID()
		if err != nil {
			return 0, err
		}
		c.sendVoid(newReq(opCreatePixmap, 1, 12).u32(pix).u32(w.id).u16(1).u16(1))
		const gcForeground = 1 << 2
		c.sendVoid(newReq(opCreateGC, 0, 16).u32(gc).u32(pix).u32(gcForeground).u32(0))
		c.sendVoid(newReq(70 /* PolyFillRectangle */, 0, 16).u32(pix).u32(gc).i16(0).i16(0).u16(1).u16(1))
		c.sendVoid(newReq(opCreateCursor, 0, 28).u32(id).u32(pix).u32(pix).
			u16(0).u16(0).u16(0).u16(0).u16(0).u16(0).u16(0).u16(0))
		c.sendVoid(newReq(opFreeGC, 0, 4).u32(gc))
		c.sendVoid(newReq(opFreePixmap, 0, 4).u32(pix))
	}
	w.cursors[cur] = id
	return id, nil
}

// SetCursor changes the pointer shape over the window.
func (w *Window) SetCursor(cur ptypes.Cursor) {
	if cur < 0 || int(cur) >= ptypes.NumCursors {
		cur = ptypes.CursorDefault
	}
	w.mu.Lock()
	same := w.cursor == cur && w.cursors[cur] != 0
	w.mu.Unlock()
	if same {
		return
	}
	id, err := w.cursorID(cur)
	if err != nil {
		w.c.logf("x11: cursor: %v", err)
		return
	}
	w.mu.Lock()
	w.cursor = cur
	w.mu.Unlock()
	w.c.sendVoid(newReq(opChangeWindowAttributes, 0, 12).u32(w.id).u32(cwCursor).u32(id))
}

// --- events ---

func (w *Window) emit(e ptypes.Event) {
	select {
	case w.events <- e:
	case <-w.closing:
	}
}

func (w *Window) eventLoop() {
	defer close(w.done)
	defer close(w.events)
	for {
		ev, ok := w.c.nextEvent()
		if !ok {
			return
		}
		w.handle(ev)
		select {
		case <-w.closing:
			return
		default:
		}
	}
}

func i16at(b []byte) int { return int(int16(le.Uint16(b))) }

func (w *Window) keymap() *keymap {
	w.kmMu.Lock()
	defer w.kmMu.Unlock()
	return w.km
}

func (w *Window) buttonsFromState(state uint16) int {
	b := w.extraButtons
	if state&stButton1 != 0 {
		b |= ptypes.ButtonsLeft
	}
	if state&stButton2 != 0 {
		b |= ptypes.ButtonsMiddle
	}
	if state&stButton3 != 0 {
		b |= ptypes.ButtonsRight
	}
	return b
}

// xButton maps X button numbers 1-3, 8, 9 to DOM button and buttons bit.
func xButton(detail byte) (button, bit int, ok bool) {
	switch detail {
	case 1:
		return ptypes.ButtonLeft, ptypes.ButtonsLeft, true
	case 2:
		return ptypes.ButtonMiddle, ptypes.ButtonsMiddle, true
	case 3:
		return ptypes.ButtonRight, ptypes.ButtonsRight, true
	case 8:
		return ptypes.ButtonBack, ptypes.ButtonsBack, true
	case 9:
		return ptypes.ButtonForward, ptypes.ButtonsForward, true
	}
	return 0, 0, false
}

// wheelStep is the pixel delta reported per wheel notch (3 lines of 16px).
const wheelStep = 48

// reloadKeymap re-reads the keyboard mapping (event goroutine).
func (w *Window) reloadKeymap() {
	if km, err := w.c.loadKeymap(); err == nil {
		w.kmMu.Lock()
		w.km = km
		w.kmMu.Unlock()
	}
}

func (w *Window) handle(ev [32]byte) {
	code := ev[0] & 0x7f
	if w.xkbEvents && code == w.xkbEventBase && code >= 64 {
		// XkbNewKeyboardNotify (0) or XkbMapNotify (1).
		// Bursts are coalesced: reload once for the last of them.
		if next, ok := w.c.peekEvent(); ok && next[0]&0x7f == code && (next[1] == 0 || next[1] == 1) {
			return
		}
		if ev[1] == 0 || ev[1] == 1 {
			w.reloadKeymap()
		}
		return
	}
	switch code {
	case evKeyPress, evKeyRelease:
		w.handleKey(ev)
	case evButtonPress, evButtonRelease:
		if le.Uint32(ev[12:]) != w.id {
			return
		}
		w.lastTime.Store(le.Uint32(ev[4:]))
		detail := ev[1]
		state := le.Uint16(ev[28:])
		x, y := i16at(ev[24:]), i16at(ev[26:])
		mods := w.keymap().mods(state)
		if detail >= 4 && detail <= 7 {
			if code == evButtonPress {
				we := ptypes.WheelEvent{X: x, Y: y, DeltaMode: ptypes.DeltaPixel, Mods: mods}
				switch detail {
				case 4:
					we.DY = -wheelStep
				case 5:
					we.DY = wheelStep
				case 6:
					we.DX = -wheelStep
				case 7:
					we.DX = wheelStep
				}
				if mods&ptypes.ModShift != 0 && we.DX == 0 {
					we.DX, we.DY = we.DY, 0 // Shift+wheel scrolls horizontally
				}
				w.emit(we)
			}
			return
		}
		button, bit, ok := xButton(detail)
		if !ok {
			return
		}
		buttons := w.buttonsFromState(state)
		kind := ptypes.MouseDown
		if code == evButtonPress {
			buttons |= bit
			if bit&(ptypes.ButtonsBack|ptypes.ButtonsForward) != 0 {
				w.extraButtons |= bit
			}
		} else {
			kind = ptypes.MouseUp
			buttons &^= bit
			w.extraButtons &^= bit
		}
		w.emit(ptypes.MouseEvent{X: x, Y: y, Button: button, Buttons: buttons, Mods: mods, Kind: kind})
	case evMotionNotify:
		if le.Uint32(ev[12:]) != w.id {
			return
		}
		state := le.Uint16(ev[28:])
		w.emit(ptypes.MouseEvent{X: i16at(ev[24:]), Y: i16at(ev[26:]), Buttons: w.buttonsFromState(state),
			Mods: w.keymap().mods(state), Kind: ptypes.MouseMove})
	case evEnterNotify, evLeaveNotify:
		if le.Uint32(ev[12:]) != w.id || ev[30] != 0 /* mode Normal */ || ev[1] == 2 /* Inferior */ {
			return
		}
		state := le.Uint16(ev[28:])
		kind := ptypes.MouseEnter
		if code == evLeaveNotify {
			kind = ptypes.MouseLeave
		}
		w.emit(ptypes.MouseEvent{X: i16at(ev[24:]), Y: i16at(ev[26:]), Buttons: w.buttonsFromState(state),
			Mods: w.keymap().mods(state), Kind: kind})
	case evFocusIn, evFocusOut:
		detail, mode := ev[1], ev[8]
		if le.Uint32(ev[4:]) != w.id || mode == 1 || mode == 2 || detail == 5 /* Pointer */ || detail == 7 /* None */ {
			return
		}
		if code == evFocusOut {
			w.pressed = [256]bool{}
			w.repeatNext = [256]bool{}
			w.compose.Reset()
		}
		w.emit(ptypes.FocusEvent{Focused: code == evFocusIn})
	case evExpose:
		if le.Uint32(ev[4:]) != w.id {
			return
		}
		x, y := int(le.Uint16(ev[8:])), int(le.Uint16(ev[10:]))
		r := image.Rect(x, y, x+int(le.Uint16(ev[12:])), y+int(le.Uint16(ev[14:])))
		w.exposeAcc = w.exposeAcc.Union(r)
		if le.Uint16(ev[16:]) == 0 {
			w.emit(ptypes.ExposeEvent{Rect: w.exposeAcc})
			w.exposeAcc = image.Rectangle{}
		}
	case evConfigureNotify:
		if le.Uint32(ev[8:]) != w.id {
			return
		}
		nw, nh := int(le.Uint16(ev[20:])), int(le.Uint16(ev[22:]))
		w.mu.Lock()
		changed := nw != w.w || nh != w.h
		w.w, w.h = nw, nh
		w.mu.Unlock()
		if changed && nw > 0 && nh > 0 {
			w.emit(ptypes.ResizeEvent{W: nw, H: nh})
		}
	case evClientMessage:
		if le.Uint32(ev[4:]) != w.id || ev[1] != 32 || le.Uint32(ev[8:]) != w.atoms.wmProtocols {
			return
		}
		switch le.Uint32(ev[12:]) {
		case w.atoms.wmDeleteWindow:
			w.emit(ptypes.CloseEvent{})
		case w.atoms.netWMPing:
			reply := ev
			reply[0] = evClientMessage
			root := w.c.screen.Root
			le.PutUint32(reply[4:], root)
			const substructureNotify, substructureRedirect = 1 << 19, 1 << 20
			w.c.sendEvent(false, root, substructureNotify|substructureRedirect, reply)
		}
	case evMappingNotify:
		if ev[4] == 0 || ev[4] == 1 { // Modifier or Keyboard
			w.reloadKeymap()
		}
	case evSelectionRequest:
		w.handleSelectionRequest(ev)
	case evSelectionClear:
		w.handleSelectionClear(ev)
	case evPropertyNotify:
		win, atom := le.Uint32(ev[4:]), le.Uint32(ev[8:])
		switch {
		case win == w.id:
			w.lastTime.Store(le.Uint32(ev[12:]))
			if atom != 0 && atom == w.atoms.netWMState {
				w.updateFullscreenState()
			}
		case win == w.c.screen.Root:
			if atom != 0 && atom == w.atoms.resourceManager {
				w.updateScale()
			}
		default:
			w.handleIncrProperty(ev)
		}
	}
}

func (w *Window) handleKey(ev [32]byte) {
	if le.Uint32(ev[12:]) != w.id {
		return
	}
	code := ev[0] & 0x7f
	kc := ev[1]
	t := le.Uint32(ev[4:])
	w.lastTime.Store(t)
	state := le.Uint16(ev[28:])
	down := code == evKeyPress
	repeat := false
	if down {
		if ev[31] == keyRepeatMark || w.repeatNext[kc] || (w.detectable && w.pressed[kc]) {
			repeat = true
		}
		w.repeatNext[kc] = false
		w.pressed[kc] = true
	} else {
		// Without detectable auto-repeat the server sends Release+Press
		// pairs with the same timestamp: fold them into a repeat.
		if next, ok := w.c.peekEvent(); ok && next[0]&0x7f == evKeyPress && next[1] == kc &&
			le.Uint32(next[4:]) == t && le.Uint32(next[12:]) == w.id {
			w.repeatNext[kc] = true
			return
		}
		w.pressed[kc] = false
	}
	km := w.keymap()
	ks := km.lookup(kc, state)
	mods := km.mods(state)
	if m := modForKeysym(ks); m != 0 {
		if down {
			mods |= m
		} else {
			mods &^= m
		}
	}
	var key, text string
	if down {
		key, text = w.compose.KeyDown(ks, mods)
	} else {
		key, _ = KeysymKey(ks)
		if ks == 0 {
			key = "Unidentified"
		}
	}
	w.emit(ptypes.KeyEvent{Key: key, Code: KeycodeCode(kc), Text: text, Mods: mods, Down: down, Repeat: repeat,
		Keycode: uint32(kc), Keysym: ks})
}
