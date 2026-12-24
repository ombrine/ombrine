package darwin

// Quarantine metadata helpers (no build tag: unit-tested on every OS).

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// quarantineURL returns the form of a download's source or referrer URL
// recorded in the quarantine database and kMDItemWhereFroms, as
// Chromium does (SanitizeUrlForQuarantine): http(s), ftp and file URLs
// only, without user name and password; "" for anything else (data:,
// blob:, javascript:, private mode's empty URL).
func quarantineURL(raw string) string {
	if raw == "" || len(raw) > 8192 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ftp", "file":
	default:
		return ""
	}
	u.User = nil
	return u.String()
}

// quarantineValue is the com.apple.quarantine attribute written when the
// LaunchServices API is unavailable: flags 0081 (downloaded, not yet
// approved), the time in hex seconds and the agent name. The API writes
// the same format plus the event UUID of its database entry.
func quarantineValue(agent string, now time.Time) string {
	agent = strings.Map(func(r rune) rune {
		if r == ';' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, agent)
	return fmt.Sprintf("0081;%08x;%s;", now.Unix(), agent)
}

// whereFroms is the kMDItemWhereFroms list (Finder's "Where from"): the
// download URL, then the referrer, as Safari and Chrome record them.
func whereFroms(source, referrer string) []string {
	var out []string
	if s := quarantineURL(source); s != "" {
		out = append(out, s)
	}
	if r := quarantineURL(referrer); r != "" && (len(out) == 0 || r != out[0]) {
		out = append(out, r)
	}
	return out
}
