//go:build linux

package wayland

import (
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"syscall"
	"time"

	"browser/platform/internal/compose"
	"browser/platform/internal/keysym"
	"browser/platform/internal/ptypes"
	"browser/platform/internal/xkb"
)

// wheelStep is the pixel delta (in logical pixels) per wheel notch,
// matching the X11 backend (3 lines of 16px).
const wheelStep = 48

// axisStepDistance is the wl_pointer.axis value compositors report per
// wheel notch (weston and mutter use 10).
const axisStepDistance = 10

// composeTable is loaded once per process (nil if unavailable).
var (
	composeOnce  sync.Once
	composeTable *compose.Table
)

// composeFor returns the Compose table for new windows (tests replace it).
var composeFor = loadCompose

func loadCompose() *compose.Table {
	composeOnce.Do(func() {
		t, err := compose.Load(nil)
		if err == nil {
			composeTable = t
		}
	})
	return composeTable
}

// input is the wl_seat state: pointer, keyboard and cursor.
type input struct {
	w    *Window
	seat *object

	mu          sync.Mutex
	caps        uint32
	pointer     *object
	keyboard    *object
	cursorShape *object

	// Pointer state.
	enterSerial uint32
	inside      bool
	px, py      float64 // surface-local
	buttons     int
	cursor      ptypes.Cursor
	cursorSurf  *object
	cursorBufs  map[cursorKey]*shmBuffer
	cursorHot   map[cursorKey]image.Point // hotspot of each cursorBufs entry (surface coordinates)
	axis        axisFrame

	// Keyboard state.
	km                                *xkb.Keymap
	depressed, latched, locked, group uint32
	comp                              *compose.State
	repeatRate, repeatDelay           int
	repeatKey                         uint32 // evdev code + 1 of the repeating key (0 none)
	repeatGen                         uint64
	repeatTimer                       *time.Timer
	pressed                           map[uint32]bool
	lastSerial                        uint32 // latest input serial (for selections)
	pressSerial                       uint32 // latest pointer button press serial (for move/resize/menu)
}

type axisFrame struct {
	dx, dy       float64 // axis values (surface-local px)
	v120x, v120y int32
	discX, discY int32
	hasV120      bool
	hasDisc      bool
	hasAxis      bool
	source       uint32
	hasSource    bool
}

func (w *Window) bindSeat(name, ver uint32) {
	in := &input{w: w, cursorBufs: map[cursorKey]*shmBuffer{}, repeatRate: 25, repeatDelay: 600,
		pressed: map[uint32]bool{}}
	in.comp = compose.NewState(composeFor())
	seat, err := w.bindWith(name, ifSeat, minVer(ver, 8), in.handleSeat, func(o *object) {
		in.seat = o
		w.inp.Store(in)
	})
	if err != nil {
		return
	}
	w.clip.attachSeat(seat)
}

func (in *input) handleSeat(op uint16, args []arg) {
	if op != 0 { // capabilities
		return
	}
	caps := args[0].u
	c := in.w.c
	in.mu.Lock()
	defer in.mu.Unlock()
	in.caps = caps
	if caps&seatCapPointer != 0 && in.pointer == nil {
		p, err := c.create(in.seat, opSeatGetPointer, ifPointer, in.seat.version,
			func(*object) handler { return in.handlePointer },
			func(m *msg, p *object) { m.u32(p.id) })
		if err == nil {
			in.pointer = p
			if mgr := in.w.cursorShapeMgr; mgr != nil {
				if d, err := c.create(mgr, opCursorShapeMgrGetPointer, ifCursorShapeDevice, 1, nil,
					func(m *msg, d *object) { m.u32(d.id).u32(p.id) }, p); err == nil {
					in.cursorShape = d
				}
			}
		}
	} else if caps&seatCapPointer == 0 && in.pointer != nil {
		in.releasePointer()
	}
	if caps&seatCapKeyboard != 0 && in.keyboard == nil {
		k, err := c.create(in.seat, opSeatGetKeyboard, ifKeyboard, in.seat.version,
			func(*object) handler { return in.handleKeyboard },
			func(m *msg, k *object) { m.u32(k.id) })
		if err == nil {
			in.keyboard = k
		}
	} else if caps&seatCapKeyboard == 0 && in.keyboard != nil {
		in.releaseKeyboard()
	}
}

