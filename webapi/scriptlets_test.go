package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func newScriptletEnv(t *testing.T, html string, calls []webapi.ScriptletCall, extra ...func(*webapitest.Options)) *webapitest.Env {
	t.Helper()
	o := webapitest.Options{
		URL:     "https://example.test/",
		Scripts: true,
		Window: webapi.Options{
			Scriptlets: calls,
		},
	}
	for _, fn := range extra {
		fn(&o)
	}
	return webapitest.New(t, html, o)
}

func TestScriptletSetConstant(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "set-constant", Args: []string{"adFlag", "false"}},
		{Name: "set", Args: []string{"okFlag", "true"}},
		{Name: "set-constant", Args: []string{"undefVal", "undefined"}},
		{Name: "set-constant", Args: []string{"nullVal", "null"}},
		{Name: "set-constant", Args: []string{"emptyS1", "''"}},
		{Name: "set-constant", Args: []string{"emptyS2", "emptyStr"}},
		{Name: "set-constant", Args: []string{"objVal", "emptyObj"}},
		{Name: "set-constant", Args: []string{"arrVal", "emptyArr"}},
		{Name: "set-constant", Args: []string{"fnNoop", "noopFunc"}},
		{Name: "set-constant", Args: []string{"fnTrue", "trueFunc"}},
		{Name: "set-constant", Args: []string{"fnFalse", "falseFunc"}},
		{Name: "set-constant", Args: []string{"fnThrow", "throwFunc"}},
		{Name: "set-constant", Args: []string{"numOk", "32767"}},
		{Name: "set-constant", Args: []string{"numTooBig", "32768"}},
		{Name: "set-constant", Args: []string{"wrappedFn", "42", "asFunction"}},
		{Name: "set-constant", Args: []string{"wrappedCb", "true", "asCallback"}},
		{Name: "set-constant", Args: []string{"asFnNamed", "7", "as", "function"}},
		// Deep not-yet-defined chain with shared prefix (YouTube pattern)
		{Name: "set-constant", Args: []string{"yt.config_.openPopupConfig.supportedPopups.adBlockMessageViewModel", "false"}},
		{Name: "set-constant", Args: []string{"yt.config_.adSlots", "undefined"}},
		// Trusted vs untrusted
		{Name: "trusted-set-constant", Args: []string{"blockedTrusted", "accepted"}, Trusted: false},
		{Name: "trusted-set-constant", Args: []string{"allowedTrusted", "accepted"}, Trusted: true},
		{Name: "trusted-set-constant", Args: []string{"rejectedFreeText", "hello-world"}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><script>
		window.adFlag = true;
		window.undefVal = [1, 2, 3];
		window.yt = { config_: { openPopupConfig: { supportedPopups: { adBlockMessageViewModel: true, keepMe: 1 } }, adSlots: [1, 2], ok: "yes" } };
	</script>`, calls)

	e.Expect(`window.adFlag`, "false")
	e.Expect(`window.okFlag`, "true")
	e.Expect(`typeof window.undefVal`, "undefined")
	e.Expect(`window.nullVal === null`, "true")
	e.Expect(`window.emptyS1 === "" && window.emptyS2 === ""`, "true")
	e.Expect(`typeof window.objVal === "object" && Object.keys(window.objVal).length === 0`, "true")
	e.Expect(`Array.isArray(window.arrVal) && window.arrVal.length === 0`, "true")
	e.Expect(`window.fnNoop() === undefined`, "true")
	e.Expect(`window.fnTrue()`, "true")
	e.Expect(`window.fnFalse()`, "false")
	e.Expect(`(function(){ try { window.fnThrow(); return "no"; } catch (e) { return "threw"; } })()`, "threw")
	e.Expect(`window.numOk`, "32767")
	e.Expect(`typeof window.numTooBig`, "undefined")
	e.Expect(`window.wrappedFn()`, "42")
	e.Expect(`window.wrappedCb()()`, "true")
	e.Expect(`window.asFnNamed()`, "7")
	e.Expect(`window.yt.config_.openPopupConfig.supportedPopups.adBlockMessageViewModel`, "false")
	e.Expect(`window.yt.config_.openPopupConfig.supportedPopups.keepMe`, "1")
	e.Expect(`typeof window.yt.config_.adSlots`, "undefined")
	e.Expect(`window.yt.config_.ok`, "yes")
	e.Expect(`typeof window.blockedTrusted`, "undefined")
	e.Expect(`window.allowedTrusted`, "accepted")
	e.Expect(`typeof window.rejectedFreeText`, "undefined")
	if st := e.W.ScriptletStats(); st.Untrusted != 1 {
		t.Errorf("Untrusted count = %d, want 1", st.Untrusted)
	}
}

func TestScriptletSetConstantTypeMismatchGuard(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "set-constant", Args: []string{"reusedVar", "false"}},
	}
	e := newScriptletEnv(t, `<!doctype html><script>
		window.reusedVar = true;
		var first = window.reusedVar;
		window.reusedVar = { realObj: 99 };
		var second = window.reusedVar.realObj;
	</script>`, calls)
	e.Expect(`first`, "false")
	e.Expect(`second`, "99")
}

func TestScriptletJSONPrune(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "json-prune", Args: []string{"adPlacements playerAds items.[-].adSlotRenderer meta.{-}.tracking"}},
		{Name: "json-prune", Args: []string{"secret", "mustHave"}},
		{Name: "json-prune", Args: []string{"stackTarget", "", "fromPruneCaller"}},
	}
	e := newScriptletEnv(t, `<!doctype html>`, calls)

	e.Expect(`(function(){
		var o = JSON.parse('{"adPlacements":[1,2],"playerAds":[3],"video":"ok","items":[{"id":1},{"adSlotRenderer":{},"id":2},{"id":3}],"meta":{"a":{"tracking":1},"b":{"ok":1}}}');
		return [
			"adPlacements" in o,
			"playerAds" in o,
			o.video,
			o.items.map(function(x){return x.id}).join(","),
			"a" in o.meta,
			"b" in o.meta
		].join("|");
	})()`, "false|false|ok|1,3|false|true")

	// Required needle path: only prunes when mustHave exists
	e.Expect(`JSON.parse('{"secret":1}').secret`, "1")
	e.Expect(`"secret" in JSON.parse('{"secret":1,"mustHave":true}')`, "false")

	// Stack trace filter
	e.Expect(`function otherCaller(){ return JSON.parse('{"stackTarget":1}'); } otherCaller().stackTarget`, "1")
	e.Expect(`function fromPruneCaller(){ return JSON.parse('{"stackTarget":1}'); } "stackTarget" in fromPruneCaller()`, "false")

	// Response.prototype.json() also pruned
	e.Run(`var rjson = null; new Response('{"adPlacements":[9],"keep":7}').json().then(function(d){ rjson = ("adPlacements" in d) + ":" + d.keep; });`)
	e.W.PerformMicrotaskCheckpoint()
	e.Expect(`rjson`, "false:7")
}

func TestScriptletJSONPruneWildcardsAndHostileObjects(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "json-prune", Args: []string{"list.[].ad nested.*.bad"}},
	}
	e := newScriptletEnv(t, `<!doctype html>`, calls)
	e.Expect(`(function(){
		var o = JSON.parse('{"list":[{"ad":1,"ok":2},{"ad":3,"ok":4}],"nested":{"x":{"bad":1,"good":2}}}');
		return [o.list[0].ad === undefined, o.list[0].ok, o.list[1].ad === undefined, o.nested.x.bad === undefined, o.nested.x.good].join(",");
	})()`, "true,2,true,true,2")

	// Reviver that introduces a cycle and a throwing getter must not panic
	e.Expect(`(function(){
		var o = JSON.parse('{"list":[{"ok":1}]}', function(k, v){
			if (k === "list") {
				var host = { ok: 1 };
				Object.defineProperty(host, "boom", { enumerable: true, get: function(){ throw new Error("boom"); } });
				host.self = host;
				v.push(host);
			}
			return v;
		});
		return o.list.length;
	})()`, "2")
}

func TestScriptletFetchAndXHR(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/youtubei/v1/player":
			fmt.Fprint(w, `{"adPlacements":[{"ad":1}],"playerAds":[2],"videoDetails":{"title":"Demo"}}`)
		case "/api/text":
			fmt.Fprint(w, `{"banner":"AD_TOKEN","ok":"AD_TOKEN_KEEP"}`)
		case "/api/other":
			fmt.Fprint(w, `{"adPlacements":[1]}`)
		case "/ads/pixel":
			fmt.Fprint(w, `SHOULD_NOT_BE_FETCHED`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	calls := []webapi.ScriptletCall{
		{Name: "json-prune-fetch-response", Args: []string{"adPlacements playerAds", "", "propsToMatch", "url:/youtubei/v1/player"}},
		{Name: "json-prune-xhr-response", Args: []string{"adPlacements playerAds", "", "propsToMatch", "url:/youtubei/v1/player"}},
		{Name: "trusted-replace-fetch-response", Args: []string{"AD_TOKEN", "none", "url:/api/text"}, Trusted: true},
		{Name: "trusted-replace-fetch-response", Args: []string{"none", "false", "url:/api/text"}, Trusted: false},
		{Name: "trusted-replace-xhr-response", Args: []string{"/AD_TOKEN/g", "none", "url:/api/text"}, Trusted: true},
		{Name: "prevent-fetch", Args: []string{"url:/ads/pixel", "emptyObj"}},
		{Name: "prevent-xhr", Args: []string{"url:/ads/pixel", "emptyArr"}},
	}
	e := newScriptletEnv(t, `<!doctype html>`, calls, func(o *webapitest.Options) {
		o.URL = srv.URL + "/"
	})

	// 1. json-prune-fetch-response (both .json() and .text() see pruned payload)
	e.Run(`var r1 = "", r2 = "", r3 = "", r4 = "", r5 = "";
		fetch("/youtubei/v1/player").then(r => r.json()).then(d => { r1 = ("adPlacements" in d) + ":" + ("playerAds" in d) + ":" + d.videoDetails.title; });
		fetch("/youtubei/v1/player").then(r => r.text()).then(t => { r2 = String(t.indexOf("adPlacements")) + ":" + String(t.indexOf("Demo") >= 0); });
		fetch("/api/other").then(r => r.json()).then(d => { r3 = String("adPlacements" in d); });
		fetch("/api/text").then(r => r.text()).then(t => { r4 = t; });
		fetch("/ads/pixel").then(r => r.text()).then(t => { r5 = t; });
	`)
	if !e.WaitJS(3*time.Second, `Boolean(r1 && r2 && r3 && r4 && r5)`) {
		t.Fatalf("timed out waiting for fetches")
	}
	e.Expect(`r1`, "false:false:Demo")
	e.Expect(`r2`, "-1:true")
	e.Expect(`r3`, "true")
	e.Expect(`r4`, `{"banner":"none","ok":"AD_TOKEN_KEEP"}`)
	e.Expect(`r5`, `{}`)

	// 2. XHR sync & async pruning, replacement, and prevention
	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/youtubei/v1/player", false);
		x.send();
		var d = JSON.parse(x.responseText);
		return ("adPlacements" in d) + ":" + d.videoDetails.title;
	})()`, "false:Demo")

	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/api/text", false);
		x.send();
		return x.responseText;
	})()`, `{"banner":"none","ok":"none_KEEP"}`)

	beforeHits := hits.Load()
	e.Expect(`(function(){
		var x = new XMLHttpRequest();
		x.open("GET", "/ads/pixel", false);
		x.send();
		return x.status + ":" + x.responseText;
	})()`, "200:[]")
	if hits.Load() != beforeHits {
		t.Errorf("prevent-xhr still sent network request (hits %d -> %d)", beforeHits, hits.Load())
	}
}

func TestScriptletAbortFamily(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "abort-on-property-read", Args: []string{"trapRead.x"}},
		{Name: "abort-on-property-write", Args: []string{"trapWrite"}},
		{Name: "abort-current-script", Args: []string{"document.createElement", "BAD_INLINE_MARKER"}},
		{Name: "abort-on-stack-trace", Args: []string{"stackTrap", "badCaller"}},
	}
	e := newScriptletEnv(t, `<!doctype html>
		<script>
			window.goodScriptRan = true;
			var el = document.createElement("div");
			window.goodEl = el.tagName;
		</script>
		<script>
			// BAD_INLINE_MARKER
			window.badScriptBefore = true;
			document.createElement("span");
			window.badScriptAfter = true;
		</script>
	`, calls)

	e.Expect(`window.goodScriptRan`, "true")
	e.Expect(`window.goodEl`, "DIV")
	e.Expect(`window.badScriptBefore`, "true")
	e.Expect(`typeof window.badScriptAfter`, "undefined")

	// abort-on-property-read
	e.Expect(`(function(){
		window.trapRead = {};
		try { var v = window.trapRead.x; return "no"; } catch (err) { return err.name; }
	})()`, "ReferenceError")

	// abort-on-property-write
	e.Expect(`(function(){
		try { window.trapWrite = 1; return "no"; } catch (err) { return err.name; }
	})()`, "ReferenceError")

	// abort-on-stack-trace
	e.Expect(`(function(){
		window.stackTrap = 123;
		function goodCaller() { return window.stackTrap; }
		function badCaller() { return window.stackTrap; }
		var a = goodCaller();
		var b = "no";
		try { badCaller(); } catch (err) { b = err.name; }
		return a + ":" + b;
	})()`, "123:ReferenceError")
}

func TestScriptletTimersRAFEventOpenEval(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "no-setTimeout-if", Args: []string{"blockedTimer", "100"}},
		{Name: "no-setInterval-if", Args: []string{"blockedInterval"}},
		{Name: "adjust-setTimeout", Args: []string{"boostedTimer", "1000", "0.01"}},
		{Name: "adjust-setInterval", Args: []string{"boostedInterval", "1000", "0.01"}},
		{Name: "no-requestAnimationFrame-if", Args: []string{"blockedRAF"}},
		{Name: "prevent-addEventListener", Args: []string{"click", "blockedListener"}},
		{Name: "prevent-window-open", Args: []string{"/popup/", "", "obj"}},
		{Name: "prevent-window-open", Args: []string{"/blocked-null/"}},
		{Name: "noeval-if", Args: []string{"EVIL_EVAL"}},
		{Name: "window.name-defuser"},
	}

	var opened []string
	e := newScriptletEnv(t, `<!doctype html><button id="btn">go</button>`, calls, func(o *webapitest.Options) {
		o.WrapHost = func(h *webapitest.Host) webapi.Host {
			return &testOpenHost{Host: h, opened: &opened}
		}
	})

	// window.name-defuser
	e.Expect(`window.name`, "")

	// noeval-if
	e.Expect(`eval("1 + 2")`, "3")
	e.Expect(`eval("var EVIL_EVAL = 1; 99") === undefined`, "true")

	// prevent-window-open
	e.Expect(`var pw = window.open("https://ads.test/popup/1"); typeof pw === "object" && pw !== null && pw.closed === false`, "true")
	e.Expect(`window.open("https://ads.test/blocked-null/") === null`, "true")
	e.Run(`window.open("https://safe.test/ok")`)
	if len(opened) != 1 || opened[0] != "https://safe.test/ok" {
		t.Errorf("opened = %v, want [https://safe.test/ok]", opened)
	}

	// prevent-addEventListener
	e.Run(`
		var clicks = [];
		var b = document.getElementById("btn");
		b.addEventListener("click", function blockedListener(){ clicks.push("bad"); });
		b.addEventListener("click", function okListener(){ clicks.push("good"); });
		b.click();
	`)
	e.Expect(`clicks.join(",")`, "good")

	// timers + adjust + rAF
	e.Run(`
		var log = [];
		var id1 = setTimeout(function blockedTimer(){ log.push("badT"); }, 100);
		setTimeout(function blockedTimer(){ log.push("diffDelay"); }, 50);
		setTimeout(function boostedTimer(){ log.push("boostT"); }, 1000);
		setInterval(function blockedInterval(){ log.push("badI"); }, 10);
		var iv = setInterval(function boostedInterval(){ log.push("boostI"); clearInterval(iv); }, 1000);
		requestAnimationFrame(function blockedRAF(){ log.push("badRAF"); });
		requestAnimationFrame(function okRAF(){ log.push("okRAF"); });
	`)
	e.Expect(`id1 > 0`, "true")
	// Advance only 60ms: 50ms diffDelay & boosted 1000*0.01=10ms timers run; 100ms blockedTimer never runs!
	e.Clock = e.Clock.Add(60 * time.Millisecond)
	e.W.RunDueTimers(e.Clock)
	e.Clock = e.Clock.Add(200 * time.Millisecond)
	e.W.RunDueTimers(e.Clock)
	e.W.RunAnimationFrameCallbacks(16)
	e.Expect(`log.join(",")`, "boostT,boostI,diffDelay,okRAF")
}

type testOpenHost struct {
	*webapitest.Host
	opened *[]string
}

func (h *testOpenHost) OpenWindow(u, target string, noopener bool) webapi.OpenedWindow {
	*h.opened = append(*h.opened, u)
	return webapi.OpenedWindow{}
}

func TestScriptletDOMCookieStorageLinks(t *testing.T) {
	jar := netload.NewCookieJar()
	ld := netload.NewLoader()
	ld.Jar = jar
	ld.AllowPrivateNetwork = true

	calls := []webapi.ScriptletCall{
		{Name: "remove-attr", Args: []string{"disabled|data-lock", "#box", "stay"}},
		{Name: "remove-class", Args: []string{"blur|locked", "#box"}},
		{Name: "set-attr", Args: []string{"#box", "data-ok", "true"}},
		{Name: "set-attr", Args: []string{"#box", "data-copy", "[data-src]"}},
		{Name: "set-attr", Args: []string{"#box", "onclick", "alert(1)"}}, // refused untrusted
		{Name: "remove-node-text", Args: []string{"p", "SPONSORED"}},
		{Name: "trusted-replace-node-text", Args: []string{"span", "OLD", "ok"}, Trusted: true},
		{Name: "href-sanitizer", Args: []string{"a.redir", "?to"}},
		{Name: "href-sanitizer", Args: []string{"a.txt", "text"}},
		{Name: "href-sanitizer", Args: []string{"a.evil", "?to"}},
		{Name: "disable-newtab-links"},
		{Name: "set-cookie", Args: []string{"consent", "accepted"}},
		{Name: "set-cookie", Args: []string{"badcookie", "arbitrary_untrusted_val"}}, // refused
		{Name: "set-local-storage-item", Args: []string{"ls_ok", "true"}},
		{Name: "set-session-storage-item", Args: []string{"ss_ok", "emptyObj"}},
		{Name: "set-local-storage-item", Args: []string{"ls_bad", "untrusted_arbitrary"}}, // refused
	}

	html := `<!doctype html><body>
		<div id="box" disabled data-lock="1" data-src="copied" class="keep blur locked"></div>
		<p id="p1">SPONSORED ad</p>
		<p id="p2">Article text</p>
		<span id="s1">hello OLD world</span>
		<a id="l1" class="redir" href="https://example.test/go?to=https%3A%2F%2Fdest.test%2Fpage">go</a>
		<a id="l2" class="txt" href="https://example.test/track">https://clean.test/item</a>
		<a id="l3" class="evil" href="https://example.test/go?to=javascript%3Aalert(1)">evil</a>
		<a id="l4" href="https://example.test/page" target="_blank">tab</a>
	</body>`
	e := newScriptletEnv(t, html, calls, func(o *webapitest.Options) {
		o.Loader = ld
	})

	e.Expect(`document.getElementById("box").hasAttribute("disabled")`, "false")
	e.Expect(`document.getElementById("box").hasAttribute("data-lock")`, "false")
	e.Expect(`document.getElementById("box").className`, "keep")
	e.Expect(`document.getElementById("box").getAttribute("data-ok")`, "true")
	e.Expect(`document.getElementById("box").getAttribute("data-copy")`, "copied")
	e.Expect(`document.getElementById("box").hasAttribute("onclick")`, "false")
	e.Expect(`document.getElementById("p1").textContent`, "")
	e.Expect(`document.getElementById("p2").textContent`, "Article text")
	e.Expect(`document.getElementById("s1").textContent`, "hello ok world")
	e.Expect(`document.getElementById("l1").getAttribute("href")`, "https://dest.test/page")
	e.Expect(`document.getElementById("l2").getAttribute("href")`, "https://clean.test/item")
	// javascript: URL must NOT be assigned by href-sanitizer
	e.Expect(`document.getElementById("l3").getAttribute("href").indexOf("javascript:")`, "-1")
	e.Expect(`document.getElementById("l4").hasAttribute("target")`, "false")
	e.Expect(`document.cookie`, "consent=accepted")
	e.Expect(`localStorage.getItem("ls_ok")`, "true")
	e.Expect(`localStorage.getItem("ls_bad") === null`, "true")
	e.Expect(`sessionStorage.getItem("ss_ok")`, "{}")

	// Dynamic insertion with disable-newtab-links
	e.Run(`var a = document.createElement("a"); a.id = "l5"; a.setAttribute("target", "_blank"); document.body.appendChild(a);`)
	e.Expect(`document.getElementById("l5").hasAttribute("target")`, "false")
}

func TestScriptletDetectionResistanceAndBounds(t *testing.T) {
	var unknowns []string
	calls := []webapi.ScriptletCall{
		{Name: "set-constant", Args: []string{"adCheck", "false"}},
		{Name: "json-prune", Args: []string{"ads"}},
		{Name: "noeval-if", Args: []string{"blocked"}},
		{Name: "prevent-fetch", Args: []string{"url:/nope"}},
		{Name: "no-setTimeout-if", Args: []string{"nope"}},
		{Name: "prevent-addEventListener", Args: []string{"nope"}},
		{Name: "prevent-window-open", Args: []string{"nope"}},
		{Name: "nonexistent-scriptlet-xyz", Args: []string{"a"}},
	}
	e := newScriptletEnv(t, `<!doctype html>`, calls, func(o *webapitest.Options) {
		o.Window.OnUnknownScriptlet = func(name string) { unknowns = append(unknowns, name) }
	})

	// All wrapped built-ins must still report [native code].
	for _, expr := range []string{
		`Function.prototype.toString.call(JSON.parse)`,
		`Function.prototype.toString.call(window.eval)`,
		`Function.prototype.toString.call(window.fetch)`,
		`Function.prototype.toString.call(window.setTimeout)`,
		`Function.prototype.toString.call(EventTarget.prototype.addEventListener)`,
		`Function.prototype.toString.call(window.open)`,
		`Function.prototype.toString.call(Object.getOwnPropertyDescriptor(window, "adCheck").get)`,
	} {
		got := e.String(expr)
		if !strings.Contains(got, "[native code]") {
			t.Errorf("%s = %q, want [native code]", expr, got)
		}
	}

	e.Expect(`Object.getOwnPropertyDescriptor(window, "adCheck").configurable`, "true")
	if len(unknowns) != 1 || unknowns[0] != "nonexistent-scriptlet-xyz" {
		t.Errorf("unknowns = %v, want [nonexistent-scriptlet-xyz]", unknowns)
	}
	if st := e.W.ScriptletStats(); st.Applied != 7 || st.Unknown != 1 {
		t.Errorf("stats = %+v, want Applied=7 Unknown=1", st)
	}

	// Cap at MaxScriptlets (256)
	many := make([]webapi.ScriptletCall, 300)
	for i := range many {
		many[i] = webapi.ScriptletCall{Name: "set-constant", Args: []string{fmt.Sprintf("p%d", i), "1"}}
	}
	e2 := newScriptletEnv(t, `<!doctype html>`, many)
	if st := e2.W.ScriptletStats(); st.Applied != webapi.MaxScriptlets {
		t.Errorf("capped Applied = %d, want %d", st.Applied, webapi.MaxScriptlets)
	}
	e2.Expect(`window.p0 === 1 && window.p255 === 1 && window.p256 === undefined`, "true")
}

func TestScriptletPriority2AndCanonicalNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"contents":{"itemSectionRenderer":{"contents":[{"adSlotRenderer":{"id":"ad1"}},{"videoRenderer":{"id":"v1"}}]}}}`)
	}))
	defer srv.Close()

	calls := []webapi.ScriptletCall{
		// Canonical prevent-* names emitted by contentblock
		{Name: "prevent-setTimeout", Args: []string{"blockedByCanon"}},
		{Name: "prevent-setInterval", Args: []string{"blockedIvCanon"}},
		{Name: "prevent-requestAnimationFrame", Args: []string{"blockedRafCanon"}},
		{Name: "remove-cookie", Args: []string{"dropme"}},
		// Priority 2 scriptlets
		{Name: "trusted-click-element", Args: []string{"#consent-btn"}, Trusted: true},
		{Name: "trusted-click-element", Args: []string{"#untrusted-btn"}, Trusted: false},
		{Name: "json-edit", Args: []string{"..itemSectionRenderer.contents.*[?.adSlotRenderer]"}},
		{Name: "json-edit-fetch-response", Args: []string{"..itemSectionRenderer.contents.*[?.adSlotRenderer]", "propsToMatch", "url:/get_watch"}},
		{Name: "nowebrtc"},
		{Name: "nofab"},
		{Name: "popads-dummy"},
		{Name: "prevent-refresh"},
		{Name: "trusted-replace-argument", Args: []string{"document.getElementById", "0", "accepted", "condition", "fake-id"}, Trusted: true},
		{Name: "trusted-prevent-fetch", Args: []string{"url:/stub", `{"ok":123}`}, Trusted: true},
	}

	html := `<!doctype html><head><meta id="mref" http-equiv="refresh" content="5;url=https://bad.test/"></head><body>
		<button id="consent-btn" onclick="window.consentClicked = true">ok</button>
		<button id="untrusted-btn" onclick="window.untrustedClicked = true">no</button>
		<div id="accepted">found</div>
	</body>`
	e := newScriptletEnv(t, html, calls, func(o *webapitest.Options) {
		o.URL = srv.URL + "/"
	})

	e.Expect(`window.consentClicked`, "true")
	e.Expect(`typeof window.untrustedClicked`, "undefined")
	e.Expect(`document.getElementById("mref").hasAttribute("http-equiv")`, "false")
	e.Expect(`typeof new RTCPeerConnection().close`, "function")
	e.Expect(`var nd = false; fuckAdBlock.onNotDetected(function(){ nd = true; }); nd && !fuckAdBlock.check()`, "true")
	e.Expect(`typeof window.PopAds`, "object")
	e.Expect(`document.getElementById("fake-id").textContent`, "found")

	// json-edit on JSON.parse
	e.Expect(`(function(){
		var o = JSON.parse('{"a":{"itemSectionRenderer":{"contents":[{"adSlotRenderer":{}},{"videoRenderer":{"id":"v1"}}]}}}');
		return o.a.itemSectionRenderer.contents.length + ":" + o.a.itemSectionRenderer.contents[0].videoRenderer.id;
	})()`, "1:v1")

	// json-edit-fetch-response and trusted-prevent-fetch
	e.Run(`var je = "", pf = "";
		fetch("/get_watch").then(r => r.json()).then(d => { je = d.contents.itemSectionRenderer.contents.length + ":" + d.contents.itemSectionRenderer.contents[0].videoRenderer.id; });
		fetch("/stub").then(r => r.text()).then(t => { pf = t; });
	`)
	if !e.WaitJS(3*time.Second, `Boolean(je && pf)`) {
		t.Fatalf("timed out waiting for priority-2 fetches")
	}
	e.Expect(`je`, "1:v1")
	e.Expect(`pf`, `{"ok":123}`)
}

