package csp

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"net/url"
	"strings"
)

// List is a CSP list (the policies of a document or worker). The zero
// value and nil are empty lists. Lists are immutable: With returns a new
// list.
type List struct {
	policies []*Policy
}

// NewList returns a list of the given policies (at most MaxPolicies).
func NewList(ps ...*Policy) *List {
	return (*List)(nil).With(ps...)
}

// With returns a new list with ps appended (at most MaxPolicies in all;
// nil policies are skipped). l itself is unchanged.
func (l *List) With(ps ...*Policy) *List {
	n := &List{}
	if l != nil {
		n.policies = append(n.policies, l.policies...)
	}
	for _, p := range ps {
		if p != nil && len(n.policies) < MaxPolicies {
			n.policies = append(n.policies, p)
		}
	}
	return n
}

// Policies returns the policies (do not modify).
func (l *List) Policies() []*Policy {
	if l == nil {
		return nil
	}
	return l.policies
}

// Empty reports whether the list has no policy.
func (l *List) Empty() bool { return l == nil || len(l.policies) == 0 }

// Raw returns the serialized enforced and report-only policies (the
// shape of webapi.CSPPolicyHost).
func (l *List) Raw() (enforced, reportOnly []string) {
	for _, p := range l.Policies() {
		if p.Disposition == Report {
			reportOnly = append(reportOnly, p.Raw)
		} else {
			enforced = append(enforced, p.Raw)
		}
	}
	return
}

// Kind classifies a violation for its console message.
type Kind uint8

const (
	KindRequest       Kind = iota // a fetch blocked by a fetch directive (or base-uri, form-action)
	KindInline                    // inline <script>
	KindHandler                   // event handler content attribute
	KindStyle                     // inline <style> or style attribute
	KindJavaScriptURL             // javascript: navigation
	KindEval                      // eval, Function, string timers
	KindWasmEval                  // WebAssembly compilation
	KindTTPolicy                  // trusted-types: createPolicy refused (trustedtypes.go)
	KindTTSink                    // require-trusted-types-for: a plain string reached a sink
)

// Violation is one policy's objection (CSP3 §2.4).
type Violation struct {
	Policy *Policy
	Kind   Kind
	// EffectiveDirective is the directive being enforced (e.g.
	// "script-src-elem"); Directive the one actually used after the
	// fallback chain (e.g. "default-src").
	EffectiveDirective string
	Directive          string
	// DirectiveText is the used directive as delivered ("img-src 'none'").
	DirectiveText string
	// URL is the blocked URL of a request violation.
	URL *url.URL
	// BlockedURI is "inline", "eval", "wasm-eval" or the URL stripped for
	// reports (CSP3 §5.4).
	BlockedURI string
	// Sample is the first 40 characters of the inline source when the
	// directive has 'report-sample'.
	Sample string
	// ReportOnly: the policy is report-only (the action was not blocked
	// by it).
	ReportOnly bool
	// hash of the inline source for the console message
	hash string
	// listHasHashOrNonce: the source list has a hash or nonce (console
	// note that 'unsafe-inline' is ignored)
	listHasHashOrNonce bool
	strictDynamic      bool
	redirected         bool
	// Trusted Types (trustedtypes.go): the policy name or sink message,
	// and whether a policy name was refused as a duplicate
	detail      string
	ttDuplicate bool
}

// Result is the outcome of a check.
type Result struct {
	// Allowed is false when an enforced policy blocks the action.
	Allowed bool
	// Violations lists every policy (enforced or report-only) the action
	// violates, in list order; report them all.
	Violations []Violation
}

func (r *Result) add(v Violation) {
	if !v.ReportOnly {
		r.Allowed = false
	}
	r.Violations = append(r.Violations, v)
}

// fallbackList is CSP3 §6.8.3 "Get the directive fallback list".
func fallbackList(effective string) []string {
	switch effective {
	case ScriptSrcElem:
		return []string{ScriptSrcElem, ScriptSrc, DefaultSrc}
	case ScriptSrcAttr:
		return []string{ScriptSrcAttr, ScriptSrc, DefaultSrc}
	case StyleSrcElem:
		return []string{StyleSrcElem, StyleSrc, DefaultSrc}
	case StyleSrcAttr:
		return []string{StyleSrcAttr, StyleSrc, DefaultSrc}
	case WorkerSrc:
		return []string{WorkerSrc, ChildSrc, ScriptSrc, DefaultSrc}
	case ConnectSrc, ManifestSrc, ObjectSrc, ImgSrc, MediaSrc, FontSrc, PrefetchSrc, ChildSrc:
		return []string{effective, DefaultSrc}
	case FrameSrc:
		return []string{FrameSrc, ChildSrc, DefaultSrc}
	case FencedFrameSrc:
		return []string{FencedFrameSrc, FrameSrc, ChildSrc, DefaultSrc}
	case ScriptSrc, StyleSrc:
		return []string{effective, DefaultSrc}
	}
	return []string{effective} // base-uri, form-action, navigate-to: no fallback
}

