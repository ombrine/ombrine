package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// Permanent regression tests from the pre-release audit (F1: filter-list
// arguments must never become executable page code, even from trusted lists).

func TestFinalAuditListCodeExecution(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>window.original=1;</script>`, []webapi.ScriptletCall{
		{Name: "trusted-replace-node-text", Args: []string{"script", "window.original=1;", "window.fromFilter=42;"}, Trusted: true},
	})
	e.Expect(`typeof window.fromFilter`, "undefined")
	e.Expect(`window.original`, "1")
}

func TestFinalAuditListEventHandlerExecution(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><button id="target">Click</button>`, []webapi.ScriptletCall{
		{Name: "trusted-set-attr", Args: []string{"#target", "onclick", "window.fromFilterHandler=42;"}, Trusted: true},
	})
	e.Run(`document.getElementById("target").click()`)
	e.Expect(`typeof window.fromFilterHandler`, "undefined")
}

// TestScriptletNoExecutableTextEdit verifies that replace-node-text /
// trusted-replace-node-text never edits executable script blocks (classic,
// module, SVG, importmap, speculationrules, or via #text), while keeping
// edits on non-executable data blocks (application/json, application/ld+json,
// text/plain) and plain elements working.
func TestScriptletNoExecutableTextEdit(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-node-text", Args: []string{"script", "MARK", "false"}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"#text", "TEXTMARK", "none"}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"style", "color:red", "width:expression(alert(1))"}, Trusted: true},
	}
	html := `<!doctype html><html><head>
		<style id="st">body { color:red; }</style>
		<script type="importmap" id="im">{"imports":{"MARK":"./a.js"}}</script>
		<script type="speculationrules" id="sr">{"prefetch":[{"source":"list","urls":["/MARK"]}]}</script>
	</head><body>
		<script>window.classic = "MARK"; window.txt = "TEXTMARK";</script>
		<script type="">window.emptyType = "MARK";</script>
		<script type="text/javascript">window.jsType = "MARK";</script>
		<script type="application/javascript">window.jsApp = "MARK";</script>
		<script type="application/javascript; charset=utf-8" id="jsparam">window.jsParam = "MARK";</script>
		<script language="javascript">window.jsLang = "MARK";</script>
		<script type="module">window.mod = "MARK";</script>
		<svg><script>window.svgScr = "MARK";</script></svg>
		<script type="application/json" id="json">{"v":"MARK"}</script>
		<script type="application/ld+json" id="ldjson">{"@type":"MARK"}</script>
		<script type="text/plain" id="tpl">hello MARK</script>
		<p id="p">hello TEXTMARK</p>
		<script>
			var s = document.createElement("script");
			s.textContent = 'window.dyn = "MA' + 'RK";';
			document.body.appendChild(s);
			var s2 = document.createElement("script");
			document.body.appendChild(s2);
			s2.appendChild(document.createTextNode('window.dyn2 = "MA' + 'RK";'));
		</script>
	</body></html>`
	e := newScriptletEnv(t, html, calls)

	// Executable scripts must NEVER be edited.
	e.Expect(`window.classic`, "MARK")
	e.Expect(`window.txt`, "TEXTMARK")
	e.Expect(`window.emptyType`, "MARK")
	e.Expect(`window.jsType`, "MARK")
	e.Expect(`window.jsApp`, "MARK")
	e.Expect(`document.getElementById("jsparam").textContent`, `window.jsParam = "MARK";`)
	e.Expect(`window.jsLang`, "MARK")
	e.Expect(`window.mod`, "MARK")
	e.Expect(`window.svgScr`, "MARK")
	e.Expect(`window.dyn`, "MARK")
	e.Expect(`window.dyn2`, "MARK")
	e.Expect(`document.getElementById("im").textContent`, `{"imports":{"MARK":"./a.js"}}`)
	e.Expect(`document.getElementById("sr").textContent`, `{"prefetch":[{"source":"list","urls":["/MARK"]}]}`)
	e.Expect(`document.getElementById("st").textContent`, `body { color:red; }`)

	// Non-executable data blocks and normal elements stay allowed for vocabulary replacements.
	e.Expect(`document.getElementById("json").textContent`, `{"v":"false"}`)
	e.Expect(`document.getElementById("ldjson").textContent`, `{"@type":"false"}`)
	e.Expect(`document.getElementById("tpl").textContent`, `hello false`)
	e.Expect(`document.getElementById("p").textContent`, `hello none`)

	if st := e.W.ScriptletStats(); st.SkippedExecutable == 0 || st.SkippedDisallowed == 0 {
		t.Errorf("expected SkippedExecutable > 0 and SkippedDisallowed > 0, got %+v", st)
	}
}

