// Package coi implements the policies behind cross-origin isolation:
// Cross-Origin-Opener-Policy (COOP), Cross-Origin-Embedder-Policy (COEP)
// and Cross-Origin-Resource-Policy (CORP), as specified by HTML and Fetch
// and as Chromium parses and enforces them.
//
// Parsing follows Chromium (services/network/public/cpp/
// cross_origin_{opener,embedder}_policy_parser.cc,
// cross_origin_resource_policy.cc): every field of a header name is
// trimmed of HTTP whitespace and the fields are joined with ", " (HTTP
// field combination), then the COOP and COEP values must be one RFC 8941
// Structured Field Item: a token naming a known value, with parameters of
// which only report-to (a string) is kept. Anything else (two fields, an
// unknown token, a string, non-ASCII, a syntax error) is the default
// value, unsafe-none. CORP is compared byte for byte against same-origin,
// same-site and cross-origin; anything else is no policy.
//
// The package is pure: no I/O, no global state, bounded work on any
// input (header values longer than MaxHeaderBytes are ignored).
package coi

import (
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"

	"browser/internal/origin"
)

// Header names.
const (
	HeaderCOOP           = "Cross-Origin-Opener-Policy"
	HeaderCOOPReportOnly = "Cross-Origin-Opener-Policy-Report-Only"
	HeaderCOEP           = "Cross-Origin-Embedder-Policy"
	HeaderCOEPReportOnly = "Cross-Origin-Embedder-Policy-Report-Only"
	HeaderCORP           = "Cross-Origin-Resource-Policy"
)

// MaxHeaderBytes bounds the combined value of one header name; longer
// values are ignored (the default policy applies).
const MaxHeaderBytes = 8 << 10

// maxFields bounds the number of fields of one header name considered.
const maxFields = 64

// ---------------------------------------------------------------------------
// Cross-Origin-Embedder-Policy

// EmbedderPolicyValue is an embedder policy value (HTML).
type EmbedderPolicyValue uint8

const (
	EmbedderUnsafeNone     EmbedderPolicyValue = iota // the default
	EmbedderRequireCORP                               // require-corp
	EmbedderCredentialless                            // credentialless
)

func (v EmbedderPolicyValue) String() string {
	switch v {
	case EmbedderRequireCORP:
		return "require-corp"
	case EmbedderCredentialless:
		return "credentialless"
	}
	return "unsafe-none"
}

// CompatibleWithIsolation reports whether v is "compatible with
// cross-origin isolation" (require-corp or credentialless).
func (v EmbedderPolicyValue) CompatibleWithIsolation() bool {
	return v == EmbedderRequireCORP || v == EmbedderCredentialless
}

// EmbedderPolicy is an embedder policy (HTML): the enforced value and the
// report-only value, each with its reporting endpoint name.
type EmbedderPolicy struct {
	Value                       EmbedderPolicyValue
	ReportingEndpoint           string
	ReportOnlyValue             EmbedderPolicyValue
	ReportOnlyReportingEndpoint string
}

// IsZero reports whether p is the default policy (unsafe-none, nothing
// reported).
func (p EmbedderPolicy) IsZero() bool { return p == EmbedderPolicy{} }

// ParseEmbedderPolicy returns the embedder policy of a response's headers
// (Cross-Origin-Embedder-Policy and -Report-Only). It does not check that
// the response is from a secure context: callers apply the default policy
// to non-secure responses (HTML "obtain an embedder policy").
func ParseEmbedderPolicy(h http.Header) EmbedderPolicy {
	var p EmbedderPolicy
	if h == nil {
		return p
	}
	p.Value, p.ReportingEndpoint = ParseEmbedderPolicyValue(h.Values(HeaderCOEP))
	p.ReportOnlyValue, p.ReportOnlyReportingEndpoint = ParseEmbedderPolicyValue(h.Values(HeaderCOEPReportOnly))
	return p
}

// ParseEmbedderPolicyValue parses the fields of one COEP header name.
func ParseEmbedderPolicyValue(fields []string) (EmbedderPolicyValue, string) {
	tok, endpoint, ok := parseTokenItem(fields)
	if !ok {
		return EmbedderUnsafeNone, ""
	}
	switch tok {
	case "require-corp":
		return EmbedderRequireCORP, endpoint
	case "credentialless":
		return EmbedderCredentialless, endpoint
	case "unsafe-none":
		return EmbedderUnsafeNone, endpoint
	}
	return EmbedderUnsafeNone, ""
}

// ---------------------------------------------------------------------------
// Cross-Origin-Opener-Policy

