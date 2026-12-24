package netload

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"browser/internal/androidenv"
)

// fakeDNS answers A queries from a table, over UDP, TCP and TLS (DoT).
type fakeDNS struct {
	udp      net.PacketConn
	tcp, tls net.Listener
	answers  map[string]string // name (no trailing dot) -> IPv4
	mu       sync.Mutex
	asked    []string // "udp:name", "tcp:name", "dot:name"
	tlsConns atomic.Int32
}

func (f *fakeDNS) note(s string) {
	f.mu.Lock()
	f.asked = append(f.asked, s)
	f.mu.Unlock()
}

func (f *fakeDNS) saw(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.asked {
		if a == s {
			return true
		}
	}
	return false
}

func (f *fakeDNS) answer(t *testing.T, q []byte, via string) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(q)
	if err != nil {
		return nil
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) != 1 {
		return nil
	}
	name := strings.TrimSuffix(qs[0].Name.String(), ".")
	f.note(via + ":" + name)
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true})
	b.StartQuestions()
	b.Question(qs[0])
	b.StartAnswers()
	f.mu.Lock()
	ip, ok := f.answers[name]
	f.mu.Unlock()
	if ok && qs[0].Type == dnsmessage.TypeA {
		a := netip.MustParseAddr(ip).As4()
		b.AResource(dnsmessage.ResourceHeader{Name: qs[0].Name, Class: dnsmessage.ClassINET, TTL: 60}, dnsmessage.AResource{A: a})
	}
	out, _ := b.Finish()
	return out
}

func (f *fakeDNS) serveStream(t *testing.T, c net.Conn, via string) {
	defer c.Close()
	for {
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		a := f.answer(t, q, via)
		out := binary.BigEndian.AppendUint16(nil, uint16(len(a)))
		if _, err := c.Write(append(out, a...)); err != nil {
			return
		}
	}
}

func startFakeDNS(t *testing.T, host string) (*fakeDNS, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	f := &fakeDNS{answers: map[string]string{}}
	if f.udp, err = net.ListenPacket("udp", "127.0.0.1:0"); err != nil {
		t.Skip(err)
	}
	f.tcp, _ = net.Listen("tcp", "127.0.0.1:0")
	f.tls = tls.NewListener(must(net.Listen("tcp", "127.0.0.1:0")), &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	t.Cleanup(func() { f.udp.Close(); f.tcp.Close(); f.tls.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := f.udp.ReadFrom(buf)
			if err != nil {
				return
			}
			if a := f.answer(t, buf[:n], "udp"); a != nil {
				f.udp.WriteTo(a, from)
			}
		}
	}()
	accept := func(l net.Listener, via string) {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if via == "dot" {
				f.tlsConns.Add(1)
			}
			go f.serveStream(t, c, via)
		}
	}
	go accept(f.tcp, "tcp")
	go accept(f.tls, "dot")
	return f, pool
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// testAndroidDNS routes the dialer's port 53 to f's UDP and TCP servers
// and port 853 to its DoT server; n is the network.
func testAndroidDNS(f *fakeDNS, pool *x509.CertPool, n *androidenv.Network, mu *sync.Mutex) (*androidDNSDialer, *net.Resolver) {
	a := &androidDNSDialer{rootCAs: pool}
	a.network = func() androidenv.Network {
		mu.Lock()
		defer mu.Unlock()
		return *n
	}
	a.dialFn = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		switch {
		case strings.HasSuffix(addr, ":853"):
			return d.DialContext(ctx, "tcp", f.tls.Addr().String())
		case network == "udp":
			return d.DialContext(ctx, "udp", f.udp.LocalAddr().String())
		default:
			return d.DialContext(ctx, "tcp", f.tcp.Addr().String())
		}
	}
	return a, &net.Resolver{PreferGo: true, Dial: a.dial}
}

