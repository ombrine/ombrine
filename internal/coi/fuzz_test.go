package coi

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/internal/origin"
)

// The parsers and the CORP check never panic and do bounded work on any
// header value.

func FuzzParsePolicies(f *testing.F) {
	for _, s := range []string{"require-corp", "credentialless", `same-origin; report-to="x"`, "same-origin;", "\"a\"",
		":YQ==:", "?1", "-1.25", "a;b=?0;c=:YQ==:;d=1.5", "same-origin, same-origin", "\x00", strings.Repeat(";a", 100)} {
		f.Add(s, "")
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		start := time.Now()
		fields := []string{a}
		if b != "" {
			fields = append(fields, b)
		}
		ev, _ := ParseEmbedderPolicyValue(fields)
		ov, _ := ParseOpenerPolicyValue(fields)
		rp := ParseResourcePolicy(fields)
		if ev > EmbedderCredentialless || ov > OpenerNoopenerAllowPopups || ov == OpenerSameOriginPlusCOEP || rp > CORPCrossOrigin {
			t.Fatalf("out of range: %v %v %v", ev, ov, rp)
		}
		h := http.Header{HeaderCOEP: fields, HeaderCOOP: fields, HeaderCORP: fields, HeaderCOOPReportOnly: {a}, HeaderCOEPReportOnly: {b}}
		coep := ParseEmbedderPolicy(h)
		coop := ParseOpenerPolicy(h, coep)
		_ = IsolatedTopLevel(coop, coep, true)
		u, err := url.Parse(b)
		if err != nil {
			u, _ = url.Parse("https://x.test/")
		}
		if u == nil {
			return
		}
		for _, o := range []origin.Origin{origin.FromURL(u), origin.NewOpaque(), {}} {
			for _, nav := range []bool{false, true} {
				v := CheckCORP(CORPCheck{Origin: o, Embedder: coep, URL: u, Header: h, CredentialsIncluded: !nav, ForNavigation: nav})
				_ = CORPBlockMessage(v, u)
			}
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("slow: %v", d)
		}
	})
}
