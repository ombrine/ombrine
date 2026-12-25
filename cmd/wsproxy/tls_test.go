package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

type testPKI struct {
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPEM  []byte
	caFile string
}

func newTestPKI(t *testing.T, cn string) *testPKI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return &testPKI{caCert: cert, caKey: key, caPEM: caPEM, caFile: caFile}
}

func (p *testPKI) issueLeaf(t *testing.T, cn string, eku x509.ExtKeyUsage, ips []net.IP, dns []string) (certPEM, keyPEM []byte, serial *big.Int) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err = rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{eku},
		BasicConstraintsValid: true,
		IPAddresses:           ips,
		DNSNames:              dns,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})
	return certPEM, keyPEM, serial
}

func (p *testPKI) certPool(t *testing.T) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(p.caPEM) {
		t.Fatal("failed to parse CA PEM")
	}
	return pool
}

func dialWSS(t *testing.T, httpsURL, query, token, origin string, tlsCfg *tls.Config) (*websocket.Conn, error) {
	t.Helper()
	wssURL := "wss" + strings.TrimPrefix(httpsURL, "https") + "/dial?" + query
	cfg, err := websocket.NewConfig(wssURL, origin)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		cfg.Protocol = []string{protoPrefix + token}
	}
	cfg.TlsConfig = tlsCfg
	return websocket.DialConfig(cfg)
}

func startTLSServer(t *testing.T, h http.Handler, tlsCfg *tls.Config) (string, func()) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.TLSConfig = tlsCfg
	srv.Config.TLSNextProto = make(map[string]func(*http.Server, *tls.Conn, http.Handler))
	srv.Listener = tls.NewListener(srv.Listener, tlsCfg)
	srv.Start()
	return "https://" + srv.Listener.Addr().String(), srv.Close
}

func TestTLSFlagValidation(t *testing.T) {
	pki := newTestPKI(t, "wsproxy-ca")
	dir := t.TempDir()
	certPEM, keyPEM, _ := pki.issueLeaf(t, "127.0.0.1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	badCA := filepath.Join(dir, "bad-ca.crt")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badCA, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatal(err)
	}

	if cfg, _, err := buildTLSConfig(tlsOptions{}, nil); err != nil || cfg != nil {
		t.Fatalf("plain mode: cfg=%v err=%v", cfg, err)
	}

	for _, tc := range []struct {
		name string
		opts tlsOptions
		want string
	}{
		{"cert_without_key", tlsOptions{CertFile: certFile, ClientCAFile: pki.caFile}, "must both be set"},
		{"key_without_cert", tlsOptions{KeyFile: keyFile, ClientCAFile: pki.caFile}, "must both be set"},
		{"client_ca_without_cert", tlsOptions{ClientCAFile: pki.caFile}, "-client-ca requires"},
		{"allow_without_cert", tlsOptions{AllowNoClientCert: true}, "-allow-no-client-cert requires"},
		{"cert_without_client_ca", tlsOptions{CertFile: certFile, KeyFile: keyFile}, "refusing to serve WSS without -client-ca"},
		{"client_ca_and_allow", tlsOptions{CertFile: certFile, KeyFile: keyFile, ClientCAFile: pki.caFile, AllowNoClientCert: true}, "cannot both be set"},
		{"missing_key_file", tlsOptions{CertFile: certFile, KeyFile: filepath.Join(dir, "missing.key"), ClientCAFile: pki.caFile}, "stat -key"},
		{"bad_client_ca_pem", tlsOptions{CertFile: certFile, KeyFile: keyFile, ClientCAFile: badCA}, "no valid PEM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, err := buildTLSConfig(tc.opts, nil)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil (cfg=%v)", tc.want, cfg)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}

	cfg, _, err := buildTLSConfig(tlsOptions{CertFile: certFile, KeyFile: keyFile, ClientCAFile: pki.caFile}, nil)
	if err != nil || cfg == nil {
		t.Fatalf("valid mTLS: cfg=%v err=%v", cfg, err)
	}
	if cfg.MinVersion != tls.VersionTLS12 || cfg.ClientAuth != tls.RequireAndVerifyClientCert || len(cfg.NextProtos) != 1 || cfg.NextProtos[0] != "http/1.1" {
		t.Errorf("unexpected TLS config: min=%x auth=%v protos=%v", cfg.MinVersion, cfg.ClientAuth, cfg.NextProtos)
	}
}