// OpenerPolicyValue is an opener policy value (HTML).
type OpenerPolicyValue uint8

const (
	OpenerUnsafeNone            OpenerPolicyValue = iota // the default
	OpenerSameOriginAllowPopups                          // same-origin-allow-popups
	OpenerSameOrigin                                     // same-origin
	OpenerSameOriginPlusCOEP                             // same-origin with a COEP compatible with isolation
	OpenerNoopenerAllowPopups                            // noopener-allow-popups
)

func (v OpenerPolicyValue) String() string {
	switch v {
	case OpenerSameOriginAllowPopups:
		return "same-origin-allow-popups"
	case OpenerSameOrigin:
		return "same-origin"
	case OpenerSameOriginPlusCOEP:
		return "same-origin-plus-COEP"
	case OpenerNoopenerAllowPopups:
		return "noopener-allow-popups"
	}
	return "unsafe-none"
}

// OpenerPolicy is an opener policy (HTML): enforced and report-only
// values with their reporting endpoint names.
type OpenerPolicy struct {
	Value                       OpenerPolicyValue
	ReportingEndpoint           string
	ReportOnlyValue             OpenerPolicyValue
	ReportOnlyReportingEndpoint string
}

// ParseOpenerPolicy returns the opener policy of a response's headers
// (HTML "obtain an opener policy"): same-origin becomes
// same-origin-plus-COEP when the response's embedder policy coep is
// compatible with cross-origin isolation (the report-only value looks at
// the report-only embedder policy). Callers apply the default policy to
// responses that are not from a secure context and to frames.
func ParseOpenerPolicy(h http.Header, coep EmbedderPolicy) OpenerPolicy {
	var p OpenerPolicy
	if h == nil {
		return p
	}
	p.Value, p.ReportingEndpoint = ParseOpenerPolicyValue(h.Values(HeaderCOOP))
	if p.Value == OpenerSameOrigin && coep.Value.CompatibleWithIsolation() {
		p.Value = OpenerSameOriginPlusCOEP
	}
	p.ReportOnlyValue, p.ReportOnlyReportingEndpoint = ParseOpenerPolicyValue(h.Values(HeaderCOOPReportOnly))
	if p.ReportOnlyValue == OpenerSameOrigin && coep.ReportOnlyValue.CompatibleWithIsolation() {
		p.ReportOnlyValue = OpenerSameOriginPlusCOEP
	}
	return p
}

// ParseOpenerPolicyValue parses the fields of one COOP header name (never
// same-origin-plus-COEP: see ParseOpenerPolicy).
func ParseOpenerPolicyValue(fields []string) (OpenerPolicyValue, string) {
	tok, endpoint, ok := parseTokenItem(fields)
	if !ok {
		return OpenerUnsafeNone, ""
	}
	switch tok {
	case "same-origin":
		return OpenerSameOrigin, endpoint
	case "same-origin-allow-popups":
		return OpenerSameOriginAllowPopups, endpoint
	case "noopener-allow-popups":
		return OpenerNoopenerAllowPopups, endpoint
	case "unsafe-none":
		return OpenerUnsafeNone, endpoint
	}
	return OpenerUnsafeNone, ""
}

// IsolatedTopLevel reports whether a top-level document with opener
// policy coop and embedder policy coep, loaded in a secure context, makes
// its browsing context group cross-origin isolated (HTML: COOP
// same-origin with a COEP compatible with isolation, i.e.
// same-origin-plus-COEP).
func IsolatedTopLevel(coop OpenerPolicy, coep EmbedderPolicy, secure bool) bool {
	return secure && coop.Value == OpenerSameOriginPlusCOEP && coep.Value.CompatibleWithIsolation()
}

// MatchOpenerPolicies is HTML "match opener policy values": whether a
// document with opener policy value a and origin ao and a response with
// value b and origin bo may share a browsing context group.
func MatchOpenerPolicies(a OpenerPolicyValue, ao origin.Origin, b OpenerPolicyValue, bo origin.Origin) bool {
	if a == OpenerUnsafeNone && b == OpenerUnsafeNone {
		return true
	}
	if a == OpenerUnsafeNone || b == OpenerUnsafeNone {
		return false
	}
	// noopener-allow-popups never matches: a document with it is always
	// put in a new group when navigated to, also from a same-origin
	// document with the same policy (HTML, Chromium)
	if a == b && a != OpenerNoopenerAllowPopups {
		return ao.SameOrigin(bo)
	}
	return false
}

