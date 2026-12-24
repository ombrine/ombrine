package pc_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/pc"
)

// trickleObs forwards candidates to the other peer, queued until it has
// a remote description (as signaling apps do).
type trickleObs struct {
	obs
	other   *pc.PeerConnection
	cands   int
	pending []pc.ICECandidateInit
}

func (o *trickleObs) OnICECandidate(c *pc.ICECandidateInit, _ string) {
	if c == nil {
		return
	}
	o.cands++
	o.pending = append(o.pending, *c)
	o.flush()
}

func (o *trickleObs) flush() {
	if o.other.Snapshot().RemoteDescription() == nil {
		return
	}
	for _, c := range o.pending {
		o.other.AddICECandidate(c, nil)
	}
	o.pending = nil
}

type dcObs struct {
	open, closed bool
	msgs         []string
}

func (o *dcObs) OnOpen()                       { o.open = true }
func (o *dcObs) OnMessage(_ bool, data []byte) { o.msgs = append(o.msgs, string(data)) }
func (o *dcObs) OnBufferedAmountLow()          {}
func (o *dcObs) OnClosing()                    {}
func (o *dcObs) OnClose()                      { o.closed = true }
func (o *dcObs) OnError(error)                 {}

type securePeer struct {
	*pc.PeerConnection
	o *trickleObs
}

func newSecurePair(t *testing.T, probe pc.CodecProbe, link vnet.LinkConfig) (a, b *securePeer, clk *vnet.Clock) {
	t.Helper()
	clk = vnet.NewClock(time.Unix(1_800_000_000, 0))
	w := vnet.NewWorld(clk, 3)
	mk := func(name, addr string) *securePeer {
		h := w.Internet().NewHost(name)
		if _, err := h.AddInterface("eth0", netip.MustParseAddr(addr), rtc.NetEthernet, link); err != nil {
			t.Fatal(err)
		}
		env := &pc.Env{Net: h, Clock: clk, Scheduler: clk.Scheduler(), Inline: true, Codecs: probe,
			Policy: func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces} }}
		p, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return &securePeer{PeerConnection: p}
	}
	a, b = mk("a", "198.51.100.1"), mk("b", "198.51.100.2")
	a.o, b.o = &trickleObs{other: b.PeerConnection}, &trickleObs{other: a.PeerConnection}
	a.SetObserver(a.o)
	b.SetObserver(b.o)
	return a, b, clk
}

func runUntil(clk *vnet.Clock, max time.Duration, done func() bool) bool {
	for el := time.Duration(0); el < max; el += 5 * time.Millisecond {
		if done() {
			return true
		}
		clk.Advance(5 * time.Millisecond)
	}
	return done()
}

func secureNegotiate(t *testing.T, a, b *securePeer) {
	t.Helper()
	negotiate(t, &peer{a.PeerConnection, &a.o.obs}, &peer{b.PeerConnection, &b.o.obs})
	a.o.flush()
	b.o.flush()
}

func TestSecureDataChannel(t *testing.T) {
	a, b, clk := newSecurePair(t, probeAll, vnet.LinkConfig{Delay: 10 * time.Millisecond})
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "chat", Ordered: true})
	must(t, err)
	ao := &dcObs{}
	dc.SetObserver(ao)
	secureNegotiate(t, a, b)
	ok := runUntil(clk, 10*time.Second, func() bool { return ao.open && len(b.o.dcs) == 1 })
	if !ok {
		t.Fatalf("not open: a %v/%s, b %s, dcs %d, cands %d/%d", ao.open, a.Snapshot().Connection, b.Snapshot().Connection,
			len(b.o.dcs), a.o.cands, b.o.cands)
	}
	if st := a.Snapshot(); st.Connection != "connected" || (st.ICEConnection != "connected" && st.ICEConnection != "completed") {
		t.Fatalf("state %+v", st)
	}
	bo := &dcObs{}
	bdc := b.o.dcs[0]
	bdc.SetObserver(bo)
	if bdc.Label() != "chat" {
		t.Fatalf("label %q", bdc.Label())
	}
	must(t, dc.Send(false, []byte("hello")))
	must(t, bdc.Send(true, []byte("world")))
	runUntil(clk, time.Second, func() bool { return len(bo.msgs) > 0 && len(ao.msgs) > 0 })
	if len(bo.msgs) != 1 || bo.msgs[0] != "hello" || len(ao.msgs) != 1 || ao.msgs[0] != "world" {
		t.Fatalf("messages a %v b %v", ao.msgs, bo.msgs)
	}
	var rep pc.Report
	b.GetStats(nil, func(r pc.Report) { rep = r })
	found := false
	for _, st := range rep.Stats {
		if st.Type == "data-channel" {
			f := st.Fields
			found = f["label"] == "chat" && f["messagesReceived"] == uint64(1) && f["bytesReceived"] == uint64(5) &&
				f["messagesSent"] == uint64(1) && f["state"] == "open"
			if !found {
				t.Errorf("data-channel stats %v", f)
			}
		}
	}
	if !found {
		t.Errorf("no data-channel stats in %d objects", len(rep.Stats))
	}
	dc.Close()
	runUntil(clk, 2*time.Second, func() bool { return ao.closed && bo.closed })
	if !ao.closed || !bo.closed {
		t.Fatalf("close: a %v b %v", ao.closed, bo.closed)
	}
}

