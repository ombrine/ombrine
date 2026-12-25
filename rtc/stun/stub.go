package stun

// Typed attribute helpers (the file keeps its M0 skeleton name). Getters return ok=false for a missing or
// malformed attribute; they never panic.

import (
	"encoding/binary"
	"net/netip"
	"unicode/utf8"
)

// Address families of the address attributes.
const (
	familyIPv4 = 0x01
	familyIPv6 = 0x02
)

func encodeAddr(ap netip.AddrPort, xor bool, tid [12]byte) []byte {
	a := ap.Addr().Unmap()
	port := ap.Port()
	var v []byte
	if a.Is4() {
		v = make([]byte, 8)
		v[1] = familyIPv4
		ip := a.As4()
		copy(v[4:], ip[:])
	} else {
		v = make([]byte, 20)
		v[1] = familyIPv6
		ip := a.As16()
		copy(v[4:], ip[:])
	}
	if xor {
		port ^= MagicCookie >> 16
		var key [16]byte
		binary.BigEndian.PutUint32(key[:], MagicCookie)
		copy(key[4:], tid[:])
		for i := 4; i < len(v); i++ {
			v[i] ^= key[i-4]
		}
	}
	binary.BigEndian.PutUint16(v[2:], port)
	return v
}

func decodeAddr(v []byte, xor bool, tid [12]byte) (netip.AddrPort, bool) {
	if len(v) < 4 {
		return netip.AddrPort{}, false
	}
	port := binary.BigEndian.Uint16(v[2:])
	var key [16]byte
	if xor {
		port ^= MagicCookie >> 16
		binary.BigEndian.PutUint32(key[:], MagicCookie)
		copy(key[4:], tid[:])
	}
	switch v[1] {
	case familyIPv4:
		if len(v) != 8 {
			return netip.AddrPort{}, false
		}
		var ip [4]byte
		for i := range ip {
			ip[i] = v[4+i] ^ key[i]
		}
		return netip.AddrPortFrom(netip.AddrFrom4(ip), port), true
	case familyIPv6:
		if len(v) != 20 {
			return netip.AddrPort{}, false
		}
		var ip [16]byte
		for i := range ip {
			ip[i] = v[4+i] ^ key[i]
		}
		return netip.AddrPortFrom(netip.AddrFrom16(ip), port), true
	}
	return netip.AddrPort{}, false
}

// AddXORAddr adds an XOR-encoded address attribute (XOR-MAPPED-ADDRESS,
// XOR-PEER-ADDRESS, XOR-RELAYED-ADDRESS).
func (m *Message) AddXORAddr(t AttrType, ap netip.AddrPort) {
	m.Attrs = append(m.Attrs, Attr{Type: t, Value: encodeAddr(ap, true, m.TransactionID)})
}

// XORAddr decodes an XOR-encoded address attribute.
func (m *Message) XORAddr(t AttrType) (netip.AddrPort, bool) {
	v, ok := m.Get(t)
	if !ok {
		return netip.AddrPort{}, false
	}
	return decodeAddr(v, true, m.TransactionID)
}

// XORAddrs decodes every attribute of type t (a TURN allocation can carry
// two XOR-RELAYED-ADDRESS attributes, one per family), at most 4.
func (m *Message) XORAddrs(t AttrType) []netip.AddrPort {
	var out []netip.AddrPort
	for _, a := range m.Attrs {
		if a.Type == t && len(out) < 4 {
			if ap, ok := decodeAddr(a.Value, true, m.TransactionID); ok {
				out = append(out, ap)
			}
		}
	}
	return out
}

// AddAddr adds a plain address attribute (MAPPED-ADDRESS,
// ALTERNATE-SERVER, OTHER-ADDRESS).
func (m *Message) AddAddr(t AttrType, ap netip.AddrPort) {
	m.Attrs = append(m.Attrs, Attr{Type: t, Value: encodeAddr(ap, false, m.TransactionID)})
}

// Addr decodes a plain address attribute.
func (m *Message) Addr(t AttrType) (netip.AddrPort, bool) {
	v, ok := m.Get(t)
	if !ok {
		return netip.AddrPort{}, false
	}
	return decodeAddr(v, false, m.TransactionID)
}

// MappedAddress returns XOR-MAPPED-ADDRESS, or MAPPED-ADDRESS from an old
// RFC 3489 server.
func (m *Message) MappedAddress() (netip.AddrPort, bool) {
	if ap, ok := m.XORAddr(AttrXORMappedAddress); ok {
		return ap, true
	}
	return m.Addr(AttrMappedAddress)
}

// AddString adds a text attribute (USERNAME, REALM, NONCE, SOFTWARE).
func (m *Message) AddString(t AttrType, s string) { m.Add(t, []byte(s)) }

