package engine

import (
	"browser/anim"
	"bytes"
	"context"
	"html"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"weak"

	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/internal/csp"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/internal/origin"
	"browser/layout"
	"browser/netload"
	"browser/profile"
	"browser/style"
	"browser/webapi"
)

// docState is everything the engine keeps for one loaded document.
type docState struct {
	sw             swDocState // the document's service worker client (serviceworker.go)
	consoleCount   int        // console messages delivered (top-level document: page-wide)
	consoleDropped bool
	p              *Page
	gen            uint64
	ctx            context.Context
	stopC          context.CancelFunc // cancels ctx
	url            *url.URL
	start          time.Time
	perf           *navTimingData // navigation timing (perftiming.go)

	doc       *dom.Document
	res       *style.Resolver
	anim      *anim.Timeline // CSS animations/transitions (lazily created)
	smil      smilState      // SMIL timeline and SVG image clocks (smil.go)
	pcache    paintCache     // image reductions and SVG rasters (paintcache.go)
	spell     spellState     // spell-checked fields (spellcheck.go)
	ctxMenu   ctxMenuState   // target of the open context menu (contextmenu.go)
	textMode  bool           // text-mode user sheet installed (textgrid.go)
	textTall  *textTall      // text mode: fixed boxes (textgrid_fixed.go)
	cb        docCB          // content blocking (contentblock.go)
	win       scriptWindow
	h         *host
	scripting bool
	// noImages: the user turned images off for this page (sitesettings.go)
	noImages bool
	// jsBlocked: the user's JavaScript tier blocks this document's
	// scripts (blocked, or a third-party frame of a first-party-only
	// page); jsTier is the page's tier when the document was made (a
	// cached document made under another one is not restored); fpOnly:
	// the tier is first-party only, jsSite is this document's site for
	// it; a top-level document counts the scripts its page did not run
	// in scriptsBlocked (sitesettings.go)
	jsBlocked      bool
	jsKnown        bool // scripts can run here unless the setting blocks them
	jsTier         profile.JSTier
	fpOnly         bool
	jsSite         string
	scriptsBlocked atomic.Int32
	scriptsNotify  bool // an OnScriptsBlocked task is queued (loop goroutine)
	removeObs      func()
	ccPart         string // JS code cache partition (webapi_glue.go codeCachePartition)

	// parsing
	parser   *htmlp.Parser
	parsing  bool // parser is active (not closed)
	parseSrc string
	parsePos int
	stream   *docStream // the HTML still arriving (streamparse.go)
	// navStream/navCancel: a streamed navigation response being
	// committed (Page.commit -> loadResponse)
	navStream    *netload.Stream
	navCancel    func()
	parseDone    bool
	aborted      bool
	scriptDepth  int
	deferred     []*pendingScript
	inOrder      []*pendingScript // scripts.go: script-inserted, async=false
	asyncCount   int
	viewSource   bool
	scriptParser bool // parser created by document.open()
	loadBlockers int
	dclFired     bool
	loadFired    bool
	unloaded     bool

	loadFiredAtomic atomic.Bool
	intr            atomic.Value // interrupter of the script window

	// pl bounds the memory of unconsumed preloads (preloadbudget.go)
	pl preloadMem
	// af is the password-manager/autofill state (autofill.go; nil until used)
	af *afDoc
	// openStyles: <style> elements the parser has not closed (styleblock.go)
	openStyles []*dom.Node

	// subresources
	preloads map[preloadKey]*future
	// linkPreloads: the request each <link rel=preload/modulepreload>
	// started (preloadlink.go)
	linkPreloads map[*dom.Node]linkPreloadState
	// preloadTakenInteg: the integrity metadata of the preload the last
	// consumer without metadata took (sri.go takePreloadInteg)
	preloadTakenInteg string
	// hints: origins of <link rel=preconnect/dns-prefetch> and Link
	// header hints already started (hints.go), with their kind
	hints map[string]bool
	// preloadNoCompile: the preload being started is for a module
	// script (no early classic compile, scripts.go)
	preloadNoCompile bool
	// renderBlockScripts counts blocking=render module scripts whose
	// graph is being fetched (modgraph.go)
	renderBlockScripts int
	// corsPreloads are the CORS-mode speculative fetches (scripts.go)
	corsPreloads map[corsPreloadKey]*corsPreload
	sheets       map[*dom.Node]*sheetLoad
	imports      map[*css.ImportRule]*sheetLoad
	// sheetProv maps every style sheet object parsed from a fetched
	// response (<link> and @import) to its load, whose provenance
	// (recorded when the response arrived) decides CSSOM cssRules access
	sheetProv map[*css.Stylesheet]*sheetLoad
	// svgImageDocs are the SVG documents loaded as images (restricted
	// resource mode, engine/images.go)
	svgImageDocs map[*dom.Document]bool
	srcMedia     map[string]css.MediaQueryList // parsed <source media> (sourceMedia, images.go)
	svgRes       map[string]*svgResEntry       // external SVG resource documents by URL (svgres.go)
	importScan   bool
	fontsSeen    map[string]bool
	fontScan     bool
	wfonts       *docFonts // web fonts and the document font database (webfonts.go)
	images       map[string]*imgEntry
	imgNodes     map[*dom.Node]string
	imgByKey     map[string]map[*dom.Node]struct{} // imgNodes by request key (imgnode.go)
	imgPending   map[*dom.Node]string              // pending image requests (imageKey) of <img> elements
	lazy         lazyState                         // deferred loading=lazy images (lazyimg.go)
	owner        *nodeOwner                        // the document's identity in node user data (imgnode.go)
	resCount     int
	resBytes     int64
	resGen       uint64
	animGen      uint64 // the resGen bumps made by animated styles (render.go)
	loadGen      uint64 // subresource arrivals read at paint time (tile cache)
	imgGen       uint64 // the resGen bumps made by <img> display changes (images.go imgChanged)
	imgDirty     []*dom.Node
	imgDirtyAll  bool // too many imgDirty: lay out from scratch
	treeImg      uint64
	fontGen      uint64   // the resGen bumps made by web font changes (webfonts.go fontsChanged)
	fontFams     []string // the font families whose faces those changed
	fontFamsAll  bool     // a change of unknown or too many families: lay out from scratch
	treeFont     uint64

	pdf *pdfViewer // the built-in PDF viewer of this document (pdfview.go)
	rd  docReader  // reader view: article probe, reader document (reader.go)
	xl  xlDoc      // in-page translation (translate.go)

	// animated images
	anims       []*imgEntry
	animPixels  atomic.Int64 // decoded frame pixels (budget, worker goroutines)
	animRect    geom.Rect    // pending repaint region (document coordinates)
	animOff     []geom.Rect  // frames changed outside the viewport: cached tiles to invalidate (anim.go)
	animFull    bool         // pending full repaint
	animPending bool
	paintGen    uint64 // bumped by renderStep for a nested document's animations (vpcache.go FrameState)
	mem         docMem // decoded image/font bytes charged (imagebudget.go)

	paintExclude map[*dom.Node]bool // temporarily skips elements while capturing compositor animation backdrops (companim.go)

	// layout cache
	tree       *layout.Tree
	treeVer    uint64
	treeRes    uint64
	treeAnim   uint64 // animGen of tree
	treeSheets uint64 // sheetGen of tree
	treeVP     layout.Viewport
	// style generations the tree was built from (style.Resolver.Settle):
	// a Version change that leaves both unchanged (an element state
	// change no style depends on) keeps the tree
	treeStyleL, treeStyleP uint64
	layouts                int // layout passes (layout.Relayout calls; tests)
	// sheetGen counts changes of the style sheet set (sheetsChanged); it is
	// part of the layout cache key (SetLinkedSheet does not bump
	// doc.Version or resGen)
	sheetGen   uint64
	layoutBusy bool
	frameVer   uint64 // renderVer of the last rendering step
	// liveGen counts the mutation records of connected nodes and the
	// element state changes (renderVer)
	liveGen  uint64
	frameRes uint64

	// viewport + scrolling
	scrollX, scrollY     float64
	elemScroll           map[*dom.Node][2]float64
	elemScrollGen        uint64                        // bumped by element scrolling (tile cache)
	smoothScrolls        map[*dom.Node]*progScrollAnim // active programmatic smooth scrolls (smoothscroll.go)
	wheel                wheelState                    // wheel regions for the compositor (compositor.go)
	restoreScroll        *[2]float64                   // persisted scroll position still to restore (traversal, reload)
	restoreDone          bool                          // restoreScroll was applied or cancelled
	traversal            *histEntry                    // same-document traversal in progress (fireTraversal)
	traversalFragChanged bool
	emptyFrag            bool // url has an empty fragment (setURLFrag)
	fragmentPending      bool

	// input state
	in inputState

	refreshScheduled bool
	autofocus        []*dom.Node // autofocus candidates (autofocus.go)
	autofocusDone    bool
	titleVer         uint64
	histTitle        string // title last recorded in the profile history
	// browserPage: the browser's own text stands in for the response
	// (an archive or file it cannot display): its title is never
	// recorded in the profile history (render.go historyTitled)
	browserPage bool

	// nested browsing contexts
	parent           *docState               // containing document (frames only)
	frameEl          *dom.Node               // frame element in parent (frames only)
	frames           map[*dom.Node]*docState // child frames by frame element
	frameNavs        map[*dom.Node]*frameNav // pending frame navigations
	framesPainted    map[*dom.Node]bool      // frames painted by layout this paint
	frameW, frameH   float64                 // viewport of a frame (CSS px)
	renderThrottled  bool                    // hidden cross-origin frame: no animation frames (framethrottle.go)
	blockingParent   bool                    // holds a load blocker of parent
	srcdocText       *string                 // srcdoc source (reload)
	sandbox          sandboxFlags            // active sandboxing flags (frame attribute + inherited)
	org              origin.Origin           // effective origin, fixed at creation (see newDocIn)
	addrSpace        netload.AddressSpace    // IP address space, fixed at creation/commit (addrspace.go)
	lastActivation   time.Time               // last activation notification (user activation, engine/activation.go)
	closeActivation  time.Time               // lastActivation consumed by a cancelable dialog cancel (dialogEscape)
	stickyActivation bool                    // the document ever had user activation (autoplay policy, media.go)
	stickyBeforeNav  bool                    // it replaced a same-origin document that had (activation.go carryActivation)
	autoplay         AutoplayMode            // the page's autoplay setting, read once (top-level documents; autoplay.go)
	autoplayKnown    bool                    // autoplay is set
	shownAt          time.Time               // end of the first rendering step that laid it out as the top-level document (interstitial input delay, navui.go)
	lastMedia        *dom.Node               // media element whose controls were used last (keyboard shortcuts, media.go)
	mediaDrag        *dom.Node               // media element whose seek bar or volume slider is dragged (media_ui.go)
	opaque           bool                    // org.IsOpaque() (kept for tests and logging)
	unloading        bool                    // in beforeunload, pagehide or unload: no dialogs (navui.go jsDialog)
	bf               docBF                   // main resource facts for the back/forward cache (bfcache.go)
	printMedia       *css.MediaEnv           // while laying out for print: the print media environment (printjob.go)
	printSession     int                     // open print sessions (beforeprint fired, afterprint pending; printjob.go)
	lastPrintReq     time.Time               // last window.print() request (printjob.go)
	printPrev        *printPreviewJob        // the laid-out job of the session's last preview (printjob.go)
	ipage            *internalDoc            // action channel of a top-level internal page (internalchannel.go)
	imedia           *internalMedia          // script-free audio controls on internal pages (internalmedia.go)

	// jsoff: script-free page fix-ups (jsoff.go)
	jsoff jsoffState

	csp docCSP // Content Security Policy (csp.go)
	coi docCOI // COOP/COEP and crossOriginIsolated, fixed at creation (coi.go)
	// cspNextReq: CSP request information for the next fetchSubPrio /
	// fetchCORSPolicy call (withFetchCSP)
	cspNextReq *cspReq
	// evalPrivileged: the next runScriptWith is Page.Eval's (csp.go
	// privilegedRunner)
	evalPrivileged bool
	// ref is the referrer policy and document.referrer (referrer.go)
	ref refState
}

