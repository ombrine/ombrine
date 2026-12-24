package engine

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

// location.reload() is a document-initiated navigation: Fetch Metadata
// says same-origin without Sec-Fetch-User and the document is the
// Referer (as in Chromium); the reload button stays browser-initiated
// (Sec-Fetch-Site: none, Sec-Fetch-User: ?1). Bot checks compare these
// headers with what the page did (Cloudflare's challenge page reloads
// itself once the clearance cookie is set).
func TestLocationReloadFetchMetadata(t *testing.T) {
	var n atomic.Int32
	sites := newReSites(t, map[string]reRoute{
		"A/page": {fn: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			if n.Add(1) == 1 {
				fmt.Fprint(w, `<title>first</title><script>setTimeout(function(){ location.reload() }, 10)</script>`)
				return
			}
			fmt.Fprint(w, `<title>again</title>`)
		}},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/page")
	waitUntil(t, "script reload", func() bool { return len(sites.seen("A", "GET", "/page")) >= 2 })
	reSettle(tp)
	tp.Reload() // the reload button
	waitUntil(t, "button reload", func() bool { return len(sites.seen("A", "GET", "/page")) >= 3 })
	got := sites.seen("A", "GET", "/page")
	type meta struct{ site, user, ref string }
	m := func(i int) meta {
		h := got[i].hdr
		return meta{h.Get("Sec-Fetch-Site"), h.Get("Sec-Fetch-User"), h.Get("Referer")}
	}
	if g, w := m(0), (meta{"none", "?1", ""}); g != w {
		t.Errorf("typed navigation: %+v, want %+v", g, w)
	}
	if g, w := m(1), (meta{"same-origin", "", sites.A.URL + "/page"}); g != w {
		t.Errorf("location.reload(): %+v, want %+v", g, w)
	}
	if g := m(2); g.site != "none" || g.user != "?1" {
		t.Errorf("reload button: %+v, want browser-initiated", g)
	}
}
