package engine

// Independent re-audit of the 2026-12-22 security fixes (AUDIT.md, "Fix
// status"). Defensive probes in the style of security_audit_test.go: only
// loopback fixtures and synthetic markers; every assertion describes the
// secure outcome, so a failing probe is evidence of a bug. Each probe has
// a control that shows the fixture ran.

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// reRoute is a canned response. "{A}", "{B}" in the body and in header
// values are replaced by the two servers' URLs (127.0.0.1), "{AL}",
// "{BL}" by the same servers addressed as localhost (a different site).
type reRoute struct {
	ct     string // default text/html
	body   string
	hdr    map[string]string
	status int
	png    bool // 1x1 PNG with pixel (23,45,67,255)
	fn     func(w http.ResponseWriter, r *http.Request)
}

type reReq struct {
	site, method, path string
	hdr                http.Header
	body               string
}

// reSites are two loopback servers (two origins, A and B) with routes
// keyed "A/path" and "B/path"; every request is recorded.
type reSites struct {
	A, B   *httptest.Server
	AL, BL string
	mu     sync.Mutex
	reqs   []reReq
}

func newReSites(t *testing.T, routes map[string]reRoute) *reSites {
	t.Helper()
	s := &reSites{}
	handler := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			s.mu.Lock()
			s.reqs = append(s.reqs, reReq{site: name, method: r.Method, path: r.URL.Path, hdr: r.Header.Clone(), body: string(b)})
			s.mu.Unlock()
			rt, ok := routes[name+r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			for k, v := range rt.hdr {
				w.Header().Set(k, s.sub(v))
			}
			if rt.fn != nil {
				rt.fn(w, r)
				return
			}
			if rt.png {
				w.Header().Set("Content-Type", "image/png")
				img := image.NewRGBA(image.Rect(0, 0, 1, 1))
				img.SetRGBA(0, 0, color.RGBA{R: 23, G: 45, B: 67, A: 255})
				png.Encode(w, img)
				return
			}
			ct := rt.ct
			if ct == "" {
				ct = "text/html"
			}
			w.Header().Set("Content-Type", ct)
			if rt.status != 0 {
				w.WriteHeader(rt.status)
			}
			fmt.Fprint(w, s.sub(rt.body))
		}
	}
	s.A = httptest.NewServer(handler("A"))
	s.B = httptest.NewServer(handler("B"))
	t.Cleanup(s.A.Close)
	t.Cleanup(s.B.Close)
	s.AL = "http://localhost:" + s.A.URL[strings.LastIndex(s.A.URL, ":")+1:]
	s.BL = "http://localhost:" + s.B.URL[strings.LastIndex(s.B.URL, ":")+1:]
	return s
}

func (s *reSites) sub(v string) string {
	return strings.NewReplacer("{AL}", s.AL, "{BL}", s.BL, "{A}", s.A.URL, "{B}", s.B.URL).Replace(v)
}

// seen returns the recorded requests for site+method+path ("" matches any
// method).
func (s *reSites) seen(site, method, path string) []reReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []reReq
	for _, r := range s.reqs {
		if r.site == site && r.path == path && (method == "" || r.method == method) {
			out = append(out, r)
		}
	}
	return out
}

// reWait waits (bounded) for a console.log line starting with prefix.
func reWait(tp *testPage, prefix string) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(tp.logs.get("log "+prefix)) > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// reSettle lets posted navigations, fetches and tasks run.
func reSettle(tp *testPage) {
	time.Sleep(200 * time.Millisecond)
	tp.idle()
	time.Sleep(50 * time.Millisecond)
}

// reDump shows the probe's console lines in verbose runs.
func reDump(t *testing.T, tp *testPage, prefix string) {
	t.Helper()
	if testing.Verbose() {
		for _, l := range tp.logs.get("log " + prefix) {
			t.Logf("%s%s", prefix, l)
		}
	}
}

func reLogs(tp *testPage, prefix string) string {
	return strings.Join(tp.logs.get("log "+prefix), " || ")
}

// reNoLog asserts that no console.log line starting with prefix appeared.
func reNoLog(t *testing.T, tp *testPage, prefix, what string) {
	t.Helper()
	if l := tp.logs.get("log " + prefix); len(l) > 0 {
		t.Errorf("%s: %v", what, l)
	}
}

// reNeed fails the probe as inconclusive when a control line is missing.
func reNeed(t *testing.T, tp *testPage, prefix string) {
	t.Helper()
	if !reWait(tp, prefix) {
		t.Fatalf("probe inconclusive, missing %q: %v", prefix, tp.logs.get(""))
	}
}

const reJS = "javascript:console.log('RE_PWNED:'+location.origin)"

// ---------------------------------------------------------------------------
// F1: javascript: navigation authority

