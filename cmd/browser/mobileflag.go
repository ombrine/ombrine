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
// default layout width), as a touch screen, and sends Chrome for
// Android's User-Agent unless -ua says otherwise.
var (
	uaFlag     = flag.String("ua", "", "headless: User-Agent for this run (\"android\" = Chrome for Android's string the Android app sends; default: desktop Chrome's for the host OS)")
	mobileFlag = flag.Bool("mobile", false, "headless: emulate the Android app's phone page setup (mobile viewport, touch screen, Chrome for Android User-Agent unless -ua is given); use with -w 412 -h 915 -dpr 2.625")
)

// headlessUA is the User-Agent of a headless run ("": the loader's
// default).
func headlessUA() string {
	ua := strings.TrimSpace(*uaFlag)
	if strings.EqualFold(ua, "android") || (ua == "" && *mobileFlag) {
		return netload.AndroidUA()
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
