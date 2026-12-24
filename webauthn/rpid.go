package webauthn

import (
	"strings"

	"browser/internal/whatwgurl"

	"golang.org/x/net/publicsuffix"
)

// Relying party ID rules (WebAuthn §5.1.3 steps 7-8, §5.1.4.1 steps
// 8-9; HTML "is a registrable domain suffix of or is equal to").
//
// The caller must be a secure context with a tuple origin whose host is
// a domain (not an IP address): https, or http on localhost (a
// potentially trustworthy origin, as Chromium allows for development).
// The RP ID is the origin's effective domain unless the page names a
// registrable suffix of it; the suffix must not be a public suffix (the
// complete Public Suffix List, private section included, so
// "github.io" cannot claim credentials for every user site).

// CallerDomain returns the effective domain of the caller's origin
// (scheme and host, the host already canonical as in a parsed URL). It
// fails with SecurityError when the origin may not use WebAuthn: not
// https (http only on localhost) or a host that is not a valid domain.
func CallerDomain(scheme, host string) (string, *Error) {
	host = strings.ToLower(host)
	switch {
	case host == "" || strings.HasPrefix(host, "[") || isIPv4(host):
		return "", Errorf("SecurityError", MsgInvalidDomain)
	case scheme == "https":
	case scheme == "http" && isLocalhost(host):
	default:
		return "", Errorf("SecurityError", "The origin is not allowed to use WebAuthn.")
	}
	if len(host) > MaxRPIDLen || !validDomain(host) {
		return "", Errorf("SecurityError", MsgInvalidDomain)
	}
	return host, nil
}

// ResolveRPID returns the RP ID for a request: the caller's effective
// domain when the page set none, else the page's value in canonical
// form, which must be equal to the effective domain or a registrable
// domain suffix of it (SecurityError otherwise).
func ResolveRPID(effectiveDomain, rpID string, set bool) (string, *Error) {
	if !set {
		return effectiveDomain, nil
	}
	if rpID == "" || len(rpID) > 4*MaxRPIDLen {
		return "", Errorf("SecurityError", MsgBadRPID)
	}
	host, ok := whatwgurl.ParseHost(rpID, false)
	// the RP ID must already be in canonical form: Chromium rejects
	// "EXAMPLE.COM", "%65xample.com" and U-labels instead of mapping them
	if !ok || host == "" || host != rpID || strings.HasPrefix(host, "[") || isIPv4(host) || len(host) > MaxRPIDLen || !validDomain(host) {
		return "", Errorf("SecurityError", MsgBadRPID)
	}
	if !IsRegistrableSuffix(host, effectiveDomain) {
		return "", Errorf("SecurityError", MsgBadRPID)
	}
	return host, nil
}

// IsRegistrableSuffix implements "hostSuffix is a registrable domain
// suffix of or is equal to originalHost" for canonical domains.
func IsRegistrableSuffix(hostSuffix, originalHost string) bool {
	if hostSuffix == "" {
		return false
	}
	if hostSuffix == originalHost {
		return true
	}
	if !strings.HasSuffix(originalHost, "."+hostSuffix) {
		return false
	}
	// the suffix must not be a public suffix itself
	if ps, _ := publicsuffix.PublicSuffix(hostSuffix); ps == hostSuffix {
		return false
	}
	// nor lie inside originalHost's public suffix
	if ps, _ := publicsuffix.PublicSuffix(originalHost); ps == hostSuffix || strings.HasSuffix(ps, "."+hostSuffix) {
		return false
	}
	return true
}

func isLocalhost(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

func isIPv4(host string) bool {
	_, ok := whatwgurl.ParseIPv4(host)
	return ok
}

// validDomain checks an ASCII domain: labels of 1 to 63 letters, digits
// and hyphens (underscores tolerated, as in real host names), no empty
// labels except a trailing root dot, which is refused.
func validDomain(h string) bool {
	if h == "" || h[len(h)-1] == '.' {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