// Hostile page objects must not make a rule do unbounded work: a sparse
// array of length 2^32-1 from a reviver, the same object stored over
// and over in a trapped property, and abort errors that would let a page
// spot the blocker by a fixed message.
func TestScriptletBoundedWorkAndMarkers(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "json-prune", Args: []string{"list.[-].ad"}},
		{Name: "json-prune", Args: []string{"list.*.ad other.[].x"}},
		{Name: "json-edit", Args: []string{"..list.*[?.ad]"}},
		{Name: "set-constant", Args: []string{"holder.flag", "false"}},
		{Name: "abort-on-property-read", Args: []string{"trapRead"}},
	}
	e := newScriptletEnv(t, `<!doctype html>`, calls)
	e.Expect(`(function(){
		var o = JSON.parse('0', function(){
			var a = []; a.length = 4294967295;
			var b = []; b.length = 4294967295;
			return {list: a, other: b};
		});
		return o.list.length + ":" + o.other.length;
	})()`, "4294967295:4294967295")

	// a feed of 20000 items is walked whole ...
	e.Expect(`(function(){
		var big = [];
		for (var i = 0; i < 20000; i++) big.push(i % 2 ? {ad: 1} : {ok: 1});
		var o = JSON.parse('0', function(){ return {list: big}; });
		return o.list.length;
	})()`, "10000")
	// ... and a [-] removal cut short by the budget leaves the array whole
	e.Expect(`(function(){
		var big = [];
		for (var i = 0; i < 250000; i++) big.push({ad: 1});
		var o = JSON.parse('0', function(){ return {list: big}; });
		return o.list.length;
	})()`, "250000")

	// the same object stored 20000 times: one set of callbacks, not
	// 20000 (each read would otherwise walk them all)
	e.Expect(`(function(){
		var o = {flag: true};
		for (var i = 0; i < 20000; i++) window.holder = o;
		var n = 0;
		for (var j = 0; j < 20000; j++) if (window.holder.flag === false) n++;
		return n;
	})()`, "20000")

	// fresh objects each time keep working and stay bounded
	e.Expect(`(function(){
		var ok = 0;
		for (var i = 0; i < 6000; i++) { window.holder = {flag: true}; if (window.holder.flag === false) ok++; }
		return ok > 0;
	})()`, "true")

	e.Expect(`(function(){
		try { return String(window.trapRead); } catch (err) {
			return err.name + ":" + /^[a-z][a-z0-9]{11}$/.test(err.message);
		}
	})()`, "ReferenceError:true")
}

