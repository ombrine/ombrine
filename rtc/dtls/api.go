package dtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"strings"
	"time"

	"browser/rtc"
)

// ErrVerifyLater is returned by Config.VerifyPeer when the remote
// description (and so the fingerprint) is not known yet: the connection
// parks in AwaitingFingerprint until ConfirmPeer.
var ErrVerifyLater = errors.New("dtls: peer verification deferred")

// KeyAlg selects the certificate key.
type KeyAlg int

// Key algorithms.
const (
	ECDSAP256 KeyAlg = iota // default
	RSA2048
	RSA1024
)

// Certificate is a self-signed certificate with its key.
type Certificate struct {
	DER      []byte
	Key      crypto.Signer
	NotAfter time.Time
}

// GenerateCertificate creates a self-signed certificate with a random
// serial and common name, valid for validity (30 days by default when 0).
func GenerateCertificate(alg KeyAlg, validity time.Duration, rnd io.Reader) (*Certificate, error) {
	if validity <= 0 {
		validity = 30 * 24 * time.Hour
	}
	var key crypto.Signer
	var err error
	switch alg {
	case ECDSAP256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rnd)
	case RSA2048:
		key, err = rsa.GenerateKey(rnd, 2048)
	case RSA1024:
		key, err = rsa.GenerateKey(rnd, 1024)
	default:
		return nil, fmt.Errorf("dtls: key algorithm %d: %w", alg, rtc.ErrUnsupported)
	}
	if err != nil {
		return nil, err
	}
	serial, err := randInt(rnd, 64)
	if err != nil {
		return nil, err
	}
	cn, err := randInt(rnd, 64)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn.Text(16)},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(validity),
	}
	der, err := x509.CreateCertificate(rnd, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &Certificate{DER: der, Key: key, NotAfter: tmpl.NotAfter}, nil
}

func randInt(rnd io.Reader, bits int) (*big.Int, error) {
	b := make([]byte, bits/8)
	if _, err := io.ReadFull(rnd, b); err != nil {
		return nil, err
	}
	b[0] &= 0x7f
	return new(big.Int).SetBytes(b), nil
}

// Fingerprint returns the RFC 8122 fingerprint of a DER certificate:
// upper-case hex bytes separated by colons. hash is "sha-256", "sha-384"
// or "sha-512" (case-insensitive); anything else is refused.
func Fingerprint(der []byte, hashName string) (string, error) {
	var h hash.Hash
	switch strings.ToLower(hashName) {
	case "sha-256":
		h = sha256.New()
	case "sha-384":
		h = sha512.New384()
	case "sha-512":
		h = sha512.New()
	default:
		return "", fmt.Errorf("dtls: fingerprint hash %q: %w", hashName, rtc.ErrUnsupported)
	}
	h.Write(der)
	sum := h.Sum(nil)
	var sb strings.Builder
	for i, c := range sum {
		if i > 0 {
			sb.WriteByte(':')
		}
		sb.WriteString(strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return sb.String(), nil
}

// Role is the DTLS role, from a=setup.
type Role int

// Roles.
const (
	Client Role = iota
	Server
)

// State of a connection.
type State int

// States.
const (
	StateNew State = iota
	StateHandshaking
	StateAwaitingFingerprint
	StateConnected
	StateClosed
	StateFailed
)

// Limits bounds a connection (derived from rtc.Limits).
type Limits struct {
	MaxHandshakeMessage, MaxReassembly, MaxCertificateChain int
	MinRSABits, MaxRSABits                                  int
	RetransmitMin, RetransmitMax, HandshakeTimeout          time.Duration
	ReplayWindow, MaxEarlyData                              int
	AwaitingFingerprintTimeout                              time.Duration
}

// LimitsFrom derives the DTLS limits from the shared caps.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{
		MaxHandshakeMessage: l.MaxDTLSHandshakeMessage, MaxReassembly: l.MaxDTLSReassembly,
		MaxCertificateChain: l.MaxDTLSCertificateChain, MinRSABits: l.MinRSABits, MaxRSABits: l.MaxRSABits,
		RetransmitMin: l.DTLSRetransmitMin, RetransmitMax: l.DTLSRetransmitMax, HandshakeTimeout: l.DTLSHandshakeTimeout,
		ReplayWindow: l.DTLSReplayWindow, MaxEarlyData: l.MaxEarlyDataBytes,
		AwaitingFingerprintTimeout: l.AwaitingFingerprintTimeout,
	}
}

// Config configures a connection.
type Config struct {
	Role         Role
	Certificate  *Certificate // required: our certificate and key
	SRTPProfiles []uint16     // use_srtp offer (client) or preference (server) order; empty: no use_srtp
	// VerifyPeer compares the peer certificate with the remote
	// description's fingerprint (VerifyFingerprint does that); it may
	// return ErrVerifyLater to park the connection in AwaitingFingerprint
	// until ConfirmPeer. It runs after the peer proved possession of the
	// key. nil behaves as ErrVerifyLater: nothing is trusted by default.
	VerifyPeer func(der []byte) error
	MTU        int       // largest datagram we send (default 1200, clamped to 256..16384)
	Clock      rtc.Clock // unused: the connection is sans-I/O and takes now as arguments
	Rand       io.Reader // default crypto/rand.Reader
	Limits     Limits    // zero fields take the LimitsFrom(rtc.Limits{}) defaults
}
