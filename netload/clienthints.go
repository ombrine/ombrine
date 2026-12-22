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
// UA ("browser-go/0.1 (like Gecko)") gets "Browser not supported" pages, so
// the default UA uses Chromium's frozen format (UA reduction: minor
// version zeroed, fixed platform string) followed by our own product token,
// the way other engines identify themselves. Chromium also sends the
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
var UABrands = []UABrand{
	{Brand: "Chromium", Version: ChromeMajor},
	{Brand: "Not_A Brand", Version: "24"},
}

// UABrand is one entry of the client-hints brand list.
type UABrand struct{ Brand, Version string }

// UAPlatform is the Sec-CH-UA-Platform / userAgentData.platform value.
const UAPlatform = "Linux"

// secCHUA serializes the brand list as a structured-header list.
func secCHUA() string {
	var b strings.Builder
	for i, br := range UABrands {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(`"` + br.Brand + `";v="` + br.Version + `"`)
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
	if !strings.Contains(l.userAgent(), "Chrome/") {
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
	set("Sec-CH-UA", secCHUA())
	set("Sec-CH-UA-Mobile", "?0")
	set("Sec-CH-UA-Platform", `"`+UAPlatform+`"`)
	set("Sec-Fetch-Site", fetchMetadataSite(req.Initiator, u))
	set("Sec-Fetch-Mode", fetchMetadataMode(req.Dest))
	set("Sec-Fetch-Dest", fetchMetadataDest(req.Dest))
	if req.Dest.isNavigation() && req.Initiator == nil {
		set("Sec-Fetch-User", "?1")
	}
}
