package pc_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/turnd"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/pc"
)

// connectProxy is a loopback HTTP CONNECT proxy recording its targets.
type connectProxy struct {
	ln      net.Listener
	mu      sync.Mutex
	targets []string
}

func startConnectProxy(t *testing.T) *connectProxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback TCP: %v", err)
	}
	p := &connectProxy{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				p.mu.Lock()
				p.targets = append(p.targets, req.Host)
				p.mu.Unlock()
				up, err := net.Dial("tcp", req.Host)
				if err != nil {
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer up.Close()
				io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(c, up)
			}()
		}
	}()
	return p
}

// udpCounter counts the UDP sockets a Net opens.
type udpCounter struct {
	rtc.Net
	mu  sync.Mutex
	udp int
}

func (n *udpCounter) ListenUDP(l netip.AddrPort) (rtc.PacketConn, error) {
	n.mu.Lock()
	n.udp++
	n.mu.Unlock()
	return n.Net.ListenUDP(l)
}

// TestProxiedOnlyTURNThroughProxy (MR-1, end to end): a peer connection
// under ProxiedOnly (a proxy configured) reaches its page-chosen TURN/TCP
// server only through the user's HTTP proxy: the proxy gets the CONNECT,
// the browser's dialer connects to nothing but the proxy, no UDP socket
// is opened, and ICE connects over the relayed candidate.
func TestProxiedOnlyTURNThroughProxy(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	lo := netip.MustParseAddr("127.0.0.1")
	srv, err := turnd.New(turnd.Config{Users: map[string]string{"u": "pw"}, RelayNet: turnd.SystemRelayNet{}, RelayIP: lo})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback TCP: %v", err)
	}
	srv.ServeTCP(tl)
	turnAddr := tl.Addr().String()
	proxy := startConnectProxy(t)

	var mu sync.Mutex
	var dialed []string
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	proxyFor := func(netip.AddrPort) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: proxy.ln.Addr().String()}, nil
	}
	an := &udpCounter{Net: pc.ProxiedNetForTest(dial, proxyFor)}

	loop := make(pageLoop, 1024)
	mk := func(n rtc.Net, pol rtc.Policy, servers []ice.Server) *rtPeer {
		env := &pc.Env{Net: n, Clock: rtc.SystemClock, Post: loop.post, Policy: func() rtc.Policy { return pol }}
		p, err := pc.New(env, pc.Configuration{ICEServers: servers, Certificates: []*dtls.Certificate{testCert()}})
		if err != nil {
			t.Fatal(err)
		}
		r := &rtPeer{PeerConnection: p}
		p.SetObserver(r)
		return r
	}
	a := mk(an, rtc.Policy{IPHandling: rtc.ProxiedOnly, AllowLoopback: true},
		[]ice.Server{{URLs: []string{"turn:" + turnAddr + "?transport=tcp"}, Username: "u", Credential: "pw"}})
	b := mk(pc.SystemNet(), rtc.Policy{IPHandling: rtc.AllInterfaces, AllowLoopback: true}, nil)
	defer a.Close()
	defer b.Close()
	a.other, b.other = b, a
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "relay", Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	ao := &dcObs{}
	dc.SetObserver(ao)
	var offer, answer string
	step := func(what string, start func(done func(error))) {
		t.Helper()
		var opErr error
		finished := false
		start(func(e error) { opErr, finished = e, true })
		loop.until(t, 5*time.Second, what, func() bool { return finished })
		if opErr != nil {
			t.Fatalf("%s: %v", what, opErr)
		}
	}
	step("createOffer", func(done func(error)) {
		a.CreateOffer(pc.OfferOptions{}, func(s string, e error) { offer = s; done(e) })
	})
	step("a.SLD", func(done func(error)) { a.SetLocalDescription("offer", offer, done) })
	step("b.SRD", func(done func(error)) { b.SetRemoteDescription("offer", offer, done) })
	step("createAnswer", func(done func(error)) { b.CreateAnswer(func(s string, e error) { answer = s; done(e) }) })
	step("b.SLD", func(done func(error)) { b.SetLocalDescription("answer", answer, done) })
	step("a.SRD", func(done func(error)) { a.SetRemoteDescription("answer", answer, done) })
	a.flush()
	b.flush()
	// ICE, DTLS and SCTP over the relay (through the tunnel). turnd relays
	// from 127.0.0.1 while b also has LAN host candidates: b must not
	// answer checks on its LAN bases from the loopback relay, or a
	// nominates a pair b never accepts and DTLS stalls after ICE.
	if !waitLoop(loop, 15*time.Second, func() bool {
		return ao.open && a.Snapshot().Connection == "connected" && b.Snapshot().Connection == "connected"
	}) {
		var sdp string
		if ld := a.Snapshot().LocalDescription(); ld != nil {
			sdp = ld.SDP
		}
		mu.Lock()
		proxy.mu.Lock()
		t.Fatalf("not connected over the relay: ICE %s/%s, connection %s/%s, channel open %v; dials %v; CONNECT %v; turnd %+v; a's SDP:\n%s",
			a.Snapshot().ICEConnection, b.Snapshot().ICEConnection, a.Snapshot().Connection, b.Snapshot().Connection,
			ao.open, dialed, proxy.targets, srv.Stats(), sdp)
	}
	mu.Lock()
	d := append([]string(nil), dialed...)
	mu.Unlock()
	proxy.mu.Lock()
	targets := append([]string(nil), proxy.targets...)
	proxy.mu.Unlock()
	if len(d) == 0 {
		t.Fatal("no dial at all")
	}
	for _, x := range d {
		if x != proxy.ln.Addr().String() {
			t.Errorf("direct dial to %s (only the proxy may be dialed)", x)
		}
	}
	if len(targets) == 0 || targets[0] != turnAddr {
		t.Errorf("proxy CONNECT targets %v, want %s", targets, turnAddr)
	}
	if st := srv.Stats(); st.RelayedToPeer == 0 || st.RelayedToClient == 0 {
		t.Errorf("nothing relayed: %+v", st)
	}
	an.mu.Lock()
	udp := an.udp
	an.mu.Unlock()
	if udp != 0 {
		t.Errorf("%d UDP sockets opened under ProxiedOnly", udp)
	}
}

// waitLoop runs page tasks until cond holds (true) or d passes (false).
func waitLoop(l pageLoop, d time.Duration, cond func() bool) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for !cond() {
		select {
		case fn := <-l:
			fn()
		case <-deadline.C:
			return false
		}
	}
	return true
}
