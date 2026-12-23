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
	g := w.global
	self := func(c *Call) js.Value { return w.global.Value() }
	// [LegacyUnforgeable] attributes as own accessors of the global.
	g.DefineAccessor("window", w.Func("get window", 0, self), nil, true, false)
	g.DefineAccessor("self", w.Func("get self", 0, self), w.Func("set self", 1, func(c *Call) js.Value {
		w.global.DefineDataProperty("self", c.Arg(0), true, true, true)
		return js.Undefined
	}), true, true)
	g.DefineAccessor("document", w.Func("get document", 0, func(c *Call) js.Value {
		if w.doc == nil {
			return js.Null
		}
		return w.Wrap(&w.doc.Node)
	}), nil, true, false)
	g.DefineAccessor("top", w.Func("get top", 0, func(c *Call) js.Value { return w.windowValue(w.topWindow()) }), nil, true, false)

	w.installLocation()
	g.DefineAccessor("location", w.Func("get location", 0, func(c *Call) js.Value { return w.locationObj.Value() }),
		w.Func("set location", 1, func(c *Call) js.Value {
			c.Check(w.locationObj.Set(c.RT, "href", c.Arg(0)))
			return js.Undefined
		}), true, false)

	replaceable := func(name string, get Fn) {
		win.Prop(name, get, func(c *Call, v js.Value) {
			w.global.DefineDataProperty(name, v, true, true, true)
		})
	}
	replaceable("frames", self)
	replaceable("parent", func(c *Call) js.Value {
		if p := w.parentWindow(); p != nil {
			return w.windowValue(p)
		}
		return w.global.Value()
	})
	replaceable("opener", func(c *Call) js.Value { return js.Null })
	replaceable("length", func(c *Call) js.Value { return Int(len(w.frameElements())) })
	replaceable("frameElement", func(c *Call) js.Value { return w.frameElementValue() })
	win.Getter("closed", func(c *Call) js.Value { return Bool(w.closed) })
	win.Prop("name", func(c *Call) js.Value { return Str(w.targetName()) }, func(c *Call, v js.Value) { w.setTargetName(w.toStr(v)) })
	win.Prop("status", func(c *Call) js.Value { return Str(w.status) }, func(c *Call, v js.Value) { w.status = w.toStr(v) })
	win.Getter("origin", func(c *Call) js.Value { return Str(w.origin()) })
	win.Getter("isSecureContext", func(c *Call) js.Value { return Bool(netload.IsPotentiallyTrustworthy(w.docURL())) })
	win.Getter("crossOriginIsolated", func(c *Call) js.Value { return Bool(false) })
	win.Getter("event", func(c *Call) js.Value { return js.Undefined })

	vp := func() (float64, float64) { return w.host.Viewport() }
	replaceable("innerWidth", func(c *Call) js.Value { x, _ := vp(); return Num(math.Floor(x)) })
	replaceable("innerHeight", func(c *Call) js.Value { _, y := vp(); return Num(math.Floor(y)) })
	replaceable("outerWidth", func(c *Call) js.Value { x, _ := vp(); return Num(math.Floor(x)) })
	replaceable("outerHeight", func(c *Call) js.Value { _, y := vp(); return Num(math.Floor(y)) })
	for _, k := range []string{"screenX", "screenY", "screenLeft", "screenTop"} {
		replaceable(k, func(c *Call) js.Value { return Int(0) })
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
			x, y := w.host.Scroll()
			nx, ny := x, y
			if o := c.Obj(0); o != nil {
				if v := c.Get(o, "left"); !v.IsUndefined() {
					nx = w.toNum(v)
					if rel {
						nx += x
					}
				}
				if v := c.Get(o, "top"); !v.IsUndefined() {
					ny = w.toNum(v)
					if rel {
						ny += y
					}
				}
			} else if len(c.Args) >= 2 {
				nx, ny = c.Num(0), c.Num(1)
				if rel {
					nx, ny = nx+x, ny+y
				}
			}
			nx, ny = finiteOr(nx, x), finiteOr(ny, y)
			w.host.ScrollTo(math.Max(0, nx), math.Max(0, ny))
			if ax, ay := w.host.Scroll(); ax != x || ay != y {
				w.queueScrollEvent(nil)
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
	win.Method("print", 0, func(c *Call) js.Value { return js.Undefined })
	win.Method("open", 0, func(c *Call) js.Value {
		u, target := c.StrOr(0, ""), c.StrOr(1, "_blank")
		if wo, ok := w.host.(WindowOpener); ok {
			wo.OpenWindow(u, target)
		}
		return js.Null
	})
	win.Method("close", 0, func(c *Call) js.Value { return js.Undefined })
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
				w.FireEvent(w.doc, "scroll", true, false)
			}
			return
		}
		w.FireEvent(n, "scroll", false, false)
	})
}

