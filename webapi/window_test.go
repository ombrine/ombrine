package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestTimersVirtualClock(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`
	var log = [];
	var t0 = performance.now();
	setTimeout(function(){ log.push('b@' + (performance.now() - t0)) }, 20);
	setTimeout(function(){ log.push('a@' + (performance.now() - t0)) }, 10);
	setTimeout(function(x, y){ log.push('args:' + x + y) }, 10, 1, 2);
	var cleared = setTimeout(function(){ log.push('never') }, 5);
	clearTimeout(cleared);
	var n = 0, iv = setInterval(function(){ n++; if (n == 3) clearInterval(iv) }, 100);
	setTimeout("log.push('string')", 30);
	`)
	e.Advance(15 * time.Millisecond)
	e.Expect(`log.join()`, "a@10,args:12")
	e.Advance(20 * time.Millisecond)
	e.Expect(`log.join()`, "a@10,args:12,b@20,string")
	e.Advance(time.Second)
	e.Expect(`n`, "3")
	check(t, e,
		`typeof setTimeout(function(){}) + (setTimeout(function(){}) > 0)`, "numbertrue",
	)
	noErrors(t, e)
}

func TestTimerNestingClamp(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`
	var times = [], start = performance.now();
	function f() { times.push(performance.now() - start); if (times.length < 8) setTimeout(f, 0); }
	setTimeout(f, 0);
	`)
	e.Advance(100 * time.Millisecond)
	// timers scheduled from a task with nesting level >= 5 are clamped to 4ms
	e.Expect(`times.join()`, "0,0,0,0,0,4,8,12")
	noErrors(t, e)
}

func TestMicrotaskTaskOrdering(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`
	var log = [];
	setTimeout(function(){ log.push('timeout1'); Promise.resolve().then(function(){ log.push('micro-in-timeout1') }) }, 0);
	setTimeout(function(){ log.push('timeout2') }, 0);
	Promise.resolve().then(function(){ log.push('p1') }).then(function(){ log.push('p2') });
	queueMicrotask(function(){ log.push('qm') });
	new MutationObserver(function(){ log.push('mo') }).observe(document.getElementById('d'), {attributes: true});
	document.getElementById('d').setAttribute('x', '1');
	(async function(){ log.push('async-start'); await null; log.push('after-await') })();
	log.push('sync');
	`)
	e.Expect(`log.join()`, "async-start,sync,p1,qm,mo,after-await,p2")
	e.Advance(0)
	e.Expect(`log.slice(7).join()`, "timeout1,micro-in-timeout1,timeout2")
	// microtasks run between listeners of a trusted (engine) event
	noErrors(t, e)
}

func TestRequestAnimationFrame(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`var frames = []; function f(ts){ frames.push(typeof ts); if (frames.length < 3) requestAnimationFrame(f) } requestAnimationFrame(f); var id = requestAnimationFrame(function(){ frames.push('x') }); cancelAnimationFrame(id);`)
	if !e.W.HasAnimationFrameCallbacks() {
		t.Fatal("expected rAF callbacks")
	}
	e.Frame()
	e.Expect(`frames.join()`, "number")
	e.Frame()
	e.Frame()
	e.Frame()
	e.Expect(`frames.join()`, "number,number,number")
	if e.W.HasAnimationFrameCallbacks() {
		t.Error("no callbacks expected")
	}
	e.Run(`var idle; requestIdleCallback(function(d){ idle = typeof d.timeRemaining() + d.didTimeout })`)
	e.Advance(10 * time.Millisecond)
	e.Expect(`idle`, "numberfalse")
	noErrors(t, e)
}

