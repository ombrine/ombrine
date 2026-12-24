package contentblock

import (
	"net/url"
	"regexp"
	"strings"
)

// $removeparam: tracking parameters (utm_source, fbclid, gclid, ...)
// are stripped from a request's URL before it is made. A rule names one
// parameter ("removeparam=utm_source"), a regular expression matched
// against "name=value" ("removeparam=/^utm_/"), or nothing (every
// parameter). `@@...$removeparam[=x]` exceptions cancel all removals or
// those of one rule value; `$document` exceptions turn it off for the
// page (unless the rule is $important).

// maxParams bounds the query parameters looked at in one URL.
const maxParams = 256

// RemoveParams returns r's URL without the query parameters removeparam
// rules strip, and the decision naming the first rule that applied
// (Decision.rule; Blocked is false). ok is false when nothing changes.
func (e *Engine) RemoveParams(r *Request) (newURL string, d Decision, ok bool) {
	if e == nil || len(e.auxIDs) == 0 || e.idx[idxRemoveParam].empty() {
		return "", Decision{}, false
	}
	end := len(r.URL)
	if h := strings.IndexByte(r.URL, '#'); h >= 0 {
		end = h
	}
	q := strings.IndexByte(r.URL[:end], '?')
	if q < 0 || len(r.URL) > 1<<16 {
		return "", Decision{}, false
	}
	var c reqCtx
	if !c.prepare(r) {
		return "", Decision{}, false
	}
	type spec struct {
		id     uint32
		param  string
		re     *regexp.Regexp
		reCost int
	}
	var specs []spec
	var buf [16]uint32
	for _, id := range e.matches(&c, idxRemoveParam, buf[:0]) {
		if r.DocAllowed && e.filters[id].flags&fImportant == 0 {
			continue
		}
		p, _, ok := e.aux(id)
		if !ok {
			continue
		}
		s := spec{id: id, param: p}
		if strings.HasPrefix(p, "/") {
			if s.re, s.reCost = e.paramRegexWithCost(id, p); s.re == nil {
				continue
			}
		}
		specs = append(specs, s)
	}
	if len(specs) == 0 {
		return "", Decision{}, false
	}
	// exceptions: "" cancels every removal, a value the rules with it
	all := false
	var excepted map[string]bool
	for _, id := range e.matches(&c, idxRemoveParamExc, buf[:0]) {
		p, _, ok := e.aux(id)
		if !ok {
			continue
		}
		if p == "" {
			all = true
			break
		}
		if excepted == nil {
			excepted = map[string]bool{}
		}
		excepted[p] = true
	}
	if all {
		return "", Decision{}, false
	}
	live := specs[:0]
	for _, s := range specs {
		if !excepted[s.param] {
			live = append(live, s)
		}
	}
	if len(live) == 0 {
		return "", Decision{}, false
	}
	base, query, frag := r.URL[:q], r.URL[q+1:end], r.URL[end:]
	if signedQuery(query) {
		return "", Decision{}, false
	}
	var kept []string
	removed := false
	var first uint32
	reBudget := maxRegexWork
	parts := strings.SplitN(query, "&", maxParams+1)
	for i, kv := range parts {
		if i == maxParams {
			kept = append(kept, kv) // not looked at
			break
		}
		if kv == "" {
			continue
		}
		name := kv
		if j := strings.IndexByte(kv, '='); j >= 0 {
			name = kv[:j]
		}
		drop := false
		if protectedParam(name) {
			kept = append(kept, kv)
			continue
		}
		for _, s := range live {
			switch {
			case s.param == "":
				drop = true
			case s.re != nil:
				work := int64(len(kv)+1) * int64(s.reCost)
				if work <= int64(reBudget) {
					reBudget -= int(work)
					drop = s.re.MatchString(kv)
				}
			default:
				drop = name == s.param
			}
			if drop {
				if !removed {
					first = s.id
				}
				removed = true
				break
			}
		}
		if !drop {
			kept = append(kept, kv)
		}
	}
	if !removed {
		return "", Decision{}, false
	}
	out := base
	if len(kept) > 0 {
		out += "?" + strings.Join(kept, "&")
	}
	out += frag
	return out, Decision{Filter: e.pattern(&e.filters[first]), rule: first + 1}, true
}

