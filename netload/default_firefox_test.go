package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// TestDefaultFirefoxByGOOS verifies the Automatic default identity on each
// supported OS: Firefox format with the Ombrine/<major.minor> token, Gecko
// navigator metadata, Firefox Accept/Accept-Language, no client hints, and
// unshaped HTTP/2 profile. iOS stays excluded from Automatic.
func TestDefaultFirefoxByGOOS(t *testing.T) {
	ff := UAVersions.Firefox
	cases := []struct {
		name      string
		dev       UAOS
		goarch    string
		desk      bool
		wantUA    string
		wantPlat  string
		wantOSCPU string
		wantAppV  string
		wantMob   bool
	}{
		{
			name:      "windows-amd64",
			dev:       UAOSWindows,
			goarch:    "amd64",
			wantUA:    "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
			wantPlat:  "Win32",
			wantOSCPU: "Windows NT 10.0; Win64; x64",
			wantAppV:  "5.0 (Windows)",
		},
		{
			name:      "macos-arm64",
			dev:       UAOSMacOS,
			goarch:    "arm64",
			wantUA:    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
			wantPlat:  "MacIntel",
			wantOSCPU: "Intel Mac OS X 10.15",
			wantAppV:  "5.0 (Macintosh)",
		},
		{
			name:      "linux-amd64",
			dev:       UAOSLinux,
			goarch:    "amd64",
			wantUA:    "Mozilla/5.0 (X11; Linux x86_64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
			wantPlat:  "Linux x86_64",
			wantOSCPU: "Linux x86_64",
			wantAppV:  "5.0 (X11)",
		},
		{
			name:      "linux-arm64",
			dev:       UAOSLinux,
			goarch:    "arm64",
			wantUA:    "Mozilla/5.0 (X11; Linux aarch64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
			wantPlat:  "Linux aarch64",
			wantOSCPU: "Linux aarch64",
			wantAppV:  "5.0 (X11)",
		},
		{
			name:      "android-arm64",
			dev:       UAOSAndroid,
			goarch:    "arm64",
			wantUA:    "Mozilla/5.0 (Android 10; Mobile; rv:" + ff + ") Gecko/" + ff + " Firefox/" + ff + " " + ProductToken,
			wantPlat:  "Linux aarch64",
			wantOSCPU: "Linux aarch64",
			wantAppV:  "5.0 (Android 10)",
			wantMob:   true,
		},
		{
			name:      "android-desktop-site",
			dev:       UAOSAndroid,
			goarch:    "arm64",
			desk:      true,
			wantUA:    "Mozilla/5.0 (X11; Linux aarch64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
			wantPlat:  "Linux aarch64",
			wantOSCPU: "Linux aarch64",
			wantAppV:  "5.0 (X11)",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := UAIdentity{}.resolveOn(c.dev, c.goarch, c.desk)
			if p.UA != c.wantUA {
				t.Errorf("UA:\n got %q\nwant %q", p.UA, c.wantUA)
			}
			if !strings.HasSuffix(p.UA, " "+ProductToken) {
				t.Errorf("UA %q missing product token %q", p.UA, ProductToken)
			}
			if p.Family != UAFamilyGecko {
				t.Errorf("Family = %v, want UAFamilyGecko", p.Family)
			}
			if p.ClientHints || len(p.Brands) != 0 || len(p.FullBrands) != 0 || p.CHPlatform != "" {
				t.Errorf("unexpected client hints on Firefox default: %+v", p)
			}
			if !p.FetchMetadata {
				t.Error("FetchMetadata = false, want true")
			}
			if p.Vendor != "" || p.ProductSub != "20100101" || !p.HasOSCPU || p.OSCPU != c.wantOSCPU || p.NavPlatform != c.wantPlat || p.AppVersion != c.wantAppV {
				t.Errorf("navigator mismatch: vendor=%q productSub=%q hasOSCPU=%v oscpu=%q navPlat=%q appVer=%q",
					p.Vendor, p.ProductSub, p.HasOSCPU, p.OSCPU, p.NavPlatform, p.AppVersion)
			}
			if p.Mobile != c.wantMob {
				t.Errorf("Mobile = %v, want %v", p.Mobile, c.wantMob)
			}
			if h2ProfileFor(p) != h2ProfilePlain {
				t.Errorf("h2ProfileFor = %v, want h2ProfilePlain", h2ProfileFor(p))
			}
			if p.Accept(DestDocument) != acceptGecko[DestDocument] || p.Accept(DestFont) != acceptGecko[DestFont] || p.Accept(DestMedia) != acceptGecko[DestMedia] {
				t.Errorf("Accept mismatch: doc=%q font=%q media=%q", p.Accept(DestDocument), p.Accept(DestFont), p.Accept(DestMedia))
			}
			if got := p.AcceptLanguage([]string{"en-US", "en"}, DefaultAcceptLanguage); got != "en-US,en;q=0.5" {
				t.Errorf("AcceptLanguage = %q, want en-US,en;q=0.5", got)
			}
		})
	}

	// BrowserUA for each GOOS matches the Firefox default with ProductToken.
	for goos, want := range map[string]string{
		"windows": "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
		"darwin":  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:" + ff + ") Gecko/20100101 Firefox/" + ff + " " + ProductToken,
		"android": "Mozilla/5.0 (Android 10; Mobile; rv:" + ff + ") Gecko/" + ff + " Firefox/" + ff + " " + ProductToken,
	} {
		if got := BrowserUA(goos); got != want {
			t.Errorf("BrowserUA(%q) = %q, want %q", goos, got, want)
		}
	}
	if DefaultUserAgent != BrowserUA(runtime.GOOS) {
		t.Errorf("DefaultUserAgent = %q, want BrowserUA(%s)=%q", DefaultUserAgent, runtime.GOOS, BrowserUA(runtime.GOOS))
	}

	// iOS is left unchanged: its automatic identity is Safari's (every iOS
	// browser uses WebKit), and firefox-ios stays WebKit.
	if ai, ok := ParseUAIdentity("auto-ios"); !ok {
		t.Error("auto-ios does not parse")
	} else if ap := ai.resolveOn(UAOSIOS, "arm64", false); ap.Family != UAFamilyWebKit || ap.UA != IOSUA() {
		t.Errorf("auto-ios = %+v, want WebKit with IOSUA()", ap)
	}
	fi, _ := ParseUAIdentity("firefox-ios")
	if fp := fi.resolveOn(UAOSLinux, "amd64", false); fp.Family != UAFamilyWebKit || !strings.Contains(fp.UA, "FxiOS/") {
		t.Errorf("firefox-ios changed unexpectedly: %+v", fp)
	}
}

