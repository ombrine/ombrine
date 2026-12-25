package pc_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
	"browser/rtc/rtp"
)

// TestSecAddICECandidateRejectsCRLFAndClosedDCPruned verifies:
//  1. AddICECandidate rejects candidates containing CR/LF (no SDP injection).
//  2. Creating and closing many DataChannels does not retain unbounded closed
//     entries in PeerConnection stats/state.
func TestSecAddICECandidateRejectsCRLFAndClosedDCPruned(t *testing.T) {
	a, b, w := newPeers(t, nil)
	_, err := a.CreateDataChannel(datachannel.Init{Label: "init", Ordered: true})
	must(t, err)
	negotiate(t, a, b)

	// 1. CRLF injection via AddICECandidate must be rejected.
	mid := "0"
	var candErr error
	b.AddICECandidate(pc.ICECandidateInit{
		Candidate: "candidate:1 1 udp 1 1.2.3.4 9999 typ host\r\na=fingerprint:sha-256 AA",
		SDPMid:    &mid,
	}, func(e error) { candErr = e })
	if candErr == nil {
		t.Fatalf("AddICECandidate accepted CRLF-containing candidate; remote SDP:\n%s",
			b.Snapshot().RemoteDescription().SDP)
	}

	// 2. Create and close 1200 data channels; closed channels must be pruned
	//    so creating more succeeds and stats stay bounded.
	for i := 0; i < 1200; i++ {
		dc, err := a.CreateDataChannel(datachannel.Init{Label: "ch", Ordered: true})
		if err != nil {
			t.Fatalf("CreateDataChannel #%d failed after closing previous ones: %v", i, err)
		}
		dc.Close()
		w.clk.Advance(time.Millisecond)
	}
	var rep pc.Report
	a.GetStats(nil, func(r pc.Report) { rep = r })
	dcStats := 0
	for _, s := range rep.Stats {
		if s.Type == "data-channel" {
			dcStats++
		}
	}
	if dcStats > 64 {
		t.Fatalf("closed data channels accumulated unboundedly in PeerConnection: %d data-channel stats objects", dcStats)
	}
}

