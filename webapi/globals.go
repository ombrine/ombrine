package webapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/csp"
	"browser/internal/whatwgurl"
	"browser/js"
	"browser/netload"
)

func (w *Window) installWindow() {
	win := w.DefineClass("Window", "EventTarget", nil, 0)
	w.global.SetPrototype(win.Proto())
	// WindowProperties: named access to elements (window.someId)
	w.eventTargetProto = w.classes["EventTarget"].Proto()
	wp := w.rt.NewExoticObject(w.classes["EventTarget"].JS, nil, &windowPropertiesHooks{w: w})
	wp.SetPrototype(w.eventTargetProto)
	win.Proto().SetPrototype(wp)
	w.setToStringTag(wp, "WindowProperties")
	win.global = w.global // [Global]: members are own properties of window
	g := w.global
	self := func(c *Call) js.Value { return w.global.Value() }
	// [LegacyUnforgeable] attributes (window, document, location, top) are
	// non-configurable own accessors of the global; [Replaceable] self is
	// configurable. Their getters check `this` like any other attribute.
	attr := func(name string, get Fn, set SetFn, configurable bool) {
		var gf, sf *js.Object
		gf = w.rt.NewFunction("get "+name, 0, w.wrapFn("Window."+name, win.brandedGet(name, get)))
		if set != nil {
			sf = w.rt.NewFunction("set "+name, 1, w.wrapFn("Window."+name, win.attrSetter(name, set)))
		}
		g.DefineAccessor(name, gf, sf, true, configurable)
		win.keepPristine(g, name, pristineMember{get: gf, set: sf})
	}
	attr("window", self, nil, false)
	attr("self", self, func(c *Call, v js.Value) { // [Replaceable]
		if ok := c.Call(w.helper("createDataProp"), js.Undefined, c.This, js.String("self"), v); !ok.BoolValue() {
			c.TypeError("Cannot redefine property: self")
		}
	}, true)
	attr("document", func(c *Call) js.Value {
		if w.doc == nil {
			return js.Null
		}
		return w.Wrap(&w.doc.Node)
	}, nil, false)
	attr("top", func(c *Call) js.Value { return w.windowValue(w.topWindow()) }, nil, false)

	w.installLocation()
	attr("location", func(c *Call) js.Value { return w.locationObj.Value() }, func(c *Call, v js.Value) {
		c.Check(w.locationObj.Set(c.RT, "href", v))
	}, false)

	replaceable := func(name string, get Fn) { win.Replaceable(name, get) }
	replaceable("frames", self)
	replaceable("parent", func(c *Call) js.Value {
		if p := w.parentWindow(); p != nil {
			return w.windowValue(p)
		}
		return w.global.Value()
	})
	replaceable("opener", func(c *Call) js.Value { return w.openerValue() }) // winproxy.go
	replaceable("length", func(c *Call) js.Value { return Int(len(w.frameElements())) })
	win.Getter("frameElement", func(c *Call) js.Value { return w.frameElementValue() })
	win.Getter("closed", func(c *Call) js.Value { return Bool(w.closed) })
	win.Prop("name", func(c *Call) js.Value { return Str(w.targetName()) }, func(c *Call, v js.Value) { w.setTargetName(w.toStr(v)) })
	win.Prop("status", func(c *Call) js.Value { return Str(w.status) }, func(c *Call, v js.Value) { w.status = w.toStr(v) })
	replaceable("origin", func(c *Call) js.Value { return Str(w.origin()) })
	win.Getter("isSecureContext", func(c *Call) js.Value { return Bool(w.secureContext()) })
	win.Getter("crossOriginIsolated", func(c *Call) js.Value { return Bool(w.CrossOriginIsolated()) }) // coi.go
	replaceable("event", func(c *Call) js.Value { return w.curEvent })

	vp := func() (float64, float64) { return w.host.Viewport() }
	// innerWidth/innerHeight follow the visual viewport (pinch zoom on a
	// mobile viewport: visualviewport.go)
	replaceable("innerWidth", func(c *Call) js.Value { return Num(math.Floor(w.visualViewportInfo().width)) })
	replaceable("innerHeight", func(c *Call) js.Value { return Num(math.Floor(w.visualViewportInfo().height)) })
	// outer size and position: the window with its frame and the
	// browser chrome when the host knows it (ScreenHost), else the
	// viewport at 0,0
	replaceable("outerWidth", func(c *Call) js.Value {
		if si := w.screenInfo(); si.HasFrame {
			return Int(si.OuterWidth)
		}
		x, _ := vp()
		return Num(math.Floor(x))
	})
	replaceable("outerHeight", func(c *Call) js.Value {
		if si := w.screenInfo(); si.HasFrame {
			return Int(si.OuterHeight)
		}
		_, y := vp()
		return Num(math.Floor(y))
	})
	for _, k := range []string{"screenX", "screenLeft"} {
		replaceable(k, func(c *Call) js.Value { return Int(w.screenInfo().ScreenX) })
	}
	for _, k := range []string{"screenY", "screenTop"} {
		replaceable(k, func(c *Call) js.Value { return Int(w.screenInfo().ScreenY) })
	}
	replaceable("devicePixelRatio", func(c *Call) js.Value { return Num(w.dpr()) })
	sx := func(c *Call) js.Value { x, _ := w.host.Scroll(); return Num(x) }
	sy := func(c *Call) js.Value { _, y := w.host.Scroll(); return Num(y) }
	replaceable("scrollX", sx)
	replaceable("pageXOffset", sx)
	replaceable("scrollY", sy)
	replaceable("pageYOffset", sy)
	scroll := func(rel bool) Fn {
		return func(c *Call) js.Value {
			x, y, hasX, hasY, beh := w.parseScrollArgs(c)
			if ss, ok := w.host.(SmoothScroller); ok {
				ss.ScrollViewport(x, y, hasX, hasY, rel, beh)
				return js.Undefined
			}
			cx, cy := w.host.Scroll()
			nx, ny := cx, cy
			if hasX {
				if rel {
					nx = cx + x
				} else {
					nx = x
				}
			}
			if hasY {
				if rel {
					ny = cy + y
				} else {
					ny = y
				}
			}
			w.host.ScrollTo(math.Max(0, nx), math.Max(0, ny))
			if ax, ay := w.host.Scroll(); ax != cx || ay != cy {
				w.queueScrollEvent(nil)
				w.queueScrollEndEvent(nil)
			}
			return js.Undefined
		}
	}
	win.Method("scroll", 0, scroll(false))
	win.Method("scrollTo", 0, scroll(false))
	win.Method("scrollBy", 0, scroll(true))

	win.Method("alert", 0, func(c *Call) js.Value {
		w.host.Dialog("alert", c.StrOr(0, ""), "")
		return js.Undefined
	})
	win.Method("confirm", 0, func(c *Call) js.Value {
		_, ok := w.host.Dialog("confirm", c.StrOr(0, ""), "")
		return Bool(ok)
	})
	win.Method("prompt", 0, func(c *Call) js.Value {
		s, ok := w.host.Dialog("prompt", c.StrOr(0, ""), c.StrOr(1, ""))
		return StrOrNull(s, ok)
	})
	win.Method("print", 0, func(c *Call) js.Value {
		if h, ok := w.host.(PrintHost); ok {
			h.Print()
		}
		return js.Undefined
	})
	win.Method("open", 0, func(c *Call) js.Value {
		u, target := c.StrOr(0, ""), c.StrOr(1, "_blank")
		if w.scr != nil {
			if repl, blocked := w.scriptletPreventOpen(u); blocked {
				return repl
			}
		}
		if u != "" {
			// window open steps: a URL that does not parse throws
			if _, err := w.resolveURLEnc(u); err != nil {
				c.DOMError("SyntaxError", "Failed to execute 'open' on 'Window': Unable to open a window with invalid URL '"+u+"'.")
			}
		}
		if wo, ok := w.host.(WindowOpener); ok {
			noopener, _ := openFeatures(c.StrOr(2, "")) // winproxy.go
			r := wo.OpenWindow(u, target, noopener)
			switch {
			case noopener:
			case r.Remote != nil:
				return w.remoteValue(r.Remote)
			case r.Local != nil:
				return w.windowValue(r.Local)
			}
		}
		return js.Null
	})
	win.Method("close", 0, func(c *Call) js.Value {
		if oh, ok := w.host.(OpenerHost); ok {
			oh.CloseSelf() // winproxy.go: script-opened top-level windows only
		}
		return js.Undefined
	})
	win.Method("stop", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("focus", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("blur", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("captureEvents", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("releaseEvents", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		w.postMessageTo(c, w)
		return js.Undefined
	})
	w.installGlobalCommon(win, "Window") // atob, btoa, structuredClone, reportError
	win.Method("getSelection", 0, func(c *Call) js.Value { return w.getSelection() })
	w.installTimers(win)
	win.Handlers(globalHandlerNames...)
	win.Handlers(windowHandlerNames...)

	w.installHistory(win)
	w.installNavigator(win)
	w.installScreen(win)
	w.installConsole()
	w.installPerformance(win)
	w.installCrypto(win)
	w.installBarProps(win)
	w.installCustomElements(win)
}

func (w *Window) dpr() float64 {
	if d, ok := w.host.(DevicePixelRatioer); ok {
		if r := d.DevicePixelRatio(); r > 0 {
			return r
		}
	}
	if w.opts.DevicePixelRatio > 0 {
		return w.opts.DevicePixelRatio
	}
	return 1
}

// queueScrollEvent queues a scroll event (n nil: the document).
func (w *Window) queueScrollEvent(n *dom.Node) {
	key := n
	if w.pendingScroll == nil {
		w.pendingScroll = map[*dom.Node]bool{}
	}
	if w.pendingScroll[key] {
		return
	}
	w.pendingScroll[key] = true
	w.Post("scroll", func() {
		delete(w.pendingScroll, key)
		if n == nil {
			if w.doc != nil {
				w.FireEvent(&w.doc.Node, "scroll", true, false)
			}
			return
		}
		w.FireEvent(n, "scroll", false, false)
	})
}

// FireScroll is called by the engine after user scrolling (n nil: viewport).
func (w *Window) FireScroll(n *dom.Node) { w.queueScrollEvent(n) }

// queueScrollEndEvent queues a scrollend event (n nil: the document).
func (w *Window) queueScrollEndEvent(n *dom.Node) {
	key := n
	if w.pendingScrollEnd == nil {
		w.pendingScrollEnd = map[*dom.Node]bool{}
	}
	if w.pendingScrollEnd[key] {
		return
	}
	w.pendingScrollEnd[key] = true
	w.Post("scroll", func() {
		delete(w.pendingScrollEnd, key)
		if n == nil {
			if w.doc != nil {
				w.FireEvent(&w.doc.Node, "scrollend", true, false)
			}
			return
		}
		if n.IsConnected() {
			w.FireEvent(n, "scrollend", false, false)
		}
	})
}

// FireScrollEnd is called by hosts after scrolling finishes (n nil: viewport).
func (w *Window) FireScrollEnd(n *dom.Node) { w.queueScrollEndEvent(n) }

// ---------------------------------------------------------------------------
// Location

type locationHost struct{ w *Window }

func (w *Window) installLocation() {
	loc := w.DefineClass("Location", "", nil, 0)
	// cur is the document's URL record (the URL Standard's components;
	// shared: never modified).
	cur := func() *urlRec {
		if w.wk == nil && w.doc != nil && strings.HasSuffix(w.doc.URL, "#") {
			// an empty fragment ("#"), which *url.URL cannot carry
			if r, ok := parseURL(w.doc.URL, nil); ok {
				return r
			}
		}
		if r := netload.RecordFromURL(w.docURL()); r != nil {
			return r
		}
		r, _ := parseURL("about:blank", nil)
		return r
	}
	get := func(name string, f func(u *urlRec) string) {
		loc.UnforgeableProp(name, func(c *Call) js.Value { return Str(f(cur())) }, func(c *Call, v js.Value) {
			w.setLocationPart(c, name, w.toStr(v))
		})
	}
	get("href", (*urlRec).String)
	get("protocol", (*urlRec).Protocol)
	get("host", (*urlRec).HostPort)
	get("hostname", (*urlRec).Hostname)
	get("port", (*urlRec).PortString)
	get("pathname", (*urlRec).PathString)
	get("search", (*urlRec).Search)
	get("hash", (*urlRec).Hash)
	loc.UnforgeableProp("origin", func(c *Call) js.Value { return Str(w.origin()) }, nil)
	// ancestorOrigins: a DOMStringList of the ancestor documents' origins,
	// parent first ([SameObject])
	var ancestors js.Value
	loc.UnforgeableProp("ancestorOrigins", func(c *Call) js.Value {
		if ancestors.IsObject() {
			return ancestors
		}
		cl := w.classes["DOMStringList"]
		if cl == nil {
			return w.NewArray()
		}
		l := &domStringList{}
		for p, i := w.parentWindow(), 0; p != nil && i < 64; p, i = p.parentWindow(), i+1 {
			l.items = append(l.items, p.effOrigin().Serialize())
		}
		ancestors = w.rt.NewExoticObject(cl.JS, l, &domStringListHooks{l: l, proto: cl.Proto()}).Value()
		return ancestors
	}, nil)
	loc.UnforgeableMethod("assign", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURLEnc(c.Str(0))
		if err != nil {
			c.DOMError("SyntaxError", "'"+c.Str(0)+"' is not a valid URL.")
		}
		w.navigate(u, false)
		return js.Undefined
	})
	loc.UnforgeableMethod("replace", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURLEnc(c.Str(0))
		if err != nil {
			c.DOMError("SyntaxError", "'"+c.Str(0)+"' is not a valid URL.")
		}
		w.navigate(u, true)
		return js.Undefined
	})
	loc.UnforgeableMethod("reload", 0, func(c *Call) js.Value {
		// A real reload (HTML "reload" the navigable): navigation type
		// "reload" and the reload cache mode, not a replace navigation.
		// The host's HistoryGo(0) reloads this window's own navigable.
		w.host.HistoryGo(0)
		return js.Undefined
	})
	loc.UnforgeableMethod("toString", 0, func(c *Call) js.Value { return Str(cur().String()) })
	loc.UnforgeableMethod("valueOf", 0, func(c *Call) js.Value { return c.This })
	w.locationObj = w.rt.NewHostObject(loc.JS, &locationHost{w})
	loc.applyUnforgeable(w.locationObj) // every Location member is [LegacyUnforgeable]
}

// setLocationPart implements the Location setters: the URL setter runs
// on a copy of the document's URL record and the copy is navigated to.
func (w *Window) setLocationPart(c *Call, part, v string) {
	if part == "href" {
		u, err := w.resolveURLEnc(v)
		if err != nil {
			c.DOMError("SyntaxError", "Failed to set the 'href' property on 'Location': '"+v+"' is not a valid URL.")
		}
		if u.Fragment == "" && strings.HasSuffix(strings.TrimRight(v, " \t\n\r\f"), "#") && u.Scheme != "javascript" {
			w.navigateEmptyFragment(u)
			return
		}
		w.navigate(u, false)
		return
	}
	r := netload.RecordFromURL(w.docURL())
	if r == nil {
		return
	}
	cp := r.Clone()
	switch part {
	case "protocol":
		if !whatwgurl.BasicParse(v+":", cp, whatwgurl.StateSchemeStart) {
			c.DOMError("SyntaxError", "Failed to set the 'protocol' property on 'Location': '"+v+"' is an invalid protocol.")
		}
		if cp.Scheme != "http" && cp.Scheme != "https" {
			return
		}
	case "host", "hostname", "pathname":
		if cp.Opaque {
			return
		}
		switch part {
		case "host":
			cp.SetHost(v)
		case "hostname":
			cp.SetHostname(v)
		default:
			cp.SetPathname(v)
		}
	case "port":
		if cp.CannotHaveCredentials() {
			return
		}
		cp.SetPort(v)
	case "search":
		enc := ""
		if w.doc != nil {
			enc = w.doc.CharacterSet
		}
		cp.SetSearch(v, netload.QueryEncoder(enc))
	case "hash":
		if v != "" && v[0] == '#' {
			v = v[1:]
		}
		cp.Fragment, cp.HasFragment = "", true
		whatwgurl.BasicParse(v, cp, whatwgurl.StateFragment)
		if r.HasFragment && cp.Fragment == r.Fragment {
			return
		}
		if cp.Fragment == "" {
			// location.hash = "" keeps an empty fragment marker
			w.navigateEmptyFragment(netload.URLFromRecord(cp))
			return
		}
	}
	w.navigate(netload.URLFromRecord(cp), false)
}

// navigate performs a navigation; fragment-only changes are handled
// without a new document (hashchange).
func (w *Window) navigate(u *url.URL, replace bool) {
	w.navigateFromWindow(u, replace, w)
}

// navigateFromWindow is navigate with the window whose script initiated
// the navigation: a javascript: URL is checked against the initiator's
// CSP list (script-src-elem inline check, reported at the initiator),
// then runs in w.
func (w *Window) navigateFromWindow(u *url.URL, replace bool, initiator *Window) {
	cur := w.docURL()
	if strings.EqualFold(u.Scheme, "javascript") {
		if initiator == nil {
			initiator = w
		}
		if !initiator.cspAllowsInline(csp.InlineNavigation, nil, u.String()) {
			return
		}
		src, _ := url.PathUnescape(u.String()[len("javascript:"):])
		src, ok := w.TrustedJavaScriptURL(src) // trustedtypes.go
		if !ok {
			return
		}
		w.Post("javascript-url", func() { w.ExecuteScript(nil, src, cur.String()) })
		return
	}
	if (u.Fragment != "" || strings.HasSuffix(u.String(), "#")) && sameExceptFragment(cur, u) {
		w.fragmentNavigate(u, replace)
		return
	}
	if cur.Scheme == "http" || cur.Scheme == "https" {
		if strings.EqualFold(u.Scheme, "file") {
			w.consoleOut("error", "Not allowed to load local resource: "+u.String())
			return
		}
	}
	w.host.Navigate(u.String(), replace)
}

// navigateEmptyFragment navigates to u with an empty fragment ("#"),
// which *url.URL cannot carry: the host gets the URL string with its "#"
// (a same-document fragment navigation to the top of the document).
func (w *Window) navigateEmptyFragment(u *url.URL) {
	if sameExceptFragment(w.docURL(), u) {
		w.fragmentNavigateTo(u, u.String()+"#", false)
		return
	}
	w.navigate(u, false)
}

func sameExceptFragment(a, b *url.URL) bool {
	x, y := *a, *b
	x.Fragment, x.RawFragment, y.Fragment, y.RawFragment = "", "", "", ""
	return x.String() == y.String()
}

// fragmentNavigate implements "navigate to a fragment".
func (w *Window) fragmentNavigate(u *url.URL, replace bool) {
	w.fragmentNavigateTo(u, u.String(), replace)
}

// fragmentNavigateTo navigates to u serialized as nu (nu keeps the "#" of
// an empty fragment).
func (w *Window) fragmentNavigateTo(u *url.URL, nu string, replace bool) {
	if w.doc == nil {
		return
	}
	old := w.doc.URL
	w.doc.URL = nu
	w.swNoteURL() // Client.url (sw_container.go)
	w.historyState = nil
	w.historyStateJS = js.Undefined
	w.host.PushState(nil, "", nu, replace)
	if !replace {
		w.historyLength++
	}
	w.scrollToFragment(u.Fragment)
	if old != nu {
		w.Post("hashchange", func() {
			w.FireEventData(w, "popstate", "PopStateEvent", false, false, &EventData{Values: map[string]js.Value{"state": js.Null}})
			w.FireEventData(w, "hashchange", "HashChangeEvent", false, false, &EventData{OldURL: old, NewURL: nu})
		})
	}
}

// scrollToFragment scrolls to the indicated part of the document.
func (w *Window) scrollToFragment(frag string) {
	d := w.doc
	if frag == "" || strings.EqualFold(frag, "top") {
		d.SetTarget(nil)
		if ss, ok := w.host.(SmoothScroller); ok {
			ss.ScrollViewport(0, 0, false, true, false, ScrollBehaviorAuto)
			return
		}
		x, _ := w.host.Scroll()
		w.host.ScrollTo(x, 0)
		return
	}
	el := d.GetElementByID(frag)
	if el == nil {
		d.Walk(func(n *dom.Node) bool {
			if el == nil && n.IsHTMLElement("a") && n.GetAttr("name") == frag {
				el = n
			}
			return el == nil
		})
	}
	d.SetTarget(el)
	if el != nil {
		w.scrollIntoView(el, js.Undefined)
	}
}

// PopState is called by the engine after a same-document history
// traversal: the document URL becomes url, history.state the
// deserialized state, and popstate (plus hashchange if the fragment
// changed) are fired.
func (w *Window) PopState(state any, newURL string) {
	defer w.guard("PopState", w.depth)
	if w.closed || w.doc == nil {
		return
	}
	old := w.doc.URL
	w.doc.URL = newURL
	w.swNoteURL() // Client.url (sw_container.go)
	w.historyState = state
	w.historyStateJS = js.Undefined
	sv := w.historyStateValue()
	w.FireEventData(w, "popstate", "PopStateEvent", false, false, &EventData{Values: map[string]js.Value{"state": sv}})
	ou, _ := netload.ParseURL(old)
	nu, _ := netload.ParseURL(newURL)
	fragChanged := ou != nil && nu != nil && ou.Fragment != nu.Fragment && sameExceptFragment(ou, nu)
	if rh, ok := w.host.(TraversalRestoreHost); ok {
		// HTML "restore persisted state": after popstate, before hashchange
		rh.RestorePersistedState(w.scrollRestoration(), fragChanged)
	} else if fragChanged {
		w.scrollToFragment(nu.Fragment)
	}
	if fragChanged {
		w.FireEventData(w, "hashchange", "HashChangeEvent", false, false, &EventData{OldURL: old, NewURL: newURL})
	}
	w.PerformMicrotaskCheckpoint()
}

func (w *Window) historyStateValue() js.Value {
	if w.historyState == nil {
		return js.Null
	}
	if w.historyStateJS.IsUndefined() {
		if s, ok := w.historyState.(*sval); ok {
			w.historyStateJS = w.deserialize(s)
		} else {
			w.historyStateJS = js.Null
		}
	}
	return w.historyStateJS
}

// ---------------------------------------------------------------------------
// History

func (w *Window) installHistory(win *Class) {
	h := w.DefineClass("History", "", nil, 0)
	h.Getter("length", func(c *Call) js.Value {
		if hl, ok := w.host.(HistoryLengther); ok {
			return Int(hl.HistoryLength())
		}
		return Int(w.historyLength)
	})
	h.Getter("state", func(c *Call) js.Value { return w.historyStateValue() })
	h.Prop("scrollRestoration", func(c *Call) js.Value { return Str(w.scrollRestoration()) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "auto" || s == "manual" {
			w.scrollRestore = s
		}
	})
	push := func(replace bool) Fn {
		return func(c *Call) js.Value {
			c.Need(2)
			s, err := w.serializeForStorage(c.Arg(0))
			c.Check(err)
			nu := w.docURL()
			if c.Has(2) && !c.Arg(2).IsNull() {
				u, err := netload.ResolveEncoding(w.docURL(), c.Str(2), nodeDocEncoding(&w.doc.Node))
				if err != nil {
					c.DOMError("SecurityError", "Invalid URL")
				}
				if !w.canRewrite(u) {
					c.DOMError("SecurityError", "A history state object with URL '"+u.String()+"' cannot be created in a document with origin '"+w.origin()+"' and URL '"+w.docURL().String()+"'.")
				}
				nu = u
			}
			w.doc.URL = nu.String()
			w.swNoteURL() // Client.url (sw_container.go)
			w.historyState = s
			w.historyStateJS = js.Undefined
			w.host.PushState(s, c.StrOr(1, ""), nu.String(), replace)
			if !replace {
				w.historyLength++
			}
			return js.Undefined
		}
	}
	h.Method("pushState", 2, push(false))
	h.Method("replaceState", 2, push(true))
	h.Method("back", 0, func(c *Call) js.Value { w.host.HistoryGo(-1); return js.Undefined })
	h.Method("forward", 0, func(c *Call) js.Value { w.host.HistoryGo(1); return js.Undefined })
	h.Method("go", 0, func(c *Call) js.Value {
		d := c.LongOr(0, 0)
		if d == 0 {
			w.host.Navigate(w.docURL().String(), true)
			return js.Undefined
		}
		w.host.HistoryGo(d)
		return js.Undefined
	})
	w.historyObj = w.rt.NewHostObject(h.JS, &struct{ history bool }{true})
	win.Getter("history", func(c *Call) js.Value { return w.historyObj.Value() })
}

func (w *Window) scrollRestoration() string {
	if w.scrollRestore == "" {
		return "auto"
	}
	return w.scrollRestore
}

// ---------------------------------------------------------------------------
// Navigator

func (w *Window) installNavigator(win *Class) {
	n := w.DefineClass("Navigator", "", nil, 0)
	ua := w.opts.UserAgent
	if ua == "" {
		if ld := w.host.Loader(); ld != nil && ld.UserAgent != "" {
			ua = ld.UserAgent
		} else {
			ua = netload.DefaultUserAgent
		}
	}
	langs := w.navigatorLanguages() // OS locale (uadata.go)
	lang := langs[0]
	w.rt.SetDefaultLocale(lang) // Intl follows navigator.language, as in Chromium
	str := func(name, v string) { n.Getter(name, func(c *Call) js.Value { return Str(v) }) }
	// the navigator values that go with the UA string: Firefox's shape
	// for the default (empty vendor, Gecko oscpu and productSub), or
	// the named browser's for another identity (netload/uaidentity.go)
	prof := netload.UAProfileOf(ua)
	str("userAgent", ua)
	str("appVersion", prof.AppVersion)
	str("appName", "Netscape")
	str("appCodeName", "Mozilla")
	str("product", "Gecko")
	str("productSub", prof.ProductSub)
	str("vendor", prof.Vendor)
	str("vendorSub", "")
	str("platform", prof.NavPlatform)
	if prof.HasOSCPU {
		str("oscpu", prof.OSCPU)
	}
	str("language", lang)
	n.Getter("languages", func(c *Call) js.Value { return w.navLanguages(c, langs) }) // plugins.go
	n.Getter("onLine", func(c *Call) js.Value { return Bool(true) })
	n.Getter("cookieEnabled", func(c *Call) js.Value { return Bool(true) })
	n.Getter("hardwareConcurrency", func(c *Call) js.Value { return Int(runtime.NumCPU()) })
	// Stub: maxTouchPoints is always 0; a real implementation needs the
	// platform's touch digitizer count (Android, touch screens on
	// desktops).
	n.Getter("maxTouchPoints", func(c *Call) js.Value { return Int(0) })
	n.Getter("webdriver", func(c *Call) js.Value { return Bool(false) })
	n.Getter("doNotTrack", func(c *Call) js.Value { return js.Null })
	// Global Privacy Control: the same per-request setting as the
	// Sec-GPC header the loader sends (netload.Loader.GPC)
	n.Getter("globalPrivacyControl", func(c *Call) js.Value { return Bool(gpcEnabled(w.host.Loader())) })
	n.Getter("deviceMemory", func(c *Call) js.Value { return deviceMemory() }) // plugins.go
	// plugins, mimeTypes, pdfViewerEnabled (plugins.go)
	w.installPlugins(n)
	n.Method("javaEnabled", 0, func(c *Call) js.Value { return Bool(false) })
	n.Method("sendBeacon", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURL(c.Str(0))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			c.TypeError("Failed to execute 'sendBeacon' on 'Navigator': Beacons are only supported over HTTP(S).")
		}
		u = w.cspUpgrade(u) // upgrade-insecure-requests (csp.go)
		var body []byte
		ctype := ""
		if d := c.Arg(1); !d.IsNullish() {
			if b, mime, ok := w.blobBytesOf(d); ok {
				body, ctype = b, mime
			} else if b, ok, err := w.BytesOf(d); ok && err == nil {
				body = b
			} else {
				body, ctype = []byte(c.Str(1)), "text/plain;charset=UTF-8"
			}
		}
		if len(body) > 64*1024 {
			return Bool(false)
		}
		ld := w.host.Loader()
		if ld == nil {
			return Bool(false)
		}
		// Beacon: credentials "include"; mode "cors" when the body's type
		// is not CORS-safelisted (then a preflight is needed), else
		// "no-cors"; the request origin is the effective origin
		hdr := http.Header{}
		mode := "no-cors"
		if ctype != "" {
			hdr.Set("Content-Type", ctype)
			if !isCORSSafelistedRequestHeader("Content-Type", ctype) {
				mode = "cors"
			}
		}
		if !w.cspAllowsRequest(csp.ConnectSrc, u) {
			return Bool(true) // blocked by connect-src: reported, not sent (Chromium still returns true)
		}
		docURL, org := w.netContext()
		nr := &netRequest{url: u, method: "POST", header: hdr, body: body, mode: mode, credentials: "include",
			cache: "no-store", redirect: "follow", referrer: w.clientReferrer("client"), docURL: docURL, origin: org.Serialize(), org: org,
			topURL: w.topDocURL(), crossSite: w.crossSiteAncestor(), coi: w.coiFetch(),
			loader: ld, space: w.addrSpace(), refPolicy: w.docReferrerPolicy()} // referrer.go
		w.cspNetRequest(nr)
		// through the page's request scheduler (netbudget.go): a beacon
		// flood queues instead of opening a socket per call, and fails
		// once the queue is full
		// a beacon outlives its document (it is sent from pagehide and
		// unload, then the window closes): not cancelled with w.ctx
		tctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 30*time.Second)
		w.fetchScheduled(tctx, nr, "beacon", func(fn func()) { fn() }, func(*netResponse, error) { cancel() })
		return Bool(true)
	})
	n.Method("vibrate", 1, func(c *Call) js.Value { return Bool(false) })
	n.Method("registerProtocolHandler", 2, func(c *Call) js.Value { return js.Undefined })
	w.installUserActivation(n) // useractivation.go
	obj := w.rt.NewHostObject(n.JS, &struct{ nav bool }{true})
	w.navigatorObj = obj
	win.Getter("navigator", func(c *Call) js.Value { return w.navigatorObj.Value() })
	win.Replaceable("clientInformation", func(c *Call) js.Value { return w.navigatorObj.Value() })
	w.installChromeObject(prof.Family) // window.chrome (chromeobject.go: ExposeWindowChrome)
}

