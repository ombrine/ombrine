// Package host is the browser's side of a tab process
// (docs/tab-isolation.md): it starts the sandboxed tab, answers its
// network requests through tabproc/broker and copies its frames out of
// the shared memory. Everything the tab sends is untrusted: a protocol
// violation kills the tab.
package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"browser/contentblock"
	"browser/engine"
	"browser/internal/audible"
	"browser/internal/ddgsearch"
	"browser/internal/widgetid"
	"browser/netload"
	"browser/platform"
	"browser/platform/helper"
	"browser/platform/location"
	"browser/platform/sandbox"
	"browser/profile"
	"browser/tabproc"
	"browser/tabproc/broker"
	"browser/tabproc/frames"
	"browser/tabproc/proto"
	"browser/tabproc/wire"
)

// Options describe a tab.
type Options struct {
	SessionStorage *SessionStorage // retained across process replacement
	// InitialURL selects immutable hardware authority at process creation.
	InitialURL string
	// StrictHardware forces opaque response replacements into a strict process.
	StrictHardware bool
	// OnPolicyNavigation runs on a bounded fetch worker when a replacement is needed.
	OnPolicyNavigation func(string, *Opener, bool)
	UserAgent          string

	Spell engine.SpellChecker
	// OnAccessibilityFocus moves browser focus to content after an AT action.
	// Like engine.Config callbacks, it must queue UI work without blocking.
	OnAccessibilityFocus func()
	// OnPrint opens the browser print preview for window.print().
	OnPrint func()
	// OnFavicon receives the tab's decoded favicon for its current
	// top-level document, with that document's URL from the broker's
	// record (never the tab's claim; "" when img is nil, which clears
	// the icon). It must queue UI work without blocking, like
	// engine.Config callbacks.
	OnFavicon func(docURL string, img image.Image)
	// OnSessionHistory receives the tab's pushed session history (filtered
	// to web entries of origins the tab committed); it must queue UI work
	// without blocking.
	OnSessionHistory func(entries []proto.RestoreEntry, current int)
	Credentials      engine.Config // browser-only vault and prompt callbacks

	// SearchEndpoint overrides about:search's endpoint (tests; ""
	// for DuckDuckGo's, internal/ddgsearch).
	SearchEndpoint   string
	W, H             int     // viewport in device pixels
	DPR              float64 // 0: 1
	SiteJSTier       func(*url.URL) (profile.JSTier, bool)
	OnPrivacyState   func(proto.PrivacyState)
	OnContentBlocked func(int)
	OnReloadNotice   func(engine.ReloadNotice)
	Scripting        bool
	Profile          *profile.Profile // web storage authority; never sent to the child
	WidgetProfile    *profile.Profile // profile that owns the app storage
	Widget           widgetid.ID      // dedicate this process to this installation
	// MaxTouchPoints > 0: the window is a touch screen (engine.Config).
	MaxTouchPoints int
	// MobileViewport, PhoneUI: engine.Config's.
	MobileViewport, PhoneUI bool
	// Loader performs the tab's requests (with the profile's cookies,
	// cache and policies); it must not be a remote loader.
	Loader *netload.Loader
	// OnFrame receives each new frame: img is the browser's own copy,
	// valid until the next call; dirty is what changed. Calls never
	// overlap, and must return quickly: the tab's other messages wait.
	OnFrame func(img *image.RGBA, dirty image.Rectangle)
	// OnState receives the tab's title, URL and loading state (claims
	// of the tab; the broker's records are the authority).
	OnState func(proto.State)
	// OnFind receives find-in-page progress (as OnState).
	OnFind func(proto.FindResult)
	// OnDialog shows a page's dialog (alert, confirm, prompt,
	// beforeunload) and returns the user's answer, or returns at once when
	// closed closes. It runs on its own goroutine, one dialog at a time;
	// d.Origin names a document of the tab (pageui.go).
	OnDialog func(d proto.Dialog, closed <-chan struct{}) proto.DialogResult
	// OnOpenTab opens a new tab the page asked for: only right after a
	// user click or key press in the tab, one per activation. Start the
	// new tab with Tab.NavigateFrom(r.URL, r.From, r.ReferrerPolicy).
	OnOpenTab func(r OpenTab)
	// OnDownload starts a download the page asked for (the browser
	// fetches it; its limiter decides with r.Activation).
	OnDownload func(r Download)
	// OnCommit is called after the browser records a new top-level
	// document of the tab (Tab.URL changed), whatever the tab reports.
	OnCommit func()
	// UpgradeHTTP is HTTPS-Only mode for the tab's top-level navigations
	// (netload.Request.UpgradeHTTP, from the profile), nil when off.
	UpgradeHTTP func(*url.URL) bool
	// AllowInsecureHTTP remembers that the user continued to the site of
	// u over http, from HTTPS-Only's interstitial (interstitial.go checks
	// the request first).
	AllowInsecureHTTP func(u *url.URL)
	// Display: the display and accessibility preferences the tab starts
	// with (SetDisplay changes them).
	Display proto.Display
	// OnTextInputState and OnCaretRect: the focused editable for the
	// browser's input method (textinput.go).
	OnTextInputState func(TextInputReport)
	OnCaretRect      func(r image.Rectangle, ok bool)
	// OnSelectSheet and OnPickerSheet show a touch form sheet, at most
	// one per user input in the tab (sheet.go); answer with
	// SelectSheetDone or PickerSheetDone.
	OnSelectSheet func(*Tab, proto.SelectSheet)
	OnPickerSheet func(*Tab, proto.PickerSheet)
	// OnChooseFiles shows the browser's file chooser and returns the
	// files the user chose (none: cancelled); it may block. nil: file
	// inputs cannot be filled (filechooser.go).
	OnChooseFiles func(ChooseFilesRequest) []ChosenFile
	// ConfirmProceed asks the user, in the browser's own prompt, to go
	// past an interstitial (HTTPS-Only, a block page, a threat warning);
	// it may block until answered. nil: never (interstitial.go).
	ConfirmProceed func(ProceedPrompt) bool
	// OnAuth asks the user for HTTP authentication credentials for a
	// request of the tab (netload.AuthPrompter; it should rate-limit per
	// tab). The credentials never reach the tab process.
	OnAuth netload.AuthPrompter
	// OnExit is called once when the tab process has ended, unless
	// Close ended it: the browser shows a crash page and offers a
	// reload (Exit.URL). Close waits for it, so it must not call Close.
	OnExit func(Exit)
	// Clipboard is the system clipboard the tab's page may use (nil:
	// none): writes within activationWindow of the user's input, reads
	// right after a paste shortcut or when ClipboardRead allows
	// (clipboard.go).
	Clipboard platform.Clipboard
	// ClipboardRead reports whether the committed site may read the
	// clipboard without a paste shortcut (the profile's clipboard-read
	// decision, while the tab is shown).
	ClipboardRead func() bool
	// OnPermission prompts for a permission of the committed top-level
	// origin (q.Origin, from the browser's records) and returns the
	// user's answer, storing a decision in the profile; it returns at
	// once (a refusal) when cancel closes. It runs on its own goroutine,
	// one prompt at a time, only after the user's input (perm.go).
	OnPermission func(q proto.PermRequest, cancel <-chan struct{}) proto.PermResult
	// PermState returns the profile's decisions for a top-level origin,
	// sent to the tab on each commit.
	PermState func(origin string) proto.PermState
	// OnNotify shows a notification of the committed top-level origin if
	// the profile allows it (else events(proto.NotifyFailed)); events
	// reports what happens to it, from any goroutine. OnNotifyClose
	// closes one (perm.go).
	OnNotify      func(n Notification, events func(ev uint8))
	OnNotifyClose func(id uint64)
	// Capture opens cameras, microphones and screens for the page
	// (capture.go): CaptureDecision is the profile's camera and
	// microphone decisions for an origin (proto.Decision*);
	// OnCapturePrompt shows the browser's prompt (cancel closed: dropped)
	// and stores a remembered choice; OnCaptureState reports the devices
	// open, for the indicators.
	Capture         platform.CaptureBackend
	CaptureDecision func(origin string) (camera, microphone uint8)
	OnCapturePrompt func(p CapturePrompt, cancel <-chan struct{}) CaptureChoice
	OnCaptureState  func(CaptureLive)
	// OnPointerLock locks (true) or unlocks the pointer for the tab's
	// page, as engine.Config.OnPointerLock; Tab.SetPointerLockState
	// answers.
	OnPointerLock func(on bool, origin string)
	// OnFullscreen enters (true) or leaves window fullscreen for the
	// tab's page, as engine.Config.OnFullscreen;
	// Tab.SetFullscreenState answers.
	OnFullscreen func(on bool, origin string)
	// OnMediaSession reports the tab's media session for the OS media
	// controls (mediasession.go; any goroutine, at most every 100 ms).
	OnMediaSession func(MediaSession)
	// OpenAudio opens an output stream for the tab's sound (default:
	// platform.OpenAudioOrSilent).
	OpenAudio func(platform.AudioConfig) (platform.AudioStream, error)
	// OnAudible reports (any goroutine, in order) when the tab's sound
	// starts or stops, as engine.Config.OnAudible: the browser watches
	// what it plays itself, muted or not, whatever the tab claims; the
	// last report after the tab ended says not audible (audio.go).
	OnAudible func(audible bool)
	// AutoplayMode returns the Autoplay setting (proto.Autoplay*) for a
	// top-level document at topURL: sent to the tab, and the browser's
	// own gate on the tab's sound (autoplay.go). nil: no gate.
	AutoplayMode func(topURL string) uint8
	// Mute, if set, is the tab's mute (Tab.SetAudioMuted sets it): a
	// flag the caller keeps for the tab's processes, in effect from the
	// process's first sound.
	Mute *atomic.Bool
	// OnContextMenu shows the page's context menu (menu.go): only after
	// the user asked for one, with the page and frame addresses checked
	// against the browser's own records.
	OnContextMenu func(proto.ContextMenu, Opener)
	// OnTouchSelection reports the touch selection's extent, after a
	// long press.
	OnTouchSelection func(proto.TouchSelection)
	// Location provides positions for the committed site while it is
	// allowed: LocationDecision is the profile's decision for an origin
	// (proto.Decision*; precise for an allow), else the user allowed it
	// for this document. Coarsen makes an approximate position
	// (location.go).
	Location         location.Provider
	LocationDecision func(origin string) (d uint8, precise bool)
	Coarsen          func(origin string, f location.Fix) (location.Fix, bool)
	// ProcessNames names the tab process after the site of its
	// committed page (Linux: top, ps; off by default, as any local
	// user can read process names).
	ProcessNames bool
	Shm          int64 // 0: tabproc.DefaultShm
	Require      sandbox.Level
	// ExactLevel starts the process at exactly Require (the reduced
	// sandbox after the system refused the full one).
	ExactLevel bool
	Stderr     *os.File
	Test       *helper.TestOptions // tests only
	// Bench starts a benchmark tab (cmd/perfbench only, never the
	// browser): Tab.BenchEval runs scripts in it (bench.go).
	Bench bool
	// Sandbox: a sandboxed popup's inherited sandboxing flags. The tab's
	// engine applies them, and the broker records the tab's documents
	// as the flags say (opaque without allow-same-origin; no downloads
	// or modal dialogs unless allowed).
	Sandbox engine.Sandbox
	// TestSeccompOnly (tests only, Linux): the Android sandbox.
	TestSeccompOnly bool
}

