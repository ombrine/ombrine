package netload

// Regression tests for the external TLS/network fuzzing findings of
// 2026-12-24 (preconnect-ca-removal-failopen, ech-oversized-retry-
// downgrade, websocket-ech-bypass-and-timeout, errorpage-url-spoof-and-
// tls-eof (netload side), doh-ech-validation-mismatch (netload side),
// hsts-httpsonly-redirect-loop, added-root-ip-siteinfo).

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// regressCA is a root and a leaf for names (DNS names or IP literals)
// issued by it.
func regressCA(t *testing.T, names ...string) (*x509.Certificate, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Regress CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return ca, tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}
}

// sniffListener records what clients send (their ClientHellos) so a test
// can tell whether a name went over the wire in the clear: with ECH
// accepted, crypto/tls hands GetConfigForClient the inner hello, so the
// server's view cannot tell.
type sniffListener struct {
	net.Listener
	mu  sync.Mutex
	buf []byte
}

func (l *sniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &sniffConn{Conn: c, l: l}, nil
}

func (l *sniffListener) sent(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Contains(l.buf, []byte(s))
}

type sniffConn struct {
	net.Conn
	l *sniffListener
}

func (c *sniffConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.l.mu.Lock()
	if len(c.l.buf) < 1<<20 {
		c.l.buf = append(c.l.buf, b[:n]...)
	}
	c.l.mu.Unlock()
	return n, err
}

func regressLoader(st *NetworkState) *Loader {
	l := NewLoader()
	l.Net = st
	l.AllowPrivateNetwork = true
	l.LookupIP = func(ctx context.Context, h string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	return l
}

// A preconnect whose handshake is still under way when the added roots
// are removed and the network state cleared must not leave a connection
// that a later request uses (it was verified with the removed root).
func TestPreconnectAcrossTrustChangeNotReused(t *testing.T) {
	ca, cert := regressCA(t, "secret.test")
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "SECRET")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	var first atomic.Bool
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		if first.CompareAndSwap(false, true) {
			started <- struct{}{}
			<-release
		}
		return &tls.Config{Certificates: []tls.Certificate{cert}}, nil
	}}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	for _, change := range []string{"roots+clear", "roots", "clear"} {
		first.Store(false)
		release = make(chan struct{})
		st := NewNetworkState(true)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		u, _ := url.Parse("https://secret.test:" + port + "/")
		req := Request{URL: u, Dest: DestEmpty, Initiator: u, TopLevel: u, Cache: CacheNoStore}
		done := make(chan error, 1)
		go func() { done <- l.Preconnect(context.Background(), req) }()
		<-started
		switch change {
		case "roots+clear":
			st.SetExtraRoots(nil)
			st.Clear()
		case "roots":
			st.SetExtraRoots(nil)
		case "clear":
			st.Clear()
		}
		close(release)
		if err := <-done; !errors.Is(err, ErrNetworkChanged) {
			t.Errorf("%s: preconnect across the change: %v, want ErrNetworkChanged", change, err)
		}
		if n := l.pools.warm.size(); n != 0 {
			t.Errorf("%s: %d connections parked after the change", change, n)
		}
		resp, err := l.Fetch(context.Background(), req)
		if change == "clear" {
			// the root is still trusted: a new connection works
			if err != nil || string(resp.Body) != "SECRET" {
				t.Errorf("clear: fetch after clearing: %v", err)
			}
		} else if err == nil {
			t.Errorf("%s: fetch after removing the root succeeded (status %d): the preconnected socket was reused", change, resp.Status)
		} else if !IsTLSError(err) {
			t.Errorf("%s: fetch after removing the root: %v, want a certificate error", change, err)
		}
		l.CloseIdleConnections()
	}
}

// A connection set up by an old pool's dialer after its loader's pools
// were cleared fails, and stores no TLS session.
func TestStaleDialerStoresNoSession(t *testing.T) {
	ca, cert := regressCA(t, "site.test")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	st := NewNetworkState(true)
	st.SetExtraRoots([]*x509.Certificate{ca})
	l := regressLoader(st)
	l.init()
	g := l.pool("https://a.test", classBrowser, false).dialer
	l.CloseIdleConnections() // the pool is retired: its dialer is stale
	if _, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port); !errors.Is(err, ErrNetworkChanged) {
		t.Fatalf("stale dialer: %v, want ErrNetworkChanged", err)
	}
	// a handshake finishing after the change stores no session (TLS 1.3
	// tickets arrive after the handshake, on the connection's reads)
	inner := tls.NewLRUClientSessionCache(4)
	var stale atomic.Bool
	gc := genSessionCache{c: inner, stale: stale.Load}
	gc.Put("k", new(tls.ClientSessionState))
	if _, ok := gc.Get("k"); !ok {
		t.Fatal("session not stored while current")
	}
	stale.Store(true)
	gc.Put("k2", new(tls.ClientSessionState))
	if _, ok := inner.Get("k2"); ok {
		t.Fatal("session stored after the change")
	}
	if _, ok := gc.Get("k"); ok {
		t.Fatal("session handed out after the change")
	}
}

