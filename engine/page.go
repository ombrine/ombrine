// Package engine is the page pipeline of the browser: it loads documents
// (fetch → decode → incremental parse → scripts → style → layout → paint),
// runs the per-page event loop, implements session history, and turns
// platform input into DOM events and default actions.
//
// Threading: every Page owns one goroutine (the event loop) that runs all
// DOM, JS, style and layout work and records paint. Fetches, image decodes,
// script precompilation and band rasterization run on other goroutines and
// post their results back as tasks; a per-page compositor goroutine
// (compositor.go) composites rasterized bands and presents frames. The
// public methods of Page are goroutine-safe: they queue tasks. Callbacks in
// Config are invoked on the page's loop goroutine, except OnFrame, which
// may also come from the compositor goroutine (never overlapping).
package engine

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net/url"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/download"
	"browser/gfx/text"
	"browser/internal/csp"
	"browser/netload"
	"browser/platform"
	"browser/profile"
	"browser/profile/vault"
)

// Sandbox is a sandboxing flag set for a top-level browsing context
// (Config.Sandbox, Config.OnOpenSandboxedTab).
type Sandbox struct {
	On    bool
	Allow string // space-separated allow-* tokens, as in the sandbox attribute
}

// Config configures a Page. All callbacks are optional and run on the
// page's event-loop goroutine; they must not block for long and must not
// call back into the Page synchronously (posting is fine).
type Config struct {
	// Width and Height are the viewport size in device pixels.
	Width, Height int
	// DPR is the device pixel ratio / zoom factor (default 1).
	DPR float64
	// DisplayScale is the display scale factor representing 100% page zoom
	// (default DPR): used to keep the built-in PDF viewer's chrome at 100%
	// even when the tab's page zoom differs from 100%.
	DisplayScale float64
	// MaxTouchPoints > 0: the window's primary input is a touch screen
	// taking that many fingers (navigator.maxTouchPoints, the ontouch*
	// handlers, hover: none and pointer: coarse; touch.go).
	MaxTouchPoints int
	// Touch screens (the ui's phone support; nil or false elsewhere):
	// OnTouchSelection reports the touch selection's extent
	// (touchsel.go); OnScrollIndicator reports the overlay scrollbars
	// to draw (touchind.go); OnSelectSheet and OnPickerSheet ask the ui
	// for <select> list sheets and date, time and color pickers
	// (touchforms.go).
	OnTouchSelection  func(s TouchSelection)
	OnScrollIndicator func(s ScrollIndicator)
	OnSelectSheet     func(s SelectSheet)
	OnPickerSheet     func(s PickerSheet)

	Loader *netload.Loader // default netload.NewLoader(), or Profile.NewLoader()
	// Profile is the user profile (cookies, HSTS, HTTP cache,
	// localStorage, history). Optional; several pages may share one.
	// nil keeps everything in memory per page (localStorage) or per
	// loader (cookies, cache) and records no history.
	Profile          *profile.Profile
	Fonts            *text.FontDB // default text.NewFontDB()
	ScriptingEnabled bool
	UserAgent        string
	// ScriptTimeLimit bounds every task's JS run time (default 30s; see
	// hang.go for the unresponsive-page API).
	ScriptTimeLimit time.Duration
	// Clipboard is used for Ctrl+C/X/V in text fields (optional).
	Clipboard platform.Clipboard
	// NoTileCache disables the tiled paint cache: every frame repaints
	// the whole viewport (debugging, reference rendering in tests).
	NoTileCache bool
	// NoThreadedScroll disables compositor-side scrolling
	// (compositor.go): every wheel and scrollbar scroll then waits for
	// the event loop.
	NoThreadedScroll bool
	// NoSmoothScroll makes compositor wheel scrolls jump instead of
	// animating, overriding the Smooth scrolling preference (as
	// prefers-reduced-motion does; compositor.go).
	NoSmoothScroll bool

	// ForcedDark starts the page in forced dark reading mode (see
	// SetForcedDark).
	ForcedDark bool
	// PrefersDark starts the page with prefers-color-scheme: dark (the
	// browser's dark theme; see SetPrefersDark in colorscheme.go).
	PrefersDark bool
	// ClassicScrollbars lays the page out with classic scrollbars even
	// when layout.ScrollbarSize was zeroed for the process (oracle cases
	// about scrollbars; layout.Viewport.ClassicScrollbars).
	ClassicScrollbars bool
	// NoScrollbars hides the viewport's scrollbars (no classic scrollbar
	// gutter in layout and no viewport scrollbar painted), as in Chromium
	// headless screenshots.
	NoScrollbars bool
	// MobileViewport lays the top-level document out like a mobile
	// browser (the ui on touch screens): <meta name="viewport">, a 980
	// CSS px layout viewport by default, pinch zoom (viewport.go).
	MobileViewport bool
	// MediaPrefs are the initial accessibility media preferences
	// (prefers-reduced-motion, prefers-contrast, forced-colors; see
	// SetMediaPrefs).
	MediaPrefs MediaPrefs
	// AutoplayWithoutGesture turns the autoplay policy off for this page,
	// as Chromium's --autoplay-policy=no-user-gesture-required (test
	// harnesses such as the WPT runner): every document counts as
	// activated for autoplay and AudioContext. SetAutoplayWithoutGesture
	// is the process-wide form (cmd/browser -autoplay-policy).
	AutoplayWithoutGesture bool
	// Screen reports the monitor showing the page in device pixels
	// (screen.width/availWidth, outerWidth/screenX, device-width media
	// queries; screen.go). It is called on the page's event loop and must
	// be goroutine-safe and cheap. nil or ok=false: no monitor (headless:
	// screen is 1920x1080, outer* the viewport). Call Page.ScreenChanged
	// when the monitor or its work area changes.
	Screen func() (si platform.ScreenInfo, ok bool)

	// OnFrame receives a finished frame in device pixels. img is only
	// valid during the call (copy what you need); dirty is the changed
	// region. Unlike the other callbacks it may also run on the page's
	// compositor goroutine (threaded scrolling, compositor.go); calls
	// never overlap, and must not call into the Page.
	OnFrame func(img *image.RGBA, dirty image.Rectangle)
	// OnVideoLayers, when set (Android), enables hardware video layers
	// behind a transparent punch-through page surface and receives the
	// active layers (at most MaxVideoLayers) whenever their set or device
	// geometry changes (from the loop or compositor goroutine).
	OnVideoLayers func(layers []VideoLayer)
	OnTitle       func(title string)
	OnURL         func(url string)
	OnCursor      func(c platform.Cursor)
	OnStatus      func(status string) // link URL under the pointer ("" clears)
	OnLoading     func(loading bool)
	// OnSecurity, called right before every OnURL with the same URL,
	// reports the security state of what the address bar shows: an
	// error page instead of the site's document (no padlock), a TLS or
	// certificate failure ("Not secure"). neterror.go.
	OnSecurity func(url string, s PageSecurity)
	// OnHistory reports whether Back/Forward are possible.
	OnHistory func(canBack, canForward bool)
	// OnOpenTab handles target=_blank links and middle clicks. nil opens
	// the link in this page.
	OnOpenTab func(url string)
	// OnOpenSandboxedTab handles new tabs requested by a sandboxed
	// document that has allow-popups but not
	// allow-popups-to-escape-sandbox: the UI must create the new page
	// with Config.Sandbox = sb (HTML: the popup inherits the sandboxing
	// flags). nil refuses such popups (OnOpenTab is never used for them).
	OnOpenSandboxedTab func(url string, sb Sandbox)
	// OnNewTab, if set, is used instead of OnOpenTab and
	// OnOpenSandboxedTab for every new tab a page requests: the UI
	// creates the tab (with Config.Sandbox = r.Sandbox) and starts it
	// with Page.NavigateFrom(r.URL, r.Initiator), so the navigation keeps
	// its initiator (SameSite, Sec-Fetch-Site, Referer).
	OnNewTab func(r NewTabRequest)
	// Sandbox, if On, is the sandboxing flag set of the page's top-level
	// browsing context (a sandboxed popup): every top-level document of
	// the page is sandboxed with these flags.
	Sandbox Sandbox
	// OnConsole receives console messages (default: stderr when Verbose).
	OnConsole func(level, msg string)
	// OnJSDialog shows alert/confirm/prompt and blocks until the user
	// answers (navui.go: DialogRequest). It takes precedence over
	// OnDialog. With neither, confirm() returns false and prompt() null.
	OnJSDialog func(r DialogRequest) DialogResult
	// OnDialog answers alert/confirm/prompt (legacy form of OnJSDialog).
	OnDialog func(kind, msg, def string) (string, bool)
	// OnAuthPrompt asks for HTTP authentication credentials (httpauth.go:
	// AuthRequest) and blocks until the user answers or r.Closed closes.
	// Unlike the other callbacks it runs on a network goroutine. nil:
	// challenges that need the user fail with their 401 page.
	OnAuthPrompt func(r AuthRequest) AuthResult

	// Platform integration (platform.go in engine; all optional).
	// Primary is the X11/Wayland PRIMARY selection: written when a page
	// or text-field selection ends, read for middle-click paste into
	// text fields (off the event loop).
	Primary platform.PrimarySelection
	// OnFullscreen asks the UI to enter (true) or leave (false) window
	// fullscreen for the page Fullscreen API (element.requestFullscreen,
	// document.exitFullscreen, Escape). origin is the serialized origin
	// of the fullscreen document ("null" if opaque), which the UI must
	// name in its fullscreen notice: never derive it from the address
	// bar, which may show a pending navigation's URL. nil: the Fullscreen
	// API is disabled (document.fullscreenEnabled is false).
	OnFullscreen func(on bool, origin string)
	// OnAudible reports (from any goroutine) when the page starts or
	// stops producing sound: media elements or Web Audio contexts writing
	// non-silent samples, with a 2 s hold-off before "not audible", as
	// Chromium's tab audio indicator. It keeps reporting while the page
	// is muted (SetAudioMuted). nil: not reported (media_audio.go).
	OnAudible func(audible bool)
	// OnCaretRect reports the caret rectangle of the focused editable
	// element in device pixels of the page viewport (IME placement); ok
	// is false when no editable element has focus. Deduplicated.
	OnCaretRect func(r image.Rectangle, ok bool)
	// OnTextInputState describes the focused editable to a soft keyboard
	// (kind, action key, text, selection, composition; textinput.go),
	// called before OnCaretRect when it changed. nil: not reported.
	OnTextInputState func(TextInputReport)
	// OnFavicon receives the decoded favicon (at most 64x64) of the
	// top-level document, nil when a new document has none (yet).
	OnFavicon func(img image.Image)

	// Spell checks editable fields (spellcheck.go); nil: no checking.
	Spell SpellChecker
	// OnContextMenu asks the UI to show the context menu for a right
	// click the page did not cancel (contextmenu.go); nil: no menu.
	OnContextMenu func(m ContextMenu)
	// Inspect connects about:inspect (the console for people) to the
	// browser's tabs (inspectpage.go); nil: the console is not available.
	Inspect InspectHost

	// Password manager and form autofill (autofill.go). Vault is the
	// profile's password/address store; nil disables autofill and
	// saving (private profiles, headless). OnPasswordOffer asks the UI
	// to offer saving or updating a submitted login; OnPasswordState
	// reports the key-icon state of the top-level document;
	// OnOpenInternal opens a browser page (about:passwords) in a new
	// tab for the dropdown's "Manage passwords…" row.
	Vault           *vault.Vault
	OnPasswordOffer func(o PasswordOffer)
	OnPasswordState func(s PasswordState)
	OnOpenInternal  func(url string)
	// OnPrint asks the UI to open its print dialog (window.print(), see
	// print.go). nil: window.print() does nothing.
	OnPrint func()
	// OnPDFZoom reports when the top-level document enters or leaves the
	// built-in PDF viewer, or when the viewer's zoom changes (pdfzoom.go).
	OnPDFZoom func(zoom float64, active bool)
	// OnFind receives find-in-page results (Page.Find, find.go).
	OnFind func(FindResult)
	// OnPermissionRequest asks the UI to prompt for camera, microphone or
	// display capture (permissions.go); it runs on the page's goroutine
	// and must not block: the UI calls decide later, from any goroutine.
	// nil denies every request (missing UI is never approval).
	OnPermissionRequest func(r PermissionRequest, decide func(PermissionDecision))
	// OnCaptureState reports (from any goroutine, serialized) what the
	// page captures, for the tab and address-bar indicators (capture.go).
	OnCaptureState func(s CaptureState)
	// OnCaptureNotice reports a getUserMedia call that failed because no
	// camera or microphone is connected (capture.go; page goroutine, must
	// not block; at most one per 10 s per page). nil: no hint.
	OnCaptureNotice func(n CaptureNotice)
	// OnGPUHint offers to use the GPU for a site whose software WebGL is
	// clearly too slow (gpuhint.go: at most once per site per session,
	// only in "Ask per site" mode); page goroutine, must not block. nil
	// (headless, tools, text mode): no hint.
	OnGPUHint func(h GPUHint)
	// OnHWVideoPrompt offers to allow hardware video decoding for a site
	// whose H.264/HEVC video could not play under the hardware video
	// policy (hwvpolicy.go: at most once per site per session); page
	// goroutine, must not block. nil (headless, tools, text mode): no
	// prompt.
	OnHWVideoPrompt func(h HWVideoPrompt)
	// Notifier shows the page's web notifications (notifications.go);
	// nil: Notification.permission is "denied" (headless, tools).
	Notifier Notifier
	// OnPasskeyRequest asks the UI to show a passkey (WebAuthn) prompt
	// (passkey.go); it runs on the page's goroutine and must not block:
	// the UI calls decide later, once, from any goroutine. nil fails every
	// ceremony with NotAllowedError. Passkeys also need Vault.
	OnPasskeyRequest func(r PasskeyRequest, decide func(PasskeyDecision))
	// OnChooseFiles asks the UI to show a file chooser for an
	// <input type=file> (filechooser.go); it runs on the page's goroutine
	// and must not block: the UI calls r.Reply later, from any goroutine.
	// nil: file inputs cannot be filled by the user.
	OnChooseFiles func(r FileChooserRequest)

	// Downloads receives the navigations that turn into downloads and the
	// download links (downloads.go). nil: such responses show a "cannot
	// display" page and download attributes are ignored.
	Downloads *download.Manager
	// RegularDownloads, in a private window of a regular run, lends
	// about:settings the regular profile's download manager (Clear
	// browsing data acts on the regular profile, settings_private.go): it
	// returns the manager and a release function, or nil.
	RegularDownloads func() (*download.Manager, func())
	// OnDownloadInEmptyTab is called when the first navigation of a tab
	// opened by a page became a download: the UI may close the empty tab
	// (as Chromium does).
	OnDownloadInEmptyTab func()
	// OnScriptClose is called (any goroutine) when a script closes this
	// page's tab: window.close() in a tab opened by window.open, or its
	// opener calling close() (popup.go). The UI closes the tab.
	OnScriptClose func()
	// OnScriptFocus is called (any goroutine) when a related page calls
	// focus() on this page's window with user activation: the UI shows
	// the tab.
	OnScriptFocus func()

	// OnContentBlocked reports the number of requests the content
	// blocker (Loader.Blocker, a *contentblock.Service) refused for the
	// current page so far, after each change (coalesced; see
	// Page.ContentBlocking, contentblock.go).
	OnContentBlocked func(blocked int)

	// SiteJavaScript, if set, overrides the profile's JavaScript setting
	// for the page whose top-level document is at top (a tab's
	// "temporary allow" or block, sitesettings.go); ok false keeps the
	// profile's. Called on the event loop and also from service worker
	// goroutines (the profile's registry asks before running a worker,
	// serviceworker.go), so it must be goroutine-safe; must not block.
	SiteJavaScript func(top *url.URL) (allow, ok bool)
	// SiteJSTier is SiteJavaScript with the trust tiers (blocked,
	// first-party only, allowed: profile.JSTier); it wins over
	// SiteJavaScript when both answer. Goroutine-safe, like
	// SiteJavaScript.
	SiteJSTier func(top *url.URL) (tier profile.JSTier, ok bool)
	// OnScriptsBlocked reports the number of scripts of the current page
	// (frames included) that did not run because of the user's
	// JavaScript tier: every script element while blocked, third-party
	// ones (and those of third-party frames) while first-party only
	// (coalesced; see Page.JavaScriptTier).
	OnScriptsBlocked func(n int)

	// OnReader reports the reader view state of the current document
	// when it changes: an article was detected, the reader view is shown
	// (reader.go; ReaderState, ToggleReader).
	OnReader func(ReaderState)

	// Tracer receives event-loop spans (performance tooling, trace.go).
	// nil (the default) costs one nil check per span.
	Tracer Tracer

	// TextMode lays documents out on a character grid (text mode,
	// textgrid.go; Fonts must be TextFonts()). TextImages loads images
	// (else their alt text shows). OnTextFrame is called after each
	// rendering step that changed something (fetch Doc.TextGrid).
	TextMode, TextImages bool
	OnTextFrame          func()

	// HelpKeys is the key table about:help shows (text mode: tui's keys,
	// the table of its ? overlay); nil: a page pointing to the manual's
	// keyboard shortcuts (abouthelp.go).
	HelpKeys []HelpGroup
}

