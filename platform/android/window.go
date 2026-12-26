//go:build linux || ios

// Package android is the platform backend of the mobile shell protocol:
// on Android the Go browser runs as a child process of the Java shell
// (android/shell), and on iOS it runs in-process inside the Swift shell.
// This package implements platform.Window and the platform services over
// one Unix stream socket (android/PROTOCOL.md).
//
// On Android, frames go through memfd shared memory that the shell
// copies into its Surface (ImageWriter); the package builds for
// GOOS=linux too because the x86_64 Android build is a static
// GOOS=linux binary, and platform.Open picks this backend when
// $OMBRINE_ANDROID_SOCK is set (internal/androidenv).
//
// On iOS, the shell passes one end of a socketpair to OmbrineStart
// (cmd/browser/ios.go) and OpenFD attaches to it with anonymous mmap
// frame buffers (buffers.go): BUFFERS carries per-buffer memory
// addresses and sizes instead of a memfd, and old generations are
// unmapped only once the shell acknowledges a frame from a newer one.
//
// The shell is part of our own app, but its messages are still parsed
// defensively: every message and string is bounded, fds are checked
// with fstat, geometry is validated, and a malformed stream closes the
// connection.
package android

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"browser/internal/androidenv"
	"browser/internal/gctune"
	"browser/internal/whatwgurl"
	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

// OpenOptions configures an in-process shell window opened via OpenFD
// (iOS and unit tests).
type OpenOptions struct {
	// InProcess selects anonymous mmap frame buffers (BUFFERS carries
	// per-buffer address+size pairs, nfds=0), accepts HELLO in-band
	// without a stdin token, and never calls os.Exit on disconnect.
	InProcess bool
	// CacheDir overrides the directory used for temporary upload copies.
	CacheDir string
	// Languages returns the system's preferred BCP 47 locales.
	Languages func() []string
	// OnLocales is called when the shell sends a LOCALES message.
	OnLocales func([]string)
	// OnNetwork is called when the shell sends a NETWORK message.
	OnNetwork func(dns, private string, metered bool)
	// KeyringName is the Protector.Name() reported for shell keystore
	// requests (default "iOS Keychain" when InProcess, else "Android Keystore").
	KeyringName string
	// InitialScale is the fallback display scale factor before CONFIG
	// provides a valid dpi.
	InitialScale float64
}

// Window is the app's single window: the shell's SurfaceView (Android)
// or Metal/UIKit view (iOS).
type Window struct {
	c          *conn
	sdk        int
	inProcess  bool
	exitOnLoss bool
	opts       OpenOptions

	evMu     sync.Mutex
	events   chan ptypes.Event
	evClosed bool
	runDone  chan struct{}

	gest *gestures
	ime  imeState // connection goroutine only

	mu       sync.Mutex
	cfg      config
	haveCfg  chan struct{}
	cfgOnce  sync.Once
	gen      uint32
	bufs     frameBufferPool
	bw, bh   int // buffer size
	stride   int
	free     chan int
	damage   [numBuffers]image.Rectangle
	lastSeq  uint32
	visible  bool
	fullscr  bool
	secure   bool
	touchRaw bool
	schemeFn func(ptypes.ColorScheme)
	imeShown bool             // an editable is described to the shell
	tiMu     sync.Mutex       // guards tiLast
	tiLast   []byte           // the last TEXT_INPUT payload (sendTextInput)
	login    ptypes.LoginHint // the last LOGIN_HINT sent (tiMu)
	tiDoc    uint64           // TextInputState.Doc of the last TEXT_INPUT (tiMu)
	fields   [8]loginField    // the last sign-in fields sent, a ring (tiMu)
	nfields  int
	vlMu     sync.Mutex // guards vlLast
	vlLast   []byte     // the last VIDEO_LAYERS payload (SetVideoLayers)
	lastTap  time.Time  // last finger lift (keyboardWanted)
	lastGest time.Time  // last TextInputGesture (keyboardWanted)
	lastMove time.Time  // last IME Next/Previous action (editorLocked)
	leftDoc  uint64     // document of the last sign-in field that lost the focus (editorLocked)
	leftAt   time.Time
	shutDoc  uint64 // the other document the keyboard was closed for (editorLocked)
	edKind   ptypes.TextInputKind
	edAction ptypes.TextInputAction
	edState  ptypes.TextInputState // the last description sent (tapAgain)
	edText   bool
	edAt     time.Time
	oomAdj   int

	oomWarned bool // connection goroutine only

	notifMu  sync.Mutex
	notifID  uint32
	notifEvs map[uint32]func(int)

	uploadSeq int
}

const numBuffers = 2

// eventQueue is the size of the event channel.
const eventQueue = 4096