// governing returns the directive of p that governs effective.
func (p *Policy) governing(effective string) *directive {
	for _, name := range fallbackList(effective) {
		if d := p.dirs[name]; d != nil && d.list != nil {
			return d
		}
	}
	return nil
}

// DirectiveForDestination maps a Fetch request destination to its
// effective directive (CSP3 §6.8.1; "" is connect-src). Navigation
// destinations map to frame-src; destinations no fetch directive
// governs (report, document) return "".
func DirectiveForDestination(dest string) string {
	switch dest {
	case "", "empty":
		return ConnectSrc
	case "manifest":
		return ManifestSrc
	case "object", "embed":
		return ObjectSrc
	case "frame", "iframe":
		return FrameSrc
	case "fencedframe":
		return FencedFrameSrc
	case "audio", "track", "video", "media":
		return MediaSrc
	case "font":
		return FontSrc
	case "image":
		return ImgSrc
	case "style":
		return StyleSrcElem
	case "script", "xslt", "audioworklet", "paintworklet":
		return ScriptSrcElem
	case "serviceworker", "sharedworker", "worker":
		return WorkerSrc
	case "json":
		return ConnectSrc
	}
	return ""
}

// Request describes a fetch for CheckRequest.
type Request struct {
	// Directive is the effective directive (DirectiveForDestination,
	// or BaseURI / FormAction / NavigateTo).
	Directive string
	URL       *url.URL
	// Redirected: URL is the target of a redirect (host-source paths
	// are ignored, CSP3 §6.7.2.8 step 6).
	Redirected bool
	// Nonce is the element's nonce (scripts, style sheets; "" if none
	// or the element is not nonceable).
	Nonce string
	// Integrity is the element's integrity metadata (scripts).
	Integrity string
	// ParserInserted: a parser-inserted script ('strict-dynamic').
	ParserInserted bool
}

// CheckRequest runs the pre-request (and per-redirect) check of every
// policy (CSP3 §4.1.2 "Should request be blocked by Content Security
// Policy?").
func (l *List) CheckRequest(r Request) Result {
	res := Result{Allowed: true}
	if l.Empty() || r.URL == nil || r.Directive == "" {
		return res
	}
	scriptLike := r.Directive == ScriptSrcElem || r.Directive == WorkerSrc
	for _, p := range l.policies {
		d := p.governing(r.Directive)
		if d == nil {
			continue
		}
		lst := d.list
		if scriptLike && (d.name == ScriptSrcElem || d.name == ScriptSrc || d.name == DefaultSrc) {
			if r.Nonce != "" && lst.matchNonce(r.Nonce) {
				continue
			}
			if lst.matchIntegrity(r.Integrity) {
				continue
			}
			if lst.strictDynamic {
				if !r.ParserInserted {
					continue
				}
				res.add(p.requestViolation(r, d))
				continue
			}
		}
		if r.Directive == StyleSrcElem && (d.name == StyleSrcElem || d.name == StyleSrc || d.name == DefaultSrc) {
			if r.Nonce != "" && lst.matchNonce(r.Nonce) {
				continue
			}
		}
		if lst.matchURL(r.URL, p.Self, r.Redirected) {
			continue
		}
		res.add(p.requestViolation(r, d))
	}
	return res
}

func (p *Policy) requestViolation(r Request, d *directive) Violation {
	return Violation{
		Policy: p, Kind: KindRequest, EffectiveDirective: r.Directive, Directive: d.name,
		DirectiveText: d.text, URL: r.URL, BlockedURI: stripForDirective(r.URL, r.Directive, p.Self),
		ReportOnly: p.Disposition == Report, strictDynamic: d.list.strictDynamic, redirected: r.Redirected,
	}
}

// InlineKind is the type of an inline check (CSP3 §6.7.3.3 "type").
type InlineKind uint8

const (
	InlineScript     InlineKind = iota // <script> element contents
	InlineScriptAttr                   // event handler content attribute
	InlineStyle                        // <style> element contents
	InlineStyleAttr                    // style attribute
	InlineNavigation                   // javascript: URL
)

