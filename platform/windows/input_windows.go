//go:build windows

package windows

import (
	"image"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// mods returns the modifier state as of the message being processed
// (GetKeyState reflects the thread's input queue position).
func (w *Window) mods() ptypes.Mods {
	var m ptypes.Mods
	if keyDown(vkShift) {
		m |= ptypes.ModShift
	}
	if keyDown(vkControl) {
		m |= ptypes.ModCtrl
	}
	if keyDown(vkMenu) {
		m |= ptypes.ModAlt
	}
	if keyDown(vkLWin) || keyDown(vkRWin) {
		m |= ptypes.ModMeta
	}
	if w.altGrDown && keyDown(vkRMenu) {
		// AltGr arrives as LCtrl+RAlt; report it as AltGraph alone.
		m = m&^(ptypes.ModCtrl|ptypes.ModAlt) | ptypes.ModAltGraph
	}
	if getKeyState(vkCapital)&1 != 0 {
		m |= ptypes.ModCapsLock
	}
	if getKeyState(vkNumLock)&1 != 0 {
		m |= ptypes.ModNumLock
	}
	return m
}

// mkButtons converts MK_* flags to the DOM buttons bitmask.
func mkButtons(wp uintptr) int {
	b := 0
	if wp&mkLButton != 0 {
		b |= ptypes.ButtonsLeft
	}
	if wp&mkRButton != 0 {
		b |= ptypes.ButtonsRight
	}
	if wp&mkMButton != 0 {
		b |= ptypes.ButtonsMiddle
	}
	if wp&mkXButton1 != 0 {
		b |= ptypes.ButtonsBack
	}
	if wp&mkXButton2 != 0 {
		b |= ptypes.ButtonsForward
	}
	return b
}

func (w *Window) onMouse(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case wmMouseLeave:
		if !w.inside {
			return 0
		}
		w.inside, w.haveLast = false, false
		w.emit(ptypes.MouseEvent{X: w.lastPt.X, Y: w.lastPt.Y, Buttons: w.lastButtons,
			Mods: w.mods(), Kind: ptypes.MouseLeave})
		return 0
	case wmCaptureChanged:
		return 0
	case wmMouseWheel, wmMouseHWheel:
		w.onWheel(hwnd, msg, wp, lp)
		return 0
	}
	x, y := getXLParam(lp), getYLParam(lp)
	buttons := mkButtons(wp)
	mods := w.mods()
	w.mu.Lock()
	inClient := image.Pt(x, y).In(image.Rect(0, 0, w.w, w.h))
	w.mu.Unlock()
	// (While captured, moves arrive from outside the window: they do not
	// re-enter it.)
	if !w.inside && inClient {
		w.inside = true
		tme := trackMouseEventT{DwFlags: tmeLeave, HwndTrack: hwnd}
		tme.CbSize = uint32(unsafe.Sizeof(tme))
		procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
		w.emit(ptypes.MouseEvent{X: x, Y: y, Buttons: buttons, Mods: mods, Kind: ptypes.MouseEnter})
	}
	pt := image.Pt(x, y)
	kind, button := ptypes.MouseMove, 0
	ret := uintptr(0)
	switch msg {
	case wmMouseMove:
		// Windows repeats WM_MOUSEMOVE without motion (e.g. after
		// SetCursor or window changes); drop those.
		if w.haveLast && pt == w.lastPt && buttons == w.lastButtons {
			return 0
		}
	case wmLButtonDown, wmLButtonDblClk:
		kind, button = ptypes.MouseDown, ptypes.ButtonLeft
	case wmRButtonDown, wmRButtonDblClk:
		kind, button = ptypes.MouseDown, ptypes.ButtonRight
	case wmMButtonDown, wmMButtonDblClk:
		kind, button = ptypes.MouseDown, ptypes.ButtonMiddle
	case wmLButtonUp:
		kind, button = ptypes.MouseUp, ptypes.ButtonLeft
	case wmRButtonUp:
		kind, button = ptypes.MouseUp, ptypes.ButtonRight
	case wmMButtonUp:
		kind, button = ptypes.MouseUp, ptypes.ButtonMiddle
	case wmXButtonDown, wmXButtonDblClk, wmXButtonUp:
		kind = ptypes.MouseDown
		if msg == wmXButtonUp {
			kind = ptypes.MouseUp
		}
		switch hiword(wp) {
		case xbutton1:
			button = ptypes.ButtonBack
		case xbutton2:
			button = ptypes.ButtonForward
		default:
			return 1
		}
		ret = 1 // WM_XBUTTON* must return TRUE
	}
	w.haveLast, w.lastPt, w.lastButtons = true, pt, buttons
	capture, _, _ := procGetCapture.Call()
	if kind == ptypes.MouseDown && capture != hwnd {
		procSetCapture.Call(hwnd) // keep receiving moves/release outside the window while dragging
	}
	w.emit(ptypes.MouseEvent{X: x, Y: y, Button: button, Buttons: buttons, Mods: mods, Kind: kind})
	if kind == ptypes.MouseUp && buttons == 0 && capture == hwnd {
		procReleaseCapture.Call()
	}
	return ret
}

