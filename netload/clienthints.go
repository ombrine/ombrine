package netload

import (
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"

	"browser/internal/brand"
	"browser/internal/buildinfo"
)

// User-Agent and request metadata headers.
//
// Sites (and bot-detection services in front of them) classify browsers by
// the User-Agent string and the headers that go with it. An unknown UA
// ("browser-go/0.1 (like Gecko)") gets "Browser not supported" pages, so
// the default UA is Firefox's string for the host OS followed by a product
// token:
//
//	Mozilla/5.0 (X11; Linux x86_64; rv:162.0) Gecko/20100101 Firefox/162.0 Ombrine/0.1
//
// The token (owner decision, 2026-12-23; Firefox default decision,
// 2026-12-26) is a small, rare-browser fingerprinting signal, kept coarse
// (major.minor only); see engine/SECURITY.md. Firefox does not send
// Sec-CH-UA* client hints or expose navigator.userAgentData, so the
// default identity omits them too and sends Fetch Metadata headers and
// Upgrade-Insecure-Requests alongside Firefox's Accept and Accept-Language
// formats.
//
// ChromeUA, ChromeMajor, ChromeFullVersion and UABrands stay for the
// explicit Chrome and Edge identities (uaidentity.go) and for custom
// Chromium-format User-Agent strings, which still send low- and
// high-entropy User-Agent client hints with the same rules Chromium uses.

// ChromeMajor is the Chromium major version the Chrome and Edge identities
// claim compatibility with.
const ChromeMajor = "156"

// ChromeFullVersion is the full Chrome 156 build version the Chrome and
// Edge identities report in Sec-CH-UA-Full-Version(-List) and
// navigator.userAgentData (Chromium's own value for that release); their
// User-Agent strings keep the reduced "156.0.0.0".
const ChromeFullVersion = "156.0.8078.73"

// ProductVersion is the product version in the UA token and the
// high-entropy client hints: major.minor of the build's release version
// (internal/buildinfo), or "0.1" for a build without one.
var ProductVersion = productVersion(buildinfo.Build().Version)

// ProductMajor is the product's major version (its client-hints brand
// version).
var ProductMajor, _, _ = strings.Cut(ProductVersion, ".")

// ProductToken is the product token appended to the default UA
// ("Ombrine/0.1").
var ProductToken = brand.Name + "/" + ProductVersion

// productVersion returns major.minor of a semantic version, else "0.1".
func productVersion(v string) string {
	pv, err := buildinfo.ParseVersion(v)
	if v == "" || err != nil {
		return "0.1"
	}
	return strconv.FormatUint(pv.Major, 10) + "." + strconv.FormatUint(pv.Minor, 10)
}

// UABrands is the default brand list of the User-Agent client hints
// (Sec-CH-UA, navigator.userAgentData.brands), in order: Chromium's
// GREASE brand, "Chromium" and the product, permuted and greased as
// Chromium does for ChromeMajor (chromiumBrands, uaidentity.go), so that
// the list matches the major version the UA string claims. The
// product's entry carries ProductMajor. A custom Chrome-format UA with
// another major gets that major's list (legacyUAProfile).
var UABrands = defaultBrands(ChromeMajor)

// defaultBrands is the product's brand list for a Chromium major.
func defaultBrands(major string) []UABrand {
	mi, _ := strconv.Atoi(major)
	bs := chromiumBrands(mi, brand.Name, major)
	for i := range bs {
		if bs[i].Brand == brand.Name {
			bs[i].Version = ProductMajor
		}
	}
	return bs
}

// UABrand is one entry of the client-hints brand list.
type UABrand struct{ Brand, Version string }

// BrowserUA returns the default User-Agent string for an OS: FirefoxUA
// followed by ProductToken.
func BrowserUA(goos string) string { return FirefoxUA(goos) + " " + ProductToken }

// FirefoxUA returns Firefox's User-Agent string for an OS (runtime.GOOS
// values; unknown systems get the Linux string), without the product
// token.
func FirefoxUA(goos string) string { return firefoxUA(goos, runtime.GOARCH) }

func firefoxUA(goos, goarch string) string {
	ff := UAVersions.Firefox
	switch goos {
	case "windows":
		return "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:" + ff + ") Gecko/20100101 Firefox/" + ff
	case "darwin":
		return "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:" + ff + ") Gecko/20100101 Firefox/" + ff
	case "android":
		return AndroidFirefoxUA()
	}
	linuxArch := "Linux x86_64"
	if goarch == "arm64" {
		linuxArch = "Linux aarch64"
	}
	return "Mozilla/5.0 (X11; " + linuxArch + "; rv:" + ff + ") Gecko/20100101 Firefox/" + ff
}