// ---------------------------------------------------------------------------
// Screen

func (w *Window) installScreen(win *Class) {
	s := w.DefineClass("Screen", "EventTarget", nil, 0)
	num := func(name string, v int) { s.Getter(name, func(c *Call) js.Value { return Int(v) }) }
	live := func(name string, f func(si ScreenInfo) int) {
		s.Getter(name, func(c *Call) js.Value { return Int(f(w.screenInfo())) })
	}
	live("width", func(si ScreenInfo) int { return si.Width })
	live("height", func(si ScreenInfo) int { return si.Height })
	live("availWidth", func(si ScreenInfo) int { return si.AvailWidth })
	live("availHeight", func(si ScreenInfo) int { return si.AvailHeight })
	live("availLeft", func(si ScreenInfo) int { return si.AvailLeft })
	live("availTop", func(si ScreenInfo) int { return si.AvailTop })
	num("colorDepth", 24)
	num("pixelDepth", 24)
	s.Getter("isExtended", func(c *Call) js.Value { return Bool(false) })
	s.Handlers("change")
	w.installScreenOrientation(s) // screen.orientation (screenorientation.go)
	t := &Target{}
	w.screenObj = w.rt.NewHostObject(s.JS, t)
	t.obj = w.screenObj
	w.screenTarget = t
	w.lastScreen = w.screenInfo()
	win.Replaceable("screen", func(c *Call) js.Value { return w.screenObj.Value() })

	// visualViewport
	vv := w.DefineClass("VisualViewport", "EventTarget", nil, 0)
	vvi := w.visualViewportInfo // visualviewport.go
	vv.Getter("width", func(c *Call) js.Value { return Num(vvi().width) })
	vv.Getter("height", func(c *Call) js.Value { return Num(vvi().height) })
	vv.Getter("offsetLeft", func(c *Call) js.Value { return Num(vvi().offsetLeft) })
	vv.Getter("offsetTop", func(c *Call) js.Value { return Num(vvi().offsetTop) })
	vv.Getter("pageLeft", func(c *Call) js.Value { return Num(vvi().pageLeft) })
	vv.Getter("pageTop", func(c *Call) js.Value { return Num(vvi().pageTop) })
	vv.Getter("scale", func(c *Call) js.Value { return Num(vvi().scale) })
	vv.Handlers("resize", "scroll", "scrollend")
	vt := &Target{}
	w.visualViewport = w.rt.NewHostObject(vv.JS, vt)
	vt.obj = w.visualViewport
	win.Replaceable("visualViewport", func(c *Call) js.Value { return w.visualViewport.Value() })
}

