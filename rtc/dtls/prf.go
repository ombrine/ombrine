package dtls

// The TLS 1.2 PRF (RFC 5246 section 5) and the secrets derived with it,
// written from the RFCs on top of the stdlib hashes and HMAC.

import (
	"crypto"
	"crypto/hmac"
	_ "crypto/sha256" // register SHA-256 for crypto.Hash.New
	_ "crypto/sha512" // register SHA-384 and SHA-512
)

// pHash fills out with P_hash(secret, seed) (RFC 5246 section 5).
func pHash(h crypto.Hash, out, secret, seed []byte) {
	mac := hmac.New(h.New, secret)
	mac.Write(seed)
	a := mac.Sum(nil) // A(1)
	for len(out) > 0 {
		mac.Reset()
		mac.Write(a)
		mac.Write(seed)
		b := mac.Sum(nil)
		n := copy(out, b)
		out = out[n:]
		mac.Reset()
		mac.Write(a)
		a = mac.Sum(a[:0])
	}
}

// prf12 returns n bytes of PRF(secret, label, seed).
func prf12(h crypto.Hash, secret []byte, label string, seed []byte, n int) []byte {
	ls := make([]byte, 0, len(label)+len(seed))
	ls = append(append(ls, label...), seed...)
	out := make([]byte, n)
	pHash(h, out, secret, ls)
	return out
}

const (
	labelMaster    = "master secret"
	labelExtMaster = "extended master secret"
	labelKeyExp    = "key expansion"
	labelClientFin = "client finished"
	labelServerFin = "server finished"
)

// masterSecret derives the 48-byte master secret: RFC 7627 when ems
// (seed = session hash), else RFC 5246 (seed = client_random+server_random).
func masterSecret(h crypto.Hash, pre []byte, ems bool, sessionHash []byte, cr, sr *[32]byte) []byte {
	if ems {
		return prf12(h, pre, labelExtMaster, sessionHash, 48)
	}
	seed := make([]byte, 0, 64)
	seed = append(append(seed, cr[:]...), sr[:]...)
	return prf12(h, pre, labelMaster, seed, 48)
}

// keyBlock derives the AEAD keys and implicit nonces (RFC 5246 section
// 6.3; AES-GCM suites have no MAC keys and a 4-byte implicit IV).
func keyBlock(h crypto.Hash, master []byte, cr, sr *[32]byte, keyLen int) (cKey, sKey, cIV, sIV []byte) {
	seed := make([]byte, 0, 64)
	seed = append(append(seed, sr[:]...), cr[:]...)
	kb := prf12(h, master, labelKeyExp, seed, 2*keyLen+8)
	return kb[:keyLen], kb[keyLen : 2*keyLen], kb[2*keyLen : 2*keyLen+4], kb[2*keyLen+4:]
}

// finishedVerify is verify_data of a Finished message (12 bytes).
func finishedVerify(h crypto.Hash, master []byte, label string, transcriptHash []byte) []byte {
	return prf12(h, master, label, transcriptHash, 12)
}

// exporter is the RFC 5705 keying-material exporter without context.
func exporter(h crypto.Hash, master []byte, label string, cr, sr *[32]byte, n int) []byte {
	seed := make([]byte, 0, 64)
	seed = append(append(seed, cr[:]...), sr[:]...)
	return prf12(h, master, label, seed, n)
}