// Tab is a running tab process.
type Tab struct {
	domSession   uint64
	rtc          rtcService
	translation  translationWatch
	blobs        blobState
	miscBusy     sync.Mutex
	miscGen      uint64
	caps         sandbox.Cap
	noHardware   bool // reduced Linux sandbox: no GPU or hardware video (gpumedia.go)
	policySwap   atomic.Bool
	hardwareBusy atomic.Bool
	hardwareMu   sync.Mutex
	hardwareAt   time.Time
	hardwareN    int
	features     featureState
	desktop      atomic.Bool
	ax           accessibilityState
	unloadActive atomic.Bool
	life         lifecycle

	webStorage webStorageState
	histMu     sync.Mutex
	hist       historyState // history.go
	ws         webSockets
	storage    widgetStorageState
	o          Options
	proc       *tabproc.Proc
	mux        *wire.Mux
	net        *broker.Net

	frameMu  sync.Mutex
	consumer *frames.Consumer
	layout   frames.Layout
	epoch    uint32
	nextGen  uint64
	waiting  map[uint64]frameNote // announces ahead of nextGen (at most 2)
	img      *image.RGBA

	stateMu  sync.Mutex
	stateSeq uint64
	closed   bool // no OnState after Close

	closeOnce     sync.Once
	err           error
	reason        ExitReason
	errMu         sync.Mutex
	exit          Exit       // set before exitDone closes
	resizeMu      sync.Mutex // Resize
	pickRequests  chan pickRequest
	privacyCancel func()
	privacyBusy   atomic.Bool
	// mux worker only (privacy.go)
	rulesTokens  float64
	rulesAt      time.Time
	reloadLast   engine.ReloadNotice
	reloadAt     time.Time
	privacyMu    sync.Mutex
	privacyAt    time.Time
	privacyValue proto.PrivacyState
	fetches      chan struct{} // fetches running: at most maxFetches
	exitDone     chan struct{} // closed once the exit is known and OnExit returned

	act         activation // pageui.go
	credentials credentialState
	sheet       sheetState  // sheet.go
	text        textState   // textinput.go
	clip        clipState   // clipboard.go
	perm        permState   // perm.go
	capt        captState   // capture.go
	pl          pointerLock // pointerlock.go
	// proceeding: a ProceedPrompt is open (interstitial.go)
	proceeding atomic.Bool
	// choosing: a file chooser is open (filechooser.go)
	choosing atomic.Bool
	// request bodies sent ahead (upload.go)
	upMu sync.Mutex
	up   uploads
	// permSeq numbers the PermStates sent (under stateMu).
	permSeq uint64
	fs      pointerLock     // fullscreen (pointerlock.go)
	touch   touchState      // touch.go
	menu    menuState       // menu.go
	search  searchState     // search.go
	media   mediaState      // mediasession.go
	audio   audioOutState   // audio.go
	audible audible.Monitor // audio.go: sound and the tab mute
	// autoplay: the browser's autoplay gate (autoplay.go)
	autoplay autoplayGate
	// hidden: SetVisible(false) (no positions, no paste)
	hidden atomic.Bool
}

