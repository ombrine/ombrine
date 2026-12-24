package netload

import (
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

// FuzzAuthChallenges fuzzes the WWW-Authenticate / Proxy-Authenticate
// parser and the credentials built from what it accepts.
func FuzzAuthChallenges(f *testing.F) {
	for _, s := range []string{
		`Basic realm="Router"`,
		`Digest realm="r", nonce="n", qop="auth,auth-int", algorithm=SHA-256, opaque="o", userhash=true`,
		`Newauth realm="apps", type=1, title="Login to \"apps\"", Basic realm="simple"`,
		`NTLM abc==, Negotiate`,
		`Basic realm="unterminated`,
		"Digest realm=\"\x00\", nonce=1",
		`,,,Basic realm = "a" ,, Digest nonce=x`,
		`Basic realm=, x`,
	} {
		f.Add(s, "user", "pass")
	}
	f.Fuzz(func(t *testing.T, hdr, user, pass string) {
		fuzzcheck.Run(t, func() {
			cs := ParseAuthChallenges(strings.Split(hdr, "\n"))
			if len(cs) > maxAuthChallenges {
				t.Fatalf("%d challenges", len(cs))
			}
			for _, c := range cs {
				if c.Scheme == "" || c.Scheme != strings.ToLower(c.Scheme) || !isToken(c.Scheme) {
					t.Fatalf("scheme %q", c.Scheme)
				}
				if len(c.Params) > maxAuthParams || len(c.Token68) > maxAuthParamValue {
					t.Fatalf("too big: %d params", len(c.Params))
				}
				for k, v := range c.Params {
					if !isToken(k) || k != strings.ToLower(k) || len(v) > maxAuthParamValue {
						t.Fatalf("param %q=%q", k, v)
					}
					for i := 0; i < len(v); i++ {
						if v[i] < 0x20 && v[i] != '\t' || v[i] == 0x7f {
							t.Fatalf("control byte in %q", v)
						}
					}
				}
			}
			c, ok := selectAuthChallenge(cs)
			if !ok {
				return
			}
			u, p := cleanAuthInput(user), cleanAuthInput(pass)
			var h string
			if c.Scheme == "basic" {
				h = basicAuthorization(u, p)
			} else {
				d := digestParamsOf(c)
				h = digestAuthorization(d, u, p, "GET", "/x?y", 1, "cnonce")
				// our own credentials must parse back as one challenge
				// with the server's values
				back := ParseAuthChallenges([]string{h})
				if len(h) < maxAuthHeaderBytes && (len(back) != 1 || back[0].Scheme != "digest" || back[0].Params["nonce"] != d.nonce || back[0].Params["realm"] != d.realm) {
					t.Fatalf("Digest credentials do not round-trip: %q -> %+v", h, back)
				}
			}
			if strings.ContainsAny(h, "\r\n\x00") {
				t.Fatalf("header injection: %q", h)
			}
		})
	})
}
