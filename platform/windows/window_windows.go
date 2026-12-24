//go:build windows

package windows

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/internal/pixconv"
	"browser/platform/internal/ptypes"
)

// ErrClosed is returned when operating on a closed window.
var ErrClosed = errors.New("windows: window closed")

var errTimeout = errors.New("windows: window thread did not respond")

// callTimeout bounds synchronous calls into the window thread.
const callTimeout = 5 * time.Second

// maxDIB bounds each dimension of the presentation surface.
const maxDIB = 16384

// maxPendingFns bounds the window-thread function queue.
const maxPendingFns = 1 << 16

// Window is a Win32 top-level window. It implements platform.Window,
// platform.Clipboard, platform.Scaler, platform.Fullscreener,
// platform.Iconer, platform.TextInput and platform.FileDialoger
// (filedialog_windows.go), and reports file drops (drop_windows.go).
// All methods are goroutine-safe.
type Window struct {
	hwnd uintptr
	tid  uint32

	mu     sync.Mutex
	w, h   int
	scale  float64
	closed bool
	imeR   image.Rectangle

	cursor atomic.Int32

	// Presentation surface: a top-down 32-bpp BGRA DIB section selected
	// into memDC. bits aliases the DIB memory.
	dibMu      sync.Mutex
	memDC      uintptr
	dib        uintptr
	oldBmp     uintptr
	bits       []byte
	dibW, dibH int
	valid      image.Rectangle // bounding box of presented content

	fnMu     sync.Mutex
	fns      []func()
	fnPosted bool
	ended    bool

	q          *evQueue
	events     chan ptypes.Event
	closing    chan struct{}
	threadDone chan struct{}
	fwdDone    chan struct{}

	scheme schemeState // system light/dark theme (theme_windows.go)

	preeditInline atomic.Bool
	fsOn          atomic.Bool
	panics        atomic.Int32
	lastPanic     atomic.Value // string

	// Window-thread state.
	inside       bool
	haveLast     bool
	lastPt       image.Point
	lastButtons  int
	dec          utf16Decoder
	keyVals      map[uint16]string
	altGrLayout  bool
	altGrDown    bool
	fakeCtrlDown bool
	packetKey    string
	composing    bool
	resultDone   bool
	focused      bool
	caretH       int
	icons        [2]uintptr
	fsStyle      uintptr
	fsPlace      windowPlacement
	imeFake      *imeFake // test hook replacing ImmGetCompositionStringW
	minimized    bool     // last WM_SIZE was SIZE_MINIMIZED (window thread)

	plc placeState // saved placement (placement_windows.go)
}

// Open creates a window whose client area is w×h device pixels and
// starts its message loop on a dedicated OS thread.
func Open(title string, w, h int) (*Window, error) {
	return OpenWith(title, w, h, ptypes.OpenOptions{})
}

// OpenWith is Open at a saved placement (platform.OpenWith): the client
// area at o.X, o.Y (screen device px) when o.HasPos, fitted into the
// work area of a current monitor, and maximized when o.Maximized (w×h
// at that position stays the normal bounds).
func OpenWith(title string, w, h int, o ptypes.OpenOptions) (*Window, error) {
	if w <= 0 || h <= 0 || w > 32767 || h > 32767 {
		return nil, fmt.Errorf("windows: bad window size %dx%d", w, h)
	}
	win := &Window{
		w: w, h: h, scale: 1,
		q:          newEvQueue(),
		events:     make(chan ptypes.Event, 256),
		closing:    make(chan struct{}),
		threadDone: make(chan struct{}),
		fwdDone:    make(chan struct{}),
		keyVals:    make(map[uint16]string),
	}
	win.plc.open = o
	ready := make(chan error, 1)
	go win.thread(title, w, h, ready)
	if err := <-ready; err != nil {
		<-win.threadDone
		return nil, err
	}
	releaseOwnConsole()
	go func() {
		win.q.run(win.events, win.closing)
		close(win.fwdDone)
	}()
	return win, nil
}

