package netload

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// HTTPS-Only mode (Firefox's HTTPS-Only, Chromium's HTTPS-Upgrades):
// Request.UpgradeHTTP, set by the engine for top-level navigations while
// the mode is on, is asked for every http hop of the fetch (the first
// URL and each redirect target, after HSTS); true rewrites it to https
// (port 80 becomes 443, other ports are kept). If an upgraded hop fails
// at the network or TLS level (httpsOnlyFailure: not on cancellation,
// secure DNS or policy errors), or redirects back, directly or over
// several hops, to an http URL the fetch upgraded, the fetch fails with
// an *HTTPSOnlyError naming the http URL, and the engine shows its
// interstitial ("Continue to HTTP site"). HTTP error statuses are
// responses, not failures. Hosts
// that cannot have a publicly trusted certificate are never upgraded
// (HTTPSOnlyExempt).

// ErrHTTPSOnly matches every *HTTPSOnlyError (errors.Is).
var ErrHTTPSOnly = errors.New("net::ERR_HTTPS_ONLY_UPGRADE_FAILED")

// errHTTPSOnlyLoop: the upgraded URL redirected back to its http URL.
var errHTTPSOnlyLoop = errors.New("the secure site redirects back to http")

// HTTPSOnlyError is the failure of an http navigation HTTPS-Only mode
// upgraded to https.
type HTTPSOnlyError struct {
	URL *url.URL // the http URL that was upgraded
	Err error    // why the https attempt failed
}

func (e *HTTPSOnlyError) Error() string {
	return "the site does not support a secure connection (" + e.URL.Redacted() + "): " + e.Err.Error()
}

func (e *HTTPSOnlyError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrHTTPSOnly) true.
func (e *HTTPSOnlyError) Is(target error) bool { return target == ErrHTTPSOnly }

// HTTPSOnlyExempt reports whether HTTPS-Only mode leaves u alone: not an
// http(s)/ws(s) URL, or a host that cannot have a publicly trusted
// certificate: localhost and loopback (already secure contexts),
// private, shared, link-local and unique-local addresses, 0.0.0.0/8,
// 198.18.0.0/15 (ClassifyIP), single-label names and the localhost,
// local, internal, lan, home.arpa and test domains and their subdomains.
func HTTPSOnlyExempt(u *url.URL) bool {
	if u == nil {
		return true
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws", "https", "wss":
	default:
		return true
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "" {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		// the address spaces of local network access (localnet.go):
		// loopback, 0.0.0.0/8, private, shared (CGNAT), link-local,
		// unique-local, 198.18.0.0/15, mapped and NAT64 forms
		return ClassifyIP(ip) != AddressPublic
	}
	if !strings.Contains(h, ".") {
		return true // intranet names: printers, routers, "localhost"
	}
	for _, sfx := range [...]string{"localhost", "local", "internal", "lan", "home.arpa", "test"} {
		if h == sfx || strings.HasSuffix(h, "."+sfx) {
			return true
		}
	}
	return false
}

// httpsOnlyUpgrade returns the https URL of an http hop the request's
// HTTPS-Only policy upgrades, nil if it is not upgraded.
func httpsOnlyUpgrade(req *Request, cur *url.URL) *url.URL {
	if req.UpgradeHTTP == nil || !strings.EqualFold(cur.Scheme, "http") || HTTPSOnlyExempt(cur) || !req.UpgradeHTTP(cur) {
		return nil
	}
	return upgradeToSecure(cur)
}

// httpsOnlyLoop reports whether a redirect to next leads back to the
// http form of a URL this fetch already upgraded (a site that redirects
// https to http, directly or over several hops: following it would loop
// until the redirect limit). It returns that http URL, nil if none.
func httpsOnlyLoop(upgraded []*url.URL, next *url.URL) *url.URL {
	if len(upgraded) == 0 || !strings.EqualFold(next.Scheme, "http") {
		return nil
	}
	n := upgradeToSecure(StripFragment(next)).String()
	for _, u := range upgraded {
		if upgradeToSecure(StripFragment(u)).String() == n {
			return u
		}
	}
	return nil
}

// hstsCovers reports whether HSTS upgrades u (an http URL) to https.
func (l *Loader) hstsCovers(u *url.URL) bool {
	if l.HSTS == nil {
		return false
	}
	_, ok := l.HSTS.Upgrade(u)
	return ok
}

// httpsOnlyFailure reports whether err, the failure of an upgraded hop,
// means the site may lack https. Cancellation, secure DNS failures
// (their own error page: a captive portal must be signed in to, not
// downgraded), policy blocks (local network access, cloud metadata, bad
// port, content blocking, proxy sign-in) and response limits are
// reported as they are: plain http would fail the same way, and
// offering it would make a permanent exception for nothing.
func httpsOnlyFailure(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	var sd *SecureDNSError
	if errors.As(err, &sd) {
		return false
	}
	for _, e := range [...]error{ErrLocalNetworkAccess, ErrCloudMetadata, ErrBadPort, ErrBlockedByClient,
		ErrProxyAuth, ErrTooLarge, ErrDecompressionBomb} {
		if errors.Is(err, e) {
			return false
		}
	}
	return true
}