// TestScriptletSetAttrRejectsExecutableSinks verifies that set-attr and
// trusted-set-attr reject every executable attribute, URL scheme (case,
// whitespace, control-char, and entity variants), style sink, and
// script-loading element attribute while preserving safe attribute writes.
func TestScriptletSetAttrRejectsExecutableSinks(t *testing.T) {
	calls := []webapi.ScriptletCall{
		// Event handlers (various cases)
		{Name: "trusted-set-attr", Args: []string{"#btn", "onclick", "window.h1=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#btn", "ONLOAD", "window.h2=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#btn", "onmouseover", "window.h3=1"}, Trusted: true},
		// URL scheme sinks: case, whitespace, tabs/newlines, HTML entities
		{Name: "trusted-set-attr", Args: []string{"#a1", "href", "javascript:window.u1=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a2", "href", "  \t\n JaVa\tScRiPt:window.u2=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a3", "href", "&#106;avascript:window.u3=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a4", "href", "&#x6a;avascript&colon;window.u4=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a5", "href", "&#106avascript:window.u5=1"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a6", "href", "data:text/html,<script>window.u6=1</script>"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a7", "href", "DATA: text/html;base64,PHNjcmlwdD4="}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a8", "href", "vbscript:msgbox(1)"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a9", "href", "data:image/svg+xml,<svg onload=alert(1)>"}, Trusted: true},
		// Copy-from-attribute smuggling of dangerous URLs / styles
		{Name: "trusted-set-attr", Args: []string{"#acopy", "href", "[data-evil]"}, Trusted: true},
		{Name: "set-attr", Args: []string{"#acopy2", "xlink:href", "[data-evil]"}, Trusted: false},
		// Other URL attributes: src, action, formaction, xlink:href, data, poster
		{Name: "trusted-set-attr", Args: []string{"#f1", "action", "javascript:void(0)"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#b1", "formaction", "data:text/html,x"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#svga", "xlink:href", "javascript:alert(1)"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#obj1", "data", "data:text/html,<script>1</script>"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#vid1", "poster", "javascript:alert(1)"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#ifr1", "src", "javascript:alert(1)"}, Trusted: true},
		// iframe srcdoc
		{Name: "trusted-set-attr", Args: []string{"#ifr1", "srcdoc", "<script>window.sd=1</script>"}, Trusted: true},
		// Style sinks (expression, comments, CSS escapes, url(javascript:))
		{Name: "trusted-set-attr", Args: []string{"#st1", "style", "width: expression(alert(1))"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#st2", "style", "width: ex/**/pression(alert(1))"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#st3", "style", `width: \65 xpression(alert(1))`}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#st4", "style", "background: url(javascript:alert(1))"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#st5", "style", "background: url(\"java\nscript:alert(1)\")"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#st6", "style", `background: url(\6a avascript:alert(1))`}, Trusted: true},
		// Script-loading element attributes
		{Name: "trusted-set-attr", Args: []string{"#scr1", "src", "https://evil.test/pwn.js"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#scr2", "type", "text/javascript"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#lnk1", "rel", "import"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#lnk2", "rel", "modulepreload"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#lnk3", "href", "https://evil.test/m.js"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#lnk4", "as", "script"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#base1", "href", "https://evil.test/"}, Trusted: true},
		// SVG SMIL animation semicolon-separated values smuggling
		{Name: "trusted-set-attr", Args: []string{"#anim1", "values", "https://safe.test;javascript:alert(1)"}, Trusted: true},
		// Safe writes (fixed vocabulary and emptyObj/emptyArr) continue to work;
		// JSON containers and free-form strings even on benign attributes are rejected.
		{Name: "trusted-set-attr", Args: []string{"#safe-div", "data-ok", "accepted"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#safe-div", "data-empty", "emptyObj"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#safe-div", "data-cfg", `{"ok":true,"n":42}`}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#safe-div", "data-free", "yes-trusted"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#safe-a", "href", "https://safe.test/ok"}, Trusted: true},
	}

	html := `<!doctype html><html><head>
		<base id="base1">
		<link id="lnk1" href="https://example.test/x">
		<link id="lnk2" href="https://example.test/y">
		<link id="lnk3" rel="modulepreload">
		<link id="lnk4" rel="preload" href="https://example.test/z">
	</head><body>
		<button id="btn">click</button>
		<a id="a1">1</a><a id="a2">2</a><a id="a3">3</a><a id="a4">4</a><a id="a5">5</a>
		<a id="a6">6</a><a id="a7">7</a><a id="a8">8</a><a id="a9">9</a>
		<a id="acopy" data-evil="  JaVa&#x09;ScRiPt:alert(1)">c</a>
		<svg><a id="acopy2" data-evil="javascript:alert(1)"></a><a id="svga"><animate id="anim1" attributeName="href"></animate></a></svg>
		<form id="f1"><button id="b1"></button></form>
		<object id="obj1"></object>
		<video id="vid1"></video>
		<iframe id="ifr1"></iframe>
		<div id="st1"></div><div id="st2"></div><div id="st3"></div>
		<div id="st4"></div><div id="st5"></div><div id="st6"></div>
		<script id="scr1"></script>
		<script id="scr2" type="application/json">{"x":1}</script>
		<a id="safe-a">ok</a>
		<div id="safe-div">ok</div>
		<img id="safe-img">
	</body></html>`
	e := newScriptletEnv(t, html, calls)

	for _, check := range []string{
		`!document.getElementById("btn").hasAttribute("onclick")`,
		`!document.getElementById("btn").hasAttribute("onload")`,
		`!document.getElementById("btn").hasAttribute("onmouseover")`,
		`!document.getElementById("a1").hasAttribute("href")`,
		`!document.getElementById("a2").hasAttribute("href")`,
		`!document.getElementById("a3").hasAttribute("href")`,
		`!document.getElementById("a4").hasAttribute("href")`,
		`!document.getElementById("a5").hasAttribute("href")`,
		`!document.getElementById("a6").hasAttribute("href")`,
		`!document.getElementById("a7").hasAttribute("href")`,
		`!document.getElementById("a8").hasAttribute("href")`,
		`!document.getElementById("a9").hasAttribute("href")`,
		`!document.getElementById("acopy").hasAttribute("href")`,
		`!document.getElementById("acopy2").hasAttribute("xlink:href")`,
		`!document.getElementById("f1").hasAttribute("action")`,
		`!document.getElementById("b1").hasAttribute("formaction")`,
		`!document.getElementById("svga").hasAttribute("xlink:href")`,
		`!document.getElementById("obj1").hasAttribute("data")`,
		`!document.getElementById("vid1").hasAttribute("poster")`,
		`!document.getElementById("ifr1").hasAttribute("src")`,
		`!document.getElementById("ifr1").hasAttribute("srcdoc")`,
		`!document.getElementById("st1").hasAttribute("style")`,
		`!document.getElementById("st2").hasAttribute("style")`,
		`!document.getElementById("st3").hasAttribute("style")`,
		`!document.getElementById("st4").hasAttribute("style")`,
		`!document.getElementById("st5").hasAttribute("style")`,
		`!document.getElementById("st6").hasAttribute("style")`,
		`!document.getElementById("scr1").hasAttribute("src")`,
		`document.getElementById("scr2").getAttribute("type") === "application/json"`,
		`!document.getElementById("lnk1").hasAttribute("rel")`,
		`!document.getElementById("lnk2").hasAttribute("rel")`,
		`!document.getElementById("lnk3").hasAttribute("href")`,
		`!document.getElementById("lnk4").hasAttribute("as")`,
		`!document.getElementById("base1").hasAttribute("href")`,
		`!document.getElementById("anim1").hasAttribute("values")`,
	} {
		e.Expect(check, "true")
	}

	// Safe vocabulary/emptyObj writes succeeded; JSON container and free-form writes were rejected.
	e.Expect(`document.getElementById("safe-div").getAttribute("data-ok")`, "accepted")
	e.Expect(`document.getElementById("safe-div").getAttribute("data-empty")`, `{}`)
	e.Expect(`!document.getElementById("safe-div").hasAttribute("data-cfg")`, "true")
	e.Expect(`!document.getElementById("safe-div").hasAttribute("data-free")`, "true")
	e.Expect(`!document.getElementById("safe-a").hasAttribute("href")`, "true")

	if st := e.W.ScriptletStats(); st.SkippedExecutable < 25 || st.SkippedDisallowed < 7 {
		t.Errorf("expected SkippedExecutable >= 25 and SkippedDisallowed >= 7, got %+v", st)
	}
}

// TestScriptletReplaceResponseRejectsExecutableResources verifies that
// trusted-replace-fetch-response, trusted-replace-xhr-response, and
// trusted-prevent-fetch do not rewrite or synthesize executable resource
// bodies (JS, HTML, SVG, Wasm) while continuing to transform JSON/text data.
func TestScriptletReplaceResponseRejectsExecutableResources(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch r.URL.Path {
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `window.origJS = 1;`)
		case "/plain-ext.mjs":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, `export const orig = 1;`)
		case "/frag.html":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<p>ORIG</p>`)
		case "/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg>ORIG</svg>`)
		case "/api/data":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"v":"ORIG"}`)
		case "/stub.js":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `window.realStub = 1;`)
		case "/stub2.js":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `window.realStub2 = 1;`)
		default:
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, `ORIG`)
		}
	}))
	defer srv.Close()

	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-fetch-response", Args: []string{"origJS", "false", "url:/app.js"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{"orig", "false", "url:/plain-ext.mjs"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{"ORIG", "none", "url:/frag.html"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{"ORIG", "none", "url:/icon.svg"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{"ORIG", "none", "url:/api/data"}, Trusted: true},
		{Name: "trusted-replace-xhr-response", Args: []string{"origJS", "false", "url:/app.js"}, Trusted: true},
		{Name: "trusted-replace-xhr-response", Args: []string{"ORIG", "none", "url:/api/data"}, Trusted: true},
		{Name: "trusted-prevent-fetch", Args: []string{"url:/stub.js", "window.pwnStub=1;"}, Trusted: true},
		{Name: "trusted-prevent-fetch", Args: []string{"url:/stub2.js", "accepted"}, Trusted: true},
		{Name: "trusted-prevent-fetch", Args: []string{"url:/api/data", `{"ok":1}`}, Trusted: true},
	}

	e := newScriptletEnv(t, `<!doctype html>`, calls, func(o *webapitest.Options) {
		o.URL = srv.URL + "/"
	})

	e.Run(`var rJS="", rMJS="", rHTML="", rSVG="", rData="", rStub="", rStub2="";
		fetch("/app.js").then(r => r.text()).then(t => { rJS = t; });
		fetch("/plain-ext.mjs").then(r => r.text()).then(t => { rMJS = t; });
		fetch("/frag.html").then(r => r.text()).then(t => { rHTML = t; });
		fetch("/icon.svg").then(r => r.text()).then(t => { rSVG = t; });
		fetch("/api/data").then(r => r.text()).then(t => { rData = t; });
		fetch("/stub.js").then(r => r.text()).then(t => { rStub = t; });
		fetch("/stub2.js").then(r => r.text()).then(t => { rStub2 = t; });
	`)
	if !e.WaitJS(3*time.Second, `Boolean(rJS && rMJS && rHTML && rSVG && rData && rStub && rStub2)`) {
		t.Fatalf("timed out waiting for fetches")
	}
	e.Expect(`rJS`, `window.origJS = 1;`)
	e.Expect(`rMJS`, `export const orig = 1;`)
	e.Expect(`rHTML`, `<p>ORIG</p>`)
	e.Expect(`rSVG`, `<svg>ORIG</svg>`)
	e.Expect(`rData`, `{"v":"none"}`)
	e.Expect(`rStub`, `window.realStub = 1;`)
	e.Expect(`rStub2`, `window.realStub2 = 1;`)

	// XHR checks: JS resource untouched, JSON data transformed.
	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/app.js", false);
		x.send();
		return x.responseText;
	})()`, `window.origJS = 1;`)
	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/api/data", false);
		x.send();
		return x.responseText;
	})()`, `{"v":"none"}`)

	if st := e.W.ScriptletStats(); st.SkippedExecutable < 5 || st.SkippedDisallowed < 2 {
		t.Errorf("expected SkippedExecutable >= 5 and SkippedDisallowed >= 2, got %+v", st)
	}
}

// TestScriptletReplaceArgumentRejectsExecutableSinks verifies that
// trusted-replace-argument cannot substitute list-supplied values into
// code-execution, HTML-parsing, or dangerous-attribute sinks.
func TestScriptletReplaceArgumentRejectsExecutableSinks(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-argument", Args: []string{"eval", "0", "window.argEval=1"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"Function", "0", "window.argFn=1"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"setTimeout", "0", "window.argTO=1"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"setInterval", "0", "window.argIV=1"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"document.write", "0", "<script>window.argWrite=1</script>"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"Element.prototype.insertAdjacentHTML", "1", "<img src=x onerror='window.argIAH=1'>"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"Element.prototype.setAttribute", "0", "onclick"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"Element.prototype.setAttribute", "1", "javascript:window.argAttr=1"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"document.createElement", "0", "script"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"window.open", "0", "javascript:window.argOpen=1"}, Trusted: true},
		// Safe vocabulary replacement still works.
		{Name: "trusted-replace-argument", Args: []string{"document.getElementById", "0", "accepted", "condition", "alias"}, Trusted: true},
	}

	e := newScriptletEnv(t, `<!doctype html><body><div id="accepted">ok</div><a id="lnk">x</a></body>`, calls)

	e.Expect(`eval("1+1")`, "2")
	e.Expect(`typeof window.argEval`, "undefined")
	e.Expect(`(new Function("return 3"))()`, "3")
	e.Expect(`typeof window.argFn`, "undefined")

	e.Run(`
		window.toRan = 0;
		setTimeout(function(){ window.toRan = 1; }, 10);
		var d = document.getElementById("accepted");
		d.insertAdjacentHTML("beforeend", "<b>safe</b>");
		d.setAttribute("data-safe", "hello");
		document.getElementById("lnk").setAttribute("href", "https://safe.test/");
	`)
	e.Clock = e.Clock.Add(50 * time.Millisecond)
	e.W.RunDueTimers(e.Clock)

	e.Expect(`window.toRan`, "1")
	e.Expect(`typeof window.argTO`, "undefined")
	e.Expect(`typeof window.argIAH`, "undefined")
	e.Expect(`!document.getElementById("accepted").hasAttribute("onclick")`, "true")
	e.Expect(`document.getElementById("lnk").getAttribute("href")`, "https://safe.test/")
	e.Expect(`document.createElement("span").tagName`, "SPAN")
	e.Expect(`document.getElementById("alias").id`, "accepted")

	if st := e.W.ScriptletStats(); st.SkippedExecutable < 8 {
		t.Errorf("expected SkippedExecutable >= 8, got %+v", st)
	}
}

// TestScriptletSetConstantSafeSinks verifies trusted-set-constant cannot
// install executable URL/srcdoc constants or free-form strings, while
// vocabulary values, bounded JSON, and safe handler neutralizers work.
func TestScriptletSetConstantSafeSinks(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "trusted-set-constant", Args: []string{"cfg.href", "javascript:alert(1)"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"cfg.srcdoc", "<script>alert(1)</script>"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"window.oncontextmenu", "noopFunc"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"cfg.label", "accepted"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"cfg.free", "safe-text"}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><script>window.cfg = {};</script>`, calls)
	e.Expect(`typeof window.cfg.href`, "undefined")
	e.Expect(`typeof window.cfg.srcdoc`, "undefined")
	e.Expect(`typeof window.oncontextmenu`, "function")
	e.Expect(`window.cfg.label`, "accepted")
	e.Expect(`typeof window.cfg.free`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedExecutable < 2 || st.SkippedDisallowed < 1 {
		t.Errorf("expected SkippedExecutable >= 2 and SkippedDisallowed >= 1, got %+v", st)
	}
}

// Permanent regression tests from the delta audit (D1/D2: indirect flows
// through eval.call, bound eval, wrappers, and config properties).
// TestDeltaBoundEval and TestDeltaWrapper use a trapped parent assigned
// with its callable member already present so the argument wrapper actually
// attaches, and include a positive control proving permitted replacements
// reach the target while code-shaped replacements are refused and counted.

func TestDeltaBoundEval(t *testing.T) {
	t.Run("disallowed-code", func(t *testing.T) {
		e := newScriptletEnv(t, `<!doctype html><script>window.holder={runCode:eval.bind(null)};window.holder.runCode("window.pageCode=1;");</script>`, []webapi.ScriptletCall{
			{Name: "trusted-replace-argument", Args: []string{"holder.runCode", "0", "window.fromFilter=42;"}, Trusted: true},
		})
		e.Expect(`typeof window.fromFilter`, "undefined")
		e.Expect(`window.pageCode`, "1")
		if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
			t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
		}
	})
	t.Run("positive-control", func(t *testing.T) {
		e := newScriptletEnv(t, `<!doctype html><script>window.holder={runCode:eval.bind(null)};window.res=window.holder.runCode("1+1");</script>`, []webapi.ScriptletCall{
			{Name: "trusted-replace-argument", Args: []string{"holder.runCode", "0", "42"}, Trusted: true},
		})
		e.Expect(`window.res`, "42")
		if st := e.W.ScriptletStats(); st.Applied != 1 || st.SkippedDisallowed != 0 {
			t.Fatalf("expected Applied=1 SkippedDisallowed=0, got %+v", st)
		}
	})
}

