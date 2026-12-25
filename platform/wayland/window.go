//go:build linux

package wayland

import (
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// AppID is the xdg_toplevel app_id (desktop file name) of browser windows.
var AppID = brand.AppID

// Window is a Wayland xdg_toplevel implementing platform.Window,
// platform.Clipboard, platform.PrimarySelection, platform.Scaler and
// platform.Fullscreener.
type Window struct {
	c *conn

	registry *object

	// Globals (bound during Open; outputs and the seat may come later).
	gmu            sync.Mutex
	globals        map[uint32]global // registry name -> global
	compositor     *object
	shm            *object
	wmBase         *object
	decoMgr        *object
	viewporter     *object
	fracMgr        *object
	cursorShapeMgr *object
	ddm            *object
	primaryMgr     *object
	iconMgr        *object // xdg_toplevel_icon_manager_v1 (icon.go)

	surface    *object
	xdgSurface *object
	toplevel   *object
	deco       *object
	viewport   *object
	frac       *object

	mu         sync.Mutex
	title      string
	lw, lh     int // logical (surface-local) size
	bw, bh     int // buffer (device-pixel) size
	outputs    map[uint32]*output
	entered    map[uint32]bool
	prefScale  int // wl_surface.preferred_buffer_scale (0 = not sent)
	frac120    int // fractional scale * 120 (0 = not sent)
	scale      float64
	intScale   int // buffer scale when not using the viewport
	sentScale  int // buffer scale last sent with set_buffer_scale
	sentDest   image.Point
	sentGeom   image.Point // logical size last sent with xdg_surface.set_window_geometry
	fullscreen bool
	maximized  bool
	prevLW     int // last windowed (not fullscreen/maximized) logical size
	prevLH     int
	savedW     int // windowed size to restore after fullscreen/maximized
	savedH     int
	wantFull   bool
	wantMax    bool // open maximized (placement.go)
	suspended  bool // xdg_toplevel "suspended" state (placement.go)
	// maxBeforeFull: maximized when the window last went fullscreen
	maxBeforeFull bool
	configured    bool
	configCh      chan struct{}
	pendW         int
	pendH         int
	pendStates    []uint32
	closed        bool
	decoration    uint32 // decoration mode in effect (0 = none / client)
	pendDeco      uint32 // pending zxdg_toplevel_decoration_v1.configure mode
	pendDecoSet   bool
	// tiled: xdg_toplevel tiled_* edges (csd.go)
	tiled ptypes.ResizeEdge

	// Presentation (guarded by mu; presentMu serializes Present).
	presentMu    sync.Mutex
	bufs         []*shmBuffer
	attached     bool // a buffer has been committed
	frameCB      *object
	framePending bool
	frameSince   time.Time
	pendingBuf   *shmBuffer
	pendingDmg   image.Rectangle

	inp  atomic.Pointer[input]
	clip *selections

	evq     evQueue
	events  chan ptypes.Event
	closing chan struct{}
	done    chan struct{}
}

type global struct {
	iface   string
	version uint32
	bound   *object
}

type output struct {
	name  uint32
	scale int
	// current mode in hardware pixels, transform applied (screen.go)
	modeW, modeH int
	transform    int
}

// Open creates a window on $WAYLAND_DISPLAY.
func Open(title string, w, h int) (*Window, error) {
	return OpenDisplayWith("", title, w, h, ptypes.OpenOptions{})
}

// OpenWith creates a window on $WAYLAND_DISPLAY at a saved placement
// (placement.go: maximized; the position is the compositor's choice).
func OpenWith(title string, w, h int, o ptypes.OpenOptions) (*Window, error) {
	return OpenDisplayWith("", title, w, h, o)
}

// OpenDisplay creates a window on the named compositor socket (a
// WAYLAND_DISPLAY value: a name in $XDG_RUNTIME_DIR or an absolute path;
// "" means $WAYLAND_DISPLAY). w and h are the initial size in logical
// (surface) pixels; with a scale factor S the back buffer is S times
// larger, see Size and ScaleFactor.
func OpenDisplay(display, title string, w, h int) (*Window, error) {
	return OpenDisplayWith(display, title, w, h, ptypes.OpenOptions{})
}

// OpenDisplayWith is OpenDisplay at a saved placement (placement.go).
func OpenDisplayWith(display, title string, w, h int, o ptypes.OpenOptions) (*Window, error) {
	if w <= 0 || h <= 0 || w > maxBufferDim || h > maxBufferDim {
		return nil, fmt.Errorf("wayland: bad window size %dx%d", w, h)
	}
	c, err := dial(display)
	if err != nil {
		return nil, err
	}
	win, err := newWindow(c, title, w, h, o)
	if err != nil {
		c.close()
		return nil, err
	}
	return win, nil
}

func newWindow(c *conn, title string, w, h int, o ptypes.OpenOptions) (_ *Window, err error) {
	win := &Window{c: c, globals: map[uint32]global{}, lw: w, lh: h, title: title,
		outputs: map[uint32]*output{}, entered: map[uint32]bool{}, scale: 1, intScale: 1, sentScale: 1,
		configCh: make(chan struct{}), events: make(chan ptypes.Event, 256),
		closing: make(chan struct{}), done: make(chan struct{})}
	win.evq.init()
	win.bw, win.bh = w, h
	c.start()
	go func() {
		<-c.done
		win.evq.close()
	}()
	go win.pump()
	defer func() {
		if err != nil {
			// The caller closes the connection; release the buffers
			// and the key-repeat timer this attempt created.
			c.close()
			win.freeBuffers()
		}
	}()

	win.registry, err = c.create(c.display, opDisplayGetRegistry, ifRegistry, 1,
		func(*object) handler { return win.handleRegistry },
		func(m *msg, reg *object) { m.u32(reg.id) })
	if err != nil {
		return nil, err
	}
	if err := c.roundtrip(); err != nil {
		return nil, err
	}
	if err := win.bindGlobals(); err != nil {
		return nil, err
	}
	// A second roundtrip collects wl_output scales, seat capabilities and
	// the keymap before the window is mapped.
	if err := c.roundtrip(); err != nil {
		return nil, err
	}
	win.applyOpenOptions(o) // placement.go
	if err := win.createSurface(); err != nil {
		return nil, err
	}
	if err := c.roundtrip(); err != nil {
		return nil, err
	}
	t := time.NewTimer(roundtripTimeout)
	defer t.Stop()
	select {
	case <-win.configCh:
	case <-c.done:
		return nil, c.closeError()
	case <-t.C:
		return nil, errors.New("wayland: compositor did not configure the window")
	}
	// Map the window with a blank frame so it appears even before the
	// first Present.
	win.mu.Lock()
	bw, bh := win.bw, win.bh
	win.mu.Unlock()
	blank := image.NewRGBA(image.Rect(0, 0, bw, bh))
	for i := range blank.Pix {
		blank.Pix[i] = 0xff
	}
	if err := win.Present(blank, blank.Rect); err != nil {
		return nil, err
	}
	return win, nil
}

func (w *Window) handleRegistry(op uint16, args []arg) {
	switch op {
	case 0: // global
		name, ifc, ver := args[0].u, args[1].s, args[2].u
		if len(ifc) > 128 {
			return
		}
		w.gmu.Lock()
		if len(w.globals) < 4096 {
			w.globals[name] = global{iface: ifc, version: ver}
		}
		late := w.compositor != nil
		w.gmu.Unlock()
		if late {
			// Hot-plugged outputs and late seats.
			switch ifc {
			case "wl_output":
				w.bindOutput(name, ver)
			case "wl_seat":
				if w.inp.Load() == nil {
					w.bindSeat(name, ver)
				}
			}
		}
	case 1: // global_remove
		name := args[0].u
		w.gmu.Lock()
		g, ok := w.globals[name]
		delete(w.globals, name)
		w.gmu.Unlock()
		if !ok || g.bound == nil {
			return
		}
		if g.iface == "wl_output" {
			w.mu.Lock()
			delete(w.outputs, g.bound.id)
			delete(w.entered, g.bound.id)
			w.mu.Unlock()
			if g.bound.version >= 3 {
				w.c.destroy(g.bound, opOutputRelease)
			} else {
				w.c.destroyed(g.bound)
			}
			w.updateScale()
		}
	}
}

// bind binds a global to a new object.
func (w *Window) bind(name uint32, ifc *iface, version uint32, h handler) (*object, error) {
	return w.bindWith(name, ifc, version, h, nil)
}

// bindWith is bind with a lock-free hook that runs after the object
// exists but before the bind request is written (events may arrive right
// after).
func (w *Window) bindWith(name uint32, ifc *iface, version uint32, h handler, pre func(*object)) (*object, error) {
	o, err := w.c.create(w.registry, opRegistryBind, ifc, version,
		func(o *object) handler {
			if pre != nil {
				pre(o)
			}
			return h
		},
		func(m *msg, o *object) {
			m.u32(name).str(ifc.name).u32(version).u32(o.id)
		})
	if err != nil {
		return nil, err
	}
	w.gmu.Lock()
	if g, ok := w.globals[name]; ok {
		g.bound = o
		w.globals[name] = g
	}
	w.gmu.Unlock()
	return o, nil
}

func minVer(have, want uint32) uint32 {
	if have < want {
		return have
	}
	return want
}

func (w *Window) bindGlobals() error {
	w.gmu.Lock()
	type gl struct {
		name uint32
		g    global
	}
	var list []gl
	for name, g := range w.globals {
		list = append(list, gl{name, g})
	}
	w.gmu.Unlock()
	// Deterministic order: by registry name.
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].name < list[j-1].name; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	var err error
	var seatName, seatVer uint32
	for _, e := range list {
		name, ver := e.name, e.g.version
		if ver == 0 {
			continue
		}
		var o *object
		switch e.g.iface {
		case "wl_compositor":
			if w.compositor == nil {
				o, err = w.bind(name, ifCompositor, minVer(ver, 6), nil)
				w.compositor = o
			}
		case "wl_shm":
			if w.shm == nil {
				o, err = w.bind(name, ifShm, 1, nil)
				w.shm = o
			}
		case "xdg_wm_base":
			if w.wmBase == nil {
				o, err = w.bind(name, ifWmBase, minVer(ver, 6), w.handleWmBase)
				w.wmBase = o
			}
		case "zxdg_decoration_manager_v1":
			if w.decoMgr == nil {
				w.decoMgr, err = w.bind(name, ifDecorationManager, 1, nil)
			}
		case "wp_viewporter":
			if w.viewporter == nil {
				w.viewporter, err = w.bind(name, ifViewporter, 1, nil)
			}
		case "wp_fractional_scale_manager_v1":
			if w.fracMgr == nil {
				w.fracMgr, err = w.bind(name, ifFractionalScaleMgr, 1, nil)
			}
		case "wp_cursor_shape_manager_v1":
			if w.cursorShapeMgr == nil {
				w.cursorShapeMgr, err = w.bind(name, ifCursorShapeManager, 1, nil)
			}
		case "wl_data_device_manager":
			if w.ddm == nil {
				w.ddm, err = w.bind(name, ifDataDeviceManager, minVer(ver, 3), nil)
			}
		case "xdg_toplevel_icon_manager_v1":
			if w.iconMgr == nil {
				w.iconMgr, err = w.bind(name, ifToplevelIconMgr, 1, nil)
			}
		case "zwp_primary_selection_device_manager_v1":
			if w.primaryMgr == nil {
				w.primaryMgr, err = w.bind(name, ifPrimaryManager, 1, nil)
			}
		case "wl_output":
			w.bindOutput(name, ver)
		case "wl_seat":
			if seatName == 0 {
				seatName, seatVer = name, ver
			}
		}
		if err != nil {
			return err
		}
	}
	if w.compositor == nil || w.shm == nil || w.wmBase == nil {
		return errors.New("wayland: compositor lacks wl_compositor, wl_shm or xdg_wm_base")
	}
	w.clip = newSelections(w)
	if seatName != 0 {
		w.bindSeat(seatName, seatVer)
	}
	return nil
}

