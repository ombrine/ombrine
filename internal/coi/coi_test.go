package coi

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"browser/internal/origin"
)

func TestParseEmbedderPolicyValue(t *testing.T) {
	cases := []struct {
		fields   []string
		want     EmbedderPolicyValue
		endpoint string
	}{
		{nil, EmbedderUnsafeNone, ""},
		{[]string{"require-corp"}, EmbedderRequireCORP, ""},
		{[]string{" require-corp\t"}, EmbedderRequireCORP, ""},
		{[]string{"credentialless"}, EmbedderCredentialless, ""},
		{[]string{"unsafe-none"}, EmbedderUnsafeNone, ""},
		{[]string{`require-corp; report-to="ep"`}, EmbedderRequireCORP, "ep"},
		{[]string{`require-corp;report-to="a";report-to="b"`}, EmbedderRequireCORP, "b"},
		{[]string{`require-corp;report-to=ep`}, EmbedderRequireCORP, ""}, // a token, not a string
		{[]string{`require-corp;foo=1;bar`}, EmbedderRequireCORP, ""},
		{[]string{"require-corp", "require-corp"}, EmbedderUnsafeNone, ""}, // two fields: not an item
		{[]string{"require-corp, require-corp"}, EmbedderUnsafeNone, ""},
		{[]string{"Require-corp"}, EmbedderUnsafeNone, ""},
		{[]string{`"require-corp"`}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp;"}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp ;a=b"}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp; a=b;"}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp;\ta=b"}, EmbedderUnsafeNone, ""},
		{[]string{"\vrequire-corp"}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp\u00e9"}, EmbedderUnsafeNone, ""},
		{[]string{""}, EmbedderUnsafeNone, ""},
		{[]string{"require-corp" + strings.Repeat(" ", MaxHeaderBytes)}, EmbedderUnsafeNone, ""},
	}
	for _, c := range cases {
		v, ep := ParseEmbedderPolicyValue(c.fields)
		if v != c.want || ep != c.endpoint {
			t.Errorf("ParseEmbedderPolicyValue(%q) = %v %q, want %v %q", c.fields, v, ep, c.want, c.endpoint)
		}
	}
}

func TestParseOpenerPolicy(t *testing.T) {
	h := http.Header{}
	h.Set(HeaderCOOP, `same-origin; report-to="coop"`)
	p := ParseOpenerPolicy(h, EmbedderPolicy{})
	if p.Value != OpenerSameOrigin || p.ReportingEndpoint != "coop" {
		t.Fatalf("got %+v", p)
	}
	p = ParseOpenerPolicy(h, EmbedderPolicy{Value: EmbedderCredentialless})
	if p.Value != OpenerSameOriginPlusCOEP {
		t.Fatalf("plus COEP: got %v", p.Value)
	}
	h.Set(HeaderCOOP, "same-origin-allow-popups")
	if p = ParseOpenerPolicy(h, EmbedderPolicy{Value: EmbedderRequireCORP}); p.Value != OpenerSameOriginAllowPopups {
		t.Fatalf("got %v", p.Value)
	}
	h.Set(HeaderCOOP, "noopener-allow-popups")
	if p = ParseOpenerPolicy(h, EmbedderPolicy{}); p.Value != OpenerNoopenerAllowPopups {
		t.Fatalf("got %v", p.Value)
	}
	h.Del(HeaderCOOP)
	h.Set(HeaderCOOPReportOnly, "same-origin")
	p = ParseOpenerPolicy(h, EmbedderPolicy{ReportOnlyValue: EmbedderRequireCORP})
	if p.Value != OpenerUnsafeNone || p.ReportOnlyValue != OpenerSameOriginPlusCOEP {
		t.Fatalf("report-only: got %+v", p)
	}
	for _, bad := range []string{"same-origin;", "Same-origin", "\"same-origin\"", ":c2FtZS1vcmlnaW4=:", "same-origin ;foo=bar", "same-origin; foo=bar;", "same-origin;\tfoo=bar", "\fsame-origin\f", "same-origin, same-origin", "restrict-properties"} {
		if v, _ := ParseOpenerPolicyValue([]string{bad}); v != OpenerUnsafeNone {
			t.Errorf("%q: got %v", bad, v)
		}
	}
	for _, good := range []string{"same-origin;foo=bar", "same-origin; foo=bar", " same-origin ", "same-origin;foo=?1;baz=\"x\";n=1.5;m=-3;b=:YQ==:"} {
		if v, _ := ParseOpenerPolicyValue([]string{good}); v != OpenerSameOrigin {
			t.Errorf("%q: got %v", good, v)
		}
	}
}