func TestMutationObserver(t *testing.T) {
	e := newEnv(t, `<div id=r><p id=c>text</p></div>`)
	e.Run(`
	var recs = [];
	var r = document.getElementById('r'), c = document.getElementById('c');
	var mo = new MutationObserver(function(list, obs) {
		list.forEach(function(m){
			recs.push([m.type, m.target.id || m.target.nodeName, m.addedNodes.length, m.removedNodes.length, m.attributeName, m.oldValue].join(':'));
		});
		recs.push('obs:' + (obs === mo));
	});
	mo.observe(r, {childList: true, subtree: true, attributes: true, attributeOldValue: true, characterData: true, characterDataOldValue: true});
	r.setAttribute('a', '1');
	r.setAttribute('a', '2');
	c.firstChild.data = 'new';
	var s = document.createElement('span');
	r.appendChild(s);
	r.removeChild(c);
	c.setAttribute('after', 'removed'); // transient registration still observes
	`)
	e.Expect(`recs.join(' | ')`, "attributes:r:0:0:a: | attributes:r:0:0:a:1 | characterData:#text:0:0::text | childList:r:1:0:: | childList:r:0:1:: | attributes:c:0:0:after: | obs:true")
	check(t, e,
		`recs = []; c.setAttribute('x', 'y'); mo.takeRecords().length`, "0",
		`mo.disconnect(); r.setAttribute('z', '1'); mo.takeRecords().length`, "0",
		`var mo2 = new MutationObserver(function(){}); mo2.observe(r, {attributeFilter: ['keep']}); r.setAttribute('skip', 1); r.setAttribute('keep', 1); var tr = mo2.takeRecords(); tr.length + tr[0].attributeName`, "1keep",
		`(function(){ try { mo2.observe(r, {}) } catch (e) { return e.constructor.name } })()`, "TypeError",
		`(function(){ try { mo2.observe(r, {childList: true, attributeOldValue: true, attributes: false}) } catch (e) { return e.constructor.name } })()`, "TypeError",
	)
	e.Advance(0)
	e.Expect(`recs.length`, "0")
	noErrors(t, e)
}

func TestStructuredClone(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`var o = {a: 1, s: 'x', n: null, u: undefined, d: new Date(5), r: /ab+c/gi, m: new Map([[1, {z: 2}]]), st: new Set([1, 'two']), arr: [1, , 3], big: 10n, neg0: -0, nan: NaN}; o.self = o; var c = structuredClone(o); c !== o && c.self === c`, "true",
		`c.d instanceof Date && c.d.getTime()`, "5",
		`c.r.source + c.r.flags`, "ab+cgi",
		`c.m.get(1).z + ',' + c.st.has('two')`, "2,true",
		`c.arr.length + ',' + (1 in c.arr)`, "3,false",
		`typeof c.big + c.big`, "bigint10",
		`Object.is(c.neg0, -0) + ',' + Number.isNaN(c.nan) + ',' + ('u' in c)`, "true,true,true",
		`var buf = new Uint8Array([1,2,3]); var cb = structuredClone({b: buf, v: new DataView(buf.buffer, 1)}); cb.b instanceof Uint8Array && cb.b.join() + ':' + cb.v.getUint8(0)`, "1,2,3:2",
		`var shared = {x:1}; var cs = structuredClone([shared, shared]); cs[0] === cs[1]`, "true",
		`var e2 = structuredClone(new RangeError('boom')); e2 instanceof RangeError && e2.message`, "boom",
		`structuredClone(new Number(3)) instanceof Number`, "true",
		`(function(){ try { structuredClone(function(){}) } catch (e) { return e.name + ':' + (e instanceof DOMException) } })()`, "DataCloneError:true",
		`(function(){ try { structuredClone({s: Symbol()}) } catch (e) { return e.name } })()`, "DataCloneError",
		`(function(){ try { structuredClone(document.body) } catch (e) { return e.name } })()`, "DataCloneError",
		`(function(){ try { structuredClone(window) } catch (e) { return e.name } })()`, "DataCloneError",
		`var cl = structuredClone(Object.assign(Object.create({inherited: 1}), {own: 2})); cl.own + ',' + cl.inherited`, "2,undefined",
	)
	noErrors(t, e)
}