func TestSecureMedia(t *testing.T) {
	setupFake()
	a, b, clk := newSecurePair(t, probeFake, vnet.LinkConfig{Delay: 15 * time.Millisecond, Loss: 0.01})
	vs := fake.NewVideoSource(clk, 320, 240, 30)
	as := fake.NewAudioSource(clk, 48000)
	_, err := a.AddTrack(mstream.NewTrack(as), "s")
	must(t, err)
	_, err = a.AddTrack(mstream.NewTrack(vs), "s")
	must(t, err)
	secureNegotiate(t, a, b)
	if !runUntil(clk, 10*time.Second, func() bool { return b.Snapshot().Connection == "connected" }) {
		t.Fatalf("not connected: %+v", b.Snapshot())
	}
	sink := &fake.FrameSink{}
	var audio *pc.Receiver
	for _, tr := range b.o.tracks {
		if tr.Kind() == mstream.Video {
			tr.Receiver().Track().AddVideoSink(sink)
		} else {
			audio = tr.Receiver()
		}
	}
	if audio == nil {
		t.Fatal("no audio track")
	}
	vs.Start()
	as.Start()
	out := make([]float32, 960)
	audible := 0
	for i := 0; i < 300; i++ {
		clk.Advance(10 * time.Millisecond)
		if audio.ReadAudio(clk.Now(), out) && (out[0] != 0 || out[100] != 0 || out[500] != 0) {
			audible++
		}
	}
	if n := sink.Count(); n < 70 {
		t.Fatalf("video frames over SRTP %d of ~90", n)
	}
	if audible < 200 {
		t.Fatalf("audible blocks over SRTP %d of ~300", audible)
	}
	// a round-trip time needs a sender report of a, then a receiver
	// report of b that answers it; RTCP intervals are randomized (RFC
	// 3550 6.3.1), so 3 s of call do not always hold that sequence for
	// both streams: let the call run on (virtual time) until they do
	runUntil(clk, 20*time.Second, func() bool { return rttMeasured(a.PeerConnection) })
	checkStats(t, a.PeerConnection, b.PeerConnection, audio)
}

// rttMeasured reports whether p has remote-inbound-rtp stats and each has
// a round-trip time.
func rttMeasured(p *pc.PeerConnection) bool {
	var r pc.Report
	p.GetStats(nil, func(rep pc.Report) { r = rep })
	n := 0
	for _, s := range r.Stats {
		if s.Type != "remote-inbound-rtp" {
			continue
		}
		n++
		if _, ok := s.Fields["roundTripTime"]; !ok {
			return false
		}
	}
	return n > 0
}

