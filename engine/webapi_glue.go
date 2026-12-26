package engine

import (
	"image"
	"strings"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/internal/origin"
	"browser/netload"
	"browser/profile"
	"browser/webapi"
)

// The webapi glue: the engine's script window is a *webapi.Window whose
// Host is the engine's per-document host.

func init() {
	windowFactory = newWebWindow
	AdaptEvent = adaptEvent
}

type webWindow struct {
	*webapi.Window
	h *host
}

func newWebWindow(h *host) scriptWindow {
	p := h.ds.p
	ds := h.ds
	ds.ccPart = ds.codeCachePartition()
	swReg, swClient := ds.swWindowOptions() // serviceworker.go
	ua := ds.docUA()
	opts := webapi.Options{
		TimeLimit:          p.cfg.ScriptTimeLimit,
		UserAgent:          ua,         // uaidentity.go: the site's browser identity, desktop site
		DevicePixelRatio:   p.cssDPR(), // viewport.go: without the page scale
		CodeCachePartition: ds.ccPart,
		StorageNamespace:   p.cfg.Profile.Namespace(), // private and container profiles (profile/containers.go)
		// fetch/XHR sign-in prompts (httpauth.go); the document's
		// content-blocking page, so that the blocker judges (and counts)
		// the window's requests for this very page (contentblock.go)
		// (and the document's User-Agent: uaidentity.go)
		NetContext: netload.WithUserAgent(contentblock.WithPage(p.authContext(agentContext(p)), ds.cb.page), ua),
		// the first-party tier for webapi's own script fetches
		// (module imports, importScripts, worklets: sitesettings.go)
		ScriptURLAllowed: ds.scriptURLGate(),
		// navigator.serviceWorker and the document's client
		// (serviceworker.go)
		ServiceWorkers:      swReg,
		ServiceWorkerClient: swClient,
		// cross-origin isolation (coi.go): the capability gate and the
		// embedder policy of webapi's own no-cors fetches
		CrossOriginIsolated: ds.coi.isolated,
		EmbedderPolicy:      ds.coi.coep,
		// content-blocker scriptlets (contentblock.go): only when JS is
		// enabled for this document and blocking is active for the site
		Scriptlets: ds.cbScriptlets(),
		OnSkippedScriptlet: func(_ string) {
			if ds.cb.page != nil {
				recordCBScriptletSkipped(ds.cb.page.ID())
			}
		},
		OnDisallowedScriptlet: func(_ string) {
			if ds.cb.page != nil {
				recordCBScriptletDisallowed(ds.cb.page.ID())
			}
		},
	}
	ds.throttleOptions(&opts) // background timer throttling (timerthrottle.go)
	w := webapi.NewWindow(webHost{h}, opts)
	if ds.cb.page != nil && len(opts.Scriptlets) > 0 {
		st := w.ScriptletStats()
		recordCBScriptletStats(ds.cb.page.ID(), st.Applied, st.Unknown)
	}
	w.OnScriptInserted = func(el *dom.Node) { ds.prepareScript(el, false) }
	w.OnImageRequest = func(el *dom.Node) { ds.updateImage(el) }
	w.OnStylesheetChange = func(el *dom.Node) { ds.linkChanged(el) }
	ds.cspInstallWindowHooks(w) // CSP (csp.go)
	if ds.parent != nil {
		var pw *webapi.Window
		if x, ok := ds.parent.win.(*webWindow); ok {
			pw = x.Window
		}
		w.SetFrameParent(pw, ds.frameEl)
	}
	w.SetEffectiveOrigin(ds.org)
	installFullscreenAPI(w, ds) // fullscreen.go (until webapi has host hooks)
	return &webWindow{Window: w, h: h}
}

// codeCachePartition is the document's partition of the JS code cache:
// its top-level site, like the HTTP cache and storage partitions, so that
// compile timing cannot tell a page which scripts another site loaded. ""
// (no code cache) under an opaque top-level origin and in private
// browsing (an in-memory profile), which then shares nothing with normal
// windows.
func (ds *docState) codeCachePartition() string {
	if prof := ds.p.cfg.Profile; prof != nil && prof.InMemory() {
		return ""
	}
	top := ds.top().org
	if top.IsOpaque() {
		return ""
	}
	site := profile.SiteOf(top.Serialize())
	if ns := ds.p.cfg.Profile.Namespace(); ns != "" && site != "" {
		return ns + "\x00" + site // a container's own partition (profile/containers.go)
	}
	return site
}

