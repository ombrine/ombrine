package engine

import (
	"context"
	"math"
	"net/url"
	"sort"
	"strings"

	"browser/dom"
	"browser/gfx"
	"browser/internal/csp"
	"browser/internal/geom"
	"browser/netload"
	"browser/platform"
	"browser/webapi"
)

// Nested browsing contexts (<iframe>, <frame>).
//
// A frame is a child docState of the document that contains the frame
// element. It has its own DOM, style resolver, layout tree, script window
// (its own js.Runtime) and input state, but shares the Page: its tasks are
// queued on the page's event loop (tagged with the child's generation),
// its timers and rendering run in the page's loop iterations, and it uses
// the page's loader, fonts and device pixel ratio. Frame navigations do
// not create session history entries.

const (
	maxFrameDepth    = 6
	maxFramesPerPage = 64
)

// sandboxFlags is the parsed sandbox attribute of a frame element (or the
// sandboxing flags a sandboxed popup's top-level context inherited,
// Config.Sandbox).
type sandboxFlags struct {
	on                              bool
	scripts, sameOrigin, forms, top bool
	// topUser: allow-top-navigation-by-user-activation (top navigation
	// only with transient user activation); popups: allow-popups;
	// popupsEscape: allow-popups-to-escape-sandbox
	topUser, popups, popupsEscape bool
	modals                        bool // allow-modals (alert/confirm/prompt)
	downloads                     bool // allow-downloads (downloads.go)
}

func parseSandbox(el *dom.Node) sandboxFlags {
	v, ok := el.GetAttribute("sandbox")
	if !ok {
		return sandboxFlags{}
	}
	return parseSandboxTokens(v)
}

// parseSandboxTokens parses a sandbox attribute value (sandboxing is on
// whatever the tokens are).
func parseSandboxTokens(v string) sandboxFlags {
	f := sandboxFlags{on: true}
	for i, tok := range strings.Fields(strings.ToLower(v)) {
		if i >= 64 {
			break
		}
		switch tok {
		case "allow-scripts":
			f.scripts = true
		case "allow-same-origin":
			f.sameOrigin = true
		case "allow-forms":
			f.forms = true
		case "allow-top-navigation":
			f.top = true
		case "allow-top-navigation-by-user-activation":
			f.topUser = true
		case "allow-popups":
			f.popups = true
		case "allow-popups-to-escape-sandbox":
			f.popupsEscape = true
		case "allow-modals":
			f.modals = true
		case "allow-downloads":
			f.downloads = true
		}
	}
	return f
}

// tokens serializes the allow-* flags (Sandbox.Allow).
func (f sandboxFlags) tokens() string {
	var t []string
	for _, x := range []struct {
		on  bool
		tok string
	}{{f.scripts, "allow-scripts"}, {f.sameOrigin, "allow-same-origin"}, {f.forms, "allow-forms"},
		{f.top, "allow-top-navigation"}, {f.topUser, "allow-top-navigation-by-user-activation"},
		{f.popups, "allow-popups"}, {f.popupsEscape, "allow-popups-to-escape-sandbox"}, {f.modals, "allow-modals"},
		{f.downloads, "allow-downloads"}} {
		if x.on {
			t = append(t, x.tok)
		}
	}
	return strings.Join(t, " ")
}

// inheritSandbox combines the active sandboxing flags of a parent
// document with a nested frame's own sandbox attribute: the nested
// document is at least as restricted as its parent.
func inheritSandbox(parent, own sandboxFlags) sandboxFlags {
	if !own.on {
		return parent
	}
	top := parent.top && own.top
	return sandboxFlags{
		on:           true,
		scripts:      parent.scripts && own.scripts,
		sameOrigin:   parent.sameOrigin && own.sameOrigin,
		forms:        parent.forms && own.forms,
		top:          top,
		topUser:      !top && (parent.top || parent.topUser) && (own.top || own.topUser),
		popups:       parent.popups && own.popups,
		popupsEscape: parent.popupsEscape && own.popupsEscape,
		modals:       parent.modals && own.modals,
		downloads:    parent.downloads && own.downloads,
	}
}