// remove-node-text must edit an inline script parsed with the page
// before it runs.
func TestScriptletRemoveNodeTextInlineScript(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "remove-node-text", Args: []string{"script", "ADBLOCK_WALL"}},
	}
	e := newScriptletEnv(t, `<!doctype html>
		<script>window.good = 1;</script>
		<script>/* ADBLOCK_WALL */ window.wall = 1;</script>
	`, calls)
	e.Expect(`window.good`, "1")
	e.Expect(`typeof window.wall`, "undefined")
}

// abort-current-script follows uBO: the needle tests an inline script's
// text, not the source of an external script.
func TestScriptletAbortCurrentScriptExternal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, "/* MARKER */ window.extBefore = 1; document.createElement('i'); window.extAfter = 1;")
	}))
	defer srv.Close()
	calls := []webapi.ScriptletCall{
		{Name: "abort-current-script", Args: []string{"document.createElement", "MARKER"}},
	}
	e := newScriptletEnv(t, `<!doctype html><script src="`+srv.URL+`/a.js"></script>
		<script>/* MARKER */ window.inBefore = 1; document.createElement("b"); window.inAfter = 1;</script>`, calls,
		func(o *webapitest.Options) { o.URL = srv.URL + "/" })
	e.Expect(`[window.extBefore, window.extAfter, window.inBefore, typeof window.inAfter].join(",")`, "1,1,1,undefined")
}

