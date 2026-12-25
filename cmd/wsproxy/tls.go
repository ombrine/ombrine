package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	defaultCertReloadInterval = 5 * time.Second
	defaultMaxTLSHandshakes   = 64
	maxPEMBytes               = 4 << 20
	maxHeaderBytes            = 64 << 10
)

// tlsOptions holds the built-in HTTPS/WSS flag values.
type tlsOptions struct {
	CertFile          string
	KeyFile           string
	ClientCAFile      string
	AllowNoClientCert bool
}

func (o tlsOptions) enabled() bool {
	return o.CertFile != "" || o.KeyFile != ""
}

func (o tlsOptions) validate() error {
	if !o.enabled() {
		if o.ClientCAFile != "" {
			return errors.New("-client-ca requires -cert and -key")
		}
		if o.AllowNoClientCert {
			return errors.New("-allow-no-client-cert requires -cert and -key")
		}
		return nil
	}
	if o.CertFile == "" || o.KeyFile == "" {
		return errors.New("-cert and -key must both be set")
	}
	if o.ClientCAFile != "" && o.AllowNoClientCert {
		return errors.New("-client-ca and -allow-no-client-cert cannot both be set")
	}
	if o.ClientCAFile == "" && !o.AllowNoClientCert {
		return errors.New("refusing to serve WSS without -client-ca (pass -client-ca FILE, or -allow-no-client-cert only when the network already restricts who can connect, such as Tailscale)")
	}
	return nil
}

// tlsCipherSuites are the TLS 1.2 ECDHE-AEAD cipher suites allowed.
// TLS 1.3 is preferred automatically and uses its own AEAD suites.
var tlsCipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

func readFileBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds %d-byte limit", path, limit)
	}
	return b, nil
}

// certReloader loads a TLS certificate/key pair and reloads it when the files
// change on disk, checked at most once per interval during TLS handshakes.
type certReloader struct {
	certPath string
	keyPath  string
	interval time.Duration
	now      func() time.Time
	logf     func(format string, args ...any)

	mu        sync.Mutex
	cert      *tls.Certificate
	certInfo  os.FileInfo
	keyInfo   os.FileInfo
	lastCheck time.Time
	reloading bool
}

func newCertReloader(certPath, keyPath string, interval time.Duration, logf func(string, ...any)) (*certReloader, error) {
	if interval <= 0 {
		interval = defaultCertReloadInterval
	}
	r := &certReloader{
		certPath: certPath,
		keyPath:  keyPath,
		interval: interval,
		now:      time.Now,
		logf:     logf,
	}
	cert, ci, ki, err := r.loadPair()
	if err != nil {
		return nil, err
	}
	r.cert = cert
	r.certInfo = ci
	r.keyInfo = ki
	r.lastCheck = r.now()
	return r, nil
}

func (r *certReloader) loadPair() (*tls.Certificate, os.FileInfo, os.FileInfo, error) {
	ci, err := os.Stat(r.certPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("stat -cert: %w", err)
	}
	ki, err := os.Stat(r.keyPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("stat -key: %w", err)
	}
	certPEM, err := readFileBounded(r.certPath, maxPEMBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read -cert: %w", err)
	}
	keyPEM, err := readFileBounded(r.keyPath, maxPEMBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read -key: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load TLS key pair: %w", err)
	}
	return &pair, ci, ki, nil
}

func sameFileMeta(a, b os.FileInfo) bool {
	return a != nil && b != nil &&
		a.Size() == b.Size() &&
		a.ModTime().Equal(b.ModTime()) &&
		os.SameFile(a, b)
}

func (r *certReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	cur := r.cert
	now := r.now()
	if r.reloading || now.Sub(r.lastCheck) < r.interval {
		r.mu.Unlock()
		return cur, nil
	}
	r.reloading = true
	r.lastCheck = now
	prevCert, prevKey := r.certInfo, r.keyInfo
	r.mu.Unlock()

	newCert, newCI, newKI, changed, err := r.tryReload(prevCert, prevKey)

	r.mu.Lock()
	r.reloading = false
	if err != nil {
		r.mu.Unlock()
		if r.logf != nil {
			r.logf("wsproxy: TLS certificate reload failed (keeping previous certificate): %v", err)
		}
		return cur, nil
	}
	if changed {
		r.cert = newCert
		r.certInfo = newCI
		r.keyInfo = newKI
		cur = newCert
		r.mu.Unlock()
		if r.logf != nil {
			r.logf("wsproxy: reloaded TLS certificate from %s", r.certPath)
		}
		return cur, nil
	}
	r.mu.Unlock()
	return cur, nil
}

