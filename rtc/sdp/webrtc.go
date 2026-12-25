package sdp

import (
	"strconv"
	"strings"
)

// Typed access to the WebRTC attribute set. Accessors are lenient readers:
// malformed attributes are skipped (the JSEP layer refuses descriptions
// that lack what it needs), and every list is bounded by the attribute
// count that Parse already limited.

// Codec is one payload type of an RTP m-section.
type Codec struct {
	PT        uint8
	Name      string // as written ("opus", "VP8", "H264", "rtx")
	ClockRate int
	Channels  int // 0 when absent (1 for audio by convention)
	Fmtp      string
	FB        []string // rtcp-fb values for this PT plus the "*" ones
}

// Static payload types of RFC 3551 that may appear without a=rtpmap.
var staticPT = map[uint8]Codec{
	0:  {PT: 0, Name: "PCMU", ClockRate: 8000, Channels: 1},
	8:  {PT: 8, Name: "PCMA", ClockRate: 8000, Channels: 1},
	9:  {PT: 9, Name: "G722", ClockRate: 8000, Channels: 1},
	13: {PT: 13, Name: "CN", ClockRate: 8000, Channels: 1},
}

// Codecs returns the payload types in m= order. A dynamic PT without
// a=rtpmap is skipped; formats that are not numbers are ignored.
func (m *Media) Codecs() []Codec {
	type info struct {
		c       Codec
		haveMap bool
	}
	byPT := map[uint8]*info{}
	var order []uint8
	for _, f := range m.Formats {
		pt, err := strconv.ParseUint(f, 10, 7)
		if err != nil {
			continue
		}
		if _, dup := byPT[uint8(pt)]; dup {
			continue
		}
		in := &info{c: Codec{PT: uint8(pt)}}
		if sc, ok := staticPT[uint8(pt)]; ok {
			in.c = sc
			in.haveMap = true
		}
		byPT[uint8(pt)] = in
		order = append(order, uint8(pt))
	}
	const maxFBPerCodec = 32
	var wildFB []string
	wildSeen := map[string]bool{}
	fbSeen := map[uint8]map[string]bool{}
	for _, a := range m.Attributes {
		switch a.Key {
		case "rtpmap":
			pt, rest, ok := ptPrefix(a.Value)
			if !ok {
				continue
			}
			in := byPT[pt]
			if in == nil {
				continue
			}
			parts := strings.Split(rest, "/")
			if len(parts) < 2 || parts[0] == "" {
				continue
			}
			rate, err := strconv.Atoi(parts[1])
			if err != nil || rate <= 0 || rate > 10_000_000 {
				continue
			}
			ch := 0
			if len(parts) > 2 {
				if ch, err = strconv.Atoi(parts[2]); err != nil || ch < 1 || ch > 255 {
					continue
				}
			}
			fb, fmtp := in.c.FB, in.c.Fmtp
			in.c = Codec{PT: pt, Name: parts[0], ClockRate: rate, Channels: ch, FB: fb, Fmtp: fmtp}
			in.haveMap = true
		case "fmtp":
			pt, rest, ok := ptPrefix(a.Value)
			if in := byPT[pt]; ok && in != nil {
				in.c.Fmtp = rest
			}
		case "rtcp-fb":
			if strings.HasPrefix(a.Value, "* ") {
				fb := strings.TrimSpace(a.Value[2:])
				if fb != "" && !wildSeen[fb] && len(wildFB) < maxFBPerCodec {
					wildSeen[fb] = true
					wildFB = append(wildFB, fb)
				}
				continue
			}
			pt, rest, ok := ptPrefix(a.Value)
			if in := byPT[pt]; ok && in != nil && rest != "" && len(in.c.FB) < maxFBPerCodec {
				seen := fbSeen[pt]
				if seen == nil {
					seen = map[string]bool{}
					fbSeen[pt] = seen
				}
				if !seen[rest] {
					seen[rest] = true
					in.c.FB = append(in.c.FB, rest)
				}
			}
		}
	}
	out := make([]Codec, 0, len(order))
	for _, pt := range order {
		in := byPT[pt]
		if !in.haveMap {
			continue
		}
		if len(wildFB) > 0 {
			seen := fbSeen[pt]
			for _, w := range wildFB {
				if len(in.c.FB) >= maxFBPerCodec {
					break
				}
				if seen != nil && seen[w] {
					continue
				}
				in.c.FB = append(in.c.FB, w)
			}
		}
		out = append(out, in.c)
	}
	return out
}

// ptPrefix splits "111 opus/48000/2" into 111 and "opus/48000/2".
func ptPrefix(v string) (uint8, string, bool) {
	p, rest, _ := strings.Cut(v, " ")
	pt, err := strconv.ParseUint(p, 10, 7)
	if err != nil {
		return 0, "", false
	}
	return uint8(pt), strings.TrimSpace(rest), true
}