// ChromeUA returns desktop Chrome's reduced User-Agent string for an OS
// (runtime.GOOS values; unknown systems get the Linux string), without
// the product token.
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

// fetchMetadataSite computes Sec-Fetch-Site for a single pair of URLs.
func fetchMetadataSite(initiator, u *url.URL) string {
	if initiator == nil {
		return "none"
	}
	initiator = siteURL(initiator)
	u = siteURL(u)
	is, us := strings.ToLower(initiator.Scheme), strings.ToLower(u.Scheme)
	if is != "http" && is != "https" && is != "ws" && is != "wss" {
		return "cross-site"
	}
	if is == us && strings.EqualFold(initiator.Hostname(), u.Hostname()) && effectivePort(initiator) == effectivePort(u) {
		return "same-origin"
	}
	if is == us && strings.EqualFold(registrableDomain(strings.ToLower(initiator.Hostname())), registrableDomain(strings.ToLower(u.Hostname()))) {
		return "same-site"
	}
	return "cross-site"
}

func fetchSiteRank(s string) int {
	switch s {
	case "none":
		return 0
	case "same-origin":
		return 1
	case "same-site":
		return 2
	default:
		return 3 // cross-site
	}
}

// fetchMetadataSiteChain computes Sec-Fetch-Site per W3C Fetch Metadata
// §2.1 across the initiator, any prior redirect hops, and CrossSiteAncestor.
func fetchMetadataSiteChain(req *Request, earlier []*url.URL, u *url.URL) string {
	if req.Initiator == nil && len(earlier) == 0 {
		return "none"
	}
	site := "same-origin"
	if req.Initiator != nil {
		site = fetchMetadataSite(req.Initiator, u)
	}
	if req.Dest != DestDocument && req.CrossSiteAncestor {
		return "cross-site"
	}
	for _, prev := range earlier {
		if s := fetchMetadataSite(prev, u); fetchSiteRank(s) > fetchSiteRank(site) {
			site = s
		}
	}
	return site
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
// headers. Both are only sent to potentially trustworthy URLs
// (Upgrade-Insecure-Requests goes with every navigation). What is sent
// follows the UA string's profile (uaidentity.go): Chromium strings
// (Chrome, Edge, custom "Chrome/" UAs) get all of them, the default
// (Firefox), Firefox and Safari identities get the Fetch Metadata headers
// and Upgrade-Insecure-Requests with no client hints, and the
// command-line tools and other custom strings get neither. Headers the
// caller already set (for example the real Sec-Fetch-Mode of a fetch())
// are kept.
func (l *Loader) setClientHintHeaders(h http.Header, req *Request, earlier []*url.URL, u *url.URL) {
	ua := h.Get("User-Agent") // the loader's, or the fetch's (WithUserAgent)
	p := UAProfileOf(ua)
	if !p.FetchMetadata {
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
	if p.ClientHints {
		set("Sec-CH-UA", brandHeader(p.Brands))
		mobile := "?0"
		if p.Mobile {
			mobile = "?1"
		}
		set("Sec-CH-UA-Mobile", mobile)
		set("Sec-CH-UA-Platform", `"`+p.CHPlatform+`"`)
		setHighEntropyHints(h, l.acceptCH.hintsFor(req, u), p) // acceptch.go: what the origin asked for
	}
	site := fetchMetadataSiteChain(req, earlier, u)
	set("Sec-Fetch-Site", site)
	set("Sec-Fetch-Mode", fetchMetadataMode(req.Dest))
	set("Sec-Fetch-Dest", fetchMetadataDest(req.Dest))
	if req.Dest.isNavigation() && req.Initiator == nil && (len(earlier) == 0 || site == "same-origin") {
		set("Sec-Fetch-User", "?1")
	}
}

// brandHeader serializes a brand list as a structured-header list
// (Sec-CH-UA, Sec-CH-UA-Full-Version-List).
func brandHeader(bs []UABrand) string {
	var b strings.Builder
	for i, br := range bs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(`"` + br.Brand + `";v="` + br.Version + `"`)
	}
	return b.String()
}