func (w *Window) bindOutput(name, ver uint32) {
	out := &output{name: name, scale: 1}
	o, err := w.bind(name, ifOutput, minVer(ver, 4), func(op uint16, args []arg) {
		// screen.go: geometry, mode, done
		w.outputEvent(out, op, args)
		if op == 3 { // scale
			s := int(args[0].i())
			if s < 1 {
				s = 1
			}
			if s > 8 {
				s = 8
			}
			w.mu.Lock()
			out.scale = s
			w.mu.Unlock()
			w.updateScale()
		}
	})
	if err != nil {
		return
	}
	w.gmu.Lock()
	g, live := w.globals[name]
	if live && g.bound == o {
		w.mu.Lock()
		if len(w.outputs) < 64 {
			w.outputs[o.id] = out
		}
		w.mu.Unlock()
	}
	w.gmu.Unlock()
	if !live || g.bound != o {
		if o.version >= 3 {
			w.c.destroy(o, opOutputRelease)
		} else {
			w.c.destroyed(o)
		}
	}
}

func (w *Window) handleWmBase(op uint16, args []arg) {
	if op == 0 { // ping
		w.c.request(w.wmBase, opWmBasePong, func(m *msg) { m.u32(args[0].u) })
	}
}

func clampTitle(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > 1024 {
		s = s[:1024]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func (w *Window) createSurface() error {
	c := w.c
	var err error
	w.surface, err = c.create(w.compositor, opCompositorCreateSurface, ifSurface, w.compositor.version,
		func(*object) handler { return w.handleSurface },
		func(m *msg, s *object) { m.u32(s.id) })
	if err != nil {
		return err
	}
	if w.fracMgr != nil && w.viewporter != nil {
		if w.viewport, err = c.create(w.viewporter, opViewporterGetViewport, ifViewport, 1, nil,
			func(m *msg, vp *object) { m.u32(vp.id).u32(w.surface.id) }, w.surface); err != nil {
			return err
		}
		if w.frac, err = c.create(w.fracMgr, opFracMgrGetFractionalScale, ifFractionalScale, 1,
			func(*object) handler { return w.handleFractional },
			func(m *msg, f *object) { m.u32(f.id).u32(w.surface.id) }, w.surface); err != nil {
			return err
		}
	}
	if w.xdgSurface, err = c.create(w.wmBase, opWmBaseGetXdgSurface, ifXdgSurface, w.wmBase.version,
		func(*object) handler { return w.handleXdgSurface },
		func(m *msg, xs *object) { m.u32(xs.id).u32(w.surface.id) }, w.surface); err != nil {
		return err
	}
	if w.toplevel, err = c.create(w.xdgSurface, opXdgSurfaceGetToplevel, ifToplevel, w.wmBase.version,
		func(*object) handler { return w.handleToplevel },
		func(m *msg, tl *object) { m.u32(tl.id) }); err != nil {
		return err
	}
	c.request(w.toplevel, opToplevelSetTitle, func(m *msg) { m.str(clampTitle(w.title)) })
	c.request(w.toplevel, opToplevelSetAppID, func(m *msg) { m.str(AppID) })
	w.setDefaultIcon() // icon.go: the logo, with the next commit
	c.request(w.toplevel, opToplevelSetMinSize, func(m *msg) { m.i32(32).i32(32) })
	if w.decoMgr != nil {
		if w.deco, err = c.create(w.decoMgr, opDecoMgrGetToplevelDecoration, ifToplevelDecoration, 1,
			func(*object) handler { return w.handleDecoration },
			func(m *msg, d *object) { m.u32(d.id).u32(w.toplevel.id) }, w.toplevel); err != nil {
			return err
		}
		c.request(w.deco, opDecoSetMode, func(m *msg) { m.u32(decorationModeServerSide) })
	}
	w.requestOpenState() // placement.go: set_maximized before the first commit
	return c.request(w.surface, opSurfaceCommit, nil)
}

func (w *Window) handleDecoration(op uint16, args []arg) {
	if op != 0 {
		return
	}
	// Per xdg-decoration-unstable-v1, decoration configure is double-buffered
	// and must be latched on the next xdg_surface.configure.
	w.mu.Lock()
	w.pendDeco = args[0].u
	w.pendDecoSet = true
	w.mu.Unlock()
}

func (w *Window) handleSurface(op uint16, args []arg) {
	switch op {
	case 0, 1: // enter, leave
		id := args[0].u
		w.mu.Lock()
		if _, ok := w.outputs[id]; ok {
			if op == 0 {
				w.entered[id] = true
			} else {
				delete(w.entered, id)
			}
		}
		w.mu.Unlock()
		w.updateScale()
		w.evq.push(ptypes.ScreenEvent{}) // screen.go: another output
	case 2: // preferred_buffer_scale
		s := int(args[0].i())
		if s < 1 || s > 8 {
			return
		}
		w.mu.Lock()
		w.prefScale = s
		w.mu.Unlock()
		w.updateScale()
	}
}

func (w *Window) handleFractional(op uint16, args []arg) {
	if op != 0 {
		return
	}
	s := args[0].u
	if s < 30 || s > 8*120 {
		return
	}
	w.mu.Lock()
	w.frac120 = int(s)
	w.mu.Unlock()
	w.updateScale()
}

// computeBufferSize derives the buffer size and scale from the logical
// size and scale state. Called with mu held.
func (w *Window) computeBufferSize() (bw, bh int, scale float64, intScale int) {
	if w.frac120 > 0 && w.viewport != nil {
		f := w.frac120
		bw = (w.lw*f + 60) / 120
		bh = (w.lh*f + 60) / 120
		scale, intScale = float64(f)/120, 1
	} else {
		s := w.prefScale
		if s == 0 {
			s = 1
			for id := range w.entered {
				if o := w.outputs[id]; o != nil && o.scale > s {
					s = o.scale
				}
			}
			if len(w.entered) == 0 {
				// Not yet on any output (before mapping): guess the
				// largest output scale so the first frame is sharp.
				for _, o := range w.outputs {
					s = max(s, o.scale)
				}
			}
		}
		if w.surface != nil && w.surface.version < 3 {
			s = 1
		}
		bw, bh, scale, intScale = w.lw*s, w.lh*s, float64(s), s
	}
	for bw > maxBufferDim || bh > maxBufferDim || bw*bh > maxBufferPixels {
		// Absurd sizes from the compositor: shrink the logical size.
		w.lw, w.lh = max(1, w.lw/2), max(1, w.lh/2)
		bw, bh = max(1, bw/2), max(1, bh/2)
	}
	return max(bw, 1), max(bh, 1), scale, intScale
}

// updateScale recomputes the scale after an output/scale event and emits
// ScaleEvent / ResizeEvent / ExposeEvent as needed.
func (w *Window) updateScale() {
	w.mu.Lock()
	oldScale, oldW, oldH := w.scale, w.bw, w.bh
	w.bw, w.bh, w.scale, w.intScale = w.computeBufferSize()
	scale, bw, bh := w.scale, w.bw, w.bh
	configured := w.configured
	w.mu.Unlock()
	if !configured {
		return
	}
	if scale != oldScale {
		w.evq.push(ptypes.ScaleEvent{Scale: scale})
	}
	if bw != oldW || bh != oldH {
		w.evq.push(ptypes.ResizeEvent{W: bw, H: bh})
		w.evq.push(ptypes.ExposeEvent{Rect: image.Rect(0, 0, bw, bh)})
	}
}

func (w *Window) handleToplevel(op uint16, args []arg) {
	switch op {
	case 0: // configure
		ww, hh := int(args[0].i()), int(args[1].i())
		st := args[2].a
		var states []uint32
		for i := 0; i+4 <= len(st) && len(states) < 64; i += 4 {
			states = append(states, ne.Uint32(st[i:]))
		}
		w.mu.Lock()
		w.pendW, w.pendH, w.pendStates = ww, hh, states
		w.mu.Unlock()
	case 1: // close
		w.evq.push(ptypes.CloseEvent{})
	}
}

func (w *Window) handleXdgSurface(op uint16, args []arg) {
	if op != 0 {
		return
	}
	serial := args[0].u
	w.mu.Lock()
	if !w.fullscreen && !w.maximized {
		w.prevLW, w.prevLH = w.lw, w.lh
	}
	if w.pendW > 0 && w.pendH > 0 {
		w.lw, w.lh = min(w.pendW, maxBufferDim), min(w.pendH, maxBufferDim)
	}
	oldFrame := w.frameStateLocked()
	if w.pendDecoSet {
		w.decoration = w.pendDeco
		w.pendDecoSet = false
	}
	full, maxed, susp := false, false, false
	var tiled ptypes.ResizeEdge
	for _, s := range w.pendStates {
		switch s {
		case toplevelStateFullscreen:
			full = true
		case toplevelStateMaximized:
			maxed = true
		case toplevelStateSuspended:
			susp = true
		case toplevelStateTiledLeft:
			tiled |= ptypes.ResizeEdgeLeft
		case toplevelStateTiledRight:
			tiled |= ptypes.ResizeEdgeRight
		case toplevelStateTiledTop:
			tiled |= ptypes.ResizeEdgeTop
		case toplevelStateTiledBottom:
			tiled |= ptypes.ResizeEdgeBottom
		}
	}
	suspChanged := susp != w.suspended && w.configured
	w.suspended = susp
	if (full || maxed) && !w.fullscreen && !w.maximized && w.configured {
		w.savedW, w.savedH = w.prevLW, w.prevLH
	}
	if full && !w.fullscreen {
		w.maxBeforeFull = w.maximized || (maxed && !w.configured)
	}
	if !full && !maxed && (w.fullscreen || w.maximized) && w.pendW <= 0 && w.savedW > 0 {
		// Leaving fullscreen/maximized with "client's choice": restore
		// the windowed size.
		w.lw, w.lh = w.savedW, w.savedH
	}
	w.pendW, w.pendH = 0, 0
	w.fullscreen, w.maximized, w.tiled = full, maxed, tiled
	newFrame := w.frameStateLocked()
	if !full && !maxed {
		w.prevLW, w.prevLH = w.lw, w.lh
	}
	oldW, oldH, oldScale := w.bw, w.bh, w.scale
	w.bw, w.bh, w.scale, w.intScale = w.computeBufferSize()
	bw, bh, scale := w.bw, w.bh, w.scale
	first := !w.configured
	w.configured = true
	w.mu.Unlock()
	w.c.request(w.xdgSurface, opXdgSurfaceAckConfigure, func(m *msg) { m.u32(serial) })
	if first {
		close(w.configCh)
		return
	}
	if suspChanged { // placement.go: minimized or fully hidden (xdg_toplevel v6 "suspended")
		w.evq.push(ptypes.WindowStateEvent{Hidden: susp})
	}
	if newFrame != oldFrame {
		w.evq.push(ptypes.WindowFrameEvent{State: newFrame})
	}
	if scale != oldScale {
		w.evq.push(ptypes.ScaleEvent{Scale: scale})
	}
	if bw != oldW || bh != oldH {
		w.evq.push(ptypes.ResizeEvent{W: bw, H: bh})
		w.evq.push(ptypes.ExposeEvent{Rect: image.Rect(0, 0, bw, bh)})
		return
	}
	// Same size: commit so that the ack takes effect.
	w.mu.Lock()
	if w.attached && !w.framePending {
		w.c.request(w.surface, opSurfaceCommit, nil)
	}
	w.mu.Unlock()
}

// Size returns the buffer size in device pixels.
func (w *Window) Size() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bw, w.bh
}

// LogicalSize returns the surface size in logical pixels.
func (w *Window) LogicalSize() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lw, w.lh
}