// FmtpParams splits "minptime=10;useinbandfec=1" into a map (keys
// lower-cased, values verbatim). A bare value without "=" (RED's
// "111/111") is stored under the empty key.
func FmtpParams(fmtp string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(fmtp, ";") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out[""] = kv
			continue
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		if len(out) >= 64 {
			break
		}
	}
	return out
}

// Extmap is an a=extmap line.
type Extmap struct {
	ID        int
	Direction string // "" or sendrecv/sendonly/recvonly/inactive
	URI       string
	Attrs     string
}

// Extmaps returns the header extension mappings (ids 1..255).
func (m *Media) Extmaps() []Extmap { return extmaps(m.Attributes) }

func extmaps(attrs []Attribute) []Extmap {
	var out []Extmap
	for _, a := range attrs {
		if a.Key != "extmap" {
			continue
		}
		f := strings.Fields(a.Value)
		if len(f) < 2 {
			continue
		}
		idStr, dir, _ := strings.Cut(f[0], "/")
		id, err := strconv.Atoi(idStr)
		if err != nil || id < 1 || id > 255 {
			continue
		}
		e := Extmap{ID: id, Direction: dir, URI: f[1]}
		if len(f) > 2 {
			e.Attrs = strings.Join(f[2:], " ")
		}
		out = append(out, e)
	}
	return out
}

// SSRC is an a=ssrc line.
type SSRC struct {
	ID    uint32
	Attr  string // cname, msid, ...
	Value string
}

// SSRCs returns the a=ssrc lines.
func (m *Media) SSRCs() []SSRC {
	var out []SSRC
	for _, a := range m.Attributes {
		if a.Key != "ssrc" {
			continue
		}
		idStr, rest, _ := strings.Cut(a.Value, " ")
		id, err := strconv.ParseUint(idStr, 10, 32)
		if err != nil {
			continue
		}
		k, v, _ := strings.Cut(rest, ":")
		out = append(out, SSRC{ID: uint32(id), Attr: k, Value: v})
	}
	return out
}

// SSRCGroup is an a=ssrc-group line.
type SSRCGroup struct {
	Semantics string // FID, SIM, FEC-FR
	IDs       []uint32
}

// SSRCGroups returns the a=ssrc-group lines (at most 16 ids each).
func (m *Media) SSRCGroups() []SSRCGroup {
	var out []SSRCGroup
	for _, a := range m.Attributes {
		if a.Key != "ssrc-group" {
			continue
		}
		f := strings.Fields(a.Value)
		if len(f) < 2 || len(f) > 17 {
			continue
		}
		g := SSRCGroup{Semantics: f[0]}
		ok := true
		for _, s := range f[1:] {
			id, err := strconv.ParseUint(s, 10, 32)
			if err != nil {
				ok = false
				break
			}
			g.IDs = append(g.IDs, uint32(id))
		}
		if ok {
			out = append(out, g)
		}
	}
	return out
}

// RID is an a=rid line (RFC 8851).
type RID struct {
	ID        string
	Direction string // send, recv
	PTs       []uint8
	Params    map[string]string // max-width, max-fps, ...
}

