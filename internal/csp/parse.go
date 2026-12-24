// Package csp parses Content Security Policies (CSP Level 3) and answers
// the questions the engine and webapi ask while enforcing them: may this
// request be made, may this inline script, style, event handler or
// javascript: URL run, may strings be compiled as code, which sandboxing
// flags apply, which violations to report.
//
// The package is a leaf: it knows nothing of the DOM, the network or the
// event loop. Callers describe what is about to happen (a Request, an
// inline check) and get back whether it is allowed plus the violations
// to report (every violated policy, enforced and report-only). Violation
// carries Chromium's console wording (ConsoleMessage).
//
// Parsing follows CSP3 §2.2 ("parse a serialized CSP", "parse a
// response's Content Security Policies") with Chromium's choices where
// the specification leaves room: directive names are case-insensitive,
// the first occurrence of a directive wins, unknown directives are
// ignored, 'none' next to other sources is ignored, invalid source
// expressions are ignored. Every input-sized quantity is bounded
// (MaxPolicies, MaxDirectives, MaxSources, MaxValueLen); parsing and
// matching are linear in the (bounded) input and never panic.
//
// Lists are immutable once built: List.With returns a new list, so a list
// may be shared between goroutines (a document's loop and its fetch
// workers) without locking.
package csp

import (
	"encoding/base64"
	"net/url"
	"strings"
)

// Bounds for hostile policies.
const (
	// MaxValueLen caps the policy text considered per header field or
	// meta element (longer text is cut at the last ';' or ',' before it).
	MaxValueLen = 64 << 10
	// MaxPolicies caps the policies of a List (header values split on
	// commas plus meta policies); later ones are dropped.
	MaxPolicies = 64
	// MaxDirectives caps the directives of one policy.
	MaxDirectives = 64
	// MaxSources caps the source expressions of one directive.
	MaxSources = 512
)

// Disposition is a policy's disposition (CSP3 §2.2).
type Disposition uint8

const (
	Enforce Disposition = iota // Content-Security-Policy, <meta http-equiv>
	Report                     // Content-Security-Policy-Report-Only
)

// Origin is where a policy came from.
type Origin uint8

const (
	FromHeader Origin = iota
	FromMeta
)

// Self is the origin 'self' refers to: the protected resource's URL origin
// (for documents that inherited a policy, the creator's; CSP3 §6.7.2.7
// and Chromium's self_origin). A zero Self (no scheme) matches nothing
// for 'self' and host-sources without a scheme.
type Self struct {
	Scheme string // lower case
	Host   string // lower case, no IPv6 brackets
	Port   string // "" = the scheme's default port
}

// SelfOf returns the Self of a URL (the tuple origin of http(s), ws(s),
// file and other hierarchical URLs; zero for data:, about:, blob: and
// opaque URLs; a blob: URL's inner origin is used).
func SelfOf(u *url.URL) Self {
	if u == nil {
		return Self{}
	}
	s := strings.ToLower(u.Scheme)
	if s == "blob" {
		if in, err := url.Parse(u.Opaque); err == nil && in != nil && in.Host != "" {
			return SelfOf(in)
		}
		return Self{}
	}
	if u.Opaque != "" || u.Host == "" && s != "file" {
		return Self{}
	}
	h := strings.ToLower(u.Hostname())
	p := u.Port()
	if p == DefaultPort(s) {
		p = ""
	}
	return Self{Scheme: s, Host: h, Port: p}
}

// DefaultPort returns the default port of a scheme ("" if none).
func DefaultPort(scheme string) string {
	switch scheme {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	case "ftp":
		return "21"
	}
	return ""
}

// Directive names.
const (
	DefaultSrc     = "default-src"
	ScriptSrc      = "script-src"
	ScriptSrcElem  = "script-src-elem"
	ScriptSrcAttr  = "script-src-attr"
	StyleSrc       = "style-src"
	StyleSrcElem   = "style-src-elem"
	StyleSrcAttr   = "style-src-attr"
	ImgSrc         = "img-src"
	FontSrc        = "font-src"
	MediaSrc       = "media-src"
	ObjectSrc      = "object-src"
	FrameSrc       = "frame-src"
	ChildSrc       = "child-src"
	WorkerSrc      = "worker-src"
	ConnectSrc     = "connect-src"
	ManifestSrc    = "manifest-src"
	PrefetchSrc    = "prefetch-src"
	BaseURI        = "base-uri"
	FormAction     = "form-action"
	FrameAncestors = "frame-ancestors"
	NavigateTo     = "navigate-to"
	Sandbox        = "sandbox"
	UpgradeInsec   = "upgrade-insecure-requests"
	BlockAllMixed  = "block-all-mixed-content"
	ReportURI      = "report-uri"
	ReportTo       = "report-to"
	TrustedTypes   = "trusted-types"
	RequireTT      = "require-trusted-types-for"
	FencedFrameSrc = "fenced-frame-src"
	WebRTC         = "webrtc"
)

