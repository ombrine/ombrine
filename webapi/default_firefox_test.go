package webapi_test

import (
	"testing"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// TestDefaultFirefoxNavigatorAndGPU verifies that the default window
// exposes Firefox's navigator identity values with the Ombrine token,
// omits navigator.userAgentData and window.chrome, and still selects
// the right WebGPU preferred canvas format on Windows and macOS even
// though CHPlatform is empty for non-Chromium identities.
func TestDefaultFirefoxNavigatorAndGPU(t *testing.T) {
	doc := "<!doctype html><html><body></body></html>"
	prof := netload.UAProfileOf(netload.DefaultUserAgent)

	e := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/"})
	check(t, e,
		`navigator.userAgent === `+jsQuote(netload.DefaultUserAgent), "true",
		`navigator.vendor`, "",
		`navigator.productSub`, "20100101",
		`navigator.oscpu`, prof.OSCPU,
		`navigator.platform`, prof.NavPlatform,
		`navigator.appVersion`, prof.AppVersion,
		`typeof navigator.userAgentData`, "undefined",
		`typeof NavigatorUAData`, "undefined",
		`typeof window.chrome`, "undefined",
	)

	// WebGPU getPreferredCanvasFormat uses UAProfile.OS (not CHPlatform),
	// so Windows and macOS still report bgra8unorm under the Firefox default.
	for _, tc := range []struct {
		ua, want string
	}{
		{netload.BrowserUA("windows"), "bgra8unorm"},
		{netload.BrowserUA("darwin"), "bgra8unorm"},
		{netload.BrowserUA("linux"), "rgba8unorm"},
		{netload.AndroidUA(), "rgba8unorm"},
	} {
		eg := webapitest.New(t, doc, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{UserAgent: tc.ua}})
		check(t, eg,
			`typeof navigator.userAgentData + '|' + navigator.gpu.getPreferredCanvasFormat()`,
			"undefined|"+tc.want,
		)
	}
}
