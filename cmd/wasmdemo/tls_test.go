package main

import (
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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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
	serial, err := randomSerial()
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
	serial, err = randomSerial()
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

func startTLSServer(t *testing.T, h http.Handler, tlsCfg *tls.Config) (string, func()) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.TLSConfig = tlsCfg
	srv.Listener = tls.NewListener(srv.Listener, tlsCfg)
	srv.Start()
	return "https://" + srv.Listener.Addr().String(), srv.Close
}

func TestTLSFlagValidation(t *testing.T) {
	pki := newTestPKI(t, "test-ca")
	dir := t.TempDir()
	certPEM, keyPEM, _ := pki.issueLeaf(t, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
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

	// Plain HTTP mode (no TLS flags) returns nil TLS config without error.
	if cfg, _, err := buildTLSConfig(tlsOptions{}, nil); err != nil || cfg != nil {
		t.Fatalf("plain mode: cfg=%v err=%v", cfg, err)
	}

	// Invalid combinations must be rejected.
	for _, tc := range []struct {
		name string
		opts tlsOptions
		want string
	}{
		{"cert_without_key", tlsOptions{CertFile: certFile, ClientCAFile: pki.caFile}, "must both be set"},
		{"key_without_cert", tlsOptions{KeyFile: keyFile, ClientCAFile: pki.caFile}, "must both be set"},
		{"client_ca_without_cert", tlsOptions{ClientCAFile: pki.caFile}, "-client-ca requires"},
		{"allow_without_cert", tlsOptions{AllowNoClientCert: true}, "-allow-no-client-cert requires"},
		{"cert_without_client_ca", tlsOptions{CertFile: certFile, KeyFile: keyFile}, "refusing to serve HTTPS without -client-ca"},
		{"client_ca_and_allow", tlsOptions{CertFile: certFile, KeyFile: keyFile, ClientCAFile: pki.caFile, AllowNoClientCert: true}, "cannot both be set"},
		{"missing_cert_file", tlsOptions{CertFile: filepath.Join(dir, "missing.crt"), KeyFile: keyFile, ClientCAFile: pki.caFile}, "stat -cert"},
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

	// Valid with -client-ca.
	cfg, _, err := buildTLSConfig(tlsOptions{CertFile: certFile, KeyFile: keyFile, ClientCAFile: pki.caFile}, nil)
	if err != nil || cfg == nil {
		t.Fatalf("valid mTLS: cfg=%v err=%v", cfg, err)
	}
	if cfg.MinVersion != tls.VersionTLS12 || cfg.ClientAuth != tls.RequireAndVerifyClientCert || cfg.ClientCAs == nil {
		t.Errorf("unexpected TLS config: min=%x clientAuth=%v clientCAs=%v", cfg.MinVersion, cfg.ClientAuth, cfg.ClientCAs != nil)
	}

	// Valid with explicit opt-out.
	cfg2, _, err := buildTLSConfig(tlsOptions{CertFile: certFile, KeyFile: keyFile, AllowNoClientCert: true}, nil)
	if err != nil || cfg2 == nil {
		t.Fatalf("valid opt-out: cfg=%v err=%v", cfg2, err)
	}
	if cfg2.ClientAuth != tls.NoClientCert {
		t.Errorf("opt-out ClientAuth = %v, want NoClientCert", cfg2.ClientAuth)
	}
}

func TestCertReload(t *testing.T) {
	pki := newTestPKI(t, "reload-ca")
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	cert1, key1, ser1 := pki.issueLeaf(t, "server-v1", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
	cert2, key2, ser2 := pki.issueLeaf(t, "server-v2", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, nil)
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

	srvURL, closeSrv := startTLSServer(t, testServer(t).handler(), tlsCfg)
	defer closeSrv()

	peerSerial := func() *big.Int {
		t.Helper()
		client := &http.Client{Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pki.certPool(t)},
			DisableKeepAlives: true,
		}}
		resp, err := client.Get(srvURL + "/")
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
			t.Fatal("missing peer certificate")
		}
		return resp.TLS.PeerCertificates[0].SerialNumber
	}

	// Initial certificate is v1.
	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("initial serial = %v, want %v", got, ser1)
	}

	// Replace cert & key on disk with updated mtime.
	writeUpdated := func(dst string, data []byte) {
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(dst, mt, mt)
	}
	writeUpdated(certFile, cert2)
	writeUpdated(keyFile, key2)

	// Within the reload interval, the cached v1 certificate is still served.
	advance(2 * time.Second)
	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("before interval serial = %v, want v1 (%v)", got, ser1)
	}

	// Once the interval elapses, the renewed v2 certificate is loaded.
	advance(4 * time.Second)
	if got := peerSerial(); got.Cmp(ser2) != 0 {
		t.Fatalf("after interval serial = %v, want v2 (%v)", got, ser2)
	}

	// Partial renewal (cert updated to v1 while key is still v2): reload fails
	// safely and keeps serving the previous valid certificate (v2).
	if err := os.WriteFile(certFile, cert1, 0o600); err != nil {
		t.Fatal(err)
	}
	mt3 := time.Now().Add(4 * time.Second)
	_ = os.Chtimes(certFile, mt3, mt3)
	advance(6 * time.Second)
	if got := peerSerial(); got.Cmp(ser2) != 0 {
		t.Fatalf("during partial renewal serial = %v, want previous valid v2 (%v)", got, ser2)
	}

	// Once the matching key is written and the interval passes, it recovers to v1.
	if err := os.WriteFile(keyFile, key1, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(keyFile, mt3, mt3)
	advance(6 * time.Second)
	if got := peerSerial(); got.Cmp(ser1) != 0 {
		t.Fatalf("after recovery serial = %v, want v1 (%v)", got, ser1)
	}

	// Concurrent GetCertificate calls under -race must be race-free.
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

func TestHTTPSClientCertEnforcement(t *testing.T) {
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

	srvURL, closeSrv := startTLSServer(t, testServer(t).handler(), tlsCfg)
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

	// 1. No client cert -> rejected on / and /config.json.
	noCertClient := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: serverPKI.certPool(t)},
	}}
	for _, p := range []string{"/", "/config.json"} {
		if resp, err := noCertClient.Get(srvURL + p); err == nil {
			resp.Body.Close()
			t.Errorf("GET %s without client cert succeeded (%d)", p, resp.StatusCode)
		}
	}

	// 2. Client cert signed by untrusted CA -> rejected.
	rogueClient := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:      serverPKI.certPool(t),
			Certificates: []tls.Certificate{rogueCert},
		},
	}}
	if resp, err := rogueClient.Get(srvURL + "/"); err == nil {
		resp.Body.Close()
		t.Errorf("GET / with rogue client cert succeeded (%d)", resp.StatusCode)
	}

	// 3. Valid client cert -> succeeds on / and /config.json; http:// Origin refused over TLS.
	goodClient := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:      serverPKI.certPool(t),
			Certificates: []tls.Certificate{goodCert},
		},
	}}
	resp, err := goodClient.Get(srvURL + "/")
	if err != nil {
		t.Fatalf("GET / with valid client cert: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / status = %d, want 200", resp.StatusCode)
	}

	reqOK, _ := http.NewRequest("GET", srvURL+"/config.json", nil)
	reqOK.Header.Set("Origin", srvURL)
	reqOK.Header.Set("Sec-Fetch-Site", "same-origin")
	respOK, err := goodClient.Do(reqOK)
	if err != nil {
		t.Fatalf("GET /config.json: %v", err)
	}
	bodyOK, _ := io.ReadAll(respOK.Body)
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK || !strings.Contains(string(bodyOK), testToken) {
		t.Errorf("GET /config.json with https Origin: status=%d body=%q", respOK.StatusCode, bodyOK)
	}

	reqDowngrade, _ := http.NewRequest("GET", srvURL+"/config.json", nil)
	reqDowngrade.Header.Set("Origin", "http://"+reqDowngrade.Host)
	respDown, err := goodClient.Do(reqDowngrade)
	if err != nil {
		t.Fatalf("GET /config.json http origin: %v", err)
	}
	respDown.Body.Close()
	if respDown.StatusCode != http.StatusForbidden {
		t.Errorf("GET /config.json with http Origin over TLS: status=%d, want 403", respDown.StatusCode)
	}

	// 4. TLS 1.1 is rejected; TLS 1.2 and TLS 1.3 both succeed.
	addr := strings.TrimPrefix(srvURL, "https://")
	if c, err := tls.Dial("tcp", addr, &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{goodCert},
		MaxVersion:   tls.VersionTLS11,
	}); err == nil {
		c.Close()
		t.Error("TLS 1.1 connection unexpectedly succeeded")
	}
	// Weak (CBC) TLS 1.2 cipher suite is rejected.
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
	// Default dial negotiates TLS 1.3.
	c13, err := tls.Dial("tcp", addr, &tls.Config{
		RootCAs:      serverPKI.certPool(t),
		Certificates: []tls.Certificate{goodCert},
	})
	if err != nil {
		t.Fatalf("TLS 1.3 dial: %v", err)
	}
	if got := c13.ConnectionState().Version; got != tls.VersionTLS13 {
		t.Errorf("negotiated TLS version = %x, want TLS 1.3 (%x)", got, tls.VersionTLS13)
	}
	c13.Close()
}

