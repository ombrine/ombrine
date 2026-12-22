package engine

import (
	"net/url"
	"strconv"
	"strings"

	"browser/internal/origin"
	"browser/netload"
)

// Framing policy of a framed response (CSP frame-ancestors, HTML
// X-Frame-Options), see SECURITY.md "Re-audit findings".
//
// CSP: every enforced policy is evaluated (each Content-Security-Policy
// header value may hold several comma-separated policies); a policy with a
// frame-ancestors directive blocks unless every ancestor's origin matches
// its source list (CSP3 "frame-ancestors" pre-navigation check: 'none',
// 'self', *, scheme sources and host sources with wildcards, ports and
// paths). Any one blocking policy blocks. Report-only policies are not
// enforced. X-Frame-Options is used only when no enforced policy has a
// frame-ancestors directive: its values (all header fields, split on
// commas) form a set; several distinct values including deny, sameorigin
// or allowall are invalid and block; deny blocks; sameorigin requires
// every ancestor to be same origin with the response.

// Bounds for hostile headers.
const (
	maxCSPPolicies = 64
	maxCSPSources  = 256
	maxXFOValues   = 64
)

// frameAllowed reports whether the response (final URL u) may be shown
// in a frame whose parent document is parent.
func frameAllowed(resp *netload.Response, parent *docState, u *url.URL) bool {
	if resp.Header == nil {
		return true
	}
	var ancestors []origin.Origin
	for a, i := parent, 0; a != nil && i < 64; a, i = a.parent, i+1 {
		ancestors = append(ancestors, a.org)
	}
	self := origin.FromURL(u)
	hasFA := false
	n := 0
	for _, hv := range resp.Header.Values("Content-Security-Policy") {
		for _, pol := range strings.Split(hv, ",") {
			if n++; n > maxCSPPolicies {
				return false // fail closed on absurd policy lists
			}
			srcs, ok := frameAncestorsDirective(pol)
			if !ok {
				continue
			}
			hasFA = true
			for _, a := range ancestors {
				if !cspSourceListMatches(srcs, a, self) {
					return false
				}
			}
		}
	}
	if hasFA {
		return true // frame-ancestors overrides X-Frame-Options
	}
	return xfoAllows(resp.Header.Values("X-Frame-Options"), ancestors, u)
}

// frameAncestorsDirective returns the source list of the first
// frame-ancestors directive of a serialized policy.
func frameAncestorsDirective(pol string) ([]string, bool) {
	for _, dir := range strings.Split(pol, ";") {
		f := strings.Fields(dir)
		if len(f) == 0 {
			continue
		}
		if !strings.EqualFold(f[0], "frame-ancestors") {
			continue
		}
		// only the first frame-ancestors directive counts (duplicates
		// are ignored by the CSP parser)
		srcs := f[1:]
		if len(srcs) > maxCSPSources {
			srcs = srcs[:maxCSPSources]
		}
		return srcs, true
	}
	return nil, false
}

// cspSourceListMatches implements CSP3 "Does url match source list in
// origin" for the origin of an ancestor (a) of a document whose origin is
// self. An opaque ancestor origin matches no source.
func cspSourceListMatches(srcs []string, a, self origin.Origin) bool {
	if len(srcs) == 0 {
		return false
	}
	if len(srcs) == 1 && strings.EqualFold(srcs[0], "'none'") {
		return false
	}
	if a.IsOpaque() || a.IsZero() {
		return false
	}
	for _, s := range srcs {
		if cspSourceMatches(s, a, self) {
			return true
		}
	}
	return false
}

func defaultPortOf(scheme string) string {
	switch scheme {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	case "ftp":
		return "21"
	}
	return ""
}

// cspSchemeMatches implements CSP3 "scheme-part matches" (pattern is a
// lowercase scheme without ':'): http matches https, ws matches wss.
func cspSchemeMatches(pattern, scheme string) bool {
	switch {
	case pattern == scheme:
		return true
	case pattern == "http" && scheme == "https", pattern == "ws" && scheme == "wss":
		return true
	}
	return false
}

