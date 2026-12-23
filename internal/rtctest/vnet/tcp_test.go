package vnet

import (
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
	"net/netip"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// echoServer accepts connections and echoes until EOF.
func echoServer(l *Listener) {
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(c, c)
				c.Close()
			}()
		}
	}()
}

// tcpRoundTrip dials, writes msg, half-closes and reads the echo, driving
// the clock.
func tcpRoundTrip(t *testing.T, w *World, h *Host, to netip.AddrPort, msg string) string {
	t.Helper()
	var done atomic.Bool
	var got string
	var gerr error
	go func() {
		defer done.Store(true)
		c, err := h.DialTCP(context.Background(), netip.Addr{}, to)
		if err != nil {
			gerr = err
			return
		}
		defer c.Close()
		c.Write([]byte(msg))
		c.(*Conn).CloseWrite()
		b, err := io.ReadAll(c)
		got, gerr = string(b), err
	}()
	if !w.Clock.StepUntil(done.Load, 10*time.Second) {
		t.Fatal("round trip did not finish")
	}
	if gerr != nil {
		t.Fatal(gerr)
	}
	return got
}

func TestTCPEchoAcrossNATLatency(t *testing.T) {
	w := New(1)
	nat := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: Symmetric, Uplink: LinkConfig{Delay: 10 * time.Millisecond}})
	ch := mustHost(t, nat, "c", "10.0.0.2", 5*time.Millisecond)
	sh := mustHost(t, w.Internet(), "s", "203.0.113.10", 5*time.Millisecond)
	l, err := sh.ListenTCP(ap("203.0.113.10:443"))
	if err != nil {
		t.Fatal(err)
	}
	start := w.Clock.Now()
	var stage atomic.Int32
	var dialAt, echoAt time.Time
	var remote net.Addr
	go func() { // server: accept, echo one message
		c, err := l.Accept()
		if err != nil {
			return
		}
		remote = c.RemoteAddr()
		buf := make([]byte, 16)
		n, _ := c.Read(buf)
		c.Write(buf[:n])
	}()
	go func() {
		defer stage.Store(2)
		c, err := ch.DialTCP(context.Background(), netip.Addr{}, l.AddrPort())
		if err != nil {
			t.Error(err)
			return
		}
		dialAt = w.Clock.Now()
		c.Write([]byte("ping"))
		buf := make([]byte, 16)
		n, err := c.Read(buf)
		if err != nil || string(buf[:n]) != "ping" {
			t.Errorf("echo %q %v", buf[:n], err)
		}
		echoAt = w.Clock.Now()
		c.Close()
	}()
	if !w.Clock.StepUntil(func() bool { return stage.Load() == 2 }, 10*time.Second) {
		t.Fatal("timeout")
	}
	// One way: 5 (host) + 10 (uplink) + 5 (server) = 20 ms.
	if d := dialAt.Sub(start); d != 40*time.Millisecond {
		t.Errorf("dial took %v, want one RTT (40ms)", d)
	}
	if d := echoAt.Sub(dialAt); d != 40*time.Millisecond {
		t.Errorf("echo took %v, want 40ms", d)
	}
	if ra := remote.(*net.TCPAddr).AddrPort(); ra.Addr() != addr("198.51.100.1") {
		t.Errorf("server sees %v, want the NAT address", ra)
	}
	l.Close()
	if st := nat.Stats(); st.Mappings != 0 || st.MappingsCreated != 1 {
		t.Errorf("TCP lease not released: %+v", st)
	}
}

func TestTCPRefusedAndUnreachable(t *testing.T) {
	w := New(1)
	nat := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: FullCone})
	ch := mustHost(t, nat, "c", "10.0.0.2", time.Millisecond)
	sh := mustHost(t, w.Internet(), "s", "203.0.113.10", 2*time.Millisecond)
	if _, err := ch.ListenTCP(ap("10.0.0.2:80")); err != nil {
		t.Fatal(err)
	}
	var done atomic.Bool
	var err error
	start := w.Clock.Now()
	var at time.Time
	go func() {
		_, err = ch.DialTCP(context.Background(), netip.Addr{}, ap("203.0.113.10:81"))
		at = w.Clock.Now()
		done.Store(true)
	}()
	if !w.Clock.StepUntil(done.Load, 10*time.Second) {
		t.Fatal("timeout")
	}
	if !errors.Is(err, ErrConnRefused) || at.Sub(start) != 6*time.Millisecond {
		t.Fatalf("refused: %v after %v", err, at.Sub(start))
	}
	// Inbound to a NATed host: no route to its private address, refused at
	// the public one.
	if _, err := sh.DialTCP(context.Background(), netip.Addr{}, ap("10.0.0.2:80")); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("private: %v", err)
	}
	if _, err := sh.DialTCP(context.Background(), netip.Addr{}, ap("198.51.100.1:80")); !errors.Is(err, ErrConnRefused) {
		t.Fatalf("public: %v", err)
	}
	// Context cancellation abandons a dial.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l, _ := sh.ListenTCP(ap("203.0.113.10:82"))
	if _, err := ch.DialTCP(ctx, netip.Addr{}, l.AddrPort()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	w.Clock.Advance(time.Second)
	if c, ok := l.TryAccept(); ok {
		// The server end of an abandoned dial reads EOF.
		buf := make([]byte, 1)
		if _, err := c.Read(buf); err != io.EOF {
			t.Fatalf("abandoned conn read: %v", err)
		}
	}
}

