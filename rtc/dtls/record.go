package dtls

import (
	"crypto/aes"
	"crypto/cipher"
	"math/bits"
)

// Record layer (RFC 6347 section 4.1) with AES-GCM protection (RFC 5288).

// Content types.
const (
	ctChangeCipherSpec uint8 = 20
	ctAlert            uint8 = 21
	ctHandshake        uint8 = 22
	ctApplicationData  uint8 = 23
)

const (
	recordHeaderLen    = 13
	handshakeHeaderLen = 12
	gcmExplicitNonce   = 8
	gcmTagLen          = 16
	aeadOverhead       = gcmExplicitNonce + gcmTagLen
	maxPlaintext       = 1 << 14
	maxCiphertext      = maxPlaintext + 2048
	maxSeq             = 1<<48 - 1
)

// Alert levels and descriptions (RFC 5246 section 7.2).
const (
	alertLevelWarning = 1
	alertLevelFatal   = 2

	alertCloseNotify          uint8 = 0
	alertUnexpectedMessage    uint8 = 10
	alertBadRecordMAC         uint8 = 20
	alertHandshakeFailure     uint8 = 40
	alertBadCertificate       uint8 = 42
	alertUnsupportedCert      uint8 = 43
	alertCertificateUnknown   uint8 = 46
	alertIllegalParameter     uint8 = 47
	alertDecodeError          uint8 = 50
	alertDecryptError         uint8 = 51
	alertProtocolVersion      uint8 = 70
	alertInsufficientSecurity uint8 = 71
	alertInternalError        uint8 = 80
	alertUserCanceled         uint8 = 90
	alertNoRenegotiation      uint8 = 100
	alertUnsupportedExtension uint8 = 110
)

func alertName(d uint8) string {
	switch d {
	case alertCloseNotify:
		return "close_notify"
	case alertUnexpectedMessage:
		return "unexpected_message"
	case alertBadRecordMAC:
		return "bad_record_mac"
	case alertHandshakeFailure:
		return "handshake_failure"
	case alertBadCertificate:
		return "bad_certificate"
	case alertUnsupportedCert:
		return "unsupported_certificate"
	case alertCertificateUnknown:
		return "certificate_unknown"
	case alertIllegalParameter:
		return "illegal_parameter"
	case alertDecodeError:
		return "decode_error"
	case alertDecryptError:
		return "decrypt_error"
	case alertProtocolVersion:
		return "protocol_version"
	case alertInsufficientSecurity:
		return "insufficient_security"
	case alertInternalError:
		return "internal_error"
	case alertUserCanceled:
		return "user_canceled"
	case alertNoRenegotiation:
		return "no_renegotiation"
	case alertUnsupportedExtension:
		return "unsupported_extension"
	}
	return "alert"
}

type recordHeader struct {
	typ     uint8
	version uint16
	epoch   uint16
	seq     uint64
	length  int
}

// parseRecordHeader reads one record header; ok is false when the
// datagram cannot hold a plausible record (the rest is then dropped).
func parseRecordHeader(b []byte) (h recordHeader, body []byte, rest []byte, ok bool) {
	if len(b) < recordHeaderLen {
		return h, nil, nil, false
	}
	h.typ = b[0]
	h.version = uint16(b[1])<<8 | uint16(b[2])
	h.epoch = uint16(b[3])<<8 | uint16(b[4])
	for i := 5; i < 11; i++ {
		h.seq = h.seq<<8 | uint64(b[i])
	}
	h.length = int(b[11])<<8 | int(b[12])
	if h.version != versionDTLS12 && h.version != versionDTLS10 {
		return h, nil, nil, false
	}
	if h.length > maxCiphertext || recordHeaderLen+h.length > len(b) {
		return h, nil, nil, false
	}
	return h, b[recordHeaderLen : recordHeaderLen+h.length], b[recordHeaderLen+h.length:], true
}

func appendRecordHeader(b []byte, typ uint8, epoch uint16, seq uint64, length int) []byte {
	b = append(b, typ, byte(versionDTLS12>>8), byte(versionDTLS12&0xff))
	b = app16(b, epoch)
	b = app48(b, seq)
	return app16(b, uint16(length))
}

