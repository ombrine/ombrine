package webapi_test

import (
	"testing"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// pdfHost is a test host with the built-in PDF viewer (webapi.PDFViewerHost).
type pdfHost struct{ *webapitest.Host }

func (pdfHost) PDFViewerEnabled() bool { return true }

// TestNavigatorPlugins checks navigator.plugins / mimeTypes /
// pdfViewerEnabled against the shapes measured in Chromium 156: with a
// PDF viewer, the five fixed PDF plugins and two MIME types; without one,
// empty lists.
func TestNavigatorPlugins(t *testing.T) {
	e := webapitest.New(t, `<p>x</p>`, webapitest.Options{
		URL:      "https://example.test/",
		WrapHost: func(h *webapitest.Host) webapi.Host { return pdfHost{h} },
	})
	check(t, e,
		`var p = navigator.plugins, m = navigator.mimeTypes; [Object.prototype.toString.call(p), p.length, m.length, navigator.pdfViewerEnabled].join()`,
		"[object PluginArray],5,2,true",
		`Object.getOwnPropertyNames(p).join('|')`,
		"0|1|2|3|4|PDF Viewer|Chrome PDF Viewer|Chromium PDF Viewer|Microsoft Edge PDF Viewer|WebKit built-in PDF",
		`Object.keys(p).join('|')`, "0|1|2|3|4",
		`var a = []; for (var k in p) a.push(k); a.join()`, "0,1,2,3,4,length,item,namedItem,refresh",
		`JSON.stringify(p[0])`, `{"0":{},"1":{}}`,
		`[p === navigator.plugins, p[0] === p.item(0), p.namedItem('PDF Viewer') === p[0], p['Chrome PDF Viewer'] === p[1]].join()`,
		"true,true,true,true",
		`var d = Object.getOwnPropertyDescriptor(p, 0), n = Object.getOwnPropertyDescriptor(p, 'PDF Viewer'); [d.enumerable, d.configurable, d.writable, n.enumerable, n.configurable, n.writable].join()`,
		"true,true,false,false,true,false",
		`[m[0].type, m[1].type, m[0].enabledPlugin === p[0], p[0].name, p[0].filename].join()`,
		"application/pdf,text/pdf,true,PDF Viewer,internal-pdf-viewer",
		`PluginArray.prototype[Symbol.iterator] === Array.prototype.values`, "true",
	)
	plain := webapitest.New(t, `<p>x</p>`)
	check(t, plain, `[navigator.plugins.length, navigator.mimeTypes.length, navigator.pdfViewerEnabled].join()`, "0,0,false")
}

// TestScreenOrientation checks screen.orientation on a desktop screen.
func TestScreenOrientation(t *testing.T) {
	e := secureEnv(t, `<p>x</p>`)
	check(t, e,
		`var o = screen.orientation; [o instanceof ScreenOrientation, o instanceof EventTarget, o === screen.orientation, o.type, o.angle, o.unlock()].join()`,
		"true,true,true,landscape-primary,0,",
	)
	e.Run(`var lk = []; screen.orientation.lock('portrait').catch(function(e){ lk.push(e.name + ': ' + e.message) });
		screen.orientation.lock('bogus').catch(function(e){ lk.push(e.name) })`)
	e.RunTasks()
	check(t, e, `lk.join(' | ')`, "NotSupportedError: screen.orientation.lock() is not available on this device. | TypeError")
}

// TestNavigatorLanguagesSameObject: navigator.languages returns the same
// frozen array until the languages change, as in Chromium.
func TestNavigatorLanguagesSameObject(t *testing.T) {
	e := newEnv(t, `<p>x</p>`)
	check(t, e, `navigator.languages === navigator.languages && navigator.languages[0] === navigator.language`, "true")
}

// TestWindowChrome checks window.chrome for a Chromium-family user agent
// and its absence for the Firefox default and explicit Firefox identities.
func TestWindowChrome(t *testing.T) {
	def := newEnv(t, `<p>x</p>`)
	check(t, def, `typeof chrome`, "undefined")

	e := webapitest.New(t, `<p>x</p>`, webapitest.Options{Window: webapi.Options{
		UserAgent: netload.ChromeUA("linux")}})
	check(t, e,
		`[typeof chrome, Object.keys(chrome).join('|'), typeof chrome.loadTimes, typeof chrome.csi, typeof chrome.runtime].join()`,
		"object,loadTimes|csi|app,function,function,undefined",
		`[chrome.app.isInstalled, chrome.app.getIsInstalled(), JSON.stringify(chrome.app.getDetails())].join()`, "false,false,null",
		`typeof chrome.loadTimes().requestTime + ',' + typeof chrome.csi().startE`, "number,number",
	)
	ff := webapitest.New(t, `<p>x</p>`, webapitest.Options{Window: webapi.Options{
		UserAgent: "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"}})
	check(t, ff, `typeof chrome`, "undefined")
}
