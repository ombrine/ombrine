package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/platform"
	"browser/profile"
)

// Inline completion of an address the user typed that redirected
// (wikipedia.org -> www.wikipedia.org in the dogfood report): the typed
// credit follows the redirect, so the destination completes inline, and
// while the input is still within the host the host itself completes.
func TestUIInlineCompletionAfterRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/destination", http.StatusMovedPermanently)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<title>Page %s</title><p>hello`, strings.Trim(r.URL.Path, "/"))
	}))
	defer srv.Close()
	base := strings.TrimPrefix(srv.URL, "http://")
	prof := profile.OpenInMemory()
	h := startBrowse(t, Config{Profile: prof})
	h.typeURL(srv.URL + "/start")
	h.waitTitle("Page destination")
	if _, typed, _ := prof.History().URLInfo(srv.URL + "/destination"); typed != 1 {
		t.Fatalf("typed count of the redirect destination: %d", typed)
	}

	complete := func(input string) (addr string, rows []suggestItem) {
		h.key("l", "l", platform.ModCtrl)
		h.typeText(input)
		waitUntil(t, "dropdown", func() bool {
			var ok bool
			h.call(func() { ok = h.b.suggestOpen() })
			return ok
		})
		h.call(func() {
			addr = string(h.b.addr)
			rows = append(rows, h.b.fx.sugg.items...)
		})
		h.key("Escape", "", 0)
		h.key("Escape", "", 0)
		return
	}
	// a page of the site: completed when the input reaches the path
	addr, rows := complete(base + "/de")
	if addr != base+"/destination" || rows[0].url != srv.URL+"/destination" {
		t.Errorf("path completion: %q, default %q", addr, rows[0].url)
	}
	// within the host: the host completes (not the page under it)
	addr, rows = complete(base[:5])
	if addr != base || rows[0].url != srv.URL+"/" || !rows[0].inline {
		t.Errorf("host completion: %q, default %+v", addr, rows[0])
	}
	h.browseShot("suggest-redirect-host.png")
}
