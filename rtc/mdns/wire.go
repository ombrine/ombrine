package mdns

import (
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/netip"

	"golang.org/x/net/dns/dnsmessage"
)

// Wire constants (RFC 1035, RFC 6762, RFC 4034).
const (
	typeA    = 1
	typeAAAA = 28
	typeNSEC = 47
	typeANY  = 255
	classIN  = 1
	// classTopBit is the cache-flush bit in records and the unicast-response
	// (QU) bit in questions.
	classTopBit = 0x8000

	recordTTL   = 120  // seconds, RFC 6762 section 10 (host name records)
	maxPacket   = 9000 // RFC 6762 section 17, Chromium kMaxMulticastSize
	maxOutBytes = 1400 // split goodbyes bundling several names

	// Parser caps for hostile packets.
	maxQuestions = 16
	maxRecords   = 64 // answer + authority + additional records examined

	nameLen = 42 // "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx.local"
)

var (
	group4 = netip.MustParseAddrPort("224.0.0.251:5353")
	group6 = netip.MustParseAddrPort("[ff02::fb]:5353")
)

// newUUIDName returns a random UUID v4 in lowercase with ".local"
// (Chromium: base::Uuid::GenerateRandomV4().AsLowercaseString() + ".local").
func newUUIDName(r io.Reader) (string, bool) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", false
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	var s [nameLen]byte
	hex.Encode(s[0:8], b[0:4])
	s[8] = '-'
	hex.Encode(s[9:13], b[4:6])
	s[13] = '-'
	hex.Encode(s[14:18], b[6:8])
	s[18] = '-'
	hex.Encode(s[19:23], b[8:10])
	s[23] = '-'
	hex.Encode(s[24:36], b[10:16])
	copy(s[36:], ".local")
	return string(s[:]), true
}

// canonicalName validates a UUID-shaped ".local" name (8-4-4-4-12 hex
// digits, any case, no trailing dot) and returns it in lowercase.
func canonicalName(name string) (string, bool) {
	if len(name) != nameLen {
		return "", false
	}
	return canonicalBytes([]byte(name))
}

func canonicalBytes(b []byte) (string, bool) {
	if len(b) != nameLen {
		return "", false
	}
	var s [nameLen]byte
	for i := 0; i < 36; i++ {
		ch := b[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return "", false
			}
		default:
			switch {
			case ch >= '0' && ch <= '9', ch >= 'a' && ch <= 'f':
			case ch >= 'A' && ch <= 'F':
				ch += 'a' - 'A'
			default:
				return "", false
			}
		}
		s[i] = ch
	}
	const suffix = ".local"
	for i := 0; i < len(suffix); i++ {
		ch := b[36+i]
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		if ch != suffix[i] {
			return "", false
		}
		s[36+i] = ch
	}
	return string(s[:]), true
}

// wireName converts a parsed name ("label.local.") to our canonical key.
func wireName(n *dnsmessage.Name) (string, bool) {
	if int(n.Length) != nameLen+1 || n.Data[nameLen] != '.' {
		return "", false
	}
	return canonicalBytes(n.Data[:nameLen])
}

func appendName(b []byte, name string) []byte {
	// name is canonical: "<uuid>.local".
	b = append(b, 36)
	b = append(b, name[:36]...)
	b = append(b, 5)
	b = append(b, "local"...)
	return append(b, 0)
}

func appendHeader(b []byte, flags uint16, qd, an, ns, ar int) []byte {
	b = binary.BigEndian.AppendUint16(b, 0) // ID 0 (RFC 6762 section 18.1)
	b = binary.BigEndian.AppendUint16(b, flags)
	b = binary.BigEndian.AppendUint16(b, uint16(qd))
	b = binary.BigEndian.AppendUint16(b, uint16(an))
	b = binary.BigEndian.AppendUint16(b, uint16(ns))
	return binary.BigEndian.AppendUint16(b, uint16(ar))
}

const flagsResponse = 0x8400 // QR | AA

