package engine

import (
	"image"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// The browser's error and interstitial pages commit at the real URL but
// never rename it in the profile history nor fetch or report a favicon
// for it (neterror.go historyTitled): a tab the memory governor stopped
// kept "This page used too much memory" as the title of Le Monde in
// history and on the new tab page.
func TestErrorPagesKeepHistoryTitle(t *testing.T) {
	var down atomic.Bool
	var favicons atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			favicons.Add(1)
			http.NotFound(w, r)
			return
		}
		if down.Load() {
			// a connection the server drops: a network error page
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Le Monde.fr</title><p>news`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	defer prof.Close()
	var mu sync.Mutex
	var icons []bool // OnFavicon(non-nil?)
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.OnFavicon = func(img image.Image) { mu.Lock(); icons = append(icons, img != nil); mu.Unlock() }
	})
	u := srv.URL + "/"
	title := func() string { return prof.History().TitleOf(u) }
	docTitle := func() string {
		var s string
		tp.do(func(d *Doc) { s = d.Document().Title() })
		return s
	}

	tp.load(u)
	waitUntil(t, "history title", func() bool { return title() == "Le Monde.fr" })

	// 1. the memory governor stops the tab
	tp.StopOutOfMemory()
	tp.waitFor("out-of-memory page", func(d *Doc) bool { return d.Document().Title() == "This page used too much memory" })
	reSettle(tp)
	if got := title(); got != "Le Monde.fr" {
		t.Errorf("after the out-of-memory page: history title %q", got)
	}
	if got := tp.url(); got != u {
		t.Errorf("out-of-memory page at %q, want %q", got, u)
	}

	// 2. a network error on reload
	tp.load(u) // the site again
	waitUntil(t, "site again", func() bool { return docTitle() == "Le Monde.fr" })
	down.Store(true)
	n0 := favicons.Load()
	mu.Lock()
	icons = nil
	mu.Unlock()
	tp.Reload()
	tp.waitFor("network error page", func(d *Doc) bool {
		return d.ds != nil && d.ds.bf.errorPage && d.Document().Title() != "" && d.Loaded()
	})
	reSettle(tp)
	time.Sleep(100 * time.Millisecond)
	if got := title(); got != "Le Monde.fr" {
		t.Errorf("after a network error page (%q): history title %q", docTitle(), got)
	}
	if n := favicons.Load(); n != n0 {
		t.Errorf("the error page fetched the site's favicon (%d requests)", n-n0)
	}
	mu.Lock()
	for _, on := range icons {
		if on {
			t.Errorf("the error page reported a favicon: %v", icons)
			break
		}
	}
	mu.Unlock()

	// 3. a URL that never loaded: no title recorded for it at all
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL := "http://" + dead.Addr().String() + "/"
	dead.Close()
	tp.load(deadURL)
	reSettle(tp)
	if got := prof.History().TitleOf(deadURL); got != "" {
		t.Errorf("error page title %q recorded for %s", got, deadURL)
	}
	for _, v := range prof.History().Recent(0) {
		if strings.Contains(v.Title, "too much memory") || strings.Contains(v.Title, "connect") {
			t.Errorf("history visit %q has the error page title %q", v.URL, v.Title)
		}
	}
}

// TestDeliveredDocumentRecordsTitle is the control: a delivered document
// still names its URL in history, and view-source does not.
func TestDeliveredDocumentRecordsTitle(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<title>Real title</title>x`})
	prof := profile.OpenInMemory()
	defer prof.Close()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/p")
	waitUntil(t, "title", func() bool { return prof.History().TitleOf(s.URL+"/p") == "Real title" })
	tp.load("view-source:" + s.URL + "/p")
	reSettle(tp)
	if got := prof.History().TitleOf(s.URL + "/p"); got != "Real title" {
		t.Errorf("after view-source: history title %q", got)
	}
}