// cipherState protects records of one direction and epoch.
type cipherState struct {
	aead  cipher.AEAD
	iv    [4]byte
	nonce [12]byte
	aad   [13]byte
}

func newCipherState(key, iv []byte) (*cipherState, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	cs := &cipherState{aead: g}
	copy(cs.iv[:], iv)
	return cs, nil
}

func (cs *cipherState) setAAD(typ uint8, version, epoch uint16, seq uint64, n int) {
	a := &cs.aad
	a[0], a[1] = byte(epoch>>8), byte(epoch)
	for i := 0; i < 6; i++ {
		a[2+i] = byte(seq >> (40 - 8*i))
	}
	a[8] = typ
	a[9], a[10] = byte(version>>8), byte(version)
	a[11], a[12] = byte(n>>8), byte(n)
}

// seal appends a protected record carrying pt to out.
func (cs *cipherState) seal(out []byte, typ uint8, epoch uint16, seq uint64, pt []byte) []byte {
	out = appendRecordHeader(out, typ, epoch, seq, gcmExplicitNonce+len(pt)+gcmTagLen)
	explicit := len(out)
	out = app16(out, epoch)
	out = app48(out, seq)
	copy(cs.nonce[:4], cs.iv[:])
	copy(cs.nonce[4:], out[explicit:explicit+8])
	cs.setAAD(typ, versionDTLS12, epoch, seq, len(pt))
	return cs.aead.Seal(out, cs.nonce[:], pt, cs.aad[:])
}

// open authenticates and decrypts a record body in place.
func (cs *cipherState) open(h recordHeader, body []byte) ([]byte, bool) {
	if len(body) < aeadOverhead {
		return nil, false
	}
	copy(cs.nonce[:4], cs.iv[:])
	copy(cs.nonce[4:], body[:gcmExplicitNonce])
	n := len(body) - aeadOverhead
	if n > maxPlaintext {
		return nil, false
	}
	cs.setAAD(h.typ, h.version, h.epoch, h.seq, n)
	pt, err := cs.aead.Open(body[gcmExplicitNonce:gcmExplicitNonce], cs.nonce[:], body[gcmExplicitNonce:], cs.aad[:])
	if err != nil {
		return nil, false
	}
	return pt, true
}

// replayWindow is the per-epoch anti-replay window over record sequence
// numbers (RFC 6347 section 4.1.2.6), up to 64 records wide.
type replayWindow struct {
	top  uint64
	bits uint64
	init bool
	size uint64
}

func (w *replayWindow) check(seq uint64) bool {
	if !w.init || seq > w.top {
		return true
	}
	d := w.top - seq
	if d >= w.size {
		return false
	}
	return w.bits&(1<<d) == 0
}

func (w *replayWindow) accept(seq uint64) {
	if !w.init {
		w.init, w.top, w.bits = true, seq, 1
		return
	}
	if seq > w.top {
		d := seq - w.top
		if d >= 64 {
			w.bits = 0
		} else {
			w.bits <<= d
		}
		w.bits |= 1
		w.top = seq
		return
	}
	if d := w.top - seq; d < 64 {
		w.bits |= 1 << d
	}
}

// fragBuf reassembles one handshake message (RFC 6347 section 4.2.3).
type fragBuf struct {
	typ    uint8
	length int
	epoch  uint16
	data   []byte
	have   []uint64
	got    int
}

func newFragBuf(typ uint8, length int, epoch uint16) *fragBuf {
	return &fragBuf{typ: typ, length: length, epoch: epoch, data: make([]byte, length), have: make([]uint64, length/64+1)}
}

func (f *fragBuf) add(off int, frag []byte) {
	copy(f.data[off:], frag)
	end := off + len(frag)
	for i := off; i < end; {
		w := i / 64
		if i%64 == 0 && end-i >= 64 {
			if f.have[w] != ^uint64(0) {
				f.got += 64 - bits.OnesCount64(f.have[w])
				f.have[w] = ^uint64(0)
			}
			i += 64
			continue
		}
		bit := uint64(1) << (i % 64)
		if f.have[w]&bit == 0 {
			f.have[w] |= bit
			f.got++
		}
		i++
	}
}

func (f *fragBuf) complete() bool { return f.got == f.length }