// frameNav is a pending navigation of a frame element.
type frameNav struct {
	cancel   context.CancelFunc
	blocking bool // holds a load blocker of the parent document
}

func isFrameElement(n *dom.Node) bool {
	return n != nil && (n.IsHTMLElement("iframe") || n.IsHTMLElement("frame") || isPDFEmbed(n))
}

// top returns the top-level document of ds.
func (ds *docState) top() *docState {
	t := ds
	for t.parent != nil {
		t = t.parent
	}
	return t
}

func (ds *docState) depth() int {
	d := 0
	for x := ds.parent; x != nil; x = x.parent {
		d++
	}
	return d
}

// allDocs returns the current top-level document followed by its frames
// (depth first, in creation order).
func (p *Page) allDocs() []*docState {
	if p.cur == nil {
		return nil
	}
	out := []*docState{p.cur}
	for i := 0; i < len(out) && len(out) < 4*maxFramesPerPage; i++ {
		out = append(out, out[i].childFrames()...)
	}
	return out
}

// childFrames returns the live child frames of ds ordered by creation.
func (ds *docState) childFrames() []*docState {
	if len(ds.frames) == 0 {
		return nil
	}
	out := make([]*docState, 0, len(ds.frames))
	for _, c := range ds.frames {
		if c != nil && !c.unloaded {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].gen < out[j].gen })
	return out
}

func (p *Page) frameCount() int { return len(p.allDocs()) - 1 }

// origin returns the serialized effective origin of the document.
func (ds *docState) origin() string { return ds.org.Serialize() }

// originKey identifies the effective origin for same-origin checks
// (opaque origins have unique keys; inherited origins share the key).
func (ds *docState) originKey() string { return ds.org.Key() }

// sameOriginDocs reports whether two documents may access each other
// (same origin-domain; document.domain is not supported).
func sameOriginDocs(a, b *docState) bool {
	if a == nil || b == nil {
		return false
	}
	return a.org.SameOriginDomain(b.org)
}

// ---------------------------------------------------------------------------
// Frame element lifecycle (called on the parent document)

// frameInserted creates the nested browsing context of a connected frame
// element and navigates it to its src/srcdoc.
func (ds *docState) frameInserted(el *dom.Node) {
	if ds.unloaded || !el.IsConnected() || ds.frames[el] != nil {
		return
	}
	if ds.depth()+1 > maxFrameDepth || ds.p.frameCount() >= maxFramesPerPage {
		return
	}
	// the initial about:blank document exists synchronously
	blank, _ := url.Parse("about:blank")
	child := ds.p.newChildDoc(blank, ds, el, parseSandbox(el))
	ds.frames[el] = child
	// start the src/srcdoc navigation first: the initial document's load
	// event then does not fire at the frame element
	ds.frameNavigateFromAttrs(el, true)
	child.loadString("", blank)
	// its html, head and body exist right away (scripts use
	// iframe.contentDocument.body right after insertion, as in browsers);
	// readyState, DOMContentLoaded and load follow in the posted parse
	// task (Write and Close are no-ops on a finished parser), and the
	// parent's load event waits for it
	ds.p.safely("parser close", func() { child.parser.Close() })
	if !ds.loadFired {
		ds.addBlocker()
		child.blockingParent = true
	}
	// HTML "process the iframe attributes" on initial insertion without a
	// navigation (no src, or about:blank): the initial document finishes
	// and its load event fires at the element during the insertion, as in
	// browsers (a form submitted to a just-appended frame must not see
	// that load later). The posted parse task then finds it done. With a
	// src/srcdoc navigation pending, the initial document is complete at
	// once too (readyState, as in Chromium), but its load event does not
	// reach the element (frameLoaded).
	if ds.frames[el] == child && !child.unloaded {
		// the element's onload content attribute must be registered
		// first (the window's mutation hook runs after ours)
		if sh, ok := ds.win.(interface{ ScanHandlers(*dom.Node) }); ok {
			sh.ScanHandlers(el)
		}
		child.parseStep()
	}
}

