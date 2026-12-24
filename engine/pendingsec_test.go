package engine

import (
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// The address bar and the security indicator during a pending
// navigation (navui.go notifyURL, engine/SECURITY.md "Browser UI
// integrity"): a navigation the user started shows its URL while
// pending, with PageSecurity.Pending and the committed document's state
// (no padlock for a URL nothing was delivered from); a navigation the
// page started shows nothing until it commits; the old document stops
// running script at the commit.

// secLog records the (URL, security) pairs of Config.OnSecurity in
// order, and OnURL.
type secLog struct {
	mu    sync.Mutex
	urls  []string
	secs  []PageSecurity
	shown []string // OnURL
}

func (r *secLog) config(c *Config) {
	c.OnSecurity = func(u string, s PageSecurity) {
		r.mu.Lock()
		r.urls, r.secs = append(r.urls, u), append(r.secs, s)
		r.mu.Unlock()
	}
	c.OnURL = func(u string) { r.mu.Lock(); r.shown = append(r.shown, u); r.mu.Unlock() }
}

// last returns the last OnSecurity pair and the last OnURL.
func (r *secLog) last() (u string, s PageSecurity, shown string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.urls); n > 0 {
		u, s = r.urls[n-1], r.secs[n-1]
	}
	if n := len(r.shown); n > 0 {
		shown = r.shown[n-1]
	}
	return
}

// everShown reports whether u was ever reported to the address bar.
func (r *secLog) everShown(u string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.shown {
		if s == u {
			return true
		}
	}
	for _, s := range r.urls {
		if s == u {
			return true
		}
	}
	return false
}

func TestPendingNavigationSecurityState(t *testing.T) {
	const slow = 900 * time.Millisecond
	s := newServer(t, map[string]string{
		"/a": `<title>A</title><a id=l href="/slow-link">go</a>
<script>var n = 0; setInterval(function(){ n++; console.log('tick ' + n) }, 15)</script>`,
		"/slow-typed": "delay:" + slow.String() + "\n<title>typed</title>",
		"/slow-link":  "delay:" + slow.String() + "\n<title>link</title>",
		"/slow-loc":   "delay:" + slow.String() + "\n<title>loc</title>",
	})
	rec := &secLog{}
	tp := newWebPage(t, rec.config)
	a := s.URL + "/a"
	ticks := func() int { return len(tp.logs.get("log tick ")) }

	// 1. typed URL: shown while pending, never with a delivered state
	tp.load(a)
	waitUntil(t, "a committed", func() bool { _, _, sh := rec.last(); return sh == a })
	typed := s.URL + "/slow-typed"
	tp.Navigate(typed)
	waitUntil(t, "typed URL shown", func() bool { _, _, sh := rec.last(); return sh == typed })
	u, sec, _ := rec.last()
	want := PageSecurity{Pending: true, Committed: CommittedDoc{URL: a}}
	if u != typed || sec != want {
		t.Errorf("typed, pending: security (%q, %+v), want (%q, %+v)", u, sec, typed, want)
	}
	// the old document is still on screen and running meanwhile
	n0 := ticks()
	time.Sleep(150 * time.Millisecond)
	if ticks() == n0 {
		t.Errorf("old document stopped before the commit")
	}
	tp.waitFor("typed commit", func(d *Doc) bool { return d.URL() == typed && d.Loaded() })
	tp.idle()
	if u, sec, sh := rec.last(); u != typed || sec != (PageSecurity{}) || sh != typed {
		t.Errorf("typed, committed: (%q, %+v) shown %q, want the delivered state", u, sec, sh)
	}
	// the old document runs no script after the commit
	n1 := ticks()
	time.Sleep(200 * time.Millisecond)
	if n2 := ticks(); n2 != n1 {
		t.Errorf("old document ran %d timer callbacks after the commit", n2-n1)
	}

	// 2. link click: page-initiated, nothing shown before the commit
	for _, c := range []struct {
		name, path string
		start      func()
	}{
		{"link click", "/slow-link", func() { tp.click("l") }},
		{"location.href", "/slow-loc", func() { tp.Eval(`location.href = '/slow-loc'`) }},
	} {
		tp.load(a)
		waitUntil(t, c.name+": a committed", func() bool { _, _, sh := rec.last(); return sh == a })
		target := s.URL + c.path
		c.start()
		// the request is out (the server sleeps), the old page is shown
		waitUntil(t, c.name+": request sent", func() bool {
			for _, r := range s.requests() {
				if strings.HasSuffix(r, c.path) {
					return true
				}
			}
			return false
		})
		time.Sleep(200 * time.Millisecond)
		if rec.everShown(target) {
			t.Errorf("%s: pending page-initiated URL reported to the address bar", c.name)
		}
		if u, sec, sh := rec.last(); u != a || sec != (PageSecurity{}) || sh != a {
			t.Errorf("%s, pending: (%q, %+v) shown %q, want the committed %q", c.name, u, sec, sh, a)
		}
		n0 := ticks()
		time.Sleep(60 * time.Millisecond)
		if ticks() == n0 {
			t.Errorf("%s: old document stopped before the commit", c.name)
		}
		tp.waitFor(c.name+" commit", func(d *Doc) bool { return d.URL() == target && d.Loaded() })
		tp.idle()
		if u, sec, sh := rec.last(); u != target || sec != (PageSecurity{}) || sh != target {
			t.Errorf("%s, committed: (%q, %+v) shown %q", c.name, u, sec, sh)
		}
		n1 := ticks()
		time.Sleep(200 * time.Millisecond)
		if n2 := ticks(); n2 != n1 {
			t.Errorf("%s: old document ran %d timer callbacks after the commit", c.name, n2-n1)
		}
	}
}