// ScaleFactor returns device pixels per logical pixel.
func (w *Window) ScaleFactor() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scale
}

// SetTitle sets the toplevel title.
func (w *Window) SetTitle(title string) {
	w.mu.Lock()
	w.title = title
	w.mu.Unlock()
	w.c.request(w.toplevel, opToplevelSetTitle, func(m *msg) { m.str(clampTitle(title)) })
}

// SetFullscreen asks the compositor to make the window fullscreen (on
// the output of its choice) or to restore it.
func (w *Window) SetFullscreen(on bool) error {
	w.mu.Lock()
	w.wantFull = on
	w.mu.Unlock()
	if on {
		return w.c.request(w.toplevel, opToplevelSetFullscreen, func(m *msg) { m.u32(0) })
	}
	return w.c.request(w.toplevel, opToplevelUnsetFullscreen, nil)
}

// IsFullscreen reports whether the compositor has made the window
// fullscreen.
func (w *Window) IsFullscreen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fullscreen
}

// Events returns the event channel.
func (w *Window) Events() <-chan ptypes.Event { return w.events }

// Present copies the dirty part of img (image coordinates are window
// device-pixel coordinates) into a free shm buffer and commits it. When
// the compositor has not yet asked for a new frame (frame callback
// pending) the commit is deferred until it does, coalescing presents.
func (w *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("wayland: nil image")
	}
	w.presentMu.Lock()
	defer w.presentMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrClosed
	}
	if w.c.isClosed() {
		return w.c.closeError()
	}
	if !w.configured {
		return nil
	}
	full := image.Rect(0, 0, w.bw, w.bh)
	dirty = dirty.Intersect(full)
	if dirty.Empty() && w.attached {
		return nil
	}
	buf := w.pendingBuf
	if buf != nil && (buf.w != w.bw || buf.h != w.bh) {
		w.retire(buf)
		buf, w.pendingBuf = nil, nil
	}
	if buf == nil {
		var err error
		if buf, err = w.freeBuffer(); err != nil {
			return err
		}
		if buf == nil {
			// Every buffer is held by the compositor: drop this frame but
			// remember its damage.
			for _, b := range w.bufs {
				b.damage = b.damage.Union(dirty)
			}
			return nil
		}
	}
	buf.copyFrom(img, buf.damage.Union(dirty))
	buf.damage = image.Rectangle{}
	for _, b := range w.bufs {
		if b != buf {
			b.damage = b.damage.Union(dirty)
		}
	}
	if !w.attached {
		dirty = full
	}
	if w.framePending && time.Since(w.frameSince) < time.Second {
		w.pendingBuf = buf
		w.pendingDmg = w.pendingDmg.Union(dirty)
		return nil
	}
	w.pendingBuf = nil
	dmg := w.pendingDmg.Union(dirty)
	w.pendingDmg = image.Rectangle{}
	return w.commitBuffer(buf, dmg)
}

