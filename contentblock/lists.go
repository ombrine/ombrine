package contentblock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"browser/netload"
)

// ListInfo describes a filter list subscription.
type ListInfo struct {
	ID       string
	Name     string
	URL      string // official download URL (https)
	Homepage string
	Default  bool // enabled unless the user chose lists
	// Threat marks a phishing and malware list (threat.go): its entries
	// go into the ThreatIndex, not the filter Engine. Recommended threat
	// lists are the ones the Strict posture turns on.
	Threat      ThreatCategory
	Recommended bool
	License     string // the list's licence, for the settings page
	// Cookies marks a cookie-banner list (opt-in; the "Hide cookie
	// banners" switch turns all of them on or off: CookieLists)
	Cookies bool
	// Trusted marks lists allowed to use trusted-* scriptlets (the
	// uBlock filters family). The user's own "My filters" is always
	// trusted; trusted-* scriptlets from other lists are dropped at
	// parse time.
	Trusted bool
}

// Catalog is the set of lists the browser offers. The lists are never
// bundled (licences: GPL / CC BY-SA, and size): they are downloaded from
// their official URLs on first enable and kept in the profile.
var Catalog = []ListInfo{
	{ID: "easylist", Name: "EasyList", URL: "https://easylist.to/easylist/easylist.txt",
		Homepage: "https://easylist.to/", Default: true},
	{ID: "easyprivacy", Name: "EasyPrivacy", URL: "https://easylist.to/easylist/easyprivacy.txt",
		Homepage: "https://easylist.to/", Default: true},
	{ID: "peterlowe", Name: "Peter Lowe's ad and tracking server list",
		URL:      "https://pgl.yoyo.org/adservers/serverlist.php?hostformat=adblockplus&showintro=0&mimetype=plaintext",
		Homepage: "https://pgl.yoyo.org/adservers/"},
	{ID: UBlockFiltersID, Name: "uBlock filters", URL: "https://ublockorigin.github.io/uAssets/filters/filters.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets", Trusted: true},
	// Quick fixes carries the uBlock filters fixes that cannot wait for
	// the next list release (sites that fight blockers, YouTube among
	// them); it asks to be refreshed every few hours.
	{ID: QuickFixesID, Name: "uBlock filters – Quick fixes", URL: "https://ublockorigin.github.io/uAssets/filters/quick-fixes.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets", Trusted: true},
	{ID: "ublock-privacy", Name: "uBlock filters – Privacy", URL: "https://ublockorigin.github.io/uAssets/filters/privacy.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets", Trusted: true},
	{ID: "easylist-cookie", Name: "EasyList Cookie (hides cookie banners)", URL: "https://secure.fanboy.co.nz/fanboy-cookiemonster.txt",
		Homepage: "https://easylist.to/", License: "CC BY 3.0", Cookies: true},
	{ID: "ublock-cookies", Name: "uBlock filters – Annoyances: cookie notices", URL: "https://ublockorigin.github.io/uAssets/filters/annoyances-cookies.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets", License: "GPLv3", Cookies: true, Trusted: true},
}

// IDs of the uBlock filters lists the Strict and Balanced starting
// points turn on (StartingPointLists).
const (
	UBlockFiltersID = "ublock-filters"
	QuickFixesID    = "ublock-quick-fixes"
)

// StartingPointLists returns the ad lists the Strict and Balanced
// starting points turn on besides the default ones: uBlock filters and
// its Quick fixes hold most of the rules for sites that fight content
// blockers, YouTube's in-player ads among them (owner decision
// 2026-12-24).
func StartingPointLists() []string { return []string{UBlockFiltersID, QuickFixesID} }

