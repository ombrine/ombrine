package netload

// HTTP authentication (RFC 9110 section 11): the WWW-Authenticate /
// Proxy-Authenticate parser and the Basic (RFC 7617) and Digest (RFC
// 7616) credentials. The session credential store is httpauth_cache.go;
// the loader integration (when to send, retry or prompt) is
// httpauth_fetch.go.
//
// Challenges come from hostile servers: the parser is linear, never
// recurses, and caps the input it reads, the number of challenges and
// parameters and their lengths. Malformed challenges are dropped, never
// guessed at.

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"strings"
	"unicode/utf8"
)

// Parser limits.
const (
	maxAuthHeaderBytes = 16 << 10 // of all challenge header values together
	maxAuthChallenges  = 16
	maxAuthParams      = 32 // per challenge
	maxAuthParamName   = 64
	maxAuthParamValue  = 4 << 10
	maxAuthUserBytes   = 1 << 10 // username or password accepted for sending
)

// AuthChallenge is one challenge of a WWW-Authenticate or
// Proxy-Authenticate header.
type AuthChallenge struct {
	Scheme  string            // lowercased auth-scheme ("basic", "digest", ...)
	Token68 string            // the token68 form, if used instead of parameters
	Params  map[string]string // lowercased parameter names; values unquoted
}

// Realm returns the challenge's realm parameter ("" if none).
func (c AuthChallenge) Realm() string { return c.Params["realm"] }

// ParseAuthChallenges parses the values of WWW-Authenticate (or
// Proxy-Authenticate) header fields. Invalid challenges are skipped:
// unterminated quoted strings, bad characters, repeated parameter names.
// At most maxAuthChallenges challenges are returned, and only the first
// maxAuthHeaderBytes of input are read.
func ParseAuthChallenges(values []string) []AuthChallenge {
	var sb strings.Builder
	for _, v := range values {
		if sb.Len() >= maxAuthHeaderBytes {
			break
		}
		if sb.Len() > 0 {
			sb.WriteString(", ")
		}
		rem := maxAuthHeaderBytes - sb.Len()
		if rem <= 0 {
			break
		}
		sb.WriteString(v[:min(len(v), rem)])
	}
	p := authParser{s: sb.String()}
	var out []AuthChallenge
	for len(out) < maxAuthChallenges {
		p.skipListSep()
		if p.eof() {
			break
		}
		c, ok := p.challenge()
		if ok {
			out = append(out, c)
		} else {
			p.recover()
		}
	}
	return out
}

type authParser struct {
	s string
	i int
}

func (p *authParser) eof() bool { return p.i >= len(p.s) }

func (p *authParser) skipWS() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

// skipListSep skips whitespace and empty list elements.
func (p *authParser) skipListSep() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == ',') {
		p.i++
	}
}

// recover skips to the next top-level comma after a malformed challenge
// (quoted strings are skipped whole, an unterminated one ends the input).
func (p *authParser) recover() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ',':
			return
		case '"':
			p.i++
			for p.i < len(p.s) && p.s[p.i] != '"' {
				if p.s[p.i] == '\\' {
					p.i++
				}
				p.i++
			}
		}
		p.i++
	}
}

func isToken68Byte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~+/", c) >= 0
}

func (p *authParser) token() string {
	j := p.i
	for j < len(p.s) && isTokenByte(p.s[j]) {
		j++
	}
	t := p.s[p.i:j]
	p.i = j
	return t
}