// freeBuffer returns a buffer of the current size that the compositor
// does not hold, allocating one if needed (at most 3). Called with mu.
func (w *Window) freeBuffer() (*shmBuffer, error) {
	for _, b := range append([]*shmBuffer(nil), w.bufs...) {
		if (b.w != w.bw || b.h != w.bh) && !b.stale {
			w.retire(b)
		}
	}
	for _, b := range w.bufs {
		if !b.busy && !b.stale && b != w.pendingBuf {
			return b, nil
		}
	}
	live := 0
	for _, b := range w.bufs {
		if !b.stale {
			live++
		}
	}
	const maxTotalShmBuffers = 6
	if live >= 3 || len(w.bufs) >= maxTotalShmBuffers {
		return nil, nil
	}
	b, err := newShmBuffer(w.c, w.shm, w.bw, w.bh, shmFormatXRGB8888, w.onRelease)
	if err != nil {
		return nil, err
	}
	w.bufs = append(w.bufs, b)
	return b, nil
}

// retire marks a buffer of an old size for destruction. Called with mu.
func (w *Window) retire(b *shmBuffer) {
	b.stale = true
	if !b.busy {
		b.destroy(w.c)
		w.removeBuf(b)
	}
}

func (w *Window) removeBuf(b *shmBuffer) {
	for i, x := range w.bufs {
		if x == b {
			w.bufs = append(w.bufs[:i], w.bufs[i+1:]...)
			return
		}
	}
}

