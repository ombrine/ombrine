package netload

import (
	"net/url"
	"strings"
)

// Referrer policies (Referrer Policy spec).
const (
	PolicyNoReferrer                  = "no-referrer"
	PolicyNoReferrerWhenDowngrade     = "no-referrer-when-downgrade"
	PolicySameOrigin                  = "same-origin"
	PolicyOrigin                      = "origin"
	PolicyStrictOrigin                = "strict-origin"
	PolicyOriginWhenCrossOrigin       = "origin-when-cross-origin"
	PolicyStrictOriginWhenCrossOrigin = "strict-origin-when-cross-origin"
	PolicyUnsafeURL                   = "unsafe-url"
)

// maxReferrerLen: longer referrers are reduced to their origin.
const maxReferrerLen = 4096

// ParseReferrerPolicy returns the last valid policy token of a
// Referrer-Policy header / referrerpolicy attribute value ("" if none).
func ParseReferrerPolicy(s string) string {
	out := ""
	for _, tok := range strings.Split(s, ",") {
		tok = strings.ToLower(trimHTTPWhitespace(tok))
		switch tok {
		case PolicyNoReferrer, PolicyNoReferrerWhenDowngrade, PolicySameOrigin, PolicyOrigin,
			PolicyStrictOrigin, PolicyOriginWhenCrossOrigin, PolicyStrictOriginWhenCrossOrigin, PolicyUnsafeURL:
			out = tok
		}
	}
	return out
}

// ReferrerFor computes the Referer header value for a request from
// referrer to target under policy ("" = default
// strict-origin-when-cross-origin). It returns "" for no referrer.
// Deviation: an https→http downgrade never gets a referrer, even under
// unsafe-url.
func ReferrerFor(policy string, referrer, target *url.URL) string {
	if referrer == nil || target == nil {
		return ""
	}
	// Accept raw attribute/header values (any case, surrounding space,
	// comma-separated lists); unknown values mean the default policy.
	policy = ParseReferrerPolicy(policy)
	switch strings.ToLower(referrer.Scheme) {
	case "http", "https":
	default:
		return "" // file:, data:, about:, blob: etc. never leak
	}
	full := *referrer
	full.User = nil
	full.Fragment, full.RawFragment = "", ""
	fullStr := full.String()
	origin := Origin(referrer) + "/"
	if len(fullStr) > maxReferrerLen {
		fullStr = origin
	}
	// Downgrade: TLS-protected referrer to a non-TLS target. (Stricter than
	// the spec, which exempts loopback targets.)
	downgrade := strings.EqualFold(referrer.Scheme, "https") && !strings.EqualFold(target.Scheme, "https")
	same := SameOrigin(referrer, target)
	if downgrade {
		// Hardening: never send a referrer from a secure context to an
		// insecure one, whatever the policy (even unsafe-url).
		return ""
	}
	switch policy {
	case PolicyNoReferrer:
		return ""
	case PolicyNoReferrerWhenDowngrade:
		if downgrade {
			return ""
		}
		return fullStr
	case PolicySameOrigin:
		if same {
			return fullStr
		}
		return ""
	case PolicyOrigin:
		return origin
	case PolicyStrictOrigin:
		if downgrade {
			return ""
		}
		return origin
	case PolicyOriginWhenCrossOrigin:
		if same {
			return fullStr
		}
		return origin
	case PolicyUnsafeURL:
		return fullStr
	default: // strict-origin-when-cross-origin
		if same {
			return fullStr
		}
		if downgrade {
			return ""
		}
		return origin
	}
}

// RequestReferrer returns the Referer value req would carry to target on
// its first hop: its Referrer (default Initiator) under its
// ReferrerPolicy, "" with NoReferrer.
func RequestReferrer(req *Request, target *url.URL) string {
	if req == nil || req.NoReferrer {
		return ""
	}
	r := req.Referrer
	if r == nil {
		r = req.Initiator
	}
	return ReferrerFor(req.ReferrerPolicy, r, target)
}

// referrerAfterHop is the request's referrer for the hop after a
// redirect: the value the previous hop sent (nil if it sent none).
func referrerAfterHop(sent string) *url.URL {
	if sent == "" {
		return nil
	}
	u, err := url.Parse(sent)
	if err != nil {
		return nil
	}
	return u
}