// TestSecBudgetEnforcementDataChannelsAndBuffered verifies that ResDataChannels
// and ResBufferedBytes are charged on PeerConnection's rtc.Budget.
func TestSecBudgetEnforcementDataChannelsAndBuffered(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{}, 12)
	lim := rtc.DefaultLimits()
	lim.MaxDataChannels = 3
	lim.MaxBufferedMediaPerPC = 32 << 10 // 32 KiB total across all channels
	bud := rtc.NewBudget(nil, rtc.PeerConnectionCaps(lim))

	envA := &pc.Env{
		Clock:     clk,
		Scheduler: clk.Scheduler(),
		Inline:    true,
		Limits:    lim,
		Budget:    bud,
		NewTransport: func(bool) (pc.Transport, error) {
			return ta, nil
		},
	}
	pa, err := pc.New(envA, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
	if err != nil {
		t.Fatal(err)
	}
	defer pa.Close()
	a := &peer{pa, &obs{}}
	pa.SetObserver(a.o)

	// Creating 3 channels should charge ResDataChannels == 3.
	var dcs []*pc.DataChannel
	for i := 0; i < 3; i++ {
		dc, err := pa.CreateDataChannel(datachannel.Init{Label: "c", Ordered: true})
		if err != nil {
			t.Fatalf("CreateDataChannel %d: %v", i, err)
		}
		dcs = append(dcs, dc)
	}
	if used := bud.Used(rtc.ResDataChannels); used != 3 {
		t.Fatalf("ResDataChannels not charged on budget: got %d, want 3", used)
	}
	// Closing one must release it.
	dcs[0].Close()
	if used := bud.Used(rtc.ResDataChannels); used != 2 {
		t.Fatalf("ResDataChannels not released on Close: got %d, want 2", used)
	}

	// Connect to peer B and check ResBufferedBytes cap (32 KiB).
	envB := &pc.Env{
		Clock:     clk,
		Scheduler: clk.Scheduler(),
		Inline:    true,
		NewTransport: func(bool) (pc.Transport, error) {
			return tb, nil
		},
	}
	pb, err := pc.New(envB, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	b := &peer{pb, &obs{}}
	pb.SetObserver(b.o)

	ao := &dcObs{}
	dcs[1].SetObserver(ao)
	negotiate(t, a, b)
	runUntil(clk, 2*time.Second, func() bool { return ao.open })
	if !ao.open {
		t.Fatalf("dc not open")
	}

	// Queue 4 x 16 KiB = 64 KiB before advancing the clock; must fail when
	// exceeding MaxBufferedMediaPerPC (32 KiB).
	payload := make([]byte, 16<<10)
	var sendErr error
	for i := 0; i < 4; i++ {
		if err := dcs[1].Send(true, payload); err != nil {
			sendErr = err
			break
		}
	}
	if sendErr == nil {
		t.Fatalf("Send allowed 64 KiB queued despite MaxBufferedMediaPerPC=32 KiB (ResBufferedBytes=%d)",
			bud.Used(rtc.ResBufferedBytes))
	}
}

// TestSecBudgetEnforcementEncoderTracks verifies that ResEncoderTracks is
// charged when sending video tracks are active and released on Close.
func TestSecBudgetEnforcementEncoderTracks(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{}, 13)
	lim := rtc.DefaultLimits()
	lim.MaxSendingVideoTracksPerPage = 1
	pageBud := rtc.NewBudget(nil, rtc.PageCaps(lim))

	envA := &pc.Env{
		Clock:     clk,
		Scheduler: clk.Scheduler(),
		Inline:    true,
		Codecs:    probeFake,
		Limits:    lim,
		Budget:    pageBud,
		NewTransport: func(bool) (pc.Transport, error) {
			return ta, nil
		},
	}
	pa, err := pc.New(envA, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
	if err != nil {
		t.Fatal(err)
	}
	a := &peer{pa, &obs{}}
	pa.SetObserver(a.o)

	w := &world{clk: clk, ta: ta, tb: tb}
	b := w.peer(t, tb, probeFake)

	vs1 := fake.NewVideoSource(clk, 160, 120, 15)
	vs2 := fake.NewVideoSource(clk, 160, 120, 15)
	_, err = pa.AddTrack(mstream.NewTrack(vs1), "s1")
	must(t, err)
	_, err = pa.AddTrack(mstream.NewTrack(vs2), "s2")
	must(t, err)
	negotiate(t, a, b)

	if used := pageBud.Used(rtc.ResEncoderTracks); used != 1 {
		t.Fatalf("ResEncoderTracks budget not enforced: used=%d, want 1 (cap=1)", used)
	}
	pa.Close()
	if used := pageBud.Used(rtc.ResEncoderTracks); used != 0 {
		t.Fatalf("ResEncoderTracks not released on Close: used=%d", used)
	}
}

// TestSecAlternatingSSRCsNoDecoderStorm verifies that rapidly alternating
// between two SSRCs bound to one video receiver does not spawn an unbounded
// storm of decodeWorker goroutines.
func TestSecAlternatingSSRCsNoDecoderStorm(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{}, 14)
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, ta, probeFake), w.peer(t, tb, probeFake)

	vs := fake.NewVideoSource(clk, 160, 120, 15)
	_, err := a.AddTrack(mstream.NewTrack(vs), "s")
	must(t, err)
	_, ansSDP := negotiate(t, a, b)

	// Attach a sink so decodeWorker runs.
	sink := &fake.FrameSink{}
	for _, tr := range b.o.tracks {
		if tr.Kind() == mstream.Video {
			tr.Receiver().Track().AddVideoSink(sink)
		}
	}

	// Find negotiated video payload type and MID extension ID from answer.
	ans := parse(t, ansSDP)
	var pt uint8
	var midExt uint8
	for _, m := range ans.Media {
		if m.Type == "video" {
			if cs := m.Codecs(); len(cs) > 0 {
				pt = cs[0].PT
			}
			for _, ex := range m.Extmaps() {
				if strings.HasSuffix(ex.URI, "sdes:mid") {
					midExt = uint8(ex.ID)
				}
			}
		}
	}
	if pt == 0 || midExt == 0 {
		t.Fatalf("missing video pt=%d or midExt=%d", pt, midExt)
	}

	baseG := runtime.NumGoroutine()
	peakG := 0
	// Alternate 200 RTP packets between two SSRCs carrying the same MID.
	for i := 0; i < 200; i++ {
		ssrc := uint32(0x11111111)
		if i%2 == 1 {
			ssrc = 0x22222222
		}
		h := rtp.Header{
			PayloadType:    pt,
			SequenceNumber: uint16(i + 1),
			Timestamp:      uint32(i * 3000),
			SSRC:           ssrc,
			Marker:         true,
			ExtProfile:     rtp.ProfileOneByte,
			Ext:            []rtp.Extension{{ID: midExt, Value: []byte("0")}},
		}
		pkt, err := rtp.AppendPacket(nil, &h, []byte{0x01, 0x02, 0x03, 0x04})
		if err != nil {
			t.Fatal(err)
		}
		_ = ta.WriteRTP(pkt)
		clk.Advance(time.Millisecond)
		if cur := runtime.NumGoroutine() - baseG; cur > peakG {
			peakG = cur
		}
	}
	if peakG > 20 {
		t.Fatalf("alternating SSRCs spawned %d extra goroutines (decoder storm)", peakG)
	}
}

