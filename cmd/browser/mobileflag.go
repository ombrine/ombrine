package main

import (
	"flag"
	"image"
	"strings"

	"browser/engine"
	"browser/netload"
	"browser/platform"
)

// Headless mobile emulation, for reproducing what the Android app shows
// on a desktop (as Chromium's device emulation does): -mobile lays the
// page out with a mobile viewport (<meta name="viewport">, 980 px
// default layout width), as a touch screen, and sends Firefox for
// Android's User-Agent (with the product token) unless -ua says otherwise.
var (
	uaFlag     = flag.String("ua", "", "headless and -mcp: browser identity or User-Agent for this run: an identity name such as chrome-windows, edge-macos, firefox-linux, safari-ios, auto-android (\"android\" = the Android app's string), chrome (this device's system), curl or wget (see about:settings, Site compatibility), or any other string sent as is; default: the profile's setting, else Firefox's string for the host OS")
	mobileFlag = flag.Bool("mobile", false, "headless: emulate the Android app's phone page setup (mobile viewport, touch screen, Firefox for Android User-Agent unless -ua is given); use with -w 412 -h 915 -dpr 2.625")
)

// headlessUA is the User-Agent of a headless run ("": the loader's
// default, or the profile's browser identity). -ua takes an identity
// name (netload.ParseUAIdentity: "firefox-linux", "safari-ios", "curl",
// "android" for the Android app's own string) or a literal string.
func headlessUA() string {
	ua := strings.TrimSpace(*uaFlag)
	if ua == "" && *mobileFlag {
		return netload.AndroidUA()
	}
	if id, ok := netload.ParseUAIdentity(ua); ok && ua != "" {
		if id.IsAuto() {
			return ""
		}
		if !id.Valid(netload.DeviceUAOS()) { // "safari" on Linux: Safari on macOS
			id = engine.NormalizeUAIdentity(id)
		}
		return id.Resolve(false).UA
	}
	return ua
}

// applyMobileFlags sets -ua and -mobile on a headless page's config.
func applyMobileFlags(cfg *engine.Config) {
	if ua := headlessUA(); ua != "" {
		cfg.UserAgent = ua
		if cfg.Loader != nil && cfg.Loader.UserAgent == "" {
			cfg.Loader.UserAgent = ua
		}
	}
	if *mobileFlag {
		cfg.MobileViewport = true
		cfg.MaxTouchPoints = platform.MaxTouchPoints
		// a phone's screen is the window (screen.width, device-width
		// media queries), not the 1920x1080 headless default
		r := image.Rect(0, 0, cfg.Width, cfg.Height)
		cfg.Screen = func() (platform.ScreenInfo, bool) {
			return platform.ScreenInfo{Monitor: r, Work: r, Frame: r}, true
		}
	}
}