// abort-current-script reads a data: script's text from its src
// attribute (base64 or percent-encoded), and a regex needle matching ""
// is tested against an external script with no text.
func TestScriptletAbortCurrentScriptDataURLAndEmptyNeedle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/lib/ads.js":
			fmt.Fprint(w, "window.adsBefore = 1; document.querySelector('i'); window.adsAfter = 1;")
		default:
			fmt.Fprint(w, "window.okBefore = 1; document.querySelector('i'); window.okAfter = 1;")
		}
	}))
	defer srv.Close()
	b64 := "d2luZG93LmI2NEJlZm9yZSA9IDE7IC8qIERBVEFfTUFSSyAqLyBkb2N1bWVudC5jcmVhdGVFbGVtZW50KCdpJyk7IHdpbmRvdy5iNjRBZnRlciA9IDE7"
	// window.b64Before = 1; /* DATA_MARK */ document.createElement('i'); window.b64After = 1;
	calls := []webapi.ScriptletCall{
		{Name: "abort-current-script", Args: []string{"document.createElement", "DATA_MARK"}},
		// the context tests the resolved src URL, the needle "" text
		{Name: "acs", Args: []string{"document.querySelector", "/^$/", srv.URL + "/lib/ads"}},
	}
	e := newScriptletEnv(t, `<!doctype html>
		<script src="data:text/javascript;base64,`+b64+`"></script>
		<script src="data:text/javascript,window.pctBefore%3D1%3B%20%2F*%20DATA_MARK%20*%2F%20document.createElement('b')%3B%20window.pctAfter%3D1%3B"></script>
		<script src="data:text/javascript,window.cleanBefore=1;document.createElement('b');window.cleanAfter=1;"></script>
		<script src="lib/ads.js"></script>
		<script src="lib/ok.js"></script>`, calls,
		func(o *webapitest.Options) { o.URL = srv.URL + "/" })
	e.Expect(`[window.b64Before, typeof window.b64After, window.pctBefore, typeof window.pctAfter].join(",")`, "1,undefined,1,undefined")
	e.Expect(`[window.cleanBefore, window.cleanAfter].join(",")`, "1,1")
	e.Expect(`[window.adsBefore, typeof window.adsAfter, window.okBefore, window.okAfter].join(",")`, "1,undefined,1,1")
}

