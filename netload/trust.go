package netload

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
)

// Extra trust anchors: certificate authorities the user added (the
// -extra-ca flag for the whole process, about:settings "Trusted
// certificates" per profile) for home labs, intranets and test servers.
// They are added to the system roots, never replacing them (on macOS and
// Windows the platform verifier runs first and the added roots are the
// fallback: crypto/x509's system pool semantics). A connection whose
// every verified chain ends in an added root is remembered per host so
// the site information popup can say "Verified by a certificate you
// added". Nothing else changes: HSTS, mixed content and certificate
// errors behave as for any verified chain, and pages, agents (MCP) or
// servers can never add a root; only the flag and the settings page do.

// Limits on added roots.
const (
	MaxExtraRoots    = 32
	MaxExtraRootsPEM = 1 << 20
	maxUserCAHosts   = 1024
)

// ParsePEMCertificates parses the CERTIFICATE blocks of a PEM bundle (at
// most MaxExtraRoots, MaxExtraRootsPEM bytes). Other block types are
// skipped; a bundle without any certificate is an error.
func ParsePEMCertificates(data []byte) ([]*x509.Certificate, error) {
	if len(data) > MaxExtraRootsPEM {
		return nil, errors.New("netload: certificate file too large")
	}
	var out []*x509.Certificate
	for len(data) > 0 {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, err
		}
		if len(out) == MaxExtraRoots {
			return nil, errors.New("netload: too many certificates")
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("netload: no PEM certificate found")
	}
	return out, nil
}

// CertFingerprint is the SHA-256 fingerprint of a certificate as
// colon-separated upper-case hex, as browsers show it.
func CertFingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	const hex = "0123456789ABCDEF"
	var sb strings.Builder
	for i, b := range sum {
		if i > 0 {
			sb.WriteByte(':')
		}
		sb.WriteByte(hex[b>>4])
		sb.WriteByte(hex[b&15])
	}
	return sb.String()
}

var processRoots atomic.Pointer[[]*x509.Certificate]
var processRootsGen atomic.Uint64

// SetProcessExtraRoots adds certs to the trusted roots of every loader of
// the process (the -extra-ca flag). Call it before the first request;
// loaders already connected keep their pools until their network state
// is cleared.
func SetProcessExtraRoots(certs []*x509.Certificate) {
	cs := append([]*x509.Certificate(nil), certs...)
	processRoots.Store(&cs)
	processRootsGen.Add(1)
}

// ProcessExtraRoots returns the roots set by SetProcessExtraRoots.
func ProcessExtraRoots() []*x509.Certificate {
	if p := processRoots.Load(); p != nil {
		return append([]*x509.Certificate(nil), (*p)...)
	}
	return nil
}

// trustAnchors is the root pool of a network state: system roots plus
// the process's and the state's added roots.
type trustAnchors struct {
	pool  *x509.CertPool
	added map[[32]byte]bool // SHA-256 of the added roots
}

// trustState is the added-roots part of a NetworkState.
type trustState struct {
	mu      sync.Mutex
	certs   []*x509.Certificate // SetExtraRoots
	cur     *trustAnchors       // built for (gen, process gen)
	curGen  uint64
	curPGen uint64
	gen     uint64
	hosts   map[string]bool // host -> verified by an added root
}

// SetExtraRoots replaces the state's own added roots (a profile's
// "Trusted certificates") and closes idle connections, so the next
// connections are verified with the new set; connections (preconnects
// included) still being set up with the old set are never used.
func (s *NetworkState) SetExtraRoots(certs []*x509.Certificate) {
	if s == nil {
		return
	}
	s.trust.mu.Lock()
	s.trust.certs = append([]*x509.Certificate(nil), certs...)
	s.trust.gen++
	s.trust.hosts = nil
	s.trust.mu.Unlock()
	// before the session cache is emptied: a handshake verified with the
	// old set that finishes now neither stores its session nor is used
	// (pools.go generation stamps)
	s.connGen.Add(1)
	s.TLS.Clear() // a resumed session would skip verification against the new set
	s.CloseConnections()
}

