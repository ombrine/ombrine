package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// TestPrototypeKeyOrder: interface prototypes and the global object list
// their keys in Chromium's order (constructor after the members, before
// the symbol-keyed properties); properties added by script come last.
func TestPrototypeKeyOrder(t *testing.T) {
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: "https://example.test/"})
	e.Expect(`Object.getOwnPropertyNames(DOMStringList.prototype).join()`, "length,contains,item,constructor")
	e.Expect(`Reflect.ownKeys(PluginArray.prototype).map(String).join()`, "length,item,namedItem,refresh,constructor,Symbol(Symbol.toStringTag),Symbol(Symbol.iterator)")
	e.Expect(`Object.getOwnPropertyNames(Screen.prototype).slice(0, 4).join()`, "availWidth,availHeight,width,height")
	e.Expect(`Object.getOwnPropertyNames(Navigator.prototype).slice(0, 3).join()`, "vendorSub,productSub,vendor")
	e.Expect(`DOMStringList.prototype.zz = 1; Object.getOwnPropertyNames(DOMStringList.prototype).slice(-2).join()`, "constructor,zz")
	e.Expect(`DOMStringList.prototype.constructor === DOMStringList`, "true")
	e.Expect(`Object.getOwnPropertyNames(window).slice(0, 5).join()`, "Object,Function,Array,Number,parseFloat")
	e.Expect(`var fk = []; for (var k in window) fk.push(k); fk.slice(0, 3).join()`, "window,self,document")
	e.Expect(`var zzTop = 1; var ks = Object.getOwnPropertyNames(window); ks.slice(-2).join()`, "zzTop,ks")
	// a global named "constructor" does not change which order applies;
	// a prototype whose constructor is replaced keeps definition order
	e.Expect(`var constructor = 5; Object.getOwnPropertyNames(window).slice(0, 3).join()`, "Object,Function,Array")
	e.Expect(`Screen.prototype.constructor = 1; Object.getOwnPropertyNames(Screen.prototype).indexOf('constructor') > 0`, "true")
}

// TestChromiumEnvironmentValues: values Chromium 156 shows (measured).
func TestChromiumEnvironmentValues(t *testing.T) {
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: "https://example.test/"})
	e.Expect(`[document.xmlVersion, document.xmlEncoding, document.xmlStandalone, document.wasDiscarded, document.prerendering, document.rootElement].join('|')`, "||false|false|false|")
	e.Expect(`typeof document.fragmentDirective + ',' + (document.fragmentDirective === document.fragmentDirective) + ',' + Object.prototype.toString.call(document.fragmentDirective)`, "object,true,[object FragmentDirective]")
	e.Expect(`var m = performance.memory; [Object.keys(Object.getPrototypeOf(m)).join(), m.jsHeapSizeLimit, m.usedJSHeapSize >= 10000000, m.totalJSHeapSize >= m.usedJSHeapSize, m.usedJSHeapSize % 100000, typeof MemoryInfo].join('|')`, "totalJSHeapSize,usedJSHeapSize,jsHeapSizeLimit|4395630592|true|true|0|undefined")
	e.Expect(`'emHeightAscent' in TextMetrics.prototype`, "false")
	// performance.now carries the rounding of Chromium's subtraction of
	// two clamped monotonic times, at 100 µs granularity
	e.Expect(`var ok = true; for (var i = 0; i < 200; i++) { var t = performance.now(); if (Math.abs(t * 10 - Math.round(t * 10)) > 1e-5) ok = false; } ok`, "true")
}
