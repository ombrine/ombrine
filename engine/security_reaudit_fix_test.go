package engine

// Regression tests for the fixes of the 2026-12-22 re-audit (N1–N9 and
// sibling items; SECURITY.md "Re-audit findings N1–N9"). The probes in
// security_reaudit_test.go cover the reported routes; these cover the
// extra items: SVG-as-image loading, blob: frame navigation, immutable
// WindowProxy/Location prototypes, popup blocking (user activation) and
// sandboxed popups.

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// An SVG document used as an image (<img>, CSS background/mask/list-style
// images, nested SVG images) never fetches external resources; data:
// subresources still render.
func TestSVGImageLoadsNoExternalResources(t *testing.T) {
	svgWith := func(inner string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4" viewBox="0 0 4 4">` + inner + `</svg>`
	}
	// a 1x1 PNG with pixel (23,45,67,255) as a data: URL
	const dataPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAAEUlEQVR4nAAEAPv/AhctQwMAAO4AiishC+sAAAAASUVORK5CYII="
	s := newReSites(t, map[string]reRoute{
		"B/pixel.png": {png: true},
		"B/inner.svg": {ct: "image/svg+xml", body: svgWith(`<image href="{B}/pixel.png?nested" width="4" height="4"/>`)},
		"A/wrap.svg": {ct: "image/svg+xml", body: svgWith(`<image href="{B}/pixel.png?img" width="4" height="4"/>` +
			`<image href="{B}/inner.svg" width="4" height="4"/>` +
			`<filter id="f"><feImage href="{B}/pixel.png?fe"/></filter><rect width="4" height="4" filter="url(#f)"/>` +
			`<foreignObject width="4" height="4"><div xmlns="http://www.w3.org/1999/xhtml" style="width:4px;height:4px;background:url({B}/pixel.png?fo)"></div></foreignObject>`)},
		"A/data.svg": {ct: "image/svg+xml", body: svgWith(`<image href="` + dataPNG + `" width="4" height="4" preserveAspectRatio="none"/>`)},
		"A/": {body: `<body>
<img id=i src="/wrap.svg" width=40 height=40>
<div style="width:40px;height:40px;background-image:url(/wrap.svg?bg)"></div>
<div style="width:40px;height:40px;background:red;mask-image:url(/wrap.svg?mask);-webkit-mask-image:url(/wrap.svg?mask)"></div>
<ul style="list-style-image:url(/wrap.svg?list)"><li>x</li></ul>
<svg width=40 height=40><image href="/wrap.svg?inline" width="40" height="40"/></svg>
<script>
var im = new Image();
im.onload = function(){
  var c = document.createElement('canvas'); c.width = c.height = 4; var x = c.getContext('2d');
  x.drawImage(im, 0, 0, 4, 4); // the data: subresource may still be loading
  setTimeout(function(){
  x.drawImage(im, 0, 0, 4, 4);
  try { var d = x.getImageData(1, 1, 1, 1).data; console.log('SVGI_DATA:' + d[0] + ',' + d[1] + ',' + d[2]) } catch (e) { console.log('SVGI_DATA:' + e.name) }
  var w = new Image(); w.onload = function(){ x.drawImage(w, 0, 0); setTimeout(function(){ x.drawImage(w, 0, 0); console.log('SVGI_DONE') }, 200) }; w.src = '/wrap.svg?canvas';
  }, 200);
};
im.src = '/data.svg';
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "SVGI_DONE")
	reSettle(tp)
	// paint once more after everything loaded
	tp.do(func(d *Doc) { d.ds.p.dirty = true })
	reSettle(tp)
	if got := reLogs(tp, "SVGI_DATA:"); got != "23,45,67" {
		t.Errorf("data: image inside an SVG image did not render (or tainted): %s", got)
	}
	for _, p := range []string{"/pixel.png", "/inner.svg"} {
		for _, r := range s.seen("B", "", p) {
			t.Errorf("SVG image fetched an external resource %s (Referer %q)", p, r.hdr.Get("Referer"))
		}
	}
}

// A blob: URL may be loaded in a frame only by a document of the blob's
// origin.
func TestBlobURLFrameNavigationOrigin(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body><iframe id=own></iframe><iframe id=x src="{B}/child"></iframe><script>
var u = URL.createObjectURL(new Blob(['<script>console.log("BLOB_RAN:" + origin + ":" + (parent === top))<\/script>'], {type: 'text/html'}));
document.getElementById('own').src = u;
window.addEventListener('message', function(e){ if (e.data === 'ready') document.getElementById('x').contentWindow.postMessage(u, '*') });
</script>`},
		"B/child": {body: `<body><script>
window.addEventListener('message', function(e){
  var f = document.createElement('iframe'); f.src = e.data; document.body.appendChild(f);
  setTimeout(function(){ console.log('BLOB_CHILD_DONE') }, 300);
});
parent.postMessage('ready', '*');
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "BLOB_CHILD_DONE")
	reSettle(tp)
	ran := tp.logs.get("log BLOB_RAN:")
	if len(ran) != 1 || !strings.HasPrefix(ran[0], s.A.URL) {
		t.Errorf("blob: frames: want exactly the same-origin frame to run, got %v", ran)
	}
	if len(tp.logs.get("error Not allowed to load a blob: URL")) == 0 {
		t.Errorf("no console error for the cross-origin blob: frame: %v", tp.logs.get("error "))
	}
}

// WindowProxy and cross-origin Location objects have immutable
// prototypes: Object.setPrototypeOf throws, Reflect.setPrototypeOf
// returns false, the __proto__ setter throws. Ordinary objects are
// unaffected.
func TestSetPrototypeOfCrossOriginObjects(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body><iframe id=f src="{B}/child"></iframe><script>
function t(n, f){ try { console.log('SP:' + n + ':' + f()) } catch (e) { console.log('SP:' + n + ':' + e.name) } }
window.addEventListener('load', function(){
  var P = frames[0], L = P.location;
  t('set', function(){ Object.setPrototypeOf(P, {}); return 'ok' });
  t('reflect', function(){ return Reflect.setPrototypeOf(P, {}) });
  t('dunder', function(){ P.__proto__ = {}; return 'ok' });
  t('dunder_call', function(){ Object.getOwnPropertyDescriptor(Object.prototype, '__proto__').set.call(P, {}); return 'ok' });
  t('same_value', function(){ Object.setPrototypeOf(P, Object.getPrototypeOf(P)); return 'ok' });
  t('location', function(){ Object.setPrototypeOf(L, {}); return 'ok' });
  t('location_reflect', function(){ return Reflect.setPrototypeOf(L, null) });
  t('ordinary', function(){ var o = {}; Object.setPrototypeOf(o, {z: 1}); return o.z });
  t('ordinary_reflect', function(){ var o = {}; return Reflect.setPrototypeOf(o, {}) });
  t('ordinary_dunder', function(){ var o = {}; o.__proto__ = {z: 2}; return o.z });
  console.log('SP_DONE');
});
</script>`},
		"B/child": {body: `<p>x</p>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "SP_DONE")
	want := map[string]string{
		"set": "TypeError", "reflect": "false", "dunder": "SecurityError", // cross-origin [[Set]] "dunder_call": "TypeError",
		"same_value": "ok", "location": "TypeError", "location_reflect": "false",
		"ordinary": "1", "ordinary_reflect": "true", "ordinary_dunder": "2",
	}
	got := map[string]string{}
	for _, l := range tp.logs.get("log SP:") {
		k, v, _ := strings.Cut(l, ":")
		got[k] = v
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
}

// New tabs need transient user activation: script-initiated link clicks,
// form submissions and window.open without a user gesture are blocked; a
// trusted click opens exactly one tab (activation is consumed).
func TestPopupBlockingUserActivation(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body style="margin:0">
<a id=l href="/x?link" target=_blank style="display:block;width:200px;height:40px">link</a>
<button id=b style="display:block;width:200px;height:40px">open</button>
<script>
var a = document.createElement('a'); a.href = '/x?scripted'; a.target = '_blank'; document.body.appendChild(a); a.click();
var f = document.createElement('form'); f.action = '/x'; f.target = '_blank'; document.body.appendChild(f); f.submit();
window.open('/x?noactivation');
setTimeout(function(){ window.open('/x?timer') }, 10);
document.getElementById('b').addEventListener('click', function(){
  window.open('/x?gesture');
  window.open('/x?second'); // activation already consumed
  console.log('POP_CLICKED');
});
console.log('POP_READY');
</script>`},
		"A/x": {body: `x`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "POP_READY")
	reSettle(tp)
	tp.mu.Lock()
	n := len(tp.tabs)
	tp.mu.Unlock()
	if n != 0 {
		t.Fatalf("tabs opened without user activation: %v", tp.tabs)
	}
	tp.click("l")
	tp.click("b")
	reNeed(t, tp, "POP_CLICKED")
	reSettle(tp)
	tp.mu.Lock()
	tabs := append([]string(nil), tp.tabs...)
	tp.mu.Unlock()
	if len(tabs) != 2 || !strings.HasSuffix(tabs[0], "/x?link") || !strings.HasSuffix(tabs[1], "/x?gesture") {
		t.Errorf("tabs: got %v, want the link and the first window.open of the click", tabs)
	}
	if len(tp.logs.get("error Blocked opening")) == 0 {
		t.Errorf("no console error for blocked popups")
	}
}

// Sandboxed popups: without allow-popups nothing opens, even with a user
// gesture; with allow-popups the new tab inherits the sandbox
// (OnOpenSandboxedTab); allow-popups-to-escape-sandbox opens an ordinary
// tab. A page created with Config.Sandbox is sandboxed (opaque origin).
func TestSandboxedPopups(t *testing.T) {
	type tab struct {
		url string
		sb  *Sandbox
	}
	cases := []struct {
		name, sandbox string
		want          *tab // nil: no tab
	}{
		{"no allow-popups", "allow-scripts", nil},
		{"allow-popups", "allow-scripts allow-popups", &tab{url: "/x", sb: &Sandbox{On: true, Allow: "allow-scripts allow-popups"}}},
		{"escape", "allow-scripts allow-popups allow-popups-to-escape-sandbox", &tab{url: "/x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newReSites(t, map[string]reRoute{
				"A/":      {body: `<body style="margin:0"><iframe id=f sandbox="` + c.sandbox + `" src="/child" style="border:0;width:300px;height:150px"></iframe>`},
				"A/child": {body: `<body style="margin:0"><a href="/x" target=_blank style="display:block;width:300px;height:150px">x</a><script>console.log('SBP_READY:' + origin)</script>`},
				"A/x":     {body: `x`},
			})
			var mu sync.Mutex
			var tabs []tab
			tp := newWebPage(t, func(cfg *Config) {
				cfg.OnOpenTab = func(u string) { mu.Lock(); tabs = append(tabs, tab{url: u}); mu.Unlock() }
				cfg.OnOpenSandboxedTab = func(u string, sb Sandbox) { mu.Lock(); tabs = append(tabs, tab{url: u, sb: &sb}); mu.Unlock() }
			})
			tp.load(s.A.URL + "/")
			reNeed(t, tp, "SBP_READY:null")
			tp.click("f")
			reSettle(tp)
			mu.Lock()
			defer mu.Unlock()
			if c.want == nil {
				if len(tabs) != 0 {
					t.Errorf("tab opened: %+v", tabs)
				}
				return
			}
			if len(tabs) != 1 || tabs[0].url != s.A.URL+c.want.url {
				t.Fatalf("tabs: %+v", tabs)
			}
			if (tabs[0].sb == nil) != (c.want.sb == nil) || tabs[0].sb != nil && *tabs[0].sb != *c.want.sb {
				t.Errorf("sandbox of the new tab: got %+v, want %+v", tabs[0].sb, c.want.sb)
			}
		})
	}
	// the popup page itself keeps the sandbox
	s := newReSites(t, map[string]reRoute{
		"A/x": {body: `<script>console.log('SBP_POPUP:' + origin); try { localStorage.x = 1; console.log('SBP_STORAGE:ok') } catch (e) { console.log('SBP_STORAGE:' + e.name) }</script>`},
	})
	tp := newWebPage(t, func(cfg *Config) { cfg.Sandbox = Sandbox{On: true, Allow: "allow-scripts allow-popups"} })
	tp.load(s.A.URL + "/x")
	reNeed(t, tp, "SBP_POPUP:")
	if got := reLogs(tp, "SBP_POPUP:"); got != "null" {
		t.Errorf("sandboxed popup has origin %s", got)
	}
	if got := reLogs(tp, "SBP_STORAGE:"); got != "SecurityError" {
		t.Errorf("sandboxed popup storage: %s", got)
	}
}

// allow-top-navigation-by-user-activation allows top navigation only with
// transient user activation.
func TestSandboxTopNavigationByUserActivation(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/": {body: `<body style="margin:0"><iframe id=f sandbox="allow-scripts allow-top-navigation-by-user-activation" src="/child" style="border:0;width:300px;height:150px"></iframe>`},
		"A/child": {body: `<body style="margin:0"><a id=l href="/away" target=_top style="display:block;width:300px;height:150px">x</a><script>
try { top.location = '/away?script' } catch (e) {}
setTimeout(function(){ console.log('TNU_READY') }, 200);
</script>`},
		"A/away": {body: `<script>console.log('TNU_AWAY:' + location.search)</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "TNU_READY")
	reSettle(tp)
	if u := tp.url(); u != s.A.URL+"/" {
		t.Fatalf("top navigated without user activation: %s", u)
	}
	tp.click("f")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && tp.url() != s.A.URL+"/away" {
		time.Sleep(20 * time.Millisecond)
	}
	if u := tp.url(); u != s.A.URL+"/away" {
		t.Errorf("top navigation with user activation did not happen: %s", u)
	}
}