// An ECH rejection with retry configurations over maxECHConfig must fail
// the connection, never retry with the real name in the clear.
func TestECHOversizedRetryFailsClosed(t *testing.T) {
	var keys []tls.EncryptedClientHelloKey
	for i := 0; i < 70; i++ { // 70 X25519 configurations: over 4096 bytes
		k, _ := echTestKey(t, byte(i+10), "public.test", true)
		keys = append(keys, k)
	}
	_, stale := echTestKey(t, 1, "public.test", false)
	cert, pool := echTestCert(t, "site.test", "public.test")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	sniff := &sniffListener{Listener: srv.Listener}
	srv.Listener = sniff
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, EncryptedClientHelloKeys: keys, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()
	port := srvPort(t, srv)
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: stale}}
	g := echDialer(t, fr, pool, port)
	c, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err == nil {
		c.Close()
		t.Fatal("connection succeeded after an oversized ECH retry list")
	}
	var rej *tls.ECHRejectionError
	if !errors.As(err, &rej) || !IsTLSError(err) {
		t.Fatalf("error %v (%T), want a TLS error wrapping the ECH rejection", err, err)
	}
	if !sniff.sent("public.test") {
		t.Fatal("no ECH attempt seen")
	}
	if sniff.sent("site.test") {
		t.Fatal("the inner server name was sent in the clear")
	}
}

// A resolver's ECH configuration list that crypto/tls refuses (here a
// P-256 key that is no curve point) counts as none: the connection goes
// without ECH instead of failing.
func TestECHUnusableListFallsBack(t *testing.T) {
	srv, pool, _ := echServer(t, nil)
	port := srvPort(t, srv)
	var c []byte
	c = append(c, 1)
	c = binary.BigEndian.AppendUint16(c, 0x0010) // DHKEM(P-256)
	c = binary.BigEndian.AppendUint16(c, 65)
	c = append(c, make([]byte, 65)...)
	c = binary.BigEndian.AppendUint16(c, 4)
	c = append(c, 0, 1, 0, 1)
	c = append(c, 0, byte(len("public.test")))
	c = append(c, "public.test"...)
	c = binary.BigEndian.AppendUint16(c, 0)
	cfg := append(binary.BigEndian.AppendUint16([]byte{0xfe, 0x0d}, uint16(len(c))), c...)
	list := append(binary.BigEndian.AppendUint16(nil, uint16(len(cfg))), cfg...)
	if echUsable(list) {
		t.Fatal("echUsable accepted a list crypto/tls refuses")
	}
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: list}}
	g := echDialer(t, fr, pool, port)
	conn, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err != nil {
		t.Fatalf("unusable ECH list failed the connection: %v", err)
	}
	conn.Close()
	_, good := echTestKey(t, 2, "public.test", false)
	if !echUsable(good) || !echUsable(good) { // the second answer is cached
		t.Fatal("echUsable refused a valid list")
	}
}

// wss: connections go through the same TLS path as https: ECH from the
// host's HTTPS record and the TLS handshake timeout.
func TestWebSocketUsesECH(t *testing.T) {
	key, list := echTestKey(t, 1, "public.test", true)
	cert, _ := echTestCert(t, "site.test", "public.test")
	ca, _ := x509.ParseCertificate(cert.Certificate[0])
	var ech atomic.Bool
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sniff := &sniffListener{Listener: raw}
	ln := tls.NewListener(sniff, &tls.Config{
		EncryptedClientHelloKeys: []tls.EncryptedClientHelloKey{key}, MinVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
	})
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		tc := c.(*tls.Conn)
		if tc.Handshake() == nil && tc.ConnectionState().ECHAccepted {
			ech.Store(true)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	old := echPort
	echPort = port
	defer func() { echPort = old }()
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{ca})
	st.SetResolver(&fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: list}})
	l := NewLoader()
	l.Net = st
	l.AllowPrivateNetwork = true
	l.Timeout = 5 * time.Second
	defer l.CloseIdleConnections()
	wsu, _ := url.Parse("wss://site.test:" + port + "/ws")
	top := &url.URL{Scheme: "https", Host: "site.test"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.DialWebSocket(ctx, WebSocketRequest{URL: wsu, Initiator: top, TopLevel: top}) // the server never upgrades
	if sniff.sent("site.test") {
		t.Fatal("wss: sent the server name in the clear despite the host's ECH configuration")
	}
	if !ech.Load() {
		t.Fatal("wss: ECH not accepted")
	}
}

func TestWebSocketTLSHandshakeTimeout(t *testing.T) {
	old := tlsHandshakeLimit
	tlsHandshakeLimit = 300 * time.Millisecond
	defer func() { tlsHandshakeLimit = old }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		if c, err := ln.Accept(); err == nil {
			defer c.Close()
			<-stop // never answers the ClientHello
		}
	}()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	l.Timeout = 20 * time.Second
	defer l.CloseIdleConnections()
	wsu, _ := url.Parse("wss://" + ln.Addr().String() + "/ws")
	t0 := time.Now()
	_, err = l.DialWebSocket(context.Background(), WebSocketRequest{URL: wsu, Initiator: &url.URL{Scheme: "https", Host: "127.0.0.1"}})
	if err == nil {
		t.Fatal("handshake with a silent server succeeded")
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("wss: TLS handshake took %v, not bounded by the handshake timeout", d)
	}
}