// ExtraRoots returns the state's own added roots.
func (s *NetworkState) ExtraRoots() []*x509.Certificate {
	if s == nil {
		return nil
	}
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	return append([]*x509.Certificate(nil), s.trust.certs...)
}

// anchors returns the root pool to verify with, nil when no root was
// added (the system roots: RootCAs stays nil) except under the Android
// shell, where the system roots are androidRootPool.
func (s *NetworkState) anchors() *trustAnchors {
	pgen := processRootsGen.Load()
	var proc []*x509.Certificate
	if p := processRoots.Load(); p != nil {
		proc = *p
	}
	if s == nil {
		if len(proc) == 0 {
			return androidAnchors() // nil off Android
		}
		return buildAnchors(proc, nil)
	}
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	if len(proc) == 0 && len(s.trust.certs) == 0 {
		return androidAnchors()
	}
	if s.trust.cur == nil || s.trust.curGen != s.trust.gen || s.trust.curPGen != pgen {
		s.trust.cur = buildAnchors(proc, s.trust.certs)
		s.trust.curGen, s.trust.curPGen = s.trust.gen, pgen
	}
	return s.trust.cur
}

func buildAnchors(a, b []*x509.Certificate) *trustAnchors {
	var pool *x509.CertPool
	var err error
	if ap := androidRootPool(); ap != nil {
		pool = ap.Clone() // Android's own store (androidtrust.go)
	} else {
		pool, err = x509.SystemCertPool()
	}
	if err != nil || pool == nil {
		pool = x509.NewCertPool() // no system roots readable: the added ones still apply
	}
	ta := &trustAnchors{pool: pool, added: map[[32]byte]bool{}}
	for _, c := range append(append([]*x509.Certificate(nil), a...), b...) {
		pool.AddCert(c)
		ta.added[sha256Of(c)] = true
	}
	return ta
}

// useAnchors makes cfg verify against ta (the system and added roots)
// and note which hosts an added root verified (VerifiedByAddedRoot),
// whoever does the handshake: the guard dialer, http.Transport itself
// through a proxy (CONNECT), or the WebSocket client. VerifyConnection
// also runs on resumed sessions.
func (s *NetworkState) useAnchors(cfg *tls.Config, ta *trustAnchors) {
	cfg.RootCAs = ta.pool
	prev := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if prev != nil {
			if err := prev(cs); err != nil {
				return err
			}
		}
		if cs.ServerName != "" { // IP literals: guardDialer.noteIPVerified (localnet.go)
			s.noteVerified(cs.ServerName, ta, cs)
		}
		return nil
	}
}

// noteVerified records whether host's connection cs was verified only
// through added roots.
func (s *NetworkState) noteVerified(host string, ta *trustAnchors, cs tls.ConnectionState) {
	if s == nil || ta == nil || len(cs.VerifiedChains) == 0 {
		return
	}
	user := true
	for _, ch := range cs.VerifiedChains {
		if len(ch) == 0 || !ta.added[sha256Of(ch[len(ch)-1])] {
			user = false
			break
		}
	}
	host = normHost(host)
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	if !user {
		delete(s.trust.hosts, host)
		return
	}
	if s.trust.hosts == nil {
		s.trust.hosts = map[string]bool{}
	}
	if !s.trust.hosts[host] && len(s.trust.hosts) >= maxUserCAHosts {
		for h := range s.trust.hosts { // drop one, not every open tab's note
			delete(s.trust.hosts, h)
			break
		}
	}
	s.trust.hosts[host] = true
}

// VerifiedByAddedRoot reports whether the last verified TLS connection to
// host used a certificate authority the user added (site information).
func (s *NetworkState) VerifiedByAddedRoot(host string) bool {
	if s == nil {
		return false
	}
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	return s.trust.hosts[normHost(host)]
}

func sha256Of(c *x509.Certificate) [32]byte { return sha256.Sum256(c.Raw) }
