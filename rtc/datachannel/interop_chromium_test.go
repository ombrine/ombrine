//go:build interop

// Interop with Chromium's data channels (dcSCTP) over our real DTLS, SCTP
// and DCEP stack. A minimal ICE-lite peer written here answers Chromium's
// offer on a loopback UDP socket; Chromium is driven over DevTools
// (internal/rtctest/chromium) on a page this test serves. Lab only:
//
//	go test -tags interop -run Chromium -v ./rtc/datachannel
//
// SCTP_RECORD_DIR=dir saves the first SCTP packets Chromium sent (for the
// recorded-packet parser tests of rtc/sctp).
package datachannel_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/chromium"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/sctp"
)

const interopPage = `<!doctype html><meta charset=utf-8><title>dc interop</title><script>
const S = {chans: {}, pc: null, state: 'new'};
function track(dc) {
  const c = {dc, n: 0, bytes: 0, strings: 0, binaries: 0, empties: 0, bad: 0, nextSeq: 0, msgs: [], open: false, closed: false,
    lowEvents: 0, echo: dc.label.startsWith('echo') || dc.label === 'neg', check: dc.label.startsWith('bulk')};
  S.chans[dc.label] = c;
  dc.binaryType = 'arraybuffer';
  dc.onopen = () => { c.open = true; };
  dc.onclose = () => { c.closed = true; };
  dc.onbufferedamountlow = () => { c.lowEvents++; };
  dc.onmessage = (e) => {
    c.n++;
    if (typeof e.data === 'string') {
      c.strings++; c.bytes += e.data.length; if (e.data.length === 0) c.empties++;
      if (c.msgs.length < 64) c.msgs.push({t: 's', v: e.data.slice(0, 64), len: e.data.length});
    } else {
      const u = new Uint8Array(e.data);
      c.binaries++; c.bytes += u.length; if (u.length === 0) c.empties++;
      if (c.check) {
        const s = ((u[0] << 24) | (u[1] << 16) | (u[2] << 8) | u[3]) >>> 0;
        if (s !== c.nextSeq) c.bad++;
        c.nextSeq = s + 1;
        for (let j = 4; j < u.length; j += 997) if (u[j] !== ((s + j) & 255)) { c.bad++; break; }
      } else if (c.msgs.length < 64) c.msgs.push({t: 'b', len: u.length, head: Array.from(u.slice(0, 8))});
    }
    if (c.echo) c.dc.send(e.data);
  };
  return c;
}
async function offer(chans) {
  S.pc = new RTCPeerConnection();
  S.pc.ondatachannel = (e) => track(e.channel);
  S.pc.onconnectionstatechange = () => { S.state = S.pc.connectionState; };
  for (const d of chans) track(S.pc.createDataChannel(d.label, d.init));
  await S.pc.setLocalDescription(await S.pc.createOffer());
  await new Promise((r) => {
    if (S.pc.iceGatheringState === 'complete') r();
    S.pc.onicegatheringstatechange = () => { if (S.pc.iceGatheringState === 'complete') r(); };
    setTimeout(r, 3000);
  });
  return S.pc.localDescription.sdp;
}
async function answer(sdp) { await S.pc.setRemoteDescription({type: 'answer', sdp}); return true; }
function stats() {
  const o = {state: S.state, chans: {}};
  if (S.pc && S.pc.sctp) o.maxMessageSize = S.pc.sctp.maxMessageSize, o.maxChannels = S.pc.sctp.maxChannels;
  for (const [k, c] of Object.entries(S.chans)) {
    const {dc, ...rest} = c;
    o.chans[k] = {...rest, readyState: dc.readyState, buffered: dc.bufferedAmount, id: dc.id, ordered: dc.ordered,
      maxRetransmits: dc.maxRetransmits, maxPacketLifeTime: dc.maxPacketLifeTime, protocol: dc.protocol, negotiated: dc.negotiated};
  }
  return o;
}
async function sendBulk(label, total, size) {
  const dc = S.chans[label].dc;
  dc.bufferedAmountLowThreshold = 1 << 20;
  let seq = 0, sent = 0;
  const t0 = performance.now();
  while (sent < total) {
    while (dc.bufferedAmount < (4 << 20) && sent < total) {
      const u = new Uint8Array(size);
      u[0] = seq >>> 24; u[1] = (seq >>> 16) & 255; u[2] = (seq >>> 8) & 255; u[3] = seq & 255;
      for (let j = 4; j < size; j += 997) u[j] = (seq + j) & 255;
      dc.send(u); seq++; sent += size;
    }
    if (sent < total) await new Promise((r) => dc.addEventListener('bufferedamountlow', r, {once: true}));
  }
  await new Promise((r) => { const f = () => { if (dc.bufferedAmount === 0) r(); else setTimeout(f, 5); }; f(); });
  return {ms: performance.now() - t0, seq};
}
function sendMsgs(label) {
  const dc = S.chans[label].dc;
  dc.send('hello from chromium'); dc.send(new Uint8Array([1, 2, 3])); dc.send(''); dc.send(new ArrayBuffer(0));
  dc.send(new Uint8Array(262144).fill(7)); dc.send('\u00e9t\u00e9 \u{1F600}');
  return true;
}
function closeChan(label) { S.chans[label].dc.close(); return true; }
</script>`