func (p *Page) newDoc(u *url.URL) *docState {
	return p.newDocIn(u, nil, nil, sandboxFlags{}, nil, false)
}

// newChildDoc creates the document of a frame element el of parent.
func (p *Page) newChildDoc(u *url.URL, parent *docState, el *dom.Node, sb sandboxFlags) *docState {
	return p.newDocIn(u, parent, el, sb, nil, false)
}

// newDocIn creates a document. Its effective origin follows HTML's rules:
// about:blank and about:srcdoc inherit the origin (and base URL) of their
// creator (the initiating document, or the parent for frames); data:
// documents, documents of sandboxed frames without allow-same-origin,
// error pages (failed) and internal pages get a fresh opaque origin; every
// other document gets its URL's origin. Sandboxing flags are inherited
// from the parent: a frame nested in a sandboxed document is sandboxed
// at least as strictly.
func (p *Page) newDocIn(u *url.URL, parent *docState, el *dom.Node, sb sandboxFlags, creator *docState, failed bool) *docState {
	if parent != nil && parent.sandbox.on {
		sb = inheritSandbox(parent.sandbox, sb)
	}
	if parent == nil && p.cfg.Sandbox.On {
		// a sandboxed popup: its top-level browsing context keeps the
		// sandboxing flags it inherited from its creator
		sb = parseSandboxTokens(p.cfg.Sandbox.Allow)
	}
	// CSP (csp.go): the response's policies, or a copy of the creator's
	// for local-scheme documents; the sandbox directive of enforced
	// header policies adds to the sandboxing flags
	cspl := p.cspNext
	p.cspNext = nil
	coiNext := p.coiNext // coi.go
	p.coiNext = nil
	var cspPrecursor csp.Self // 'self' of an opaque local document (csp.go cspSelf)
	if !failed && cspInherits(u) {
		src := creator
		if src == nil {
			src = parent
		}
		if src != nil {
			if cspl == nil {
				cspl = src.cspList()
			}
			cspPrecursor = src.cspSelf()
		} else if parent == nil {
			// a window.open popup's first document (about:blank, the
			// initial empty document, blob:) has the opener's policy
			// container (csp.go cspPopupInit)
			if l, self, ok := p.cspPopupInit(); ok {
				if cspl == nil {
					cspl = l
				}
				cspPrecursor = self
			}
		}
	}
	sb = cspSandbox(sb, cspl)
	p.gen++
	base := agentContext(p) // agentapi.go: PageFromContext
	if parent != nil {
		base = parent.ctx
	} else {
		base = p.docUAContext(base, u) // uaidentity.go: the site's browser identity
	}
	ctx, cancel := context.WithCancel(base)
	ctx = withDocBytes(ctx, &docBytes{}) // fetch.go: this document's own byte cap
	arc := archiveOf(base)               // a frame of an opened archive (mhtmlview.go)
	if parent == nil {
		arc, p.archiveNext = p.archiveNext, nil
	}
	if arc != nil {
		ctx = withArchive(ctx, arc)
	}
	scripting := p.cfg.ScriptingEnabled && windowFactory != nil
	// realm: the document gets a script window. A sandboxed frame without
	// allow-scripts still has one (as in browsers: a same-origin parent
	// may use iframe.contentWindow.eval, its builtins and its document),
	// but the document's own scripts, event handler content attributes
	// and javascript: URLs never run (scripting stays disabled).
	realm := scripting
	if sb.on && !sb.scripts {
		scripting = false // sandboxed frame without allow-scripts
	}
	realm0 := realm
	site := p.siteSettings(u, parent)                         // user's JavaScript/images settings (sitesettings.go)
	jsSite, thirdFrame := docJSTier(site, u, parent, creator) // first-party only: a third-party frame runs nothing
	if !site.JavaScript || thirdFrame {
		scripting, realm = false, false
	}
	internal := isInternalPage(u)
	if arc != nil {
		scripting, realm = false, false // a saved snapshot never runs anything
	}
	if internal || failed {
		// internal pages (about:search, about:error), error pages and the
		// form resubmission interstitial (committed at the target URL)
		// never run scripts
		scripting = false
		realm = false
	}
	ctx, cbPage := p.cbDocContext(ctx, u, parent, internal || failed) // contentblock.go
	ds := &docState{
		p: p, gen: p.gen, ctx: ctx, stopC: cancel, url: u, start: time.Now(),
		parent: parent, frameEl: el, sandbox: sb, frameW: 300, frameH: 150,
		frames:     map[*dom.Node]*docState{},
		frameNavs:  map[*dom.Node]*frameNav{},
		scripting:  scripting,
		noImages:   !site.Images,
		jsBlocked:  (!site.JavaScript || thirdFrame) && realm0 && !internal && !failed,
		jsKnown:    realm0 && !internal && !failed,
		jsTier:     site.JSTier,
		fpOnly:     site.JSTier == profile.JSFirstParty,
		jsSite:     jsSite,
		preloads:   map[preloadKey]*future{},
		sheets:     map[*dom.Node]*sheetLoad{},
		imports:    map[*css.ImportRule]*sheetLoad{},
		fontsSeen:  map[string]bool{},
		images:     map[string]*imgEntry{},
		imgNodes:   map[*dom.Node]string{},
		elemScroll: map[*dom.Node][2]float64{},
	}
	trackDoc(ds) // livecount.go
	ds.perf = p.takePerf()
	if !internal && !failed {
		ds.cspSet(cspl)
		ds.csp.precursor = cspPrecursor
	}
	ds.ctx = withCSPDoc(ds.ctx, ds) // the fetch gate's document (csp.go)
	ds.jsoffInit()                  // script-free page fix-ups (jsoff.go)
	ds.in.cb = p.caretBrowse
	doc := dom.NewDocument()
	doc.URL = u.String()
	doc.ContentType = "text/html"
	doc.ScriptingEnabled = ds.scripting
	doc.BaseAllowed = ds.cspBaseAllowed // CSP base-uri (csp.go)
	doc.ReadyState = "loading"
	doc.SetBudget(p.domBudget) // the page's DOM budget (membudget.go)
	ds.doc = doc
	layout.BindPaintBudget(doc, docPaintBudget{weak.Make(ds)})
	if creator == nil {
		creator = parent
	}
	if n := aboutName(u); (n == "blank" || n == "srcdoc") && creator != nil {
		doc.FallbackBaseURL = creator.baseURL().String()
	}
	switch n := aboutName(u); {
	case internal || failed:
		ds.org = origin.NewOpaque()
	case sb.on && !sb.sameOrigin:
		ds.org = origin.NewOpaque()
	case n == "blank" || n == "srcdoc":
		if creator != nil {
			ds.org = creator.org // inherited: same identity, also when opaque
		} else {
			ds.org = origin.NewOpaque()
		}
	default:
		ds.org = origin.FromURL(u) // fresh opaque for data: and other non-tuple URLs
	}
	if ds.org.IsZero() {
		ds.org = origin.NewOpaque()
	}
	ds.addrSpace = docAddrSpace(p.loader, u, creator, internal || failed)
	ds.refInherit(u, creator, internal || failed) // referrer policy (referrer.go)
	ds.opaque = ds.org.IsOpaque()
	ds.coiInit(coiNext, creator, failed) // COOP/COEP, crossOriginIsolated (coi.go)
	if p.docs == nil {
		p.docs = map[uint64]*docState{}
	}
	p.docs[ds.gen] = ds
	p.docsMu.Lock()
	if p.liveDocs == nil {
		p.liveDocs = map[uint64]*docState{}
	}
	p.liveDocs[ds.gen] = ds
	p.docsMu.Unlock()
	ds.res = style.NewResolver(doc)
	ds.cspInstallStyleHooks() // style-src for <style> and style attributes (csp.go)
	// ex/ch/cap/ic units from the document's fonts
	ds.res.Engine.FontRatios = layout.FontRatios(ds.fontDB)
	// style dropped at a resource limit (css customcap.go): console warning
	ds.res.Engine.Warn = func(msg string) {
		if ds.h != nil {
			ds.h.Console("warn", msg)
		}
	}
	ds.chainStyleInterrupt() // Abandon (hang.go)
	ds.res.ForcedDark = p.dark
	ds.applyForcedColors() // mediaprefs.go
	ds.res.SetMedia(ds.mediaEnv())
	ds.installTimeline() // before any style is computed (animations.go)
	ds.cb.page = cbPage
	// sitesettings.go: the first-party tier, at the network
	ds.limitPageScripts()
	ds.cbInit(parent) // content-blocking hiding sheets (contentblock.go)
	ds.textModeInit() // text mode (textgrid.go)
	doc.ActivationHook = ds.activation
	if internal && !failed && parent == nil {
		if ds.ipage = newInternalDoc(u); ds.ipage != nil { // internalchannel.go
			ds.ipageInit()
		}
	}
	doc.OnSelectionChange = func() { p.dirty = true }
	removeMut := doc.AddObserver(ds.onMutation)
	// element state changes (:hover, :focus, ...): the resolver restyles
	// only what depends on them (style/invalidate.go)
	removeState := doc.AddStateObserver(func(n *dom.Node, changed dom.ElementState) {
		if !ds.unloaded {
			ds.res.NoteState(n, changed)
		}
		ds.liveGen++
	})
	ds.removeObs = func() { removeMut(); removeState() }
	ds.h = &host{ds: ds}
	ds.win = nullWindow{doc: doc}
	if realm {
		func() {
			defer func() {
				if r := recover(); r != nil {
					p.console("error", "engine: script window creation failed")
					ds.win = nullWindow{doc: doc}
					ds.scripting = false
					doc.ScriptingEnabled = false
				}
			}()
			if w := windowFactory(ds.h); w != nil {
				ds.win = w
				markIdleDriven(w)
				if in, ok := w.(interrupter); ok {
					ds.intr.Store(in)
				}
			} else {
				ds.scripting = false
				doc.ScriptingEnabled = false
			}
		}()
	}
	return ds
}

