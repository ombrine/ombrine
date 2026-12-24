package webapi_test

// Content Security Policy enforcement in the script window (csp.go):
// connect-src, eval and string timers, event handler content attributes,
// javascript: URLs, workers (worker-src, the worker's own policy, blob:
// inheritance), importScripts and module fetches. Expected behaviour and
// messages are Chromium's.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/csp"
	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// cspServers is a page origin (a) and another origin (b) that counts the
// requests it gets.
type cspServers struct {
	a, b  *httptest.Server
	mu    sync.Mutex
	bReqs []string
}

func newCSPServers(t *testing.T) *cspServers {
	t.Helper()
	s := &cspServers{}
	s.b = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.bReqs = append(s.bReqs, r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch r.URL.Path {
		case "/mod.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, "export default 7;")
		default:
			fmt.Fprint(w, "b")
		}
	}))
	t.Cleanup(s.b.Close)
	s.a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch r.URL.Path {
		case "/redir":
			http.Redirect(w, r, s.b.URL+"/after-redirect", http.StatusFound)
		case "/w.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, cspWorkerScript)
		case "/wcsp.js":
			// the worker's own policy
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Content-Security-Policy", "script-src 'none' 'report-sample'; connect-src 'none'")
			fmt.Fprint(w, cspWorkerScript)
		case "/i.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, "self.imported = 1;")
		case "/mod.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, "export default 5;")
		default:
			fmt.Fprint(w, "a")
		}
	}))
	t.Cleanup(s.a.Close)
	return s
}

func (s *cspServers) bRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bReqs...)
}

// cspWorkerScript reports eval, importScripts, fetch, string timers and
// the worker's violation events to its creator.
const cspWorkerScript = `
var out = [];
function send(s) { postMessage(s) }
self.addEventListener("securitypolicyviolation", function(e) {
  send("WSPV " + [e.blockedURI, e.effectiveDirective, e.disposition, e.statusCode, JSON.stringify(e.sample)].join("|"));
});
try { eval("1"); send("eval ok") } catch (e) { send("eval " + e.name) }
try { importScripts("/i.js"); send("import ok") } catch (e) { send("importScripts " + e.name + ": " + e.message) }
fetch("/x").then(function() { send("fetch ok") }, function(e) { send("fetch " + e.name + ": " + e.message) });
setTimeout("send('timer ran')", 0);
setTimeout(function() { send("done") }, 50);
`

// cspEnv opens a window whose document (at url) has the policies given
// as header values (enforced and report-only).
func cspEnv(t *testing.T, pageURL string, enforced, reportOnly string, src string, opts ...webapi.Options) *webapitest.Env {
	t.Helper()
	u, err := url.Parse(pageURL)
	if err != nil {
		t.Fatal(err)
	}
	self := csp.SelfOf(u)
	var ps []*csp.Policy
	if enforced != "" {
		ps = append(ps, csp.ParseHeader(enforced, csp.Enforce, self)...)
	}
	if reportOnly != "" {
		ps = append(ps, csp.ParseHeader(reportOnly, csp.Report, self)...)
	}
	l := csp.NewList(ps...)
	o := webapitest.Options{URL: pageURL, WrapHost: func(h *webapitest.Host) webapi.Host {
		return &cspListHost{Host: h, l: l}
	}}
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	o.Loader = ld
	if len(opts) > 0 {
		o.Window = opts[0]
	}
	if src == "" {
		src = "<!doctype html><body></body>"
	}
	e := webapitest.New(t, src, o)
	t.Cleanup(e.W.Close)
	e.Run(`var log = [];
document.addEventListener("securitypolicyviolation", function(e) {
  log.push("SPV " + [e.blockedURI, e.effectiveDirective, e.violatedDirective, e.disposition,
    JSON.stringify(e.sample), e.target.nodeName, e.originalPolicy].join("|"));
});`)
	return e
}

func cspWait(t *testing.T, e *webapitest.Env, n int) string {
	t.Helper()
	if !e.WaitJS(5*time.Second, fmt.Sprintf("log.length >= %d", n)) {
		t.Fatalf("timeout: log=%s\nconsole=%s", e.String("log.join('\\n')"), e.ConsoleText())
	}
	return e.String("log.join('\\n')")
}