// RequiresBCGSwitch is HTML "check if COOP values require a browsing
// context group switch" for a navigation from a document with opener
// policy value active (navigation origin activeOrigin) to a response with
// value resp (origin respOrigin); initialBlank: the active document is
// the initial about:blank of its browsing context.
func RequiresBCGSwitch(initialBlank bool, active OpenerPolicyValue, activeOrigin origin.Origin, resp OpenerPolicyValue, respOrigin origin.Origin) bool {
	if MatchOpenerPolicies(active, activeOrigin, resp, respOrigin) {
		return false
	}
	if initialBlank && active == OpenerSameOriginAllowPopups && resp == OpenerUnsafeNone {
		return false
	}
	return true
}

// PopupInitialPolicy is the opener policy of the initial about:blank of a
// popup (HTML "create a new auxiliary browsing context"): the opener's
// top-level document's policy when the creator is same origin with that
// document, except noopener-allow-popups (popups of such a document are
// allowed to keep their opener); unsafe-none otherwise.
func PopupInitialPolicy(openerTop OpenerPolicyValue, creatorSameOriginWithTop bool) OpenerPolicyValue {
	if !creatorSameOriginWithTop || openerTop == OpenerNoopenerAllowPopups {
		return OpenerUnsafeNone
	}
	return openerTop
}

// ---------------------------------------------------------------------------
// Cross-Origin-Resource-Policy

// ResourcePolicy is the value of a response's
// Cross-Origin-Resource-Policy header.
type ResourcePolicy uint8

const (
	CORPNone        ResourcePolicy = iota // absent or not a valid value
	CORPSameOrigin                        // same-origin
	CORPSameSite                          // same-site
	CORPCrossOrigin                       // cross-origin
)

func (p ResourcePolicy) String() string {
	switch p {
	case CORPSameOrigin:
		return "same-origin"
	case CORPSameSite:
		return "same-site"
	case CORPCrossOrigin:
		return "cross-origin"
	}
	return ""
}

// ParseResourcePolicy parses the fields of the CORP header of a response.
// Several fields combine to "a, b", which is not a valid value (Fetch:
// "same-site, same-origin" is no policy).
func ParseResourcePolicy(fields []string) ResourcePolicy {
	v, ok := combine(fields)
	if !ok {
		return CORPNone
	}
	switch v {
	case "same-origin":
		return CORPSameOrigin
	case "same-site":
		return CORPSameSite
	case "cross-origin":
		return CORPCrossOrigin
	}
	return CORPNone
}

// CORPCheck is the input of a cross-origin resource policy check (Fetch).
type CORPCheck struct {
	// Origin is the request's origin (the initiating document's or
	// worker's effective origin; opaque origins are cross-origin with
	// everything).
	Origin origin.Origin
	// Embedder is the request client's embedder policy.
	Embedder EmbedderPolicy
	// URL is the response's URL (the final URL of the fetch).
	URL *url.URL
	// Header is the response's header list.
	Header http.Header
	// CredentialsIncluded is the response's "request-includes-credentials"
	// (the request that got it was sent with credentials).
	CredentialsIncluded bool
	// ForNavigation: the response is a nested navigation's (an iframe's
	// document), which COEP unsafe-none never checks.
	ForNavigation bool
}

// Verdict is the outcome of a cross-origin resource policy check.
type Verdict struct {
	// Allowed is false when the response must become a network error.
	Allowed bool
	// ByEmbedder: blocked only because of the embedder policy (CORP
	// alone allowed it): a COEP violation, else a plain CORP block.
	ByEmbedder bool
	// ReportOnly: the report-only embedder policy would have blocked it
	// (a report-only violation; never blocks).
	ReportOnly bool
}

// CheckCORP is Fetch's "cross-origin resource policy check": run for every
// no-cors response whose tainting is opaque (in practice: whose URL is
// cross-origin with the request origin) and for nested navigation
// responses under a COEP. Only http(s) responses are checked (other
// schemes have no HTTP fetch): anything else is allowed.
func CheckCORP(c CORPCheck) Verdict {
	if c.URL == nil {
		return Verdict{Allowed: true}
	}
	switch strings.ToLower(c.URL.Scheme) {
	case "http", "https":
	default:
		return Verdict{Allowed: true}
	}
	pol := ParseResourcePolicy(c.Header.Values(HeaderCORP))
	if !corpInternal(c, EmbedderUnsafeNone, pol) {
		return Verdict{}
	}
	v := Verdict{Allowed: true}
	if !corpInternal(c, c.Embedder.ReportOnlyValue, pol) {
		v.ReportOnly = true
	}
	if !corpInternal(c, c.Embedder.Value, pol) {
		v.Allowed, v.ByEmbedder = false, true
	}
	return v
}