func TestHTTPSAllowNoClientCert(t *testing.T) {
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
	srvURL, closeSrv := startTLSServer(t, testServer(t).handler(), tlsCfg)
	defer closeSrv()

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pki.certPool(t)},
	}}
	resp, err := client.Get(srvURL + "/")
	if err != nil {
		t.Fatalf("GET / with -allow-no-client-cert: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestLimitListenerBoundsConnections(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := newLimitListener(raw, 2)
	defer ln.Close()

	accepted := make(chan net.Conn, 4)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	s1 := <-accepted
	s2 := <-accepted

	// Third connection must wait until a slot is released.
	c3, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()

	select {
	case s3 := <-accepted:
		s3.Close()
		t.Fatal("third connection accepted while limit=2 was full")
	case <-time.After(60 * time.Millisecond):
	}

	// Closing one server conn releases a slot for the third connection.
	s1.Close()
	select {
	case s3 := <-accepted:
		s3.Close()
	case <-time.After(time.Second):
		t.Fatal("third connection not accepted after slot release")
	}
	s2.Close()

	// Closing the listener unblocks Accept cleanly.
	ln.Close()
	select {
	case <-acceptDone:
	case <-time.After(time.Second):
		t.Fatal("Accept loop did not exit on Close")
	}
}

func TestGenCerts(t *testing.T) {
	if err := generateCerts(t.TempDir(), nil); err == nil {
		t.Fatal("generateCerts with empty hosts succeeded")
	}
	if err := generateCerts(t.TempDir(), []string{"bad/host"}); err == nil {
		t.Fatal("generateCerts with bad host succeeded")
	}

	dir := filepath.Join(t.TempDir(), "certs")
	if err := generateCerts(dir, []string{"demo.local", "127.0.0.1"}); err != nil {
		t.Fatalf("generateCerts: %v", err)
	}
	// Running again must refuse to overwrite existing files.
	if err := generateCerts(dir, []string{"demo.local"}); err == nil || !strings.Contains(err.Error(), "overwrite") {
		t.Fatalf("second generateCerts err = %v, want overwrite refusal", err)
	}

	if runtime.GOOS != "windows" {
		for _, k := range []string{"ca.key", "server.key", "client.key"} {
			fi, err := os.Stat(filepath.Join(dir, k))
			if err != nil {
				t.Fatal(err)
			}
			if perm := fi.Mode().Perm(); perm != 0o600 {
				t.Errorf("%s perm = %o, want 0600", k, perm)
			}
		}
	}

	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("bad ca.crt")
	}
	parseCert := func(name string) *x509.Certificate {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		blk, _ := pem.Decode(b)
		if blk == nil {
			t.Fatalf("%s: no PEM block", name)
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	srvCert := parseCert("server.crt")
	if srvCert.NotAfter.Sub(srvCert.NotBefore) > 367*24*time.Hour {
		t.Errorf("server cert validity too long for iOS: %v", srvCert.NotAfter.Sub(srvCert.NotBefore))
	}
	for _, host := range []string{"demo.local", "127.0.0.1"} {
		if _, err := srvCert.Verify(x509.VerifyOptions{
			DNSName:   host,
			Roots:     roots,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Errorf("server cert failed verify for %s: %v", host, err)
		}
	}

	cliCert := parseCert("client.crt")
	if _, err := cliCert.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("client cert failed verify: %v", err)
	}

	// End-to-end mTLS request using the generated files directly through the
	// production newHTTPServer + newLimitListener + ServeTLS path.
	tlsCfg, _, err := buildTLSConfig(tlsOptions{
		CertFile:     filepath.Join(dir, "server.crt"),
		KeyFile:      filepath.Join(dir, "server.key"),
		ClientCAFile: filepath.Join(dir, "ca.crt"),
	}, nil)
	if err != nil {
		t.Fatalf("buildTLSConfig with generated certs: %v", err)
	}
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	limited := newLimitListener(rawLn, 8)
	srv := newHTTPServer(rawLn.Addr().String(), testServer(t).handler(), tlsCfg)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.ServeTLS(limited, "", "")
	}()
	defer func() {
		srv.Close()
		<-srvDone
	}()

	cliPair, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:      roots,
			Certificates: []tls.Certificate{cliPair},
		},
	}}
	resp, err := client.Get("https://" + rawLn.Addr().String() + "/")
	if err != nil {
		t.Fatalf("mTLS GET with generated certs: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}