// checkStats checks the getStats report of a media call: a sends audio
// and video to b.
func checkStats(t *testing.T, a, b *pc.PeerConnection, audio *pc.Receiver) {
	t.Helper()
	get := func(p *pc.PeerConnection, sel any) map[string][]pc.Stats {
		var r pc.Report
		got := false
		p.GetStats(sel, func(rep pc.Report) { r, got = rep, true })
		if !got {
			t.Fatal("GetStats did not complete inline")
		}
		m := map[string][]pc.Stats{}
		ids := map[string]bool{}
		for _, s := range r.Stats {
			if ids[s.ID] {
				t.Errorf("duplicate stats id %s", s.ID)
			}
			ids[s.ID] = true
			m[s.Type] = append(m[s.Type], s)
		}
		// Every *Id field names an object in the report.
		for _, s := range r.Stats {
			for k, v := range s.Fields {
				if id, ok := v.(string); ok && strings.HasSuffix(k, "Id") && !ids[id] {
					t.Errorf("%s %s.%s = %q: not in the report", s.Type, s.ID, k, id)
				}
			}
		}
		return m
	}
	num := func(s pc.Stats, k string) float64 {
		switch v := s.Fields[k].(type) {
		case uint64:
			return float64(v)
		case uint32:
			return float64(v)
		case int:
			return float64(v)
		case int64:
			return float64(v)
		case float64:
			return v
		}
		t.Errorf("%s %s: field %s missing or not a number (%T)", s.Type, s.ID, k, s.Fields[k])
		return 0
	}
	ra, rb := get(a, nil), get(b, nil)
	for _, typ := range []string{"peer-connection", "transport", "candidate-pair", "local-candidate", "remote-candidate", "codec"} {
		if len(ra[typ]) == 0 || len(rb[typ]) == 0 {
			t.Errorf("no %s stats (a %d, b %d)", typ, len(ra[typ]), len(rb[typ]))
		}
	}
	if tr := rb["transport"]; len(tr) == 1 {
		f := tr[0].Fields
		if f["dtlsState"] != "connected" || f["srtpCipher"] == nil || f["selectedCandidatePairId"] == nil {
			t.Errorf("transport stats %v", f)
		}
	}
	if n := len(ra["outbound-rtp"]); n != 2 {
		t.Fatalf("sender outbound-rtp %d, want 2", n)
	}
	for _, s := range ra["outbound-rtp"] {
		if num(s, "packetsSent") < 50 || num(s, "bytesSent") < 1000 {
			t.Errorf("outbound-rtp %v", s.Fields)
		}
		if s.Fields["kind"] == "video" {
			if num(s, "frameWidth") <= 0 || num(s, "frameHeight") <= 0 {
				t.Errorf("outbound video frame size %v", s.Fields)
			}
			if name, _ := s.Fields["encoderImplementation"].(string); name == "" {
				t.Errorf("outbound video encoderImplementation %v", s.Fields["encoderImplementation"])
			}
			if _, ok := s.Fields["powerEfficientEncoder"].(bool); !ok {
				t.Errorf("outbound video powerEfficientEncoder %v", s.Fields["powerEfficientEncoder"])
			}
		}
	}
	for _, r := range [][]pc.Stats{ra["candidate-pair"], rb["candidate-pair"]} {
		timed := false
		for _, s := range r {
			if _, ok := s.Fields["currentRoundTripTime"]; ok {
				timed = true
				num(s, "totalRoundTripTime")
			}
		}
		if !timed {
			t.Errorf("no candidate pair has currentRoundTripTime")
		}
	}
	if len(ra["remote-inbound-rtp"]) == 0 {
		t.Errorf("no remote-inbound-rtp (no receiver reports)")
	}
	for _, s := range ra["remote-inbound-rtp"] {
		if rtt := num(s, "roundTripTime"); rtt < 0.025 || rtt > 0.2 {
			t.Errorf("remote-inbound-rtp roundTripTime %v, want ~0.03", rtt)
		}
	}
	if n := len(rb["inbound-rtp"]); n != 2 {
		t.Fatalf("receiver inbound-rtp %d, want 2", n)
	}
	for _, s := range rb["inbound-rtp"] {
		if num(s, "packetsReceived") < 50 {
			t.Errorf("inbound-rtp %v", s.Fields)
		}
		if s.Fields["kind"] == "video" && num(s, "framesDecoded") < 70 {
			t.Errorf("inbound video framesDecoded %v", s.Fields["framesDecoded"])
		}
		if s.Fields["kind"] == "video" {
			if name, _ := s.Fields["decoderImplementation"].(string); name == "" {
				t.Errorf("inbound video decoderImplementation %v", s.Fields["decoderImplementation"])
			}
		}
		if s.Fields["kind"] == "audio" && num(s, "totalSamplesReceived") < 48000 {
			t.Errorf("inbound audio totalSamplesReceived %v", s.Fields["totalSamplesReceived"])
		}
	}
	if len(rb["remote-outbound-rtp"]) == 0 {
		t.Errorf("no remote-outbound-rtp (no sender reports)")
	}
	sel := get(b, audio)
	if len(sel["inbound-rtp"]) != 1 || len(sel["outbound-rtp"]) != 0 || len(sel["peer-connection"]) != 0 {
		t.Errorf("receiver selector: %d inbound, %d outbound, %d peer-connection",
			len(sel["inbound-rtp"]), len(sel["outbound-rtp"]), len(sel["peer-connection"]))
	}
}