func TestLocalStorage(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`localStorage.setItem('a', 1); localStorage.getItem('a') + typeof localStorage.getItem('a')`, "1string",
		`localStorage.b = 'x'; localStorage.getItem('b')`, "x",
		`localStorage['c'] = {}; localStorage.c`, "[object Object]",
		`localStorage.length`, "3",
		`localStorage.key(0) + localStorage.key(1) + localStorage.key(5)`, "abnull",
		`Object.keys(localStorage).join()`, "a,b,c",
		`'a' in localStorage && !('zz' in localStorage)`, "true",
		`localStorage.getItem('zz')`, "null",
		`delete localStorage.a; localStorage.getItem('a')`, "null",
		`localStorage.removeItem('b'); localStorage.length`, "1",
		`localStorage.setItem('getItem', 'v'); typeof localStorage.getItem + localStorage.getItem('getItem')`, "functionv",
		`localStorage.clear(); localStorage.length`, "0",
		`sessionStorage.setItem('s', 1); sessionStorage.length + localStorage.length`, "1",
		`localStorage instanceof Storage && localStorage === window.localStorage`, "true",
		`(function(){ try { localStorage.setItem('big', 'x'.repeat(6 * 1024 * 1024)) } catch (e) { return e.name } })()`, "QuotaExceededError",
		`JSON.stringify(localStorage)`, "{}",
	)
	if v, _ := e.Local.Get("big"); v != "" {
		t.Error("quota not enforced")
	}
	noErrors(t, e)
}

func TestGetComputedStyleAndCSSOM(t *testing.T) {
	e := newEnv(t, `<style id=st>.a { color: rgb(255, 0, 0); margin-top: 3px } @media (min-width: 100px) { .m { width: 50px } }</style>
	<div id=d class="a m" style="padding-left: 4px">x</div><span id=s>y</span>`)
	check(t, e,
		`var d = document.getElementById('d'); var cs = getComputedStyle(d); cs.color`, "rgb(255, 0, 0)",
		`cs.marginTop + ',' + cs.getPropertyValue('margin-top') + ',' + cs['margin-top']`, "3px,3px,3px",
		`cs.paddingLeft`, "4px",
		`cs.display + ',' + getComputedStyle(document.getElementById('s')).display`, "block,inline",
		`cs.width`, "50px",
		`d.style.color = 'blue'; cs.color`, "rgb(0, 0, 255)",
		`cs.length > 100 && typeof cs[0]`, "string",
		`(function(){ try { cs.color = 'red' } catch (e) { return e.name } })()`, "NoModificationAllowedError",
		`d.style.paddingLeft + ',' + d.style.length`, "4px,2",
		`d.style.cssText`, "padding-left: 4px; color: blue;",
		`d.style.setProperty('margin', '1px 2px'); d.style.marginRight + ',' + d.style.margin`, "2px,1px 2px",
		`d.style.removeProperty('margin'); d.style.marginRight`, "",
		`d.style.setProperty('color', 'green', 'important'); d.style.getPropertyPriority('color')`, "important",
		`d.style.cssFloat = 'left'; d.style.float + (d.getAttribute('style').indexOf('float: left') > 0)`, "lefttrue",
		`d.style.backgroundColor = 'red'; d.style['background-color']`, "red",
		`d.style.webkitTransform = 'rotate(1deg)'; typeof d.style.webkitTransform`, "string",
		`d.style.color = ''; d.style.color`, "",
		`d.style.cssText = 'top: 1px'; d.getAttribute('style')`, "top: 1px;",
		`d.setAttribute('style', 'left: 2px'); d.style.left + d.style.top`, "2px",
		`d.style.width = 'bogus'; d.style.width`, "",
		`'transition' in d.style && 'transform' in d.style && !('fooBar' in d.style)`, "true",
		// only Chromium's names: Leaflet treats 'OTransition' in style as Opera 12 (no 3D)
		`['OTransition', 'MozTransform', 'msTransform', 'webkitTouchCallout', 'maskPositionX', 'WebkitTransform', 'webkitBoxOrient', '-webkit-transform', '-moz-transform'].map(p => p in d.style).join()`, "false,false,false,false,false,true,true,true,false",
		`d.style = 'right: 3px'; d.style.right`, "3px",
		`getComputedStyle(d, '::before').content`, "none",
		`document.styleSheets.length`, "1",
		`var sh = document.styleSheets[0]; sh === document.getElementById('st').sheet && sh.cssRules.length`, "2",
		`sh.cssRules[0].selectorText + '|' + sh.cssRules[0].style.color`, ".a|rgb(255, 0, 0)",
		`sh.cssRules[1] instanceof CSSMediaRule && sh.cssRules[1].media.mediaText`, "(min-width: 100px)",
		`sh.insertRule('#s { color: lime }', 0); getComputedStyle(document.getElementById('s')).color`, "rgb(0, 255, 0)",
		`sh.cssRules[0].style.color = 'rgb(1, 2, 3)'; getComputedStyle(document.getElementById('s')).color`, "rgb(1, 2, 3)",
		`sh.cssRules[0].cssText`, "#s { color: rgb(1, 2, 3); }",
		`sh.deleteRule(0); getComputedStyle(document.getElementById('s')).color`, "rgb(0, 0, 0)",
		`sh.cssRules[0].selectorText = '#s'; getComputedStyle(document.getElementById('s')).color`, "rgb(255, 0, 0)",
		`(function(){ try { sh.insertRule('{{{', 0) } catch (e) { return e.name } })()`, "SyntaxError",
		`(function(){ try { sh.deleteRule(99) } catch (e) { return e.name } })()`, "IndexSizeError",
		`var cs2 = new CSSStyleSheet(); cs2.replaceSync('#s { color: rgb(9, 9, 9) }'); document.adoptedStyleSheets = [cs2]; cs2.cssRules.length + getComputedStyle(document.getElementById('s')).color`, "1rgb(9, 9, 9)",
		`CSS.supports('display', 'grid') + ',' + CSS.supports('(display: flex)') + ',' + CSS.supports('foo', 'bar')`, "true,true,false",
		`CSS.escape('a b#1')`, `a\ b\#1`,
		`CSS.escape('1a')`, `\31 a`,
		`matchMedia('(min-width: 500px)').matches + ',' + matchMedia('(max-width: 500px)').matches`, "true,false",
		`matchMedia('screen and (min-width: 100px)').media`, "screen and (min-width: 100px)",
	)
	noErrors(t, e)
}

