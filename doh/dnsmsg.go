package doh

import (
	"encoding/binary"
	"errors"
	"strings"
)

// DNS wire format (RFC 1035) for the few things a stub resolver needs:
// building one-question queries and strictly parsing responses. Every
// length, count and compression pointer of a response is checked; a
// message that does not parse exactly (bad lengths, forward or looping
// pointers, trailing bytes) is rejected as a whole.

// Record types and classes used here.
const (
	TypeA     uint16 = 1
	TypeCNAME uint16 = 5
	TypeAAAA  uint16 = 28
	TypeOPT   uint16 = 41
	TypeSVCB  uint16 = 64
	TypeHTTPS uint16 = 65

	ClassINET uint16 = 1
)

// Response codes.
const (
	RCodeSuccess  = 0
	RCodeFormErr  = 1
	RCodeServFail = 2
	RCodeNXDomain = 3
	RCodeRefused  = 5
)

// Limits.
const (
	maxMessage   = 65535 // a DNS message never exceeds this (16-bit length)
	maxNameWire  = 255   // RFC 1035 2.3.4
	maxLabel     = 63
	maxPointers  = 64  // compression jumps per name (they must point backwards anyway)
	maxRecords   = 512 // records kept from the answer section
	headerLen    = 12
	paddingBlock = 128 // RFC 8467 recommended block size for queries
	optPadding   = 12  // EDNS(0) Padding option code (RFC 7830)
)

var (
	errShort       = errors.New("doh: truncated DNS message")
	errTrailing    = errors.New("doh: trailing bytes after DNS message")
	errBadName     = errors.New("doh: malformed DNS name")
	errBadPointer  = errors.New("doh: bad DNS compression pointer")
	errTooMany     = errors.New("doh: too many DNS records")
	errBadQuestion = errors.New("doh: response question does not match the query")
	errNotResponse = errors.New("doh: not a DNS response")
	errTruncated   = errors.New("doh: truncated (TC) DNS response")
	errBadRData    = errors.New("doh: malformed record data")
)

// Header flag bits.
const (
	flagQR = 1 << 15
	flagTC = 1 << 9
	flagRD = 1 << 8
)

// Question is the question of a message.
type Question struct {
	Name  string // dotted, without the trailing dot ("" for the root)
	Type  uint16
	Class uint16
}

// RR is one resource record. Data aliases the message buffer.
type RR struct {
	Name  string
	Type  uint16
	Class uint16
	TTL   uint32
	Data  []byte
	off   int // offset of Data in the message (for compressed names in CNAME data)
}

// Message is a parsed DNS message. Only the answer section is kept; the
// authority and additional sections are parsed (and so validated) but
// dropped.
type Message struct {
	ID        uint16
	Flags     uint16
	RCode     int
	Questions []Question
	Answers   []RR
	// ExtendedError is the server's Extended DNS Error (RFC 8914) as
	// "info-code: text", sanitized ("" if none).
	ExtendedError string
	msg           []byte
}

// validQueryName reports whether name (dotted, no trailing dot) can be
// sent as a query: host name characters only (letters, digits, '-',
// '_'), labels of 1..63 bytes, at most 253 bytes.
func validQueryName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	n := 0
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '.':
			if n == 0 {
				return false
			}
			n = 0
			continue
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
		n++
		if n > maxLabel {
			return false
		}
	}
	return n > 0
}

// BuildQuery returns a recursive query (ID 0, as RFC 8484 recommends for
// cache friendliness) for name and qtype with an EDNS(0) OPT record
// padded to a multiple of 128 bytes (RFC 8467).
func BuildQuery(name string, qtype uint16) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if !validQueryName(name) {
		return nil, errBadName
	}
	b := make([]byte, headerLen, 128)
	binary.BigEndian.PutUint16(b[2:], flagRD)
	binary.BigEndian.PutUint16(b[4:], 1)  // QDCOUNT
	binary.BigEndian.PutUint16(b[10:], 1) // ARCOUNT (OPT)
	for _, l := range strings.Split(name, ".") {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, qtype)
	b = binary.BigEndian.AppendUint16(b, ClassINET)
	// OPT: root name, type, UDP size 1232 (unused over HTTPS but sane),
	// extended RCODE/version/flags 0, RDLEN, then the padding option
	const optFixed = 1 + 2 + 2 + 4 + 2 + 4 // through the padding option header
	pad := paddingBlock - (len(b)+optFixed)%paddingBlock
	if pad == paddingBlock {
		pad = 0
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, TypeOPT)
	b = binary.BigEndian.AppendUint16(b, 1232)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint16(b, uint16(4+pad))
	b = binary.BigEndian.AppendUint16(b, optPadding)
	b = binary.BigEndian.AppendUint16(b, uint16(pad))
	b = append(b, make([]byte, pad)...)
	return b, nil
}