func (ds *docState) post(source string, fn func()) bool {
	return ds.p.postGen(source, ds.gen, fn)
}

// onDone runs fn as a task of this document when f completes.
func (ds *docState) onDone(f *future, source string, fn func()) {
	if f.ready() {
		ds.post(source, fn)
		return
	}
	go func() {
		select {
		case <-f.done:
			ds.post(source, fn)
		case <-ds.ctx.Done():
		}
	}()
}

// onDoneOr is onDone for a future whose completion holds resources:
// dropped runs instead of fn (on a worker goroutine, after f completed)
// when fn will not run because the document stopped loading (Page.Stop
// cancels ds.ctx) or its task could not be queued. f must always
// complete (decodeAfter futures do, also when ds.ctx is cancelled).
func (ds *docState) onDoneOr(f *future, source string, fn, dropped func()) {
	go func() {
		select {
		case <-f.done:
			if ds.ctx.Err() == nil && ds.post(source, fn) {
				return
			}
		case <-ds.ctx.Done():
			<-f.done
		}
		dropped()
	}()
}

// current reports whether ds is the active document of its browsing
// context (and, for frames, its ancestors are current too).
func (ds *docState) current() bool {
	if ds.unloaded {
		return false
	}
	if ds.parent == nil {
		return ds.p.cur == ds
	}
	return ds.parent.frames[ds.frameEl] == ds && ds.parent.current()
}