// Page is one browsing context (a tab).
type Page struct {
	cfg    Config
	loader *netload.Loader
	// ownLoader: the page made its loader (no Config.Loader): its
	// connections close with the page
	ownLoader bool
	fonts     *text.FontDB
	fetch     *fetcher
	sw        pageSW // service workers (serviceworker.go)
	// archiveNext is the MHTML archive the document being committed
	// opens (mhtmlview.go), read once by newDocIn
	archiveNext *docArchive
	// audioWarned: the "no audio output" console warning was given
	// (media.go)
	audioWarned bool
	audio       pageAudio // audible state and tab mute (media_audio.go)
	vlayers     pageVideoLayers
	// printDoc is the document of the open print session (BeginPrint;
	// printjob.go), nil when none: the session stays bound to it
	printDoc *docState
	printSeq uint64 // last print preview job id (printjob.go)

	perfNext *navTimingData // navigation timing of the committing document (perftiming.go)
	// cspNext is the CSP list of the response being committed (Page.commit,
	// commitFrame), read and cleared by newDocIn (csp.go)
	cspNext *csp.List
	// coiNext is the COOP/COEP of the response being committed (coi.go),
	// read and cleared by newDocIn
	coiNext *coiCommit

	rel relState // window.open / window.opener relationships (popup.go)

	tch touchState // touch input (touch.go)

	mu     sync.Mutex
	queue  taskQueue // taskqueue.go
	wake   chan struct{}
	closed bool
	quit   chan struct{}
	done   chan struct{}

	// inputMu serializes SendInput; pendingMove is the event of the
	// queued, not yet handled pointer-move task (nil: none), which later
	// moves overwrite (move coalescing, SendInput).
	inputMu     sync.Mutex
	pendingMove *platform.MouseEvent
	pendingDrag *platform.DragEvent // queued external drag move (extdrag.go)
	// pendingWheel is the queued, not yet handled wheel task's event
	// (nil: none); later wheel events with the same modifiers and delta
	// mode add their deltas to it (wheel coalescing, SendInput).
	pendingWheel *platform.WheelEvent
	// asyncWheel is the queued wheel event the compositor already
	// scrolled for (dispatched non-cancelable; coalesced like
	// pendingWheel); discrete counts the queued input tasks other than
	// pointer moves and those (the compositor declines while any is
	// queued, so that they are hit-tested at the offset they were aimed
	// at).
	asyncWheel *platform.WheelEvent
	discrete   int
	// comp is the compositor-side scrolling state (compositor.go)
	comp compositor
	// cb is the content-blocking state (contentblock.go)
	cb pageCB

	// httpAuth is the HTTP authentication prompt state (httpauth.go)
	httpAuth pageAuth

	running atomic.Pointer[docState] // for cross-goroutine Stop/interrupt
	ab      pageAbandon              // Abandon (hang.go)
	// busySince is when the loop started its current task (UnixNano, 0
	// while idle) and taskDoc the document whose task or timers run
	// (hang.go)
	busySince atomic.Int64
	taskDoc   atomic.Pointer[docState]

	// closing / shutdown state (any goroutine)
	closing       atomic.Bool
	exitClose     atomic.Bool  // closing as part of browser shutdown (skip frame pool)
	inCloseUnload atomic.Bool  // inside closeUnload before its deadline
	unloadExpired atomic.Bool  // closeUnload deadline expired: skip remaining handlers
	closeDeadline atomic.Int64 // UnixNano shared deadline for closeUnload (0: default)
	postCloseOnce sync.Once
	docsMu        sync.Mutex // guards liveDocs (written on loop, read by signalClose)
	liveDocs      map[uint64]*docState

	// loop-goroutine state
	cur      *docState
	docs     map[uint64]*docState // live documents (top-level and frames) by generation
	focusDoc *docState            // frame with keyboard focus (nil: top-level)
	gen      uint64
	hist     []*histEntry
	histIdx  int
	histSnap histSnapshot // copy of hist for the UI (sessionhist.go)
	nav      *pendingNav
	devW     int
	devH     int
	dpr      float64
	vv       vvState // mobile viewport (viewport.go)
	// pageDPR: the SetZoom target for normal documents; displayDPR: the
	// 100% display scale the top-level PDF viewer is shown at; pdfz: its
	// zoom state (pdfzoom.go)
	pageDPR, displayDPR float64
	pdfz                pagePDFZoom

	frame    *image.RGBA
	dirty    bool // something changed visually
	scrolled bool // the top-level viewport scrolled (nothing else changed)
	tiles    tileCache
	direct   directCache // what a direct paint left in frame (damage.go)
	vpc      vpCache     // what a tiled frame left in frame (vpcache.go)
	// frameDmg: the device rectangle outside which this rendering step
	// left frame as the previous step delivered it (frameDmgOK: known;
	// present then diffs only inside it)
	frameDmg   image.Rectangle
	frameDmgOK bool
	paintSeq   uint64 // rendering steps that painted into frame
	// viewport layer captures for the compositor (compositor.go)
	barStrips           [3]*image.RGBA // scrollbar check strips (captureViewportLayer)
	vlLast              vlCache
	compAnim            compAnimCache // compositor-side CSS transform animation cache (companim.go)
	lastFrame           time.Time
	sched               renderSched // rendering-step scheduling (render.go)
	loading             bool
	title               string
	urlStr              string
	cursor              platform.Cursor
	status              string
	frames              uint64
	panics              int
	busyUntil           time.Time  // last time a task ran (idle detection)
	hidden              bool       // page not visible (tab in background): animations pause
	dark                bool       // forced dark reading mode (dark.go)
	rdr                 pageReader // reader view (reader.go)
	gpu                 pageGPU    // GPU WebGL decisions and the slow-3D hint (gpupolicy.go, gpuhint.go)
	hwv                 pageHWV    // hardware video policy state (hwvpolicy.go)
	prefersDark         bool       // prefers-color-scheme: dark (colorscheme.go)
	captureNoScrollbars bool       // hides viewport scrollbars during full-page capture (render.go)
	caretBrowse         bool       // caret browsing (F7, caretbrowse.go)
	mediaPrefs          MediaPrefs // accessibility media preferences (mediaprefs.go)

	// timer fairness (iterate): tasks run and time of the last timer pass
	tasksSinceTimers int
	timersAt         time.Time
	wfSched          fontSched // font loads and font-display periods between tasks (webfonts.go)

	plat pagePlat // fullscreen, caret reporting, favicon, PRIMARY (platform.go)
	mem  pageMem  // decoded image and web font budgets (imagebudget.go)
	sec  pageSec  // address bar, dialogs, resubmission, fullscreen re-entry (navui.go)

	// aggregate DOM budget of all documents, and the JS heap figure for
	// MemoryWeight (membudget.go)
	domBudget  *dom.Budget
	jsWeight   atomic.Int64
	jsWeightAt time.Time

	storage map[string]*memStorage // localStorage by storage key (page lifetime; storagekey.go)
	session map[string]*memStorage
	buckets *memBuckets // in-memory storage buckets (no profile, opaque top level; storagekey.go)

	bf bfState // back/forward cache (bfcache.go)

	af afPage // password manager state (autofill.go)

	findSt findState // find in page (find.go)
	ax     a11yState // accessibility tree (a11y.go)
	agent  agentPage // automation hooks and refs (agentapi.go)

	capt pageCapture // camera, microphone and display capture (capture.go, permissions.go)
	pk   pagePasskey // WebAuthn ceremonies (passkey.go)

	// sa is the pending Storage Access prompt (storageaccess.go), hso
	// the HTTPS-Only interstitial (httpsonly.go)
	sa  storageAccessState
	hso httpsOnlyState
	cbr clipReadState    // pending clipboard-read prompt (clipboard_perm.go)
	ntf notifPromptState // pending notifications prompt (notifications.go)
	fc  *fileChooser     // open file chooser (filechooser.go)
	xd  *extDrag         // drag from another application (extdrag.go)

	// sdnsErr is the secure DNS error page (securedns_errpage.go)
	sdnsErr secureDNSErrState

	// unloadHint: the current document (or one of its frames) has sticky
	// activation, so closing may show a beforeunload prompt
	// (beforeunload.go MayPromptOnClose; any goroutine)
	unloadHint atomic.Bool

	// background tabs (hiddentrim.go): hideGen is bumped when hidden
	// changes (stale trim timers do nothing); hidTrimmed: the page was
	// trimmed while hidden, and still images that arrive stay undecoded
	// until it is shown (any goroutine); hidAt: when the page was hidden
	// (zero while visible)
	hideGen    uint64
	hidAt      time.Time
	hidTrimmed atomic.Bool
	// hl: the layout a hidden page gave back (hiddenlayout.go)
	hl hidLayout
}