// activeWindow holds the current connected shell Window so out-of-band
// callbacks (iOS OmbrineMemoryWarning) can deliver pressure events.
var activeWindow atomic.Pointer[Window]

// NotifyMemoryWarning delivers a critical memory-pressure event to the
// active shell window (if connected) and triggers memory release.
func NotifyMemoryWarning() {
	if w := activeWindow.Load(); w != nil {
		w.MemoryWarning()
		return
	}
	gctune.ReleaseMemory()
}

// MemoryWarning emits a critical MemoryPressureEvent immediately (iOS
// UIApplication didReceiveMemoryWarning).
func (w *Window) MemoryWarning() {
	w.emit(ptypes.MemoryPressureEvent{Level: ptypes.MemoryCritical})
}

// OpenFD attaches to an already-connected Unix stream socketpair fd
// (used by the iOS Swift shell and unit tests) and waits for the first
// CONFIG from the shell so Size is known when it returns.
func OpenFD(fd int, opts OpenOptions) (*Window, error) {
	c, err := dialFD(fd)
	if err != nil {
		return nil, err
	}
	w := &Window{
		c:          c,
		inProcess:  opts.InProcess,
		exitOnLoss: false,
		opts:       opts,
		bufs:       newMmapPool(),
		events:     make(chan ptypes.Event, eventQueue),
		runDone:    make(chan struct{}),
		haveCfg:    make(chan struct{}),
		visible:    true,
		notifEvs:   map[uint32]func(int){},
	}
	w.gest = newGestures(w.emit, func() { w.c.send(gHaptic, new(enc).u32(1).b) })
	activeWindow.Store(w)
	go w.run()
	select {
	case <-w.haveCfg:
	case <-c.done:
		return nil, errClosed
	case <-time.After(30 * time.Second):
		c.c.Close()
		return nil, errors.New("android: no CONFIG from the shell")
	}
	hostsvc.Set(w.inProcessHost())
	w.logf("ios: connected (protocol %d)", ProtocolVersion)
	return w, nil
}

func (w *Window) run() {
	defer close(w.runDone)
	err := w.c.readLoop(w.handle)
	activeWindow.CompareAndSwap(w, nil)
	hostsvc.Set(nil)
	w.gest.stop()
	fmt.Fprintln(os.Stderr, "android: shell connection lost:", err)
	w.emit(ptypes.CloseEvent{})
	w.evMu.Lock()
	w.evClosed = true
	close(w.events)
	w.evMu.Unlock()
	w.mu.Lock()
	if w.bufs != nil {
		w.bufs.close()
	}
	w.mu.Unlock()
	w.onDisconnected()
}

// emit queues an event without ever blocking the connection goroutine
// (a blocked reader would also hold back frame ACKs and deadlock
// Present): when the queue is three quarters full, motion events are
// dropped; when it is full, everything is.
func (w *Window) emit(e ptypes.Event) {
	w.evMu.Lock()
	defer w.evMu.Unlock()
	if w.evClosed {
		return
	}
	if len(w.events) > eventQueue*3/4 {
		switch e := e.(type) {
		case ptypes.WheelEvent, ptypes.TouchEvent:
			return
		case ptypes.MouseEvent:
			if e.Kind == ptypes.MouseMove {
				return
			}
		}
	}
	select {
	case w.events <- e:
	default:
	}
}

func (w *Window) emitAll(es []ptypes.Event) {
	for _, e := range es {
		w.emit(e)
	}
}

func (w *Window) logf(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	if !w.c.send(gLog, new(enc).str(s).b) {
		fmt.Fprintln(os.Stderr, s)
	}
}

