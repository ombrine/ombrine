package sdp

import (
	"fmt"
	"strconv"
	"strings"

	"browser/rtc"
)

// Attribute is one a= line: Key "rtpmap", Value "111 opus/48000/2". Value
// is everything after the first colon, verbatim (Chromium writes
// "a=msid-semantic: WMS" with a leading space, which round-trips). HasValue
// distinguishes "a=x:" (empty value) from the property form "a=x".
type Attribute struct {
	Key, Value string
	HasValue   bool
}

// NewAttr returns a value attribute.
func NewAttr(key, value string) Attribute { return Attribute{Key: key, Value: value, HasValue: true} }

// Flag returns a property attribute (a=rtcp-mux).
func Flag(key string) Attribute { return Attribute{Key: key} }

func (a Attribute) String() string {
	if a.HasValue {
		return a.Key + ":" + a.Value
	}
	return a.Key
}

// Origin is the o= line.
type Origin struct {
	Username       string
	SessionID      string // decimal digits, kept as text (up to 20 digits)
	SessionVersion uint64
	NetType        string
	AddrType       string
	Address        string
}

// Connection is a c= line.
type Connection struct {
	NetType, AddrType, Address string
}

// Media is one m-section.
type Media struct {
	Type       string // audio, video, application, or anything else (kept)
	Port       int
	PortCount  int // 0 when absent
	Proto      string
	Formats    []string // payload types or "webrtc-datachannel"
	Info       string
	Connection *Connection
	Bandwidth  []string // raw b= values
	Attributes []Attribute
}

// Session is a parsed description.
type Session struct {
	Version    int
	Origin     Origin
	Name       string
	Info       string
	URI        string
	Emails     []string
	Phones     []string
	Connection *Connection
	Bandwidth  []string
	Timing     []string // raw t= values ("0 0")
	Repeats    []string // raw r= values
	Zone       string   // raw z= value
	Key        string   // raw k= value (obsolete, kept)
	Attributes []Attribute
	Media      []*Media
}

// Limits on what Parse accepts beyond rtc.Limits.
const (
	maxAttrsPerSection = 4096
	maxFormats         = 512
	maxMiscLines       = 64 // b=, t=, r=, e=, p= lines per section
)

// ParseError describes why a description was refused.
type ParseError struct {
	Line int // 1-based; 0 for whole-description errors
	Msg  string
}

func (e *ParseError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("sdp: line %d: %s", e.Line, e.Msg)
	}
	return "sdp: " + e.Msg
}

// Unwrap makes errors.Is(err, rtc.ErrCorrupt) (or ErrTooLarge) work.
func (e *ParseError) Unwrap() error {
	if strings.HasPrefix(e.Msg, "too ") {
		return rtc.ErrTooLarge
	}
	return rtc.ErrCorrupt
}