// NewPage creates a page showing about:blank and starts its event loop.
func NewPage(cfg Config) *Page {
	if cfg.DPR <= 0 {
		cfg.DPR = 1
	}
	displayDPR := cfg.DisplayScale
	if displayDPR <= 0 {
		displayDPR = cfg.DPR
	}
	if cfg.Width <= 0 {
		cfg.Width = 1024
	}
	if cfg.Height <= 0 {
		cfg.Height = 768
	}
	if cfg.ScriptTimeLimit <= 0 {
		cfg.ScriptTimeLimit = defaultScriptTimeLimit
	}
	if cfg.Downloads != nil {
		registerDownloadSettings.Do(func() { RegisterSettingsSection(downloadSettingsSection()) }) // downloadspage.go
	}
	ownLoader := cfg.Loader == nil
	switch {
	case cfg.Loader == nil && cfg.Profile != nil:
		cfg.Loader = cfg.Profile.NewLoader()
	case cfg.Loader == nil:
		cfg.Loader = netload.NewLoader()
	case cfg.Profile != nil:
		// a loader shared by several pages (the ui uses one per profile)
		// is configured once: rewriting its fields races with fetches of
		// the pages already using it
		l := cfg.Loader
		if l.Jar == nil || l.Cache != cfg.Profile.Cache() || l.HSTS != cfg.Profile.HSTS() {
			cfg.Profile.ConfigureLoader(l)
		}
	}
	if cfg.UserAgent != "" && cfg.Loader.UserAgent == "" {
		cfg.Loader.UserAgent = cfg.UserAgent
	}
	if cfg.Fonts == nil {
		cfg.Fonts = sharedFonts()
	}
	p := &Page{
		cfg:         cfg,
		loader:      cfg.Loader,
		ownLoader:   ownLoader,
		fonts:       cfg.Fonts,
		fetch:       newFetcher(cfg.Loader),
		wake:        make(chan struct{}, 1),
		quit:        make(chan struct{}),
		done:        make(chan struct{}),
		dark:        cfg.ForcedDark,
		prefersDark: cfg.PrefersDark,
		mediaPrefs:  cfg.MediaPrefs,
		devW:        cfg.Width,
		devH:        cfg.Height,
		dpr:         cfg.DPR,
		pageDPR:     cfg.DPR,
		displayDPR:  displayDPR,
		histIdx:     -1,
		storage:     map[string]*memStorage{},
		session:     map[string]*memStorage{},
		domBudget:   dom.NewBudget(), // membudget.go
	}
	p.domBudget.SetForeground(true)
	p.comp.p = p
	prefOff := cfg.Profile != nil && cfg.Profile.Prefs() != nil && !cfg.Profile.Prefs().Get().SmoothScroll
	p.comp.initSmooth(cfg.NoSmoothScroll, cfg.MediaPrefs.ReducedMotion, prefOff)
	p.vvInit() // viewport.go
	go p.loop()
	trackPage(p) // livecount.go
	p.post("navigation", func() { p.loadBlank() })
	return p
}

