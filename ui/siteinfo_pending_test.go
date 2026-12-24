package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

// A navigation that has not committed (engine.PageSecurity.Pending):
// no padlock for its URL, no reader or translation chip, and the site
// information describes the document still on screen.
func TestSecSiteKindPending(t *testing.T) {
	const old, next = "https://old.example/", "https://bank.example/"
	pending := func(c engine.CommittedDoc) tabSec {
		return tabSec{url: next, state: engine.PageSecurity{Pending: true, Committed: c}}
	}
	for _, c := range []struct {
		url  string
		sec  tabSec
		want siteKind
	}{
		{next, pending(engine.CommittedDoc{URL: old}), sitePending},
		{next, pending(engine.CommittedDoc{}), sitePending},
		// the committed document's own state, as the popup sees it
		{old, pending(engine.CommittedDoc{URL: old}), siteSecure},
		{old, pending(engine.CommittedDoc{URL: old, ErrorPage: true}), siteError},
		{old, pending(engine.CommittedDoc{URL: old, ErrorPage: true, CertError: true}), siteInsecure},
		// http keeps its warning
		{"http://bank.example/", tabSec{url: "http://bank.example/", state: engine.PageSecurity{Pending: true}}, siteInsecure},
	} {
		tb := &tab{url: c.url, sec: c.sec}
		if got := tabSiteKind(tb); got != c.want {
			t.Errorf("%s %+v: kind %v, want %v", c.url, c.sec, got, c.want)
		}
	}
	tb := &tab{url: next, sec: pending(engine.CommittedDoc{URL: old})}
	if !tabPending(tb) || tabDocURL(tb) != old {
		t.Errorf("pending: tabPending %v, tabDocURL %q", tabPending(tb), tabDocURL(tb))
	}
	tb = &tab{url: next, sec: pending(engine.CommittedDoc{})}
	if tabDocURL(tb) != next {
		t.Errorf("pending in a new tab: tabDocURL %q", tabDocURL(tb))
	}
	tb = &tab{url: old, sec: tabSec{url: old}}
	if tabPending(tb) || tabDocURL(tb) != old {
		t.Errorf("committed: tabPending %v, tabDocURL %q", tabPending(tb), tabDocURL(tb))
	}
}

// TestAddressBarPendingTypedURL drives the browser: a typed URL whose
// server is slow is shown with the pending state, the site information
// popup describes the old page, the reader button is hidden; after the
// commit everything follows the new document.
func TestAddressBarPendingTypedURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/slow" {
			time.Sleep(1500 * time.Millisecond)
			fmt.Fprint(w, "<title>slow</title>slow")
			return
		}
		fmt.Fprint(w, `<title>old</title><article><h1>Old article</h1>`+strings.Repeat("<p>"+strings.Repeat("Long readable text of the old article. ", 20)+"</p>", 12)+`</article>`)
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	defer prof.Close()
	old, slow := srv.URL+"/old", srv.URL+"/slow"
	h := startBrowse(t, Config{Profile: prof, Home: old})
	state := func() (url string, pending bool, doc string, reader bool, title string) {
		h.call(func() {
			tb := h.b.cur()
			url, pending, doc, reader, title = tb.url, tabPending(tb), tabDocURL(tb), h.b.readerShown(), tb.title
		})
		return
	}
	waitUI(t, "old page", func() bool { u, _, _, _, ti := state(); return u == old && ti == "old" })
	h.call(func() { h.b.navigateInput(h.b.cur(), slow) })
	waitUI(t, "pending URL shown", func() bool { u, p, _, _, _ := state(); return u == slow && p })
	u, p, doc, reader, _ := state()
	if u != slow || !p || doc != old || reader {
		t.Errorf("pending: url %q pending %v doc %q reader %v", u, p, doc, reader)
	}
	var popURL string
	h.call(func() {
		h.b.openPopup(popupSiteInfo, false)
		popURL = h.b.pop.url
		h.b.closePopup()
	})
	if popURL != old {
		t.Errorf("site information while pending describes %q, want the page on screen %q", popURL, old)
	}
	waitUI(t, "commit", func() bool { _, p, _, _, ti := state(); return ti == "slow" && !p })
	if u, p, doc, _, _ := state(); u != slow || p || doc != slow {
		t.Errorf("committed: url %q pending %v doc %q", u, p, doc)
	}
}

func waitUI(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}
