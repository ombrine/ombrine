//go:build windows

package windows

// Screen and window capture (ptypes.ScreenCapturer).
//
// Monitors are captured with Windows.Graphics.Capture where Windows has
// it (capture_wgc_windows.go), else with DXGI desktop duplication (D3D11 device on
// the output's adapter, IDXGIOutput1::DuplicateOutput, AcquireNextFrame
// with a timeout, CopyResource into a CPU-readable staging texture, Map:
// BGRA). The mouse pointer is not part of a duplicated image: when asked
// for, its shape (GetFramePointerShape) is composited into a copy of the
// frame. DXGI_ERROR_ACCESS_LOST (mode change, secure desktop, full-screen
// switch) re-creates the duplication; when duplication is unavailable
// (no WDDM driver, too many duplications, a remote session) the capture
// falls back to GDI (BitBlt of the screen DC). Windows are captured with
// PrintWindow(PW_RENDERFULLCONTENT), falling back to BitBlt of the window
// DC; a closed window ends the capture with ErrDeviceLost. A monitor path
// whose first frames stay black while a GDI grab shows the desktop hands
// over to the next path (capture_blank.go); runMonitor logs each choice.
//
// Capture threads run per-monitor DPI aware (thread DPI context), so all
// sizes are physical pixels whatever the process awareness is.
//
// Ids: "win:monitor:<k>" for \\.\DISPLAYk, "win:window:<hwnd>". The
// window list skips invisible, cloaked, tool and owned windows, untitled
// windows, shell surfaces and the windows of this process.

import (
	"errors"
	"image"
	"log"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

var (
	capD3D11 = syscall.NewLazyDLL("d3d11.dll")
	capDXGI  = syscall.NewLazyDLL("dxgi.dll")

	capProcD3D11CreateDevice        = capD3D11.NewProc("D3D11CreateDevice")
	capProcCreateDXGIFactory1       = capDXGI.NewProc("CreateDXGIFactory1")
	capProcEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	capProcEnumWindows              = user32.NewProc("EnumWindows")
	capProcIsWindow                 = user32.NewProc("IsWindow")
	capProcIsWindowVisible          = user32.NewProc("IsWindowVisible")
	capProcIsIconic                 = user32.NewProc("IsIconic")
	capProcGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	capProcGetClassNameW            = user32.NewProc("GetClassNameW")
	capProcGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	capProcGetWindow                = user32.NewProc("GetWindow")
	capProcPrintWindow              = user32.NewProc("PrintWindow")
	capProcGetWindowDC              = user32.NewProc("GetWindowDC")
	capProcGetCursorInfo            = user32.NewProc("GetCursorInfo")
	capProcGetIconInfo              = user32.NewProc("GetIconInfo")
	capProcDrawIconEx               = user32.NewProc("DrawIconEx")
	capProcSetThreadDpiAwarenessCtx = user32.NewProc("SetThreadDpiAwarenessContext")
	capProcDwmGetWindowAttribute    = dwmapi.NewProc("DwmGetWindowAttribute")
	capProcOpenInputDesktop         = user32.NewProc("OpenInputDesktop")
	capProcSetThreadDesktop         = user32.NewProc("SetThreadDesktop")
	capProcGetThreadDesktop         = user32.NewProc("GetThreadDesktop")
	capProcCloseDesktop             = user32.NewProc("CloseDesktop")
	capScreenEnumMu                 sync.Mutex
	capMonitorCB, capWindowCB       uintptr
	capEnumCBOnce                   sync.Once
	capEnumMonitors                 []uintptr
	capEnumWindows                  []uintptr
	errWindowGone                           = errors.New("capture: window closed")
	errNoDuplication                        = errors.New("capture: desktop duplication unavailable")
	capDefaultScreenFPS             float64 = 30
)

const (
	gwOwner             = 4
	pwRenderFullContent = 2
	captureBlt          = 0x40000000
	cursorShowing       = 1
	diNormal            = 3
	dwmwaExtendedFrame  = 9
	dwmwaCloaked        = 14

	d3dDriverTypeUnknown  = 0
	d3dCreateBGRASupport  = 0x20
	d3dSDKVersion         = 7
	dxgiFormatBGRA        = 87
	dxgiFormatBGRASRGB    = 91
	d3dUsageStaging       = 3
	d3dCPUAccessRead      = 0x20000
	d3dMapRead            = 1
	maxEnumWindows        = 4096
	maxScreenFPS          = 60
	screenRepeatInterval  = time.Second
	duplicationRetryLimit = 20
	dxgiFirstFrameTimeout = 3 * time.Second
)

// screenCapturer implements ptypes.ScreenCapturer.
type screenCapturer struct{}

func (screenCapturer) SystemPicker() bool { return false }

// withDPIThread runs fn on a locked thread that is per-monitor DPI aware.
func withDPIThread(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if capProcSetThreadDpiAwarenessCtx.Find() == nil {
		old, _, _ := capProcSetThreadDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2)
		if old == 0 {
			old, _, _ = capProcSetThreadDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAware)
		}
		if old != 0 {
			defer capProcSetThreadDpiAwarenessCtx.Call(old)
		}
	}
	fn()
}

