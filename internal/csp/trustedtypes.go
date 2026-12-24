package csp

// Trusted Types directives (W3C Trusted Types §4): trusted-types, which
// restricts the names of the policies trustedTypes.createPolicy may
// create, and require-trusted-types-for 'script', which makes the DOM's
// injection sinks (innerHTML, script text, eval, ...) refuse plain
// strings. The parser keeps the directives' value tokens; they are read
// here on demand (the token count is bounded by MaxSources).
//
// Chromium's choices are followed: keywords are matched ASCII
// case-insensitively, 'none' is ignored next to other expressions, "*"
// must be exactly "*", invalid policy names are ignored (with a parse
// warning, TrustedTypesWarnings), and a require-trusted-types-for
// directive without 'script' (matched exactly) has no effect.

import "strings"

// Blocked-URI values of Trusted Types violations (Trusted Types §4.3).
const (
	BlockedTTPolicy = "trusted-types-policy"
	BlockedTTSink   = "trusted-types-sink"
)

// ValidTrustedTypePolicyName reports whether s is a tt-policy-name
// (1*( ALPHA / DIGIT / "-" / "#" / "=" / "_" / "/" / "@" / "." / "%")).
// Names that are not cannot be allowed by a trusted-types directive,
// but createPolicy accepts any string.
func ValidTrustedTypePolicyName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-#=_/@.%", c) >= 0) {
			return false
		}
	}
	return true
}

// ttDirective is a parsed trusted-types directive value.
type ttDirective struct {
	names           []string // valid policy names, as delivered
	any             bool     // "*"
	allowDuplicates bool     // 'allow-duplicates'
}

func parseTTDirective(toks []string) ttDirective {
	var d ttDirective
	for _, t := range toks {
		switch {
		case t == "*":
			d.any = true
		case strings.EqualFold(t, "'allow-duplicates'"):
			d.allowDuplicates = true
		case strings.EqualFold(t, "'none'"):
			// ignored: with no name the list is empty anyway
		case ValidTrustedTypePolicyName(t):
			d.names = append(d.names, t)
		}
	}
	return d
}

func (d *ttDirective) allowsName(name string) bool {
	if d.any {
		return true
	}
	for _, n := range d.names {
		if n == name {
			return true
		}
	}
	return false
}

// requiresTTForScript reports whether p has require-trusted-types-for
// with the 'script' sink group.
func (p *Policy) requiresTTForScript() bool {
	d := p.dirs[RequireTT]
	if d == nil {
		return false
	}
	for _, t := range d.value {
		if t == "'script'" {
			return true
		}
	}
	return false
}

// RequiresTrustedTypes reports whether a policy of the list (enforced
// or report-only) has require-trusted-types-for 'script': the injection
// sinks must then check their values (and run the default policy).
func (l *List) RequiresTrustedTypes() bool {
	for _, p := range l.Policies() {
		if p.requiresTTForScript() {
			return true
		}
	}
	return false
}

// EnforcesTrustedTypes reports whether an enforced policy of the list
// has require-trusted-types-for 'script'.
func (l *List) EnforcesTrustedTypes() bool {
	for _, p := range l.Policies() {
		if p.Disposition == Enforce && p.requiresTTForScript() {
			return true
		}
	}
	return false
}

// CheckTrustedTypePolicy implements "Should Trusted Type policy creation
// be blocked by Content Security Policy?" (Trusted Types §4.1.2) for
// trustedTypes.createPolicy(name): duplicate reports that a policy of
// that name was created before in the global. Every policy whose
// trusted-types directive does not allow the name (or the duplicate)
// reports a violation (blocked URI "trusted-types-policy", sample: the
// name's first 40 characters); enforced ones block.
//
// As in Chromium, a duplicate "default" violates the directive even with
// 'allow-duplicates'; without any trusted-types directive a second
// "default" policy is still refused, by the caller (no violation).
// DuplicateRefused tells whether a block was due to a duplicate name
// (the TypeError's wording differs).
func (l *List) CheckTrustedTypePolicy(name string, duplicate bool) Result {
	res := Result{Allowed: true}
	for _, p := range l.Policies() {
		d := p.dirs[TrustedTypes]
		if d == nil {
			continue
		}
		tt := parseTTDirective(d.value)
		dup := duplicate && (!tt.allowDuplicates || name == "default")
		if !dup && tt.allowsName(name) {
			continue
		}
		v := Violation{Policy: p, Kind: KindTTPolicy, EffectiveDirective: TrustedTypes,
			Directive: TrustedTypes, DirectiveText: d.text, BlockedURI: BlockedTTPolicy,
			Sample: firstUTF16(name, 40), ReportOnly: p.Disposition == Report, detail: name}
		if dup {
			v.ttDuplicate = true
		}
		res.add(v)
	}
	return res
}

// DuplicateRefused reports whether an enforced violation of a
// CheckTrustedTypePolicy result refused a duplicate policy name.
func (r *Result) DuplicateRefused() bool {
	for i := range r.Violations {
		if v := &r.Violations[i]; !v.ReportOnly && v.Kind == KindTTPolicy && v.ttDuplicate {
			return true
		}
	}
	return false
}

