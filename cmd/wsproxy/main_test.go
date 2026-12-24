package main

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"93.184.215.14": true, "2606:4700::6810:84e5": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.1.1": false, "172.20.0.1": false,
		"169.254.169.254": false, "100.64.1.1": false, "0.0.0.0": false, "224.0.0.1": false,
		"255.255.255.255": false, "::1": false, "::": false, "fe80::1": false, "fd00::1": false,
		"::ffff:127.0.0.1": false, "::ffff:8.8.8.8": true, "64:ff9b::a00:1": false, "64:ff9b::808:808": true,
		"2002:a00:1::": false,
	} {
		if got := public(netip.MustParseAddr(s)); got != want {
			t.Errorf("public(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestValidToken(t *testing.T) {
	for s, want := range map[string]bool{"abc": true, "A-b_9": true, "": false, "a b": false, "a.b": false,
		strings.Repeat("x", 129): false} {
		if validToken(s) != want {
			t.Errorf("validToken(%q) != %v", s, want)
		}
	}
}

func TestTarget(t *testing.T) {
	for q, ok := range map[string]bool{
		"host=example.org&port=443": true, "host=example.org&port=80": true, "host=%5B2001:db8::1%5D&port=443": true,
		"host=example.org&port=22": false, "host=example.org": false, "host=&port=443": false,
		"host=a/b&port=443": false, "host=a@b&port=443": false,
	} {
		r := httptest.NewRequest("GET", "/dial?"+q, nil)
		if _, _, err := target(r); (err == nil) != ok {
			t.Errorf("target(%s): %v", q, err)
		}
	}
}

func TestHandshake(t *testing.T) {
	r := &relay{token: "secret", origins: map[string]bool{"http://good.test": true}}
	mux := http.NewServeMux()
	mux.Handle("/dial", websocket.Server{Handshake: r.handshake, Handler: r.serve})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/dial?"
	dial := func(q, proto, origin string) (*websocket.Conn, error) {
		cfg, err := websocket.NewConfig(wsURL+q, origin)
		if err != nil {
			t.Fatal(err)
		}
		if proto != "" {
			cfg.Protocol = []string{proto}
		}
		return websocket.DialConfig(cfg)
	}
	for _, c := range []struct{ q, proto, origin string }{
		{"host=example.org&port=443", "", "http://good.test"},           // no token
		{"host=example.org&port=443", "bgo.wrong", "http://good.test"},  // bad token
		{"host=example.org&port=443", "bgo.secret", "http://evil.test"}, // origin
	} {
		if ws, err := dial(c.q, c.proto, c.origin); err == nil {
			ws.Close()
			t.Errorf("%+v: handshake accepted", c)
		}
	}
	// accepted, but the relay refuses the target: it says why (status
	// message, then a close frame with code and reason)
	for q, want := range map[string]string{
		"host=127.0.0.1&port=443":  "err 4003 relay: address 127.0.0.1 not allowed",
		"host=example.org&port=22": "err 4003 relay: port \"22\" not allowed",
		"host=a/b&port=443":        "err 4003 relay: bad host name",
	} {
		ws, err := dial(q, "bgo.secret", "http://good.test")
		if err != nil {
			t.Fatalf("%s: handshake: %v", q, err)
		}
		if got := ws.Config().Protocol; len(got) != 1 || got[0] != "bgo.secret" {
			t.Errorf("protocol %v", got)
		}
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		var msg string
		if err := websocket.Message.Receive(ws, &msg); err != nil || !strings.HasPrefix(msg, want) {
			t.Errorf("%s: status %q (%v), want %q...", q, msg, err, want)
		}
		if err := websocket.Message.Receive(ws, &msg); err != io.EOF {
			t.Errorf("%s: after the status: %v, want EOF (close)", q, err)
		}
		ws.Close()
	}
}

// fakeDNS answers A queries with ip (rcode 0) or every query with rcode;
// it counts the queries it got.
func fakeDNS(t *testing.T, rcode byte, ip [4]byte) (addr string, queries *atomic.Int32) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	queries = new(atomic.Int32)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := buf[:n]
			if n < 12 {
				continue
			}
			queries.Add(1)
			i := 12
			for i < n && q[i] != 0 {
				i += int(q[i]) + 1
			}
			if i+5 > n {
				continue
			}
			qend := i + 5
			qtype := binary.BigEndian.Uint16(q[i+1:])
			resp := append([]byte{}, q[:qend]...)
			resp[2] = 0x80 | q[2]&0x01 // QR, RD copied
			resp[3] = 0x80 | rcode     // RA, rcode
			binary.BigEndian.PutUint16(resp[4:], 1)
			binary.BigEndian.PutUint16(resp[6:], 0)
			binary.BigEndian.PutUint16(resp[8:], 0)
			binary.BigEndian.PutUint16(resp[10:], 0)
			if rcode == 0 && qtype == 1 {
				binary.BigEndian.PutUint16(resp[6:], 1)
				resp = append(resp, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
				resp = append(resp, ip[:]...)
			}
			pc.WriteTo(resp, from)
		}
	}()
	return pc.LocalAddr().String(), queries
}

func TestDNSServerUsed(t *testing.T) {
	addr, queries := fakeDNS(t, 0, [4]byte{93, 184, 215, 14})
	r := &relay{}
	r.setDNS(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ips, err := r.resolver.LookupNetIP(ctx, "ip4", "relay-test.invalid")
	if err != nil || len(ips) != 1 || ips[0] != netip.MustParseAddr("93.184.215.14") || queries.Load() == 0 {
		t.Fatalf("lookup through -dns %s: %v %v (%d queries)", addr, ips, err, queries.Load())
	}
}

func TestDNSFailureNamesServer(t *testing.T) {
	addr, _ := fakeDNS(t, 2, [4]byte{}) // SERVFAIL
	r := &relay{}
	r.setDNS(addr)
	_, code, reason := r.dial("relay-test.invalid", "443")
	if code != codeDNS || !strings.Contains(reason, "DNS server "+addr) || !strings.Contains(reason, "relay-test.invalid") {
		t.Errorf("code %d reason %q", code, reason)
	}
	addr3, _ := fakeDNS(t, 3, [4]byte{}) // NXDOMAIN
	r.setDNS(addr3)
	if _, code, reason := r.dial("relay-test.invalid", "443"); code != codeNoHost || !strings.Contains(reason, "no such host") || !strings.Contains(reason, addr3) {
		t.Errorf("nxdomain: code %d reason %q", code, reason)
	}
	// the address rules, after resolution
	addrL, _ := fakeDNS(t, 0, [4]byte{127, 0, 0, 1})
	r.setDNS(addrL)
	if _, code, reason := r.dial("relay-test.invalid", "443"); code != codeForbidden || !strings.Contains(reason, "127.0.0.1 not allowed") {
		t.Errorf("loopback: code %d reason %q", code, reason)
	}
}