func (k InlineKind) effective() string {
	switch k {
	case InlineScriptAttr:
		return ScriptSrcAttr
	case InlineStyle:
		return StyleSrcElem
	case InlineStyleAttr:
		return StyleSrcAttr
	}
	return ScriptSrcElem
}

func (k InlineKind) script() bool {
	return k == InlineScript || k == InlineScriptAttr || k == InlineNavigation
}

// CheckInline implements CSP3 §6.7.3.3 "Should element's inline type
// behavior be blocked by Content Security Policy?" (and the javascript:
// navigation check): nonce is the element's nonce (InlineScript and
// InlineStyle only; "" if none or not nonceable), source the inline text
// (for InlineNavigation the whole javascript: URL).
func (l *List) CheckInline(kind InlineKind, nonce, source string) Result {
	return l.checkInline(kind, nonce, source, true)
}

// CheckInlineScript is CheckInline(InlineScript, ...) for a script
// element: a script that is not parser-inserted is also allowed by
// 'strict-dynamic' (Chromium's behaviour, which WPT's strict-dynamic
// tests expect).
func (l *List) CheckInlineScript(nonce, source string, parserInserted bool) Result {
	return l.checkInline(InlineScript, nonce, source, parserInserted)
}

// HeaderDelivered reports whether the list has a policy delivered in a
// header (either disposition): HTML then hides element nonces from the
// content attribute.
func (l *List) HeaderDelivered() bool {
	for _, p := range l.Policies() {
		if p.Origin == FromHeader {
			return true
		}
	}
	return false
}

func (l *List) checkInline(kind InlineKind, nonce, source string, parserInserted bool) Result {
	res := Result{Allowed: true}
	if l.Empty() {
		return res
	}
	eff := kind.effective()
	var hashes [3]string // lazily computed base64 digests
	for _, p := range l.policies {
		d := p.governing(eff)
		if d == nil {
			continue
		}
		if d.list.matchInline(kind, nonce, source, &hashes) {
			continue
		}
		if kind == InlineScript && !parserInserted && d.list.strictDynamic {
			continue
		}
		v := Violation{
			Policy: p, Kind: kindOfInline(kind), EffectiveDirective: eff, Directive: d.name,
			DirectiveText: d.text, BlockedURI: "inline", ReportOnly: p.Disposition == Report,
			listHasHashOrNonce: len(d.list.nonces) > 0 || len(d.list.hashes) > 0,
			strictDynamic:      d.list.strictDynamic,
		}
		if kind == InlineNavigation {
			v.BlockedURI = "inline"
		}
		if d.list.reportSample {
			v.Sample = firstChars(source, 40)
		}
		if hashes[0] == "" {
			hashes[0] = digestB64(SHA256, source)
		}
		v.hash = "sha256-" + hashes[0]
		res.add(v)
	}
	return res
}

func kindOfInline(k InlineKind) Kind {
	switch k {
	case InlineScriptAttr:
		return KindHandler
	case InlineStyle, InlineStyleAttr:
		return KindStyle
	case InlineNavigation:
		return KindJavaScriptURL
	}
	return KindInline
}

// CheckEval implements EnsureCSPDoesNotBlockStringCompilation (eval,
// the Function constructors, string timers); sample is the source
// (reported when the directive has 'report-sample').
func (l *List) CheckEval(sample string) Result {
	return l.checkEvalLike(KindEval, sample)
}

// CheckWasmEval implements EnsureCSPDoesNotBlockWasmByteCompilation
// ('unsafe-eval' or 'wasm-unsafe-eval').
func (l *List) CheckWasmEval() Result {
	return l.checkEvalLike(KindWasmEval, "")
}

func (l *List) checkEvalLike(kind Kind, sample string) Result {
	res := Result{Allowed: true}
	for _, p := range l.Policies() {
		d := p.dirs[ScriptSrc]
		if d == nil || d.list == nil {
			d = p.dirs[DefaultSrc]
		}
		if d == nil || d.list == nil {
			continue
		}
		if d.list.unsafeEval || kind == KindWasmEval && d.list.wasmUnsafeEval {
			continue
		}
		v := Violation{Policy: p, Kind: kind, EffectiveDirective: ScriptSrc, Directive: d.name,
			DirectiveText: d.text, BlockedURI: "eval", ReportOnly: p.Disposition == Report}
		if kind == KindWasmEval {
			v.BlockedURI = "wasm-eval"
		}
		if d.list.reportSample {
			v.Sample = firstChars(sample, 40)
		}
		res.add(v)
	}
	return res
}