// FrameWindow, FrameDocument and FrameOriginKey implement
// webapi.FrameHost (iframe.contentWindow/contentDocument, window.frames).
func (h webHost) FrameWindow(el *dom.Node) *webapi.Window {
	if c := h.frameChild(el); c != nil {
		if w, ok := c.win.(*webWindow); ok {
			return w.Window
		}
	}
	return nil
}

func (h webHost) FrameDocument(el *dom.Node) *dom.Document {
	if c := h.frameChild(el); c != nil {
		return c.doc
	}
	return nil
}

func (h webHost) FrameOriginKey(el *dom.Node) string {
	if c := h.frameChild(el); c != nil {
		return c.originKey()
	}
	return ""
}

// frameChild returns the live browsing context nested in frame element
// el. el is usually in h's own document, but a window may also hold
// wrappers of the elements of other documents of the page (a frame
// element inside a same-origin frame's document, reached through
// iframe.contentDocument): such an element is looked up in the document
// that contains it. Callers check the origin of the result.
func (h webHost) frameChild(el *dom.Node) *docState {
	ds := h.ds
	if c := ds.frames[el]; c != nil {
		if c.unloaded {
			return nil
		}
		return c
	}
	if el == nil || el.OwnerDocument == nil || el.OwnerDocument == ds.doc || ds.p == nil {
		return nil
	}
	for _, d := range ds.p.allDocs() {
		if d.doc == el.OwnerDocument {
			if c := d.frames[el]; c != nil && !c.unloaded {
				return c
			}
			return nil
		}
	}
	return nil
}

func (w *webWindow) CanvasBitmap(n *dom.Node) *image.RGBA {
	if cb, ok := any(w.Window).(interface {
		CanvasBitmap(n *dom.Node) *image.RGBA
	}); ok {
		return cb.CanvasBitmap(n)
	}
	return nil
}

func (w *webWindow) CanvasOpaque(n *dom.Node) (bool, int, int) {
	if co, ok := any(w.Window).(interface {
		CanvasOpaque(n *dom.Node) (bool, int, int)
	}); ok {
		return co.CanvasOpaque(n)
	}
	return false, 0, 0
}

func (w *webWindow) SetParser(p *htmlp.Parser) { w.Window.SetParser(p) }

// FirePopState is used by same-document history traversal.
func (w *webWindow) FirePopStateURL(state any, newURL string) { w.Window.PopState(state, newURL) }

func (w *webWindow) FireScroll(n *dom.Node) { w.Window.FireScroll(n) }

// webHost adapts *host to webapi.Host and its optional extensions.
type webHost struct{ *host }

// RestorePersistedState implements webapi.TraversalRestoreHost: called
// from Window.PopState between popstate and hashchange.
// (The window cannot see the fragment change: the engine sets the
// document URL first, so fireTraversal's own flag is used.)
func (h webHost) RestorePersistedState(mode string, _ bool) {
	ds := h.ds
	e := ds.traversal
	if e == nil {
		return
	}
	ds.traversal = nil
	ds.restoreTraversal(e, mode, ds.traversalFragChanged)
}

func (h webHost) PushState(state any, title, url string, replace bool) {
	_ = h.host.PushState(state, title, url, replace)
}

func (h webHost) Storage(session bool) webapi.Storage {
	if s := h.host.Storage(session); s != nil {
		return s
	}
	return nil // no typed nil in the interface: opaque origins have no storage
}

// StorageBucket implements webapi.StorageBucketHost: the document's
// partitioned storage bucket (IndexedDB, navigator.storage), nil for
// opaque origins.
func (h webHost) StorageBucket() webapi.StorageBucket {
	if b := h.host.StorageBucket(); b != nil {
		return b
	}
	return nil // no typed nil in the interface
}

// Origin implements webapi.OriginHost: the document's effective origin.
func (h webHost) Origin() origin.Origin { return h.ds.org }

func (h webHost) SubmitForm(s webapi.FormSubmission) {
	ds := h.ds
	if ds.formsSandboxed() { // webapi checked already; defence in depth (sandbox_forms.go)
		return
	}
	ds.afPageNavigated() // password manager (autofill.go)
	if ds.unloaded {
		return
	}
	if strings.EqualFold(s.Method, "post") {
		ds.navigateNamed(s.Target, navRequest{url: s.Action, method: "POST", body: s.Body, contentType: s.ContentType, formSubmit: true})
		return
	}
	ds.navigateNamed(s.Target, navRequest{url: s.Action, formSubmit: true})
}

// NavigateFrom implements webapi.CrossNavigator: a script of source's
// window navigates this document's browsing context (cross-origin
// location assignment). An unknown source fails closed.
func (h webHost) NavigateFrom(source webapi.Host, rawURL string, replace bool) {
	src, ok := source.(webHost)
	if !ok || src.host == nil {
		return
	}
	src.ds.navigateFrom(h.ds, rawURL, replace)
}