// --- window class and registry ---

var (
	classOnce sync.Once
	classErr  error
	className *uint16
	hInstance uintptr

	reg = struct {
		sync.Mutex
		byHwnd  map[uintptr]*Window
		pending map[uint32]*Window
	}{byHwnd: map[uintptr]*Window{}, pending: map[uint32]*Window{}}
)

func registerClass() error {
	classOnce.Do(func() {
		hInstance, _, _ = procGetModuleHandleW.Call(0)
		className, _ = syscall.UTF16PtrFromString("BrowserGoWindow")
		wc := wndClassExW{
			LpfnWndProc:   syscall.NewCallback(wndProc),
			HInstance:     hInstance,
			LpszClassName: className,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			classErr = fmt.Errorf("windows: RegisterClassExW: %v", err)
		}
	})
	return classErr
}

func lookup(hwnd uintptr) *Window {
	reg.Lock()
	defer reg.Unlock()
	if w := reg.byHwnd[hwnd]; w != nil {
		return w
	}
	if w := reg.pending[currentThreadID()]; w != nil {
		reg.byHwnd[hwnd] = w
		w.hwnd = hwnd
		return w
	}
	return nil
}

// --- DPI awareness ---

var dpiOnce sync.Once

func initDPIAwareness() {
	dpiOnce.Do(func() {
		if procSetProcessDpiAwarenessContext.Find() == nil {
			if r, _, _ := procSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAwareV2); r != 0 {
				return
			}
			if r, _, _ := procSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAware); r != 0 {
				return
			}
		}
		if procSetProcessDpiAwareness.Find() == nil {
			if r, _, _ := procSetProcessDpiAwareness.Call(processPerMonitorDPIAware); r == 0 {
				return
			}
		}
		if procSetProcessDPIAware.Find() == nil {
			procSetProcessDPIAware.Call()
		}
	})
}

func (w *Window) dpi() uint32 {
	if procGetDpiForWindow.Find() == nil {
		if r, _, _ := procGetDpiForWindow.Call(w.hwnd); r != 0 {
			return uint32(r)
		}
	}
	hdc, _, _ := procGetDC.Call(0)
	if hdc != 0 {
		d, _, _ := procGetDeviceCaps.Call(hdc, logPixelsX)
		procReleaseDC.Call(0, hdc)
		if d > 0 {
			return uint32(d)
		}
	}
	return 96
}

// adjustRect returns the outer window size for a client size.
func adjustRect(cw, ch int, style, exStyle uintptr, dpi uint32) (int, int) {
	r := rect{0, 0, int32(cw), int32(ch)}
	ok := uintptr(0)
	if dpi != 0 && procAdjustWindowRectExForDpi.Find() == nil {
		ok, _, _ = procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle, uintptr(dpi))
	}
	if ok == 0 {
		r = rect{0, 0, int32(cw), int32(ch)}
		procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle)
	}
	return int(r.Right - r.Left), int(r.Bottom - r.Top)
}

// --- window thread ---

const winStyle = wsOverlappedWindow | wsClipChildren | wsClipSiblings
const winExStyle = wsExAppWindow

