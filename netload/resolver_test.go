package netload

import (
	"context"
	"crypto/ecdh"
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
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeResolver answers every name with fixed addresses.
type fakeResolver struct {
	res   Resolution
	err   error
	calls atomic.Int64
}

func (f *fakeResolver) Resolve(ctx context.Context, host string) (Resolution, error) {
	f.calls.Add(1)
	if f.err != nil {
		return Resolution{}, f.err
	}
	return f.res, nil
}

// echTestKey makes an X25519 ECH configuration (config ID id, public
// name pub) and its server key.
func echTestKey(t *testing.T, id byte, pub string, retry bool) (tls.EncryptedClientHelloKey, []byte) {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var c []byte
	c = append(c, id)
	c = binary.BigEndian.AppendUint16(c, 0x0020)
	pk := priv.PublicKey().Bytes()
	c = binary.BigEndian.AppendUint16(c, uint16(len(pk)))
	c = append(c, pk...)
	c = binary.BigEndian.AppendUint16(c, 4)
	c = binary.BigEndian.AppendUint16(c, 0x0001) // HKDF-SHA256
	c = binary.BigEndian.AppendUint16(c, 0x0001) // AES-128-GCM
	c = append(c, 0, byte(len(pub)))
	c = append(c, pub...)
	c = binary.BigEndian.AppendUint16(c, 0)
	cfg := binary.BigEndian.AppendUint16(nil, 0xfe0d)
	cfg = binary.BigEndian.AppendUint16(cfg, uint16(len(c)))
	cfg = append(cfg, c...)
	list := binary.BigEndian.AppendUint16(nil, uint16(len(cfg)))
	list = append(list, cfg...)
	return tls.EncryptedClientHelloKey{Config: cfg, PrivateKey: priv.Bytes(), SendAsRetry: retry}, list
}

// echTestCert is a self-signed certificate for names.
func echTestCert(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]},
		DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// echServer starts a TLS server for site.test (public name public.test)
// with the given ECH keys; its handler reports whether ECH was accepted.
func echServer(t *testing.T, keys []tls.EncryptedClientHelloKey) (*httptest.Server, *x509.CertPool, *atomic.Int64) {
	t.Helper()
	cert, pool := echTestCert(t, "site.test", "public.test")
	var accepted atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && r.TLS.ECHAccepted {
			accepted.Add(1)
			io.WriteString(w, "sni=encrypted")
			return
		}
		io.WriteString(w, "sni=plaintext")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, EncryptedClientHelloKeys: keys, NextProtos: []string{"h2", "http/1.1"}}
	if len(keys) > 0 {
		srv.TLS.MinVersion = tls.VersionTLS13
	}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool, &accepted
}

// echDialer returns a browser-class dialer using r through a fresh
// network state, trusting pool, with ECH applied to port.
func echDialer(t *testing.T, r Resolver, pool *x509.CertPool, port string) *guardDialer {
	t.Helper()
	old := echPort
	echPort = port
	t.Cleanup(func() { echPort = old })
	g := newGuardDialer(classBrowser, &hostSpaces{}, nil)
	g.state = NewNetworkState(true)
	g.state.SetResolver(r)
	g.key = poolKey{part: "https://a.test"}
	g.tr = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	return g
}

func srvPort(t *testing.T, srv *httptest.Server) string {
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestResolverECHAccepted(t *testing.T) {
	key, list := echTestKey(t, 1, "public.test", true)
	srv, pool, _ := echServer(t, []tls.EncryptedClientHelloKey{key})
	port := srvPort(t, srv)
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: list, TTL: time.Minute}}
	g := echDialer(t, fr, pool, port)
	c, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	st := c.(*tls.Conn).ConnectionState()
	if !st.ECHAccepted || st.ServerName != "site.test" {
		t.Fatalf("ECH accepted %v server name %q", st.ECHAccepted, st.ServerName)
	}
	// another port of the same host: the record does not apply
	echPort = "1"
	c2, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if c2.(*tls.Conn).ConnectionState().ECHAccepted {
		t.Fatal("ECH used on a port the HTTPS record does not cover")
	}
	if n := fr.calls.Load(); n != 1 {
		t.Fatalf("resolver called %d times, want 1 (cached)", n)
	}
}

func TestResolverECHRetryConfigs(t *testing.T) {
	key, _ := echTestKey(t, 1, "public.test", true)
	_, stale := echTestKey(t, 2, "public.test", false) // a rotated-out key
	srv, pool, accepted := echServer(t, []tls.EncryptedClientHelloKey{key})
	port := srvPort(t, srv)
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: stale}}
	g := echDialer(t, fr, pool, port)
	tr := newClassTransport(g)
	tr.TLSClientConfig.RootCAs = pool
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Get("https://site.test:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "sni=encrypted" || accepted.Load() != 1 {
		t.Fatalf("body %q, accepted %d: the retry configuration was not used", body, accepted.Load())
	}
}