func wantLines(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func TestCSPEval(t *testing.T) {
	const pol = "script-src 'self' 'report-sample'"
	e := cspEnv(t, "https://example.test/", pol, "", "")
	e.Run(`try { eval("1+1"); log.push("eval ok") } catch (e) { log.push("eval " + e.name + ": " + e.message) }
try { new Function("return 1"); log.push("fn ok") } catch (e) { log.push("fn " + e.name) }
try { (0, eval)("2"); log.push("indirect ok") } catch (e) { log.push("indirect " + e.name) }
try { eval("\n\n" + "x".repeat(37) + " yz") } catch (e) {}`)
	got := cspWait(t, e, 7)
	wantLines(t, got,
		`eval EvalError: Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: script-src 'self' 'report-sample'".`,
		"fn EvalError", "indirect EvalError",
		// the samples ('report-sample'): eval's argument, the Function
		// constructor's assembled source (Chromium)
		`SPV eval|script-src|script-src|enforce|"1+1"|#document|`+pol,
		`SPV eval|script-src|script-src|enforce|"(function anonymous(\n) {\nreturn 1\n})"|#document|`+pol,
		`SPV eval|script-src|script-src|enforce|"2"|#document|`+pol,
		// cut to 40 characters, then stripped (Chromium)
		`SPV eval|script-src|script-src|enforce|"`+strings.Repeat("x", 37)+`"|#document|`+pol)
	if !strings.Contains(e.ConsoleText(), `Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: "script-src 'self' 'report-sample'".`) {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// report-only: runs, reported with disposition "report"
	e = cspEnv(t, "https://example.test/", "", "default-src 'self'", "")
	e.Run(`log.push("eval=" + eval("1+1"))`)
	got = cspWait(t, e, 2)
	wantLines(t, got, "eval=2", `SPV eval|script-src|script-src|report|""|#document|default-src 'self'`)
	if !strings.Contains(e.ConsoleText(), "The policy is report-only") {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// 'unsafe-eval' allows it, without a report
	e = cspEnv(t, "https://example.test/", "script-src 'self' 'unsafe-eval'", "", "")
	e.Run(`log.push("eval=" + eval("1+1"))`)
	if got := cspWait(t, e, 1); got != "eval=2" {
		t.Errorf("log %q", got)
	}
}

func TestCSPStringTimers(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "script-src 'self' 'report-sample'", "", "")
	e.Run(`log.push("t=" + setTimeout("window.ran = 1", 0), "i=" + setInterval("window.ran = 2", 10));
setTimeout(function() { log.push("fn ran=" + window.ran) }, 20);`)
	e.Advance(50 * time.Millisecond)
	got := cspWait(t, e, 5)
	wantLines(t, got, "t=0", "i=0", "fn ran=undefined",
		`SPV eval|script-src|script-src|enforce|"window.ran = 1"|#document|`,
		`SPV eval|script-src|script-src|enforce|"window.ran = 2"|#document|`)
}

func TestCSPEventHandlerAttribute(t *testing.T) {
	src := `<!doctype html><body><button id=b onclick="window.clicked = 1">x</button><div id=d></div></body>`
	e := cspEnv(t, "https://example.test/", "script-src 'self' 'report-sample'", "", src)
	e.Run(`var b = document.getElementById("b");
b.click(); log.push("clicked=" + window.clicked);
log.push("onclick=" + b.onclick);
b.click();
var d = document.getElementById("d");
d.setAttribute("onmouseover", "window.over = 1");
log.push("set");
d.dispatchEvent(new Event("mouseover")); log.push("over=" + window.over);
b.onclick = function() { window.clicked = "idl" }; b.click(); log.push("idl=" + window.clicked);`)
	got := cspWait(t, e, 7)
	wantLines(t, got, "clicked=undefined", "onclick=null", "over=undefined", "idl=idl",
		`SPV inline|script-src-attr|script-src-attr|enforce|"window.clicked = 1"|BUTTON|`,
		`SPV inline|script-src-attr|script-src-attr|enforce|"window.over = 1"|DIV|`)
	// reported once per attribute value (when first needed)
	if n := strings.Count(got, "BUTTON"); n != 1 {
		t.Errorf("%d button reports:\n%s", n, got)
	}
	if !strings.Contains(e.ConsoleText(), "Executing inline event handler violates the following Content Security Policy directive") {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// report-only: runs and is reported
	e = cspEnv(t, "https://example.test/", "", "script-src 'self'", src)
	e.Run(`document.getElementById("b").click(); log.push("clicked=" + window.clicked)`)
	got = cspWait(t, e, 2)
	wantLines(t, got, "clicked=1", `SPV inline|script-src-attr|script-src-attr|report|""|BUTTON|`)

	// 'unsafe-inline' allows it
	e = cspEnv(t, "https://example.test/", "script-src 'self' 'unsafe-inline'", "", src)
	e.Run(`document.getElementById("b").click(); log.push("clicked=" + window.clicked)`)
	if got := cspWait(t, e, 1); got != "clicked=1" {
		t.Errorf("log %q", got)
	}
}

func TestCSPJavaScriptURL(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "script-src 'self' 'report-sample'", "", "")
	e.Run(`location.href = "javascript:window.jsran=1"; log.push("assigned");`)
	e.RunTasks()
	e.Run(`log.push("jsran=" + window.jsran)`)
	got := cspWait(t, e, 3)
	wantLines(t, got, "jsran=undefined",
		`SPV inline|script-src-elem|script-src-elem|enforce|"javascript:window.jsran=1"|#document|`)
	if !strings.Contains(e.ConsoleText(), "Running the JavaScript URL violates") {
		t.Errorf("console: %s", e.ConsoleText())
	}

	e = cspEnv(t, "https://example.test/", "script-src 'self' 'unsafe-inline'", "", "")
	e.Run(`location.href = "javascript:window.jsran=1"`)
	e.RunTasks()
	e.Expect("window.jsran", "1")
}

func TestCSPConnectSrc(t *testing.T) {
	s := newCSPServers(t)
	page := s.a.URL + "/page"
	bWS := "ws" + strings.TrimPrefix(s.b.URL, "http") + "/ws"
	e := cspEnv(t, page, "connect-src 'self'", "", "")
	e.Run(fmt.Sprintf(`var B = %q;
fetch(B + "/f").then(function() { log.push("fetch ok") }, function(e) { log.push("fetch " + e.name + ": " + e.message) });
var x = new XMLHttpRequest(); x.open("GET", B + "/x");
x.onerror = function() { log.push("xhr error " + x.status + " " + x.readyState) };
try { x.send(); log.push("xhr sent") } catch (e) { log.push("xhr threw " + e.name) }
var x2 = new XMLHttpRequest(); x2.open("GET", B + "/sync", false);
try { x2.send(); log.push("sync ok") } catch (e) { log.push("sync " + e.name + ": " + e.message) }
var ws = new WebSocket(%q); log.push("ws rs=" + ws.readyState);
ws.onerror = function() { log.push("ws error rs=" + ws.readyState) };
ws.onclose = function() { log.push("ws close") };
var es = new EventSource(B + "/es"); log.push("es rs=" + es.readyState);
es.onerror = function() { log.push("es error rs=" + es.readyState) };
log.push("beacon " + navigator.sendBeacon(B + "/beacon", "x"));
fetch("/same").then(function(r) { return r.text() }).then(function(t) { log.push("same " + t) });`, s.b.URL, bWS))
	got := cspWait(t, e, 16)
	b := s.b.URL
	wantLines(t, got,
		"fetch TypeError: Failed to fetch", "xhr sent", "xhr error 0 4",
		"sync NetworkError: Failed to execute 'send' on 'XMLHttpRequest': Failed to load '"+b+"/sync'.",
		"ws rs=3", "ws error rs=3", "es rs=0", "es error rs=2", "beacon true", "same a",
		"SPV "+b+"/f|connect-src|connect-src|enforce|", "SPV "+b+"/x|connect-src|", "SPV "+b+"/sync|connect-src|",
		"SPV "+bWS+"|connect-src|", "SPV "+b+"/es|connect-src|", "SPV "+b+"/beacon|connect-src|")
	if strings.Contains(got, "ws close") {
		t.Errorf("a blocked WebSocket fired close:\n%s", got)
	}
	if r := s.bRequests(); len(r) != 0 {
		t.Errorf("blocked requests reached the server: %v", r)
	}
	wantLines(t, e.ConsoleText(),
		"Connecting to '"+b+"/f' violates the following Content Security Policy directive: \"connect-src 'self'\". The action has been blocked.",
		"Fetch API cannot load "+b+"/f. Refused to connect because it violates the document's Content Security Policy.")

	// a redirect to a blocked origin fails (checked once the response is in)
	e.Run(`log = []; fetch("/redir").then(function() { log.push("redir ok") }, function(e) { log.push("redir " + e.name) });`)
	got = cspWait(t, e, 2)
	wantLines(t, got, "redir TypeError", "SPV "+b+"/after-redirect|connect-src|connect-src|enforce|")

	// report-only: everything proceeds
	e = cspEnv(t, page, "", "connect-src 'self'", "")
	e.Run(fmt.Sprintf(`fetch(%q).then(function(r) { return r.text() }).then(function(t) { log.push("fetch " + t) }, function(e) { log.push("fetch " + e) });`, b+"/ro"))
	got = cspWait(t, e, 2)
	wantLines(t, got, "fetch b", "SPV "+b+"/ro|connect-src|connect-src|report|")
}

func TestCSPUpgradeInsecureRequestsWebSocket(t *testing.T) {
	e := cspEnv(t, "https://example.test/", "upgrade-insecure-requests", "", "")
	e.Expect(`new WebSocket("ws://example.invalid:80/x").url`, "wss://example.invalid/x")
	e.Expect(`new WebSocket("ws://example.invalid:8080/x").url`, "wss://example.invalid:8080/x")
	e = cspEnv(t, "https://example.test/", "", "upgrade-insecure-requests", "")
	// report-only policies do not upgrade (and ws: from https throws)
	e.Expect(`try { new WebSocket("ws://example.invalid/x").url } catch (e) { e.name }`, "SecurityError")
}

func TestCSPWorkers(t *testing.T) {
	s := newCSPServers(t)
	page := s.a.URL + "/page"
	wo := webapi.Options{MaxWorkers: 4}

	// worker-src 'none': no exception, an error event
	e := cspEnv(t, page, "worker-src 'none'", "", "", wo)
	e.Run(`try { var w = new Worker("/w.js"); log.push("constructed");
w.onerror = function(e) { log.push("error " + e.constructor.name) };
w.onmessage = function(e) { log.push("msg " + e.data) } } catch (e) { log.push("threw " + e.name) }
try { new Worker("/w.js", {type: "module"}).onerror = function() { log.push("module error") } } catch (e) { log.push("threw " + e.name) }`)
	got := cspWait(t, e, 5)
	wantLines(t, got, "constructed", "error Event", "module error",
		"SPV "+s.a.URL+"/w.js|worker-src|worker-src|enforce|")
	if strings.Contains(got, "msg ") {
		t.Errorf("blocked worker ran:\n%s", got)
	}
	if !strings.Contains(e.ConsoleText(), "Creating a worker from '"+s.a.URL+"/w.js' violates") {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// fallback to script-src; blob: workers inherit the creator's policy
	e = cspEnv(t, page, "script-src 'self' blob:", "", "", wo)
	e.Run(`var u = URL.createObjectURL(new Blob(["try { eval('1'); postMessage('beval ok') } catch (e) { postMessage('beval ' + e.name) }"]));
var bw = new Worker(u); bw.onmessage = function(e) { log.push(e.data) };`)
	got = cspWait(t, e, 1)
	wantLines(t, got, "beval EvalError")

	// an HTTP worker gets the policies of its script response: none here
	e = cspEnv(t, page, "script-src 'self'; connect-src 'none'", "", "", wo)
	e.Run(`var w = new Worker("/w.js"); w.onmessage = function(e) { log.push(e.data) };`)
	got = cspWait(t, e, 5)
	wantLines(t, got, "eval ok", "import ok", "fetch ok", "timer ran", "done")

	// ... and its own policy when it has one
	e = cspEnv(t, page, "", "", "", wo)
	e.Run(`var w = new Worker("/wcsp.js"); w.onmessage = function(e) { log.push(e.data) };`)
	got = cspWait(t, e, 8)
	wantLines(t, got, "eval EvalError",
		"importScripts NetworkError: Failed to execute 'importScripts' on 'WorkerGlobalScope': The script at '"+s.a.URL+"/i.js' failed to load.",
		"fetch TypeError: Failed to fetch", "done",
		`WSPV eval|script-src|enforce|0|"1"`,
		"WSPV "+s.a.URL+"/i.js|script-src-elem|enforce|0|",
		"WSPV "+s.a.URL+"/x|connect-src|enforce|0|",
		`WSPV eval|script-src|enforce|0|"send('timer ran')"`)
	for _, l := range strings.Split(got, "\n") {
		if l == "timer ran" {
			t.Errorf("blocked string timer ran:\n%s", got)
		}
	}
}

func TestCSPModuleImports(t *testing.T) {
	s := newCSPServers(t)
	page := s.a.URL + "/page"
	e := cspEnv(t, page, "script-src 'self'", "", "")
	e.Run(fmt.Sprintf(`import(%q).then(function(m) { log.push("b " + m.default) }, function(e) { log.push("b " + e.name) });
import("/mod.js").then(function(m) { log.push("a " + m.default) }, function(e) { log.push("a " + e) });`, s.b.URL+"/mod.js"))
	got := cspWait(t, e, 3)
	wantLines(t, got, "b TypeError", "a 5",
		"SPV "+s.b.URL+"/mod.js|script-src-elem|script-src-elem|enforce|")
	if r := s.bRequests(); len(r) != 0 {
		t.Errorf("blocked module fetched: %v", r)
	}
	if !strings.Contains(e.ConsoleText(), "Loading the script '"+s.b.URL+"/mod.js' violates") {
		t.Errorf("console: %s", e.ConsoleText())
	}

	// 'strict-dynamic': a not-parser-inserted load is allowed
	e = cspEnv(t, page, "script-src 'strict-dynamic' 'nonce-abc'", "", "")
	e.Run(fmt.Sprintf(`import(%q).then(function(m) { log.push("b " + m.default) }, function(e) { log.push("b " + e.name) });`, s.b.URL+"/mod.js"))
	got = cspWait(t, e, 1)
	wantLines(t, got, "b 7")
}

func TestCSPWasmConsole(t *testing.T) {
	// enforced: CompileError, an event, no console line (Chromium);
	// report-only: compiles, an event and a console line
	self := csp.SelfOf(&url.URL{Scheme: "https", Host: "example.test"})
	for _, ro := range []bool{false, true} {
		disp := csp.Enforce
		if ro {
			disp = csp.Report
		}
		l := csp.NewList(csp.ParseHeader("script-src 'self'", disp, self)...)
		e := wasmEnv(t, webapitest.Options{WrapHost: func(h *webapitest.Host) webapi.Host {
			return &cspListHost{Host: h, l: l}
		}})
		e.Run(`var log = []; document.addEventListener("securitypolicyviolation", function(e) { log.push(e.blockedURI + " " + e.disposition) });
try { new WebAssembly.Module(bytes); log.push("ok") } catch (e) { log.push(e.name + ": " + e.message) }`)
		got := cspWait(t, e, 2)
		console := e.ConsoleText()
		if ro {
			wantLines(t, got, "ok", "wasm-eval report")
			if !strings.Contains(console, "Compiling or instantiating a WebAssembly module violates") {
				t.Errorf("console: %s", console)
			}
		} else {
			wantLines(t, got, "wasm-eval enforce",
				`CompileError: WebAssembly.Module(): Compiling or instantiating WebAssembly module violates the following Content Security policy directive because 'unsafe-eval' is not an allowed source of script in the following Content Security Policy directive: "script-src 'self'".`)
			if strings.Contains(console, "WebAssembly") {
				t.Errorf("enforced Wasm violation logged: %s", console)
			}
		}
	}
}
