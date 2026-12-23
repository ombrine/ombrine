package dtls

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"browser/rtc"
)

// Cipher suites (RFC 5289). Only ECDHE with AES-GCM: no CBC, no static RSA.
const (
	suiteECDHE_ECDSA_AES128_GCM_SHA256 uint16 = 0xc02b
	suiteECDHE_ECDSA_AES256_GCM_SHA384 uint16 = 0xc02c
	suiteECDHE_RSA_AES128_GCM_SHA256   uint16 = 0xc02f
	suiteECDHE_RSA_AES256_GCM_SHA384   uint16 = 0xc030
	scsvEmptyRenegotiation             uint16 = 0x00ff
)

type suite struct {
	id     uint16
	ecdsa  bool // server authenticates with ECDSA (else RSA)
	keyLen int
	hash   crypto.Hash // PRF and transcript hash
}

var suites = []suite{
	{suiteECDHE_ECDSA_AES128_GCM_SHA256, true, 16, crypto.SHA256},
	{suiteECDHE_ECDSA_AES256_GCM_SHA384, true, 32, crypto.SHA384},
	{suiteECDHE_RSA_AES128_GCM_SHA256, false, 16, crypto.SHA256},
	{suiteECDHE_RSA_AES256_GCM_SHA384, false, 32, crypto.SHA384},
}

func suiteByID(id uint16) *suite {
	for i := range suites {
		if suites[i].id == id {
			return &suites[i]
		}
	}
	return nil
}

// SuiteName returns the IANA name of a cipher suite id.
func SuiteName(id uint16) string {
	switch id {
	case suiteECDHE_ECDSA_AES128_GCM_SHA256:
		return "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"
	case suiteECDHE_ECDSA_AES256_GCM_SHA384:
		return "TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384"
	case suiteECDHE_RSA_AES128_GCM_SHA256:
		return "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"
	case suiteECDHE_RSA_AES256_GCM_SHA384:
		return "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384"
	}
	return fmt.Sprintf("0x%04x", id)
}

// Named groups (RFC 8422, RFC 7748).
const (
	groupP256   uint16 = 23
	groupP384   uint16 = 24
	groupX25519 uint16 = 29
)

var groupPref = []uint16{groupX25519, groupP256, groupP384}

func curveFor(g uint16) ecdh.Curve {
	switch g {
	case groupX25519:
		return ecdh.X25519()
	case groupP256:
		return ecdh.P256()
	case groupP384:
		return ecdh.P384()
	}
	return nil
}

// GroupName returns the IANA name of a named group.
func GroupName(g uint16) string {
	switch g {
	case groupX25519:
		return "x25519"
	case groupP256:
		return "secp256r1"
	case groupP384:
		return "secp384r1"
	}
	return fmt.Sprintf("0x%04x", g)
}

// Signature schemes (RFC 8446 section 4.2.3 code points, used by TLS 1.2
// as SignatureAndHashAlgorithm). SHA-1 and MD5 schemes are never offered
// or accepted.
const (
	sigECDSAP256SHA256 uint16 = 0x0403
	sigECDSAP384SHA384 uint16 = 0x0503
	sigECDSAP521SHA512 uint16 = 0x0603
	sigRSAPKCS1SHA256  uint16 = 0x0401
	sigRSAPKCS1SHA384  uint16 = 0x0501
	sigRSAPKCS1SHA512  uint16 = 0x0601
	sigRSAPSSSHA256    uint16 = 0x0804
	sigRSAPSSSHA384    uint16 = 0x0805
	sigRSAPSSSHA512    uint16 = 0x0806
	sigEd25519         uint16 = 0x0807
)

// sigSchemes is what we offer and accept, in preference order.
var sigSchemes = []uint16{
	sigECDSAP256SHA256, sigRSAPSSSHA256, sigRSAPKCS1SHA256,
	sigECDSAP384SHA384, sigRSAPSSSHA384, sigRSAPKCS1SHA384,
	sigECDSAP521SHA512, sigRSAPSSSHA512, sigRSAPKCS1SHA512,
	sigEd25519,
}

type sigKind int

const (
	kindECDSA sigKind = iota + 1
	kindRSAPKCS1
	kindRSAPSS
	kindEd25519
)

func sigInfo(s uint16) (sigKind, crypto.Hash) {
	switch s {
	case sigECDSAP256SHA256:
		return kindECDSA, crypto.SHA256
	case sigECDSAP384SHA384:
		return kindECDSA, crypto.SHA384
	case sigECDSAP521SHA512:
		return kindECDSA, crypto.SHA512
	case sigRSAPKCS1SHA256:
		return kindRSAPKCS1, crypto.SHA256
	case sigRSAPKCS1SHA384:
		return kindRSAPKCS1, crypto.SHA384
	case sigRSAPKCS1SHA512:
		return kindRSAPKCS1, crypto.SHA512
	case sigRSAPSSSHA256:
		return kindRSAPSS, crypto.SHA256
	case sigRSAPSSSHA384:
		return kindRSAPSS, crypto.SHA384
	case sigRSAPSSSHA512:
		return kindRSAPSS, crypto.SHA512
	case sigEd25519:
		return kindEd25519, 0
	}
	return 0, 0
}

func keyKind(pub crypto.PublicKey) sigKind {
	switch pub.(type) {
	case *ecdsa.PublicKey:
		return kindECDSA
	case *rsa.PublicKey:
		return kindRSAPKCS1 // either RSA scheme
	case ed25519.PublicKey:
		return kindEd25519
	}
	return 0
}

