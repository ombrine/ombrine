package netload

import (
	"net/http"
	"net/url"
	"strings"
)

// User-Agent and request metadata headers.
//
// Sites (and bot-detection services in front of them) classify browsers by
// the User-Agent string and the headers Chromium sends with it. An unknown
// UA ("browser-go/0.1 (like Gecko)") gets "Browser not supported" pages,
// and even an extra product token after a Chromium UA gets the mobile site
// from some servers (twitch.tv redirected "... Safari/537.36 browser-go/0.1"
// to m.twitch.tv), so the default UA is exactly the desktop Chrome string
// of the host OS in Chromium's frozen format (UA reduction: minor version
// zeroed, fixed platform string). We identify ourselves only in the
// client-hints brand list ("browser-go", the way Edge, Opera and Brave add
// their own brand), which servers must not depend on. Chromium also sends the
// low-entropy User-Agent client hints and the Fetch Metadata headers to
// potentially trustworthy origins; a Chromium UA without them is an
// inconsistency that bot checks look for, so they are sent here with the
// same rules.

// ChromeMajor is the Chromium major version the default UA claims
// compatibility with.
const ChromeMajor = "156"

// UABrands is the brand list of the User-Agent client hints (Sec-CH-UA,
// navigator.userAgentData.brands), in order. "Not_A Brand" is the GREASE
// entry Chromium inserts so that servers do not depend on a fixed list.
// The "Chromium" entry's version follows the UA string's major version
// (ChromeMajorOf).
var UABrands = []UABrand{
	{Brand: "Chromium", Version: ChromeMajor},
	{Brand: "Not_A Brand", Version: "24"},
	{Brand: "browser-go", Version: BrowserGoMajor},
}

// BrowserGoMajor is the version of our own client-hints brand.
const BrowserGoMajor = "0"

// UABrand is one entry of the client-hints brand list.
type UABrand struct{ Brand, Version string }

// ChromeUA returns desktop Chrome's reduced User-Agent string for an OS
// (runtime.GOOS values; unknown systems get the Linux string).
func ChromeUA(goos string) string {
	platform := "X11; Linux x86_64" // frozen by UA reduction, arm64 included
	switch goos {
	case "windows":
		platform = "Windows NT 10.0; Win64; x64"
	case "darwin":
		platform = "Macintosh; Intel Mac OS X 10_15_7"
	}
	return "Mozilla/5.0 (" + platform + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Safari/537.36"
}

// UAPlatform is the Sec-CH-UA-Platform / userAgentData.platform value of
// the default UA.
var UAPlatform = UAPlatformOf(DefaultUserAgent)

// UAPlatformOf is the client-hints platform a UA string claims ("Windows",
// "macOS", "Linux", "Android", "Chrome OS", "iOS"), so that a custom UA
// (cfg.UserAgent) and its hints agree.
func UAPlatformOf(ua string) string {
	switch {
	case strings.Contains(ua, "Android"):
		return "Android"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		return "iOS"
	case strings.Contains(ua, "Windows"):
		return "Windows"
	case strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Mac OS X"):
		return "macOS"
	case strings.Contains(ua, "CrOS"):
		return "Chrome OS"
	case strings.Contains(ua, "Linux"), strings.Contains(ua, "X11"):
		return "Linux"
	}
	return "Unknown"
}

// UAMobile reports whether a UA string claims a mobile device
// (Sec-CH-UA-Mobile, userAgentData.mobile).
func UAMobile(ua string) bool { return strings.Contains(ua, " Mobile") }

// NavigatorPlatformOf is navigator.platform for a UA string, as Chrome
// reports it on that OS (not reduced, unlike the UA).
func NavigatorPlatformOf(ua, goarch string) string {
	switch UAPlatformOf(ua) {
	case "Windows":
		return "Win32"
	case "macOS":
		return "MacIntel"
	case "Android":
		return "Linux armv81"
	case "iOS":
		return "iPhone"
	}
	if goarch == "arm64" {
		return "Linux aarch64"
	}
	return "Linux x86_64"
}

