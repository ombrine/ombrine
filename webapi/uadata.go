package webapi

import (
	"runtime"
	"strings"

	"browser/js"
	"browser/netload"
)

// navigator.userAgentData (User-Agent Client Hints, NavigatorUAData).
//
// Exposed like Chromium does: only in secure contexts, and only when the
// UA string is Chromium-format (the Chrome and Edge identities and custom
// "Chrome/" strings: netload/uaidentity.go; the default Firefox identity,
// Firefox, Safari, iOS browsers and the command-line tools have none). The
// brand list and platform match the Sec-CH-UA* headers netload sends
// (netload/clienthints.go), so script and server see the same values.

// navigatorUA is the navigator.userAgent string of this window.
func (w *Window) navigatorUA() string {
	if w.opts.UserAgent != "" {
		return w.opts.UserAgent
	}
	if ld := w.host.Loader(); ld != nil && ld.UserAgent != "" {
		return ld.UserAgent
	}
	return netload.DefaultUserAgent
}

// navigatorLanguages is navigator.languages: Options.Language (plus its
// base language) when set, else the loader's preferred languages
// (netload.SystemLanguages: en-US, or the OS locale in the GUI) unless the
// embedder set Loader.AcceptLanguage, so that script and the
// Accept-Language header agree.
func (w *Window) navigatorLanguages() []string {
	if lang := w.opts.Language; lang != "" {
		langs := []string{lang}
		if base, _, ok := strings.Cut(lang, "-"); ok {
			langs = append(langs, base)
		}
		return langs
	}
	if ld := w.host.Loader(); ld != nil {
		if l := ld.Languages(); len(l) > 0 {
			return l
		}
	}
	return []string{"en-US", "en"}
}

// navigatorPlatform is navigator.platform for this window's UA string.
func (w *Window) navigatorPlatform() string {
	return netload.UAProfileOf(w.navigatorUA()).NavPlatform
}

type uaData struct {
	brands js.Value // frozen array, same object on every get
}

func (w *Window) installUAData() {
	nav := w.classes["Navigator"]
	if w.wk != nil {
		nav = w.classes["WorkerNavigator"]
	}
	ua := w.navigatorUA()
	prof := netload.UAProfileOf(ua) // Chromium strings only (identities: uaidentity.go)
	if nav == nil || !prof.ClientHints || !w.secureContext() {
		return
	}
	platform := prof.CHPlatform
	mobile := prof.Mobile
	arch, bitness := netload.UAArchBitness(ua, runtime.GOARCH) // "" for Android/iOS, as Chrome
	freeze := func(v js.Value) js.Value {
		w.rt.Call(w.helper("freeze"), js.Undefined, v)
		return v
	}
	brandList := func(full bool) js.Value {
		bs := prof.Brands
		if full {
			bs = prof.FullBrands
		}
		var vals []js.Value
		for _, b := range bs {
			vals = append(vals, freeze(w.PlainObject("brand", b.Brand, "version", b.Version).Value()))
		}
		return freeze(w.NewArray(vals...))
	}
	d := &uaData{brands: brandList(false)}

	cl := w.DefineClass("NavigatorUAData", "", nil, 0)
	cl.Getter("brands", func(c *Call) js.Value { return HostAs[*uaData](c).brands })
	cl.Getter("mobile", func(c *Call) js.Value { return Bool(mobile) })
	cl.Getter("platform", func(c *Call) js.Value { return Str(platform) })
	lowEntropy := func() *js.Object {
		return w.PlainObject("brands", d.brands, "mobile", mobile, "platform", platform)
	}
	cl.Method("toJSON", 0, func(c *Call) js.Value { return lowEntropy().Value() })
	cl.PromiseMethod("getHighEntropyValues", 1, func(c *Call) js.Value {
		c.Need(1)
		hints := c.Sequence(c.Arg(0))
		o := lowEntropy()
		for _, h := range hints {
			var v any
			switch k := w.toStr(h); k {
			case "architecture":
				v = arch
			case "bitness":
				v = bitness
			case "formFactors":
				ff := "Desktop"
				if mobile {
					ff = "Mobile"
				}
				v = w.StrArray([]string{ff})
			case "fullVersionList":
				v = brandList(true)
			// Stub: model and platformVersion are "" and wow64 false
			// for every machine; a real implementation would report the
			// OS version (and the device model on Android), as Chromium
			// does, subject to the privacy policy for client hints.
			case "model":
				v = ""
			case "platformVersion":
				v = ""
			case "uaFullVersion":
				v = prof.FullVersion
			case "wow64":
				v = false
			default:
				continue
			}
			o.DefineDataProperty(w.toStr(h), w.ToJS(v), true, true, true)
		}
		return w.ResolvedPromise(o.Value())
	})
	obj := w.rt.NewHostObject(cl.JS, d).Value()
	nav.Getter("userAgentData", func(c *Call) js.Value { return obj })
}