// ParseMessage parses a whole DNS message strictly.
func ParseMessage(b []byte) (*Message, error) {
	if len(b) > maxMessage {
		return nil, errTooMany
	}
	if len(b) < headerLen {
		return nil, errShort
	}
	m := &Message{msg: b}
	m.ID = binary.BigEndian.Uint16(b)
	m.Flags = binary.BigEndian.Uint16(b[2:])
	m.RCode = int(m.Flags & 0xf)
	qd := int(binary.BigEndian.Uint16(b[4:]))
	an := int(binary.BigEndian.Uint16(b[6:]))
	ns := int(binary.BigEndian.Uint16(b[8:]))
	ar := int(binary.BigEndian.Uint16(b[10:]))
	// every question takes >= 5 bytes and every record >= 11: counts
	// that cannot fit are rejected before any allocation
	if qd*5+(an+ns+ar)*11 > len(b)-headerLen {
		return nil, errShort
	}
	if an > maxRecords {
		return nil, errTooMany
	}
	off := headerLen
	for range qd {
		name, n, err := readName(b, off)
		if err != nil {
			return nil, err
		}
		if n+4 > len(b) {
			return nil, errShort
		}
		m.Questions = append(m.Questions, Question{Name: name,
			Type: binary.BigEndian.Uint16(b[n:]), Class: binary.BigEndian.Uint16(b[n+2:])})
		off = n + 4
	}
	if an > 0 {
		m.Answers = make([]RR, 0, an)
	}
	for i := range an + ns + ar {
		rr, n, err := readRR(b, off)
		if err != nil {
			return nil, err
		}
		if i < an {
			m.Answers = append(m.Answers, rr)
		} else if rr.Type == TypeOPT && i >= an+ns {
			// extended RCODE bits live in the OPT TTL (RFC 6891)
			m.RCode |= int(rr.TTL>>24) << 4
			if m.ExtendedError == "" {
				m.ExtendedError = extendedError(rr.Data)
			}
		}
		off = n
	}
	if off != len(b) {
		return nil, errTrailing
	}
	return m, nil
}

// readRR reads the record at off and returns the offset after it.
func readRR(b []byte, off int) (RR, int, error) {
	name, n, err := readName(b, off)
	if err != nil {
		return RR{}, 0, err
	}
	if n+10 > len(b) {
		return RR{}, 0, errShort
	}
	rr := RR{Name: name, Type: binary.BigEndian.Uint16(b[n:]), Class: binary.BigEndian.Uint16(b[n+2:]),
		TTL: binary.BigEndian.Uint32(b[n+4:])}
	rdlen := int(binary.BigEndian.Uint16(b[n+8:]))
	n += 10
	if n+rdlen > len(b) {
		return RR{}, 0, errShort
	}
	rr.Data = b[n : n+rdlen : n+rdlen]
	rr.off = n
	return rr, n + rdlen, nil
}

