//go:build windows

package windows

import (
	"image"
	"unsafe"

	"browser/platform/internal/ptypes"
)

const (
	wmMove          = 0x0003
	wmDisplayChange = 0x007E
	spiSetWorkArea  = 0x002F
)

// ScreenInfo implements platform.ScreenInfoer: the monitor nearest the
// window (MonitorFromWindow), its work area (the monitor minus the
// taskbar and app bars) and the window's outer rectangle (GetWindowRect,
// which on Windows 10/11 includes the invisible resize borders, as
// Chromium's outerWidth does), in physical pixels (the process is
// per-monitor DPI aware). Safe to call from any goroutine.
func (w *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	hwnd := w.hwnd
	if hwnd == 0 {
		return ptypes.ScreenInfo{}, false
	}
	mon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	if mon == 0 {
		return ptypes.ScreenInfo{}, false
	}
	mi := monitorInfo{}
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return ptypes.ScreenInfo{}, false
	}
	var wr rect
	frame := rect{}
	if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr))); r != 0 {
		frame = wr
	}
	return screenInfoFrom(toRect(mi.RcMonitor), toRect(mi.RcWork), toRect(frame))
}

// noteScreenMessage emits a ScreenEvent for the window messages after
// which ScreenInfo may differ: moves, display mode changes and work area
// changes (WM_SETTINGCHANGE SPI_SETWORKAREA, e.g. the taskbar resized).
func (w *Window) noteScreenMessage(msg uint32, wp uintptr) {
	switch {
	case msg == wmMove, msg == wmDisplayChange, msg == wmSettingChange && wp == spiSetWorkArea:
		w.emit(ptypes.ScreenEvent{})
	}
}

func toRect(r rect) image.Rectangle {
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}