func (ds *docState) baseURL() *url.URL {
	if ds.doc != nil {
		if b := ds.doc.BaseURL(); b != nil {
			return b
		}
	}
	return ds.url
}

func (ds *docState) setURL(u *url.URL) { ds.setURLFrag(u, false) }

// setURLFrag sets the document's URL; emptyFrag marks a URL with an empty
// (non-null) fragment, a bare trailing "#", which *url.URL cannot carry:
// the document URL string keeps the "#".
func (ds *docState) setURLFrag(u *url.URL, emptyFrag bool) {
	ds.url = u
	ds.emptyFrag = emptyFrag && u.Fragment == ""
	ds.doc.URL = ds.urlString()
	if ds.parent == nil {
		ds.p.setURL(ds.doc.URL)
	}
}

// urlString serializes the document's URL, with the "#" of an empty
// fragment.
func (ds *docState) urlString() string {
	if ds.emptyFrag {
		return ds.url.String() + "#"
	}
	return ds.url.String()
}

// emptyFragment reports whether the URL string raw ends in an empty
// fragment (its first "#" is its last character, ignoring the leading and
// trailing C0 controls and spaces and the tabs and newlines the URL parser
// strips).
func emptyFragment(raw string) bool {
	raw = strings.TrimRight(raw, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\x0b\x0c\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f ")
	i := strings.IndexByte(raw, '#')
	return i >= 0 && i == len(raw)-1
}

func (ds *docState) checkpoint() {
	if ds.unloaded || ds.bf.frozen {
		return
	}
	ds.win.PerformMicrotaskCheckpoint()
}

func (ds *docState) interrupt(reason any) {
	ds.p.sec.intrs.Add(1) // afterDialog never clears this interrupt
	if in, ok := ds.intr.Load().(interrupter); ok {
		in.Interrupt(reason)
	}
}

func (ds *docState) cancel() { ds.stopC() }

// stopLoading cancels every pending fetch of the document (goroutine-safe).
func (ds *docState) stopLoading() { ds.stopC() }

// unload fires pagehide/unload, closes the script window and cancels
// every fetch and timer of the document.
func (ds *docState) unload() {
	if ds.unloaded {
		return
	}
	ds.unloading = true // until destroy: the document never runs again
	for _, c := range ds.childFrames() {
		c.unload()
	}
	if !ds.p.unloadExpired.Load() {
		ds.p.safely("unload", func() {
			ds.win.FireLifecycle("pagehide")
			if !ds.p.unloadExpired.Load() {
				ds.win.FireLifecycle("unload")
			}
			if !ds.p.unloadExpired.Load() {
				ds.checkpoint()
			}
		})
	}
	ds.destroy()
}

func (ds *docState) destroy() {
	if ds.unloaded {
		return
	}
	ds.unloaded = true
	ds.smoothScrolls = nil
	ds.in.scrollEvents = nil
	ds.in.scrollEndEvents = nil
	docGone(ds)             // livecount.go
	ds.pdf.close()          // pdfview.go (nil-safe)
	ds.imedia.close()       // internalmedia.go (nil-safe)
	ds.p.captureDocGone(ds) // capture.go: end its captures and prompts
	// storageaccess.go: withdraw its Storage Access prompt
	ds.p.storageAccessDocGone(ds)
	ds.p.clipboardReadDocGone(ds) // clipboard_perm.go
	ds.p.notificationsDocGone(ds) // notifications.go
	ds.p.gpuDocGone(ds)           // gpupolicy.go
	ds.p.hwvDocGone(ds)           // hwvpolicy.go
	ds.p.paintDocGone(ds)         // paintgone.go
	for _, c := range ds.frames {
		if c != nil {
			c.destroy()
		}
	}
	for el, nav := range ds.frameNavs {
		nav.cancel()
		delete(ds.frameNavs, el)
	}
	delete(ds.p.docs, ds.gen)
	ds.p.docsMu.Lock()
	delete(ds.p.liveDocs, ds.gen)
	ds.p.docsMu.Unlock()
	if ds.p.focusDoc == ds {
		ds.p.focusDoc = nil
	}
	ds.stopC()
	if ds.parser != nil {
		ds.parser.Stop()
	}
	if ds.removeObs != nil {
		ds.removeObs()
	}
	ds.smilDestroy()
	ds.cbDestroy() // contentblock_proc.go
	layout.UnbindPaintBudget(ds.doc)
	ds.releaseMemBudgets()
	ds.p.safely("window close", ds.win.Close)
	ds.win = nullWindow{doc: ds.doc}
	ds.tree = nil
}

// ---------------------------------------------------------------------------
// Loading

// loadResponse turns a navigation response into a document.
func (ds *docState) loadResponse(resp *netload.Response) {
	ct := resp.ContentType
	if ds.viewSource {
		src, _ := resp.Text()
		ds.loadString(plainTextPage("view-source:"+ds.url.String(), src), ds.url)
		return
	}
	header := resp.ContentTypeHeader()
	ds.linkHeaderHints(resp)              // Link: rel=preconnect / dns-prefetch (hints.go)
	ds.notePermissionsPolicy(resp.Header) // permpolicy.go
	ds.xlNoteResponse(resp)               // translate_lang.go: Content-Language
	switch {
	case ds.parent == nil && isMHTMLFile(resp):
		if da := archiveOf(ds.ctx); da != nil {
			ds.loadArchiveMain(da) // mhtmlview.go
		} else {
			ds.browserPage = true
			ds.loadString(`<!DOCTYPE html><html lang="`+html.EscapeString(i18n.Current().Tag())+`"><title>`+html.EscapeString(i18n.T("doc.archive_title", "Cannot open archive"))+`</title><body style="font-family:sans-serif;padding:2em"><h1>`+html.EscapeString(i18n.T("doc.archive_heading", "This saved page cannot be opened"))+`</h1><p>`+html.EscapeString(i18n.T("doc.archive_body", "The file is not a valid MHTML archive, or it is too large."))+`</p></body>`, ds.url)
		}
	case isMHTMLFile(resp):
		// an archive in a frame is not opened (nor read as HTML: sniffing
		// could find markup in it): archives open as top-level documents
		ds.loadString(`<!DOCTYPE html><title>Saved page</title>`, ds.url)
	case isXMLDocMIME(ct):
		ds.loadXML(resp, ct) // xmldoc.go
	case (ct == "" || ct == "text/html") && ds.navStream != nil:
		ds.loadStream(resp, ds.navStream, ds.navCancel) // streamparse.go
	case ct == "" || ct == "text/html":
		src, enc, err := netload.DecodeHTMLParent(resp.Body, header, ds.parentEncoding(), ds.url.Scheme == "file")
		if err != nil {
			src, enc = netload.DecodeUTF8(resp.Body), "UTF-8"
		}
		ds.doc.CharacterSet = enc
		ds.loadString(src, ds.url)
	case isPDFMIME(ct) && !ds.viewSource:
		ds.loadPDF(resp) // pdfview.go
	case strings.HasPrefix(ct, "image/"):
		ds.loadString(`<!DOCTYPE html><html><head><title>`+html.EscapeString(lastPathSegment(ds.url))+
			`</title><style>body{margin:0;background:#222;min-height:100vh;display:flex;align-items:center;justify-content:center}img{max-width:100%}</style></head><body><img src="`+
			html.EscapeString(ds.url.String())+`"></body></html>`, ds.url)
	case strings.HasPrefix(ct, "text/") || ct == "application/json" || ct == "application/javascript" ||
		ct == "application/xml" || strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml"):
		var src string
		if ct == "application/json" || ct == "text/json" || strings.HasSuffix(ct, "+json") {
			// JSON is always UTF-8, whatever the charset parameter says
			src = netload.DecodeUTF8(bytes.TrimPrefix(resp.Body, []byte("\xef\xbb\xbf")))
		} else if ct == "text/css" {
			src, _ = resp.Text()
		} else {
			src, ds.doc.CharacterSet = netload.DecodeTextWithName(resp.Body, resp.Charset)
		}
		ds.loadString(plainTextPage(lastPathSegment(ds.url), src), ds.url)
	default:
		ds.browserPage = true
		ds.loadString(`<!DOCTYPE html><html lang="`+html.EscapeString(i18n.Current().Tag())+`"><title>`+html.EscapeString(i18n.T("doc.cannot_display_title", "Cannot display"))+`</title><body style="font-family:sans-serif;padding:2em"><h1>`+html.EscapeString(i18n.T("doc.cannot_display", "Cannot display this file"))+`</h1><p>`+
			html.EscapeString(i18n.T("doc.cannot_display_body", "{type}, {size}.", "type", ct, "size", i18n.Bytes(len(resp.Body))))+`</p></body>`, ds.url)
	}
}

func plainTextPage(title, src string) string {
	return `<!DOCTYPE html><html><head><title>` + html.EscapeString(title) +
		`</title></head><body style="margin:8px"><pre style="white-space:pre-wrap;word-wrap:break-word;font-family:monospace">` +
		html.EscapeString(src) + `</pre></body></html>`
}

func lastPathSegment(u *url.URL) string {
	p := u.Path
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	if p == "" {
		return u.String()
	}
	return p
}

const parseChunk = 64 << 10

// setParser tells the script window about the active parser
// (document.write).
func (ds *docState) setParser() {
	ds.res.StyleOpen = ds.styleOpen // styleblock.go
	ds.flushOpenStyles()
	if ps, ok := ds.win.(interface{ SetParser(*htmlp.Parser) }); ok {
		ps.SetParser(ds.parser)
	}
}

func newScriptParser(ds *docState) *htmlp.Parser {
	return htmlp.NewParser(htmlp.ParseOptions{
		URL:              ds.url.String(),
		ScriptingEnabled: ds.scripting,
		OnScript:         ds.onScript,
		Document:         ds.doc,
	})
}

// loadString parses src (UTF-8 HTML) into the document, in chunks posted as
// tasks so timers, input and rendering interleave with parsing.
func (ds *docState) loadString(src string, u *url.URL) {
	ds.parser = htmlp.NewParser(htmlp.ParseOptions{
		URL:              u.String(),
		ScriptingEnabled: ds.scripting,
		OnScript:         ds.onScript,
		Document:         ds.doc,
	})
	ds.parsing = true
	ds.parseSrc = src
	ds.setParser()
	ds.preloadScan(src)
	ds.post("networking", ds.parseStep)
}

func (ds *docState) parseStep() {
	if ds.stream != nil {
		ds.stream.queued = false
	}
	if ds.unloaded || ds.aborted || ds.parseDone || ds.p.closing.Load() {
		return
	}
	defer ds.flushOpenStyles() // <style> elements the chunk closed (styleblock.go)
	waiting := ds.streamWaiting()
	if avail := len(ds.parseSrc); ds.parsePos < avail {
		end := ds.parsePos + parseChunk
		switch {
		case end < avail:
			end = chunkEnd(ds.parseSrc, ds.parsePos, end)
		case waiting:
			// more is coming: stop after the last complete tag (chunkEnd)
			i := strings.LastIndexByte(ds.parseSrc[ds.parsePos:], '>')
			if i < 0 {
				return // streamData queues the next step
			}
			end = ds.parsePos + i + 1
		default:
			end = avail
		}
		chunk := ds.parseSrc[ds.parsePos:end]
		ds.parsePos = end
		ds.p.safely("parser", func() { ds.parser.Write(chunk) })
		if ds.unloaded || ds.aborted {
			return
		}
		ds.jsoffFlush(false) // jsoff.go
	}
	if ds.parsePos < len(ds.parseSrc) {
		if ds.stream != nil {
			ds.queueParse()
		} else {
			ds.post("networking", ds.parseStep)
		}
		return
	}
	if waiting {
		return
	}
	ds.p.safely("parser close", func() { ds.parser.Close() })
	ds.parseSrc = ""
	ds.finishParsing()
}

// chunkEnd picks where a parse chunk ending near end should stop: right
// after a '>' (so tags and attribute values are not split: the html
// tokenizer loses content when a chunk ends inside a quoted attribute
// value, see html/TODO.md), else at a UTF-8 sequence boundary.
func chunkEnd(src string, start, end int) int {
	lo := end - parseChunk/2
	if lo < start {
		lo = start
	}
	if i := strings.LastIndexByte(src[lo:end], '>'); i >= 0 && lo+i+1 > start {
		return lo + i + 1
	}
	for end > start && end < len(src) && src[end]&0xC0 == 0x80 {
		end--
	}
	if end == start {
		end = min(start+parseChunk, len(src))
	}
	return end
}

// abortParsing implements Stop during parsing.
func (ds *docState) abortParsing() {
	if ds.parseDone || ds.parser == nil {
		return
	}
	ds.aborted = true
	ds.parser.Stop()
	ds.parsing = false
	ds.parseDone = true
	ds.parseSrc = ""
	if ds.stream != nil {
		ds.stream.done = true // the fetch ends with ds.ctx (streamparse.go)
		ds.stream.releaseScanText(true)
	}
	ds.doc.SetReadyState("complete")
	ds.loadFired = true
	ds.loadFiredAtomic.Store(true)
	ds.fontsEnvironmentReady()
	ds.flushOpenStyles()
}

// finishParsing runs "the end": readyState=interactive, deferred scripts,
// DOMContentLoaded, then the load event once all blockers finished.
func (ds *docState) finishParsing() {
	if ds.parseDone {
		return
	}
	ds.parseDone = true
	ds.parsing = false
	ds.cspFlushStyles()
	ds.jsoffParsed() // jsoff.go
	ds.setReadyState("interactive")
	ds.runDeferred()
}

func (ds *docState) setReadyState(s string) {
	ds.doc.SetReadyState(s)
	ev := dom.NewEvent("readystatechange", false, false)
	ev.IsTrusted = true
	ds.win.DispatchEvent(&ds.doc.Node, ev)
}

func (ds *docState) afterDeferred() {
	if ds.dclFired || ds.unloaded {
		return
	}
	ds.dclFired = true
	ds.win.FireLifecycle("DOMContentLoaded")
	ds.checkpoint()
	if ds.restoreScroll != nil || ds.restoreDone {
		ds.updateTarget() // a traversal or reload restores its scroll position instead
	} else if ds.fragmentPending || ds.url.Fragment != "" {
		ds.scrollToFragment()
	}
	ds.readerProbe() // reader.go: article detection
	ds.checkLoad()
}

func (ds *docState) addBlocker() {
	if !ds.loadFired {
		ds.loadBlockers++
	}
}

func (ds *docState) removeBlocker() {
	if ds.loadFired {
		return
	}
	if ds.loadBlockers > 0 {
		ds.loadBlockers--
	}
	ds.checkLoad()
}

func (ds *docState) checkLoad() {
	if ds.loadFired || !ds.dclFired || ds.loadBlockers > 0 || ds.asyncCount > 0 || ds.unloaded {
		return
	}
	if ds.discoverFonts() {
		return // web fonts the first layout needs delay the load event
	}
	ds.loadFired = true
	ds.loadFiredAtomic.Store(true)
	ds.fontsEnvironmentReady()
	ds.setReadyState("complete")
	ds.win.FireLifecycle("load")
	ds.checkpoint()
	ds.schedulePreloadSweep() // unconsumed preloads expire (preloadbudget.go)
	ds.win.FireLifecycle("pageshow")
	ds.checkpoint()
	ds.readerProbe() // reader.go: content built by script
	ds.jsoffLoaded() // jsoff.go: empty-shell check with styles
	if ds.restoreScroll != nil {
		// not restored while loading (the document was too short): now,
		// clamped
		ds.updateTarget()
		r := ds.restoreScroll
		ds.restoreScroll, ds.restoreDone = nil, true
		ds.scrollTo(r[0], r[1])
	} else if ds.restoreDone {
		// restored early, or cancelled by the user's scrolling
	} else if ds.url.Fragment != "" {
		ds.scrollToFragment()
	}
	if ds.parent == nil && ds.current() {
		ds.p.setLoading(false)
		ds.afLoaded() // password manager: pending offer, key icon (autofill.go)
	}
	if ds.parent != nil {
		ds.parent.frameLoaded(ds)
	}
	ds.p.invalidate()
}

// nextWake reports when the document needs the loop to wake up without
// an external event (none currently; timers come from the window).
func (ds *docState) nextWake() (time.Duration, bool) {
	d, ok := ds.smilWake()
	if f, fok := ds.fontWake(); fok && (!ok || f < d) {
		d, ok = f, true // a font-display period ends (webfonts.go)
	}
	if ds.in.caretVisible() {
		if c := caretBlink - time.Since(ds.in.blinkStart)%caretBlink; !ok || c < d {
			d, ok = c, true
		}
	}
	return d, ok
}

// ---------------------------------------------------------------------------
// Fragments, hashchange, popstate

func (ds *docState) fragmentTarget() *dom.Node {
	frag := ds.url.Fragment
	if frag == "" {
		return nil
	}
	if n := ds.doc.GetElementByID(frag); n != nil {
		return n
	}
	var found *dom.Node
	ds.doc.Walk(func(n *dom.Node) bool {
		if found != nil {
			return false
		}
		if n.IsHTMLElement("a") {
			if v, ok := n.GetAttribute("name"); ok && v == frag {
				found = n
				return false
			}
		}
		return true
	})
	return found
}

func (ds *docState) scrollToFragment() {
	frag := ds.url.Fragment
	if ds.pdf != nil && ds.pdf.scrollToFragment(frag) { // #page=N (pdfview.go)
		return
	}
	if frag == "" || strings.EqualFold(frag, "top") {
		ds.doc.SetTarget(nil)
		if frag != "" || ds.emptyFrag { // "#" and "#top": the top of the document
			ds.scrollViewportOpts(0, 0, true, true, false, webapi.ScrollBehaviorAuto)
		}
		return
	}
	n := ds.fragmentTarget()
	ds.doc.SetTarget(n)
	if n == nil {
		ds.fragmentPending = !ds.parseDone
		return
	}
	ds.fragmentPending = false
	ds.scrollIntoView(n)
}

func (ds *docState) fireHashChange(oldURL, newURL string) {
	ds.post("dom-manipulation", func() {
		if hc, ok := ds.win.(interface{ FireHashChange(oldURL, newURL string) }); ok {
			hc.FireHashChange(oldURL, newURL)
			return
		}
		ev := dom.NewEvent("hashchange", false, false)
		ev.Interface = "HashChangeEvent"
		ev.Detail = &HashDetail{OldURL: oldURL, NewURL: newURL}
		ds.dispatch(nil, ev)
	})
}

// fireTraversal handles a same-document history traversal (HTML
// "update document for history step application"): popstate, then
// "restore persisted state" (restoreTraversal), then hashchange when the
// fragment changed.
func (ds *docState) fireTraversal(e *histEntry, oldURL *url.URL, oldEmptyFrag bool) {
	fragChanged := (oldURL.Fragment != e.url.Fragment || oldEmptyFrag != e.emptyFrag) && sameDocURL(oldURL, e.url)
	oldStr, newStr := oldURL.String(), e.url.String()
	if oldEmptyFrag {
		oldStr += "#"
	}
	if e.emptyFrag {
		newStr += "#"
	}
	if ps, ok := ds.win.(interface{ FirePopStateURL(state any, url string) }); ok {
		// the webapi window calls back RestorePersistedState right after
		// popstate; ds.url is already the entry's URL, so it sees no
		// fragment change and leaves hashchange to us
		ds.traversal, ds.traversalFragChanged = e, fragChanged
		ps.FirePopStateURL(e.state, newStr)
		if ds.traversal == e {
			// the window did not call back (closed, or no hook): restore now
			ds.traversal = nil
			ds.restoreTraversal(e, "auto", fragChanged)
		}
		if fragChanged {
			ds.fireHashChange(oldStr, newStr)
		}
		return
	}
	{
		ev := dom.NewEvent("popstate", true, false)
		ev.IsTrusted = true
		ev.Interface = "PopStateEvent"
		ev.Detail = e.state
		ds.win.DispatchEvent(nil, ev)
	}
	ds.restoreTraversal(e, "auto", fragChanged)
	if fragChanged {
		ds.fireHashChange(oldStr, newStr)
	}
}

// restoreTraversal is HTML "restore persisted state" for a same-document
// traversal to e: with scrollRestoration "auto" the entry's persisted
// scroll position is restored; without one (or with "manual") a changed
// fragment is scrolled to. :target follows the entry's fragment, as in
// Chromium and Firefox.
func (ds *docState) restoreTraversal(e *histEntry, mode string, fragChanged bool) {
	if mode != "manual" && e.scrollSaved {
		ds.updateTarget()
		ds.scrollViewportOpts(e.scrollX, e.scrollY, true, true, false, webapi.ScrollBehaviorAuto)
		return
	}
	if fragChanged {
		ds.scrollToFragment()
		return
	}
	if mode != "manual" {
		ds.scrollViewportOpts(e.scrollX, e.scrollY, true, true, false, webapi.ScrollBehaviorAuto)
	}
}

// tryRestoreScroll restores the persisted scroll position of a traversal
// or reload as soon as the document is tall (and wide) enough to reach it
// without clamping, as Chromium does: called after each layout while the
// document loads; the load event restores what is left, clamped.
func (ds *docState) tryRestoreScroll(t *layout.Tree) {
	r := ds.restoreScroll
	if r == nil || ds.unloaded || t == nil {
		return
	}
	vp := ds.viewport()
	w, h := t.DocumentSize()
	if h-vp.H < r[1] || (r[0] > 0 && w-vp.W < r[0]) {
		return // not tall enough yet: retry after the next layout
	}
	ds.restoreScroll, ds.restoreDone = nil, true
	ds.updateTarget()
	ds.scrollTo(r[0], r[1])
}

// cancelRestoreScroll drops a pending scroll restoration: the user
// scrolled the document before it could be applied.
func (ds *docState) cancelRestoreScroll() {
	if ds.restoreScroll != nil {
		ds.restoreScroll, ds.restoreDone = nil, true
	}
}

// updateTarget sets the document's target element (:target) from its
// URL's fragment without scrolling.
func (ds *docState) updateTarget() {
	if f := ds.url.Fragment; f == "" || strings.EqualFold(f, "top") {
		ds.doc.SetTarget(nil)
		return
	}
	ds.doc.SetTarget(ds.fragmentTarget())
}

// ---------------------------------------------------------------------------
// Mutations

// renderVer is a version of what the document renders: it moves with
// every doc.Version bump except those of nodes outside the document
// (mutations of disconnected subtrees, fresh clones, adoption), which
// cannot change layout or pixels. Rendering steps and the layout cache
// compare it instead of doc.Version, so a script that builds detached
// DOM in many short tasks does not get a full rendering step (style,
// layout, paint) after each of them.
func (ds *docState) renderVer() uint64 {
	return ds.liveGen + ds.doc.UnrecordedVersion()
}

// onMutation is the document observer: it starts loads for dynamically
// inserted scripts, stylesheets, images and <style> elements and marks the
// frame dirty.
func (ds *docState) onMutation(m dom.MutationRecord) {
	if ds.unloaded {
		return
	}
	// first, before anything below can mutate the document again: the
	// resolver drops just the styles this record can affect
	ds.res.NoteMutation(m)
	if ds.tree != nil {
		ds.tree.NoteMutation(m) // incremental layout (layout/incremental.go)
	}
	// a mutation of a node outside the document (a framework building a
	// subtree before inserting it: React's render phase, in 5 ms slices
	// between MessageChannel tasks) cannot change what is rendered: it
	// does not ask for a rendering step (renderVer)
	if t := m.Target; t == nil || t.IsConnected() {
		ds.liveGen++
		ds.p.dirty = true
	}
	ds.cbMutation(m)   // content-blocking hiding sheets (contentblock.go)
	ds.undoMutation(m) // contenteditable undo history (editundo.go)
	switch m.Type {
	case dom.MutationChildList:
		for _, n := range m.AddedNodes {
			ds.nodeInserted(n)
		}
		for _, n := range m.RemovedNodes {
			ds.nodeRemoved(n)
		}
		if t := m.Target; t != nil && t.Type == dom.ElementNode {
			ds.childrenChanged(t)
			if t.IsHTMLElement("picture") && t.IsConnected() {
				ds.pictureChildrenChanged(m)
			}
		}
	case dom.MutationCharacterData:
		if t := m.Target; t != nil && t.Parent != nil {
			ds.childrenChanged(t.Parent)
		}
	case dom.MutationAttributes:
		ds.attrChanged(m.Target, m.AttributeName)
	}
}

func (ds *docState) nodeInserted(root *dom.Node) {
	if root == nil || !root.IsConnected() {
		return
	}
	if root.Type == dom.ElementNode && len(ds.csp.stylePending) > 0 {
		ds.cspFlushStyles() // the parser moved past a <style> (csp.go)
	}
	count := 0
	// shadow-including: a host connected with an existing shadow tree
	// brings its <link rel=stylesheet>, <style>, scripts and frames along
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		count++
		if count > 200000 || n.Type != dom.ElementNode {
			return n.Type == dom.DocumentFragmentNode && count <= 200000
		}
		if ds.jsoff.lazy {
			ds.jsoffNote(n) // lazy images with scripts blocked (jsoff.go)
		}
		if !ds.autofocusDone {
			ds.noteAutofocus(n)
		}
		if n.Namespace == dom.NamespaceHTML {
			switch n.LocalName {
			case "script":
				if !n.ParserInserted() {
					ds.prepareScript(n, false)
				}
			case "link":
				ds.linkChanged(n)
			case "img":
				ds.updateImage(n)
			case "style":
				ds.styleChanged()
				ds.cspStyleNoted(n) // csp.go
			case "meta":
				if v, _ := n.GetAttribute("http-equiv"); strings.EqualFold(v, "refresh") {
					ds.metaRefresh(n)
				} else if strings.EqualFold(strings.TrimSpace(v), "content-security-policy") {
					ds.cspMeta(n) // csp.go
				}
				ds.refMeta(n) // <meta name=referrer> (referrer.go)
			case "template":
				return false
			case "iframe", "frame":
				ds.frameInserted(n)
			case "embed", "object":
				if isPDFEmbed(n) { // the PDF viewer (pdfview.go)
					ds.frameInserted(n)
				}
			}
		} else if n.Namespace == dom.NamespaceSVG {
			switch n.LocalName {
			case "style":
				ds.styleChanged()
				ds.cspStyleNoted(n) // csp.go
			case "script":
				if !n.ParserInserted() {
					ds.prepareScript(n, false)
				}
			case "use":
				ds.useChanged(n) // external sprite (svgres.go)
				ds.smilNoteInserted(n)
			default:
				ds.smilNoteInserted(n)
			}
		}
		return true
	})
	if ds.fragmentPending && ds.url.Fragment != "" {
		if t := ds.fragmentTarget(); t != nil {
			ds.post("rendering", ds.scrollToFragment)
			ds.fragmentPending = false
		}
	}
}

