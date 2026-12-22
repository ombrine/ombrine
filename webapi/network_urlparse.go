package webapi

// WHATWG URL Standard: basic URL parser, host parser and serializer.
//
// netload's parser builds on net/url and is good enough for loading, but
// the URL API exposes every component and must follow the standard
// exactly, so the URL class uses this self-contained implementation.

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// maxURLInput bounds the length of URL strings parsed by the URL API.
const maxURLInput = 8 << 20

// urlRec is a URL record.
type urlRec struct {
	scheme   string
	username string
	password string
	host     string
	hasHost  bool
	port     int // -1: null
	path     []string
	opaque   bool   // has an opaque path
	opath    string // the opaque path
	query    string
	hasQuery bool
	frag     string
	hasFrag  bool
}

func (u *urlRec) clone() *urlRec {
	c := *u
	c.path = append([]string(nil), u.path...)
	return &c
}

var specialPorts = map[string]int{"ftp": 21, "file": -1, "http": 80, "https": 443, "ws": 80, "wss": 443}

func isSpecialScheme(s string) bool { _, ok := specialPorts[s]; return ok }

func (u *urlRec) special() bool { return isSpecialScheme(u.scheme) }

func (u *urlRec) includesCredentials() bool { return u.username != "" || u.password != "" }

func (u *urlRec) cannotHaveCredentials() bool {
	return !u.hasHost || u.host == "" || u.scheme == "file"
}

func defaultPort(scheme string) int {
	if p, ok := specialPorts[scheme]; ok {
		return p
	}
	return -1
}

type urlState int

const (
	stNone urlState = iota
	stSchemeStart
	stScheme
	stNoScheme
	stSpecialRelativeOrAuthority
	stPathOrAuthority
	stRelative
	stRelativeSlash
	stSpecialAuthoritySlashes
	stSpecialAuthorityIgnoreSlashes
	stAuthority
	stHost
	stHostname
	stPort
	stFile
	stFileSlash
	stFileHost
	stPathStart
	stPath
	stOpaquePath
	stQuery
	stFragment
)

const eof = -1

// percent-encode sets
func inC0Control(c rune) bool { return c < 0x20 || c > 0x7e }
func inFragmentSet(c rune) bool {
	return inC0Control(c) || c == ' ' || c == '"' || c == '<' || c == '>' || c == '`'
}
func inQuerySet(c rune) bool {
	return inC0Control(c) || c == ' ' || c == '"' || c == '#' || c == '<' || c == '>'
}
func inSpecialQuerySet(c rune) bool { return inQuerySet(c) || c == '\'' }
func inPathSet(c rune) bool {
	return inQuerySet(c) || c == '?' || c == '^' || c == '`' || c == '{' || c == '}'
}
func inUserinfoSet(c rune) bool {
	return inPathSet(c) || c == '/' || c == ':' || c == ';' || c == '=' || c == '@' || (c >= '[' && c <= '^') || c == '|'
}
func inComponentSet(c rune) bool {
	return inUserinfoSet(c) || (c >= '$' && c <= '&') || c == '+' || c == ','
}
func inFormSet(c rune) bool {
	return inComponentSet(c) || c == '!' || (c >= '\'' && c <= ')') || c == '~'
}

const upperHex = "0123456789ABCDEF"

// pctEncodeRune appends the UTF-8 percent-encoding of c (if in set).
func pctEncodeRune(b *strings.Builder, c rune, set func(rune) bool) {
	if !set(c) {
		b.WriteRune(c)
		return
	}
	var buf [4]byte
	n := utf8.EncodeRune(buf[:], c)
	for _, x := range buf[:n] {
		b.WriteByte('%')
		b.WriteByte(upperHex[x>>4])
		b.WriteByte(upperHex[x&15])
	}
}

// pctEncodeString percent-encodes s with set.
func pctEncodeString(s string, set func(rune) bool) string {
	need := false
	for _, c := range s {
		if set(c) {
			need = true
			break
		}
	}
	if !need {
		return s
	}
	var b strings.Builder
	for _, c := range s {
		pctEncodeRune(&b, c, set)
	}
	return b.String()
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// pctDecode percent-decodes bytes.
func pctDecode(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && hexVal(s[i+1]) >= 0 && hexVal(s[i+2]) >= 0 {
			out = append(out, byte(hexVal(s[i+1])<<4|hexVal(s[i+2])))
			i += 2
			continue
		}
		out = append(out, c)
	}
	return out
}

