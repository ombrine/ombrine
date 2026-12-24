package netload

import (
	"context"
	"runtime"

	"browser/internal/androidenv"
)

// The Android app (internal/androidenv) sends Chrome for Android's
// reduced User-Agent string, with the same version logic and product
// token as the desktop one:
//
//	Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36 Ombrine/0.1
//
// Its client hints follow from the string (clienthints.go):
// Sec-CH-UA-Mobile ?1, Sec-CH-UA-Platform "Android", and
// navigator.userAgentData.mobile true. Desktop builds keep BrowserUA.

// AndroidChromeUA returns Chrome for Android's reduced User-Agent string
// (UA reduction freezes the Android version at 10 and the model at "K"),
// without the product token.
func AndroidChromeUA() string {
	return "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Mobile Safari/537.36"
}

// AndroidUA is the default User-Agent of the Android app: AndroidChromeUA
// followed by ProductToken.
func AndroidUA() string { return AndroidChromeUA() + " " + ProductToken }

// DesktopSiteUA is the User-Agent of pages shown as "Desktop site" in the
// Android app: Chrome's desktop Linux string, as Chrome for Android uses.
func DesktopSiteUA() string { return BrowserUA("linux") }

// defaultUserAgent picks DefaultUserAgent: the Android string under the
// Android shell, else desktop Chrome's string for the host OS.
func defaultUserAgent() string {
	if androidenv.Active() {
		return AndroidUA()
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

// userAgentFor is the User-Agent of a fetch with context ctx.
func (l *Loader) userAgentFor(ctx context.Context) string {
	if ua, _ := ctx.Value(uaCtxKey{}).(string); ua != "" {
		return ua
	}
	return l.userAgent()
}