type frameNote struct{ a frames.Announce }

// Start launches a tab process and starts its page.
func Start(o Options) (*Tab, error) {
	if o.Loader == nil || o.Loader.Remote != nil {
		return nil, errors.New("host: need a local loader")
	}
	network := broker.NewNet(nil, o.Loader)
	var info netload.WidgetInfo
	if o.Widget != "" {
		var err error
		network, info, err = broker.NewWidgetNet(o.Loader, o.Widget)
		if err != nil {
			return nil, err
		}
		o.OnAuth = nil
		o.Credentials = engine.Config{}
		o.OnOpenTab = nil
		o.OnDownload = nil
		o.Clipboard = nil
		o.OnPermission = nil
		o.Capture = nil
		o.Location = nil
	}
	if o.DPR == 0 {
		o.DPR = 1
	}
	if len(o.Sandbox.Allow) > proto.MaxSandboxAllow {
		// never cut (a cut token could become a valid one): the
		// strictest, every allow-* dropped
		o.Sandbox.Allow = ""
	}
	if o.Shm == 0 {
		o.Shm = tabproc.DefaultShm
	}
	req := o.Require
	if req == sandbox.None {
		req = testRequire
	}
	caps := HardwareCaps(o.Profile, o.InitialURL)
	noHardware := reducedNoHardware(req)
	if o.StrictHardware || noHardware {
		caps = 0
	}
	proc := takeSpare(req, o.ExactLevel, caps, o.Shm, &o) // spare.go
	stderr := o.Stderr
	if stderr == nil && proc == nil {
		w, err := stderrPipe() // pageui.go: not the browser's terminal
		if err != nil {
			return nil, err
		}
		defer w.Close() // the tab has its copy
		stderr = w
	}
	if proc == nil {
		var err error
		proc, err = tabproc.Spawn(tabproc.SpawnOptions{Caps: caps, ShmSize: o.Shm, Require: req, Exact: o.ExactLevel, Stderr: stderr, Test: o.Test, TestSeccompOnly: o.TestSeccompOnly})
		if err != nil {
			return nil, err
		}
	}
	network.RetainDownloads = true
	t := &Tab{domSession: domSessions.Add(1), caps: caps, noHardware: noHardware, o: o, proc: proc, net: network, waiting: map[uint64]frameNote{}, exitDone: make(chan struct{}), fetches: make(chan struct{}, maxFetches)}
	if o.Mute != nil {
		t.audible.ShareMute(o.Mute)
	}
	t.storage.invalidated = info.Invalidated
	t.clip.busy = make(chan struct{}, 1)
	t.clip.reading = make(chan struct{}, 1)
	t.perm.streams = make(chan struct{}, maxLocationStreams)
	t.capt.streams = make(chan struct{}, maxCaptureSessions)
	// HTTP authentication is answered in the browser: the challenge, the
	// prompt and the credentials stay here (netload decides which
	// requests may ask; the broker ends a prompt with its document).
	t.net.SiteJSTier = func(u *url.URL) profile.JSTier {
		if !o.Scripting {
			return profile.JSBlocked
		}
		if o.SiteJSTier != nil {
			if tier, ok := o.SiteJSTier(u); ok {
				return tier
			}
		}
		if o.Profile != nil {
			return o.Profile.Prefs().For(u).JSTier
		}
		return profile.JSAllowed
	}
	t.net.Auth = o.OnAuth
	t.net.UpgradeHTTP = o.UpgradeHTTP
	t.net.OnCommit = func() {
		t.features.mu.Lock()
		t.features.pdf = nil
		t.features.localSaveAt = time.Time{}
		t.features.paths = nil
		t.features.dropUsed = true
		t.features.mu.Unlock()
		t.life.mu.Lock()
		t.life.navAsked = time.Time{}
		t.life.closeAsked = time.Time{}
		t.life.closePrompt = false
		t.life.mu.Unlock()
		t.unloadActive.Store(false)
		t.stateMu.Lock()
		defer t.stateMu.Unlock()
		if t.closed {
			return
		}
		t.autoplayCommitted() // autoplay.go: before the permission state goes
		t.mediaCommitted()    // mediasession.go
		t.permCommitted()     // perm.go
		if o.ProcessNames {
			// Under stateMu: of two commits racing here, the newest
			// record is the name sent last.
			if top, ok := t.net.Docs.Top(); ok {
				t.mux.Notify(proto.KProcName, []byte(procName(top.URL)))
			}
		}
		if o.OnCommit != nil {
			o.OnCommit()
		}
	}
	t.net.OnHistoryCommit = t.recordHistoryCommit
	t.net.Popup = broker.ParsePopupSandbox(o.Sandbox.On, o.Sandbox.Allow)
	t.net.AcceptNavigation = t.AcceptHardwareNavigation
	t.net.AcceptFrame = t.AcceptHardwareFrame
	network.BlobFetch = t.fetchBlob
	go t.watchBlobs()
	// One worker keeps the tab's messages in order; no handler blocks
	// (fetches run on their own goroutines, bounded by MaxStreams).
	t.mux = wire.NewMux(wire.NewMsgConn(proc.Conn), t.handle, wire.MuxOptions{Workers: 1, Queue: 1024, MaxStreams: 512})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				t.Lifecycle()
			case <-t.mux.Done():
				return
			}
		}
	}()
	go func() {
		select {
		case <-t.mux.Done():
			t.failAs(ExitCrashed, errors.New("host: tab connection closed"))
		case <-proc.Done():
			t.failAs(ExitCrashed, errors.New("host: tab process exited"))
		}
		t.dropTouches()     // touch.go: no answer will come
		t.closeAudioOut()   // audio.go
		t.dropLongPresses() // menu.go
		t.endMenus()
		<-proc.Done()
		t.closeNotifications() // perm.go
		e := Exit{Code: -1}
		if ps := proc.ExitState(); ps != nil {
			e.Code, e.Status = ps.ExitCode(), ps.String()
		}
		if top, ok := t.net.Docs.Top(); ok {
			e.URL = top.URL.String()
		}
		t.errMu.Lock()
		e.Reason, e.Err = t.reason, t.err
		t.exit = e
		t.errMu.Unlock()
		t.endPointerLock(true) // the ended tab's lock and fullscreen, for good (pointerlock.go)
		t.endFullscreen(true)
		t.stopAccessibility() // clear before a replacement process can bind the mirror
		if e.Reason != ExitClosed && o.OnExit != nil {
			o.OnExit(e)
		}
		close(t.exitDone)
	}()
	l, err := frames.Plan(int64(len(proc.Shm)), o.W, o.H)
	if err != nil {
		t.Close()
		return nil, fmt.Errorf("host: frame layout: %w", err)
	}
	t.setLayout(l, 0)
	ctx, cancel := context.WithTimeout(context.Background(), readyTimeout)
	defer cancel()
	if info.Invalidated != nil {
		go func() {
			select {
			case <-info.Invalidated:
				t.failAs(ExitClosed, broker.ErrDenied)
			case <-proc.Done():
			}
		}()
	}
	fixedUA := o.UserAgent
	if fixedUA == "" && o.Loader != nil {
		fixedUA = o.Loader.UserAgent
	}
	in := proto.Init{UserAgent: fixedUA, Widget: string(o.Widget), Online: info.Online, Servers: strings.Join(info.Servers, "\n"), W: o.W, H: o.H, DPR: o.DPR, Scripting: o.Scripting, Layout: l, Zone: zoneName(), MaxTouchPoints: o.MaxTouchPoints,
		MobileViewport: o.MobileViewport, PhoneUI: o.PhoneUI, Display: o.Display,
		Sheets: o.OnSelectSheet != nil || o.OnPickerSheet != nil, Bench: o.Bench,
		Sandbox: o.Sandbox.On, SandboxAllow: o.Sandbox.Allow}
	if _, err := t.mux.Call(ctx, proto.KInit, in.Encode()); err != nil {
		t.Close()
		return nil, fmt.Errorf("host: start page: %w", err)
	}
	t.pickRequests = make(chan pickRequest, 64)
	go t.pickWorker()
	if svc, ok := o.Loader.Blocker.(*contentblock.Service); ok {
		wp := weak.Make(t)
		t.privacyCancel = svc.OnEngineChange(func() bool {
			t := wp.Value()
			if t == nil {
				return false
			}
			return t.mux.Notify(proto.KRefreshPrivacy, nil) == nil
		})
	}
	return t, nil
}