func TestMatchMediaChange(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`var changes = []; var mql = matchMedia('(max-width: 600px)'); mql.addEventListener('change', function(e){ changes.push(e.matches + ':' + e.media) }); mql.addListener(function(e){ changes.push('legacy') });`)
	e.VW = 500
	e.W.UpdateRenderingObservers()
	e.Expect(`changes.join()`, "true:(max-width: 600px),legacy")
	e.Expect(`mql.matches`, "true")
	noErrors(t, e)
}

func TestLocationHistory(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><div id=frag style="margin-top:2000px">f</div><div style="height:2000px"></div></body>`, webapitest.Options{URL: "http://example.test:8080/dir/page.html?q=1#h"})
	check(t, e,
		`location.href`, "http://example.test:8080/dir/page.html?q=1#h",
		`[location.protocol, location.host, location.hostname, location.port, location.pathname, location.search, location.hash, location.origin].join(' ')`,
		"http: example.test:8080 example.test 8080 /dir/page.html ?q=1 #h http://example.test:8080",
		`String(location)`, "http://example.test:8080/dir/page.html?q=1#h",
		`window.origin`, "http://example.test:8080",
		`history.length`, "1",
		`history.state`, "null",
	)
	// fragment navigation: no Host.Navigate, hashchange fired asynchronously
	e.Run(`var hc = []; window.addEventListener('hashchange', function(e){ hc.push(e.oldURL.split('#')[1] + '>' + e.newURL.split('#')[1]) }); location.hash = 'frag';`)
	check(t, e, `location.hash`, "#frag", `hc.length`, "0")
	e.RunTasks()
	check(t, e, `hc.join()`, "h>frag", `scrollY > 1000`, "true")
	if len(e.Navigations) != 0 {
		t.Errorf("unexpected navigations %v", e.Navigations)
	}
	// real navigations
	e.Run(`location.href = 'other.html'`)
	e.Run(`location.assign('/abs')`)
	e.Run(`location.replace('http://x.test/')`)
	e.Run(`location.search = 'z=2'`)
	e.Run(`location.reload()`)
	want := []webapitest.Navigation{
		{URL: "http://example.test:8080/dir/other.html"},
		{URL: "http://example.test:8080/abs"},
		{URL: "http://x.test/", Replace: true},
		{URL: "http://example.test:8080/dir/page.html?z=2#frag"},
	}
	// location.reload() is a real reload of this navigable, not a replace
	// navigation (navigation type "reload", reload cache mode).
	if got := e.HistoryGos; len(got) != 1 || got[0] != 0 {
		t.Errorf("location.reload: history gos %v, want [0]", got)
	}
	e.HistoryGos = nil
	if len(e.Navigations) != len(want) {
		t.Fatalf("navigations %v", e.Navigations)
	}
	for i := range want {
		if e.Navigations[i] != want[i] {
			t.Errorf("navigation %d: got %v want %v", i, e.Navigations[i], want[i])
		}
	}
	// history
	check(t, e,
		`history.pushState({a: 1}, '', 'p2'); location.href + ' ' + history.state.a + ' ' + history.length`, "http://example.test:8080/dir/p2 1 3",
		`history.replaceState({b: 2}, '', '?r'); location.href + ' ' + history.state.b + ' ' + history.length`, "http://example.test:8080/dir/p2?r 2 3",
		`(function(){ try { history.pushState(null, '', 'http://evil.test/') } catch (e) { return e.name } })()`, "SecurityError",
		`(function(){ try { history.pushState(function(){}, '') } catch (e) { return e.name } })()`, "DataCloneError",
		`history.back(); history.forward(); history.go(-2); 1`, "1",
		`history.scrollRestoration`, "auto",
	)
	if got := e.HistoryGos; len(got) != 3 || got[0] != -1 || got[1] != 1 || got[2] != -2 {
		t.Errorf("history gos %v", got)
	}
	if len(e.PushStates) < 2 || e.PushStates[len(e.PushStates)-1].URL != "http://example.test:8080/dir/p2?r" {
		t.Errorf("pushstates %v", e.PushStates)
	}
	// engine-driven popstate with a state serialized earlier
	st := e.PushStates[len(e.PushStates)-2].State
	e.Run(`var pops = []; window.onpopstate = function(e){ pops.push(JSON.stringify(e.state)) }`)
	e.W.PopState(st, "http://example.test:8080/dir/p2")
	check(t, e, `pops.join()`, `{"a":1}`, `history.state.a`, "1", `location.pathname`, "/dir/p2")
	noErrors(t, e)
}

func TestNavigatorScreenMisc(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{Window: webapi.Options{UserAgent: "TestUA/1.0", DevicePixelRatio: 2}})
	e.DPR = 0
	check(t, e,
		`navigator.userAgent`, "TestUA/1.0",
		`navigator.language + ',' + navigator.languages.join('|')`, "en-US,en-US|en",
		`navigator.onLine + ',' + navigator.cookieEnabled + ',' + navigator.webdriver`, "true,true,false",
		`typeof navigator.hardwareConcurrency`, "number",
		`screen.width + 'x' + screen.height + ' ' + screen.colorDepth`, "1920x1080 24",
		`devicePixelRatio`, "2",
		`btoa('hello') + ' ' + atob('aGVsbG8=')`, "aGVsbG8= hello",
		`(function(){ try { btoa('\u0100') } catch (e) { return e.name } })()`, "InvalidCharacterError",
		`(function(){ try { atob('!') } catch (e) { return e.name } })()`, "InvalidCharacterError",
		`atob(' aGVs bG8 ')`, "hello",
		`typeof crypto.getRandomValues(new Uint8Array(4))[0]`, "number",
		`typeof crypto.randomUUID`, "undefined", // [SecureContext]; see TestUserAgentData
		`performance.mark('a'); performance.measure('m', 'a'); performance.getEntriesByType('mark').length + ',' + performance.getEntriesByName('m')[0].entryType`, "1,measure",
		`typeof performance.timeOrigin + (performance.now() >= 0)`, "numbertrue",
		`customElements.define('x-y', class extends HTMLElement {}); typeof customElements.get('x-y')`, "function",
		`frames === window && parent === window && top === window && window.length`, "0",
		`typeof visualViewport.width`, "number",
		`var cl = []; console.log('%s is %d years and %o', 'Bob', 42.7, {a: 1}); 1`, "1",
	)
	if !strings.Contains(e.ConsoleText(), "log: Bob is 42 years and {") {
		t.Errorf("console format: %s", e.ConsoleText())
	}
	noErrors(t, e)
}

func TestDialogs(t *testing.T) {
	e := newEnv(t, ``)
	e.DialogFunc = func(kind, msg, def string) (string, bool) {
		switch kind {
		case "confirm":
			return "", msg == "yes?"
		case "prompt":
			return "answer:" + def, true
		}
		return "", true
	}
	check(t, e,
		`alert('hi'); confirm('yes?') + ',' + confirm('no?')`, "true,false",
		`prompt('q', 'd')`, "answer:d",
	)
	if len(e.Dialogs) != 4 || e.Dialogs[0] != "alert:hi" {
		t.Errorf("dialogs %v", e.Dialogs)
	}
}

func TestConsole(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`
	console.info('i'); console.warn('w'); console.debug('d');
	console.group('G'); console.log('inner'); console.groupEnd();
	console.count(); console.count(); console.count('x');
	console.assert(false, 'msg %s', 'here'); console.assert(true, 'nope');
	console.time('t'); console.timeEnd('t');
	console.table([{a: 1, b: 'x'}, {a: 2}]);
	console.log([1, 'two', {three: 3}], null, undefined, 5n);
	console.log(document.getElementById('d'));
	console.error(new TypeError('te'));
	`)
	out := e.ConsoleText()
	for _, want := range []string{
		"info: i\n", "warn: w\n", "debug: d\n", "log: G\n", "log:   inner\n", "info: default: 1\n", "info: default: 2\n",
		"info: x: 1\n", "error: Assertion failed: msg here\n", "info: t: 0.000 ms - timer ended\n",
		"│ (index) │ a │  b  │", "log: [ 1, 'two', { three: 3 } ] null undefined 5n\n", `log: <div id="d"></div>`, "error: TypeError: te",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("console output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "nope") {
		t.Error("passing assert logged")
	}
}

func TestScriptTimeLimit(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{Window: webapi.Options{TimeLimit: 50 * time.Millisecond}})
	start := time.Now()
	e.Run(`window.before = 1; while (true) {}`)
	if time.Since(start) > 2*time.Second {
		t.Fatal("time limit not enforced")
	}
	if !strings.Contains(e.ConsoleText(), "warn: Script terminated") {
		t.Errorf("console: %s", e.ConsoleText())
	}
	// the page stays usable
	e.Expect(`window.before + 1`, "2")
	e.Run(`setTimeout(function(){ for(;;){} }, 0); setTimeout(function(){ window.after = 'ok' }, 1)`)
	e.Advance(5 * time.Millisecond)
	e.Expect(`window.after`, "ok")
}

func TestNoGoPanics(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><div id=d></div></body>`, webapitest.Options{Window: webapi.Options{TimeLimit: time.Minute}})
	// call every function on every prototype with junk arguments; nothing
	// may panic (internal errors would be reported as "internal error").
	e.Run(`
	var junk = [undefined, null, 0, -1, 1e10, NaN, '', 'x', {}, [], function(){}, Symbol('s'), document.body, window];
	var count = 0;
	var skip = /^(alert|confirm|prompt|print|open|close|write|writeln|requestAnimationFrame|setTimeout|setInterval|requestIdleCallback|queueMicrotask|reload|assign|replace|back|forward|go|pushState|replaceState|scroll|scrollTo|scrollBy|submit|click|focus|blur|showModal|show|requestFullscreen|requestPointerLock|dispatchEvent)$/;
	Object.getOwnPropertyNames(window).forEach(function(name) {
		var C = window[name];
		if (typeof C !== 'function' || !C.prototype || name === 'Function' || !/^[A-Z]/.test(name)) return;
		var objs = [C.prototype, document.body, document, window];
		Object.getOwnPropertyNames(C.prototype).forEach(function(m) {
			if (skip.test(m)) return;
			var d = Object.getOwnPropertyDescriptor(C.prototype, m);
			var fns = [d.value, d.get, d.set].filter(function(f){ return typeof f === 'function' && f !== C });
			fns.forEach(function(f) {
				objs.forEach(function(o) {
					for (var i = 0; i < junk.length; i++) {
						try { f.call(o, junk[i], junk[(i + 3) % junk.length], junk[(i + 5) % junk.length]); } catch (e) {}
						count++;
					}
				});
			});
		});
		for (var i = 0; i < junk.length; i++) { try { new C(junk[i], junk[(i+1) % junk.length]) } catch (e) {} }
	});
	window.called = count;
	`)
	for _, l := range e.Log {
		if strings.Contains(l.Text, "internal error") {
			t.Errorf("internal error: %s", l.Text)
			break
		}
	}
	e.Expect(`called > 10000`, "true")
}