func (ds *docState) nodeRemoved(root *dom.Node) {
	if root == nil {
		return
	}
	count := 0
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		count++
		if n.Type != dom.ElementNode || count > 200000 {
			return n.Type == dom.DocumentFragmentNode && count <= 200000
		}
		switch {
		case n.IsHTMLElement("link"):
			if sl := ds.sheets[n]; sl != nil {
				delete(ds.sheets, n)
				ds.res.SetLinkedSheet(n, nil)
				if !sl.applied {
					sl.applied = true
					ds.removeBlocker()
				}
			}
		case n.IsHTMLElement("style"):
			ds.styleChanged()
		case n.IsHTMLElement("img"):
			ds.parkImg(n) // the element keeps its current request (imgnode.go)
			delete(ds.imgPending, n)
			delete(ds.lazy.pending, n)
		case isFrameElement(n) || ds.frames[n] != nil: // an <embed> no longer showing a PDF too
			ds.frameRemoved(n)
		}
		if ds.anim != nil {
			ds.anim.Forget(n) // removal cancels its animations
		}
		delete(ds.elemScroll, n)
		return true
	})
	ds.in.nodeRemoved(ds, root)
}

func (ds *docState) childrenChanged(t *dom.Node) {
	switch {
	case t.IsHTMLElement("style") || t.Namespace == dom.NamespaceSVG && t.LocalName == "style":
		ds.styleChanged()
		ds.cspStyleNoted(t) // csp.go
	case t.IsHTMLElement("script") && !t.ParserInserted() && !t.ScriptAlreadyStarted() && t.IsConnected():
		ds.prepareScript(t, false)
	}
}