var (
	fontsOnce sync.Once
	fontsDB   *text.FontDB
)

func sharedFonts() *text.FontDB {
	fontsOnce.Do(func() { fontsDB = text.NewFontDB() })
	return fontsDB
}

// post queues a page-level task. Goroutine-safe.
func (p *Page) post(source string, fn func()) bool { return p.postGen(source, 0, fn) }

func (p *Page) postGen(source string, gen uint64, fn func()) bool {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false
	}
	if !p.queue.push(task{source: source, gen: gen, fn: fn}) {
		// a runaway document task source over its cap (taskqueue.go);
		// input and browser-control tasks are never dropped
		p.mu.Unlock()
		return false
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return true
}

func (p *Page) pop() (task, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// user-interaction tasks first, to stay responsive under load
	return p.queue.pop()
}

func (p *Page) queueLen() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.queue.len()
}

// Navigate loads url (absolute URL, local path, or search-free text that
// the UI already turned into a URL).
func (p *Page) Navigate(u string) {
	p.stopHungScript()
	p.post("navigation", func() {
		p.navigate(navRequest{url: u, userTyped: true})
		p.notifyURL(true) // correct a URL the UI showed for input that did not navigate
	})
}

// Back goes one step back in session history.
func (p *Page) Back() { p.post("navigation", func() { p.historyGo(-1) }) }