// Trusted Types sink messages (Chromium's TrustedTypeViolationKind
// wording): the console message of a sink violation and the message of
// the TypeError the sink throws.
const (
	TTMessageHTML              = "This document requires 'TrustedHTML' assignment."
	TTMessageScript            = "This document requires 'TrustedScript' assignment."
	TTMessageScriptURL         = "This document requires 'TrustedScriptURL' assignment."
	TTMessageHTMLDefault       = "This document requires 'TrustedHTML' assignment and the 'default' policy failed to execute."
	TTMessageScriptDefault     = "This document requires 'TrustedScript' assignment and the 'default' policy failed to execute."
	TTMessageScriptURLDefault  = "This document requires 'TrustedScriptURL' assignment and the 'default' policy failed to execute."
	TTMessageScriptElement     = "This document requires 'TrustedScript' assignment. This script element was modified without use of TrustedScript assignment."
	TTMessageScriptElementDflt = "This document requires 'TrustedScript' assignment. This script element was modified without use of TrustedScript assignment and the 'default' policy failed to execute."
	TTMessageJavaScriptURL     = "This document requires 'TrustedScript' assignment. Navigating to a javascript:-URL is equivalent to a 'TrustedScript' assignment."
	// sic: Chromium's missing space in "failed toexecute"
	TTMessageJavaScriptURLDflt = "This document requires 'TrustedScript' assignment. Navigating to a javascript:-URL is equivalent to a 'TrustedScript' assignment and the 'default' policy failed toexecute."
	// TTMessageEvalError is the message of the EvalError eval and the
	// Function constructors throw when Trusted Types block them.
	TTMessageEvalError = "Evaluating a string as JavaScript violates this document's Trusted Type assignment requirements."
)

// CheckTrustedTypeSink implements "Should sink type mismatch violation
// be blocked by Content Security Policy?" (Trusted Types §4.1.3): a
// plain string value reached sink (Chromium's sample prefix, e.g.
// "Element innerHTML", "HTMLScriptElement src", "eval") and the default
// policy did not turn it into a trusted value. Every policy with
// require-trusted-types-for 'script' reports a violation (blocked URI
// "trusted-types-sink", sample "sink|<first 40 characters of value>");
// enforced ones block. message is the console message (one of the
// TTMessage constants).
func (l *List) CheckTrustedTypeSink(message, sink, value string) Result {
	res := Result{Allowed: true}
	for _, p := range l.Policies() {
		if !p.requiresTTForScript() {
			continue
		}
		d := p.dirs[RequireTT]
		res.add(Violation{Policy: p, Kind: KindTTSink, EffectiveDirective: RequireTT,
			Directive: RequireTT, DirectiveText: d.text, BlockedURI: BlockedTTSink,
			Sample: sink + "|" + firstUTF16(value, 40), ReportOnly: p.Disposition == Report,
			detail: message})
	}
	return res
}

// TrustedTypesWarnings returns the parse diagnostics of p's Trusted
// Types directives in Chromium's console wording (invalid policy names,
// a require-trusted-types-for without 'script').
func TrustedTypesWarnings(p *Policy) []string {
	if p == nil {
		return nil
	}
	var out []string
	if d := p.dirs[TrustedTypes]; d != nil {
		for _, t := range d.value {
			if t == "*" || strings.EqualFold(t, "'allow-duplicates'") || strings.EqualFold(t, "'none'") || ValidTrustedTypePolicyName(t) {
				continue
			}
			out = append(out, "The value of the Content Security Policy directive 'trusted_types' contains an invalid policy: '"+clip(t, 128)+"'. It will be ignored.")
		}
	}
	if d := p.dirs[RequireTT]; d != nil {
		ok := false
		for _, t := range d.value {
			if t == "'script'" {
				ok = true
				continue
			}
			hint := ""
			if t == "script" || t == "scripts" || t == "'scripts'" {
				hint = " Did you mean 'script'?"
			}
			out = append(out, "Invalid expression in 'require-trusted-types-for' Content Security Policy directive: "+clip(t, 128)+"."+hint)
		}
		if !ok {
			out = append(out, "'require-trusted-types-for' Content Security Policy directive is empty; The directive has no effect.")
		}
	}
	return out
}

// ttConsoleMessage is ConsoleMessage for the Trusted Types kinds.
func (v *Violation) ttConsoleMessage() string {
	final := msgBlocked
	if v.ReportOnly {
		final = msgReportOnly
	}
	if v.Kind == KindTTPolicy {
		if v.ttDuplicate {
			// sic: Chromium's missing space before 'allow-duplicates'
			return "Creating a TrustedTypePolicy named '" + clip(v.detail, 128) +
				"' violates the following Content Security Policy directive because a TrustedTypePolicy with that name already exists and the directive does not contain'allow-duplicates': \"" +
				v.DirectiveText + "\"." + final
		}
		return "Creating a TrustedTypePolicy named '" + clip(v.detail, 128) +
			"' violates the following Content Security policy directive: \"" + v.DirectiveText + "\"." + final
	}
	return v.detail + final
}

// firstUTF16 returns the longest prefix of s of at most n UTF-16 code
// units (a JS string's first n characters; a supplementary character
// that does not fit whole is left out).
func firstUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if units+w > n {
			return s[:i]
		}
		units += w
	}
	return s
}