func initEnumCallbacks() {
	capMonitorCB = syscall.NewCallback(func(hmon, hdc, rc, lp uintptr) uintptr {
		if len(capEnumMonitors) >= ptypes.MaxDisplaySources {
			return 0
		}
		capEnumMonitors = append(capEnumMonitors, hmon)
		return 1
	})
	capWindowCB = syscall.NewCallback(func(hwnd, lp uintptr) uintptr {
		if len(capEnumWindows) >= maxEnumWindows {
			return 0
		}
		capEnumWindows = append(capEnumWindows, hwnd)
		return 1
	})
}

// monitorEntry is one monitor of the desktop.
type monitorEntry struct {
	num    int
	device string
	bounds image.Rectangle
	hmon   uintptr // HMONITOR (Windows.Graphics.Capture)
}

// listMonitors enumerates the monitors (call on a DPI-aware thread).
func listMonitors() []monitorEntry {
	capEnumCBOnce.Do(initEnumCallbacks)
	capScreenEnumMu.Lock()
	capEnumMonitors = capEnumMonitors[:0]
	capProcEnumDisplayMonitors.Call(0, 0, capMonitorCB, 0)
	hmons := append([]uintptr(nil), capEnumMonitors...)
	capScreenEnumMu.Unlock()
	var out []monitorEntry
	for i, h := range hmons {
		mi := monitorInfoEx{CbSize: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		if r, _, _ := procGetMonitorInfoW.Call(h, uintptr(unsafe.Pointer(&mi))); r == 0 {
			continue
		}
		dev := syscall.UTF16ToString(mi.Device[:])
		n, ok := displayNumber(dev)
		if !ok {
			n = 1000 + i
		}
		b := mi.Monitor.rectangle()
		if b.Dx() <= 0 || b.Dy() <= 0 || b.Dx() > ptypes.MaxVideoDimension || b.Dy() > ptypes.MaxVideoDimension {
			continue
		}
		out = append(out, monitorEntry{num: n, device: dev, bounds: b, hmon: h})
	}
	return out
}

func currentPID() uint32 {
	r, _, _ := capProcGetCurrentProcessID.Call()
	return uint32(r)
}

func windowTitle(hwnd uintptr) string {
	n, _, _ := capProcGetWindowTextLengthW.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, min(int(n)+1, 1024))
	k, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:min(int(k), len(buf))])
}

func windowClass(hwnd uintptr) string {
	var buf [256]uint16
	k, _, _ := capProcGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:min(int(k), len(buf))])
}

// windowBounds returns the visible frame of a window in screen pixels.
func windowBounds(hwnd uintptr) image.Rectangle {
	var r capRect
	if capProcDwmGetWindowAttribute.Find() == nil {
		if hr, _, _ := capProcDwmGetWindowAttribute.Call(hwnd, dwmwaExtendedFrame, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r)); hr == 0 {
			return r.rectangle()
		}
	}
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r.rectangle()
}

func windowRect(hwnd uintptr) image.Rectangle {
	var r capRect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r.rectangle()
}

func isCloaked(hwnd uintptr) bool {
	if capProcDwmGetWindowAttribute.Find() != nil {
		return false
	}
	var v uint32
	hr, _, _ := capProcDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&v)), 4)
	return hr == 0 && v != 0
}

func isWindow(hwnd uintptr) bool {
	r, _, _ := capProcIsWindow.Call(hwnd)
	return r != 0
}

// listWindows enumerates the capturable top-level windows.
func listWindows() []ptypes.DisplaySource {
	capEnumCBOnce.Do(initEnumCallbacks)
	capScreenEnumMu.Lock()
	capEnumWindows = capEnumWindows[:0]
	capProcEnumWindows.Call(capWindowCB, 0)
	hwnds := append([]uintptr(nil), capEnumWindows...)
	capScreenEnumMu.Unlock()
	own := currentPID()
	var out []ptypes.DisplaySource
	for _, h := range hwnds {
		vis, _, _ := capProcIsWindowVisible.Call(h)
		if vis == 0 {
			continue
		}
		var pid uint32
		capProcGetWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&pid)))
		owner, _, _ := capProcGetWindow.Call(h, gwOwner)
		icon, _, _ := capProcIsIconic.Call(h)
		b := windowBounds(h)
		c := windowCandidate{Visible: true, Cloaked: isCloaked(h), OwnPID: pid == own, Owned: owner != 0,
			ExStyle: uint32(getWindowLong(h, gwlExStyle)), Title: windowTitle(h), Class: windowClass(h),
			Width: b.Dx(), Height: b.Dy(), Minimzed: icon != 0}
		if !windowCapturable(c) {
			continue
		}
		out = append(out, ptypes.DisplaySource{ID: windowID(uint64(h)), Kind: ptypes.DisplayWindow,
			Title: ptypes.TruncateLabel(c.Title), Bounds: b})
	}
	return out
}

// Sources lists the monitors, then the windows (at most MaxDisplaySources).
func (screenCapturer) Sources() ([]ptypes.DisplaySource, error) {
	var out []ptypes.DisplaySource
	withDPIThread(func() {
		for _, m := range listMonitors() {
			out = append(out, ptypes.DisplaySource{ID: monitorID(m.num), Kind: ptypes.DisplayMonitor,
				Title: i18n.T("platform_capture.screen_n", "Screen {n}", "n", m.num), Bounds: m.bounds})
		}
		out = append(out, listWindows()...)
	})
	if len(out) > ptypes.MaxDisplaySources {
		out = out[:ptypes.MaxDisplaySources]
	}
	return out, nil
}

