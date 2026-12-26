package netload

import (
	"crypto/tls"
	"slices"
)

// Ombrine's TLS ClientHello profile. Every connection the browser makes
// for the web (HTTP/1.1, HTTP/2, WebSocket, local network, the HTTPS
// proxy hop, DNS over HTTPS/TLS, TURN over TLS) starts from NewTLSConfig,
// so every dial site shares one security policy and one wire profile,
// and a private window sends the same extensions as a normal one.
//
// Policy: an explicit Ombrine profile — neither Chrome's, nor Firefox's,
// nor Go's crypto/tls default — with security equal to or stronger than
// Go's defaults and no process-wide GODEBUG overrides:
//
//   - Version: TLS 1.2 minimum; TLS 1.3 preferred when the server
//     supports it.
//   - Cipher suites (9 total: 6 TLS 1.2 + 3 TLS 1.3): all forward-secret
//     (ECDHE in TLS 1.2) and AEAD only (AES-GCM and ChaCha20-Poly1305).
//     TLS 1.3 suites are appended as Go sends them. All static-RSA, 3DES,
//     RC4 and MAC-then-Encrypt ECDHE-CBC-SHA suites are excluded (matches
//     RFC 9325 / Mozilla Intermediate, eliminates CBC padding-oracle
//     exposure, and distinguishes Ombrine's JA4 from Go's 13-suite
//     default, Chrome's 15-suite list and Firefox's 17-suite list).
//     crypto/tls orders the TLS 1.2 suites by its hardware preference
//     table (AES-GCM first with hardware AES, ChaCha20 first without).
//   - Supported groups (5 total): the X25519MLKEM768 post-quantum hybrid
//     plus the four classical elliptic curves used on the web (X25519,
//     P-256, P-384 and P-521). Go 1.27's NIST-curve hybrids
//     (SecP256r1MLKEM768, SecP384r1MLKEM1024) are omitted because
//     mainstream browsers do not advertise them and they act as a Go
//     runtime fingerprint while X25519MLKEM768 already covers PQ web
//     servers. crypto/tls emits the set in its own preference order
//     without a process-wide GODEBUG override.
//   - Key shares: setting CurvePreferences explicitly causes Go 1.27's
//     crypto/tls to send (X25519MLKEM768, X25519) rather than Go's
//     default (X25519MLKEM768, CurveP384) pair, giving a 1-RTT handshake
//     on both PQ and classical X25519 servers.
//   - session_ticket and psk_key_exchange_modes are always offered:
//     where resumption is off (private windows, opaque partitions, the
//     unpartitioned helpers) noopSessionCache stands in, so no session is
//     stored or resumed while the ClientHello extensions stay identical.
//   - Revocation: VerifyConnection enforces stapled OCSP / Must-Staple
//     (ocsp.go) and the built-in revocation list (revocation.go).

// ombrineCipherSuites is Ombrine's TLS 1.2 cipher suite set: forward-secret
// ECDHE with AEAD only (AES-GCM and ChaCha20-Poly1305). crypto/tls orders
// these by its hardware preference table and appends the TLS 1.3 suites.
var ombrineCipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

// ombrineCurvePreferences is Ombrine's supported_groups set: X25519MLKEM768
// hybrid post-quantum key exchange plus X25519, P-256, P-384 and P-521.
// Passing an explicit slice also selects Go 1.27's (X25519MLKEM768, X25519)
// key_share pair instead of Go's default (X25519MLKEM768, CurveP384).
var ombrineCurvePreferences = []tls.CurveID{
	tls.X25519MLKEM768,
	tls.X25519,
	tls.CurveP256,
	tls.CurveP384,
	tls.CurveP521,
}

// noopSessionCache is a ClientSessionCache that stores nothing: with it
// crypto/tls offers session tickets and PSK modes but never resumes.
type noopSessionCache struct{}

func (noopSessionCache) Get(string) (*tls.ClientSessionState, bool) { return nil, false }
func (noopSessionCache) Put(string, *tls.ClientSessionState)        {}

// NewTLSConfig returns a new TLS client configuration with Ombrine's
// explicit ClientHello profile (see above), TLS 1.2 minimum, no session
// resumption, and the revocation checks (VerifyConnection: stapled OCSP
// and Must-Staple in ocsp.go, and the built-in revocation list in
// revocation.go; callers that add their own VerifyConnection must chain
// it, as useAnchors does). Callers set ServerName, RootCAs and NextProtos
// as needed, and may replace ClientSessionCache with a real cache to
// resume sessions; they must not set it to nil, which drops two
// extensions from the ClientHello.
func NewTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		CipherSuites:       slices.Clone(ombrineCipherSuites),
		CurvePreferences:   slices.Clone(ombrineCurvePreferences),
		ClientSessionCache: noopSessionCache{},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if err := VerifyStapledOCSP(cs); err != nil {
				return err
			}
			return VerifyRevocationList(cs)
		},
	}
}