// goPeer is our side: ICE-lite responder, DTLS, SCTP, data channels, on
// one goroutine (loop) fed by a UDP reader goroutine and commands.
type goPeer struct {
	t           *testing.T
	udp         *net.UDPConn
	ufrag, pwd  string
	cert        *dtls.Certificate
	conn        *dtls.Conn
	assoc       *sctp.Association
	m           *datachannel.Manager
	peer        *net.UDPAddr
	started     bool
	sctpStarted bool
	interleave  bool
	sctpPort    uint16
	role        dtls.Role

	cmds    chan func()
	pkts    chan []byte
	froms   chan *net.UDPAddr
	stop    chan struct{}
	done    chan struct{}
	record  [][]byte
	chans   map[string]*datachannel.Channel
	recv    map[string]*rxStats
	errs    []string
	dtlsErr error
}

type rxStats struct {
	n, bytes, strings, binaries, empties, bad int
	nextSeq                                   uint32
	msgs                                      []datachannel.Event
}

func newGoPeer(t *testing.T, role dtls.Role, theirFP string, interleave bool, sctpPort uint16) *goPeer {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := dtls.GenerateCertificate(dtls.ECDSAP256, 24*time.Hour, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	g := &goPeer{t: t, udp: udp, role: role, ufrag: randHex(8), pwd: randHex(24), cert: cert, interleave: interleave, sctpPort: sctpPort,
		cmds: make(chan func(), 64), pkts: make(chan []byte, 4096), froms: make(chan *net.UDPAddr, 4096),
		stop: make(chan struct{}), done: make(chan struct{}), chans: map[string]*datachannel.Channel{}, recv: map[string]*rxStats{}}
	g.conn = dtls.New(dtls.Config{Role: role, Certificate: cert,
		VerifyPeer: func(der []byte) error { return dtls.VerifyFingerprint(der, "sha-256", theirFP) }})
	go g.read()
	go g.loop()
	return g
}

func (g *goPeer) port() int { return g.udp.LocalAddr().(*net.UDPAddr).Port }

func (g *goPeer) read() {
	buf := make([]byte, 65536)
	for {
		n, from, err := g.udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		select {
		case g.pkts <- append([]byte(nil), buf[:n]...):
			g.froms <- from
		default: // overload: drop like a socket would
		}
	}
}

// do runs fn on the loop goroutine and waits for it.
func (g *goPeer) do(fn func()) {
	ch := make(chan struct{})
	g.cmds <- func() { fn(); close(ch) }
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		g.t.Fatal("goPeer loop stuck")
	}
}

func (g *goPeer) close() {
	close(g.stop)
	<-g.done
	g.udp.Close()
}

func (g *goPeer) send(b []byte) {
	if g.peer != nil {
		g.udp.WriteToUDP(b, g.peer)
	}
}