func (w *Window) onRelease(b *shmBuffer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b.busy = false
	if b.stale || w.closed {
		b.destroy(w.c)
		w.removeBuf(b)
	}
}

// commitBuffer attaches buf, damages dmg (buffer coordinates), requests
// a frame callback and commits. Called with mu held.
func (w *Window) commitBuffer(buf *shmBuffer, dmg image.Rectangle) error {
	c := w.c
	useViewport := w.frac120 > 0 && w.viewport != nil
	if useViewport {
		if w.sentScale != 1 && w.surface.version >= 3 {
			c.request(w.surface, opSurfaceSetBufferScale, func(m *msg) { m.i32(1) })
			w.sentScale = 1
		}
		if d := image.Pt(w.lw, w.lh); d != w.sentDest {
			c.request(w.viewport, opViewportSetDest, func(m *msg) { m.i32(int32(w.lw)).i32(int32(w.lh)) })
			w.sentDest = d
		}
	} else if w.surface.version >= 3 && w.sentScale != w.intScale {
		c.request(w.surface, opSurfaceSetBufferScale, func(m *msg) { m.i32(int32(w.intScale)) })
		w.sentScale = w.intScale
	}
	c.request(w.surface, opSurfaceAttach, func(m *msg) { m.u32(buf.obj.id).i32(0).i32(0) }, buf.obj)
	if dmg.Empty() {
		dmg = image.Rect(0, 0, 1, 1)
	}
	if w.surface.version >= 4 {
		c.request(w.surface, opSurfaceDamageBuffer, func(m *msg) {
			m.i32(int32(dmg.Min.X)).i32(int32(dmg.Min.Y)).i32(int32(dmg.Dx())).i32(int32(dmg.Dy()))
		})
	} else {
		s := max(w.intScale, 1)
		c.request(w.surface, opSurfaceDamage, func(m *msg) {
			m.i32(int32(dmg.Min.X / s)).i32(int32(dmg.Min.Y / s)).
				i32(int32((dmg.Dx() + 2*s - 1) / s)).i32(int32((dmg.Dy() + 2*s - 1) / s))
		})
	}
	if w.frameCB == nil || !w.framePending {
		cb, err := c.create(w.surface, opSurfaceFrame, ifCallback, 1,
			func(cb *object) handler { return func(op uint16, args []arg) { w.onFrame(cb) } },
			func(m *msg, cb *object) { m.u32(cb.id) })
		if err != nil {
			return err
		}
		w.frameCB = cb
		w.framePending = true
		w.frameSince = time.Now()
	}
	if g := image.Pt(w.lw, w.lh); g != w.sentGeom && w.xdgSurface != nil {
		c.request(w.xdgSurface, opXdgSurfaceSetGeometry, func(m *msg) {
			m.i32(0).i32(0).i32(int32(w.lw)).i32(int32(w.lh))
		})
		w.sentGeom = g
	}
	buf.busy = true
	w.attached = true
	return c.request(w.surface, opSurfaceCommit, nil)
}