// String returns a text attribute; ok is false when absent, longer than
// max bytes (when max > 0) or not valid UTF-8.
func (m *Message) String(t AttrType, max int) (string, bool) {
	v, ok := m.Get(t)
	if !ok || (max > 0 && len(v) > max) || !utf8.Valid(v) {
		return "", false
	}
	return string(v), true
}

// Text attribute size limits (RFC 8489 14.3, 14.9, 14.10).
const (
	MaxUsername = 513
	MaxRealm    = 763
	MaxNonce    = 763
	MaxSoftware = 763
	MaxReason   = 763
)

// AddUint32 adds a 32-bit attribute (PRIORITY, LIFETIME).
func (m *Message) AddUint32(t AttrType, v uint32) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	m.Add(t, b[:])
}

// Uint32 decodes a 32-bit attribute.
func (m *Message) Uint32(t AttrType) (uint32, bool) {
	v, ok := m.Get(t)
	if !ok || len(v) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(v), true
}

// AddUint64 adds a 64-bit attribute (ICE-CONTROLLING, ICE-CONTROLLED).
func (m *Message) AddUint64(t AttrType, v uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	m.Add(t, b[:])
}

// Uint64 decodes a 64-bit attribute.
func (m *Message) Uint64(t AttrType) (uint64, bool) {
	v, ok := m.Get(t)
	if !ok || len(v) != 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(v), true
}

// AddFlag adds an empty attribute (USE-CANDIDATE, DONT-FRAGMENT).
func (m *Message) AddFlag(t AttrType) { m.Attrs = append(m.Attrs, Attr{Type: t}) }

// AddErrorCode adds ERROR-CODE.
func (m *Message) AddErrorCode(code int, reason string) {
	if len(reason) > MaxReason {
		reason = reason[:MaxReason]
	}
	v := make([]byte, 4, 4+len(reason))
	v[2] = byte(code / 100 & 7)
	v[3] = byte(code % 100)
	v = append(v, reason...)
	m.Attrs = append(m.Attrs, Attr{Type: AttrErrorCode, Value: v})
}

// ErrorCode decodes ERROR-CODE (code 300-699).
func (m *Message) ErrorCode() (code int, reason string, ok bool) {
	v, ok := m.Get(AttrErrorCode)
	if !ok || len(v) < 4 {
		return 0, "", false
	}
	class, num := int(v[2]&7), int(v[3])
	if class < 3 || class > 6 || num > 99 {
		return 0, "", false
	}
	r := v[4:]
	if len(r) > MaxReason {
		r = r[:MaxReason]
	}
	return class*100 + num, string(r), true
}

// AddUnknownAttributes adds UNKNOWN-ATTRIBUTES.
func (m *Message) AddUnknownAttributes(ts []AttrType) {
	v := make([]byte, 0, 2*len(ts))
	for _, t := range ts {
		v = binary.BigEndian.AppendUint16(v, uint16(t))
	}
	m.Attrs = append(m.Attrs, Attr{Type: AttrUnknownAttributes, Value: v})
}

// ChannelNumber decodes CHANNEL-NUMBER.
func (m *Message) ChannelNumber() (uint16, bool) {
	v, ok := m.Get(AttrChannelNumber)
	if !ok || len(v) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint16(v), true
}

// AddChannelNumber adds CHANNEL-NUMBER.
func (m *Message) AddChannelNumber(ch uint16) {
	var b [4]byte
	binary.BigEndian.PutUint16(b[:], ch)
	m.Add(AttrChannelNumber, b[:])
}

// AddRequestedTransport adds REQUESTED-TRANSPORT (17 = UDP).
func (m *Message) AddRequestedTransport(proto byte) {
	m.Add(AttrRequestedTransport, []byte{proto, 0, 0, 0})
}

// PasswordAlgorithm identifiers (RFC 8489 18.5).
const (
	PasswordAlgMD5    = 0x0001
	PasswordAlgSHA256 = 0x0002
)

// PasswordAlgorithms decodes PASSWORD-ALGORITHMS into algorithm ids (at
// most 16 entries and at most 256 bytes; trailing bytes are rejected).
func (m *Message) PasswordAlgorithms() ([]uint16, bool) {
	v, ok := m.Get(AttrPasswordAlgorithms)
	if !ok || len(v) == 0 || len(v) > 256 {
		return nil, false
	}
	var out []uint16
	for len(v) > 0 {
		if len(v) < 4 || len(out) >= 16 {
			return nil, false
		}
		alg := binary.BigEndian.Uint16(v)
		pl := int(binary.BigEndian.Uint16(v[2:]))
		pl = (pl + 3) &^ 3
		if 4+pl > len(v) {
			return nil, false
		}
		out = append(out, alg)
		v = v[4+pl:]
	}
	return out, true
}

// AddPasswordAlgorithm adds PASSWORD-ALGORITHM (no parameters).
func (m *Message) AddPasswordAlgorithm(alg uint16) {
	var b [4]byte
	binary.BigEndian.PutUint16(b[:], alg)
	m.Add(AttrPasswordAlgorithm, b[:])
}
