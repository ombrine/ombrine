package netload

import (
	"net/http"
	"strings"
	"time"
)

// Set-Cookie parsing per RFC 6265bis section 5.6 ("The Set-Cookie
// Header Field"), as browsers implement it. net/http's parser is
// stricter: it drops values containing '"', '\\', ',' or spaces in the
// wrong place and strips a surrounding quote pair, so JSON consent
// cookies (`k={"a":true}`) were lost. The jar (setOneP) still applies
// every storage rule: size limits, Domain/public-suffix, Path, Secure,
// the __Secure-/__Host- prefixes and SameSite.

const (
	maxSetCookieLine     = 2 * DefaultMaxCookieSize // longer lines are ignored outright
	maxCookieAttrValue   = 1024                     // RFC 6265bis: longer attribute values are ignored
	maxSetCookieAttrs    = 64                       // attributes looked at per line
	maxSetCookieHeaders  = 200                      // Set-Cookie fields looked at per response
	maxCookieAgeSeconds  = int(maxCookieAge / time.Second)
	cookieDateMaxTokens  = 64
	cookieDateMaxLineLen = 256
)

// cookieWSP reports SP or HTAB.
func cookieWSP(c byte) bool { return c == ' ' || c == '\t' }

func trimCookieWSP(s string) string {
	for len(s) > 0 && cookieWSP(s[0]) {
		s = s[1:]
	}
	for len(s) > 0 && cookieWSP(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	return s
}

// parseSetCookie parses one set-cookie-string. It returns nil when the
// whole line must be ignored (control characters, empty name and value,
// oversized name+value).
func parseSetCookie(line string) *http.Cookie {
	if len(line) > maxSetCookieLine {
		return nil
	}
	// Step 1: CTLs other than HTAB abort.
	for i := 0; i < len(line); i++ {
		if c := line[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return nil
		}
	}
	nv, attrs, _ := strings.Cut(line, ";")
	var name, value string
	if n, v, ok := strings.Cut(nv, "="); ok {
		name, value = n, v
	} else {
		value = nv
	}
	name, value = trimCookieWSP(name), trimCookieWSP(value)
	if name == "" && value == "" {
		return nil
	}
	if len(name)+len(value) > DefaultMaxCookieSize {
		return nil
	}
	c := &http.Cookie{Name: name, Value: value}
	for n := 0; attrs != "" && n < maxSetCookieAttrs; n++ {
		var av string
		av, attrs, _ = strings.Cut(attrs, ";")
		an, aval, _ := strings.Cut(av, "=")
		an, aval = trimCookieWSP(an), trimCookieWSP(aval)
		if len(aval) > maxCookieAttrValue {
			continue
		}
		switch strings.ToLower(an) {
		case "expires":
			if t, ok := parseCookieDate(aval); ok {
				c.Expires = t
			}
		case "max-age":
			if age, ok := parseCookieMaxAge(aval); ok {
				// http.Cookie: MaxAge<0 means "expire now".
				if age <= 0 {
					c.MaxAge = -1
				} else {
					c.MaxAge = age
				}
			}
		case "domain":
			if aval != "" {
				c.Domain = strings.ToLower(strings.TrimPrefix(aval, "."))
				if c.Domain == "" {
					c.Domain = "."
				}
			}
		case "path":
			if aval == "" || aval[0] != '/' {
				c.Path = "" // the default-path (the last Path attribute wins)
			} else {
				c.Path = aval
			}
		case "secure":
			c.Secure = true
		case "httponly":
			c.HttpOnly = true
		case "samesite":
			switch strings.ToLower(aval) {
			case "none":
				c.SameSite = http.SameSiteNoneMode
			case "strict":
				c.SameSite = http.SameSiteStrictMode
			case "lax":
				c.SameSite = http.SameSiteLaxMode
			default:
				c.SameSite = http.SameSiteDefaultMode
			}
		case "partitioned":
			c.Partitioned = true
		case "priority": // Chromium; kept for CookieJar (httpCookiePriority)
			v := strings.ToLower(aval)
			if v != "low" && v != "high" {
				v = "medium" // the last Priority wins; unknown values mean the default
			}
			c.Unparsed = append(c.Unparsed[:0], "Priority="+v)
		}
	}
	return c
}

// parseCookieMaxAge parses a Max-Age value: an optional '-' then digits.
// Overlong values saturate (the jar caps the age anyway).
func parseCookieMaxAge(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	neg := s[0] == '-'
	if neg {
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		if n <= maxCookieAgeSeconds {
			n = n*10 + int(s[i]-'0')
		}
	}
	if n > maxCookieAgeSeconds {
		n = maxCookieAgeSeconds + 1
	}
	if neg {
		return -n, true
	}
	return n, true
}

// cookieDateDelim reports the cookie-date delimiter class (RFC 6265bis
// 5.1.1): %x09 / %x20-2F / %x3B-40 / %x5B-60 / %x7B-7E.
func cookieDateDelim(c byte) bool {
	return c == 0x09 || (c >= 0x20 && c <= 0x2f) || (c >= 0x3b && c <= 0x40) ||
		(c >= 0x5b && c <= 0x60) || (c >= 0x7b && c <= 0x7e)
}

// leadingDigits returns the value and count of up to max leading digits
// of s, failing when there are fewer than min or more than max digits.
func leadingDigits(s string, min, max int) (v, n int, ok bool) {
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		if n == max {
			return 0, 0, false
		}
		v = v*10 + int(s[n]-'0')
		n++
	}
	return v, n, n >= min
}