// Parse parses SDP text bounded by l (zero fields of l take the defaults).
// Lines end with CRLF or LF; a missing final newline is accepted. Unknown
// attributes are kept; unknown line types are refused, as Chromium does.
func Parse(text string, l rtc.Limits) (*Session, error) {
	l = l.WithDefaults()
	if len(text) > l.MaxSDPBytes {
		return nil, &ParseError{Msg: fmt.Sprintf("too large: %d bytes", len(text))}
	}
	s := &Session{Version: -1}
	var cur *Media
	lineNo := 0
	misc := 0
	haveOrigin, haveName, haveTiming := false, false, false
	for len(text) > 0 {
		lineNo++
		var line string
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			line, text = text, ""
		}
		line = strings.TrimSuffix(line, "\r")
		if strings.ContainsAny(line, "\r\x00") {
			return nil, &ParseError{Line: lineNo, Msg: "invalid control character"}
		}
		if len(line) > l.MaxSDPLineBytes {
			return nil, &ParseError{Line: lineNo, Msg: "too long line"}
		}
		if line == "" {
			if len(text) == 0 {
				break
			}
			// Chromium tolerates a blank line only at the end.
			return nil, &ParseError{Line: lineNo, Msg: "empty line"}
		}
		if len(line) < 2 || line[1] != '=' {
			return nil, &ParseError{Line: lineNo, Msg: "expected <type>=<value>"}
		}
		typ, val := line[0], line[2:]
		if lineNo == 1 && typ != 'v' {
			return nil, &ParseError{Line: lineNo, Msg: "first line must be v="}
		}
		switch typ {
		case 'v':
			if lineNo != 1 {
				return nil, &ParseError{Line: lineNo, Msg: "v= not first"}
			}
			v, err := strconv.Atoi(val)
			if err != nil || v != 0 {
				return nil, &ParseError{Line: lineNo, Msg: "unsupported version"}
			}
			s.Version = v
		case 'o':
			if cur != nil || haveOrigin {
				return nil, &ParseError{Line: lineNo, Msg: "misplaced o="}
			}
			o, err := parseOrigin(val)
			if err != nil {
				return nil, &ParseError{Line: lineNo, Msg: err.Error()}
			}
			s.Origin, haveOrigin = o, true
		case 's':
			if cur != nil || haveName {
				return nil, &ParseError{Line: lineNo, Msg: "misplaced s="}
			}
			s.Name, haveName = val, true
		case 'i':
			if cur != nil {
				cur.Info = val
			} else {
				s.Info = val
			}
		case 'u':
			if cur != nil {
				return nil, &ParseError{Line: lineNo, Msg: "u= in media section"}
			}
			s.URI = val
		case 'e', 'p':
			if cur != nil {
				return nil, &ParseError{Line: lineNo, Msg: "e=/p= in media section"}
			}
			if misc++; misc > maxMiscLines {
				return nil, &ParseError{Line: lineNo, Msg: "too many lines"}
			}
			if typ == 'e' {
				s.Emails = append(s.Emails, val)
			} else {
				s.Phones = append(s.Phones, val)
			}
		case 'c':
			c, err := parseConnection(val)
			if err != nil {
				return nil, &ParseError{Line: lineNo, Msg: err.Error()}
			}
			if cur != nil {
				cur.Connection = c
			} else {
				s.Connection = c
			}
		case 'b':
			if misc++; misc > maxMiscLines {
				return nil, &ParseError{Line: lineNo, Msg: "too many lines"}
			}
			if cur != nil {
				cur.Bandwidth = append(cur.Bandwidth, val)
			} else {
				s.Bandwidth = append(s.Bandwidth, val)
			}
		case 't', 'r', 'z', 'k':
			if cur != nil && typ != 'k' {
				return nil, &ParseError{Line: lineNo, Msg: "session line in media section"}
			}
			if misc++; misc > maxMiscLines {
				return nil, &ParseError{Line: lineNo, Msg: "too many lines"}
			}
			switch typ {
			case 't':
				s.Timing, haveTiming = append(s.Timing, val), true
			case 'r':
				s.Repeats = append(s.Repeats, val)
			case 'z':
				s.Zone = val
			case 'k':
				if cur == nil {
					s.Key = val
				}
			}
		case 'a':
			key, value, has := strings.Cut(val, ":")
			if key == "" {
				return nil, &ParseError{Line: lineNo, Msg: "empty attribute name"}
			}
			a := Attribute{Key: key, Value: value, HasValue: has}
			if cur != nil {
				if len(cur.Attributes) >= maxAttrsPerSection {
					return nil, &ParseError{Line: lineNo, Msg: "too many attributes"}
				}
				cur.Attributes = append(cur.Attributes, a)
			} else {
				if len(s.Attributes) >= maxAttrsPerSection {
					return nil, &ParseError{Line: lineNo, Msg: "too many attributes"}
				}
				s.Attributes = append(s.Attributes, a)
			}
		case 'm':
			if !haveOrigin || !haveName || !haveTiming {
				return nil, &ParseError{Line: lineNo, Msg: "m= before o=, s= and t="}
			}
			if len(s.Media) >= l.MaxMediaSections {
				return nil, &ParseError{Line: lineNo, Msg: "too many m-sections"}
			}
			m, err := parseMediaLine(val)
			if err != nil {
				return nil, &ParseError{Line: lineNo, Msg: err.Error()}
			}
			cur = m
			misc = 0
			s.Media = append(s.Media, m)
		default:
			return nil, &ParseError{Line: lineNo, Msg: fmt.Sprintf("unknown line type %q", typ)}
		}
	}
	if s.Version != 0 {
		return nil, &ParseError{Msg: "missing v="}
	}
	if !haveOrigin || !haveName {
		return nil, &ParseError{Msg: "missing o= or s="}
	}
	if !haveTiming {
		return nil, &ParseError{Msg: "missing t="}
	}
	return s, nil
}

func parseOrigin(v string) (Origin, error) {
	f := strings.Fields(v)
	if len(f) != 6 {
		return Origin{}, fmt.Errorf("o= needs 6 fields")
	}
	if len(f[1]) == 0 || len(f[1]) > 20 || strings.Trim(f[1], "0123456789") != "" {
		return Origin{}, fmt.Errorf("bad session id")
	}
	ver, err := strconv.ParseUint(f[2], 10, 64)
	if err != nil {
		return Origin{}, fmt.Errorf("bad session version")
	}
	return Origin{Username: f[0], SessionID: f[1], SessionVersion: ver, NetType: f[3], AddrType: f[4], Address: f[5]}, nil
}