// frameRemoved destroys the nested browsing context of a removed frame
// element.
func (ds *docState) frameRemoved(el *dom.Node) {
	if nav := ds.frameNavs[el]; nav != nil {
		ds.dropFrameNav(el, nav)
	}
	if child := ds.frames[el]; child != nil {
		delete(ds.frames, el)
		child.unload()
		if child.blockingParent {
			child.blockingParent = false
			ds.removeBlocker()
		}
	}
	if ds.p.focusDoc != nil && ds.p.focusDoc.unloaded {
		ds.p.focusDoc = nil
	}
}

func (ds *docState) dropFrameNav(el *dom.Node, nav *frameNav) {
	nav.cancel()
	delete(ds.frameNavs, el)
	if nav.blocking {
		ds.removeBlocker()
	}
}

// frameNavigateFromAttrs navigates a frame element's browsing context to
// its srcdoc or src (process the iframe attributes).
func (ds *docState) frameNavigateFromAttrs(el *dom.Node, initial bool) {
	if ds.frames[el] == nil {
		return
	}
	if el.IsHTMLElement("iframe") {
		if s, ok := el.GetAttribute("srcdoc"); ok {
			ds.navigateFrame(el, navRequest{url: "about:srcdoc", srcdoc: &s, initiator: ds.url, source: ds, refPolicy: elemRefPolicy(el)})
			return
		}
	}
	src := strings.TrimSpace(el.GetAttr(frameSrcAttr(el)))
	if src == "" || strings.EqualFold(src, "about:blank") {
		if initial {
			// no navigation: the initial about:blank document loads
			// (its load event fires on the frame element)
			return
		}
		src = "about:blank"
	}
	u, err := netload.ResolveEncoding(ds.baseURL(), src, ds.doc.CharacterSet)
	if err != nil {
		return
	}
	ds.navigateFrame(el, navRequest{url: u.String(), initiator: ds.url, source: ds, refPolicy: elemRefPolicy(el)})
}

// navigate starts a navigation of ds's browsing context: the page's for a
// top-level document, the frame's otherwise.
func (ds *docState) navigate(req navRequest) {
	if ds.parent == nil {
		ds.p.navigate(req)
		return
	}
	if !ds.current() {
		return
	}
	if req.reload {
		req.url = ds.url.String()
		if ds.srcdocText != nil {
			req.srcdoc = ds.srcdocText
		}
	}
	ds.parent.navigateFrame(ds.frameEl, req)
}

