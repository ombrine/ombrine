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
		id    uint32
		param string
		re    *regexp.Regexp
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
			if s.re = e.paramRegex(id, p); s.re == nil {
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
	var kept []string
	removed := false
	var first uint32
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
				drop = s.re.MatchString(kv)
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
	return protectedParams[n] || strings.Contains(n, "csrf") || strings.Contains(n, "xsrf")
}

// paramRegex compiles the regex of removeparam filter id ("/body/" or
// "/body/i") on first use.
func (e *Engine) paramRegex(id uint32, p string) *regexp.Regexp {
	i := e.auxIndex(id)
	if i < 0 || i >= len(e.auxRes) {
		return nil
	}
	slot := &e.auxRes[i]
	if re := slot.Load(); re != nil {
		return re
	}
	body, flags := p, ""
	if j := strings.LastIndexByte(p, '/'); j > 0 {
		body, flags = p[1:j], p[j+1:]
	}
	expr := body
	if flags == "i" {
		expr = "(?i)" + body
	}
	re, err := regexp.Compile(expr)
	if err != nil || len(body) > 256 {
		re = regexp.MustCompile(`a\A`) // never matches (a cache edited by hand)
	}
	slot.Store(re)
	return re
}
