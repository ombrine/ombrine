package netload

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// maxURLLen bounds URL strings we parse (data: URLs have their own cap).
const maxURLLen = 2 << 20

var (
	ErrInvalidURL = errors.New("netload: invalid URL")
)

var specialSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "ftp": true, "file": true}

var defaultPorts = map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443", "ftp": "21"}

// urlScheme returns the scheme of s (lowercased) if s starts with a
// WHATWG scheme followed by ':', else "".
func urlScheme(s string) (scheme string, rest string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case isASCIIAlpha(c):
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		case i > 0 && c == ':':
			return strings.ToLower(s[:i]), s[i+1:]
		default:
			return "", s
		}
	}
	return "", s
}

// preprocessURL applies the WHATWG input normalization: strip leading and
// trailing C0 controls/space, remove tab and newlines.
func preprocessURL(s string) string {
	i, j := 0, len(s)
	for i < j && s[i] <= 0x20 {
		i++
	}
	for j > i && s[j-1] <= 0x20 {
		j--
	}
	s = s[i:j]
	if strings.ContainsAny(s, "\t\n\r") {
		s = strings.Map(func(r rune) rune {
			if r == '\t' || r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, s)
	}
	return s
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// fixPercent escapes '%' signs not followed by two hex digits (which
// net/url rejects but WHATWG URLs keep verbatim).
func fixPercent(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && !(i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2])) {
			b.WriteString("%25")
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// encodeSet percent-encodes bytes of s that are C0 controls, space, '"',
// '<', '>', '`' (when frag), DEL or non-ASCII (UTF-8 bytes).
func encodeSet(s string, frag bool) string {
	need := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '"' || c == '<' || c == '>' || (frag && c == '`') {
			need = true
			break
		}
	}
	if !need {
		return s
	}
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '"' || c == '<' || c == '>' || (frag && c == '`') {
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// ParseURL parses an absolute URL with WHATWG-style leniency.
func ParseURL(s string) (*url.URL, error) {
	return Resolve(nil, s)
}

// Resolve parses ref relative to base (which may be nil for absolute
// refs) following WHATWG URL basics: whitespace stripping, backslashes as
// slashes for special schemes, scheme-relative and same-scheme relative
// references, lowercase hosts with IDNA, default port removal, dot-segment
// removal and percent-encoding of spaces and non-ASCII.
func Resolve(base *url.URL, ref string) (*url.URL, error) {
	if len(ref) > maxDataURLLen {
		return nil, ErrInvalidURL
	}
	ref = preprocessURL(ref)
	scheme, rest := urlScheme(ref)
	if scheme == "data" {
		return parseDataURLString(ref)
	}
	if len(ref) > maxURLLen {
		return nil, ErrInvalidURL
	}
	baseSpecial := base != nil && specialSchemes[strings.ToLower(base.Scheme)]
	special := specialSchemes[scheme] || (scheme == "" && baseSpecial)
	if special {
		// Backslashes count as slashes before the query/fragment.
		end := strings.IndexAny(ref, "?#")
		if end < 0 {
			end = len(ref)
		}
		if strings.Contains(ref[:end], "\\") {
			ref = strings.ReplaceAll(ref[:end], "\\", "/") + ref[end:]
			scheme, rest = urlScheme(ref)
		}
		if scheme != "" && base != nil && strings.EqualFold(base.Scheme, scheme) && scheme != "file" && !strings.HasPrefix(rest, "//") {
			// "http:foo" relative to an http base is a relative reference.
			ref = rest
			scheme = ""
		} else if scheme != "" && scheme != "file" && specialSchemes[scheme] && !strings.HasPrefix(rest, "//") {
			// "http:/example.com/x" or "http:example.com": special
			// authority-ignore-slashes state.
			ref = scheme + "://" + strings.TrimLeft(rest, "/")
		}
	}
	if scheme == "file" {
		ref = fileDriveURL(ref)
	}
	if base == nil && scheme == "" {
		return nil, ErrInvalidURL
	}
	// Normalize query/fragment encoding before handing to net/url.
	fixed := fixPercent(ref)
	frag := ""
	if i := strings.IndexByte(fixed, '#'); i >= 0 {
		frag = fixed[i+1:]
		fixed = fixed[:i]
	}
	if i := strings.IndexByte(fixed, '?'); i >= 0 {
		fixed = fixed[:i+1] + encodeSet(fixed[i+1:], false)
	}
	var u *url.URL
	var err error
	if base != nil {
		u, err = base.Parse(fixed)
	} else {
		u, err = url.Parse(fixed)
		if err == nil {
			u = (&url.URL{}).ResolveReference(u) // removes dot segments
		}
	}
	if err != nil {
		return nil, ErrInvalidURL
	}
	u.Fragment, u.RawFragment = "", ""
	if frag != "" {
		raw := encodeSet(frag, true)
		f, ferr := url.PathUnescape(raw)
		if ferr != nil {
			f = raw
		}
		u.Fragment, u.RawFragment = f, raw
	}
	if err := normalizeURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

// normalizeURL lowercases/IDNA-encodes the host of special URLs, removes
// default ports and ensures a "/" path.
func normalizeURL(u *url.URL) error {
	u.Scheme = strings.ToLower(u.Scheme)
	if !specialSchemes[u.Scheme] {
		return nil
	}
	if u.Opaque != "" {
		// e.g. "http:foo" without base; treat as host.
		return ErrInvalidURL
	}
	host, port := u.Host, ""
	if h, p, err := net.SplitHostPort(u.Host); err == nil {
		host, port = h, p
	} else if strings.HasSuffix(u.Host, ":") {
		host = strings.TrimSuffix(u.Host, ":")
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return ErrInvalidURL
		}
		port = strconv.Itoa(n)
		if defaultPorts[u.Scheme] == port {
			port = ""
		}
	}
	if u.Scheme != "file" {
		if host == "" {
			return ErrInvalidURL
		}
		if strings.HasPrefix(host, "[") || net.ParseIP(host) != nil {
			// IP literal: keep as is (lowercase).
			host = strings.ToLower(host)
		} else {
			h, err := url.PathUnescape(host)
			if err != nil {
				return ErrInvalidURL
			}
			ascii, err := idna.Lookup.ToASCII(strings.ToLower(h))
			if err != nil {
				// Be lenient with underscores and similar (common in practice).
				ascii, err = idna.Punycode.ToASCII(strings.ToLower(h))
				if err != nil {
					return ErrInvalidURL
				}
			}
			if strings.ContainsAny(ascii, " #%/:<>?@[\\]^|") {
				return ErrInvalidURL
			}
			host = ascii
			if endsInNumber(host) {
				// WHATWG IPv4 parser (after IDNA, as in the spec):
				// 0x7f000001, 2130706433, 0177.0.0.1 and 127.1 all mean
				// 127.0.0.1, and a proxy or resolver would read them so;
				// any other host ending in a number is invalid.
				ip, ok := parseIPv4Number(host)
				if !ok {
					return ErrInvalidURL
				}
				host = ip.String()
			}
		}
	} else if strings.EqualFold(host, "localhost") {
		host = ""
	}
	// Forbidden host code points that the checks above do not cover: C0
	// controls, space and DEL (e.g. smuggled in as "%250d" or in an IPv6
	// zone). Such a host must never become an origin or cookie host.
	for i := 0; i < len(host); i++ {
		if host[i] <= 0x20 || host[i] == 0x7f {
			return ErrInvalidURL
		}
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if port != "" {
		u.Host = host + ":" + port
	} else {
		u.Host = host
	}
	if u.Path == "" {
		u.Path = "/"
		u.RawPath = ""
	}
	return nil
}

// endsInNumber implements the WHATWG URL "ends in a number checker" on
// a lowercase ASCII host: its last label (ignoring one trailing dot) is
// decimal digits or "0x" followed by hex digits.
func endsInNumber(h string) bool {
	h = strings.TrimSuffix(h, ".")
	if i := strings.LastIndexByte(h, '.'); i >= 0 {
		h = h[i+1:]
	}
	if h == "" {
		return false
	}
	if strings.Trim(h, "0123456789") == "" {
		return true
	}
	if strings.HasPrefix(h, "0x") || strings.HasPrefix(h, "0X") {
		for i := 2; i < len(h); i++ {
			if !isHex(h[i]) {
				return false
			}
		}
		return true
	}
	return false
}

// parseIPv4Number implements the WHATWG URL IPv4 parser: 1-4 dot-separated
// numbers, each decimal, octal (leading 0) or hex (0x), the last one
// filling the remaining bytes. Validation errors that WHATWG tolerates
// (non-decimal parts) are accepted; failures return false.
func parseIPv4Number(h string) (netip.Addr, bool) {
	parts := strings.Split(h, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 || len(parts) == 0 {
		return netip.Addr{}, false
	}
	var nums [4]uint64
	for i, p := range parts {
		n, ok := parseIPv4Part(p)
		if !ok {
			return netip.Addr{}, false
		}
		nums[i] = n
	}
	last := len(parts) - 1
	for i := 0; i < last; i++ {
		if nums[i] > 255 {
			return netip.Addr{}, false
		}
	}
	if nums[last] >= 1<<(8*(5-len(parts))) {
		return netip.Addr{}, false
	}
	v := nums[last]
	for i := 0; i < last; i++ {
		v += nums[i] << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true
}

// parseIPv4Part parses one IPv4 number (WHATWG "IPv4 number parser").
// Values are capped well above 2^32 so overlong inputs cannot overflow.
func parseIPv4Part(p string) (uint64, bool) {
	if p == "" {
		return 0, false
	}
	base := uint64(10)
	switch {
	case len(p) >= 2 && (p[:2] == "0x" || p[:2] == "0X"):
		p, base = p[2:], 16
	case len(p) >= 2 && p[0] == '0':
		p, base = p[1:], 8
	}
	if p == "" {
		return 0, true // "0x" (and a lone "0", handled above as decimal)
	}
	var n uint64
	for i := 0; i < len(p); i++ {
		c := p[i]
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, false
		}
		if d >= base {
			return 0, false
		}
		n = n*base + d
		if n > 1<<40 {
			n = 1 << 40 // already too large for any part; keep scanning for invalid digits
		}
	}
	return n, true
}

// Origin returns the serialized origin of u ("null" for opaque origins).
func Origin(u *url.URL) string {
	if u == nil {
		return "null"
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss", "ftp":
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	case "blob":
		if inner, err := url.Parse(u.Opaque); err == nil && u.Opaque != "" {
			return Origin(inner)
		}
	}
	return "null"
}

// SameOrigin reports whether a and b have the same (tuple) origin.
func SameOrigin(a, b *url.URL) bool {
	oa, ob := Origin(a), Origin(b)
	return oa != "null" && oa == ob
}

// StripFragment returns a copy of u without fragment.
func StripFragment(u *url.URL) *url.URL {
	c := *u
	c.Fragment, c.RawFragment = "", ""
	return &c
}

// IsPotentiallyTrustworthy reports whether u is a secure context URL
// (https, wss, file, localhost/loopback; a blob: URL by the URL it was
// created under, whose origin it has: blob:https://a.example/<uuid> is).
func IsPotentiallyTrustworthy(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss", "file", "about":
		return true
	case "blob":
		inner, err := url.Parse(u.Opaque)
		if u.Opaque == "" || err != nil || strings.EqualFold(inner.Scheme, "blob") {
			return false
		}
		return IsPotentiallyTrustworthy(inner)
	case "http", "ws":
		h := strings.ToLower(u.Hostname())
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}
