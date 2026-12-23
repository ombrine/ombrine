package netload

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestThirdPartyCookieBlocking(t *testing.T) {
	tp := mustURL(t, "https://tracker.example/pixel")
	top := mustURL(t, "https://news.example/")
	cross := CookieContext{SiteForCookies: top}
	first := CookieContext{SiteForCookies: mustURL(t, "https://www.tracker.example/")}
	none := &http.Cookie{Name: "id", Value: "1", SameSite: http.SameSiteNoneMode, Secure: true}

	var block atomic.Bool
	j := NewCookieJar()
	j.SetThirdPartyBlocker(block.Load)

	// off: a SameSite=None cookie works in a third-party context
	j.SetCookiesFromResponse(tp, []*http.Cookie{none}, cross)
	if got := j.CookieHeader(tp, cross); got != "id=1" {
		t.Fatalf("blocking off: third-party cookie header %q", got)
	}

	block.Store(true)
	if got := j.CookieHeader(tp, cross); got != "" {
		t.Fatalf("blocking on: third-party request sent %q", got)
	}
	j.SetCookiesFromResponse(tp, []*http.Cookie{{Name: "new", Value: "2", SameSite: http.SameSiteNoneMode, Secure: true}}, cross)
	if got := j.CookieHeader(tp, first); got != "id=1" {
		t.Fatalf("blocking on: third-party Set-Cookie stored or first-party lost: %q", got)
	}
	// document.cookie of a cross-site frame (webapi passes a null site)
	null := &url.URL{Scheme: "data", Opaque: "cross-site"}
	if got := j.DocumentCookie(tp, null); got != "" {
		t.Fatalf("third-party document.cookie sees %q", got)
	}
	if j.SetDocumentCookie(tp, null, "js=1; SameSite=None; Secure") {
		t.Fatal("third-party document.cookie set a cookie")
	}
	// first-party contexts are unaffected
	if got := j.DocumentCookie(tp, tp); got != "id=1" {
		t.Fatalf("first-party document.cookie %q", got)
	}
	if !j.SetDocumentCookie(tp, tp, "fp=1") {
		t.Fatal("first-party document.cookie refused")
	}
	// a cross-site top-level navigation is first-party for the target
	nav := CookieContext{SiteForCookies: top, TopLevelNav: true}
	if got := j.CookieHeader(tp, nav); got != "id=1; fp=1" {
		t.Fatalf("top-level navigation cookie header %q", got)
	}
	j.SetCookiesFromResponse(tp, []*http.Cookie{{Name: "navset", Value: "3"}}, nav)
	if got := j.DocumentCookie(tp, tp); got != "id=1; fp=1; navset=3" {
		t.Fatalf("cookie from top-level navigation not stored: %q", got)
	}

	j.SetThirdPartyBlocker(nil)
	if got := j.CookieHeader(tp, cross); got != "id=1" {
		t.Fatalf("blocker removed: %q", got)
	}
}

func TestSecGPCHeader(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Sec-GPC"))
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	var on atomic.Bool
	l := &Loader{GPC: on.Load}
	for _, want := range []string{"", "1", ""} {
		on.Store(want == "1")
		if _, err := get(t, l, srv.URL+"/", func(r *Request) { r.Header = http.Header{"Sec-Gpc": {"0"}} }); err != nil {
			t.Fatal(err)
		}
		// a caller-supplied value never wins over the setting when on
		if g, _ := got.Load().(string); want == "1" && g != "1" {
			t.Fatalf("GPC on: Sec-GPC %q", g)
		}
	}
	on.Store(false)
	if _, err := get(t, l, srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	if g, _ := got.Load().(string); g != "" {
		t.Fatalf("GPC off: Sec-GPC %q", g)
	}
	// no knob: no header
	if _, err := get(t, &Loader{}, srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	if g, _ := got.Load().(string); g != "" {
		t.Fatalf("no GPC knob: Sec-GPC %q", g)
	}
}