// findMonitor resolves a monitor number (on a DPI-aware thread).
func findMonitor(n int) (monitorEntry, bool) {
	for _, m := range listMonitors() {
		if m.num == n {
			return m, true
		}
	}
	return monitorEntry{}, false
}

// Thumbnail grabs one frame of a source with GDI and scales it to fit max.
func (screenCapturer) Thumbnail(id string, maxSz image.Point) (*image.RGBA, error) {
	kind, n, ok := parseDisplayID(id)
	if !ok {
		return nil, ptypes.ErrDeviceNotFound
	}
	var img *image.RGBA
	var err error
	withDPIThread(func() {
		var g *gdiGrab
		switch kind {
		case ptypes.DisplayMonitor:
			m, found := findMonitor(int(min(n, 1<<20)))
			if !found {
				err = ptypes.ErrDeviceNotFound
				return
			}
			if g, err = newGDIGrab(m.bounds.Dx(), m.bounds.Dy()); err != nil {
				return
			}
			defer g.free()
			err = g.grabScreen(m.bounds.Min, false)
		case ptypes.DisplayWindow:
			h := uintptr(n)
			if uint64(h) != n || !isWindow(h) {
				err = ptypes.ErrDeviceNotFound
				return
			}
			r := windowRect(h)
			if g, err = newGDIGrab(r.Dx(), r.Dy()); err != nil {
				return
			}
			defer g.free()
			err = g.grabWindow(h)
		}
		if err == nil {
			img = scaleBGRA(g.pixels(), g.w*4, g.w, g.h, maxSz)
		}
	})
	if err != nil {
		return nil, err
	}
	if img == nil {
		return nil, ptypes.ErrCaptureFormat
	}
	return img, nil
}

