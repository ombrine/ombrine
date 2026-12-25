package srtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"fmt"
	"hash"
	"sync"

	"browser/rtc"
)

// Protection profiles (RFC 5764, RFC 7714 registry values).
const (
	AES128_CM_HMAC_SHA1_80 = 0x0001
	AES128_CM_HMAC_SHA1_32 = 0x0002
	AEAD_AES_128_GCM       = 0x0007
	AEAD_AES_256_GCM       = 0x0008
)

// Errors. They wrap the rtc sentinels so errors.Is(err, rtc.ErrCorrupt)
// works; each is a fixed value so the per-packet paths never allocate.
var (
	// ErrAuth: the authentication tag (or AEAD tag) did not verify.
	ErrAuth = fmt.Errorf("srtp: authentication failed: %w", rtc.ErrCorrupt)
	// ErrReplay: the packet index was seen before or is older than the
	// replay window.
	ErrReplay = fmt.Errorf("srtp: replayed or too old: %w", rtc.ErrCorrupt)
	// ErrMalformed: the packet is too short or its header is invalid.
	ErrMalformed = fmt.Errorf("srtp: malformed packet: %w", rtc.ErrCorrupt)
	// ErrExhausted: the 48-bit SRTP or 31-bit SRTCP index would wrap; the
	// session must be rekeyed (a new DTLS handshake).
	ErrExhausted = fmt.Errorf("srtp: packet index exhausted: %w", rtc.ErrUnsupported)
	// ErrProfile: unknown protection profile or wrong key/salt length.
	ErrProfile = fmt.Errorf("srtp: bad profile or key length: %w", rtc.ErrUnsupported)
)

// KeyLen returns the master key and salt lengths of a profile (0, 0 for an
// unknown profile).
func KeyLen(profile uint16) (key, salt int) {
	switch profile {
	case AES128_CM_HMAC_SHA1_80, AES128_CM_HMAC_SHA1_32:
		return 16, 14
	case AEAD_AES_128_GCM:
		return 16, 12
	case AEAD_AES_256_GCM:
		return 32, 12
	}
	return 0, 0
}

// ProfileName returns the RFC name of a profile ("" if unknown).
func ProfileName(profile uint16) string {
	switch profile {
	case AES128_CM_HMAC_SHA1_80:
		return "SRTP_AES128_CM_HMAC_SHA1_80"
	case AES128_CM_HMAC_SHA1_32:
		return "SRTP_AES128_CM_HMAC_SHA1_32"
	case AEAD_AES_128_GCM:
		return "SRTP_AEAD_AES_128_GCM"
	case AEAD_AES_256_GCM:
		return "SRTP_AEAD_AES_256_GCM"
	}
	return ""
}

// Overhead returns the bytes ProtectRTP adds to an RTP packet and
// ProtectRTCP adds to an RTCP packet under profile.
func Overhead(profile uint16) (rtp, rtcp int) {
	switch profile {
	case AES128_CM_HMAC_SHA1_80:
		return 10, 4 + 10
	case AES128_CM_HMAC_SHA1_32:
		return 4, 4 + 10 // SRTCP keeps the 80-bit tag (RFC 5764 section 4.1.2)
	case AEAD_AES_128_GCM, AEAD_AES_256_GCM:
		return 16, 4 + 16
	}
	return 0, 0
}

// Limits bounds a session.
type Limits struct {
	RTPReplayWindow, RTCPReplayWindow int
	MaxSSRCs                          int
}

// LimitsFrom derives the SRTP limits from the shared caps.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{RTPReplayWindow: l.SRTPReplayWindow, RTCPReplayWindow: l.SRTCPReplayWindow, MaxSSRCs: l.MaxSSRCs}
}

func (l Limits) withDefaults() Limits {
	d := LimitsFrom(rtc.Limits{})
	if l.RTPReplayWindow <= 0 {
		l.RTPReplayWindow = d.RTPReplayWindow
	}
	if l.RTCPReplayWindow <= 0 {
		l.RTCPReplayWindow = d.RTCPReplayWindow
	}
	if l.MaxSSRCs <= 0 {
		l.MaxSSRCs = d.MaxSSRCs
	}
	// The windows are bitmaps; keep them sane whatever a test asks for.
	l.RTPReplayWindow = clampWindow(l.RTPReplayWindow)
	l.RTCPReplayWindow = clampWindow(l.RTCPReplayWindow)
	if l.MaxSSRCs > 1<<16 {
		l.MaxSSRCs = 1 << 16
	}
	return l
}

func clampWindow(w int) int {
	if w < 64 {
		return 64
	}
	if w > 1<<15 {
		return 1 << 15
	}
	return w
}

// Stats counts what a session did (read with Session.Stats).
type Stats struct {
	RTPProtected, RTPUnprotected   uint64
	RTCPProtected, RTCPUnprotected uint64
	AuthFailures, Replays          uint64
	Malformed                      uint64
	Evictions                      uint64 // SSRC contexts dropped by the LRU cap
}

