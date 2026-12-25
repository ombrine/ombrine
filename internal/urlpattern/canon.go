package urlpattern

import (
	"strconv"
	"strings"

	"browser/internal/whatwgurl"
)

// Canonicalization encoding callbacks (URL Pattern Standard section 3.1).
// They run the browser's URL parser (internal/whatwgurl) with state
// overrides on a dummy URL record.

// dummyURL is "create a dummy URL": the parse of https://dummy.invalid/.
func dummyURL() *whatwgurl.URL {
	return &whatwgurl.URL{Scheme: "https", Host: "dummy.invalid", HasHost: true, Port: -1, Path: []string{""}}
}

func canonProtocol(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	u, ok := whatwgurl.Parse(v+"://dummy.invalid/", nil)
	if !ok {
		return "", errorf("invalid protocol %q", v)
	}
	return u.Scheme, nil
}

func canonUsername(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	if len(v) > whatwgurl.MaxInput {
		return "", errorf("username too long")
	}
	enc := whatwgurl.PercentEncode(v, &whatwgurl.UserinfoSet)
	if len(enc) > whatwgurl.MaxInput {
		return "", errorf("username too long")
	}
	return enc, nil
}

func canonPassword(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	if len(v) > whatwgurl.MaxInput {
		return "", errorf("password too long")
	}
	enc := whatwgurl.PercentEncode(v, &whatwgurl.UserinfoSet)
	if len(enc) > whatwgurl.MaxInput {
		return "", errorf("password too long")
	}
	return enc, nil
}

func canonHostname(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	u := dummyURL()
	if !whatwgurl.BasicParse(v, u, whatwgurl.StateHostname) {
		return "", errorf("invalid hostname %q", v)
	}
	if !u.HasHost {
		return "", nil
	}
	return u.Host, nil
}

func canonIPv6Hostname(v string) (string, error) {
	var b strings.Builder
	for _, c := range v {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c == '[', c == ']', c == ':':
			b.WriteRune(c)
		case c >= 'A' && c <= 'F':
			b.WriteRune(c + 'a' - 'A')
		default:
			return "", errorf("invalid IPv6 hostname %q", v)
		}
	}
	return b.String(), nil
}

// canonPortWith is "canonicalize a port" with an optional protocol.
func canonPortWith(v, protocol string, hasProtocol bool) (string, error) {
	if v == "" {
		return v, nil
	}
	u := dummyURL()
	u.Scheme = ""
	if hasProtocol {
		u.Scheme = protocol
	}
	if !whatwgurl.BasicParse(v, u, whatwgurl.StatePort) {
		return "", errorf("invalid port %q", v)
	}
	if u.Port < 0 {
		return "", nil
	}
	return strconv.Itoa(u.Port), nil
}

func canonPort(v string) (string, error) { return canonPortWith(v, "", false) }

func canonPathname(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	leading := v[0] == '/'
	mod := v
	if !leading {
		mod = "/-" + v
	}
	u := dummyURL()
	u.Path = nil
	if !whatwgurl.BasicParse(mod, u, whatwgurl.StatePathStart) {
		return "", errorf("invalid pathname")
	}
	r := u.PathString()
	if !leading {
		if len(r) < 2 {
			return "", nil
		}
		r = r[2:]
	}
	return r, nil
}

func canonOpaquePathname(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	u := dummyURL()
	u.Path = nil
	u.Opaque, u.OpaquePath = true, ""
	if !whatwgurl.BasicParse(v, u, whatwgurl.StateOpaquePath) {
		return "", errorf("invalid pathname %q", v)
	}
	return u.PathString(), nil
}

func canonSearch(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	u := dummyURL()
	u.Query, u.HasQuery = "", true
	if !whatwgurl.BasicParse(v, u, whatwgurl.StateQuery) {
		return "", errorf("invalid search")
	}
	return u.Query, nil
}

func canonHash(v string) (string, error) {
	if v == "" {
		return v, nil
	}
	u := dummyURL()
	u.Fragment, u.HasFragment = "", true
	if !whatwgurl.BasicParse(v, u, whatwgurl.StateFragment) {
		return "", errorf("invalid hash")
	}
	return u.Fragment, nil
}
