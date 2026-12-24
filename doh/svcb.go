package doh

import (
	"crypto/hpke"
	"encoding/binary"
	"errors"
	"net/netip"
)

// SVCB and HTTPS records (RFC 9460): the parameters a browser uses. The
// rdata is parsed strictly: SvcParamKeys strictly increasing, each value
// well formed for its key, "mandatory" consistent. A record naming a
// mandatory key we do not understand is unusable (2.4.3), which
// ParseSVCB reports with ErrUnsupportedMandatory.

// SvcParamKeys.
const (
	svcMandatory     = 0
	svcALPN          = 1
	svcNoDefaultALPN = 2
	svcPort          = 3
	svcIPv4Hint      = 4
	svcECH           = 5
	svcIPv6Hint      = 6
)

const maxSvcParams = 64

// ErrUnsupportedMandatory marks a record that lists a mandatory key this
// client does not implement; such records must be ignored.
var ErrUnsupportedMandatory = errors.New("doh: SVCB record with an unsupported mandatory key")

// SVCB is a parsed SVCB/HTTPS record.
type SVCB struct {
	Priority uint16 // 0: AliasMode
	Target   string // "" means the owner name (".")
	ALPN     []string
	// NoDefaultALPN: the default protocol (http/1.1) is not implied.
	NoDefaultALPN bool
	Port          int // meaningful when HasPort
	HasPort       bool
	IPv4Hint      []netip.Addr
	IPv6Hint      []netip.Addr
	// ECH is the ECHConfigList (draft-ietf-tls-svcb-ech), nil if absent.
	ECH []byte
	// MandatoryECH: "ech" is a mandatory key, so a client that cannot
	// use this ECH configuration must ignore the record (RFC 9460
	// 2.4.3; pickService).
	MandatoryECH bool
}

// ParseSVCB parses SVCB/HTTPS rdata.
func ParseSVCB(data []byte) (*SVCB, error) {
	if len(data) < 3 {
		return nil, errBadRData
	}
	s := &SVCB{Priority: binary.BigEndian.Uint16(data)}
	target, off, err := readUncompressedName(data, 2)
	if err != nil {
		return nil, err
	}
	s.Target = target
	var mandatory []uint16
	seen := map[uint16]bool{}
	last := -1
	for n := 0; off < len(data); n++ {
		if n >= maxSvcParams || off+4 > len(data) {
			return nil, errBadRData
		}
		key := binary.BigEndian.Uint16(data[off:])
		vlen := int(binary.BigEndian.Uint16(data[off+2:]))
		off += 4
		if int(key) <= last || off+vlen > len(data) || key == 65535 {
			return nil, errBadRData // keys strictly increasing; 65535 reserved
		}
		last = int(key)
		v := data[off : off+vlen]
		off += vlen
		seen[key] = true
		switch key {
		case svcMandatory:
			if vlen == 0 || vlen%2 != 0 {
				return nil, errBadRData
			}
			prev := -1
			for i := 0; i < vlen; i += 2 {
				k := binary.BigEndian.Uint16(v[i:])
				if int(k) <= prev || k == svcMandatory {
					return nil, errBadRData
				}
				prev = int(k)
				mandatory = append(mandatory, k)
			}
		case svcALPN:
			if vlen == 0 {
				return nil, errBadRData
			}
			for i := 0; i < vlen; {
				l := int(v[i])
				if l == 0 || i+1+l > vlen {
					return nil, errBadRData
				}
				if len(s.ALPN) < 16 {
					s.ALPN = append(s.ALPN, string(v[i+1:i+1+l]))
				}
				i += 1 + l
			}
		case svcNoDefaultALPN:
			if vlen != 0 {
				return nil, errBadRData
			}
			s.NoDefaultALPN = true
		case svcPort:
			if vlen != 2 {
				return nil, errBadRData
			}
			s.Port, s.HasPort = int(binary.BigEndian.Uint16(v)), true
		case svcIPv4Hint:
			if vlen == 0 || vlen%4 != 0 {
				return nil, errBadRData
			}
			for i := 0; i < vlen && len(s.IPv4Hint) < 16; i += 4 {
				s.IPv4Hint = append(s.IPv4Hint, netip.AddrFrom4([4]byte(v[i:i+4])))
			}
		case svcECH:
			if vlen == 0 {
				return nil, errBadRData
			}
			s.ECH = append([]byte(nil), v...)
		case svcIPv6Hint:
			if vlen == 0 || vlen%16 != 0 {
				return nil, errBadRData
			}
			for i := 0; i < vlen && len(s.IPv6Hint) < 16; i += 16 {
				s.IPv6Hint = append(s.IPv6Hint, netip.AddrFrom16([16]byte(v[i:i+16])))
			}
		}
	}
	// no-default-alpn requires alpn (RFC 9460 7.1.1)
	if s.NoDefaultALPN && !seen[svcALPN] {
		return nil, errBadRData
	}
	for _, k := range mandatory {
		if !seen[k] {
			return nil, errBadRData // a mandatory key must be present
		}
		if k > svcIPv6Hint {
			return nil, ErrUnsupportedMandatory
		}
		if k == svcECH {
			s.MandatoryECH = true
		}
	}
	return s, nil
}

