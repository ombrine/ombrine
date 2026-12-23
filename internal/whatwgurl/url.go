// Package whatwgurl implements the WHATWG URL Standard: the basic URL
// parser (with state overrides for the URL API setters), the host parser
// (IPv4, IPv6, opaque hosts and UTS #46 domain to ASCII), the serializer,
// origins and application/x-www-form-urlencoded.
//
// It is the single URL parser of the browser: netload resolves every URL
// it loads with it, and the URL, Location and HTMLHyperlinkElementUtils
// bindings expose its records, so what script sees, what policy checks
// and what the dialer connects to come from one host parse.
//
// Inputs are untrusted: lengths are capped (MaxInput), every loop is
// linear in the input and nothing recurses.
package whatwgurl

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxInput bounds the length (in bytes) of strings the parser accepts.
const MaxInput = 8 << 20

// URL is a URL record. Host is the serialized host (HasHost false: null);
// Port -1 is null; Opaque URLs keep their path in OpaquePath.
type URL struct {
	Scheme      string
	Username    string
	Password    string
	Host        string
	HasHost     bool
	Port        int
	Path        []string
	Opaque      bool
	OpaquePath  string
	Query       string
	HasQuery    bool
	Fragment    string
	HasFragment bool
}

// Clone returns a deep copy of u.
func (u *URL) Clone() *URL {
	c := *u
	c.Path = append([]string(nil), u.Path...)
	return &c
}

// DefaultPort returns the default port of a special scheme, else -1.
func DefaultPort(scheme string) int {
	switch scheme {
	case "http", "ws":
		return 80
	case "https", "wss":
		return 443
	case "ftp":
		return 21
	}
	return -1
}

// IsSpecial reports whether scheme is a special scheme.
func IsSpecial(scheme string) bool {
	switch scheme {
	case "ftp", "file", "http", "https", "ws", "wss":
		return true
	}
	return false
}

// Special reports whether u's scheme is special.
func (u *URL) Special() bool { return IsSpecial(u.Scheme) }

// IncludesCredentials reports whether u has a username or password.
func (u *URL) IncludesCredentials() bool { return u.Username != "" || u.Password != "" }

// CannotHaveCredentials is "cannot have a username/password/port".
func (u *URL) CannotHaveCredentials() bool {
	return !u.HasHost || u.Host == "" || u.Scheme == "file"
}

// State is a basic URL parser state (used as a state override).
type State int

// Parser states.
const (
	StateNone State = iota
	StateSchemeStart
	StateScheme
	StateNoScheme
	StateSpecialRelativeOrAuthority
	StatePathOrAuthority
	StateRelative
	StateRelativeSlash
	StateSpecialAuthoritySlashes
	StateSpecialAuthorityIgnoreSlashes
	StateAuthority
	StateHost
	StateHostname
	StatePort
	StateFile
	StateFileSlash
	StateFileHost
	StatePathStart
	StatePath
	StateOpaquePath
	StateQuery
	StateFragment
)

const eof = -1

// QueryEncoder percent-encodes a query buffer for a non-UTF-8 document
// encoding ("percent-encode after encoding" with the query or
// special-query set). It is only called for special non-ws(s) URLs.
type QueryEncoder func(buf string, special bool) string

func isASCIIAlpha(c rune) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c rune) bool      { return c >= '0' && c <= '9' }

