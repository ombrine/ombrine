package netload

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"browser/internal/whatwgurl"
)

// maxURLLen bounds URL strings we parse (data: URLs have their own cap).
const maxURLLen = 2 << 20

var (
	ErrInvalidURL = errors.New("netload: invalid URL")
)

var specialSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "ftp": true, "file": true}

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

// ParseURL parses an absolute URL (WHATWG URL Standard).
func ParseURL(s string) (*url.URL, error) {
	return Resolve(nil, s)
}

// Resolve parses ref relative to base (nil for none) with the WHATWG URL
// parser (internal/whatwgurl, shared with the URL API) and converts the
// record to a *url.URL. data: URLs keep their own parser and larger size
// cap (data.go).
func Resolve(base *url.URL, ref string) (*url.URL, error) {
	return resolveWith(base, ref, nil)
}

func resolveWith(base *url.URL, ref string, qe whatwgurl.QueryEncoder) (*url.URL, error) {
	if len(ref) > maxDataURLLen {
		return nil, ErrInvalidURL
	}
	ref = preprocessURL(ref)
	if scheme, _ := urlScheme(ref); scheme == "data" {
		return parseDataURLString(ref) // larger size cap (data.go)
	}
	rec, err := resolveRecord(base, ref, qe)
	if err != nil {
		return nil, err
	}
	return URLFromRecord(rec), nil
}

// ResolveRecord parses ref against base with the WHATWG URL parser and
// returns the URL record, encoding the query with the document encoding
// enc ("" or UTF-8: UTF-8). The URL API, Location and hyperlink bindings
// read components from the record; Resolve and ResolveEncoding convert
// the same record for loading.
func ResolveRecord(base *url.URL, ref, enc string) (*whatwgurl.URL, error) {
	return resolveRecord(base, ref, QueryEncoder(enc))
}

func resolveRecord(base *url.URL, ref string, qe whatwgurl.QueryEncoder) (*whatwgurl.URL, error) {
	if len(ref) > maxURLLen {
		return nil, ErrInvalidURL
	}
	var b *whatwgurl.URL
	if base != nil {
		b = RecordFromURL(base)
	}
	rec, ok := whatwgurl.ParseEncoded(ref, b, qe)
	if !ok {
		return nil, ErrInvalidURL
	}
	return rec, nil
}

// QueryEncoder returns the URL parser's query encoder for the document
// encoding enc (nil for UTF-8).
func QueryEncoder(enc string) whatwgurl.QueryEncoder {
	enc = OutputEncoding(enc)
	if enc == "UTF-8" {
		return nil
	}
	return func(buf string, special bool) string {
		set := &whatwgurl.QuerySet
		if special {
			set = &whatwgurl.SpecialQuerySet
		}
		return PercentEncodeAfterEncoding(enc, buf, func(c byte) bool { return set.Has(rune(c)) }, false)
	}
}

// baseCache remembers the record of the last base URL: documents resolve
// many references against one base.
var baseCache atomic.Pointer[baseCacheEntry]

type baseCacheEntry struct {
	key string
	rec *whatwgurl.URL // never modified (the parser copies what it takes)
}

// RecordFromURL returns the URL record of u (its serialization parsed
// again; nil if that fails, e.g. for a hand-built URL). The record may be
// shared: Clone it before modifying it.
func RecordFromURL(u *url.URL) *whatwgurl.URL {
	if u == nil {
		return nil
	}
	s := u.String()
	if e := baseCache.Load(); e != nil && e.key == s {
		return e.rec
	}
	rec, ok := whatwgurl.Parse(s, nil)
	if !ok {
		return nil
	}
	baseCache.Store(&baseCacheEntry{key: s, rec: rec})
	return rec
}

// URLFromRecord converts a URL record to a *url.URL (whatwgurl.URL.NetURL).
func URLFromRecord(rec *whatwgurl.URL) *url.URL { return rec.NetURL() }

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
	parts := strings.SplitN(h, ".", 6)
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
	switch s := strings.ToLower(u.Scheme); s {
	case "http", "https", "ws", "wss", "ftp":
		h, p := u.Hostname(), u.Port()
		if h == "" {
			return "null"
		}
		if strings.Contains(h, ":") {
			h = "[" + h + "]"
		}
		if p != "" && p != defaultPortOf(s) {
			h += ":" + p
		}
		return s + "://" + strings.ToLower(h)
	case "blob":
		if inner := whatwgurl.BlobInner(u); inner != nil {
			return inner.Origin()
		}
	}
	return "null"
}

func defaultPortOf(scheme string) string {
	if p := whatwgurl.DefaultPort(scheme); p >= 0 {
		return strconv.Itoa(p)
	}
	return ""
}

// netHostOK reports whether host (u.Host: hostname and port) contains only
// bytes an HTTP Host header may carry (net/http's rule). The URL parser
// accepts a few more in domains ('{', '}', '`', '"'); such URLs are not
// loaded: the request would fail after DNS and dialing, and net/url
// cannot express their host in a serialization.
func netHostOK(host string) bool {
	if host == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("-._~!$&'()*+,;=:[]%", c) >= 0:
		default:
			return false
		}
	}
	// Reject empty DNS labels (e.g. "github.com..", ".example.com"): they are
	// invalid DNS names and must not bypass HSTS via downstream dot-stripping.
	if strings.HasPrefix(host, "[") {
		return true
	}
	h := host
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return h != "" && !strings.HasPrefix(h, ".") && !strings.Contains(h, "..")
}

// httpRequest builds the net/http request for u without serializing and
// re-parsing it (net/url would not give back the same URL for every URL
// the URL parser produces).
func httpRequest(ctx context.Context, method string, u *url.URL) (*http.Request, error) {
	if !netHostOK(u.Host) {
		return nil, ErrInvalidURL
	}
	req, err := http.NewRequestWithContext(ctx, method, "", nil)
	if err != nil {
		return nil, err
	}
	c := *u
	if c.User != nil {
		uc := *c.User
		c.User = &uc
	}
	req.URL = &c
	req.Host = c.Host
	return req, nil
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

// IsPotentiallyTrustworthy reports whether u is a potentially
// trustworthy URL (Secure Contexts): https, wss, file, localhost and
// loopback http/ws, about:blank and about:srcdoc, and a blob: URL whose
// inner http(s) URL is trustworthy (blob:https://a.example/<uuid>). An
// about:blank or about:srcdoc document is a secure context only if its
// ancestors are too: callers with a frame tree check that (webapi
// Window.secureContext); other about: URLs are not trustworthy.
func IsPotentiallyTrustworthy(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss", "file":
		return true
	case "about":
		p := u.Opaque
		if p == "" {
			p = u.Path
		}
		return u.Host == "" && u.User == nil && (p == "blank" || p == "srcdoc")
	case "blob":
		inner := whatwgurl.BlobInner(u)
		return inner != nil && IsPotentiallyTrustworthy(inner.NetURL())
	case "http", "ws":
		h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") // "localhost." too
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}
