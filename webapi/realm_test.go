package webapi_test

import (
	"testing"

	"browser/dom"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// frameTestHost gives a test window one same-origin child frame: the
// first iframe element of its document shows child's document.
type frameTestHost struct {
	*webapitest.Host
	child *webapitest.Env
}

func (f *frameTestHost) FrameWindow(el *dom.Node) *webapi.Window {
	if f.child != nil && el.IsHTMLElement("iframe") {
		return f.child.W
	}
	return nil
}

func (f *frameTestHost) FrameDocument(el *dom.Node) *dom.Document {
	if f.child != nil && el.IsHTMLElement("iframe") {
		return f.child.Host.Doc
	}
	return nil
}

func (f *frameTestHost) FrameOriginKey(el *dom.Node) string {
	if f.child != nil && el.IsHTMLElement("iframe") {
		return f.child.W.EffectiveOrigin().Key()
	}
	return ""
}

// newFramePair returns a parent window whose iframe holds a same-origin
// child window.
func newFramePair(t *testing.T) (parent, child *webapitest.Env) {
	child = webapitest.New(t, `<body><p id=c>child</p></body>`)
	fh := &frameTestHost{child: child}
	parent = webapitest.New(t, `<body><iframe></iframe></body>`, webapitest.Options{
		WrapHost: func(h *webapitest.Host) webapi.Host { fh.Host = h; return fh },
	})
	el, _ := parent.Host.Doc.QuerySelector("iframe")
	if el == nil {
		t.Fatal("no iframe")
	}
	child.W.SetFrameParent(parent.W, el)
	return parent, child
}

// TestCrossRealmNodes: a window sees the nodes of a same-origin frame's
// realm with that realm's prototypes and functions, as in browsers
// (webidl/current-realm.html, dom/nodes/ParentNode-querySelector-All).
func TestCrossRealmNodes(t *testing.T) {
	p, c := newFramePair(t)
	p.Run(`var W = frames[0], d = document.querySelector('iframe').contentDocument`)
	p.Expect(`[d === W.document, d.body === W.document.body, d.querySelector('#c') === d.getElementById('c')].join()`, "true,true,true")
	// prototypes of the frame's realm
	p.Expect(`[d instanceof Document, d instanceof W.Document, Object.getPrototypeOf(d) === W.HTMLDocument.prototype, d instanceof Object, d instanceof W.Object].join()`,
		"false,true,true,false,true")
	// exceptions come from the realm of the function that threw
	p.Expect(`(function(){ try { d.querySelector('!!') } catch (e) { return [e instanceof DOMException, e.constructor === W.DOMException, e.name].join() } })()`,
		"false,true,SyntaxError")
	p.Expect(`(function(){ try { d.createElement() } catch (e) { return [e instanceof W.TypeError, Object.getPrototypeOf(W.TypeError) === W.Error].join() } })()`,
		"true,true")
	// this window's operations accept the frame's nodes (brand checks are
	// realm-independent) and their results belong to the node's realm
	p.Expect(`var x = Document.prototype.createElement.call(d, 'x'); [x instanceof W.HTMLElement, x instanceof HTMLElement, x.ownerDocument === d].join()`,
		"true,false,true")
	// nodes moved between documents keep their wrapper
	p.Expect(`var m = document.createElement('div'); d.body.appendChild(m); [m.parentNode === d.body, d.body.lastChild === m, m instanceof HTMLDivElement].join()`,
		"true,true,true")
	p.Expect(`var s = d.createElement('span'); document.body.appendChild(s); [document.body.lastChild === s, s instanceof W.HTMLSpanElement].join()`, "true,true")
	// iteration, well-known symbols, expandos and events through the membrane
	p.Expect(`[[...d.querySelectorAll('p')].length, Object.prototype.toString.call(d.body), String(d.body)].join()`,
		"1,[object HTMLBodyElement],[object HTMLBodyElement]")
	p.Run(`d.body.foo = 5`)
	c.Expect(`document.body.foo`, "5")
	p.Expect(`var got; d.body.addEventListener('ping', function(e) { got = [this === d.body, e.target === d.body].join() }); d.body.dispatchEvent(new W.Event('ping')); got`, "true,true")
	// the child sees the parent's nodes the same way
	c.Expect(`var pd = parent.document; [pd instanceof Document, pd instanceof parent.Document, pd.querySelector('iframe') === frameElement].join()`, "false,true,true")
}

// TestCrossRealmFunctionToString: another realm's
// Function.prototype.toString gives the source text of this realm's
// functions (fingerprinting scripts check functions with a clean
// iframe's toString).
func TestCrossRealmFunctionToString(t *testing.T) {
	p, _ := newFramePair(t)
	p.Run(`var W = frames[0]; function f(a) { return a + 1 }`)
	p.Expect(`W.Function.prototype.toString.call(f)`, "function f(a) { return a + 1 }")
	p.Expect(`W.Function.prototype.toString.apply(f, [])`, "function f(a) { return a + 1 }")
	p.Expect(`W.Function.prototype.call.call(W.Function.prototype.toString, f)`, "function f(a) { return a + 1 }")
	p.Expect(`W.Function.prototype.toString.call(W.eval('(function g() {})'))`, "function g() {}")
	p.Expect(`(function(){ try { W.Function.prototype.toString.call({}) } catch (e) { return e.name } })()`, "TypeError")
}

// TestCrossRealmBinaryAndSymbols: challenge scripts (Cloudflare
// Turnstile) take pristine built-ins from a fresh iframe and use them on
// their own values. A typed array passes the frame's brand checks and
// shares its memory; a symbol made by the frame is the same property key
// in both realms (two frame Symbol()s used as keys of one object stay
// distinct, instead of both becoming "undefined").
func TestCrossRealmBinaryAndSymbols(t *testing.T) {
	p, c := newFramePair(t)
	p.Run(`var W = frames[0], u = new TextEncoder().encode('abc'), dv = new DataView(u.buffer)`)
	p.Expect(`[W.ArrayBuffer.isView(u), W.ArrayBuffer.isView(dv), W.ArrayBuffer.isView({}), W.Object.prototype.toString.call(u), W.Object.prototype.toString.call(u.buffer), W.Object.prototype.toString.call(dv)].join()`,
		"true,true,false,[object Uint8Array],[object ArrayBuffer],[object DataView]")
	// typed array methods and getters of the frame accept this realm's views
	p.Expect(`[W.Function.prototype.call.call(Object.getOwnPropertyDescriptor(W.Object.getPrototypeOf(W.Uint8Array.prototype), 'length').get, u), W.Uint8Array.prototype.join.call(u, '-'), new W.TextDecoder().decode(u)].join()`,
		"3,97-98-99,abc")
	// the memory is shared both ways, and identity survives the round trip
	c.Run(`function poke(x) { x[0] = 120; return x }`)
	p.Expect(`var r = W.poke(u); [u[0], r === u, W.poke(u.subarray(1))[0], u[1]].join()`, "120,true,120,120")
	p.Expect(`var wu = new W.Uint8Array([1, 2, 3]); [ArrayBuffer.isView(wu), Object.prototype.toString.call(wu), wu.length, wu[2], Array.prototype.join.call(wu)].join()`,
		"true,[object Uint8Array],3,3,1,2,3")
	// detaching through one realm is seen in the other
	p.Expect(`var b = new W.ArrayBuffer(8), v = new Uint8Array(b); b.transfer(); [v.length, b.detached].join()`, "0,true")
	// symbols
	p.Expect(`var s1 = W.Symbol(), s2 = W.Symbol('d'), o = {}; o[s1] = 1; o[s2] = 2; [typeof s1, s1 === s2, o[s1], o[s2], String(s2), Object.getOwnPropertySymbols(o).length].join()`,
		"symbol,false,1,2,Symbol(d),2")
	c.Run(`var cs = Symbol('c'), co = {}; co[cs] = 7`)
	p.Expect(`[W.co[W.cs], (W.co[W.cs] = 8, W.co[W.cs])].join()`, "7,8")
	c.Expect(`co[cs]`, "8")
	// freezing the other window's objects (Object.freeze defines every
	// property through the membrane)
	c.Run(`var carr = [1, 2]`)
	p.Expect(`var fa = Object.freeze(W.carr); [fa === W.carr, (function(){ 'use strict'; try { W.carr[0] = 9; return 'no' } catch (e) { return e.name } })()].join()`, "true,TypeError")
	c.Expect(`[Object.isFrozen(carr), carr[0]].join()`, "true,1")
	p.Expect(`var pa = [3, 4], fz = W.Object.freeze(pa); [fz === pa, Object.isFrozen(pa)].join()`, "true,true")
	p.Expect(`var dp = {}; W.Object.defineProperty(dp, 'k', {value: 5, enumerable: false}); [dp.k, Object.keys(dp).length].join()`, "5,0")
	// this realm's built-ins on the frame's objects with internal slots
	c.Run(`var cwm = new WeakMap(), cws = new WeakSet(), cm = new Map([[1, 'a']]), ck = {}; cwm.set(ck, 'v'); cws.add(ck)`)
	p.Expect(`[WeakMap.prototype.get.call(W.cwm, W.ck), WeakSet.prototype.has.call(W.cws, W.ck), Map.prototype.get.call(W.cm, 1), Function.prototype.call.call(Object.getOwnPropertyDescriptor(Map.prototype, 'size').get, W.cm)].join()`,
		"v,true,a,1")
	p.Expect(`var nk = {}; WeakMap.prototype.set.call(W.cwm, nk, 3); [W.cwm.get(nk), WeakMap.prototype.has.call(W.cwm, nk)].join()`, "3,true")
	p.Expect(`(function(){ try { WeakMap.prototype.get.call(W.ck, 1) } catch (e) { return e instanceof W.TypeError } })()`, "true")
	p.Expect(`Function.prototype.toString.call(W.poke)`, "function poke(x) { x[0] = 120; return x }")
}

// TestClosedRealm checks a removed frame's realm: its objects stay
// usable and its promises settle, but its functions do not run as event
// listeners or event handlers of other windows' targets.
func TestClosedRealm(t *testing.T) {
	p, c := newFramePair(t)
	p.Run(`var W = frames[0]; var calls = 0;
		var ts = new W.TransformStream(); var rd = ts.readable.getReader().read();
		var wr = ts.writable.getWriter();
		var onl = W.eval('(function(){ parent.calls++ })');
		var t = document.createElement('div');
		t.addEventListener('x', onl); t.onx = null; t.setAttribute('onclick', '');
		t.onclick = onl;`)
	c.W.Close()
	p.Run(`var settled = '';
		Promise.all([wr.write('A'), rd]).then(function(r){ settled = r[1].value }, function(e){ settled = 'rejected ' + e });
		t.dispatchEvent(new Event('x')); t.click();`)
	p.Expect(`settled`, "A")
	p.Expect(`calls`, "0")
}

// TestCrossRealmMicrotaskCheckpoint: windows of one frame tree share an
// event loop, so a microtask checkpoint runs only when no script of any
// of them is running. A parent script that clicks a frame's buttons must
// not see the frame's promise jobs run between the clicks (Speedometer
// TodoMVC-Preact deleted only some items), and the frame's jobs run when
// the parent's script ends.
func TestCrossRealmMicrotaskCheckpoint(t *testing.T) {
	p, c := newFramePair(t)
	c.Run(`var b = document.createElement('button'); document.body.appendChild(b);
		b.addEventListener('click', function () { Promise.resolve().then(function () { parent.log.push('micro') }) })`)
	p.Run(`var log = []; var W = frames[0], fb = W.document.querySelector('button');
		fb.click(); log.push('after1'); fb.click(); log.push('after2'); var during = log.join()`)
	p.Expect(`during`, "after1,after2")
	p.Expect(`log.join()`, "after1,after2,micro,micro")
	// the other way round: the frame calls into its parent
	p.Run(`var pb = document.createElement('button'); document.body.appendChild(pb); log = [];
		pb.addEventListener('click', function () { Promise.resolve().then(function () { log.push('pmicro') }) })`)
	c.Run(`var pd = parent.document.querySelector('button'); pd.click(); parent.log.push('cafter'); var cduring = parent.log.join()`)
	c.Expect(`cduring`, "cafter")
	p.Expect(`log.join()`, "cafter,pmicro")
}

// TestCrossRealmTimerOrder: the windows of a frame tree share one event
// loop, so their timers run in deadline and scheduling order across
// windows even though the host runs one window's pass after the other's
// (Speedometer React-Stockcharts: the frame's rAF-as-setTimeout callbacks
// queued by a parent step must run before the parent's later setTimeout).
func TestCrossRealmTimerOrder(t *testing.T) {
	p, c := newFramePair(t)
	c.Clock = p.Clock
	p.Run(`var log = [], W = frames[0];
		W.eval("setTimeout(function () { parent.log.push('f1') }, 0)");
		setTimeout(function () { log.push('p1') }, 0);
		W.eval("setTimeout(function () { parent.log.push('f2') }, 0)")`)
	for i := 0; i < 3; i++ {
		p.W.RunDueTimers(p.Clock)
		c.W.RunDueTimers(p.Clock)
	}
	p.Expect(`log.join()`, "f1,p1,f2")
	// a window whose passes stop (its timer stays pending) does not stall
	// the other: it yields once, then runs
	p.Run(`log = []; W.eval("setTimeout(function () { parent.log.push('f3') }, 0)"); setTimeout(function () { log.push('p2') }, 0)`)
	p.W.RunDueTimers(p.Clock)
	p.W.RunDueTimers(p.Clock)
	p.Expect(`log.join()`, "p2")
	c.W.RunDueTimers(p.Clock)
	p.Expect(`log.join()`, "p2,f3")
}

// TestCrossRealmWindowThis: one realm's Window operations called with
// another same-origin realm's Window as `this` run on that Window
// (WebIDL: the brand check accepts any realm's Window; ad scripts take
// clean timers from a hidden iframe with frame.setTimeout.bind(window)).
// An undefined `this` means the function's own global.
func TestCrossRealmWindowThis(t *testing.T) {
	p, c := newFramePair(t)
	p.Run(`var W = frames[0]; function t(name, fn) { try { return name + ':' + fn(); } catch (e) { return name + ':' + e.name; } }`)
	p.Expect(`[
	  t('setTimeout', function () { return typeof W.setTimeout.bind(window)(function () {}, 0); }),
	  t('setInterval', function () { clearInterval(W.setInterval.bind(window)(function () {}, 1000)); return 'ok'; }),
	  t('getComputedStyle', function () { return W.getComputedStyle.call(window, document.body).display; }),
	  t('addEventListener', function () { W.EventTarget.prototype.addEventListener.call(window, 'x', function () {}); return 'ok'; }),
	  t('atob', function () { return W.atob.call(window, 'YQ=='); }),
	  t('undefinedThis', function () { var f = W.getComputedStyle; return f(W.document.body).display; }),
	].join()`, "setTimeout:number,setInterval:ok,getComputedStyle:block,addEventListener:ok,atob:a,undefinedThis:block")
	// the timer runs on the parent window (whose task source owns it)
	// attributes: the getter reads this Window's state, the setter of a
	// [Replaceable] attribute shadows it on this Window
	p.Run(`window.name = 'top-win'`)
	c.Expect(`var d = Object.getOwnPropertyDescriptor(window, 'name'); d.get.call(parent)`, "top-win")
	c.Run(`Object.getOwnPropertyDescriptor(window, 'origin').set.call(parent, 'x')`)
	p.Expect(`String(Object.getOwnPropertyDescriptor(window, 'origin').value)`, "x")
	c.Expect(`String(window.origin === 'x')`, "false")
	c.Expect(`Object.getOwnPropertyDescriptor(window, 'document').get.call(parent) === parent.document`, "true")
	// a page script replacing the parent's setTimeout does not intercept
	// the frame's setTimeout called on the parent
	p.Run(`var hits = 0, orig = window.setTimeout; window.setTimeout = function () { hits++; return orig.apply(this, arguments) }`)
	p.Expect(`typeof W.setTimeout.call(window, function () {}, 0) + hits`, "number0")
	// the timer belongs to the parent window: it runs with the parent's
	// timers only
	c.Clock = p.Clock
	p.Run(`var fired = 0; W.setTimeout.call(window, function () { fired++ }, 0)`)
	c.W.RunDueTimers(p.Clock)
	p.Expect(`String(fired)`, "0")
	p.W.RunDueTimers(p.Clock)
	p.Expect(`String(fired)`, "1")
}