// handle dispatches one message (connection goroutine).
func (w *Window) handle(m msg) {
	if m.typ == sDebug && len(m.fds) == 1 {
		w.debug(m.p, m.fds[0])
		return
	}
	if len(m.fds) > 0 {
		// no other shell message but REPLY (handled by conn) carries fds
		closeFDs(m.fds)
	}
	switch m.typ {
	case sHello:
		if w.inProcess {
			if h, ok := parseHello(m.p); ok {
				w.sdk = h.sdk
				w.c.send(gHello, new(enc).u32(ProtocolVersion).u32(uint32(os.Getpid())).b)
			}
		}
	case sConfig:
		if c, ok := parseConfig(m.p); ok {
			w.config(c)
		}
	case sTouch:
		t, ok := parseTouch(m.p)
		if !ok {
			return
		}
		w.mu.Lock()
		w.lastSeq = t.seq
		raw := w.touchRaw
		if t.action == 1 || t.action == 6 { // up, pointer up
			w.lastTap = time.Now()
			if i := t.index; t.action == 1 && len(t.ptrs) > 0 {
				w.tapAgain(t.ptrs[0].y)
			} else if i >= 0 && i < len(t.ptrs) {
				w.tapAgain(t.ptrs[i].y)
			}
		}
		w.mu.Unlock()
		if raw {
			w.emit(touchEvent(t))
		} else {
			w.gest.handle(t)
		}
	case sKey:
		k, ok := parseKey(m.p)
		if !ok {
			return
		}
		w.mu.Lock()
		w.lastSeq = k.seq
		w.mu.Unlock()
		if ev, ok := keyEvent(k); ok {
			w.emit(ev)
		}
	case sCommit:
		if t, ok := parseIMEText(m.p); ok {
			w.emitAll(w.ime.commit(t))
		}
	case sCompose:
		if t, ok := parseIMEText(m.p); ok {
			w.emitAll(w.ime.compose(t))
		}
	case sFinish:
		w.emitAll(w.ime.finish())
	case sDelete:
		if a, b, ok := parsePair(m.p); ok {
			w.emitAll(w.ime.del(a, b))
		}
	case sAction:
		a, _ := parseU32(m.p)
		if a == 5 || a == 7 { // IME_ACTION_NEXT, _PREVIOUS
			w.mu.Lock()
			w.lastMove = time.Now()
			w.mu.Unlock()
		}
		w.emitAll(w.ime.action(a))
	case sSelect:
		if a, b, ok := parsePair(m.p); ok {
			w.emitAll(w.ime.sel(a, b))
		}
	case sRegion:
		if a, b, ok := parsePair(m.p); ok {
			text, has := w.describedText(a, b)
			w.emitAll(w.ime.region(a, b, text, has))
		}
	case sLoginText:
		if seq, t, ok := parseLoginText(m.p); ok {
			w.emitAll(w.loginText(seq, t))
		}
	case sLoginFill:
		if e, ok := parseLoginFill(m.p); ok {
			w.emit(e)
		}
	case sAck:
		g, b, ok := parsePair(m.p)
		if !ok {
			return
		}
		w.mu.Lock()
		if w.bufs != nil && g > 0 {
			w.bufs.onAck(uint32(g))
		}
		if uint32(g) == w.gen && b >= 0 && b < numBuffers && w.free != nil {
			select {
			case w.free <- b:
			default:
			}
		}
		w.mu.Unlock()
	case sBack:
		w.emit(ptypes.CommandEvent{Name: ptypes.CommandBack})
	case sLifecycle:
		if v, ok := parseU32(m.p); ok && v <= uint32(ptypes.LifecycleStarted) {
			w.lifecycle(ptypes.LifecycleState(v))
		}
	case sTrim:
		if v, ok := parseU32(m.p); ok {
			w.trim(int(v))
		}
	case sIntent:
		if it, ok := parseIntent(m.p); ok {
			w.intent(it)
		}
	case sNetwork:
		if n, ok := parseNetwork(m.p); ok {
			if w.opts.OnNetwork != nil {
				w.opts.OnNetwork(n.dns, n.private, n.metered)
			} else {
				net := androidenv.ParseNetwork(n.dns, n.private)
				net.Metered = n.metered
				androidenv.SetNetwork(net)
			}
		}
	case sLocales:
		if s, ok := parseString(m.p, 4096); ok {
			if w.opts.OnLocales != nil {
				w.opts.OnLocales(strings.Split(s, ","))
			} else {
				androidenv.SetLocales(strings.Split(s, ","))
			}
		}
	case sOOMAdj:
		if v, ok := parseU32(m.p); ok {
			w.applyOOMAdj(int(int32(v)))
		}
	case sNotifyEv:
		if id, ev, ok := parsePair(m.p); ok {
			w.notifyEvent(uint32(id), ev)
		}
	}
}

// config applies a CONFIG: new frame buffers when the size changed,
// Scale, Resize, Screen and color-scheme events after the first one.
func (w *Window) config(c config) {
	w.mu.Lock()
	old := w.cfg
	first := old.w == 0
	w.cfg = c
	resized := c.w != w.bw || c.h != w.bh
	if resized {
		if err := w.allocLocked(c.w, c.h); err != nil {
			w.mu.Unlock()
			w.logf("android: frame buffers %dx%d: %v", c.w, c.h, err)
			return
		}
	}
	scheme := w.schemeFn
	w.mu.Unlock()
	scale := c.dpi / 160
	w.gest.setScale(scale)
	if first {
		w.cfgOnce.Do(func() { close(w.haveCfg) })
		return
	}
	if c.dpi != old.dpi {
		w.emit(ptypes.ScaleEvent{Scale: scale})
	}
	if resized {
		w.emit(ptypes.ResizeEvent{W: c.w, H: c.h})
	}
	if c.screenW != old.screenW || c.screenH != old.screenH {
		w.emit(ptypes.ScreenEvent{})
	}
	w.emit(ptypes.ExposeEvent{Rect: image.Rect(0, 0, c.w, c.h)})
	if c.dark != old.dark && scheme != nil {
		scheme(schemeOf(c.dark))
	}
}