// Open prepares a capture of a monitor or window.
func (screenCapturer) Open(id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	kind, n, ok := parseDisplayID(id)
	if !ok {
		return nil, ptypes.ErrDeviceNotFound
	}
	if fps <= 0 || fps != fps {
		fps = capDefaultScreenFPS
	}
	fps = min(fps, maxScreenFPS)
	c := &screenCap{kind: kind, fps: fps, cursor: cursor, stop: make(chan struct{}), done: make(chan struct{})}
	var err error
	withDPIThread(func() {
		switch kind {
		case ptypes.DisplayMonitor:
			m, found := findMonitor(int(min(n, 1<<20)))
			if !found {
				err = ptypes.ErrDeviceNotFound
				return
			}
			c.mon = m
			c.format = ptypes.VideoFormat{Width: m.bounds.Dx(), Height: m.bounds.Dy(), FPS: fps, Pix: ptypes.PixBGRA}
		case ptypes.DisplayWindow:
			h := uintptr(n)
			if uint64(h) != n || !isWindow(h) {
				err = ptypes.ErrDeviceNotFound
				return
			}
			r := windowRect(h)
			if r.Dx() <= 0 || r.Dy() <= 0 {
				err = ptypes.ErrCaptureFormat
				return
			}
			c.hwnd = h
			c.format = ptypes.VideoFormat{Width: min(r.Dx(), ptypes.MaxVideoDimension),
				Height: min(r.Dy(), ptypes.MaxVideoDimension), FPS: fps, Pix: ptypes.PixBGRA}
		}
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// attachInputDesktop switches the calling (locked, windowless) thread to
// the desktop that receives user input, as desktop duplication and BitBlt
// capture what that desktop shows; it returns the function that switches
// back.
func attachInputDesktop() (restore func()) {
	if capProcOpenInputDesktop.Find() != nil {
		return func() {}
	}
	old, _, _ := capProcGetThreadDesktop.Call(uintptr(currentThreadID()))
	h, _, _ := capProcOpenInputDesktop.Call(0, 0, 0x10000000) // GENERIC_ALL
	if h == 0 {
		return func() {}
	}
	if r, _, _ := capProcSetThreadDesktop.Call(h); r == 0 {
		capProcCloseDesktop.Call(h)
		return func() {}
	}
	return func() {
		if old != 0 {
			capProcSetThreadDesktop.Call(old)
		}
		capProcCloseDesktop.Call(h)
	}
}

// --- GDI ---------------------------------------------------------------------------

// gdiGrab is a top-down 32-bit DIB section selected into a memory DC.
type gdiGrab struct {
	memDC, bmp, old, bits uintptr
	w, h                  int
}

func newGDIGrab(w, h int) (*gdiGrab, error) {
	if w <= 0 || h <= 0 || w > ptypes.MaxVideoDimension || h > ptypes.MaxVideoDimension {
		return nil, ptypes.ErrCaptureFormat
	}
	g := &gdiGrab{w: w, h: h}
	sdc, _, _ := procGetDC.Call(0)
	if sdc == 0 {
		return nil, errors.Join(ptypes.ErrDeviceBusy, errors.New("capture: GetDC failed"))
	}
	defer procReleaseDC.Call(0, sdc)
	g.memDC, _, _ = procCreateCompatibleDC.Call(sdc)
	if g.memDC == 0 {
		return nil, errors.Join(ptypes.ErrDeviceBusy, errors.New("capture: CreateCompatibleDC failed"))
	}
	bi := bitmapInfo{}
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.BiWidth = int32(w)
	bi.Header.BiHeight = -int32(h)
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB
	g.bmp, _, _ = procCreateDIBSection.Call(g.memDC, uintptr(unsafe.Pointer(&bi)), dibRGBColors, uintptr(unsafe.Pointer(&g.bits)), 0, 0)
	if g.bmp == 0 || g.bits == 0 {
		procDeleteDC.Call(g.memDC)
		return nil, errors.Join(ptypes.ErrDeviceBusy, errors.New("capture: CreateDIBSection failed"))
	}
	g.old, _, _ = procSelectObject.Call(g.memDC, g.bmp)
	return g, nil
}

func (g *gdiGrab) free() {
	if g.memDC != 0 {
		procSelectObject.Call(g.memDC, g.old)
		procDeleteObject.Call(g.bmp)
		procDeleteDC.Call(g.memDC)
		g.memDC = 0
	}
}

func (g *gdiGrab) pixels() []byte {
	return unsafe.Slice((*byte)(ptrFromUintptr(g.bits)), g.w*g.h*4)
}

// grabScreen copies the screen rectangle at origin into the DIB.
func (g *gdiGrab) grabScreen(origin image.Point, cursor bool) error {
	sdc, _, _ := procGetDC.Call(0)
	if sdc == 0 {
		return errors.Join(ptypes.ErrDeviceLost, errors.New("capture: GetDC failed"))
	}
	r, _, _ := procBitBlt.Call(g.memDC, 0, 0, uintptr(g.w), uintptr(g.h), sdc, intptr(int32(origin.X)), intptr(int32(origin.Y)), srcCopy|captureBlt)
	procReleaseDC.Call(0, sdc)
	if r == 0 {
		return errors.Join(ptypes.ErrDeviceLost, errors.New("capture: BitBlt failed"))
	}
	if cursor {
		g.drawCursor(origin)
	}
	procGdiFlush.Call()
	return nil
}

// grabWindow renders a window (with its frame) into the DIB.
func (g *gdiGrab) grabWindow(hwnd uintptr) error {
	if !isWindow(hwnd) {
		return errWindowGone
	}
	if r, _, _ := capProcPrintWindow.Call(hwnd, g.memDC, pwRenderFullContent); r == 0 {
		wdc, _, _ := capProcGetWindowDC.Call(hwnd)
		if wdc == 0 {
			if !isWindow(hwnd) {
				return errWindowGone
			}
			return errors.Join(ptypes.ErrDeviceLost, errors.New("capture: GetWindowDC failed"))
		}
		procBitBlt.Call(g.memDC, 0, 0, uintptr(g.w), uintptr(g.h), wdc, 0, 0, srcCopy)
		procReleaseDC.Call(hwnd, wdc)
	}
	procGdiFlush.Call()
	return nil
}

// drawCursor draws the current pointer into the DIB (origin: the DIB's
// screen position).
func (g *gdiGrab) drawCursor(origin image.Point) {
	ci := cursorInfo{CbSize: uint32(unsafe.Sizeof(cursorInfo{}))}
	if r, _, _ := capProcGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&cursorShowing == 0 || ci.Cursor == 0 {
		return
	}
	var ii capIconInfo
	hx, hy := 0, 0
	if r, _, _ := capProcGetIconInfo.Call(ci.Cursor, uintptr(unsafe.Pointer(&ii))); r != 0 {
		hx, hy = int(ii.XHot), int(ii.YHot)
		if ii.Mask != 0 {
			procDeleteObject.Call(ii.Mask)
		}
		if ii.Color != 0 {
			procDeleteObject.Call(ii.Color)
		}
	}
	x, y := int(ci.X)-origin.X-hx, int(ci.Y)-origin.Y-hy
	capProcDrawIconEx.Call(g.memDC, intptr(int32(x)), intptr(int32(y)), ci.Cursor, 0, 0, 0, 0, diNormal)
}

// --- DXGI desktop duplication --------------------------------------------------------

type dxgiDup struct {
	device, ctx, output1, dupl, staging uintptr
	output5                             uintptr
	stW, stH                            int
	rotation                            int
	ptr                                 pointerShape
	ptrVisible, ptrMoved                bool
	traced                              int
	lastHR                              uint32
	ptrX, ptrY                          int
	shapeBuf                            []byte
	copyBuf                             []byte
}

// newDXGIDup duplicates the output named dev ("\\.\DISPLAYk").
func newDXGIDup(dev string) (*dxgiDup, error) {
	if capProcCreateDXGIFactory1.Find() != nil || capProcD3D11CreateDevice.Find() != nil {
		return nil, errNoDuplication
	}
	var factory uintptr
	if hr, _, _ := capProcCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); failed(hr) || factory == 0 {
		return nil, errNoDuplication
	}
	defer comRelease(&factory)
	var adapters []uintptr
	defer func() {
		for i := range adapters {
			comRelease(&adapters[i])
		}
	}()
	var output uintptr
	var desc dxgiOutputDesc
	own := -1
	for a := 0; a < 16; a++ {
		var ad uintptr
		if hr := comCall(factory, vtFactory1EnumAdapters1, uintptr(a), uintptr(unsafe.Pointer(&ad))); failed(hr) || ad == 0 {
			break
		}
		adapters = append(adapters, ad)
		for o := 0; o < 16 && output == 0; o++ {
			var out uintptr
			if hr := comCall(ad, vtAdapterEnumOutputs, uintptr(o), uintptr(unsafe.Pointer(&out))); failed(hr) || out == 0 {
				break
			}
			desc = dxgiOutputDesc{}
			if hr := comCall(out, vtOutputGetDesc, uintptr(unsafe.Pointer(&desc))); !failed(hr) && syscall.UTF16ToString(desc.DeviceName[:]) == dev {
				output, own = out, a
				break
			}
			comRelease(&out)
		}
	}
	if output == 0 {
		return nil, errNoDuplication
	}
	defer comRelease(&output)
	// The device normally lives on the output's adapter; with indirect
	// display drivers (and some hybrid setups) the duplication only works
	// from the adapter that renders the desktop, so the others are probed
	// when the first choice keeps losing access.
	order := []int{own}
	for i := range adapters {
		if i != own {
			order = append(order, i)
		}
	}
	var lastErr error = errNoDuplication
	for _, ai := range order {
		d, err := dupOnAdapter(adapters[ai], output, &desc, dev)
		if err != nil {
			lastErr = err
			continue
		}
		if d.probe() {
			capDebugf("desktop duplication of %s works from adapter %d (%s)", dev, ai, adapterName(adapters[ai]))
			return d, nil
		}
		capDebugf("adapter %d (%s): duplication keeps losing access", ai, adapterName(adapters[ai]))
		d.free()
	}
	return nil, lastErr
}

func adapterName(ad uintptr) string {
	var desc [512]byte // DXGI_ADAPTER_DESC1 starts with Description[128]
	if hr := comCall(ad, vtAdapter1GetDesc1, uintptr(unsafe.Pointer(&desc[0]))); failed(hr) {
		return "?"
	}
	u := unsafe.Slice((*uint16)(unsafe.Pointer(&desc[0])), 128)
	return syscall.UTF16ToString(u)
}

func dupOnAdapter(adapter, output uintptr, desc *dxgiOutputDesc, dev string) (*dxgiDup, error) {
	d := &dxgiDup{rotation: dxgiRotation(desc.Rotation)}
	var level uint32
	if hr, _, _ := capProcD3D11CreateDevice.Call(adapter, d3dDriverTypeUnknown, 0, d3dCreateBGRASupport, 0, 0, d3dSDKVersion,
		uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.ctx))); failed(hr) || d.device == 0 || d.ctx == 0 {
		d.free()
		return nil, errNoDuplication
	}
	capDebugf("duplicating %s (attached %d, rotation %d)", dev, desc.Attached, desc.Rotation)
	var o5 uintptr
	if hr := comCall(output, vtQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIOutput5)), uintptr(unsafe.Pointer(&o5))); !failed(hr) && o5 != 0 {
		d.output5 = o5
	}
	if hr := comCall(output, vtQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIOutput1)), uintptr(unsafe.Pointer(&d.output1))); failed(hr) || d.output1 == 0 {
		d.free()
		return nil, errNoDuplication
	}
	if err := d.duplicate(); err != nil {
		d.free()
		return nil, err
	}
	return d, nil
}