// protectedParams are parameters no rule may strip: OAuth / OpenID
// Connect / PKCE flows, SAML, CSRF tokens. Removing them would break
// sign-in or let a hostile list interfere with authorization.
var protectedParams = map[string]bool{
	"state": true, "code": true, "code_verifier": true, "code_challenge": true, "code_challenge_method": true,
	"nonce": true, "id_token": true, "access_token": true, "refresh_token": true, "token": true,
	"client_id": true, "redirect_uri": true, "response_type": true, "response_mode": true, "scope": true,
	"session_state": true, "oauth_token": true, "oauth_verifier": true, "samlrequest": true,
	"samlresponse": true, "relaystate": true, "sigalg": true, "signature": true, "ticket": true,
	"authenticity_token": true, "csrfmiddlewaretoken": true,
	// OAuth 1.0a
	"oauth_consumer_key": true, "oauth_signature": true, "oauth_signature_method": true, "oauth_nonce": true,
	"oauth_timestamp": true, "oauth_callback": true, "oauth_version": true,
	// OpenID Connect / OAuth 2.0: RFC 9207 iss, RFC 9101 JAR, logout, errors
	"iss": true, "request": true, "request_uri": true, "id_token_hint": true, "post_logout_redirect_uri": true,
	"login_hint": true, "prompt": true, "acr_values": true, "error": true, "error_description": true, "error_uri": true,
	// SAML artifact binding
	"samlart": true,
	// signed URLs (CloudFront, Azure SAS)
	"expires": true, "key-pair-id": true, "policy": true, "sig": true, "se": true, "sp": true, "sv": true, "sr": true,
}

// signedQuery reports a query that carries a signature over itself or
// an OAuth authorization response: such URLs are left alone entirely
// (removing any parameter, even utm_source, breaks the signature or the
// exact redirect_uri match).
func signedQuery(query string) bool {
	code, state := false, false
	for i, kv := range strings.SplitN(query, "&", maxParams+1) {
		if i == maxParams {
			break
		}
		name, _, _ := strings.Cut(kv, "=")
		n := strings.ToLower(name)
		if strings.IndexByte(n, '%') >= 0 {
			if u, err := url.QueryUnescape(n); err == nil {
				n = u
			}
		}
		switch n {
		case "signature", "sig", "x-amz-signature", "x-goog-signature", "oauth_signature", "samlrequest", "samlresponse", "samlart":
			return true
		case "code":
			code = true
		case "state":
			state = true
		}
	}
	return code && state
}

// protectedParam reports a parameter name (raw, possibly
// percent-encoded) that must be kept.
func protectedParam(name string) bool {
	n := strings.ToLower(name)
	if strings.IndexByte(n, '%') >= 0 {
		if u, err := url.QueryUnescape(n); err == nil {
			n = u
		}
	}
	return protectedParams[n] || strings.Contains(n, "csrf") || strings.Contains(n, "xsrf") ||
		strings.HasPrefix(n, "x-amz-") || strings.HasPrefix(n, "x-goog-")
}

// paramRegexWithCost compiles the regex of removeparam filter id
// ("/body/" or "/body/i") on first use and returns it with its program
// instruction cost.
func (e *Engine) paramRegexWithCost(id uint32, p string) (*regexp.Regexp, int) {
	i := e.auxIndex(id)
	if i < 0 || i >= len(e.auxRes) {
		return nil, 0
	}
	slot := &e.auxRes[i]
	if re := slot.Load(); re != nil {
		return re, max(1, int(e.auxReCost[i].Load()))
	}
	body, flags := p, ""
	if j := strings.LastIndexByte(p, '/'); j > 0 {
		body, flags = p[1:j], p[j+1:]
	}
	var re *regexp.Regexp
	cost := 1
	if body != "" && len(body) <= 256 && (flags == "" || flags == "i") {
		expr := body
		if flags == "i" {
			expr = "(?i)" + body
		}
		if c := regexCost(expr); c > 0 && c <= maxRegexInsts {
			if compiled, err := regexp.Compile(expr); err == nil {
				re, cost = compiled, c
			}
		}
	}
	if re == nil {
		re = regexp.MustCompile(`a\A`) // never matches (a cache edited by hand)
	}
	e.auxReCost[i].Store(int32(cost))
	slot.Store(re)
	return re, cost
}
