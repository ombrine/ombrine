package contentblock

import (
	"context"
	"errors"
	"fmt"
	"net/url"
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
	{ID: "ublock-filters", Name: "uBlock filters", URL: "https://ublockorigin.github.io/uAssets/filters/filters.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets"},
	{ID: "ublock-privacy", Name: "uBlock filters – Privacy", URL: "https://ublockorigin.github.io/uAssets/filters/privacy.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets"},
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
// dropped, an empty choice means the defaults.
func effectiveLists(ids []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := LookupList(id); ok && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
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
		if u.Scheme != "https" {
			return nil, errors.New("contentblock: filter lists are only downloaded over https")
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		resp, err := l.Fetch(ctx, netload.Request{URL: u, Credentials: netload.CredentialsOmit,
			Cache: netload.CacheNoStore, MaxBodySize: MaxListBytes, NoReferrer: true})
		if err != nil {
			return nil, err
		}
		if err := checkListResponse(resp); err != nil {
			return nil, err
		}
		return resp.Body, nil
	}
}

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
	s := strings.ToLower(strings.TrimSpace(string(head)))
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "<!doctype") || strings.HasPrefix(s, "<html") {
		return false
	}
	for _, c := range head {
		if c == 0 {
			return false
		}
	}
	return true
}