// AllowsEval reports whether string compilation is allowed, without
// violations (for code that only needs the answer, e.g. a preflight).
func (l *List) AllowsEval() bool { return l.CheckEval("").Allowed }

// SandboxTokens returns the value tokens of the sandbox directive of each
// enforced header policy that has one (CSP3 §6.3.2; meta policies cannot
// carry it, report-only ones are ignored as in Chromium). Every returned
// token list turns sandboxing on; the allow-* tokens of all lists must
// be intersected.
func (l *List) SandboxTokens() [][]string {
	var out [][]string
	for _, p := range l.Policies() {
		if p.Disposition != Enforce || p.Origin != FromHeader {
			continue
		}
		if d := p.dirs[Sandbox]; d != nil {
			out = append(out, d.value)
		}
	}
	return out
}

// UpgradeInsecureRequests reports whether an enforced policy has
// upgrade-insecure-requests (CSP Upgrade Insecure Requests §3.2).
func (l *List) UpgradeInsecureRequests() bool {
	for _, p := range l.Policies() {
		if p.Disposition == Enforce && p.dirs[UpgradeInsec] != nil {
			return true
		}
	}
	return false
}

// Has reports whether any policy (of either disposition) has directive
// name.
func (l *List) Has(name string) bool {
	for _, p := range l.Policies() {
		if p.dirs[name] != nil {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Matching

func (l *sourceList) matchNonce(nonce string) bool {
	if nonce == "" {
		return false
	}
	for _, n := range l.nonces {
		if n == nonce {
			return true
		}
	}
	return false
}

// matchIntegrity implements CSP3 §6.1.11.1 step 1.2 (external scripts
// allowed by hash): the integrity metadata must be non-empty and each of
// its (well-formed) hashes must match a hash-source.
func (l *sourceList) matchIntegrity(integrity string) bool {
	if len(l.hashes) == 0 || integrity == "" {
		return false
	}
	n := 0
	for _, tok := range fieldsWS(integrity, 32) {
		if i := strings.IndexByte(tok, '?'); i >= 0 {
			tok = tok[:i]
		}
		i := strings.IndexByte(tok, '-')
		if i < 0 {
			continue
		}
		var alg HashAlg
		switch strings.ToLower(tok[:i]) {
		case "sha256":
			alg = SHA256
		case "sha384":
			alg = SHA384
		case "sha512":
			alg = SHA512
		default:
			continue
		}
		d, ok := decodeB64(tok[i+1:])
		if !ok {
			return false
		}
		n++
		found := false
		for _, h := range l.hashes {
			if h.alg == alg && bytes.Equal(h.digest, d) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return n > 0
}

// matchInline implements "Does element match source list for type and
// source?".
func (l *sourceList) matchInline(kind InlineKind, nonce, source string, cache *[3]string) bool {
	if l.allowsAllInline(kind) {
		return true
	}
	if (kind == InlineScript || kind == InlineStyle) && l.matchNonce(nonce) {
		return true
	}
	if len(l.hashes) > 0 && (kind == InlineScript || kind == InlineStyle || l.unsafeHashes) {
		for _, h := range l.hashes {
			i := int(h.alg) - 1
			if cache[i] == "" {
				cache[i] = digestB64(h.alg, source)
			}
			if d, ok := decodeB64(cache[i]); ok && bytes.Equal(d, h.digest) {
				return true
			}
		}
	}
	return false
}

// allowsAllInline implements CSP3 §6.7.3.2.
func (l *sourceList) allowsAllInline(kind InlineKind) bool {
	if !l.unsafeInline {
		return false
	}
	if len(l.nonces) > 0 || len(l.hashes) > 0 {
		return false
	}
	if kind.script() && l.strictDynamic {
		return false
	}
	return true
}

func digestB64(alg HashAlg, s string) string {
	var sum []byte
	switch alg {
	case SHA384:
		h := sha512.Sum384([]byte(s))
		sum = h[:]
	case SHA512:
		h := sha512.Sum512([]byte(s))
		sum = h[:]
	default:
		h := sha256.Sum256([]byte(s))
		sum = h[:]
	}
	return base64.StdEncoding.EncodeToString(sum)
}

// matchURL implements CSP3 §6.7.2.5 "Does url match source list in origin
// with redirect count?".
func (l *sourceList) matchURL(u *url.URL, self Self, redirected bool) bool {
	if l.none {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if l.self && matchSelf(u, scheme, self) {
		return true
	}
	for i := range l.hosts {
		if l.hosts[i].match(u, scheme, self, redirected) {
			return true
		}
	}
	return false
}

func urlHostPort(u *url.URL, scheme string) (host, port string) {
	host = strings.ToLower(u.Hostname())
	port = u.Port()
	if port == DefaultPort(scheme) {
		port = ""
	}
	return
}

// matchSelf implements the 'self' step of CSP3 §6.7.2.7.
func matchSelf(u *url.URL, scheme string, self Self) bool {
	if self.Scheme == "" {
		return false
	}
	host, port := urlHostPort(u, scheme)
	if scheme == self.Scheme && host == self.Host && port == self.Port {
		return true
	}
	if host == "" || host != self.Host {
		return false
	}
	// same port, or both the default port of their scheme (ports are
	// normalized to "" when default)
	if self.Port != port {
		return false
	}
	if scheme == "https" || scheme == "wss" {
		return true
	}
	return self.Scheme == "http" && (scheme == "http" || scheme == "ws")
}

// schemePartMatch implements CSP3 §6.7.2.9 (A is the expression's).
func schemePartMatch(a, b string) bool {
	switch {
	case a == b:
		return true
	case a == "http":
		return b == "https"
	case a == "ws":
		return b == "wss" || b == "http" || b == "https"
	case a == "wss":
		return b == "https"
	}
	return false
}

func (hs *hostSource) match(u *url.URL, scheme string, self Self, redirected bool) bool {
	if hs.star {
		// Chromium: network schemes and the protected resource's own scheme
		switch scheme {
		case "http", "https", "ws", "wss":
			return true
		}
		return self.Scheme != "" && scheme == self.Scheme
	}
	if hs.schemeOK {
		return schemePartMatch(hs.scheme, scheme)
	}
	host, port := urlHostPort(u, scheme)
	if host == "" {
		return false
	}
	if hs.scheme != "" {
		if !schemePartMatch(hs.scheme, scheme) {
			return false
		}
	} else {
		if self.Scheme == "" || !schemePartMatch(self.Scheme, scheme) {
			return false
		}
	}
	// host-part
	switch {
	case hs.host == "*":
	case strings.HasPrefix(hs.host, "*."):
		suf := strings.TrimSuffix(hs.host[1:], ".")
		h := strings.TrimSuffix(host, ".")
		if !strings.HasSuffix(h, suf) || len(h) <= len(suf) {
			return false
		}
	default:
		if strings.TrimSuffix(hs.host, ".") != strings.TrimSuffix(host, ".") {
			return false
		}
	}
	// port-part (CSP3 §6.7.2.10 plus Chromium's 80 -> 443 upgrade)
	switch hs.port {
	case "*":
	case "":
		if port != "" {
			// an explicit non-default port only matches an explicit pattern
			return false
		}
	default:
		up := port
		if up == "" {
			up = DefaultPort(scheme)
		}
		if hs.port != up && !(hs.port == "80" && up == "443" && (scheme == "https" || scheme == "wss")) {
			return false
		}
	}
	// path-part
	if hs.path != "" && !redirected {
		p := u.Path // already percent-decoded by net/url
		if p == "" {
			p = "/"
		}
		if strings.HasSuffix(hs.path, "/") {
			if !strings.HasPrefix(p, hs.path) {
				return false
			}
		} else if p != hs.path {
			return false
		}
	}
	return true
}

// stripForDirective is StripURL, except that cross-origin frame-src and
// object-src URLs are reduced to their origin, as Chromium does
// (crbug.com/633306: navigations in frames may have been redirected).
func stripForDirective(u *url.URL, directive string, self Self) string {
	if u == nil || (directive != FrameSrc && directive != ObjectSrc) {
		return StripURL(u)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return StripURL(u)
	}
	o := SelfOf(u)
	if self.Scheme != "" && o == self {
		return StripURL(u)
	}
	h := o.Host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if o.Port != "" {
		h += ":" + o.Port
	}
	return o.Scheme + "://" + h
}

// StripURL implements CSP3 §5.4 "Strip URL for use in reports": a URL
// whose scheme is not http(s) or ws(s) reports its scheme only (Chromium
// keeps WebSocket URLs, as the URL standard now maps them to http(s));
// otherwise the fragment and credentials are removed.
func StripURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return strings.ToLower(u.Scheme)
	}
	c := *u
	c.Fragment, c.RawFragment, c.User = "", "", nil
	return c.String()
}

func firstChars(s string, n int) string {
	i := 0
	for k := range s {
		if i == n {
			return s[:k]
		}
		i++
	}
	return s
}
