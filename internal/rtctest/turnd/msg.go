package turnd

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"net/netip"

	"browser/rtc"
)

// STUN/TURN wire format (RFC 8489, RFC 8656), written independently of
// rtc/stun so that client and server bugs do not cancel out.

const (
	magicCookie    = 0x2112A442
	headerLen      = 20
	fingerprintXOR = 0x5354554e
	maxAttrs       = 64 // attributes parsed per message; more is malformed
)

// Methods.
const (
	methodBinding          = 0x001
	methodAllocate         = 0x003
	methodRefresh          = 0x004
	methodSend             = 0x006
	methodData             = 0x007
	methodCreatePermission = 0x008
	methodChannelBind      = 0x009
)

// Classes.
const (
	classRequest    = 0
	classIndication = 1
	classSuccess    = 2
	classError      = 3
)

// Attribute types.
const (
	attrMappedAddress       = 0x0001
	attrUsername            = 0x0006
	attrMessageIntegrity    = 0x0008
	attrErrorCode           = 0x0009
	attrUnknownAttributes   = 0x000A
	attrChannelNumber       = 0x000C
	attrLifetime            = 0x000D
	attrXORPeerAddress      = 0x0012
	attrData                = 0x0013
	attrRealm               = 0x0014
	attrNonce               = 0x0015
	attrXORRelayedAddress   = 0x0016
	attrRequestedFamily     = 0x0017
	attrEvenPort            = 0x0018
	attrRequestedTransport  = 0x0019
	attrDontFragment        = 0x001A
	attrMessageIntegrity256 = 0x001C
	attrPasswordAlgorithm   = 0x001D
	attrUserhash            = 0x001E
	attrXORMappedAddress    = 0x0020
	attrReservationToken    = 0x0022
	attrPriority            = 0x0024
	attrUseCandidate        = 0x0025
	attrAdditionalFamily    = 0x8000
	attrAddressErrorCode    = 0x8001
	attrPasswordAlgorithms  = 0x8002
	attrAlternateDomain     = 0x8003
	attrSoftware            = 0x8022
	attrAlternateServer     = 0x8023
	attrFingerprint         = 0x8028
	attrICEControlled       = 0x8029
	attrICEControlling      = 0x802A
	attrOversize            = 0x8FF0 // comprehension-optional filler (OversizeResponses)
)

// knownRequired lists the comprehension-required attributes (< 0x8000) the
// server understands; any other one in a request draws 420.
func knownRequired(t uint16) bool {
	switch t {
	case attrMappedAddress, attrUsername, attrMessageIntegrity, attrErrorCode,
		attrUnknownAttributes, attrChannelNumber, attrLifetime, attrXORPeerAddress,
		attrData, attrRealm, attrNonce, attrXORRelayedAddress, attrRequestedFamily,
		attrEvenPort, attrRequestedTransport, attrDontFragment, attrMessageIntegrity256,
		attrPasswordAlgorithm, attrUserhash, attrXORMappedAddress, attrReservationToken,
		attrPriority, attrUseCandidate:
		return true
	}
	return false
}

// Password algorithm numbers (RFC 8489 18.5).
const (
	algMD5    = 0x0001
	algSHA256 = 0x0002
)

var (
	errShort    = fmt.Errorf("turnd: short message: %w", rtc.ErrCorrupt)
	errNotSTUN  = fmt.Errorf("turnd: not a STUN message: %w", rtc.ErrCorrupt)
	errBadLen   = fmt.Errorf("turnd: bad length: %w", rtc.ErrCorrupt)
	errBadAttr  = fmt.Errorf("turnd: bad attribute: %w", rtc.ErrCorrupt)
	errTooMany  = fmt.Errorf("turnd: too many attributes: %w", rtc.ErrTooLarge)
	errBadAddr  = fmt.Errorf("turnd: bad address attribute: %w", rtc.ErrCorrupt)
	errTooLarge = fmt.Errorf("turnd: frame too large: %w", rtc.ErrTooLarge)
	errFraming  = fmt.Errorf("turnd: bad stream framing: %w", rtc.ErrCorrupt)
)

func msgType(method uint16, class uint8) uint16 {
	return method&0x000F | (method&0x0070)<<1 | (method&0x0F80)<<2 |
		uint16(class&1)<<4 | uint16(class&2)<<7
}

func splitType(t uint16) (method uint16, class uint8) {
	method = t&0x000F | (t>>1)&0x0070 | (t>>2)&0x0F80
	class = uint8((t>>4)&1 | (t>>7)&2)
	return
}