// Session holds the SRTP contexts of one DTLS-SRTP association: the local
// (protect) and remote (unprotect) directions, each for RTP and RTCP, with
// per-SSRC rollover counters, SRTCP indexes and replay windows in tables
// bounded by Limits.MaxSSRCs (least recently used evicted).
//
// The protect side and the unprotect side each have their own lock, so a
// sender goroutine and the receive path may run concurrently; steady-state
// calls do not allocate when dst has room.
type Session struct {
	profile uint16
	aead    bool
	rtpTag  int // RTP auth tag length (AES-CM); 16 for AEAD
	lim     Limits

	txMu sync.Mutex
	tx   direction
	txS  table[txState]
	txC  table[txRTCPState]

	rxMu sync.Mutex
	rx   direction
	rxS  table[rxState]
	rxC  table[rxRTCPState]

	txStats, rxStats Stats // written under txMu and rxMu respectively
}

// direction holds the session keys of one direction.
type direction struct {
	rtp, rtcp keys
}

// keys are the session keys of RTP or RTCP in one direction plus scratch
// space, so the per-packet paths need no allocation.
type keys struct {
	// AES-CM + HMAC-SHA1.
	block cipher.Block
	salt  [14]byte
	mac   hash.Hash
	// AEAD.
	gcm   cipher.AEAD
	gsalt [12]byte

	ctr   [16]byte
	ks    [ksChunk]byte
	nonce [12]byte
	aad12 [12]byte
	aad   []byte // SRTCP AAD scratch for E=0 packets (grows to the largest one)
	tag   [20]byte
	roc   [4]byte
}

const ksChunk = 256

// NewSession creates a session from exported keying material: the local
// master key and salt protect what we send, the remote ones unprotect what
// we receive.
func NewSession(profile uint16, localKey, localSalt, remoteKey, remoteSalt []byte, l Limits) (*Session, error) {
	kl, sl := KeyLen(profile)
	if kl == 0 || len(localKey) != kl || len(remoteKey) != kl || len(localSalt) != sl || len(remoteSalt) != sl {
		return nil, ErrProfile
	}
	s := &Session{profile: profile, lim: l.withDefaults()}
	s.aead = profile == AEAD_AES_128_GCM || profile == AEAD_AES_256_GCM
	s.rtpTag, _ = Overhead(profile)
	if err := s.tx.derive(profile, localKey, localSalt); err != nil {
		return nil, err
	}
	if err := s.rx.derive(profile, remoteKey, remoteSalt); err != nil {
		return nil, err
	}
	s.txS.init(s.lim.MaxSSRCs)
	s.txS.noEvict = true // TX SSRC eviction resets ROC/s_l to 0 (GCM nonce / AES-CM keystream reuse)
	s.txC.init(s.lim.MaxSSRCs)
	s.txC.noEvict = true // SRTCP index resets to 0 on eviction (nonce/keystream reuse)
	s.rxS.init(s.lim.MaxSSRCs)
	s.rxC.init(s.lim.MaxSSRCs)
	return s, nil
}

// Profile returns the session's protection profile.
func (s *Session) Profile() uint16 { return s.profile }

// Stats returns a snapshot of the counters.
func (s *Session) Stats() Stats {
	s.txMu.Lock()
	tx := s.txStats
	s.txMu.Unlock()
	s.rxMu.Lock()
	rx := s.rxStats
	s.rxMu.Unlock()
	return Stats{
		RTPProtected: tx.RTPProtected, RTCPProtected: tx.RTCPProtected,
		RTPUnprotected: rx.RTPUnprotected, RTCPUnprotected: rx.RTCPUnprotected,
		AuthFailures: rx.AuthFailures, Replays: rx.Replays, Malformed: rx.Malformed,
		Evictions: tx.Evictions + rx.Evictions,
	}
}

// Session-key derivation labels (RFC 3711 section 4.3.1).
const (
	labelRTPEnc   = 0x00
	labelRTPAuth  = 0x01
	labelRTPSalt  = 0x02
	labelRTCPEnc  = 0x03
	labelRTCPAuth = 0x04
	labelRTCPSalt = 0x05
)

func (d *direction) derive(profile uint16, masterKey, masterSalt []byte) error {
	mb, err := aes.NewCipher(masterKey)
	if err != nil {
		return ErrProfile
	}
	kl, sl := KeyLen(profile)
	aead := profile == AEAD_AES_128_GCM || profile == AEAD_AES_256_GCM
	for i, k := range []*keys{&d.rtp, &d.rtcp} {
		base := byte(0)
		if i == 1 {
			base = labelRTCPEnc
		}
		ek := make([]byte, kl)
		kdf(mb, masterSalt, base+labelRTPEnc, ek)
		salt := make([]byte, sl)
		kdf(mb, masterSalt, base+labelRTPSalt, salt)
		b, err := aes.NewCipher(ek)
		if err != nil {
			return ErrProfile
		}
		if aead {
			g, err := cipher.NewGCM(b)
			if err != nil {
				return ErrProfile
			}
			k.gcm = g
			copy(k.gsalt[:], salt)
		} else {
			ak := make([]byte, 20)
			kdf(mb, masterSalt, base+labelRTPAuth, ak)
			k.block = b
			copy(k.salt[:], salt)
			k.mac = hmac.New(sha1.New, ak)
		}
	}
	return nil
}

