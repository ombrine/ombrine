package netload

import (
	"context"
	"runtime"

	"browser/internal/androidenv"
)

// The Android app (internal/androidenv) sends Firefox for Android's
// User-Agent string with the product token appended, matching the desktop
// default:
//
//	Mozilla/5.0 (Android 10; Mobile; rv:162.0) Gecko/162.0 Firefox/162.0 Ombrine/0.1
//
// Like desktop Firefox, it sends no Sec-CH-UA* client hints and does not
// expose navigator.userAgentData. Desktop builds keep BrowserUA.

// AndroidChromeUA returns Chrome for Android's reduced User-Agent string
// (UA reduction freezes the Android version at 10 and the model at "K"),
// without the product token.
func AndroidChromeUA() string {
	return "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Mobile Safari/537.36"
}

// AndroidFirefoxUA returns Firefox for Android's User-Agent string,
// without the product token.
func AndroidFirefoxUA() string {
	ff := UAVersions.Firefox
	return "Mozilla/5.0 (Android 10; Mobile; rv:" + ff + ") Gecko/" + ff + " Firefox/" + ff
}

// AndroidUA is the default User-Agent of the Android app: AndroidFirefoxUA
// followed by ProductToken.
func AndroidUA() string { return AndroidFirefoxUA() + " " + ProductToken }

// IOSSafariUA returns Safari on iPhone's reduced User-Agent string
// (frozen iPhone OS version), without the product token.
func IOSSafariUA() string {
	return iosPrefix() + " Version/" + UAVersions.Safari + " Mobile/15E148 Safari/604.1"
}

// IOSUA is the default User-Agent of the iOS app on iPhone: IOSSafariUA
// followed by ProductToken, matching the Android app's UA policy.
func IOSUA() string { return IOSSafariUA() + " " + ProductToken }

// IPadUA returns the mobile User-Agent string for iPad with ProductToken.
func IPadUA() string {
	return "Mozilla/5.0 (iPad; CPU OS " + UAVersions.SafariIOSFrozen + " like Mac OS X) " + iosWebKit + " Version/" + UAVersions.Safari + " Mobile/15E148 Safari/604.1 " + ProductToken
}

// DesktopSiteUA is the User-Agent of pages shown as "Desktop site" in the
// Android app: Firefox's desktop Linux string with the product token, as
// Firefox for Android uses for desktop sites.
func DesktopSiteUA() string { return BrowserUA("linux") }

// defaultUserAgent picks DefaultUserAgent: the Android string under the
// Android shell, the iOS string on GOOS=ios, else Firefox's string for
// the host OS.
func defaultUserAgent() string {
	if androidenv.Active() {
		return AndroidUA()
	}
	if runtime.GOOS == "ios" {
		return IOSUA()
	}
	return BrowserUA(runtime.GOOS)
}

type uaCtxKey struct{}

// WithUserAgent returns a context whose fetches send ua as their
// User-Agent (and the client hints that follow from it) instead of the
// loader's: the engine uses it for the pages of a tab shown as "Desktop
// site". An empty ua changes nothing.
func WithUserAgent(ctx context.Context, ua string) context.Context {
	if ua == "" {
		return ctx
	}
	return context.WithValue(ctx, uaCtxKey{}, ua)
}

// (userAgentFor, the User-Agent of a fetch, is in uaidentity.go.)