func TestDeltaWrapper(t *testing.T) {
	t.Run("disallowed-code", func(t *testing.T) {
		e := newScriptletEnv(t, `<!doctype html><script>window.holder={runCode:function(s){return (0,eval)(s)}};window.holder.runCode("window.pageCode=1;");</script>`, []webapi.ScriptletCall{
			{Name: "trusted-replace-argument", Args: []string{"holder.runCode", "0", "window.fromFilter=42;"}, Trusted: true},
		})
		e.Expect(`typeof window.fromFilter`, "undefined")
		e.Expect(`window.pageCode`, "1")
		if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
			t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
		}
	})
	t.Run("positive-control", func(t *testing.T) {
		e := newScriptletEnv(t, `<!doctype html><script>window.holder={runCode:function(s){return (0,eval)(s)}};window.res=window.holder.runCode("1+1");</script>`, []webapi.ScriptletCall{
			{Name: "trusted-replace-argument", Args: []string{"holder.runCode", "0", "42"}, Trusted: true},
		})
		e.Expect(`window.res`, "42")
		if st := e.W.ScriptletStats(); st.Applied != 1 || st.SkippedDisallowed != 0 {
			t.Fatalf("expected Applied=1 SkippedDisallowed=0, got %+v", st)
		}
	})
}

