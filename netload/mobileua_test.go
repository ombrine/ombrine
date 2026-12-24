package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
)

func TestAndroidUA(t *testing.T) {
	want := "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Mobile Safari/537.36"
	if got := AndroidChromeUA(); got != want {
		t.Fatalf("AndroidChromeUA = %q, want %q", got, want)
	}
	ua := AndroidUA()
	if ua != want+" "+ProductToken {
		t.Fatalf("AndroidUA = %q", ua)
	}
	if !UAMobile(ua) || UAPlatformOf(ua) != "Android" || ChromeMajorOf(ua) != ChromeMajor {
		t.Errorf("hints of %q: mobile %v, platform %q, major %q", ua, UAMobile(ua), UAPlatformOf(ua), ChromeMajorOf(ua))
	}
	if p := NavigatorPlatformOf(ua, "arm64"); p != "Linux armv81" {
		t.Errorf("navigator.platform arm64 = %q", p)
	}
	if p := NavigatorPlatformOf(ua, "amd64"); p != "Linux armv81" { // (what phones report, on x86_64 too)
		t.Errorf("navigator.platform amd64 = %q", p)
	}
	// desktop site: Chrome's desktop Linux string, not mobile
	if d := DesktopSiteUA(); UAMobile(d) || UAPlatformOf(d) != "Linux" || d != BrowserUA("linux") {
		t.Errorf("DesktopSiteUA = %q", d)
	}
	// desktop builds (no Android shell in tests) keep the desktop string
	if DefaultUserAgent != BrowserUA(runtime.GOOS) || UAMobile(DefaultUserAgent) {
		t.Errorf("DefaultUserAgent = %q, want %q", DefaultUserAgent, BrowserUA(runtime.GOOS))
	}
}

func TestAndroidClientHints(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := &Loader{UserAgent: AndroidUA()}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	h := got
	mu.Unlock()
	for k, v := range map[string]string{"User-Agent": AndroidUA(), "Sec-Ch-Ua-Mobile": "?1", "Sec-Ch-Ua-Platform": `"Android"`} {
		if h.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, h.Get(k), v)
		}
	}
	// a desktop-site fetch of the same loader
	ctx := WithUserAgent(context.Background(), DesktopSiteUA())
	if _, err := l.Fetch(ctx, Request{URL: mustURL(t, srv.URL+"/d"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	for k, v := range map[string]string{"User-Agent": DesktopSiteUA(), "Sec-Ch-Ua-Mobile": "?0", "Sec-Ch-Ua-Platform": `"Linux"`} {
		if h.Get(k) != v {
			t.Errorf("desktop site: %s = %q, want %q", k, h.Get(k), v)
		}
	}
}