func (ds *docState) attrChanged(n *dom.Node, name string) {
	if n == nil || !n.IsConnected() {
		return
	}
	switch {
	case n.IsHTMLElement("img") && (name == "src" || name == "srcset" || name == "sizes" || name == "referrerpolicy"):
		ds.updateImage(n)
	case n.IsHTMLElement("meta") && (name == "name" || name == "content"):
		ds.refMeta(n) // <meta name=referrer> (referrer.go)
	case n.IsHTMLElement("source") && pictureSourceAttr(name) && n.Parent != nil && n.Parent.IsHTMLElement("picture"):
		ds.pictureSourcesChanged(n.NextSibling) // relevant mutation of the imgs after it
	case n.IsHTMLElement("img") && name == "loading" && ds.lazyDeferred(n):
		if v, _ := n.GetAttribute("loading"); !strings.EqualFold(strings.TrimSpace(v), "lazy") {
			ds.startLazy(n) // no longer lazy (lazyimg.go)
		}
	case n.IsHTMLElement("link") && (name == "href" || name == "rel" || name == "media" || name == "disabled" ||
		name == "as" || name == "crossorigin" || name == "type"):
		ds.linkChanged(n)
	case n.IsHTMLElement("script") && name == "src" && !n.ParserInserted() && !n.ScriptAlreadyStarted():
		ds.prepareScript(n, false)
	case n.IsHTMLElement("style") && (name == "media" || name == "type"):
		ds.styleChanged()
	case n.Namespace == dom.NamespaceSVG && n.LocalName == "use" && name == "href":
		ds.useChanged(n) // external sprite (svgres.go)
	case isFrameElement(n) && (name == "src" || name == "srcdoc" || name == "data" && n.IsHTMLElement("object")):
		if ds.frames[n] == nil {
			ds.frameInserted(n)
		} else {
			ds.frameNavigateFromAttrs(n, false)
		}
	}
}