func (g *goPeer) loop() {
	defer close(g.done)
	timer := time.NewTimer(time.Millisecond)
	for {
		next := g.pump()
		d := 50 * time.Millisecond
		if !next.IsZero() {
			d = min(d, max(time.Until(next), 0))
		}
		timer.Reset(d)
		select {
		case <-g.stop:
			return
		case fn := <-g.cmds:
			fn()
		case p := <-g.pkts:
			g.handle(p, <-g.froms)
			// Drain what else is queued before polling (batching).
			for i := 0; i < 64; i++ {
				select {
				case p := <-g.pkts:
					g.handle(p, <-g.froms)
					continue
				default:
				}
				break
			}
		case <-timer.C:
		}
	}
}

// pump polls DTLS and SCTP and sends their output; it returns the
// earliest deadline.
func (g *goPeer) pump() time.Time {
	now := time.Now()
	out, next := g.conn.Poll(now)
	for _, d := range out {
		g.send(d)
	}
	if g.assoc != nil {
		for round := 0; round < 64; round++ {
			pk, n := g.assoc.Poll(now)
			for _, p := range pk {
				if d, err := g.conn.Seal(p); err == nil {
					g.send(d)
				}
			}
			g.events()
			if len(pk) == 0 {
				if !n.IsZero() && (next.IsZero() || n.Before(next)) {
					next = n
				}
				break
			}
		}
	}
	return next
}

func (g *goPeer) events() {
	for _, ev := range g.assoc.Events() {
		for _, ce := range g.m.Handle(ev) {
			g.chanEvent(ce)
		}
	}
	for _, ce := range g.m.TakeEvents() {
		g.chanEvent(ce)
	}
}

func (g *goPeer) chanEvent(ce datachannel.Event) {
	l := ce.Channel.Label()
	switch ce.Kind {
	case datachannel.EventOpen:
		g.chans[l] = ce.Channel
	case datachannel.EventMessage:
		r := g.recv[l]
		if r == nil {
			r = &rxStats{}
			g.recv[l] = r
		}
		r.n++
		r.bytes += len(ce.Data)
		if ce.Binary {
			r.binaries++
		} else {
			r.strings++
		}
		if len(ce.Data) == 0 {
			r.empties++
		}
		if strings.HasPrefix(l, "bulk") && ce.Binary && len(ce.Data) >= 4 {
			s := binary.BigEndian.Uint32(ce.Data)
			if s != r.nextSeq {
				r.bad++
			}
			r.nextSeq = s + 1
			for j := 4; j < len(ce.Data); j += 997 {
				if ce.Data[j] != byte(int(s)+j) {
					r.bad++
					break
				}
			}
		} else if len(r.msgs) < 64 {
			r.msgs = append(r.msgs, ce)
		}
	}
}

func (g *goPeer) handle(pkt []byte, from *net.UDPAddr) {
	now := time.Now()
	switch b := pkt[0]; {
	case b < 4:
		if resp, ok := stunResponse(pkt, from, g.ufrag, g.pwd); ok {
			g.udp.WriteToUDP(resp, from)
			if g.peer == nil {
				g.peer = from
			}
			if !g.started {
				g.started = true
				g.conn.Start(now)
			}
		}
	case b >= 20 && b <= 63:
		if g.peer == nil || !from.IP.Equal(g.peer.IP) || from.Port != g.peer.Port {
			return
		}
		if !g.started {
			g.started = true
			g.conn.Start(now)
		}
		app, err := g.conn.HandlePacket(now, pkt)
		if err != nil {
			g.dtlsErr = err
			return
		}
		if g.conn.State() == dtls.StateConnected && !g.sctpStarted {
			g.sctpStarted = true
			g.assoc = sctp.New(sctp.Config{RemotePort: g.sctpPort, MaxMessageSize: 262144, Clock: rtc.SystemClock,
				EnableInterleaving: g.interleave})
			g.m = datachannel.NewManager(g.assoc, g.role == dtls.Client, datachannel.Limits{})
			g.assoc.Connect(now)
			g.cmds <- func() {} // run the queued opens after this
		}
		for _, a := range app {
			if len(g.record) < 40 {
				g.record = append(g.record, append([]byte(nil), a...))
			}
			if g.assoc != nil {
				g.assoc.HandlePacket(now, a)
			}
		}
		if g.assoc != nil {
			g.events()
		}
	}
}

