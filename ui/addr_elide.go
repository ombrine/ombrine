package ui

import (
	"strings"

	"golang.org/x/net/publicsuffix"
)

// The unfocused address bar emphasizes the site: the registrable domain
// (and port) in the text colour, the scheme, subdomains and path dimmed.
// A host too long for the bar is elided from the left ("…" before the
// subdomains that fit) so the registrable domain always shows: a host
// like accounts.google.com.signin.<60 characters>.evil.example cannot
// push the real site out of view. The site information popup's header
// and tab hover cards left-elide the host the same way.

// splitAddrHost splits a display URL into what comes before the
// registrable domain (scheme, subdomains), the registrable domain with
// the port, and the rest (path, query, fragment). ok is false for text
// without a host (search terms, about: and data: URLs).
func splitAddrHost(s string) (pre, site, post string, ok bool) {
	i := strings.Index(s, "://")
	if i <= 0 {
		return "", "", "", false
	}
	// Only hierarchical web schemes (and view-source: wrapping them) have
	// an authority/host to highlight; non-hierarchical schemes (data:,
	// javascript:, blob:) can contain "://" in their payload and must not
	// be parsed as hosts.
	scheme := s[:i]
	if strings.HasPrefix(strings.ToLower(scheme), "view-source:") {
		scheme = scheme[len("view-source:"):]
	}
	if !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
		return "", "", "", false
	}
	hs := i + 3
	he := len(s)
	if j := strings.IndexAny(s[hs:], "/?#"); j >= 0 {
		he = hs + j
	}
	hostport := s[hs:he]
	if hostport == "" || strings.ContainsAny(hostport, "@ ") {
		return "", "", "", false
	}
	host, port := hostport, ""
	if strings.HasPrefix(host, "[") {
		if j := strings.IndexByte(host, ']'); j > 0 {
			host, port = host[:j+1], host[j+1:]
		}
	} else if j := strings.LastIndexByte(host, ':'); j >= 0 {
		host, port = host[:j], host[j:]
	}
	reg := host
	if !strings.HasPrefix(host, "[") && strings.IndexByte(host, '.') > 0 && !isNumericHost(host) {
		if d, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimSuffix(host, ".")); err == nil && len(d) <= len(host) {
			reg = host[len(host)-len(d):]
			if strings.HasSuffix(host, ".") {
				reg = host[len(host)-len(d)-1:]
			}
		}
	}
	return s[:hs] + host[:len(host)-len(reg)], reg + port, s[he:], true
}

// isNumericHost reports a dotted IPv4 address.
func isNumericHost(h string) bool {
	return strings.Trim(h, "0123456789.") == ""
}

// paintAddrUnfocused draws the unfocused address bar text s at x,
// baseline base, in maxW pixels.
func (b *Browser) paintAddrUnfocused(p *painter, s string, x, base, maxW float64) {
	pre, site, post, ok := splitAddrHost(s)
	if !ok {
		p.text(s, x, base, maxW, colText)
		return
	}
	if b.phoneLayout() {
		pre = phoneAddrPre(pre) // phone_chrome.go: no scheme, no www.
	}
	siteW := p.measure(site)
	if siteW+p.measure("…") > maxW {
		p.text(leftElide(p, pre+site, maxW), x, base, 0, colText) // a narrow bar: the end of the domain
		return
	}
	elided := p.measure(pre)+siteW > maxW
	if elided {
		pre = leftElide(p, pre, maxW-siteW)
	}
	preW := p.measure(pre)
	p.text(pre, x, base, 0, colTextDim)
	p.text(site, x+preW, base, 0, colText)
	if rest := maxW - preW - siteW; !elided && rest > 0 && post != "" { // (an elided host leaves no room for the path)
		p.text(clipRunes(post, 2048), x+preW+siteW, base, rest, colTextDim) // ends with an ellipsis
	}
}

// leftElide returns "…" and the longest end of s that fit in maxW
// pixels ("…" alone when nothing fits).
func leftElide(p *painter, s string, maxW float64) string {
	if s == "" || p.measure(s) <= maxW {
		return s
	}
	r := []rune(clipRunes(s, maxPaintRunes))
	lo, hi := 0, len(r) // the number of runes dropped from the left
	for lo < hi {
		mid := (lo + hi) / 2
		if p.measure("…"+string(r[mid:])) <= maxW {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return "…" + string(r[lo:])
}

// elideHostLeft fits a host name (the site information header, tab
// hover cards) in maxW pixels, dropping subdomains from the left first.
// Anything else (an about: or data: URL) is returned as it is, for the
// painter's ellipsis at the end.
func elideHostLeft(p *painter, host string, maxW float64) string {
	if strings.ContainsAny(host, "/,?#@ ") || p.measure(host) <= maxW {
		return host
	}
	pre, site, _, ok := splitAddrHost("https://" + host)
	if !ok {
		return leftElide(p, host, maxW)
	}
	pre = strings.TrimPrefix(pre, "https://")
	siteW := p.measure(site)
	if siteW+p.measure("…") > maxW {
		return leftElide(p, host, maxW) // the domain alone does not fit: its end shows
	}
	return leftElide(p, pre, maxW-siteW) + site
}