// Forward goes one step forward in session history.
func (p *Page) Forward() { p.post("navigation", func() { p.historyGo(1) }) }

// Reload reloads the current entry.
func (p *Page) Reload() { p.stopHungScript(); p.post("navigation", func() { p.reload() }) }

// Stop aborts loading: pending fetches are cancelled and parser-blocking
// waits return immediately.
func (p *Page) Stop() {
	p.mu.Lock()
	nav := p.nav
	p.mu.Unlock()
	if nav != nil {
		nav.cancel()
	}
	if ds := p.running.Load(); ds != nil && !ds.loadFiredAtomic.Load() {
		ds.stopLoading()
	}
	p.stopHungScript()
	p.post("navigation", func() { p.stop() })
}

// SetZoom changes the device pixel ratio (zoom factor).
func (p *Page) SetZoom(dpr float64) {
	if dpr < 0.25 {
		dpr = 0.25
	}
	if dpr > 5 {
		dpr = 5
	}
	p.post("rendering", func() {
		p.pageDPR = dpr
		p.applyEffectiveDPR() // pdfzoom.go: PDF viewer chrome stays at displayDPR
	})
}

// SetVisible tells the page whether it is visible (the UI calls it when
// its tab is shown or hidden). Hidden pages pause image animations and
// report document.visibilityState "hidden".
func (p *Page) SetVisible(visible bool) {
	p.domBudget.SetForeground(visible) // membudget.go
	p.layoutShowing(visible)           // hiddenlayout.go: LayoutPending
	p.comp.setHidden(!visible)         // companim.go: stop compositor animations immediately even if loop is busy
	p.post("rendering", func() {
		if p.hidden == !visible {
			return
		}
		p.hidden = !visible
		p.noteVisibility()              // hiddentrim.go
		defer p.captureVisible(visible) // capture.go: queued prompts
		for _, ds := range p.allDocs() {
			if bg, ok := ds.win.(interface{ SetBackground(bool) }); ok {
				bg.SetBackground(!visible) // js process ceiling victim (membudget.go)
			}
			if sh, ok := ds.win.(interface{ SetHidden(bool) }); ok {
				p.safely("visibility", func() { sh.SetHidden(!visible) })
				ds.checkpoint()
			}
			if visible {
				ds.resumeAnimations()
			} else {
				ds.releaseAnimCanvases() // animdec.go: a paused animation holds one frame
			}
		}
		if visible {
			p.dirty = true
		} else {
			if ds := p.cur; ds != nil {
				// the interstitial input delay counts again from the next
				// rendering step that shows the page (render.go): a click
				// right after a script brings the tab back is not the user's
				// answer to it
				ds.shownAt = time.Time{}
			}
			// free the band pixels and frame buffers of background tabs
			// (nothing is painted while hidden; renderStep)
			p.dropFrameBuffers() // framemem.go
			p.emitVideoLayers(nil)
		}
	})
}

