package secfetch

import (
	"net/http"
	"strings"
	"testing"

	"browser/internal/origin"
	"browser/netload"
)

// The preflight cache is the profile's (the loader's NetworkState) and is
// partitioned like the network state: an embed on two top-level sites,
// two profiles and opaque origins never share a cached preflight.
func TestPreflightCacheIsolation(t *testing.T) {
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Methods", "PUT")
			w.Header().Set("Access-Control-Allow-Headers", "x-custom")
			w.Header().Set("Access-Control-Max-Age", "600")
			return
		}
		w.Write([]byte("ok"))
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {})
	count := func() int {
		n := 0
		for _, r := range b.log() {
			if strings.HasPrefix(r, "OPTIONS /res") {
				n++
			}
		}
		return n
	}
	put := func(l *netload.Loader, top string, o origin.Origin) {
		t.Helper()
		req := Request{URL: mustURL(t, b.URL+"/res"), Method: "PUT", Mode: CORS, Origin: o, Initiator: mustURL(t, a.URL+"/"),
			Header: http.Header{"X-Custom": {"1"}}, UnsafeHeaders: []string{"x-custom"}}
		if top != "" {
			req.TopLevel = mustURL(t, top)
		}
		if _, err := fetch(t, l, req); err != nil {
			t.Fatal(err)
		}
	}
	ao := originOf(t, a.URL)
	l := netload.NewLoader()
	put(l, "http://site-a.test/", ao)
	put(l, "http://site-a.test/", ao)
	if n := count(); n != 1 {
		t.Fatalf("%d preflights in one partition, want 1 (cached)", n)
	}
	put(l, "http://site-b.test/", ao)
	if n := count(); n != 2 {
		t.Errorf("the embed on another top-level site reused the preflight (%d OPTIONS)", n)
	}
	// another profile (container, private window): its own NetworkState
	other := netload.NewLoader()
	put(other, "http://site-a.test/", ao)
	if n := count(); n != 3 {
		t.Errorf("another profile reused the preflight (%d OPTIONS)", n)
	}
	// clearing site data (NetworkState.Clear) forgets it
	l.Net.Clear()
	put(l, "http://site-a.test/", ao)
	if n := count(); n != 4 {
		t.Errorf("preflight kept after NetworkState.Clear (%d OPTIONS)", n)
	}
	// opaque origins are never cached
	put(l, "http://site-a.test/", origin.NewOpaque())
	put(l, "http://site-a.test/", origin.NewOpaque())
	if n := count(); n != 6 {
		t.Errorf("opaque-origin preflight cached (%d OPTIONS, want 6)", n)
	}
}
