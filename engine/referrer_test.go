package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Referrer policy end-to-end tests (referrer.go): a loopback server
// records the Referer header of every request by its "k" query
// parameter; 127.0.0.1 and localhost are two origins of it.

type refServer struct {
	*httptest.Server
	cross string // the same server as another origin (localhost)
	mu    sync.Mutex
	ref   map[string]string // k → Referer ("-" if the request had none)
	pages map[string]refPage
}

type refPage struct {
	hdr  map[string]string
	body string
}

func newRefServer(t *testing.T, pages map[string]refPage) *refServer {
	s := &refServer{ref: map[string]string{}, pages: pages}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if k := q.Get("k"); k != "" {
			v := r.Header.Get("Referer")
			if v == "" {
				v = "-"
			}
			s.mu.Lock()
			s.ref[k] = v
			s.mu.Unlock()
		}
		if to := q.Get("to"); to != "" {
			if rp := q.Get("rp"); rp != "" {
				w.Header().Set("Referrer-Policy", rp)
			}
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		p, ok := s.pages[r.URL.Path]
		if ok {
			for k, v := range p.hdr {
				w.Header().Set(k, v)
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".png"):
			w.Header().Set("Content-Type", "image/gif")
			w.Write([]byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"))
		case strings.HasSuffix(r.URL.Path, ".js"):
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(p.body))
		case strings.HasSuffix(r.URL.Path, ".css"):
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(p.body))
		case ok:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(p.body))
		default:
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("ok"))
		}
	}))
	s.cross = strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	t.Cleanup(s.Close)
	return s
}

// referer returns the Referer recorded for k ("" if no such request).
func (s *refServer) referer(k string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ref[k]
}

// expect checks the recorded Referers; values are written with SELF for
// the 127.0.0.1 origin ("-": no Referer header, "": no request).
func (s *refServer) expect(t *testing.T, want map[string]string) {
	t.Helper()
	for k, w := range want {
		w = strings.ReplaceAll(w, "SELF", s.URL)
		if got := s.referer(k); got != w {
			t.Errorf("%s: Referer %q, want %q", k, got, w)
		}
	}
}

func (tp *testPage) waitRef(s *refServer, keys ...string) {
	tp.t.Helper()
	tp.waitFor("requests "+strings.Join(keys, ","), func(*Doc) bool {
		for _, k := range keys {
			if s.referer(k) == "" {
				return false
			}
		}
		return true
	})
}