// SendInput delivers a platform event (mouse, wheel, key, resize, focus).
//
// Pointer moves are coalesced: a move posted while an earlier move is
// still queued (and no other input came in between) replaces that move
// instead of queueing another task. A window system reports dozens of
// moves per second; each one costs a hover update, mouse event dispatch
// to page script and a rendering step, so on a heavy page (amazon.fr)
// an uncoalesced burst queued for many seconds and a click that followed
// it appeared to do nothing. Browsers coalesce moves the same way (one
// per frame; the intermediate positions are not observable as events).
//
// Wheel events are coalesced likewise: a wheel event posted while an
// earlier one with the same modifiers and delta mode is still queued
// adds its deltas to it (one wheel event and one scroll for the sum).
// Nothing is merged across other input, moves included.
func (p *Page) SendInput(ev platform.Event) {
	gcActive(ev) // gcboost.go
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	if p.vv.on { // viewport.go: through the visual viewport
		var ok bool
		if ev, ok = p.vvInput(ev); !ok {
			return
		}
	}
	if we, ok := ev.(platform.WheelEvent); ok && we.DY != 0 && !we.Mods.Ctrl() {
		p.comp.noteWheel() // (wheel-to-frame latency, ScrollStats)
	}
	if p.threadedScroll() && p.compositorInput(ev) {
		return
	}
	if me, ok := ev.(platform.MouseEvent); ok && me.Kind == platform.MouseMove {
		p.pendingWheel = nil
		p.asyncWheel = nil
		if p.pendingMove != nil {
			*p.pendingMove = me
			return
		}
		slot := &me
		p.pendingMove = slot
		if !p.post("user-interaction", func() {
			p.inputMu.Lock()
			e := *slot
			if p.pendingMove == slot {
				p.pendingMove = nil
			}
			p.inputMu.Unlock()
			p.handleInput(e)
		}) {
			p.pendingMove = nil
		}
		return
	}
	if we, ok := ev.(platform.WheelEvent); ok {
		p.pendingMove = nil
		p.asyncWheel = nil
		if pw := p.pendingWheel; pw != nil && pw.Mods == we.Mods && pw.DeltaMode == we.DeltaMode {
			// the queued wheel event scrolls by the sum, from the latest
			// pointer position
			pw.X, pw.Y = we.X, we.Y
			pw.DX += we.DX
			pw.DY += we.DY
			return
		}
		slot := &we
		p.pendingWheel = slot
		if p.post("user-interaction", func() {
			p.inputMu.Lock()
			e := *slot
			if p.pendingWheel == slot {
				p.pendingWheel = nil
			}
			p.discrete--
			p.inputMu.Unlock()
			p.handleInput(e)
		}) {
			p.discrete++
		} else {
			p.pendingWheel = nil
		}
		return
	}
	// keep the order: a later move or wheel event must not be merged into
	// one queued before this event
	p.pendingMove = nil
	p.pendingWheel = nil
	p.asyncWheel = nil
	if p.post("user-interaction", func() {
		p.inputMu.Lock()
		p.discrete--
		p.inputMu.Unlock()
		p.handleInput(ev)
	}) {
		p.discrete++
	}
}

// compositorInput lets the compositor handle a wheel event or a
// viewport scrollbar drag without the event loop (compositor.go). It
// reports whether ev was consumed. p.inputMu is held.
func (p *Page) compositorInput(ev platform.Event) bool {
	switch e := ev.(type) {
	case platform.WheelEvent:
		if e.Mods.Ctrl() || p.discrete > 0 || p.pendingWheel != nil {
			return false
		}
		if !p.comp.wheel(e) {
			return false
		}
		p.pendingMove = nil
		if aw := p.asyncWheel; aw != nil && aw.Mods == e.Mods && aw.DeltaMode == e.DeltaMode {
			aw.X, aw.Y = e.X, e.Y
			aw.DX += e.DX
			aw.DY += e.DY
			return true
		}
		slot := &e
		p.asyncWheel = slot
		if !p.post("user-interaction", func() {
			p.inputMu.Lock()
			e := *slot
			if p.asyncWheel == slot {
				p.asyncWheel = nil
			}
			p.inputMu.Unlock()
			if ds := p.cur; ds != nil && !ds.unloaded {
				ds.in.mods = e.Mods
				ds.asyncWheel(e)
			}
		}) {
			p.asyncWheel = nil
		}
		return true
	case platform.MouseEvent:
		if p.discrete > 0 && !p.comp.dragging() {
			return false
		}
		return p.comp.mouse(e)
	}
	return false
}

