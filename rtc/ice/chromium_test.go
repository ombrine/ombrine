package ice

// Chromium interop through the signal test pages (design d.2 item 3). Runs
// only when BROWSERGO_CHROMIUM names a Chromium binary (lab hosts):
//
//	BROWSERGO_CHROMIUM=/usr/bin/chromium go test ./rtc/ice -run Chromium -v
//
// Our side is an ICE-only peer: it answers (or offers) with a hand-made
// SDP whose DTLS fingerprint is random, so Chromium completes ICE
// (iceConnectionState "connected") and then starts a DTLS handshake that
// cannot finish. The test checks our agent selected a pair, that
// Chromium's report shows ICE connected with the same pair types, and
// that Chromium's DTLS ClientHello arrived through Agent.Receive (the data
// path works in the direction Chromium sends).

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/internal/rtctest/signal"
	"browser/internal/rtctest/turnd"
	"browser/rtc"
	"browser/rtc/mdns"
)

// realNet is a test-only rtc.Net over the host's sockets (LEAD's
// production netreal.go adds the policy checks).
type realNet struct {
	loopback bool
	roots    *x509.CertPool // TLS trust (test CA); nil = system roots
}

func (n realNet) Interfaces() ([]rtc.Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []rtc.Interface
	def := false
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || (ifc.Flags&net.FlagLoopback != 0 && !n.loopback) {
			continue
		}
		addrs, _ := ifc.Addrs()
		ri := rtc.Interface{Name: ifc.Name, Kind: rtc.NetEthernet}
		if ifc.Flags&net.FlagLoopback != 0 {
			ri.Kind = rtc.NetLoopback
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				ri.Addrs = append(ri.Addrs, p)
				if !def && p.Addr().Is4() && !p.Addr().IsLoopback() {
					ri.Default, def = true, true
				}
			}
		}
		if len(ri.Addrs) > 0 {
			if ri.Default {
				out = append([]rtc.Interface{ri}, out...)
			} else {
				out = append(out, ri)
			}
		}
	}
	return out, nil
}

type realPC struct{ *net.UDPConn }

func (c realPC) ReadFrom(p []byte) (int, netip.AddrPort, error) {
	n, from, err := c.UDPConn.ReadFromUDPAddrPort(p)
	if err != nil && errors.Is(err, net.ErrClosed) {
		err = rtc.ErrClosed
	}
	return n, from, err
}
func (c realPC) WriteTo(p []byte, to netip.AddrPort) (int, error) {
	n, err := c.UDPConn.WriteToUDPAddrPort(p, to)
	if err != nil {
		return len(p), nil // never blocks; dropped
	}
	return n, nil
}
func (c realPC) LocalAddr() netip.AddrPort {
	return c.UDPConn.LocalAddr().(*net.UDPAddr).AddrPort()
}

func (n realNet) ListenUDP(l netip.AddrPort) (rtc.PacketConn, error) {
	c, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(l))
	if err != nil {
		return nil, err
	}
	return realPC{c}, nil
}

func (n realNet) DialTCP(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", remote.String())
}

func (n realNet) DialTLS(ctx context.Context, remote netip.AddrPort, name string) (net.Conn, error) {
	d := tls.Dialer{Config: &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12, RootCAs: n.roots}}
	return d.DialContext(ctx, "tcp", remote.String())
}

func (n realNet) ListenMulticast(g netip.AddrPort, ifs []string) (mdns.MulticastConn, error) {
	return mdns.SystemMulticast().ListenMulticast(g, ifs)
}

func (n realNet) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

