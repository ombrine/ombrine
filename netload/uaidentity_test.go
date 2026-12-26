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

// Every identity offered on every device resolves to a profile whose UA
// string, client hints and navigator values agree with the browser and
// system named.
func TestUAIdentityCombinations(t *testing.T) {
	devs := []UAOS{UAOSLinux, UAOSWindows, UAOSMacOS, UAOSAndroid, UAOSIOS}
	n := 0
	for _, dev := range devs {
		for _, id := range ValidUAIdentities(dev) {
			for _, desk := range []bool{false, true} {
				n++
				p := id.resolveOn(dev, "amd64", desk)
				name := id.String() + "@" + string(dev)
				if desk {
					name += "+desktop"
				}
				checkUAProfile(t, name, id, dev, desk, p)
			}
			back, ok := ParseUAIdentity(id.String())
			if !ok || back != id {
				t.Errorf("%v: ParseUAIdentity(%q) = %v, %v", id, id.String(), back, ok)
			}
		}
	}
	if n < 60 {
		t.Errorf("only %d combinations", n)
	}
}

func checkUAProfile(t *testing.T, name string, id UAIdentity, dev UAOS, desk bool, p *UAProfile) {
	t.Helper()
	ua := p.UA
	if ua == "" || !p.Exact {
		t.Fatalf("%s: empty or inexact profile %+v", name, p)
	}
	if got := UAProfileOf(ua); got.UA != ua || got.Family != p.Family || got.ClientHints != p.ClientHints {
		t.Errorf("%s: UAProfileOf(%q) disagrees: %+v", name, ua, got)
	}
	ombrine := strings.Contains(ua, "Ombrine")
	if (id.Browser == UABrowserAuto) != ombrine {
		t.Errorf("%s: product token present=%v: %q", name, ombrine, ua)
	}
	os := id.OS
	if os == UAOSAuto && !id.Browser.IsTool() {
		os = dev
	}
	if desk {
		switch os {
		case UAOSAndroid:
			os = UAOSLinux
		case UAOSIOS:
			os = UAOSMacOS
		}
	}
	if id.Browser.IsTool() {
		os = UAOSAuto
	}
	if p.Mobile != os.Mobile() || (p.TouchPoints > 0) != os.Mobile() {
		t.Errorf("%s: mobile %v touch %d for %q", name, p.Mobile, p.TouchPoints, os)
	}
	if strings.Contains(ua, " Mobile") != os.Mobile() && !id.Browser.IsTool() {
		t.Errorf("%s: mobile token mismatch in %q", name, ua)
	}
	wantPlat := map[UAOS]string{UAOSWindows: "Windows NT 10.0", UAOSMacOS: "Mac OS X", UAOSLinux: "Linux", UAOSAndroid: "Android", UAOSIOS: "iPhone OS"}[os]
	if wantPlat != "" && !strings.Contains(ua, wantPlat) {
		t.Errorf("%s: %q does not name %s", name, ua, os)
	}
	iosLike := os == UAOSIOS
	switch {
	case id.Browser.IsTool():
		if p.Family != UAFamilyTool || p.FetchMetadata || p.ClientHints || p.NavPlatform != "" || p.Vendor != "" {
			t.Errorf("%s: tool profile %+v", name, p)
		}
		if p.Accept(DestDocument) != "*/*" || p.Accept(DestImage) != "*/*" || p.AcceptLanguage([]string{"en-US", "en"}, "x") != "" {
			t.Errorf("%s: tool Accept/Accept-Language", name)
		}
		want := map[UABrowser]string{UABrowserCurl: "curl/" + UAVersions.Curl, UABrowserWget: "Wget/" + UAVersions.Wget}[id.Browser]
		if ua != want {
			t.Errorf("%s: %q, want %q", name, ua, want)
		}
		if enc := map[UABrowser]string{UABrowserCurl: "", UABrowserWget: "identity"}[id.Browser]; p.AcceptEncoding(DestDocument) != enc {
			t.Errorf("%s: Accept-Encoding %q", name, p.AcceptEncoding(DestDocument))
		}
	case iosLike || id.Browser == UABrowserSafari:
		if p.Family != UAFamilyWebKit || p.ClientHints || !p.FetchMetadata || p.Vendor != "Apple Computer, Inc." || p.HasOSCPU {
			t.Errorf("%s: WebKit profile %+v", name, p)
		}
		if strings.Contains(ua, "Chrome/") || !strings.Contains(ua, "AppleWebKit/605.1.15") {
			t.Errorf("%s: %q", name, ua)
		}
		if wp := map[UAOS]string{UAOSIOS: "iPhone", UAOSMacOS: "MacIntel"}[os]; p.NavPlatform != wp {
			t.Errorf("%s: platform %q", name, p.NavPlatform)
		}
	case id.Browser == UABrowserFirefox || id.Browser == UABrowserAuto:
		if p.Family != UAFamilyGecko || p.ClientHints || !p.FetchMetadata || p.Vendor != "" || !p.HasOSCPU || p.OSCPU == "" || p.ProductSub != "20100101" {
			t.Errorf("%s: Gecko profile %+v", name, p)
		}
		wantSuffix := " Firefox/" + UAVersions.Firefox
		if id.Browser == UABrowserAuto {
			wantSuffix += " " + ProductToken
		}
		if !strings.Contains(ua, "rv:"+UAVersions.Firefox+") ") || !strings.HasSuffix(ua, wantSuffix) {
			t.Errorf("%s: %q", name, ua)
		}
		if got := p.AcceptLanguage([]string{"fr-FR", "fr", "en-US", "en"}, ""); got != "fr-FR,fr;q=0.8,en-US;q=0.5,en;q=0.3" {
			t.Errorf("%s: Accept-Language %q", name, got)
		}
		if !strings.HasPrefix(p.AppVersion, "5.0 (") {
			t.Errorf("%s: appVersion %q", name, p.AppVersion)
		}
		if p.Accept(DestDocument) != acceptGecko[DestDocument] || p.AcceptEncoding(DestScript) != "gzip, deflate, br, zstd" {
			t.Errorf("%s: Accept %q Accept-Encoding %q", name, p.Accept(DestDocument), p.AcceptEncoding(DestScript))
		}
	default: // Chromium: Chrome, Edge
		if p.Family != UAFamilyChromium || !p.ClientHints || !p.FetchMetadata || p.Vendor != "Google Inc." || p.HasOSCPU {
			t.Errorf("%s: Chromium profile %+v", name, p)
		}
		if !strings.Contains(ua, "Chrome/"+ChromeMajor+".0.0.0") {
			t.Errorf("%s: %q", name, ua)
		}
		if p.CHPlatform != map[UAOS]string{UAOSWindows: "Windows", UAOSMacOS: "macOS", UAOSLinux: "Linux", UAOSAndroid: "Android"}[os] {
			t.Errorf("%s: CH platform %q", name, p.CHPlatform)
		}
		wantBrand := map[UABrowser]string{UABrowserChrome: "Google Chrome", UABrowserEdge: "Microsoft Edge"}[id.Browser]
		var brands []string
		for _, b := range p.Brands {
			brands = append(brands, b.Brand)
		}
		if len(p.Brands) != 3 || !strings.Contains(strings.Join(brands, ","), wantBrand) || len(p.FullBrands) != 3 {
			t.Errorf("%s: brands %v", name, p.Brands)
		}
		if id.Browser == UABrowserEdge && !strings.Contains(ua, "Edg") {
			t.Errorf("%s: %q", name, ua)
		}
		if p.AppVersion != strings.TrimPrefix(ua, "Mozilla/") {
			t.Errorf("%s: appVersion %q", name, p.AppVersion)
		}
		if p.Accept(DestDocument) != acceptChromium[DestDocument] {
			t.Errorf("%s: Accept %q", name, p.Accept(DestDocument))
		}
	}
}

