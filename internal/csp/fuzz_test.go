package csp

import (
	"net/url"
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

// FuzzParse parses arbitrary header and meta values and runs every check
// against them: nothing may panic, and the bounds must hold.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"default-src 'none'; script-src 'self' 'nonce-abc' 'strict-dynamic'",
		"img-src * data: blob:; style-src 'unsafe-inline' https://cdn.test/css/",
		"script-src 'sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=' 'unsafe-hashes'",
		"sandbox allow-scripts allow-forms; upgrade-insecure-requests, connect-src wss://*.b.test:*",
		"frame-ancestors 'self'; report-uri /r; base-uri 'none'; form-action http://a.test:80/p",
		"IMG-src\t'self'\f;;;,,,;",
		"script-src 'nonce-' 'sha384-x' '' * *.:80 [::1] http://",
	} {
		f.Add(s, "https://a.test/p?q", "abc", "alert(1)")
	}
	dirs := []string{ImgSrc, ScriptSrcElem, StyleSrcElem, WorkerSrc, ConnectSrc, FrameSrc, BaseURI, FormAction, ObjectSrc}
	f.Fuzz(func(t *testing.T, hdr, rawURL, nonce, src string) {
		fuzzcheck.Run(t, func() {
			self := Self{Scheme: "https", Host: "a.test"}
			ps := ParseHeader(hdr, Enforce, self)
			if len(ps) > MaxPolicies {
				t.Fatalf("policies %d", len(ps))
			}
			for _, p := range ps {
				if len(p.dirs) > MaxDirectives {
					t.Fatalf("directives %d", len(p.dirs))
				}
				for _, d := range p.dirs {
					if len(d.value) > MaxSources {
						t.Fatalf("sources %d", len(d.value))
					}
				}
			}
			l := NewList(ps...).With(ParseMeta(hdr, self)...).With(ParseHeader(hdr, Report, Self{})...)
			u, err := url.Parse(rawURL)
			if err != nil {
				u, _ = url.Parse("https://b.test/")
			}
			for _, d := range dirs {
				for _, pi := range []bool{false, true} {
					r := l.CheckRequest(Request{Directive: d, URL: u, Nonce: nonce, Integrity: src, ParserInserted: pi, Redirected: pi})
					for i := range r.Violations {
						if !strings.HasPrefix(r.Violations[i].ConsoleMessage(), "") {
							t.Fatal()
						}
					}
				}
			}
			for k := InlineScript; k <= InlineNavigation; k++ {
				r := l.CheckInline(k, nonce, src)
				for i := range r.Violations {
					_ = r.Violations[i].ConsoleMessage()
				}
			}
			_ = l.CheckEval(src)
			_ = l.CheckWasmEval()
			_ = l.SandboxTokens()
			_ = l.UpgradeInsecureRequests()
			_, _ = l.Raw()
		}, hdr, rawURL, nonce, src)
	})
}
