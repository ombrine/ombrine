package webapi_test

import "testing"

// WebIDL ECMAScript binding rules (WPT idlharness,
// webidl/ecmascript-binding). D(o, k) describes a property as
// kind,enumerable,configurable,writable-or-setter.
const describe = `function D(o,k){var d=Object.getOwnPropertyDescriptor(o,k);if(!d)return "none";return [("value" in d)?"data":"accessor",!!d.enumerable,!!d.configurable,("writable" in d)?!!d.writable:typeof d.set].join(":")}`

func TestWebIDLGlobalMembers(t *testing.T) {
	e := newEnv(t, `<p>`)
	e.Run(describe)
	// [Global] Window: attributes and operations are own properties of
	// the global, [LegacyUnforgeable] ones non-configurable
	e.Expect(`D(window,"document")`, "accessor:true:false:undefined")
	e.Expect(`D(window,"location")`, "accessor:true:false:function")
	e.Expect(`D(window,"self")`, "accessor:true:true:function")
	e.Expect(`D(window,"name")`, "accessor:true:true:function")
	e.Expect(`D(window,"alert")`, "data:true:true:true")
	e.Expect(`D(window,"crypto")`, "accessor:true:true:undefined")
	e.Expect(`[D(Window.prototype,"name"), D(Window.prototype,"alert")].join()`, "none,none")
	// BarProp, External, originAgentCluster
	e.Expect(`D(window,"menubar")`, "accessor:true:true:function")
	e.Expect(`[locationbar.visible, Object.getPrototypeOf(toolbar) === BarProp.prototype, external.AddSearchProvider(), originAgentCluster].join()`, "true,true,,false")
	e.Expect(`(function(){ try { new BarProp() } catch (e) { return e.name } })()`, "TypeError")
	// the global's prototype chain is immutable
	e.Expect(`(function(){try{Object.setPrototypeOf(window,{});return "set"}catch(e){return e.name}})()`, "TypeError")
	e.Expect(`Reflect.setPrototypeOf(Window.prototype,{})`, "false")
	// [Replaceable]
	e.Expect(`window.screen = 5; [window.screen, D(window,"screen")].join()`, "5,data:true:true:true")
	// var declarations meet the own accessors, as in browsers
	e.Expect(`typeof window.closed`, "boolean")
}

func TestWebIDLMembers(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(describe)
	// operations are enumerable, @@iterator is not
	e.Expect(`[D(Node.prototype,"appendChild"), D(NodeList.prototype,Symbol.iterator), D(Crypto.prototype,"getRandomValues"), D(CSS,"escape")].join()`,
		"data:true:true:true,data:false:true:true,data:true:true:true,data:true:true:true")
	// attribute accessor functions are named "get x"/"set x"
	e.Expect(`Object.getOwnPropertyDescriptor(Element.prototype,"id").get.name + "|" + Object.getOwnPropertyDescriptor(Element.prototype,"id").set.name`, "get id|set id")
	// [LegacyUnforgeable]: own non-configurable properties of instances
	e.Expect(`[D(location,"href"), D(location,"assign"), D(Location.prototype,"href"), D(document,"location"), D(new Event("x"),"isTrusted")].join()`,
		"accessor:true:false:function,data:true:false:false,none,accessor:true:false:function,accessor:true:false:undefined")
	// [PutForwards]
	e.Expect(`var d = document.getElementById("d"); d.style = "color: red"; d.classList = "a b"; [d.getAttribute("style"), d.className].join()`, "color: red;,a b")
	// required arguments: the function length, checked before the body
	e.Expect(`[Node.prototype.appendChild.length, Document.prototype.createElement.length, EventTarget.prototype.addEventListener.length].join()`, "1,1,2")
	e.Expect(`(function(){try{document.createElement()}catch(e){return e.name}})()`, "TypeError")
	// promise-returning operations reject instead of throwing
	e.Expect(`Object.prototype.toString.call(Blob.prototype.text.call({}))`, "[object Promise]")
	// [Unscopable]
	e.Expect(`var u = Element.prototype[Symbol.unscopables]; [String(Object.getPrototypeOf(u)), Object.keys(u).sort()].join("|")`, "null|after,append,before,prepend,remove,replaceChildren,replaceWith,slot")
	e.Expect(`Object.keys(Document.prototype[Symbol.unscopables]).sort().join()`, "append,fullscreen,prepend,replaceChildren")
	// callback interface object
	e.Expect(`[typeof NodeFilter, NodeFilter.length, "prototype" in NodeFilter, NodeFilter.SHOW_ELEMENT, Object.getPrototypeOf(NodeFilter) === Function.prototype].join()`, "function,0,false,1,true")
	// the console namespace's [[Prototype]] is an empty object
	e.Expect(`var p = Object.getPrototypeOf(console); [Reflect.ownKeys(p).length, Object.getPrototypeOf(p) === Object.prototype].join()`, "0,true")
	// indexed collections are iterable (sequence<T> conversion)
	e.Expect(`var s = document.createElement("select"); s.innerHTML = "<option>a<option>b"; [typeof HTMLSelectElement.prototype[Symbol.iterator], new Blob(s).size].join()`, "function,52") // 2 x "[object HTMLOptionElement]"
}

