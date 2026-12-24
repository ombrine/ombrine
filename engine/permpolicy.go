package engine

import (
	"net/http"
	"net/url"
	"strings"

	"browser/dom"
	"browser/internal/origin"
	"browser/netload"
)

// Permissions Policy for the powerful capture features (camera,
// microphone, display-capture), as in the W3C Permissions Policy spec and
// Chromium. Owner: PERM-UI (videoconferencing design, seat 14).
//
// Every one of these features has the default allowlist 'self': a
// top-level document may use it, a same-origin frame inherits it, and a
// cross-origin frame needs allow="camera" (or microphone,
// display-capture) on its frame element, at every level of nesting. The
// Permissions-Policy response header of a document restricts it further
// (and what it delegates to its frames: a feature disabled in a document
// is disabled in all its descendants).
//
//   - Header: a Structured Field dictionary (RFC 8941) of feature =
//     allowlist, where the allowlist is an inner list of the token self,
//     the token * and origin strings, or a single such item:
//     Permissions-Policy: camera=(), microphone=(self "https://a.example")
//     All header fields are joined with commas (RFC 9110 field
//     combination). A field that does not parse invalidates the whole
//     policy (Chromium ignores it and logs a console error); unknown
//     features and members are ignored. The legacy Feature-Policy header
//     is not supported.
//   - allow attribute: semicolon-separated directives "feature
//     allowlist", the allowlist being *, 'self', 'src', 'none' and
//     origin URLs; an empty allowlist means 'src' (the frame's declared
//     origin: its src URL's origin, the parent's origin for srcdoc and
//     about:blank). The first directive of a feature wins.
//
// The container policy is read from the frame element when the check runs
// (Chromium snapshots it at navigation time); only the parent document,
// which already holds the feature, can change it, so this never enables
// a feature its ancestors do not have.

// permFeature is a policy-controlled capture feature.
type permFeature uint8

const (
	featCamera permFeature = iota
	featMicrophone
	featDisplayCapture
	// featAutoplay ("autoplay", default allowlist 'self') gates whether a
	// frame may use an ancestor's user activation for autoplay and
	// AudioContext (engine/media.go HasStickyActivation; security review
	// 3, M5). It is never requested through capture.
	featAutoplay
	// featPKCreate and featPKGet ("publickey-credentials-create" and
	// "-get", default allowlist 'self') gate WebAuthn in cross-origin
	// frames (passkey.go). They are never requested through capture.
	featPKCreate
	featPKGet
	// featCrossOriginIsolated ("cross-origin-isolated", default
	// allowlist 'self') gates a document's crossOriginIsolated in a
	// cross-origin isolated page (coi.go). Never requested through
	// capture.
	featCrossOriginIsolated
	numPermFeatures
)

var permFeatureNames = [numPermFeatures]string{"camera", "microphone", "display-capture", "autoplay", "publickey-credentials-create", "publickey-credentials-get", "cross-origin-isolated"}

func (f permFeature) String() string {
	if f < numPermFeatures {
		return permFeatureNames[f]
	}
	return ""
}

func permFeatureByName(name string) (permFeature, bool) {
	for i, n := range permFeatureNames {
		if n == name {
			return permFeature(i), true
		}
	}
	return 0, false
}

// Bounds for hostile headers and attributes.
const (
	maxPPHeaderBytes = 32 << 10 // joined header fields
	maxPPMembers     = 256      // dictionary members / allow directives
	maxPPItems       = 64       // allowlist entries per feature
	maxPPDepth       = 64       // frame nesting walked
)

// allowlist is one feature's declared allowlist.
type allowlist struct {
	declared bool
	all      bool // *
	self     bool // the document's own origin (header 'self'/self, attribute 'self')
	src      bool // the frame's declared origin (attribute 'src')
	origins  []origin.Origin
}

// matches reports whether o is in the allowlist; self is the origin
// 'self' stands for and src the origin 'src' stands for.
func (a *allowlist) matches(o, self, src origin.Origin) bool {
	if !a.declared {
		return false
	}
	if a.all {
		return true
	}
	if o.IsOpaque() {
		return false
	}
	if a.self && o.SameOrigin(self) || a.src && !src.IsZero() && o.SameOrigin(src) {
		return true
	}
	for _, x := range a.origins {
		if o.SameOrigin(x) {
			return true
		}
	}
	return false
}