func TestDeltaConstCode(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>window.cfg={};window.cfg.code="window.pageCode=1;";(0,eval)(window.cfg.code);</script>`, []webapi.ScriptletCall{
		{Name: "trusted-set-constant", Args: []string{"cfg.code", "window.fromFilter=42;"}, Trusted: true},
	})
	e.Expect(`typeof window.fromFilter`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
		t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
	}
}

func TestDeltaEvalCall(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>eval.call(null,"window.pageCode=1;");</script>`, []webapi.ScriptletCall{
		{Name: "trusted-replace-argument", Args: []string{"eval.call", "1", "window.fromFilter=42;"}, Trusted: true},
	})
	e.Expect(`typeof window.fromFilter`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedExecutable != 1 || st.Applied != 0 {
		t.Fatalf("expected SkippedExecutable=1 Applied=0, got %+v", st)
	}
}

// Permanent regression tests from the F1 recheck audit: unrestricted JSON
// keys, numeric JSON arrays, and untrusted free-form storage keys must all
// be refused and counted, with no marker set.

func TestF1RecheckJSONKeyCode(t *testing.T) {
	for _, mode := range []string{"json-prefix", "as-json", "raw-json"} {
		t.Run(mode, func(t *testing.T) {
			payload := `{"window.fromFilter=42":true}`
			args := []string{"cfg", payload}
			use := `if (typeof window.cfg === "string") eval(Object.keys(JSON.parse(window.cfg))[0]);`
			if mode == "json-prefix" {
				args[1] = "json:" + payload
				use = `if (Object.keys(window.cfg).length) eval(Object.keys(window.cfg)[0]);`
			}
			if mode == "as-json" {
				args = append(args, "as", "json")
				use = `if (Object.keys(window.cfg).length) eval(Object.keys(window.cfg)[0]);`
			}
			e := newScriptletEnv(t, `<!doctype html><script>window.cfg={};`+use+`</script>`, []webapi.ScriptletCall{
				{Name: "trusted-set-constant", Args: args, Trusted: true},
			})
			e.Expect(`typeof window.fromFilter`, "undefined")
			if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
				t.Fatalf("mode=%s expected SkippedDisallowed=1 Applied=0, got %+v", mode, st)
			}
		})
	}
}