// ChromeMajorOf returns the Chrome major version in a UA string
// (ChromeMajor if there is none).
func ChromeMajorOf(ua string) string {
	if _, rest, ok := strings.Cut(ua, "Chrome/"); ok {
		if v, _, _ := strings.Cut(rest, "."); v != "" && len(v) <= 4 {
			for i := 0; i < len(v); i++ {
				if v[i] < '0' || v[i] > '9' {
					return ChromeMajor
				}
			}
			return v
		}
	}
	return ChromeMajor
}

// secCHUA serializes the brand list as a structured-header list.
func secCHUA(ua string) string {
	major := ChromeMajorOf(ua)
	var b strings.Builder
	for i, br := range UABrands {
		if i > 0 {
			b.WriteString(", ")
		}
		v := br.Version
		if br.Brand == "Chromium" {
			v = major
		}
		b.WriteString(`"` + br.Brand + `";v="` + v + `"`)
	}
	return b.String()
}

// fetchMetadataMode is the Sec-Fetch-Mode default for a destination (the
// caller may pass the real request mode in its headers instead).
func fetchMetadataMode(d Destination) string {
	switch d {
	case DestDocument, DestIframe:
		return "navigate"
	case DestEmpty, DestFont:
		return "cors"
	}
	return "no-cors"
}

func fetchMetadataDest(d Destination) string {
	switch d {
	case DestMedia:
		return "video"
	}
	return d.String()
}

// fetchMetadataSite computes Sec-Fetch-Site for a request from initiator
// to u ("none" for browser-initiated navigations).
func fetchMetadataSite(initiator, u *url.URL) string {
	if initiator == nil {
		return "none"
	}
	is, us := strings.ToLower(initiator.Scheme), strings.ToLower(u.Scheme)
	if is == us && strings.EqualFold(initiator.Hostname(), u.Hostname()) && effectivePort(initiator) == effectivePort(u) {
		return "same-origin"
	}
	if is == us && strings.EqualFold(registrableDomain(strings.ToLower(initiator.Hostname())), registrableDomain(strings.ToLower(u.Hostname()))) {
		return "same-site"
	}
	return "cross-site"
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	}
	return ""
}

// setClientHintHeaders adds the User-Agent client hints and Fetch Metadata
// headers Chromium sends. Both are only sent to potentially trustworthy
// URLs (Upgrade-Insecure-Requests goes with every navigation), and only
// when the UA is Chromium-like (a custom UA string that
// does not claim Chromium gets neither). Headers the caller already set
// (for example the real Sec-Fetch-Mode of a fetch()) are kept.
func (l *Loader) setClientHintHeaders(h http.Header, req *Request, u *url.URL) {
	ua := l.userAgent()
	if !strings.Contains(ua, "Chrome/") {
		return
	}
	set := func(k, v string) {
		if h.Get(k) == "" {
			h.Set(k, v)
		}
	}
	if req.Dest.isNavigation() {
		set("Upgrade-Insecure-Requests", "1")
	}
	if !IsPotentiallyTrustworthy(u) {
		return
	}
	set("Sec-CH-UA", secCHUA(ua))
	mobile := "?0"
	if UAMobile(ua) {
		mobile = "?1"
	}
	set("Sec-CH-UA-Mobile", mobile)
	set("Sec-CH-UA-Platform", `"`+UAPlatformOf(ua)+`"`)
	set("Sec-Fetch-Site", fetchMetadataSite(req.Initiator, u))
	set("Sec-Fetch-Mode", fetchMetadataMode(req.Dest))
	set("Sec-Fetch-Dest", fetchMetadataDest(req.Dest))
	if req.Dest.isNavigation() && req.Initiator == nil {
		set("Sec-Fetch-User", "?1")
	}
}