// allocLocked creates numBuffers frame buffers of w×h through the
// active frameBufferPool and announces them (BUFFERS) before any frame
// of the new generation.
func (w *Window) allocLocked(bw, bh int) error {
	stride := bw * 4
	nextGen := w.gen + 1
	if err := w.bufs.alloc(w.c, bw, bh, stride, nextGen); err != nil {
		return err
	}
	w.gen = nextGen
	w.bw, w.bh, w.stride = bw, bh, stride
	w.free = make(chan int, numBuffers)
	for i := 0; i < numBuffers; i++ {
		w.free <- i
		w.damage[i] = image.Rect(0, 0, bw, bh)
	}
	return nil
}

func (w *Window) lifecycle(s ptypes.LifecycleState) {
	w.mu.Lock()
	wasVisible := w.visible
	switch s {
	case ptypes.LifecycleStopped:
		w.visible = false
	case ptypes.LifecycleStarted, ptypes.LifecycleResumed:
		w.visible = true
	}
	bw, bh := w.bw, w.bh
	w.mu.Unlock()
	switch s {
	case ptypes.LifecycleStopped:
		w.gest.stop()
		// commit the word being composed (Chrome keeps it); a reset would
		// now be a cancel that removes it from the field (engine/ime.go)
		w.emitAll(w.ime.finish())
	case ptypes.LifecycleStarted:
		w.emit(ptypes.ExposeEvent{Rect: image.Rect(0, 0, bw, bh)})
	case ptypes.LifecycleResumed:
		if !wasVisible {
			// A reconnect replay can deliver Resumed without Started.
			w.emit(ptypes.ExposeEvent{Rect: image.Rect(0, 0, bw, bh)})
		}
	}
	w.emit(ptypes.LifecycleEvent{State: s})
	switch s {
	case ptypes.LifecycleResumed:
		w.emit(ptypes.FocusEvent{Focused: true})
	case ptypes.LifecyclePaused:
		w.emit(ptypes.FocusEvent{Focused: false})
	}
}

// Android ComponentCallbacks2 trim levels.
const (
	trimRunningModerate = 5
	trimRunningLow      = 10
	trimRunningCritical = 15
	trimUIHidden        = 20
	trimBackground      = 40
	trimModerate        = 60
	trimComplete        = 80
)

func (w *Window) trim(level int) {
	switch {
	case level == trimRunningCritical || level >= trimModerate:
		w.emit(ptypes.MemoryPressureEvent{Level: ptypes.MemoryCritical})
		// give the ui time to drop its caches, then return the memory
		time.AfterFunc(2*time.Second, gctune.ReleaseMemory)
	case level >= trimRunningModerate:
		w.emit(ptypes.MemoryPressureEvent{Level: ptypes.MemoryModerate})
	}
}

func (w *Window) intent(it intent) {
	switch it.kind {
	case 1:
		if u, ok := webURL(it.text); ok {
			w.emit(ptypes.OpenURLEvent{Kind: ptypes.OpenURL, Text: u})
		}
	case 2:
		if u, ok := webURL(it.text); ok {
			w.emit(ptypes.OpenURLEvent{Kind: ptypes.OpenURL, Text: u})
			return
		}
		w.emit(ptypes.OpenURLEvent{Kind: ptypes.OpenSearch, Text: it.text})
	}
}

// webURL accepts absolute http and https URLs with a host and no
// credentials, parsed through the browser's WHATWG URL parser (ID-02).
func webURL(s string) (string, bool) {
	if s == "" || len(s) > maxIntentText {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return "", false
		}
	}
	var rest string
	switch {
	case len(s) >= 7 && strings.EqualFold(s[:7], "http://"):
		rest = s[7:]
	case len(s) >= 8 && strings.EqualFold(s[:8], "https://"):
		rest = s[8:]
	default:
		return "", false
	}
	// Reject credentials (including bare "@") and backslashes in the raw
	// authority before WHATWG parsing.
	authEnd := strings.IndexAny(rest, "/?#")
	auth := rest
	if authEnd >= 0 {
		auth = rest[:authEnd]
	}
	if auth == "" || strings.ContainsAny(auth, "@\\") {
		return "", false
	}
	u, ok := whatwgurl.Parse(s, nil)
	if !ok || (u.Scheme != "http" && u.Scheme != "https") || !u.HasHost || u.Host == "" || u.IncludesCredentials() {
		return "", false
	}
	return u.String(), true
}

// platform.Window

// Size returns the surface size in device pixels.
func (w *Window) Size() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfg.w, w.cfg.h
}

