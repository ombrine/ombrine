package webapi_test

import (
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
		`/^Mozilla\/5\.0 \(X11; Linux x86_64\) AppleWebKit\/537\.36 \(KHTML, like Gecko\) Chrome\/\d+\.0\.0\.0 Safari\/537\.36/.test(navigator.userAgent)`, "true",
		`navigator.vendor + ',' + ('oscpu' in navigator)`, "Google Inc.,false",
		`navigator.userAgentData instanceof NavigatorUAData`, "true",
		`navigator.userAgentData === navigator.userAgentData && navigator.userAgentData.brands === navigator.userAgentData.brands`, "true",
		`navigator.userAgentData.brands.map(b => b.brand + '/' + b.version).join()`, "Chromium/"+netload.ChromeMajor+",Not_A Brand/24",
		`Object.isFrozen(navigator.userAgentData.brands) && Object.isFrozen(navigator.userAgentData.brands[0])`, "true",
		`navigator.userAgentData.mobile + ',' + navigator.userAgentData.platform`, "false,Linux",
		`JSON.stringify(navigator.userAgentData)`, `{"brands":[{"brand":"Chromium","version":"`+netload.ChromeMajor+`"},{"brand":"Not_A Brand","version":"24"}],"mobile":false,"platform":"Linux"}`,
		`var hev; navigator.userAgentData.getHighEntropyValues(['bitness', 'uaFullVersion', 'bogus']).then(v => hev = v); 0`, "0",
		`Object.keys(hev).join() + '|' + hev.bitness + '|' + hev.uaFullVersion`, "brands,mobile,platform,bitness,uaFullVersion|64|"+netload.ChromeMajor+".0.0.0",
		`typeof SharedArrayBuffer + ',' + typeof Atomics + ',' + crossOriginIsolated`, "undefined,undefined,false",
		`/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(crypto.randomUUID())`, "true",
	)

	// insecure context: no userAgentData (Chromium: [SecureContext])
	e2 := webapitest.New(t, doc)
	check(t, e2,
		`typeof navigator.userAgentData + ',' + typeof NavigatorUAData`, "undefined,undefined",
	)

	// a custom non-Chromium UA keeps the generic navigator shape
	e3 := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{UserAgent: "TestUA/1.0"}})
	check(t, e3,
		`typeof navigator.userAgentData + ',' + navigator.vendor + ',' + navigator.oscpu`, "undefined,,Linux x86_64",
	)
}
