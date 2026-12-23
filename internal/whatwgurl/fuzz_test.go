package whatwgurl

import (
	"strings"
	"testing"
)

// FuzzParse: parsing never panics, and parse -> serialize -> parse is
// idempotent, also after every setter.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"http://a/b?c#d", "file:///C:/x", "http://[::1.2.3.4]:80/", "sc:/.//p", "web+demo:/path/..//not-a-host/",
		"https://xn--a.ß/", "http://0x7f.1/", "blob:https://a/b", "non-special:opaque  ?hi", "file://localhost/C|/x",
		"https://user:pa:ss@h/%zz", "sc://ñ/x?y#z", "http://faß.ExAmPlE/", "\\\\server\\share",
	} {
		f.Add(s, "http://example.org/foo/bar", "x")
	}
	f.Fuzz(func(t *testing.T, in, base, val string) {
		var b *URL
		if base != "" {
			b, _ = Parse(base, nil)
		}
		u, ok := Parse(in, b)
		if !ok {
			return
		}
		check := func(what string, u *URL) {
			s := u.String()
			v, ok := Parse(s, nil)
			if !ok {
				t.Fatalf("%s: %q does not reparse (input %q)", what, s, in)
			}
			if v.String() != s {
				t.Fatalf("%s: %q reparses as %q (input %q)", what, s, v.String(), in)
			}
			if v.Host != u.Host || v.Port != u.Port || v.Scheme != u.Scheme {
				t.Fatalf("%s: %q host/port/scheme changed on reparse", what, s)
			}
			_ = u.Origin()
		}
		check("parse", u)
		setters := []struct {
			name string
			f    func(*URL, string)
		}{
			{"protocol", (*URL).SetProtocol}, {"username", (*URL).SetUsername}, {"password", (*URL).SetPassword},
			{"host", (*URL).SetHost}, {"hostname", (*URL).SetHostname}, {"port", (*URL).SetPort},
			{"pathname", (*URL).SetPathname}, {"search", func(u *URL, v string) { u.SetSearch(v, nil) }}, {"hash", (*URL).SetHash},
		}
		for _, st := range setters {
			c := u.Clone()
			st.f(c, val)
			check("set "+st.name, c)
		}
		if strings.Contains(in, "\x00") {
			_ = ParseForm(in)
		}
		_ = SerializeForm(ParseForm(in))
	})
}

// FuzzDomain: the host parser's output is a valid host that parses to
// itself.
func FuzzHost(f *testing.F) {
	f.Add("example.com", false)
	f.Add("[::1]", false)
	f.Add("0x7f.1", false)
	f.Add("faß.de", false)
	f.Add("a%2eb", true)
	f.Fuzz(func(t *testing.T, in string, opaque bool) {
		h, ok := ParseHost(in, opaque)
		if !ok {
			return
		}
		h2, ok := ParseHost(h, opaque)
		if !ok || h2 != h {
			t.Fatalf("ParseHost(%q) = %q, which parses as %q %v", in, h, h2, ok)
		}
	})
}
