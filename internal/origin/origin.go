// Package origin implements the HTML origin model: an origin is either a
// tuple (scheme, host, port) or an opaque origin with a unique identity.
// Serialization ("https://example.com", "null") is a separate operation:
// two distinct opaque origins both serialize to "null" but are never the
// same origin, and an opaque origin is same-origin only with itself (and
// with documents that inherited it).
//
// Origins are small comparable values. The zero Origin is "no origin": it
// is opaque and same-origin with nothing, so code that forgets to assign
// an origin fails closed.
package origin

import (
	"net"
	"net/url"
	"strings"
	"sync/atomic"

	"browser/internal/whatwgurl"
)

// Origin is a tuple origin or an opaque origin.
type Origin struct {
	scheme string // lower-case; "" for opaque origins
	host   string // lower-case host name or IP literal (no brackets)
	port   string // "" for the scheme's default port
	id     uint64 // opaque identity (non-zero for opaque origins)
	file   bool   // opaque origin of a file: document
}

var opaqueIDs atomic.Uint64

// NewOpaque returns a fresh opaque origin, distinct from every other
// origin ever created in this process.
func NewOpaque() Origin { return Origin{id: opaqueIDs.Add(1)} }

// NewOpaqueFile returns a fresh opaque origin for a file: document. It
// behaves exactly like NewOpaque's (same-origin only with itself and
// documents that inherit it); IsFile lets storage keep Chrome's
// file: localStorage behaviour.
func NewOpaqueFile() Origin { return Origin{id: opaqueIDs.Add(1), file: true} }

// IsFile reports whether o is the opaque origin of a file: document.
func (o Origin) IsFile() bool { return o.file }

// Tuple returns the tuple origin (scheme, host, port). The port is
// dropped when it is the scheme's default port. file: has no tuple
// origin: Tuple("file", ...) returns a fresh NewOpaqueFile origin, as
// FromURL does for file: URLs.
func Tuple(scheme, host, port string) Origin {
	scheme = strings.ToLower(scheme)
	if scheme == "file" {
		return NewOpaqueFile()
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if port == defaultPort(scheme) {
		port = ""
	}
	return Origin{scheme: scheme, host: host, port: port}
}

func defaultPort(scheme string) string {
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

// HasTupleOrigin reports whether URLs of scheme get a tuple origin from
// their own URL (as opposed to an opaque origin or, for blob:, the origin
// of an inner URL).
func HasTupleOrigin(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https", "ws", "wss", "ftp":
		return true
	}
	return false
}

// FromURL returns the origin of a URL. http(s), ws(s) and ftp URLs have
// tuple origins; blob: URLs have the origin of their inner URL when it is
// a tuple origin. file: URLs get a fresh opaque origin (NewOpaqueFile),
// as in Chrome: every file: document is cross-origin with every other
// document, other file: documents included. Every other URL (data:,
// about:, javascript:, unknown schemes, nil) gets a fresh opaque origin,
// so two calls for the same data: URL return different origins.
func FromURL(u *url.URL) Origin {
	if u == nil {
		return NewOpaque()
	}
	switch s := strings.ToLower(u.Scheme); s {
	case "http", "https", "ws", "wss", "ftp":
		if u.Host == "" {
			return NewOpaque()
		}
		h, p := splitHostPort(u.Host)
		return Tuple(s, h, p)
	case "file":
		return NewOpaqueFile()
	case "blob":
		// The inner URL is parsed by the URL parser, once (no recursion:
		// only http(s) inner URLs give a tuple origin).
		if inner := whatwgurl.BlobInner(u); inner != nil {
			return FromURL(inner.NetURL())
		}
	}
	return NewOpaque()
}

// SameOriginURL reports whether u's origin is same-origin with o without
// allocating an opaque origin for u (a URL with an opaque origin is never
// same-origin with an existing origin).
func SameOriginURL(o Origin, u *url.URL) bool {
	if u == nil || o.IsOpaque() {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss", "ftp", "blob":
		return o.SameOrigin(FromURL(u))
	}
	return false
}

func splitHostPort(hostport string) (host, port string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	return hostport, ""
}

// IsZero reports whether o is the zero Origin (no origin assigned).
func (o Origin) IsZero() bool { return o == Origin{} }

// IsOpaque reports whether o is an opaque origin (the zero Origin counts
// as opaque).
func (o Origin) IsOpaque() bool { return o.id != 0 || o.scheme == "" }

// Scheme, Host and Port return the tuple components ("" for opaque
// origins; Port is "" for the default port).
func (o Origin) Scheme() string { return o.scheme }
func (o Origin) Host() string   { return o.host }
func (o Origin) Port() string   { return o.port }

// SameOrigin implements "same origin": tuple origins compare their
// components, opaque origins their identity. The zero Origin is not
// same-origin with anything, itself included.
func (o Origin) SameOrigin(p Origin) bool {
	if o.id != 0 || p.id != 0 {
		return o.id == p.id
	}
	if o.scheme == "" || p.scheme == "" {
		return false
	}
	return o.scheme == p.scheme && o.host == p.host && o.port == p.port
}

// SameOriginDomain implements "same origin-domain". document.domain is not
// supported (setting it throws), so no origin has a domain and this is
// the same as SameOrigin.
func (o Origin) SameOriginDomain(p Origin) bool { return o.SameOrigin(p) }

// Serialize returns the ASCII serialization of o: "null" for opaque
// origins, scheme://host[:port] otherwise.
func (o Origin) Serialize() string {
	if o.IsOpaque() {
		return "null"
	}
	h := o.host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	s := o.scheme + "://" + h
	if o.port != "" {
		s += ":" + o.port
	}
	return s
}

// String is Serialize.
func (o Origin) String() string { return o.Serialize() }

// Key returns a string that identifies o for maps and equality checks:
// equal keys mean same origin. Opaque origins have unique keys; the zero
// Origin has the empty key (never equal to a real origin's key, but
// callers must not treat two empty keys as the same origin).
func (o Origin) Key() string {
	if o.id != 0 {
		return "opaque:" + itoa(o.id)
	}
	if o.scheme == "" {
		return ""
	}
	return o.Serialize()
}

func itoa(n uint64) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	return string(b[i:])
}