// Failures are typed: a plain HTTP server on an https port is a TLS
// error (it was "server gave HTTP response" text from net/http), a
// refused connection is not, whatever its URL contains, and neither is a
// server closing the connection during the handshake.
func TestTLSErrorsTyped(t *testing.T) {
	plain, _ := net.Listen("tcp", "127.0.0.1:0")
	defer plain.Close()
	eof, _ := net.Listen("tcp", "127.0.0.1:0")
	defer eof.Close()
	go func() {
		for {
			c, err := plain.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			c.Read(buf)
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nHELLO")
			c.Close()
		}
	}()
	go func() {
		for {
			c, err := eof.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			c.Read(buf)
			c.Close()
		}
	}()
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()
	l := NewLoader()
	l.AllowPrivateNetwork = true
	defer l.CloseIdleConnections()
	fetch := func(raw string) error {
		u, _ := url.Parse(raw)
		_, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestDocument})
		if err == nil {
			t.Fatalf("%s: fetch succeeded", raw)
		}
		return err
	}
	if err := fetch("https://" + plain.Addr().String() + "/"); !IsTLSError(err) {
		t.Errorf("HTTP on an https port: %v (%T), want a TLS error", err, err)
	} else {
		var rh tls.RecordHeaderError
		if !errors.As(err, &rh) {
			t.Errorf("HTTP on an https port: %v does not wrap tls.RecordHeaderError", err)
		}
	}
	if err := fetch("http://" + deadAddr + "/tls:x509:spoof"); IsTLSError(err) {
		t.Errorf("refused connection with tls: in the URL classified as a TLS error: %v", err)
	}
	if err := fetch("https://" + eof.Addr().String() + "/"); IsTLSError(err) {
		t.Errorf("connection closed during the handshake classified as a TLS error: %v", err)
	}
}

// HSTS learned on the https response that redirects back to http turns
// the redirect into an HSTS upgrade, not an HTTPS-Only failure (whose
// interstitial would offer an http continuation HSTS forbids).
func TestHSTSRedirectBackIsNotHTTPSOnlyError(t *testing.T) {
	ca, cert := regressCA(t, "sts.example.com", "plain.example.com")
	var port string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if host == "sts.example.com" {
			w.Header().Set("Strict-Transport-Security", "max-age=3600")
		}
		w.Header().Set("Location", "http://"+host+":"+port+"/")
		w.WriteHeader(302)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{ca})
	l := regressLoader(st)
	defer l.CloseIdleConnections()
	upgrade := func(*url.URL) bool { return true }
	u, _ := url.Parse("http://sts.example.com:" + port + "/")
	_, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestDocument, UpgradeHTTP: upgrade})
	if !l.HSTS.ShouldUpgrade("sts.example.com") {
		t.Fatal("HSTS not learned")
	}
	if errors.Is(err, ErrHTTPSOnly) {
		t.Fatalf("HTTPS-Only error for a host HSTS covers: %v", err)
	}
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("err %v, want ErrTooManyRedirects", err)
	}
	// without HSTS the same redirect back is an HTTPS-Only failure
	u2, _ := url.Parse("http://plain.example.com:" + port + "/")
	if _, err := l.Fetch(context.Background(), Request{URL: u2, Dest: DestDocument, UpgradeHTTP: upgrade}); !errors.Is(err, ErrHTTPSOnly) {
		t.Fatalf("redirect back without HSTS: %v, want ErrHTTPSOnly", err)
	}
}

// A connection to an IP literal verified only by an added root is noted
// for that IP (crypto/tls leaves ConnectionState.ServerName empty).
func TestVerifiedByAddedRootIPLiteral(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1"} {
		t.Run(ip, func(t *testing.T) {
			ca, cert := regressCA(t, ip)
			var ln net.Listener
			if ip == "::1" {
				var err error
				if ln, err = net.Listen("tcp", "[::1]:0"); err != nil {
					t.Skipf("no IPv6 loopback: %v", err)
				}
			}
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "OK") }))
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			if ln != nil {
				srv.Listener.Close()
				srv.Listener = ln
			}
			srv.StartTLS()
			defer srv.Close()
			st := NewNetworkState(false)
			st.SetExtraRoots([]*x509.Certificate{ca})
			l := NewLoader()
			l.Net = st
			l.AllowPrivateNetwork = true
			defer l.CloseIdleConnections()
			u, _ := url.Parse(srv.URL)
			if _, err := l.Fetch(context.Background(), Request{URL: u, Dest: DestDocument}); err != nil {
				t.Fatalf("%s: %v", ip, err)
			}
			if !st.VerifiedByAddedRoot(ip) {
				t.Errorf("%s: VerifiedByAddedRoot false for an IP literal verified by an added root", ip)
			}
			if st.VerifiedByAddedRoot("") {
				t.Errorf("%s: a note recorded under the empty host", ip)
			}
		})
	}
}