// ScaleFactor is densityDpi/160 (Android's density: 2.625 on a 420 dpi
// phone; iOS's UIScreen.scale: 2.0 or 3.0).
func (w *Window) ScaleFactor() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cfg.dpi > 0 {
		return w.cfg.dpi / 160
	}
	if w.opts.InitialScale > 0 {
		return w.opts.InitialScale
	}
	return 1
}

// Present copies the damaged part of img into a free shared buffer and
// tells the shell to show it. It waits (bounded) for the shell to give
// a buffer back; while the app is not visible it only records damage.
func (w *Window) Present(img *image.RGBA, dirty image.Rectangle) error {
	w.mu.Lock()
	if w.bufs == nil || w.bufs.pixelBuf(0) == nil {
		w.mu.Unlock()
		return nil
	}
	for i := range w.damage {
		w.damage[i] = w.damage[i].Union(dirty)
	}
	if !w.visible {
		w.mu.Unlock()
		return nil
	}
	free, gen := w.free, w.gen
	w.mu.Unlock()
	var bi int
	select {
	case bi = <-free:
	case <-w.c.done:
		return errClosed
	case <-time.After(500 * time.Millisecond):
		return nil // the shell is not drawing (surface gone): drop, damage kept
	}
	w.mu.Lock()
	if gen != w.gen || bi < 0 || bi >= numBuffers || w.bufs == nil {
		w.mu.Unlock()
		return nil
	}
	dst := w.bufs.pixelBuf(bi)
	if dst == nil {
		w.mu.Unlock()
		return nil
	}
	r := w.damage[bi].Intersect(img.Rect).Intersect(image.Rect(0, 0, w.bw, w.bh))
	n := r.Dx() * 4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := img.PixOffset(r.Min.X, y)
		do := y*w.stride + r.Min.X*4
		copy(dst[do:do+n], img.Pix[so:so+n])
	}
	w.damage[bi] = image.Rectangle{}
	seq := w.lastSeq
	w.mu.Unlock()
	d := dirty.Intersect(img.Rect)
	if !w.c.send(gFrame, new(enc).u32(gen).u32(uint32(bi)).i32(d.Min.X).i32(d.Min.Y).i32(d.Max.X).i32(d.Max.Y).u32(seq).u32(0).b) {
		return errClosed
	}
	return nil
}

// SetTitle shows the title in the recent-apps screen.
func (w *Window) SetTitle(t string) { w.c.send(gTitle, new(enc).str(clipUTF8(t, 1024)).b) }

// SetCursor does nothing (touch screens have no pointer).
func (w *Window) SetCursor(ptypes.Cursor) {}

// Events returns the event stream.
func (w *Window) Events() <-chan ptypes.Event { return w.events }

// Close ends the connection; the shell then finishes the Activity
// (the browser quit on purpose).
func (w *Window) Close() error {
	w.c.c.Close()
	return nil
}

// Scaler, ScreenInfoer, ColorSchemer, Fullscreener, Backgrounder,
// TouchEventer.

// ScreenInfo reports the whole display as the monitor and the surface's
// part of it as the work area.
func (w *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.cfg
	mon := image.Rect(0, 0, c.screenW, c.screenH)
	work := image.Rect(c.insets[0], c.insets[1], c.insets[0]+c.w, c.insets[1]+c.h).Intersect(mon)
	if work.Empty() {
		work = mon
	}
	return ptypes.ScreenInfo{Monitor: mon, Work: work, Frame: work}, true
}

func schemeOf(dark bool) ptypes.ColorScheme {
	if dark {
		return ptypes.ColorSchemeDark
	}
	return ptypes.ColorSchemeLight
}

// ColorScheme follows the system's dark theme (Configuration.uiMode).
func (w *Window) ColorScheme() ptypes.ColorScheme {
	w.mu.Lock()
	defer w.mu.Unlock()
	return schemeOf(w.cfg.dark)
}

func (w *Window) SetColorSchemeHandler(fn func(ptypes.ColorScheme)) {
	w.mu.Lock()
	w.schemeFn = fn
	w.mu.Unlock()
}

// SetFullscreen hides or shows the system bars (immersive mode).
func (w *Window) SetFullscreen(on bool) error {
	w.mu.Lock()
	w.fullscr = on
	w.mu.Unlock()
	if !w.c.send(gFullscreen, new(enc).bool(on).b) {
		return errClosed
	}
	return nil
}

func (w *Window) IsFullscreen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fullscr
}

// MoveToBack sends the app to the background (Back with nothing left
// to go back to).
func (w *Window) MoveToBack() { w.c.send(gMoveToBack, nil) }

// SetSecure toggles Android's FLAG_SECURE so screenshots and the
// recent-apps switcher hide private tabs (ptypes.WindowSecurer).
func (w *Window) SetSecure(on bool) {
	w.mu.Lock()
	if w.secure == on {
		w.mu.Unlock()
		return
	}
	w.secure = on
	w.mu.Unlock()
	w.c.send(gSecure, new(enc).bool(on).b)
}

