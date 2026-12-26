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
	wantChrome := "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Mobile Safari/537.36"
	if got := AndroidChromeUA(); got != wantChrome {
		t.Fatalf("AndroidChromeUA = %q, want %q", got, wantChrome)
	}
	ff := UAVersions.Firefox
	wantFF := "Mozilla/5.0 (Android 10; Mobile; rv:" + ff + ") Gecko/" + ff + " Firefox/" + ff
	if got := AndroidFirefoxUA(); got != wantFF {
		t.Fatalf("AndroidFirefoxUA = %q, want %q", got, wantFF)
	}
	ua := AndroidUA()
	if ua != wantFF+" "+ProductToken {
		t.Fatalf("AndroidUA = %q, want %q", ua, wantFF+" "+ProductToken)
	}
	if !UAMobile(ua) || UAPlatformOf(ua) != "Android" {
		t.Errorf("hints of %q: mobile %v, platform %q", ua, UAMobile(ua), UAPlatformOf(ua))
	}
	if p := UAProfileOf(ua); p.Family != UAFamilyGecko || p.ClientHints || p.NavPlatform != "Linux aarch64" || p.OSCPU != "Linux aarch64" || !p.Mobile {
		t.Errorf("AndroidUA profile = %+v", p)
	}
	if p := NavigatorPlatformOf(wantChrome, "arm64"); p != "Linux armv81" {
		t.Errorf("navigator.platform arm64 = %q", p)
	}
	if p := NavigatorPlatformOf(wantChrome, "amd64"); p != "Linux armv81" { // (what phones report, on x86_64 too)
		t.Errorf("navigator.platform amd64 = %q", p)
	}
	// desktop site: Firefox's desktop Linux string with product token, not mobile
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
	// Default Android UA is Firefox for Android: no Sec-CH-UA* client hints
	l := &Loader{UserAgent: AndroidUA()}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	h := got
	mu.Unlock()
	for k, v := range map[string]string{"User-Agent": AndroidUA(), "Sec-Ch-Ua": "", "Sec-Ch-Ua-Mobile": "", "Sec-Ch-Ua-Platform": "", "Sec-Fetch-Mode": "navigate"} {
		if h.Get(k) != v {
			t.Errorf("AndroidUA %s = %q, want %q", k, h.Get(k), v)
		}
	}
	// a desktop-site fetch of the same loader: Firefox desktop, no client hints
	ctx := WithUserAgent(context.Background(), DesktopSiteUA())
	if _, err := l.Fetch(ctx, Request{URL: mustURL(t, srv.URL+"/d"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	for k, v := range map[string]string{"User-Agent": DesktopSiteUA(), "Sec-Ch-Ua": "", "Sec-Ch-Ua-Mobile": "", "Sec-Ch-Ua-Platform": ""} {
		if h.Get(k) != v {
			t.Errorf("desktop site: %s = %q, want %q", k, h.Get(k), v)
		}
	}
	// Explicit Chrome on Android still sends mobile Android client hints
	lc := &Loader{UserAgent: AndroidChromeUA()}
	if _, err := lc.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/c"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	h = got
	mu.Unlock()
	for k, v := range map[string]string{"User-Agent": AndroidChromeUA(), "Sec-Ch-Ua-Mobile": "?1", "Sec-Ch-Ua-Platform": `"Android"`} {
		if h.Get(k) != v {
			t.Errorf("AndroidChromeUA %s = %q, want %q", k, h.Get(k), v)
		}
	}
}

func TestIOSUA(t *testing.T) {
	ua := IOSUA()
	if ua != IOSSafariUA()+" "+ProductToken {
		t.Fatalf("IOSUA = %q", ua)
	}
	if !UAMobile(ua) || UAPlatformOf(ua) != "iOS" {
		t.Errorf("IOSUA hints: mobile=%v platform=%q", UAMobile(ua), UAPlatformOf(ua))
	}
	if p := NavigatorPlatformOf(ua, "arm64"); p != "iPhone" {
		t.Errorf("NavigatorPlatformOf(IOSUA) = %q, want iPhone", p)
	}
	pr := UAProfileOf(ua)
	if pr.Family != UAFamilyWebKit || pr.ClientHints || !pr.FetchMetadata || !pr.Mobile || pr.OS != UAOSIOS {
		t.Errorf("UAProfileOf(IOSUA) = %+v", pr)
	}
	// iPad UA also identifies as iOS with ProductToken.
	ipad := IPadUA()
	if UAPlatformOf(ipad) != "iOS" || !UAMobile(ipad) {
		t.Errorf("IPadUA = %q", ipad)
	}
	// Desktop site on iOS resolves to macOS Chrome + ProductToken.
	desk := UAIdentity{}.resolveOn(UAOSIOS, "arm64", true)
	if desk.UA != BrowserUA("darwin") || desk.Mobile {
		t.Errorf("iOS desktop site = %q (mobile=%v), want %q", desk.UA, desk.Mobile, BrowserUA("darwin"))
	}
}