// releasePointer destroys the pointer objects. Called with mu held.
func (in *input) releasePointer() {
	c := in.w.c
	if in.cursorShape != nil {
		c.destroy(in.cursorShape, opCursorShapeDestroy)
		in.cursorShape = nil
	}
	if in.pointer != nil {
		if in.pointer.version >= 3 {
			c.destroy(in.pointer, opPointerRelease)
		} else {
			c.destroyed(in.pointer)
		}
		in.pointer = nil
	}
	in.inside = false
}

// releaseKeyboard destroys the keyboard object. Called with mu held.
func (in *input) releaseKeyboard() {
	c := in.w.c
	in.stopRepeatLocked()
	if in.keyboard.version >= 3 {
		c.destroy(in.keyboard, opKeyboardRelease)
	} else {
		c.destroyed(in.keyboard)
	}
	in.keyboard = nil
}

func (in *input) destroy() {
	in.mu.Lock()
	defer in.mu.Unlock()
	c := in.w.c
	if in.pointer != nil {
		in.releasePointer()
	}
	if in.keyboard != nil {
		in.releaseKeyboard()
	}
	if in.cursorSurf != nil {
		c.destroy(in.cursorSurf, opSurfaceDestroy)
		in.cursorSurf = nil
	}
	for k, b := range in.cursorBufs {
		b.destroy(c)
		delete(in.cursorBufs, k)
	}
	if in.seat != nil {
		if in.seat.version >= 5 {
			c.destroy(in.seat, opSeatRelease)
		} else {
			c.destroyed(in.seat)
		}
	}
}

// modsLocked returns the DOM modifiers for the current keyboard state.
func (in *input) modsLocked() ptypes.Mods {
	if in.km == nil {
		return 0
	}
	return in.km.Mods(in.depressed | in.latched | in.locked)
}

func (in *input) isOurSurface(a arg) bool {
	return !a.null && in.w.surface != nil && a.u == in.w.surface.id
}

func (in *input) handlePointer(op uint16, args []arg) {
	w := in.w
	in.mu.Lock()
	var out []ptypes.Event
	switch op {
	case 0: // enter
		if !in.isOurSurface(args[1]) {
			break
		}
		// enterSerial is for set_cursor; do not clobber lastSerial
		// (set_selection requires a keyboard/button input serial).
		in.enterSerial = args[0].u
		in.inside = true
		in.px, in.py = args[2].fixed(), args[3].fixed()
		in.applyCursorLocked()
		out = append(out, ptypes.MouseEvent{X: w.toDevice(in.px), Y: w.toDevice(in.py), Buttons: in.buttons,
			Mods: in.modsLocked(), Kind: ptypes.MouseEnter})
	case 1: // leave
		if !in.inside {
			break
		}
		in.inside = false
		out = append(out, ptypes.MouseEvent{X: w.toDevice(in.px), Y: w.toDevice(in.py), Buttons: in.buttons,
			Mods: in.modsLocked(), Kind: ptypes.MouseLeave})
		in.buttons = 0
	case 2: // motion
		if !in.inside {
			break
		}
		in.px, in.py = args[1].fixed(), args[2].fixed()
		out = append(out, ptypes.MouseEvent{X: w.toDevice(in.px), Y: w.toDevice(in.py), Buttons: in.buttons,
			Mods: in.modsLocked(), Kind: ptypes.MouseMove})
	case 3: // button
		if !in.inside {
			break
		}
		serial, code, state := args[0].u, args[2].u, args[3].u
		button, bit, ok := linuxButton(code)
		if !ok {
			break
		}
		kind := ptypes.MouseUp
		if state == pointerButtonPressed {
			kind = ptypes.MouseDown
			in.buttons |= bit
			in.lastSerial = serial
			in.pressSerial = serial
		} else {
			in.buttons &^= bit
		}
		out = append(out, ptypes.MouseEvent{X: w.toDevice(in.px), Y: w.toDevice(in.py), Button: button,
			Buttons: in.buttons, Mods: in.modsLocked(), Kind: kind, Serial: serial})
	case 4: // axis
		if !in.inside {
			break
		}
		v := args[2].fixed()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			break
		}
		switch args[1].u {
		case axisVertical:
			in.axis.dy += v
		case axisHorizontal:
			in.axis.dx += v
		}
		in.axis.hasAxis = true
		if in.pointer.version < 5 {
			out = append(out, in.flushAxisLocked()...)
		}
	case 5: // frame
		out = append(out, in.flushAxisLocked()...)
	case 6: // axis_source
		in.axis.source, in.axis.hasSource = args[0].u, true
	case 8: // axis_discrete (v5-7)
		d := args[1].i()
		if d < -1000 || d > 1000 {
			break
		}
		if args[0].u == axisVertical {
			in.axis.discY += d
		} else {
			in.axis.discX += d
		}
		in.axis.hasDisc = true
	case 9: // axis_value120 (v8+)
		v := args[1].i()
		if v < -120000 || v > 120000 {
			break
		}
		if args[0].u == axisVertical {
			in.axis.v120y += v
		} else {
			in.axis.v120x += v
		}
		in.axis.hasV120 = true
	}
	in.mu.Unlock()
	for _, e := range out {
		w.evq.push(e)
	}
}