// Exact strings of a few identities (the formats the browsers send).
func TestUAIdentityStrings(t *testing.T) {
	ff, sf, m := UAVersions.Firefox, UAVersions.Safari, ChromeMajor
	cases := map[string]string{
		"chrome-windows":  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + m + ".0.0.0 Safari/537.36",
		"edge-macos":      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + m + ".0.0.0 Safari/537.36 Edg/" + m + ".0.0.0",
		"edge-android":    "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + m + ".0.0.0 Mobile Safari/537.36 EdgA/" + m + ".0.0.0",
		"firefox-linux":   "Mozilla/5.0 (X11; Linux x86_64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff,
		"firefox-windows": "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff,
		"firefox-android": "Mozilla/5.0 (Android 10; Mobile; rv:" + ff + ") Gecko/" + ff + " Firefox/" + ff,
		"safari-macos":    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/" + sf + " Safari/605.1.15",
		"safari-ios":      "Mozilla/5.0 (iPhone; CPU iPhone OS " + UAVersions.SafariIOSFrozen + " like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/" + sf + " Mobile/15E148 Safari/604.1",
		"chrome-ios":      "Mozilla/5.0 (iPhone; CPU iPhone OS " + UAVersions.SafariIOSFrozen + " like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/" + m + ".0.0.0 Mobile/15E148 Safari/604.1",
		"curl":            "curl/" + UAVersions.Curl,
		"wget":            "Wget/" + UAVersions.Wget,
		"auto-android":    AndroidUA(),
		"auto-ios":        IOSUA(),
		"auto-linux":      firefoxUA("linux", "amd64") + " " + ProductToken,
		"auto-windows":    BrowserUA("windows"),
		"auto-macos":      BrowserUA("darwin"),
	}
	for name, want := range cases {
		id, ok := ParseUAIdentity(name)
		if !ok {
			t.Errorf("%s: does not parse", name)
			continue
		}
		if got := id.resolveOn(UAOSLinux, "amd64", false).UA; got != want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
	}
	// combinations that do not exist
	for _, bad := range []string{"safari-windows", "safari-linux", "safari-android", "curl-linux", "wget-ios", "opera", "chrome-beos", strings.Repeat("a", 100)} {
		if id, ok := ParseUAIdentity(bad); ok {
			t.Errorf("%q parsed as %v", bad, id)
		}
	}
	// Safari with this device's system exists only on Apple devices
	if (UAIdentity{Browser: UABrowserSafari}).Valid(UAOSLinux) || !(UAIdentity{Browser: UABrowserSafari}).Valid(UAOSMacOS) {
		t.Error("safari-auto validity")
	}
	// an identity invalid on the device resolves as Automatic
	if got := (UAIdentity{Browser: UABrowserSafari}).resolveOn(UAOSWindows, "amd64", false); !got.Identity.IsAuto() {
		t.Errorf("safari-auto on Windows: %v", got.Identity)
	}
}