func (a *allowlist) addOrigin(o origin.Origin) {
	if o.IsOpaque() || len(a.origins) >= maxPPItems {
		return
	}
	a.origins = append(a.origins, o)
}

// permPolicy holds the declared allowlist of each capture feature.
type permPolicy [numPermFeatures]allowlist

// parsePermissionsPolicyHeader parses the Permissions-Policy fields of a
// response. ok is false when the fields do not parse (the policy is then
// ignored, as in Chromium).
func parsePermissionsPolicyHeader(values []string) (pol permPolicy, ok bool) {
	if len(values) == 0 {
		return pol, true
	}
	n := 0
	for _, v := range values {
		n += len(v) + 2
		if n > maxPPHeaderBytes {
			return permPolicy{}, false
		}
	}
	members, ok := parseSFDictionary(strings.Join(values, ", "))
	if !ok {
		return permPolicy{}, false
	}
	for _, m := range members {
		f, known := permFeatureByName(m.key)
		if !known {
			continue
		}
		var a allowlist
		a.declared = true
		for _, it := range m.items {
			switch {
			case it.token && it.val == "*":
				a.all = true
			case it.token && it.val == "self":
				a.self = true
			case it.str:
				if u, err := url.Parse(it.val); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "wss" || u.Scheme == "ws") && u.Host != "" {
					a.addOrigin(origin.FromURL(u))
				}
			}
		}
		pol[f] = a // a repeated key keeps the last value (RFC 8941 4.2.2)
	}
	return pol, true
}

// parseAllowAttribute parses an iframe allow attribute into a container
// policy. Origins must be absolute http(s) URLs (relative ones are
// ignored, as in Chromium).
func parseAllowAttribute(s string) permPolicy {
	var pol permPolicy
	if len(s) > maxPPHeaderBytes {
		s = s[:maxPPHeaderBytes]
	}
	for i, dir := range strings.Split(s, ";") {
		if i >= maxPPMembers {
			break
		}
		toks := strings.FieldsFunc(dir, isHTMLSpace)
		if len(toks) == 0 {
			continue
		}
		f, ok := permFeatureByName(toks[0])
		if !ok || pol[f].declared {
			continue
		}
		a := allowlist{declared: true}
		if len(toks) == 1 {
			a.src = true
		}
		none := false
		for j, t := range toks[1:] {
			if j >= maxPPItems {
				break
			}
			switch strings.ToLower(t) {
			case "*":
				a.all = true
			case "'self'":
				a.self = true
			case "'src'":
				a.src = true
			case "'none'":
				none = true
			default:
				u, err := url.Parse(t)
				if err == nil && u.IsAbs() && u.Host != "" && (strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) {
					a.addOrigin(origin.FromURL(u))
				}
			}
		}
		if none && len(toks) == 2 {
			a = allowlist{declared: true}
		}
		pol[f] = a
	}
	return pol
}

func isHTMLSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
}

// sfItem is a bare item of a Permissions-Policy allowlist.
type sfItem struct {
	val        string
	token, str bool
}

type sfMember struct {
	key   string
	items []sfItem
}

// parseSFDictionary parses an RFC 8941 dictionary, keeping per member the
// items of its value (a single item, or the items of an inner list).
// Parameters are parsed and dropped; integers, decimals, byte sequences
// and booleans are parsed and dropped.
func parseSFDictionary(s string) ([]sfMember, bool) {
	p := sfParser{s: s}
	p.skipSP()
	var out []sfMember
	if p.eof() {
		return nil, true
	}
	for {
		if len(out) >= maxPPMembers {
			return nil, false
		}
		key, ok := p.key()
		if !ok {
			return nil, false
		}
		m := sfMember{key: key}
		if p.peek('=') {
			p.i++
			if p.peek('(') {
				items, ok := p.innerList()
				if !ok {
					return nil, false
				}
				m.items = items
			} else {
				it, ok := p.item()
				if !ok {
					return nil, false
				}
				if it != nil {
					m.items = []sfItem{*it}
				}
				if !p.params() {
					return nil, false
				}
			}
		} else if !p.params() { // boolean true member
			return nil, false
		}
		out = append(out, m)
		p.skipOWS()
		if p.eof() {
			return out, true
		}
		if !p.peek(',') {
			return nil, false
		}
		p.i++
		p.skipOWS()
		if p.eof() {
			return nil, false // trailing comma
		}
	}
}