func isASCIIAlphaR(c rune) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigitR(c rune) bool      { return c >= '0' && c <= '9' }

func isWindowsDriveLetter(s []rune) bool {
	return len(s) == 2 && isASCIIAlphaR(s[0]) && (s[1] == ':' || s[1] == '|')
}

func isNormalizedDriveLetter(s string) bool {
	return len(s) == 2 && isASCIIAlphaR(rune(s[0])) && s[1] == ':'
}

func startsWithDriveLetter(r []rune) bool {
	if len(r) < 2 || !isWindowsDriveLetter(r[:2]) {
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

func isSingleDot(s string) bool { return s == "." || strings.EqualFold(s, "%2e") }
func isDoubleDot(s string) bool {
	switch strings.ToLower(s) {
	case "..", ".%2e", "%2e.", "%2e%2e":
		return true
	}
	return false
}

func (u *urlRec) shortenPath() {
	if u.scheme == "file" && len(u.path) == 1 && isNormalizedDriveLetter(u.path[0]) {
		return
	}
	if len(u.path) > 0 {
		u.path = u.path[:len(u.path)-1]
	}
}

// parseURL is the API URL parser (no fragment-less variants needed).
func parseURL(input string, base *urlRec) (*urlRec, bool) {
	u, ok := basicParse(input, base, nil, stNone)
	if !ok {
		// never hand out the half-filled record of a failed parse (callers
		// that ignore ok would use it as a base)
		return nil, false
	}
	return u, true
}

// parseURLWithBase parses input against an optional base string.
func parseURLWithBase(input, base string, hasBase bool) (*urlRec, bool) {
	var b *urlRec
	if hasBase {
		var ok bool
		b, ok = parseURL(base, nil)
		if !ok {
			return nil, false
		}
	}
	return parseURL(input, b)
}

// basicParse implements the basic URL parser. When url is non-nil it is
// modified in place (setters, with stateOverride); the result is
// (url, ok). With a state override, ok=false means failure and the url
// may be partially unchanged (setters ignore failures).
func basicParse(input string, base *urlRec, url *urlRec, override urlState) (*urlRec, bool) {
	if len(input) > maxURLInput {
		return nil, false
	}
	if url == nil {
		url = &urlRec{port: -1}
		// strip leading/trailing C0 control or space
		i, j := 0, len(input)
		for i < j && input[i] <= 0x20 {
			i++
		}
		for j > i && input[j-1] <= 0x20 {
			j--
		}
		input = input[i:j]
	}
	if strings.ContainsAny(input, "\t\n\r") {
		input = strings.Map(func(r rune) rune {
			if r == '\t' || r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, input)
	}
	in := []rune(input)
	state := override
	if state == stNone {
		state = stSchemeStart
	}
	var buf []rune
	atSignSeen, insideBrackets, passwordTokenSeen := false, false, false
	remainingStarts := func(p int, s string) bool {
		rs := []rune(s)
		if p+1+len(rs) > len(in) {
			return false
		}
		for k, r := range rs {
			if in[p+1+k] != r {
				return false
			}
		}
		return true
	}
	// The loop runs at most a few times per input code point (pointer
	// decrements always come with a state change that consumes).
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
		case stSchemeStart:
			if isASCIIAlphaR(c) {
				buf = append(buf, toLowerR(c))
				state = stScheme
			} else if override == stNone {
				state = stNoScheme
				p--
			} else {
				return url, false
			}
		case stScheme:
			if isASCIIAlphaR(c) || isDigitR(c) || c == '+' || c == '-' || c == '.' {
				buf = append(buf, toLowerR(c))
			} else if c == ':' {
				bs := string(buf)
				if override != stNone {
					if url.special() != isSpecialScheme(bs) {
						return url, true
					}
					if (url.includesCredentials() || url.port >= 0) && bs == "file" {
						return url, true
					}
					if url.scheme == "file" && url.hasHost && url.host == "" {
						return url, true
					}
				}
				url.scheme = bs
				if override != stNone {
					if url.port == defaultPort(url.scheme) {
						url.port = -1
					}
					return url, true
				}
				buf = buf[:0]
				switch {
				case url.scheme == "file":
					state = stFile
				case url.special() && base != nil && base.scheme == url.scheme:
					state = stSpecialRelativeOrAuthority
				case url.special():
					state = stSpecialAuthoritySlashes
				case remainingStarts(p, "/"):
					state = stPathOrAuthority
					p++
				default:
					url.opaque = true
					url.opath = ""
					state = stOpaquePath
				}
			} else if override == stNone {
				buf = buf[:0]
				state = stNoScheme
				p = -1
			} else {
				return url, false
			}
		case stNoScheme:
			if base == nil || (base.opaque && c != '#') {
				return nil, false
			} else if base.opaque && c == '#' {
				url.scheme = base.scheme
				url.opaque, url.opath = true, base.opath
				url.query, url.hasQuery = base.query, base.hasQuery
				url.frag, url.hasFrag = "", true
				state = stFragment
			} else if base.scheme != "file" {
				state = stRelative
				p--
			} else {
				state = stFile
				p--
			}
		case stSpecialRelativeOrAuthority:
			if c == '/' && remainingStarts(p, "/") {
				state = stSpecialAuthorityIgnoreSlashes
				p++
			} else {
				state = stRelative
				p--
			}
		case stPathOrAuthority:
			if c == '/' {
				state = stAuthority
			} else {
				state = stPath
				p--
			}
		case stRelative:
			url.scheme = base.scheme
			if c == '/' {
				state = stRelativeSlash
			} else if url.special() && c == '\\' {
				state = stRelativeSlash
			} else {
				url.username, url.password = base.username, base.password
				url.host, url.hasHost, url.port = base.host, base.hasHost, base.port
				url.path = append([]string(nil), base.path...)
				url.query, url.hasQuery = base.query, base.hasQuery
				if c == '?' {
					url.query, url.hasQuery = "", true
					state = stQuery
				} else if c == '#' {
					url.frag, url.hasFrag = "", true
					state = stFragment
				} else if c != eof {
					url.query, url.hasQuery = "", false
					url.shortenPath()
					state = stPath
					p--
				}
			}
		case stRelativeSlash:
			if url.special() && (c == '/' || c == '\\') {
				state = stSpecialAuthorityIgnoreSlashes
			} else if c == '/' {
				state = stAuthority
			} else {
				url.username, url.password = base.username, base.password
				url.host, url.hasHost, url.port = base.host, base.hasHost, base.port
				state = stPath
				p--
			}
		case stSpecialAuthoritySlashes:
			if c == '/' && remainingStarts(p, "/") {
				state = stSpecialAuthorityIgnoreSlashes
				p++
			} else {
				state = stSpecialAuthorityIgnoreSlashes
				p--
			}
		case stSpecialAuthorityIgnoreSlashes:
			if c != '/' && c != '\\' {
				state = stAuthority
				p--
			}
		case stAuthority:
			if c == '@' {
				if atSignSeen {
					buf = append([]rune("%40"), buf...)
				}
				atSignSeen = true
				var ub, pb strings.Builder
				ub.WriteString(url.username)
				pb.WriteString(url.password)
				for _, cp := range buf {
					if cp == ':' && !passwordTokenSeen {
						passwordTokenSeen = true
						continue
					}
					if passwordTokenSeen {
						pctEncodeRune(&pb, cp, inUserinfoSet)
					} else {
						pctEncodeRune(&ub, cp, inUserinfoSet)
					}
				}
				url.username, url.password = ub.String(), pb.String()
				buf = buf[:0]
			} else if c == eof || c == '/' || c == '?' || c == '#' || (url.special() && c == '\\') {
				if atSignSeen && len(buf) == 0 {
					return nil, false
				}
				p -= len(buf) + 1
				buf = buf[:0]
				state = stHost
			} else {
				buf = append(buf, c)
			}
		case stHost, stHostname:
			if override != stNone && url.scheme == "file" {
				p--
				state = stFileHost
			} else if c == ':' && !insideBrackets {
				if len(buf) == 0 {
					return url, false
				}
				if override == stHostname {
					return url, false
				}
				h, ok := parseHost(string(buf), !url.special())
				if !ok {
					return url, false
				}
				url.host, url.hasHost = h, true
				buf = buf[:0]
				state = stPort
			} else if c == eof || c == '/' || c == '?' || c == '#' || (url.special() && c == '\\') {
				p--
				if url.special() && len(buf) == 0 {
					return url, false
				} else if override != stNone && len(buf) == 0 && (url.includesCredentials() || url.port >= 0) {
					return url, false
				}
				h, ok := parseHost(string(buf), !url.special())
				if !ok {
					return url, false
				}
				url.host, url.hasHost = h, true
				buf = buf[:0]
				state = stPathStart
				if override != stNone {
					return url, true
				}
			} else {
				if c == '[' {
					insideBrackets = true
				}
				if c == ']' {
					insideBrackets = false
				}
				buf = append(buf, c)
			}
		case stPort:
			if isDigitR(c) {
				buf = append(buf, c)
			} else if c == eof || c == '/' || c == '?' || c == '#' || (url.special() && c == '\\') || override != stNone {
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
					if port == defaultPort(url.scheme) {
						url.port = -1
					} else {
						url.port = port
					}
					buf = buf[:0]
					if override != stNone {
						return url, true
					}
				}
				if override != stNone {
					return url, false
				}
				state = stPathStart
				p--
			} else {
				return url, false
			}
		case stFile:
			url.scheme = "file"
			url.host, url.hasHost = "", true
			if c == '/' || c == '\\' {
				state = stFileSlash
			} else if base != nil && base.scheme == "file" {
				url.host, url.hasHost = base.host, base.hasHost
				url.path = append([]string(nil), base.path...)
				url.query, url.hasQuery = base.query, base.hasQuery
				if c == '?' {
					url.query, url.hasQuery = "", true
					state = stQuery
				} else if c == '#' {
					url.frag, url.hasFrag = "", true
					state = stFragment
				} else if c != eof {
					url.query, url.hasQuery = "", false
					if !startsWithDriveLetter(in[p:]) {
						url.shortenPath()
					} else {
						url.path = nil
					}
					state = stPath
					p--
				}
			} else {
				state = stPath
				p--
			}
		case stFileSlash:
			if c == '/' || c == '\\' {
				state = stFileHost
			} else {
				if base != nil && base.scheme == "file" {
					url.host, url.hasHost = base.host, base.hasHost
					if !startsWithDriveLetter(in[min(p, len(in)):]) && len(base.path) > 0 && isNormalizedDriveLetter(base.path[0]) {
						url.path = append(url.path, base.path[0])
					}
				}
				state = stPath
				p--
			}
		case stFileHost:
			if c == eof || c == '/' || c == '\\' || c == '?' || c == '#' {
				p--
				if override == stNone && isWindowsDriveLetter(buf) {
					state = stPath
				} else if len(buf) == 0 {
					url.host, url.hasHost = "", true
					if override != stNone {
						return url, true
					}
					state = stPathStart
				} else {
					h, ok := parseHost(string(buf), !url.special())
					if !ok {
						return url, false
					}
					if h == "localhost" {
						h = ""
					}
					url.host, url.hasHost = h, true
					if override != stNone {
						return url, true
					}
					buf = buf[:0]
					state = stPathStart
				}
			} else {
				buf = append(buf, c)
			}
		case stPathStart:
			if url.special() {
				state = stPath
				if c != '/' && c != '\\' {
					p--
				}
			} else if override == stNone && c == '?' {
				url.query, url.hasQuery = "", true
				state = stQuery
			} else if override == stNone && c == '#' {
				url.frag, url.hasFrag = "", true
				state = stFragment
			} else if c != eof {
				state = stPath
				if c != '/' {
					p--
				}
			} else if override != stNone && !url.hasHost {
				url.path = append(url.path, "")
			}
		case stPath:
			slash := c == '/' || (url.special() && c == '\\')
			if c == eof || slash || (override == stNone && (c == '?' || c == '#')) {
				bs := string(buf)
				if isDoubleDot(bs) {
					url.shortenPath()
					if !slash {
						url.path = append(url.path, "")
					}
				} else if isSingleDot(bs) && !slash {
					url.path = append(url.path, "")
				} else if !isSingleDot(bs) {
					if url.scheme == "file" && len(url.path) == 0 && isWindowsDriveLetter(buf) {
						bs = string(buf[0]) + ":"
					}
					url.path = append(url.path, bs)
				}
				buf = buf[:0]
				if c == '?' {
					url.query, url.hasQuery = "", true
					state = stQuery
				}
				if c == '#' {
					url.frag, url.hasFrag = "", true
					state = stFragment
				}
			} else {
				var b strings.Builder
				pctEncodeRune(&b, c, inPathSet)
				buf = append(buf, []rune(b.String())...)
			}
		case stOpaquePath:
			if c == '?' {
				url.query, url.hasQuery = "", true
				state = stQuery
			} else if c == '#' {
				url.frag, url.hasFrag = "", true
				state = stFragment
			} else if c != eof {
				var b strings.Builder
				b.WriteString(url.opath)
				pctEncodeRune(&b, c, inC0Control)
				url.opath = b.String()
			}
		case stQuery:
			if (override == stNone && c == '#') || c == eof {
				set := inQuerySet
				if url.special() {
					set = inSpecialQuerySet
				}
				url.query += pctEncodeString(string(buf), set)
				url.hasQuery = true
				buf = buf[:0]
				if c == '#' {
					url.frag, url.hasFrag = "", true
					state = stFragment
				}
			} else if c != eof {
				buf = append(buf, c)
			}
		case stFragment:
			if c != eof {
				var b strings.Builder
				pctEncodeRune(&b, c, inFragmentSet)
				url.frag += b.String()
				url.hasFrag = true
			}
		}
		if p >= len(in) {
			break
		}
	}
	return url, true
}