const readyTimeout = 10e9 // 10 s

func (t *Tab) setLayout(l frames.Layout, epoch uint32) {
	t.frameMu.Lock()
	t.layout, t.epoch = l, epoch
	t.consumer = frames.NewConsumer(t.proc.Shm, l)
	t.nextGen = 1
	clear(t.waiting)
	t.img = image.NewRGBA(image.Rect(0, 0, l.W, l.H))
	t.frameMu.Unlock()
}

// fail kills a tab that broke the protocol.
func (t *Tab) fail(err error) { t.failAs(ExitViolation, err) }

// failAs records why the tab ended (the first reason counts) and kills
// it.
func (t *Tab) failAs(reason ExitReason, err error) {
	t.errMu.Lock()
	if t.err == nil {
		t.err, t.reason = err, reason
	}
	t.errMu.Unlock()
	t.proc.Kill()
}

// Exit is how the tab ended; Reason is ExitRunning until the exit is
// known (after Done is closed, before OnExit is called).
func (t *Tab) Exit() Exit {
	t.errMu.Lock()
	defer t.errMu.Unlock()
	return t.exit // the zero Exit (ExitRunning) until it is known
}

// URL is the tab's current top-level document as the browser committed
// it ("" if none).
func (t *Tab) URL() string {
	if top, ok := t.net.Docs.Top(); ok {
		return top.URL.String()
	}
	return ""
}