// challenge parses one challenge at p.i (not at a separator).
func (p *authParser) challenge() (AuthChallenge, bool) {
	scheme := p.token()
	if scheme == "" || len(scheme) > maxAuthParamName {
		return AuthChallenge{}, false
	}
	c := AuthChallenge{Scheme: strings.ToLower(scheme)}
	if p.eof() || p.s[p.i] == ',' {
		return c, true
	}
	if p.s[p.i] != ' ' && p.s[p.i] != '\t' {
		return AuthChallenge{}, false
	}
	p.skipWS()
	if p.eof() || p.s[p.i] == ',' {
		return c, true
	}
	// token68: token68 characters, then "=" padding, then the end of the
	// challenge (an auth-param continues with a value after its "=")
	j := p.i
	for j < len(p.s) && isToken68Byte(p.s[j]) {
		j++
	}
	k := j
	for k < len(p.s) && p.s[k] == '=' {
		k++
	}
	e := k
	for e < len(p.s) && (p.s[e] == ' ' || p.s[e] == '\t') {
		e++
	}
	if j > p.i && (e == len(p.s) || p.s[e] == ',') {
		if k-p.i > maxAuthParamValue {
			return AuthChallenge{}, false
		}
		c.Token68 = p.s[p.i:k]
		p.i = e
		return c, true
	}
	// auth-params
	c.Params = map[string]string{}
	for {
		if len(c.Params) >= maxAuthParams {
			return AuthChallenge{}, false
		}
		name := p.token()
		if name == "" || len(name) > maxAuthParamName {
			return AuthChallenge{}, false
		}
		p.skipWS()
		if p.eof() || p.s[p.i] != '=' {
			return AuthChallenge{}, false
		}
		p.i++
		p.skipWS()
		val, ok := p.paramValue()
		if !ok {
			return AuthChallenge{}, false
		}
		key := strings.ToLower(name)
		if _, dup := c.Params[key]; dup {
			return AuthChallenge{}, false // each name at most once (RFC 9110 11.2)
		}
		c.Params[key] = val
		p.skipWS()
		if p.eof() {
			return c, true
		}
		if p.s[p.i] != ',' {
			return AuthChallenge{}, false
		}
		// the comma ends this parameter; what follows is another
		// parameter ("name =") or the next challenge
		save := p.i
		p.skipListSep()
		if p.eof() {
			return c, true
		}
		if !p.paramAhead(p.i) {
			p.i = save
			return c, true
		}
	}
}

// paramAhead reports whether an auth-param ("token BWS =") starts at j.
func (p *authParser) paramAhead(j int) bool {
	k := j
	for k < len(p.s) && isTokenByte(p.s[k]) {
		k++
	}
	if k == j {
		return false
	}
	for k < len(p.s) && (p.s[k] == ' ' || p.s[k] == '\t') {
		k++
	}
	return k < len(p.s) && p.s[k] == '='
}

// paramValue parses a token or a quoted-string.
func (p *authParser) paramValue() (string, bool) {
	if p.eof() {
		return "", false
	}
	if p.s[p.i] != '"' {
		t := p.token()
		return t, t != "" && len(t) <= maxAuthParamValue
	}
	// an invalid string is still scanned to its end, so that parsing
	// resumes after it
	p.i++
	var sb strings.Builder
	bad := false
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return sb.String(), !bad
		case c == '\\':
			p.i++
			if p.eof() {
				return "", false
			}
			c = p.s[p.i]
		}
		if c < 0x20 && c != '\t' || c == 0x7f || sb.Len() >= maxAuthParamValue {
			bad = true
		}
		if !bad {
			sb.WriteByte(c)
		}
		p.i++
	}
	return "", false // unterminated
}

// Supported Digest algorithms, strongest last.
var digestAlgorithms = []string{"MD5", "MD5-sess", "SHA-256", "SHA-256-sess", "SHA-512-256", "SHA-512-256-sess"}

// digestStrength ranks a Digest algorithm name (case-insensitive): 0 for
// unsupported ones.
func digestStrength(alg string) int {
	switch strings.ToUpper(alg) {
	case "", "MD5", "MD5-SESS":
		return 1
	case "SHA-256", "SHA-256-SESS":
		return 2
	case "SHA-512-256", "SHA-512-256-SESS":
		return 3
	}
	return 0
}

func canonicalDigestAlg(alg string) string {
	for _, a := range digestAlgorithms {
		if strings.EqualFold(a, alg) {
			return a
		}
	}
	return ""
}

func digestHash(alg string) func() hash.Hash {
	a := strings.ToUpper(alg)
	switch {
	case strings.HasPrefix(a, "SHA-512-256"):
		return sha512.New512_256
	case strings.HasPrefix(a, "SHA-256"):
		return sha256.New
	}
	return md5.New
}

// digestQopAuth reports whether a Digest challenge can be answered:
// without qop (RFC 2069 compatibility) or offering "auth". auth-int
// (a hash of the whole body) is not supported.
func digestQopAuth(qop string) (useQop, ok bool) {
	if qop == "" {
		return false, true
	}
	for _, q := range strings.Split(qop, ",") {
		if strings.EqualFold(strings.TrimSpace(q), "auth") {
			return true, true
		}
	}
	return false, false
}