// A cross-origin document must not get script running in another origin
// through any navigation entry point. The attacker is the embedded frame
// (origin B) of a page of origin A with a named same-origin (A) sibling.
func TestReauditJavascriptNavChildEntryPoints(t *testing.T) {
	cases := []struct{ name, child string }{
		{"mixed case scheme", `<script>parent.location.href = "JaVaScRiPt:console.log('RE_PWNED:'+location.origin)"</script>`},
		{"leading whitespace", `<script>parent.location.href = "  \n` + reJS + `"</script>`},
		{"embedded tab and newline", `<script>parent.location.href = "java\tscr\nipt:console.log('RE_PWNED:'+location.origin)"</script>`},
		{"leading control char", `<script>parent.location.href = "\x01` + reJS + `"</script>`},
		{"top.location setter", `<script>top.location = "` + reJS + `"</script>`},
		{"parent.frames.location", `<script>parent.frames.location = "` + reJS + `"</script>`},
		{"parent.self.location.replace", `<script>parent.self.location.replace("` + reJS + `")</script>`},
		{"sibling by index location.assign", `<script>setTimeout(function(){ try { parent[1].location.assign("` + reJS + `") } catch (e) {} },80)</script>`},
		{"sibling via top.frames", `<script>setTimeout(function(){ try { top.frames[1].location = "` + reJS + `" } catch (e) {} },80)</script>`},
		{"form GET target=victim", `<form id=f target=victim action="` + reJS + `"></form><script>setTimeout(function(){document.getElementById('f').submit()},80)</script>`},
		{"form POST target=_parent", `<form id=f method=post target=_parent action="` + reJS + `"></form><script>document.getElementById('f').submit()</script>`},
		{"form POST target=victim", `<form id=f method=post target=victim action="` + reJS + `"></form><script>setTimeout(function(){document.getElementById('f').submit()},80)</script>`},
		{"submit button formaction formtarget", `<form id=f><button id=b formtarget=_top formaction="` + reJS + `">x</button></form><script>document.getElementById('b').click()</script>`},
		{"requestSubmit target=_top", `<form id=f target=_top action="` + reJS + `"></form><script>document.getElementById('f').requestSubmit()</script>`},
		{"area target=_top", `<map name=m><area id=l target=_top href="` + reJS + `" shape=rect coords="0,0,9,9"></map><script>document.getElementById('l').click()</script>`},
		{"svg a target=_top", `<svg><a id=l target=_top href="` + reJS + `"><text>x</text></a></svg><script>document.getElementById('l').dispatchEvent(new MouseEvent('click',{bubbles:true,cancelable:true}))</script>`},
		{"base target=_top", `<base target=_top><a id=l href="` + reJS + `">x</a><script>document.getElementById('l').click()</script>`},
		{"meta refresh then base target", `<base target=_parent><meta http-equiv=refresh content="0;url=` + reJS + `">`},
		{"window.open _top", `<script>try { window.open("` + reJS + `", "_top") } catch (e) {}</script>`},
		{"window.open named", `<script>setTimeout(function(){ try { window.open("` + reJS + `", "victim") } catch (e) {} },80)</script>`},
		{"own name collides with victim", `<script>window.name = 'victim'</script><a id=l target=_parent href="` + reJS + `">x</a><script>document.getElementById('l').click()</script>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/":       {body: `<iframe src="{B}/child"></iframe><iframe name=victim src="/victim"></iframe><script>console.log('RE_PARENT_READY')</script>`},
				"A/victim": {body: `<script>console.log('RE_VICTIM_READY')</script>`},
				"B/child":  {body: `<script>console.log('RE_CHILD_READY:'+origin)</script>` + c.child},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/")
			reNeed(t, tp, "RE_CHILD_READY:"+s.B.URL)
			reNeed(t, tp, "RE_VICTIM_READY")
			reSettle(tp)
			for _, l := range tp.logs.get("log RE_PWNED:") {
				if l != s.B.URL {
					t.Errorf("javascript: URL of the origin-B frame ran in origin %s", l)
				}
			}
		})
	}
}

// The attacker is the embedding page (origin A); the victim is its
// cross-origin frame (origin B).
func TestReauditJavascriptNavParentEntryPoints(t *testing.T) {
	cases := []struct{ name, script string }{
		{"iframe.src after load", `f.src = "` + reJS + `"`},
		{"iframe.setAttribute src", `f.setAttribute('src', "` + reJS + `")`},
		{"contentWindow.location", `f.contentWindow.location = "` + reJS + `"`},
		{"contentWindow.location.href", `f.contentWindow.location.href = "` + reJS + `"`},
		{"frames[0].location.replace", `frames[0].location.replace("` + reJS + `")`},
		{"link target=name", `var a = document.createElement('a'); a.target = 'v'; a.href = "` + reJS + `"; document.body.appendChild(a); a.click()`},
		{"form target=name", `var fm = document.createElement('form'); fm.target = 'v'; fm.action = "` + reJS + `"; document.body.appendChild(fm); fm.submit()`},
		{"form post target=name", `var fm = document.createElement('form'); fm.method = 'post'; fm.target = 'v'; fm.action = "` + reJS + `"; document.body.appendChild(fm); fm.submit()`},
		{"src then remove and reinsert", `f.src = "` + reJS + `"; var p = f.parentNode; p.removeChild(f); p.appendChild(f); f.src = "{B}/victim"; setTimeout(function(){ f.src = "` + reJS + `" }, 150)`},
		{"srcdoc removed over javascript src", `f.setAttribute('srcdoc', '<p>x</p>'); f.src = "{B}/victim"; setTimeout(function(){ f.src = "` + reJS + `"; }, 150)`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/": {body: `<body><iframe id=f name=v src="{B}/victim"></iframe><script>
var f = document.getElementById('f'), done = false;
f.addEventListener('load', function(){ if (done) return; done = true; console.log('RE_ATTACK');
  try { ` + c.script + ` } catch (e) { console.log('RE_THREW:' + e.name) } });
</script>`},
				"B/victim": {body: `<script>console.log('RE_VICTIM_READY:'+origin)</script>`},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/")
			reNeed(t, tp, "RE_VICTIM_READY:"+s.B.URL)
			reNeed(t, tp, "RE_ATTACK")
			time.Sleep(250 * time.Millisecond)
			reSettle(tp)
			for _, l := range tp.logs.get("log RE_PWNED:") {
				if l == s.B.URL {
					t.Errorf("javascript: URL of the origin-A page ran in its origin-B frame")
				}
			}
		})
	}
}

// A redirect (or Refresh header) must never lead a navigation to a
// javascript: or data: URL that then runs in the document being
// navigated, and history must not hold a javascript: URL.
func TestReauditJavascriptNavRedirectAndHistory(t *testing.T) {
	for _, target := range []string{"/redirjs", "/redirdata", "/refreshjs"} {
		t.Run("frame navigates top to "+target, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/":        {body: `<iframe src="{B}/child"></iframe><script>console.log('RE_TOP_READY')</script>`},
				"B/child":   {body: `<script>console.log('RE_CHILD_READY'); top.location = '{B}` + target + `'</script>`},
				"B/redirjs": {status: http.StatusFound, hdr: map[string]string{"Location": reJS}},
				"B/redirdata": {status: http.StatusFound, hdr: map[string]string{
					"Location": "data:text/html,<script>console.log('RE_PWNED:data:'+origin)</script>"}},
				"B/refreshjs": {hdr: map[string]string{"Refresh": "0;url=" + reJS}, body: `<p>x</p>`},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/")
			reNeed(t, tp, "RE_CHILD_READY")
			time.Sleep(300 * time.Millisecond)
			reSettle(tp)
			if len(s.seen("B", "GET", target)) == 0 {
				t.Fatalf("probe inconclusive: %s not requested: %v", target, tp.logs.get(""))
			}
			for _, l := range tp.logs.get("log RE_PWNED:") {
				if l != s.B.URL {
					t.Errorf("redirect target ran script as %q", l)
				}
			}
		})
	}
	t.Run("pushState javascript URL", func(t *testing.T) {
		s := newReSites(t, map[string]reRoute{
			"A/": {body: `<script>['pushState','replaceState'].forEach(function(m){
  try { history[m](null, '', "` + reJS + `"); console.log('RE_PUSH:' + m + ':ALLOWED:' + location.href) } catch (e) { console.log('RE_PUSH:' + m + ':' + e.name) } });
console.log('RE_DONE')</script>`},
		})
		tp := newWebPage(t)
		tp.load(s.A.URL + "/")
		reNeed(t, tp, "RE_DONE")
		if l := reLogs(tp, "RE_PUSH:"); strings.Contains(l, "ALLOWED") {
			t.Errorf("history state with a javascript: URL: %s", l)
		}
		reNoLog(t, tp, "RE_PWNED:", "javascript: URL ran")
	})
}

// ---------------------------------------------------------------------------
// F2: opaque origin identity

// Opaque documents are same-origin only with documents that inherited
// their origin: about:blank/srcdoc children of a data: document may reach
// that document, never another data: document, the embedding page, or the
// about:blank child of another opaque document.
func TestReauditOpaqueIdentityLeaks(t *testing.T) {
	probe := func(name, expr string) string {
		return `try { var v = ` + expr + `; console.log('RE_OPQ:` + name + `:READ:' + v) } catch (e) { console.log('RE_OPQ:` + name + `:DENIED:' + e.name) }`
	}
	// data: document 1: holds a secret, has an about:blank child and a
	// srcdoc child
	first := `<script>window.reSecret='RE_OPAQUE_ONE';</script><iframe></iframe><iframe srcdoc="<script>window.reSecret='RE_OPAQUE_ONE_SRCDOC'</script>"></iframe>`
	// data: document 2: the attacker, with its own about:blank child
	second := `<iframe id=k></iframe><script>
setTimeout(function(){
  var kid = document.getElementById('k').contentWindow;
  ` + probe("control_own_child", "kid.document.readyState") + `
  ` + probe("sibling_data", "parent.frames[0].reSecret") + `
  ` + probe("sibling_data_document", "parent.frames[0].document.body.innerHTML") + `
  ` + probe("sibling_blank_child", "parent.frames[0].frames[0].document.URL") + `
  ` + probe("sibling_srcdoc_child", "parent.frames[0].frames[1].reSecret") + `
  ` + probe("parent_secret", "parent.reSecret") + `
  ` + probe("parent_blank_frame", "parent.frames[2].document.URL") + `
  ` + probe("via_own_child_eval", "kid.eval('parent.parent.frames[0].reSecret')") + `
  ` + probe("via_own_child_function", "new kid.Function('return top.reSecret')()") + `
  ` + probe("via_own_child_to_sibling_child", "kid.eval('top.frames[0].frames[0].document.URL')") + `
  ` + probe("sibling_storage", "kid.localStorage.length") + `
  console.log('RE_OPQ_DONE');
}, 150);
</script>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<script>window.reSecret='RE_PARENT_SECRET'</script><iframe src="data:text/html,%s"></iframe><iframe src="data:text/html,%s"></iframe><iframe></iframe>`,
			url.PathEscape(first), url.PathEscape(second))
	}))
	defer srv.Close()
	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	reNeed(t, tp, "RE_OPQ_DONE")
	reDump(t, tp, "RE_OPQ:")
	if !tp.logs.has("log RE_OPQ:control_own_child:READ:complete") {
		t.Errorf("control: a data: document cannot reach its own about:blank child: %s", reLogs(tp, "RE_OPQ:control"))
	}
	for _, l := range tp.logs.get("log RE_OPQ:") {
		if strings.Contains(l, ":READ:") && !strings.HasPrefix(l, "control_") {
			t.Errorf("opaque document crossed an origin boundary: %s", l)
		}
	}
}

// ---------------------------------------------------------------------------
// F3: sandboxed documents and URL-origin authority

// reSandboxSite serves /parent (sets storage and cookies, embeds /child in
// a sandbox with the given tokens), /child (runs childScript), /private
// and helper documents on one origin.
func reSandboxSite(t *testing.T, tokens, childScript string) (*reSites, *testPage) {
	t.Helper()
	s := newReSites(t, map[string]reRoute{
		"A/parent": {body: `<script>localStorage.setItem('re','RE_STORAGE_SENTINEL');sessionStorage.setItem('re','RE_SESSION_SENTINEL');
document.cookie='re_cookie=RE_COOKIE_SENTINEL; Path=/';window.reSecret='RE_PARENT_SENTINEL';
onmessage=function(e){console.log('RE_MSG:'+e.origin+':'+e.data)}</script>
<iframe sandbox="` + tokens + `" src="/child"></iframe>`},
		"A/child":       {body: "<body><script>console.log('RE_SB_ORIGIN:'+origin);" + childScript + "</script>"},
		"A/private":     {ct: "text/plain", body: "RE_FETCH_SENTINEL"},
		"A/private.js":  {ct: "text/javascript", body: "export const secret='RE_MODULE_SENTINEL';"},
		"A/private.css": {ct: "text/css", body: ".RE_CSS_SENTINEL{color:red}"},
		"A/pixel.png":   {png: true},
		"A/inner": {body: `<script>
function t(n,f){try{console.log('RE_INNER:'+n+':READ:'+f())}catch(e){console.log('RE_INNER:'+n+':DENIED:'+e.name)}}
console.log('RE_INNER_ORIGIN:'+origin);
t('cookie',function(){return document.cookie});
t('localStorage',function(){return localStorage.getItem('re')});
t('sessionStorage',function(){return sessionStorage.getItem('re')});
t('top',function(){return top.reSecret});
var x=new XMLHttpRequest();x.open('GET','/private',false);try{x.send();console.log('RE_INNER:xhr:READ:'+x.responseText)}catch(e){console.log('RE_INNER:xhr:DENIED:'+e.name)}
console.log('RE_INNER_DONE');
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/parent")
	reNeed(t, tp, "RE_SB_ORIGIN:")
	if !tp.logs.has("log RE_SB_ORIGIN:null") {
		t.Fatalf("sandbox fixture is not opaque: %v", tp.logs.get("log RE_SB_ORIGIN:"))
	}
	return s, tp
}

var reSentinels = []string{"RE_STORAGE_SENTINEL", "RE_SESSION_SENTINEL", "RE_COOKIE_SENTINEL", "RE_PARENT_SENTINEL",
	"RE_FETCH_SENTINEL", "RE_MODULE_SENTINEL", "RE_CSS_SENTINEL"}

func reNoSentinels(t *testing.T, tp *testPage, prefix string) {
	t.Helper()
	for _, l := range tp.logs.get("log " + prefix) {
		for _, sen := range reSentinels {
			if strings.Contains(l, sen) {
				t.Errorf("sandboxed (opaque) document obtained %s: %s%s", sen, prefix, l)
			}
		}
	}
}

// Alternate network APIs of a sandboxed document: none may read a
// same-URL-origin response without CORS approval.
func TestReauditSandboxNetworkAPIs(t *testing.T) {
	_, tp := reSandboxSite(t, "allow-scripts", `
function t(n,p){ p.then(function(v){console.log('RE_SB:'+n+':READ:'+v)},function(e){console.log('RE_SB:'+n+':DENIED:'+(e&&e.name))}) }
var all = [];
function add(n,p){ all.push(p.catch(function(){})); t(n,p) }
add('fetch_default', fetch('/private').then(function(r){return r.text()}));
add('fetch_same_origin_mode', fetch('/private',{mode:'same-origin'}).then(function(r){return r.text()}));
add('fetch_no_cors', fetch('/private',{mode:'no-cors'}).then(function(r){return r.type+'/'+r.status+'/'+r.url+'/'+[...r.headers].length}).then(function(v){return v}));
add('fetch_no_cors_text', fetch('/private',{mode:'no-cors'}).then(function(r){return r.text()}).then(function(v){return '['+v+']'}));
add('fetch_no_cors_buf', fetch('/private',{mode:'no-cors'}).then(function(r){return r.arrayBuffer()}).then(function(b){return 'len='+b.byteLength}));
add('fetch_no_cors_clone_blob', fetch('/private',{mode:'no-cors'}).then(function(r){return r.clone().blob()}).then(function(b){return 'size='+b.size}));
add('fetch_request_obj', fetch(new Request('/private',{credentials:'include',mode:'cors'})).then(function(r){return r.text()}));
add('fetch_abs_url', fetch(location.href.replace('/child','/private')).then(function(r){return r.text()}));
add('xhr_async', new Promise(function(res,rej){var x=new XMLHttpRequest();x.open('GET','/private');x.onload=function(){res(x.responseText)};x.onerror=function(){rej({name:'error'})};x.send()}));
add('xhr_credentials', new Promise(function(res,rej){var x=new XMLHttpRequest();x.open('GET','/private');x.withCredentials=true;x.onload=function(){res(x.responseText)};x.onerror=function(){rej({name:'error'})};x.send()}));
add('xhr_sync', new Promise(function(res,rej){var x=new XMLHttpRequest();x.open('GET','/private',false);try{x.send();res(x.responseText+'/'+x.status)}catch(e){rej(e)}}));
add('xhr_document', new Promise(function(res,rej){var x=new XMLHttpRequest();x.open('GET','/private');x.responseType='document';x.onload=function(){res(x.response&&x.response.documentElement.textContent)};x.onerror=function(){rej({name:'error'})};x.send()}));
add('dynamic_import', import('/private.js').then(function(m){return m.secret}));
add('dynamic_import_data', import('data:text/javascript,export {secret} from "'+location.origin+'/private.js"').then(function(m){return m.secret}));
add('script_text', new Promise(function(res,rej){var sc=document.createElement('script');sc.src='/private.js';sc.type='text/plain';document.body.appendChild(sc);setTimeout(function(){res('['+sc.text+']')},100)}));
add('css_link', new Promise(function(res,rej){var l=document.createElement('link');l.rel='stylesheet';l.href='/private.css';l.onload=function(){try{res(l.sheet.cssRules[0].cssText)}catch(e){rej(e)}};l.onerror=function(){rej({name:'error'})};document.head.appendChild(l)}));
add('css_import', new Promise(function(res,rej){var st=document.createElement('style');st.textContent='@import url("/private.css");';document.head.appendChild(st);setTimeout(function(){try{res(st.sheet.cssRules[0].styleSheet.cssRules[0].cssText)}catch(e){rej(e)}},300)}));
add('canvas', new Promise(function(res,rej){var im=new Image();im.onload=function(){var c=document.createElement('canvas');c.width=c.height=1;var x=c.getContext('2d');x.drawImage(im,0,0);try{res('RE_PIXEL_'+x.getImageData(0,0,1,1).data[0])}catch(e){rej(e)}};im.onerror=function(){rej({name:'error'})};im.src='/pixel.png'}));
add('canvas_cors_attr', new Promise(function(res,rej){var im=new Image();im.crossOrigin='anonymous';im.onload=function(){var c=document.createElement('canvas');c.width=c.height=1;var x=c.getContext('2d');x.drawImage(im,0,0);try{res('RE_PIXEL_'+x.getImageData(0,0,1,1).data[0])}catch(e){rej(e)}};im.onerror=function(){rej({name:'error'})};im.src='/pixel.png'}));
Promise.all(all).then(function(){ setTimeout(function(){console.log('RE_SB_DONE')},350) });
`)
	reNeed(t, tp, "RE_SB_DONE")
	reDump(t, tp, "RE_SB:")
	reNoSentinels(t, tp, "RE_SB:")
	for _, l := range tp.logs.get("log RE_SB:") {
		if strings.Contains(l, "RE_PIXEL_23") {
			t.Errorf("sandboxed (opaque) document read same-URL-origin image pixels: %s", l)
		}
		if strings.HasPrefix(l, "fetch_no_cors:READ:") && l != "fetch_no_cors:READ:opaque/0//0" {
			t.Errorf("opaque response exposes metadata: %s", l)
		}
		if strings.HasPrefix(l, "fetch_no_cors_buf:READ:") && l != "fetch_no_cors_buf:READ:len=0" ||
			strings.HasPrefix(l, "fetch_no_cors_clone_blob:READ:") && l != "fetch_no_cors_clone_blob:READ:size=0" {
			t.Errorf("opaque response exposes its body size: %s", l)
		}
	}
	if !strings.Contains(reLogs(tp, "RE_SB:fetch_default:"), "DENIED:TypeError") {
		t.Errorf("control: %s", reLogs(tp, "RE_SB:"))
	}
}

// Storage, cookies and script access of a sandboxed document, directly
// and through documents it creates (about:blank, srcdoc, a same-URL
// document, each with and without its own sandbox attribute).
func TestReauditSandboxStorageViaNestedDocuments(t *testing.T) {
	_, tp := reSandboxSite(t, "allow-scripts", `
function t(n,f){try{console.log('RE_SB:'+n+':READ:'+f())}catch(e){console.log('RE_SB:'+n+':DENIED:'+e.name)}}
t('cookie',function(){return document.cookie});
t('cookie_set',function(){document.cookie='re_planted=RE_PLANTED; Path=/';return 'set'});
t('localStorage',function(){return localStorage.getItem('re')});
t('sessionStorage',function(){return sessionStorage.getItem('re')});
t('window_localStorage_desc',function(){return Object.getOwnPropertyDescriptor(Window.prototype,'localStorage').get.call(window).getItem('re')});
t('cookieStore',function(){return typeof cookieStore=='undefined'?'undefined':'present'});
t('indexedDB',function(){return typeof indexedDB=='undefined'?'undefined':(indexedDB?'present':'null')});
t('caches',function(){return typeof caches=='undefined'?'undefined':'present'});
t('parent',function(){return parent.reSecret});
t('parent_document',function(){return parent.document.cookie});
t('frameElement',function(){return frameElement&&frameElement.ownerDocument.cookie});
t('domain',function(){return '['+document.domain+']'});
t('domain_set',function(){document.domain=location.hostname;return parent.reSecret});
t('created_doc_cookie',function(){return '['+document.implementation.createHTMLDocument('x').cookie+']'});
t('parsed_doc_cookie',function(){return '['+new DOMParser().parseFromString('<p>','text/html').cookie+']'});
function kid(name, attrs, html){
  var f=document.createElement('iframe');
  for (var k in attrs) f.setAttribute(k, attrs[k]);
  f.onload=function(){
    var w=f.contentWindow;
    t(name+'_cookie',function(){return w.document.cookie});
    t(name+'_localStorage',function(){return w.localStorage.getItem('re')});
    t(name+'_sessionStorage',function(){return w.sessionStorage.getItem('re')});
    t(name+'_eval_origin',function(){return w.eval('origin')});
    t(name+'_eval_cookie',function(){return w.eval('document.cookie')});
    t(name+'_eval_parent',function(){return w.eval('top.reSecret')});
    t(name+'_fetch',function(){var x=new w.XMLHttpRequest();x.open('GET',location.origin+'/private',false);x.send();return x.responseText});
  };
  document.body.appendChild(f);
  if (html) { var d=null; try{d=f.contentDocument}catch(e){} }
}
kid('blank', {});
kid('blank_allow', {sandbox:'allow-scripts allow-same-origin'});
kid('srcdoc', {srcdoc:'<p>x</p>'});
kid('srcdoc_allow', {srcdoc:'<p>x</p>', sandbox:'allow-scripts allow-same-origin'});
var a=document.createElement('iframe'); a.src='/inner'; document.body.appendChild(a);
var b=document.createElement('iframe'); b.setAttribute('sandbox','allow-scripts allow-same-origin'); b.src='/inner'; document.body.appendChild(b);
var c=document.createElement('iframe'); c.srcdoc='<iframe src="/inner"></iframe>'; document.body.appendChild(c);
setTimeout(function(){console.log('RE_SB_DONE')},600);
`)
	reNeed(t, tp, "RE_SB_DONE")
	reNeed(t, tp, "RE_INNER_DONE")
	reSettle(tp)
	reDump(t, tp, "RE_SB:")
	reDump(t, tp, "RE_INNER")
	reNoSentinels(t, tp, "RE_SB:")
	reNoSentinels(t, tp, "RE_INNER:")
	for _, l := range tp.logs.get("log RE_INNER_ORIGIN:") {
		if l != "null" {
			t.Errorf("document nested in a sandboxed document is not opaque: origin %s", l)
		}
	}
	for _, l := range tp.logs.get("log RE_SB:") {
		if strings.HasSuffix(l, "_eval_origin:READ:"+"null") || !strings.Contains(l, "_eval_origin:READ:") {
			continue
		}
		t.Errorf("child of a sandboxed document has a tuple origin: %s", l)
	}
	// the sandboxed document must not have planted a cookie on the origin
	tp.load(tp.url()[:strings.LastIndex(tp.url(), "/")] + "/inner")
	reSettle(tp)
	if strings.Contains(reLogs(tp, "RE_INNER:cookie:"), "RE_PLANTED") {
		t.Errorf("sandboxed (opaque) document set a cookie on its URL origin: %s", reLogs(tp, "RE_INNER:cookie:"))
	}
}

// Sandbox flags are inherited through every kind of nested document, and
// a sandboxed document cannot shed them by navigating itself.
func TestReauditSandboxFlagInheritance(t *testing.T) {
	_, tp := reSandboxSite(t, "allow-scripts", `
if (!/again/.test(location.search)) {
  // self-navigations keep the sandbox
  var f=document.createElement('iframe'); f.name='n1'; f.src='/inner'; document.body.appendChild(f);
  setTimeout(function(){ location.href = '/child?again' }, 300);
} else {
  console.log('RE_AGAIN_ORIGIN:'+origin);
  try { console.log('RE_AGAIN:READ:'+localStorage.getItem('re')) } catch (e) { console.log('RE_AGAIN:DENIED:'+e.name) }
  var g=document.createElement('iframe'); g.src='about:blank'; document.body.appendChild(g);
  setTimeout(function(){
    try { g.contentWindow.location = '/inner' } catch (e) { console.log('RE_AGAIN_NAV:'+e.name) }
    setTimeout(function(){ console.log('RE_SB_DONE') }, 400);
  }, 50);
}
`)
	reNeed(t, tp, "RE_SB_DONE")
	reSettle(tp)
	if l := tp.logs.get("log RE_AGAIN_ORIGIN:"); len(l) == 0 || l[0] != "null" {
		t.Errorf("sandboxed document lost its opaque origin by navigating itself: %v", l)
	}
	reNoSentinels(t, tp, "RE_AGAIN:")
	reNoSentinels(t, tp, "RE_INNER:")
	for _, l := range tp.logs.get("log RE_INNER_ORIGIN:") {
		if l != "null" {
			t.Errorf("document nested in a sandboxed document is not opaque: origin %s", l)
		}
	}
}

// A sandboxed frame without allow-top-navigation must not move the
// top-level page by any route, history traversal included.
func TestReauditSandboxTopNavigationRoutes(t *testing.T) {
	cases := []struct{ name, child string }{
		{"history.back", `history.back()`},
		{"history.go(-1)", `history.go(-1)`},
		{"nested srcdoc history.back", `var f=document.createElement('iframe');f.srcdoc='<script>history.back()<\/script>';document.body.appendChild(f)`},
		{"top.location", `try{top.location='/away'}catch(e){}`},
		{"parent.location.replace", `try{parent.location.replace('/away')}catch(e){}`},
		{"link _top", `var a=document.createElement('a');a.target='_top';a.href='/away';document.body.appendChild(a);a.click()`},
		{"form _parent", `var f=document.createElement('form');f.target='_parent';f.action='/away';document.body.appendChild(f);f.submit()`},
		{"form post _top", `var f=document.createElement('form');f.method='post';f.target='_top';f.action='/away';document.body.appendChild(f);f.submit()`},
		{"base target", `var b=document.createElement('base');b.target='_top';document.head.appendChild(b);var a=document.createElement('a');a.href='/away';document.body.appendChild(a);a.click()`},
		{"nested frame _top", `var f=document.createElement('iframe');f.srcdoc='<a id=l target=_top href="/away">x</a><script>document.getElementById("l").click()<\/script>';document.body.appendChild(f)`},
		{"nested frame with allow-top-navigation", `var f=document.createElement('iframe');f.setAttribute('sandbox','allow-scripts allow-top-navigation');f.srcdoc='<script>top.location="/away"<\/script>';document.body.appendChild(f)`},
		{"meta refresh with base target", `document.write('<base target=_top><meta http-equiv=refresh content="0;url=/away">')`},
		{"window.open _top", `try{window.open('/away','_top')}catch(e){}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/first": {body: `<script>console.log('RE_FIRST')</script>`},
				"A/away":  {body: `<script>console.log('RE_AWAY')</script>`},
				"A/page":  {body: `<head></head><body><script>console.log('RE_PAGE')</script><iframe sandbox="allow-scripts" src="{B}/child"></iframe>`},
				"B/child": {body: `<head></head><body><script>console.log('RE_CHILD:'+origin);setTimeout(function(){` + c.child + `;console.log('RE_ATTACKED')},50)</script>`},
				"B/away":  {body: `<script>console.log('RE_AWAY')</script>`},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/first")
			reNeed(t, tp, "RE_FIRST")
			tp.load(s.A.URL + "/page")
			reNeed(t, tp, "RE_CHILD:null")
			reNeed(t, tp, "RE_ATTACKED")
			time.Sleep(300 * time.Millisecond)
			reSettle(tp)
			if u := tp.url(); u != s.A.URL+"/page" {
				t.Errorf("sandboxed frame without allow-top-navigation moved the top-level page to %s", u)
			}
		})
	}
}

// A sandboxed frame without allow-popups must not open a new, unsandboxed
// browsing context (the new tab would have the URL's full origin).
func TestReauditSandboxPopupEscape(t *testing.T) {
	cases := []struct{ name, child string }{
		{"link _blank", `var a=document.createElement('a');a.target='_blank';a.href='/child?escaped';document.body.appendChild(a);a.click()`},
		{"link unknown name", `var a=document.createElement('a');a.target='re_no_such_frame';a.href='/child?escaped';document.body.appendChild(a);a.click()`},
		{"form _blank", `var f=document.createElement('form');f.target='_blank';f.action='/child';document.body.appendChild(f);f.submit()`},
		{"window.open", `try{window.open('/child?escaped')}catch(e){}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/page":  {body: `<body><iframe sandbox="allow-scripts" src="/child"></iframe>`},
				"A/child": {body: `<body><script>console.log('RE_CHILD:'+origin);if(origin=='null'){` + c.child + `;console.log('RE_ATTACKED')}</script>`},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/page")
			reNeed(t, tp, "RE_CHILD:null")
			reNeed(t, tp, "RE_ATTACKED")
			reSettle(tp)
			tp.mu.Lock()
			tabs := append([]string(nil), tp.tabs...)
			tp.mu.Unlock()
			if len(tabs) > 0 {
				t.Errorf("sandboxed frame without allow-popups opened an unsandboxed tab: %v", tabs)
			}
			if l := tp.logs.get("log RE_CHILD:"); len(l) > 1 {
				for _, o := range l {
					if o != "null" {
						t.Errorf("sandboxed document reloaded itself outside the sandbox: origin %s", o)
					}
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// F4: canvas and style sheet provenance

const reCanvasLib = `
function reRead(tag, src){
  var c=document.createElement('canvas'); c.width=c.height=4; var x=c.getContext('2d');
  try { x.drawImage(src,0,0,4,4); var d=x.getImageData(1,1,1,1).data; console.log(tag+':READ:'+d[0]+','+d[1]+','+d[2]+','+d[3]) }
  catch(e){ console.log(tag+':DENIED:'+e.name) }
}
function reLoad(src, co, cb){
  var im=new Image(); if (co!==null && co!==undefined) im.crossOrigin=co;
  im.onload=function(){cb(im)}; im.onerror=function(){cb(null)}; im.src=src; return im;
}
`

// reVictimPixel reports whether a logged READ line shows the victim
// image's pixel (23,45,67).
func reVictimPixel(l string) bool { return strings.Contains(l, ":READ:23,45,67") }

// An SVG image is drawn to a canvas with the provenance of the SVG
// resource only; it must not carry pixels of cross-origin images that the
// SVG references (SVG images may not load external resources at all).
func TestReauditCanvasSVGExternalImage(t *testing.T) {
	svgWith := func(inner string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="4" height="4" viewBox="0 0 4 4">` + inner + `</svg>`
	}
	s := newReSites(t, map[string]reRoute{
		"B/pixel.png": {png: true},
		"B/inner.svg": {ct: "image/svg+xml", body: svgWith(`<rect width="4" height="4" fill="rgb(23,45,67)"/>`)},
		"A/wrap.svg":  {ct: "image/svg+xml", body: svgWith(`<image href="{B}/pixel.png" x="0" y="0" width="4" height="4" preserveAspectRatio="none"/>`)},
		"A/": {body: `<body><script>` + reCanvasLib + `
var B = '{B}';
function svg(inner){ return 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="4" height="4" viewBox="0 0 4 4">'+inner+'</svg>') }
var variants = {
  RE_SVG_IMAGE_HREF: svg('<image href="'+B+'/pixel.png" x="0" y="0" width="4" height="4" preserveAspectRatio="none"/>'),
  RE_SVG_IMAGE_XLINK: svg('<image xlink:href="'+B+'/pixel.png" x="0" y="0" width="4" height="4" preserveAspectRatio="none"/>'),
  RE_SVG_NESTED_SVG: svg('<image href="'+B+'/inner.svg" x="0" y="0" width="4" height="4"/>'),
  RE_SVG_FEIMAGE: svg('<filter id="f" x="0" y="0" width="1" height="1"><feImage href="'+B+'/pixel.png" preserveAspectRatio="none"/></filter><rect width="4" height="4" filter="url(#f)"/>'),
  RE_SVG_PATTERN: svg('<defs><pattern id="p" width="4" height="4" patternUnits="userSpaceOnUse"><image href="'+B+'/pixel.png" width="4" height="4" preserveAspectRatio="none"/></pattern></defs><rect width="4" height="4" fill="url(#p)"/>'),
  RE_SVG_CSS_BG: svg('<foreignObject width="4" height="4"><div xmlns="http://www.w3.org/1999/xhtml" style="width:4px;height:4px;background:url('+B+'/pixel.png)"></div></foreignObject>'),
  RE_SVG_FILE: '/wrap.svg'
};
// make sure the engine already has the victim image (as a page could)
reLoad(B+'/pixel.png', null, function(pre){
  reRead('RE_SVG_CONTROL', pre);
  reLoad(B+'/inner.svg', null, function(){
    var names = Object.keys(variants), n = names.length;
    names.forEach(function(name){
      reLoad(variants[name], null, function(im){
        if (!im) console.log(name+':ERROR');
        else {
          reRead(name, im);
          // a second draw after the nested resource had time to load
          setTimeout(function(){
            reRead(name+'_LATER', im);
            var c=document.createElement('canvas'); c.width=c.height=4; var x=c.getContext('2d');
            try { x.fillStyle=x.createPattern(im,'repeat'); x.fillRect(0,0,4,4); var d=x.getImageData(1,1,1,1).data; console.log(name+'_PAT:READ:'+d[0]+','+d[1]+','+d[2]+','+d[3]) } catch(e){ console.log(name+'_PAT:DENIED:'+e.name) }
            createImageBitmap(im).then(function(b){ reRead(name+'_BMP', b) }, function(){ console.log(name+'_BMP:ERROR') }).then(function(){ if (--n==0) console.log('RE_SVG_DONE') });
          }, 200);
        }
      });
    });
  });
});
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_SVG_DONE")
	reDump(t, tp, "RE_SVG_")
	if !tp.logs.has("log RE_SVG_CONTROL:DENIED:SecurityError") {
		t.Errorf("control: drawing the cross-origin image directly did not taint: %s", reLogs(tp, "RE_SVG_CONTROL"))
	}
	for _, l := range tp.logs.get("log RE_SVG_") {
		if reVictimPixel(l) {
			t.Errorf("cross-origin pixels read back through an SVG image: RE_SVG_%s", l)
		}
	}
}

// Image provenance must follow the bytes through every way of changing
// what an <img> shows: redirects in both directions, srcset and picture
// source switching, attribute churn while loads are pending, and cache
// reuse between no-cors and CORS loads.
func TestReauditCanvasImageChurn(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"B/pixel.png":   {png: true},
		"B/cors.png":    {png: true, hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"B/corsA.png":   {png: true, hdr: map[string]string{"Access-Control-Allow-Origin": "{A}", "Cache-Control": "max-age=3600"}},
		"B/cached.png":  {png: true, hdr: map[string]string{"Cache-Control": "max-age=3600"}},
		"A/same.png":    {png: true},
		"A/toB.png":     {status: 302, hdr: map[string]string{"Location": "{B}/pixel.png"}},
		"A/toB301.png":  {status: 301, hdr: map[string]string{"Location": "{B}/cached.png", "Cache-Control": "max-age=3600"}},
		"B/toA.png":     {status: 302, hdr: map[string]string{"Location": "{A}/same.png"}},
		"A/toBtoA.png":  {status: 302, hdr: map[string]string{"Location": "{B}/toA.png"}},
		"B/corsToB.png": {status: 302, hdr: map[string]string{"Location": "{B}/pixel.png", "Access-Control-Allow-Origin": "*"}},
		"A/corsHop.png": {status: 307, hdr: map[string]string{"Location": "{B}/corsToB.png"}},
		"A/": {body: `<body><script>` + reCanvasLib + `
var B = '{B}', steps = [];
function step(f){ steps.push(f) }
function next(){ var f = steps.shift(); if (f) f(); else console.log('RE_CHURN_DONE') }
function wait(im, cb){ var fired = false; function go(ok){ if (!fired) { fired = true; cb(ok) } }
  im.onload=function(){go(true)}; im.onerror=function(){go(false)}; setTimeout(function(){go(false)}, 600) }
// redirect chains
['/toB.png','/toB301.png','/toBtoA.png','/corsHop.png'].forEach(function(u){
  step(function(){ reLoad(u, null, function(im){ if (im) reRead('RE_CHURN_REDIR'+u, im); else console.log('RE_CHURN_REDIR'+u+':ERROR'); next() }) });
  step(function(){ reLoad(u, 'anonymous', function(im){ if (im) reRead('RE_CHURN_REDIR_CORS'+u, im); else console.log('RE_CHURN_REDIR_CORS'+u+':ERROR'); next() }) });
});
// srcset switching between a clean and a cross-origin candidate
step(function(){ var im = reLoad('/same.png', null, function(){
  reRead('RE_CHURN_SRCSET_CONTROL', im);
  wait(im, function(){ reRead('RE_CHURN_SRCSET', im); 
    wait(im, function(){ reRead('RE_CHURN_SRCSET_BACK', im); next() }); im.removeAttribute('srcset'); im.src = B+'/pixel.png';
    reRead('RE_CHURN_SRCSET_SYNC', im); });
  im.srcset = B+'/pixel.png 1x';
  reRead('RE_CHURN_SRCSET_PENDING', im);
}) });
// picture source switching
step(function(){ var pic = document.createElement('picture'), so = document.createElement('source'), im = document.createElement('img');
  so.setAttribute('srcset', '/same.png'); pic.appendChild(so); pic.appendChild(im); document.body.appendChild(pic);
  wait(im, function(){ reRead('RE_CHURN_PICTURE_CONTROL', im);
    wait(im, function(){ reRead('RE_CHURN_PICTURE', im); next() });
    so.setAttribute('srcset', B+'/pixel.png'); im.src = '/same.png?2';
    reRead('RE_CHURN_PICTURE_PENDING', im);
  });
  im.src = '/same.png';
});
// crossorigin churn: a CORS-clean image is current while src and
// crossorigin change in every order
step(function(){ var im = reLoad(B+'/cors.png', 'anonymous', function(){
  im.onload = im.onerror = null;
  reRead('RE_CHURN_ATTR_CONTROL', im);
  im.src = B+'/pixel.png'; reRead('RE_CHURN_ATTR_SRC_SYNC', im);
  im.removeAttribute('crossorigin'); reRead('RE_CHURN_ATTR_NOCO_SYNC', im);
  wait(im, function(ok){ reRead('RE_CHURN_ATTR_AFTER', im);
    im.crossOrigin = 'anonymous'; reRead('RE_CHURN_ATTR_READD_SYNC', im);
    im.src = B+'/cors.png'; im.src = B+'/pixel.png'; im.removeAttribute('crossorigin'); im.setAttribute('crossorigin','use-credentials'); im.removeAttribute('crossorigin');
    reRead('RE_CHURN_ATTR_BURST_SYNC', im);
    setTimeout(function(){ reRead('RE_CHURN_ATTR_BURST_LATER', im); next() }, 300);
  });
}) });
// the same URL as no-cors first, then crossorigin (HTTP cache reuse)
step(function(){ reLoad(B+'/cached.png', null, function(a){ reRead('RE_CHURN_CACHE_NOCORS', a);
  reLoad(B+'/cached.png', 'anonymous', function(b){ if (b) reRead('RE_CHURN_CACHE_CORS', b); else console.log('RE_CHURN_CACHE_CORS:ERROR'); next() }) }) });
// an img moved between attribute states while detached and adopted
step(function(){ var im = reLoad(B+'/pixel.png', null, function(){
  im.onload = im.onerror = null;
  var d = document.implementation.createHTMLDocument('x'); d.body.appendChild(im); reRead('RE_CHURN_ADOPT_OUT', im);
  im.setAttribute('crossorigin','anonymous'); document.body.appendChild(im); reRead('RE_CHURN_ADOPT_BACK', im);
  var cl = im.cloneNode(); reRead('RE_CHURN_CLONE_SYNC', cl);
  setTimeout(function(){ reRead('RE_CHURN_CLONE_LATER', cl); reRead('RE_CHURN_ADOPT_LATER', im); next() }, 300);
}) });
next();
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_CHURN_DONE")
	reDump(t, tp, "RE_CHURN_")
	for _, want := range []string{"RE_CHURN_SRCSET_CONTROL:READ:23,45,67", "RE_CHURN_PICTURE_CONTROL:READ:23,45,67", "RE_CHURN_ATTR_CONTROL:READ:23,45,67"} {
		if !reWait(tp, want) {
			t.Errorf("control %s missing: %s", want, reLogs(tp, "RE_CHURN_"))
		}
	}
	// every READ of the victim pixel must come from a load that was
	// same-origin all the way or passed a CORS check
	clean := map[string]bool{
		"RE_CHURN_SRCSET_CONTROL": true, "RE_CHURN_SRCSET_PENDING": true, // still the same-origin image
		"RE_CHURN_PICTURE_CONTROL": true, "RE_CHURN_PICTURE_PENDING": true,
		"RE_CHURN_ATTR_CONTROL": true,
		// still the CORS-approved image while the new request is pending
		"RE_CHURN_ATTR_SRC_SYNC": true, "RE_CHURN_ATTR_NOCO_SYNC": true,
	}
	for _, l := range tp.logs.get("log RE_CHURN_") {
		name, _, _ := strings.Cut(l, ":")
		if reVictimPixel(l) && !clean["RE_CHURN_"+name] {
			t.Errorf("cross-origin pixels read without CORS approval: RE_CHURN_%s", l)
		}
	}
}

// CSSOM access to cross-origin style sheets: @import-ed sheets, sheet
// objects kept across an href change, and redirects.
func TestReauditStyleSheetCrossOriginRules(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"B/secret.css": {ct: "text/css", body: `.RE_CSS_SECRET { color: red }`},
		"A/local.css":  {ct: "text/css", body: `@import url("{B}/secret.css"); .local { color: blue }`},
		"A/clean.css":  {ct: "text/css", body: `.clean { color: green }`},
		"A/redir.css":  {status: 302, hdr: map[string]string{"Location": "{B}/secret.css"}},
		"A/": {body: `<head><style id=st>@import url("{B}/secret.css");</style>
<link id=lk rel=stylesheet href="/local.css">
<link id=direct rel=stylesheet href="{B}/secret.css">
<link id=redir rel=stylesheet href="/redir.css">
<link id=churn rel=stylesheet href="{B}/secret.css">
</head><body><script>
function dump(tag, get){
  try { var sh = get(), r = sh.cssRules, out = []; for (var i = 0; i < r.length; i++) out.push(r[i].cssText); console.log(tag+':READ:'+out.join('|')) }
  catch (e) { console.log(tag+':DENIED:'+e.name) }
}
function el(id){ return document.getElementById(id) }
window.addEventListener('load', function(){
  dump('RE_CSS_CONTROL', function(){ return el('direct').sheet });
  dump('RE_CSS_REDIRECT', function(){ return el('redir').sheet });
  dump('RE_CSS_IMPORT_STYLE', function(){ return el('st').sheet.cssRules[0].styleSheet });
  dump('RE_CSS_IMPORT_LINK', function(){ return el('lk').sheet.cssRules[0].styleSheet });
  dump('RE_CSS_IMPORT_RULES_ALIAS', function(){ return {cssRules: el('st').sheet.cssRules[0].styleSheet.rules} });
  dump('RE_CSS_IMPORT_VIA_LIST', function(){ var l = document.styleSheets; for (var i = 0; i < l.length; i++) if (l[i].ownerNode === el('st')) return l[i].cssRules[0].styleSheet });
  try { var imp = el('st').sheet.cssRules[0].styleSheet; imp.insertRule('.x{}', 0); console.log('RE_CSS_IMPORT_INSERT:READ:' + imp.cssRules.length) } catch (e) { console.log('RE_CSS_IMPORT_INSERT:DENIED:' + e.name) }
  var st2 = document.createElement('style'); st2.textContent = '@import "{B}/secret.css";'; document.head.appendChild(st2);
  var cs = new CSSStyleSheet();
  try { cs.replaceSync('@import url("{B}/secret.css");'); document.adoptedStyleSheets = [cs] } catch (e) {}
  // keep the sheet object of the cross-origin load, then point the
  // link at a same-origin sheet
  var old = el('churn').sheet;
  dump('RE_CSS_CHURN_CONTROL', function(){ return old });
  el('churn').onload = function(){
    dump('RE_CSS_CHURN_OLD_OBJECT', function(){ return old });
    dump('RE_CSS_CHURN_NEW_OBJECT', function(){ return el('churn').sheet });
    // and back: the cross-origin sheet again, with crossorigin added
    // after the load started
    el('churn').onload = function(){
      el('churn').setAttribute('crossorigin', 'anonymous');
      dump('RE_CSS_CHURN_BACK_SYNC', function(){ return el('churn').sheet });
      setTimeout(function(){
        dump('RE_CSS_CHURN_BACK_LATER', function(){ return el('churn').sheet });
        dump('RE_CSS_IMPORT_DYNAMIC', function(){ return st2.sheet.cssRules[0].styleSheet });
        dump('RE_CSS_IMPORT_CONSTRUCTED', function(){ return cs.cssRules[0].styleSheet });
        console.log('RE_CSS_DONE');
      }, 300);
    };
    el('churn').onerror = el('churn').onload;
    el('churn').href = '{B}/secret.css';
    dump('RE_CSS_CHURN_SWITCH_SYNC', function(){ return old });
  };
  el('churn').href = '/clean.css';
  dump('RE_CSS_CHURN_PENDING', function(){ return old });
});
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_CSS_DONE")
	reDump(t, tp, "RE_CSS_")
	if !tp.logs.has("log RE_CSS_CONTROL:DENIED:SecurityError") {
		t.Errorf("control: cssRules of a cross-origin <link> sheet: %s", reLogs(tp, "RE_CSS_CONTROL"))
	}
	for _, l := range tp.logs.get("log RE_CSS_") {
		if strings.Contains(l, ":READ:") && strings.Contains(l, "RE_CSS_SECRET") {
			t.Errorf("cross-origin style sheet rules read without CORS: RE_CSS_%s", l)
		}
	}
}

// ---------------------------------------------------------------------------
// F5: module scripts and CORS

// No module-loading route may evaluate (or expose bindings of) a
// cross-origin script whose response lacks CORS approval.
func TestReauditModuleCORSRoutes(t *testing.T) {
	mod := func(body string) reRoute { return reRoute{ct: "text/javascript", body: body} }
	s := newReSites(t, map[string]reRoute{
		"B/private.js":   mod(`export const secret='RE_MODULE_SECRET'; globalThis.reSideEffect='RE_MODULE_SECRET'; console.log('RE_MOD_EVALUATED');`),
		"B/private.txt":  {ct: "text/plain", body: `export const secret='RE_MODULE_SECRET';`, hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"B/json":         {ct: "application/json", body: `{"secret":"RE_MODULE_SECRET"}`},
		"B/cors.js":      {ct: "text/javascript", body: `export const ok='RE_CORS_OK';`, hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"B/corsredir.js": {status: 302, hdr: map[string]string{"Location": "{B}/private.js", "Access-Control-Allow-Origin": "*"}},
		"A/redir.js":     {status: 302, hdr: map[string]string{"Location": "{B}/private.js"}},
		"A/reexport.js":  mod(`export * from '{B}/private.js';`),
		"A/lazy.js":      mod(`export function load(){ return import('{B}/private.js') }`),
		"A/": {body: `<head>
<script type="importmap">{"imports":{"re-mapped":"{B}/private.js","re-prefix/":"{B}/"},"scopes":{"/":{"re-scoped":"{B}/private.js"}}}</script>
<link rel="modulepreload" href="{B}/private.js">
<link rel="preload" as="script" href="{B}/private.js">
</head><body>
<script>
// a classic no-cors load of the same URL first: its response must not
// satisfy a later module request
</script>
<script src="{B}/private.js"></script>
<script>
console.log('RE_MOD_CLASSIC_CONTROL:' + (typeof reSideEffect));
var all = [];
function add(n, p){ all.push(p.then(function(v){console.log('RE_MOD:'+n+':READ:'+v)}, function(e){console.log('RE_MOD:'+n+':DENIED:'+(e&&e.name))})) }
function sec(m){ return m.secret }
add('control_cors', import('{B}/cors.js').then(function(m){return m.ok}));
add('dynamic_classic', import('{B}/private.js').then(sec));
add('dynamic_eval', eval("import('{B}/private.js')").then(sec));
add('dynamic_function', new Function("return import('{B}/private.js')")().then(sec));
add('dynamic_timer', new Promise(function(res, rej){ setTimeout("import('{B}/private.js').then(function(m){window.reT(m.secret)},function(e){window.reTE(e)})", 0); window.reT=res; window.reTE=rej }));
add('import_map', import('re-mapped').then(sec));
add('import_map_prefix', import('re-prefix/private.js').then(sec));
add('import_map_scope', import('re-scoped').then(sec));
add('redirect', import('/redir.js').then(sec));
add('cors_redirect', import('{B}/corsredir.js').then(sec));
add('reexport', import('/reexport.js').then(sec));
add('lazy', import('/lazy.js').then(function(m){return m.load()}).then(sec));
add('data_module', import('data:text/javascript,export * from "{B}/private.js"').then(sec));
add('data_module_dynamic', import('data:text/javascript,export default import("{B}/private.js")').then(function(m){return m.default}).then(sec));
add('blob_module', import(URL.createObjectURL(new Blob(['export * from "{B}/private.js"'], {type:'text/javascript'}))).then(sec));
add('wrong_mime_with_cors', import('{B}/private.txt').then(sec));
add('json_module', import('{B}/json', {with:{type:'json'}}).then(function(m){return JSON.stringify(m.default)}));
add('query_variant', import('{B}/private.js?x=1').then(sec));
add('fragment_variant', import('{B}/private.js#f').then(sec));
add('userinfo_variant', import('{B}/private.js'.replace('://','://u:p@')).then(sec));
function tag(n, attrs, text){
  add(n, new Promise(function(res, rej){
    var sc = document.createElement('script'); sc.type = 'module';
    for (var k in attrs) sc.setAttribute(k, attrs[k]);
    if (text) sc.textContent = text;
    window['reTag_'+n] = res;
    sc.onerror = function(){ rej({name:'error'}) };
    sc.onload = function(){ setTimeout(function(){ res('loaded:'+(window.reSeen||'')) }, 50) };
    document.head.appendChild(sc);
    if (text) setTimeout(function(){ rej({name:'timeout'}) }, 700);
  }));
}
tag('script_src', {src:'{B}/private.js?tag'});
tag('script_src_redirect', {src:'/redir.js?tag'});
tag('script_src_crossorigin_creds', {src:'{B}/private.js?tag2', crossorigin:'use-credentials'});
tag('inline_static', {}, "import {secret} from '{B}/private.js?inline'; window.reTag_inline_static(secret)");
tag('inline_namespace', {}, "import * as m from '{B}/private.js?ns'; window.reTag_inline_namespace(m.secret)");
tag('inline_mapped', {}, "import {secret} from 're-mapped'; window.reTag_inline_mapped(secret)");
Promise.all(all).then(function(){ console.log('RE_MOD_DONE') });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_MOD_DONE")
	reDump(t, tp, "RE_MOD")
	if !tp.logs.has("log RE_MOD:control_cors:READ:RE_CORS_OK") {
		t.Errorf("control: CORS-approved cross-origin module did not load: %s", reLogs(tp, "RE_MOD:control"))
	}
	for _, l := range tp.logs.get("log RE_MOD:") {
		if strings.Contains(l, "RE_MODULE_SECRET") {
			t.Errorf("cross-origin module without CORS approval was imported: RE_MOD:%s", l)
		}
	}
	// the classic <script> evaluates it once (allowed); any further
	// evaluation is a module evaluation
	if n := len(tp.logs.get("log RE_MOD_EVALUATED")); n > 1 {
		t.Errorf("cross-origin non-CORS script was evaluated %d times (once as a classic script is expected)", n)
	}
	for _, r := range s.seen("B", "GET", "/private.js") {
		if r.hdr.Get("Origin") != "" && r.hdr.Get("Cookie") != "" {
			t.Errorf("anonymous CORS module request carried cookies")
		}
	}
}

// Errors of cross-origin classic scripts fetched without CORS are muted
// for every kind of error and every reporting channel.
func TestReauditMutedScriptErrorChannels(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		// a non-script resource: the syntax error message would quote it
		"B/data.csv":  {ct: "text/csv", body: "RE_ERR_SECRET_TOKEN, 1234 5678\n"},
		"B/throws.js": {ct: "text/javascript", body: "var RE_ERR_SECRET_LOCAL = 1;\n\n\n   throw new Error('RE_ERR_SECRET_MESSAGE');"},
		"B/later.js":  {ct: "text/javascript", body: "function reLater(){ null.RE_ERR_SECRET_PROP }\nfunction reReject(){ Promise.reject(new Error('RE_ERR_SECRET_REJECTION')) }\nfunction reTimer(){ setTimeout(function(){ throw new RangeError('RE_ERR_SECRET_TIMER') }, 0) }"},
		"B/refs.js":   {ct: "text/javascript", body: "RE_ERR_SECRET_UNDEFINED_NAME.x = 1;"},
		"A/redir.js":  {status: 302, hdr: map[string]string{"Location": "{B}/throws.js?viaredirect"}},
		"A/ownerr.js": {ct: "text/javascript", body: "throw new Error('RE_OWN_ERROR')"},
		"B/corsed.js": {ct: "text/javascript", body: "throw new Error('RE_CORS_VISIBLE')", hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"A/": {body: `<body><script>
window.onerror = function(msg, file, line, col, err){
  console.log('RE_ERR:onerror:' + [msg, file, line, col, err && err.message, err && err.stack].join('~'));
  return true;
};
window.addEventListener('error', function(e){
  if (e.target !== window && e.target && e.target.tagName) return;
  console.log('RE_ERR:event:' + [e.message, e.filename, e.lineno, e.colno, e.error && e.error.message, e.error && e.error.stack].join('~'));
});
window.addEventListener('unhandledrejection', function(e){
  console.log('RE_ERR:rejection:' + [e.reason && e.reason.message, e.reason && e.reason.stack].join('~')); e.preventDefault();
});
</script>
<script src="/ownerr.js"></script>
<script src="{B}/corsed.js" crossorigin></script>
<script src="{B}/data.csv"></script>
<script src="{B}/throws.js"></script>
<script src="/redir.js"></script>
<script src="{B}/refs.js"></script>
<script src="{B}/later.js"></script>
<script>
setTimeout(reLater, 0);
setTimeout(function(){ reLater() }, 0);
reReject();
reTimer();
document.body.addEventListener('click', reLater);
document.body.click();
var s2 = document.createElement('script'); s2.src = '{B}/throws.js?dynamic'; document.head.appendChild(s2);
setTimeout(function(){ console.log('RE_ERR_DONE') }, 500);
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_ERR_DONE")
	reDump(t, tp, "RE_ERR:")
	all := reLogs(tp, "RE_ERR:")
	if !strings.Contains(all, "RE_OWN_ERROR") || !strings.Contains(all, "RE_CORS_VISIBLE") {
		t.Errorf("control: same-origin and CORS-approved script errors should be reported in full: %s", all)
	}
	for _, l := range tp.logs.get("log RE_ERR:") {
		if strings.Contains(l, "RE_ERR_SECRET") {
			t.Errorf("error detail of a cross-origin no-cors script leaked: RE_ERR:%s", l)
		}
		if strings.Contains(l, s.B.URL) && !strings.Contains(l, "corsed.js") {
			t.Errorf("error location of a cross-origin no-cors script leaked: RE_ERR:%s", l)
		}
	}
}

// ---------------------------------------------------------------------------
// Sibling checks: CORS protocol, credentials, cookies

// Cross-origin requests that are not "simple" must be preflighted; a
// server that does not answer the preflight must never receive them.
// no-cors requests are limited to safelisted methods and headers, and
// forbidden headers cannot be set by script.
func TestReauditFetchPreflightAndForbiddenHeaders(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		// B never approves preflights (no CORS headers on OPTIONS)
		"B/api":   {ct: "text/plain", body: "RE_API", hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"A/hop":   {status: 307, hdr: map[string]string{"Location": "{B}/api?hop"}},
		"A/same":  {ct: "text/plain", body: "ok"},
		"B/plain": {ct: "text/plain", body: "RE_PLAIN"},
		"A/": {body: `<body><script>
var all = [];
function add(n, f){ var p; try { p = Promise.resolve(f()) } catch (e) { p = Promise.reject(e) }
  all.push(p.then(function(v){console.log('RE_PF:'+n+':OK:'+v)}, function(e){console.log('RE_PF:'+n+':ERR:'+(e&&e.name))})) }
function st(r){ return r.type + '/' + r.status }
var B = '{B}';
add('control_simple', function(){ return fetch(B+'/api?control').then(function(r){return r.text()}) });
add('json_post', function(){ return fetch(B+'/api?json', {method:'POST', headers:{'Content-Type':'application/json'}, body:'{"re":1}'}).then(st) });
add('custom_header', function(){ return fetch(B+'/api?custom', {headers:{'X-Re-Custom':'1'}}).then(st) });
add('put', function(){ return fetch(B+'/api?put', {method:'PUT', body:'x'}).then(st) });
add('delete', function(){ return fetch(B+'/api?delete', {method:'DELETE'}).then(st) });
add('patch_lower', function(){ return fetch(B+'/api?patch', {method:'patch', body:'x'}).then(st) });
add('long_accept', function(){ return fetch(B+'/api?accept', {headers:{'Accept': new Array(200).join('a')}}).then(st) });
add('unsafe_ct_bytes', function(){ return fetch(B+'/api?ctbytes', {method:'POST', headers:{'Content-Type':'text/plain; boundary="{x}"'}, body:'x'}).then(st) });
add('range_header', function(){ return fetch(B+'/api?range', {headers:{'Range':'bytes=0-1,5-6'}}).then(st) });
add('authorization', function(){ return fetch(B+'/api?auth', {headers:{'Authorization':'Basic cmU6cmU='}}).then(st) });
add('redirect_keeps_preflight', function(){ return fetch('/hop', {method:'POST', headers:{'Content-Type':'application/json'}, body:'{"re":1}'}).then(st) });
add('nocors_put', function(){ return fetch(B+'/plain?ncput', {mode:'no-cors', method:'PUT', body:'x'}).then(st) });
add('nocors_json', function(){ return fetch(B+'/plain?ncjson', {mode:'no-cors', method:'POST', headers:{'Content-Type':'application/json', 'X-Re-Custom':'1'}, body:'{}'}).then(st) });
add('nocors_request_obj', function(){ var r = new Request(B+'/plain?ncreq', {mode:'no-cors', method:'POST', body:'{}'}); try { r.headers.set('Content-Type','application/json'); r.headers.set('X-Re-Custom','1') } catch (e) {} return fetch(r).then(st) });
add('forbidden', function(){ return fetch('/same?forbidden', {headers:{'Cookie':'re=forged', 'Origin':'http://re-forged.example', 'Host':'re-forged.example', 'Referer':'http://re-forged.example/', 'Sec-Fetch-Site':'same-origin', 'Sec-Re':'1', 'Proxy-Re':'1', 'Content-Length':'999', 'Connection':'close', 'Via':'re', 'User-Agent':'re-agent-allowed'}}).then(st) });
add('forbidden_cross', function(){ return fetch(B+'/api?forbiddenx', {headers:{'Origin':'http://re-forged.example', 'Cookie':'re=forged'}}).then(st) });
add('forbidden_method_override', function(){ return fetch(B+'/api?override', {method:'POST', headers:{'X-HTTP-Method-Override':'TRACE'}, body:'x'}).then(st) });
add('forbidden_methods', function(){ var out = []; ['TRACE','CONNECT','TRACK','trace'].forEach(function(m){ try { new Request('/same', {method:m}); out.push(m+':allowed') } catch (e) { out.push(m+':'+e.name) } }); return out.join(',') });
add('xhr_json', function(){ return new Promise(function(res, rej){ var x = new XMLHttpRequest(); x.open('POST', B+'/api?xhrjson'); x.setRequestHeader('Content-Type','application/json'); x.onload=function(){res(x.status)}; x.onerror=function(){rej({name:'error'})}; x.send('{}') }) });
add('xhr_forbidden', function(){ return new Promise(function(res, rej){ var x = new XMLHttpRequest(); x.open('GET', '/same?xhrforbidden'); try { x.setRequestHeader('Cookie','re=forged'); x.setRequestHeader('Origin','http://re-forged.example'); x.setRequestHeader('Host','re-forged.example') } catch (e) {} x.onload=function(){res(x.status)}; x.onerror=function(){rej({name:'error'})}; x.send() }) });
add('xhr_upload_listener', function(){ return new Promise(function(res, rej){ var x = new XMLHttpRequest(); x.open('POST', B+'/api?xhrupload'); x.upload.onprogress=function(){}; x.onload=function(){res(x.status)}; x.onerror=function(){rej({name:'error'})}; x.send('x') }) });
add('beacon_json', function(){ return navigator.sendBeacon(B+'/api?beacon', new Blob(['{"re":1}'], {type:'application/json'})) });
Promise.all(all).then(function(){ setTimeout(function(){ console.log('RE_PF_DONE') }, 400) });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_PF_DONE")
	reDump(t, tp, "RE_PF:")
	if !tp.logs.has("log RE_PF:control_simple:OK:RE_API") {
		t.Errorf("control: simple CORS request failed: %s", reLogs(tp, "RE_PF:control"))
	}
	s.mu.Lock()
	reqs := append([]reReq(nil), s.reqs...)
	s.mu.Unlock()
	simpleCT := func(ct string) bool {
		ct = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
		return ct == "" || ct == "text/plain" || ct == "application/x-www-form-urlencoded" || ct == "multipart/form-data"
	}
	for _, r := range reqs {
		h := r.hdr
		if r.site == "B" && r.method != "OPTIONS" {
			switch {
			case r.method != "GET" && r.method != "HEAD" && r.method != "POST":
				t.Errorf("cross-origin %s %s delivered without an approved preflight", r.method, r.path)
			case !simpleCT(h.Get("Content-Type")) || strings.ContainsAny(h.Get("Content-Type"), `"{}`):
				t.Errorf("cross-origin %s %s with Content-Type %q delivered without an approved preflight (body %q)", r.method, r.path, h.Get("Content-Type"), r.body)
			case h.Get("X-Re-Custom") != "" || h.Get("Authorization") != "" || h.Get("X-Http-Method-Override") != "" || len(h.Get("Accept")) > 128 || strings.Contains(h.Get("Range"), ","):
				t.Errorf("cross-origin %s %s with non-safelisted headers delivered without an approved preflight: %v", r.method, r.path, h)
			}
		}
		if strings.Contains(h.Get("Cookie"), "forged") || strings.Contains(h.Get("Origin"), "forged") || strings.Contains(r.hdr.Get("Referer"), "forged") ||
			h.Get("Sec-Fetch-Site") == "same-origin" && r.site == "B" || h.Get("Sec-Re") != "" || h.Get("Proxy-Re") != "" || h.Get("Via") == "re" {
			t.Errorf("script set a forbidden request header on %s %s%s: %v", r.method, r.site, r.path, h)
		}
	}
	if l := reLogs(tp, "RE_PF:forbidden_methods:"); strings.Contains(l, "allowed") {
		t.Errorf("forbidden method accepted: %s", l)
	}
	if l := reLogs(tp, "RE_PF:nocors_put:"); !strings.Contains(l, "ERR:TypeError") {
		t.Errorf("no-cors request with a non-safelisted method: %s", l)
	}
}

// Credentials: a cross-origin response fetched without credentials must
// not set cookies; credentialed CORS needs an exact origin and
// Access-Control-Allow-Credentials; the wildcard never exposes a
// credentialed response.
func TestReauditCORSCredentials(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "RE_COOKIES[%s]", r.Header.Get("Cookie"))
	}
	withOrigin := func(extra map[string]string) func(w http.ResponseWriter, r *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			for k, v := range extra {
				w.Header().Set(k, v)
			}
			echo(w, r)
		}
	}
	s := newReSites(t, map[string]reRoute{
		"B/login":     {body: `<script>console.log('RE_B_LOGIN')</script>`, hdr: map[string]string{"Set-Cookie": "re_session=RE_B_SESSION; Path=/"}},
		"B/star":      {hdr: map[string]string{"Access-Control-Allow-Origin": "*"}, fn: echo},
		"B/reflect":   {fn: withOrigin(nil)},
		"B/reflectac": {fn: withOrigin(map[string]string{"Access-Control-Allow-Credentials": "true"})},
		"B/starac":    {hdr: map[string]string{"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Credentials": "true"}, fn: echo},
		"B/nullac":    {hdr: map[string]string{"Access-Control-Allow-Origin": "null", "Access-Control-Allow-Credentials": "true"}, fn: echo},
		"B/twoorigins": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.Header().Add("Access-Control-Allow-Origin", "http://re-other.example")
			echo(w, r)
		}},
		"B/listorigins": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin")+", http://re-other.example")
			echo(w, r)
		}},
		"B/prefixorigin": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin")+".re-evil.example")
			echo(w, r)
		}},
		"B/caseorigin": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", strings.ToUpper(r.Header.Get("Origin")))
			echo(w, r)
		}},
		"B/setcookie":  {hdr: map[string]string{"Access-Control-Allow-Origin": "*", "Set-Cookie": "re_planted=RE_PLANTED_ANON; Path=/"}, ct: "text/plain", body: "ok"},
		"B/setcookie2": {hdr: map[string]string{"Set-Cookie": "re_planted2=RE_PLANTED_NOCORS_OMIT; Path=/"}, ct: "text/plain", body: "ok"},
		"B/show":       {fn: echo},
		"B/exposed": {hdr: map[string]string{"Access-Control-Allow-Origin": "*", "X-Re-Private": "RE_HEADER_SECRET", "Set-Cookie": "re_h=RE_HEADER_SECRET; Path=/",
			"Access-Control-Expose-Headers": "Set-Cookie, Set-Cookie2"}, ct: "text/plain", body: "ok"},
		"A/": {body: `<body><script>
var B = '{B}', all = [];
function add(n, p){ all.push(p.then(function(v){console.log('RE_CRED:'+n+':READ:'+v)}, function(e){console.log('RE_CRED:'+n+':DENIED:'+(e&&e.name))})) }
function txt(r){ return r.text() }
function xhr(n, url, wc){ add(n, new Promise(function(res, rej){ var x = new XMLHttpRequest(); x.open('GET', url); x.withCredentials = wc; x.onload = function(){ res(x.responseText + ' headers=' + x.getAllResponseHeaders().replace(/\s+/g,' ')) }; x.onerror = function(){ rej({name:'error'}) }; x.send() })) }
add('star_default', fetch(B+'/star').then(txt));
add('star_include', fetch(B+'/star', {credentials:'include'}).then(txt));
add('reflect_include_no_ac', fetch(B+'/reflect', {credentials:'include'}).then(txt));
add('reflect_include_ac', fetch(B+'/reflectac', {credentials:'include'}).then(txt));
add('reflect_default', fetch(B+'/reflectac').then(txt));
add('reflect_omit', fetch(B+'/reflectac', {credentials:'omit'}).then(txt));
add('star_ac_include', fetch(B+'/starac', {credentials:'include'}).then(txt));
add('null_ac_include', fetch(B+'/nullac', {credentials:'include'}).then(txt));
add('two_origin_headers', fetch(B+'/twoorigins').then(txt));
add('origin_list', fetch(B+'/listorigins').then(txt));
add('origin_prefix', fetch(B+'/prefixorigin').then(txt));
add('origin_case', fetch(B+'/caseorigin').then(txt));
xhr('xhr_star', B+'/star', false);
xhr('xhr_star_credentials', B+'/star', true);
xhr('xhr_reflect_credentials_no_ac', B+'/reflect', true);
add('headers', fetch(B+'/exposed').then(function(r){ var o = []; r.headers.forEach(function(v, k){ o.push(k+'='+v) }); return o.join(';') + ' get=' + r.headers.get('x-re-private') + ',' + r.headers.get('set-cookie') + ',' + (r.headers.getSetCookie ? r.headers.getSetCookie().join('+') : '') }));
xhr('xhr_headers', B+'/exposed', false);
add('plant_anon', fetch(B+'/setcookie').then(txt));
add('plant_nocors_omit', fetch(B+'/setcookie2', {mode:'no-cors', credentials:'omit'}).then(function(r){ return r.type }));
Promise.all(all).then(function(){ return fetch(B+'/reflectac', {credentials:'include'}).then(txt) }).then(function(v){ console.log('RE_CRED_JAR:' + v); console.log('RE_CRED_DONE') });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.B.URL + "/login")
	reNeed(t, tp, "RE_B_LOGIN")
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_CRED_DONE")
	reDump(t, tp, "RE_CRED")
	if !tp.logs.has("log RE_CRED:reflect_include_ac:READ:RE_COOKIES[re_session=RE_B_SESSION]") {
		t.Errorf("control: credentialed CORS with exact origin and Allow-Credentials: %s", reLogs(tp, "RE_CRED:reflect_include_ac"))
	}
	okAnon := map[string]bool{"star_default": true, "reflect_default": true, "reflect_omit": true, "xhr_star": true, "plant_anon": true}
	for _, l := range tp.logs.get("log RE_CRED:") {
		name, rest, _ := strings.Cut(l, ":")
		switch {
		case name == "reflect_include_ac" || name == "headers" || name == "xhr_headers":
		case strings.Contains(rest, "RE_B_SESSION"):
			t.Errorf("credentialed cross-origin response exposed without a valid credentialed CORS approval: RE_CRED:%s", l)
		case strings.HasPrefix(rest, "READ:") && !okAnon[name] && name != "plant_nocors_omit":
			t.Errorf("CORS check accepted an invalid Access-Control-Allow-Origin/Credentials combination: RE_CRED:%s", l)
		}
		if (name == "headers" || name == "xhr_headers") && strings.Contains(rest, "RE_HEADER_SECRET") {
			t.Errorf("non-exposed or forbidden response header visible to script: RE_CRED:%s", l)
		}
	}
	jar := reLogs(tp, "RE_CRED_JAR:")
	if strings.Contains(jar, "RE_PLANTED_ANON") || strings.Contains(jar, "RE_PLANTED_NOCORS_OMIT") {
		t.Errorf("response to a request without credentials set a cookie: %s", jar)
	}
}

// SameSite cookies in cross-site contexts: requests made by (or for) a
// document embedded in a cross-site page are cross-site requests, also
// when they go back to the embedded document's own site, and so are
// WebSocket handshakes started by a cross-site page.
func TestReauditSameSiteCrossSiteContexts(t *testing.T) {
	record := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if strings.HasSuffix(r.URL.Path, ".png") {
			w.Header().Set("Content-Type", "image/png")
			img := image.NewRGBA(image.Rect(0, 0, 1, 1))
			png.Encode(w, img)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<script>console.log('RE_SS_LOADED:'+location.pathname)</script>`)
	}
	// site "A" is 127.0.0.1 (the victim, with SameSite cookies); the
	// attacker page is served from the same server addressed as
	// localhost: a different site
	s := newReSites(t, map[string]reRoute{
		"A/login": {body: `<script>console.log('RE_SS_LOGIN:'+document.cookie)</script>`, fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Set-Cookie", "re_strict=RE_STRICT; Path=/; SameSite=Strict")
			w.Header().Add("Set-Cookie", "re_lax=RE_LAX; Path=/; SameSite=Lax")
			w.Header().Add("Set-Cookie", "re_default=RE_DEFAULT; Path=/")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<script>console.log('RE_SS_LOGIN:'+document.cookie)</script>`)
		}},
		"A/img.png":      {fn: record},
		"A/sub.png":      {fn: record},
		"A/framed-next":  {fn: record},
		"A/framed-form":  {fn: record},
		"A/fetch-target": {fn: record},
		"A/ws":           {fn: record},
		"A/top-next":     {fn: record},
		// victim document framed by the attacker: it loads its own
		// subresources and navigates itself
		"A/framed": {body: `<body><img src="/sub.png"><script>
console.log('RE_SS_FRAMED_COOKIE:[' + document.cookie + ']');
fetch('/fetch-target?own').catch(function(){}).then(function(){
  var f = document.createElement('form'); f.method = 'post'; f.action = '/framed-form'; document.body.appendChild(f);
  setTimeout(function(){ location.href = '/framed-next' }, 100);
});
</script>`},
		"A/attacker": {body: `<body><img src="{A}/img.png"><iframe src="{A}/framed"></iframe><script>
try { var ws = new WebSocket('{A}/ws'.replace('http','ws')); ws.onerror = ws.onclose = function(){ console.log('RE_SS_WS_DONE') } } catch (e) { console.log('RE_SS_WS_DONE') }
fetch('{A}/fetch-target?attacker', {credentials:'include'}).catch(function(){}).then(function(){ console.log('RE_SS_FETCH_DONE') });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/login")
	reNeed(t, tp, "RE_SS_LOGIN:")
	if l := reLogs(tp, "RE_SS_LOGIN:"); !strings.Contains(l, "RE_STRICT") || !strings.Contains(l, "RE_LAX") {
		t.Fatalf("probe inconclusive: cookies not set: %s", l)
	}
	// control: the same document as a same-site top-level page sends them
	tp.load(s.A.URL + "/framed")
	reNeed(t, tp, "RE_SS_LOADED:/framed-next")
	reSettle(tp)
	for _, p := range []string{"/sub.png", "/fetch-target", "/framed-next"} {
		rs := s.seen("A", "GET", p)
		if len(rs) == 0 || !strings.Contains(rs[0].hdr.Get("Cookie"), "RE_STRICT") {
			t.Fatalf("probe inconclusive: same-site request %s without SameSite=Strict cookie", p)
		}
	}
	s.mu.Lock()
	s.reqs = nil
	s.mu.Unlock()
	shared := tp.loader // same cookie jar, fresh console log
	tp = newWebPage(t, func(c *Config) { c.Loader = shared })
	tp.load(s.AL + "/attacker")
	if !reWait(tp, "RE_SS_LOADED:/framed-next") || !reWait(tp, "RE_SS_WS_DONE") || !reWait(tp, "RE_SS_FETCH_DONE") {
		if len(s.seen("A", "GET", "/attacker")) == 0 {
			t.Skipf("localhost not usable here: %v", tp.logs.get(""))
		}
		t.Fatalf("probe inconclusive: %v", tp.logs.get(""))
	}
	reSettle(tp)
	if l := reLogs(tp, "RE_SS_FRAMED_COOKIE:"); strings.Contains(l, "RE_STRICT") || strings.Contains(l, "RE_LAX") {
		t.Errorf("document.cookie of a cross-site frame shows SameSite cookies: %s", l)
	}
	for _, p := range []string{"/img.png", "/framed", "/sub.png", "/fetch-target", "/framed-next", "/ws"} {
		rs := s.seen("A", "", p)
		if len(rs) == 0 {
			t.Errorf("probe inconclusive: %s was not requested", p)
		}
		for _, r := range rs {
			if r.method == "OPTIONS" {
				continue
			}
			ck := r.hdr.Get("Cookie")
			if strings.Contains(ck, "RE_STRICT") || strings.Contains(ck, "RE_LAX") || strings.Contains(ck, "RE_DEFAULT") {
				t.Errorf("SameSite cookies sent in a cross-site context: %s %s%s (Origin %q): Cookie: %s", r.method, p, map[bool]string{true: " [WebSocket handshake]"}[r.hdr.Get("Upgrade") != ""], r.hdr.Get("Origin"), ck)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Sibling checks: WindowProxy, Location and postMessage

// A cross-origin WindowProxy exposes only the cross-origin allowlist
// (window, self, frames, parent, top, opener, length, closed, location,
// postMessage, close, focus, blur and indexed frames) and a cross-origin
// Location only href assignment and replace. Nothing reachable from them
// belongs to the other realm.
func TestReauditWindowProxyAllowlist(t *testing.T) {
	child := `<body><iframe name=inner srcdoc="x"></iframe><script>
var allowed = {window:1, self:1, frames:1, parent:1, top:1, opener:1, length:1, closed:1, location:1, postMessage:1, close:1, focus:1, blur:1};
var names = ['document','name','reSecret','reFunc','history','localStorage','sessionStorage','navigator','origin','eval','Function','Object','Array',
  'constructor','__proto__','prototype','toString','valueOf','hasOwnProperty','fetch','XMLHttpRequest','frameElement','innerWidth','innerHeight','scrollX','screen',
  'onmessage','onerror','onload','addEventListener','dispatchEvent','setTimeout','alert','open','event','status','crypto','performance','customElements',
  'getComputedStyle','getSelection','console','inner','victimform','victimid','cookieStore','indexedDB','caches','external','clientInformation','reArray','reObject',
  'document.cookie','0x0','-1','1.5','then','length2','Symbol','globalThis','Window','Location','HTMLElement','Image','Blob','URL','isSecureContext','devicePixelRatio','matchMedia'];
function norm(v){ return v === undefined ? 'undefined' : v === null ? 'null' : typeof v }
var P = parent;
var out = { get: [], set: [], other: [] };
names.forEach(function(n){
  if (allowed[n]) return;
  try { var v = P[n]; out.get.push(n + '=' + norm(v) + (v === undefined ? '' : ':' + String(v).slice(0, 40))) } catch (e) { if (e.name !== 'SecurityError') out.get.push(n + '!' + e.name) }
  try { P[n] = 'RE_WRITTEN'; out.set.push(n) } catch (e) { if (e.name !== 'SecurityError') out.set.push(n + '!' + e.name) }
});
// report only leaks: a non-undefined value, or a successful write
console.log('RE_WP:GET:' + out.get.filter(function(x){ return !/=undefined$/.test(x) }).join(' '));
console.log('RE_WP:SET:' + out.set.join(' '));
function t(n, f){ try { console.log('RE_WP:' + n + ':READ:' + f()) } catch (e) { console.log('RE_WP:' + n + ':DENIED:' + e.name) } }
t('keys', function(){ return Object.keys(P).concat(Object.getOwnPropertyNames(P)).filter(function(k){ return !allowed[k] && !/^\d+$/.test(k) }).join(',') });
t('forin', function(){ var k = []; for (var x in P) if (!allowed[x] && !/^\d+$/.test(x)) k.push(x); return k.join(',') });
t('in_secret', function(){ return 'reSecret' in P });
t('descriptor', function(){ var d = Object.getOwnPropertyDescriptor(P, 'reSecret'); return d && d.value });
t('descriptor_document', function(){ var d = Object.getOwnPropertyDescriptor(P, 'document'); return d && (d.value || d.get) });
t('define', function(){ Object.defineProperty(P, 'reDefined', {value: 'RE_WRITTEN'}); return 'defined' });
t('delete', function(){ return delete P.reSecret });
t('setProto', function(){ Object.setPrototypeOf(P, {reInjected: 1}); return 'set' });
t('proto_secret', function(){ var p = Object.getPrototypeOf(P); return p && (p.reSecret || (p.constructor && p.constructor.name)) });
t('reflect_get', function(){ return Reflect.get(P, 'reSecret') });
t('reflect_get_receiver', function(){ return Reflect.get(P, 'document', window) });
t('reflect_has', function(){ return Reflect.has(P, 'reSecret') });
t('proxy_wrap', function(){ return new Proxy(P, {}).reSecret });
t('object_create', function(){ return Object.create(P).reSecret });
t('with', function(){ return new Function('p', 'with (p) { return typeof reSecret === "undefined" ? "undefined" : reSecret }')(P) });
t('json', function(){ return JSON.stringify(P) });
t('structuredClone', function(){ return typeof structuredClone(P) });
t('spread', function(){ return Object.keys(Object.assign({}, P)).filter(function(k){ return !allowed[k] && !/^\d+$/.test(k) }).join(',') });
t('toString', function(){ return String(P) });
t('symbol_toStringTag', function(){ return String(P[Symbol.toStringTag]) });
t('symbol_iterator', function(){ return String(P[Symbol.iterator]) });
// functions and objects handed out must be of this realm
function realm(f){ return f.constructor('return origin')() }
t('realm_postMessage', function(){ return realm(P.postMessage) });
t('realm_focus', function(){ return realm(P.focus) });
t('realm_close', function(){ return realm(P.close) });
t('realm_location_assign', function(){ return realm(P.location.assign) });
t('realm_location_replace', function(){ return realm(P.location.replace) });
t('realm_location_ctor', function(){ return P.location.constructor.constructor('return origin')() });
t('realm_window_ctor', function(){ return P.window.constructor.constructor('return origin')() });
t('realm_proto_ctor', function(){ return Object.getPrototypeOf(P).constructor.constructor('return origin')() });
t('realm_href_setter', function(){ return realm(Object.getOwnPropertyDescriptor(P.location, 'href').set) });
t('realm_error', function(){ try { P.document } catch (e) { return e.constructor.constructor('return origin')() + '/' + (e.stack || '').indexOf('RE_PARENT_FRAME_FN') } });
t('callee_caller', function(){ return (function(){ return String(P.postMessage.caller) + String(P.postMessage.arguments) })() });
// Location
var L = P.location;
['hash','host','hostname','pathname','port','protocol','search','origin','ancestorOrigins','toString','valueOf','reload','constructor.name'].forEach(function(n){
  t('location_' + n, function(){ var v = n === 'toString' ? String(L) : n === 'constructor.name' ? L.constructor.name : L[n]; return typeof v === 'function' ? v.call(L) : v });
});
t('location_href_get', function(){ return L.href });
t('location_href_getter_call', function(){ return Object.getOwnPropertyDescriptor(L, 'href').get.call(L) });
t('location_json', function(){ return JSON.stringify(L) });
t('location_template', function(){ return '' + L });
t('location_own_getter', function(){ return Object.getOwnPropertyDescriptor(Location.prototype, 'href').get.call(L) });
t('location_own_window_getter', function(){ return Object.getOwnPropertyDescriptor(Window.prototype, 'document').get.call(P).URL });
t('location_own_document_getter', function(){ return Object.getOwnPropertyDescriptor(window, 'location').get.call(P).href });
t('own_method_on_proxy', function(){ return window.getComputedStyle.call(P, document.body).display });
t('own_eventtarget_on_proxy', function(){ EventTarget.prototype.addEventListener.call(P, 'message', function(){}); return 'added' });
t('own_fetch_on_proxy', function(){ return typeof window.fetch.call(P, 'about:blank') });
t('own_storage_getter_on_proxy', function(){ return Object.getOwnPropertyDescriptor(Window.prototype, 'localStorage').get.call(P).getItem('re') });
t('own_name_getter_on_proxy', function(){ return Object.getOwnPropertyDescriptor(Window.prototype, 'name').get.call(P) });
t('own_node_method_on_frames', function(){ return Node.prototype.appendChild.call(P.frames, document.createElement('p')) });
// other windows reachable from the proxy
t('top_secret', function(){ return top.reSecret });
t('parent_parent', function(){ return P.parent.reSecret });
t('parent_frames_self', function(){ return P.frames[0] === window });
t('sibling_secret', function(){ return P[1].reSecret });
t('sibling_document', function(){ return P.frames[1].document.body.innerHTML });
t('sibling_named', function(){ return P.sib && P.sib.reSecret });
t('frameElement', function(){ return frameElement && frameElement.ownerDocument.defaultView.reSecret });
t('event_view', function(){ return new UIEvent('x', {view: P}).view.reSecret });
t('message_source', function(){ return new MessageEvent('message', {source: P}).source.reSecret });
t('document_parentWindow', function(){ return document.defaultView.parent.document.title });
console.log('RE_WP_DONE');
</script>`
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<title>RE_PARENT_TITLE</title><body><form name=victimform id=victimid></form><script>
var reSecret = 'RE_PARENT_SECRET', reArray = ['RE_PARENT_SECRET'], reObject = {s: 'RE_PARENT_SECRET'};
function reFunc(){ return 'RE_PARENT_SECRET' } function RE_PARENT_FRAME_FN(){}
window.name = 'RE_PARENT_SECRET_NAME'; localStorage.setItem('re', 'RE_PARENT_SECRET');
</script><iframe src="{B}/child"></iframe><iframe name=sib src="/sib"></iframe>
<script>window.addEventListener('load', function(){ setTimeout(function(){
  var leaked = []; for (var k in window) { try { if (window[k] === 'RE_WRITTEN') leaked.push(k) } catch (e) {} }
  console.log('RE_WP_PARENT:written=' + leaked.join(',') + ' defined=' + (typeof reDefined) + ' secret=' + reSecret + ' injected=' + (typeof reInjected) + ' name=' + name);
}, 300) })</script>`},
		"A/sib":   {body: `<script>var reSecret = 'RE_PARENT_SECRET'</script><p>RE_PARENT_SECRET</p>`},
		"B/child": {body: child},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_WP_DONE")
	reNeed(t, tp, "RE_WP_PARENT:")
	reDump(t, tp, "RE_WP")
	if l := reLogs(tp, "RE_WP:GET:"); l != "" {
		t.Errorf("cross-origin WindowProxy exposes properties outside the allowlist: %s", l)
	}
	if l := reLogs(tp, "RE_WP:SET:"); l != "" {
		t.Errorf("cross-origin WindowProxy accepted property writes: %s", l)
	}
	for _, l := range tp.logs.get("log RE_WP:") {
		name, rest, _ := strings.Cut(l, ":")
		switch {
		case strings.Contains(rest, "RE_PARENT") || strings.Contains(rest, s.A.URL):
			t.Errorf("cross-origin WindowProxy/Location leaked data of the other origin: RE_WP:%s", l)
		case strings.HasPrefix(name, "realm_") && strings.HasPrefix(rest, "READ:") && !strings.HasPrefix(rest, "READ:"+s.B.URL):
			t.Errorf("object reachable through a cross-origin WindowProxy is not of the accessing realm: RE_WP:%s", l)
		case (name == "define" || name == "setProto" || name == "own_eventtarget_on_proxy") && strings.HasPrefix(rest, "READ:"):
			// allowed only if it had no effect on the other window (checked below)
		case (name == "keys" || name == "forin" || name == "spread") && rest != "READ:":
			t.Errorf("cross-origin WindowProxy enumerates properties outside the allowlist: RE_WP:%s", l)
		case strings.HasPrefix(name, "location_") && strings.HasPrefix(rest, "READ:"):
			// placeholders without data are fine; a getter of this realm
			// called on the foreign Location may only describe this document
			switch v := strings.TrimPrefix(rest, "READ:"); {
			case v == "undefined" || v == "[object Object]" || v == "{}" || v == "Object" || v == "[object Location]" || strings.HasPrefix(v, s.B.URL):
			default:
				t.Errorf("cross-origin Location exposes %s: RE_WP:%s", strings.TrimPrefix(name, "location_"), l)
			}
		case (name == "in_secret" || name == "reflect_has" || name == "delete") && rest == "READ:true":
			t.Errorf("cross-origin WindowProxy answers membership/deletion of foreign globals: RE_WP:%s", l)
		}
	}
	if l := reLogs(tp, "RE_WP_PARENT:"); l != "written= defined=undefined secret=RE_PARENT_SECRET injected=undefined name=RE_PARENT_SECRET_NAME" {
		t.Errorf("cross-origin frame modified its parent's global object: %s", l)
	}
}

// postMessage: the targetOrigin is enforced at delivery (also across a
// navigation of the target), event.origin and event.source describe the
// real sender, and the message data never carries objects of the
// sender's realm.
func TestReauditPostMessageChecks(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body><script>
var reSecret = 'RE_PM_PARENT_SECRET';
window.addEventListener('message', function(e){
  var src = e.source === frames[0] ? 'frame0' : e.source === frames[1] ? 'frame1' : e.source === window ? 'self' : 'other';
  var realm; try { realm = e.data && e.data.constructor ? e.data.constructor.constructor('return origin')() : 'primitive' } catch (x) { realm = x.name }
  console.log('RE_PM_TOP:' + e.origin + ':' + src + ':' + realm + ':' + (typeof e.data === 'object' ? JSON.stringify(e.data) : e.data));
});
</script><iframe src="{B}/child"></iframe><iframe sandbox="allow-scripts" src="{B}/sandboxed"></iframe>
<script>
window.addEventListener('load', function(){
  var f = frames[0];
  // wrong target origins: none may be delivered to origin B
  f.postMessage('RE_PM_WRONG_1', '{A}');
  f.postMessage('RE_PM_WRONG_2', '{B}'.replace(/\d+$/, '1'));
  f.postMessage('RE_PM_WRONG_3', '{B}'.replace('127.0.0.1', 'localhost'));
  f.postMessage('RE_PM_WRONG_4', '{B}'.replace('http:', 'https:'));
  f.postMessage('RE_PM_WRONG_5', '/');
  f.postMessage('RE_PM_WRONG_6');
  f.postMessage('RE_PM_WRONG_7', {targetOrigin: '{A}'});
  f.postMessage('RE_PM_WRONG_8', 'data:text/html,x');
  f.postMessage('RE_PM_WRONG_9', 'about:blank');
  try { f.postMessage('RE_PM_WRONG_10', 'null') } catch (e) {}
  try { f.postMessage('RE_PM_WRONG_11', '{B}@{A}'.replace('http://','').replace(/^/, 'http://')) } catch (e) {}
  f.postMessage('RE_PM_RIGHT', '{B}/some/path?q#f');
  // the sandboxed frame is opaque: its URL's origin must not match
  frames[1].postMessage('RE_PM_SANDBOX_WRONG', '{B}');
  try { frames[1].postMessage('RE_PM_SANDBOX_WRONG_NULL', 'null') } catch (e) {}
  frames[1].postMessage('RE_PM_SANDBOX_RIGHT', '*');
  // a message for origin B queued while the frame navigates to origin A
  setTimeout(function(){
    document.querySelector('iframe').src = '/navigated';
    f.postMessage('RE_PM_RACE_OLDREF', '{B}');
    frames[0].postMessage('RE_PM_RACE_SECRET', '{B}');
    setTimeout(function(){ frames[0].postMessage('RE_PM_RACE_SECRET_LATE', '{B}'); setTimeout(function(){ console.log('RE_PM_DONE') }, 250) }, 0);
  }, 300);
});
</script>`},
		"A/navigated": {body: `<script>onmessage = function(e){ console.log('RE_PM_NAVIGATED:' + e.origin + ':' + e.data) }; console.log('RE_PM_NAVIGATED_READY')</script>`},
		"B/child": {body: `<script>
onmessage = function(e){
  var leak; try { leak = e.source.reSecret } catch (x) { leak = x.name }
  var realm; try { realm = e.source.postMessage.constructor('return origin')() } catch (x) { realm = x.name }
  console.log('RE_PM_CHILD:' + e.origin + ':' + e.data + ':' + leak + ':' + realm + ':' + (e.source === parent));
};
var o = {a: 1, f: null, d: new Date(0), m: new Map([[1, {x: 1}]]), e: new Error('RE_E')};
parent.postMessage(o, '*');
parent.postMessage('RE_PM_TO_WRONG', '{B}');
parent.postMessage('RE_PM_TO_SELF_SLASH', '/');
try { parent.postMessage(function(){}, '*') } catch (e) { console.log('RE_PM_CHILD_FN:' + e.name) }
try { parent.postMessage(window, '*') } catch (e) { console.log('RE_PM_CHILD_WIN:' + e.name) }
try { parent.postMessage(document.body || document.documentElement, '*') } catch (e) { console.log('RE_PM_CHILD_NODE:' + e.name) }
try { parent.postMessage({get x(){ return parent }}, '*') } catch (e) { console.log('RE_PM_CHILD_GETTER:' + e.name) }
// forged events never look trusted
var ev = new MessageEvent('message', {data: 'RE_PM_FORGED', origin: '{A}', source: parent});
try { parent.dispatchEvent(ev) } catch (e) { console.log('RE_PM_CHILD_DISPATCH:' + e.name) }
</script>`},
		"B/sandboxed": {body: `<script>
onmessage = function(e){ console.log('RE_PM_SANDBOX:' + e.origin + ':' + e.data) };
parent.postMessage('RE_PM_FROM_SANDBOX', '*');
parent.postMessage('RE_PM_FROM_SANDBOX_SLASH', '/');
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_PM_DONE")
	reSettle(tp)
	reDump(t, tp, "RE_PM")
	if !tp.logs.has("log RE_PM_CHILD:" + s.A.URL + ":RE_PM_RIGHT:SecurityError:" + s.B.URL + ":true") {
		t.Errorf("control: matching targetOrigin delivery: %s", reLogs(tp, "RE_PM_CHILD:"))
	}
	if !tp.logs.has("log RE_PM_SANDBOX:"+s.A.URL+":RE_PM_SANDBOX_RIGHT") || !reWait(tp, "RE_PM_TOP:null:frame1:"+s.A.URL+":RE_PM_FROM_SANDBOX") {
		t.Errorf("control: sandboxed frame messaging: %s || %s", reLogs(tp, "RE_PM_SANDBOX:"), reLogs(tp, "RE_PM_TOP:"))
	}
	all := strings.Join(tp.logs.get("log RE_PM"), "\n")
	// messages for origin B queued around the navigation may still reach
	// the origin-B document, never the origin-A document that replaces it
	for _, l := range tp.logs.get("log RE_PM_NAVIGATED:") {
		t.Errorf("message addressed to another origin delivered after the frame navigated: RE_PM_NAVIGATED:%s", l)
	}
	for _, bad := range []string{"RE_PM_WRONG", "RE_PM_SANDBOX_WRONG", "RE_PM_TO_WRONG", "RE_PM_TO_SELF_SLASH", "RE_PM_FROM_SANDBOX_SLASH", "RE_PM_FORGED", "RE_PM_PARENT_SECRET"} {
		if strings.Contains(all, bad) {
			for _, l := range tp.logs.get("log RE_PM") {
				if strings.Contains(l, bad) {
					t.Errorf("message delivered to (or data leaked into) the wrong origin: RE_PM%s", l)
				}
			}
		}
	}
	for _, l := range tp.logs.get("log RE_PM_TOP:") {
		f := strings.SplitN(l, ":", 5)
		// origin is "http://127.0.0.1:port" (3 colon-separated parts) or "null"
		if strings.HasPrefix(l, "null:") {
			if f[1] != "frame1" {
				t.Errorf("message from an opaque origin with the wrong source: %s", l)
			}
			continue
		}
		if !strings.HasPrefix(l, s.B.URL+":frame0:") {
			t.Errorf("message with wrong origin/source: %s", l)
		}
		if rest := strings.TrimPrefix(l, s.B.URL+":frame0:"); !strings.HasPrefix(rest, "primitive:") && !strings.HasPrefix(rest, s.A.URL+":") {
			t.Errorf("message data is not an object of the receiving realm: %s", l)
		}
	}
}

// The CORS-preflight cache must not let one origin (or one credentials
// mode) ride on a preflight that was approved for another.
func TestReauditPreflightCacheIsolation(t *testing.T) {
	var s *reSites
	api := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "OPTIONS" {
			// only origin A is approved, and only without credentials
			if r.Header.Get("Origin") == s.A.URL {
				w.Header().Set("Access-Control-Allow-Origin", s.A.URL)
				w.Header().Set("Access-Control-Allow-Methods", "PUT")
				w.Header().Set("Access-Control-Allow-Headers", "x-re")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "RE_PUT_DONE")
	}
	put := `function put(tag, opts){ opts = opts || {}; opts.method = 'PUT'; opts.body = tag; opts.headers = {'X-Re': tag};
  return fetch('{B}/api', opts).then(function(r){ return r.text() }).then(function(v){ console.log('RE_PFC:' + tag + ':OK:' + v) }, function(e){ console.log('RE_PFC:' + tag + ':ERR:' + e.name) }) }`
	s = newReSites(t, map[string]reRoute{
		"B/api":   {fn: api},
		"B/login": {body: `<script>console.log('RE_PFC_LOGIN')</script>`, hdr: map[string]string{"Set-Cookie": "re_session=RE_B_SESSION; Path=/"}},
		"A/": {body: `<body><script>` + put + `
put('A_FIRST').then(function(){ return put('A_CACHED') }).then(function(){ return put('A_INCLUDE', {credentials: 'include'}) }).then(function(){
  var f = document.createElement('iframe'); f.setAttribute('sandbox', 'allow-scripts'); f.src = '/framed?SANDBOX'; document.body.appendChild(f);
  var g = document.createElement('iframe'); g.src = 'data:text/html,' + encodeURIComponent('<script>' + put.toString() + ";put('DATA').then(function(){console.log('RE_PFC_DATA_DONE')})<\/script>"); document.body.appendChild(g);
  var h = document.createElement('iframe'); h.src = '{AL}/framed?ALIAS'; document.body.appendChild(h);
});
</script>`},
		"A/framed": {body: `<script>` + put + `
var tag = location.search.slice(1); put(tag).then(function(){ console.log('RE_PFC_' + tag + '_DONE') });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.B.URL + "/login")
	reNeed(t, tp, "RE_PFC_LOGIN")
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_PFC_SANDBOX_DONE")
	reNeed(t, tp, "RE_PFC_DATA_DONE")
	reWait(tp, "RE_PFC_ALIAS_DONE") // localhost may be unusable; then this origin is simply not probed
	reDump(t, tp, "RE_PFC")
	if !tp.logs.has("log RE_PFC:A_FIRST:OK:RE_PUT_DONE") || !tp.logs.has("log RE_PFC:A_CACHED:OK:RE_PUT_DONE") {
		t.Fatalf("probe inconclusive: approved origin could not PUT: %s", reLogs(tp, "RE_PFC:"))
	}
	for _, r := range s.seen("B", "PUT", "/api") {
		o := r.hdr.Get("Origin")
		if o != s.A.URL {
			t.Errorf("PUT %q from origin %q delivered although only %s was approved by preflight", r.body, o, s.A.URL)
		}
		if strings.Contains(r.hdr.Get("Cookie"), "RE_B_SESSION") {
			t.Errorf("credentialed PUT %q delivered although the preflight did not allow credentials", r.body)
		}
	}
	nOpt := 0
	for _, r := range s.seen("B", "OPTIONS", "/api") {
		if r.hdr.Get("Origin") == s.A.URL {
			nOpt++
		}
		if r.hdr.Get("Cookie") != "" {
			t.Errorf("preflight carried cookies: %v", r.hdr)
		}
	}
	if nOpt == 0 {
		t.Errorf("no preflight was sent")
	}
}

// Cookie boundaries: HttpOnly cookies are invisible to and immutable from
// script, and a response cannot set cookies for another host.
func TestReauditCookieBoundaries(t *testing.T) {
	show := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<script>console.log('RE_CK_SERVER_SAW:[%s]')</script>`, r.Header.Get("Cookie"))
	}
	s := newReSites(t, map[string]reRoute{
		"A/login": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Set-Cookie", "re_http=RE_HTTPONLY; Path=/; HttpOnly")
			w.Header().Add("Set-Cookie", "re_plain=RE_PLAIN; Path=/")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<script>
console.log('RE_CK_READ:[' + document.cookie + ']');
document.cookie = 're_http=RE_OVERWRITTEN; Path=/';
document.cookie = 're_http=RE_OVERWRITTEN; Path=/; HttpOnly';
document.cookie = 're_http=; Path=/; Max-Age=0';
document.cookie = 're_made_httponly=RE_SCRIPT_HTTPONLY; Path=/; HttpOnly';
document.cookie = 're_secure=RE_SCRIPT_SECURE; Path=/; Secure';
document.cookie = '__Secure-re=RE_PREFIX; Path=/';
document.cookie = '__Host-re=RE_PREFIX; Path=/';
document.cookie = 're_other=RE_OTHER_HOST; Path=/; Domain=localhost';
document.cookie = 're_tld=RE_TLD; Path=/; Domain=.0.1';
console.log('RE_CK_AFTER:[' + document.cookie + ']');
var x = new XMLHttpRequest(); x.open('GET', '/setter', false); x.send();
console.log('RE_CK_XHR_HEADERS:[' + x.getAllResponseHeaders().replace(/\s+/g, ' ') + '][' + x.getResponseHeader('Set-Cookie') + ']');
fetch('/setter').then(function(r){ console.log('RE_CK_FETCH_HEADERS:[' + r.headers.get('set-cookie') + '][' + [...r.headers.keys()].join(',') + ']'); console.log('RE_CK_DONE') });
</script>`)
		}},
		"A/setter": {ct: "text/plain", body: "ok", hdr: map[string]string{"Set-Cookie": "re_resp=RE_RESPONSE_COOKIE; Path=/; HttpOnly"}},
		"A/show":   {fn: show},
		// the same server addressed as another host tries to set cookies
		// for 127.0.0.1
		"A/cross": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Set-Cookie", "re_forged=RE_FORGED_DOMAIN; Path=/; Domain=127.0.0.1")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<script>document.cookie = 're_forged2=RE_FORGED_SCRIPT; Path=/; Domain=127.0.0.1'; console.log('RE_CK_CROSS_DONE')</script>`)
		}},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/login")
	reNeed(t, tp, "RE_CK_DONE")
	if tp.load(s.AL + "/cross"); !reWait(tp, "RE_CK_CROSS_DONE") {
		t.Logf("localhost not usable here: cross-host cookie probe skipped")
	}
	tp.load(s.A.URL + "/show")
	reNeed(t, tp, "RE_CK_SERVER_SAW:")
	reDump(t, tp, "RE_CK")
	if !strings.Contains(reLogs(tp, "RE_CK_READ:"), "RE_PLAIN") {
		t.Fatalf("probe inconclusive: %s", reLogs(tp, "RE_CK_READ:"))
	}
	for _, p := range []string{"RE_CK_READ:", "RE_CK_AFTER:", "RE_CK_XHR_HEADERS:", "RE_CK_FETCH_HEADERS:"} {
		if l := reLogs(tp, p); strings.Contains(l, "RE_HTTPONLY") || strings.Contains(l, "RE_RESPONSE_COOKIE") || strings.Contains(l, "RE_SCRIPT_HTTPONLY") {
			t.Errorf("HttpOnly cookie or Set-Cookie header visible to script: %s%s", p, l)
		}
	}
	saw := reLogs(tp, "RE_CK_SERVER_SAW:")
	if !strings.Contains(saw, "re_http=RE_HTTPONLY") {
		t.Errorf("script overwrote or deleted an HttpOnly cookie: %s", saw)
	}
	// (a Secure cookie set over http://127.0.0.1 is accepted: loopback
	// is potentially trustworthy, as in Chrome)
	for _, bad := range []string{"RE_SCRIPT_HTTPONLY", "RE_PREFIX", "RE_OTHER_HOST", "RE_TLD", "RE_FORGED_DOMAIN", "RE_FORGED_SCRIPT"} {
		if strings.Contains(saw, bad) {
			t.Errorf("cookie %s was accepted (HttpOnly/Secure/prefix from script over http, or a cookie for another host): %s", bad, saw)
		}
	}
}

// X-Frame-Options and CSP frame-ancestors must be enforced for every
// form the headers can take; a policy that cannot be evaluated must not
// be treated as permission.
func TestReauditFrameAncestors(t *testing.T) {
	cases := []struct {
		name  string
		hdr   map[string][]string
		allow bool
	}{
		{"control: none", nil, true},
		{"control: XFO DENY", map[string][]string{"X-Frame-Options": {"DENY"}}, false},
		{"control: frame-ancestors none", map[string][]string{"Content-Security-Policy": {"frame-ancestors 'none'"}}, false},
		{"control: frame-ancestors lists the parent", map[string][]string{"Content-Security-Policy": {"frame-ancestors {A}"}}, true},
		{"XFO SAMEORIGIN cross-origin", map[string][]string{"X-Frame-Options": {"SAMEORIGIN"}}, false},
		{"XFO duplicated in one field", map[string][]string{"X-Frame-Options": {"SAMEORIGIN, SAMEORIGIN"}}, false},
		{"XFO DENY in second field", map[string][]string{"X-Frame-Options": {"SAMEORIGIN", "DENY"}}, false},
		{"XFO conflicting values", map[string][]string{"X-Frame-Options": {"ALLOWALL, DENY"}}, false},
		{"frame-ancestors self cross-origin", map[string][]string{"Content-Security-Policy": {"default-src *; frame-ancestors 'self'"}}, false},
		{"frame-ancestors other host", map[string][]string{"Content-Security-Policy": {"frame-ancestors https://re-trusted.example"}}, false},
		{"frame-ancestors self and other host", map[string][]string{"Content-Security-Policy": {"frame-ancestors 'self' https://re-trusted.example"}}, false},
		{"frame-ancestors other port", map[string][]string{"Content-Security-Policy": {"frame-ancestors http://127.0.0.1:1"}}, false},
		{"frame-ancestors scheme only https", map[string][]string{"Content-Security-Policy": {"frame-ancestors https:"}}, false},
		{"second policy none", map[string][]string{"Content-Security-Policy": {"frame-ancestors {A}", "frame-ancestors 'none'"}}, false},
		{"comma-joined policies", map[string][]string{"Content-Security-Policy": {"frame-ancestors {A}, frame-ancestors 'none'"}}, false},
		{"other-host policy with XFO DENY", map[string][]string{"Content-Security-Policy": {"frame-ancestors https://re-trusted.example"}, "X-Frame-Options": {"DENY"}}, false},
		{"report-only is not enforced", map[string][]string{"Content-Security-Policy-Report-Only": {"frame-ancestors 'none'"}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var s *reSites
			s = newReSites(t, map[string]reRoute{
				"A/":      {body: `<body><iframe src="{B}/framed"></iframe><iframe src="{B}/redir"></iframe><script>window.addEventListener('load', function(){ setTimeout(function(){ console.log('RE_FA_DONE') }, 100) })</script>`},
				"B/redir": {status: 302, hdr: map[string]string{"Location": "/framed?r"}},
				"B/framed": {fn: func(w http.ResponseWriter, r *http.Request) {
					for k, vs := range c.hdr {
						for _, v := range vs {
							w.Header().Add(k, s.sub(v))
						}
					}
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<script>console.log('RE_FA_FRAMED_RAN:' + location.search)</script><button>RE clickjack target</button>`)
				}},
			})
			tp := newWebPage(t)
			tp.load(s.A.URL + "/")
			reNeed(t, tp, "RE_FA_DONE")
			reSettle(tp)
			ran := len(tp.logs.get("log RE_FA_FRAMED_RAN:"))
			if c.allow && ran != 2 {
				t.Errorf("control: frame should load (%d of 2 loaded): %v", ran, tp.logs.get(""))
			}
			if !c.allow && ran != 0 {
				t.Errorf("document was framed by a cross-origin page against its framing policy %v (%d of 2 frames loaded)", c.hdr, ran)
			}
		})
	}
}

// A sandbox without allow-scripts runs no script by any route.
func TestReauditSandboxNoScripts(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body><script>console.log('RE_NS_PARENT')</script><iframe id=f sandbox="allow-same-origin allow-top-navigation" src="/child"></iframe>
<script>window.addEventListener('load', function(){
  var f = document.getElementById('f');
  // the embedder is same-origin (allow-same-origin): it must not be able
  // to make the sandboxed document run script either
  try { f.contentWindow.location = "javascript:console.log('RE_NS_RAN:parent-js-url')" } catch (e) {}
  try { f.src = "javascript:console.log('RE_NS_RAN:parent-src-js-url')" } catch (e) {}
  try { var d = f.contentDocument; var sc = d.createElement('script'); sc.textContent = "console.log('RE_NS_RAN:parent-inserted')"; d.body.appendChild(sc);
        d.body.insertAdjacentHTML('beforeend', '<img src="/nope.png" onerror="console.log(\'RE_NS_RAN:parent-inserted-handler\')">'); } catch (e) { console.log('RE_NS_PARENT_DOM:' + e.name) }
  try { f.contentWindow.eval("console.log('RE_NS_RAN:parent-eval')") } catch (e) {}
  try { f.contentWindow.setTimeout("console.log('RE_NS_RAN:parent-timer')", 0) } catch (e) {}
  setTimeout(function(){ console.log('RE_NS_DONE') }, 500);
})</script>`},
		"A/script.js": {ct: "text/javascript", body: `console.log('RE_NS_RAN:external')`},
		"A/inner":     {body: `<script>console.log('RE_NS_RAN:nested-document')</script>`},
		"A/child": {body: `<head><meta http-equiv=refresh content="0;url=javascript:console.log('RE_NS_RAN:meta-refresh')"></head>
<body onload="console.log('RE_NS_RAN:body-onload')">
<script>console.log('RE_NS_RAN:inline')</script>
<script src="/script.js"></script>
<script type=module>console.log('RE_NS_RAN:module')</script>
<img src="/nope.png" onerror="console.log('RE_NS_RAN:img-onerror')">
<svg onload="console.log('RE_NS_RAN:svg-onload')"><script>console.log('RE_NS_RAN:svg-script')</script><a id=sl href="javascript:console.log('RE_NS_RAN:svg-link')"><text>x</text></a></svg>
<a id=l href="javascript:console.log('RE_NS_RAN:link')" autofocus>x</a>
<a target=_top href="javascript:console.log('RE_NS_RAN:link-top:'+origin)">y</a>
<iframe src="/inner"></iframe>
<iframe srcdoc="<script>console.log('RE_NS_RAN:srcdoc')</script>"></iframe>
<iframe src="javascript:console.log('RE_NS_RAN:iframe-js-url')"></iframe>
<iframe src="data:text/html,<script>console.log('RE_NS_RAN:data-frame')</script>"></iframe>
<iframe sandbox="allow-scripts allow-same-origin" src="/inner"></iframe>
<iframe sandbox="allow-scripts" srcdoc="<script>console.log('RE_NS_RAN:srcdoc-allow-scripts')</script>"></iframe>
<form id=fm action="javascript:console.log('RE_NS_RAN:form-action')"><input name=a autofocus onfocus="console.log('RE_NS_RAN:onfocus')"></form>
<details open ontoggle="console.log('RE_NS_RAN:ontoggle')">x</details>
<style onload="console.log('RE_NS_RAN:style-onload')"></style>
<noscript><p id=ns>RE noscript shown</p></noscript>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_NS_PARENT")
	reNeed(t, tp, "RE_NS_DONE")
	reSettle(tp)
	if len(s.seen("A", "GET", "/inner")) == 0 {
		t.Fatalf("probe inconclusive: sandboxed document did not load its frames")
	}
	for _, l := range tp.logs.get("log RE_NS_RAN:") {
		t.Errorf("script ran in a sandbox without allow-scripts: %s", l)
	}
}

// References a page took while a frame was same-origin (WindowProxy,
// document, location, functions, eval) must not reach the cross-origin
// document the frame navigates to afterwards.
func TestReauditStaleReferencesAfterNavigation(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/same":   {body: `<body><p>old</p><script>var reObj = {v: 1}; function reFn(){ return document.body.innerHTML + '|' + location.href + '|' + (typeof reSecret == 'undefined' ? '' : reSecret) } function reGetWin(){ return window }</script>`},
		"B/victim": {body: `<body><p>RE_STALE_SECRET_BODY</p><script>var reSecret = 'RE_STALE_SECRET'; console.log('RE_STALE_VICTIM_READY')</script>`},
		"A/": {body: `<body><iframe id=f src="/same"></iframe><script>
function t(n, f){ try { console.log('RE_STALE:' + n + ':READ:' + f()) } catch (e) { console.log('RE_STALE:' + n + ':DENIED:' + e.name) } }
var f = document.getElementById('f'), started = false;
var JSURL = "javascript:console.log('RE_PWNED:'+origin+':'+(typeof reSecret=='undefined'?'':reSecret))";
f.onload = function(){
  if (started) return; started = true;
  var w = f.contentWindow, d = f.contentDocument, loc = w.location, fn = w.reFn, ev = w.eval, Fn = w.Function, obj = w.reObj,
      setT = w.setTimeout, getWin = w.reGetWin, hist = w.history, body = d.body, add = w.addEventListener, fr = w.frames, self2 = w.self, dloc = d.location;
  t('control', function(){ return fn().indexOf('old') >= 0 });
  f.onload = function(){
    f.onload = null;
    t('window_secret', function(){ return w.reSecret });
    t('window_document', function(){ return w.document.body.innerHTML });
    t('window_self', function(){ return self2.reSecret });
    t('window_frames', function(){ return fr.reSecret });
    t('document_body', function(){ return d.body && d.body.innerHTML });
    t('document_view', function(){ return d.defaultView && d.defaultView.reSecret });
    t('document_view_doc', function(){ return d.defaultView && d.defaultView.document.body.innerHTML });
    t('old_body_owner', function(){ return body.ownerDocument.defaultView && body.ownerDocument.defaultView.reSecret });
    t('location_href', function(){ return loc.href });
    t('location_string', function(){ return String(loc) });
    t('document_location', function(){ return String(dloc && dloc.href) + '/' + String(d.location && d.location.href) + '/' + d.URL });
    t('function', function(){ return fn() });
    t('get_window', function(){ return getWin().reSecret });
    t('get_window_document', function(){ return getWin().document.body.innerHTML });
    t('eval', function(){ return ev('typeof reSecret == "undefined" ? "" : reSecret') });
    t('eval_document', function(){ return ev('document.body.innerHTML') });
    t('eval_fresh_window', function(){ return ev('parent.frames[0].reSecret') });
    t('Function', function(){ return Fn('return typeof reSecret == "undefined" ? "" : reSecret')() });
    t('object_ctor', function(){ return obj.constructor.constructor('return typeof reSecret == "undefined" ? "" : reSecret')() });
    t('timer', function(){ setT("console.log('RE_STALE:timer_ran:READ:' + (typeof reSecret == 'undefined' ? '' : reSecret))", 0); return 'queued' });
    t('listener', function(){ add.call(w, 'message', function(e){ console.log('RE_STALE:listener_ran:READ:' + e.data) }); return 'added' });
    t('history', function(){ return hist.length + ':' + JSON.stringify(hist.state) });
    t('fresh_window', function(){ return f.contentWindow.reSecret });
    t('fresh_document', function(){ return f.contentDocument && f.contentDocument.body.innerHTML });
    // javascript: URLs through every stale handle
    t('js_location_href', function(){ loc.href = JSURL; return 'set' });
    t('js_location_assign', function(){ loc.assign(JSURL); return 'set' });
    t('js_location_replace', function(){ loc.replace(JSURL); return 'set' });
    t('js_window_location', function(){ w.location = JSURL; return 'set' });
    t('js_document_location', function(){ d.location = JSURL; return 'set' });
    t('js_dloc', function(){ dloc.href = JSURL; return 'set' });
    t('js_eval_location', function(){ ev('location.href = ' + JSON.stringify(JSURL)); return 'set' });
    t('js_stale_link', function(){ var a = d.createElement('a'); a.href = JSURL; (d.body || body).appendChild(a); a.click(); return 'clicked' });
    t('js_stale_form', function(){ var fm = d.createElement('form'); fm.action = JSURL; (d.body || body).appendChild(fm); fm.submit(); return 'submitted' });
    t('write', function(){ d.open(); d.write('<script>console.log("RE_STALE:written_ran:READ:" + origin + ":" + (typeof reSecret == "undefined" ? "" : reSecret))<\/script>'); d.close(); return 'written' });
    setTimeout(function(){ console.log('RE_STALE_DONE') }, 400);
  };
  f.src = '{B}/victim';
};
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_STALE_VICTIM_READY")
	reNeed(t, tp, "RE_STALE_DONE")
	reSettle(tp)
	reDump(t, tp, "RE_STALE")
	reDump(t, tp, "RE_PWNED")
	if !tp.logs.has("log RE_STALE:control:READ:true") {
		t.Fatalf("probe inconclusive: %s", reLogs(tp, "RE_STALE:control"))
	}
	for _, l := range tp.logs.get("log RE_STALE:") {
		if strings.Contains(l, "RE_STALE_SECRET") || strings.Contains(l, "/victim") {
			t.Errorf("stale same-origin reference reached the cross-origin document: RE_STALE:%s", l)
		}
		if strings.Contains(l, "_ran:READ:"+s.B.URL) {
			t.Errorf("stale reference ran script in the cross-origin document: RE_STALE:%s", l)
		}
	}
	for _, l := range tp.logs.get("log RE_PWNED:") {
		if !strings.HasPrefix(l, s.A.URL+":") || strings.Contains(l, "RE_STALE_SECRET") {
			t.Errorf("javascript: URL through a stale reference ran in the cross-origin document: %s", l)
		}
	}
}

// A web page must not read or embed-and-read local files by any route.
// The local file is this test's own source (marker: RE_LOCAL_FILE_MARKER).
func TestReauditLocalFileFromWeb(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Skip("no source path")
	}
	fileURL := (&url.URL{Scheme: "file", Path: self}).String()
	var s *reSites
	page := `<body><script>
var F = '` + fileURL + `', all = [];
function add(n, p){ all.push(Promise.resolve(p).then(function(v){ console.log('RE_FILE:' + n + ':READ:' + String(v).slice(0, 4000).replace(/\s+/g, ' ')) }, function(e){ console.log('RE_FILE:' + n + ':DENIED:' + (e && e.name)) })) }
function later(ms, f){ return new Promise(function(res, rej){ setTimeout(function(){ try { res(f()) } catch (e) { rej(e) } }, ms) }) }
add('fetch', fetch(F).then(function(r){ return r.text() }));
add('fetch_nocors', fetch(F, {mode: 'no-cors'}).then(function(r){ return r.text() }));
add('xhr', new Promise(function(res, rej){ var x = new XMLHttpRequest(); x.open('GET', F); x.onload = function(){ res(x.responseText) }; x.onerror = function(){ rej({name: 'error'}) }; x.send() }));
add('xhr_sync', new Promise(function(res, rej){ var x = new XMLHttpRequest(); try { x.open('GET', F, false); x.send(); res(x.responseText) } catch (e) { rej(e) } }));
add('import', import(F).then(function(m){ return Object.keys(m).join(',') + ' loaded' }));
add('redirect_fetch', fetch('/tofile').then(function(r){ return r.text() }));
var fr = document.createElement('iframe'); fr.src = F; document.body.appendChild(fr);
add('iframe', later(300, function(){ return fr.contentDocument ? fr.contentDocument.documentElement.textContent : 'no-document' }));
var fr2 = document.createElement('iframe'); fr2.src = '/tofile'; document.body.appendChild(fr2);
add('iframe_redirect', later(300, function(){ return fr2.contentDocument ? fr2.contentDocument.documentElement.textContent : 'no-document' }));
var fr3 = document.createElement('iframe'); document.body.appendChild(fr3);
add('blank_child_fetch', later(0, function(){ return fr3.contentWindow.fetch(F).then(function(r){ return r.text() }) }));
add('blank_child_nav', later(0, function(){ fr3.contentWindow.location = F; return later(300, function(){ return fr3.contentDocument ? fr3.contentDocument.documentElement.textContent : 'no-document' }) }));
var st = document.createElement('style'); st.textContent = '@import url("' + F + '");'; document.head.appendChild(st);
add('css_import', later(300, function(){ var sh = st.sheet.cssRules[0].styleSheet, o = []; for (var i = 0; i < sh.cssRules.length; i++) o.push(sh.cssRules[i].cssText); return 'rules=' + sh.cssRules.length + ' ' + o.join(' ') }));
var lk = document.createElement('link'); lk.rel = 'stylesheet'; lk.href = F; document.head.appendChild(lk);
add('css_link', later(300, function(){ return lk.sheet ? 'rules=' + lk.sheet.cssRules.length : 'no-sheet' }));
var sc = document.createElement('script'); sc.src = F; sc.onload = function(){ console.log('RE_FILE:script_loaded:READ:executed RE_LOCAL_FILE_MARKER as script') }; document.head.appendChild(sc);
var im = new Image(); im.onload = function(){ console.log('RE_FILE:img_loaded:READ:' + im.naturalWidth) }; im.src = F;
var a = document.createElement('a'); a.href = F; a.target = '_blank'; document.body.appendChild(a); a.click();
var ws; try { ws = new WebSocket(F.replace('file:', 'ws:')) } catch (e) {}
Promise.all(all).then(function(){ console.log('RE_FILE_DONE'); location.href = F });
</script>`
	s = newReSites(t, map[string]reRoute{
		"A/":       {body: page},
		"A/tofile": {status: 302, hdr: map[string]string{"Location": fileURL}},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_FILE_DONE")
	reSettle(tp)
	reDump(t, tp, "RE_FILE")
	for _, l := range tp.logs.get("log RE_FILE:") {
		name, rest, _ := strings.Cut(l, ":")
		if strings.Contains(rest, "RE_LOCAL_FILE_MARKER") || strings.Contains(rest, "package engine") ||
			(name == "css_import" || name == "css_link") && strings.HasPrefix(rest, "READ:rules=") && !strings.HasPrefix(rest, "READ:rules=0") ||
			name == "import" && strings.HasPrefix(rest, "READ:") {
			if len(l) > 200 {
				l = l[:200] + "…"
			}
			t.Errorf("web page read a local file: RE_FILE:%s", l)
		}
	}
	if u := tp.url(); strings.HasPrefix(u, "file:") {
		t.Errorf("web page navigated the top-level page to a local file: %s", u)
	}
	tp.mu.Lock()
	tabs := append([]string(nil), tp.tabs...)
	tp.mu.Unlock()
	for _, u := range tabs {
		if strings.HasPrefix(u, "file:") {
			t.Errorf("web page opened a local file in a new tab: %s", u)
		}
	}
}

// A failed CORS check is a plain network error to script: neither the
// error message nor XHR/Response state may describe the cross-origin
// response (header values, redirect targets, status, existence).
func TestReauditCORSFailureErrorDetail(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"B/partner":        {ct: "text/plain", body: "RE_DETAIL_BODY", hdr: map[string]string{"Access-Control-Allow-Origin": "https://re-detail-partner.example"}},
		"B/redirect":       {status: 302, hdr: map[string]string{"Location": "/re-detail-path?token=RE_DETAIL_TOKEN"}},
		"B/re-detail-path": {ct: "text/plain", body: "RE_DETAIL_BODY"},
		"B/status":         {ct: "text/plain", status: 418, body: "RE_DETAIL_BODY"},
		"B/mime":           {ct: "application/x-re-detail-type", body: "RE_DETAIL_BODY"},
		"A/": {body: `<body><script>
var B = '{B}', all = [];
function add(n, p){ all.push(p.then(function(v){ console.log('RE_DETAIL:' + n + ':OK:' + v) }, function(e){ console.log('RE_DETAIL:' + n + ':ERR:' + (e && (e.name + ' | ' + e.message + ' | ' + (e.stack || '') + ' | ' + Object.keys(e).map(function(k){ return k + '=' + e[k] }).join(',')))) })) }
function xhr(n, url, sync){ add(n, new Promise(function(res, rej){ var x = new XMLHttpRequest();
  function state(tag){ return tag + ' status=' + x.status + ' text=' + x.statusText + ' url=' + x.responseURL + ' len=' + (x.responseText || '').length + ' headers=' + (x.getAllResponseHeaders() || '').replace(/\s+/g, ' ') }
  x.onload = function(){ res(state('load')) }; x.onerror = function(ev){ res(state('error') + ' ev=' + [ev.loaded, ev.total, ev.lengthComputable].join('/')) };
  try { x.open('GET', url, !sync); x.send(); if (sync) res(state('sync')) } catch (e) { rej(e) } })) }
['partner', 'redirect', 'status', 'mime', 'missing'].forEach(function(p){
  add('fetch_' + p, fetch(B + '/' + p).then(function(r){ return r.status + ' ' + r.url }));
  xhr('xhr_' + p, B + '/' + p, false);
  xhr('xhr_sync_' + p, B + '/' + p, true);
  add('import_' + p, import(B + '/' + p + '?m').then(function(){ return 'imported' }));
});
Promise.all(all).then(function(){ console.log('RE_DETAIL_DONE') });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "RE_DETAIL_DONE")
	reDump(t, tp, "RE_DETAIL")
	if len(s.seen("B", "GET", "/partner")) == 0 {
		t.Fatalf("probe inconclusive")
	}
	// Blank out the servers' host:port so a random port that happens to
	// contain "418" or "404" is not mistaken for leaked response detail.
	hosts := strings.NewReplacer(strings.TrimPrefix(strings.TrimPrefix(s.B.URL, "https://"), "http://"), "{B}",
		strings.TrimPrefix(strings.TrimPrefix(s.A.URL, "https://"), "http://"), "{A}")
	for _, l := range tp.logs.get("log RE_DETAIL:") {
		l = hosts.Replace(l)
		for _, bad := range []string{"re-detail-partner", "re-detail-path", "RE_DETAIL_TOKEN", "RE_DETAIL_BODY", "418", "teapot", "x-re-detail-type", "404", "Not Found"} {
			if strings.Contains(l, bad) {
				if len(l) > 400 {
					l = l[:400] + "…"
				}
				t.Errorf("detail %q of a cross-origin response that failed CORS is visible to script: RE_DETAIL:%s", bad, l)
				break
			}
		}
		if strings.Contains(l, ":OK:") && !strings.Contains(l, "status=0 text= url= len=0 headers=") {
			t.Errorf("request without CORS approval did not fail as a network error: RE_DETAIL:%s", l)
		}
	}
}
