package whatwgurl

import (
	"net/url"
	"strings"
	"sync/atomic"
)

// NetURL converts the URL record to a *url.URL whose String() is the
// record's serialization, except that the few characters net/url cannot
// keep unescaped in a path or fragment of a special URL (such as '|', a
// '%' that does not start an escape, or '#' in a fragment) are
// percent-encoded, and userinfo is escaped the net/url way. Host is the
// record's serialized host and port, so policy checks and the dialer see
// exactly the host the URL parser produced.
func (rec *URL) NetURL() *url.URL {
	u := &url.URL{Scheme: rec.Scheme}
	if rec.Opaque {
		u.Opaque = rec.OpaquePath
	} else {
		if rec.HasHost {
			u.Host = rec.HostPort()
			if rec.IncludesCredentials() {
				user := string(PercentDecode(rec.Username))
				if rec.Password != "" {
					u.User = url.UserPassword(user, string(PercentDecode(rec.Password)))
				} else {
					u.User = url.User(user)
				}
			}
		} else {
			u.OmitHost = true
		}
		p := rec.PathString()
		if !rec.HasHost && len(rec.Path) > 1 && rec.Path[0] == "" {
			p = "/." + p // "web+x:/.//p": the path must not read as an authority
		}
		raw := netURLEscape(p, false)
		u.Path = pctDecodeString(raw)
		// RawPath whenever net/url's own escaping of Path differs from
		// the serialization: it escapes sub-delims the URL Standard keeps
		// ('(', ')', '!', '*', '\'', '[', ']'), and servers that compare
		// raw paths (signed image CDNs) answer 404 to "%28png%29".
		// EscapedPath and RequestURI then give raw back verbatim.
		if raw != u.Path || u.EscapedPath() != raw {
			u.RawPath = raw
		}
		if !rec.Special() {
			// net/url cannot express every non-special URL (an empty
			// host with an empty path, opaque-host bytes it would
			// escape, userinfo): keep the exact serialization as Opaque,
			// which String() writes verbatim. Host stays set. Special
			// URLs never take this path (net/http reads Opaque).
			head := rec.Serialize(true)
			if rec.HasQuery {
				head = head[:len(head)-len(rec.Query)-1]
			}
			if u.String() != head {
				u.Opaque = head[len(rec.Scheme)+1:]
			}
		}
	}
	if rec.HasQuery {
		u.RawQuery = rec.Query
		u.ForceQuery = rec.Query == ""
	}
	if rec.HasFragment && rec.Fragment != "" {
		raw := netURLEscape(rec.Fragment, true)
		u.Fragment = pctDecodeString(raw)
		if raw != u.Fragment || u.EscapedFragment() != raw {
			u.RawFragment = raw
		}
	}
	return u
}

func pctDecodeString(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	return string(PercentDecode(s))
}

// netURLEscape percent-encodes the bytes of a serialized path or fragment
// that net/url would not keep as they are.
func netURLEscape(s string, frag bool) string {
	bad := func(i int) bool {
		switch c := s[i]; c {
		case '|', '\\', '^', '{', '}', '`', '"', '<', '>', ' ':
			return true
		case '#':
			return frag
		case '%':
			return !(i+2 < len(s) && hexVal(s[i+1]) >= 0 && hexVal(s[i+2]) >= 0)
		default:
			return c < 0x20 || c >= 0x7f
		}
	}
	i := 0
	for i < len(s) && !bad(i) {
		i++
	}
	if i == len(s) {
		return s
	}
	const hexd = "0123456789ABCDEF"
	b := make([]byte, 0, len(s)+8)
	b = append(b, s[:i]...)
	for ; i < len(s); i++ {
		if bad(i) {
			b = append(b, '%', hexd[s[i]>>4], hexd[s[i]&15])
		} else {
			b = append(b, s[i])
		}
	}
	return string(b)
}

// ParseNetURL parses ref against base (nil: none) and returns the result
// as a *url.URL (NetURL); for packages that keep *url.URL values but must
// parse exactly like the rest of the browser (the document base URL).
func ParseNetURL(base *url.URL, ref string) (*url.URL, bool) {
	r, ok := ParseRef(base, ref)
	if !ok {
		return nil, false
	}
	return r.NetURL(), true
}

// ParseRef parses ref against base (nil: none) and returns the record.
func ParseRef(base *url.URL, ref string) (*URL, bool) {
	return Parse(ref, recordOf(base))
}

// recordOf returns the record of a *url.URL (its serialization parsed
// again; nil for nil or a URL that does not parse). The last result is
// cached: documents resolve many references against one base. Records
// from it are shared and must not be modified (Parse copies what it
// takes from a base).
func recordOf(u *url.URL) *URL {
	if u == nil {
		return nil
	}
	s := u.String()
	if e := recCache.Load(); e != nil && e.key == s {
		return e.rec
	}
	rec, ok := Parse(s, nil)
	if !ok {
		return nil
	}
	recCache.Store(&recCacheEntry{key: s, rec: rec})
	return rec
}

var recCache atomic.Pointer[recCacheEntry]

type recCacheEntry struct {
	key string
	rec *URL
}

// BlobInner returns the URL a blob: URL takes its origin from: the URL's
// path parsed as a URL, when that is an http or https URL (URL Standard
// "origin" for blob:). Anything else, a nested blob: URL included, gives
// nil (an opaque origin). It does not recurse: the inner URL is parsed
// once. Policy code (origins, secure contexts, sites, address spaces)
// must use it instead of parsing u.Opaque with net/url.
func BlobInner(u *url.URL) *URL {
	if u == nil || !strings.EqualFold(u.Scheme, "blob") {
		return nil
	}
	rec, ok := Parse(u.String(), nil)
	if !ok || rec.Scheme != "blob" {
		return nil
	}
	return rec.BlobInner()
}

// BlobInner is BlobInner for a URL record.
func (rec *URL) BlobInner() *URL {
	if rec.Scheme != "blob" {
		return nil
	}
	inner, ok := Parse(rec.PathString(), nil)
	if !ok || (inner.Scheme != "http" && inner.Scheme != "https") || inner.Host == "" {
		return nil
	}
	return inner
}
