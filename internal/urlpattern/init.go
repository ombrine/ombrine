package urlpattern

import (
	"strconv"
	"strings"

	"browser/internal/whatwgurl"
)

// Init is a URLPatternInit dictionary: a map from member name
// ("protocol", "username", "password", "hostname", "port", "pathname",
// "search", "hash", "baseURL") to value. A missing key is a missing
// member.
type Init map[string]string

func (in Init) has(k string) bool {
	_, ok := in[k]
	return ok
}

func (in Init) hasAny(keys ...string) bool {
	for _, k := range keys {
		if in.has(k) {
			return true
		}
	}
	return false
}

// Clone returns a copy of in.
func (in Init) Clone() Init {
	out := make(Init, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// InitMembers lists the URLPatternInit members in WebIDL dictionary
// (lexicographic) order.
var InitMembers = []string{"baseURL", "hash", "hostname", "password", "pathname", "port", "protocol", "search", "username"}

type initType uint8

const (
	typePattern initType = iota
	typeURL
)

// processBaseURLString is "process a base URL string".
func processBaseURLString(s string, t initType) string {
	if t != typePattern {
		return s
	}
	return escapePatternString(s)
}

func isAbsolutePathname(s string, t initType) bool {
	if s == "" {
		return false
	}
	if s[0] == '/' {
		return true
	}
	if t == typeURL {
		return false
	}
	if len(s) < 2 {
		return false
	}
	return (s[0] == '\\' || s[0] == '{') && s[1] == '/'
}

// processInit implements "process a URLPatternInit". vals holds the
// initial protocol..hash values (nil: null).
func processInit(init Init, t initType, vals *[8]string) (Init, error) {
	result := Init{}
	if vals != nil {
		for i, k := range componentNames {
			result[k] = vals[i]
		}
	}
	var base *whatwgurl.URL
	if b, ok := init["baseURL"]; ok {
		u, ok := whatwgurl.Parse(b, nil)
		if !ok {
			return nil, errorf("invalid baseURL %q", b)
		}
		base = u
		if !init.has("protocol") {
			result["protocol"] = processBaseURLString(u.Scheme, t)
		}
		if t != typePattern && !init.hasAny("protocol", "hostname", "port", "username") {
			result["username"] = processBaseURLString(u.Username, t)
		}
		if t != typePattern && !init.hasAny("protocol", "hostname", "port", "username", "password") {
			result["password"] = processBaseURLString(u.Password, t)
		}
		if !init.hasAny("protocol", "hostname") {
			result["hostname"] = processBaseURLString(u.Hostname(), t)
		}
		if !init.hasAny("protocol", "hostname", "port") {
			result["port"] = u.PortString()
		}
		if !init.hasAny("protocol", "hostname", "port", "pathname") {
			result["pathname"] = processBaseURLString(u.PathString(), t)
		}
		if !init.hasAny("protocol", "hostname", "port", "pathname", "search") {
			q := ""
			if u.HasQuery {
				q = u.Query
			}
			result["search"] = processBaseURLString(q, t)
		}
		if !init.hasAny("protocol", "hostname", "port", "pathname", "search", "hash") {
			f := ""
			if u.HasFragment {
				f = u.Fragment
			}
			result["hash"] = processBaseURLString(f, t)
		}
	}
	if v, ok := init["protocol"]; ok {
		v = strings.TrimSuffix(v, ":")
		if t != typePattern {
			c, err := canonProtocol(v)
			if err != nil {
				return nil, err
			}
			v = c
		}
		result["protocol"] = v
	}
	for _, k := range []string{"username", "password", "hostname"} {
		v, ok := init[k]
		if !ok {
			continue
		}
		if t != typePattern {
			var err error
			switch k {
			case "username":
				v, err = canonUsername(v)
			case "password":
				v, err = canonPassword(v)
			default:
				v, err = canonHostname(v)
			}
			if err != nil {
				return nil, err
			}
		}
		result[k] = v
	}
	proto := result["protocol"]
	if v, ok := init["port"]; ok {
		if t != typePattern {
			c, err := canonPortWith(v, proto, true)
			if err != nil {
				return nil, err
			}
			v = c
		}
		result["port"] = v
	}
	if v, ok := init["pathname"]; ok {
		if base != nil && !base.Opaque && !isAbsolutePathname(v, t) {
			bp := processBaseURLString(base.PathString(), t)
			if i := strings.LastIndexByte(bp, '/'); i >= 0 {
				v = bp[:i+1] + v
			}
		}
		if t != typePattern {
			var err error
			if proto == "" || whatwgurl.IsSpecial(proto) {
				v, err = canonPathname(v)
			} else {
				v, err = canonOpaquePathname(v)
			}
			if err != nil {
				return nil, err
			}
		}
		result["pathname"] = v
	}
	if v, ok := init["search"]; ok {
		v = strings.TrimPrefix(v, "?")
		if t != typePattern {
			v, _ = canonSearch(v)
		}
		result["search"] = v
	}
	if v, ok := init["hash"]; ok {
		v = strings.TrimPrefix(v, "#")
		if t != typePattern {
			v, _ = canonHash(v)
		}
		result["hash"] = v
	}
	return result, nil
}

// isDefaultPort reports whether port is the decimal default port of the
// special scheme protocol.
func isDefaultPort(protocol, port string) bool {
	if !whatwgurl.IsSpecial(protocol) {
		return false
	}
	d := whatwgurl.DefaultPort(protocol)
	return d >= 0 && port == strconv.Itoa(d)
}