// RIDs returns the a=rid lines with valid ids (RFC 8851: alphanumeric,
// '-' and '_', at most 255... Chromium allows 16 characters; we allow 32).
func (m *Media) RIDs() []RID {
	var out []RID
	for _, a := range m.Attributes {
		if a.Key != "rid" {
			continue
		}
		f := strings.Fields(a.Value)
		if len(f) < 2 || !ValidRID(f[0]) || (f[1] != "send" && f[1] != "recv") {
			continue
		}
		r := RID{ID: f[0], Direction: f[1], Params: map[string]string{}}
		if len(f) > 2 {
			for _, kv := range strings.Split(f[2], ";") {
				k, v, _ := strings.Cut(kv, "=")
				if k == "pt" {
					for _, p := range strings.Split(v, ",") {
						if pt, err := strconv.ParseUint(p, 10, 7); err == nil && len(r.PTs) < 64 {
							r.PTs = append(r.PTs, uint8(pt))
						}
					}
				} else if k != "" && len(r.Params) < 32 {
					r.Params[k] = v
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// ValidRID reports whether s is an acceptable rid id.
func ValidRID(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Simulcast is an a=simulcast line: rid lists per direction, alternatives
// separated by ',' within a layer; a leading '~' marks a paused layer.
type Simulcast struct {
	Send, Recv [][]string
}

// Simulcast parses a=simulcast (ok false when absent or malformed).
func (m *Media) Simulcast() (Simulcast, bool) {
	v, ok := m.Attr("simulcast")
	if !ok {
		return Simulcast{}, false
	}
	f := strings.Fields(v)
	if len(f) != 2 && len(f) != 4 {
		return Simulcast{}, false
	}
	var sc Simulcast
	for i := 0; i+1 < len(f); i += 2 {
		var layers [][]string
		for _, l := range strings.Split(f[i+1], ";") {
			alts := strings.Split(l, ",")
			if len(alts) > 8 || len(layers) >= 16 {
				return Simulcast{}, false
			}
			layers = append(layers, alts)
		}
		switch f[i] {
		case "send":
			sc.Send = layers
		case "recv":
			sc.Recv = layers
		default:
			return Simulcast{}, false
		}
	}
	return sc, true
}

// Direction returns the media direction attribute (sendrecv when absent,
// RFC 8866).
func (m *Media) Direction() string {
	for _, a := range m.Attributes {
		switch a.Key {
		case "sendrecv", "sendonly", "recvonly", "inactive":
			return a.Key
		}
	}
	return "sendrecv"
}

// SetDirection replaces (or adds) the direction attribute.
func (m *Media) SetDirection(dir string) {
	for i, a := range m.Attributes {
		switch a.Key {
		case "sendrecv", "sendonly", "recvonly", "inactive":
			m.Attributes[i] = Flag(dir)
			return
		}
	}
	m.Attributes = append(m.Attributes, Flag(dir))
}

// Mid returns a=mid.
func (m *Media) Mid() string { v, _ := m.Attr("mid"); return v }

// Msid is an a=msid line ("-" stream means none).
type Msid struct{ Stream, Track string }

// Msids returns the a=msid lines.
func (m *Media) Msids() []Msid {
	var out []Msid
	for _, a := range m.Attributes {
		if a.Key != "msid" {
			continue
		}
		f := strings.Fields(a.Value)
		if len(f) == 0 || len(f) > 2 {
			continue
		}
		ms := Msid{Stream: f[0]}
		if len(f) == 2 {
			ms.Track = f[1]
		}
		out = append(out, ms)
	}
	return out
}

// Rejected reports a rejected m-section (port 0 without bundle-only).
func (m *Media) Rejected() bool { return m.Port == 0 && !m.Has("bundle-only") }

// IsRTP reports an RTP profile (UDP/TLS/RTP/SAVPF, RTP/SAVPF, ...).
func (m *Media) IsRTP() bool { return strings.Contains(m.Proto, "RTP/") }

// IsSCTP reports an SCTP data channel section.
func (m *Media) IsSCTP() bool { return strings.HasSuffix(m.Proto, "SCTP") }

// SCTPPort returns a=sctp-port (5000 when absent, RFC 8841).
func (m *Media) SCTPPort() int {
	if v, ok := m.Attr("sctp-port"); ok {
		if p, err := strconv.Atoi(v); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return 5000
}

// MaxMessageSize returns a=max-message-size (65536 when absent, RFC 8841;
// 0 means unlimited).
func (m *Media) MaxMessageSize() int {
	if v, ok := m.Attr("max-message-size"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return 65536
}

// Candidates returns the a=candidate values.
func (m *Media) Candidates() []string { return Attrs(m.Attributes, "candidate") }

// Transport is the ICE/DTLS parameters of an m-section, with session-level
// fallbacks applied.
type Transport struct {
	Ufrag, Pwd      string
	Options         []string // ice-options (trickle, ice2, renomination)
	Lite            bool
	FingerprintHash string // lower-case: sha-256
	Fingerprint     string // upper-case hex with colons
	Setup           string // actpass, active, passive, holdconn
	EndOfCandidates bool
}

// TransportOf returns the transport parameters of m within s.
func (s *Session) TransportOf(m *Media) Transport {
	get := func(key string) (string, bool) {
		if v, ok := m.Attr(key); ok {
			return v, true
		}
		return s.Attr(key)
	}
	var t Transport
	t.Ufrag, _ = get("ice-ufrag")
	t.Pwd, _ = get("ice-pwd")
	if v, ok := get("ice-options"); ok {
		t.Options = strings.Fields(v)
	}
	t.Lite = Has(s.Attributes, "ice-lite")
	if v, ok := get("fingerprint"); ok {
		h, fp, _ := strings.Cut(strings.TrimSpace(v), " ")
		t.FingerprintHash, t.Fingerprint = strings.ToLower(h), strings.ToUpper(strings.TrimSpace(fp))
	}
	t.Setup, _ = get("setup")
	t.EndOfCandidates = m.Has("end-of-candidates") || Has(s.Attributes, "end-of-candidates")
	return t
}

// Groups returns the a=group lines with the given semantics ("BUNDLE").
func (s *Session) Groups(semantics string) [][]string {
	var out [][]string
	for _, v := range Attrs(s.Attributes, "group") {
		f := strings.Fields(v)
		if len(f) >= 1 && f[0] == semantics {
			out = append(out, f[1:])
		}
	}
	return out
}

// MediaByMid returns the m-section with mid, or nil.
func (s *Session) MediaByMid(mid string) *Media {
	for _, m := range s.Media {
		if m.Mid() == mid {
			return m
		}
	}
	return nil
}
