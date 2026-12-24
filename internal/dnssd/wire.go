package dnssd

import (
	"encoding/binary"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Minimal DNS wire format (RFC 1035) for mDNS / DNS-SD. Names are kept as
// raw labels: DNS-SD instance names may contain dots and any UTF-8
// (RFC 6763 4.3), which golang.org/x/net/dns/dnsmessage rejects ("names
// containing dots"), so a packet with one such name would be lost.

const (
	typeA    = 1
	typePTR  = 12
	typeTXT  = 16
	typeAAAA = 28
	typeSRV  = 33
	classIN  = 1

	maxPacket    = 9000 // RFC 6762 17
	maxQuestions = 16
	maxRecords   = 64 // answer + authority + additional records examined per packet
	maxJumps     = 16 // compression pointers followed per name
	maxNameLen   = 255
	maxTXTKeys   = 64
	maxLabel     = 63
)

// rr is a parsed resource record.
type rr struct {
	name  []string
	typ   uint16
	class uint16
	ttl   uint32
	msg   []byte // the whole packet (for names in rdata)
	off   int    // rdata offset in msg
	n     int    // rdata length
}

func (r *rr) data() []byte { return r.msg[r.off : r.off+r.n] }

// readName reads a possibly compressed name at off. Pointers must point
// strictly backward (no loops) and at most maxJumps are followed.
func readName(msg []byte, off int) (labels []string, next int, ok bool) {
	next = -1
	total := 1
	pos := off
	jumps := 0
	for {
		if pos < 0 || pos >= len(msg) {
			return nil, 0, false
		}
		c := int(msg[pos])
		switch c & 0xC0 {
		case 0x00:
			if c == 0 {
				if next < 0 {
					next = pos + 1
				}
				return labels, next, true
			}
			end := pos + 1 + c
			if end > len(msg) {
				return nil, 0, false
			}
			total += c + 1
			if total > maxNameLen {
				return nil, 0, false
			}
			labels = append(labels, string(msg[pos+1:end]))
			pos = end
		case 0xC0:
			if pos+1 >= len(msg) {
				return nil, 0, false
			}
			target := (c&0x3F)<<8 | int(msg[pos+1])
			if next < 0 {
				next = pos + 2
			}
			if target >= pos || target < headerLen {
				return nil, 0, false // forward, self or into the header
			}
			jumps++
			if jumps > maxJumps {
				return nil, 0, false
			}
			pos = target
		default:
			return nil, 0, false
		}
	}
}

// headerLen is the size of the DNS message header: compression
// pointers below it are invalid.
const headerLen = 12

// header is the DNS message header.
type header struct {
	id, flags      uint16
	qd, an, ns, ar int
}

// parsePacket parses the header and up to maxRecords resource records
// (questions are skipped). Records after a malformed one are dropped.
func parsePacket(msg []byte) (h header, rrs []rr, ok bool) {
	if len(msg) < 12 || len(msg) > maxPacket {
		return h, nil, false
	}
	h.id = binary.BigEndian.Uint16(msg[0:])
	h.flags = binary.BigEndian.Uint16(msg[2:])
	h.qd = int(binary.BigEndian.Uint16(msg[4:]))
	h.an = int(binary.BigEndian.Uint16(msg[6:]))
	h.ns = int(binary.BigEndian.Uint16(msg[8:]))
	h.ar = int(binary.BigEndian.Uint16(msg[10:]))
	if h.qd > maxQuestions {
		return h, nil, false
	}
	off := 12
	for i := 0; i < h.qd; i++ {
		_, n, ok := readName(msg, off)
		if !ok || n+4 > len(msg) {
			return h, nil, false
		}
		off = n + 4
	}
	total := h.an + h.ns + h.ar
	for i := 0; i < total && i < maxRecords; i++ {
		name, n, ok := readName(msg, off)
		if !ok || n+10 > len(msg) {
			break
		}
		r := rr{name: name, msg: msg}
		r.typ = binary.BigEndian.Uint16(msg[n:])
		r.class = binary.BigEndian.Uint16(msg[n+2:])
		r.ttl = binary.BigEndian.Uint32(msg[n+4:])
		r.n = int(binary.BigEndian.Uint16(msg[n+8:]))
		r.off = n + 10
		if r.off+r.n > len(msg) {
			break
		}
		off = r.off + r.n
		rrs = append(rrs, r)
	}
	return h, rrs, true
}

// rdataName reads a name that must start and end inside the rdata.
func (r *rr) rdataName(at int) ([]string, bool) {
	labels, n, ok := readName(r.msg, r.off+at)
	if !ok || n > r.off+r.n {
		return nil, false
	}
	return labels, true
}

func (r *rr) srv() (port uint16, target []string, ok bool) {
	if r.n < 7 {
		return 0, nil, false
	}
	port = binary.BigEndian.Uint16(r.msg[r.off+4:])
	target, ok = r.rdataName(6)
	return port, target, ok
}

func (r *rr) addr() (netip.Addr, bool) {
	switch {
	case r.typ == typeA && r.n == 4:
		return netip.AddrFrom4([4]byte(r.data())), true
	case r.typ == typeAAAA && r.n == 16:
		return netip.AddrFrom16([16]byte(r.data())), true
	}
	return netip.Addr{}, false
}

// question is a query entry.
type question struct {
	name []string
	typ  uint16
}

// buildQuery encodes a standard query (no compression). Names that
// cannot be encoded are skipped; nil if none can.
func buildQuery(id uint16, qs []question) []byte {
	b := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(b[0:], id)
	n := 0
	for _, q := range qs {
		if n >= maxQuestions || !encodable(q.name) {
			continue
		}
		for _, l := range q.name {
			b = append(b, byte(len(l)))
			b = append(b, l...)
		}
		b = append(b, 0)
		b = binary.BigEndian.AppendUint16(b, q.typ)
		b = binary.BigEndian.AppendUint16(b, classIN)
		n++
	}
	if n == 0 {
		return nil
	}
	binary.BigEndian.PutUint16(b[4:], uint16(n))
	return b
}

func encodable(name []string) bool {
	total := 1
	for _, l := range name {
		if l == "" || len(l) > maxLabel {
			return false
		}
		total += len(l) + 1
	}
	return len(name) > 0 && total <= maxNameLen
}

// nameKey is the canonical presentation form of a name: ASCII
// lowercased, '.' and '\' escaped, bytes outside printable ASCII as \DDD,
// no trailing dot. Equal keys mean equal names (case-insensitively).
func nameKey(labels []string) string {
	var sb strings.Builder
	for i, l := range labels {
		if i > 0 {
			sb.WriteByte('.')
		}
		for j := 0; j < len(l); j++ {
			c := l[j]
			switch {
			case c >= 'A' && c <= 'Z':
				sb.WriteByte(c + 'a' - 'A')
			case c == '.' || c == '\\':
				sb.WriteByte('\\')
				sb.WriteByte(c)
			case c <= 0x20 || c >= 0x7F:
				sb.WriteByte('\\')
				s := strconv.Itoa(int(c))
				sb.WriteString(strings.Repeat("0", 3-len(s)) + s)
			default:
				sb.WriteByte(c)
			}
		}
	}
	return sb.String()
}

// hasSuffix reports whether name is one label followed by suffix
// (compared case-insensitively).
func instanceOf(name, suffix []string) (string, bool) {
	if len(name) != len(suffix)+1 || name[0] == "" {
		return "", false
	}
	for i, l := range suffix {
		if !asciiEqualFold(name[i+1], l) {
			return "", false
		}
	}
	return name[0], true
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// parseTXTRData parses TXT rdata (a sequence of <length><bytes> strings)
// into DNS-SD key/value pairs (RFC 6763 6): keys are ASCII-lowercased,
// the first occurrence wins, keys without '=' map to "", at most
// maxTXTKeys keys. Values are made valid UTF-8 without control
// characters.
func parseTXTRData(b []byte) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(b); {
		l := int(b[i])
		i++
		if i+l > len(b) {
			break
		}
		s := b[i : i+l]
		i += l
		if len(m) >= maxTXTKeys {
			break
		}
		addTXT(m, s)
	}
	return m
}

func addTXT(m map[string]string, s []byte) {
	if len(s) == 0 || len(s) > 255 {
		return
	}
	k, v, hasEq := strings.Cut(string(s), "=")
	if k == "" {
		return
	}
	for j := 0; j < len(k); j++ {
		if k[j] < 0x20 || k[j] > 0x7E {
			return
		}
	}
	k = strings.ToLower(k)
	if _, dup := m[k]; dup {
		return
	}
	if !hasEq {
		v = ""
	}
	m[k] = cleanText(v)
}

// cleanText returns s as valid UTF-8 without control characters (C0,
// DEL, C1) or bidirectional override/isolate characters, which could
// make a name read differently in the UI.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r >= 0x7F && r < 0xA0:
			return -1
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F, r == 0x061C:
			return -1
		}
		return r
	}, s)
}

// cleanInstance makes an instance label displayable: cleanText, trimmed,
// at most maxLabel bytes.
func cleanInstance(s string) string {
	s = strings.TrimSpace(cleanText(s))
	if len(s) > maxLabel {
		n := maxLabel
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = strings.TrimSpace(s[:n])
	}
	return s
}