func (r *certReloader) tryReload(prevCert, prevKey os.FileInfo) (*tls.Certificate, os.FileInfo, os.FileInfo, bool, error) {
	ci, err := os.Stat(r.certPath)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("stat -cert: %w", err)
	}
	ki, err := os.Stat(r.keyPath)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("stat -key: %w", err)
	}
	if sameFileMeta(prevCert, ci) && sameFileMeta(prevKey, ki) {
		return nil, nil, nil, false, nil
	}
	cert, ci2, ki2, err := r.loadPair()
	if err != nil {
		return nil, nil, nil, false, err
	}
	return cert, ci2, ki2, true, nil
}

func buildTLSConfig(o tlsOptions, logf func(string, ...any)) (*tls.Config, *certReloader, error) {
	if err := o.validate(); err != nil {
		return nil, nil, err
	}
	if !o.enabled() {
		return nil, nil, nil
	}
	reloader, err := newCertReloader(o.CertFile, o.KeyFile, defaultCertReloadInterval, logf)
	if err != nil {
		return nil, nil, err
	}
	cfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   tlsCipherSuites,
		NextProtos:     []string{"http/1.1"}, // WebSocket upgrades need HTTP/1.1 Hijack
		GetCertificate: reloader.GetCertificate,
	}
	if o.ClientCAFile != "" {
		pemData, err := readFileBounded(o.ClientCAFile, maxPEMBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("read -client-ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, nil, fmt.Errorf("-client-ca %s contains no valid PEM certificates", o.ClientCAFile)
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	} else {
		cfg.ClientAuth = tls.NoClientCert
	}
	return cfg, reloader, nil
}

// limitListener bounds the number of concurrent open TCP connections so
// hostile clients cannot exhaust goroutines or memory.
type limitListener struct {
	net.Listener
	sem  chan struct{}
	done chan struct{}
	once sync.Once
}

func newLimitListener(ln net.Listener, maxConns int) net.Listener {
	if maxConns <= 0 {
		maxConns = maxConnsDefault()
	}
	return &limitListener{
		Listener: ln,
		sem:      make(chan struct{}, maxConns),
		done:     make(chan struct{}),
	}
}

func maxConnsDefault() int {
	return maxConns + max(maxConns, 16)
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

func (l *limitListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// handshakeLimitListener wraps accepted connections in TLS and bounds how many
// TLS handshakes may run concurrently, preventing handshake-stall floods from
// exhausting CPU or memory while active relay connections are open.
type handshakeLimitListener struct {
	net.Listener
	tlsCfg  *tls.Config
	sem     chan struct{}
	timeout time.Duration
}

func newHandshakeLimitListener(ln net.Listener, tlsCfg *tls.Config, maxHandshakes int, timeout time.Duration) net.Listener {
	if maxHandshakes <= 0 {
		maxHandshakes = defaultMaxTLSHandshakes
	}
	if timeout <= 0 {
		timeout = statusTimeout
	}
	return &handshakeLimitListener{
		Listener: ln,
		tlsCfg:   tlsCfg,
		sem:      make(chan struct{}, maxHandshakes),
		timeout:  timeout,
	}
}

func (l *handshakeLimitListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &handshakeLimitConn{
		Conn:    tls.Server(c, l.tlsCfg),
		sem:     l.sem,
		timeout: l.timeout,
	}, nil
}

type handshakeLimitConn struct {
	*tls.Conn
	sem     chan struct{}
	timeout time.Duration
}

func (c *handshakeLimitConn) Handshake() error {
	return c.HandshakeContext(context.Background())
}

func (c *handshakeLimitConn) HandshakeContext(ctx context.Context) error {
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
		return c.Conn.HandshakeContext(ctx)
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("wsproxy: TLS handshake concurrency limit exceeded")
	}
}

func newHTTPServer(addr string, h http.Handler, tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		TLSConfig:         tlsCfg,
		TLSNextProto:      make(map[string]func(*http.Server, *tls.Conn, http.Handler)), // keep HTTP/1.1 for WebSocket Hijack
		ReadHeaderTimeout: statusTimeout,
		IdleTimeout:       statusTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}