// Eval runs JavaScript in the current document (for tests and tooling).
func (p *Page) Eval(src string) {
	p.post("dom-manipulation", func() {
		if ds := p.cur; ds != nil && ds.scripting {
			// privileged: eval inside it is exempt from CSP, like CDP's
			// Runtime.evaluate (scripts.go runScriptWith, csp.go)
			ds.evalPrivileged = true
			ds.runScript(nil, src, "eval", false)
			ds.evalPrivileged = false
		}
	})
}

// Do runs fn on the event loop with the current document state and
// waits for it to finish (tests, tooling). It returns false if the page is
// closed or ctx expires first.
func (p *Page) Do(ctx context.Context, fn func(d *Doc)) bool {
	return p.do(ctx, "dom-manipulation", fn)
}

func (p *Page) do(ctx context.Context, source string, fn func(d *Doc)) bool {
	ch := make(chan struct{})
	if !p.post(source, func() {
		defer close(ch)
		fn(&Doc{ds: p.cur})
	}) {
		return false
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	case <-p.done:
		return false
	}
}

// Close stops the event loop, cancels every fetch and timer, and waits for
// the loop goroutine to exit. JS that is running is interrupted.
func (p *Page) Close() {
	p.signalClose(time.Time{}, false)
	<-p.done
	p.postClose()
}

// CloseContext closes the page like Close, bounding both its unload handlers
// and the wait for the loop goroutine to exit by ctx. It reports whether the
// page finished shutting down before ctx expired.
func (p *Page) CloseContext(ctx context.Context) bool {
	return ClosePages(ctx, []*Page{p})
}

// ClosePages closes pages in parallel under one overall deadline from ctx:
// every page is signaled to stop immediately (interrupting running scripts in
// all frames, style, layout, parsing and fetches) before waiting for any of
// them, unload handlers share ctx's remaining time (capped by closeUnloadBudget),
// and exit-only work such as frame-pool recycling is skipped. It reports
// whether every page finished before ctx expired.
func ClosePages(ctx context.Context, pages []*Page) bool {
	var list []*Page
	for _, p := range pages {
		if p != nil {
			list = append(list, p)
		}
	}
	if len(list) == 0 {
		return true
	}
	var deadline time.Time
	if ctx != nil {
		deadline, _ = ctx.Deadline()
	}
	// Broadcast phase: stop every page's active work before waiting on any.
	for _, p := range list {
		p.signalClose(deadline, true)
	}
	allDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(len(list))
	for _, p := range list {
		p := p
		go func() {
			defer wg.Done()
			<-p.done
			p.postClose()
		}()
	}
	go func() {
		wg.Wait()
		close(allDone)
	}()
	if ctx == nil {
		<-allDone
		return true
	}
	select {
	case <-allDone:
		return true
	case <-ctx.Done():
		return false
	}
}

// signalClose marks the page closing, cancels pending navigations, interrupts
// and cancels every live document (including child frames), and closes p.quit.
// Safe from any goroutine and idempotent.
func (p *Page) signalClose(deadline time.Time, exit bool) {
	if exit {
		p.exitClose.Store(true)
	}
	if !deadline.IsZero() {
		dl := deadline.UnixNano()
		for {
			cur := p.closeDeadline.Load()
			if cur != 0 && cur <= dl {
				break
			}
			if p.closeDeadline.CompareAndSwap(cur, dl) {
				break
			}
		}
	}
	p.closing.Store(true)

	p.mu.Lock()
	first := !p.closed
	p.closed = true
	nav := p.nav
	if first {
		close(p.quit)
	}
	p.mu.Unlock()

	if nav != nil {
		nav.cancel()
	}
	// Interrupt and cancel every live document (top-level, child frames,
	// and whichever document's task is currently running).
	var docs []*docState
	p.docsMu.Lock()
	if len(p.liveDocs) > 0 {
		docs = make([]*docState, 0, len(p.liveDocs))
		for _, ds := range p.liveDocs {
			docs = append(docs, ds)
		}
	}
	p.docsMu.Unlock()
	if ds := p.running.Load(); ds != nil {
		ds.interrupt("page closed")
		ds.cancel()
	}
	if ds := p.taskDoc.Load(); ds != nil {
		ds.interrupt("page closed")
		ds.cancel()
	}
	for _, ds := range docs {
		ds.interrupt("page closed")
		ds.cancel()
	}
}

// postClose releases page-owned resources after the event loop exits.
func (p *Page) postClose() {
	p.postCloseOnce.Do(func() {
		p.domBudget.Close()           // membudget.go: out of the process total
		p.audio.stop(p.cfg.OnAudible) // media_audio.go
		p.emitVideoLayers(nil)        // videolayer.go
		p.captureClose()              // capture.go
		p.cbClose()                   // contentblock.go: its engine-change listener
		p.notificationsPageClosed()   // notifications.go
		untrackGPUPage(p)             // gpupolicy.go
		untrackHWVPage(p)             // hwvpolicy.go
	})
}

// loop is the page's event loop.
func (p *Page) loop() {
	defer close(p.done)
	defer p.shutdown()
	if t := p.cfg.Tracer; t != nil {
		t.LoopStart()
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		quit := true
		p.safely("event loop", func() { quit = p.iterate(timer) })
		if quit {
			return
		}
	}
}