// corpInternal is Fetch's "cross-origin resource policy internal check".
func corpInternal(c CORPCheck, coep EmbedderPolicyValue, pol ResourcePolicy) bool {
	if c.ForNavigation && coep == EmbedderUnsafeNone {
		return true
	}
	if pol == CORPNone {
		switch coep {
		case EmbedderCredentialless:
			if c.CredentialsIncluded || c.ForNavigation {
				pol = CORPSameOrigin
			}
		case EmbedderRequireCORP:
			pol = CORPSameOrigin
		}
	}
	switch pol {
	case CORPSameOrigin:
		return origin.SameOriginURL(c.Origin, c.URL)
	case CORPSameSite:
		return schemelesslySameSite(c.Origin, c.URL) &&
			(c.Origin.Scheme() == "https" || !strings.EqualFold(c.URL.Scheme, "https"))
	}
	return true
}

// SendCredentialless reports whether COEP credentialless strips the
// credentials of a no-cors request to target from a client with origin o
// (Fetch "Cross-Origin-Embedder-Policy allows credentials" is false):
// the client's policy is credentialless and target is cross-origin.
// redirectTainted: an earlier hop of the request was cross-origin.
func SendCredentialless(coep EmbedderPolicyValue, o origin.Origin, target *url.URL, redirectTainted bool) bool {
	if coep != EmbedderCredentialless {
		return false
	}
	return redirectTainted || !origin.SameOriginURL(o, target)
}

// CORPBlockMessage is the console message of a blocked response, in
// Chromium's DevTools wording (net::ERR_BLOCKED_BY_RESPONSE.*).
func CORPBlockMessage(v Verdict, u *url.URL) string {
	what := "NotSameOrigin"
	if v.ByEmbedder {
		what = "NotSameOriginAfterDefaultedToSameOriginByCoep"
	}
	return "Failed to load resource: net::ERR_BLOCKED_BY_RESPONSE." + what + " (" + redact(u) + ")"
}

// redact is the URL without credentials, query and fragment.
func redact(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	c.User, c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment = nil, "", false, "", ""
	return c.String()
}

// schemelesslySameSite is HTML "schemelessly same site" for an origin and
// a URL's origin: equal hosts, or the same registrable domain.
func schemelesslySameSite(o origin.Origin, u *url.URL) bool {
	if o.IsOpaque() || u == nil {
		return false
	}
	a := strings.ToLower(strings.TrimSuffix(o.Host(), "."))
	b := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if isIP(a) || isIP(b) {
		return false
	}
	ra, err1 := publicsuffix.EffectiveTLDPlusOne(a)
	rb, err2 := publicsuffix.EffectiveTLDPlusOne(b)
	return err1 == nil && err2 == nil && ra == rb
}

func isIP(h string) bool {
	if strings.HasPrefix(h, "[") || strings.Contains(h, ":") {
		return true
	}
	if h == "" {
		return false
	}
	last := h[strings.LastIndexByte(h, '.')+1:]
	if last == "" {
		return false
	}
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Structured fields

// combine trims each field of HTTP whitespace and joins them with ", "
// (Chromium's HttpResponseHeaders::GetNormalizedHeader); false if there is
// no field or the result is too long.
func combine(fields []string) (string, bool) {
	if len(fields) == 0 || len(fields) > maxFields {
		return "", false
	}
	n := 0
	for _, f := range fields {
		n += len(f) + 2
		if n > MaxHeaderBytes {
			return "", false
		}
	}
	if len(fields) == 1 {
		return strings.Trim(fields[0], " \t"), true
	}
	var b strings.Builder
	b.Grow(n)
	for i, f := range fields {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strings.Trim(f, " \t"))
	}
	return b.String(), true
}

// parseTokenItem parses the combined fields as an RFC 8941 Item whose bare
// item is a token; it returns the token and the report-to parameter (a
// string; the last one wins, other parameters are ignored).
func parseTokenItem(fields []string) (tok, reportTo string, ok bool) {
	s, ok := combine(fields)
	if !ok {
		return "", "", false
	}
	p := sfParser{s: s}
	p.skipSP()
	it, ok := p.bareItem()
	if !ok || it.kind != sfToken {
		return "", "", false
	}
	params, ok := p.params()
	if !ok {
		return "", "", false
	}
	p.skipSP()
	if !p.eof() {
		return "", "", false
	}
	for _, pr := range params {
		if pr.key == "report-to" && pr.val.kind == sfString {
			reportTo = pr.val.s
		}
	}
	return it.s, reportTo, true
}

type sfKind uint8

const (
	sfBool sfKind = iota
	sfToken
	sfString
	sfNumber
	sfBytes
)