type attr struct {
	typ uint16
	val []byte
	off int // offset of the attribute header in message.raw
}

// message is a parsed STUN message. Its slices alias the input.
type message struct {
	method uint16
	class  uint8
	tid    [12]byte
	attrs  []attr
	raw    []byte
	mi     int // index in attrs of MESSAGE-INTEGRITY, -1 if absent
	mi256  int // MESSAGE-INTEGRITY-SHA256
	fp     int // FINGERPRINT
}

func pad4(n int) int { return (n + 3) &^ 3 }

// parseMessage decodes one complete STUN message (len(b) must equal the
// header length plus 20). Attributes after MESSAGE-INTEGRITY other than
// MESSAGE-INTEGRITY-SHA256 and FINGERPRINT are ignored (RFC 8489 14.5);
// anything after FINGERPRINT is malformed.
func parseMessage(b []byte) (*message, error) {
	if len(b) < headerLen {
		return nil, errShort
	}
	if b[0]&0xC0 != 0 || binary.BigEndian.Uint32(b[4:8]) != magicCookie {
		return nil, errNotSTUN
	}
	l := int(binary.BigEndian.Uint16(b[2:4]))
	if l%4 != 0 || headerLen+l != len(b) {
		return nil, errBadLen
	}
	m := &message{raw: b, mi: -1, mi256: -1, fp: -1}
	m.method, m.class = splitType(binary.BigEndian.Uint16(b[0:2]))
	copy(m.tid[:], b[8:20])
	off := headerLen
	for off < len(b) {
		if m.fp >= 0 {
			return nil, errBadAttr
		}
		if len(b)-off < 4 {
			return nil, errBadAttr
		}
		t := binary.BigEndian.Uint16(b[off:])
		vl := int(binary.BigEndian.Uint16(b[off+2:]))
		end := off + 4 + pad4(vl)
		if end > len(b) {
			return nil, errBadAttr
		}
		a := attr{typ: t, val: b[off+4 : off+4+vl], off: off}
		keep := true
		switch {
		case t == attrFingerprint:
		case m.mi256 >= 0:
			keep = false
		case m.mi >= 0 && t != attrMessageIntegrity256:
			keep = false
		}
		if keep {
			if len(m.attrs) >= maxAttrs {
				return nil, errTooMany
			}
			switch t {
			case attrMessageIntegrity:
				m.mi = len(m.attrs)
			case attrMessageIntegrity256:
				m.mi256 = len(m.attrs)
			case attrFingerprint:
				m.fp = len(m.attrs)
			}
			m.attrs = append(m.attrs, a)
		}
		off = end
	}
	return m, nil
}

// get returns the value of the first attribute of type t.
func (m *message) get(t uint16) ([]byte, bool) {
	for _, a := range m.attrs {
		if a.typ == t {
			return a.val, true
		}
	}
	return nil, false
}

// unknownRequired returns the comprehension-required attribute types the
// server does not understand (deduplicated, at most 16).
func (m *message) unknownRequired() []uint16 {
	var out []uint16
	for _, a := range m.attrs {
		if a.typ >= 0x8000 || knownRequired(a.typ) {
			continue
		}
		dup := false
		for _, u := range out {
			dup = dup || u == a.typ
		}
		if !dup && len(out) < 16 {
			out = append(out, a.typ)
		}
	}
	return out
}

// checkFingerprint verifies the FINGERPRINT attribute (true when absent).
func (m *message) checkFingerprint() bool {
	if m.fp < 0 {
		return true
	}
	a := m.attrs[m.fp]
	if len(a.val) != 4 {
		return false
	}
	return crc32.ChecksumIEEE(m.raw[:a.off])^fingerprintXOR == binary.BigEndian.Uint32(a.val)
}

// integrityHeader returns the 20-byte header with the length field set as
// if the message ended after an attribute at off with value length vl.
func (m *message) integrityHeader(off, vl int) [headerLen]byte {
	var h [headerLen]byte
	copy(h[:], m.raw[:headerLen])
	binary.BigEndian.PutUint16(h[2:4], uint16(off+4+vl-headerLen))
	return h
}

// checkIntegrity verifies MESSAGE-INTEGRITY (HMAC-SHA1) with key.
func (m *message) checkIntegrity(key []byte) bool {
	if m.mi < 0 {
		return false
	}
	a := m.attrs[m.mi]
	if len(a.val) != sha1.Size {
		return false
	}
	h := m.integrityHeader(a.off, sha1.Size)
	mac := hmac.New(sha1.New, key)
	mac.Write(h[:])
	mac.Write(m.raw[headerLen:a.off])
	return hmac.Equal(mac.Sum(nil), a.val)
}