// ValidECHConfigList reports whether list is a well-formed ECHConfigList
// (RFC 9849, version 0xfe0d) that crypto/tls can use, by the rules it
// applies: every configuration of a known version must parse; the first
// one with a public name that is a valid DNS host name of two labels or
// more (letters, digits, inner hyphens), no mandatory extension, a KEM
// crypto/hpke implements with a public key it accepts (points on the
// curve, a valid ML-KEM key) and a KDF and AEAD it implements (not
// export-only) is the one crypto/tls picks, and the HPKE setup with it
// must succeed (an X25519 key of low order fails there). crypto/tls
// fails the handshake when given a list it cannot use, so such lists are
// dropped instead (the connection goes without ECH, as RFC 9849 6.1 has
// a client without a usable configuration do). netload checks a list
// from any resolver once more before using it (netload/resolver.go).
func ValidECHConfigList(list []byte) bool {
	if len(list) < 2 || len(list) > maxMessage {
		return false
	}
	total := int(binary.BigEndian.Uint16(list))
	if total != len(list)-2 || total == 0 {
		return false
	}
	var picked []byte // the configuration crypto/tls would use
	var pub hpke.PublicKey
	var kdf hpke.KDF
	var aead hpke.AEAD
	b := list[2:]
	for len(b) > 0 {
		if len(b) < 4 {
			return false
		}
		version := binary.BigEndian.Uint16(b)
		clen := int(binary.BigEndian.Uint16(b[2:]))
		if 4+clen > len(b) {
			return false
		}
		if version == 0xfe0d {
			c, ok := parseECHConfig(b[4 : 4+clen])
			if !ok {
				return false // crypto/tls rejects the whole list
			}
			if picked == nil {
				if p, k, a, usable := c.usable(); usable {
					picked, pub, kdf, aead = b[:4+clen], p, k, a
				}
			}
		}
		b = b[4+clen:]
	}
	if picked == nil {
		return false
	}
	info := append([]byte("tls ech\x00"), picked...)
	_, _, err := hpke.NewSender(pub, kdf, aead, info)
	return err == nil
}

// echConfig is a parsed version 0xfe0d ECHConfig (the fields crypto/tls
// looks at).
type echConfig struct {
	kem        uint16
	publicKey  []byte
	suites     [][2]uint16 // (KDF, AEAD)
	publicName string
	mandatory  bool // a mandatory extension (none are implemented)
}

// parseECHConfig parses the contents of one version 0xfe0d ECHConfig;
// false when it is malformed.
func parseECHConfig(c []byte) (echConfig, bool) {
	var ec echConfig
	// config_id(1) kem_id(2) public_key<0..2^16-1>
	if len(c) < 3+2 {
		return ec, false
	}
	ec.kem = binary.BigEndian.Uint16(c[1:])
	pkLen := int(binary.BigEndian.Uint16(c[3:]))
	off := 5 + pkLen
	if off+2 > len(c) {
		return ec, false
	}
	ec.publicKey = c[5:off]
	csLen := int(binary.BigEndian.Uint16(c[off:]))
	off += 2
	if csLen%4 != 0 || off+csLen > len(c) {
		return ec, false
	}
	for i := off; i < off+csLen && len(ec.suites) < 64; i += 4 {
		ec.suites = append(ec.suites, [2]uint16{binary.BigEndian.Uint16(c[i:]), binary.BigEndian.Uint16(c[i+2:])})
	}
	off += csLen
	// maximum_name_length(1) public_name<0..255>
	if off+2 > len(c) {
		return ec, false
	}
	off++
	nameLen := int(c[off])
	off++
	if off+nameLen > len(c) {
		return ec, false
	}
	ec.publicName = string(c[off : off+nameLen])
	off += nameLen
	// extensions<0..2^16-1>
	if off+2 > len(c) {
		return ec, false
	}
	extLen := int(binary.BigEndian.Uint16(c[off:]))
	off += 2
	if off+extLen != len(c) {
		return ec, false
	}
	for e := c[off:]; len(e) > 0; {
		if len(e) < 4 {
			return ec, false
		}
		typ := binary.BigEndian.Uint16(e)
		l := int(binary.BigEndian.Uint16(e[2:]))
		if 4+l > len(e) {
			return ec, false
		}
		if typ&0x8000 != 0 {
			ec.mandatory = true
		}
		e = e[4+l:]
	}
	return ec, true
}

// usable reports whether crypto/tls would pick ec (its pickECHConfig
// rules) and returns the key and the suite it would use.
func (ec echConfig) usable() (hpke.PublicKey, hpke.KDF, hpke.AEAD, bool) {
	if ec.mandatory || !echPublicNameOK(ec.publicName) {
		return nil, nil, nil, false
	}
	kem, err := hpke.NewKEM(ec.kem)
	if err != nil {
		return nil, nil, nil, false
	}
	pub, err := kem.NewPublicKey(ec.publicKey)
	if err != nil {
		return nil, nil, nil, false
	}
	for _, s := range ec.suites {
		kdf, err := hpke.NewKDF(s[0])
		if err != nil {
			continue
		}
		if s[1] == 0xffff {
			continue // export-only: cannot seal the inner ClientHello
		}
		aead, err := hpke.NewAEAD(s[1])
		if err != nil {
			continue
		}
		return pub, kdf, aead, true
	}
	return nil, nil, nil, false
}

// echPublicNameOK is crypto/tls's check of an ECHConfig public_name: at
// most 253 bytes, two labels or more, each non-empty, of ASCII letters,
// digits and hyphens, not starting or ending with a hyphen.
func echPublicNameOK(name string) bool {
	if len(name) > 253 {
		return false
	}
	labels, n := 0, 0
	for i := 0; i <= len(name); i++ {
		if i == len(name) || name[i] == '.' {
			if n == 0 || name[i-1] == '-' {
				return false
			}
			labels++
			n = 0
			continue
		}
		r := name[i]
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r == '-':
			if n == 0 {
				return false
			}
		default:
			return false
		}
		n++
	}
	return labels > 1
}
