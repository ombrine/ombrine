package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTUIInitialFocusSkipsCurrent: a page starts on its first link,
// lynx style, but not on a link marked aria-current="page" (a nav's item
// for the page itself); the keys still reach it. A page whose only link
// is the current one starts with none selected.
func TestTUIInitialFocusSkipsCurrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<!doctype html><title>Nav</title><nav><a href="/" aria-current="page">Selfpage</a> <a href="/other">Otherpage</a></nav><p>Body text.</p>`)
		case "/only":
			io.WriteString(w, `<!doctype html><title>Only</title><nav><a href="/only" aria-current="page">Lonelink</a></nav><p>Only text.</p>`)
		}
	}))
	t.Cleanup(srv.Close)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("Body text.")
	r.waitRev("Otherpage")
	if rev := r.ft.emu.reversed(1, r.ft.rows-1); strings.Contains(rev, "Selfpage") {
		t.Fatalf("initial focus on the aria-current link: %q", rev)
	}
	r.ft.send(keyLeft)
	r.waitRev("Selfpage")

	r2 := startTUI(t, srv.URL+"/only", 80, 24)
	r2.waitText("Only text.")
	if rev := r2.ft.emu.reversed(1, r2.ft.rows-1); strings.Contains(rev, "Lonelink") {
		t.Fatalf("initial focus on the only, aria-current link: %q", rev)
	}
}