// SetTouchEvents switches between raw TouchEvents and the gesture
// fallback (ptypes.TouchEventer).
func (w *Window) SetTouchEvents(on bool) {
	w.mu.Lock()
	w.touchRaw = on
	w.mu.Unlock()
	w.gest.stop()
}

// Haptic gives haptic feedback (ptypes.Haptics).
func (w *Window) Haptic(kind ptypes.HapticKind) { w.c.send(gHaptic, new(enc).u32(uint32(kind)).b) }

// TextInput, TextInputStater.

// SetTextInputRect shows the soft keyboard for a focused editable (the
// first call after it was hidden) and tells the shell where the caret
// is.
func (w *Window) SetTextInputRect(r image.Rectangle) { w.SetPageTextInputRect(r, 0) }

// SetPageTextInputRect is SetTextInputRect for an editable of page
// document doc (ptypes.PageTextInput).
func (w *Window) SetPageTextInputRect(r image.Rectangle, doc uint64) {
	st := ptypes.TextInputState{Kind: ptypes.TextInputText, Rect: r, CompStart: -1, CompEnd: -1, Doc: doc}
	w.mu.Lock()
	show, hideFirst := w.editorLocked(st)
	w.edText = false
	w.mu.Unlock()
	if hideFirst {
		w.sendTextInput(ptypes.TextInputState{CompStart: -1, CompEnd: -1}, false, true)
	}
	w.sendTextInput(st, show, false)
}

// editorLocked decides how a new description of the focused editable
// affects the soft keyboard: show it when the user just tapped (or moved
// on with the keyboard's Next/Previous key); close it first when another
// kind of editable took the focus without that, e.g. a page field
// autofocused after Enter in the address bar.
//
// iOS: a password picker may still be open for a sign-in field that lost
// the focus, and types its login into whatever the keyboard is open for.
// Another page's field therefore gets the keyboard only for a tap made
// after that: neither the tap that opened the picker nor a gesture the
// page reports counts. That holds until such a tap, whatever else takes
// the focus meanwhile, and a keyboard still open is closed.
func (w *Window) editorLocked(s ptypes.TextInputState) (show, hideFirst bool) {
	user := w.keyboardWantedLocked() || !w.lastMove.IsZero() && time.Since(w.lastMove) < tapShowWindow
	wanted := w.keyboardWantedLocked()
	tapped := w.leftDoc == 0 || w.lastTap.After(w.leftAt)
	if old := w.edState; w.inProcess && old.Login.Seq != 0 && s.Login.Seq != old.Login.Seq && tapped {
		// without a tap the keyboard is not old's: the document before stays
		w.leftDoc, w.leftAt, tapped = old.Doc, time.Now(), false
	}
	other := !tapped && s.Doc != 0 && s.Doc != w.leftDoc
	if other {
		user, wanted = false, false
	}
	if s.Kind != ptypes.TextInputNone {
		hideFirst = w.imeShown && !user && (s.Kind != w.edKind || s.Action != w.edAction)
		if old := w.edState.Login.Seq; w.inProcess && w.imeShown && !user && old != 0 && s.Login.Seq != old {
			hideFirst = true // the keyboard was opened for a sign-in field that is gone
		}
		if other && w.imeShown && s.Doc != w.shutDoc {
			hideFirst = true // once: each update would close it again
		}
		show = wanted
		switch {
		case other:
			w.shutDoc = s.Doc
		case s.Doc != 0 || show:
			w.shutDoc = 0
		}
	}
	w.imeShown = s.Kind != ptypes.TextInputNone
	w.edKind, w.edAction = s.Kind, s.Action
	w.edState, w.edAt = s, time.Now()
	return show, hideFirst
}

// tapAgain: a tap on the editable that already has the focus, where the
// caret lands where it was, changes nothing the ui reports, so the
// keyboard the user closed would stay closed. A tap within the caret's
// row (24 dp above or below) opens it again, unless a new description
// (focus moved, field blurred) arrives within 150 ms. Called locked.
func (w *Window) tapAgain(y float64) {
	if !w.imeShown || w.edState.Rect.Empty() {
		return
	}
	band := 24 * w.cfg.dpi / 160
	if y < float64(w.edState.Rect.Min.Y)-band || y > float64(w.edState.Rect.Max.Y)+band {
		return
	}
	at := w.edAt
	time.AfterFunc(150*time.Millisecond, func() {
		w.mu.Lock()
		resend := w.imeShown && w.edAt == at
		s, hasText := w.edState, w.edText
		w.mu.Unlock()
		if resend {
			w.sendTextInput(s, true, hasText)
		}
	})
}