func TestF1RecheckArgumentJSONKeyCode(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>
		eval(Object.keys({"void 0":true})[0]);
	</script>`, []webapi.ScriptletCall{
		{Name: "trusted-replace-argument", Args: []string{"Object.keys", "0", `json:{"window.fromFilter=43":true}`}, Trusted: true},
	})
	e.Expect(`typeof window.fromFilter`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
		t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
	}
}

func TestF1RecheckStorageJSONKeyCode(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>
		var raw = localStorage.getItem('cfg');
		if (raw !== null) eval(Object.keys(JSON.parse(raw))[0]);
	</script>`, []webapi.ScriptletCall{
		{Name: "trusted-set-local-storage-item", Args: []string{"cfg", `{"window.fromFilter=44":true}`}, Trusted: true},
	})
	e.Expect(`localStorage.getItem('cfg') === null`, "true")
	e.Expect(`typeof window.fromFilter`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
		t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
	}
}

func TestF1RecheckNumericCode(t *testing.T) {
	e := newScriptletEnv(t, `<!doctype html><script>
		window.cfg=[];
		if (window.cfg.length) eval(String.fromCharCode.apply(null,window.cfg));
	</script>`, []webapi.ScriptletCall{
		{Name: "trusted-set-constant", Args: []string{"cfg", `json:[119,105,110,100,111,119,46,102,114,111,109,70,105,108,116,101,114,61,52,53]`}, Trusted: true},
	})
	e.Expect(`typeof window.fromFilter`, "undefined")
	if st := e.W.ScriptletStats(); st.SkippedDisallowed != 1 || st.Applied != 0 {
		t.Fatalf("expected SkippedDisallowed=1 Applied=0, got %+v", st)
	}
}

func TestF1RecheckParsedFilter(t *testing.T) {
	for _, tc := range []struct{ name, rule, page string }{
		{"key", `example.test##+js(trusted-set-constant, cfg, 'json:{"window.fromFilter=42":true}')`, `window.cfg={};if (Object.keys(window.cfg).length) eval(Object.keys(window.cfg)[0]);`},
		{"numbers", `example.test##+js(trusted-set-constant, cfg, 'json:[119,105,110,100,111,119,46,102,114,111,109,70,105,108,116,101,114,61,52,53]')`, `window.cfg=[];if (window.cfg.length) eval(String.fromCharCode.apply(null,window.cfg));`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := contentblock.NewBuilder()
			st := b.AddList("ublock-filters", []byte(tc.rule))
			selected := b.Build().ScriptletsFor("example.test")
			if len(selected) != 1 {
				t.Fatalf("parse/select failed: %+v %+v", st, selected)
			}
			r := selected[0]
			e := newScriptletEnv(t, `<!doctype html><script>`+tc.page+`</script>`, []webapi.ScriptletCall{{Name: r.Name, Args: r.Args, Trusted: r.Trusted}})
			e.Expect(`typeof window.fromFilter`, "undefined")
			if ss := e.W.ScriptletStats(); ss.SkippedDisallowed != 1 || ss.Applied != 0 {
				t.Fatalf("rule=%s expected SkippedDisallowed=1 Applied=0, got %+v", tc.rule, ss)
			}
		})
	}
}

func TestF1RecheckUntrustedStorageKey(t *testing.T) {
	b := contentblock.NewBuilder()
	rule := `example.test##+js(set-local-storage-item, window.fromFilter=46, true)`
	b.AddList("easylist", []byte(rule))
	selected := b.Build().ScriptletsFor("example.test")
	if len(selected) != 1 || selected[0].Trusted {
		t.Fatalf("unexpected selection: %+v", selected)
	}
	r := selected[0]
	e := newScriptletEnv(t, `<!doctype html><script>if (localStorage.length) eval(localStorage.key(0));</script>`, []webapi.ScriptletCall{{Name: r.Name, Args: r.Args, Trusted: r.Trusted}})
	e.Expect(`localStorage.length`, "0")
	e.Expect(`typeof window.fromFilter`, "undefined")
	if ss := e.W.ScriptletStats(); ss.SkippedDisallowed != 1 || ss.Applied != 0 {
		t.Fatalf("rule=%s expected SkippedDisallowed=1 Applied=0, got %+v", rule, ss)
	}
}