// appendAddrRR appends the A or AAAA record of r with the cache-flush bit.
func appendAddrRR(b []byte, r *record, ttl uint32) []byte {
	b = appendName(b, r.name)
	if r.addr.Is4() {
		b = binary.BigEndian.AppendUint16(b, typeA)
	} else {
		b = binary.BigEndian.AppendUint16(b, typeAAAA)
	}
	b = binary.BigEndian.AppendUint16(b, classIN|classTopBit)
	b = binary.BigEndian.AppendUint32(b, ttl)
	ip := r.addr.AsSlice()
	b = binary.BigEndian.AppendUint16(b, uint16(len(ip)))
	return append(b, ip...)
}

// appendNSEC appends Chromium's NSEC record for r: the type bitmap asserts
// only the record type of r's family, so the other family is known absent.
// The Next Domain Name is a pointer to the NSEC record's own name.
func appendNSEC(b []byte, r *record) []byte {
	off := len(b)
	b = appendName(b, r.name)
	b = binary.BigEndian.AppendUint16(b, typeNSEC)
	b = binary.BigEndian.AppendUint16(b, classIN|classTopBit)
	b = binary.BigEndian.AppendUint32(b, recordTTL)
	ptr := []byte{0xc0 | byte(off>>8), byte(off)}
	if r.addr.Is4() {
		b = binary.BigEndian.AppendUint16(b, 5)
		b = append(b, ptr...)
		return append(b, 0x00, 0x01, 0x40)
	}
	b = binary.BigEndian.AppendUint16(b, 8)
	b = append(b, ptr...)
	return append(b, 0x00, 0x04, 0x00, 0x00, 0x00, 0x08)
}

// resolutionPacket is Chromium's CreateResolutionResponse: address records
// as answers and, unless ttl is 0 (goodbye), NSEC records as additionals.
func resolutionPacket(recs []*record, ttl uint32) []byte {
	ar := len(recs)
	if ttl == 0 {
		ar = 0
	}
	b := make([]byte, 0, 12+len(recs)*90)
	b = appendHeader(b, flagsResponse, 0, len(recs), 0, ar)
	for _, r := range recs {
		b = appendAddrRR(b, r, ttl)
	}
	if ttl != 0 {
		for _, r := range recs {
			b = appendNSEC(b, r)
		}
	}
	return b
}

// negativePacket is Chromium's CreateNegativeResponse: the NSEC record as
// the answer and the address record as an additional.
func negativePacket(r *record) []byte {
	b := make([]byte, 0, 110)
	b = appendHeader(b, flagsResponse, 0, 1, 0, 1)
	b = appendNSEC(b, r)
	return appendAddrRR(b, r, recordTTL)
}

// goodbyePackets splits a TTL-0 response for recs into datagrams.
func goodbyePackets(recs []*record) [][]byte {
	var out [][]byte
	const per = maxOutBytes / 60 // an IPv6 record with our name is 59 bytes
	for len(recs) > 0 {
		n := min(len(recs), per)
		out = append(out, resolutionPacket(recs[:n], 0))
		recs = recs[n:]
	}
	return out
}

// queryPacket is Chromium's MDnsClientImpl::Core::SendQuery: ID 0, flags 0
// (no RD), one QM question of class IN.
func queryPacket(name string, qtype uint16) []byte {
	b := make([]byte, 0, 12+44+4)
	b = appendHeader(b, 0, 1, 0, 0, 0)
	b = appendName(b, name)
	b = binary.BigEndian.AppendUint16(b, qtype)
	return binary.BigEndian.AppendUint16(b, classIN)
}

// question is a parsed question about a UUID-shaped name.
type question struct {
	name  string
	qtype uint16
	qu    bool
}

// answer is a parsed A, AAAA or NSEC record for a UUID-shaped name.
type answer struct {
	name  string
	rtype uint16
	ttl   uint32
	addr  netip.Addr // A, AAAA
	has4  bool       // NSEC bitmap asserts A
	has6  bool       // NSEC bitmap asserts AAAA
}

// message is the bounded parse of one datagram. Questions and records
// about other names are skipped without allocation.
type message struct {
	response  bool
	questions []question
	answers   []answer
}

