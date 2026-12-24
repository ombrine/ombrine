package engine

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Subresource Integrity end-to-end tests (sri.go, webapi/sri.go,
// internal/csp/integrity.go).

func sriHash(alg, body string) string {
	switch alg {
	case "sha384":
		h := sha512.Sum384([]byte(body))
		return "sha384-" + base64.StdEncoding.EncodeToString(h[:])
	case "sha512":
		h := sha512.Sum512([]byte(body))
		return "sha512-" + base64.StdEncoding.EncodeToString(h[:])
	}
	h := sha256.Sum256([]byte(body))
	return "sha256-" + base64.StdEncoding.EncodeToString(h[:])
}

// sriServer serves pages[path] with a content type from the extension;
// paths under /cors/ allow any origin.
func sriServer(t *testing.T, pages map[string]string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := "text/html"
		switch {
		case strings.HasSuffix(r.URL.Path, ".js"):
			ct = "text/javascript"
		case strings.HasSuffix(r.URL.Path, ".css"):
			ct = "text/css"
		case strings.HasSuffix(r.URL.Path, ".txt"):
			ct = "text/plain"
		}
		if strings.HasPrefix(r.URL.Path, "/cors/") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestSRIScriptsAndStyles(t *testing.T) {
	ok := "console.log('ran ok')"
	bad := "console.log('ran bad')"
	strong := "console.log('ran strong')"
	weak := "console.log('ran weak')"
	xo := "console.log('ran xo')"
	xc := "console.log('ran xc')"
	unk := "console.log('ran unknown')"
	mod := "console.log('ran module')"
	modBad := "console.log('ran module-bad')"
	dep := "export const v = 'dep';"
	depBad := "export const v = 'dep-bad';"
	css := "#s{color:rgb(0, 128, 0)}"
	cssBad := "#b{color:rgb(255, 0, 0)}"
	var srv *httptest.Server
	pages := map[string]string{
		"/ok.js": ok, "/bad.js": bad, "/strong.js": strong, "/weak.js": weak,
		"/xo.js": xo, "/cors/xc.js": xc, "/unk.js": unk, "/mod.js": mod, "/modbad.js": modBad,
		"/dep.js": dep, "/depbad.js": depBad, "/ok.css": css, "/bad.css": cssBad, "/pre.js": "1", "/mp.js": "export {}",
		"/data.txt": "hello",
	}
	srv = sriServer(t, pages)
	cross := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	ev := `onload="console.log('load '+this.id)" onerror="console.log('error '+this.id)"`
	pages["/"] = `<!doctype html><head>
<script type="importmap">{"imports":{"dep":"/dep.js","depbad":"/depbad.js"},"integrity":{"/depbad.js":"` + sriHash("sha256", "nope") + `","/dep.js":"` + sriHash("sha384", dep) + `"}}</script>
<script id=ok ` + ev + ` src="/ok.js" integrity="` + sriHash("sha256", ok) + `"></script>
<script id=bad ` + ev + ` src="/bad.js" integrity="` + sriHash("sha256", "other") + `"></script>
<script id=strong ` + ev + ` src="/strong.js" integrity="` + sriHash("sha256", "x") + ` ` + sriHash("sha512", strong) + `"></script>
<script id=weak ` + ev + ` src="/weak.js" integrity="` + sriHash("sha256", weak) + ` ` + sriHash("sha384", "x") + `"></script>
<script id=xo ` + ev + ` src="` + cross + `/xo.js" integrity="` + sriHash("sha256", xo) + `"></script>
<script id=xc ` + ev + ` crossorigin=anonymous src="` + cross + `/cors/xc.js" integrity="` + sriHash("sha256", xc) + `"></script>
<script id=unk ` + ev + ` src="/unk.js" integrity="md5-abc sha1-xyz"></script>
<script id=mod ` + ev + ` type=module src="/mod.js" integrity="` + sriHash("sha256", mod) + `"></script>
<script id=modbad ` + ev + ` type=module src="/modbad.js" integrity="` + sriHash("sha256", "y") + `"></script>
<script type=module>import {v} from "dep"; console.log("imported " + v)</script>
<script type=module>import {v} from "depbad"; console.log("imported " + v)</script>
<link id=sok rel=stylesheet ` + ev + ` href="/ok.css" integrity="` + sriHash("sha256", css) + `">
<link id=sbad rel=stylesheet ` + ev + ` href="/bad.css" integrity="` + sriHash("sha256", "z") + `">
<link id=pre rel=preload as=script ` + ev + ` href="/pre.js" integrity="` + sriHash("sha256", "w") + `">
<link id=mp rel=modulepreload ` + ev + ` href="/mp.js" integrity="` + sriHash("sha256", "v") + `">
<script>
fetch("/data.txt", {integrity: "` + sriHash("sha256", "hello") + `"}).then(r => r.text()).then(t => console.log("fetch good " + t), e => console.log("fetch good failed " + e.name));
fetch("/data.txt", {integrity: "` + sriHash("sha256", "bye") + `"}).then(r => console.log("fetch bad resolved"), e => console.log("fetch bad " + e.name));
fetch("` + cross + `/data.txt", {mode: "no-cors", integrity: "` + sriHash("sha256", "hello") + `"}).then(r => console.log("fetch opaque resolved"), e => console.log("fetch opaque " + e.name));
fetch("` + cross + `/data.txt", {mode: "no-cors", integrity: ""}).then(r => console.log("fetch opaque-empty " + r.type), e => console.log("fetch opaque-empty failed"));
</script>
</head><body><p id=s>s</p><p id=b>b</p>
<script>addEventListener("load", function(){ console.log("colors " + getComputedStyle(document.getElementById("s")).color + " " + getComputedStyle(document.getElementById("b")).color) })</script></body>`
	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	tp.settle()
	for _, want := range []string{
		"ran ok", "load ok", "error bad", "ran strong", "load strong", "error weak", "error xo", "ran xc", "load xc",
		"ran unknown", "load unk", "ran module", "load mod", "error modbad", "imported dep", "load sok", "error sbad",
		"error pre", "error mp", "fetch good hello", "fetch bad TypeError", "fetch opaque TypeError", "fetch opaque-empty opaque",
	} {
		if !tp.logs.has("log " + want) {
			t.Errorf("missing %q; logs %v", want, tp.logs.get(""))
		}
	}
	for _, bad := range []string{"ran bad", "ran weak", "ran xo", "ran module-bad", "imported dep-bad", "fetch bad resolved", "fetch opaque resolved"} {
		if tp.logs.has("log " + bad) {
			t.Errorf("%q: a resource failing SRI was used", bad)
		}
	}
	if !sriHasLog(tp, "Failed to find a valid digest in the 'integrity' attribute for resource '"+srv.URL+"/bad.js' with computed SHA-256 integrity") {
		t.Errorf("no SRI console error; logs %v", tp.logs.get(""))
	}
	if !sriHasLog(tp, "requires the request to be CORS enabled to check the integrity") {
		t.Errorf("no SRI CORS console error")
	}
	if !sriHasLog(tp, "Error parsing 'integrity' attribute ('md5-abc sha1-xyz')") {
		t.Errorf("no SRI parse error")
	}
	if !tp.logs.has("log colors rgb(0, 128, 0) rgb(0, 0, 0)") {
		t.Errorf("style sheets: want #s green and #b not red; logs %v", tp.logs.get("log colors"))
	}
}

func sriHasLog(tp *testPage, substr string) bool {
	for _, l := range tp.logs.get("") {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// A preload that failed its integrity check fails a consumer without
// metadata that reuses it; a consumer with other metadata fetches anew;
// a module script whose import fails its import map integrity fires
// error and does not run (no uncaught exception).
func TestSRIPreloadReuseAndFailedImport(t *testing.T) {
	js := "console.log('ran pre')"
	js2 := "console.log('ran pre2')"
	dep := "export const v = 'dep';"
	var mu sync.Mutex
	counts := map[string]int{}
	pages := map[string]string{"/pre.js": js, "/pre2.js": js2, "/dep.js": dep}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, pages["/"])
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		io.WriteString(w, pages[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	ev := `onload="console.log('load '+this.id)" onerror="console.log('error '+this.id)"`
	pages["/"] = `<!doctype html><head>
<script type="importmap">{"imports":{"dep":"/dep.js"},"integrity":{"/dep.js":"` + sriHash("sha256", "nope") + `"}}</script>
<link id=l1 rel=preload as=script href="/pre.js" integrity="` + sriHash("sha256", "wrong") + `" ` + ev + `>
<link id=l2 rel=preload as=script href="/pre2.js" integrity="` + sriHash("sha384", js2) + `" ` + ev + `>
<script>window.onerror = function(m){ console.log("uncaught " + m) }</script>
<script id=im type=module ` + ev + `>import {v} from "dep"; console.log("imported " + v)</script>
</head><body>
<script>
setTimeout(function(){
  var s = document.createElement("script"); s.id = "c1"; s.src = "/pre.js"; s.onload = function(){ console.log("load c1") }; s.onerror = function(){ console.log("error c1") }; document.body.appendChild(s);
  var s2 = document.createElement("script"); s2.id = "c2"; s2.src = "/pre2.js"; s2.integrity = "` + sriHash("sha256", js2) + `"; s2.onload = function(){ console.log("load c2") }; s2.onerror = function(){ console.log("error c2") }; document.body.appendChild(s2);
}, 300);
</script></body>`
	tp := newWebPage(t)
	tp.load(srv.URL + "/")
	tp.settle()
	time.Sleep(300 * time.Millisecond)
	tp.settle()
	for _, want := range []string{"error l1", "load l2", "error c1", "load c2", "ran pre2", "error im"} {
		if !tp.logs.has("log " + want) {
			t.Errorf("missing %q; logs %v", want, tp.logs.get(""))
		}
	}
	for _, bad := range []string{"ran pre", "imported dep"} {
		if tp.logs.has("log " + bad) {
			t.Errorf("%q: a resource failing SRI was used", bad)
		}
	}
	for _, l := range tp.logs.get("log uncaught") {
		t.Errorf("failed import reported as an exception: %s", l)
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["/pre.js"] != 1 {
		t.Errorf("/pre.js fetched %d times, want 1 (the consumer reuses the failed preload)", counts["/pre.js"])
	}
	if counts["/pre2.js"] != 2 {
		t.Errorf("/pre2.js fetched %d times, want 2 (other metadata: no reuse)", counts["/pre2.js"])
	}
}