func (w *Window) onWheel(hwnd uintptr, msg uint32, wp, lp uintptr) {
	delta := float64(int16(hiword(wp)))
	if delta == 0 {
		return
	}
	pt := point{int32(getXLParam(lp)), int32(getYLParam(lp))}
	procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	ev := ptypes.WheelEvent{X: int(pt.X), Y: int(pt.Y), Mods: w.mods(), DeltaMode: ptypes.DeltaPixel}
	if loword(wp)&mkControl != 0 && ev.Mods&ptypes.ModAltGraph == 0 {
		// precision touchpad pinch arrives as WM_MOUSEWHEEL with
		// MK_CONTROL, which the page sees as Ctrl+wheel (as in browsers);
		// trust the flag even if the Ctrl key state does not show it
		ev.Mods |= ptypes.ModCtrl
	}
	scale := w.ScaleFactor()
	notches := delta / wheelDelta // fractional for high-resolution wheels and touchpads
	if msg == wmMouseWheel {
		lines := uint32(3)
		procSystemParametersInfoW.Call(spiGetWheelScrollLines, 0, uintptr(unsafe.Pointer(&lines)), 0)
		switch {
		case lines == 0:
			return
		case lines == wheelPageScroll:
			ev.DeltaMode, ev.DY = ptypes.DeltaPage, -notches
		default:
			ev.DY = -notches * float64(min(lines, 100)) * 16 * scale
		}
	} else {
		chars := uint32(3)
		procSystemParametersInfoW.Call(spiGetWheelScrollChars, 0, uintptr(unsafe.Pointer(&chars)), 0)
		if chars == 0 {
			return
		}
		ev.DX = notches * float64(min(chars, 100)) * 16 * scale
	}
	w.emit(ev)
}

// --- keyboard ---

// takeChars removes the character messages TranslateMessage generated
// for the key-down being processed and returns their UTF-16 units. They
// are posted, so they are already queued: consume char messages while
// the next keyboard message (WM_KEYFIRST..WM_KEYLAST) is one, so that
// characters belonging to later keys are left alone.
func (w *Window) takeChars(hwnd uintptr) (units []uint16, sys, dead bool) {
	var m msgT
	for i := 0; i < 16; i++ {
		r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, wmKeyDown, wmKeyLast, pmNoRemove)
		if r == 0 {
			break
		}
		switch m.Message {
		case wmChar, wmSysChar, wmDeadChar, wmSysDeadChar:
		default:
			return units, sys, dead
		}
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, uintptr(m.Message), uintptr(m.Message), pmRemove)
		switch m.Message {
		case wmChar:
			units = append(units, uint16(m.WParam))
		case wmSysChar:
			units = append(units, uint16(m.WParam))
			sys = true
		default:
			dead = true
		}
	}
	return units, sys, dead
}

// isFakeAltGrCtrl reports whether the left-Ctrl message being processed
// is the synthetic one Windows sends before right-Alt on AltGr layouts
// (same timestamp).
func (w *Window) isFakeAltGrCtrl(hwnd uintptr, down bool) bool {
	var m msgT
	r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, wmKeyDown, wmSysKeyUp, pmNoRemove)
	if r == 0 {
		return false
	}
	t, _, _ := procGetMessageTime.Call()
	isDown := m.Message == wmKeyDown || m.Message == wmSysKeyDown
	return isDown == down && m.WParam == vkMenu && m.LParam&(1<<24) != 0 && m.Time == uint32(t)
}

// fallbackKey derives a key value without consuming dead-key state.
func fallbackKey(vk uint32, mods ptypes.Mods) string {
	if n := vkToKey(vk); n != "" {
		return n
	}
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToChar)
	c := uint32(r)
	if c == 0 {
		return "Unidentified"
	}
	if c&0x80000000 != 0 {
		return "Dead"
	}
	ch := rune(c & 0xFFFF)
	if ch >= 'A' && ch <= 'Z' && mods.Shift() == (mods&ptypes.ModCapsLock != 0) {
		ch += 'a' - 'A'
	}
	if ch < 0x20 {
		return "Unidentified"
	}
	return string(ch)
}