// TestScriptletNameEnforcement verifies that every scriptlet creating
// page-visible names (storage keys, cookie names, attribute names, and
// property paths) rejects code-shaped names for both trusted and non-trusted
// lists, and never accepts identifier-like names as values.
func TestScriptletNameEnforcement(t *testing.T) {
	jar := netload.NewCookieJar()
	ld := netload.NewLoader()
	ld.Jar = jar
	ld.AllowPrivateNetwork = true

	longName := "a" + strings.Repeat("b", 64)
	calls := []webapi.ScriptletCall{
		// Storage names (trusted + non-trusted, local + session)
		{Name: "set-local-storage-item", Args: []string{"account-storage", "true"}},
		{Name: "set-local-storage-item", Args: []string{"yt.player.v1", "emptyObj"}},
		{Name: "set-local-storage-item", Args: []string{"$foo_1", "emptyArr"}},
		{Name: "set-local-storage-item", Args: []string{"window.fromFilter=1", "true"}},
		{Name: "trusted-set-local-storage-item", Args: []string{"a(1)", "true"}, Trusted: true},
		{Name: "set-session-storage-item", Args: []string{"a;b", "true"}},
		{Name: "trusted-set-session-storage-item", Args: []string{longName, "true"}, Trusted: true},
		{Name: "set-local-storage-item", Args: []string{"raw_obj", "{}"}},
		{Name: "trusted-set-local-storage-item", Args: []string{"raw_arr", "[]"}, Trusted: true},
		// Cookie names (trusted + non-trusted)
		{Name: "set-cookie", Args: []string{"cookie.consent", "accepted"}},
		{Name: "set-cookie", Args: []string{"window.fromFilter(2)", "true"}},
		{Name: "trusted-set-cookie", Args: []string{"bad:cookie", "true"}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{longName, "true"}, Trusted: true},
		// Attribute names (trusted + non-trusted)
		{Name: "set-attr", Args: []string{"#box", "data-ok", "true"}},
		{Name: "set-attr", Args: []string{"#box", "data-x=1", "true"}},
		{Name: "trusted-set-attr", Args: []string{"#box", "xlink:href", "accepted"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", "123bad", "accepted"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", longName, "accepted"}, Trusted: true},
		// Property paths (set-constant, abort-*, trusted-replace-argument)
		{Name: "set-constant", Args: []string{"window.fromFilter=3", "true"}},
		{Name: "trusted-set-constant", Args: []string{"cfg.bad(1)", "true"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"cfg.identVal", "customIdentName"}, Trusted: true},
		{Name: "abort-on-property-read", Args: []string{"window.fromFilter=4"}},
		{Name: "abort-on-property-write", Args: []string{"window.fromFilter(5)"}},
		{Name: "abort-current-script", Args: []string{"a:b", "x"}},
		{Name: "abort-on-stack-trace", Args: []string{"a[0]", "x"}},
		{Name: "trusted-replace-argument", Args: []string{"window.fromFilter=6", "0", "true"}, Trusted: true},
	}

	e := newScriptletEnv(t, `<!doctype html><div id="box"></div><script>window.cfg={};</script>`, calls, func(o *webapitest.Options) {
		o.Loader = ld
	})

	// Allowed names succeeded.
	e.Expect(`localStorage.getItem("account-storage")`, "true")
	e.Expect(`localStorage.getItem("yt.player.v1")`, "{}")
	e.Expect(`localStorage.getItem("$foo_1")`, "[]")
	e.Expect(`localStorage.length`, "3")
	e.Expect(`sessionStorage.length`, "0")
	e.Expect(`document.cookie`, "cookie.consent=accepted")
	e.Expect(`document.getElementById("box").getAttribute("data-ok")`, "true")

	// Disallowed names & values never reached the page.
	e.Expect(`!document.getElementById("box").hasAttribute("data-x=1")`, "true")
	e.Expect(`!document.getElementById("box").hasAttribute("xlink:href")`, "true")
	e.Expect(`!document.getElementById("box").hasAttribute("123bad")`, "true")
	e.Expect(`typeof window.cfg.identVal`, "undefined")
	e.Expect(`Object.keys(window).indexOf("fromFilter=3")`, "-1")
	e.Expect(`Object.keys(window).indexOf("fromFilter=4")`, "-1")
	e.Expect(`Object.keys(window).indexOf("fromFilter(5)")`, "-1")
	e.Expect(`Object.keys(window).indexOf("a:b")`, "-1")
	e.Expect(`Object.keys(window).indexOf("a[0]")`, "-1")
	e.Expect(`Object.keys(window).indexOf("fromFilter=6")`, "-1")

	if st := e.W.ScriptletStats(); st.Applied != 5 || st.SkippedDisallowed != 21 {
		t.Errorf("expected Applied=5 SkippedDisallowed=21, got %+v", st)
	}
}