func TestCertReload(t *testing.T) {
	pki := newTestPKI(t, "reload-ca")
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	cert1, key1, ser1 := pki.issueLeaf(t, "relay-v1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	cert2, key2, ser2 := pki.issueLeaf(t, "relay-v2", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	if err := os.WriteFile(certFile, cert1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, key1, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		mu.Lock()
		clock = clock.Add(d)
		mu.Unlock()
	}

	tlsCfg, reloader, err := buildTLSConfig(tlsOptions{
		CertFile:          certFile,
		KeyFile:           keyFile,
		AllowNoClientCert: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reloader.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	reloader.lastCheck = clock

	r := &relay{token: "secret"}
	mux := http.NewServeMux()
	mux.Handle("/dial", r.handler())
	srvURL, closeSrv := startTLSServer(t, mux, tlsCfg)
	defer closeSrv()

	addr := strings.TrimPrefix(srvURL, "https://")
	peerSerial := func() *big.Int {
		t.Helper()
		c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pki.certPool(t)})
		if err != nil {
			t.Fatalf("tls.Dial: %v", err)
		}
		defer c.Close()
		return c.ConnectionState().PeerCertificates[0].SerialNumber
	}

	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("initial serial = %v, want v1 (%v)", got, ser1)
	}

	writeUpdated := func(dst string, data []byte, bump time.Duration) {
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(bump)
		_ = os.Chtimes(dst, mt, mt)
	}
	writeUpdated(certFile, cert2, 2*time.Second)
	writeUpdated(keyFile, key2, 2*time.Second)

	// Before interval: still v1.
	advance(2 * time.Second)
	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("before interval serial = %v, want v1 (%v)", got, ser1)
	}

	// After interval: reloaded to v2.
	advance(4 * time.Second)
	if got := peerSerial(); got.Cmp(ser2) != 0 {
		t.Fatalf("after interval serial = %v, want v2 (%v)", got, ser2)
	}

	// Partial renewal (cert v1 with key v2): keeps valid v2 without outage.
	writeUpdated(certFile, cert1, 4*time.Second)
	advance(6 * time.Second)
	if got := peerSerial(); got.Cmp(ser2) != 0 {
		t.Fatalf("during partial renewal serial = %v, want v2 (%v)", got, ser2)
	}

	// Matching key written: recovers to v1 on next interval.
	writeUpdated(keyFile, key1, 4*time.Second)
	advance(6 * time.Second)
	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("after recovery serial = %v, want v1 (%v)", got, ser1)
	}

	// Concurrent GetCertificate calls under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%4 == 0 {
				advance(6 * time.Second)
			}
			c, err := reloader.GetCertificate(nil)
			if err != nil || c == nil {
				t.Errorf("GetCertificate: %v %v", c, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestWSSClientCertEnforcementOnDial(t *testing.T) {
	serverPKI := newTestPKI(t, "server-ca")
	clientPKI := newTestPKI(t, "client-ca")
	roguePKI := newTestPKI(t, "rogue-ca")

	dir := t.TempDir()
	srvCertPEM, srvKeyPEM, _ := serverPKI.issueLeaf(t, "127.0.0.1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, srvCertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, srvKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	tlsCfg, _, err := buildTLSConfig(tlsOptions{
		CertFile:     certFile,
		KeyFile:      keyFile,
		ClientCAFile: clientPKI.caFile,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	r := &relay{
		token:   "secret",
		origins: map[string]bool{"https://good.test": true},
		dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
			if host == "127.0.0.1" {
				// Exercise the real non-private check via control().
				if err := (&relay{allowPrivate: false}).control("tcp4", "127.0.0.1:443", nil); err != nil {
					return nil, codeForbidden, "relay: " + err.Error()
				}
			}
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				_, _ = io.Copy(c2, c2)
			}()
			return c1, 0, ""
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/dial", r.handler())
	srvURL, closeSrv := startTLSServer(t, mux, tlsCfg)
	defer closeSrv()

	goodCertPEM, goodKeyPEM, _ := clientPKI.issueLeaf(t, "iphone", x509.ExtKeyUsageClientAuth, nil, nil)
	goodCert, err := tls.X509KeyPair(goodCertPEM, goodKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	rogueCertPEM, rogueKeyPEM, _ := roguePKI.issueLeaf(t, "rogue", x509.ExtKeyUsageClientAuth, nil, nil)
	rogueCert, err := tls.X509KeyPair(rogueCertPEM, rogueKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	// 1. /dial without client cert -> refused at TLS layer even with valid token & origin.
	if ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "secret", "https://good.test", &tls.Config{
		RootCAs: serverPKI.certPool(t),
	}); err == nil {
		ws.Close()
		t.Fatal("WSS /dial without client cert unexpectedly succeeded")
	}

	// 2. /dial with untrusted client cert -> refused at TLS layer.
	if ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "secret", "https://good.test", &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{rogueCert},
	}); err == nil {
		ws.Close()
		t.Fatal("WSS /dial with rogue client cert unexpectedly succeeded")
	}

	goodTLS := &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{goodCert},
	}

	// 3. Valid client cert, bad token or bad origin -> still refused by wsproxy.
	if ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "wrong", "https://good.test", goodTLS); err == nil {
		ws.Close()
		t.Fatal("WSS /dial with bad token unexpectedly succeeded")
	}
	if ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "secret", "https://evil.test", goodTLS); err == nil {
		ws.Close()
		t.Fatal("WSS /dial with bad origin unexpectedly succeeded")
	}

	// 4. Valid client cert, valid token & origin, private target -> refused with 4003.
	wsPriv, err := dialWSS(t, srvURL, "host=127.0.0.1&port=443", "secret", "https://good.test", goodTLS)
	if err != nil {
		t.Fatalf("WSS /dial private target handshake: %v", err)
	}
	var privStatus string
	if err := websocket.Message.Receive(wsPriv, &privStatus); err != nil || !strings.HasPrefix(privStatus, "err 4003 ") {
		t.Errorf("private target status = %q (%v), want err 4003 ...", privStatus, err)
	}
	wsPriv.Close()

	// 5. Valid client cert, valid token & origin, allowed target -> full binary relay over WSS.
	ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "secret", "https://good.test", goodTLS)
	if err != nil {
		t.Fatalf("WSS /dial valid: %v", err)
	}
	var status string
	if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
		t.Fatalf("status = %q (%v), want ok", status, err)
	}
	ws.PayloadType = websocket.BinaryFrame
	if _, err := ws.Write([]byte("hello-wss")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 32)
	n, err := ws.Read(buf)
	if err != nil || string(buf[:n]) != "hello-wss" {
		t.Fatalf("echo = %q (%v), want hello-wss", buf[:n], err)
	}
	ws.Close()

	// 6. TLS 1.1 and weak CBC suite are rejected; TLS 1.3 is preferred.
	addr := strings.TrimPrefix(srvURL, "https://")
	if c, err := tls.Dial("tcp", addr, &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{goodCert},
		MaxVersion:   tls.VersionTLS11,
	}); err == nil {
		c.Close()
		t.Error("TLS 1.1 unexpectedly succeeded")
	}
	if c, err := tls.Dial("tcp", addr, &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{goodCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA},
	}); err == nil {
		c.Close()
		t.Error("weak CBC cipher suite unexpectedly succeeded")
	}
	c13, err := tls.Dial("tcp", addr, goodTLS)
	if err != nil {
		t.Fatalf("TLS 1.3 dial: %v", err)
	}
	if got := c13.ConnectionState().Version; got != tls.VersionTLS13 {
		t.Errorf("TLS version = %x, want TLS 1.3 (%x)", got, tls.VersionTLS13)
	}
	c13.Close()
}