// probe acquires the first frame: false when the duplication loses
// access at once (twice in a row).
func (d *dxgiDup) probe() bool {
	for i := 0; i < 2; i++ {
		d.lastHR = 0
		if _, err := d.acquire(300 * time.Millisecond); err != nil {
			return false
		}
		if d.lastHR != dxgiErrorAccessLost {
			return true
		}
	}
	return false
}

func (d *dxgiDup) duplicate() error {
	comRelease(&d.dupl)
	if d.output5 != 0 {
		// DuplicateOutput1 (Windows 10 1703+) with the one format we take.
		formats := [1]uint32{dxgiFormatBGRA}
		hr := comCall(d.output5, vtOutput5DuplicateOutput1, d.device, 0, 1, uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&d.dupl)))
		capDebugf("DuplicateOutput1: hr %#x", uint32(hr))
		if !failed(hr) && d.dupl != 0 {
			return nil
		}
		d.dupl = 0
	}
	hr := comCall(d.output1, vtOutput1DuplicateOutput, d.device, uintptr(unsafe.Pointer(&d.dupl)))
	capDebugf("DuplicateOutput: hr %#x", uint32(hr))
	if failed(hr) || d.dupl == 0 {
		if uint32(hr) == hrEAccessDenied {
			return errors.Join(errNoDuplication, ptypes.ErrCaptureDenied)
		}
		return errors.Join(errNoDuplication, &capHRError{"IDXGIOutput1::DuplicateOutput", uint32(hr)})
	}
	return nil
}

func (d *dxgiDup) free() {
	comRelease(&d.staging)
	comRelease(&d.dupl)
	comRelease(&d.output1)
	comRelease(&d.output5)
	comRelease(&d.ctx)
	comRelease(&d.device)
}