// FireScroll is called by the engine after user scrolling (n nil: viewport).
func (w *Window) FireScroll(n *dom.Node) { w.queueScrollEvent(n) }

// ---------------------------------------------------------------------------
// Location

type locationHost struct{ w *Window }

func (w *Window) installLocation() {
	loc := w.DefineClass("Location", "", nil, 0)
	cur := func() *url.URL { return w.docURL() }
	get := func(name string, f func(u *url.URL) string) {
		loc.Prop(name, func(c *Call) js.Value { return Str(f(cur())) }, func(c *Call, v js.Value) {
			w.setLocationPart(c, name, w.toStr(v))
		})
	}
	get("href", func(u *url.URL) string { return u.String() })
	get("protocol", func(u *url.URL) string { return u.Scheme + ":" })
	get("host", func(u *url.URL) string { return u.Host })
	get("hostname", func(u *url.URL) string { return u.Hostname() })
	get("port", func(u *url.URL) string { return u.Port() })
	get("pathname", urlPathname)
	get("search", func(u *url.URL) string {
		if u.RawQuery == "" {
			return ""
		}
		return "?" + u.RawQuery
	})
	get("hash", func(u *url.URL) string {
		f := u.EscapedFragment()
		if f == "" {
			return ""
		}
		return "#" + f
	})
	loc.Getter("origin", func(c *Call) js.Value { return Str(w.origin()) })
	loc.Getter("ancestorOrigins", func(c *Call) js.Value { return w.NewArray() })
	loc.Method("assign", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURLEnc(c.Str(0))
		if err != nil {
			c.DOMError("SyntaxError", "'"+c.Str(0)+"' is not a valid URL.")
		}
		w.navigate(u, false)
		return js.Undefined
	})
	loc.Method("replace", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURLEnc(c.Str(0))
		if err != nil {
			c.DOMError("SyntaxError", "'"+c.Str(0)+"' is not a valid URL.")
		}
		w.navigate(u, true)
		return js.Undefined
	})
	loc.Method("reload", 0, func(c *Call) js.Value {
		w.host.Navigate(cur().String(), true)
		return js.Undefined
	})
	loc.Method("toString", 0, func(c *Call) js.Value { return Str(cur().String()) })
	loc.Method("valueOf", 0, func(c *Call) js.Value { return c.This })
	w.locationObj = w.rt.NewHostObject(loc.JS, &locationHost{w})
}

func urlPathname(u *url.URL) string {
	if u.Opaque != "" {
		return u.Opaque
	}
	p := u.EscapedPath()
	if p == "" {
		switch u.Scheme {
		case "http", "https", "ws", "wss", "ftp", "file":
			return "/"
		}
	}
	return p
}

func (w *Window) setLocationPart(c *Call, part, v string) {
	if part == "href" {
		u, err := w.resolveURLEnc(v)
		if err != nil {
			c.TypeError("Failed to set the 'href' property on 'Location': '%s' is not a valid URL.", v)
		}
		w.navigate(u, false)
		return
	}
	u := *w.docURL()
	switch part {
	case "protocol":
		u.Scheme = strings.TrimSuffix(strings.ToLower(v), ":")
	case "host":
		u.Host = v
	case "hostname":
		if p := u.Port(); p != "" {
			u.Host = v + ":" + p
		} else {
			u.Host = v
		}
	case "port":
		if v == "" {
			u.Host = u.Hostname()
		} else {
			u.Host = u.Hostname() + ":" + v
		}
	case "pathname":
		if !strings.HasPrefix(v, "/") {
			v = "/" + v
		}
		u.Path, u.RawPath = v, ""
		if pu, err := url.Parse("http://x" + v); err == nil {
			u.Path, u.RawPath = pu.Path, pu.RawPath
		}
	case "search":
		u.RawQuery = strings.TrimPrefix(v, "?")
		u.ForceQuery = false
	case "hash":
		v = strings.TrimPrefix(v, "#")
		u.Fragment, u.RawFragment = "", ""
		if f, err := url.PathUnescape(v); err == nil {
			u.Fragment = f
			u.RawFragment = v
		} else {
			u.Fragment = v
		}
		if v == "" {
			// location.hash = "" keeps an empty fragment marker
			nu, _ := url.Parse(u.String() + "#")
			if nu != nil {
				w.navigate(nu, false)
				return
			}
		}
	}
	nu, err := netload.ParseURL(u.String())
	if err != nil {
		c.TypeError("Invalid URL")
	}
	w.navigate(nu, false)
}