// checkIntegrity256 verifies MESSAGE-INTEGRITY-SHA256 (possibly truncated
// to 16..32 bytes, a multiple of 4).
func (m *message) checkIntegrity256(key []byte) bool {
	if m.mi256 < 0 {
		return false
	}
	a := m.attrs[m.mi256]
	n := len(a.val)
	if n < 16 || n > sha256.Size || n%4 != 0 {
		return false
	}
	h := m.integrityHeader(a.off, n)
	mac := hmac.New(sha256.New, key)
	mac.Write(h[:])
	mac.Write(m.raw[headerLen:a.off])
	return hmac.Equal(mac.Sum(nil)[:n], a.val)
}

// builder encodes a STUN message.
type builder struct{ b []byte }

func newBuilder(method uint16, class uint8, tid [12]byte) *builder {
	b := make([]byte, headerLen, 128)
	binary.BigEndian.PutUint16(b[0:2], msgType(method, class))
	binary.BigEndian.PutUint32(b[4:8], magicCookie)
	copy(b[8:20], tid[:])
	return &builder{b: b}
}

func (m *builder) setLen(extra int) {
	binary.BigEndian.PutUint16(m.b[2:4], uint16(len(m.b)-headerLen+extra))
}

// add appends an attribute (value padded with zeros).
func (m *builder) add(t uint16, v []byte) {
	m.b = binary.BigEndian.AppendUint16(m.b, t)
	m.b = binary.BigEndian.AppendUint16(m.b, uint16(len(v)))
	m.b = append(m.b, v...)
	for i := len(v); i%4 != 0; i++ {
		m.b = append(m.b, 0)
	}
	m.setLen(0)
}

func (m *builder) addUint32(t uint16, v uint32) {
	m.add(t, binary.BigEndian.AppendUint32(nil, v))
}

func (m *builder) addXORAddr(t uint16, ap netip.AddrPort) {
	m.add(t, appendXORAddr(nil, ap, m.tid()))
}

func (m *builder) addAddr(t uint16, ap netip.AddrPort) { m.add(t, appendAddr(nil, ap)) }

func (m *builder) addError(code int, reason string) {
	v := []byte{0, 0, byte(code / 100 & 7), byte(code % 100)}
	if len(reason) > 128 {
		reason = reason[:128]
	}
	m.add(attrErrorCode, append(v, reason...))
}

func (m *builder) tid() [12]byte {
	var t [12]byte
	copy(t[:], m.b[8:20])
	return t
}

// addIntegrity appends MESSAGE-INTEGRITY (HMAC-SHA1 over the message so
// far, the length field already covering the attribute).
func (m *builder) addIntegrity(key []byte) {
	m.setLen(4 + sha1.Size)
	mac := hmac.New(sha1.New, key)
	mac.Write(m.b)
	m.add(attrMessageIntegrity, mac.Sum(nil))
}

// addIntegrity256 appends a full-length MESSAGE-INTEGRITY-SHA256.
func (m *builder) addIntegrity256(key []byte) {
	m.setLen(4 + sha256.Size)
	mac := hmac.New(sha256.New, key)
	mac.Write(m.b)
	m.add(attrMessageIntegrity256, mac.Sum(nil))
}

// addFingerprint appends FINGERPRINT; it must come last.
func (m *builder) addFingerprint() {
	m.setLen(8)
	m.addUint32(attrFingerprint, crc32.ChecksumIEEE(m.b)^fingerprintXOR)
}

func (m *builder) bytes() []byte { return m.b }

// Address attributes (RFC 8489 14.1, 14.2).

func appendAddr(dst []byte, ap netip.AddrPort) []byte {
	a := ap.Addr().Unmap()
	fam := byte(1)
	if a.Is6() {
		fam = 2
	}
	dst = append(dst, 0, fam)
	dst = binary.BigEndian.AppendUint16(dst, ap.Port())
	return append(dst, a.AsSlice()...)
}

func appendXORAddr(dst []byte, ap netip.AddrPort, tid [12]byte) []byte {
	start := len(dst)
	dst = appendAddr(dst, ap)
	v := dst[start:]
	xorAddrBytes(v, tid)
	return dst
}