func parseConnection(v string) (*Connection, error) {
	f := strings.Fields(v)
	if len(f) != 3 {
		return nil, fmt.Errorf("c= needs 3 fields")
	}
	return &Connection{NetType: f[0], AddrType: f[1], Address: f[2]}, nil
}

func parseMediaLine(v string) (*Media, error) {
	f := strings.Fields(v)
	if len(f) < 3 {
		return nil, fmt.Errorf("m= needs at least 3 fields")
	}
	if len(f)-3 > maxFormats {
		return nil, fmt.Errorf("too many formats")
	}
	m := &Media{Type: f[0], Proto: f[2]}
	port, count, hasCount := strings.Cut(f[1], "/")
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return nil, fmt.Errorf("bad port")
	}
	m.Port = p
	if hasCount {
		c, err := strconv.Atoi(count)
		if err != nil || c < 1 || c > 65535 {
			return nil, fmt.Errorf("bad port count")
		}
		m.PortCount = c
	}
	if len(f) > 3 {
		m.Formats = append([]string(nil), f[3:]...)
	}
	return m, nil
}

// Marshal serializes s with CRLF line endings in RFC 8866 order.
func (s *Session) Marshal() string {
	var b strings.Builder
	line := func(t byte, v string) {
		if strings.ContainsAny(v, "\r\n\x00") {
			v = strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(v)
		}
		b.WriteByte(t)
		b.WriteByte('=')
		b.WriteString(v)
		b.WriteString("\r\n")
	}
	line('v', strconv.Itoa(max(s.Version, 0)))
	o := s.Origin
	line('o', strings.Join([]string{orDash(o.Username), orZero(o.SessionID), strconv.FormatUint(o.SessionVersion, 10),
		orDef(o.NetType, "IN"), orDef(o.AddrType, "IP4"), orDef(o.Address, "127.0.0.1")}, " "))
	line('s', orDash(s.Name))
	if s.Info != "" {
		line('i', s.Info)
	}
	if s.URI != "" {
		line('u', s.URI)
	}
	for _, e := range s.Emails {
		line('e', e)
	}
	for _, p := range s.Phones {
		line('p', p)
	}
	if s.Connection != nil {
		line('c', s.Connection.String())
	}
	for _, bw := range s.Bandwidth {
		line('b', bw)
	}
	if len(s.Timing) == 0 {
		line('t', "0 0")
	}
	for _, t := range s.Timing {
		line('t', t)
	}
	for _, r := range s.Repeats {
		line('r', r)
	}
	if s.Zone != "" {
		line('z', s.Zone)
	}
	if s.Key != "" {
		line('k', s.Key)
	}
	for _, a := range s.Attributes {
		line('a', a.String())
	}
	for _, m := range s.Media {
		mv := m.Type + " " + strconv.Itoa(m.Port)
		if m.PortCount > 0 {
			mv += "/" + strconv.Itoa(m.PortCount)
		}
		mv += " " + m.Proto
		for _, f := range m.Formats {
			mv += " " + f
		}
		line('m', mv)
		if m.Info != "" {
			line('i', m.Info)
		}
		if m.Connection != nil {
			line('c', m.Connection.String())
		}
		for _, bw := range m.Bandwidth {
			line('b', bw)
		}
		for _, a := range m.Attributes {
			line('a', a.String())
		}
	}
	return b.String()
}

func (c *Connection) String() string { return c.NetType + " " + c.AddrType + " " + c.Address }

func orDash(s string) string { return orDef(s, "-") }
func orZero(s string) string { return orDef(s, "0") }
func orDef(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Attr returns the value of the first attribute named key.
func Attr(attrs []Attribute, key string) (string, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return "", false
}

// Attrs returns the values of every attribute named key.
func Attrs(attrs []Attribute, key string) []string {
	var out []string
	for _, a := range attrs {
		if a.Key == key {
			out = append(out, a.Value)
		}
	}
	return out
}

// Has reports whether an attribute named key is present.
func Has(attrs []Attribute, key string) bool {
	for _, a := range attrs {
		if a.Key == key {
			return true
		}
	}
	return false
}

// Attr returns the first media-level attribute named key.
func (m *Media) Attr(key string) (string, bool) { return Attr(m.Attributes, key) }

// Has reports whether the media section has the attribute.
func (m *Media) Has(key string) bool { return Has(m.Attributes, key) }

// Attr returns the first session-level attribute named key.
func (s *Session) Attr(key string) (string, bool) { return Attr(s.Attributes, key) }