func toLower(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func isWindowsDriveLetter(s []byte) bool {
	return len(s) == 2 && isASCIIAlpha(rune(s[0])) && (s[1] == ':' || s[1] == '|')
}

func isNormalizedDriveLetter(s string) bool {
	return len(s) == 2 && isASCIIAlpha(rune(s[0])) && s[1] == ':'
}

// startsWithDriveLetter is "starts with a Windows drive letter".
func startsWithDriveLetter(r []rune) bool {
	if len(r) < 2 || !isASCIIAlpha(r[0]) || (r[1] != ':' && r[1] != '|') {
		return false
	}
	if len(r) == 2 {
		return true
	}
	switch r[2] {
	case '/', '\\', '?', '#':
		return true
	}
	return false
}

func isSingleDot(s []byte) bool {
	switch len(s) {
	case 1:
		return s[0] == '.'
	case 3:
		return s[0] == '%' && s[1] == '2' && (s[2] == 'e' || s[2] == 'E')
	}
	return false
}

func isDoubleDot(s []byte) bool {
	switch len(s) {
	case 2:
		return s[0] == '.' && s[1] == '.'
	case 4:
		return s[0] == '.' && isSingleDot(s[1:]) || isSingleDot(s[:3]) && s[3] == '.'
	case 6:
		return isSingleDot(s[:3]) && isSingleDot(s[3:])
	}
	return false
}

// ShortenPath implements "shorten a URL's path".
func (u *URL) ShortenPath() {
	if u.Scheme == "file" && len(u.Path) == 1 && isNormalizedDriveLetter(u.Path[0]) {
		return
	}
	if len(u.Path) > 0 {
		u.Path = u.Path[:len(u.Path)-1]
	}
}

// Parse runs the API URL parser: input against base (nil: none), UTF-8.
func Parse(input string, base *URL) (*URL, bool) {
	return ParseEncoded(input, base, nil)
}

// ParseEncoded is Parse with a query encoder for a non-UTF-8 document
// encoding (nil: UTF-8).
func ParseEncoded(input string, base *URL, qe QueryEncoder) (*URL, bool) {
	u, ok := basicParse(input, base, nil, StateNone, qe)
	if !ok {
		return nil, false
	}
	return u, true
}

// BasicParse runs the basic URL parser on url in place with a state
// override (the URL API setters). Modifications made before a failure
// are kept, as the standard specifies; ok reports success.
func BasicParse(input string, url *URL, override State) bool {
	_, ok := basicParse(input, nil, url, override, nil)
	return ok
}

// BasicParseEncoded is BasicParse with a query encoder.
func BasicParseEncoded(input string, url *URL, override State, qe QueryEncoder) bool {
	_, ok := basicParse(input, nil, url, override, qe)
	return ok
}

func stripTabNewline(s string) string {
	if !strings.ContainsAny(s, "\t\n\r") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

// basicParse implements the basic URL parser.
func basicParse(input string, base *URL, url *URL, override State, qe QueryEncoder) (*URL, bool) {
	if len(input) > MaxInput {
		return nil, false
	}
	if url == nil {
		url = &URL{Port: -1}
		i, j := 0, len(input)
		for i < j && input[i] <= 0x20 {
			i++
		}
		for j > i && input[j-1] <= 0x20 {
			j--
		}
		input = input[i:j]
	}
	input = stripTabNewline(input)
	in := []rune(input)
	state := override
	if state == StateNone {
		state = StateSchemeStart
	}
	buf := make([]byte, 0, 64)
	var obuf []byte // opaque path / fragment being built
	atSignSeen, insideBrackets, passwordTokenSeen := false, false, false
	var ub, pb []byte // userinfo being built (authority state)
	special := url.Special()
	remainingStarts := func(p int, c rune) bool { return p+1 < len(in) && in[p+1] == c }
	// The loop runs a bounded number of times per input code point: a
	// pointer decrement always comes with a state change that consumes.
	limit := 8*len(in) + 64
	for p := 0; ; p++ {
		limit--
		if limit < 0 {
			return nil, false
		}
		c := rune(eof)
		if p < len(in) {
			c = in[p]
		}
		switch state {
		case StateSchemeStart:
			if isASCIIAlpha(c) {
				buf = append(buf, byte(toLower(c)))
				state = StateScheme
			} else if override == StateNone {
				state = StateNoScheme
				p--
			} else {
				return url, false
			}
		case StateScheme:
			if isASCIIAlpha(c) || isDigit(c) || c == '+' || c == '-' || c == '.' {
				buf = append(buf, byte(toLower(c)))
			} else if c == ':' {
				bs := string(buf)
				if override != StateNone {
					if url.Special() != IsSpecial(bs) {
						return url, true
					}
					if (url.IncludesCredentials() || url.Port >= 0) && bs == "file" {
						return url, true
					}
					if url.Scheme == "file" && url.HasHost && url.Host == "" {
						return url, true
					}
				}
				url.Scheme = bs
				special = IsSpecial(bs)
				if override != StateNone {
					if url.Port == DefaultPort(url.Scheme) {
						url.Port = -1
					}
					return url, true
				}
				buf = buf[:0]
				switch {
				case url.Scheme == "file":
					state = StateFile
				case special && base != nil && base.Scheme == url.Scheme:
					state = StateSpecialRelativeOrAuthority
				case special:
					state = StateSpecialAuthoritySlashes
				case remainingStarts(p, '/'):
					state = StatePathOrAuthority
					p++
				default:
					url.Opaque = true
					url.OpaquePath = ""
					state = StateOpaquePath
				}
			} else if override == StateNone {
				buf = buf[:0]
				state = StateNoScheme
				p = -1
			} else {
				return url, false
			}
		case StateNoScheme:
			if base == nil || (base.Opaque && c != '#') {
				return nil, false
			} else if base.Opaque && c == '#' {
				url.Scheme, special = base.Scheme, base.Special()
				url.Opaque, url.OpaquePath = true, base.OpaquePath
				url.Query, url.HasQuery = base.Query, base.HasQuery
				url.Fragment, url.HasFragment = "", true
				state = StateFragment
			} else if base.Scheme != "file" {
				state = StateRelative
				p--
			} else {
				state = StateFile
				p--
			}
		case StateSpecialRelativeOrAuthority:
			if c == '/' && remainingStarts(p, '/') {
				state = StateSpecialAuthorityIgnoreSlashes
				p++
			} else {
				state = StateRelative
				p--
			}
		case StatePathOrAuthority:
			if c == '/' {
				state = StateAuthority
			} else {
				state = StatePath
				p--
			}
		case StateRelative:
			url.Scheme, special = base.Scheme, base.Special()
			if c == '/' || (special && c == '\\') {
				state = StateRelativeSlash
			} else {
				url.Username, url.Password = base.Username, base.Password
				url.Host, url.HasHost, url.Port = base.Host, base.HasHost, base.Port
				url.Path = append([]string(nil), base.Path...)
				url.Query, url.HasQuery = base.Query, base.HasQuery
				if c == '?' {
					url.Query, url.HasQuery = "", true
					state = StateQuery
				} else if c == '#' {
					url.Fragment, url.HasFragment = "", true
					state = StateFragment
				} else if c != eof {
					url.Query, url.HasQuery = "", false
					url.ShortenPath()
					state = StatePath
					p--
				}
			}
		case StateRelativeSlash:
			if special && (c == '/' || c == '\\') {
				state = StateSpecialAuthorityIgnoreSlashes
			} else if c == '/' {
				state = StateAuthority
			} else {
				url.Username, url.Password = base.Username, base.Password
				url.Host, url.HasHost, url.Port = base.Host, base.HasHost, base.Port
				state = StatePath
				p--
			}
		case StateSpecialAuthoritySlashes:
			if c == '/' && remainingStarts(p, '/') {
				state = StateSpecialAuthorityIgnoreSlashes
				p++
			} else {
				state = StateSpecialAuthorityIgnoreSlashes
				p--
			}
		case StateSpecialAuthorityIgnoreSlashes:
			if c != '/' && c != '\\' {
				state = StateAuthority
				p--
			}
		case StateAuthority:
			if c == '@' {
				// Userinfo accumulates in ub/pb and is stored when the
				// authority ends: copying it at every '@' was quadratic.
				if atSignSeen {
					if passwordTokenSeen {
						pb = append(pb, "%40"...)
					} else {
						ub = append(ub, "%40"...)
					}
				}
				atSignSeen = true
				for _, cp := range string(buf) {
					if cp == ':' && !passwordTokenSeen {
						passwordTokenSeen = true
						continue
					}
					if passwordTokenSeen {
						pb = appendPct(pb, cp, &UserinfoSet)
					} else {
						ub = appendPct(ub, cp, &UserinfoSet)
					}
				}
				buf = buf[:0]
			} else if c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\') {
				if atSignSeen && len(buf) == 0 {
					return nil, false
				}
				if atSignSeen {
					url.Username, url.Password = string(ub), string(pb)
				}
				p -= utf8.RuneCount(buf) + 1
				buf = buf[:0]
				state = StateHost
			} else {
				buf = utf8.AppendRune(buf, c)
			}
		case StateHost, StateHostname:
			if override != StateNone && url.Scheme == "file" {
				p--
				state = StateFileHost
			} else if c == ':' && !insideBrackets {
				if len(buf) == 0 {
					return url, false
				}
				if override == StateHostname {
					return url, false
				}
				h, ok := ParseHost(string(buf), !special)
				if !ok {
					return url, false
				}
				url.Host, url.HasHost = h, true
				buf = buf[:0]
				state = StatePort
			} else if c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\') {
				p--
				if special && len(buf) == 0 {
					return url, false
				} else if override != StateNone && len(buf) == 0 && (url.IncludesCredentials() || url.Port >= 0) {
					return url, false
				}
				h, ok := ParseHost(string(buf), !special)
				if !ok {
					return url, false
				}
				url.Host, url.HasHost = h, true
				buf = buf[:0]
				state = StatePathStart
				if override != StateNone {
					return url, true
				}
			} else {
				if c == '[' {
					insideBrackets = true
				}
				if c == ']' {
					insideBrackets = false
				}
				buf = utf8.AppendRune(buf, c)
			}
		case StatePort:
			if isDigit(c) {
				buf = utf8.AppendRune(buf, c)
			} else if c == eof || c == '/' || c == '?' || c == '#' || (special && c == '\\') || override != StateNone {
				if len(buf) != 0 {
					s := strings.TrimLeft(string(buf), "0")
					if len(s) > 5 {
						return url, false
					}
					port := 0
					if s != "" {
						port, _ = strconv.Atoi(s)
					}
					if port > 65535 {
						return url, false
					}
					if port == DefaultPort(url.Scheme) {
						url.Port = -1
					} else {
						url.Port = port
					}
					buf = buf[:0]
					if override != StateNone {
						return url, true
					}
				}
				if override != StateNone {
					return url, false
				}
				state = StatePathStart
				p--
			} else {
				return url, false
			}
		case StateFile:
			url.Scheme, special = "file", true
			url.Host, url.HasHost = "", true
			if c == '/' || c == '\\' {
				state = StateFileSlash
			} else if base != nil && base.Scheme == "file" {
				url.Host, url.HasHost = base.Host, base.HasHost
				url.Path = append([]string(nil), base.Path...)
				url.Query, url.HasQuery = base.Query, base.HasQuery
				if c == '?' {
					url.Query, url.HasQuery = "", true
					state = StateQuery
				} else if c == '#' {
					url.Fragment, url.HasFragment = "", true
					state = StateFragment
				} else if c != eof {
					url.Query, url.HasQuery = "", false
					if !startsWithDriveLetter(in[p:]) {
						url.ShortenPath()
					} else {
						url.Path = nil
					}
					state = StatePath
					p--
				}
			} else {
				state = StatePath
				p--
			}
		case StateFileSlash:
			if c == '/' || c == '\\' {
				state = StateFileHost
			} else {
				if base != nil && base.Scheme == "file" {
					url.Host, url.HasHost = base.Host, base.HasHost
					if !startsWithDriveLetter(in[min(p, len(in)):]) && len(base.Path) > 0 && isNormalizedDriveLetter(base.Path[0]) {
						url.Path = append(url.Path, base.Path[0])
					}
				}
				state = StatePath
				p--
			}
		case StateFileHost:
			if c == eof || c == '/' || c == '\\' || c == '?' || c == '#' {
				p--
				if override == StateNone && isWindowsDriveLetter(buf) {
					state = StatePath
				} else if len(buf) == 0 {
					url.Host, url.HasHost = "", true
					if override != StateNone {
						return url, true
					}
					state = StatePathStart
				} else {
					h, ok := ParseHost(string(buf), !special)
					if !ok {
						return url, false
					}
					if h == "localhost" {
						h = ""
					}
					url.Host, url.HasHost = h, true
					if override != StateNone {
						return url, true
					}
					buf = buf[:0]
					state = StatePathStart
				}
			} else {
				buf = utf8.AppendRune(buf, c)
			}
		case StatePathStart:
			if special {
				state = StatePath
				if c != '/' && c != '\\' {
					p--
				}
			} else if override == StateNone && c == '?' {
				url.Query, url.HasQuery = "", true
				state = StateQuery
			} else if override == StateNone && c == '#' {
				url.Fragment, url.HasFragment = "", true
				state = StateFragment
			} else if c != eof {
				state = StatePath
				if c != '/' {
					p--
				}
			} else if override != StateNone && !url.HasHost {
				url.Path = append(url.Path, "")
			}
		case StatePath:
			slash := c == '/' || (special && c == '\\')
			if c == eof || slash || (override == StateNone && (c == '?' || c == '#')) {
				if isDoubleDot(buf) {
					url.ShortenPath()
					if !slash {
						url.Path = append(url.Path, "")
					}
				} else if isSingleDot(buf) {
					if !slash {
						url.Path = append(url.Path, "")
					}
				} else {
					if url.Scheme == "file" && len(url.Path) == 0 && isWindowsDriveLetter(buf) {
						buf[1] = ':'
					}
					url.Path = append(url.Path, string(buf))
				}
				buf = buf[:0]
				if c == '?' {
					url.Query, url.HasQuery = "", true
					state = StateQuery
				}
				if c == '#' {
					url.Fragment, url.HasFragment = "", true
					state = StateFragment
				}
			} else {
				buf = appendPct(buf, c, &PathSet)
			}
		case StateOpaquePath:
			if c == '?' || c == '#' || c == eof {
				url.OpaquePath += string(obuf)
				obuf = obuf[:0]
			}
			if c == '?' {
				url.Query, url.HasQuery = "", true
				state = StateQuery
			} else if c == '#' {
				url.Fragment, url.HasFragment = "", true
				state = StateFragment
			} else if c == ' ' {
				if next := p + 1; next < len(in) && (in[next] == '?' || in[next] == '#') {
					obuf = append(obuf, "%20"...)
				} else {
					obuf = append(obuf, ' ')
				}
			} else if c != eof {
				obuf = appendPct(obuf, c, &C0ControlSet)
			}
		case StateQuery:
			if (override == StateNone && c == '#') || c == eof {
				s := string(buf)
				if qe != nil && special && url.Scheme != "ws" && url.Scheme != "wss" {
					url.Query += qe(s, special)
				} else if special {
					url.Query += PercentEncode(s, &SpecialQuerySet)
				} else {
					url.Query += PercentEncode(s, &QuerySet)
				}
				url.HasQuery = true
				buf = buf[:0]
				if c == '#' {
					url.Fragment, url.HasFragment = "", true
					state = StateFragment
				}
			} else if c != eof {
				buf = utf8.AppendRune(buf, c)
			}
		case StateFragment:
			if c != eof {
				obuf = appendPct(obuf, c, &FragmentSet)
			} else {
				url.Fragment += string(obuf)
				url.HasFragment = true
			}
		}
		if p >= len(in) {
			break
		}
	}
	return url, true
}

