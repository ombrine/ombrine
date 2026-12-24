//go:build windows

package windows

import (
	"image"
	"sync"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// Window placement, Win32 side (placement.go has the portable helpers):
// OpenWith creates the window at its saved client rectangle (fitted into
// a monitor's work area first) and shows it with SetWindowPlacement,
// maximized when asked; Placement reads GetWindowPlacement.

var (
	procGetDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
	procMonitorFromRect  = user32.NewProc("MonitorFromRect")
)

const (
	monitorDefaultToPrimary = 1
	monitorInfoFPrimary     = 1
	mdtEffectiveDPI         = 0
)

// placeState is the window's placement state.
type placeState struct {
	open ptypes.OpenOptions // the options of OpenWith (set before the thread starts)

	mu   sync.Mutex
	fs   windowPlacement // the placement before fullscreen (copy of fsPlace)
	fsOK bool
}

// saveFullscreen records the placement taken when entering fullscreen
// (window thread), for Placement on other goroutines.
func (s *placeState) saveFullscreen(wp windowPlacement) {
	s.mu.Lock()
	s.fs, s.fsOK = wp, wp.Length != 0
	s.mu.Unlock()
}

// insetsForDPI returns the frame extents of a window of our style at dpi
// (0: the system DPI).
func insetsForDPI(dpi uint32) ptypes.Insets {
	r := rect{}
	ok := uintptr(0)
	if dpi != 0 && procAdjustWindowRectExForDpi.Find() == nil {
		ok, _, _ = procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&r)), winStyle, 0, winExStyle, uintptr(dpi))
	}
	if ok == 0 {
		r = rect{}
		procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), winStyle, 0, winExStyle)
	}
	return insetsFromAdjusted(toRect(r))
}

// desktopMonitors lists the monitors with their work areas.
func desktopMonitors() []ptypes.Monitor {
	capEnumCBOnce.Do(initEnumCallbacks)
	capScreenEnumMu.Lock()
	capEnumMonitors = capEnumMonitors[:0]
	capProcEnumDisplayMonitors.Call(0, 0, capMonitorCB, 0)
	hmons := append([]uintptr(nil), capEnumMonitors...)
	capScreenEnumMu.Unlock()
	var out []ptypes.Monitor
	for _, h := range hmons {
		mi := monitorInfo{}
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(h, uintptr(unsafe.Pointer(&mi))); r == 0 {
			continue
		}
		b := toRect(mi.RcMonitor)
		if b.Empty() {
			continue
		}
		out = append(out, ptypes.Monitor{Bounds: b, Work: toRect(mi.RcWork), Primary: mi.DwFlags&monitorInfoFPrimary != 0})
	}
	return out
}

// monitorAt returns the monitor nearest r (flags: MONITOR_DEFAULTTO*).
func monitorAt(r image.Rectangle, flags uintptr) uintptr {
	rc := rect{int32(r.Min.X), int32(r.Min.Y), int32(r.Max.X), int32(r.Max.Y)}
	m, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), flags)
	return m
}

// monitorDPI returns the effective DPI of the monitor nearest r (0 when
// unknown).
func monitorDPI(r image.Rectangle) uint32 {
	if procGetDpiForMonitor.Find() != nil {
		return 0
	}
	m := monitorAt(r, monitorDefaultToNearest)
	if m == 0 {
		return 0
	}
	var x, y uint32
	if hr, _, _ := procGetDpiForMonitor.Call(m, mdtEffectiveDPI, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); int32(hr) < 0 || x == 0 || x > 4*96*8 {
		return 0
	}
	return x
}

// monitorRects returns the bounds and work area of monitor m.
func monitorRects(m uintptr) (mon, work image.Rectangle) {
	if m == 0 {
		return
	}
	mi := monitorInfo{}
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(m, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return
	}
	return toRect(mi.RcMonitor), toRect(mi.RcWork)
}

// primaryWorkspaceOffset turns workspace coordinates into screen ones.
func primaryWorkspaceOffset() image.Point {
	return workspaceOffset(monitorRects(monitorAt(image.Rect(0, 0, 1, 1), monitorDefaultToPrimary)))
}

// openClientRect returns the client rectangle a window opened with o
// gets: the saved one fitted into a current monitor's work area, with
// the DPI of that monitor. ok is false without a position (or without
// monitors): the window then opens at the default position.
func openClientRect(cw, ch int, o ptypes.OpenOptions) (c image.Rectangle, dpi uint32, ok bool) {
	if !o.HasPos {
		return image.Rectangle{}, 0, false
	}
	mons := desktopMonitors()
	if len(mons) == 0 {
		return image.Rectangle{}, 0, false
	}
	want := image.Rect(o.X, o.Y, o.X+cw, o.Y+ch)
	c = fitClient(want, o.Display, mons, insetsForDPI(0))
	if dpi = monitorDPI(c); dpi != 0 {
		c = fitClient(want, o.Display, mons, insetsForDPI(dpi))
	}
	return c, dpi, true
}

// showPlaced shows the new window (window thread): with SetWindowPlacement
// when it opens maximized (its current rectangle stays the normal one),
// else ShowWindow.
func (w *Window) showPlaced(hwnd uintptr) {
	if !w.plc.open.Maximized {
		procShowWindow.Call(hwnd, swShowNormal)
		return
	}
	wp := windowPlacement{}
	wp.Length = uint32(unsafe.Sizeof(wp))
	if r, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); r == 0 {
		procShowWindow.Call(hwnd, swShowMaximized)
		return
	}
	wp.Flags = 0
	wp.ShowCmd = swShowMaximized
	if r, _, _ := procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); r == 0 {
		procShowWindow.Call(hwnd, swShowMaximized)
	}
}

// Placement implements platform.Placer: the normal client rectangle from
// GetWindowPlacement (the placement saved on entering fullscreen while
// fullscreen), whether the window is maximized (or will be restored
// maximized from minimized or fullscreen) and its monitor. Safe to call
// from any goroutine; no window messages are sent.
func (w *Window) Placement() (ptypes.Placement, bool) {
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	hwnd := w.hwnd
	if closed || hwnd == 0 {
		return ptypes.Placement{}, false
	}
	fs := w.fsOn.Load()
	var wp windowPlacement
	if fs {
		w.plc.mu.Lock()
		if w.plc.fsOK {
			wp = w.plc.fs
		}
		w.plc.mu.Unlock()
	}
	if wp.Length == 0 {
		wp.Length = uint32(unsafe.Sizeof(wp))
		if r, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); r == 0 {
			return ptypes.Placement{}, false
		}
	}
	iconic := false
	if !fs {
		r, _, _ := procIsIconicRaise.Call(hwnd)
		iconic = r != 0
	}
	mon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	display, _ := monitorRects(mon)
	p := placementFrom(wp.ShowCmd, wp.Flags, toRect(wp.RcNormalPosition), primaryWorkspaceOffset(),
		insetsForDPI(w.dpi()), iconic, display)
	p.Fullscreen = fs
	return p, true
}
