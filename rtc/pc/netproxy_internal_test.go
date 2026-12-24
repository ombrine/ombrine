package pc

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/rtc"
)

// recDialer records every stream dial of the production Net (MR-1: TURN
// TCP/TLS must reach only the proxy).
type recDialer struct {
	mu    sync.Mutex
	addrs []string
}

func (r *recDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	r.mu.Lock()
	r.addrs = append(r.addrs, addr)
	r.mu.Unlock()
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func (r *recDialer) dialed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.addrs...)
}

// fakeProxy is an HTTP CONNECT proxy on loopback that records the
// targets and splices to them (or answers status when not 200).
type fakeProxy struct {
	ln      net.Listener
	status  int
	mu      sync.Mutex
	targets []string
	auth    []string
}

func newFakeProxy(t *testing.T, status int) *fakeProxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProxy{ln: ln, status: status}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *fakeProxy) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	p.mu.Lock()
	p.targets = append(p.targets, req.Host)
	p.auth = append(p.auth, req.Header.Get("Proxy-Authorization"))
	p.mu.Unlock()
	if p.status != 200 {
		io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
		return
	}
	up, err := net.Dial("tcp", req.Host)
	if err != nil {
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer up.Close()
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go io.Copy(up, br)
	io.Copy(c, up)
}

func (p *fakeProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

// echoServer stands for a page-chosen TURN server: it echoes one line
// (over TLS when cfg is set).
func echoServer(t *testing.T, cfg *tls.Config) netip.AddrPort {
	var ln net.Listener
	var err error
	if cfg != nil {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", cfg)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				l, _ := bufio.NewReader(c).ReadString('\n')
				io.WriteString(c, l)
			}()
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

func selfSigned(t *testing.T, name string) (*tls.Config, *x509.CertPool) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}}, pool
}

func echoOnce(t *testing.T, c net.Conn) {
	t.Helper()
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "turn allocate\n"); err != nil {
		t.Fatal(err)
	}
	l, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || l != "turn allocate\n" {
		t.Fatalf("echo %q %v", l, err)
	}
}

func proxyAt(p *fakeProxy, user *url.Userinfo) func(netip.AddrPort) (*url.URL, error) {
	return func(netip.AddrPort) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: p.ln.Addr().String(), User: user}, nil
	}
}

// TestTURNThroughProxy (MR-1): with a proxy configured, TURN/TCP and
// TURN/TLS connect through an HTTP CONNECT tunnel; the only connection
// the browser opens is to the proxy, never to the TURN server.
func TestTURNThroughProxy(t *testing.T) {
	turnTCP := echoServer(t, nil)
	srvCfg, roots := selfSigned(t, "turn.example")
	turnTLS := echoServer(t, srvCfg)
	p := newFakeProxy(t, 200)
	rec := &recDialer{}
	n := systemNet{dial: rec.dial, proxy: proxyAt(p, url.UserPassword("u", "pw")), roots: roots}
	ctx, cancel := context.WithTimeout(rtc.WithProxyRequired(context.Background()), 5*time.Second)
	defer cancel()
	c, err := n.DialTCP(ctx, netip.Addr{}, turnTCP)
	if err != nil {
		t.Fatal(err)
	}
	echoOnce(t, c)
	tc, err := n.DialTLS(ctx, turnTLS, "turn.example")
	if err != nil {
		t.Fatal(err)
	}
	echoOnce(t, tc)
	pa := p.ln.Addr().String()
	if d := rec.dialed(); len(d) != 2 || d[0] != pa || d[1] != pa {
		t.Fatalf("dials %v, want only the proxy %s twice", d, pa)
	}
	if s := p.seen(); len(s) != 2 || s[0] != turnTCP.String() || s[1] != turnTLS.String() {
		t.Fatalf("proxy CONNECT targets %v", s)
	}
	if a := p.auth[0]; !strings.HasPrefix(a, "Basic ") {
		t.Fatalf("Proxy-Authorization %q", a)
	}
}

// TestTURNProxyFailsClosed: no direct connection is ever opened when the
// proxy cannot carry the dial (refused tunnel, unsupported scheme, proxy
// lookup error) or when the dial requires a proxy and none applies.
func TestTURNProxyFailsClosed(t *testing.T) {
	turn := echoServer(t, nil)
	refusing := newFakeProxy(t, 403)
	cases := []struct {
		name     string
		proxy    func(netip.AddrPort) (*url.URL, error)
		required bool
	}{
		{"refused CONNECT", proxyAt(refusing, nil), false},
		{"socks proxy", func(netip.AddrPort) (*url.URL, error) { return url.Parse("socks5://127.0.0.1:1080") }, false},
		{"proxy lookup error", func(netip.AddrPort) (*url.URL, error) { return nil, errors.New("bad proxy URL") }, false},
		{"required, none applies", func(netip.AddrPort) (*url.URL, error) { return nil, nil }, true},
	}
	for _, tc := range cases {
		rec := &recDialer{}
		n := systemNet{dial: rec.dial, proxy: tc.proxy}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if tc.required {
			ctx = rtc.WithProxyRequired(ctx)
		}
		for _, useTLS := range []bool{false, true} {
			var err error
			if useTLS {
				_, err = n.DialTLS(ctx, turn, "turn.example")
			} else {
				_, err = n.DialTCP(ctx, netip.Addr{}, turn)
			}
			if err == nil {
				t.Errorf("%s (tls %v): dial succeeded", tc.name, useTLS)
			}
		}
		cancel()
		for _, a := range rec.dialed() {
			if a == turn.String() {
				t.Errorf("%s: direct connection to the TURN server", tc.name)
			}
		}
		if tc.required && !errors.Is(func() error {
			_, err := n.DialTCP(rtc.WithProxyRequired(context.Background()), netip.Addr{}, turn)
			return err
		}(), ErrProxyRequired) {
			t.Errorf("%s: want ErrProxyRequired", tc.name)
		}
	}
}

// TestTURNDirectWithoutProxy: without a proxy (and outside ProxiedOnly)
// TURN/TCP connects directly, still through the injected (netload) dialer.
func TestTURNDirectWithoutProxy(t *testing.T) {
	turn := echoServer(t, nil)
	rec := &recDialer{}
	n := systemNet{dial: rec.dial, proxy: func(netip.AddrPort) (*url.URL, error) { return nil, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := n.DialTCP(ctx, netip.Addr{}, turn)
	if err != nil {
		t.Fatal(err)
	}
	echoOnce(t, c)
	if d := rec.dialed(); len(d) != 1 || d[0] != turn.String() {
		t.Fatalf("dials %v", d)
	}
}