// TestScriptletVocabularyAndNoJSONContainers verifies the fixed-vocabulary
// and no-JSON-container policy across trusted-* scriptlets: emptyObj/emptyArr
// and vocabulary words succeed while JSON objects/arrays, identifier-like
// values, backreferences, and base64-looking words ("YWxlcnQoMSk") are refused.
func TestScriptletVocabularyAndNoJSONContainers(t *testing.T) {
	calls := []webapi.ScriptletCall{
		// Fixed tokens and vocabulary words allowed
		{Name: "trusted-set-constant", Args: []string{"j.obj", "emptyObj"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.arr", "emptyArr"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.word", "accepted"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.neg1", "-1"}, Trusted: true},
		// All JSON containers (json:, as json, raw JSON, {}, []) rejected
		{Name: "trusted-set-constant", Args: []string{"j.jsonObj", `json:{"ok":true}`}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.asJson", `{"nested":["yes","no"]}`, "as", "json"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.rawObj", `{"k":"yes"}`}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.rawEmptyObj", `{}`}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.rawEmptyArr", `[]`}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.numArr", `json:[1,2,3]`}, Trusted: true},
		// Bare base64-looking word, identifier-like word, and out-of-range ints rejected
		{Name: "trusted-set-constant", Args: []string{"j.b64", "YWxlcnQoMSk"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.ident", "someIdent"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.neg2", "-2"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"j.bigInt", "32768"}, Trusted: true},
		// trusted-replace-argument: base64 & JSON rejected, repl: with vocab/empty allowed, repl: with $1/$& rejected
		{Name: "trusted-replace-argument", Args: []string{"encodeURIComponent", "0", "YWxlcnQoMSk", "condition", "b64probe"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"encodeURIComponent", "0", `json:{"a":true}`, "condition", "jsonprobe"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"encodeURIComponent", "0", "repl:/bad/false/", "condition", "is_bad"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"encodeURI", "0", "repl:/secret//g", "condition", "secret"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"decodeURIComponent", "0", "repl:/(a)/$1/"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"decodeURI", "0", "repl:/a/$&/"}, Trusted: true},
		{Name: "trusted-replace-argument", Args: []string{"document.getElementById", "0", "repl:/a/YWxlcnQoMSk/"}, Trusted: true},
		// trusted-set-attr: vocab & emptyObj/emptyArr allowed; JSON containers, base64 & free text rejected
		{Name: "trusted-set-attr", Args: []string{"#box", "data-vocab", "nonessential"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", "data-empty-obj", "emptyObj"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", "data-empty-arr", "emptyArr"}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", "data-json-blocked", `{"a":"accepted","b":true}`}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#box", "data-b64", "YWxlcnQoMSk"}, Trusted: true},
		// trusted-replace-node-text: backreferences and base64 rejected; empty deletion & vocab allowed
		{Name: "trusted-replace-node-text", Args: []string{"p", "/(KEEP)/", "$1"}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"p", "/KEEP/", "$&"}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"p", "KEEP", "YWxlcnQoMSk"}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"span", "DROP", ""}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"em", "OLD", "hidden"}, Trusted: true},
		// trusted-click-element remains unaffected
		{Name: "trusted-click-element", Args: []string{"#clk"}, Trusted: true},
	}

	html := `<!doctype html><body>
		<div id="box"></div>
		<p id="p1">KEEP</p>
		<span id="s1">hello DROP world</span>
		<em id="e1">OLD</em>
		<button id="clk" onclick="window.clicked=true">c</button>
		<script>window.j = {};</script>
	</body>`
	e := newScriptletEnv(t, html, calls)

	// Allowed tokens & vocab checks
	e.Expect(`typeof window.j.obj === "object" && Object.keys(window.j.obj).length === 0`, "true")
	e.Expect(`Array.isArray(window.j.arr) && window.j.arr.length === 0`, "true")
	e.Expect(`window.j.word`, "accepted")
	e.Expect(`window.j.neg1`, "-1")

	// Rejected JSON containers & scalar checks
	e.Expect(`typeof window.j.jsonObj`, "undefined")
	e.Expect(`typeof window.j.asJson`, "undefined")
	e.Expect(`typeof window.j.rawObj`, "undefined")
	e.Expect(`typeof window.j.rawEmptyObj`, "undefined")
	e.Expect(`typeof window.j.rawEmptyArr`, "undefined")
	e.Expect(`typeof window.j.numArr`, "undefined")
	e.Expect(`typeof window.j.b64`, "undefined")
	e.Expect(`typeof window.j.ident`, "undefined")
	e.Expect(`typeof window.j.neg2`, "undefined")
	e.Expect(`typeof window.j.bigInt`, "undefined")

	// trusted-replace-argument checks
	e.Expect(`encodeURIComponent("b64probe")`, "b64probe")
	e.Expect(`encodeURIComponent("jsonprobe")`, "jsonprobe")
	e.Expect(`encodeURIComponent("is_bad_here")`, "is_false_here")
	e.Expect(`encodeURI("a_secret_and_secret")`, "a__and_")
	e.Expect(`decodeURIComponent("a")`, "a")
	e.Expect(`decodeURI("a")`, "a")

	// trusted-set-attr checks
	e.Expect(`document.getElementById("box").getAttribute("data-vocab")`, "nonessential")
	e.Expect(`document.getElementById("box").getAttribute("data-empty-obj")`, `{}`)
	e.Expect(`document.getElementById("box").getAttribute("data-empty-arr")`, `[]`)
	e.Expect(`!document.getElementById("box").hasAttribute("data-json-blocked")`, "true")
	e.Expect(`!document.getElementById("box").hasAttribute("data-b64")`, "true")

	// trusted-replace-node-text checks
	e.Expect(`document.getElementById("p1").textContent`, "KEEP")
	e.Expect(`document.getElementById("s1").textContent`, "hello  world")
	e.Expect(`document.getElementById("e1").textContent`, "hidden")

	// trusted-click-element unaffected
	e.Expect(`window.clicked`, "true")

	if st := e.W.ScriptletStats(); st.SkippedDisallowed < 20 {
		t.Errorf("expected SkippedDisallowed >= 20, got %+v", st)
	}
}