// kdf is the AES-CM PRF of RFC 3711 section 4.3.3 with key_derivation_rate
// 0 (RFC 6188 for AES-256): x = (label << 48) XOR master_salt, padded with
// two zero octets, then the AES-CM keystream under the master key. A
// 12-octet (AEAD) master salt is padded on the right to 14 (RFC 7714
// section 11; what libsrtp does).
func kdf(master cipher.Block, masterSalt []byte, label byte, out []byte) {
	var iv, blk [16]byte
	copy(iv[:14], masterSalt)
	iv[7] ^= label
	for i, n := 0, 0; n < len(out); i++ {
		iv[14], iv[15] = byte(i>>8), byte(i)
		master.Encrypt(blk[:], iv[:])
		n += copy(out[n:], blk[:])
	}
}

// ctrXOR XORs the AES-CM keystream starting at counter block iv (the
// low 32 bits count blocks) into buf in place.
func (k *keys) ctrXOR(buf []byte) {
	ctr := &k.ctr
	for len(buf) > 0 {
		n := len(buf)
		if n > ksChunk {
			n = ksChunk
		}
		for off := 0; off < n; off += 16 {
			k.block.Encrypt(k.ks[off:off+16], ctr[:])
			// 32-bit big-endian increment of the block counter.
			for j := 15; j >= 12; j-- {
				ctr[j]++
				if ctr[j] != 0 {
					break
				}
			}
		}
		subtle.XORBytes(buf[:n], buf[:n], k.ks[:n])
		buf = buf[n:]
	}
}

// setCTR builds the AES-CM IV (RFC 3711 section 4.1.1):
// (salt << 16) XOR (ssrc << 64) XOR (index << 16).
func (k *keys) setCTR(ssrc uint32, index uint64) {
	c := &k.ctr
	copy(c[:14], k.salt[:])
	c[14], c[15] = 0, 0
	c[4] ^= byte(ssrc >> 24)
	c[5] ^= byte(ssrc >> 16)
	c[6] ^= byte(ssrc >> 8)
	c[7] ^= byte(ssrc)
	c[8] ^= byte(index >> 40)
	c[9] ^= byte(index >> 32)
	c[10] ^= byte(index >> 24)
	c[11] ^= byte(index >> 16)
	c[12] ^= byte(index >> 8)
	c[13] ^= byte(index)
}

// setRTPNonce builds the AEAD SRTP IV (RFC 7714 section 8.1):
// (00 00 || SSRC || ROC || SEQ) XOR salt.
func (k *keys) setRTPNonce(ssrc, roc uint32, seq uint16) {
	n := &k.nonce
	*n = k.gsalt
	n[2] ^= byte(ssrc >> 24)
	n[3] ^= byte(ssrc >> 16)
	n[4] ^= byte(ssrc >> 8)
	n[5] ^= byte(ssrc)
	n[6] ^= byte(roc >> 24)
	n[7] ^= byte(roc >> 16)
	n[8] ^= byte(roc >> 8)
	n[9] ^= byte(roc)
	n[10] ^= byte(seq >> 8)
	n[11] ^= byte(seq)
}

// setRTCPNonce builds the AEAD SRTCP IV (RFC 7714 section 9.1):
// (00 00 || SSRC || 00 00 || 0 || index) XOR salt.
func (k *keys) setRTCPNonce(ssrc, index uint32) {
	n := &k.nonce
	*n = k.gsalt
	n[2] ^= byte(ssrc >> 24)
	n[3] ^= byte(ssrc >> 16)
	n[4] ^= byte(ssrc >> 8)
	n[5] ^= byte(ssrc)
	n[8] ^= byte(index >> 24 & 0x7f)
	n[9] ^= byte(index >> 16)
	n[10] ^= byte(index >> 8)
	n[11] ^= byte(index)
}

// authTag computes HMAC-SHA1(auth key, msg || extra) into k.tag.
func (k *keys) authTag(msg, extra []byte) []byte {
	k.mac.Reset()
	k.mac.Write(msg)
	if len(extra) > 0 {
		k.mac.Write(extra)
	}
	return k.mac.Sum(k.tag[:0])
}

// rtpHeaderLen validates an RTP header (RFC 3550 section 5.1, RFC 8285
// extension) within b and returns its length.
func rtpHeaderLen(b []byte) (int, bool) {
	if len(b) < 12 || b[0]>>6 != 2 {
		return 0, false
	}
	h := 12 + 4*int(b[0]&0x0f)
	if b[0]&0x10 != 0 {
		if len(b) < h+4 {
			return 0, false
		}
		h += 4 + 4*(int(b[h+2])<<8|int(b[h+3]))
	}
	if h > len(b) {
		return 0, false
	}
	return h, true
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func put32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
}

// grow returns dst[:0] extended to n bytes, reusing its storage when it
// has room. When dst aliases pkt at the same address the copy is a no-op.
func grow(dst []byte, n int) []byte {
	if cap(dst) >= n {
		return dst[:n]
	}
	return make([]byte, n)
}
