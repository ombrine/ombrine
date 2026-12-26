package doh

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"browser/netload"
)

// TestClientTLSConfig checks that DNS over HTTPS connections send the
// browser's ClientHello (netload.NewTLSConfig) and keep a session cache.
func TestClientTLSConfig(t *testing.T) {
	c, err := NewClient(Server{Template: "https://dns.example/dns-query"})
	if err != nil {
		t.Fatal(err)
	}
	got, want := c.tr.TLSClientConfig, netload.NewTLSConfig()
	if !slices.Equal(got.CipherSuites, want.CipherSuites) || !slices.Equal(got.CurvePreferences, want.CurvePreferences) ||
		got.MinVersion != want.MinVersion {
		t.Errorf("suites %x groups %v min %x, want %x %v %x", got.CipherSuites, got.CurvePreferences, got.MinVersion,
			want.CipherSuites, want.CurvePreferences, want.MinVersion)
	}
	if got.ClientSessionCache == nil {
		t.Error("no session cache")
	}
	if got.VerifyConnection == nil {
		t.Error("missing VerifyConnection revocation checks")
	}
}

type dohCapturedHello struct {
	ciphers        []uint16
	extensions     []uint16
	groups         []uint16
	keyShareGroups []uint16
	keyShareLens   []int
	alpn           []string
}

func readDoHClientHello(c net.Conn) (*dohCapturedHello, error) {
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	const maxBytes = 64 << 10
	var hs []byte
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return nil, err
		}
		if hdr[0] != 22 {
			return nil, fmt.Errorf("unexpected TLS record type %d", hdr[0])
		}
		rlen := int(binary.BigEndian.Uint16(hdr[3:5]))
		if rlen <= 0 || len(hs)+rlen > maxBytes {
			return nil, fmt.Errorf("invalid TLS record length %d", rlen)
		}
		rec := make([]byte, rlen)
		if _, err := io.ReadFull(c, rec); err != nil {
			return nil, err
		}
		hs = append(hs, rec...)
		if len(hs) >= 4 {
			hsLen := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
			if len(hs) >= 4+hsLen {
				break
			}
		}
	}
	b := hs[4:]
	if len(b) < 35 {
		return nil, fmt.Errorf("truncated ClientHello")
	}
	b = b[2+32:] // version + random
	sidLen := int(b[0])
	b = b[1+sidLen:]
	csLen := int(binary.BigEndian.Uint16(b[0:2]))
	b = b[2:]
	ch := &dohCapturedHello{}
	for i := 0; i < csLen; i += 2 {
		ch.ciphers = append(ch.ciphers, binary.BigEndian.Uint16(b[i:i+2]))
	}
	b = b[csLen:]
	compLen := int(b[0])
	b = b[1+compLen:]
	if len(b) < 2 {
		return ch, nil
	}
	extTotal := int(binary.BigEndian.Uint16(b[0:2]))
	eb := b[2 : 2+extTotal]
	for len(eb) >= 4 {
		et := binary.BigEndian.Uint16(eb[0:2])
		el := int(binary.BigEndian.Uint16(eb[2:4]))
		d := eb[4 : 4+el]
		eb = eb[4+el:]
		ch.extensions = append(ch.extensions, et)
		switch et {
		case 10: // supported_groups
			n := int(binary.BigEndian.Uint16(d[0:2]))
			for i := 2; i+1 < len(d) && i < 2+n; i += 2 {
				ch.groups = append(ch.groups, binary.BigEndian.Uint16(d[i:i+2]))
			}
		case 16: // ALPN
			n := int(binary.BigEndian.Uint16(d[0:2]))
			p := d[2 : 2+n]
			for len(p) >= 1 {
				l := int(p[0])
				ch.alpn = append(ch.alpn, string(p[1:1+l]))
				p = p[1+l:]
			}
		case 51: // key_share
			n := int(binary.BigEndian.Uint16(d[0:2]))
			p := d[2 : 2+n]
			for len(p) >= 4 {
				g := binary.BigEndian.Uint16(p[0:2])
				kl := int(binary.BigEndian.Uint16(p[2:4]))
				ch.keyShareGroups = append(ch.keyShareGroups, g)
				ch.keyShareLens = append(ch.keyShareLens, kl)
				p = p[4+kl:]
			}
		}
	}
	return ch, nil
}

// TestClientWireClientHelloMatchesBrowser captures a live DoH TLS handshake
// and verifies it sends the exact same Ombrine ClientHello profile as
// netload.NewTLSConfig.
func TestClientWireClientHelloMatchesBrowser(t *testing.T) {
	const host = "dns.example"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	gotCh := make(chan *dohCapturedHello, 1)
	errCh := make(chan error, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			errCh <- aerr
			return
		}
		defer conn.Close()
		ch, rerr := readDoHClientHello(conn)
		if rerr != nil {
			errCh <- rerr
			return
		}
		gotCh <- ch
	}()

	c, err := NewClient(Server{
		Template:  "https://" + host + ":" + port + "/dns-query",
		Bootstrap: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _ := c.dialTLS(ctx, "tcp", net.JoinHostPort(host, port))
	if conn != nil {
		_ = conn.Close()
	}

	var got *dohCapturedHello
	select {
	case got = <-gotCh:
	case rerr := <-errCh:
		t.Fatalf("read DoH ClientHello: %v", rerr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DoH ClientHello")
	}

	// Capture reference ClientHello directly from netload.NewTLSConfig.
	p1, p2 := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		cfg := netload.NewTLSConfig()
		cfg.ServerName = host
		cfg.NextProtos = []string{"h2", "http/1.1"}
		tc := tls.Client(p1, cfg)
		_ = tc.Handshake()
		_ = p1.Close()
	}()
	want, err := readDoHClientHello(p2)
	_ = p2.Close()
	<-done
	if err != nil {
		t.Fatalf("read reference ClientHello: %v", err)
	}

	if !slices.Equal(got.ciphers, want.ciphers) {
		t.Errorf("DoH ciphers = %x, want %x", got.ciphers, want.ciphers)
	}
	if !slices.Equal(got.extensions, want.extensions) {
		t.Errorf("DoH extensions = %v, want %v", got.extensions, want.extensions)
	}
	if !slices.Equal(got.groups, want.groups) {
		t.Errorf("DoH supported_groups = %x, want %x", got.groups, want.groups)
	}
	if !slices.Equal(got.keyShareGroups, want.keyShareGroups) || !slices.Equal(got.keyShareLens, want.keyShareLens) {
		t.Errorf("DoH key_share = %x (lens=%v), want %x (lens=%v)",
			got.keyShareGroups, got.keyShareLens, want.keyShareGroups, want.keyShareLens)
	}
	if !slices.Equal(got.alpn, want.alpn) {
		t.Errorf("DoH ALPN = %q, want %q", got.alpn, want.alpn)
	}
}
