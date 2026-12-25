package netload

import (
	"crypto/tls"
	"slices"
)

// The browser's TLS ClientHello. Every connection the browser makes for
// the web (page loads, WebSocket, local network, the HTTPS proxy hop,
// DNS over HTTPS/TLS, TURN over TLS) starts from NewTLSConfig, so they
// all look the same on the wire, and a private window looks like a
// normal one. Within what stock crypto/tls allows, it follows Chromium:
//
//   - TLS 1.2 cipher suites: Chromium's forward-secret ones (ECDHE with
//     AES-GCM, ChaCha20-Poly1305, then AES-CBC with RSA certificates),
//     without Go's default ECDHE-ECDSA CBC suites, which Chromium does
//     not offer. Chromium also offers four static-RSA suites (0x009c,
//     0x009d, 0x002f, 0x0035); we leave them out, so that a server that
//     prefers RSA key exchange cannot pick a suite without forward
//     secrecy. That costs the exact JA4 cipher hash, and servers with
//     only RSA key exchange stay unreachable (as with Go's defaults).
//     crypto/tls orders the suites itself and appends the TLS 1.3 ones.
//   - Groups: Chromium's X25519MLKEM768, X25519, P-256 and P-384 (an
//     explicit list also drops Go's extra defaults, SecP256r1MLKEM768,
//     SecP384r1MLKEM1024 and P-521), with Chromium's key shares:
//     X25519MLKEM768 plus X25519 (Go's default pairs the hybrid with
//     P-384). crypto/tls orders the groups itself (P-384 before X25519);
//     the GODEBUG that restores Chromium's order also changes the key
//     shares and curve preference of every other TLS user in the
//     process, so it is not set.
//   - session_ticket and psk_key_exchange_modes are always offered:
//     where resumption is off (private windows, opaque partitions, the
//     unpartitioned helpers) a cache that never stores anything stands
//     in, so no session is kept or resumed but the extensions stay.
//
// What stock crypto/tls cannot match (GREASE, extension order
// permutation, the signature algorithm list, certificate compression,
// ALPS, ECH GREASE) stays as Go sends it.

// browserCipherSuites is the TLS 1.2 cipher suite list (crypto/tls
// ignores the order).
var browserCipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
}

// browserCurvePreferences is the supported_groups set (crypto/tls
// ignores the order).
var browserCurvePreferences = []tls.CurveID{
	tls.X25519MLKEM768,
	tls.X25519,
	tls.CurveP256,
	tls.CurveP384,
}

// noopSessionCache is a ClientSessionCache that stores nothing: with it
// crypto/tls offers session tickets and PSK modes but never resumes.
type noopSessionCache struct{}

func (noopSessionCache) Get(string) (*tls.ClientSessionState, bool) { return nil, false }
func (noopSessionCache) Put(string, *tls.ClientSessionState)        {}

// NewTLSConfig returns a new TLS client configuration with the browser's
// ClientHello (see above), TLS 1.2 minimum, no session resumption, and
// the revocation checks (VerifyConnection: stapled OCSP and Must-Staple
// in ocsp.go, and the built-in revocation list in revocation.go; callers
// that add their own VerifyConnection must chain it, as useAnchors does).
// Callers set ServerName, RootCAs and NextProtos as needed, and may
// replace ClientSessionCache with a real cache to resume sessions; they
// must not set it to nil, which drops two extensions from the
// ClientHello.
func NewTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		CipherSuites:       slices.Clone(browserCipherSuites),
		CurvePreferences:   slices.Clone(browserCurvePreferences),
		ClientSessionCache: noopSessionCache{},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if err := VerifyStapledOCSP(cs); err != nil {
				return err
			}
			return VerifyRevocationList(cs)
		},
	}
}