func TestQuotaExceededError(t *testing.T) {
	e := newEnv(t, `<p>`)
	e.Expect(`(function(){try{crypto.getRandomValues(new Uint8Array(65537))}catch(e){return [e.constructor.name, e instanceof DOMException, e.name, e.code, e.quota, e.requested].join()}})()`,
		"QuotaExceededError,true,QuotaExceededError,22,,")
	e.Expect(`var q = new QuotaExceededError("m", {quota: 2, requested: 5}); [q.quota, q.requested, q.message, q.code, Object.getPrototypeOf(QuotaExceededError) === DOMException].join()`,
		"2,5,m,22,true")
	e.Expect(`var c = structuredClone(q); [c.constructor.name, c.quota, c.requested].join()`, "QuotaExceededError,2,5")
	e.Expect(`(function(){try{new QuotaExceededError("m", {quota: 5, requested: 2})}catch(e){return e.name}})()`, "RangeError")
	e.Expect(`(function(){try{new QuotaExceededError("m", {quota: -1})}catch(e){return e.name}})()`, "RangeError")
}

// HTML attribute reflection kinds (html/dom/reflection-*).
func TestReflectionKinds(t *testing.T) {
	e := newEnv(t, `<p>`)
	// [LegacyNullToEmptyString] DOMString
	e.Expect(`var b = document.createElement("body"); b.text = null; JSON.stringify(b.getAttribute("text"))`, `""`)
	// limited to only known values, with missing/invalid defaults
	e.Expect(`var v = document.createElement("video"); var r = [v.preload]; v.setAttribute("preload", "AUTO"); r.push(v.preload); v.setAttribute("preload", "x"); r.push(v.preload); r.join()`, "metadata,auto,auto")
	e.Expect(`var i = document.createElement("img"); var r = [i.loading]; i.loading = "LAZY"; r.push(i.loading, i.getAttribute("loading")); r.join()`, "eager,lazy,LAZY")
	// unsigned long clamped to a range
	e.Expect(`var t = document.createElement("td"); t.setAttribute("colspan", "5000"); t.colSpan`, "1000")
	// textarea cols falls back to its default
	e.Expect(`var a = document.createElement("textarea"); a.setAttribute("cols", "0"); a.cols`, "20")
	// nonce: the IDL attribute is the element's nonce slot, set from the
	// content attribute but not reflected back
	e.Expect(`var s = document.createElement("script"); s.nonce = "abc"; var r = [s.nonce, s.getAttribute("nonce")]; s.setAttribute("nonce", "x"); r.push(s.nonce); r.join()`, "abc,,x")
	// formAction: the document URL when missing
	e.Expect(`document.createElement("button").formAction === document.URL`, "true")
}
