package engine

import (
	"net/http"
	"strings"
	"testing"
)

// A <link rel=stylesheet> whose load fails still has a sheet, as in
// Chromium (oracle css/link-load-failures, WPT css/cssom/
// stylesheet-same-origin.sub.html "loading error"): an empty one that is
// origin-dirty after a network error or an error status, and error
// fires. A garbage body with a CSS type loads as an empty sheet.
func TestLinkFailedLoadSheet(t *testing.T) {
	page := `<!doctype html><head>
<script>var ev = {}; function on(id, t) { ev[id] = t }</script>
<link id=missing rel=stylesheet href="/missing.css" onload="on(this.id,'load')" onerror="on(this.id,'error')">
<link id=e500 rel=stylesheet href="/e500.css" onload="on(this.id,'load')" onerror="on(this.id,'error')">
<link id=reset rel=stylesheet href="/reset.css" onload="on(this.id,'load')" onerror="on(this.id,'error')">
<link id=garbage rel=stylesheet href="/garbage.css" onload="on(this.id,'load')" onerror="on(this.id,'error')">
</head><body><script>
window.addEventListener('load', function () {
  var out = [];
  ['missing', 'e500', 'reset', 'garbage'].forEach(function (id) {
    var s = document.getElementById(id).sheet, r;
    if (!s) { r = 'null' } else { try { r = 'rules:' + s.cssRules.length } catch (e) { r = e.name } }
    out.push(id + '=' + r + '/' + ev[id]);
  });
  console.log('LF ' + out.join(' '));
});
</script>`
	routes := map[string]reRoute{
		"A/page":        {body: page},
		"A/e500.css":    {ct: "text/css", status: 500, body: `.x { color: red }`},
		"A/garbage.css": {ct: "text/css", body: "HAHAHA THIS IS NOT CSS"},
		"A/reset.css": {fn: func(w http.ResponseWriter, r *http.Request) {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close() // a network error
					return
				}
			}
			w.WriteHeader(500)
		}},
	}
	s := newReSites(t, routes)
	tp := newWebPage(t)
	tp.load(s.A.URL + "/page")
	if !reWait(tp, "LF ") {
		t.Fatalf("no result; logs: %v", tp.logs.get(""))
	}
	got := strings.TrimPrefix(tp.logs.get("log LF ")[0], "log LF ")
	want := "missing=SecurityError/error e500=SecurityError/error reset=SecurityError/error garbage=rules:0/load"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