// ICE-lite STUN binding response (RFC 8489, short-term credentials).
func stunResponse(req []byte, from *net.UDPAddr, ufrag, pwd string) ([]byte, bool) {
	if len(req) < 20 || binary.BigEndian.Uint16(req) != 0x0001 || binary.BigEndian.Uint32(req[4:]) != 0x2112a442 {
		return nil, false
	}
	okUser, okMI := false, false
	for off := 20; off+4 <= len(req); {
		typ := binary.BigEndian.Uint16(req[off:])
		n := int(binary.BigEndian.Uint16(req[off+2:]))
		if off+4+n > len(req) {
			break
		}
		v := req[off+4 : off+4+n]
		switch typ {
		case 0x0006:
			okUser = strings.HasPrefix(string(v), ufrag+":")
		case 0x0008:
			m := append([]byte(nil), req[:off]...)
			binary.BigEndian.PutUint16(m[2:], uint16(off-20+24))
			mac := hmac.New(sha1.New, []byte(pwd))
			mac.Write(m)
			okMI = hmac.Equal(mac.Sum(nil), v)
		}
		off += 4 + (n+3)&^3
	}
	if !okUser || !okMI {
		return nil, false
	}
	resp := make([]byte, 20, 80)
	binary.BigEndian.PutUint16(resp, 0x0101)
	binary.BigEndian.PutUint32(resp[4:], 0x2112a442)
	copy(resp[8:20], req[8:20])
	ip := from.IP.To4()
	xa := []byte{0, 0x20, 0, 8, 0, 1, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(xa[6:], uint16(from.Port)^0x2112)
	for i := 0; i < 4; i++ {
		xa[8+i] = ip[i] ^ resp[4+i]
	}
	resp = append(resp, xa...)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+24))
	mac := hmac.New(sha1.New, []byte(pwd))
	mac.Write(resp)
	resp = append(resp, 0, 0x08, 0, 20)
	resp = mac.Sum(resp)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+8))
	crc := crc32.ChecksumIEEE(resp) ^ 0x5354554e
	resp = append(resp, 0x80, 0x28, 0, 4, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
	return resp, true
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

type offerInfo struct {
	mid, fp  string
	sctpPort uint16
	maxMsg   string
}

func parseOffer(sdp string) offerInfo {
	var o offerInfo
	o.sctpPort = 5000
	for _, ln := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(ln, "a=mid:"):
			o.mid = ln[6:]
		case strings.HasPrefix(ln, "a=fingerprint:sha-256 "):
			o.fp = ln[len("a=fingerprint:sha-256 "):]
		case strings.HasPrefix(ln, "a=sctp-port:"):
			var p int
			fmt.Sscan(ln[len("a=sctp-port:"):], &p)
			o.sctpPort = uint16(p)
		case strings.HasPrefix(ln, "a=max-message-size:"):
			o.maxMsg = ln[len("a=max-message-size:"):]
		}
	}
	return o
}

func buildAnswer(o offerInfo, ufrag, pwd, fp, setup string, port int) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\r\n", a...) }
	w("v=0")
	w("o=- 4611731400430051336 2 IN IP4 127.0.0.1")
	w("s=-")
	w("t=0 0")
	w("a=ice-lite")
	w("a=group:BUNDLE %s", o.mid)
	w("m=application 9 UDP/DTLS/SCTP webrtc-datachannel")
	w("c=IN IP4 0.0.0.0")
	w("a=mid:%s", o.mid)
	w("a=ice-ufrag:%s", ufrag)
	w("a=ice-pwd:%s", pwd)
	w("a=fingerprint:sha-256 %s", fp)
	w("a=setup:%s", setup)
	w("a=candidate:1 1 udp 2130706431 127.0.0.1 %d typ host", port)
	w("a=end-of-candidates")
	w("a=sctp-port:5000")
	w("a=max-message-size:262144")
	return b.String()
}

type jsChan struct {
	N, Bytes, Strings, Binaries, Empties, Bad, LowEvents int
	Open, Closed                                         bool
	ReadyState                                           string
	Buffered, ID                                         int
	Ordered, Negotiated                                  bool
	MaxRetransmits, MaxPacketLifeTime                    *int
	Protocol                                             string
	Msgs                                                 []struct {
		T    string
		V    string
		Len  int
		Head []int
	}
}

type jsStats struct {
	State          string
	MaxMessageSize int
	MaxChannels    int
	Chans          map[string]jsChan
}

