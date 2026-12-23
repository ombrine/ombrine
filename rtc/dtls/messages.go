package dtls

// Handshake message bodies (RFC 5246 section 7.4, RFC 6347 section 4.2,
// RFC 8422, RFC 5764, RFC 7627, RFC 5746). Parsers take untrusted bytes
// and return alert descriptions on failure; they never retain more than
// the bounded input.

// Handshake message types.
const (
	typeHelloRequest       uint8 = 0
	typeClientHello        uint8 = 1
	typeServerHello        uint8 = 2
	typeHelloVerifyRequest uint8 = 3
	typeCertificate        uint8 = 11
	typeServerKeyExchange  uint8 = 12
	typeCertificateRequest uint8 = 13
	typeServerHelloDone    uint8 = 14
	typeCertificateVerify  uint8 = 15
	typeClientKeyExchange  uint8 = 16
	typeFinished           uint8 = 20
)

// Extension types.
const (
	extSupportedGroups      uint16 = 10
	extECPointFormats       uint16 = 11
	extSignatureAlgorithms  uint16 = 13
	extUseSRTP              uint16 = 14
	extExtendedMasterSecret uint16 = 23
	extSupportedVersions    uint16 = 43
	extRenegotiationInfo    uint16 = 0xff01
)

const (
	versionDTLS10 uint16 = 0xfeff
	versionDTLS12 uint16 = 0xfefd

	maxExtensions   = 128
	maxCertificates = 10
	maxCookie       = 255
)

type clientHello struct {
	version     uint16
	random      [32]byte
	sessionID   []byte
	cookie      []byte
	suites      []uint16
	compression []byte

	groups       []uint16
	hasGroups    bool
	pointFormats []byte
	hasPoints    bool
	sigSchemes   []uint16
	hasSigs      bool
	srtp         []uint16
	srtpMKI      []byte
	hasSRTP      bool
	ems          bool
	reneg        bool
	renegData    []byte
	versions     []uint16 // supported_versions (DTLS 1.3 capable clients); ignored
}

func (m *clientHello) marshal() []byte {
	b := make([]byte, 0, 256)
	b = app16(b, m.version)
	b = append(b, m.random[:]...)
	b = appVec8(b, m.sessionID)
	b = appVec8(b, m.cookie)
	b = app16(b, uint16(2*len(m.suites)))
	for _, s := range m.suites {
		b = app16(b, s)
	}
	b = appVec8(b, m.compression)
	at := len(b)
	b = app16(b, 0)
	if m.hasGroups {
		b = app16(b, extSupportedGroups)
		b = app16(b, uint16(2+2*len(m.groups)))
		b = app16(b, uint16(2*len(m.groups)))
		for _, g := range m.groups {
			b = app16(b, g)
		}
	}
	if m.hasPoints {
		b = app16(b, extECPointFormats)
		b = app16(b, uint16(1+len(m.pointFormats)))
		b = appVec8(b, m.pointFormats)
	}
	if m.hasSigs {
		b = app16(b, extSignatureAlgorithms)
		b = app16(b, uint16(2+2*len(m.sigSchemes)))
		b = app16(b, uint16(2*len(m.sigSchemes)))
		for _, s := range m.sigSchemes {
			b = app16(b, s)
		}
	}
	if m.hasSRTP {
		b = app16(b, extUseSRTP)
		b = app16(b, uint16(2+2*len(m.srtp)+1+len(m.srtpMKI)))
		b = app16(b, uint16(2*len(m.srtp)))
		for _, p := range m.srtp {
			b = app16(b, p)
		}
		b = appVec8(b, m.srtpMKI)
	}
	if m.ems {
		b = app16(b, extExtendedMasterSecret)
		b = app16(b, 0)
	}
	if m.reneg {
		b = app16(b, extRenegotiationInfo)
		b = app16(b, uint16(1+len(m.renegData)))
		b = appVec8(b, m.renegData)
	}
	if len(b) == at+2 {
		return b[:at] // no extensions
	}
	patch16(b, at)
	return b
}

// readU16List reads a vector<2..2^16-2> of uint16 with a 16-bit length.
func readU16List(r *reader, out *[]uint16) bool {
	var v []byte
	if !r.vec16(&v) || len(v)%2 != 0 {
		return r.fail()
	}
	l := make([]uint16, len(v)/2)
	for i := range l {
		l[i] = uint16(v[2*i])<<8 | uint16(v[2*i+1])
	}
	*out = l
	return true
}

