package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestClientHintHeaders(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	hdr := func() http.Header { mu.Lock(); defer mu.Unlock(); return got }
	l := &Loader{}
	if !strings.Contains(DefaultUserAgent, "Firefox/"+UAVersions.Firefox+" "+ProductToken) {
		t.Fatalf("default UA %q is not in Firefox format with product token", DefaultUserAgent)
	}

	// typed navigation with default (Firefox) identity: Fetch Metadata and
	// Upgrade-Insecure-Requests, no Sec-CH-UA* client hints
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	h := hdr()
	want := map[string]string{
		"Sec-Ch-Ua":                 "",
		"Sec-Ch-Ua-Mobile":          "",
		"Sec-Ch-Ua-Platform":        "",
		"Sec-Fetch-Site":            "none",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Dest":            "document",
		"Sec-Fetch-User":            "?1",
		"Upgrade-Insecure-Requests": "1",
		"User-Agent":                DefaultUserAgent,
	}
	for k, v := range want {
		if h.Get(k) != v {
			t.Errorf("navigation %s = %q, want %q", k, h.Get(k), v)
		}
	}

	// Chromium UA sends low-entropy Sec-CH-UA* client hints alongside Fetch Metadata
	chromeUA := ChromeUA("linux") + " " + ProductToken
	lc := &Loader{UserAgent: chromeUA}
	if _, err := lc.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	h = hdr()
	wantChrome := map[string]string{
		"Sec-Ch-Ua":                 brandHeader(UABrands),
		"Sec-Ch-Ua-Mobile":          "?0",
		"Sec-Ch-Ua-Platform":        `"Linux"`,
		"Sec-Fetch-Site":            "none",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Dest":            "document",
		"Sec-Fetch-User":            "?1",
		"Upgrade-Insecure-Requests": "1",
		"User-Agent":                chromeUA,
	}
	for k, v := range wantChrome {
		if h.Get(k) != v {
			t.Errorf("chrome navigation %s = %q, want %q", k, h.Get(k), v)
		}
	}

	// same-origin subresource: no Sec-Fetch-User, no Upgrade-Insecure-Requests
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/a.png"), Dest: DestImage,
		Initiator: mustURL(t, srv.URL+"/page")}); err != nil {
		t.Fatal(err)
	}
	h = hdr()
	if h.Get("Sec-Fetch-Site") != "same-origin" || h.Get("Sec-Fetch-Mode") != "no-cors" || h.Get("Sec-Fetch-Dest") != "image" ||
		h.Get("Sec-Fetch-User") != "" || h.Get("Upgrade-Insecure-Requests") != "" {
		t.Errorf("image request headers: %v", h)
	}

	// fetch() from another port of the same host: same-site; the caller's
	// own Sec-Fetch-Mode wins
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/api"), Dest: DestEmpty,
		Initiator: mustURL(t, "http://127.0.0.1:1/"), Header: http.Header{"Sec-Fetch-Mode": {"same-origin"}}}); err != nil {
		t.Fatal(err)
	}
	h = hdr()
	if h.Get("Sec-Fetch-Site") != "same-site" || h.Get("Sec-Fetch-Mode") != "same-origin" || h.Get("Sec-Fetch-Dest") != "empty" {
		t.Errorf("fetch headers: %v", h)
	}

	// a custom non-Chromium UA sends none of it
	l2 := &Loader{UserAgent: "Custom/1.0"}
	if _, err := l2.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	h = hdr()
	for _, k := range []string{"Sec-Ch-Ua", "Sec-Fetch-Site", "Upgrade-Insecure-Requests"} {
		if h.Get(k) != "" {
			t.Errorf("custom UA sent %s: %q", k, h.Get(k))
		}
	}
}

func TestFetchMetadataSite(t *testing.T) {
	u := func(s string) *url.URL { v, _ := url.Parse(s); return v }
	for _, c := range []struct{ from, to, want string }{
		{"https://a.example.com/", "https://a.example.com/x", "same-origin"},
		{"https://a.example.com/", "https://b.example.com/x", "same-site"},
		{"http://a.example.com/", "https://a.example.com/x", "cross-site"},
		{"https://example.com/", "https://example.org/", "cross-site"},
		{"https://a.github.io/", "https://b.github.io/", "cross-site"},
	} {
		if got := fetchMetadataSite(u(c.from), u(c.to)); got != c.want {
			t.Errorf("%s -> %s: %s, want %s", c.from, c.to, got, c.want)
		}
	}
	if fetchMetadataSite(nil, u("https://x/")) != "none" {
		t.Error("browser-initiated: want none")
	}
}