func validScheme(s string) bool {
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// cspSourceMatches matches one source expression against the ancestor
// origin a (a tuple origin); self is the protected document's origin.
func cspSourceMatches(src string, a, self origin.Origin) bool {
	s := strings.ToLower(src)
	scheme, host := a.Scheme(), a.Host()
	port := a.Port()
	if port == "" {
		port = defaultPortOf(scheme)
	}
	switch {
	case s == "*":
		// network schemes, or the protected document's own scheme
		switch scheme {
		case "http", "https", "ws", "wss":
			return true
		}
		return !self.IsOpaque() && scheme == self.Scheme()
	case s == "'self'":
		if self.IsOpaque() {
			return false
		}
		if a.SameOrigin(self) {
			return true
		}
		// secure upgrade: http://host (default port) matches https://host
		sp := self.Port()
		if sp == "" {
			sp = defaultPortOf(self.Scheme())
		}
		return host == self.Host() && self.Scheme() == "http" && scheme == "https" &&
			(sp == "80" && port == "443" || sp == port)
	case strings.HasPrefix(s, "'"):
		return false // nonces, hashes and other keywords never match an ancestor
	}
	// scheme-source: "https:"
	if strings.HasSuffix(s, ":") && !strings.Contains(s, "/") {
		sc := strings.TrimSuffix(s, ":")
		return validScheme(sc) && cspSchemeMatches(sc, scheme)
	}
	// host-source: [scheme "://"] host [":" port] [path]
	rest := s
	pscheme := ""
	if i := strings.Index(rest, "://"); i >= 0 {
		pscheme = rest[:i]
		if !validScheme(pscheme) {
			return false
		}
		rest = rest[i+3:]
	}
	path := ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest, path = rest[:i], rest[i:]
	}
	phost, pport := rest, ""
	if strings.HasPrefix(phost, "[") {
		return false // IPv6 literals are not valid host-sources
	}
	if i := strings.LastIndexByte(phost, ':'); i >= 0 {
		phost, pport = phost[:i], phost[i+1:]
		if pport == "" {
			return false
		}
	}
	if phost == "" {
		return false
	}
	// scheme
	if pscheme != "" {
		if !cspSchemeMatches(pscheme, scheme) {
			return false
		}
	} else {
		ss := self.Scheme()
		if self.IsOpaque() || ss == "" {
			return false
		}
		if !(scheme == ss || ss == "http" && scheme == "https") {
			return false
		}
	}
	// host
	if strings.HasPrefix(phost, "*") {
		if phost == "*" {
			// a bare * host matches any host
		} else if !strings.HasPrefix(phost, "*.") {
			return false
		} else if suf := phost[1:]; !strings.HasSuffix(host, suf) || len(host) <= len(suf) {
			return false
		}
	} else if phost != host {
		return false
	}
	// port
	switch {
	case pport == "*":
	case pport == "":
		dp := defaultPortOf(scheme)
		if pscheme != "" && !(pscheme == "http" && scheme == "https") {
			dp = defaultPortOf(pscheme)
		}
		if port != dp {
			return false
		}
	default:
		pn, err := strconv.Atoi(pport)
		if err != nil || pn < 0 || pn > 65535 {
			return false
		}
		pp := strconv.Itoa(pn)
		if pp != port && !(pp == "80" && port == "443" && scheme == "https") {
			return false
		}
	}
	// path: the URL of an ancestor's origin has the path "/"
	if path != "" && path != "/" {
		return false
	}
	return true
}

// xfoAllows implements HTML "check a navigation response's adherence to
// X-Frame-Options" (no frame-ancestors directive present).
func xfoAllows(fields []string, ancestors []origin.Origin, u *url.URL) bool {
	set := map[string]bool{}
	for _, f := range fields {
		for _, v := range strings.Split(f, ",") {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "" {
				continue
			}
			set[v] = true
			if len(set) > maxXFOValues {
				return false
			}
		}
	}
	if len(set) == 0 {
		return true
	}
	if len(set) > 1 {
		// conflicting values: invalid, block if any recognized value is
		// present; only unknown values are ignored
		if set["deny"] || set["allowall"] || set["sameorigin"] {
			return false
		}
		return true
	}
	switch {
	case set["deny"]:
		return false
	case set["sameorigin"]:
		for _, a := range ancestors {
			if !origin.SameOriginURL(a, u) {
				return false
			}
		}
	}
	return true
}