// extensions walks the extension block, rejecting duplicates and more
// than maxExtensions entries.
func parseExtensions(r *reader, fn func(typ uint16, body []byte) uint8) uint8 {
	if r.empty() {
		return 0
	}
	var block []byte
	if !r.vec16(&block) || !r.empty() {
		return alertDecodeError
	}
	er := reader{b: block}
	seen := make(map[uint16]bool)
	for !er.empty() {
		var typ uint16
		var body []byte
		if !er.u16(&typ) || !er.vec16(&body) {
			return alertDecodeError
		}
		if seen[typ] || len(seen) >= maxExtensions {
			return alertDecodeError
		}
		seen[typ] = true
		if a := fn(typ, body); a != 0 {
			return a
		}
	}
	return 0
}

func parseClientHello(b []byte) (*clientHello, uint8) {
	m := &clientHello{}
	r := reader{b: b}
	var rnd []byte
	var suites []byte
	if !r.u16(&m.version) || !r.bytes(32, &rnd) || !r.vec8(&m.sessionID) || !r.vec8(&m.cookie) ||
		!r.vec16(&suites) || len(suites)%2 != 0 || len(suites) == 0 || !r.vec8(&m.compression) || len(m.compression) == 0 {
		return nil, alertDecodeError
	}
	if len(m.sessionID) > 32 {
		return nil, alertDecodeError
	}
	copy(m.random[:], rnd)
	m.suites = make([]uint16, len(suites)/2)
	for i := range m.suites {
		m.suites[i] = uint16(suites[2*i])<<8 | uint16(suites[2*i+1])
	}
	a := parseExtensions(&r, func(typ uint16, body []byte) uint8 {
		er := reader{b: body}
		switch typ {
		case extSupportedGroups:
			m.hasGroups = true
			if !readU16List(&er, &m.groups) || !er.empty() {
				return alertDecodeError
			}
		case extECPointFormats:
			m.hasPoints = true
			if !er.vec8(&m.pointFormats) || !er.empty() || len(m.pointFormats) == 0 {
				return alertDecodeError
			}
		case extSignatureAlgorithms:
			m.hasSigs = true
			if !readU16List(&er, &m.sigSchemes) || !er.empty() || len(m.sigSchemes) == 0 {
				return alertDecodeError
			}
		case extUseSRTP:
			m.hasSRTP = true
			if !readU16List(&er, &m.srtp) || !er.vec8(&m.srtpMKI) || !er.empty() {
				return alertDecodeError
			}
		case extExtendedMasterSecret:
			if len(body) != 0 {
				return alertDecodeError
			}
			m.ems = true
		case extRenegotiationInfo:
			m.reneg = true
			if !er.vec8(&m.renegData) || !er.empty() {
				return alertDecodeError
			}
		case extSupportedVersions:
			var v []byte
			if !er.vec8(&v) || len(v)%2 != 0 || !er.empty() {
				return alertDecodeError
			}
			for i := 0; i+1 < len(v); i += 2 {
				m.versions = append(m.versions, uint16(v[i])<<8|uint16(v[i+1]))
			}
		}
		return 0
	})
	if a != 0 {
		return nil, a
	}
	return m, 0
}

type serverHello struct {
	version     uint16
	random      [32]byte
	sessionID   []byte
	suite       uint16
	compression uint8

	ems       bool
	reneg     bool
	renegData []byte
	hasPoints bool
	points    []byte
	srtp      uint16
	srtpMKI   []byte
	hasSRTP   bool
}

func (m *serverHello) marshal() []byte {
	b := make([]byte, 0, 96)
	b = app16(b, m.version)
	b = append(b, m.random[:]...)
	b = appVec8(b, m.sessionID)
	b = app16(b, m.suite)
	b = app8(b, m.compression)
	at := len(b)
	b = app16(b, 0)
	if m.reneg {
		b = app16(b, extRenegotiationInfo)
		b = app16(b, uint16(1+len(m.renegData)))
		b = appVec8(b, m.renegData)
	}
	if m.ems {
		b = app16(b, extExtendedMasterSecret)
		b = app16(b, 0)
	}
	if m.hasPoints {
		b = app16(b, extECPointFormats)
		b = app16(b, uint16(1+len(m.points)))
		b = appVec8(b, m.points)
	}
	if m.hasSRTP {
		b = app16(b, extUseSRTP)
		b = app16(b, uint16(2+2+1+len(m.srtpMKI)))
		b = app16(b, 2)
		b = app16(b, m.srtp)
		b = appVec8(b, m.srtpMKI)
	}
	if len(b) == at+2 {
		return b[:at]
	}
	patch16(b, at)
	return b
}