type sfItem struct {
	kind sfKind
	s    string
}

type sfParam struct {
	key string
	val sfItem
}

// maxParams bounds the parameters of one item.
const maxParams = 64

type sfParser struct {
	s string
	i int
}

func (p *sfParser) eof() bool { return p.i >= len(p.s) }

func (p *sfParser) skipSP() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isTChar is RFC 9110 tchar.
func isTChar(c byte) bool {
	return isAlpha(c) || isDigit(c) || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// bareItem parses an RFC 8941 bare item (4.2.3.1).
func (p *sfParser) bareItem() (sfItem, bool) {
	if p.eof() {
		return sfItem{}, false
	}
	c := p.s[p.i]
	switch {
	case c == '"':
		p.i++
		var b strings.Builder
		for p.i < len(p.s) {
			c := p.s[p.i]
			p.i++
			switch {
			case c == '\\':
				if p.eof() {
					return sfItem{}, false
				}
				e := p.s[p.i]
				p.i++
				if e != '"' && e != '\\' {
					return sfItem{}, false
				}
				b.WriteByte(e)
			case c == '"':
				return sfItem{kind: sfString, s: b.String()}, true
			case c < 0x20 || c > 0x7e:
				return sfItem{}, false
			default:
				b.WriteByte(c)
			}
		}
		return sfItem{}, false
	case isAlpha(c) || c == '*':
		st := p.i
		p.i++
		for p.i < len(p.s) && (isTChar(p.s[p.i]) || p.s[p.i] == ':' || p.s[p.i] == '/') {
			p.i++
		}
		return sfItem{kind: sfToken, s: p.s[st:p.i]}, true
	case c == '-' || isDigit(c):
		st := p.i
		if c == '-' {
			p.i++
		}
		ds, dot, frac := p.i, -1, 0
		for p.i < len(p.s) {
			d := p.s[p.i]
			if isDigit(d) {
				if dot >= 0 {
					frac++
				}
				p.i++
				continue
			}
			if d == '.' && dot < 0 {
				dot = p.i
				p.i++
				continue
			}
			break
		}
		n := p.i - ds
		switch {
		case n == 0 || !isDigit(p.s[ds]):
			return sfItem{}, false
		case dot < 0 && n > 15:
			return sfItem{}, false
		case dot >= 0 && (dot-ds > 12 || frac == 0 || frac > 3):
			return sfItem{}, false
		}
		return sfItem{kind: sfNumber, s: p.s[st:p.i]}, true
	case c == ':':
		p.i++
		st := p.i
		for p.i < len(p.s) && p.s[p.i] != ':' {
			c := p.s[p.i]
			if !(isAlpha(c) || isDigit(c) || c == '+' || c == '/' || c == '=') {
				return sfItem{}, false
			}
			p.i++
		}
		if p.eof() {
			return sfItem{}, false
		}
		v := p.s[st:p.i]
		p.i++
		return sfItem{kind: sfBytes, s: v}, true
	case c == '?':
		p.i++
		if p.eof() || p.s[p.i] != '0' && p.s[p.i] != '1' {
			return sfItem{}, false
		}
		v := p.s[p.i : p.i+1]
		p.i++
		return sfItem{kind: sfBool, s: v}, true
	}
	return sfItem{}, false
}

// key parses an RFC 8941 key.
func (p *sfParser) key() (string, bool) {
	if p.eof() {
		return "", false
	}
	if c := p.s[p.i]; !(c >= 'a' && c <= 'z' || c == '*') {
		return "", false
	}
	st := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if !(c >= 'a' && c <= 'z' || isDigit(c) || c == '_' || c == '-' || c == '.' || c == '*') {
			break
		}
		p.i++
	}
	return p.s[st:p.i], true
}

// params parses RFC 8941 parameters (4.2.3.2); a repeated key keeps its
// last value.
func (p *sfParser) params() ([]sfParam, bool) {
	var out []sfParam
	for n := 0; !p.eof() && p.s[p.i] == ';'; n++ {
		if n >= maxParams {
			return nil, false
		}
		p.i++
		p.skipSP()
		k, ok := p.key()
		if !ok {
			return nil, false
		}
		v := sfItem{kind: sfBool, s: "1"}
		if !p.eof() && p.s[p.i] == '=' {
			p.i++
			if v, ok = p.bareItem(); !ok {
				return nil, false
			}
		}
		replaced := false
		for i := range out {
			if out[i].key == k {
				out[i].val, replaced = v, true
			}
		}
		if !replaced {
			out = append(out, sfParam{key: k, val: v})
		}
	}
	return out, true
}