var cookieMonths = [...]string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

// parseCookieDate implements the cookie-date algorithm of RFC 6265bis
// section 5.1.1.
func parseCookieDate(s string) (time.Time, bool) {
	if len(s) > cookieDateMaxLineLen {
		return time.Time{}, false
	}
	var (
		foundTime, foundDay, foundMonth, foundYear bool
		hour, minute, second, day, month, year     int
	)
	for tokens := 0; s != "" && tokens < cookieDateMaxTokens; {
		for s != "" && cookieDateDelim(s[0]) {
			s = s[1:]
		}
		i := 0
		for i < len(s) && !cookieDateDelim(s[i]) {
			i++
		}
		tok := s[:i]
		s = s[i:]
		if tok == "" {
			break
		}
		tokens++
		if !foundTime {
			if h, m, sec, ok := parseCookieTime(tok); ok {
				foundTime, hour, minute, second = true, h, m, sec
				continue
			}
		}
		if !foundDay {
			if v, n, ok := leadingDigits(tok, 1, 2); ok && (n == len(tok) || tok[n] < '0' || tok[n] > '9') {
				foundDay, day = true, v
				continue
			}
		}
		if !foundMonth && len(tok) >= 3 {
			p := strings.ToLower(tok[:3])
			for mi, mn := range cookieMonths {
				if p == mn {
					foundMonth, month = true, mi+1
					break
				}
			}
			if foundMonth {
				continue
			}
		}
		if !foundYear {
			if v, _, ok := leadingDigits(tok, 2, 4); ok {
				foundYear, year = true, v
				continue
			}
		}
	}
	if !foundTime || !foundDay || !foundMonth || !foundYear {
		return time.Time{}, false
	}
	switch {
	case year >= 70 && year <= 99:
		year += 1900
	case year >= 0 && year <= 69:
		year += 2000
	}
	if day < 1 || day > 31 || year < 1601 || hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	if t.Day() != day { // e.g. Feb 30
		return time.Time{}, false
	}
	return t, true
}

// parseCookieTime matches hms-time ( non-digit *OCTET ):
// 1*2DIGIT ":" 1*2DIGIT ":" 1*2DIGIT.
func parseCookieTime(tok string) (h, m, s int, ok bool) {
	var n int
	if h, n, ok = leadingDigits(tok, 1, 2); !ok || n >= len(tok) || tok[n] != ':' {
		return 0, 0, 0, false
	}
	tok = tok[n+1:]
	if m, n, ok = leadingDigits(tok, 1, 2); !ok || n >= len(tok) || tok[n] != ':' {
		return 0, 0, 0, false
	}
	tok = tok[n+1:]
	if s, n, ok = leadingDigits(tok, 1, 2); !ok {
		return 0, 0, 0, false
	}
	return h, m, s, true
}

// responseCookies parses a response's Set-Cookie fields per RFC 6265bis
// (replaces http.Response.Cookies, which drops browser-valid values).
func responseCookies(h http.Header) []*http.Cookie {
	lines := h.Values("Set-Cookie")
	if len(lines) > maxSetCookieHeaders {
		lines = lines[:maxSetCookieHeaders]
	}
	var out []*http.Cookie
	for _, ln := range lines {
		if c := parseSetCookie(ln); c != nil {
			out = append(out, c)
		}
	}
	return out
}