// ---------------------------------------------------------------------------
// Viewport

// viewport returns the CSS viewport.
func (ds *docState) viewport() layout.Viewport {
	p := ds.p
	if ds.parent != nil {
		vp := layout.Viewport{W: ds.frameW, H: ds.frameH, DPR: p.dpr, ClassicScrollbars: p.cfg.ClassicScrollbars, OverlayScrollbars: p.vv.on}
		if ds.frameEl != nil {
			// <iframe scrolling=no>: no scrollbars (user scrolling is
			// disabled in viewportUserScrollable)
			v, _ := ds.frameEl.GetAttribute("scrolling")
			vp.NoScrollbars = strings.EqualFold(strings.TrimSpace(v), "no")
		}
		return vp
	}
	// a mobile viewport has overlay scrollbars, as in mobile browsers:
	// none drawn and no space taken (viewport.go), on the viewport and
	// on scroll containers (and in frames, above). Headless / full-page
	// capture also hides the viewport scrollbar (NoScrollbars).
	noSB := p.vv.on || p.cfg.NoScrollbars || p.captureNoScrollbars
	return layout.Viewport{W: float64(p.devW) / p.dpr, H: float64(p.devH) / p.dpr, DPR: p.dpr, ClassicScrollbars: p.cfg.ClassicScrollbars, NoScrollbars: noSB, OverlayScrollbars: p.vv.on}
}