var knownDirectives = map[string]bool{
	DefaultSrc: true, ScriptSrc: true, ScriptSrcElem: true, ScriptSrcAttr: true,
	StyleSrc: true, StyleSrcElem: true, StyleSrcAttr: true, ImgSrc: true, FontSrc: true,
	MediaSrc: true, ObjectSrc: true, FrameSrc: true, ChildSrc: true, WorkerSrc: true,
	ConnectSrc: true, ManifestSrc: true, PrefetchSrc: true, BaseURI: true, FormAction: true,
	FrameAncestors: true, NavigateTo: true, Sandbox: true, UpgradeInsec: true,
	BlockAllMixed: true, ReportURI: true, ReportTo: true, TrustedTypes: true, RequireTT: true,
	FencedFrameSrc: true, WebRTC: true, "plugin-types": true, "treat-as-public-address": true,
}

// keyword source expressions
type keyword uint8

const (
	kwNone keyword = iota
	kwSelf
	kwUnsafeInline
	kwUnsafeEval
	kwWasmUnsafeEval
	kwStrictDynamic
	kwUnsafeHashes
	kwReportSample
	kwUnsafeAllowRedirects
	kwInlineSpeculationRules
)

var keywords = map[string]keyword{
	"'none'":                     kwNone,
	"'self'":                     kwSelf,
	"'unsafe-inline'":            kwUnsafeInline,
	"'unsafe-eval'":              kwUnsafeEval,
	"'wasm-unsafe-eval'":         kwWasmUnsafeEval,
	"'strict-dynamic'":           kwStrictDynamic,
	"'unsafe-hashes'":            kwUnsafeHashes,
	"'report-sample'":            kwReportSample,
	"'unsafe-allow-redirects'":   kwUnsafeAllowRedirects,
	"'inline-speculation-rules'": kwInlineSpeculationRules,
}

// HashAlg is a hash-source algorithm.
type HashAlg uint8

const (
	SHA256 HashAlg = iota + 1
	SHA384
	SHA512
)

// hostSource is a scheme-source ("https:"), "*" or a host-source.
type hostSource struct {
	scheme   string // lower case, "" = none
	host     string // lower case; "*" alone, "*.suffix" or a name; "" for scheme-sources
	port     string // "", "*" or a decimal number
	path     string // percent-decoded, "" = none
	star     bool   // the "*" expression
	schemeOK bool   // a scheme-source (scheme only)
}

type hashSource struct {
	alg    HashAlg
	digest []byte
}

// sourceList is a parsed source list (CSP3 §2.3.1).
type sourceList struct {
	none                                bool // only 'none' (or empty)
	self, unsafeInline, unsafeEval      bool
	wasmUnsafeEval, strictDynamic       bool
	unsafeHashes, reportSample          bool
	unsafeAllowRedirects, inlineSpecRul bool
	hosts                               []hostSource
	nonces                              []string
	hashes                              []hashSource
}

// directive is one parsed directive of a policy.
type directive struct {
	name  string   // lower case
	text  string   // "name value…" as delivered (trimmed), for messages
	value []string // the value tokens
	list  *sourceList
}

// Policy is one parsed policy.
type Policy struct {
	// Raw is the serialized policy as delivered (trimmed): the
	// originalPolicy of its violations.
	Raw         string
	Disposition Disposition
	Origin      Origin
	// Self is the origin 'self' refers to.
	Self Self
	dirs map[string]*directive
	// Warnings are parse diagnostics in Chromium's console wording
	// (unrecognized directives, ignored duplicates, invalid sources,
	// directives a meta element may not carry).
	Warnings []string
}