// parseServerHello parses a ServerHello; offered reports which extension
// types we sent (anything else is unsolicited).
func parseServerHello(b []byte, offered func(uint16) bool) (*serverHello, uint8) {
	m := &serverHello{}
	r := reader{b: b}
	var rnd []byte
	if !r.u16(&m.version) || !r.bytes(32, &rnd) || !r.vec8(&m.sessionID) || !r.u16(&m.suite) || !r.u8(&m.compression) {
		return nil, alertDecodeError
	}
	if len(m.sessionID) > 32 {
		return nil, alertDecodeError
	}
	copy(m.random[:], rnd)
	a := parseExtensions(&r, func(typ uint16, body []byte) uint8 {
		if !offered(typ) {
			return alertUnsupportedExtension
		}
		er := reader{b: body}
		switch typ {
		case extExtendedMasterSecret:
			if len(body) != 0 {
				return alertDecodeError
			}
			m.ems = true
		case extRenegotiationInfo:
			m.reneg = true
			if !er.vec8(&m.renegData) || !er.empty() {
				return alertDecodeError
			}
		case extECPointFormats:
			m.hasPoints = true
			if !er.vec8(&m.points) || !er.empty() {
				return alertDecodeError
			}
		case extUseSRTP:
			var l []uint16
			if !readU16List(&er, &l) || len(l) != 1 || !er.vec8(&m.srtpMKI) || !er.empty() {
				return alertDecodeError
			}
			m.hasSRTP, m.srtp = true, l[0]
		}
		return 0
	})
	if a != 0 {
		return nil, a
	}
	return m, 0
}

func marshalHelloVerifyRequest(version uint16, cookie []byte) []byte {
	return appVec8(app16(nil, version), cookie)
}

func parseHelloVerifyRequest(b []byte) (version uint16, cookie []byte, ok bool) {
	r := reader{b: b}
	if !r.u16(&version) || !r.vec8(&cookie) || !r.empty() {
		return 0, nil, false
	}
	return version, cookie, true
}

func marshalCertificate(chain [][]byte) []byte {
	var inner []byte
	for _, c := range chain {
		inner = appVec24(inner, c)
	}
	return appVec24(nil, inner)
}

// parseCertificate returns the DER certificates (the leaf first). total is
// bounded by the caller's message limit; maxChain caps the list.
func parseCertificate(b []byte, maxChain int) ([][]byte, uint8) {
	r := reader{b: b}
	var list []byte
	if !r.vec24(&list) || !r.empty() {
		return nil, alertDecodeError
	}
	if len(list) > maxChain {
		return nil, alertBadCertificate
	}
	lr := reader{b: list}
	var out [][]byte
	for !lr.empty() {
		var c []byte
		if !lr.vec24(&c) || len(c) == 0 {
			return nil, alertDecodeError
		}
		if len(out) >= maxCertificates {
			return nil, alertBadCertificate
		}
		out = append(out, c)
	}
	return out, 0
}

const curveTypeNamed = 3

// ecdheParams is the signed part of ServerKeyExchange.
func marshalECDHEParams(group uint16, pub []byte) []byte {
	b := []byte{curveTypeNamed}
	b = app16(b, group)
	return appVec8(b, pub)
}

func marshalServerKeyExchange(params []byte, scheme uint16, sig []byte) []byte {
	b := append([]byte(nil), params...)
	b = app16(b, scheme)
	return appVec16(b, sig)
}

func parseServerKeyExchange(b []byte) (params []byte, group uint16, pub []byte, scheme uint16, sig []byte, ok bool) {
	r := reader{b: b}
	var ct uint8
	if !r.u8(&ct) || ct != curveTypeNamed || !r.u16(&group) || !r.vec8(&pub) || len(pub) == 0 {
		return
	}
	params = b[:4+len(pub)]
	if !r.u16(&scheme) || !r.vec16(&sig) || !r.empty() {
		return
	}
	ok = true
	return
}

// Certificate types for CertificateRequest.
const (
	certTypeRSASign   = 1
	certTypeECDSASign = 64
)

func marshalCertificateRequest(schemes []uint16) []byte {
	b := appVec8(nil, []byte{certTypeRSASign, certTypeECDSASign})
	b = app16(b, uint16(2*len(schemes)))
	for _, s := range schemes {
		b = app16(b, s)
	}
	return app16(b, 0) // no certificate_authorities
}

func parseCertificateRequest(b []byte) (types []byte, schemes []uint16, ok bool) {
	r := reader{b: b}
	var cas []byte
	if !r.vec8(&types) || len(types) == 0 || !readU16List(&r, &schemes) || !r.vec16(&cas) || !r.empty() {
		return nil, nil, false
	}
	return types, schemes, true
}

func marshalDigitallySigned(scheme uint16, sig []byte) []byte {
	return appVec16(app16(nil, scheme), sig)
}

func parseDigitallySigned(b []byte) (scheme uint16, sig []byte, ok bool) {
	r := reader{b: b}
	if !r.u16(&scheme) || !r.vec16(&sig) || !r.empty() {
		return 0, nil, false
	}
	return scheme, sig, true
}

func parseClientKeyExchange(b []byte) ([]byte, bool) {
	r := reader{b: b}
	var pub []byte
	if !r.vec8(&pub) || len(pub) == 0 || !r.empty() {
		return nil, false
	}
	return pub, true
}