// acquire waits up to timeout for a new desktop image and copies it into
// the staging texture. fresh is false on a timeout.
func (d *dxgiDup) acquire(timeout time.Duration) (fresh bool, err error) {
	if d.dupl == 0 {
		return false, d.recreate()
	}
	var info dxgiFrameInfo
	var res uintptr
	hr := comCall(d.dupl, vtDuplAcquireNextFrame, uintptr(max(timeout/time.Millisecond, 1)), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
	d.lastHR = uint32(hr)
	if uint32(hr) != dxgiErrorWaitTimeout && d.traced < 10 {
		d.traced++
		capDebugf("AcquireNextFrame: hr %#x present %d mouse %d frames %d", uint32(hr), info.LastPresentTime, info.LastMouseUpdateTime, info.AccumulatedFrames)
	}
	switch {
	case uint32(hr) == dxgiErrorWaitTimeout:
		return false, nil
	case uint32(hr) == dxgiErrorAccessLost:
		return false, d.recreate()
	case failed(hr):
		return false, d.recreate()
	}
	defer comCall(d.dupl, vtDuplReleaseFrame)
	defer comRelease(&res)
	if info.LastMouseUpdateTime != 0 {
		d.ptrMoved = true
		d.ptrVisible = info.PointerVisible != 0
		d.ptrX, d.ptrY = int(info.PointerX), int(info.PointerY)
	}
	if n := int(info.PointerShapeBufferLen); n > 0 && n <= 4*maxPointerSide*2*maxPointerSide {
		if cap(d.shapeBuf) < n {
			d.shapeBuf = make([]byte, n)
		}
		buf := d.shapeBuf[:n]
		var req uint32
		var si dxgiPointerShapeInfo
		if hr := comCall(d.dupl, vtDuplGetFramePointerShape, uintptr(n), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&req)), uintptr(unsafe.Pointer(&si))); !failed(hr) {
			d.ptr = pointerShape{Type: int(si.Type), Width: int(si.Width), Height: int(si.Height), Pitch: int(si.Pitch),
				HotX: int(si.HotX), HotY: int(si.HotY), Data: buf[:min(int(req), n)]}
		}
	}
	if info.LastPresentTime == 0 && d.staging != 0 {
		return false, nil // pointer-only update
	}
	var tex uintptr
	if hr := comCall(res, vtQueryInterface, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) || tex == 0 {
		return false, errNoDuplication
	}
	defer comRelease(&tex)
	var td d3dTexture2DDesc
	comCall(tex, vtD3DTexture2DGetDesc, uintptr(unsafe.Pointer(&td)))
	capDebugf("duplicated texture: %+v", td)
	if td.Format != dxgiFormatBGRA && td.Format != dxgiFormatBGRASRGB {
		return false, errNoDuplication
	}
	w, h := int(td.Width), int(td.Height)
	if w <= 0 || h <= 0 || w > ptypes.MaxVideoDimension || h > ptypes.MaxVideoDimension {
		return false, errNoDuplication
	}
	if d.staging == 0 || d.stW != w || d.stH != h {
		comRelease(&d.staging)
		sd := d3dTexture2DDesc{Width: td.Width, Height: td.Height, MipLevels: 1, ArraySize: 1, Format: td.Format,
			SampleCount: 1, Usage: d3dUsageStaging, CPUAccessFlags: d3dCPUAccessRead}
		if hr := comCall(d.device, vtD3DDeviceCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&d.staging))); failed(hr) || d.staging == 0 {
			capDebugf("CreateTexture2D(staging): hr %#x", uint32(hr))
			return false, errNoDuplication
		}
		d.stW, d.stH = w, h
	}
	comCall(d.ctx, vtD3DContextCopyResource, d.staging, tex)
	return true, nil
}

// recreate re-creates the duplication after ACCESS_LOST (mode change,
// desktop switch), retrying briefly.
func (d *dxgiDup) recreate() error {
	comRelease(&d.dupl)
	var err error
	for i := 0; i < 3; i++ {
		if err = d.duplicate(); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// mapFrame maps the staging texture and calls fn with the image.
func (d *dxgiDup) mapFrame(fn func(pix []byte, stride int)) bool {
	var m d3dMapped
	if hr := comCall(d.ctx, vtD3DContextMap, d.staging, 0, d3dMapRead, 0, uintptr(unsafe.Pointer(&m))); failed(hr) || m.Data == 0 {
		capDebugf("Map(staging): hr %#x", uint32(hr))
		return false
	}
	defer comCall(d.ctx, vtD3DContextUnmap, d.staging, 0)
	stride := int(m.RowPitch)
	if stride < d.stW*4 || stride > maxFramePitch {
		capDebugf("Map(staging): bad row pitch %d", stride)
		return false
	}
	fn(unsafe.Slice((*byte)(ptrFromUintptr(m.Data)), stride*(d.stH-1)+d.stW*4), stride)
	return true
}

// --- capture session ---------------------------------------------------------------

type screenCap struct {
	kind   ptypes.DisplayKind
	mon    monitorEntry
	hwnd   uintptr
	fps    float64
	cursor bool
	format ptypes.VideoFormat

	mu       sync.Mutex
	started  bool
	closed   bool
	err      error
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	path     string // "dxgi", "gdi" or "printwindow" once running
}

func (c *screenCap) Format() ptypes.VideoFormat { return c.format }
func (c *screenCap) Done() <-chan struct{}      { return c.done }

func (c *screenCap) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *screenCap) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		if c.err != nil {
			return c.err
		}
		return ptypes.ErrCaptureClosed
	}
	if c.started {
		return ptypes.ErrCaptureStarted
	}
	c.started = true
	go c.run(deliver)
	return nil
}