// Chromium's GREASE brand list for known versions (captured from Chrome).
func TestChromiumBrands(t *testing.T) {
	cases := []struct {
		major int
		want  string
	}{
		{120, `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`},
		{131, `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`},
		{124, `"Chromium";v="124", "Google Chrome";v="124", "Not-A.Brand";v="99"`},
	}
	// custom Chromium UAs follow the same algorithm, with the product's brand
	if ChromeMajor == "156" {
		want := `"Not:A-Brand";v="8", "Chromium";v="156", "Ombrine";v="` + ProductMajor + `"`
		if got := brandHeader(UABrands); got != want {
			t.Errorf("default brands %s, want %s", got, want)
		}
		wantFull := `"Not:A-Brand";v="8.0.0.0", "Chromium";v="156.0.0.0", "Ombrine";v="` + ProductVersion + `.0.0"`
		if got := brandHeader(UAProfileOf(ChromeUA("linux") + " " + ProductToken).FullBrands); got != wantFull {
			t.Errorf("custom Chrome full brands %s, want %s", got, wantFull)
		}
	}
	for _, c := range cases {
		if got := brandHeader(chromiumBrands(c.major, "Google Chrome", itoaTest(c.major))); got != c.want {
			t.Errorf("%d: %s\nwant %s", c.major, got, c.want)
		}
	}
}