func TestWSSAllowNoClientCert(t *testing.T) {
	pki := newTestPKI(t, "tailscale-ca")
	dir := t.TempDir()
	certPEM, keyPEM, _ := pki.issueLeaf(t, "127.0.0.1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	tlsCfg, _, err := buildTLSConfig(tlsOptions{
		CertFile:          certFile,
		KeyFile:           keyFile,
		AllowNoClientCert: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	r := &relay{
		token:   "secret",
		origins: map[string]bool{"https://ts.test": true},
		dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				_, _ = io.Copy(c2, c2)
			}()
			return c1, 0, ""
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/dial", r.handler())
	srvURL, closeSrv := startTLSServer(t, mux, tlsCfg)
	defer closeSrv()

	ws, err := dialWSS(t, srvURL, "host=example.org&port=443", "secret", "https://ts.test", &tls.Config{
		RootCAs: pki.certPool(t),
	})
	if err != nil {
		t.Fatalf("WSS /dial with -allow-no-client-cert: %v", err)
	}
	var status string
	if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
		t.Fatalf("status = %q (%v), want ok", status, err)
	}
	ws.Close()
}

func TestHandshakeAndConnectionLimits(t *testing.T) {
	pki := newTestPKI(t, "limit-ca")
	dir := t.TempDir()
	certPEM, keyPEM, _ := pki.issueLeaf(t, "127.0.0.1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	tlsCfg, _, err := buildTLSConfig(tlsOptions{
		CertFile:          certFile,
		KeyFile:           keyFile,
		AllowNoClientCert: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	r := &relay{
		token: "secret",
		dialTarget: func(ctx context.Context, host, port string) (net.Conn, int, string) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				_, _ = io.Copy(c2, c2)
			}()
			return c1, 0, ""
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/dial", r.handler())

	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	limited := newLimitListener(raw, 8)
	tlsLn := newHandshakeLimitListener(limited, tlsCfg, 2, 80*time.Millisecond).(*handshakeLimitListener)
	srv := newHTTPServer(raw.Addr().String(), mux, tlsCfg)
	srv.ReadHeaderTimeout = 600 * time.Millisecond
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(tlsLn)
	}()
	defer func() {
		srv.Close()
		<-srvDone
	}()

	// Stall 2 raw TCP connections without sending ClientHello, filling maxHandshakes=2.
	stall1, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stall1.Close()
	stall2, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stall2.Close()

	// Wait deterministically until both stalled handshakes hold the semaphore.
	deadline := time.Now().Add(time.Second)
	for len(tlsLn.sem) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 2 in-flight handshakes, got %d", len(tlsLn.sem))
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A 3rd TLS dial while both handshake slots are occupied must fail quickly
	// (bounded by handshake semaphore timeout) instead of hanging.
	d := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 500 * time.Millisecond},
		Config:    &tls.Config{RootCAs: pki.certPool(t)},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if c, err := d.DialContext(ctx, "tcp", raw.Addr().String()); err == nil {
		c.Close()
		t.Fatal("third TLS dial unexpectedly succeeded while handshake slots were stalled")
	}

	// Once the stalled connections close, slots release and normal WSS requests succeed.
	stall1.Close()
	stall2.Close()
	deadline = time.Now().Add(time.Second)
	for len(tlsLn.sem) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 0 in-flight handshakes after close, got %d", len(tlsLn.sem))
		}
		time.Sleep(5 * time.Millisecond)
	}

	httpsURL := "https://" + raw.Addr().String()
	ws, err := dialWSS(t, httpsURL, "host=example.org&port=443", "secret", "https://good.test", &tls.Config{
		RootCAs: pki.certPool(t),
	})
	if err != nil {
		t.Fatalf("post-stall WSS /dial: %v", err)
	}
	var status string
	if err := websocket.Message.Receive(ws, &status); err != nil || status != "ok" {
		t.Fatalf("post-stall status = %q (%v), want ok", status, err)
	}
	ws.Close()
}