func (c *screenCap) end(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.err = err
	started := c.started
	c.mu.Unlock()
	c.stopOnce.Do(func() { close(c.stop) })
	if !started {
		close(c.done)
	}
}

func (c *screenCap) Close() error {
	c.end(ptypes.ErrCaptureClosed)
	return nil
}

// captureForceGDI makes monitor captures skip desktop duplication (tests).
var captureForceGDI bool

// setPath records which capture method is in use (tests and logs).
func (c *screenCap) setPath(p string) {
	c.mu.Lock()
	c.path = p
	c.mu.Unlock()
}

func (c *screenCap) capturePath() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path
}

func (c *screenCap) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *screenCap) emit(deliver func(*ptypes.RawFrame), f *ptypes.RawFrame) {
	if c.isClosed() || f.Validate() != nil {
		return
	}
	deliver(f)
}

// wait sleeps until t or Close (false).
func (c *screenCap) wait(t time.Time) bool {
	d := time.Until(t)
	if d <= 0 {
		select {
		case <-c.stop:
			return false
		default:
			return true
		}
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return true
	case <-c.stop:
		return false
	}
}

func (c *screenCap) run(deliver func(*ptypes.RawFrame)) {
	defer close(c.done)
	defer func() {
		if p := recover(); p != nil {
			c.end(errors.Join(ptypes.ErrDeviceLost, errors.New("capture: screen thread panic")))
		}
	}()
	withDPIThread(func() {
		hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
		if !failed(hr) {
			defer procCoUninitialize.Call()
		}
		defer attachInputDesktop()()
		var err error
		switch {
		case c.kind == ptypes.DisplayWindow:
			c.setPath("printwindow")
			err = c.runWindow(deliver)
		default:
			err = c.runMonitor(deliver)
		}
		if err != nil {
			c.end(err)
		}
	})
}

// monitorPaths lists the monitor capture methods to try, best first.
func monitorPaths() []string {
	switch {
	case captureForceGDI:
		return []string{"gdi"}
	case captureDisableWGC:
		return []string{"dxgi", "gdi"}
	}
	return []string{"wgc", "dxgi", "gdi"}
}

// fallbackErr reports whether a capture path ended in a way the next
// path may fix: unavailable, or only black frames.
func fallbackErr(err error) bool {
	return errors.Is(err, errNoWGC) || errors.Is(err, errNoDuplication) || errors.Is(err, errBlankCapture)
}

// runMonitor captures a monitor with Windows.Graphics.Capture, else
// desktop duplication, else GDI; a path that cannot start, fails, or
// delivers only black frames while GDI sees content hands over to the
// next one. Every choice is logged (one line per capture and fallback).
func (c *screenCap) runMonitor(deliver func(*ptypes.RawFrame)) error {
	paths := monitorPaths()
	for i, p := range paths {
		if c.isClosed() {
			return nil
		}
		c.setPath(p)
		log.Printf("capture: %s (%s, %dx%d): using %s", monitorTitle(c.mon.num), c.mon.device, c.mon.bounds.Dx(), c.mon.bounds.Dy(), pathName(p))
		var err error
		switch p {
		case "wgc":
			err = c.runWGC(deliver)
		case "dxgi":
			err = c.runDXGI(deliver)
		default:
			return c.runGDIMonitor(deliver)
		}
		if err == nil || c.isClosed() || !fallbackErr(err) || i == len(paths)-1 {
			return err
		}
		log.Printf("capture: %s: %s stopped (%s); falling back to %s", monitorTitle(c.mon.num), pathName(p),
			strings.ReplaceAll(err.Error(), "\n", "; "), pathName(paths[i+1]))
	}
	return nil
}

func pathName(p string) string {
	switch p {
	case "wgc":
		return "Windows.Graphics.Capture"
	case "dxgi":
		return "DXGI desktop duplication"
	case "gdi":
		return "GDI BitBlt"
	}
	return p
}

// passBlank runs the blank-frame probe on one raw frame (no pointer drawn
// in by us): ok says whether to deliver it; errBlankCapture means the
// path only shows black while GDI sees the desktop.
func (c *screenCap) passBlank(p *blankProbe, pix []byte, stride, w, h int) (ok bool, err error) {
	switch p.observe(time.Now(), blankFrame(pix, stride, w, h)) {
	case blankDeliver:
		return true, nil
	case blankHold:
		return false, nil
	}
	gdiBlank := c.gdiMonitorBlank()
	if p.settle(gdiBlank) {
		return false, errBlankCapture
	}
	log.Printf("capture: %s: the screen is black (GDI agrees); keeping %s", monitorTitle(c.mon.num), pathName(c.capturePath()))
	return true, nil
}

// gdiMonitorBlank grabs the monitor once with GDI: true when that is
// black too (or GDI fails: then there is nothing better to switch to).
func (c *screenCap) gdiMonitorBlank() bool {
	g, err := newGDIGrab(c.mon.bounds.Dx(), c.mon.bounds.Dy())
	if err != nil {
		return true
	}
	defer g.free()
	if err := g.grabScreen(c.mon.bounds.Min, false); err != nil {
		return true
	}
	return blankFrame(g.pixels(), g.w*4, g.w, g.h)
}