func (w *Window) thread(title string, cw, ch int, ready chan<- error) {
	// The thread is never unlocked: when this goroutine returns the OS
	// thread exits with it, taking its thread-affine Win32 state along.
	runtime.LockOSThread()
	defer close(w.threadDone)
	defer w.endThread()

	// A single-threaded COM apartment on the window thread: the Text
	// Services Framework (which runs modern IMEs, including the
	// Microsoft IMEs, for IMM32 applications) needs it to activate.
	if hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded); int32(hr) >= 0 {
		defer procCoUninitialize.Call()
	}
	initDPIAwareness()
	if err := registerClass(); err != nil {
		ready <- err
		return
	}
	w.tid = currentThreadID()
	reg.Lock()
	reg.pending[w.tid] = w
	reg.Unlock()

	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		w.unpend()
		ready <- errors.New("windows: CreateCompatibleDC failed")
		return
	}
	w.memDC = dc
	// A saved position: create the window there (fitted into a work
	// area), so it gets that monitor's DPI from the start.
	px, py := uintptr(cwUseDefault), uintptr(cwUseDefault)
	placed, pdpi, hasPlace := openClientRect(cw, ch, w.plc.open) // placement_windows.go
	if hasPlace {
		cw, ch = placed.Dx(), placed.Dy()
		w.mu.Lock()
		w.w, w.h = cw, ch
		w.mu.Unlock()
	}
	w.resizeDIB(cw, ch)

	ow, oh := adjustRect(cw, ch, winStyle, winExStyle, 0)
	if hasPlace {
		f := clientToFrame(placed, insetsForDPI(pdpi))
		px, py = intptr(int32(f.Min.X)), intptr(int32(f.Min.Y))
		ow, oh = f.Dx(), f.Dy()
	}
	hwnd, _, err := procCreateWindowExW.Call(winExStyle, uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(utf16Ptr(title, 4096))), winStyle,
		px, py, uintptr(ow), uintptr(oh), 0, 0, hInstance, 0)
	w.unpend()
	if hwnd == 0 {
		ready <- fmt.Errorf("windows: CreateWindowExW: %v", err)
		return
	}
	reg.Lock()
	reg.byHwnd[hwnd] = w
	w.hwnd = hwnd
	reg.Unlock()

	// Size the frame for the window's actual monitor DPI.
	dpi := w.dpi()
	w.mu.Lock()
	w.scale = scaleFromDPI(dpi)
	w.mu.Unlock()
	if hasPlace {
		// the frame at the DPI the window really got
		f := clientToFrame(placed, insetsForDPI(dpi))
		procSetWindowPos.Call(hwnd, 0, intptr(int32(f.Min.X)), intptr(int32(f.Min.Y)),
			uintptr(f.Dx()), uintptr(f.Dy()), swpNoZOrder|swpNoActivate)
	} else {
		ow, oh = adjustRect(cw, ch, winStyle, winExStyle, dpi)
		sizeInWorkArea(hwnd, ow, oh)
	}
	w.setDefaultIcon()
	w.initDrop(hwnd) // drop_windows.go: OLE drop target
	defer w.endDrop()

	w.showPlaced(hwnd) // placement_windows.go: normal or maximized
	procUpdateWindow.Call(hwnd)
	ready <- nil

	var m msgT
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // WM_QUIT or error
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (w *Window) unpend() {
	reg.Lock()
	delete(reg.pending, w.tid)
	reg.Unlock()
}

// endThread releases thread resources and ends the event stream.
func (w *Window) endThread() {
	w.fnMu.Lock()
	w.ended = true
	fns := w.fns
	w.fns = nil
	w.fnMu.Unlock()
	_ = fns // their callers observe threadDone
	if w.hwnd != 0 {
		reg.Lock()
		alive := reg.byHwnd[w.hwnd] == w
		reg.Unlock()
		if alive { // loop ended without WM_DESTROY (GetMessage error)
			procDestroyWindow.Call(w.hwnd)
			reg.Lock()
			delete(reg.byHwnd, w.hwnd)
			reg.Unlock()
		}
	}
	w.dibMu.Lock()
	if w.memDC != 0 {
		if w.oldBmp != 0 {
			procSelectObject.Call(w.memDC, w.oldBmp)
		}
		procDeleteDC.Call(w.memDC)
		w.memDC = 0
	}
	if w.dib != 0 {
		procDeleteObject.Call(w.dib)
		w.dib = 0
	}
	w.bits, w.dibW, w.dibH = nil, 0, 0
	w.dibMu.Unlock()
	for i, h := range w.icons {
		if h != 0 {
			procDestroyIcon.Call(h)
			w.icons[i] = 0
		}
	}
	w.q.end()
}

// onThread reports whether the caller runs on the window thread.
func (w *Window) onThread() bool { return currentThreadID() == w.tid }

