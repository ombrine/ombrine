package secfetch

import (
	"net/http"
	"strings"
	"testing"

	"browser/netload"
)

// Access-Control-Allow-Methods is matched case-sensitively (Fetch: byte
// equality after "normalize a method" upper-cases only DELETE, GET, HEAD,
// OPTIONS, POST and PUT), fresh and cached, while header names stay
// case-insensitive. A grant of PATCH used to allow a request sent as
// "patch" (G2 of the 2026-12-24 fuzz-gap static review). Each case below
// was checked against Chromium 156, which behaves the same.
func TestPreflightMethodCase(t *testing.T) {
	var aURL string
	b := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", aURL)
		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Methods", r.URL.Query().Get("g"))
			w.Header().Set("Access-Control-Allow-Headers", "X-Custom")
			w.Header().Set("Access-Control-Max-Age", r.URL.Query().Get("ma"))
			return
		}
		w.Write([]byte("ok"))
	})
	a := newSite(t, func(s *site, w http.ResponseWriter, r *http.Request) {})
	aURL = a.URL
	ao := originOf(t, a.URL)
	l := netload.NewLoader()
	try := func(path, method string) error {
		t.Helper()
		_, err := fetch(t, l, Request{URL: mustURL(t, b.URL+path), Method: method, Mode: CORS, Origin: ao})
		return err
	}
	for _, tc := range []struct {
		path, method string
		ok           bool
	}{
		{"/a?g=PATCH", "patch", false},
		{"/b?g=PATCH", "PATCH", true},
		{"/c?g=patch", "patch", true},
		{"/d?g=put", "put", false}, // sent as PUT; "put" grants only "put"
		{"/e?g=PUT", "put", true},
		{"/f?g=Foo", "foo", false},
		{"/h?g=delete", "DELETE", false},
		{"/i?g=GET,%20Patch", "Patch", true},
	} {
		err := try(tc.path, tc.method)
		if tc.ok && err != nil {
			t.Errorf("%s %s: %v", tc.method, tc.path, err)
		}
		if !tc.ok && !IsPolicyError(err) {
			t.Errorf("%s %s: err = %v, want a policy error", tc.method, tc.path, err)
		}
	}
	if b.has("patch /a") || b.has("PUT /d") || b.has("foo /f") {
		t.Errorf("actual request sent after a failed preflight: %v", b.log())
	}

	// Cache: a cached PATCH grant does not cover "patch"; that needs its
	// own preflight, which fails.
	const g = "/g?g=PATCH&ma=600"
	if err := try(g, "PATCH"); err != nil {
		t.Fatal(err)
	}
	if err := try(g, "PATCH"); err != nil {
		t.Fatal(err)
	}
	if err := try(g, "patch"); !IsPolicyError(err) {
		t.Errorf("cached PATCH grant allowed patch: %v", err)
	}
	n := 0
	for _, r := range b.log() {
		if strings.HasPrefix(r, "OPTIONS /g") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d preflights for /g, want 2 (PATCH cached, patch not): %v", n, b.log())
	}
	if b.has("patch /g") {
		t.Errorf("patch sent on a cached PATCH grant")
	}

	// Header names still match case-insensitively, fresh and cached.
	hreq := Request{URL: mustURL(t, b.URL+"/hdr?g=PUT&ma=600"), Method: "PUT", Mode: CORS, Origin: ao,
		Header: http.Header{"X-Custom": {"1"}}, UnsafeHeaders: []string{"x-custom"}}
	for i := 0; i < 2; i++ {
		if _, err := fetch(t, l, hreq); err != nil {
			t.Errorf("header grant X-Custom for x-custom (try %d): %v", i, err)
		}
	}
}
