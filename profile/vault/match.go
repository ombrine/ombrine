package vault

import (
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"browser/internal/whatwgurl"

	"golang.org/x/net/publicsuffix"
)

// NormalizeOrigin returns the serialized origin (scheme://host[:port],
// lower case, default port omitted) of an http(s) URL or origin string;
// ok is false for anything else (other schemes, userinfo, opaque or
// over-long input).
func NormalizeOrigin(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > MaxOriginLen {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	rawHost := u.Hostname()
	if rawHost == "" || strings.ContainsAny(rawHost, " /\\@%") {
		return "", false
	}
	for _, r := range rawHost {
		if r < 0x21 || r == 0x7f || (r >= 0x80 && r < 0xa0) ||
			r == 0x2028 || r == 0x2029 || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return "", false
		}
	}
	if strings.Contains(rawHost, ":") && !strings.HasPrefix(rawHost, "[") {
		rawHost = "[" + rawHost + "]"
	}
	host, ok := whatwgurl.ParseHost(rawHost, false)
	if !ok || host == "" {
		return "", false
	}
	if !strings.HasPrefix(host, "[") {
		// Reject empty labels ("http://..", "a..b"); preserve a single
		// trailing dot rather than collapsing distinct origins to MatchExact.
		check := strings.TrimSuffix(host, ".")
		if check == "" {
			return "", false
		}
		for _, l := range strings.Split(check, ".") {
			if l == "" || len(l) > 63 {
				return "", false
			}
		}
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return "", false
		}
		port = strconv.Itoa(n)
		if scheme == "http" && n == 80 || scheme == "https" && n == 443 {
			port = ""
		}
	}
	o := scheme + "://" + host
	if port != "" {
		o += ":" + port
	}
	return o, true
}

// splitOrigin splits a normalized origin.
func splitOrigin(o string) (scheme, host, port string) {
	scheme, rest, ok := strings.Cut(o, "://")
	if !ok {
		return "", "", ""
	}
	if strings.HasPrefix(rest, "[") {
		if i := strings.IndexByte(rest, ']'); i >= 0 {
			host, rest = rest[1:i], rest[i+1:]
			port = strings.TrimPrefix(rest, ":")
			return
		}
	}
	host, port, _ = strings.Cut(rest, ":")
	return
}

// HostOf returns the host of an origin (for display).
func HostOf(origin string) string {
	_, h, _ := splitOrigin(origin)
	return h
}

// registrable returns the eTLD+1 of host ("" for IP addresses, single
// labels and public suffixes themselves).
func registrable(host string) string {
	if host == "" || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return d
}

// MatchKind says how a saved login matches a page.
type MatchKind int

const (
	// MatchExact: same origin. Offered and fillable.
	MatchExact MatchKind = iota
	// MatchPSL: same scheme and port, same registrable domain, another
	// host (Chromium's public-suffix matching). Offered in the dropdown
	// with its origin shown, never filled without the user choosing it.
	MatchPSL
	// MatchUpgrade: saved for http://host, page is https://host
	// (Chromium's HTTP to HTTPS migration). Offered like MatchPSL.
	MatchUpgrade
)

// Match is a login offered for a page.
type Match struct {
	Login
	Kind MatchKind
}

// Matches returns the logins offered for a page of origin pageOrigin:
// exact matches first, then PSL and upgrade matches, each most recently
// used first. https logins are never offered to http pages, and nothing
// is offered to non-http(s) origins.
func (v *Vault) Matches(pageOrigin string) []Match {
	po, ok := NormalizeOrigin(pageOrigin)
	if !ok {
		return nil
	}
	ps, ph, pp := splitOrigin(po)
	preg := registrable(ph)
	v.mu.Lock()
	var out []Match
	logins := v.d.Logins
	if v.state == StateNeedsSetup && len(v.pending) > 0 {
		// saved before the vault was set up: kept in memory and usable in
		// this session until the user chooses how to store them
		logins = append(append([]Login(nil), logins...), v.pending...)
	}
	for _, l := range logins {
		if l.Origin == po {
			out = append(out, Match{l, MatchExact})
			continue
		}
		ls, lh, lp := splitOrigin(l.Origin)
		switch {
		case ls == "http" && ps == "https" && lh == ph && (lp == pp || lp == "" && pp == ""):
			out = append(out, Match{l, MatchUpgrade})
		case ls == ps && lp == pp && preg != "" && registrable(lh) == preg:
			out = append(out, Match{l, MatchPSL})
		}
	}
	v.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Kind == MatchExact) != (out[j].Kind == MatchExact) {
			return out[i].Kind == MatchExact
		}
		if !out[i].LastUsed.Equal(out[j].LastUsed) {
			return out[i].LastUsed.After(out[j].LastUsed)
		}
		return out[i].Username < out[j].Username
	})
	return out
}

// CountFor returns the number of exact-origin logins for origin.
func (v *Vault) CountFor(origin string) int {
	n := 0
	for _, m := range v.Matches(origin) {
		if m.Kind == MatchExact {
			n++
		}
	}
	return n
}

// OfferKind is what the browser should offer after a password form was
// submitted.
type OfferKind int

const (
	OfferNone   OfferKind = iota // nothing (already saved, blocked, unusable)
	OfferSave                    // "Save password?"
	OfferUpdate                  // "Update password?"
)

// Classify decides what to offer for a submitted login. For OfferUpdate
// existing is the login whose password would change.
func (v *Vault) Classify(origin, username, password string) (OfferKind, Login) {
	o, err := validLogin(origin, username, password)
	if err != nil {
		return OfferNone, Login{}
	}
	st, _ := v.State()
	if st == StateDisabled || st == StateBroken {
		return OfferNone, Login{}
	}
	if v.IsNever(o) {
		return OfferNone, Login{}
	}
	var exact []Login
	for _, m := range v.Matches(o) {
		if m.Kind == MatchExact {
			exact = append(exact, m.Login)
		}
	}
	for _, l := range exact {
		if l.Username == username {
			if l.Password == password {
				return OfferNone, l
			}
			return OfferUpdate, l
		}
	}
	if username == "" {
		// a password-only form (second step of a sign-in): the password
		// of a single saved login changed
		for _, l := range exact {
			if l.Password == password {
				return OfferNone, l
			}
		}
		if len(exact) == 1 {
			return OfferUpdate, exact[0]
		}
	}
	return OfferSave, Login{}
}