// TestSecurePeerCloseClosesChannels: the peer's close() sends a DTLS
// close_notify; our connection goes to closed and the data channels
// close with it (RTCSctpTransport follows its DTLS transport).
func TestSecurePeerCloseClosesChannels(t *testing.T) {
	a, b, clk := newSecurePair(t, probeAll, vnet.LinkConfig{Delay: 10 * time.Millisecond})
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "x", Ordered: true})
	must(t, err)
	ao := &dcObs{}
	dc.SetObserver(ao)
	secureNegotiate(t, a, b)
	if !runUntil(clk, 10*time.Second, func() bool { return ao.open && len(b.o.dcs) == 1 }) {
		t.Fatal("not open")
	}
	bo := &dcObs{}
	b.o.dcs[0].SetObserver(bo)
	a.Close()
	runUntil(clk, 2*time.Second, func() bool { return bo.closed })
	if !bo.closed || b.o.dcs[0].ReadyState() != "closed" || b.Snapshot().Connection != "closed" {
		t.Fatalf("after the peer's close: channel %s (close event %v), connection %s",
			b.o.dcs[0].ReadyState(), bo.closed, b.Snapshot().Connection)
	}
	if err := b.o.dcs[0].Send(false, []byte("late")); err == nil {
		t.Fatal("send on a closed channel succeeded")
	}
}

type chunkSink struct{ chunks, audible int }

func (s *chunkSink) OnAudio(c *mstream.AudioChunk) {
	s.chunks++
	for _, v := range c.Data {
		if v > 0.01 || v < -0.01 {
			s.audible++
			return
		}
	}
}

// TestRemoteAudioSinkPlayout: a remote audio track with a sink (a media
// element) is pulled every 10 ms without any render loop, and stops being
// pulled when the sink goes.
func TestRemoteAudioSinkPlayout(t *testing.T) {
	setupFake()
	a, b, clk := newSecurePair(t, probeFake, vnet.LinkConfig{Delay: 10 * time.Millisecond})
	as := fake.NewAudioSource(clk, 48000)
	_, err := a.AddTrack(mstream.NewTrack(as), "s")
	must(t, err)
	secureNegotiate(t, a, b)
	if !runUntil(clk, 10*time.Second, func() bool { return b.Snapshot().Connection == "connected" }) {
		t.Fatal("not connected")
	}
	if len(b.o.tracks) != 1 {
		t.Fatalf("tracks %d", len(b.o.tracks))
	}
	tr := b.o.tracks[0].Receiver().Track()
	sink := &chunkSink{}
	tr.AddAudioSink(sink)
	as.Start()
	for i := 0; i < 200; i++ {
		clk.Advance(10 * time.Millisecond)
	}
	if sink.chunks < 190 || sink.chunks > 210 || sink.audible < 150 {
		t.Fatalf("2 s of playout: %d chunks (%d audible), want ~200", sink.chunks, sink.audible)
	}
	tr.RemoveAudioSink(sink)
	n := sink.chunks
	for i := 0; i < 50; i++ {
		clk.Advance(10 * time.Millisecond)
	}
	if sink.chunks != n {
		t.Fatalf("pulled %d chunks after the sink was removed", sink.chunks-n)
	}
}

// TestDataChannelBufferedInFlight: bytes accepted by send() but still
// queued for the transport loop count in bufferedAmount; a poll that runs
// first must not zero it (nor fire bufferedamountlow), which would let a
// script overrun the send buffer cap.
func TestDataChannelBufferedInFlight(t *testing.T) {
	a, b, clk := newSecurePair(t, probeAll, vnet.LinkConfig{Delay: 10 * time.Millisecond})
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "chat", Ordered: true})
	must(t, err)
	ao := &dcObs{}
	dc.SetObserver(ao)
	secureNegotiate(t, a, b)
	if !runUntil(clk, 10*time.Second, func() bool { return ao.open }) {
		t.Fatal("not open")
	}
	got := -1
	a.OnLoopForTest(func() {
		// On the loop: send's hand-off to SCTP queues behind this.
		must(t, dc.Send(true, make([]byte, 16384)))
		a.UpdateBufferedForTest()
		got = dc.BufferedAmount()
	})
	if got != 16384 {
		t.Fatalf("bufferedAmount %d after a poll ran before the hand-off, want 16384", got)
	}
	runUntil(clk, 2*time.Second, func() bool { return dc.BufferedAmount() == 0 })
	if n := dc.BufferedAmount(); n != 0 {
		t.Fatalf("bufferedAmount %d once sent", n)
	}
}
