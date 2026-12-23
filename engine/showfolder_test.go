package engine

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"browser/netload"
)

// "Show in folder" on about:downloads when no file manager can be
// reached: the page says so and the folder's file: listing opens in a new
// tab, a navigation the policy allows from about:downloads only.
func TestShowInFolderFallbackOpensFolder(t *testing.T) {
	srv := downloadServer(t, nil)
	m, dir := newDownloadManager(t)
	var mu sync.Mutex
	var reqs []NewTabRequest
	tp := newTestPage(t, false, func(c *Config) {
		c.Downloads = m
		c.OnNewTab = func(r NewTabRequest) { mu.Lock(); reqs = append(reqs, r); mu.Unlock() }
	})
	tp.load(srv.URL + "/file.zip")
	it := waitDownloads(t, m, 1)[0]
	var msg string
	tp.do(func(d *Doc) { msg = d.ds.p.showFolderFallback(m, it.ID, errors.New("shell: no file manager")) })
	want := netload.FilePathToURL(filepath.Dir(it.Path))
	mu.Lock()
	got := append([]NewTabRequest(nil), reqs...)
	mu.Unlock()
	if len(got) != 1 || got[0].URL != want || got[0].Initiator != "about:downloads" {
		t.Fatalf("new tab requests %+v, want %s", got, want)
	}
	if !strings.Contains(msg, "No file manager") || !strings.Contains(msg, canonicalDir(dir)) {
		t.Errorf("message %q", msg)
	}
	// the tab the UI opens for it loads the listing
	tab := newTestPage(t, false)
	tab.NavigateFrom(got[0].URL, got[0].Initiator)
	tab.idle()
	tab.waitFor("folder listing", func(d *Doc) bool { return strings.HasPrefix(d.Document().Title(), "Index of") })
	// a web page cannot do the same
	web := newTestPage(t, false)
	web.load(srv.URL + "/doc.txt")
	web.NavigateFrom(got[0].URL, srv.URL+"/doc.txt")
	web.idle()
	if u := web.url(); strings.HasPrefix(u, "file:") {
		t.Errorf("a web initiator opened %s", u)
	}
}