// xorAddrBytes XORs port and address of an encoded address in place.
func xorAddrBytes(v []byte, tid [12]byte) {
	var k [16]byte
	binary.BigEndian.PutUint32(k[0:4], magicCookie)
	copy(k[4:], tid[:])
	v[2] ^= k[0]
	v[3] ^= k[1]
	for i := 4; i < len(v); i++ {
		v[i] ^= k[i-4]
	}
}

func parseAddr(v []byte) (netip.AddrPort, error) {
	if len(v) < 4 {
		return netip.AddrPort{}, errBadAddr
	}
	port := binary.BigEndian.Uint16(v[2:4])
	switch {
	case v[1] == 1 && len(v) == 8:
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(v[4:8])), port), nil
	case v[1] == 2 && len(v) == 20:
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(v[4:20])), port), nil
	}
	return netip.AddrPort{}, errBadAddr
}

func parseXORAddr(v []byte, tid [12]byte) (netip.AddrPort, error) {
	if len(v) != 8 && len(v) != 20 {
		return netip.AddrPort{}, errBadAddr
	}
	var tmp [20]byte
	c := tmp[:len(v)]
	copy(c, v)
	xorAddrBytes(c, tid)
	return parseAddr(c)
}

// parseErrorCode decodes ERROR-CODE.
func parseErrorCode(v []byte) (int, string, error) {
	if len(v) < 4 {
		return 0, "", errBadAttr
	}
	cls, num := int(v[2]&7), int(v[3])
	if cls < 3 || cls > 6 || num > 99 {
		return 0, "", errBadAttr
	}
	return cls*100 + num, string(v[4:]), nil
}

// ChannelData (RFC 8656 12.4).

func isChannel(n uint16) bool { return n >= 0x4000 && n <= 0x4FFF }

// appendChannelData frames payload for channel n, padded to 4 bytes when
// pad (TCP and TLS, RFC 8656 12.5).
func appendChannelData(dst []byte, n uint16, payload []byte, pad bool) []byte {
	dst = binary.BigEndian.AppendUint16(dst, n)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(payload)))
	dst = append(dst, payload...)
	if pad {
		for i := len(payload); i%4 != 0; i++ {
			dst = append(dst, 0)
		}
	}
	return dst
}

// parseChannelData splits a ChannelData message; trailing bytes beyond the
// length (padding) are ignored.
func parseChannelData(b []byte) (uint16, []byte, error) {
	if len(b) < 4 {
		return 0, nil, errShort
	}
	n := binary.BigEndian.Uint16(b[0:2])
	l := int(binary.BigEndian.Uint16(b[2:4]))
	if !isChannel(n) {
		return 0, nil, errBadAttr
	}
	if 4+l > len(b) {
		return 0, nil, errBadLen
	}
	return n, b[4 : 4+l], nil
}

// Stream framing (RFC 8656 12.5): STUN messages and padded ChannelData
// back to back.

// frameLen returns the total length of the frame starting at b, 0 when
// more bytes are needed to know it.
func frameLen(b []byte) (int, error) {
	if len(b) < 4 {
		return 0, nil
	}
	l := int(binary.BigEndian.Uint16(b[2:4]))
	switch b[0] >> 6 {
	case 0:
		if l%4 != 0 {
			return 0, errFraming
		}
		return headerLen + l, nil
	case 1:
		if !isChannel(binary.BigEndian.Uint16(b[0:2])) {
			return 0, errFraming
		}
		return 4 + pad4(l), nil
	}
	return 0, errFraming
}

// framer reassembles frames from a byte stream in a fixed buffer.
type framer struct {
	buf []byte
	n   int
}

func newFramer(max int) *framer { return &framer{buf: make([]byte, max)} }

// push consumes p and calls emit for each complete frame (the slice is
// only valid during the call). A frame longer than the buffer or bad
// framing returns an error; the stream must then be closed.
func (f *framer) push(p []byte, emit func([]byte)) error {
	for len(p) > 0 {
		k := copy(f.buf[f.n:], p)
		f.n += k
		p = p[k:]
		for {
			total, err := frameLen(f.buf[:f.n])
			if err != nil {
				return err
			}
			if total == 0 || f.n < total {
				if total > len(f.buf) {
					return errTooLarge
				}
				break
			}
			emit(f.buf[:total])
			copy(f.buf, f.buf[total:f.n])
			f.n -= total
		}
		if k == 0 && len(p) > 0 {
			return errTooLarge // cannot happen: a full buffer holds a whole frame
		}
	}
	return nil
}