func itoaTest(n int) string {
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

// The headers of a request under each kind of identity.
func TestUAIdentityHeaders(t *testing.T) {
	var mu sync.Mutex
	var last http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		last = r.Header.Clone()
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	l := &Loader{AcceptLanguage: "fr-FR,fr;q=0.9,en;q=0.8"}
	get := func(name string, dest Destination) http.Header {
		t.Helper()
		id, _ := ParseUAIdentity(name)
		ua := id.Resolve(false).UA
		ctx := WithUserAgent(context.Background(), ua)
		if _, err := l.Fetch(ctx, Request{URL: mustURL(t, srv.URL+"/"), Dest: dest}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if got := last.Get("User-Agent"); got != ua {
			t.Fatalf("%s: User-Agent %q, want %q", name, got, ua)
		}
		return last
	}
	h := get("firefox-linux", DestDocument)
	if h.Get("Sec-Ch-Ua") != "" || h.Get("Sec-Fetch-Mode") != "navigate" || h.Get("Upgrade-Insecure-Requests") != "1" {
		t.Errorf("firefox: %v", h)
	}
	if h.Get("Accept-Language") != "fr-FR,fr;q=0.7,en;q=0.3" || h.Get("Accept") != acceptGecko[DestDocument] {
		t.Errorf("firefox: Accept-Language %q Accept %q", h.Get("Accept-Language"), h.Get("Accept"))
	}
	h = get("safari-macos", DestImage)
	if h.Get("Sec-Ch-Ua") != "" || h.Get("Sec-Fetch-Dest") != "image" || h.Get("Accept") != acceptWebKit[DestImage] || h.Get("Accept-Encoding") != "gzip, deflate, br" {
		t.Errorf("safari: %v", h)
	}
	h = get("chrome-windows", DestDocument)
	if !strings.Contains(h.Get("Sec-Ch-Ua"), `"Google Chrome";v="`+ChromeMajor+`"`) || strings.Contains(h.Get("Sec-Ch-Ua"), "Ombrine") ||
		h.Get("Sec-Ch-Ua-Platform") != `"Windows"` || h.Get("Sec-Ch-Ua-Mobile") != "?0" || h.Get("Accept") != acceptChromium[DestDocument] {
		t.Errorf("chrome: %v", h)
	}
	h = get("edge-android", DestEmpty)
	if !strings.Contains(h.Get("Sec-Ch-Ua"), `"Microsoft Edge"`) || h.Get("Sec-Ch-Ua-Platform") != `"Android"` || h.Get("Sec-Ch-Ua-Mobile") != "?1" {
		t.Errorf("edge android: %v", h)
	}
	for _, tool := range []string{"curl", "wget"} {
		h = get(tool, DestDocument)
		for _, k := range []string{"Sec-Ch-Ua", "Sec-Fetch-Mode", "Sec-Fetch-Site", "Sec-Fetch-Dest", "Upgrade-Insecure-Requests", "Accept-Language"} {
			if h.Get(k) != "" {
				t.Errorf("%s: %s: %q", tool, k, h.Get(k))
			}
		}
		if h.Get("Accept") != "*/*" {
			t.Errorf("%s: Accept %q", tool, h.Get("Accept"))
		}
		want := map[string]string{"curl": "", "wget": "identity"}[tool]
		if h.Get("Accept-Encoding") != want {
			t.Errorf("%s: Accept-Encoding %q", tool, h.Get("Accept-Encoding"))
		}
	}
	// the default is Firefox-compatible: no Sec-CH-UA, Firefox Accept and Accept-Language
	h = get("auto", DestDocument)
	if h.Get("Sec-Ch-Ua") != "" || h.Get("Sec-Fetch-Mode") != "navigate" || h.Get("Upgrade-Insecure-Requests") != "1" ||
		h.Get("Accept") != acceptGecko[DestDocument] || h.Get("Accept-Language") != "fr-FR,fr;q=0.7,en;q=0.3" {
		t.Errorf("default: %v", h)
	}
}

// Default (Firefox), Firefox, Safari and the tools ignore Accept-CH and Critical-CH: no
// retry, nothing remembered for the origin; a Chromium identity retries.
func TestUAIdentityIgnoresAcceptCH(t *testing.T) {
	for _, name := range []string{"auto", "firefox-windows", "safari-macos", "safari-ios", "chrome-ios", "curl", "wget", "chrome-linux"} {
		var mu sync.Mutex
		n := 0
		var arch []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			n++
			arch = append(arch, r.Header.Get("Sec-Ch-Ua-Bitness"))
			mu.Unlock()
			w.Header().Set("Accept-CH", "Sec-CH-UA-Bitness")
			w.Header().Set("Critical-CH", "Sec-CH-UA-Bitness")
			w.Write([]byte("ok"))
		}))
		l := &Loader{}
		id, _ := ParseUAIdentity(name)
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		top := mustURL(t, srv.URL+"/")
		if _, err := l.Fetch(ctx, Request{URL: top, Dest: DestDocument}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		gotN, gotArch := n, strings.Join(arch, ",")
		mu.Unlock()
		stored := l.acceptCH.get(chOrigin(top))
		srv.Close()
		if name == "chrome-linux" {
			if gotN != 2 || stored == 0 || !strings.HasSuffix(gotArch, `"64"`) && !strings.HasSuffix(gotArch, `"32"`) {
				t.Errorf("%s: %d requests (%s), stored %v: want a Critical-CH retry", name, gotN, gotArch, stored)
			}
			continue
		}
		if gotN != 1 || stored != 0 || gotArch != "" {
			t.Errorf("%s: %d requests (%q), stored %v: Accept-CH must be ignored", name, gotN, gotArch, stored)
		}
	}
}

// WithUserAgentFunc picks the UA by the request's top-level URL: each hop
// of a navigation, the TopLevel of a subresource; WithUserAgent wins.
func TestWithUserAgentFunc(t *testing.T) {
	l := &Loader{UserAgent: "loader-ua"}
	f := func(top *url.URL) string {
		if top.Hostname() == "b.example" {
			return "b-ua"
		}
		return ""
	}
	ctx := WithUserAgentFunc(context.Background(), f)
	a, b := mustURL(t, "https://a.example/"), mustURL(t, "https://b.example/x")
	if got := l.userAgentFor(ctx, &Request{Dest: DestDocument}, b); got != "b-ua" {
		t.Errorf("navigation to b: %q", got)
	}
	if got := l.userAgentFor(ctx, &Request{Dest: DestDocument}, a); got != "loader-ua" {
		t.Errorf("navigation to a: %q", got)
	}
	if got := l.userAgentFor(ctx, &Request{Dest: DestImage, TopLevel: b}, a); got != "b-ua" {
		t.Errorf("subresource of b: %q", got)
	}
	if got := l.userAgentFor(WithUserAgent(ctx, "fixed"), &Request{Dest: DestDocument}, b); got != "fixed" {
		t.Errorf("WithUserAgent: %q", got)
	}
}