func TestBCGSwitch(t *testing.T) {
	a := origin.FromURL(mustURL("https://a.example/"))
	a2 := origin.FromURL(mustURL("https://a.example/x"))
	b := origin.FromURL(mustURL("https://b.example/"))
	cases := []struct {
		init       bool
		act        OpenerPolicyValue
		ao         origin.Origin
		resp       OpenerPolicyValue
		ro         origin.Origin
		wantSwitch bool
		name       string
	}{
		{false, OpenerUnsafeNone, a, OpenerUnsafeNone, b, false, "unsafe-none both"},
		{false, OpenerSameOrigin, a, OpenerSameOrigin, a2, false, "same-origin same origin"},
		{false, OpenerSameOrigin, a, OpenerSameOrigin, b, true, "same-origin cross origin"},
		{false, OpenerSameOrigin, a, OpenerSameOriginPlusCOEP, a2, true, "plus COEP differs"},
		{false, OpenerSameOriginPlusCOEP, a, OpenerSameOriginPlusCOEP, a2, false, "plus COEP both"},
		{false, OpenerUnsafeNone, a, OpenerSameOrigin, a, true, "to same-origin"},
		{true, OpenerSameOriginAllowPopups, a, OpenerUnsafeNone, b, false, "initial blank SOAP"},
		{false, OpenerSameOriginAllowPopups, a, OpenerUnsafeNone, b, true, "SOAP not initial"},
		{false, OpenerNoopenerAllowPopups, a, OpenerNoopenerAllowPopups, a2, true, "noopener-allow-popups always"},
		{false, OpenerUnsafeNone, a, OpenerNoopenerAllowPopups, a, true, "to noopener-allow-popups"},
	}
	for _, c := range cases {
		if got := RequiresBCGSwitch(c.init, c.act, c.ao, c.resp, c.ro); got != c.wantSwitch {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	if PopupInitialPolicy(OpenerNoopenerAllowPopups, true) != OpenerUnsafeNone || PopupInitialPolicy(OpenerSameOrigin, false) != OpenerUnsafeNone ||
		PopupInitialPolicy(OpenerSameOriginPlusCOEP, true) != OpenerSameOriginPlusCOEP {
		t.Error("PopupInitialPolicy")
	}
	if !IsolatedTopLevel(OpenerPolicy{Value: OpenerSameOriginPlusCOEP}, EmbedderPolicy{Value: EmbedderCredentialless}, true) ||
		IsolatedTopLevel(OpenerPolicy{Value: OpenerSameOriginPlusCOEP}, EmbedderPolicy{Value: EmbedderRequireCORP}, false) ||
		IsolatedTopLevel(OpenerPolicy{Value: OpenerSameOrigin}, EmbedderPolicy{Value: EmbedderRequireCORP}, true) {
		t.Error("IsolatedTopLevel")
	}
}

func TestParseResourcePolicy(t *testing.T) {
	cases := map[string]ResourcePolicy{
		"same-origin": CORPSameOrigin, " same-site ": CORPSameSite, "cross-origin": CORPCrossOrigin,
		"Same-Origin": CORPNone, "same-origin;x": CORPNone, "": CORPNone, `"same-origin"`: CORPNone,
	}
	for in, want := range cases {
		if got := ParseResourcePolicy([]string{in}); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	if got := ParseResourcePolicy([]string{"same-site", "same-origin"}); got != CORPNone {
		t.Errorf("two fields: %v", got)
	}
	if got := ParseResourcePolicy(nil); got != CORPNone {
		t.Errorf("nil: %v", got)
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func TestCheckCORP(t *testing.T) {
	doc := origin.FromURL(mustURL("https://www.example.com/"))
	hdr := func(v string) http.Header {
		h := http.Header{}
		if v != "" {
			h.Set(HeaderCORP, v)
		}
		return h
	}
	none := EmbedderPolicy{}
	rc := EmbedderPolicy{Value: EmbedderRequireCORP}
	cl := EmbedderPolicy{Value: EmbedderCredentialless}
	cases := []struct {
		name    string
		coep    EmbedderPolicy
		u       string
		corp    string
		creds   bool
		nav     bool
		allowed bool
		byCOEP  bool
	}{
		{"same-origin resource, no policy", none, "https://www.example.com/a.png", "same-origin", true, false, true, false},
		{"cross-origin, CORP same-origin", none, "https://cdn.other.com/a.png", "same-origin", true, false, false, false},
		{"same-site, CORP same-origin", none, "https://img.example.com/a.png", "same-origin", true, false, false, false},
		{"same-site, CORP same-site", none, "https://img.example.com/a.png", "same-site", true, false, true, false},
		{"cross-site, CORP same-site", none, "https://other.com/a.png", "same-site", true, false, false, false},
		{"https doc, http same-site resource", none, "http://img.example.com/a.png", "same-site", true, false, true, false},
		{"cross-origin, CORP cross-origin", rc, "https://cdn.other.com/a.png", "cross-origin", true, false, true, false},
		{"require-corp, no CORP", rc, "https://cdn.other.com/a.png", "", true, false, false, true},
		{"require-corp, invalid CORP", rc, "https://cdn.other.com/a.png", "same-origin, cross-origin", true, false, false, true},
		{"require-corp, same origin no CORP", rc, "https://www.example.com/a.png", "", true, false, true, false},
		{"credentialless, no creds, no CORP", cl, "https://cdn.other.com/a.png", "", false, false, true, false},
		{"credentialless, creds, no CORP", cl, "https://cdn.other.com/a.png", "", true, false, false, true},
		{"credentialless, no creds, CORP same-origin", cl, "https://cdn.other.com/a.png", "same-origin", false, false, false, false},
		{"nav, unsafe-none, CORP same-origin", none, "https://cdn.other.com/", "same-origin", true, true, true, false},
		{"nav, require-corp, no CORP", rc, "https://cdn.other.com/", "", true, true, false, true},
		{"nav, credentialless, no CORP", cl, "https://cdn.other.com/", "", false, true, false, true},
		{"nav, require-corp, CORP cross-origin", rc, "https://cdn.other.com/", "cross-origin", true, true, true, false},
		{"data: URL", rc, "data:image/png,x", "", true, false, true, false},
		{"blob: URL", rc, "blob:https://cdn.other.com/uuid", "", true, false, true, false},
	}
	for _, c := range cases {
		v := CheckCORP(CORPCheck{Origin: doc, Embedder: c.coep, URL: mustURL(c.u), Header: hdr(c.corp), CredentialsIncluded: c.creds, ForNavigation: c.nav})
		if v.Allowed != c.allowed || v.ByEmbedder != c.byCOEP {
			t.Errorf("%s: got %+v", c.name, v)
		}
	}
	// opaque request origin: same-origin never matches
	v := CheckCORP(CORPCheck{Origin: origin.NewOpaque(), URL: mustURL("https://www.example.com/a"), Header: hdr("same-site")})
	if v.Allowed {
		t.Error("opaque origin allowed by same-site")
	}
	// report-only
	v = CheckCORP(CORPCheck{Origin: doc, Embedder: EmbedderPolicy{ReportOnlyValue: EmbedderRequireCORP}, URL: mustURL("https://x.test/a"), Header: hdr("")})
	if !v.Allowed || !v.ReportOnly {
		t.Errorf("report-only: %+v", v)
	}
	if m := CORPBlockMessage(Verdict{ByEmbedder: true}, mustURL("https://u:p@x.test/a?q#f")); !strings.Contains(m, "https://x.test/a)") || !strings.Contains(m, "Coep") {
		t.Errorf("message %q", m)
	}
}

func TestSendCredentialless(t *testing.T) {
	doc := origin.FromURL(mustURL("https://a.test/"))
	if SendCredentialless(EmbedderRequireCORP, doc, mustURL("https://b.test/"), false) {
		t.Error("require-corp strips credentials")
	}
	if !SendCredentialless(EmbedderCredentialless, doc, mustURL("https://b.test/"), false) {
		t.Error("credentialless cross-origin keeps credentials")
	}
	if SendCredentialless(EmbedderCredentialless, doc, mustURL("https://a.test/x"), false) {
		t.Error("credentialless same-origin strips credentials")
	}
	if !SendCredentialless(EmbedderCredentialless, doc, mustURL("https://a.test/x"), true) {
		t.Error("redirect-tainted same-origin keeps credentials")
	}
}

func TestSchemelesslySameSite(t *testing.T) {
	o := origin.FromURL(mustURL("https://a.b.example.co.uk/"))
	for u, want := range map[string]bool{
		"http://c.example.co.uk/": true, "https://example.co.uk/": true, "https://other.co.uk/": false,
		"https://127.0.0.1/": false,
	} {
		if got := schemelesslySameSite(o, mustURL(u)); got != want {
			t.Errorf("%s: %v", u, got)
		}
	}
	ip := origin.FromURL(mustURL("http://127.0.0.1:8000/"))
	if !schemelesslySameSite(ip, mustURL("http://127.0.0.1:9000/")) || schemelesslySameSite(ip, mustURL("http://127.0.0.2/")) {
		t.Error("IP hosts")
	}
}