// TestPendingNavigationFromErrorPage: the committed state carried with a
// pending URL is the error page's (no padlock for it either).
func TestPendingNavigationFromErrorPage(t *testing.T) {
	s := newServer(t, map[string]string{"/slow": "delay:800ms\n<title>slow</title>"})
	rec := &secLog{}
	tp := newTestPage(t, false, rec.config)
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL := "http://" + dead.Addr().String() + "/"
	dead.Close()
	tp.load(deadURL)
	if u, sec, _ := rec.last(); u != deadURL || !sec.ErrorPage || sec.Pending {
		t.Fatalf("error page: (%q, %+v)", u, sec)
	}
	tp.Navigate(s.URL + "/slow")
	waitUntil(t, "pending shown", func() bool { _, _, sh := rec.last(); return sh == s.URL+"/slow" })
	_, sec, _ := rec.last()
	if want := (PageSecurity{Pending: true, Committed: CommittedDoc{URL: deadURL, ErrorPage: true}}); sec != want {
		t.Errorf("pending over an error page: %+v, want %+v", sec, want)
	}
	tp.Stop()
	waitUntil(t, "reverted", func() bool {
		u, sec, sh := rec.last()
		return sh == deadURL && u == deadURL && sec.ErrorPage && !sec.Pending
	})
}

// TestPendingURLOfScriptablePopupHidden: the first navigation of a tab
// opened by a page shows its URL while pending only if the opener cannot
// script the tab's initial document.
func TestPendingURLOfScriptablePopupHidden(t *testing.T) {
	u, _ := url.Parse("https://bank.example/")
	n := &pendingNav{req: navRequest{openerTab: true}, u: u}
	if !n.shownWhilePending(false) {
		t.Errorf("noopener tab: pending URL hidden")
	}
	if n.shownWhilePending(true) {
		t.Errorf("tab whose opener holds its window: pending URL shown")
	}
	b := &pendingNav{req: navRequest{userTyped: true}, u: u}
	if !b.shownWhilePending(true) {
		t.Errorf("typed URL hidden")
	}
	pg := &pendingNav{req: navRequest{pageInit: true}, u: u}
	if pg.shownWhilePending(false) {
		t.Errorf("page-initiated URL shown")
	}
}

// TestPendingNavigationInNewTab: a new tab's initial empty document is
// not a document to describe: Committed is the zero value.
func TestPendingNavigationInNewTab(t *testing.T) {
	s := newServer(t, map[string]string{"/slow": "delay:800ms\n<title>slow</title>"})
	rec := &secLog{}
	tp := newTestPage(t, false, rec.config)
	tp.Navigate(s.URL + "/slow")
	waitUntil(t, "pending shown", func() bool { _, _, sh := rec.last(); return sh == s.URL+"/slow" })
	if _, sec, _ := rec.last(); sec != (PageSecurity{Pending: true}) {
		t.Errorf("pending in a new tab: %+v, want Pending with no committed document", sec)
	}
	tp.waitFor("commit", func(d *Doc) bool { return d.URL() == s.URL+"/slow" && d.Loaded() })
	tp.idle()
	if u, sec, _ := rec.last(); u != s.URL+"/slow" || sec != (PageSecurity{}) {
		t.Errorf("committed: (%q, %+v)", u, sec)
	}
}