func toLowerR(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

// ---------------------------------------------------------------------------
// Host parsing

func isForbiddenHostCP(c rune) bool {
	switch c {
	case 0, '\t', '\n', '\r', ' ', '#', '/', ':', '<', '>', '?', '@', '[', '\\', ']', '^', '|':
		return true
	}
	return false
}

func isForbiddenDomainCP(c rune) bool {
	return isForbiddenHostCP(c) || (c >= 0 && c <= 0x1f) || c == '%' || c == 0x7f
}

var idnaProfile = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.CheckJoiners(true),
	idna.CheckHyphens(false),
	idna.StrictDomainName(false),
	idna.VerifyDNSLength(false),
	idna.Transitional(false),
)

// domainToASCII implements "domain to ASCII" with beStrict=false.
func domainToASCII(d string) (string, bool) {
	ascii := true
	for i := 0; i < len(d); i++ {
		if d[i] >= 0x80 {
			ascii = false
			break
		}
	}
	lower := strings.ToLower(d)
	var out string
	if ascii && !strings.Contains(lower, "xn--") {
		out = lower
	} else {
		r, err := idnaProfile.ToASCII(d)
		if err != nil {
			return "", false
		}
		out = r
	}
	if out == "" {
		return "", false
	}
	for _, c := range out {
		if isForbiddenDomainCP(c) {
			return "", false
		}
	}
	return out, true
}

