package webapi_test

import (
	"runtime"
	"strings"
	"testing"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestUserAgentData(t *testing.T) {
	doc := "<!doctype html><html><body></body></html>"
	e := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/"})
	check(t, e,
		`navigator.userAgent === `+jsQuote(netload.DefaultUserAgent), "true",
		`/^Mozilla\/5\.0 \((X11; Linux x86_64|Windows NT 10\.0; Win64; x64|Macintosh; Intel Mac OS X 10_15_7)\) AppleWebKit\/537\.36 \(KHTML, like Gecko\) Chrome\/\d+\.0\.0\.0 Safari\/537\.36 Ombrine\/\d+\.\d+$/.test(navigator.userAgent)`, "true",
		`navigator.vendor + ',' + ('oscpu' in navigator)`, "Google Inc.,false",
		`navigator.userAgentData instanceof NavigatorUAData`, "true",
		`navigator.userAgentData === navigator.userAgentData && navigator.userAgentData.brands === navigator.userAgentData.brands`, "true",
		`navigator.userAgentData.brands.map(b => b.brand + '/' + b.version).join()`, brandsJoined(netload.UABrands),
		`Object.isFrozen(navigator.userAgentData.brands) && Object.isFrozen(navigator.userAgentData.brands[0])`, "true",
		`navigator.userAgentData.mobile + ',' + navigator.userAgentData.platform`, "false,"+netload.UAPlatform,
		`JSON.stringify(navigator.userAgentData)`, `{"brands":[`+brandsJSON(netload.UABrands)+`],"mobile":false,"platform":"`+netload.UAPlatform+`"}`,
		`var hev; navigator.userAgentData.getHighEntropyValues(['bitness', 'uaFullVersion', 'bogus']).then(v => hev = v); 0`, "0",
		`Object.keys(hev).join() + '|' + hev.bitness + '|' + hev.uaFullVersion`, "brands,mobile,platform,bitness,uaFullVersion|64|"+netload.ChromeMajor+".0.0.0",
		`var fvl; navigator.userAgentData.getHighEntropyValues(['fullVersionList']).then(v => fvl = v.fullVersionList); 0`, "0",
		`fvl.map(b => b.brand + '/' + b.version).join()`, brandsJoined(netload.UAProfileOf(netload.DefaultUserAgent).FullBrands),
		`navigator.userAgentData.brands.some(b => b.brand == 'Google Chrome')`, "false",
		`typeof SharedArrayBuffer + ',' + typeof Atomics + ',' + crossOriginIsolated`, "undefined,object,false", // Atomics stays, as in Chromium
		`/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(crypto.randomUUID())`, "true",
	)

	// insecure context: no userAgentData (Chromium: [SecureContext])
	e2 := webapitest.New(t, doc)
	check(t, e2,
		`typeof navigator.userAgentData + ',' + typeof NavigatorUAData`, "undefined,undefined",
	)

	// Chrome for Android's UA: mobile, "Android", and an empty
	// architecture and bitness (as Chrome on Android phones reports, and
	// the Sec-CH-UA-Arch/-Bitness headers say: netload.UAArchBitness)
	ea := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{UserAgent: netload.AndroidUA()}})
	check(t, ea,
		`navigator.userAgentData.mobile + ',' + navigator.userAgentData.platform + ',' + navigator.platform`, "true,Android,Linux armv81",
		`var hea; navigator.userAgentData.getHighEntropyValues(['architecture', 'bitness', 'formFactors']).then(v => hea = v); 0`, "0",
		`JSON.stringify([hea.architecture, hea.bitness, hea.formFactors])`, `["","",["Mobile"]]`,
	)

	// a custom non-Chromium UA keeps the generic navigator shape (oscpu
	// from the build's architecture, as Chromium on Linux)
	wantOscpu := "Linux x86_64"
	if runtime.GOARCH == "arm64" {
		wantOscpu = "Linux aarch64"
	}
	e3 := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{UserAgent: "TestUA/1.0"}})
	check(t, e3,
		`typeof navigator.userAgentData + ',' + navigator.vendor + ',' + navigator.oscpu`, "undefined,,"+wantOscpu,
	)
}

// navigator.language(s), Intl's default locale and the Accept-Language
// header come from the same preferred-language list (the OS locale unless
// the embedder sets Loader.AcceptLanguage); navigator.platform follows the
// UA string.
func TestNavigatorLanguagesFromLoader(t *testing.T) {
	doc := "<!doctype html><html><body></body></html>"
	ld := netload.NewLoader()
	ld.AcceptLanguage = "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7"
	e := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Loader: ld})
	check(t, e,
		`navigator.language + '|' + navigator.languages.join()`, "fr-FR|fr-FR,fr,en-US,en",
		`new Intl.NumberFormat().resolvedOptions().locale`, "fr-FR",
	)
	e2 := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{
		UserAgent: netload.ChromeUA("windows")}})
	check(t, e2,
		`navigator.platform + '|' + navigator.userAgentData.platform`, "Win32|Windows",
	)
	e3 := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{
		UserAgent: netload.ChromeUA("darwin")}})
	check(t, e3,
		`navigator.platform + '|' + navigator.userAgentData.platform`, "MacIntel|macOS",
	)
}

// brandsJoined is a brand list as "brand/version,..." (the order the
// browser reports: Chromium's GREASE permutation for the major).
func brandsJoined(bs []netload.UABrand) string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Brand+"/"+b.Version)
	}
	return strings.Join(out, ",")
}

func brandsJSON(bs []netload.UABrand) string {
	var out []string
	for _, b := range bs {
		out = append(out, `{"brand":"`+b.Brand+`","version":"`+b.Version+`"}`)
	}
	return strings.Join(out, ",")
}