// ---------------------------------------------------------------------------
// Crypto

// installBarProps defines the legacy Window members every browser has:
// the BarProp attributes (locationbar ... toolbar; visible is true in a
// browser window), window.external (External, whose methods do nothing)
// and originAgentCluster (false: no origin-keyed agent clusters).
func (w *Window) installBarProps(win *Class) {
	type barProp struct{}
	bp := w.DefineClass("BarProp", "", nil, 0)
	bp.Getter("visible", func(c *Call) js.Value { HostAs[*barProp](c); return Bool(true) })
	for _, k := range []string{"locationbar", "menubar", "personalbar", "scrollbars", "statusbar", "toolbar"} {
		o := w.rt.NewHostObject(bp.JS, &barProp{})
		win.Replaceable(k, func(c *Call) js.Value { return o.Value() })
	}
	type external struct{}
	ex := w.DefineClass("External", "", nil, 0)
	ex.Method("AddSearchProvider", 0, func(c *Call) js.Value { return js.Undefined })
	ex.Method("IsSearchProviderInstalled", 0, func(c *Call) js.Value { return js.Undefined })
	eo := w.rt.NewHostObject(ex.JS, &external{})
	win.Replaceable("external", func(c *Call) js.Value { return eo.Value() })
	win.Getter("originAgentCluster", func(c *Call) js.Value { return Bool(false) })
}