// navigate performs a navigation; fragment-only changes are handled
// without a new document (hashchange).
func (w *Window) navigate(u *url.URL, replace bool) {
	cur := w.docURL()
	if u.Scheme == "javascript" {
		src, _ := url.PathUnescape(strings.TrimPrefix(u.String(), "javascript:"))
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

func sameExceptFragment(a, b *url.URL) bool {
	x, y := *a, *b
	x.Fragment, x.RawFragment, y.Fragment, y.RawFragment = "", "", "", ""
	return x.String() == y.String()
}

// fragmentNavigate implements "navigate to a fragment".
func (w *Window) fragmentNavigate(u *url.URL, replace bool) {
	if w.doc == nil {
		return
	}
	old := w.doc.URL
	nu := u.String()
	w.doc.URL = nu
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
	w.historyState = state
	w.historyStateJS = js.Undefined
	sv := w.historyStateValue()
	w.FireEventData(w, "popstate", "PopStateEvent", false, false, &EventData{Values: map[string]js.Value{"state": sv}})
	ou, _ := url.Parse(old)
	nu, _ := url.Parse(newURL)
	if ou != nil && nu != nil && ou.Fragment != nu.Fragment && sameExceptFragment(ou, nu) {
		w.scrollToFragment(nu.Fragment)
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
			s, err := w.serialize(c.Arg(0))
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
	str("userAgent", ua)
	str("appVersion", strings.TrimPrefix(ua, "Mozilla/"))
	str("appName", "Netscape")
	str("appCodeName", "Mozilla")
	str("product", "Gecko")
	str("productSub", "20030107")
	// a Chromium-format UA (the default) comes with Chromium's navigator
	// shape: vendor "Google Inc." and no Gecko-only oscpu (uadata.go)
	chromeUA := strings.Contains(ua, "Chrome/")
	if chromeUA {
		str("vendor", "Google Inc.")
	} else {
		str("vendor", "")
	}
	str("vendorSub", "")
	str("platform", w.navigatorPlatform())
	if !chromeUA {
		str("oscpu", w.navigatorPlatform())
	}
	str("language", lang)
	n.Getter("languages", func(c *Call) js.Value {
		a := w.StrArray(langs)
		c.Call(w.helper("freeze"), js.Undefined, a)
		return a
	})
	n.Getter("onLine", func(c *Call) js.Value { return Bool(true) })
	n.Getter("cookieEnabled", func(c *Call) js.Value { return Bool(true) })
	n.Getter("hardwareConcurrency", func(c *Call) js.Value { return Int(runtime.NumCPU()) })
	n.Getter("maxTouchPoints", func(c *Call) js.Value { return Int(0) })
	n.Getter("webdriver", func(c *Call) js.Value { return Bool(false) })
	n.Getter("doNotTrack", func(c *Call) js.Value { return js.Null })
	n.Getter("pdfViewerEnabled", func(c *Call) js.Value { return Bool(false) })
	n.Getter("deviceMemory", func(c *Call) js.Value { return Int(8) })
	n.Getter("plugins", func(c *Call) js.Value { return w.NewArray() })
	n.Getter("mimeTypes", func(c *Call) js.Value { return w.NewArray() })
	n.Method("javaEnabled", 0, func(c *Call) js.Value { return Bool(false) })
	n.Method("sendBeacon", 1, func(c *Call) js.Value {
		c.Need(1)
		u, err := w.resolveURL(c.Str(0))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			c.TypeError("Failed to execute 'sendBeacon' on 'Navigator': Beacons are only supported over HTTP(S).")
		}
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
		docURL, org := w.netContext()
		nr := &netRequest{url: u, method: "POST", header: hdr, body: body, mode: mode, credentials: "include",
			cache: "no-store", redirect: "follow", referrer: "client", docURL: docURL, origin: org.Serialize(), org: org,
			topURL: w.topDocURL(), loader: ld, space: w.addrSpace()}
		// through the page's request scheduler (netbudget.go): a beacon
		// flood queues instead of opening a socket per call, and fails
		// once the queue is full
		tctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
		w.fetchScheduled(tctx, nr, "beacon", func(fn func()) { fn() }, func(*netResponse, error) { cancel() })
		return Bool(true)
	})
	n.Method("vibrate", 1, func(c *Call) js.Value { return Bool(false) })
	n.Method("registerProtocolHandler", 2, func(c *Call) js.Value { return js.Undefined })
	obj := w.rt.NewHostObject(n.JS, &struct{ nav bool }{true})
	w.navigatorObj = obj
	win.Getter("navigator", func(c *Call) js.Value { return w.navigatorObj.Value() })
	win.Getter("clientInformation", func(c *Call) js.Value { return w.navigatorObj.Value() })
}

// ---------------------------------------------------------------------------
// Screen

func (w *Window) installScreen(win *Class) {
	s := w.DefineClass("Screen", "EventTarget", nil, 0)
	sw, sh := w.opts.ScreenWidth, w.opts.ScreenHeight
	if sw <= 0 || sh <= 0 {
		sw, sh = 1920, 1080
	}
	num := func(name string, v int) { s.Getter(name, func(c *Call) js.Value { return Int(v) }) }
	num("width", sw)
	num("height", sh)
	num("availWidth", sw)
	num("availHeight", sh)
	num("availLeft", 0)
	num("availTop", 0)
	num("colorDepth", 24)
	num("pixelDepth", 24)
	s.Getter("isExtended", func(c *Call) js.Value { return Bool(false) })
	so := w.rt.NewObject()
	typ := "landscape-primary"
	if sh > sw {
		typ = "portrait-primary"
	}
	so.DefineDataProperty("type", Str(typ), false, true, true)
	so.DefineDataProperty("angle", Int(0), false, true, true)
	so.DefineDataProperty("onchange", js.Null, true, true, true)
	for _, m := range []string{"addEventListener", "removeEventListener"} {
		so.DefineDataProperty(m, w.Func(m, 2, func(c *Call) js.Value { return js.Undefined }).Value(), true, false, true)
	}
	so.DefineDataProperty("lock", w.Func("lock", 1, func(c *Call) js.Value {
		return w.RejectedPromise(DOMErr("NotSupportedError", "screen.orientation.lock() is not available on this device."))
	}).Value(), true, false, true)
	so.DefineDataProperty("unlock", w.Func("unlock", 0, func(c *Call) js.Value { return js.Undefined }).Value(), true, false, true)
	s.Getter("orientation", func(c *Call) js.Value { return so.Value() })
	t := &Target{}
	w.screenObj = w.rt.NewHostObject(s.JS, t)
	t.obj = w.screenObj
	win.Getter("screen", func(c *Call) js.Value { return w.screenObj.Value() })

	// visualViewport
	vv := w.DefineClass("VisualViewport", "EventTarget", nil, 0)
	vv.Getter("width", func(c *Call) js.Value { x, _ := w.host.Viewport(); return Num(x) })
	vv.Getter("height", func(c *Call) js.Value { _, y := w.host.Viewport(); return Num(y) })
	vv.Getter("offsetLeft", func(c *Call) js.Value { return Int(0) })
	vv.Getter("offsetTop", func(c *Call) js.Value { return Int(0) })
	vv.Getter("pageLeft", func(c *Call) js.Value { x, _ := w.host.Scroll(); return Num(x) })
	vv.Getter("pageTop", func(c *Call) js.Value { _, y := w.host.Scroll(); return Num(y) })
	vv.Getter("scale", func(c *Call) js.Value { return Int(1) })
	vv.Handlers("resize", "scroll", "scrollend")
	vt := &Target{}
	w.visualViewport = w.rt.NewHostObject(vv.JS, vt)
	vt.obj = w.visualViewport
	win.Getter("visualViewport", func(c *Call) js.Value { return w.visualViewport.Value() })
}

// ---------------------------------------------------------------------------
// Crypto

func (w *Window) installCrypto(win *Class) {
	cr := w.DefineClass("Crypto", "", nil, 0)
	cr.Method("getRandomValues", 1, func(c *Call) js.Value {
		c.Need(1)
		v := c.Arg(0)
		notInt := func() {
			c.DOMError("TypeMismatchError", "The provided ArrayBufferView is of type which is not an integer array type.")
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