// onFrame runs when the compositor signals a good time to draw: commit
// a deferred frame, if any.
func (w *Window) onFrame(cb *object) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.frameCB != cb {
		return
	}
	w.framePending = false
	w.frameCB = nil
	if w.closed {
		return
	}
	if b := w.pendingBuf; b != nil {
		w.pendingBuf = nil
		dmg := w.pendingDmg
		w.pendingDmg = image.Rectangle{}
		if b.w == w.bw && b.h == w.bh && b.obj != nil {
			w.commitBuffer(b, dmg)
		} else {
			w.retire(b)
			w.evq.push(ptypes.ExposeEvent{Rect: image.Rect(0, 0, w.bw, w.bh)})
		}
	}
}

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
	c := w.c
	if in := w.inp.Load(); in != nil {
		in.stopRepeat() // (a key held when the compositor went away)
	}
	if !c.isClosed() {
		w.clip.destroy()
		c.destroy(w.deco, opDecoDestroy)
		c.destroy(w.toplevel, opToplevelDestroy)
		c.destroy(w.xdgSurface, opXdgSurfaceDestroy)
		c.destroy(w.frac, opFracDestroy)
		c.destroy(w.viewport, opViewportDestroy)
		c.destroy(w.surface, opSurfaceDestroy)
		w.freeBuffers()
		done := make(chan struct{})
		go func() {
			c.roundtrip()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	} else {
		w.freeBuffers() // unmap even after a disconnect or protocol error
	}
	var fatalErr error
	if c.isClosed() {
		if err := c.closeError(); err != nil && !errors.Is(err, ErrClosed) {
			fatalErr = err
		}
	}
	c.close()
	<-w.done
	return fatalErr
}