// parseHost implements the host parser; the result is the serialized host.
func parseHost(input string, isOpaque bool) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") || len(input) < 2 {
			return "", false
		}
		addr, ok := parseIPv6(input[1 : len(input)-1])
		if !ok {
			return "", false
		}
		return "[" + serializeIPv6(addr) + "]", true
	}
	if isOpaque {
		for _, c := range input {
			if isForbiddenHostCP(c) {
				return "", false
			}
		}
		return pctEncodeString(input, inC0Control), true
	}
	domain := utf8Decode(pctDecode(input))
	ascii, ok := domainToASCII(domain)
	if !ok {
		return "", false
	}
	if endsInNumber(ascii) {
		v, ok := parseIPv4(ascii)
		if !ok {
			return "", false
		}
		return serializeIPv4(v), true
	}
	return ascii, true
}

// utf8Decode decodes bytes as UTF-8 without BOM, replacing errors.
func utf8Decode(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

func endsInNumber(s string) bool {
	parts := strings.Split(s, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" {
		all := true
		for i := 0; i < len(last); i++ {
			if last[i] < '0' || last[i] > '9' {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	_, ok := parseIPv4Number(last)
	return ok
}

// parseIPv4Number returns the value (saturated at 1<<40) and ok.
func parseIPv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	r := uint64(10)
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		s = s[2:]
		r = 16
	} else if len(s) >= 2 && s[0] == '0' {
		s = s[1:]
		r = 8
	}
	if s == "" {
		return 0, true
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		d := hexVal(s[i])
		if d < 0 || uint64(d) >= r {
			return 0, false
		}
		if v < 1<<40 {
			v = v*r + uint64(d)
		}
	}
	if v > 1<<40 {
		v = 1 << 40
	}
	return v, true
}

func parseIPv4(s string) (uint32, bool) {
	parts := strings.Split(s, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return 0, false
	}
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		n, ok := parseIPv4Number(p)
		if !ok {
			return 0, false
		}
		nums[i] = n
	}
	for _, n := range nums[:len(nums)-1] {
		if n > 255 {
			return 0, false
		}
	}
	last := nums[len(nums)-1]
	if last >= uint64(1)<<(8*(5-len(nums))) {
		return 0, false
	}
	v := last
	for i, n := range nums[:len(nums)-1] {
		v += n << (8 * (3 - i))
	}
	return uint32(v), true
}

func serializeIPv4(v uint32) string {
	return strconv.Itoa(int(v>>24)) + "." + strconv.Itoa(int(v>>16&255)) + "." + strconv.Itoa(int(v>>8&255)) + "." + strconv.Itoa(int(v&255))
}

func parseIPv6(s string) ([8]uint16, bool) {
	var addr [8]uint16
	in := []byte(s)
	pieceIndex, compress, p := 0, -1, 0
	at := func(i int) int {
		if i < len(in) {
			return int(in[i])
		}
		return eof
	}
	if at(p) == ':' {
		if at(p+1) != ':' {
			return addr, false
		}
		p += 2
		pieceIndex++
		compress = pieceIndex
	}
	for at(p) != eof {
		if pieceIndex == 8 {
			return addr, false
		}
		if at(p) == ':' {
			if compress != -1 {
				return addr, false
			}
			p++
			pieceIndex++
			compress = pieceIndex
			continue
		}
		value, length := 0, 0
		for length < 4 && at(p) != eof && hexVal(byte(at(p))) >= 0 {
			value = value*16 + hexVal(byte(at(p)))
			p++
			length++
		}
		if at(p) == '.' {
			if length == 0 {
				return addr, false
			}
			p -= length
			if pieceIndex > 6 {
				return addr, false
			}
			numbersSeen := 0
			for at(p) != eof {
				ipv4Piece := -1
				if numbersSeen > 0 {
					if at(p) == '.' && numbersSeen < 4 {
						p++
					} else {
						return addr, false
					}
				}
				if c := at(p); c == eof || c < '0' || c > '9' {
					return addr, false
				}
				for c := at(p); c != eof && c >= '0' && c <= '9'; c = at(p) {
					n := c - '0'
					if ipv4Piece == -1 {
						ipv4Piece = n
					} else if ipv4Piece == 0 {
						return addr, false
					} else {
						ipv4Piece = ipv4Piece*10 + n
					}
					if ipv4Piece > 255 {
						return addr, false
					}
					p++
				}
				addr[pieceIndex] = addr[pieceIndex]*0x100 + uint16(ipv4Piece)
				numbersSeen++
				if numbersSeen == 2 || numbersSeen == 4 {
					pieceIndex++
				}
			}
			if numbersSeen != 4 {
				return addr, false
			}
			break
		} else if at(p) == ':' {
			p++
			if at(p) == eof {
				return addr, false
			}
		} else if at(p) != eof {
			return addr, false
		}
		addr[pieceIndex] = uint16(value)
		pieceIndex++
	}
	if compress != -1 {
		swaps := pieceIndex - compress
		pieceIndex = 7
		for pieceIndex != 0 && swaps > 0 {
			addr[pieceIndex], addr[compress+swaps-1] = addr[compress+swaps-1], addr[pieceIndex]
			pieceIndex--
			swaps--
		}
	} else if pieceIndex != 8 {
		return addr, false
	}
	return addr, true
}

func serializeIPv6(a [8]uint16) string {
	// longest run of >=2 zero pieces (first wins)
	best, bestLen := -1, 1
	for i := 0; i < 8; {
		if a[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && a[j] == 0 {
			j++
		}
		if j-i > bestLen {
			best, bestLen = i, j-i
		}
		i = j
	}
	var b strings.Builder
	ignore0 := false
	for i := 0; i < 8; i++ {
		if ignore0 && a[i] == 0 {
			continue
		}
		ignore0 = false
		if best == i {
			if i == 0 {
				b.WriteString("::")
			} else {
				b.WriteString(":")
			}
			ignore0 = true
			continue
		}
		b.WriteString(strconv.FormatUint(uint64(a[i]), 16))
		if i != 7 {
			b.WriteByte(':')
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Serialization

func (u *urlRec) pathString() string {
	if u.opaque {
		return u.opath
	}
	var b strings.Builder
	for _, s := range u.path {
		b.WriteByte('/')
		b.WriteString(s)
	}
	return b.String()
}

func (u *urlRec) hostPort() string {
	if !u.hasHost {
		return ""
	}
	if u.port < 0 {
		return u.host
	}
	return u.host + ":" + strconv.Itoa(u.port)
}

func (u *urlRec) serialize(excludeFragment bool) string {
	var b strings.Builder
	b.WriteString(u.scheme)
	b.WriteByte(':')
	if u.hasHost {
		b.WriteString("//")
		if u.includesCredentials() {
			b.WriteString(u.username)
			if u.password != "" {
				b.WriteByte(':')
				b.WriteString(u.password)
			}
			b.WriteByte('@')
		}
		b.WriteString(u.hostPort())
	} else if !u.opaque && len(u.path) > 1 && u.path[0] == "" {
		b.WriteString("/.")
	}
	b.WriteString(u.pathString())
	if u.hasQuery {
		b.WriteByte('?')
		b.WriteString(u.query)
	}
	if !excludeFragment && u.hasFrag {
		b.WriteByte('#')
		b.WriteString(u.frag)
	}
	return b.String()
}

func (u *urlRec) String() string { return u.serialize(false) }

// origin returns the serialized origin.
func (u *urlRec) origin() string {
	switch u.scheme {
	case "blob":
		if inner, ok := parseURL(u.pathString(), nil); ok && (inner.scheme == "http" || inner.scheme == "https") {
			return inner.origin()
		}
		return "null"
	case "ftp", "http", "https", "ws", "wss":
		return u.scheme + "://" + u.hostPort()
	}
	return "null"
}

// stripTrailingSpacesFromOpaquePath implements "potentially strip
// trailing spaces from an opaque path".
func (u *urlRec) stripTrailingSpacesFromOpaquePath() {
	if !u.opaque || u.hasFrag || u.hasQuery {
		return
	}
	u.opath = strings.TrimRight(u.opath, " ")
}

// ---------------------------------------------------------------------------
// application/x-www-form-urlencoded

type kvPair struct{ name, value string }

// parseURLEncoded implements the application/x-www-form-urlencoded parser.
func parseURLEncoded(s string) []kvPair {
	var out []kvPair
	for _, seq := range strings.Split(s, "&") {
		if seq == "" {
			continue
		}
		name, value := seq, ""
		if i := strings.IndexByte(seq, '='); i >= 0 {
			name, value = seq[:i], seq[i+1:]
		}
		name = strings.ReplaceAll(name, "+", " ")
		value = strings.ReplaceAll(value, "+", " ")
		out = append(out, kvPair{utf8Decode(pctDecode(name)), utf8Decode(pctDecode(value))})
	}
	return out
}

// formURLEncode encodes one name or value (space → '+').
func formURLEncode(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c == ' ' {
			b.WriteByte('+')
			continue
		}
		pctEncodeRune(&b, c, inFormSet)
	}
	return b.String()
}

// serializeURLEncoded implements the urlencoded serializer.
func serializeURLEncoded(list []kvPair) string {
	var b strings.Builder
	for i, kv := range list {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(formURLEncode(kv.name))
		b.WriteByte('=')
		b.WriteString(formURLEncode(kv.value))
	}
	return b.String()
}