func TestAndroidDNSPlainAndDoT(t *testing.T) {
	f, pool := startFakeDNS(t, "dot.example")
	f.mu.Lock() // (the servers already run)
	f.answers["www.example"] = "192.0.2.1"
	f.answers["dot.example"] = "127.0.0.1"
	f.answers["dot-only.example"] = "192.0.2.7"
	f.answers["leak.example"] = "192.0.2.9"
	f.mu.Unlock()
	var mu sync.Mutex
	n := androidenv.Network{DNS: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}
	a, r := testAndroidDNS(f, pool, &n, &mu)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ips, err := r.LookupNetIP(ctx, "ip4", "www.example.")
	if err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.1" {
		t.Fatalf("plain lookup: %v %v", ips, err)
	}
	if !f.saw("udp:www.example") && !f.saw("tcp:www.example") {
		t.Fatalf("plain lookup not sent over UDP: %v", f.asked)
	}

	// strict Private DNS: DoT to the provider, found with plain DNS
	mu.Lock()
	n.PrivateDNS, n.PrivateDNSHost = androidenv.PrivateDNSStrict, "dot.example"
	mu.Unlock()
	for i := 0; i < 3; i++ {
		ips, err = r.LookupNetIP(ctx, "ip4", "dot-only.example.")
		if err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.7" {
			t.Fatalf("DoT lookup %d: %v %v", i, ips, err)
		}
	}
	if !f.saw("dot:dot-only.example") || f.saw("udp:dot-only.example") || f.saw("tcp:dot-only.example") {
		t.Fatalf("DoT lookup leaked or missing: %v", f.asked)
	}
	if !f.saw("udp:dot.example") {
		t.Fatalf("provider not looked up with plain DNS: %v", f.asked)
	}
	if c := f.tlsConns.Load(); c != 1 {
		t.Errorf("%d DoT connections for 3 sequential lookups, want 1 (reuse)", c)
	}

	// the provider fails: lookups fail, never falling back to plain DNS
	a.reset()
	f.tls.Close()
	if ips, err := r.LookupNetIP(ctx, "ip4", "leak.example."); err == nil {
		t.Fatalf("strict mode answered without its provider: %v", ips)
	}
	if f.saw("udp:leak.example") || f.saw("tcp:leak.example") {
		t.Fatalf("strict mode fell back to plain DNS: %v", f.asked)
	}

	// no DNS server at all
	mu.Lock()
	n = androidenv.Network{}
	mu.Unlock()
	if _, err := r.LookupNetIP(ctx, "ip4", "www.example."); err == nil {
		t.Fatal("lookup without DNS servers succeeded")
	}
}

func TestAndroidDNSPick(t *testing.T) {
	a := &androidDNSDialer{}
	s := []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("10.0.0.3")}
	if got, _ := a.pick(s, "127.0.0.1:53"); got != s[0] {
		t.Errorf("slot 0 = %v", got)
	}
	seen := map[netip.Addr]bool{}
	for i := 0; i < 4; i++ {
		got, _ := a.pick(s, "[::1]:53")
		seen[got] = true
	}
	if !seen[s[1]] || !seen[s[2]] || seen[s[0]] {
		t.Errorf("slot 1 rotation = %v", seen)
	}
	if got, _ := a.pick(s[:1], "[::1]:53"); got != s[0] {
		t.Errorf("single server = %v", got)
	}
	if _, ok := a.pick(nil, "127.0.0.1:53"); ok {
		t.Error("no servers picked one")
	}
}

// dotConn is reused only after one whole answer to its own query.
func TestDoTConnReusable(t *testing.T) {
	q := []byte{0, 4, 0xAB, 0xCD, 1, 2}
	for _, tc := range []struct {
		name string
		resp []byte
		ok   bool
	}{
		{"whole", []byte{0, 3, 0xAB, 0xCD, 9}, true},
		{"partial", []byte{0, 5, 0xAB, 0xCD, 9}, false},
		{"wrong id", []byte{0, 3, 0xAB, 0xCE, 9}, false},
	} {
		c1, c2 := net.Pipe()
		go func() {
			io.ReadFull(c2, make([]byte, len(q)))
			c2.Write(tc.resp)
		}()
		c := &dotConn{Conn: c1}
		c.Write(q)
		io.ReadFull(c, make([]byte, len(tc.resp)))
		if c.reusable() != tc.ok {
			t.Errorf("%s: reusable = %v", tc.name, !tc.ok)
		}
		c1.Close()
		c2.Close()
	}
}