// Directive reports whether the policy has directive name (lower case)
// and returns its text ("img-src 'none'").
func (p *Policy) Directive(name string) (text string, ok bool) {
	if p == nil {
		return "", false
	}
	d := p.dirs[name]
	if d == nil {
		return "", false
	}
	return d.text, true
}

// DirectiveValue returns the value tokens of directive name.
func (p *Policy) DirectiveValue(name string) ([]string, bool) {
	if p == nil {
		return nil, false
	}
	d := p.dirs[name]
	if d == nil {
		return nil, false
	}
	return d.value, true
}

// ParseHeader parses one Content-Security-Policy (disp Enforce) or
// Content-Security-Policy-Report-Only (disp Report) header field value:
// comma-separated policies (CSP3 §2.2.2). Empty policies are dropped.
func ParseHeader(value string, disp Disposition, self Self) []*Policy {
	value = capValue(value)
	var out []*Policy
	for len(value) > 0 && len(out) < MaxPolicies {
		part := value
		if i := strings.IndexByte(value, ','); i >= 0 {
			part, value = value[:i], value[i+1:]
		} else {
			value = ""
		}
		if p := parsePolicy(part, disp, FromHeader, self); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// ParseMeta parses the content of a <meta http-equiv=content-security-
// policy> element (CSP3 §3.3): an enforced policy without report-uri,
// frame-ancestors and sandbox (each reported in Warnings, as Chromium
// does). Chromium also splits meta content on commas; so does ParseMeta.
func ParseMeta(content string, self Self) []*Policy {
	ps := ParseHeader(content, Enforce, self)
	for _, p := range ps {
		p.Origin = FromMeta
		for _, name := range []string{ReportURI, FrameAncestors, Sandbox} {
			if p.dirs[name] == nil {
				continue
			}
			delete(p.dirs, name)
			switch name {
			case ReportURI:
				p.Warnings = append(p.Warnings, "The Content Security Policy directive 'report-uri' is ignored when delivered via a <meta> element.")
			case FrameAncestors:
				p.Warnings = append(p.Warnings, "The Content Security Policy directive 'frame-ancestors' is ignored when delivered via a <meta> element.")
			case Sandbox:
				p.Warnings = append(p.Warnings, "The Content Security Policy directive 'sandbox' is ignored when delivered via a <meta> element.")
			}
		}
	}
	return ps
}

// capValue cuts a header value to MaxValueLen at a separator.
func capValue(v string) string {
	if len(v) <= MaxValueLen {
		return v
	}
	v = v[:MaxValueLen]
	if i := strings.LastIndexAny(v, ";,"); i >= 0 {
		return v[:i]
	}
	return ""
}

func isASCIIWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func trimWS(s string) string {
	i, j := 0, len(s)
	for i < j && isASCIIWS(s[i]) {
		i++
	}
	for j > i && isASCIIWS(s[j-1]) {
		j--
	}
	return s[i:j]
}

// fieldsWS splits on ASCII whitespace, at most max+1 tokens (the caller
// drops the extra one).
func fieldsWS(s string, max int) []string {
	var out []string
	for i := 0; i < len(s); {
		for i < len(s) && isASCIIWS(s[i]) {
			i++
		}
		j := i
		for j < len(s) && !isASCIIWS(s[j]) {
			j++
		}
		if j > i {
			out = append(out, s[i:j])
			if len(out) > max {
				return out
			}
		}
		i = j
	}
	return out
}

func validDirectiveName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// parsePolicy implements "parse a serialized CSP" for one policy.
func parsePolicy(s string, disp Disposition, from Origin, self Self) *Policy {
	raw := trimWS(s)
	if raw == "" {
		return nil
	}
	p := &Policy{Raw: raw, Disposition: disp, Origin: from, Self: self, dirs: map[string]*directive{}}
	n := 0
	for rest := raw; rest != ""; {
		tok := rest
		if i := strings.IndexByte(rest, ';'); i >= 0 {
			tok, rest = rest[:i], rest[i+1:]
		} else {
			rest = ""
		}
		tok = trimWS(tok)
		if tok == "" {
			continue
		}
		if !isASCII(tok) {
			// CSP3 "parse a serialized CSP": a non-ASCII token is skipped
			// whole (it is not even a duplicate of a later directive)
			name, _, _ := strings.Cut(tok, " ")
			p.Warnings = append(p.Warnings, "The value for the Content Security Policy directive '"+clip(asciiLower(name), 64)+"' contains one or more invalid characters. Non-whitespace characters outside ASCII 0x21-0x7E must be percent-encoded, as described in RFC 3986, section 2.1: http://tools.ietf.org/html/rfc3986#section-2.1.")
			continue
		}
		if n++; n > MaxDirectives {
			p.Warnings = append(p.Warnings, "Too many Content Security Policy directives; the rest are ignored.")
			break
		}
		name := tok
		val := ""
		for i := 0; i < len(tok); i++ {
			if isASCIIWS(tok[i]) {
				name, val = tok[:i], tok[i:]
				break
			}
		}
		name = asciiLower(name)
		if !validDirectiveName(name) {
			p.Warnings = append(p.Warnings, "The Content-Security-Policy directive name '"+clip(name, 64)+"' contains one or more invalid characters. Only ASCII alphanumeric characters or dashes '-' are allowed in directive names.")
			continue
		}
		if p.dirs[name] != nil {
			p.Warnings = append(p.Warnings, "Ignoring duplicate Content-Security-Policy directive '"+name+"'.")
			continue
		}
		if !knownDirectives[name] {
			p.Warnings = append(p.Warnings, "Unrecognized Content-Security-Policy directive '"+clip(name, 64)+"'.")
			continue
		}
		vals := fieldsWS(val, MaxSources)
		if len(vals) > MaxSources {
			vals = vals[:MaxSources]
		}
		d := &directive{name: name, text: tok, value: vals}
		if isSourceListDirective(name) {
			d.list = parseSourceList(vals, p, name)
		}
		p.dirs[name] = d
	}
	p.Warnings = append(p.Warnings, TrustedTypesWarnings(p)...)
	return p
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func isSourceListDirective(name string) bool {
	switch name {
	case DefaultSrc, ScriptSrc, ScriptSrcElem, ScriptSrcAttr, StyleSrc, StyleSrcElem, StyleSrcAttr,
		ImgSrc, FontSrc, MediaSrc, ObjectSrc, FrameSrc, ChildSrc, WorkerSrc, ConnectSrc, ManifestSrc,
		PrefetchSrc, BaseURI, FormAction, FrameAncestors, NavigateTo, FencedFrameSrc:
		return true
	}
	return false
}

// parseSourceList parses the tokens of a source-list directive.
func parseSourceList(toks []string, p *Policy, dir string) *sourceList {
	l := &sourceList{}
	sawNone := false
	valid := 0
	for _, t := range toks {
		lt := asciiLower(t)
		if kw, ok := keywords[lt]; ok {
			switch kw {
			case kwNone:
				sawNone = true
				continue
			case kwSelf:
				l.self = true
			case kwUnsafeInline:
				l.unsafeInline = true
			case kwUnsafeEval:
				l.unsafeEval = true
			case kwWasmUnsafeEval:
				l.wasmUnsafeEval = true
			case kwStrictDynamic:
				l.strictDynamic = true
			case kwUnsafeHashes:
				l.unsafeHashes = true
			case kwReportSample:
				l.reportSample = true
			case kwUnsafeAllowRedirects:
				l.unsafeAllowRedirects = true
			case kwInlineSpeculationRules:
				l.inlineSpecRul = true
			}
			valid++
			continue
		}
		if strings.HasPrefix(lt, "'nonce-") && strings.HasSuffix(lt, "'") && len(t) > len("'nonce-'") {
			v := t[len("'nonce-") : len(t)-1]
			if validBase64Value(v) {
				l.nonces = append(l.nonces, v)
				valid++
				continue
			}
		}
		if h, ok := parseHashSource(t); ok {
			l.hashes = append(l.hashes, h)
			valid++
			continue
		}
		if strings.HasPrefix(t, "'") {
			p.Warnings = append(p.Warnings, "The source list for the Content Security Policy directive '"+dir+"' contains an invalid source: '"+clip(t, 128)+"'. It will be ignored.")
			continue
		}
		if hs, ok := parseHostSource(t); ok {
			l.hosts = append(l.hosts, hs)
			valid++
			continue
		}
		p.Warnings = append(p.Warnings, "The source list for the Content Security Policy directive '"+dir+"' contains an invalid source: '"+clip(t, 128)+"'. It will be ignored.")
	}
	if sawNone && valid > 0 {
		p.Warnings = append(p.Warnings, "The Content-Security-Policy directive '"+dir+"' contains the keyword 'none' alongside with other source expressions. The keyword 'none' must be the only source expression in the directive value, otherwise it is ignored.")
	}
	l.none = valid == 0
	return l
}

// validBase64Value checks CSP3's base64-value grammar.
func validBase64Value(v string) bool {
	if v == "" {
		return false
	}
	pad := 0
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '=':
			pad++
		case pad > 0:
			return false
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '+', c == '/', c == '-', c == '_':
		default:
			return false
		}
	}
	return pad <= 2 && pad < len(v)
}

func parseHashSource(t string) (hashSource, bool) {
	lt := asciiLower(t)
	if !strings.HasPrefix(lt, "'sha") || !strings.HasSuffix(lt, "'") || len(t) < 10 {
		return hashSource{}, false
	}
	var alg HashAlg
	var size int
	switch lt[1:8] {
	case "sha256-":
		alg, size = SHA256, 32
	case "sha384-":
		alg, size = SHA384, 48
	case "sha512-":
		alg, size = SHA512, 64
	default:
		return hashSource{}, false
	}
	v := t[8 : len(t)-1]
	if !validBase64Value(v) {
		return hashSource{}, false
	}
	d, ok := decodeB64(v)
	if !ok || len(d) != size {
		return hashSource{}, false
	}
	return hashSource{alg: alg, digest: d}, true
}

// decodeB64 decodes base64 or base64url, padded or not.
func decodeB64(v string) ([]byte, bool) {
	s := strings.TrimRight(v, "=")
	s = strings.Map(func(r rune) rune {
		switch r {
		case '-':
			return '+'
		case '_':
			return '/'
		}
		return r
	}, s)
	d, err := base64.RawStdEncoding.DecodeString(s)
	return d, err == nil
}

func validScheme(s string) bool {
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// parseHostSource parses "*", a scheme-source or a host-source.
func parseHostSource(t string) (hostSource, bool) {
	for i := 0; i < len(t); i++ {
		if t[i] >= 0x80 {
			return hostSource{}, false // the grammar is ASCII (non-ASCII must be percent-encoded)
		}
	}
	s := asciiLower(t)
	if s == "*" {
		return hostSource{star: true}, true
	}
	if strings.HasSuffix(s, ":") && !strings.Contains(s, "/") {
		sc := strings.TrimSuffix(s, ":")
		if !validScheme(sc) {
			return hostSource{}, false
		}
		return hostSource{scheme: sc, schemeOK: true}, true
	}
	var hs hostSource
	rest := s
	if i := strings.Index(rest, "://"); i >= 0 {
		hs.scheme = rest[:i]
		if !validScheme(hs.scheme) {
			return hostSource{}, false
		}
		rest = rest[i+3:]
	}
	// the path keeps its original case
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		off := len(t) - len(rest)
		rawPath := t[off+i:]
		rest = rest[:i]
		if strings.ContainsAny(rawPath, ";,") {
			return hostSource{}, false
		}
		if dp, err := url.PathUnescape(rawPath); err == nil {
			hs.path = dp
		} else {
			hs.path = rawPath
		}
	}
	host := rest
	if strings.HasPrefix(host, "[") {
		return hostSource{}, false // IPv6 literals are not valid host-sources
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host, hs.port = host[:i], host[i+1:]
		if hs.port != "*" && !allDigits(hs.port) {
			return hostSource{}, false
		}
		if hs.port != "*" {
			hs.port = strings.TrimLeft(hs.port, "0")
			if hs.port == "" {
				hs.port = "0"
			}
			if len(hs.port) > 5 {
				return hostSource{}, false
			}
		}
	}
	if !validHostPart(host) {
		return hostSource{}, false
	}
	hs.host = host
	return hs, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validHostPart: "*" / [ "*." ] 1*host-char *( "." 1*host-char ) [ "." ]
func validHostPart(h string) bool {
	if h == "*" {
		return true
	}
	h = strings.TrimPrefix(h, "*.")
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// asciiLower lowers ASCII letters only (the length never changes, unlike
// strings.ToLower on non-ASCII or invalid UTF-8).
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'A' && c <= 'Z' {
					b[j] = c + 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
