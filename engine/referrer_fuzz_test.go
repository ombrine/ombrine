package engine

import (
	"strings"
	"testing"

	"browser/netload"
)

// FuzzReferrerPolicyValues checks the parsers of <meta name=referrer>
// content and referrerpolicy attributes: never a panic, and only a
// valid policy token (or "") comes out.
func FuzzReferrerPolicyValues(f *testing.F) {
	for _, s := range []string{"", "never", "always", "default", "origin-when-crossorigin", "no-referrer", " ORIGIN ",
		"origin, unsafe-url", "unsafe-url,", "\x00", "no-referrer\u00a0", strings.Repeat("origin,", 1000)} {
		f.Add(s)
	}
	valid := map[string]bool{"": true, netload.PolicyNoReferrer: true, netload.PolicyNoReferrerWhenDowngrade: true,
		netload.PolicySameOrigin: true, netload.PolicyOrigin: true, netload.PolicyStrictOrigin: true,
		netload.PolicyOriginWhenCrossOrigin: true, netload.PolicyStrictOriginWhenCrossOrigin: true, netload.PolicyUnsafeURL: true}
	f.Fuzz(func(t *testing.T, s string) {
		m := metaReferrerPolicy(s)
		if !valid[m] {
			t.Fatalf("metaReferrerPolicy(%q) = %q", s, m)
		}
		if m != "" && strings.Contains(s, ",") {
			t.Fatalf("metaReferrerPolicy(%q) accepted a list: %q", s, m)
		}
		a := attrRefPolicy(s)
		if !valid[a] || a != "" && !strings.EqualFold(s, a) {
			t.Fatalf("attrRefPolicy(%q) = %q", s, a)
		}
		_ = hasRelToken(s, "noreferrer")
	})
}