// runDXGI captures a monitor through desktop duplication; it returns
// errNoDuplication when it cannot and errBlankCapture when it delivers
// only black (the caller falls back to GDI).
func (c *screenCap) runDXGI(deliver func(*ptypes.RawFrame)) error {
	d, err := newDXGIDup(c.mon.device)
	if err != nil {
		return err
	}
	defer d.free()
	c.setPath("dxgi")
	interval := time.Duration(float64(time.Second) / c.fps)
	var last time.Time
	failures := 0
	f := &ptypes.RawFrame{}
	started := time.Now()
	delivered := false
	var probe blankProbe
	for !c.isClosed() {
		if !delivered && time.Since(started) > dxgiFirstFrameTimeout {
			return errors.Join(errNoDuplication, errors.New("capture: desktop duplication delivered no frame"))
		}
		fresh, err := d.acquire(interval)
		if err != nil {
			if failures++; failures > duplicationRetryLimit || d.dupl == 0 && failures > 3 {
				return err
			}
			if !c.wait(time.Now().Add(100 * time.Millisecond)) {
				return nil
			}
			continue
		}
		failures = 0
		if d.staging == 0 || (!fresh && !(c.cursor && d.ptrMoved) && time.Since(last) < screenRepeatInterval) {
			continue
		}
		d.ptrMoved = false
		now := time.Now()
		var blankErr error
		ok := d.mapFrame(func(pix []byte, stride int) {
			if probe.probing() {
				// before the pointer is drawn in: our own pointer is not content
				if pass, err := c.passBlank(&probe, pix, stride, d.stW, d.stH); err != nil || !pass {
					blankErr = err
					return
				}
			}
			if c.cursor && d.ptrVisible {
				need := d.stW * 4 * d.stH
				if cap(d.copyBuf) < need {
					d.copyBuf = make([]byte, need)
				}
				cp := d.copyBuf[:need]
				for y := 0; y < d.stH; y++ {
					copy(cp[y*d.stW*4:(y+1)*d.stW*4], pix[y*stride:y*stride+d.stW*4])
				}
				drawPointer(cp, d.stW*4, d.stW, d.stH, &d.ptr, d.ptrX, d.ptrY)
				pix, stride = cp, d.stW*4
			}
			*f = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: d.stW, Height: d.stH, FPS: c.fps, Pix: ptypes.PixBGRA},
				Captured: now, Rotation: d.rotation}
			f.Planes[0], f.Strides[0] = pix, stride
			c.emit(deliver, f)
		})
		if blankErr != nil {
			return blankErr
		}
		delivered = delivered || ok
		last = now
		if !c.wait(now.Add(interval)) {
			return nil
		}
	}
	return nil
}

// runGDIMonitor captures a monitor with BitBlt.
func (c *screenCap) runGDIMonitor(deliver func(*ptypes.RawFrame)) error {
	g, err := newGDIGrab(c.mon.bounds.Dx(), c.mon.bounds.Dy())
	if err != nil {
		return err
	}
	defer g.free()
	interval := time.Duration(float64(time.Second) / c.fps)
	f := &ptypes.RawFrame{}
	next := time.Now()
	for !c.isClosed() {
		if err := g.grabScreen(c.mon.bounds.Min, c.cursor); err != nil {
			return err
		}
		*f = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: g.w, Height: g.h, FPS: c.fps, Pix: ptypes.PixBGRA}, Captured: time.Now()}
		f.Planes[0], f.Strides[0] = g.pixels(), g.w*4
		c.emit(deliver, f)
		next = next.Add(interval)
		if now := time.Now(); next.Before(now) {
			next = now
		}
		if !c.wait(next) {
			return nil
		}
	}
	return nil
}

// runWindow captures a window with PrintWindow; it follows size changes
// (each RawFrame carries its own size) and ends with ErrDeviceLost when
// the window is closed.
func (c *screenCap) runWindow(deliver func(*ptypes.RawFrame)) error {
	interval := time.Duration(float64(time.Second) / c.fps)
	var g *gdiGrab
	defer func() {
		if g != nil {
			g.free()
		}
	}()
	f := &ptypes.RawFrame{}
	next := time.Now()
	for !c.isClosed() {
		if !isWindow(c.hwnd) {
			return errors.Join(ptypes.ErrDeviceLost, errWindowGone)
		}
		icon, _, _ := capProcIsIconic.Call(c.hwnd)
		r := windowRect(c.hwnd)
		w, h := min(r.Dx(), ptypes.MaxVideoDimension), min(r.Dy(), ptypes.MaxVideoDimension)
		if icon == 0 && w > 0 && h > 0 {
			if g == nil || g.w != w || g.h != h {
				if g != nil {
					g.free()
				}
				var err error
				if g, err = newGDIGrab(w, h); err != nil {
					return err
				}
			}
			if err := g.grabWindow(c.hwnd); err != nil {
				if errors.Is(err, errWindowGone) {
					return errors.Join(ptypes.ErrDeviceLost, err)
				}
				return err
			}
			if c.cursor {
				g.drawCursor(r.Min)
			}
			*f = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: g.w, Height: g.h, FPS: c.fps, Pix: ptypes.PixBGRA}, Captured: time.Now()}
			f.Planes[0], f.Strides[0] = g.pixels(), g.w*4
			c.emit(deliver, f)
		}
		next = next.Add(interval)
		if now := time.Now(); next.Before(now) {
			next = now
		}
		if !c.wait(next) {
			return nil
		}
	}
	return nil
}