// procName is the name a tab process shows for its committed page: the
// host without "www.", else "local page"; printable ASCII within
// proto.MaxProcName.
func procName(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	if strings.Count(h, ".") >= 2 {
		h = strings.TrimPrefix(h, "www.") // not from www.com
	}
	b := make([]byte, 0, len(h))
	for i := 0; i < len(h) && len(b) < proto.MaxProcName; i++ {
		c := h[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == ':' {
			b = append(b, c)
		} else {
			b = append(b, '?') // not a host as netload sends them (punycode)
		}
	}
	if len(b) == 0 {
		return "local page"
	}
	return string(b)
}

// Committed is the top-level document the browser recorded: its URL,
// and whether it is opaque (a sandboxed, source or local document: its
// URL is no origin it may speak for).
func (t *Tab) Committed() (u string, opaque bool) {
	if top, ok := t.net.Docs.Top(); ok {
		return top.URL.String(), top.Origin == ""
	}
	return "", false
}

// Err is why the tab ended, nil while it runs.
func (t *Tab) Err() error {
	t.errMu.Lock()
	defer t.errMu.Unlock()
	return t.err
}

// Done is closed when the tab process has exited.
func (t *Tab) Done() <-chan struct{} { return t.proc.Done() }

// WidgetInvalidated closes when this app process's revision expires.
func (t *Tab) WidgetInvalidated() <-chan struct{} { return t.storage.invalidated }

// Kill ends the tab process (a hung or misbehaving tab); Close still
// releases it.
func (t *Tab) Kill() { t.failAs(ExitKilled, errors.New("host: killed")) }

// Pid is the tab process's ID.
func (t *Tab) Pid() int { return t.proc.Pid }

// Strength is the sandbox the tab process runs in (full or reduced).
func (t *Tab) Strength() sandbox.Strength { return t.proc.Strength() }

// Close ends the tab and releases its memory. It waits for a callback
// in progress, and no callback runs after it returns, so it must not be
// called from OnFrame or OnState.
func (t *Tab) Close() {
	t.closeOnce.Do(func() {
		if t.privacyCancel != nil {
			t.privacyCancel()
		}
		if d, ok := t.net.Docs.Top(); ok && d.BlockPage != nil {
			d.BlockPage.Close()
		}
		t.life.mu.Lock()
		t.life.downloadClosing = true
		t.life.mu.Unlock()
		t.failAs(ExitClosed, errors.New("host: closed"))
		t.mux.Close()
		t.stopAccessibility()
		<-t.proc.Done()
		<-t.exitDone
		t.life.callbacks.Wait()
		// Callbacks may still be running on the mux worker: the locks
		// wait for them, and the flag stops later ones (and any reading
		// of the mapping once it is gone).
		t.frameMu.Lock()
		t.consumer = nil // frame() stops on it
		t.frameMu.Unlock()
		t.stateMu.Lock()
		t.closed = true
		t.stateMu.Unlock()
		t.proc.Close()
	})
}

// Navigate loads u in the tab as a browser-initiated navigation (the
// address bar): it gets the broker's one-use token for exactly that URL.
// testRequire is the sandbox level a tab gets when Options.Require is
// None: Full (the zero value), but Reduced in the Android tests
// (host_android_test.go), as ui gives it there, so the tab-process tests
// run on Android instead of skipping.
var testRequire sandbox.Level

func (t *Tab) Navigate(u string) error {
	t.authorizeUnload()
	var search bool
	pu, err := url.Parse(u)
	if err != nil {
		return err
	}
	if t.o.Widget != "" {
		if pu.Scheme != widgetid.Scheme || pu.Host != string(t.o.Widget) {
			return broker.ErrDenied
		}
		pu, err = netload.ParseURL(u)
		if err != nil {
			return err
		}
		tok := t.net.IssueNavToken(pu)
		if tok == 0 {
			return broker.ErrDenied
		}
		return t.mux.Notify(proto.KNavigate, proto.Navigate{URL: pu.String(), Token: tok}.Encode())
	}
	if strings.EqualFold(pu.Scheme, "view-source") {
		return t.viewSource(u[len("view-source:"):])
	}
	if strings.EqualFold(pu.Scheme, "about") {
		// about:blank in any spelling (about:BLANK, about://blank).
		name := pu.Opaque
		if name == "" {
			name = pu.Host
		}
		switch strings.ToLower(strings.TrimLeft(name, "/")) {
		case "blank":
			u, pu.Scheme = "about:blank", "about"
		case "srcdoc":
			u, pu.Scheme = "about:srcdoc", "about"
		case "search":
			// The tab builds the page, the browser makes the request
			// (search.go): granted to the document committed below.
			if q, off := ddgsearch.Query(pu); q != "" {
				v := url.Values{"q": {q}}
				if off != "" {
					v.Set("s", off)
				}
				u = "about:search?" + v.Encode()
			} else {
				u = "about:search"
			}
			search = true
			pu.Scheme = "about"
		default:
			return broker.ErrDenied
		}
	}
	if pu.Scheme != "http" && pu.Scheme != "https" && pu.Scheme != "data" && pu.Scheme != "about" && pu.Scheme != "blob" {
		return broker.ErrDenied
	}
	if pu.Scheme == "data" || pu.Scheme == "about" {
		// A document the tab makes itself: opaque, with an opaque
		// record its requests go with (not the previous page's).
		id, err := t.net.CommitLocal()
		if err != nil {
			return err
		}
		g := id
		if !search {
			g = 0
		}
		t.grantSearch(g) // only for about:search
		return t.mux.Notify(proto.KNavigate, proto.Navigate{URL: u, Local: uint64(id)}.Encode())
	}
	var tok uint64
	if pu.Scheme == "blob" {
		if t.net == nil {
			return broker.ErrDenied
		}
		if _, ok := t.blobLookup(u, nil); !ok {
			return broker.ErrDenied
		}
		tok = t.net.IssueNavToken(pu)
		if tok == 0 {
			return broker.ErrDenied
		}
	}
	if pu.Scheme == "http" || pu.Scheme == "https" {
		// Use the engine's URL parser for the token too (notably the
		// trailing slash of a bare origin).
		if pu.Opaque != "" || pu.Hostname() == "" || pu.User != nil {
			return broker.ErrDenied
		}
		pu, err = netload.ParseURL(u)
		if err != nil {
			return err
		}
		tok = t.net.IssueNavToken(pu)
		if tok == 0 {
			return broker.ErrDenied
		}
		u = pu.String()
	}
	return t.mux.Notify(proto.KNavigate, proto.Navigate{URL: u, Token: tok}.Encode())
}

// viewSource navigates the tab to view-source: of inner (http or https):
// the browser's navigation to inner, recorded as an opaque document.
func (t *Tab) viewSource(inner string) error {
	pu, err := url.Parse(inner)
	if err != nil || pu.Scheme != "http" && pu.Scheme != "https" || pu.Opaque != "" || pu.Hostname() == "" || pu.User != nil {
		return broker.ErrDenied
	}
	if pu, err = netload.ParseURL(inner); err != nil {
		return err
	}
	tok := t.net.IssueViewSourceToken(pu)
	if tok == 0 {
		return broker.ErrDenied
	}
	return t.mux.Notify(proto.KNavigate, proto.Navigate{URL: "view-source:" + pu.String(), Token: tok}.Encode())
}

// Command sends a browser command (back, forward, reload, stop, find,
// zoom) to the tab's page.
func (t *Tab) Command(c proto.Command) error {
	if c.Op == proto.CmdDesktopSite {
		t.desktop.Store(t.o.MobileViewport && c.N != 0)
	}
	b := proto.EncodeCommand(c)
	if _, err := proto.DecodeCommand(b); err != nil {
		return err // what the tab would refuse
	}
	switch c.Op {
	case proto.CmdBack, proto.CmdForward, proto.CmdGoTo, proto.CmdReload:
		t.authorizeUnload()
		// The grant is for the entry the user's step lands on, and
		// that entry alone (broker.GrantHistory).
		switch c.Op {
		case proto.CmdBack:
			t.net.GrantHistory(-1)
		case proto.CmdForward:
			t.net.GrantHistory(1)
		case proto.CmdGoTo:
			t.net.GrantHistory(c.N)
		default:
			t.net.GrantHistory(0)
		}
		t.searchHistory() // search.go
	}
	return t.mux.Notify(proto.KCommand, b)
}

// ReadFrame calls fn with the browser's copy of the tab's last frame
// (nothing before the first one); img is valid only during the call.
func (t *Tab) ReadFrame(fn func(img *image.RGBA, changed image.Rectangle)) {
	t.frameMu.Lock()
	defer t.frameMu.Unlock()
	if t.img != nil && t.consumer != nil {
		fn(t.img, t.img.Rect)
	}
}

// SetVisible tells the tab whether it is shown (a hidden page stops
// animating and painting).
func (t *Tab) SetVisible(v bool) error {
	t.life.mu.Lock()
	t.life.visible = v
	t.life.mu.Unlock()
	t.hidden.Store(!v)
	if !v {
		t.clipReset() // a hidden tab gets no paste (clipboard.go)
	}
	return t.mux.Notify(proto.KVisible, proto.EncodeFlag(v))
}

// Trim asks the tab to release what it can rebuild (frames, tiles,
// caches; with images, decoded images too) and return it to the system.
// For a hidden tab, or under memory pressure.
func (t *Tab) Trim(images bool) error { return t.mux.Notify(proto.KTrim, proto.EncodeFlag(images)) }

// SendInput forwards a mouse, wheel or key event; others are dropped.
func (t *Tab) SendInput(ev platform.Event) error {
	b := proto.EncodeInput(ev)
	if b == nil {
		return nil
	}
	t.noteInput(ev)     // pageui.go
	t.noteClipInput(ev) // clipboard.go
	t.noteMenuInput(ev) // menu.go
	return t.mux.Notify(proto.KInput, b)
}

// Resize changes the viewport (device pixels).
func (t *Tab) Resize(ctx context.Context, w, h int) error {
	l, err := frames.Plan(int64(len(t.proc.Shm)), w, h)
	if err != nil {
		return err
	}
	// One at a time: the tab numbers layouts by the resizes it receives,
	// in order.
	t.resizeMu.Lock()
	defer t.resizeMu.Unlock()
	t.frameMu.Lock()
	epoch := t.epoch + 1
	t.frameMu.Unlock()
	// The new layout is in use as soon as the tab has it: frames of the
	// old one still in flight carry the old epoch.
	t.setLayout(l, epoch)
	_, err = t.mux.Call(ctx, proto.KResize, proto.Resize{W: w, H: h, Layout: l}.Encode())
	return err
}

func (t *Tab) handle(m wire.Msg, r wire.Responder) {
	switch m.Kind {
	case proto.KBlobDocument:
		t.blobDocument(m, r)
	case proto.KTranslateChanged:
		t.translationChanged(m)
	case proto.KBlob:
		t.blobMessage(m, r)
	case proto.KHardwarePolicy:
		t.hardwarePolicy(m, r)
	case proto.KAccessibility:
		t.accessibility(m)
	case proto.KPrint:
		t.printRequest(m)
	case proto.KFavicon:
		t.faviconMessage(m)
	case proto.KHistory:
		t.historyMessage(m)
	case proto.KFrameGone:
		id, err := proto.DecodeFrameGone(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad frame gone: %w", err))
			return
		}
		t.net.RevokeFrame(broker.DocID(id))
	case proto.KFrame:
		epoch, a, err := proto.DecodeFrame(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad frame: %w", err))
			return
		}
		t.frame(epoch, a)
	case proto.KState:
		if !t.allowFeatureState() {
			return
		}
		st, seq, err := proto.DecodeState(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad state: %w", err))
			return
		}
		t.stateMu.Lock()
		newer := seq > t.stateSeq && !t.closed
		if newer {
			t.stateSeq = seq
			t.historyTitle(st) // history.go
			if t.o.OnState != nil {
				t.o.OnState(st)
			}
		}
		t.stateMu.Unlock()
	case proto.KAudioOutOpen:
		t.audioOutOpen(m.Payload, r) // audio.go
	case proto.KAudioOutCtl:
		if err := t.audioOutCtl(m, r); err != nil {
			t.fail(err)
			return
		}
	case proto.KAudioOutData:
		if err := t.audioOutData(m.Payload); err != nil {
			t.fail(err)
			return
		}
	case proto.KContextMenu:
		cm, err := proto.DecodeContextMenu(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad context menu: %w", err))
			return
		}
		t.contextMenu(cm) // menu.go
	case proto.KTouchSelection:
		s, err := proto.DecodeTouchSelection(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad touch selection: %w", err))
			return
		}
		t.touchSelection(s) // menu.go
	case proto.KOpaqueClient:
		o, err := proto.DecodeOpaqueClient(m.Payload)
		if err != nil || m.ID == 0 {
			t.fail(errors.New("host: bad opaque client"))
			return
		}
		id, err := t.net.OpaqueClient(broker.DocID(o.Parent), broker.DocID(o.ID), o.Sandbox, o.URL)
		if err != nil {
			r.Error(err.Error())
			return
		}
		var w wire.Writer
		w.U64(uint64(id))
		r.Reply(proto.KOpaqueClient, w.Out())
	case proto.KCookieGet, proto.KCookieSet:
		// document.cookie: scoped by the broker from its own record of
		// the document (broker/cookie.go)
		c, err := proto.DecodeDocCookie(m.Payload)
		if err != nil || m.ID == 0 || m.Kind == proto.KCookieGet && c.Line != "" {
			t.fail(errors.New("host: bad document cookie"))
			return
		}
		if m.Kind == proto.KCookieSet {
			t.net.SetDocumentCookie(broker.DocID(c.Doc), c.URL, c.Line)
			r.Reply(proto.KCookieSet, nil)
			return
		}
		r.Reply(proto.KCookieGet, proto.EncodeCookieReply(t.net.DocumentCookie(broker.DocID(c.Doc), c.URL)))
	case proto.KMediaSession:
		if err := t.mediaSessionMsg(m); err != nil { // mediasession.go
			t.fail(fmt.Errorf("host: bad media session: %w", err))
		}
	case proto.KMediaArtwork:
		if err := t.mediaArtworkMsg(m); err != nil { // mediasession.go
			t.fail(fmt.Errorf("host: bad media artwork: %w", err))
		}
	case proto.KSearch:
		if err := t.searchMsg(m, r); err != nil { // search.go
			t.fail(fmt.Errorf("host: bad search: %w", err))
		}
	case proto.KLongPressAck:
		a, err := proto.DecodeLongPressAck(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad long press answer: %w", err))
			return
		}
		t.longPressDone(a.Seq, a.Result) // menu.go
	case proto.KTouchAck:
		a, err := proto.DecodeTouchAck(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad touch answer: %w", err))
			return
		}
		t.touchAck(a) // touch.go
	case proto.KFind:
		f, err := proto.DecodeFind(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad find result: %w", err))
			return
		}
		t.stateMu.Lock()
		if !t.closed && t.o.OnFind != nil {
			t.o.OnFind(f)
		}
		t.stateMu.Unlock()
	case proto.KSavePDF:
		if len(m.Payload) == 0 && t.consumeActivation() && t.features.saveBusy.CompareAndSwap(false, true) {
			go func() { defer t.features.saveBusy.Store(false); t.savePDF(false) }()
		}
	case proto.KSpell:
		t.spellCall(m, r)
	case proto.KDropFiles:
		t.dropCall(m, r)
	case proto.KDialog:
		t.dialog(m, r)
	case proto.KOpenTab:
		t.openTab(m)
	case proto.KDownload:
		t.download(m)
	case proto.KWebStorage:
		t.webStorageCall(m, r)
	case proto.KStorageWatch:
		t.storageWatch(m, r)
	case proto.KWidgetStorage:
		t.widgetStorage(m, r)
	case proto.KProceed:
		t.proceed(m, r) // interstitial.go
	case proto.KWebSocket:
		t.webSocket(m, r)
	case proto.KWebSocketSend:
		t.webSocketSend(m, r)
	case proto.KPrivacyRules:
		t.privacyRules(m, r)
	case proto.KReloadNotice:
		var n engine.ReloadNotice
		if proto.DecodePrivacy(m.Payload, &n) == nil && len(n.Site) <= 1024 && (n.Reason == "" || n.Reason == engine.ReloadReasonJS || n.Reason == engine.ReloadReasonGPU) && t.o.OnReloadNotice != nil {
			t.reloadNotice(n) // privacy.go
		}
	case proto.KFetch:
		if m.ID == 0 {
			// A fetch is a stream call: as a notification it would escape
			// the stream limit (and have nowhere to answer).
			t.fail(errors.New("host: fetch without a call"))
			return
		}
		q, err := proto.DecodeRequest(m.Payload)
		if err != nil {
			t.fail(fmt.Errorf("host: bad request: %w", err))
			return
		}
		up := 0 // a body sent ahead stays counted in t.up.bytes until the fetch ends
		if q.Upload != 0 {
			body, ok := t.takeUpload(q.Upload) // upload.go
			if !ok {
				r.Error("no such upload")
				return
			}
			q.Body, q.Upload, up = body, 0, len(body)
		}
		s := r.Stream()
		if wire.StreamErr(s) != nil {
			t.releaseUpload(up)
			r.Error("too many requests at once") // over MaxStreams: not fetched
			return
		}
		go func() {
			defer t.releaseUpload(up)
			t.fetch(q, s, r.Canceled())
		}()
	case proto.KRTC:
		t.rtcRequest(m, r)
	case proto.KCredentials:
		t.credentialsMessage(m, r)
	case proto.KTextInput:
		t.textInput(m) // textinput.go
	case proto.KCaretRect:
		t.caretRect(m)
	case proto.KSelectSheet:
		t.selectSheet(m) // sheet.go
	case proto.KPickerSheet:
		t.pickerSheet(m)
	case proto.KChooseFiles:
		t.chooseFiles(m, r) // filechooser.go
	case proto.KUpload:
		t.upload(m, r) // upload.go
	case proto.KClipRead:
		if m.ID == 0 || len(m.Payload) != 0 {
			t.fail(errors.New("host: bad clipboard read"))
			return
		}
		t.clipRead(r)
	case proto.KPermRequest:
		if m.ID == 0 {
			t.fail(errors.New("host: permission request without a call"))
			return
		}
		t.permRequest(m, r)
	case proto.KLocation:
		t.location(m, r)
	case proto.KCaptureDevices:
		t.captureDevices(m, r)
	case proto.KPointerLock:
		t.pointerLockMsg(m)
	case proto.KFullscreen:
		t.fullscreenMsg(m)
	case proto.KCaptureBlocked:
		t.captureBlocked(m)
	case proto.KCaptureSelf:
		t.captureSelf(m)
	case proto.KCaptureWatch:
		if m.ID != 0 || len(m.Payload) != 0 {
			t.fail(errors.New("host: bad device watch"))
			return
		}
		t.watchDevices()
	case proto.KCapturePrompt:
		t.capturePrompt(m, r)
	case proto.KCameraOpen:
		t.cameraOpen(m, r)
	case proto.KDisplayOpen:
		t.displayOpen(m, r)
	case proto.KAudioOpen:
		t.audioOpen(m, r)
	case proto.KNotify:
		t.notify(m)
	case proto.KNotifyClose:
		t.notifyClose(m)
	case proto.KClipWrite:
		text, final, err := proto.DecodeClipChunk(m.Payload)
		if err != nil || m.ID == 0 {
			// A call, answered once taken: the tab sends the next part
			// then (its queue stays bounded).
			t.fail(errors.New("host: bad clipboard text"))
			return
		}
		t.clipWrite(text, final)
		r.Reply(proto.KClipWrite, nil)
	default:
		t.fail(fmt.Errorf("host: unexpected message kind %d", m.Kind))
	}
}

// frame copies an announced frame out of the shared memory, in
// generation order (notifications can be handled out of order; the tab
// has at most two frames in flight).
func (t *Tab) frame(epoch uint32, a frames.Announce) {
	t.frameMu.Lock()
	defer t.frameMu.Unlock()
	if t.consumer == nil {
		return
	}
	if epoch != t.epoch {
		if epoch > t.epoch {
			go t.fail(errors.New("host: frame of a future layout"))
		}
		return // a frame of an earlier layout: gone with it
	}
	if a.Gen < t.nextGen || a.Gen > t.nextGen+1 {
		go t.fail(errors.New("host: frame out of sequence"))
		return
	}
	t.waiting[a.Gen] = frameNote{a}
	for {
		n, ok := t.waiting[t.nextGen]
		if !ok {
			return
		}
		delete(t.waiting, t.nextGen)
		t.nextGen++
		pix, dmg, err := t.consumer.Accept(n.a)
		if err != nil {
			go t.fail(fmt.Errorf("host: bad frame: %w", err))
			return
		}
		// Copy the damage only: the rest of t.img is the previous frame,
		// which this slot's pixels may not have (the producer copies a
		// slot's pending damage only).
		stride := t.layout.Stride
		for y := dmg.Min.Y; y < dmg.Max.Y; y++ {
			off := y*stride + dmg.Min.X*4
			copy(t.img.Pix[t.img.PixOffset(dmg.Min.X, y):], pix[off:off+dmg.Dx()*4])
		}
		gen := t.consumer.Release(n.a.Slot)
		t.mux.Notify(proto.KFrameAck, proto.FrameAck{Slot: n.a.Slot, Gen: gen}.Encode())
		if t.o.OnFrame != nil && !dmg.Empty() {
			t.o.OnFrame(t.img, dmg)
		}
	}
}

// fetch performs a tab's request and streams the head and body back.
// maxFetches bounds a tab's network fetches running at once (a page
// may ask for more: they wait).
const maxFetches = 64

func (t *Tab) fetch(q broker.NetRequest, s wire.StreamWriter, canceled <-chan struct{}) {
	defer func() {
		if t.o.OnContentBlocked != nil {
			n, _, _, _ := t.ContentBlocking()
			t.o.OnContentBlocked(n)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	handed := false
	handedCh := make(chan struct{})
	defer func() {
		if !handed {
			cancel()
		}
	}()
	go func() {
		select {
		case <-handedCh:
			return
		case <-canceled:
			select {
			case <-handedCh:
				return
			default:
				cancel()
			}
		case <-t.proc.Done():
			select {
			case <-handedCh:
				return
			default:
				cancel()
			}
		case <-ctx.Done():
		}
	}()
	// Bounded per tab (the stream limit counts streams a tab keeps, not
	// fetches; each holds a connection): later ones wait their turn.
	select {
	case t.fetches <- struct{}{}:
		defer func() { <-t.fetches }()
	case <-ctx.Done():
		s.Close(ctx.Err())
		return
	}
	from, hasFrom := t.net.Docs.Get(q.Client)
	// A browser navigation (typed, history, reload) has no initiator:
	// the page it leaves neither blocks its download nor refers it.
	if !hasFrom && !(q.Client == 0 && q.NavToken != 0) {
		from, hasFrom = t.net.Docs.Top()
	}
	if t.desktop.Load() {
		ctx = netload.WithUserAgent(ctx, t.desktopUA())
	}
	resp, body, err := t.net.Do(ctx, q)
	if err == nil {
		t.credentialSubmission(q, from, hasFrom, resp)
	}
	if err == nil && (q.Dest == netload.DestDocument || q.Dest == netload.DestIframe) && broker.DownloadResponse(resp, q.Dest == netload.DestDocument) {
		handed = true
		close(handedCh)
		t.networkDownload(q, from, hasFrom, resp, body, cancel)
		// Only metadata reaches the child: it acknowledges the browser handoff.
		v := *resp
		v.Body = nil
		v.Header = resp.Header.Clone()
		v.Header.Set(proto.DownloadHandledHeader, "1")
		resp, body = &v, nil
	}
	if body != nil {
		defer body.Close()
	}
	if err != nil {
		// typed, so the tab shows the same error page or interstitial
		// as in one process (interstitial.go)
		s.Close(errors.New(proto.EncodeNetError(t.describeBlock(err))))
		return
	}
	if resp == nil {
		s.Close(errors.New("host: no response"))
		return
	}
	if q.Dest == netload.DestDocument && viewerPDFType(resp.ContentType) && !handed && t.features.pdfBusy.CompareAndSwap(false, true) {
		// Keep the budget until this response stream ends: a child holding its
		// credit cannot accumulate one retained PDF per outstanding fetch.
		defer t.features.pdfBusy.Store(false)
		resp, body, err = t.keepPDF(resp, body)
		if err != nil {
			s.Close(err)
			return
		}
	}
	// Cookies stay in the browser (its loader stored them): a tab
	// never sees Set-Cookie, HttpOnly or not, on any response (EncodeHead
	// drops them too).
	resp = withoutSecretHeaders(resp)
	head := proto.EncodeHead(resp, body == nil)
	if head == nil {
		s.Close(errors.New("host: response head too large"))
		return
	}
	// A new top-level document: its site's permission decisions follow
	// the head, so the tab has them before the document's scripts run
	// (KPermState, sent on commit too, may come later on the tab's
	// worker).
	var perms []byte
	if q.Dest == netload.DestDocument && resp.Client != 0 {
		t.stateMu.Lock()
		if top, ok := t.net.Docs.Top(); ok && uint64(top.ID) == resp.Client {
			var st proto.PermState
			if _, ok := t.topSite(); ok && t.o.PermState != nil {
				st = t.o.PermState(top.Origin)
				st.Origin = top.Origin
			}
			st.Autoplay = t.autoplayOf(top) // autoplay.go
			t.permSeq++
			st.Seq = t.permSeq
			perms = st.Encode()
		}
		t.stateMu.Unlock()
	}
	n := uint32(len(head))
	if perms != nil {
		n |= proto.HeadWithPerms
	}
	if _, err := s.Write(binary.LittleEndian.AppendUint32(nil, n)); err != nil {
		return
	}
	if _, err := s.Write(head); err != nil {
		return
	}
	if perms != nil {
		if _, err := s.Write(append(binary.LittleEndian.AppendUint32(nil, uint32(len(perms))), perms...)); err != nil {
			return
		}
	}
	if body == nil {
		if len(resp.Body) > 0 {
			if _, err := s.Write(resp.Body); err != nil {
				return
			}
		}
		s.Close(nil)
		return
	}
	for {
		b, err := body.Next()
		if len(b) > 0 {
			if _, werr := s.Write(b); werr != nil {
				return
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			s.Close(err)
			return
		}
	}
}

// withoutSecretHeaders returns resp without the headers a tab must
// never see (proto.SecretResponseHeader), leaving resp itself as it is.
func withoutSecretHeaders(resp *netload.Response) *netload.Response {
	secret := false
	for k := range resp.Header {
		secret = secret || proto.SecretResponseHeader(k)
	}
	if !secret {
		return resp
	}
	c := *resp
	c.Header = resp.Header.Clone()
	for k := range c.Header {
		if proto.SecretResponseHeader(k) {
			delete(c.Header, k)
		}
	}
	return &c
}