// SetPreeditInline does nothing: the shell never draws the preedit.
func (w *Window) SetPreeditInline(bool) {}

// SetTextInputState describes the focused editable; Kind TextInputNone
// hides the keyboard.
func (w *Window) SetTextInputState(s ptypes.TextInputState) {
	w.mu.Lock()
	if s.Kind == ptypes.TextInputNone && !w.imeShown {
		w.mu.Unlock()
		return // already hidden
	}
	show, hideFirst := w.editorLocked(s)
	w.edText = true
	w.mu.Unlock()
	if s.Kind == ptypes.TextInputNone {
		w.emitAll(w.ime.reset())
	}
	if hideFirst {
		w.sendTextInput(ptypes.TextInputState{CompStart: -1, CompEnd: -1}, false, true)
	}
	w.sendTextInput(s, show, true)
}

// tapShowWindow: an editable that takes the focus (or moves its caret)
// this soon after a finger lift was tapped by the user, and the soft
// keyboard opens for it. Focus that arrives otherwise (autofocus, script
// focus(), a page loading after Enter) leaves the keyboard closed, as in
// Chrome; tapping the field then opens it, also after the user closed
// the keyboard with Back (which the IME consumes, unseen by us).
const tapShowWindow = 800 * time.Millisecond

// TextInputGesture: the focus change described next follows a user
// gesture the page handled (ptypes.TextInputGesturer), e.g. focus() in a
// slow click handler; it opens the keyboard like a tap.
func (w *Window) TextInputGesture() {
	w.mu.Lock()
	w.lastGest = time.Now()
	w.mu.Unlock()
}

// loginField is a sign-in field described to the shell.
type loginField struct {
	seq uint32 // LoginHint.Seq
	doc uint64 // TextInputState.Doc
}

// loginText types text into the sign-in field it was meant for, or the
// field of the same document that has the focus by now. The system's
// password picker can stay open for long: the text is dropped when the
// shell was told about another page or a field of the browser meanwhile
// (the engine checks its own, newer state again).
func (w *Window) loginText(seq uint32, t imeText) []ptypes.Event {
	w.tiMu.Lock()
	ok := seq != 0 && (seq == w.login.Seq || w.tiDoc != 0 && slices.Contains(w.fields[:], loginField{seq, w.tiDoc}))
	w.tiMu.Unlock()
	if !ok {
		return w.ime.reset()
	}
	evs := w.ime.commit(t)
	for i, ev := range evs {
		if k, ok := ev.(ptypes.KeyEvent); ok {
			k.Login = seq
			evs[i] = k
		}
	}
	return evs
}

// describedText returns the text at UTF-16 offsets start..end of the
// editable as last described to the shell (setComposingRegion); false
// when that description has no such text.
func (w *Window) describedText(start, end int) (string, bool) {
	w.mu.Lock()
	s, has := w.edState, w.edText
	w.mu.Unlock()
	if start > end {
		start, end = end, start
	}
	if !has || s.Kind == ptypes.TextInputNone || s.TextStart < 0 || start < s.TextStart {
		return "", false
	}
	u := utf16.Encode([]rune(s.Text))
	a, b := start-s.TextStart, end-s.TextStart
	if a < 0 || b < a || b > len(u) {
		return "", false
	}
	return string(utf16.Decode(u[a:b])), true
}

func (w *Window) keyboardWantedLocked() bool {
	recent := func(t time.Time) bool { return !t.IsZero() && time.Since(t) < tapShowWindow }
	return recent(w.lastTap) || recent(w.lastGest)
}

// TEXT_INPUT flags.
const (
	tiShow       = 1 // show the keyboard (focus just arrived)
	tiMultiline  = 2
	tiNoLearning = 4
	tiHasText    = 8  // the text and selection fields are meaningful
	tiSigned     = 16 // the field takes a minus sign (iOS: its decimal pad has none)
)