func (w *Window) onKey(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	down := msg == wmKeyDown || msg == wmSysKeyDown
	vk := uint32(wp & 0xFF)
	ext := lp&(1<<24) != 0
	sc := uint16(lp>>16) & 0xFF
	if ext {
		sc |= 0xE000
	}
	if sc&0xFF == 0 && vk != vkPacket {
		// Synthetic input without a scancode: derive it from the VK.
		r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToVSCEx)
		sc = uint16(r)
		if sc&0xFF00 != 0 {
			sc = 0xE000 | sc&0xFF
		}
	}

	// AltGr handling (fake LCtrl + RAlt).
	if vk == vkControl && !ext {
		if down && w.isFakeAltGrCtrl(hwnd, true) {
			w.altGrLayout, w.fakeCtrlDown = true, true
			return 0
		}
		if !down && w.fakeCtrlDown {
			w.fakeCtrlDown = false
			return 0
		}
	}
	key := vkToKey(vk)
	if vk == vkMenu && ext {
		if w.altGrLayout {
			key = "AltGraph"
			w.altGrDown = down
		}
		if !down && w.fakeCtrlDown {
			// The fake LCtrl release may come after RAlt's.
			defer func() {
				var m msgT
				r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, wmKeyUp, wmKeyUp, pmNoRemove)
				if r != 0 && m.WParam == vkControl && m.LParam&(1<<24) == 0 {
					procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, wmKeyUp, wmKeyUp, pmRemove)
					w.fakeCtrlDown = false
				}
			}()
		}
	}

	mods := w.mods()
	ev := ptypes.KeyEvent{Code: scanToCode(sc), Mods: mods, Down: down,
		Repeat: down && lp&(1<<30) != 0, Keycode: uint32(sc), Keysym: vk}

	if down {
		units, sys, dead := w.takeChars(hwnd)
		var rs []rune
		for _, u := range units {
			if r, ok := w.dec.feed(u); ok {
				rs = append(rs, r)
			}
		}
		if vk == vkPacket && len(rs) == 0 && w.dec.pending() {
			return 0 // first half of a surrogate pair; the second VK_PACKET completes it
		}
		s := string(rs)
		if isPrintable(s) {
			if key == "" || vk == vkPacket {
				key = s
			}
			if mods&(ptypes.ModCtrl|ptypes.ModAlt) == ptypes.ModCtrl|ptypes.ModAlt && !sys {
				// Ctrl+Alt producing a character: AltGr.
				mods = mods&^(ptypes.ModCtrl|ptypes.ModAlt) | ptypes.ModAltGraph
				ev.Mods = mods
			}
			if !sys && mods&(ptypes.ModCtrl|ptypes.ModAlt|ptypes.ModMeta) == 0 {
				ev.Text = s
			}
		}
		if key == "" && dead {
			key = "Dead"
		}
		if key == "" {
			key = fallbackKey(vk, mods)
		}
		if vk == vkPacket {
			w.packetKey = key
		} else {
			w.keyVals[sc] = key
		}
	} else {
		switch {
		case vk == vkPacket:
			if w.packetKey == "" {
				return 0
			}
			key, w.packetKey = w.packetKey, ""
		case key != "":
		default:
			if k, ok := w.keyVals[sc]; ok {
				key = k
				delete(w.keyVals, sc)
			} else {
				key = fallbackKey(vk, mods)
			}
		}
	}
	// Windows may intercept Win+Shift+F23 (Copilot key) before WndProc
	// when bound to the Copilot app or remapped in Windows Settings; we
	// do not install a keyboard hook to override the OS.
	ev.Key = key
	w.emit(ev)
	if msg == wmSysKeyDown && (vk == vkF4 || vk == vkSpace) {
		// Alt+F4 (close) and Alt+Space (system menu).
		return defWindowProc(hwnd, msg, wp, lp)
	}
	return 0
}

// onChar handles character messages not consumed by onKey: input from
// PostMessage/SendMessage, WM_IME_CHAR conversions, and the like.
func (w *Window) onChar(msg uint32, wp uintptr) uintptr {
	switch msg {
	case wmDeadChar, wmSysDeadChar:
		return 0
	case wmUniChar:
		if wp == 0xFFFF { // UNICODE_NOCHAR: "we accept WM_UNICHAR"
			return 1
		}
		if wp > 0x10FFFF {
			return 0
		}
		w.emitText(string(rune(wp)), false)
		return 0
	}
	r, ok := w.dec.feed(uint16(wp))
	if !ok {
		return 0
	}
	w.emitText(string(r), msg == wmSysChar)
	return 0
}

// emitText delivers text as a KeyEvent pair (the platform has no
// separate text-input event).
func (w *Window) emitText(s string, sys bool) {
	if !isPrintable(s) {
		return
	}
	mods := w.mods()
	ev := ptypes.KeyEvent{Key: s, Mods: mods, Down: true}
	if !sys && mods&(ptypes.ModCtrl|ptypes.ModAlt|ptypes.ModMeta) == 0 ||
		mods&(ptypes.ModCtrl|ptypes.ModAlt) == ptypes.ModCtrl|ptypes.ModAlt {
		ev.Text = s
	}
	w.emit(ev)
	ev.Down, ev.Text = false, ""
	w.emit(ev)
}