func schemeMatchesKey(s uint16, pub crypto.PublicKey) bool {
	k, _ := sigInfo(s)
	kk := keyKind(pub)
	if k == kindRSAPSS {
		k = kindRSAPKCS1
	}
	return k != 0 && k == kk
}

// pickScheme chooses our signature scheme for key among those the peer
// accepts (peer == nil: the peer sent no list; use our first match).
func pickScheme(key crypto.Signer, peer []uint16) (uint16, bool) {
	pub := key.Public()
	// For ECDSA prefer the hash that matches the curve.
	if ec, ok := pub.(*ecdsa.PublicKey); ok {
		want := sigECDSAP256SHA256
		switch ec.Curve {
		case elliptic.P384():
			want = sigECDSAP384SHA384
		case elliptic.P521():
			want = sigECDSAP521SHA512
		}
		if peer == nil || contains(peer, want) {
			return want, true
		}
	}
	for _, s := range sigSchemes {
		if !schemeMatchesKey(s, pub) {
			continue
		}
		if peer == nil || contains(peer, s) {
			return s, true
		}
	}
	return 0, false
}

func contains(l []uint16, v uint16) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// sign signs msg (the raw signed content) with scheme.
func sign(rnd io.Reader, key crypto.Signer, scheme uint16, msg []byte) ([]byte, error) {
	kind, h := sigInfo(scheme)
	switch kind {
	case kindEd25519:
		return key.Sign(rnd, msg, crypto.Hash(0))
	case kindECDSA, kindRSAPKCS1:
		return key.Sign(rnd, digest(h, msg), h)
	case kindRSAPSS:
		return key.Sign(rnd, digest(h, msg), &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: h})
	}
	return nil, errors.New("dtls: unsupported signature scheme")
}

// verify checks sig over msg with pub under scheme (which must be one we
// accept and match the key type).
func verify(pub crypto.PublicKey, scheme uint16, msg, sig []byte) bool {
	if !contains(sigSchemes, scheme) || !schemeMatchesKey(scheme, pub) {
		return false
	}
	kind, h := sigInfo(scheme)
	switch kind {
	case kindECDSA:
		return ecdsa.VerifyASN1(pub.(*ecdsa.PublicKey), digest(h, msg), sig)
	case kindRSAPKCS1:
		return rsa.VerifyPKCS1v15(pub.(*rsa.PublicKey), h, digest(h, msg), sig) == nil
	case kindRSAPSS:
		return rsa.VerifyPSS(pub.(*rsa.PublicKey), h, digest(h, msg), sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
	case kindEd25519:
		return ed25519.Verify(pub.(ed25519.PublicKey), msg, sig)
	}
	return false
}

func digest(h crypto.Hash, msg []byte) []byte {
	d := h.New()
	d.Write(msg)
	return d.Sum(nil)
}

// parsePeerCertificate parses the leaf certificate and checks its key
// against the limits (no chain validation: identity is the fingerprint).
func parsePeerCertificate(der []byte, l Limits) (crypto.PublicKey, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("dtls: peer certificate: %w", rtc.ErrCorrupt)
	}
	switch pub := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		switch pub.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return pub, nil
		}
	case *rsa.PublicKey:
		if bits := pub.N.BitLen(); bits < l.MinRSABits || bits > l.MaxRSABits {
			return nil, fmt.Errorf("dtls: peer RSA key of %d bits: %w", bits, rtc.ErrUnsupported)
		}
		return pub, nil
	case ed25519.PublicKey:
		return pub, nil
	}
	return nil, fmt.Errorf("dtls: peer certificate key type: %w", rtc.ErrUnsupported)
}

// ErrFingerprintMismatch is returned by VerifyFingerprint when the
// certificate does not match.
var ErrFingerprintMismatch = errors.New("dtls: certificate fingerprint mismatch")

// VerifyFingerprint checks a DER certificate against an RFC 8122
// fingerprint ("sha-256" and "AB:CD:..." as in a=fingerprint). Only
// sha-256, sha-384 and sha-512 are accepted; the comparison is constant
// time. Use it from Config.VerifyPeer.
func VerifyFingerprint(der []byte, hashName, fingerprint string) error {
	var h hash.Hash
	switch strings.ToLower(hashName) {
	case "sha-256":
		h = sha256.New()
	case "sha-384":
		h = sha512.New384()
	case "sha-512":
		h = sha512.New()
	default:
		return fmt.Errorf("dtls: fingerprint hash %q: %w", hashName, rtc.ErrUnsupported)
	}
	want, ok := parseFingerprint(fingerprint, h.Size())
	if !ok {
		return fmt.Errorf("dtls: malformed fingerprint: %w", rtc.ErrCorrupt)
	}
	h.Write(der)
	if subtle.ConstantTimeCompare(h.Sum(nil), want) != 1 {
		return ErrFingerprintMismatch
	}
	return nil
}

// parseFingerprint decodes "AB:CD:..." (case-insensitive) of exactly n bytes.
func parseFingerprint(s string, n int) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 3*n-1 {
		return nil, false
	}
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		if i > 0 && s[3*i-1] != ':' {
			return nil, false
		}
		if _, err := hex.Decode(out[i:i+1], []byte(s[3*i:3*i+2])); err != nil {
			return nil, false
		}
	}
	return out, true
}