// TestDefaultFirefoxWireHeaders verifies that a default Loader sends no
// Sec-CH-UA* headers, ignores Accept-CH/Critical-CH, and sends Firefox's
// Accept and Accept-Language formats alongside Fetch Metadata.
func TestDefaultFirefoxWireHeaders(t *testing.T) {
	var mu sync.Mutex
	var reqs []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Accept-CH", "Sec-CH-UA-Arch, Sec-CH-UA-Bitness")
		w.Header().Set("Critical-CH", "Sec-CH-UA-Arch")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	l := &Loader{}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1 (Critical-CH must be ignored under Firefox default)", len(reqs))
	}
	h := reqs[0]
	if got := h.Get("User-Agent"); got != DefaultUserAgent || !strings.Contains(got, "Firefox/"+UAVersions.Firefox+" "+ProductToken) {
		t.Errorf("User-Agent = %q", got)
	}
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "sec-ch-ua") {
			t.Errorf("unexpected client hint header %s: %q", k, h.Get(k))
		}
	}
	if got := h.Get("Accept"); got != acceptGecko[DestDocument] {
		t.Errorf("Accept = %q, want %q", got, acceptGecko[DestDocument])
	}
	if got := h.Get("Accept-Language"); got != "en-US,en;q=0.5" {
		t.Errorf("Accept-Language = %q, want en-US,en;q=0.5", got)
	}
	if got := h.Get("Sec-Fetch-Mode"); got != "navigate" {
		t.Errorf("Sec-Fetch-Mode = %q, want navigate", got)
	}
	if got := h.Get("Upgrade-Insecure-Requests"); got != "1" {
		t.Errorf("Upgrade-Insecure-Requests = %q, want 1", got)
	}
}