// WithStartingPointLists returns the list choice ids (a Prefs.BlockLists
// value) with the StartingPointLists turned on: the other ad lists of
// the choice are kept (an empty choice, the defaults, is made explicit
// first; the built-in starter list alone gives way to them), and so are
// its threat lists.
func WithStartingPointLists(ids []string) []string {
	var out []string
	for _, id := range effectiveLists(ids) {
		if !IsThreatList(id) {
			out = append(out, id)
		}
	}
	for _, id := range StartingPointLists() {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, id := range ids {
		if IsThreatList(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// isTrustedList reports whether filter list id is allowed to use
// trusted-* scriptlets.
func isTrustedList(id string) bool {
	switch id {
	case UserListID, BuiltinID, ownListID:
		return true
	}
	l, ok := LookupList(id)
	return ok && l.Trusted
}

// BuiltinID is the built-in starter list, always on while blocking is.
const BuiltinID = "builtin"

// LookupList returns the catalog entry of id.
func LookupList(id string) (ListInfo, bool) {
	for _, l := range Catalog {
		if l.ID == id {
			return l, true
		}
	}
	return ListInfo{}, false
}

// CookieLists returns the IDs of the cookie-banner lists.
func CookieLists() []string {
	var out []string
	for _, l := range Catalog {
		if l.Cookies {
			out = append(out, l.ID)
		}
	}
	return out
}

// HidesCookieBanners reports whether a list choice (profile BlockLists)
// enables a cookie-banner list.
func HidesCookieBanners(ids []string) bool {
	for _, id := range effectiveLists(ids) {
		if l, ok := LookupList(id); ok && l.Cookies {
			return true
		}
	}
	return false
}

// WithCookieLists returns the list choice ids with the cookie-banner
// lists turned on or off (the other choices kept; an empty choice, the
// defaults, is made explicit first).
func WithCookieLists(ids []string, on bool) []string {
	var out []string
	for _, id := range effectiveLists(withoutThreats(ids)) {
		if l, ok := LookupList(id); ok && !l.Cookies {
			out = append(out, id)
		}
	}
	if on {
		out = append(out, CookieLists()...)
	}
	if len(out) == 0 {
		out = append(out, BuiltinID) // no ad list chosen: the starter list only
	}
	for _, id := range ids {
		if l, ok := LookupList(id); ok && l.Threat != ThreatNone {
			out = append(out, id)
		}
	}
	return out
}

// DefaultLists returns the IDs of the lists enabled by default.
func DefaultLists() []string {
	var out []string
	for _, l := range Catalog {
		if l.Default {
			out = append(out, l.ID)
		}
	}
	return out
}

// effectiveLists resolves the user's list choice: unknown IDs are
// dropped, an empty choice means the defaults. Threat lists
// (ListInfo.Threat) do not count as a choice of ad lists: a choice of
// threat lists only keeps the default ad lists.
func effectiveLists(ids []string) []string {
	var out, threats []string
	seen := map[string]bool{}
	for _, id := range ids {
		if l, ok := LookupList(id); ok && !seen[id] {
			seen[id] = true
			if l.Threat != ThreatNone {
				threats = append(threats, id)
			} else {
				out = append(out, id)
			}
		}
	}
	if len(threats) > 0 {
		return append(effectiveLists(withoutThreats(ids)), threats...)
	}
	if len(out) == 0 {
		for _, id := range ids {
			if id == BuiltinID {
				return nil // explicitly no subscription: the starter list only
			}
		}
		return DefaultLists()
	}
	return out
}

// Update scheduling.
const (
	defaultExpiry = 4 * 24 * time.Hour
	minExpiry     = 6 * time.Hour
	maxExpiry     = 14 * 24 * time.Hour
	retryBase     = time.Hour
	retryMax      = 24 * time.Hour
	minAttemptGap = time.Minute
)

// expiry clamps a list's "! Expires:" header.
func expiry(hours int) time.Duration {
	if hours <= 0 {
		return defaultExpiry
	}
	d := time.Duration(hours) * time.Hour
	return min(max(d, minExpiry), maxExpiry)
}

// retryDelay is the back-off after n consecutive failures.
func retryDelay(n int) time.Duration {
	d := retryBase
	for i := 1; i < n && d < retryMax; i++ {
		d *= 2
	}
	return min(d, retryMax)
}

// FetchFunc downloads a filter list.
type FetchFunc func(ctx context.Context, rawURL string) ([]byte, error)

// HTTPFetcher returns a FetchFunc downloading over HTTPS with l (a
// loader without cookies and without a Blocker is best: list downloads
// are browser requests, not page requests).
func HTTPFetcher(l *netload.Loader) FetchFunc {
	return func(ctx context.Context, rawURL string) ([]byte, error) {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		if u.Scheme != "https" || u.Host == "" || u.User != nil {
			return nil, errors.New("contentblock: filter lists are only downloaded over https")
		}
		orig := u
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		// redirects are followed here, not by the loader: a hop to a
		// cleartext URL is refused before anything is sent to it.
		// Initiator + AddressPublic enforce public-network egress rules
		// (blocking loopback, private networks and cloud metadata on
		// every hop unless the loader allows private networks for tests).
		for hop := 0; ; hop++ {
			resp, err := l.Fetch(ctx, netload.Request{URL: u, Initiator: orig,
				InitiatorAddressSpace: netload.AddressPublic, Credentials: netload.CredentialsOmit,
				Cache: netload.CacheNoStore, MaxBodySize: int64(listMaxBytesURL(rawURL)), NoReferrer: true,
				Redirect: netload.RedirectManual})
			if err != nil {
				return nil, err
			}
			if loc := resp.Header.Get("Location"); resp.Status >= 300 && resp.Status < 400 && loc != "" {
				next, err := u.Parse(loc)
				switch {
				case err != nil:
					return nil, err
				case next.Scheme != "https" || next.Host == "" || next.User != nil:
					return nil, errors.New("contentblock: list redirected away from https")
				case hop >= maxListRedirects:
					return nil, errors.New("contentblock: too many redirects")
				}
				u = next
				continue
			}
			if err := checkListResponse(resp); err != nil {
				return nil, err
			}
			return resp.Body, nil
		}
	}
}

// maxListRedirects bounds the redirects of one list download.
const maxListRedirects = 5

// checkListResponse accepts a list download only if it succeeded and
// every hop of its redirect chain was https (a cleartext hop could
// choose the final URL).
func checkListResponse(resp *netload.Response) error {
	if resp.Status != 200 {
		return fmt.Errorf("HTTP %d", resp.Status)
	}
	if resp.URL != nil && resp.URL.Scheme != "https" {
		return errors.New("contentblock: list redirected away from https")
	}
	for _, h := range resp.URLList {
		if h == nil || h.Scheme != "https" {
			return errors.New("contentblock: list redirected through http")
		}
	}
	return nil
}

// looksLikeFilterList rejects downloads that are clearly not filter
// lists (an HTML error page, a binary file).
func looksLikeFilterList(b []byte) bool {
	head := b
	if len(head) > 4096 {
		head = head[:4096]
	}
	// the BOM first: TrimSpace does not take U+FEFF for space
	s := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(head), "\ufeff")))
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "<") || strings.HasPrefix(s, "{") {
		// HTML, XML (a CDN's "AccessDenied") or JSON error bodies served
		// with 200: no filter list starts so
		return false
	}
	for _, sig := range []string{"<!doctype", "<html", "<head", "<body", "<?xml"} {
		if strings.Contains(s, sig) {
			return false
		}
	}
	for _, c := range head {
		if c == 0 {
			return false
		}
	}
	// a plain-text error page ("503 Service Temporarily Unavailable"):
	// most of its first lines are prose, which no filter line is
	seen, prose := 0, 0
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '!' || l[0] == '[' || l[0] == '#' && !strings.HasPrefix(l, "##") {
			continue
		}
		if seen++; seen > 40 {
			break
		}
		if proseLine(l) {
			prose++
		}
	}
	return seen == 0 || prose*2 <= seen
}

// proseLine reports a line with spaces that is none of the filter lines
// allowed to have them (hosts entries, cosmetic rules, options such as
// $csp=, regexes).
func proseLine(l string) bool {
	if !strings.ContainsAny(l, " \t") {
		return false
	}
	if f := strings.Fields(l); len(f) > 0 && net.ParseIP(f[0]) != nil {
		return false // hosts file
	}
	if strings.Contains(l, "##") || strings.Contains(l, "#@#") || strings.Contains(l, "#?#") || strings.Contains(l, "#$#") || strings.Contains(l, "$") {
		return false
	}
	return !(len(l) > 2 && l[0] == '/' && l[len(l)-1] == '/')
}