// TestSecFingerprintChangeOnRenegotiationRejected verifies that changing the
// remote DTLS fingerprint on renegotiation is rejected rather than silently
// ignored.
func TestSecFingerprintChangeOnRenegotiationRejected(t *testing.T) {
	a, b, _ := newPeers(t, nil)
	_, err := a.CreateDataChannel(datachannel.Init{Label: "dc", Ordered: true})
	must(t, err)
	off, _ := negotiate(t, a, b)

	// Re-apply an offer with a different a=fingerprint: must be rejected.
	cert2, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fp2, err := dtls.Fingerprint(cert2.DER, "sha-256")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	replaced := false
	for _, ln := range strings.Split(off, "\r\n") {
		if strings.HasPrefix(ln, "a=fingerprint:") {
			lines = append(lines, "a=fingerprint:sha-256 "+fp2)
			replaced = true
		} else {
			lines = append(lines, ln)
		}
	}
	if !replaced {
		t.Fatal("offer had no a=fingerprint")
	}
	if err := setRemote(b, "offer", strings.Join(lines, "\r\n")); err == nil {
		t.Fatalf("SetRemoteDescription silently accepted changed DTLS fingerprint on renegotiation")
	}
}

// TestSecConnectTunnelAllocAndStatusStrict verifies that connectTunnel:
//  1. Does not allocate tens of MiB on a 7 KiB CONNECT response (no string()
//     copy per byte).
//  2. Rejects malformed status lines like "HTTP/1.9 2.. OK".
//  3. Rejects zoned IPv6 addresses with CRLF.
func TestSecConnectTunnelAllocAndStatusStrict(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				resp := "HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("a", 7000) + "\r\n\r\n"
				_, _ = io.WriteString(c, resp)
				time.Sleep(50 * time.Millisecond)
			}()
		}
	}()

	proxyFor := func(netip.AddrPort) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: ln.Addr().String()}, nil
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	n := pc.ProxiedNetForTest(dial, proxyFor)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < 5; i++ {
		c, err := n.DialTCP(context.Background(), netip.Addr{}, netip.MustParseAddrPort("198.51.100.1:443"))
		if err != nil {
			t.Fatalf("DialTCP %d: %v", i, err)
		}
		c.Close()
	}
	runtime.ReadMemStats(&after)
	perCall := (after.TotalAlloc - before.TotalAlloc) / 5
	if perCall > 2<<20 {
		t.Fatalf("connectTunnel allocated %d bytes per 7 KiB CONNECT response (O(N^2) string conversion)", perCall)
	}

	// Malformed status line "HTTP/1.9 2.. OK" must be refused.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln2.Close()
	go func() {
		c, err := ln2.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		_, _ = io.WriteString(c, "HTTP/1.9 2.. OK\r\n\r\n")
	}()
	n2 := pc.ProxiedNetForTest(dial, func(netip.AddrPort) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: ln2.Addr().String()}, nil
	})
	if c, err := n2.DialTCP(context.Background(), netip.Addr{}, netip.MustParseAddrPort("198.51.100.1:443")); err == nil {
		c.Close()
		t.Fatalf("connectTunnel accepted malformed status line 'HTTP/1.9 2.. OK'")
	}

	// Zoned IPv6 address must be rejected by DialTCP.
	zoned := netip.AddrPortFrom(netip.MustParseAddr("fe80::1%eth0\r\nX-Inject:1"), 443)
	if c, err := n.DialTCP(context.Background(), netip.Addr{}, zoned); err == nil {
		c.Close()
		t.Fatalf("DialTCP accepted zoned IPv6 address with CRLF")
	}

	// DialProxiedHost must reject control bytes and ':' in hostnames.
	phd, ok := n.(rtc.ProxyHostDialer)
	if !ok {
		t.Fatalf("ProxiedNetForTest does not implement rtc.ProxyHostDialer")
	}
	for _, badHost := range []string{"bad\x0bhost.example", "bad\x7fhost.example", "host:8080", "host\\x"} {
		if c, err := phd.DialProxiedHost(context.Background(), badHost, 443, false); err == nil {
			c.Close()
			t.Fatalf("DialProxiedHost accepted invalid host %q", badHost)
		}
	}
}

