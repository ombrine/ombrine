package turnd

import (
	"crypto/md5"
	"crypto/tls"
	"net"
	"net/netip"
	"testing"
	"time"
)

// TestRealSockets runs the server on loopback sockets (the adapters used
// by the lab binary): Binding over UDP and TLS, then a relayed exchange.
func TestRealSockets(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	ca, err := NewTestCA("127.0.0.1", "turn.test")
	if err != nil {
		t.Fatal(err)
	}
	lo := netip.MustParseAddr("127.0.0.1")
	srv, err := New(Config{Users: map[string]string{"alice": "secret"}, RelayNet: SystemRelayNet{}, RelayIP: lo, TLS: ca.ServerConfig()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	pc, err := ListenUDP(netip.AddrPortFrom(lo, 0))
	if err != nil {
		t.Skipf("no loopback UDP: %v", err)
	}
	srv.ServeUDP(pc)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback TCP: %v", err)
	}
	srv.ServeTLS(ln)

	cli, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	deadline := time.Now().Add(5 * time.Second)
	cli.SetDeadline(deadline)
	peer.SetDeadline(deadline)
	buf := make([]byte, 2048)
	seq := byte(0)
	rt := func(b *builder) *message {
		t.Helper()
		if _, err := cli.WriteToUDPAddrPort(b.bytes(), pc.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		for {
			n, _, err := cli.ReadFromUDPAddrPort(buf)
			if err != nil {
				t.Fatal(err)
			}
			m, err := parseMessage(append([]byte(nil), buf[:n]...))
			if err == nil && m.tid == b.tid() {
				return m
			}
		}
	}
	nb := func(method uint16, class uint8) *builder {
		seq++
		return newBuilder(method, class, [12]byte{11: seq})
	}
	if m := rt(nb(methodBinding, classRequest)); m.class != classSuccess {
		t.Fatal("binding")
	}
	b := nb(methodAllocate, classRequest)
	transportAttr(b)
	m := rt(b)
	realm, _ := m.get(attrRealm)
	nonce, _ := m.get(attrNonce)
	key := md5.Sum([]byte("alice:" + string(realm) + ":secret"))
	auth := func(b *builder) *builder {
		b.add(attrUsername, []byte("alice"))
		b.add(attrRealm, realm)
		b.add(attrNonce, nonce)
		b.addIntegrity(key[:])
		return b
	}
	b = nb(methodAllocate, classRequest)
	transportAttr(b)
	m = rt(auth(b))
	if m.class != classSuccess || !m.checkIntegrity(key[:]) {
		t.Fatalf("allocate: %d", errCode(m))
	}
	v, _ := m.get(attrXORRelayedAddress)
	relay, _ := parseXORAddr(v, m.tid)
	peerAP := peer.LocalAddr().(*net.UDPAddr).AddrPort()
	b = nb(methodCreatePermission, classRequest)
	b.addXORAddr(attrXORPeerAddress, peerAP)
	if m := rt(auth(b)); m.class != classSuccess {
		t.Fatalf("permission: %d", errCode(m))
	}
	b = nb(methodSend, classIndication)
	b.addXORAddr(attrXORPeerAddress, peerAP)
	b.add(attrData, []byte("over loopback"))
	cli.WriteToUDPAddrPort(b.bytes(), pc.LocalAddr())
	n, from, err := peer.ReadFromUDPAddrPort(buf)
	if err != nil || string(buf[:n]) != "over loopback" || from != relay {
		t.Fatalf("peer got %q from %v (relay %v): %v", buf[:n], from, relay, err)
	}
	peer.WriteToUDPAddrPort([]byte("back"), relay)
	n, _, err = cli.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatal(err)
	}
	if dm, err := parseMessage(buf[:n]); err != nil || dm.method != methodData {
		t.Fatalf("data indication: %v", err)
	} else if d, _ := dm.get(attrData); string(d) != "back" {
		t.Fatalf("data %q", d)
	}

	// TLS Binding, verifying the test CA.
	tc, err := tls.Dial("tcp", ln.Addr().String(), ca.ClientConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	tc.SetDeadline(deadline)
	bb := nb(methodBinding, classRequest)
	tc.Write(bb.bytes())
	fr := newFramer(4096)
	var got *message
	for got == nil {
		n, err := tc.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		fr.push(buf[:n], func(f []byte) { got, _ = parseMessage(append([]byte(nil), f...)) })
	}
	if got.class != classSuccess || got.tid != bb.tid() {
		t.Fatal("TLS binding")
	}
}