func TestChromiumDataChannels(t *testing.T) {
	if chromium.FindChromium() == "" {
		t.Skip("chromium not installed")
	}
	for _, tc := range []struct {
		setup      string
		interleave bool
	}{{"active", false}, {"passive", false}, {"passive", true}} {
		name := "dtls-" + map[string]string{"active": "client", "passive": "server"}[tc.setup]
		if tc.interleave {
			name += "-interleaving"
		}
		t.Run(name, func(t *testing.T) { chromiumRun(t, tc.setup, tc.interleave) })
	}
}

func chromiumRun(t *testing.T, setup string, interleave bool) {
	opts := chromium.Options{DisableMDNS: true}
	if interleave {
		opts.ExtraArgs = append(opts.ExtraArgs, "--force-fieldtrials=WebRTC-DataChannelMessageInterleaving/Enabled/")
	}
	br, err := chromium.Launch(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(interopPage))
	})}
	go hs.Serve(ln)
	defer hs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	page, err := br.OpenPeer(ctx, "http://"+ln.Addr().String()+"/")
	if err != nil {
		t.Fatal(err)
	}
	if err := page.WaitFor(ctx, "typeof offer === 'function'", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", br.Version())
	eval := func(js string, out any) {
		t.Helper()
		v, err := page.EvalJSON(ctx, js)
		if err != nil {
			t.Fatalf("%s: %v", js, err)
		}
		if out != nil {
			if err := json.Unmarshal(v, out); err != nil {
				t.Fatalf("%s: %v (%s)", js, err, v)
			}
		}
	}
	stats := func() jsStats {
		var s jsStats
		eval("stats()", &s)
		return s
	}

	var sdp string
	eval(`offer([
		{label: 'neg', init: {negotiated: true, id: 100}},
		{label: 'echo-c', init: {protocol: 'chat'}},
		{label: 'lossy-c', init: {ordered: false, maxRetransmits: 0}},
		{label: 'bulk-c', init: {}},
	])`, &sdp)
	o := parseOffer(sdp)
	if o.fp == "" || o.mid == "" {
		t.Fatalf("offer:\n%s", sdp)
	}
	role := dtls.Client
	if setup == "passive" {
		role = dtls.Server
	}
	g := newGoPeer(t, role, o.fp, interleave, o.sctpPort)
	defer g.close()
	fp, _ := dtls.Fingerprint(g.cert.DER, "sha-256")
	eval(fmt.Sprintf("answer(%q)", buildAnswer(o, g.ufrag, g.pwd, fp, setup, g.port())), nil)

	// Wait for our association, then open our channels.
	waitGo := func(what string, cond func() bool, d time.Duration) {
		t.Helper()
		end := time.Now().Add(d)
		for {
			ok := false
			g.do(func() { ok = cond() })
			if ok {
				return
			}
			if time.Now().After(end) {
				var st string
				g.do(func() {
					if g.assoc != nil {
						st = fmt.Sprintf("%s %+v", g.assoc.State(), g.assoc.Stats())
					}
				})
				t.Fatalf("timeout waiting for %s (dtls %v err %v; sctp %s)", what, g.conn.State(), g.dtlsErr, st)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitGo("SCTP connected", func() bool { return g.assoc != nil && g.assoc.Connected() }, 20*time.Second)
	connectedAt := time.Now()
	var ours = map[string]*datachannel.Channel{}
	g.do(func() {
		u := func(v uint16) *uint16 { return &v }
		for _, in := range []datachannel.Init{
			{Label: "neg", Negotiated: true, ID: u(100), Ordered: true},
			{Label: "echo-g", Ordered: true, Protocol: "json"},
			{Label: "bulk-g", Ordered: true},
			{Label: "timed-g", Ordered: false, MaxPacketLifeTime: u(150)},
		} {
			c, err := g.m.Open(in)
			if err != nil {
				t.Errorf("open %s: %v", in.Label, err)
				continue
			}
			ours[in.Label] = c
		}
		g.events()
	})
	waitGo("remote channels", func() bool { return len(g.chans) >= 7 }, 10*time.Second)
	if err := page.WaitFor(ctx, "Object.values(S.chans).filter(c => c.open).length >= 7 && S.state === 'connected'", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	var ast sctp.Stats
	g.do(func() { ast = g.assoc.Stats() })
	t.Logf("connected in %v after answer; zero checksum %v, interleaving %v", time.Since(connectedAt).Round(time.Millisecond), ast.ZeroChecksum, ast.Interleaving)
	if interleave && !ast.Interleaving {
		t.Errorf("I-DATA not negotiated with the field trial")
	}

	// Channel parameters, both directions.
	js := stats()
	if js.MaxMessageSize != 262144 {
		t.Errorf("chromium sctp.maxMessageSize %d", js.MaxMessageSize)
	}
	t.Logf("chromium sctp.maxChannels %d", js.MaxChannels)
	if c := js.Chans["timed-g"]; c.Ordered || c.MaxPacketLifeTime == nil || *c.MaxPacketLifeTime != 150 || c.MaxRetransmits != nil {
		t.Errorf("timed-g at chromium: %+v", c)
	}
	if c := js.Chans["echo-g"]; c.Protocol != "json" || !c.Ordered || c.ID%2 != map[dtls.Role]int{dtls.Client: 0, dtls.Server: 1}[role] {
		t.Errorf("echo-g at chromium: %+v", c)
	}
	g.do(func() {
		if c := g.chans["lossy-c"]; c == nil || c.Ordered() || c.MaxRetransmits() == nil || *c.MaxRetransmits() != 0 {
			t.Errorf("lossy-c at ours: %+v", c)
		}
		if c := g.chans["echo-c"]; c == nil || c.Protocol() != "chat" || !c.Ordered() {
			t.Errorf("echo-c at ours: %+v", c)
		}
	})

	// Echo: string, binary, empty string, empty binary, 256 KiB, UTF-8.
	type msg struct {
		bin  bool
		data []byte
	}
	big := bytes.Repeat([]byte{9}, 262144)
	msgs := []msg{{false, []byte("hello")}, {true, []byte{1, 2, 3}}, {false, nil}, {true, nil}, {true, big}, {false, []byte("été 😀")}}
	for _, label := range []string{"echo-g", "neg"} {
		g.do(func() {
			for _, m := range msgs {
				if err := ours[label].Send(m.bin, m.data); err != nil {
					t.Errorf("send on %s: %v", label, err)
				}
			}
		})
		waitGo("echoes on "+label, func() bool { r := g.recv[label]; return r != nil && r.n >= len(msgs) }, 10*time.Second)
		g.do(func() {
			r := g.recv[label]
			for i, m := range msgs {
				e := r.msgs[i]
				if e.Binary != m.bin || !bytes.Equal(e.Data, m.data) && !(len(e.Data) == 0 && len(m.data) == 0) {
					t.Errorf("%s echo %d: binary %v len %d, want %v len %d", label, i, e.Binary, len(e.Data), m.bin, len(m.data))
				}
			}
		})
	}
	// Messages Chromium sends us.
	eval("sendMsgs('echo-c')", nil)
	waitGo("chromium messages", func() bool { r := g.recv["echo-c"]; return r != nil && r.n >= 6 }, 10*time.Second)
	g.do(func() {
		r := g.recv["echo-c"]
		want := []msg{{false, []byte("hello from chromium")}, {true, []byte{1, 2, 3}}, {false, nil}, {true, nil}, {true, bytes.Repeat([]byte{7}, 262144)}, {false, []byte("été 😀")}}
		for i, m := range want {
			e := r.msgs[i]
			if e.Binary != m.bin || !bytes.Equal(e.Data, m.data) && !(len(e.Data) == 0 && len(m.data) == 0) {
				t.Errorf("from chromium %d: binary %v len %d %q", i, e.Binary, len(e.Data), e.Data[:min(len(e.Data), 20)])
			}
		}
	})

	// 100 MiB from us to Chromium with bufferedAmount back-pressure.
	const total = 100 << 20
	const size = 65536
	start := time.Now()
	sent, seq := 0, uint32(0)
	maxBuf := 0
	for sent < total {
		var sendErr error
		g.do(func() {
			c := ours["bulk-g"]
			for sent < total && c.BufferedAmount() < 8<<20 {
				b := make([]byte, size)
				binary.BigEndian.PutUint32(b, seq)
				for j := 4; j < size; j += 997 {
					b[j] = byte(int(seq) + j)
				}
				if err := c.Send(true, b); err != nil {
					sendErr = err
					return
				}
				seq++
				sent += size
			}
			maxBuf = max(maxBuf, c.BufferedAmount())
		})
		if sendErr != nil {
			t.Fatalf("bulk send: %v", sendErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := page.WaitFor(ctx, fmt.Sprintf("S.chans['bulk-g'].bytes >= %d", total), 3*time.Minute); err != nil {
		t.Fatal(err)
	}
	el := time.Since(start)
	js = stats()
	if c := js.Chans["bulk-g"]; c.Bytes != total || c.Bad != 0 || c.N != total/size {
		t.Errorf("bulk-g at chromium: bytes %d bad %d n %d", c.Bytes, c.Bad, c.N)
	}
	var st1 sctp.Stats
	g.do(func() { st1 = g.assoc.Stats() })
	t.Logf("us -> chromium: 100 MiB in %v (%.0f Mb/s), max bufferedAmount %d, rtx %d, srtt %v",
		el.Round(time.Millisecond), total*8/el.Seconds()/1e6, maxBuf, st1.ChunksRetransmitted, st1.SRTT)

	// 100 MiB from Chromium to us.
	var res struct {
		Ms  float64
		Seq int
	}
	start = time.Now()
	eval(fmt.Sprintf("sendBulk('bulk-c', %d, %d)", total, size), &res)
	waitGo("bulk from chromium", func() bool { r := g.recv["bulk-c"]; return r != nil && r.bytes >= total }, 3*time.Minute)
	el = time.Since(start)
	g.do(func() {
		r := g.recv["bulk-c"]
		if r.bytes != total || r.bad != 0 || r.n != total/size {
			t.Errorf("bulk-c at ours: bytes %d bad %d n %d", r.bytes, r.bad, r.n)
		}
	})
	t.Logf("chromium -> us: 100 MiB in %v (%.0f Mb/s)", el.Round(time.Millisecond), total*8/el.Seconds()/1e6)

	// Unreliable/timed channels carry data too.
	g.do(func() {
		for i := 0; i < 100; i++ {
			_ = ours["timed-g"].Send(false, []byte(fmt.Sprint(i)))
		}
	})
	if err := page.WaitFor(ctx, "S.chans['timed-g'].n >= 90", 10*time.Second); err != nil {
		t.Error(err)
	}

	// Close in both directions (stream reset).
	g.do(func() { ours["echo-g"].Close() })
	if err := page.WaitFor(ctx, "S.chans['echo-g'].closed", 10*time.Second); err != nil {
		t.Error(err)
	}
	waitGo("our echo-g closed", func() bool { return ours["echo-g"].State() == datachannel.Closed }, 10*time.Second)
	eval("closeChan('echo-c')", nil)
	waitGo("echo-c closed by chromium", func() bool { return g.chans["echo-c"].State() == datachannel.Closed }, 10*time.Second)
	if err := page.WaitFor(ctx, "S.chans['echo-c'].closed", 10*time.Second); err != nil {
		t.Error(err)
	}
	// The rest still works after the resets.
	g.do(func() { _ = ours["neg"].Send(false, []byte("still here")) })
	waitGo("neg after resets", func() bool { return g.recv["neg"].n >= len(msgs)+1 }, 10*time.Second)

	js = stats()
	if js.State != "connected" {
		t.Errorf("chromium state %s", js.State)
	}
	var fin sctp.Stats
	g.do(func() { fin = g.assoc.Stats() })
	t.Logf("ours: %+v", fin)
	if dir := os.Getenv("SCTP_RECORD_DIR"); dir != "" {
		var blob []byte
		g.do(func() {
			for _, r := range g.record {
				blob = binary.BigEndian.AppendUint16(blob, uint16(len(r)))
				blob = append(blob, r...)
			}
		})
		os.MkdirAll(dir, 0o755)
		f := filepath.Join(dir, fmt.Sprintf("chromium-%s-il%v.bin", setup, interleave))
		os.WriteFile(f, blob, 0o644)
		t.Logf("recorded %d SCTP packets to %s", len(g.record), f)
	}
}
