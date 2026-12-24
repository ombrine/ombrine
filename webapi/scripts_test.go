package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/netload"
	"browser/webapi/webapitest"
)

func TestMicrotasksBetweenTrustedListeners(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`var log = []; var d = document.getElementById('d');
	d.addEventListener('x', function(){ log.push('l1'); Promise.resolve().then(function(){ log.push('m1') }) });
	d.addEventListener('x', function(){ log.push('l2') });`)
	e.W.DispatchEvent(e.Doc.GetElementByID("d"), dom.NewEvent("x", false, false))
	e.Expect(`log.join()`, "l1,m1,l2")
	// synthetic dispatch from script: microtasks run after the outer script
	e.Expect(`log = []; d.dispatchEvent(new Event('x')); log.join()`, "l1,l2")
	e.Expect(`log.join()`, "l1,l2,m1")
}

func TestScriptErrorsReporting(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`var errs = []; window.addEventListener('error', function(e){ errs.push(e.message + '|' + e.filename + '|' + e.lineno) })`)
	e.W.ExecuteScript(nil, "var x = ;", "http://example.test/bad.js")
	e.W.ExecuteScript(nil, "\n\nundefinedFn()", "http://example.test/ref.js")
	e.Expect(`errs.join('\n')`, "Uncaught SyntaxError: Unexpected token ';'|http://example.test/bad.js|1\nUncaught ReferenceError: undefinedFn is not defined|http://example.test/ref.js|3")
	if n := len(e.Errors()); n != 2 {
		t.Errorf("errors %q", e.Errors())
	}
}

func TestDynamicScriptsAndModules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ext.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`window.extRan = (window.extRan || 0) + 1; window.extCurrent = document.currentScript && document.currentScript.id;`))
		case "/mod.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`export const answer = 42; export default function hi() { return 'hi' }`))
		case "/dep.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`import { answer } from './mod.js'; window.depAnswer = answer;`))
		case "/404.js":
			http.NotFound(w, r)
		default:
			w.Write([]byte(`<!doctype html><body></body>`))
		}
	}))
	defer srv.Close()
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: srv.URL + "/", Loader: netload.NewLoader()})
	// inline dynamic script runs synchronously on insertion
	e.Expect(`var s = document.createElement('script'); s.textContent = 'window.inl = document.currentScript === s'; document.body.appendChild(s); window.inl`, "true")
	// moving it again does not re-run
	e.Expect(`window.inl = 0; document.head.appendChild(s); window.inl`, "0")
	// non-JS type does not run
	e.Expect(`var t = document.createElement('script'); t.type = 'text/template'; t.textContent = 'window.tpl = 1'; document.body.appendChild(t); typeof window.tpl`, "undefined")
	// external dynamic script loads asynchronously, then fires load
	e.Run(`var ev = []; var x = document.createElement('script'); x.id = 'xs'; x.src = '/ext.js'; x.onload = function(){ ev.push('load') }; document.head.appendChild(x);
	var bad = document.createElement('script'); bad.src = '/404.js'; bad.onerror = function(){ ev.push('error') }; document.head.appendChild(bad);`)
	if !e.WaitJS(5*time.Second, `ev.length == 2`) {
		t.Fatalf("scripts did not load: %s", e.ConsoleText())
	}
	e.Expect(`window.extRan + ':' + window.extCurrent + ':' + ev.sort().join()`, "1:xs:error,load")
	// modules: static import resolved against the module URL, dynamic import()
	e.W.ExecuteModule(nil, `import hi, { answer } from '/mod.js'; window.modResult = hi() + answer;`, srv.URL+"/inline-module")
	e.Expect(`window.modResult`, "hi42")
	e.Run(`import('/dep.js').then(function(){ window.dynDone = depAnswer })`)
	if !e.WaitJS(5*time.Second, `window.dynDone === 42`) {
		t.Fatalf("dynamic import failed: %s", e.ConsoleText())
	}
	if errs := e.Errors(); len(errs) != 0 && !strings.Contains(strings.Join(errs, ""), "404") {
		t.Errorf("errors: %q", errs)
	}
}

// document.currentScript stays set through the microtask checkpoint that
// ends a classic script's run (HTML "execute the script element": the
// checkpoint is part of running the script; Chromium agrees), is restored
// for nested scripts, is null for modules and scripts in shadow trees,
// and is null in timers. Next.js and Turbopack chunks read it from
// promise reactions their top-level code queued.
func TestCurrentScriptMicrotasks(t *testing.T) {
	e := newEnv(t, `<script id=a></script><script id=m type=module></script><div id=host></div>`)
	e.Run(`window.L = []; window.d = function (x) { return x ? x.id || x.tagName : String(x) };`)
	a, m := e.Doc.GetElementByID("a"), e.Doc.GetElementByID("m")
	e.W.ExecuteScript(a, `L.push('sync:' + d(document.currentScript));
Promise.resolve().then(function () { L.push('then:' + d(document.currentScript)) });
queueMicrotask(function () { L.push('qm:' + d(document.currentScript)) });
(async function () { await null; await null; L.push('await:' + d(document.currentScript)) })();
setTimeout(function () { L.push('timeout:' + d(document.currentScript)) }, 0);
var n = document.createElement('script'); n.id = 'n';
n.text = "L.push('nest:' + d(document.currentScript)); Promise.resolve().then(function () { L.push('nestThen:' + d(document.currentScript)) })";
document.body.appendChild(n);
L.push('afterNest:' + d(document.currentScript));
var s = document.createElement('script'); s.id = 'sh'; s.text = "L.push('shadow:' + d(document.currentScript))";
document.getElementById('host').attachShadow({mode: 'open'}).appendChild(s);`, "https://example.test/a.js")
	e.Expect(`L.join()`, "sync:a,nest:n,afterNest:a,shadow:null,then:a,qm:a,nestThen:a,await:a")
	e.Expect(`String(document.currentScript)`, "null")
	if !e.WaitJS(5*time.Second, `L.length == 9`) {
		t.Fatalf("timer did not run: %s", e.ConsoleText())
	}
	e.Expect(`L[8]`, "timeout:null")
	e.Run(`L = []`)
	e.W.ExecuteModule(m, `L.push('mod:' + d(document.currentScript)); Promise.resolve().then(function () { L.push('modThen:' + d(document.currentScript)) });`, "https://example.test/")
	e.Expect(`L.join()`, "mod:null,modThen:null")
	// an uncaught exception is reported while the script is current
	e.Run(`L = []; addEventListener('error', function (ev) { L.push('onerror:' + d(document.currentScript)); ev.preventDefault() })`)
	e.W.ExecuteScript(a, `Promise.resolve().then(function () { L.push('then:' + d(document.currentScript)) }); throw new Error('boom')`, "https://example.test/b.js")
	e.Expect(`L.join()`, "onerror:a,then:a")
}
