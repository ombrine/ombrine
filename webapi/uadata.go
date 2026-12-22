package webapi

import (
	"strings"

	"browser/js"
	"browser/netload"
)

// navigator.userAgentData (User-Agent Client Hints, NavigatorUAData).
//
// Exposed like Chromium does: only in secure contexts, and only when the
// UA string is Chromium-format (the default, netload.DefaultUserAgent). The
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

type uaData struct {
	brands js.Value // frozen array, same object on every get
}

func (w *Window) installUAData() {
	nav := w.classes["Navigator"]
	ua := w.navigatorUA()
	if nav == nil || !strings.Contains(ua, "Chrome/") || !netload.IsPotentiallyTrustworthy(w.docURL()) {
		return
	}
	major := netload.ChromeMajor
	if _, rest, ok := strings.Cut(ua, "Chrome/"); ok {
		if v, _, _ := strings.Cut(rest, "."); v != "" {
			major = v
		}
	}
	freeze := func(v js.Value) js.Value {
		w.rt.Call(w.helper("freeze"), js.Undefined, v)
		return v
	}
	brandList := func(full bool) js.Value {
		var vals []js.Value
		for _, b := range netload.UABrands {
			v := b.Version
			if b.Brand == "Chromium" {
				v = major
			}
			if full {
				v += ".0.0.0"
			}
			vals = append(vals, freeze(w.PlainObject("brand", b.Brand, "version", v).Value()))
		}
		return freeze(w.NewArray(vals...))
	}
	d := &uaData{brands: brandList(false)}

	cl := w.DefineClass("NavigatorUAData", "", nil, 0)
	cl.Getter("brands", func(c *Call) js.Value { return HostAs[*uaData](c).brands })
	cl.Getter("mobile", func(c *Call) js.Value { return Bool(false) })
	cl.Getter("platform", func(c *Call) js.Value { return Str(netload.UAPlatform) })
	lowEntropy := func() *js.Object {
		return w.PlainObject("brands", d.brands, "mobile", false, "platform", netload.UAPlatform)
	}
	cl.Method("toJSON", 0, func(c *Call) js.Value { return lowEntropy().Value() })
	cl.Method("getHighEntropyValues", 1, func(c *Call) js.Value {
		c.Need(1)
		hints := c.Sequence(c.Arg(0))
		o := lowEntropy()
		for _, h := range hints {
			var v any
			switch k := w.toStr(h); k {
			case "architecture":
				v = "x86"
			case "bitness":
				v = "64"
			case "formFactors":
				v = w.StrArray([]string{"Desktop"})
			case "fullVersionList":
				v = brandList(true)
			case "model":
				v = ""
			case "platformVersion":
				v = ""
			case "uaFullVersion":
				v = major + ".0.0.0"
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
