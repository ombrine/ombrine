package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/profile"
)

// RestoreHistory (session restore, memory saver): the restored entries
// come back with Back/Forward, the current entry loads, and neither the
// restore nor traversals add visits to the profile's history.
func TestRestoreHistory(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>Page A</title><body>a</body>`,
		"/b": `<title>Page B</title><body>b</body>`,
		"/c": `<title>Page C</title><body>c</body>`,
	})
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.RestoreHistory([]SessionEntry{
		{URL: s.URL + "/a", Title: "Page A"},
		{URL: "javascript:alert(1)"}, // never restored
		{URL: s.URL + "/b", Title: "Page B"},
		{URL: s.URL + "/c", Title: "Page C"},
	}, 2)
	tp.waitFor("restored entry", func(d *Doc) bool { return d.URL() == s.URL+"/b" && d.Loaded() })
	var entries []SessionEntry
	cur := -1
	done := make(chan struct{})
	tp.SessionHistory(func(es []SessionEntry, c int) { entries, cur = es, c; close(done) })
	<-done
	if len(entries) != 3 || cur != 1 || entries[0].URL != s.URL+"/a" || entries[2].URL != s.URL+"/c" {
		t.Fatalf("session history %+v current %d", entries, cur)
	}
	tp.Back()
	tp.waitFor("back", func(d *Doc) bool { return d.URL() == s.URL+"/a" && d.Loaded() })
	tp.Forward()
	tp.waitFor("forward", func(d *Doc) bool { return d.URL() == s.URL+"/b" && d.Loaded() })
	tp.idle()
	if n := prof.History().Len(); n != 0 {
		t.Fatalf("restore recorded %d visits: %+v", n, prof.History().Visits())
	}
}

// A typed address that the server redirects: the typed mark follows the
// redirect to the URL that is recorded (Chromium's redirect chains).
func TestRecordVisitRedirectTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/home", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Home</title>home`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	prof.History().MarkTyped(srv.URL + "/")
	tp.load(srv.URL)
	if v, typed, _ := prof.History().URLInfo(srv.URL + "/home"); v != 1 || typed != 1 {
		t.Fatalf("destination: %d visits, typed %d", v, typed)
	}
	if v, _, _ := prof.History().URLInfo(srv.URL + "/"); v != 0 {
		t.Fatalf("redirect source recorded: %d visits", v)
	}
}

// SessionHistoryNow answers while the page's event loop is busy (the
// browser's back/forward menu must not wait for a long script, and an
// Escape meant for the menu must not reach the page as "stop script").
func TestSessionHistoryBusyLoop(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<title>Page A</title><body>a</body>`,
		"/b": `<title>Page B</title><body>b</body>`,
	})
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/a")
	tp.load(s.URL + "/b")
	release := make(chan struct{})
	busy := make(chan struct{})
	go tp.Do(context.Background(), func(d *Doc) { close(busy); <-release })
	<-busy
	defer close(release)
	done := make(chan struct{})
	var entries []SessionEntry
	cur := -1
	go func() { entries, cur = tp.SessionHistoryNow(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SessionHistoryNow waited for the busy event loop")
	}
	if len(entries) != 2 || cur != 1 || entries[0].URL != s.URL+"/a" || entries[0].Title != "Page A" ||
		entries[1].URL != s.URL+"/b" || entries[1].Title != "Page B" {
		t.Fatalf("session history %+v current %d", entries, cur)
	}
}