// navigateFrame navigates the browsing context of frame element el.
func (ds *docState) navigateFrame(el *dom.Node, req navRequest) {
	child := ds.frames[el]
	if child == nil || ds.unloaded {
		return
	}
	var u *url.URL
	var err error
	if req.srcdoc != nil {
		u, _ = url.Parse("about:srcdoc")
	} else {
		u, err = netload.Resolve(child.baseURL(), req.url)
		if err != nil {
			return
		}
		if err := navigationAllowed(req.initiator, u, false); err != nil {
			ds.p.console("error", err.Error()+": "+redactURL(u))
			return
		}
	}
	switch u.Scheme {
	case "javascript":
		// only an initiator that is same origin-domain with the frame's
		// active document may run script in it (iframe src=javascript:
		// from the parent of an initial about:blank frame qualifies)
		if child.scripting {
			if !jsURLAllowed(req, child) {
				ds.p.console("error", "Unsafe attempt to run a javascript: URL in a frame of another origin was blocked")
				return
			}
			if !cspJSURLAllowed(req.source, u.String()) { // csp.go
				return
			}
			src, _ := url.PathUnescape(strings.TrimPrefix(u.String(), "javascript:"))
			src, ok := child.ttJavaScriptURL(src, req.source != nil) // trustedtypes.go
			if !ok {
				return
			}
			child.runScript(nil, src, "javascript:", false)
		}
		return
	case "blob":
		// a frame may load a blob: URL only for an initiator with the
		// blob creator's storage identity: same effective origin, profile
		// and storage partition (Chromium's blob URL partitioning; FF-1);
		// top-level navigations are not restricted, as in Chrome
		// (an unknown or revoked blob URL fails in the loader)
		if known, ok := req.source.blobURLAccess(u); known && !ok {
			ds.p.console("error", "Not allowed to load a blob: URL of another origin in a frame: "+redactURL(u))
			return
		}
	case "http", "https", "file", "data", "about":
	default:
		return
	}
	// same-document fragment navigation
	if req.srcdoc == nil && req.method == "" && !req.reload && strings.Contains(req.url, "#") && sameDocURL(child.url, u) {
		child.setURLFrag(u, emptyFragment(req.url))
		child.scrollToFragment()
		return
	}
	// a frame may not load a document of one of its ancestors (recursion)
	if req.srcdoc == nil && u.Scheme != "about" {
		for a := ds; a != nil; a = a.parent {
			if sameDocURL(a.url, u) {
				u, _ = url.Parse("about:blank")
				break
			}
		}
	}
	if old := ds.frameNavs[el]; old != nil {
		ds.dropFrameNav(el, old)
	}
	ctx, cancel := context.WithCancel(ds.ctx)
	ctx = withSWFrame(ctx, el) // the frame's service worker (serviceworker.go)
	if el.IsHTMLElement("embed") || el.IsHTMLElement("object") {
		ctx = withCSPReq(ctx, cspReq{directive: csp.ObjectSrc}) // object-src, not frame-src (csp.go)
	}
	nav := &frameNav{cancel: cancel}
	if !ds.loadFired {
		ds.addBlocker()
		nav.blocking = true
	}
	ds.frameNavs[el] = nav
	sb := parseSandbox(el)
	if u.Scheme == "about" {
		resp := &netload.Response{URL: u, Status: 200, ContentType: "text/html"}
		ds.post("navigation", func() { ds.commitFrame(el, nav, sb, req, resp, nil) })
		return
	}
	nreq := netload.Request{URL: u, Method: req.method, Body: req.body, Dest: netload.DestIframe, Initiator: req.initiator,
		TopLevel: ds.top().url, InitiatorAddressSpace: ds.initiatorSpace(), CrossSiteAncestor: ds.crossSiteAncestor()}
	req.refApply(&nreq) // referrer policy and source (referrer.go)
	if req.source != nil {
		nreq.InitiatorAddressSpace = req.source.initiatorSpace()
		// the navigating document's own frame chain counts too (isolation.go)
		nreq.CrossSiteAncestor = nreq.CrossSiteAncestor || req.source.crossSiteAncestor()
	}
	if req.contentType != "" {
		nreq.Header = map[string][]string{"Content-Type": {req.contentType}}
	}
	nreq.CheckRedirect = cspFormActionHook(req, u) // csp.go
	fut := ds.trackRes(ds.p.fetch.startObserved(ctx, nreq, ds.mixedContentObserver(u, netload.DestIframe)), netload.DestIframe, false)
	ds.onDone(fut, "networking", func() { ds.commitFrame(el, nav, sb, req, fut.resp, fut.err) })
}