func (ds *docState) mediaEnv() css.MediaEnv {
	if ds.printMedia != nil {
		return *ds.printMedia
	}
	vp := ds.viewport()
	// prefers-color-scheme: the user's theme, or dark in forced dark mode
	// (colorscheme.go)
	env := css.MediaEnv{Width: vp.W, Height: vp.H, DPR: ds.p.cssDPR(), NoScripting: !ds.scripting, PrefersDark: ds.p.prefersDarkScheme()}
	if si, ok := ds.p.screenCSS(); ok { // screen.go: device-width/height
		env.ScreenWidth, env.ScreenHeight = float64(si.Width), float64(si.Height)
	}
	ds.p.mediaPrefs.apply(&env) // mediaprefs.go
	ds.touchMedia(&env)         // touch.go
	return env
}

func (ds *docState) viewportChanged() {
	ds.res.SetMedia(ds.mediaEnv())
	ds.tree = nil
	for n := range ds.imgNodes {
		if n.HasAttribute("srcset") || inPictureWithSource(n) {
			ds.updateImage(n)
		}
	}
	ev := dom.NewEvent("resize", false, false)
	ev.IsTrusted = true
	ds.post("rendering", func() { ds.win.DispatchEvent(nil, ev) })
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [24]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		b[pos] = '-'
	}
	return string(b[pos:])
}