func (w *Window) installCrypto(win *Class) {
	cr := w.DefineClass("Crypto", "", nil, 0)
	cr.Method("getRandomValues", 1, func(c *Call) js.Value {
		c.Need(1)
		v := c.Arg(0)
		notInt := func() {
			// Blink names the view's type: "Float32", "Float64",
			// "Float16" or "DataView"
			t := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(c.Call(w.helper("tag"), js.Undefined, v).StringValue(), "[object "), "]"), "Array")
			if t == "" || !w.IsBufferSource(v) || strings.Contains(t, " ") {
				c.DOMError("TypeMismatchError", "The provided ArrayBufferView is of type which is not an integer array type.")
			}
			c.DOMError("TypeMismatchError", "The provided ArrayBufferView is of type '"+t+"', which is not an integer array type.")
		}
		o := v.Object()
		if o == nil {
			notInt()
		}
		b, kind, ok := o.TypedArrayBytes()
		if !ok {
			// a detached (or out-of-bounds) integer typed array has no
			// bytes to fill
			t := c.Call(w.helper("tag"), js.Undefined, v).StringValue()
			switch t {
			case "[object Int8Array]", "[object Uint8Array]", "[object Uint8ClampedArray]", "[object Int16Array]", "[object Uint16Array]",
				"[object Int32Array]", "[object Uint32Array]", "[object BigInt64Array]", "[object BigUint64Array]":
				if w.IsBufferSource(v) {
					return v
				}
			}
			notInt()
		}
		switch kind {
		case js.TypedFloat16, js.TypedFloat32, js.TypedFloat64:
			notInt()
		}
		if n := len(b); n > 65536 {
			c.DOMError("QuotaExceededError", fmt.Sprintf("The ArrayBufferView's byte length (%d) exceeds the number of bytes of entropy available via this API (65536).", n))
		}
		rand.Read(b) // fills the live bytes of the array
		return v
	})
	cr.Method("randomUUID", 0, func(c *Call) js.Value {
		var b [16]byte
		rand.Read(b[:])
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		return Str(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]))
	})
	obj := w.rt.NewHostObject(cr.JS, &struct{ crypto bool }{true})
	win.Getter("crypto", func(c *Call) js.Value { return obj.Value() })
}