func TestTCPDeadlinesAndClose(t *testing.T) {
	w := New(1)
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", time.Millisecond)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", time.Millisecond)
	l, _ := b.ListenTCP(netip.AddrPort{})
	var srv *Conn
	var cli *Conn
	var done atomic.Bool
	go func() {
		c, err := a.DialTCPConn(context.Background(), netip.Addr{}, netip.AddrPortFrom(addr("203.0.113.2"), l.AddrPort().Port()))
		if err != nil {
			t.Error(err)
		}
		cli = c
		done.Store(true)
	}()
	if !w.Clock.StepUntil(done.Load, 10*time.Second) {
		t.Fatal("dial timeout")
	}
	srv, _ = l.TryAccept()
	if srv == nil || cli == nil {
		t.Fatal("no connection")
	}
	// Read deadline in virtual time.
	start := w.Clock.Now()
	cli.SetReadDeadline(start.Add(time.Second))
	done.Store(false)
	var rerr error
	var at time.Time
	go func() {
		_, rerr = cli.Read(make([]byte, 1))
		at = w.Clock.Now()
		done.Store(true)
	}()
	if !w.Clock.StepUntil(done.Load, 10*time.Second) {
		t.Fatal("deadline did not fire")
	}
	if !errors.Is(rerr, os.ErrDeadlineExceeded) || at.Sub(start) != time.Second {
		t.Fatalf("read: %v at %v", rerr, at.Sub(start))
	}
	var ne net.Error
	if !errors.As(rerr, &ne) || !ne.Timeout() {
		t.Fatal("not a timeout net.Error")
	}
	cli.SetReadDeadline(time.Time{})
	// Half-close: data then EOF.
	srv.Write([]byte("data"))
	srv.CloseWrite()
	w.Clock.Advance(10 * time.Millisecond)
	b1, err := io.ReadAll(cli)
	if err != nil || string(b1) != "data" {
		t.Fatalf("half-close read %q %v", b1, err)
	}
	if _, err := srv.Write([]byte("x")); err == nil {
		t.Fatal("write after CloseWrite succeeded")
	}
	// The server can still read.
	cli.Write([]byte("up"))
	w.Clock.Advance(10 * time.Millisecond)
	buf := make([]byte, 8)
	if n, err := srv.Read(buf); err != nil || string(buf[:n]) != "up" {
		t.Fatalf("server read %q %v", buf[:n], err)
	}
	// Full close: the peer's writes fail, our reads fail.
	srv.Close()
	if _, err := cli.Write([]byte("x")); !errors.Is(err, ErrConnReset) {
		t.Fatalf("write to closed peer: %v", err)
	}
	if _, err := srv.Read(buf); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
	cli.Close()
	cli.Close()
}

func TestTCPFlowControl(t *testing.T) {
	w := New(1)
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", time.Millisecond)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", time.Millisecond)
	l, _ := b.ListenTCP(ap("203.0.113.2:9"))
	const total = 10 << 20
	var received atomic.Int64
	var done atomic.Int32
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		n, _ := io.Copy(io.Discard, c)
		received.Store(n)
		done.Add(1)
	}()
	go func() {
		defer done.Add(1)
		c, err := a.DialTCP(context.Background(), netip.Addr{}, l.AddrPort())
		if err != nil {
			t.Error(err)
			return
		}
		c.Write(make([]byte, total)) // blocks on the 4 MiB window
		c.Close()
	}()
	if !w.Clock.StepUntil(func() bool { return done.Load() == 2 }, 20*time.Second) {
		t.Fatal("transfer did not finish")
	}
	if received.Load() != total {
		t.Fatalf("received %d", received.Load())
	}
}

func testCA(t *testing.T, name string) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "vnet test CA"},
		NotBefore: Epoch.Add(-time.Hour), NotAfter: Epoch.Add(24 * time.Hour * 365 * 20),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: Epoch.Add(-time.Hour), NotAfter: Epoch.Add(24 * time.Hour * 365 * 20),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return pool, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestDialTLS(t *testing.T) {
	w := New(1)
	pool, cert := testCA(t, "turn.example")
	w.SetTLSConfig(&tls.Config{RootCAs: pool})
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", 3*time.Millisecond)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", 3*time.Millisecond)
	l, _ := b.ListenTCP(ap("203.0.113.2:5349"))
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, Time: w.Clock.Now})
				io.Copy(tc, tc)
				tc.Close()
			}()
		}
	}()
	dial := func(name string) (string, error) {
		var done atomic.Bool
		var got string
		var gerr error
		go func() {
			defer done.Store(true)
			c, err := a.DialTLS(context.Background(), l.AddrPort(), name)
			if err != nil {
				gerr = err
				return
			}
			defer c.Close()
			c.Write([]byte("secret"))
			buf := make([]byte, 16)
			n, err := c.Read(buf)
			got, gerr = string(buf[:n]), err
		}()
		if !w.Clock.StepUntil(done.Load, 20*time.Second) {
			t.Fatal("TLS dial did not finish")
		}
		return got, gerr
	}
	// Certificates are dated around the virtual Epoch; the client checks
	// validity against the real time, so the test CA spans both.
	got, err := dial("turn.example")
	if err != nil || got != "secret" {
		t.Fatalf("TLS echo %q %v", got, err)
	}
	if _, err := dial("other.example"); err == nil {
		t.Fatal("wrong server name verified")
	}
	l.Close()
}

func TestNoGoroutinesFromVnet(t *testing.T) {
	before := runtime.NumGoroutine()
	scenario(t, 5)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}
