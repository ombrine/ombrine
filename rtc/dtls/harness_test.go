package dtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc/srtp"
)

// Test certificates are generated once per process (RSA is slow).
var (
	certOnce                         sync.Once
	ecCert, ecCert2, rsaCert, edCert *Certificate
	p384Cert, rsa4096Cert            *Certificate
	certErr                          error
)

func testCerts(t testing.TB) {
	t.Helper()
	certOnce.Do(func() {
		if ecCert, certErr = GenerateCertificate(ECDSAP256, 0, rand.Reader); certErr != nil {
			return
		}
		if ecCert2, certErr = GenerateCertificate(ECDSAP256, 0, rand.Reader); certErr != nil {
			return
		}
		if rsaCert, certErr = GenerateCertificate(RSA2048, 0, rand.Reader); certErr != nil {
			return
		}
		_, edKey, _ := ed25519.GenerateKey(rand.Reader)
		edCert, certErr = selfSigned(edKey)
		if certErr != nil {
			return
		}
		pk, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		p384Cert, certErr = selfSigned(pk)
		if certErr != nil {
			return
		}
		rk, err := rsa.GenerateKey(rand.Reader, 4096)
		if err != nil {
			certErr = err
			return
		}
		rsa4096Cert, certErr = selfSigned(rk)
	})
	if certErr != nil {
		t.Fatal(certErr)
	}
}

func selfSigned(s crypto.Signer) (*Certificate, error) {
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "t"},
		NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<33, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, s.Public(), s)
	if err != nil {
		return nil, err
	}
	return &Certificate{DER: der, Key: s, NotAfter: tmpl.NotAfter}, nil
}

var allSRTP = []uint16{srtp.AEAD_AES_128_GCM, srtp.AEAD_AES_256_GCM, srtp.AES128_CM_HMAC_SHA1_80}

func fpCheck(peer *Certificate) func([]byte) error {
	fp, _ := Fingerprint(peer.DER, "sha-256")
	return func(der []byte) error { return VerifyFingerprint(der, "sha-256", fp) }
}

// link connects two connections through impaired vnet hops on a virtual
// clock. Every datagram is copied per delivery (HandlePacket decrypts in
// place).
type link struct {
	t      testing.TB
	clk    *vnet.Clock
	a, b   *Conn
	ab, ba *vnet.Hop
	timers map[*Conn]*vnet.Timer
	recv   map[*Conn][][]byte
	errs   map[*Conn]error
	tamper func(from *Conn, d []byte) [][]byte // optional: rewrite/drop/split datagrams
	sent   map[*Conn]int
	start  time.Time
}

func newLink(t testing.TB, a, b *Conn, ab, ba vnet.LinkConfig, seed uint64) *link {
	clk := vnet.NewClock(time.Time{})
	l := &link{t: t, clk: clk, a: a, b: b,
		ab: vnet.NewHop(clk, ab, seed), ba: vnet.NewHop(clk, ba, seed*7+1),
		timers: map[*Conn]*vnet.Timer{}, recv: map[*Conn][][]byte{}, errs: map[*Conn]error{}, sent: map[*Conn]int{},
		start: clk.Now()}
	return l
}

func (l *link) other(c *Conn) (*Conn, *vnet.Hop) {
	if c == l.a {
		return l.b, l.ab
	}
	return l.a, l.ba
}

func (l *link) pump(c *Conn) {
	out, next := c.Poll(l.clk.Now())
	dst, hop := l.other(c)
	for _, d := range out {
		ds := [][]byte{d}
		if l.tamper != nil {
			ds = l.tamper(c, d)
		}
		for _, d := range ds {
			pkt := append([]byte(nil), d...)
			l.sent[c]++
			hop.Send(len(pkt), func() { l.deliver(dst, append([]byte(nil), pkt...)) })
		}
	}
	if t := l.timers[c]; t != nil {
		t.Stop()
		l.timers[c] = nil
	}
	if !next.IsZero() {
		l.timers[c] = l.clk.At(next, func() { l.pump(c) })
	}
}

func (l *link) deliver(c *Conn, d []byte) {
	app, err := c.HandlePacket(l.clk.Now(), d)
	for _, a := range app {
		l.recv[c] = append(l.recv[c], append([]byte(nil), a...))
	}
	if err != nil && l.errs[c] == nil {
		l.errs[c] = err
	}
	l.pump(c)
}

// handshake starts both sides and runs the clock until both leave the
// handshake (or limit passes). It returns the virtual time taken.
func (l *link) handshake(limit time.Duration) time.Duration {
	now := l.clk.Now()
	l.a.Start(now)
	l.b.Start(now)
	l.pump(l.a)
	l.pump(l.b)
	return l.runUntil(limit, func() bool { return settled(l.a) && settled(l.b) })
}

func settled(c *Conn) bool {
	s := c.State()
	return s != StateHandshaking && s != StateNew
}

func (l *link) runUntil(limit time.Duration, done func() bool) time.Duration {
	end := l.start.Add(limit)
	for !done() {
		next, ok := l.clk.Next()
		if !ok || next.After(end) {
			break
		}
		l.clk.Step()
	}
	return l.clk.Now().Sub(l.start)
}

// send seals data on c and transmits it.
func (l *link) send(c *Conn, data []byte) {
	l.t.Helper()
	d, err := c.Seal(data)
	if err != nil {
		l.t.Fatalf("Seal: %v", err)
	}
	dst, hop := l.other(c)
	hop.Send(len(d), func() { l.deliver(dst, append([]byte(nil), d...)) })
}

type pairOpts struct {
	clientCert, serverCert *Certificate
	clientSRTP, serverSRTP []uint16
	mtu                    int
	limits                 Limits
	clientVerify           func([]byte) error
	serverVerify           func([]byte) error
}

func newPair(t testing.TB, o pairOpts) (client, server *Conn) {
	testCerts(t)
	if o.clientCert == nil {
		o.clientCert = ecCert
	}
	if o.serverCert == nil {
		o.serverCert = ecCert2
	}
	if o.clientSRTP == nil {
		o.clientSRTP = allSRTP
	}
	if o.serverSRTP == nil {
		o.serverSRTP = allSRTP
	}
	if o.clientVerify == nil {
		o.clientVerify = fpCheck(o.serverCert)
	}
	if o.serverVerify == nil {
		o.serverVerify = fpCheck(o.clientCert)
	}
	client = New(Config{Role: Client, Certificate: o.clientCert, SRTPProfiles: o.clientSRTP, VerifyPeer: o.clientVerify, MTU: o.mtu, Limits: o.limits})
	server = New(Config{Role: Server, Certificate: o.serverCert, SRTPProfiles: o.serverSRTP, VerifyPeer: o.serverVerify, MTU: o.mtu, Limits: o.limits})
	return client, server
}