// parseMessage parses b with caps on every section. ok is false when the
// packet must be ignored as a whole (bad header, opcode or rcode, or a
// malformed question section). A malformed record ends the record walk but
// keeps what was parsed before it, like Chromium's MDnsClient.
func parseMessage(p *dnsmessage.Parser, b []byte, m *message) bool {
	m.response = false
	m.questions = m.questions[:0]
	m.answers = m.answers[:0]
	if len(b) > maxPacket {
		return false
	}
	h, err := p.Start(b)
	if err != nil {
		return false
	}
	// RFC 6762 section 18.3 and 18.11: ignore non-zero opcode and rcode.
	if h.OpCode != 0 || h.RCode != 0 {
		return false
	}
	m.response = h.Response
	for i := 0; ; i++ {
		q, err := p.Question()
		if err == dnsmessage.ErrSectionDone {
			break
		}
		if err != nil {
			return false
		}
		if i >= maxQuestions {
			return false
		}
		if q.Class&^classTopBit != classIN {
			continue
		}
		name, ok := wireName(&q.Name)
		if !ok {
			continue
		}
		m.questions = append(m.questions, question{name: name, qtype: uint16(q.Type), qu: q.Class&classTopBit != 0})
	}
	if !m.response {
		// Queries: Known-Answer lists are not used (as in Chromium).
		return true
	}
	budget := maxRecords
	// walk examines one section (next reads its record headers, skip
	// skips a record of the same section: the parser refuses another
	// section's skip); it returns true when the section ended cleanly
	// (so the next section may be read).
	walk := func(next func() (dnsmessage.ResourceHeader, error), skip func() error) bool {
		for {
			if budget <= 0 {
				return false
			}
			h, err := next()
			if err == dnsmessage.ErrSectionDone {
				return true
			}
			if err != nil {
				return false
			}
			budget--
			name, okName := wireName(&h.Name)
			if !okName || h.Class&^classTopBit != classIN {
				if skip() != nil {
					return false
				}
				continue
			}
			a := answer{name: name, rtype: uint16(h.Type), ttl: h.TTL}
			switch h.Type {
			case typeA:
				r, err := p.AResource()
				if err != nil {
					return false
				}
				a.addr = netip.AddrFrom4(r.A)
			case typeAAAA:
				r, err := p.AAAAResource()
				if err != nil {
					return false
				}
				a.addr = netip.AddrFrom16(r.AAAA)
			case typeNSEC:
				r, err := p.UnknownResource()
				if err != nil {
					return false
				}
				var ok bool
				a.has4, a.has6, ok = nsecBits(r.Data)
				if !ok {
					continue
				}
			default:
				if skip() != nil {
					return false
				}
				continue
			}
			m.answers = append(m.answers, a)
		}
	}
	if !walk(p.AnswerHeader, p.SkipAnswer) {
		return true
	}
	// Skip the authority section (record by record, bounded by budget).
	for {
		if budget <= 0 {
			return true
		}
		_, err := p.AuthorityHeader()
		if err == dnsmessage.ErrSectionDone {
			break
		}
		if err != nil {
			return true
		}
		budget--
		if p.SkipAuthority() != nil {
			return true
		}
	}
	walk(p.AdditionalHeader, p.SkipAdditional)
	return true
}

// nsecBits reads an NSEC RDATA (RFC 4034 section 4.1): the Next Domain
// Name (possibly compressed) then type bitmap windows. It reports whether
// types A and AAAA are asserted.
func nsecBits(d []byte) (has4, has6, ok bool) {
	i := 0
	for n := 0; ; n++ {
		if i >= len(d) || n > 128 {
			return false, false, false
		}
		l := int(d[i])
		if l&0xc0 == 0xc0 {
			i += 2
			break
		}
		if l&0xc0 != 0 {
			return false, false, false
		}
		i += 1 + l
		if l == 0 {
			break
		}
	}
	for i+2 <= len(d) {
		win, blen := d[i], int(d[i+1])
		i += 2
		if blen < 1 || blen > 32 || i+blen > len(d) {
			return false, false, false
		}
		if win == 0 {
			bm := d[i : i+blen]
			has4 = bm[0]&0x40 != 0
			has6 = blen > 3 && bm[3]&0x08 != 0
		}
		i += blen
	}
	if i != len(d) {
		return false, false, false
	}
	return has4, has6, true
}