// commitFrame replaces the frame's document with the navigation response.
func (ds *docState) commitFrame(el *dom.Node, nav *frameNav, sb sandboxFlags, req navRequest, resp *netload.Response, err error) {
	if ds.frameNavs[el] != nav || ds.unloaded {
		return
	}
	delete(ds.frameNavs, el)
	defer nav.cancel()
	if err != nil && ds.ctx.Err() != nil {
		if nav.blocking {
			ds.removeBlocker()
		}
		return
	}
	if err == nil && !cspFormRedirectsAllowed(req, resp) {
		err = errCSPBlocked // form-action refused a redirect (csp.go)
	}
	old := ds.frames[el]
	if old == nil || !el.IsConnected() {
		if nav.blocking {
			ds.removeBlocker()
		}
		return
	}
	if err == nil && req.srcdoc == nil && mustDownload(resp) {
		// the frame keeps its document; the response is saved (downloads.go)
		if nav.blocking {
			ds.removeBlocker()
		}
		ds.frameDownload(sb, req, resp)
		return
	}
	u, _ := url.Parse("about:blank")
	if req.srcdoc != nil {
		u, _ = url.Parse("about:srcdoc")
	} else if resp != nil && resp.URL != nil {
		u = resp.URL
	}
	if err == nil && resp != nil && !frameAllowed(resp, ds, u) {
		err = errFrameRefused
		// as Chromium, the refusal is in the console (about:inspect marks it)
		ds.p.console("error", "Refused to display '"+redactURL(u)+"' in a frame because it set X-Frame-Options or a Content Security Policy frame-ancestors directive that does not allow it.")
	}
	var coiNext *coiCommit
	if err == nil && req.srcdoc == nil {
		coiNext, err = ds.coiFrameCheck(resp, u) // COEP of the parent, CORP for navigation (coi.go)
	}
	focused := ds.p.focusDoc == old
	old.unload()
	if old.blockingParent {
		old.blockingParent = false
		ds.removeBlocker()
	}
	// about:srcdoc inherits the parent's origin, about:blank the
	// initiator's; failed loads get an opaque origin
	creator := ds
	if req.srcdoc == nil && req.source != nil {
		creator = req.source
	}
	if err == nil && req.srcdoc == nil {
		ds.p.cspNext = cspForCommit(resp, u, false) // csp.go
		ds.p.coiNext = coiNext                      // coi.go
	}
	child := ds.p.newDocIn(u, ds, el, sb, creator, err != nil)
	child.carryActivation(ds.frames[el]) // autoplay after a same-origin navigation (activation.go)
	child.refCommit(&req, resp, err)     // referrer policy, document.referrer (referrer.go)
	if err == nil && resp != nil && req.srcdoc == nil {
		child.csp.status = uint16(resp.Status)
		child.cspHeaderWarnings()
	}
	child.adoptResponseAddrSpace(resp, err)
	child.blockingParent = nav.blocking
	ds.frames[el] = child
	if focused {
		ds.p.focusDoc = child
	}
	switch {
	case req.srcdoc != nil:
		child.srcdocText = req.srcdoc
		child.loadString(*req.srcdoc, u)
	case isBlockedByClient(err):
		child.loadString("", u) // blocked ad frame: empty, not an error page (contentblock.go)
		ds.cbCollapse(el)
	case err != nil:
		child.loadString(errorPageHTML(u.String(), err), u)
	default:
		child.loadResponse(resp)
	}
	ds.p.dirty = true
}

type frameError string

func (e frameError) Error() string { return string(e) }

const errFrameRefused = frameError("this page refused to be shown in a frame (X-Frame-Options / CSP frame-ancestors)")

// frameLoaded runs the iframe load event steps when a child document
// fired its load event.
func (ds *docState) frameLoaded(child *docState) {
	el := child.frameEl
	if ds.unloaded || ds.frames[el] != child {
		return
	}
	if ds.frameNavs[el] == nil {
		// not for an initial about:blank that a navigation replaces
		ds.fireSimple(el, "load")
		ds.checkpoint()
	}
	if child.blockingParent {
		child.blockingParent = false
		ds.removeBlocker()
	}
}

// ---------------------------------------------------------------------------
// Geometry, rendering and input