// do runs fn on the window thread (asynchronously, unless the caller is
// the window thread). It reports false if the thread has ended.
func (w *Window) do(fn func()) bool {
	if w.onThread() {
		fn()
		return true
	}
	w.fnMu.Lock()
	if w.ended || len(w.fns) >= maxPendingFns {
		w.fnMu.Unlock()
		return false
	}
	w.fns = append(w.fns, fn)
	post := !w.fnPosted
	w.fnPosted = true
	w.fnMu.Unlock()
	if post && !postMessage(w.hwnd, wmAppRun, 0, 0) {
		w.fnMu.Lock()
		w.fnPosted = false // retried by the next do
		w.fnMu.Unlock()
	}
	return true
}

// call runs fn on the window thread and waits for it (bounded).
func (w *Window) call(fn func()) error {
	done := make(chan struct{})
	if !w.do(func() { defer close(done); fn() }) {
		return ErrClosed
	}
	t := time.NewTimer(callTimeout)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-w.threadDone:
		return ErrClosed
	case <-t.C:
		return errTimeout
	}
}

func (w *Window) runFns() {
	w.fnMu.Lock()
	fns := w.fns
	w.fns = nil
	w.fnPosted = false
	w.fnMu.Unlock()
	for _, fn := range fns {
		w.safe(fn)
	}
}

func (w *Window) safe(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			w.notePanic(r)
		}
	}()
	fn()
}

func (w *Window) notePanic(r any) {
	w.panics.Add(1)
	w.lastPanic.Store(fmt.Sprint(r))
}

func (w *Window) emit(e ptypes.Event) { w.q.push(e) }

// --- window procedure ---

func wndProc(hwnd, msg, wp, lp uintptr) (ret uintptr) {
	w := lookup(hwnd)
	if w == nil {
		return defWindowProc(hwnd, uint32(msg), wp, lp)
	}
	defer func() {
		if r := recover(); r != nil {
			w.notePanic(r)
			ret = defWindowProc(hwnd, uint32(msg), wp, lp)
		}
	}()
	return w.handle(hwnd, uint32(msg), wp, lp)
}