type sigMsg struct {
	To   string          `json:"to,omitempty"`
	From string          `json:"from,omitempty"`
	Type string          `json:"type"`
	Self string          `json:"self,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type sdpDesc struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

type iceCandJSON struct {
	Candidate     string `json:"candidate"`
	SDPMid        string `json:"sdpMid"`
	SDPMLineIndex int    `json:"sdpMLineIndex"`
	Ufrag         string `json:"usernameFragment,omitempty"`
}

// offerInfo is what the ICE-only peer needs from a Chromium offer/answer.
type offerInfo struct {
	ufrag, pwd string
	sections   []string // raw m-line blocks
	mids       []string
}

func parseSDP(s string) offerInfo {
	var oi offerInfo
	var cur []string
	flush := func() {
		if cur != nil {
			oi.sections = append(oi.sections, strings.Join(cur, "\r\n"))
		}
	}
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "m="):
			flush()
			cur = []string{l}
		case cur != nil:
			cur = append(cur, l)
		}
		if v, ok := strings.CutPrefix(l, "a=ice-ufrag:"); ok && oi.ufrag == "" {
			oi.ufrag = v
		}
		if v, ok := strings.CutPrefix(l, "a=ice-pwd:"); ok && oi.pwd == "" {
			oi.pwd = v
		}
		if v, ok := strings.CutPrefix(l, "a=mid:"); ok {
			oi.mids = append(oi.mids, v)
		}
	}
	flush()
	return oi
}

func randomFingerprint() string {
	var b [32]byte
	rand.Read(b[:])
	h := strings.ToUpper(hex.EncodeToString(b[:]))
	var parts []string
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// answerSDP answers every m-section of offer: media inactive with its first
// payload type, the data channel section accepted; BUNDLE on all.
func answerSDP(offer offerInfo, ufrag, pwd, fp, setup string) string {
	var b strings.Builder
	b.WriteString("v=0\r\no=- 4611731400430051336 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n")
	b.WriteString("a=group:BUNDLE " + strings.Join(offer.mids, " ") + "\r\n")
	b.WriteString("a=msid-semantic: WMS\r\n")
	for i, sec := range offer.sections {
		lines := strings.Split(sec, "\r\n")
		f := strings.Fields(lines[0])
		mid := offer.mids[i]
		if f[0] == "m=application" {
			b.WriteString("m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\nc=IN IP4 0.0.0.0\r\n")
		} else {
			pt := f[3]
			fmt.Fprintf(&b, "%s 9 %s %s\r\nc=IN IP4 0.0.0.0\r\na=rtcp-mux\r\n", f[0], f[2], pt)
			for _, l := range lines {
				if strings.HasPrefix(l, "a=rtpmap:"+pt+" ") {
					b.WriteString(l + "\r\n")
				}
			}
			b.WriteString("a=inactive\r\n")
		}
		fmt.Fprintf(&b, "a=ice-ufrag:%s\r\na=ice-pwd:%s\r\na=ice-options:trickle\r\na=fingerprint:sha-256 %s\r\na=setup:%s\r\na=mid:%s\r\n", ufrag, pwd, fp, setup, mid)
		if f[0] == "m=application" {
			b.WriteString("a=sctp-port:5000\r\na=max-message-size:262144\r\n")
		}
	}
	return b.String()
}

func offerSDP(ufrag, pwd, fp string) string {
	return "v=0\r\no=- 4611731400430051337 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=group:BUNDLE 0\r\na=msid-semantic: WMS\r\n" +
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\nc=IN IP4 0.0.0.0\r\n" +
		"a=ice-ufrag:" + ufrag + "\r\na=ice-pwd:" + pwd + "\r\na=ice-options:trickle\r\n" +
		"a=fingerprint:sha-256 " + fp + "\r\na=setup:actpass\r\na=mid:0\r\na=sctp-port:5000\r\na=max-message-size:262144\r\n"
}

type chromeReport struct {
	ICEConnectionState string `json:"iceConnectionState"`
	SelectedPair       *struct {
		State    string `json:"state"`
		Local    string `json:"local"`
		Remote   string `json:"remote"`
		Protocol string `json:"protocol"`
	} `json:"selectedPair"`
}

func TestChromiumInterop(t *testing.T) {
	bin := os.Getenv("BROWSERGO_CHROMIUM")
	if bin == "" {
		t.Skip("set BROWSERGO_CHROMIUM to a Chromium binary")
	}
	for _, tc := range []struct {
		name     string
		weOffer  bool
		mdnsHide bool   // Chromium hides its addresses (default) and we publish mDNS names
		relay    string // we use only a relay: turnd in-process, "udp", "tcp" or "tls"
	}{
		{"chromium-offers", false, false, ""},
		{"we-offer", true, false, ""},
		{"chromium-offers-mdns", false, true, ""},
		{"we-offer-mdns", true, true, ""},
		{"chromium-offers-relay-udp", false, false, "udp"},
		{"we-offer-relay-tcp", true, false, "tcp"},
		{"chromium-offers-relay-tls", false, true, "tls"},
	} {
		t.Run(tc.name, func(t *testing.T) { chromiumCall(t, bin, tc.weOffer, tc.mdnsHide, tc.relay) })
	}
}

// startTurnd runs turnd on the host's first non-loopback IPv4 address
// (real sockets) and returns the ICE server for transport tr.
func startTurnd(t *testing.T, tr string) (Server, *x509.CertPool) {
	t.Helper()
	var ip netip.Addr
	ifs, _ := realNet{}.Interfaces()
	for _, i := range ifs {
		for _, a := range i.Addrs {
			if a.Addr().Is4() && !ip.IsValid() {
				ip = a.Addr()
			}
		}
	}
	if !ip.IsValid() {
		t.Skip("no IPv4 interface for turnd")
	}
	ca, err := turnd.NewTestCA("turn.test", ip.String())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := turnd.New(turnd.Config{Users: map[string]string{"user": "pass"}, RelayNet: turnd.SystemRelayNet{},
		RelayIP: ip, TLS: ca.ServerConfig()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		t.Logf("turnd: %d allocations created, %d relayed to peer, %d to client", srv.Stats().AllocsCreated,
			srv.Stats().RelayedToPeer, srv.Stats().RelayedToClient)
		srv.Close()
	})
	var url string
	switch tr {
	case "udp":
		c, err := turnd.ListenUDP(netip.AddrPortFrom(ip, 0))
		if err != nil {
			t.Fatal(err)
		}
		srv.ServeUDP(c)
		url = "turn:" + c.LocalAddr().String()
	default:
		l, err := net.Listen("tcp", netip.AddrPortFrom(ip, 0).String())
		if err != nil {
			t.Fatal(err)
		}
		if tr == "tls" {
			srv.ServeTLS(l)
			// The name resolves through realNet.Resolve: use the
			// address literal and check the certificate for it.
			url = "turns:" + l.Addr().String() + "?transport=tcp"
		} else {
			srv.ServeTCP(l)
			url = "turn:" + l.Addr().String() + "?transport=tcp"
		}
	}
	return Server{URLs: []string{url}, Username: "user", Credential: "pass"}, ca.Pool
}

func chromiumCall(t *testing.T, bin string, weOffer, mdnsMode bool, relay string) {
	srv := signal.New(signal.Config{})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go hs.Serve(lis)
	defer hs.Close()
	base := "http://" + lis.Addr().String()
	room := fmt.Sprintf("ice%d", time.Now().UnixNano()%1e9)
	me, chrome := "zzzgo", "mmmchrome"
	if weOffer {
		me = "aaago" // Chromium (larger id) is the polite side and accepts our offer
	}

	var mconn *mdns.Conn
	if mdnsMode {
		mconn, err = mdns.Open(realNet{}, mdns.LimitsFrom(rtc.Limits{}))
		if err != nil {
			t.Skipf("mDNS unavailable: %v", err)
		}
		defer mconn.Close()
	}

	ws, err := websocket.Dial("ws://"+lis.Addr().String()+"/ws?room="+room+"&peer="+me, "", base)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	in := make(chan sigMsg, 64)
	go func() {
		for {
			var m sigMsg
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				close(in)
				return
			}
			in <- m
		}
	}()

	// Not t.TempDir: Chromium's helper processes may still write there
	// when the test ends; the directory is left for inspection.
	dir, err := os.MkdirTemp("", "ice-chromium-")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--headless=new", "--user-data-dir=" + dir, "--no-first-run", "--disable-gpu",
		"--use-fake-device-for-media-stream", "--autoplay-policy=no-user-gesture-required"}
	if mdnsMode {
		// Without capture permission Chromium publishes mDNS names
		// (the fake-UI switch counts as a granted permission).
		args = append(args, "--enable-features=WebRtcHideLocalIpsWithMdns")
	} else {
		args = append(args, "--use-fake-ui-for-media-stream")
		args = append(args, "--disable-features=WebRtcHideLocalIpsWithMdns")
	}
	args = append(args, base+"/call.html?room="+room+"&peer="+chrome+"&report=1&audio=0&video=0&dc=1")
	cmd := exec.Command(bin, args...)
	logf, _ := os.Create(dir + "/chromium.log")
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()

	wake := make(chan struct{}, 1)
	ufrag, pwd := "goic", "gopeericepasswordgopeer1"
	pol := rtc.Policy{IPHandling: rtc.AllInterfaces, MDNSHost: mdnsMode}
	var servers []Server
	rn := realNet{}
	if relay != "" {
		srv, roots := startTurnd(t, relay)
		servers, rn.roots = []Server{srv}, roots
		pol.RelayOnly = true
	}
	ag, err := NewAgent(Config{
		Controlling: weOffer, Ufrag: ufrag, Pwd: pwd, Net: rn, Clock: rtc.SystemClock, MDNS: mconn,
		Servers: servers, Policy: pol,
		Wake: func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	fp := randomFingerprint()
	sendMsg := func(typ string, data any) {
		raw, _ := json.Marshal(data)
		websocket.JSON.Send(ws, sigMsg{To: chrome, Type: typ, Data: raw})
	}
	offered, gathered := false, false
	gotHello := false
	var sel *Event
	var ourCands []string
	deadline := time.Now().Add(45 * time.Second)
	reportOK := false
	var rep chromeReport
	lastReport := time.Time{}
	for time.Now().Before(deadline) {
		next := ag.Poll(time.Now())
		for _, ev := range ag.Events() {
			switch ev.Kind {
			case EventLocalCandidate:
				if ev.Candidate == nil {
					sendMsg("candidate", nil)
					continue
				}
				s := ev.Candidate.String()
				ourCands = append(ourCands, s)
				sendMsg("candidate", iceCandJSON{Candidate: s, SDPMid: "0", SDPMLineIndex: 0, Ufrag: ufrag})
			case EventSelectedPair:
				e := ev
				sel = &e
				t.Logf("selected %s <-> %s", ev.Local.String(), ev.Remote.String())
			case EventConnectionState:
				t.Logf("ice state %v", ev.Connection)
			case EventWarning:
				t.Logf("warning: %s", ev.Message)
			}
		}
		for {
			b, ok := ag.Receive()
			if !ok {
				break
			}
			if b.Len() > 13 && b.Bytes()[0] == 22 && b.Bytes()[13] == 1 {
				gotHello = true // DTLS handshake record, ClientHello
			}
			b.Release()
		}
		if sel != nil && gotHello && time.Since(lastReport) > 500*time.Millisecond {
			lastReport = time.Now()
			rep, reportOK = fetchReport(base, room, chrome, me)
			if reportOK && (rep.ICEConnectionState == "connected" || rep.ICEConnectionState == "completed") && rep.SelectedPair != nil {
				break
			}
		}
		wait := 200 * time.Millisecond
		if !next.IsZero() {
			if d := time.Until(next); d < wait {
				wait = max(d, 0)
			}
		}
		select {
		case <-wake:
		case <-time.After(wait):
		case m, ok := <-in:
			if !ok {
				t.Fatal("signaling closed")
			}
			switch m.Type {
			case "peers", "join":
				if weOffer && !offered {
					offered = true
					sendMsg("description", sdpDesc{Type: "offer", SDP: offerSDP(ufrag, pwd, fp)})
					if !gathered {
						gathered = true
						ag.Gather()
					}
				}
			case "description":
				var d sdpDesc
				json.Unmarshal(m.Data, &d)
				oi := parseSDP(d.SDP)
				if d.Type == "offer" {
					if weOffer && !gathered {
						continue
					}
					ag.SetRemote(oi.ufrag, oi.pwd, strings.Contains(d.SDP, "a=ice-lite"))
					sendMsg("description", sdpDesc{Type: "answer", SDP: answerSDP(oi, ufrag, pwd, fp, "passive")})
					// Re-send our candidates for the (re)negotiated session.
					for _, s := range ourCands {
						sendMsg("candidate", iceCandJSON{Candidate: s, SDPMid: oi.mids[0], SDPMLineIndex: 0, Ufrag: ufrag})
					}
				} else {
					ag.SetRemote(oi.ufrag, oi.pwd, false)
				}
				if !gathered {
					gathered = true
					ag.Gather()
				}
			case "candidate":
				var c iceCandJSON
				if len(m.Data) == 0 || string(m.Data) == "null" || json.Unmarshal(m.Data, &c) != nil || c.Candidate == "" {
					continue
				}
				cand, err := ParseCandidate(c.Candidate)
				if err != nil {
					t.Logf("chromium candidate %q: %v", c.Candidate, err)
					continue
				}
				if c.Ufrag != "" && cand.Ufrag == "" {
					cand.Ufrag = c.Ufrag
				}
				if err := ag.AddRemoteCandidate(cand); err != nil {
					t.Logf("AddRemoteCandidate(%s): %v", c.Candidate, err)
				}
			}
		}
	}
	st := ag.Stats()
	t.Logf("our candidates: %v", ourCands)
	for _, r := range st.Remote {
		t.Logf("remote candidate: %s", r.String())
	}
	if sel == nil {
		t.Fatalf("no selected pair (state %v)", ag.State())
	}
	if !gotHello {
		t.Fatalf("no DTLS ClientHello from Chromium through Receive")
	}
	if !reportOK || rep.SelectedPair == nil {
		t.Fatalf("Chromium report: %+v (ok %v)", rep, reportOK)
	}
	t.Logf("chromium: ice %s, pair %s/%s %s", rep.ICEConnectionState, rep.SelectedPair.Local, rep.SelectedPair.Remote, rep.SelectedPair.Protocol)
	if relay != "" {
		if rep.SelectedPair.Remote != "relay" || st.Selected < 0 || st.Pairs[st.Selected].Local.Type != Relay {
			t.Errorf("relay mode: Chromium pair %s/%s", rep.SelectedPair.Local, rep.SelectedPair.Remote)
		}
		for _, s := range ourCands {
			if !strings.Contains(s, " typ relay") {
				t.Errorf("relay mode: candidate %s", s)
			}
		}
	}
	if mdnsMode {
		mdnsRemote := false
		for _, r := range st.Remote {
			mdnsRemote = mdnsRemote || r.Host != ""
		}
		if !mdnsRemote {
			t.Errorf("Chromium sent no mDNS candidate")
		}
		for _, s := range ourCands {
			if strings.Contains(s, " typ host") && !strings.Contains(s, ".local ") {
				t.Errorf("host candidate with an address in mDNS mode: %s", s)
			}
		}
	}
}

func fetchReport(base, room, chrome, me string) (chromeReport, bool) {
	var rep chromeReport
	resp, err := http.Get(base + "/report?room=" + room)
	if err != nil {
		return rep, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var all map[string]json.RawMessage
	if json.Unmarshal(body, &all) != nil {
		return rep, false
	}
	var page struct {
		Conns map[string]chromeReport `json:"conns"`
	}
	if json.Unmarshal(all[chrome], &page) != nil {
		return rep, false
	}
	rep, ok := page.Conns[me]
	if !ok {
		return rep, false
	}
	return rep, true
}