// flushAxisLocked converts the accumulated axis events of one frame into
// a WheelEvent (device pixels).
func (in *input) flushAxisLocked() []ptypes.Event {
	a := in.axis
	in.axis = axisFrame{}
	if !in.inside || !(a.hasAxis || a.hasV120 || a.hasDisc) {
		return nil
	}
	in.w.mu.Lock()
	scale := in.w.scale
	in.w.mu.Unlock()
	var dx, dy float64
	switch {
	case a.hasV120:
		dx, dy = float64(a.v120x)/120*wheelStep, float64(a.v120y)/120*wheelStep
	case a.hasDisc:
		dx, dy = float64(a.discX)*wheelStep, float64(a.discY)*wheelStep
	case a.hasSource && a.source == axisSourceWheel:
		dx, dy = a.dx*wheelStep/axisStepDistance, a.dy*wheelStep/axisStepDistance
	default:
		dx, dy = a.dx, a.dy
	}
	if dx == 0 && dy == 0 {
		return nil
	}
	mods := in.modsLocked()
	if mods&ptypes.ModShift != 0 && dx == 0 {
		dx, dy = dy, 0 // Shift+wheel scrolls horizontally
	}
	return []ptypes.Event{ptypes.WheelEvent{X: in.w.toDevice(in.px), Y: in.w.toDevice(in.py),
		DX: dx * scale, DY: dy * scale, DeltaMode: ptypes.DeltaPixel, Mods: mods}}
}

// linuxButton maps evdev button codes to DOM button and buttons bit.
func linuxButton(code uint32) (button, bit int, ok bool) {
	switch code {
	case btnLeft:
		return ptypes.ButtonLeft, ptypes.ButtonsLeft, true
	case btnMiddle:
		return ptypes.ButtonMiddle, ptypes.ButtonsMiddle, true
	case btnRight:
		return ptypes.ButtonRight, ptypes.ButtonsRight, true
	case btnSide, btnBack:
		return ptypes.ButtonBack, ptypes.ButtonsBack, true
	case btnExtra, btnForward:
		return ptypes.ButtonForward, ptypes.ButtonsForward, true
	}
	return 0, 0, false
}

// --- keyboard ---

// readKeymapFD reads a keymap of the given size from a compositor fd.
// pread is used instead of mmap so that a lying size or a file truncated
// under us cannot fault the process (SIGBUS).
func readKeymapFD(fd int, size uint32) ([]byte, error) {
	if size == 0 || size > xkb.MaxKeymapBytes {
		return nil, fmt.Errorf("wayland: bad keymap size %d", size)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, errors.New("wayland: keymap fd is not a regular file")
	}
	if st.Size < int64(size) {
		size = uint32(max(st.Size, 0))
		if size == 0 {
			return nil, errors.New("wayland: empty keymap file")
		}
	}
	buf := make([]byte, size)
	off := 0
	for off < len(buf) {
		n, err := syscall.Pread(fd, buf[off:], int64(off))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			break
		}
		off += n
	}
	return buf[:off], nil
}