func (w *Window) handle(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	w.noteScreenMessage(msg, wp) // screen_windows.go
	switch msg {
	case wmAppRun:
		w.runFns()
		return 0
	case wmAppPanic:
		panic("windows: test panic in window procedure")
	case wmClose:
		w.emit(ptypes.CloseEvent{})
		return 0
	case wmDestroy:
		w.uiaDestroyed(hwnd) // uia_windows.go
		w.dropDestroyed(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	case wmDropFiles: // fallback without OLE (drop_windows.go)
		return w.onDropFiles(wp)
	case wmGetObject:
		if r, ok := w.uiaGetObject(hwnd, wp, lp); ok { // UI Automation (uia_windows.go)
			return r
		}
		return defWindowProc(hwnd, msg, wp, lp)
	case wmNCDestroy:
		reg.Lock()
		if reg.byHwnd[hwnd] == w {
			delete(reg.byHwnd, hwnd)
		}
		reg.Unlock()
		return defWindowProc(hwnd, msg, wp, lp)
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		w.onPaint(hwnd)
		return 0
	case wmSize:
		w.onSize(wp, lp)
		return 0
	case wmSetFocus:
		w.focused = true
		w.caretH = 0
		w.placeIME()
		w.emit(ptypes.FocusEvent{Focused: true})
		return 0
	case wmKillFocus:
		w.focused = false
		w.altGrDown, w.fakeCtrlDown = false, false
		procDestroyCaret.Call()
		w.caretH = 0
		w.emit(ptypes.FocusEvent{Focused: false})
		return 0
	case wmSetCursor:
		if loword(lp) == htClient {
			w.applyCursor()
			return 1
		}
		return defWindowProc(hwnd, msg, wp, lp)
	case wmDPIChanged:
		w.onDPIChanged(hwnd, wp, lp)
		return 0
	case wmSettingChange:
		w.onSettingChange(lp)
		return defWindowProc(hwnd, msg, wp, lp)
	case wmSysCommand:
		// Without a menu, SC_KEYMENU from Alt/F10 would only enter a
		// modal menu loop that swallows the next key. Alt+Space (the
		// system menu) is kept.
		if wp&0xFFF0 == scKeyMenu && lp != ' ' {
			return 0
		}
		return defWindowProc(hwnd, msg, wp, lp)
	case wmMouseMove, wmLButtonDown, wmLButtonUp, wmLButtonDblClk, wmRButtonDown, wmRButtonUp,
		wmRButtonDblClk, wmMButtonDown, wmMButtonUp, wmMButtonDblClk, wmXButtonDown, wmXButtonUp,
		wmXButtonDblClk, wmMouseLeave, wmMouseWheel, wmMouseHWheel, wmCaptureChanged:
		return w.onMouse(hwnd, msg, wp, lp)
	case wmKeyDown, wmKeyUp, wmSysKeyDown, wmSysKeyUp:
		return w.onKey(hwnd, msg, wp, lp)
	case wmChar, wmSysChar, wmDeadChar, wmSysDeadChar, wmUniChar:
		return w.onChar(msg, wp)
	case wmIMESetContext, wmIMEStartComposition, wmIMEComposition, wmIMEEndComposition, wmIMEChar:
		return w.onIME(hwnd, msg, wp, lp)
	}
	return defWindowProc(hwnd, msg, wp, lp)
}

// --- presentation ---

// resizeDIB reallocates the presentation surface (window thread or
// before the window exists), keeping the overlapping contents and
// filling new areas with white.
func (w *Window) resizeDIB(nw, nh int) {
	nw = max(1, min(nw, maxDIB))
	nh = max(1, min(nh, maxDIB))
	w.dibMu.Lock()
	defer w.dibMu.Unlock()
	if nw == w.dibW && nh == w.dibH && w.dib != 0 {
		return
	}
	bi := bitmapInfo{Header: bitmapInfoHeader{
		BiWidth: int32(nw), BiHeight: -int32(nh), BiPlanes: 1, BiBitCount: 32, BiCompression: biRGB}}
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	var p unsafe.Pointer
	h, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), dibRGBColors,
		uintptr(unsafe.Pointer(&p)), 0, 0)
	if h == 0 || p == nil {
		return // keep the old surface; Present clips to it
	}
	bits := unsafe.Slice((*byte)(p), nw*nh*4)
	for i := range bits {
		bits[i] = 0xFF
	}
	cw, ch := min(nw, w.dibW), min(nh, w.dibH)
	for y := 0; y < ch; y++ {
		copy(bits[y*nw*4:y*nw*4+cw*4], w.bits[y*w.dibW*4:y*w.dibW*4+cw*4])
	}
	old, _, _ := procSelectObject.Call(w.memDC, h)
	if w.oldBmp == 0 {
		w.oldBmp = old
	}
	if w.dib != 0 {
		procDeleteObject.Call(w.dib)
	}
	w.dib, w.bits, w.dibW, w.dibH = h, bits, nw, nh
	w.valid = w.valid.Intersect(image.Rect(0, 0, nw, nh))
}

func (w *Window) onSize(wp, lp uintptr) {
	if min := wp == sizeMinimized; min != w.minimized { // minimized or restored: the ui hides the tab
		w.minimized = min
		w.emit(ptypes.WindowStateEvent{Hidden: min})
	}
	if wp == sizeMinimized {
		return
	}
	nw, nh := int(loword(lp)), int(hiword(lp))
	w.resizeDIB(nw, nh)
	w.mu.Lock()
	changed := nw != w.w || nh != w.h
	w.w, w.h = nw, nh
	w.mu.Unlock()
	if changed {
		w.emit(ptypes.ResizeEvent{W: nw, H: nh})
	}
}