// frameContentRect returns the content box of frame element el in ds's
// document coordinates.
func (ds *docState) frameContentRect(el *dom.Node) (geom.Rect, bool) {
	t := ds.layoutTree()
	if t == nil {
		return geom.Rect{}, false
	}
	bb, ok := t.BorderBox(el)
	if !ok {
		return geom.Rect{}, false
	}
	cs := ds.res.Style(el)
	if cs == nil {
		return geom.Rect{}, false
	}
	w := bb.W()
	r := bb.Inset(
		cs.BorderTopWidth+cs.PaddingTop.ResolvePx(w),
		cs.BorderRightWidth+cs.PaddingRight.ResolvePx(w),
		cs.BorderBottomWidth+cs.PaddingBottom.ResolvePx(w),
		cs.BorderLeftWidth+cs.PaddingLeft.ResolvePx(w))
	if r.W() <= 0 || r.H() <= 0 {
		return geom.Rect{}, false
	}
	return r, true
}

// updateFrameSizes gives every child frame the size of its frame
// element's content box (the child's viewport), recursively.
func (ds *docState) updateFrameSizes() {
	for _, child := range ds.childFrames() {
		if r, ok := ds.frameContentRect(child.frameEl); ok {
			child.setFrameSize(r.W(), r.H())
		}
		if child.parseDone || child.doc.Body() != nil {
			child.layoutTree()
			child.updateFrameSizes()
		}
	}
}

func (ds *docState) setFrameSize(w, h float64) {
	w, h = math.Min(math.Max(w, 1), 16384), math.Min(math.Max(h, 1), 16384)
	if math.Abs(w-ds.frameW) < 0.01 && math.Abs(h-ds.frameH) < 0.01 {
		return
	}
	ds.frameW, ds.frameH = w, h
	ds.viewportChanged()
}

// paintFrames was the overlay fallback for layouts without
// resource.FrameProvider support. Layout now paints every visible frame
// through PaintFrame in stacking order (honoring clips, transforms,
// opacity and visibility), so frames it did not paint must stay unpainted
// (hidden, clipped away or culled); the fallback is disabled.
func (ds *docState) paintFrames(c *gfx.Canvas) {
	if !paintFrameOverlay {
		return
	}
	for _, child := range ds.childFrames() {
		if ds.framesPainted[child.frameEl] {
			continue
		}
		if r, ok := ds.frameContentRect(child.frameEl); ok {
			child.paintInFrame(c, r)
		}
	}
}

// paintInFrame paints the document into content (the frame element's
// content box in the canvas' current user space).
func (ds *docState) paintInFrame(c *gfx.Canvas, content geom.Rect) bool {
	if ds.unloaded || ds.renderBlocked() {
		return ds.doc != nil
	}
	ds.setFrameSize(content.W(), content.H())
	t := ds.layoutTree()
	if t == nil {
		return true
	}
	ds.syncAnimBuffers()
	ds.prepareImages(geom.RectXYWH(ds.scrollX, ds.scrollY, content.W(), content.H()))
	ds.framesPainted = map[*dom.Node]bool{}
	c.Save()
	c.ClipRect(content)
	m := c.Transform()
	c.SetTransform(m.Mul(geom.Translate(content.Min.X-ds.scrollX, content.Min.Y-ds.scrollY)))
	ds.syncSelection(t)
	c.Save()
	view := geom.RectXYWH(ds.scrollX, ds.scrollY, content.W(), content.H())
	if len(ds.paintExclude) > 0 {
		t.PaintExcluding(c, view, ds.paintExclude)
	} else {
		t.Paint(c, view)
	}
	c.Restore()
	ds.paintFrames(c)
	ds.paintEditing(c)
	c.Restore()
	ds.frameVer, ds.frameRes = ds.renderVer(), ds.resGen
	return true
}