// The default policy is strict-origin-when-cross-origin for every kind
// of request; element attributes and fetch()'s referrerPolicy override
// it.
func TestReferrerDefaultAndElementPolicies(t *testing.T) {
	var s *refServer
	s = newRefServer(t, map[string]refPage{
		"/p": {body: `<!doctype html><head><link rel=stylesheet href="/c.css?k=css"><link rel=stylesheet referrerpolicy=no-referrer href="/c2.css?k=css-noref"></head><body>
<img src="/i.png?k=img"><img referrerpolicy="no-referrer" src="/i2.png?k=img-noref"><img id=late src="/i3.png?k=img-pre">
<script src="/s.js?k=script"></script><script referrerpolicy="origin" src="/s2.js?k=script-origin"></script>
<iframe src="/f?k=frame"></iframe><iframe referrerpolicy="no-referrer" src="/f?k=frame-noref"></iframe>
<script>
var X = location.origin.replace("127.0.0.1", "localhost");
var i = new Image(); i.src = X + "/i4.png?k=img-cross";
var j = new Image(); j.referrerPolicy = "unsafe-url"; j.src = X + "/i5.png?k=img-cross-unsafe";
fetch("/x?k=fetch"); fetch(X + "/x?k=fetch-cross"); fetch(X + "/x?k=fetch-cross-unsafe", {referrerPolicy: "unsafe-url"});
fetch("/x?k=fetch-noref", {referrer: ""});
var x = new XMLHttpRequest(); x.open("GET", X + "/x?k=xhr-cross"); x.send();
document.getElementById("late").setAttribute("referrerpolicy", "BOGUS");
</script>`},
		"/s.js":  {body: ``},
		"/s2.js": {body: ``},
		"/f":     {body: `<p>frame`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	keys := []string{"css", "css-noref", "img", "img-noref", "script", "script-origin", "frame", "frame-noref", "img-cross",
		"img-cross-unsafe", "fetch", "fetch-cross", "fetch-cross-unsafe", "fetch-noref", "xhr-cross"}
	tp.waitRef(s, keys...)
	full := "SELF/p?q=1"
	s.expect(t, map[string]string{
		"css": full, "css-noref": "-", "img": full, "img-noref": "-", "script": full, "script-origin": "SELF/",
		"frame": full, "frame-noref": "-", "img-cross": "SELF/", "img-cross-unsafe": full, "fetch": full,
		"fetch-cross": "SELF/", "fetch-cross-unsafe": full, "fetch-noref": "-", "xhr-cross": "SELF/",
	})
}

// The Referrer-Policy header of the document is the default of all its
// requests, a <meta name=referrer> inserted later replaces it, and the
// policy is per document: a frame without a header uses the default.
func TestReferrerDocumentPolicy(t *testing.T) {
	s := newRefServer(t, map[string]refPage{
		"/p": {hdr: map[string]string{"Referrer-Policy": "unsafe-url, no-referrer, bogus"}, body: `<!doctype html><body>
<img src="/i.png?k=img"><script src="/s.js?k=script"></script><iframe src="/f?k=frame"></iframe>
<img referrerpolicy="origin" src="/i2.png?k=img-origin">
<script>
fetch("/x?k=fetch"); fetch("/x?k=fetch-origin", {referrerPolicy: "origin"});
var X = location.origin.replace("127.0.0.1", "localhost");
var w = new Worker(URL.createObjectURL(new Blob(['fetch("' + X + '/x?k=blob-worker")'], {type: "text/javascript"})));
</script>`},
		"/s.js": {body: `var m = document.createElement("meta"); m.name = "referrer"; m.content = "always"; document.head.appendChild(m);
fetch("/x?k=after-meta"); m.remove(); fetch("/x?k=after-remove");
var m2 = document.createElement("meta"); m2.name = "referrer"; m2.content = "nonsense"; document.head.appendChild(m2);
fetch("/x?k=after-invalid");
m.content = "never"; document.head.appendChild(m); fetch("/x?k=after-reinsert");`},
		"/f": {body: `<script>fetch("/x?k=frame-fetch")</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	tp.waitRef(s, "img", "script", "frame", "img-origin", "fetch", "fetch-origin", "after-meta", "after-remove",
		"after-invalid", "after-reinsert", "frame-fetch", "blob-worker")
	s.expect(t, map[string]string{
		"blob-worker": "-", "img": "-", "script": "-", "frame": "-", "img-origin": "SELF/", "fetch": "-", "fetch-origin": "SELF/",
		"after-meta": "SELF/p?q=1", "after-remove": "SELF/p?q=1", "after-invalid": "SELF/p?q=1", "after-reinsert": "-",
		"frame-fetch": "SELF/f?k=frame",
	})
}

// document.referrer of a navigated document is the Referer its
// navigation request carried, after the policy of every redirect hop.
func TestReferrerDocumentReferrer(t *testing.T) {
	s := newRefServer(t, map[string]refPage{
		"/p": {body: `<!doctype html><body><iframe id=a></iframe><iframe id=b></iframe><iframe id=c referrerpolicy=unsafe-url></iframe>
<script>
var X = location.origin.replace("127.0.0.1", "localhost");
document.getElementById("a").src = X + "/f?k=cross";
document.getElementById("b").src = "/r?k=hop1&rp=origin&to=" + encodeURIComponent("/f?k=redirected");
document.getElementById("c").src = "/r?k=hop2&to=" + encodeURIComponent(X + "/r?k=hop3&to=" + encodeURIComponent(location.origin + "/f?k=back"));
</script>`},
		"/f": {body: `<script>console.log("DOCREF " + new URLSearchParams(location.search).get("k") + " " + document.referrer)</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	tp.waitRef(s, "cross", "redirected", "back")
	tp.waitFor("frames", func(*Doc) bool { return len(tp.logs.get("log DOCREF ")) == 3 })
	full := s.URL + "/p?q=1"
	s.expect(t, map[string]string{"cross": "SELF/", "hop1": full, "redirected": "SELF/", "hop2": full, "hop3": full, "back": full})
	for _, w := range []string{"cross " + s.URL + "/", "redirected " + s.URL + "/", "back " + full} {
		if !tp.logs.has("log DOCREF " + w) {
			t.Errorf("missing document.referrer %q; got %v", w, tp.logs.get("log DOCREF "))
		}
	}
	if got := s.referer("hop3"); got != full {
		t.Errorf("hop3 %q", got)
	}
}

// Links and areas: rel=noreferrer wins over referrerpolicy; Chromium
// ignores rel=noreferrer on forms (the document's policy applies).
func TestReferrerNavigations(t *testing.T) {
	s := newRefServer(t, map[string]refPage{
		"/p": {hdr: map[string]string{"Referrer-Policy": "origin"}, body: `<!doctype html><body>
<iframe name=t1></iframe><iframe name=t2></iframe><iframe name=t3></iframe><iframe name=t4></iframe><iframe name=t5></iframe>
<a id=a1 rel="nofollow noreferrer" referrerpolicy="unsafe-url" target=t1 href="/f?k=a-noreferrer">a</a>
<a id=a2 referrerpolicy="unsafe-url" target=t2 href="/f?k=a-unsafe">b</a>
<a id=a3 target=t3 href="/f?k=a-doc">c</a>
<map name=m><area id=ar referrerpolicy="no-referrer" target=t4 href="/f?k=area" shape=rect coords="0,0,1,1"></map>
<form id=fm rel=noreferrer target=t5 action="/f"><input type=hidden name=k value=form></form>
<script>
for (var id of ["a1", "a2", "a3", "ar"]) document.getElementById(id).click();
document.getElementById("fm").submit();
</script>`},
		"/f": {body: `<p>frame`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	tp.waitRef(s, "a-noreferrer", "a-unsafe", "a-doc", "area", "form")
	s.expect(t, map[string]string{"a-noreferrer": "-", "a-unsafe": "SELF/p?q=1", "a-doc": "SELF/", "area": "-", "form": "SELF/"})
}

// srcdoc and about:blank documents inherit the policy of their parent
// (creator); a worker gets the Referrer-Policy of its script response.
func TestReferrerInheritance(t *testing.T) {
	s := newRefServer(t, map[string]refPage{
		"/p": {hdr: map[string]string{"Referrer-Policy": "no-referrer"}, body: `<!doctype html><body>
<iframe srcdoc="<img src='/i.png?k=srcdoc-img'><script>fetch('/x?k=srcdoc-fetch')</script>"></iframe>
<iframe id=b></iframe>
<script>
var b = document.getElementById("b").contentWindow;
b.fetch(location.origin + "/x?k=blank-fetch");
new Worker("/w.js");
new Worker("/w2.js");
</script>`},
		"/w.js":  {hdr: map[string]string{"Referrer-Policy": "unsafe-url"}, body: `fetch(location.origin.replace("127.0.0.1", "localhost") + "/x?k=worker-own")`},
		"/w2.js": {body: `fetch(location.origin.replace("127.0.0.1", "localhost") + "/x?k=worker-default")`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p?q=1")
	tp.waitRef(s, "srcdoc-img", "srcdoc-fetch", "blank-fetch", "worker-own", "worker-default")
	s.expect(t, map[string]string{"srcdoc-img": "-", "srcdoc-fetch": "-", "blank-fetch": "-",
		"worker-own": "SELF/w.js", "worker-default": "SELF/"})
}

func TestElemRefPolicy(t *testing.T) {
	for _, c := range []struct{ v, want string }{
		{"no-referrer", "no-referrer"}, {"ORIGIN", "origin"}, {" origin", ""}, {"origin, unsafe-url", ""},
		{"never", ""}, {"", ""}, {"unsafe-url", "unsafe-url"},
	} {
		if got := attrRefPolicy(c.v); got != c.want {
			t.Errorf("attrRefPolicy(%q) = %q, want %q", c.v, got, c.want)
		}
	}
	for _, c := range []struct{ rel, tok string }{{"noopener noreferrer", "noreferrer"}, {"\tNoReferrer\n", "noreferrer"}} {
		if !hasRelToken(c.rel, c.tok) {
			t.Errorf("hasRelToken(%q, %q)", c.rel, c.tok)
		}
	}
	if hasRelToken("noreferrerx", "noreferrer") {
		t.Error("prefix matched")
	}
}