// TestScriptletCookieStorageAndResponseBackrefs verifies cookie/storage
// vocabulary + no-JSON-container enforcement and fetch/XHR backreference rejection.
func TestScriptletCookieStorageAndResponseBackrefs(t *testing.T) {
	jar := netload.NewCookieJar()
	ld := netload.NewLoader()
	ld.Jar = jar
	ld.AllowPrivateNetwork = true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ad":"AD_SLOT","keep":"OK"}`)
	}))
	defer srv.Close()

	calls := []webapi.ScriptletCall{
		// Cookies: vocab, emptyObj, timestamp allowed; JSON containers & base64 rejected
		{Name: "trusted-set-cookie", Args: []string{"c_vocab", "nonessential"}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{"c_empty_obj", "emptyObj"}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{"c_ts", "$now$"}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{"c_json_blocked", `{"matomo":false,"youtube":true}`}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{"c_b64", "YWxlcnQoMSk"}, Trusted: true},
		{Name: "trusted-set-cookie", Args: []string{"c_bad_json", `{"k":"window.fromFilter=42;"}`}, Trusted: true},
		{Name: "trusted-set-cookie-reload", Args: []string{"c_reload_bad", "YWxlcnQoMSk"}, Trusted: true},
		// Storage: vocab, emptyObj/emptyArr, timestamp allowed; JSON containers & base64 rejected
		{Name: "trusted-set-local-storage-item", Args: []string{"ls_vocab", "accepted"}, Trusted: true},
		{Name: "trusted-set-local-storage-item", Args: []string{"ls_empty_arr", "emptyArr"}, Trusted: true},
		{Name: "trusted-set-local-storage-item", Args: []string{"ls_json_blocked", `{"state":{"ok":true,"mode":"essential","v":2}}`}, Trusted: true},
		{Name: "trusted-set-local-storage-item", Args: []string{"ls_b64", "YWxlcnQoMSk"}, Trusted: true},
		{Name: "trusted-set-local-storage-item", Args: []string{"ls_bad_json", `{"a":{"b":"YWxlcnQoMSk"}}`}, Trusted: true},
		{Name: "trusted-set-session-storage-item", Args: []string{"ss_ok", "hidden"}, Trusted: true},
		{Name: "trusted-set-session-storage-item", Args: []string{"ss_bad", "window.fromFilter=42;"}, Trusted: true},
		// Fetch/XHR backreferences & base64 rejected; empty deletion allowed
		{Name: "trusted-replace-fetch-response", Args: []string{`/(AD_SLOT)/`, `$1`, "url:/api"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{`/AD_SLOT/`, `$&`, "url:/api"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{`AD_SLOT`, `YWxlcnQoMSk`, "url:/api"}, Trusted: true},
		{Name: "trusted-replace-xhr-response", Args: []string{`/(AD_SLOT)/`, `$1`, "url:/api"}, Trusted: true},
		{Name: "trusted-replace-xhr-response", Args: []string{`AD_SLOT`, `""`, "url:/api"}, Trusted: true}, // literal quotes rejected
		{Name: "trusted-replace-xhr-response", Args: []string{`"ad":"AD_SLOT",`, ``, "url:/api"}, Trusted: true},
		{Name: "trusted-prevent-fetch", Args: []string{"url:/b64", "YWxlcnQoMSk"}, Trusted: true},
	}

	e := newScriptletEnv(t, `<!doctype html>`, calls, func(o *webapitest.Options) {
		o.URL = srv.URL + "/"
		o.Loader = ld
	})

	// Cookies
	e.Expect(`document.cookie.indexOf("c_vocab=nonessential") >= 0`, "true")
	e.Expect(`document.cookie.indexOf("c_empty_obj={}") >= 0`, "true")
	e.Expect(`/c_ts=\d+/.test(document.cookie)`, "true")
	e.Expect(`document.cookie.indexOf("c_json_blocked")`, "-1")
	e.Expect(`document.cookie.indexOf("c_b64")`, "-1")
	e.Expect(`document.cookie.indexOf("c_bad_json")`, "-1")
	e.Expect(`document.cookie.indexOf("c_reload_bad")`, "-1")

	// Storage
	e.Expect(`localStorage.getItem("ls_vocab")`, "accepted")
	e.Expect(`localStorage.getItem("ls_empty_arr")`, `[]`)
	e.Expect(`localStorage.getItem("ls_json_blocked") === null`, "true")
	e.Expect(`localStorage.getItem("ls_b64") === null`, "true")
	e.Expect(`localStorage.getItem("ls_bad_json") === null`, "true")
	e.Expect(`sessionStorage.getItem("ss_ok")`, "hidden")
	e.Expect(`sessionStorage.getItem("ss_bad") === null`, "true")

	// Fetch (backrefs & base64 all rejected, body untouched) & XHR (backrefs rejected, empty delete worked)
	e.Run(`var rf="", rb="";
		fetch("/api").then(r => r.text()).then(t => { rf = t; });
		fetch("/b64").then(r => r.text()).then(t => { rb = t; });
	`)
	if !e.WaitJS(3*time.Second, `Boolean(rf && rb)`) {
		t.Fatalf("timed out waiting for fetches")
	}
	e.Expect(`rf`, `{"ad":"AD_SLOT","keep":"OK"}`)
	e.Expect(`rb`, `{"ad":"AD_SLOT","keep":"OK"}`)
	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/api", false);
		x.send();
		return x.responseText;
	})()`, `{"keep":"OK"}`)

	if st := e.W.ScriptletStats(); st.SkippedDisallowed < 14 {
		t.Errorf("expected SkippedDisallowed >= 14, got %+v", st)
	}
}

// Sanity check that long hostile inputs to URL/style/scriptlet checks stay
// bounded and never panic.
func TestScriptletSecurityBounds(t *testing.T) {
	big := strings.Repeat(" ", 20000) + "&#106;avascript:alert(1)"
	huge := strings.Repeat("a", 70000)
	bigStyle := "width: " + strings.Repeat("/*c*/", 2000) + "expression(1)"
	calls := []webapi.ScriptletCall{
		{Name: "trusted-set-attr", Args: []string{"#a", "href", big}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#a2", "href", huge}, Trusted: true},
		{Name: "trusted-set-attr", Args: []string{"#d", "style", bigStyle}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><a id="a"></a><a id="a2"></a><div id="d"></div>`, calls)
	e.Expect(`!document.getElementById("a").hasAttribute("href")`, "true")
	e.Expect(`!document.getElementById("a2").hasAttribute("href")`, "true")
	e.Expect(`!document.getElementById("d").hasAttribute("style")`, "true")
}