// freeBuffers destroys the window's and the cursor's shm buffers
// (requests fail fast on a closed connection; the memory is unmapped in
// any case).
func (w *Window) freeBuffers() {
	c := w.c
	w.mu.Lock()
	for _, b := range w.bufs {
		b.destroy(c)
	}
	w.bufs = nil
	w.mu.Unlock()
	if in := w.inp.Load(); in != nil {
		in.stopRepeat()
		in.destroy()
	}
}

// --- event queue ---

const maxQueuedEvents = 10000

// evQueue buffers events between the reader goroutine (which must never
// block) and the consumer of the Events channel.
type evQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	q      []ptypes.Event
	closed bool
}

func (q *evQueue) init() { q.cond = sync.NewCond(&q.mu) }

func (q *evQueue) push(e ptypes.Event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	if n := len(q.q); n > 0 {
		if m, ok := e.(ptypes.MouseEvent); ok && m.Kind == ptypes.MouseMove {
			if p, ok := q.q[n-1].(ptypes.MouseEvent); ok && p.Kind == ptypes.MouseMove && p.Buttons == m.Buttons && p.Mods == m.Mods {
				q.q[n-1] = e
				return
			}
		}
		if d, ok := e.(ptypes.DragEvent); ok && d.Kind == ptypes.DragOver {
			if p, ok := q.q[n-1].(ptypes.DragEvent); ok && p.Kind == ptypes.DragOver {
				q.q[n-1] = e
				return
			}
		}
	}
	if len(q.q) >= maxQueuedEvents {
		copy(q.q, q.q[1:])
		q.q = q.q[:len(q.q)-1]
	}
	q.q = append(q.q, e)
	q.cond.Signal()
}

func (q *evQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// pop blocks for the next event; ok is false once closed and drained.
func (q *evQueue) pop() (ptypes.Event, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.q) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.q) == 0 {
		return nil, false
	}
	e := q.q[0]
	q.q[0] = nil
	q.q = q.q[1:]
	if len(q.q) == 0 {
		q.q = nil
	}
	return e, true
}

func (w *Window) pump() {
	defer close(w.done)
	defer close(w.events)
	go func() {
		select {
		case <-w.closing:
			w.evq.close()
		case <-w.done: // (a window that failed to open is never Closed)
		}
	}()
	for {
		e, ok := w.evq.pop()
		if !ok {
			return
		}
		select {
		case w.events <- e:
		case <-w.closing:
			return
		}
	}
}

// toDevice converts a surface-local coordinate to device pixels.
func (w *Window) toDevice(v float64) int {
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	return int(math.Floor(v * s))
}