type sfParser struct {
	s string
	i int
}

func (p *sfParser) eof() bool { return p.i >= len(p.s) }
func (p *sfParser) peek(c byte) bool {
	return p.i < len(p.s) && p.s[p.i] == c
}
func (p *sfParser) skipSP() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}
func (p *sfParser) skipOWS() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func isLCAlpha(c byte) bool { return c >= 'a' && c <= 'z' }
func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isAlpha(c byte) bool   { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isTChar is RFC 9110 tchar.
func isTChar(c byte) bool {
	if isAlpha(c) || isDigit(c) {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func (p *sfParser) key() (string, bool) {
	if p.eof() || !(isLCAlpha(p.s[p.i]) || p.s[p.i] == '*') {
		return "", false
	}
	st := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if !(isLCAlpha(c) || isDigit(c) || c == '_' || c == '-' || c == '.' || c == '*') {
			break
		}
		p.i++
	}
	return p.s[st:p.i], true
}

// innerList parses "(" items ")" params.
func (p *sfParser) innerList() ([]sfItem, bool) {
	p.i++ // (
	var items []sfItem
	for {
		p.skipSP()
		if p.eof() {
			return nil, false
		}
		if p.peek(')') {
			p.i++
			return items, p.params()
		}
		it, ok := p.item()
		if !ok {
			return nil, false
		}
		if !p.params() {
			return nil, false
		}
		if it != nil && len(items) < maxPPItems {
			items = append(items, *it)
		}
		if !p.eof() && p.s[p.i] != ' ' && p.s[p.i] != ')' {
			return nil, false
		}
	}
}

// params parses and drops ;key[=item] parameters.
func (p *sfParser) params() bool {
	for n := 0; p.peek(';'); n++ {
		if n >= maxPPMembers {
			return false
		}
		p.i++
		p.skipSP()
		if _, ok := p.key(); !ok {
			return false
		}
		if p.peek('=') {
			p.i++
			if _, ok := p.item(); !ok {
				return false
			}
		}
	}
	return true
}

// item parses a bare item; it returns nil for kinds the policy ignores
// (numbers, byte sequences, booleans).
func (p *sfParser) item() (*sfItem, bool) {
	if p.eof() {
		return nil, false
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
					return nil, false
				}
				e := p.s[p.i]
				p.i++
				if e != '"' && e != '\\' {
					return nil, false
				}
				b.WriteByte(e)
			case c == '"':
				return &sfItem{val: b.String(), str: true}, true
			case c < 0x20 || c > 0x7e:
				return nil, false
			default:
				b.WriteByte(c)
			}
		}
		return nil, false
	case isAlpha(c) || c == '*':
		st := p.i
		p.i++
		for p.i < len(p.s) && (isTChar(p.s[p.i]) || p.s[p.i] == ':' || p.s[p.i] == '/') {
			p.i++
		}
		return &sfItem{val: p.s[st:p.i], token: true}, true
	case c == '-' || isDigit(c):
		if c == '-' {
			p.i++
		}
		st, dot := p.i, false
		for p.i < len(p.s) && (isDigit(p.s[p.i]) || p.s[p.i] == '.' && !dot) {
			if p.s[p.i] == '.' {
				dot = true
			}
			p.i++
		}
		if p.i == st || p.i-st > 20 || p.s[p.i-1] == '.' {
			return nil, false
		}
		return nil, true
	case c == ':':
		p.i++
		for p.i < len(p.s) && p.s[p.i] != ':' {
			c := p.s[p.i]
			if !(isAlpha(c) || isDigit(c) || c == '+' || c == '/' || c == '=') {
				return nil, false
			}
			p.i++
		}
		if p.eof() {
			return nil, false
		}
		p.i++
		return nil, true
	case c == '?':
		p.i++
		if p.eof() || p.s[p.i] != '0' && p.s[p.i] != '1' {
			return nil, false
		}
		p.i++
		return nil, true
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// Evaluation

// notePermissionsPolicy records the Permissions-Policy header of the
// response a document was loaded from (doc.go loadResponse).
func (ds *docState) notePermissionsPolicy(h http.Header) {
	if ds == nil || h == nil {
		return
	}
	vals := h.Values("Permissions-Policy")
	if len(vals) == 0 {
		return
	}
	pol, ok := parsePermissionsPolicyHeader(vals)
	if !ok {
		ds.p.safely("console", func() {
			ds.h.Console("error", "Error with Permissions-Policy header: Parse of permissions policy failed because of errors reported by structured header parser.")
		})
		return
	}
	ds.p.capt.docPerm(ds).header = &pol
}

// featureEnabled reports whether the document may use f (for its own
// origin).
func (ds *docState) featureEnabled(f permFeature) bool {
	return ds.featureEnabledFor(f, ds.org, 0)
}

// featureEnabledFor is "is feature enabled in document for origin".
func (ds *docState) featureEnabledFor(f permFeature, o origin.Origin, depth int) bool {
	if depth > maxPPDepth || f >= numPermFeatures {
		return false
	}
	if !ds.inheritedEnabled(f, o, depth) {
		return false
	}
	if dp := ds.p.capt.docs[ds]; dp != nil && dp.header != nil && dp.header[f].declared {
		return dp.header[f].matches(o, ds.org, origin.Origin{})
	}
	return o.SameOrigin(ds.org) // default allowlist 'self'
}

// inheritedEnabled is "define an inherited policy for feature in
// container at origin" for ds's frame element.
func (ds *docState) inheritedEnabled(f permFeature, o origin.Origin, depth int) bool {
	par := ds.parent
	if par == nil {
		return true
	}
	return par.containerEnabled(ds.frameEl, f, o, depth)
}

// containerEnabled is the inherited policy for f at origin o of a
// document in the frame element el (nil: none) of par's document.
func (par *docState) containerEnabled(el *dom.Node, f permFeature, o origin.Origin, depth int) bool {
	if !par.featureEnabledFor(f, par.org, depth+1) {
		return false
	}
	// a feature the parent's header declares must list the child's
	// origin too (delegation: camera=(self "https://child.example")); the
	// default allowlist does not apply here (Chromium's
	// GetFeatureValueForOrigin)
	if dp := par.p.capt.docs[par]; dp != nil && dp.header != nil && dp.header[f].declared &&
		!dp.header[f].matches(o, par.org, origin.Origin{}) {
		return false
	}
	if el != nil {
		if v, ok := el.GetAttribute("allow"); ok {
			c := parseAllowAttribute(v)
			if c[f].declared {
				return c[f].matches(o, par.org, par.frameDeclaredOrigin(el))
			}
		}
	}
	return o.SameOrigin(par.org)
}

// declaredOrigin is the origin 'src' stands for in ds's container policy:
// opaque for sandboxed frames without allow-same-origin, the parent's for
// srcdoc and about:blank, else the src URL's origin.
func (ds *docState) declaredOrigin() origin.Origin {
	par, el := ds.parent, ds.frameEl
	if par == nil || el == nil {
		return ds.org
	}
	return par.frameDeclaredOrigin(el)
}

// frameDeclaredOrigin is the declared origin of the frame element el of
// par's document.
func (par *docState) frameDeclaredOrigin(el *dom.Node) origin.Origin {
	if sb := parseSandbox(el); sb.on && !sb.sameOrigin {
		return origin.NewOpaque()
	}
	if el.HasAttribute("srcdoc") {
		return par.org
	}
	src, _ := el.GetAttribute("src")
	src = strings.TrimSpace(src)
	if src == "" {
		return par.org
	}
	u, err := netload.Resolve(par.baseURL(), src)
	if err != nil {
		return origin.NewOpaque()
	}
	if strings.EqualFold(u.Scheme, "about") {
		return par.org
	}
	return origin.FromURL(u)
}