// readName reads a possibly compressed name at off; it returns the name
// (dotted, no trailing dot) and the offset after its encoding at off.
// Compression pointers must point strictly before the label sequence
// that holds them, which rules out loops.
func readName(b []byte, off int) (string, int, error) {
	var sb strings.Builder
	end := -1 // offset after the name at the original position
	wire := 0
	jumps := 0
	limit := off // pointers must target < limit
	for {
		if off >= len(b) {
			return "", 0, errShort
		}
		c := int(b[off])
		switch c & 0xc0 {
		case 0x00:
			if c == 0 {
				wire++
				if wire > maxNameWire {
					return "", 0, errBadName
				}
				if end < 0 {
					end = off + 1
				}
				return sb.String(), end, nil
			}
			if off+1+c > len(b) {
				return "", 0, errShort
			}
			wire += 1 + c
			if wire > maxNameWire {
				return "", 0, errBadName
			}
			label := b[off+1 : off+1+c]
			for _, ch := range label {
				if ch == '.' {
					return "", 0, errBadName // ambiguous in dotted form
				}
			}
			if sb.Len() > 0 {
				sb.WriteByte('.')
			}
			sb.Write(label)
			off += 1 + c
		case 0xc0:
			if off+2 > len(b) {
				return "", 0, errShort
			}
			ptr := int(binary.BigEndian.Uint16(b[off:]) & 0x3fff)
			if end < 0 {
				end = off + 2
			}
			jumps++
			if ptr >= limit || ptr < headerLen || jumps > maxPointers {
				return "", 0, errBadPointer
			}
			limit = ptr
			off = ptr
		default:
			return "", 0, errBadName // 0x40/0x80: extended/obsolete label types
		}
	}
}

// readUncompressedName reads a name that must not use compression (the
// SVCB TargetName, RFC 9460 2.2) from data at off.
func readUncompressedName(data []byte, off int) (string, int, error) {
	var sb strings.Builder
	wire := 0
	for {
		if off >= len(data) {
			return "", 0, errBadRData
		}
		c := int(data[off])
		if c == 0 {
			if wire+1 > maxNameWire {
				return "", 0, errBadName
			}
			return sb.String(), off + 1, nil
		}
		if c > maxLabel || off+1+c > len(data) {
			return "", 0, errBadRData
		}
		wire += 1 + c
		if wire > maxNameWire {
			return "", 0, errBadName
		}
		label := data[off+1 : off+1+c]
		for _, ch := range label {
			if ch == '.' {
				return "", 0, errBadName
			}
		}
		if sb.Len() > 0 {
			sb.WriteByte('.')
		}
		sb.Write(label)
		off += 1 + c
	}
}

// cnameTarget decodes the target of a CNAME record of m.
func (m *Message) cnameTarget(rr RR) (string, error) {
	name, n, err := readName(m.msg, rr.off)
	if err != nil {
		return "", err
	}
	if n != rr.off+len(rr.Data) {
		return "", errBadRData
	}
	return name, nil
}

// checkResponse validates m as the answer to a query for name/qtype
// sent with ID 0.
func (m *Message) checkResponse(name string, qtype uint16) error {
	if m.Flags&flagQR == 0 || (m.Flags>>11)&0xf != 0 || m.ID != 0 {
		return errNotResponse
	}
	if m.Flags&flagTC != 0 {
		return errTruncated
	}
	if len(m.Questions) != 1 {
		return errBadQuestion
	}
	q := m.Questions[0]
	if q.Type != qtype || q.Class != ClassINET || !strings.EqualFold(q.Name, name) {
		return errBadQuestion
	}
	return nil
}

// extendedError returns the first Extended DNS Error option of OPT rdata
// (RFC 8914: info-code, then UTF-8 text) as "code: text", keeping
// printable ASCII only and at most 120 bytes of text; "" if absent or
// malformed.
func extendedError(opt []byte) string {
	for len(opt) >= 4 {
		code := binary.BigEndian.Uint16(opt)
		l := int(binary.BigEndian.Uint16(opt[2:]))
		if 4+l > len(opt) {
			return ""
		}
		v := opt[4 : 4+l]
		opt = opt[4+l:]
		if code != 15 || l < 2 {
			continue
		}
		var sb strings.Builder
		sb.WriteString(itoa(int(binary.BigEndian.Uint16(v))))
		text := v[2:]
		if len(text) > 0 {
			sb.WriteString(": ")
		}
		for i, c := range text {
			if i >= 120 {
				break
			}
			if c >= 0x20 && c < 0x7f {
				sb.WriteByte(c)
			}
		}
		return sb.String()
	}
	return ""
}