func (w *Window) onPaint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	r := image.Rect(int(ps.RcPaint.Left), int(ps.RcPaint.Top), int(ps.RcPaint.Right), int(ps.RcPaint.Bottom))
	w.dibMu.Lock()
	dr := image.Rect(0, 0, w.dibW, w.dibH)
	pr := r.Intersect(dr)
	if !pr.Empty() && w.memDC != 0 {
		procBitBlt.Call(hdc, uintptr(pr.Min.X), uintptr(pr.Min.Y), uintptr(pr.Dx()), uintptr(pr.Dy()),
			w.memDC, uintptr(pr.Min.X), uintptr(pr.Min.Y), srcCopy)
		procGdiFlush.Call()
	}
	expose := !r.Empty() && !r.In(w.valid)
	w.dibMu.Unlock()
	if !r.In(dr) {
		brush, _, _ := procGetStockObject.Call(whiteBrush)
		for _, f := range []image.Rectangle{
			image.Rect(max(r.Min.X, dr.Max.X), r.Min.Y, r.Max.X, r.Max.Y),
			image.Rect(r.Min.X, max(r.Min.Y, dr.Max.Y), min(r.Max.X, dr.Max.X), r.Max.Y),
		} {
			if !f.Empty() {
				rc := rect{int32(f.Min.X), int32(f.Min.Y), int32(f.Max.X), int32(f.Max.Y)}
				procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
			}
		}
	}
	procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if expose {
		w.mu.Lock()
		cr := image.Rect(0, 0, w.w, w.h)
		w.mu.Unlock()
		if e := r.Intersect(cr); !e.Empty() {
			w.emit(ptypes.ExposeEvent{Rect: e})
		}
	}
}

// Present converts the dirty rectangle of img (image coordinates are
// window coordinates) to BGRA in the window's DIB section and repaints
// it. It returns once the window has been repainted.
func (w *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	if img == nil {
		return errors.New("windows: nil image")
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return ErrClosed
	}
	w.dibMu.Lock()
	r := dirty.Intersect(img.Rect).Intersect(image.Rect(0, 0, w.dibW, w.dibH))
	if !r.Empty() {
		dx := r.Dx()
		for y := r.Min.Y; y < r.Max.Y; y++ {
			so := img.PixOffset(r.Min.X, y)
			src := img.Pix[so : so+4*dx]
			do := (y*w.dibW + r.Min.X) * 4
			pixconv.RGBAToBGRX(w.bits[do:do+4*dx], src)
		}
		if w.valid.Empty() {
			w.valid = r
		} else {
			w.valid = w.valid.Union(r)
		}
	}
	w.dibMu.Unlock()
	if r.Empty() {
		return nil
	}
	rc := rect{int32(r.Min.X), int32(r.Min.Y), int32(r.Max.X), int32(r.Max.Y)}
	procInvalidateRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rc)), 0)
	// UpdateWindow sends WM_PAINT synchronously to the window thread,
	// which never blocks on the application, so this cannot deadlock.
	procUpdateWindow.Call(w.hwnd)
	return nil
}

// --- simple accessors ---

// HWND returns the native window handle.
func (w *Window) HWND() uintptr { return w.hwnd }

// Size returns the client-area size in device pixels.
func (w *Window) Size() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w, w.h
}

// ScaleFactor returns the monitor's scale factor (DPI/96, or
// $BROWSER_SCALE), implementing platform.Scaler. A ScaleEvent is emitted
// when the window moves to a monitor with a different DPI.
func (w *Window) ScaleFactor() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.scale <= 0 {
		return 1
	}
	return w.scale
}

// SetTitle sets the window title.
func (w *Window) SetTitle(title string) {
	p := utf16Ptr(title, 4096)
	w.do(func() {
		procSetWindowTextW.Call(w.hwnd, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(p)
	})
}

// Events returns the event stream (closed after Close, or when the
// window is destroyed).
func (w *Window) Events() <-chan ptypes.Event { return w.events }

// Close destroys the window, stops its thread and closes Events.
func (w *Window) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		<-w.fwdDone
		return nil
	}
	w.closed = true
	w.mu.Unlock()
	w.do(func() { procDestroyWindow.Call(w.hwnd) })
	t := time.NewTimer(callTimeout)
	select {
	case <-w.threadDone:
	case <-t.C:
	}
	t.Stop()
	close(w.closing)
	<-w.fwdDone
	return nil
}