func TestConsoleLimits(t *testing.T) {
	e := newEnv(t, ``)
	// one huge message is truncated, with a marker
	e.Run(`console.log('x'.repeat(200000)); console.log('%s', 'y'.repeat(200000), {a: 'z'.repeat(200000)}, 'never');
console.log({big: 'q'.repeat(300000)}); console.table([{a: 'w'.repeat(100000)}]);`)
	if len(e.Log) != 4 {
		t.Fatalf("got %d messages", len(e.Log))
	}
	for i, l := range e.Log {
		if len(l.Text) > webapi.ConsoleMaxMessageBytes {
			t.Errorf("message %d: %d bytes", i, len(l.Text))
		}
	}
	for i := 0; i < 3; i++ {
		if !strings.HasSuffix(e.Log[i].Text, "…") {
			t.Errorf("message %d not marked as truncated", i)
		}
	}
	if strings.Contains(e.Log[1].Text, "never") {
		t.Errorf("arguments after the cap were formatted")
	}
	// deep group nesting does not grow the indent without bound
	e.Log = nil
	e.Run(`for (var i = 0; i < 100000; i++) console.group(); console.log('deep'); for (var i = 0; i < 100000; i++) console.groupEnd();`)
	if len(e.Log) != 1 || len(e.Log[0].Text) > 200 {
		t.Errorf("deep group: %d entries, %d bytes", len(e.Log), len(e.Log[0].Text))
	}
	// unique count/time labels are bounded
	e.Run(`for (var i = 0; i < 5000; i++) { console.count('c' + i); console.time('t' + i) }`)
	// message count cap: one notice, then silence
	e.Log = nil
	e.Run(`for (var i = 0; i < 20000; i++) console.log(i); console.error('after')`)
	n := len(e.Log)
	if n > webapi.ConsoleMaxMessages+1 {
		t.Errorf("%d messages delivered", n)
	}
	if last := e.Log[n-1]; last.Text != webapi.ConsoleTruncatedNotice || last.Level != "warn" {
		t.Errorf("last message %+v", last)
	}
	notices := 0
	for _, l := range e.Log {
		if l.Text == webapi.ConsoleTruncatedNotice {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("%d truncation notices", notices)
	}
}