// customElements: see customelements.go

// blobBytesOf returns the bytes and type of a Blob value (via the network
// bindings' hook).
func (w *Window) blobBytesOf(v js.Value) ([]byte, string, bool) {
	if w.blobBytes == nil {
		return nil, "", false
	}
	return w.blobBytes(v)
}

// installGlobalCommon defines the WindowOrWorkerGlobalScope members shared
// by Window and WorkerGlobalScope (iface names the interface in error
// messages): atob, btoa, structuredClone and reportError.
func (w *Window) installGlobalCommon(win *Class, iface string) {
	win.Method("atob", 1, func(c *Call) js.Value {
		c.Need(1)
		s := c.Str(0)
		b, err := netload.ForgivingBase64Decode([]byte(s))
		if err != nil {
			c.DOMError("InvalidCharacterError", "The string to be decoded is not correctly encoded.")
		}
		u := make([]uint16, len(b))
		for i, x := range b {
			u[i] = uint16(x)
		}
		return js.StringFromUTF16(u)
	})
	win.Method("btoa", 1, func(c *Call) js.Value {
		c.Need(1)
		v, err := c.RT.ToString(c.Arg(0))
		c.Check(err)
		_ = v
		units := js.String(v).UTF16()
		if c.Arg(0).IsString() {
			units = c.Arg(0).UTF16()
		}
		b := make([]byte, len(units))
		for i, u := range units {
			if u > 0xFF {
				c.DOMError("InvalidCharacterError", "The string to be encoded contains characters outside of the Latin1 range.")
			}
			b[i] = byte(u)
		}
		return Str(base64.StdEncoding.EncodeToString(b))
	})
	w.installStructuredClone(win, iface)
	win.Method("reportError", 1, func(c *Call) js.Value {
		w.reportException(c.RT.Throw(c.Arg(0)))
		return js.Undefined
	})
}

// gpcEnabled reports whether the loader sends the Global Privacy Control
// signal (navigator.globalPrivacyControl in windows and workers).
func gpcEnabled(ld *netload.Loader) bool { return ld != nil && ld.GPC != nil && ld.GPC() }