// NavigateTarget implements webapi.TargetNavigator (form GET submission
// with a target).
func (h webHost) NavigateTarget(rawURL, target string, replace bool) {
	h.ds.afPageNavigated() // password manager (autofill.go)
	h.ds.navigateNamed(target, navRequest{url: rawURL, replace: replace})
}

// OpenWindow (webapi.WindowOpener) is in popup_glue.go.

// ImageOriginClean implements webapi.ImageProvenancer from the provenance
// recorded when the element's current image was fetched.
func (h webHost) ImageOriginClean(n *dom.Node) (clean, known bool) { return h.ds.imageOriginClean(n) }

// SheetOriginClean implements webapi.SheetProvenancer.
func (h webHost) SheetOriginClean(link *dom.Node) (clean, known bool) {
	return h.ds.sheetOriginClean(link)
}

// StyleSheetOriginClean implements webapi.StyleSheetProvenancer from the
// provenance recorded for the sheet object (<link> or @import load).
func (h webHost) StyleSheetOriginClean(sheet *css.Stylesheet) (clean, known bool) {
	return h.ds.styleSheetOriginClean(sheet)
}

func (h webHost) FocusChanged(el *dom.Node) { h.ds.focusChangedByScript(el) }

// ImageState reports the request state of an <img> (img.complete,
// decode(), drawImage of broken images).
func (h webHost) ImageState(n *dom.Node) webapi.ImageState {
	switch h.ds.imageState(n) {
	case imgLoading:
		return webapi.ImageLoading
	case imgOK:
		return webapi.ImageAvailable
	case imgBroken:
		return webapi.ImageBroken
	}
	return webapi.ImageUnknown
}

// ImageCurrentURL reports the URL of an <img>'s current request
// (img.currentSrc), as updateImage selected it.
func (h webHost) ImageCurrentURL(n *dom.Node) (string, bool) { return h.ds.imgCurrentURL(n) }

// adaptEvent converts the engine's event details to webapi.EventData.
func adaptEvent(ev *dom.Event) {
	switch d := ev.Detail.(type) {
	case *MouseDetail:
		ev.Detail = &webapi.EventData{
			Detail: d.Detail, ScreenX: d.ScreenX, ScreenY: d.ScreenY, ClientX: d.ClientX, ClientY: d.ClientY,
			MovementX: d.MovementX, MovementY: d.MovementY, Button: d.Button, Buttons: d.Buttons,
			CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta,
			PointerID: d.PointerID, Width: 1, Height: 1, PointerType: d.PointerType, IsPrimary: d.IsPrimary,
			DeltaX: d.DeltaX, DeltaY: d.DeltaY, DeltaZ: d.DeltaZ, DeltaMode: d.DeltaMode,
		}
		if strings.HasPrefix(ev.Type, "pointer") && d.Buttons != 0 {
			ev.Detail.(*webapi.EventData).Pressure = 0.5
		}
	case *DragDetail:
		ev.Detail = &webapi.EventData{
			Detail: d.Detail, ScreenX: d.ScreenX, ScreenY: d.ScreenY, ClientX: d.ClientX, ClientY: d.ClientY,
			Button: d.Button, Buttons: d.Buttons, CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta,
			Drag: d.Data,
		}
	case *KeyDetail:
		ev.Detail = &webapi.EventData{Key: d.Key, Code: d.Code, Location: d.Location, Repeat: d.Repeat,
			CtrlKey: d.Ctrl, ShiftKey: d.Shift, AltKey: d.Alt, MetaKey: d.Meta, KeyCode: d.KeyCode, CharCode: d.CharCode,
			IsComposing: d.IsComposing}
	case *CompositionDetail:
		ev.Detail = &webapi.EventData{Data: d.Data, HasData: true}
	case *InputDetail:
		ev.Detail = &webapi.EventData{InputType: d.InputType, Data: d.Data, HasData: d.HasData, IsComposing: d.IsComposing, Drag: d.Transfer}
	case *ClipboardDetail:
		ev.Detail = &webapi.EventData{Drag: d.Data}
	case *HashDetail:
		ev.Detail = &webapi.EventData{OldURL: d.OldURL, NewURL: d.NewURL}
	case *dom.Node:
		if ev.Interface == "SubmitEvent" {
			ev.Detail = &webapi.EventData{Submitter: d}
		}
	case nil:
		if ev.Interface == "FocusEvent" {
			ev.Detail = &webapi.EventData{}
		}
	}
}