// Node-text replacement rules never edit executable scripts (parser-
// inserted, page-inserted, module and SVG scripts alike), while a
// non-JS script data block is edited as soon as it is inserted when the
// replacement is in the fixed vocabulary.
func TestScriptletReplaceNodeTextScriptsOnce(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-node-text", Args: []string{"script", "ONE", "yes"}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><body>
		<script>window.p = "ONE";</script>
		<script type="application/json" id="j">{"v":"ONE"}</script>
		<script>window.j = document.getElementById("j").textContent;</script>
		<script type="module">window.m = "ONE";</script>
		<svg><script>window.sv = "ONE";</script></svg>
		<script>
			var s = document.createElement("script");
			s.textContent = 'window.dyn = "O' + 'NE";';
			document.body.appendChild(s);
			var s2 = document.createElement("script");
			document.body.appendChild(s2);
			s2.appendChild(document.createTextNode('window.dyn2 = "O' + 'NE";'));
		</script>
	</body>`, calls)
	e.Expect(`window.p`, "ONE")
	e.Expect(`window.j`, `{"v":"yes"}`)
	e.Expect(`window.m`, "ONE")
	e.Expect(`window.sv`, "ONE")
	e.Expect(`window.dyn`, "ONE")
	e.Expect(`window.dyn2`, "ONE")
	if st := e.W.ScriptletStats(); st.SkippedExecutable == 0 {
		t.Errorf("expected SkippedExecutable > 0, got %+v", st)
	}
}

// Node-text rules edit each inserted node once, nested nodes of a
// subtree inserted at once included, and later DOM passes do not apply a
// replacement again (its result still matches here).
func TestScriptletReplaceNodeTextOnceAcrossPasses(t *testing.T) {
	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-node-text", Args: []string{"#text", "/y/", "yes"}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><p id=p>y</p><div id=d></div>`, calls)
	e.Run(`document.getElementById("d").innerHTML = "<b><i>y</i></b>";`)
	for i := 0; i < 5; i++ {
		e.Run(`document.getElementById("d").appendChild(document.createElement("span"));`)
		e.Clock = e.Clock.Add(200 * time.Millisecond)
		e.W.RunDueTimers(e.Clock)
	}
	e.Expect(`document.getElementById("p").textContent + "," + document.getElementById("d").textContent`, "yes,yes")
}