func (w *Window) sendTextInput(s ptypes.TextInputState, show, hasText bool) {
	var flags uint32
	if hasText {
		flags |= tiHasText
	}
	if show {
		flags |= tiShow
	}
	if s.Multiline {
		flags |= tiMultiline
	}
	if s.NoLearning {
		flags |= tiNoLearning
	}
	if s.Signed {
		flags |= tiSigned
	}
	text := clipUTF8(s.Text, ptypes.MaxTextInputText)
	b := new(enc).u32(uint32(s.Kind)).u32(uint32(s.Action)).u32(flags).
		i32(s.Rect.Min.X).i32(s.Rect.Min.Y).i32(s.Rect.Max.X).i32(s.Rect.Max.Y).
		i32(s.SelStart).i32(s.SelEnd).i32(s.CompStart).i32(s.CompEnd).i32(s.TextStart).str(text).b
	// one change is often described twice (the ui's state, then the caret
	// rect): an identical repeat without show is dropped
	w.tiMu.Lock()
	w.tiDoc = s.Doc
	hint := w.inProcess && s.Login != w.login
	if hint { // before TEXT_INPUT: the shell reads both when it (re)loads the keyboard
		w.login = s.Login
		if s.Login.Seq != 0 {
			w.fields[w.nfields] = loginField{s.Login.Seq, s.Doc}
			w.nfields = (w.nfields + 1) % len(w.fields)
		}
		w.c.send(gLoginHint, new(enc).u32(uint32(s.Login.Field)).bool(s.Login.Pair).u32(s.Login.Seq).str(clipUTF8(s.Login.Origin, 1024)).b)
	}
	same := !show && !hint && bytes.Equal(b, w.tiLast)
	w.tiLast = b
	if !same { // under tiMu: nothing may come between LOGIN_HINT and its TEXT_INPUT
		w.c.send(gTextInput, b)
	}
	w.tiMu.Unlock()
}

// Clipboard.

func (w *Window) ReadClipboard() (string, error) {
	r, fds, err := w.c.request(reqClipboard, 0, nil, 3*time.Second)
	closeFDs(fds)
	if err != nil {
		return "", err
	}
	if err := replyErr(r); err != nil || len(r.items) == 0 {
		return "", err
	}
	return strings.ToValidUTF8(r.items[0], "\uFFFD"), nil
}

func (w *Window) WriteClipboard(s string) error {
	if !w.c.send(gClipSet, new(enc).str(s).b) {
		return errClosed
	}
	return nil
}

// Interface checks.
var (
	_ ptypes.Window            = (*Window)(nil)
	_ ptypes.Scaler            = (*Window)(nil)
	_ ptypes.ScreenInfoer      = (*Window)(nil)
	_ ptypes.ColorSchemer      = (*Window)(nil)
	_ ptypes.Fullscreener      = (*Window)(nil)
	_ ptypes.Clipboard         = (*Window)(nil)
	_ ptypes.TextInput         = (*Window)(nil)
	_ ptypes.TextInputStater   = (*Window)(nil)
	_ ptypes.TextInputGesturer = (*Window)(nil)
	_ ptypes.PageTextInput     = (*Window)(nil)
	_ ptypes.TouchEventer      = (*Window)(nil)
	_ ptypes.Backgrounder      = (*Window)(nil)
	_ ptypes.FileDialoger      = (*Window)(nil)
	_ ptypes.WindowSecurer     = (*Window)(nil)
)

// Debug dumps (DEBUG): requested through `adb shell dumpsys activity
// org.ombrine.browser/.MainActivity ombrine-heap|ombrine-mem|ombrine-cpu`, which only
// holders of the DUMP permission (adb, the system) can run. They carry
// allocation sites and counters, never page content.
const (
	debugHeap = 1 // heap profile, pprof binary (after a GC)
	debugMem  = 2 // runtime.MemStats and process counters, text
	debugCPU  = 3 // CPU profile over debugCPUTime, pprof binary
)

// debugCPUTime is the CPU profile's length: the activity manager gives
// Activity.dump 5 s (TransferPipe's default timeout).
const debugCPUTime = 4 * time.Second

func (w *Window) debug(p []byte, fd int) {
	kind, ok := parseU32(p)
	f, err := fileFD(fd, "debug")
	if err != nil {
		return
	}
	if !ok {
		f.Close()
		return
	}
	go func() {
		defer f.Close()
		f.SetWriteDeadline(time.Now().Add(30 * time.Second))
		switch kind {
		case debugHeap:
			runtime.GC()
			pprof.Lookup("heap").WriteTo(f, 0)
		case debugMem:
			runtime.GC()
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			fmt.Fprintf(f, "HeapAlloc %d\nHeapInuse %d\nHeapIdle %d\nHeapReleased %d\nHeapSys %d\nStackSys %d\nMSpanSys %d\nGCSys %d\nOtherSys %d\nSys %d\nNumGC %d\nGoroutines %d\nGOMEMLIMIT %d\n",
				ms.HeapAlloc, ms.HeapInuse, ms.HeapIdle, ms.HeapReleased, ms.HeapSys, ms.StackSys, ms.MSpanSys, ms.GCSys, ms.OtherSys, ms.Sys, ms.NumGC, runtime.NumGoroutine(), debug.SetMemoryLimit(-1))
			if b, err := os.ReadFile("/proc/self/status"); err == nil {
				f.Write(b)
			}
		case debugCPU:
			// fails at once if a profile is already running
			if pprof.StartCPUProfile(f) == nil {
				time.Sleep(debugCPUTime)
				pprof.StopCPUProfile()
			}
		}
	}()
}