func (in *input) handleKeyboard(op uint16, args []arg) {
	w := in.w
	var out []ptypes.Event
	in.mu.Lock()
	switch op {
	case 0: // keymap
		if args[0].u != keymapFormatXKBV1 {
			break
		}
		data, err := readKeymapFD(args[1].fd, args[2].u)
		if err != nil {
			w.c.log("wayland: keymap: %v", err)
			break
		}
		km, err := xkb.Parse(data)
		if err != nil {
			w.c.log("wayland: keymap: %v", err)
			break
		}
		in.km = km
	case 1: // enter
		if !in.isOurSurface(args[1]) {
			break
		}
		in.lastSerial = args[0].u
		in.comp.Reset()
		out = append(out, ptypes.FocusEvent{Focused: true})
	case 2: // leave
		in.stopRepeatLocked()
		in.comp.Reset()
		in.pressed = map[uint32]bool{}
		in.depressed, in.latched = 0, 0
		out = append(out, ptypes.FocusEvent{Focused: false})
	case 3: // key
		serial, key, state := args[0].u, args[2].u, args[3].u
		if key > 0xffff {
			break
		}
		down := state == 1 || state == 2
		if down {
			in.lastSerial = serial
		}
		repeat := down && in.pressed[key]
		if down {
			if len(in.pressed) < 256 {
				in.pressed[key] = true
			}
		} else {
			delete(in.pressed, key)
		}
		out = append(out, in.keyEventLocked(key, down, repeat))
		if down && !repeat && in.km != nil && in.km.Repeats(key+8) {
			in.startRepeatLocked(key)
		} else if !down && in.repeatKey == key+1 {
			in.stopRepeatLocked()
		}
	case 4: // modifiers
		in.depressed, in.latched, in.locked, in.group = args[1].u, args[2].u, args[3].u, args[4].u
	case 5: // repeat_info
		rate, delay := int(args[0].i()), int(args[1].i())
		if rate < 0 || delay < 0 {
			break
		}
		in.repeatRate, in.repeatDelay = min(rate, 1000), min(delay, 60000)
		if in.repeatRate == 0 {
			in.stopRepeatLocked()
		}
	}
	in.mu.Unlock()
	for _, e := range out {
		w.evq.push(e)
	}
}

// keyEventLocked translates an evdev key code into a KeyEvent.
func (in *input) keyEventLocked(key uint32, down, repeat bool) ptypes.KeyEvent {
	var ks uint32
	var mods ptypes.Mods
	if in.km != nil {
		eff := in.depressed | in.latched | in.locked
		ks = in.km.KeySym(key+8, eff, in.group)
		mods = in.km.Mods(eff)
	}
	if m := keysym.ModFor(ks); m != 0 {
		if down {
			mods |= m
		} else {
			mods &^= m
		}
	}
	ke := ptypes.KeyEvent{Code: keysym.EvdevCode(int(key)), Mods: mods, Down: down, Repeat: repeat,
		Keycode: key + 8, Keysym: ks}
	switch {
	case ks == 0:
		ke.Key = "Unidentified"
	case down:
		ke.Key, ke.Text = in.comp.KeyDown(ks, mods)
	default:
		ke.Key, _ = keysym.Key(ks)
	}
	return ke
}

func (in *input) startRepeatLocked(key uint32) {
	in.stopRepeatLocked()
	if in.repeatRate <= 0 {
		return
	}
	in.repeatKey = key + 1
	in.repeatGen++
	gen := in.repeatGen
	delay := time.Duration(in.repeatDelay) * time.Millisecond
	var fire func()
	fire = func() {
		in.mu.Lock()
		if in.repeatGen != gen || in.repeatKey != key+1 || in.repeatRate <= 0 {
			in.mu.Unlock()
			return
		}
		e := in.keyEventLocked(key, true, true)
		in.repeatTimer = time.AfterFunc(time.Second/time.Duration(in.repeatRate), fire)
		in.mu.Unlock()
		in.w.evq.push(e)
	}
	in.repeatTimer = time.AfterFunc(delay, fire)
}

func (in *input) stopRepeatLocked() {
	in.repeatKey = 0
	in.repeatGen++
	if in.repeatTimer != nil {
		in.repeatTimer.Stop()
		in.repeatTimer = nil
	}
}

func (in *input) stopRepeat() {
	in.mu.Lock()
	in.stopRepeatLocked()
	in.mu.Unlock()
}

// serial returns the latest input serial (for set_selection).
func (in *input) serial() uint32 {
	if in == nil {
		return 0
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.lastSerial
}