// Free-form and backreference replacements are refused at install time,
// and vocabulary replacements still never edit executable scripts while
// remaining allowed on non-executable data blocks.
func TestScriptletReplaceNodeTextNoInjectedCode(t *testing.T) {
	long := "(()=>{window.injected=1})();" + strings.Repeat(" ", 64) + "$1"
	calls := []webapi.ScriptletCall{
		{Name: "trusted-replace-node-text", Args: []string{"script", "/(window\\.a = 1;)/", long}, Trusted: true},
		{Name: "trusted-replace-node-text", Args: []string{"script", "ADBLOCK", "false"}, Trusted: true},
	}
	e := newScriptletEnv(t, `<!doctype html><body>
		<script>var ADBLOCK = true; window.a = 1; window.b = ADBLOCK;</script>
		<script type="application/json" id="j">{"ad":ADBLOCK}</script>
	</body>`, calls)
	e.Expect(`String(window.injected) + "," + window.a + "," + window.b`, "undefined,1,true")
	e.Expect(`document.getElementById("j").textContent`, `{"ad":false}`)
	if st := e.W.ScriptletStats(); st.SkippedExecutable < 1 || st.SkippedDisallowed < 1 {
		t.Errorf("expected SkippedExecutable >= 1 and SkippedDisallowed >= 1, got %+v", st)
	}
}
