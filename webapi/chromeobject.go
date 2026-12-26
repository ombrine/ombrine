package webapi

import (
	"math"

	"browser/js"
	"browser/netload"
)

// ExposeWindowChrome is the one switch for window.chrome. Every
// Chromium-family browser (Chrome, Edge, Brave, Opera, Vivaldi) gives
// ordinary pages a `chrome` object with loadTimes(), csi() and app, and
// pages (and bot detectors) treat a "Chrome/NNN" user agent without it
// as a mismatch. With the switch on, a window whose user agent is of
// the Chromium family (netload.UAFamilyChromium: the Chrome and Edge
// identities and custom "Chrome/" strings) gets that object; windows with
// any other identity (the default Firefox identity, Firefox, Safari, tools,
// custom strings without "Chrome/") never do. Nothing in it is invented: loadTimes() and csi()
// report this page's own load timings (the PerformanceTiming values in
// Chromium's legacy shapes) and chrome.app says, truthfully, that no
// Chrome app is installed. chrome.runtime and the other extension APIs
// are absent, as on ordinary pages in Chromium. Set it to false to
// remove window.chrome everywhere.
var ExposeWindowChrome = true

// installChromeObject defines window.chrome for a Chromium-family user
// agent (see ExposeWindowChrome). Shapes as measured in Chromium 156.
func (w *Window) installChromeObject(family netload.UAFamily) {
	if !ExposeWindowChrome || family != netload.UAFamilyChromium || w.wk != nil {
		return
	}
	rt := w.rt
	chrome := rt.NewObject()

	// loadTimes and csi are anonymous functions with a prototype
	// (callable with new) that return a fresh object, whatever `this` is
	legacyFn := func(body func() *js.Object) js.Value {
		f := rt.NewConstructor("", 0, func(rt *js.Runtime, this js.Value, args []js.Value, nt *js.Object) (js.Value, error) {
			return body().Value(), nil
		})
		p := rt.NewObject()
		p.DefineDataProperty("constructor", f.Value(), true, false, true)
		f.DefineDataProperty("prototype", p.Value(), true, false, false)
		return f.Value()
	}
	// PerformanceTiming values: ms since the epoch, 0 while unset
	sec := func(name string) js.Value { return Num(w.legacyEpoch(name) / 1000) }
	// Stub (partly): loadTimes() reports this page's real timings, but
	// firstPaintAfterLoadTime is always 0 and wasAlternateProtocolAvailable
	// always false: the engine does not record a paint after load or
	// Alt-Svc availability for the document.
	chrome.DefineDataProperty("loadTimes", legacyFn(func() *js.Object {
		o := rt.NewObject()
		set := func(k string, v js.Value) { o.DefineDataProperty(k, v, true, true, true) }
		proto, committed := w.chromeNavProtocol()
		set("requestTime", sec("navigationStart"))
		set("startLoadTime", sec("navigationStart"))
		if committed {
			set("commitLoadTime", sec("responseStart"))
		} else {
			set("commitLoadTime", Int(0))
		}
		set("finishDocumentLoadTime", sec("domContentLoadedEventEnd"))
		set("finishLoadTime", sec("loadEventEnd"))
		fp := 0.0
		if p := w.perf.rend.paint; len(p) > 0 {
			fp = math.Floor(w.timeOriginMS()+p[0].start) / 1000
		}
		set("firstPaintTime", Num(fp))
		set("firstPaintAfterLoadTime", Int(0))
		set("navigationType", Str(chromeNavType(w.perf.navT.typ)))
		alpn := proto != "" && w.docURL().Scheme == "https"
		set("wasFetchedViaSpdy", Bool(proto == "h2" || proto == "h3"))
		set("wasNpnNegotiated", Bool(alpn))
		switch {
		case alpn:
			set("npnNegotiatedProtocol", Str(proto))
		case committed:
			set("npnNegotiatedProtocol", Str("unknown"))
		default:
			set("npnNegotiatedProtocol", Str(""))
		}
		set("wasAlternateProtocolAvailable", Bool(false))
		if proto == "" {
			proto = "unknown"
		}
		set("connectionInfo", Str(proto))
		return o
	}), true, true, true)
	chrome.DefineDataProperty("csi", legacyFn(func() *js.Object {
		o := rt.NewObject()
		set := func(k string, v js.Value) { o.DefineDataProperty(k, v, true, true, true) }
		set("startE", Num(w.legacyEpoch("navigationStart")))
		set("onloadT", Num(w.legacyEpoch("domContentLoadedEventEnd")))
		// time since the navigation started, at the resolution scripts
		// get everywhere else (timeclamp.go)
		set("pageT", Num(w.nowMS()))
		set("tran", Int(chromeTransition(w.perf.navT.typ)))
		return o
	}), true, true, true)

	// chrome.app: the hosted-app API of Chrome; there are no Chrome apps
	// here, which is what every member reports
	app := rt.NewObject()
	appFn := func(name string, fn Fn) {
		f := w.Func(name, 0, fn)
		app.DefineDataProperty(name, f.Value(), true, true, true)
	}
	noArgs := func(c *Call, name string) {
		if len(c.Args) > 0 {
			panic(throwSignal{&jsErr{kind: js.TypeError, msg: "Error in invocation of app." + name + "(): "}})
		}
	}
	// Stub: chrome.app always reports that no Chrome app is installed
	// (isInstalled false, getDetails null, installState "not_installed",
	// runningState "cannot_run"). A real implementation needs hosted or
	// packaged app support, which this browser does not have.
	app.DefineDataProperty("isInstalled", Bool(false), true, true, true)
	appFn("getDetails", func(c *Call) js.Value { noArgs(c, "getDetails"); return js.Null })
	appFn("getIsInstalled", func(c *Call) js.Value { noArgs(c, "getIsInstalled"); return Bool(false) })
	appFn("installState", func(c *Call) js.Value {
		cb := c.Arg(0)
		if len(c.Args) > 1 || !(cb.IsNullish() || cb.IsCallable()) {
			panic(throwSignal{&jsErr{kind: js.TypeError, msg: "Error in invocation of app.installState(optional function callback): "}})
		}
		if cb.IsCallable() {
			w.Post("chrome.app", func() { w.CallFunction(cb, js.Undefined, Str("not_installed")) })
		}
		return js.Undefined
	})
	appFn("runningState", func(c *Call) js.Value { noArgs(c, "runningState"); return Str("cannot_run") })
	app.DefineDataProperty("InstallState", w.PlainObject("DISABLED", "disabled", "INSTALLED", "installed", "NOT_INSTALLED", "not_installed").Value(), true, true, true)
	app.DefineDataProperty("RunningState", w.PlainObject("CANNOT_RUN", "cannot_run", "READY_TO_RUN", "ready_to_run", "RUNNING", "running").Value(), true, true, true)
	chrome.DefineDataProperty("app", app.Value(), true, true, true)

	w.global.DefineDataProperty("chrome", chrome.Value(), true, true, true)
}

// chromeNavProtocol is the protocol the document was fetched with
// ("h2", "http/1.1", ...; "" when unknown) and whether it came from a
// network response at all (false: about:blank, srcdoc).
func (w *Window) chromeNavProtocol() (proto string, committed bool) {
	if nav := w.perf.nav; nav != nil && nav.res != nil {
		return nav.res.nextHop, nav.res.respStart > 0 || nav.res.nextHop != ""
	}
	return "", false
}

// chromeNavType is loadTimes().navigationType for a navigation timing
// type. A new navigation is "Other": the engine does not tell a followed
// link from a typed address here.
func chromeNavType(typ string) string {
	switch typ {
	case "reload":
		return "Reload"
	case "back_forward":
		return "BackForward"
	}
	return "Other"
}

// chromeTransition is csi().tran, Chromium's legacy transition code.
func chromeTransition(typ string) int {
	switch typ {
	case "reload":
		return 16
	case "back_forward":
		return 6
	}
	return 15
}