// PathString is the URL path serializer.
func (u *URL) PathString() string {
	if u.Opaque {
		return u.OpaquePath
	}
	n := 0
	for _, s := range u.Path {
		n += 1 + len(s)
	}
	b := make([]byte, 0, n)
	for _, s := range u.Path {
		b = append(b, '/')
		b = append(b, s...)
	}
	return string(b)
}

// HostPort is the host and port as the URL API's host getter shows them
// ("" for a null host).
func (u *URL) HostPort() string {
	if !u.HasHost {
		return ""
	}
	if u.Port < 0 {
		return u.Host
	}
	return u.Host + ":" + strconv.Itoa(u.Port)
}

// Serialize is the URL serializer.
func (u *URL) Serialize(excludeFragment bool) string {
	var b strings.Builder
	b.WriteString(u.Scheme)
	b.WriteByte(':')
	if u.HasHost {
		b.WriteString("//")
		if u.IncludesCredentials() {
			b.WriteString(u.Username)
			if u.Password != "" {
				b.WriteByte(':')
				b.WriteString(u.Password)
			}
			b.WriteByte('@')
		}
		b.WriteString(u.HostPort())
	} else if !u.Opaque && len(u.Path) > 1 && u.Path[0] == "" {
		b.WriteString("/.")
	}
	b.WriteString(u.PathString())
	if u.HasQuery {
		b.WriteByte('?')
		b.WriteString(u.Query)
	}
	if !excludeFragment && u.HasFragment {
		b.WriteByte('#')
		b.WriteString(u.Fragment)
	}
	return b.String()
}

// String is the href.
func (u *URL) String() string { return u.Serialize(false) }

// Origin returns the serialized origin ("null" for opaque origins). A
// blob: URL has the origin of the http(s) URL in its path; registry
// lookups are the caller's business.
func (u *URL) Origin() string {
	switch u.Scheme {
	case "blob":
		if inner := u.BlobInner(); inner != nil {
			return inner.Origin()
		}
		return "null"
	case "ftp", "http", "https", "ws", "wss":
		return u.Scheme + "://" + u.HostPort()
	}
	return "null"
}
