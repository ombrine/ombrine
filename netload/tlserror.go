package netload

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"
	"time"
)

// TLS failures, stale connections and ECH configuration checks.
//
// Callers (the engine's error pages and site information) decide what a
// failure was from its type, never from its text: a URL or a server
// message can contain any words.

// TLSError is a TLS handshake that failed for a reason of TLS itself:
// certificate verification, a protocol error or alert (a server answering
// in plain HTTP on an https port included), ECH rejected without a usable
// retry. Network failures during the handshake (reset, closed, timed
// out) are returned as they are. The message is the underlying error's.
type TLSError struct {
	Err error
}

func (e *TLSError) Error() string { return e.Err.Error() }
func (e *TLSError) Unwrap() error { return e.Err }

// IsTLSError reports whether err is a TLS or certificate failure (a
// *TLSError, or one of crypto/tls's and crypto/x509's error types where
// the transport did TLS itself: proxied connections).
func IsTLSError(err error) bool {
	if err == nil {
		return false
	}
	var te *TLSError
	var rh tls.RecordHeaderError
	var al tls.AlertError
	var cv *tls.CertificateVerificationError
	var ech *tls.ECHRejectionError
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var sr x509.SystemRootsError
	var rv *CertRevokedError
	var rle *RevocationListError
	var ms *MustStapleError
	var oe *net.OpError
	if errors.As(err, &oe) && (oe.Op == "remote error" || oe.Op == "local error") {
		return true // a TLS alert (crypto/tls's alert type is unexported)
	}
	return errors.As(err, &te) || errors.As(err, &rh) || errors.As(err, &al) || errors.As(err, &cv) ||
		errors.As(err, &ech) || errors.As(err, &ua) || errors.As(err, &he) || errors.As(err, &ci) || errors.As(err, &sr) ||
		errors.As(err, &rv) || errors.As(err, &rle) || errors.As(err, &ms)
}

// tlsHandshakeError classifies the error of a failed handshake: network
// failures and timeouts stay as they are, anything else is a *TLSError.
func tlsHandshakeError(err error) error {
	if err == nil {
		return nil
	}
	var te *TLSError
	if errors.As(err, &te) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, ErrNetworkChanged) {
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return err
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op != "remote error" && oe.Op != "local error" {
		return err // a read or write on the connection failed (crypto/tls reports alerts as "remote/local error")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &TLSError{Err: err}
}

// tlsHandshakeLimit bounds every TLS handshake netload runs itself (the
// dialer's, WebSocket's; a variable for tests).
var tlsHandshakeLimit = tlsHandshakeTimeout

// ErrNetworkChanged fails a connection that was being set up when the
// network state it was made for changed: added roots replaced, the
// resolver changed, network state or site data cleared (Chromium's
// ERR_NETWORK_CHANGED). Nothing set up before such a change is used
// after it.
var ErrNetworkChanged = errors.New("netload: network state changed while connecting")

// genSessionCache is a TLS session cache that stops storing and handing
// out sessions once the dialer's connections are stale: a handshake
// verified under the old roots must not leave a session that a later
// connection resumes without verification against the new ones.
type genSessionCache struct {
	c     tls.ClientSessionCache
	stale func() bool
}

func (g genSessionCache) Get(key string) (*tls.ClientSessionState, bool) {
	if g.stale() {
		return nil, false
	}
	return g.c.Get(key)
}

func (g genSessionCache) Put(key string, cs *tls.ClientSessionState) {
	if g.stale() {
		return
	}
	g.c.Put(key, cs)
}

// ECH configuration lists from a resolver are checked against crypto/tls
// before use: a list it cannot use fails the handshake before anything is
// sent ("contains no valid configs", or a failed HPKE setup), and a
// resolver's list that crypto/tls cannot use is treated as no list (the
// connection goes without ECH: RFC 9849 6.1, and doh drops such lists
// already, doh.ValidECHConfigList). The check runs crypto/tls itself up to
// the point where it would send its ClientHello.

const echCheckCacheMax = 64

var echCheck struct {
	mu sync.Mutex
	m  map[string]bool
}

// echUsable reports whether crypto/tls accepts list as its ECH
// configuration (cached per list).
func echUsable(list []byte) bool {
	if len(list) == 0 || len(list) > maxECHConfig {
		return false
	}
	echCheck.mu.Lock()
	ok, hit := echCheck.m[string(list)]
	echCheck.mu.Unlock()
	if hit {
		return ok
	}
	c := tls.Client(echProbeConn{}, &tls.Config{
		ServerName:                     "ech-check.invalid",
		MinVersion:                     tls.VersionTLS13,
		EncryptedClientHelloConfigList: list,
	})
	ok = errors.Is(c.Handshake(), errECHProbeHello)
	echCheck.mu.Lock()
	if echCheck.m == nil || len(echCheck.m) >= echCheckCacheMax {
		echCheck.m = map[string]bool{}
	}
	echCheck.m[string(list)] = ok
	echCheck.mu.Unlock()
	return ok
}

var errECHProbeHello = errors.New("netload: ECH check: ClientHello reached")

// echProbeConn fails the first write: crypto/tls got as far as sending
// its ClientHello. Nothing goes over the network.
type echProbeConn struct{}

func (echProbeConn) Read([]byte) (int, error)         { return 0, errECHProbeHello }
func (echProbeConn) Write([]byte) (int, error)        { return 0, errECHProbeHello }
func (echProbeConn) Close() error                     { return nil }
func (echProbeConn) LocalAddr() net.Addr              { return echProbeAddr{} }
func (echProbeConn) RemoteAddr() net.Addr             { return echProbeAddr{} }
func (echProbeConn) SetDeadline(time.Time) error      { return nil }
func (echProbeConn) SetReadDeadline(time.Time) error  { return nil }
func (echProbeConn) SetWriteDeadline(time.Time) error { return nil }

type echProbeAddr struct{}

func (echProbeAddr) Network() string { return "probe" }
func (echProbeAddr) String() string  { return "probe" }
