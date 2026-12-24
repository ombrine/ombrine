package csp

import (
	"strings"
	"testing"

	"browser/internal/fuzzcheck"
)

func ttList(t *testing.T, enforce, report string) *List {
	t.Helper()
	self := Self{Scheme: "https", Host: "a.test"}
	var ps []*Policy
	if enforce != "" {
		ps = append(ps, ParseHeader(enforce, Enforce, self)...)
	}
	if report != "" {
		ps = append(ps, ParseHeader(report, Report, self)...)
	}
	return NewList(ps...)
}

func TestTrustedTypePolicyNames(t *testing.T) {
	for _, tc := range []struct {
		policy string
		name   string
		dup    bool
		ok     bool
	}{
		{"trusted-types a b", "a", false, true},
		{"trusted-types a b", "c", false, false},
		{"trusted-types a b", "a", true, false},                              // duplicate without 'allow-duplicates'
		{"trusted-types a 'allow-duplicates'", "a", true, true},              // allowed duplicate
		{"trusted-types a 'ALLOW-DUPLICATES'", "a", true, true},              // keywords: case-insensitive
		{"trusted-types default 'allow-duplicates'", "default", true, false}, // never a second default
		{"trusted-types *", "anything", false, true},
		{"trusted-types *", "x", true, false},
		{"trusted-types", "a", false, false},                // empty list = 'none'
		{"trusted-types 'none'", "a", false, false},         // 'none'
		{"trusted-types 'none' 'none' a", "a", false, true}, // 'none' ignored next to names
		{"trusted-types 'none' 'none' a", "default", false, false},
		{"trusted-types *X", "policy", false, false},         // not a wildcard, not a name
		{"trusted-types bad$name", "bad$name", false, false}, // invalid names are ignored
		{"trusted-types A", "a", false, false},               // names are case-sensitive
		{"trusted-types a-b#c=d_e/f@g.h%i", "a-b#c=d_e/f@g.h%i", false, true},
		{"script-src 'self'", "x", true, true}, // no trusted-types directive
	} {
		res := ttList(t, tc.policy, "").CheckTrustedTypePolicy(tc.name, tc.dup)
		if res.Allowed != tc.ok {
			t.Errorf("%q name %q dup %v: allowed %v, want %v", tc.policy, tc.name, tc.dup, res.Allowed, tc.ok)
		}
		if !tc.ok {
			if len(res.Violations) != 1 {
				t.Fatalf("%q: %d violations", tc.policy, len(res.Violations))
			}
			v := res.Violations[0]
			if v.BlockedURI != BlockedTTPolicy || v.EffectiveDirective != TrustedTypes || v.Sample != firstUTF16(tc.name, 40) || v.Kind != KindTTPolicy {
				t.Errorf("%q: violation %+v", tc.policy, v)
			}
		}
	}
}

func TestTrustedTypePolicyMessages(t *testing.T) {
	res := ttList(t, "trusted-types foo bar", "").CheckTrustedTypePolicy("baz", false)
	want := `Creating a TrustedTypePolicy named 'baz' violates the following Content Security policy directive: "trusted-types foo bar". The action has been blocked.`
	if got := res.Violations[0].ConsoleMessage(); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
	res = ttList(t, "trusted-types 'allow-duplicates' default a", "").CheckTrustedTypePolicy("default", true)
	if !res.DuplicateRefused() {
		t.Error("duplicate default not refused as a duplicate")
	}
	want = `Creating a TrustedTypePolicy named 'default' violates the following Content Security Policy directive because a TrustedTypePolicy with that name already exists and the directive does not contain'allow-duplicates': "trusted-types 'allow-duplicates' default a". The action has been blocked.`
	if got := res.Violations[0].ConsoleMessage(); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
	res = ttList(t, "", "trusted-types p").CheckTrustedTypePolicy("nope", false)
	if !res.Allowed || len(res.Violations) != 1 || !res.Violations[0].ReportOnly {
		t.Fatalf("report-only: %+v", res)
	}
	want = `Creating a TrustedTypePolicy named 'nope' violates the following Content Security policy directive: "trusted-types p". The policy is report-only, so the violation has been logged but no further action has been taken.`
	if got := res.Violations[0].ConsoleMessage(); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
}