// iterate runs one event-loop iteration; it returns true when the page is
// closing.
func (p *Page) iterate(timer *time.Timer) bool {
	select {
	case <-p.quit:
		return true
	default:
	}
	p.markBusy()
	p.noteJSWeight(time.Now()) // membudget.go
	if p.histSnap.dirty.Load() {
		p.publishHist() // sessionhist.go: once per task, not per history change
	}
	p.syncCompositorScroll() // compositor.go: script and hit tests see the offset shown
	// Timers (and animated image frames) are task sources like any other:
	// while the queue never drains (a postMessage/MessageChannel loop,
	// streams of network tasks) they still get a turn at least every
	// fairTimerTasks tasks or fairTimerInterval, so a self-reposting task
	// source cannot starve setTimeout/setInterval (HTML event loop: the
	// task source is picked per iteration, not drained first).
	if p.tasksSinceTimers >= fairTimerTasks || p.tasksSinceTimers > 0 && time.Since(p.timersAt) >= fairTimerInterval {
		if p.timerPass(time.Now()) {
			if p.closing.Load() {
				return true
			}
			p.maybeRender(false)
			return false
		}
	}
	if p.fontWork(time.Now()) { // webfonts.go: not queued behind the tasks
		if p.closing.Load() {
			return true
		}
		p.maybeRender(false)
		return false
	}
	if t, ok := p.pop(); ok {
		p.tasksSinceTimers++
		p.runTask(t)
		if p.closing.Load() {
			return true
		}
		p.maybeRender(false)
		return false
	}
	now := time.Now()
	if p.timerPass(now) {
		if p.closing.Load() {
			return true
		}
		p.maybeRender(false)
		return false
	}
	if p.closing.Load() {
		return true
	}
	if p.maybeRender(false) {
		return false
	}
	if p.closing.Load() {
		return true
	}
	if p.idlePeriod() {
		return false
	}
	// sleep until the next timer, the next frame or new work
	wait := time.Hour
	for _, ds := range p.allDocs() {
		if dl, ok := ds.win.NextTimerDeadline(); ok {
			if d := time.Until(dl); d < wait {
				wait = d
			}
		}
		if d, ok := ds.nextWake(); ok && d < wait {
			wait = d
		}
		if t, ok := ds.nextAnimation(); ok {
			if d := time.Until(t); d < wait {
				wait = d
			}
		}
	}
	if p.wantsFrame() {
		if d := p.frameWait(); d < wait {
			wait = d
		}
	}
	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	p.markIdle()
	timer.Reset(wait)
	select {
	case <-p.quit:
		return true
	case <-p.wake:
	case <-timer.C:
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	return false
}

const frameInterval = 16 * time.Millisecond

// runTask runs one task followed by a microtask checkpoint. Stale tasks of
// an unloaded document are dropped. A panic is contained: the page keeps
// running.
func (p *Page) runTask(t task) {
	ds := p.cur
	if t.gen != 0 {
		ds = p.docs[t.gen]
		if ds == nil || ds.unloaded || !ds.current() {
			if ds != nil && !ds.unloaded {
				p.bfDefer(ds, t) // a frozen document's task waits (bfcache.go)
			}
			return
		}
	}
	if t.source != "probe" {
		p.busyUntil = time.Now()
	}
	p.taskDoc.Store(ds)
	defer p.taskDoc.Store(nil)
	p.safely("task "+t.source, func() {
		t.fn()
	})
	if p.closing.Load() {
		return
	}
	if ds != nil && !ds.unloaded {
		p.safely("microtasks", ds.checkpoint)
	}
	if p.closing.Load() {
		return
	}
	if cur := p.cur; cur != nil && cur != ds {
		p.safely("microtasks", cur.checkpoint)
	}
}

// Timer fairness bounds (see iterate).
const (
	fairTimerTasks    = 32
	fairTimerInterval = 4 * time.Millisecond
)

// timerPass runs the due timers and advances animated images; it reports
// whether a timer ran.
func (p *Page) timerPass(now time.Time) bool {
	p.tasksSinceTimers = 0
	p.timersAt = now
	ran := p.runTimers(now)
	if p.closing.Load() {
		return ran
	}
	for _, ds := range p.allDocs() {
		if p.closing.Load() {
			return ran
		}
		ds.advanceAnimations(now)
	}
	return ran
}

// runTimers runs the due timers of every document of the page.
func (p *Page) runTimers(now time.Time) bool {
	ran := false
	if p.ab.frozen.Load() {
		return false // abandoned (hang.go): no more page script
	}
	if p.domBudget.Abandoned() {
		return false // StopOutOfMemory: the error page commits first (membudget.go)
	}
	for _, ds := range p.allDocs() {
		if p.closing.Load() {
			return ran
		}
		if ds.unloaded {
			continue
		}
		dl, ok := ds.win.NextTimerDeadline()
		if !ok || dl.After(now) {
			continue
		}
		ran = true
		p.taskDoc.Store(ds)
		p.safely("timers", func() { ds.win.RunDueTimers(now) })
		p.taskDoc.Store(nil)
		if !ds.unloaded && !p.closing.Load() {
			p.safely("microtasks", ds.checkpoint)
		}
	}
	return ran
}

// safely runs fn, converting a panic into a logged error.
func (p *Page) safely(what string, fn func()) {
	if t := p.cfg.Tracer; t != nil {
		t.Begin(what)
		defer t.End(what)
	}
	defer func() {
		if r := recover(); r != nil {
			p.panics++
			if p.panics <= 20 {
				// the panic value may carry page text: no escape sequences
				// to the terminal
				fmt.Fprintf(os.Stderr, "engine: panic in %s: %s\n%s\n", what, TerminalSafe(fmt.Sprint(r)), TerminalSafe(trimStack(debug.Stack())))
			}
		}
	}()
	fn()
}

func trimStack(b []byte) string {
	if len(b) > 4000 {
		b = b[:4000]
	}
	return string(b)
}

// shutdown runs on the loop goroutine when the page closes.
func (p *Page) shutdown() {
	p.relShutdown() // popup.go
	p.swShutdown()  // serviceworker.go
	p.bfFlush("masked")
	p.dropFrameBuffers() // framemem.go: a closed page referenced a while longer keeps no frames
	if ds := p.cur; ds != nil {
		p.closeUnload(ds) // closeunload.go: pagehide, visibilitychange, unload (bounded)
		p.safely("close", func() { ds.destroy() })
		p.cur = nil
	}
	p.running.Store(nil)
	p.mu.Lock()
	p.queue.reset()
	p.mu.Unlock()
	if p.ownLoader {
		// every partition's idle and preconnected connections (a shared
		// loader's belong to its owner: Profile.Close closes them)
		p.loader.CloseIdleConnections()
	}
}

// invalidate marks the frame dirty so the next rendering step repaints.
func (p *Page) invalidate() { p.dirty = true }

// Errors returned by Screenshot.
var (
	ErrClosed = errors.New("engine: page closed")
)
