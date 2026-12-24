package engine

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/csp"
)

// Content Security Policy end-to-end tests (csp.go, internal/csp).

type cspPage struct {
	hdr  map[string]string // header lines "Name: value" joined by \n
	body string
	ct   string
}

type cspServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
}

func newCSPServer(t *testing.T, pages map[string]cspPage) *cspServer {
	s := &cspServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		p, ok := pages[r.URL.Path]
		if !ok {
			if strings.HasSuffix(r.URL.Path, ".png") {
				w.Header().Set("Content-Type", "image/gif")
				w.Write([]byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"))
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "ok")
			return
		}
		for k, v := range p.hdr {
			w.Header().Add(k, v)
		}
		ct := p.ct
		if ct == "" {
			ct = "text/html"
			if strings.HasSuffix(r.URL.Path, ".js") {
				ct = "text/javascript"
			} else if strings.HasSuffix(r.URL.Path, ".css") {
				ct = "text/css"
			}
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, p.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *cspServer) got(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reqs {
		if strings.HasSuffix(r, " "+path) {
			return true
		}
	}
	return false
}

func cspHdr(v string) map[string]string { return map[string]string{"Content-Security-Policy": v} }

// settle waits for the page to be idle and a little longer for posted
// violation reports and timers.
func (tp *testPage) settle() {
	tp.t.Helper()
	tp.idle()
	time.Sleep(150 * time.Millisecond)
	tp.idle()
}

func (tp *testPage) hasLog(substr string) bool {
	for _, l := range tp.logs.get("") {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// The reviewer's probe (SECURITY_REVIEW_FINDINGS WEB-2), with and
// without the sandbox directive.
func TestCSPReviewProbe(t *testing.T) {
	for _, pol := range []string{
		"default-src 'none'; script-src 'none'; connect-src 'none'; img-src 'none'; sandbox",
		"default-src 'none'; script-src 'none'; connect-src 'none'; img-src 'none'",
	} {
		t.Run(pol, func(t *testing.T) {
			s := newCSPServer(t, map[string]cspPage{
				"/":          {hdr: cspHdr(pol), body: `<body><script>console.log('REVIEW_CSP_INLINE');fetch('/beacon').catch(function(){});</script><script src="/script.js"></script><img src="/pixel.png">`},
				"/script.js": {body: `console.log('REVIEW_CSP_EXTERNAL')`},
			})
			tp := newWebPage(t)
			tp.load(s.URL + "/")
			tp.settle()
			if tp.logs.has("log REVIEW_CSP_INLINE") || tp.logs.has("log REVIEW_CSP_EXTERNAL") {
				t.Errorf("script ran under script-src 'none'")
			}
			for _, p := range []string{"/script.js", "/beacon", "/pixel.png"} {
				if s.got(p) {
					t.Errorf("request %s made", p)
				}
			}
			if !strings.Contains(pol, "sandbox") {
				if !tp.hasLog(`Loading the image`) {
					t.Errorf("no img-src console message: %v", tp.logs.get(""))
				}
			}
		})
	}
}

func TestCSPNonceAndHash(t *testing.T) {
	src := "console.log('hashed')"
	h := sha256.Sum256([]byte(src))
	hash := base64.StdEncoding.EncodeToString(h[:])
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'nonce-abc' 'sha256-" + hash + "'"), body: `<!doctype html><head>
<script nonce=abc>console.log('nonce-ok')</script>
<script nonce=abd>console.log('nonce-bad')</script>
<script>` + src + `</script>
<script>console.log('plain')</script>
<script nonce=abc src="/a.js"></script>
<script src="/b.js"></script>
<script nonce=abc>document.addEventListener('securitypolicyviolation', function(e){ console.log('spv ' + e.blockedURI + ' ' + e.effectiveDirective + ' ' + e.violatedDirective + ' ' + e.disposition + ' ' + (e.originalPolicy.indexOf("nonce-abc") >= 0)) })</script>
<script>console.log('late')</script>
</head><body><img src=/i.png onerror="console.log('handler')"></body>`},
		"/a.js": {body: `console.log('ext-nonce')`},
		"/b.js": {body: `console.log('ext-plain')`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	for _, want := range []string{"nonce-ok", "hashed", "ext-nonce"} {
		if !tp.logs.has("log " + want) {
			t.Errorf("%s did not run; logs %v", want, tp.logs.get(""))
		}
	}
	for _, bad := range []string{"nonce-bad", "plain", "ext-plain", "late", "handler"} {
		if tp.logs.has("log " + bad) {
			t.Errorf("%s ran", bad)
		}
	}
	if s.got("/b.js") {
		t.Errorf("blocked external script was fetched")
	}
	if !tp.logs.has("log spv inline script-src-elem script-src-elem enforce true") {
		t.Errorf("violation event: %v", tp.logs.get(""))
	}
}

func TestCSPStrictDynamic(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'nonce-n' 'strict-dynamic' 'self'"), body: `<!doctype html>
<script src="/parser.js"></script>
<script nonce=n>var s = document.createElement('script'); s.src = '/dyn.js'; document.head.appendChild(s);</script>`},
		"/parser.js": {body: `console.log('parser')`},
		"/dyn.js":    {body: `console.log('dyn')`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if tp.logs.has("log parser") {
		t.Errorf("parser-inserted host-matched script ran under 'strict-dynamic'")
	}
	if !tp.logs.has("log dyn") {
		t.Errorf("script-inserted script blocked under 'strict-dynamic': %v", tp.logs.get(""))
	}
}

func TestCSPImgAndPreload(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("img-src 'self'; script-src 'unsafe-inline'"), body: `<!doctype html><body>
<img id=a src="/ok.png" onload="console.log('a load')">
<img id=b src="http://localhost:1/x.png" onerror="console.log('b error')">
<img id=c src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" onerror="console.log('c error')">
<link rel=preload as=image href="/pre.png">`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if !tp.logs.has("log a load") || !tp.logs.has("log b error") || !tp.logs.has("log c error") {
		t.Errorf("logs %v", tp.logs.get(""))
	}
	if !s.got("/pre.png") {
		t.Errorf("allowed preload not fetched")
	}
}

func TestCSPPreloadScannerBlocked(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("img-src 'none'; script-src 'none'; style-src 'none'"), body: `<!doctype html><head>
<link rel=stylesheet href="/s.css"><link rel=preload as=script href="/p.js"><script src="/x.js"></script></head>
<body><img src="/i.png"><picture><source srcset="/s.png"><img src="/j.png"></picture>`},
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.settle()
	for _, p := range []string{"/s.css", "/p.js", "/x.js", "/i.png", "/s.png", "/j.png"} {
		if s.got(p) {
			t.Errorf("%s fetched despite the policy", p)
		}
	}
}

func TestCSPStyle(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("style-src 'nonce-n'; script-src 'unsafe-inline'"), body: `<!doctype html><head>
<style>#a{width:11px}</style>
<style nonce=n>#b{width:22px}</style>
<link rel=stylesheet href="/c.css">
<link rel=stylesheet nonce=n href="/d.css">
</head><body>
<div id=a></div><div id=b></div><div id=c></div><div id=d></div>
<div id=e style="width:55px"></div><div id=f></div><div id=g></div>
<script>
document.getElementById('f').style.width = '66px';
document.getElementById('g').setAttribute('style', 'width:77px');
onload = function(){ ['a','b','c','d','e','f','g'].forEach(function(id){ console.log(id + ' ' + getComputedStyle(document.getElementById(id)).width) }) };
</script>`},
		"/c.css": {body: `#c{width:33px}`},
		"/d.css": {body: `#d{width:44px}`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	want := map[string]bool{"a 784px": true, "b 22px": true, "c 784px": true, "d 44px": true, "e 784px": true, "f 66px": true, "g 784px": true}
	for w := range want {
		if !tp.logs.has("log " + w) {
			t.Errorf("want %q; logs %v", w, tp.logs.get("log "))
		}
	}
	if s.got("/c.css") {
		t.Errorf("blocked sheet fetched")
	}
}

func TestCSPMeta(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {body: `<!doctype html><head>
<script>console.log('before')</script>
<meta http-equiv="Content-Security-Policy" content="script-src 'nonce-x'; img-src 'none'; sandbox">
<script>console.log('after')</script>
<script nonce=x>console.log('nonce ' + self.origin.length)</script>
</head><body>
<meta http-equiv="Content-Security-Policy" content="script-src 'none'">
<script nonce=x>console.log('body meta ignored')</script>
<img src="/i.png">`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if !tp.logs.has("log before") || tp.logs.has("log after") || !tp.logs.has("log body meta ignored") {
		t.Errorf("logs %v", tp.logs.get(""))
	}
	if tp.logs.has("log nonce 4") {
		t.Errorf("meta sandbox applied (origin opaque)")
	}
	if s.got("/i.png") {
		t.Errorf("img fetched under meta img-src 'none'")
	}
	if !tp.hasLog("The Content Security Policy directive 'sandbox' is ignored when delivered via a <meta> element.") ||
		!tp.hasLog("outside the document's <head>") {
		t.Errorf("meta warnings missing: %v", tp.logs.get(""))
	}
}

func TestCSPSandboxDirective(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/a": {hdr: cspHdr("sandbox allow-scripts"), body: `<script>console.log('origin ' + self.origin)</script>`},
		"/b": {hdr: cspHdr("sandbox"), body: `<script>console.log('ran')</script>`},
		"/c": {hdr: map[string]string{"Content-Security-Policy-Report-Only": "sandbox"}, body: `<script>console.log('ro ' + (self.origin != 'null'))</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.settle()
	if !tp.logs.has("log origin null") {
		t.Errorf("sandbox allow-scripts: %v", tp.logs.get(""))
	}
	tp.load(s.URL + "/b")
	tp.settle()
	if tp.logs.has("log ran") {
		t.Errorf("script ran under sandbox without allow-scripts")
	}
	tp.load(s.URL + "/c")
	tp.settle()
	if !tp.logs.has("log ro true") {
		t.Errorf("report-only sandbox applied: %v", tp.logs.get(""))
	}
}

func TestCSPInheritanceAndFrames(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'nonce-n'; frame-src 'self'"), body: `<!doctype html>
<iframe srcdoc="<script>parent.console.log('srcdoc ran')</script><script nonce=n>parent.console.log('srcdoc nonce')</script>"></iframe>
<iframe src="http://localhost:1/blocked"></iframe>
<iframe id=f src="/child"></iframe>`},
		"/child": {body: `<script>console.log('child ran')</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if tp.logs.has("log srcdoc ran") || !tp.logs.has("log srcdoc nonce") {
		t.Errorf("srcdoc did not inherit the policy: %v", tp.logs.get(""))
	}
	if !tp.logs.has("log child ran") {
		t.Errorf("a same-origin child without a policy must run its scripts")
	}
	if !tp.hasLog("frame-src 'self'") {
		t.Errorf("no frame-src violation: %v", tp.logs.get(""))
	}
}

func TestCSPBaseURIAndJavaScriptURL(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/d/p": {hdr: cspHdr("base-uri 'none'; script-src 'self' 'nonce-n'"), body: `<!doctype html><head><base href="http://localhost:1/x/"></head>
<body><a id=l href="javascript:console.log('js url ran')">x</a>
<script nonce=n>console.log('base ' + document.baseURI); document.getElementById('l').click();</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/d/p")
	tp.settle()
	if !tp.logs.has("log base " + s.URL + "/d/p") {
		t.Errorf("base-uri: %v", tp.logs.get(""))
	}
	if tp.logs.has("log js url ran") {
		t.Errorf("javascript: URL ran")
	}
}

func TestCSPReportOnly(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: map[string]string{"Content-Security-Policy-Report-Only": "img-src 'none'; script-src 'self'"}, body: `<!doctype html>
<script>document.addEventListener('securitypolicyviolation', function(e){ console.log('spv ' + e.effectiveDirective + ' ' + e.disposition) }); console.log('inline ran')</script>
<img src="/r.png" onload="console.log('img loaded')">`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if !tp.logs.has("log inline ran") || !tp.logs.has("log img loaded") {
		t.Errorf("report-only blocked: %v", tp.logs.get(""))
	}
	if !tp.logs.has("log spv img-src report") {
		t.Errorf("no report-only violation event: %v", tp.logs.get(""))
	}
}

func TestCSPObjectSrc(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("object-src 'none'"), body: `<embed type="application/pdf" src="/doc.pdf">`},
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.settle()
	if s.got("/doc.pdf") {
		t.Errorf("object-src 'none' allowed an <embed> load")
	}
}

func TestCSPNoPolicyUnaffected(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {body: fmt.Sprintf(`<script>console.log('ran %d')</script><img src="/i.png">`, 1)},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if !tp.logs.has("log ran 1") || !s.got("/i.png") {
		t.Errorf("no policy: %v", tp.logs.get(""))
	}
}

// Page.Eval and AgentEval are privileged like CDP's Runtime.evaluate:
// eval inside them is not restricted by CSP, but callbacks they schedule
// (timers, promise jobs) are.
func TestCSPPrivilegedEval(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'self'"), body: `<!doctype html><p>x</p>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.Eval(`console.log('direct ' + eval('1+1') + ' ' + new Function('return 5')());
setTimeout(function(){ try { eval('2'); console.log('timer eval ran') } catch(e) { console.log('timer blocked ' + e.name) } }, 0);
Promise.resolve().then(function(){ try { eval('3'); console.log('job eval ran') } catch(e) { console.log('job blocked ' + e.name) } });
var sc = document.createElement('script'); sc.textContent = "try { eval('9'); console.log('inserted eval ran') } catch(e) { console.log('inserted blocked') }"; document.body.appendChild(sc);`)
	tp.settle()
	for _, want := range []string{"log direct 2 5", "log timer blocked EvalError", "log job blocked EvalError"} {
		if !tp.logs.has(want) {
			t.Errorf("want %q; logs %v", want, tp.logs.get(""))
		}
	}
	for _, bad := range []string{"log timer eval ran", "log job eval ran", "log inserted eval ran"} {
		if tp.logs.has(bad) {
			t.Errorf("%s", bad)
		}
	}
	n := 0
	for _, l := range tp.logs.get("error ") {
		if strings.HasPrefix(l, "Evaluating a string as JavaScript") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("eval violations reported %d times, want 2 (timer, job): %v", n, tp.logs.get(""))
	}
	got, err := agentEval(t, tp, "eval('40+2')", nil)
	if err != nil || got != "42" {
		t.Errorf("AgentEval under CSP: %q %v", got, err)
	}
	got, err = agentEval(t, tp, "() => new Promise(r => setTimeout(() => { try { eval('1'); r('ran') } catch (e) { r(e.name) } }, 0))", nil)
	if err != nil || got != `"EvalError"` {
		t.Errorf("AgentEval scheduled callback: %q %v", got, err)
	}
}

// The nonce IDL attribute (an internal slot) counts for script-created
// elements; a header policy hides parsed nonces from the content
// attribute; 'strict-dynamic' admits script-inserted inline scripts.
func TestCSPNonceSlotHidingAndDynamicInline(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'nonce-n' 'strict-dynamic'"), body: `<!doctype html><body>
<script nonce=n id=a>console.log('a ran')</script>
<script nonce=n>var a = document.getElementById('a');
console.log('attr [' + a.getAttribute('nonce') + '] prop ' + a.nonce + ' sel ' + document.querySelectorAll('script[nonce=n]').length);
var s = document.createElement('script'); s.nonce = 'n'; s.src = '/x.js'; document.head.appendChild(s);
var i = document.createElement('script'); i.textContent = "console.log('dyn inline')"; document.head.appendChild(i);
</script>`},
		"/x.js": {body: `console.log('x ran')`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	for _, want := range []string{"log a ran", "log attr [] prop n sel 0", "log x ran", "log dyn inline"} {
		if !tp.logs.has(want) {
			t.Errorf("want %q; logs %v", want, tp.logs.get(""))
		}
	}
	s2 := newCSPServer(t, map[string]cspPage{
		"/": {body: `<!doctype html><head><meta http-equiv=content-security-policy content="script-src 'nonce-n'; style-src 'nonce-m'"></head><body>
<script nonce=n id=m>var e = document.createElement('style'); e.nonce = 'm'; e.textContent = '#t{display:none}'; document.head.appendChild(e);
var i = document.createElement('script'); i.textContent = "console.log('dyn inline')"; document.head.appendChild(i);
console.log('meta attr ' + document.getElementById('m').getAttribute('nonce'));</script>
<p id=t>x</p>`},
	})
	tp2 := newWebPage(t)
	tp2.load(s2.URL + "/")
	tp2.settle()
	if !tp2.logs.has("log meta attr n") {
		t.Errorf("meta policy hid the nonce: %v", tp2.logs.get(""))
	}
	if tp2.logs.has("log dyn inline") {
		t.Errorf("script-inserted inline script ran without strict-dynamic")
	}
	tp2.Eval(`console.log('t display ' + getComputedStyle(document.getElementById('t')).display)`)
	tp2.settle()
	if !tp2.logs.has("log t display none") {
		t.Errorf("style allowed by the nonce IDL attribute not applied: %v", tp2.logs.get(""))
	}
}

// A sandboxed srcdoc frame's 'self' is its creator's origin (Chromium's
// precursor origin); a clone keeps the style attribute decision of its
// source (CSSOM-written styles survive cloneNode under style-src).
func TestCSPSandboxedSelfAndClone(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("style-src 'self'; script-src 'self' 'unsafe-inline'"), body: `<!doctype html><body>
<p id=a>x</p>
<iframe sandbox="allow-scripts" srcdoc="<meta http-equiv=content-security-policy content=&quot;img-src 'self'&quot;><body><img src=/ok.png onload=&quot;parent.postMessage('img load','*')&quot; onerror=&quot;parent.postMessage('img error','*')&quot;></body>"></iframe>
<script>addEventListener('message', function(e){ console.log('msg ' + e.data) });
var a = document.getElementById('a'); a.style.color = 'red';
var b = a.cloneNode(true); b.id = 'b'; document.body.appendChild(b);
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	tp.Eval(`console.log('colors ' + getComputedStyle(document.getElementById('a')).color + ' ' + getComputedStyle(document.getElementById('b')).color)`)
	tp.settle()
	if !tp.logs.has("log msg img load") {
		t.Errorf("img-src 'self' in a sandboxed srcdoc frame: %v", tp.logs.get(""))
	}
	if !tp.logs.has("log colors rgb(255, 0, 0) rgb(255, 0, 0)") {
		t.Errorf("cloned CSSOM style: %v", tp.logs.get(""))
	}
	if tp.hasLog("style-src") {
		t.Errorf("unexpected style violation: %v", tp.logs.get(""))
	}
}

// Redirects are checked before they are followed (netload
// CheckRedirect): the blocked target is never contacted.
func TestCSPRedirectHopNotContacted(t *testing.T) {
	other := newCSPServer(t, nil)
	var s *cspServer
	s = newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("img-src 'self'; frame-src 'self'"), body: `<!doctype html><body>
<img src="/r-img" onload="console.log('img load')" onerror="console.log('img error')">
<iframe src="/r-frame"></iframe>`},
	})
	redir := map[string]string{"/r-img": "/x.png", "/r-frame": "/f"}
	inner := s.Config.Handler
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to, ok := redir[r.URL.Path]; ok {
			http.Redirect(w, r, other.URL+to, http.StatusFound)
			return
		}
		inner.ServeHTTP(w, r)
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	if !tp.logs.has("log img error") {
		t.Errorf("redirected image not blocked: %v", tp.logs.get(""))
	}
	if other.got("/x.png") || other.got("/f") {
		t.Errorf("blocked redirect targets were requested: %v", other.reqs)
	}
	if !tp.hasLog("img-src 'self'") || !tp.hasLog("frame-src 'self'") {
		t.Errorf("violations not reported: %v", tp.logs.get(""))
	}
}

// A window.open popup's about:blank inherits the opener's policy.
func TestCSPPopupInheritsOpenerPolicy(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("script-src 'self' 'unsafe-inline'"), body: `<!doctype html>
<button id=b style="width:200px;height:50px" onclick="w = window.open(); console.log('opened ' + (w !== null))">open</button>`},
	})
	h := newPopupHarness(t)
	h.opener.load(s.URL + "/")
	h.opener.click("b")
	popWait(t, h.opener, "opened true")
	pp, _ := h.popup()
	pp.idle()
	var has bool
	pp.do(func(d *Doc) { has = d.ds != nil && d.ds.cspList().Has(csp.ScriptSrc) })
	if !has {
		t.Fatalf("popup about:blank has no CSP")
	}
	popEval(pp, `try { eval('1'); console.log('eval ran') } catch (e) { console.log('eval ' + e.name) }`)
	popWait(t, pp, "eval EvalError")
}

// upgrade-insecure-requests upgrades top-level navigations to the
// page's own host only.
func TestCSPUpgradeNavigation(t *testing.T) {
	p := &Page{}
	ds := &docState{p: p}
	ds.url, _ = url.Parse("https://a.example/")
	ds.cspSet(csp.NewList(csp.ParseHeader("upgrade-insecure-requests", csp.Enforce, csp.SelfOf(ds.url))...))
	for _, c := range []struct{ in, want string }{
		{"http://a.example/x", "https://a.example/x"},
		{"http://a.example:80/x", "https://a.example/x"},
		{"http://b.example/x", "http://b.example/x"},
		{"https://a.example/x", "https://a.example/x"},
	} {
		u, _ := url.Parse(c.in)
		if got := cspUpgradeNavigation(navRequest{source: ds}, u).String(); got != c.want {
			t.Errorf("%s: %s, want %s", c.in, got, c.want)
		}
	}
	u, _ := url.Parse("http://a.example/x")
	if got := cspUpgradeNavigation(navRequest{}, u).String(); got != "http://a.example/x" {
		t.Errorf("browser-initiated navigation upgraded: %s", got)
	}
}
