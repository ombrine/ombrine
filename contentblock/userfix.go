package contentblock

import (
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// RuleHost returns host as written in a rule's domain list: lower case,
// without a trailing dot, and without "www." unless what remains is a
// public suffix ("www.com" stays). "" for hosts a rule cannot name (IPv6
// literals, odd characters).
func RuleHost(host string) string {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if h == "" || len(h) > 253 || strings.ContainsAny(h, ":,|~=$/ *^#@\\") {
		return ""
	}
	if rest, ok := strings.CutPrefix(h, "www."); ok && strings.Contains(rest, ".") {
		if ps, _ := publicsuffix.PublicSuffix(rest); ps != rest {
			h = rest
		}
	}
	return h
}

// Rules the request log (about:blocked) offers to add to My filters
// when blocking breaks a site: allow one request on one site, or turn a
// list's rule off everywhere.

// AllowRuleFor returns an exception allowing requests to reqURL's host
// and path (any query) on site's pages, "" if there is none to make.
func AllowRuleFor(reqURL, site string) string {
	u, err := url.Parse(reqURL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss":
	default:
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || strings.ContainsAny(host, "*^|$/ ") {
		return ""
	}
	path := u.EscapedPath()
	if i := strings.IndexAny(path, "*^|$ "); i >= 0 {
		path = path[:i]
	}
	if len(path) > 256 {
		path = path[:256]
	}
	pat := "||" + host + path
	if path == "" || path == "/" {
		pat = "||" + host + "^"
	}
	r := "@@" + pat
	if site = RuleHost(site); site != "" {
		r += "$domain=" + site
	} else {
		return "" // never an exception for every site
	}
	if st, _ := CheckRule(r); st != RuleOK {
		return ""
	}
	return r
}

// DisableRule returns the $badfilter rule that turns the network rule
// off (lists included), "" for exceptions, cosmetic rules and rules
// that cannot be cancelled.
func DisableRule(rule string) string {
	rule = strings.TrimSpace(rule)
	if rule == "" || strings.HasPrefix(rule, "@@") || strings.HasPrefix(rule, "!") ||
		strings.Contains(rule, "##") || strings.Contains(rule, "#@#") || strings.Contains(rule, "#?#") || strings.Contains(rule, "#$#") {
		return ""
	}
	if k, nr, _ := parseLine(rule); k != lineNet || nr.flags&fException != 0 || nr.badfilter {
		return "" // the threat lists' and the JavaScript tiers' log entries are no rules
	}
	r := rule + "$badfilter"
	if _, opts := splitOptions(rule); opts != "" || strings.HasSuffix(rule, "$") {
		r = rule + ",badfilter"
	}
	if !FixRule(r) {
		return ""
	}
	return r
}

// FixRule reports whether rule is one AllowRuleFor or DisableRule could
// have made (an exception or a $badfilter rule): the only kinds the
// request log may add.
func FixRule(rule string) bool {
	rule = strings.TrimSpace(rule)
	if st, _ := CheckRule(rule); st != RuleOK || strings.Contains(rule, "#") {
		return false
	}
	k, nr, _ := parseLine(rule)
	if k != lineNet {
		return false
	}
	// an exception, or a $badfilter cancelling a blocking rule (one
	// cancelling an exception would block more)
	return (nr.flags&fException != 0) != nr.badfilter
}