// selectAuthChallenge picks the challenge to answer: the Digest
// challenge with the strongest supported algorithm, else Basic. ok is
// false when no challenge is supported (NTLM, Negotiate, Bearer,
// auth-int-only Digest, ...).
func selectAuthChallenge(cs []AuthChallenge) (AuthChallenge, bool) {
	best, bestRank := AuthChallenge{}, 0
	for _, c := range cs {
		rank := 0
		switch c.Scheme {
		case "basic":
			if c.Token68 == "" {
				rank = 1
			}
		case "digest":
			if c.Token68 != "" || c.Params["nonce"] == "" {
				break
			}
			if _, ok := digestQopAuth(c.Params["qop"]); !ok {
				break
			}
			if s := digestStrength(c.Params["algorithm"]); s > 0 {
				rank = 1 + s
			}
		}
		if rank > bestRank {
			best, bestRank = c, rank
		}
	}
	return best, bestRank > 0
}

// basicAuthorization returns the Basic credentials (UTF-8, RFC 7617).
func basicAuthorization(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// digestParams is the server's side of a Digest exchange.
type digestParams struct {
	realm, nonce, opaque, alg string // alg: canonical name, "" if the server named none
	qop                       bool   // answer with qop=auth
	userhash                  bool
}

func digestParamsOf(c AuthChallenge) digestParams {
	q, _ := digestQopAuth(c.Params["qop"])
	return digestParams{realm: c.Params["realm"], nonce: c.Params["nonce"], opaque: c.Params["opaque"],
		alg: canonicalDigestAlg(c.Params["algorithm"]), qop: q, userhash: strings.EqualFold(c.Params["userhash"], "true")}
}

func newCnonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms
		panic("netload: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// digestAuthorization computes the Digest credentials for one request
// (method, request-target uri) with nonce count nc and client nonce
// cnonce.
func digestAuthorization(d digestParams, user, pass, method, uri string, nc uint32, cnonce string) string {
	newH := digestHash(d.alg)
	h := func(s string) string {
		x := newH()
		x.Write([]byte(s))
		return hex.EncodeToString(x.Sum(nil))
	}
	ha1 := h(user + ":" + d.realm + ":" + pass)
	if strings.HasSuffix(strings.ToLower(d.alg), "-sess") {
		ha1 = h(ha1 + ":" + d.nonce + ":" + cnonce)
	}
	ha2 := h(method + ":" + uri)
	ncs := fmt.Sprintf("%08x", nc)
	var resp string
	if d.qop {
		resp = h(ha1 + ":" + d.nonce + ":" + ncs + ":" + cnonce + ":auth:" + ha2)
	} else {
		resp = h(ha1 + ":" + d.nonce + ":" + ha2)
	}
	var b strings.Builder
	b.WriteString("Digest ")
	switch {
	case d.userhash:
		b.WriteString("username=" + quoteAuth(h(user+":"+d.realm)))
	case needsExtValue(user):
		b.WriteString("username*=UTF-8''" + extValue(user))
	default:
		b.WriteString("username=" + quoteAuth(user))
	}
	b.WriteString(", realm=" + quoteAuth(d.realm))
	b.WriteString(", nonce=" + quoteAuth(d.nonce))
	b.WriteString(", uri=" + quoteAuth(uri))
	b.WriteString(", response=\"" + resp + "\"")
	if d.alg != "" {
		b.WriteString(", algorithm=" + d.alg)
	}
	if d.opaque != "" {
		b.WriteString(", opaque=" + quoteAuth(d.opaque))
	}
	if d.qop {
		b.WriteString(", qop=auth, nc=" + ncs + ", cnonce=\"" + cnonce + "\"")
	}
	if d.userhash {
		b.WriteString(", userhash=true")
	}
	return b.String()
}

// quoteAuth returns s as a quoted-string. Values come from the parser
// (no control characters) or from the user (cleaned by cleanAuthInput).
func quoteAuth(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' || c == 0x7f {
			continue
		}
		if c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String()
}

func needsExtValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

// extValue percent-encodes s for an RFC 8187 ext-value.
func extValue(s string) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexd[c>>4])
		b.WriteByte(hexd[c&15])
	}
	return b.String()
}

// cleanAuthInput makes a username or password safe to send: invalid
// UTF-8 and control characters are removed and the length is capped.
func cleanAuthInput(s string) string {
	if len(s) > maxAuthUserBytes {
		s = s[:maxAuthUserBytes]
	}
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