type candCollector struct {
	obs
	cands []string
}

func (c *candCollector) OnICECandidate(ci *pc.ICECandidateInit, _ string) {
	if ci != nil && ci.Candidate != "" {
		c.cands = append(c.cands, ci.Candidate)
	}
}

// TestSecSetConfigurationUpdatesICEPolicyOnRestart verifies that calling
// SetConfiguration with ICETransportPolicy "relay" followed by RestartICE
// propagates RelayOnly to the live ICE agent (no host candidates emitted on
// the restarted generation).
func TestSecSetConfigurationUpdatesICEPolicyOnRestart(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	w := vnet.NewWorld(clk, 17)
	h := w.Internet().NewHost("a")
	if _, err := h.AddInterface("eth0", netip.MustParseAddr("198.51.100.10"), rtc.NetEthernet, vnet.LinkConfig{}); err != nil {
		t.Fatal(err)
	}
	cc := &candCollector{}
	env := &pc.Env{
		Net:       h,
		Clock:     clk,
		Scheduler: clk.Scheduler(),
		Inline:    true,
		Policy:    func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces} },
	}
	p, err := pc.New(env, pc.Configuration{
		Certificates:       []*dtls.Certificate{testCert()},
		ICETransportPolicy: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetObserver(cc)

	_, err = p.CreateDataChannel(datachannel.Init{Label: "dc", Ordered: true})
	must(t, err)
	off := offer(t, &peer{p, &cc.obs})
	must(t, setLocal(&peer{p, &cc.obs}, "offer", off))
	runUntil(clk, 200*time.Millisecond, func() bool { return len(cc.cands) > 0 })
	if len(cc.cands) == 0 {
		t.Fatalf("expected initial host candidate")
	}

	// Switch to relay-only via SetConfiguration + RestartICE.
	if err := p.SetConfiguration(pc.Configuration{
		Certificates:       []*dtls.Certificate{testCert()},
		ICETransportPolicy: "relay",
	}); err != nil {
		t.Fatalf("SetConfiguration: %v", err)
	}
	cc.cands = nil
	p.RestartICE()
	var off2 string
	var oerr error
	p.CreateOffer(pc.OfferOptions{ICERestart: true}, func(s string, e error) { off2, oerr = s, e })
	must(t, oerr)
	must(t, setLocal(&peer{p, &cc.obs}, "offer", off2))
	clk.Advance(200 * time.Millisecond)
	for _, c := range cc.cands {
		parsed, err := ice.ParseCandidate(c)
		if err == nil && parsed.Type == ice.Host {
			t.Fatalf("host candidate %q emitted after SetConfiguration(relay) + RestartICE", c)
		}
	}
}