// --- DPI change ---

func (w *Window) onDPIChanged(hwnd, wp, lp uintptr) {
	s := scaleFromDPI(uint32(loword(wp)))
	w.mu.Lock()
	changed := s != w.scale
	w.scale = s
	w.mu.Unlock()
	if changed {
		w.emit(ptypes.ScaleEvent{Scale: s})
	}
	if lp != 0 && !w.fsOn.Load() {
		r := (*rect)(ptrFromUintptr(lp))
		procSetWindowPos.Call(hwnd, 0, intptr(r.Left), intptr(r.Top),
			uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), swpNoZOrder|swpNoActivate)
	}
}

// --- cursors ---

var cursorIDs = [ptypes.NumCursors]uintptr{
	ptypes.CursorDefault:    idcArrow,
	ptypes.CursorPointer:    idcHand,
	ptypes.CursorText:       idcIBeam,
	ptypes.CursorWait:       idcWait,
	ptypes.CursorCrosshair:  idcCross,
	ptypes.CursorMove:       idcSizeAll,
	ptypes.CursorProgress:   idcAppStarting,
	ptypes.CursorHelp:       idcHelp,
	ptypes.CursorNotAllowed: idcNo,
	ptypes.CursorEWResize:   idcSizeWE,
	ptypes.CursorNSResize:   idcSizeNS,
	ptypes.CursorNESWResize: idcSizeNESW,
	ptypes.CursorNWSEResize: idcSizeNWSE,
	ptypes.CursorGrab:       idcHand, // no stock open-hand cursor
	ptypes.CursorNone:       0,
	// No stock IDC_* cursor for these: the closest standard one.
	ptypes.CursorContextMenu:  idcArrow,
	ptypes.CursorCell:         idcCross,
	ptypes.CursorVerticalText: idcIBeam,
	ptypes.CursorAlias:        idcArrow,
	ptypes.CursorCopy:         idcArrow,
	ptypes.CursorNoDrop:       idcNo,
	ptypes.CursorGrabbing:     idcSizeAll,
	ptypes.CursorEResize:      idcSizeWE,
	ptypes.CursorNResize:      idcSizeNS,
	ptypes.CursorNEResize:     idcSizeNESW,
	ptypes.CursorNWResize:     idcSizeNWSE,
	ptypes.CursorSResize:      idcSizeNS,
	ptypes.CursorSEResize:     idcSizeNWSE,
	ptypes.CursorSWResize:     idcSizeNESW,
	ptypes.CursorWResize:      idcSizeWE,
	ptypes.CursorColResize:    idcSizeWE,
	ptypes.CursorRowResize:    idcSizeNS,
	ptypes.CursorAllScroll:    idcSizeAll,
	ptypes.CursorZoomIn:       idcArrow,
	ptypes.CursorZoomOut:      idcArrow,
}

// SetCursor sets the pointer shape shown over the client area.
func (w *Window) SetCursor(c ptypes.Cursor) {
	if c < 0 || int(c) >= ptypes.NumCursors {
		c = ptypes.CursorDefault
	}
	if ptypes.Cursor(w.cursor.Swap(int32(c))) == c {
		return
	}
	w.do(func() {
		if w.inside {
			w.applyCursor()
		}
	})
}

// applyCursor sets the current cursor (window thread).
func (w *Window) applyCursor() {
	c := ptypes.Cursor(w.cursor.Load())
	var h uintptr
	if c != ptypes.CursorNone {
		h, _, _ = procLoadCursorW.Call(0, cursorIDs[c])
	}
	procSetCursor.Call(h)
}