func TestResolverECHDisabledByServer(t *testing.T) {
	_, list := echTestKey(t, 1, "public.test", true)
	srv, pool, _ := echServer(t, nil) // no ECH: rejects without retry configs
	port := srvPort(t, srv)
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ECHConfigList: list}}
	g := echDialer(t, fr, pool, port)
	c, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.(*tls.Conn).ConnectionState().ECHAccepted {
		t.Fatal("ECH accepted by a server without ECH")
	}
}

func TestResolverALPNHint(t *testing.T) {
	srv, pool, _ := echServer(t, nil)
	port := srvPort(t, srv)
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, ALPN: []string{"h3", "http/1.1"}}}
	g := echDialer(t, fr, pool, port)
	c, err := g.dialTLS(context.Background(), "tcp", "site.test:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if p := c.(*tls.Conn).ConnectionState().NegotiatedProtocol; p != "http/1.1" {
		t.Fatalf("negotiated %q; the HTTPS record lists only h3 and http/1.1", p)
	}
}

func TestResolverTTLAndSwap(t *testing.T) {
	st := NewNetworkState(false)
	now := time.Unix(1e9, 0)
	st.DNS.now = func() time.Time { return now }
	fr := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}, TTL: 5 * time.Minute}}
	st.SetResolver(fr)
	g := newGuardDialer(classBrowser, &hostSpaces{}, nil)
	g.state = st
	for range 2 {
		if a, err := g.resolveHost(context.Background(), "https://a.test", "x.test"); err != nil || len(a.addrs) != 1 {
			t.Fatal(a, err)
		}
	}
	now = now.Add(4 * time.Minute) // within the record's TTL, past the default minute
	g.resolveHost(context.Background(), "https://a.test", "x.test")
	if n := fr.calls.Load(); n != 1 {
		t.Fatalf("%d resolver calls within the TTL", n)
	}
	now = now.Add(2 * time.Minute)
	g.resolveHost(context.Background(), "https://a.test", "x.test")
	if n := fr.calls.Load(); n != 2 {
		t.Fatalf("%d resolver calls after the TTL", n)
	}
	// swapping the resolver forgets the cache
	fr2 := &fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.2")}}}
	st.SetResolver(fr2)
	a, _ := g.resolveHost(context.Background(), "https://a.test", "x.test")
	if fr2.calls.Load() != 1 || len(a.addrs) != 1 || a.addrs[0] != netip.MustParseAddr("192.0.2.2") {
		t.Fatalf("after SetResolver: %v (calls %d)", a.addrs, fr2.calls.Load())
	}
	st.SetResolver(nil)
	if st.Resolver() != nil {
		t.Fatal("resolver not removed")
	}
}

func TestResolverSecureDNSErrorReachesFetch(t *testing.T) {
	l := NewLoader()
	l.Net = NewNetworkState(false)
	l.Net.SetResolver(&fakeResolver{err: &SecureDNSError{Provider: "Test DNS", Captive: true, Err: errors.New("certificate error")}})
	u, _ := url.Parse("http://nowhere.test/")
	_, err := l.Fetch(context.Background(), Request{URL: u})
	var se *SecureDNSError
	if !errors.As(err, &se) || !se.Captive || !strings.Contains(err.Error(), "Test DNS") {
		t.Fatalf("Fetch error %v, want the SecureDNSError", err)
	}
}

// flushResolver records the flush SetResolver hands it.
type flushResolver struct {
	fakeResolver
	flush func()
}

func (f *flushResolver) SetFlush(fn func()) { f.flush = fn }

// A FlushNotifier can drop the answers cached under it (doh's network
// sign-in bypass ending): SetResolver gives it the state's flush.
func TestResolverFlushNotifier(t *testing.T) {
	st := NewNetworkState(false)
	r := &flushResolver{fakeResolver: fakeResolver{res: Resolution{Addrs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}}}
	st.SetResolver(r)
	if r.flush == nil {
		t.Fatal("SetResolver did not hand the flush")
	}
	ans, err := st.DNS.lookupAnswer(context.Background(), "p", "a.example", func(ctx context.Context, h string) (dnsAnswer, error) {
		res, err := r.Resolve(ctx, h)
		return dnsAnswer{addrs: res.Addrs}, err
	})
	if err != nil || len(ans.addrs) != 1 || st.DNS.Len() != 1 {
		t.Fatalf("lookup: %v %v (%d cached)", ans, err, st.DNS.Len())
	}
	r.flush()
	if st.DNS.Len() != 0 {
		t.Fatalf("%d answers left after the flush", st.DNS.Len())
	}
}