// frameAt returns the child frame whose content box is topmost at the
// viewport point (vx, vy) of ds, and a rect positioned so that the point
// minus its Min is the point in the child's viewport coordinates (layout
// maps the point through transforms, clips and scroll containers; for a
// transformed frame the rect is only valid for this point).
func (ds *docState) frameAt(vx, vy float64) (*docState, geom.Rect) {
	if len(ds.frames) == 0 {
		return nil, geom.Rect{}
	}
	t := ds.layoutTree()
	if t == nil {
		return nil, geom.Rect{}
	}
	hi := ds.hitInfo(t, vx, vy) // also serves the hit test that follows (hitmemo.go)
	n, fx, fy, ok := hi.Frame, hi.FX, hi.FY, hi.FrameOK
	if !ok || !isFrameElement(n) {
		return nil, geom.Rect{}
	}
	child := ds.frames[n]
	if child == nil || child.unloaded {
		return nil, geom.Rect{}
	}
	w, h := child.frameW, child.frameH
	if r, ok := ds.frameContentRect(n); ok {
		w, h = r.W(), r.H()
	}
	return child, geom.RectXYWH(vx-fx, vy-fy, w, h)
}

// routeMouseToFrame forwards a mouse event over a frame (or captured by a
// frame during a drag) to the child document. It returns true if the
// event was consumed.
func (ds *docState) routeMouseToFrame(e platform.MouseEvent) bool {
	in := &ds.in
	var child *docState
	var r geom.Rect
	if c := in.captureFrame; c != nil && !c.unloaded && ds.frames[c.frameEl] == c && (e.Kind == platform.MouseMove || e.Kind == platform.MouseUp) {
		child = c
		if hc, hr := ds.frameAt(in.mx, in.my); hc == c {
			r = hr // still over the frame: exact mapping (transforms)
		} else if cr, ok := ds.frameContentRect(c.frameEl); ok {
			// outside it: untransformed approximation
			r = cr.Translate(-ds.scrollX, -ds.scrollY)
		}
	} else {
		child, r = ds.frameAt(in.mx, in.my)
	}
	if old := in.hoverFrame; old != nil && old != child && !old.unloaded {
		old.handleMouse(platform.MouseEvent{Kind: platform.MouseLeave, Mods: e.Mods})
	}
	in.hoverFrame = child
	if child == nil {
		in.captureFrame = nil
		return false
	}
	dpr := ds.p.dpr
	ce := e
	ce.X = e.X - int(math.Round(r.Min.X*dpr))
	ce.Y = e.Y - int(math.Round(r.Min.Y*dpr))
	switch e.Kind {
	case platform.MouseDown:
		in.captureFrame = child
		ds.p.focusDoc = child
		if ds.doc.Focused() != child.frameEl {
			// the frame element is the parent document's focused area
			// while focus is inside the frame
			ds.focus(child.frameEl, false)
			if !child.current() {
				return true
			}
		}
		ds.updateHover(child.frameEl, ds.mouseDetail(e.Button, geom.Point{}))
	case platform.MouseUp:
		in.captureFrame = nil
	case platform.MouseMove:
		ds.updateHover(child.frameEl, ds.mouseDetail(0, geom.Point{}))
	}
	child.in.mods = e.Mods
	child.handleMouse(ce)
	return true
}

// keyTarget returns the document that receives keyboard input: the
// focused frame if it is still alive, else the top-level document.
func (p *Page) keyTarget() *docState {
	if f := p.focusDoc; f != nil && f.current() {
		return f
	}
	p.focusDoc = nil
	return p.cur
}

// paintFrameOverlay re-enables the old overlay fallback (debugging only).
var paintFrameOverlay = false

// blobURLAccess is webapi.BlobURLAccess for ds's script window: whether
// u is a registered blob: URL and whether ds may use it (a nil ds or a
// document without a script window may not).
func (ds *docState) blobURLAccess(u *url.URL) (known, ok bool) {
	var w *webapi.Window
	if ds != nil {
		if x, isWeb := ds.win.(*webWindow); isWeb {
			w = x.Window
		}
	}
	return webapi.BlobURLAccess(u.String(), w)
}