func TestTrustedTypeSink(t *testing.T) {
	l := ttList(t, "require-trusted-types-for 'script'; script-src 'self'", "")
	if !l.RequiresTrustedTypes() || !l.EnforcesTrustedTypes() {
		t.Fatal("require-trusted-types-for 'script' not seen")
	}
	long := strings.Repeat(";", 100)
	res := l.CheckTrustedTypeSink(TTMessageHTML, "Element innerHTML", long)
	if res.Allowed || len(res.Violations) != 1 {
		t.Fatalf("result %+v", res)
	}
	v := res.Violations[0]
	if v.Sample != "Element innerHTML|"+long[:40] || v.BlockedURI != BlockedTTSink || v.EffectiveDirective != RequireTT {
		t.Errorf("violation %+v", v)
	}
	if got, want := v.ConsoleMessage(), "This document requires 'TrustedHTML' assignment. The action has been blocked."; got != want {
		t.Errorf("message %q", got)
	}
	// samples count UTF-16 code units, as JS strings do
	astral := strings.Repeat("\U0001D408", 20) + "I"
	if got := l.CheckTrustedTypeSink(TTMessageHTML, "Element innerHTML", astral).Violations[0].Sample; got != "Element innerHTML|"+strings.Repeat("\U0001D408", 20) {
		t.Errorf("astral sample %q", got)
	}
	// report-only
	l = ttList(t, "", "require-trusted-types-for 'script'")
	if !l.RequiresTrustedTypes() || l.EnforcesTrustedTypes() {
		t.Fatal("report-only requirement")
	}
	res = l.CheckTrustedTypeSink(TTMessageScript, "eval", "1+2")
	if !res.Allowed || len(res.Violations) != 1 || res.Violations[0].Sample != "eval|1+2" {
		t.Fatalf("report-only result %+v", res)
	}
	if got, want := res.Violations[0].ConsoleMessage(), "This document requires 'TrustedScript' assignment. The policy is report-only, so the violation has been logged but no further action has been taken."; got != want {
		t.Errorf("message %q", got)
	}
	// no 'script' sink group: no effect
	for _, p := range []string{"require-trusted-types-for script", "require-trusted-types-for", "require-trusted-types-for 'SCRIPT'", "trusted-types a"} {
		l := ttList(t, p, "")
		if l.RequiresTrustedTypes() {
			t.Errorf("%q requires trusted types", p)
		}
		if r := l.CheckTrustedTypeSink(TTMessageHTML, "Element innerHTML", "x"); !r.Allowed || len(r.Violations) != 0 {
			t.Errorf("%q: %+v", p, r)
		}
	}
}

func TestTrustedTypesWarnings(t *testing.T) {
	ps := ParseHeader("require-trusted-types-for script; trusted-types foo bad$name *X", Enforce, Self{})
	got := strings.Join(ps[0].Warnings, "\n")
	for _, want := range []string{
		"The value of the Content Security Policy directive 'trusted_types' contains an invalid policy: 'bad$name'. It will be ignored.",
		"The value of the Content Security Policy directive 'trusted_types' contains an invalid policy: '*X'. It will be ignored.",
		"Invalid expression in 'require-trusted-types-for' Content Security Policy directive: script. Did you mean 'script'?",
		"'require-trusted-types-for' Content Security Policy directive is empty; The directive has no effect.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing warning %q in\n%s", want, got)
		}
	}
	if w := TrustedTypesWarnings(ParseHeader("require-trusted-types-for 'script'; trusted-types a * 'none' 'allow-duplicates'", Enforce, Self{})[0]); len(w) != 0 {
		t.Errorf("unexpected warnings %q", w)
	}
}

// FuzzTrustedTypes parses arbitrary trusted-types / require-trusted-types-for
// policies and policy names: nothing may panic and the decisions must be
// consistent.
func FuzzTrustedTypes(f *testing.F) {
	for _, s := range []string{
		"trusted-types a b 'allow-duplicates'; require-trusted-types-for 'script'",
		"trusted-types *; require-trusted-types-for script 'script'",
		"trusted-types 'none' default, trusted-types *X",
		"trusted-types",
		"require-trusted-types-for 'script' 'scripts'",
	} {
		f.Add(s, "default", false)
		f.Add(s, "a", true)
	}
	f.Fuzz(func(t *testing.T, hdr, name string, dup bool) {
		fuzzcheck.Run(t, func() {
			l := NewList(append(ParseHeader(hdr, Enforce, Self{}), ParseHeader(hdr, Report, Self{})...)...)
			res := l.CheckTrustedTypePolicy(name, dup)
			if res.DuplicateRefused() && res.Allowed {
				t.Fatal("duplicate refused but allowed")
			}
			for _, v := range res.Violations {
				_ = v.ConsoleMessage()
				if len(v.Sample) > 4*40 {
					t.Fatalf("sample %d bytes", len(v.Sample))
				}
			}
			sink := l.CheckTrustedTypeSink(TTMessageHTML, "Element innerHTML", name)
			if len(sink.Violations) > 0 != l.RequiresTrustedTypes() {
				t.Fatal("sink violations disagree with RequiresTrustedTypes")
			}
			if !sink.Allowed && !l.EnforcesTrustedTypes() {
				t.Fatal("blocked without an enforced requirement")
			}
			for _, p := range l.Policies() {
				_ = TrustedTypesWarnings(p)
			}
			_ = ValidTrustedTypePolicyName(name)
		})
	})
}
