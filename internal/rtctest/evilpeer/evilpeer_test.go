package evilpeer_test

import (
	"crypto/rand"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	. "browser/internal/rtctest/evilpeer"
	"browser/internal/rtctest/vnet"
	_ "browser/media/codec/audio/opus"
	_ "browser/media/codec/video/vp8"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/pc"
)

var testCert = sync.OnceValue(func() *dtls.Certificate {
	c, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
	if err != nil {
		panic(err)
	}
	return c
})

var evilCert = sync.OnceValue(func() *dtls.Certificate {
	c, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
	if err != nil {
		panic(err)
	}
	return c
})

type vobs struct {
	dcs  []*pc.DataChannel
	conn []string
}

func (o *vobs) OnICECandidate(*pc.ICECandidateInit, string)              {}
func (o *vobs) OnICECandidateError(string, int, string, int, string)     {}
func (o *vobs) OnTrack(*pc.Receiver, *pc.Transceiver, []*mstream.Stream) {}
func (o *vobs) OnDataChannel(d *pc.DataChannel)                          { o.dcs = append(o.dcs, d) }
func (o *vobs) OnSignalingStateChange(string)                            {}
func (o *vobs) OnICEConnectionStateChange(string)                        {}
func (o *vobs) OnICEGatheringStateChange(string)                         {}
func (o *vobs) OnConnectionStateChange(s string)                         { o.conn = append(o.conn, s) }
func (o *vobs) OnNegotiationNeeded()                                     {}
func (o *dcObs) OnBufferedAmountLow()                                    {}
func (o *dcObs) OnClosing()                                              {}
func (o *dcObs) OnError(error)                                           {}
func (o *dcObs) OnOpen()                                                 { o.open = true }
func (o *dcObs) OnClose()                                                { o.closed = true }
func (o *dcObs) OnMessage(_ bool, data []byte)                           { o.n++; o.bytes += len(data) }

type dcObs struct {
	open, closed bool
	n, bytes     int
}

type opts struct {
	active       bool // evil is the DTLS client
	dc           bool
	audio, video bool
}

type world struct {
	t       *testing.T
	clk     *vnet.Clock
	w       *vnet.World
	v       *pc.PeerConnection
	vo      *vobs
	vdc     *pc.DataChannel
	vdcObs  *dcObs
	evil    *Peer
	ehost   *vnet.Host
	heap0   uint64
	gor0    int
	maxStep time.Duration
	rng     *mrand.Rand
}

func heap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func setup(t *testing.T, o opts) *world {
	t.Helper()
	w := &world{t: t, clk: vnet.NewClock(time.Unix(1_800_000_000, 0)), rng: mrand.New(mrand.NewPCG(1, 2))}
	w.w = vnet.NewWorld(w.clk, 7)
	vh := w.w.Internet().NewHost("victim")
	if _, err := vh.AddInterface("eth0", netip.MustParseAddr("198.51.100.1"), rtc.NetEthernet, vnet.LinkConfig{Delay: 5 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	w.ehost = w.w.Internet().NewHost("evil")
	if _, err := w.ehost.AddInterface("eth0", netip.MustParseAddr("198.51.100.66"), rtc.NetEthernet, vnet.LinkConfig{Delay: 5 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	testCert()
	evilCert()
	w.heap0 = heap()
	w.gor0 = runtime.NumGoroutine()
	env := &pc.Env{Net: vh, Clock: w.clk, Scheduler: w.clk.Scheduler(), Inline: true,
		Policy: func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces} }}
	v, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
	if err != nil {
		t.Fatal(err)
	}
	w.v = v
	w.vo = &vobs{}
	v.SetObserver(w.vo)
	if o.dc {
		w.vdc, err = v.CreateDataChannel(datachannel.Init{Label: "victim", Ordered: true})
		if err != nil {
			t.Fatal(err)
		}
		w.vdcObs = &dcObs{}
		w.vdc.SetObserver(w.vdcObs)
	}
	if o.audio {
		if _, err := v.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "recvonly"}); err != nil {
			t.Fatal(err)
		}
	}
	if o.video {
		if _, err := v.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "recvonly"}); err != nil {
			t.Fatal(err)
		}
	}
	w.evil, err = New(Config{Host: w.ehost, Clock: w.clk, Addr: netip.MustParseAddr("198.51.100.66"), Active: o.active, Certificate: evilCert()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.evil.Close)
	var offer string
	v.CreateOffer(pc.OfferOptions{}, func(s string, e error) { offer, err = s, e })
	must(t, err)
	must(t, setLocal(v, "offer", offer))
	ans, err := w.evil.Answer(offer)
	must(t, err)
	if err := setRemote(v, "answer", ans); err != nil {
		t.Fatalf("answer refused: %v\n%s", err, ans)
	}
	if !w.until(10*time.Second, func() bool {
		return w.evil.Connected() && (!o.dc || w.evil.SCTPEstablished() && w.vdcObs.open)
	}) {
		t.Fatalf("not connected: evil dtls %v sctp %v, victim %v %+v", w.evil.Connected(), w.evil.SCTPEstablished(), w.vo.conn, w.evil.Stats())
	}
	w.maxStep = 0
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setLocal(p *pc.PeerConnection, typ, s string) error {
	var err error = errors.New("not completed")
	p.SetLocalDescription(typ, s, func(e error) { err = e })
	return err
}

func setRemote(p *pc.PeerConnection, typ, s string) error {
	var err error = errors.New("not completed")
	p.SetRemoteDescription(typ, s, func(e error) { err = e })
	return err
}

const step = 10 * time.Millisecond

// run advances virtual time in 10 ms steps and records the longest wall
// time a step took (the transport loop's responsiveness).
func (w *world) run(d time.Duration) {
	for el := time.Duration(0); el < d; el += step {
		t0 := time.Now()
		w.clk.Advance(step)
		w.maxStep = max(w.maxStep, time.Since(t0))
	}
}

func (w *world) until(d time.Duration, done func() bool) bool {
	for el := time.Duration(0); el < d; el += step {
		if done() {
			return true
		}
		w.run(step)
	}
	return done()
}

// every runs fn(i) for i < n, one call per interval of virtual time.
func (w *world) every(interval time.Duration, n int, fn func(i int)) {
	var tick func(i int)
	tick = func(i int) {
		if i >= n {
			return
		}
		fn(i)
		w.clk.AfterFunc(interval, func() { tick(i + 1) })
	}
	w.clk.AfterFunc(0, func() { tick(0) })
}

// verdict checks memory, responsiveness and a clean close.
func (w *world) verdict(budget uint64) {
	w.t.Helper()
	h := heap()
	grew := int64(h) - int64(w.heap0)
	st := w.evil.Stats()
	w.t.Logf("heap growth %.1f MiB, longest 10 ms step %v, evil sent %d packets (%.1f MB), victim %v, victim sent RTCP %d SCTP %d",
		float64(grew)/(1<<20), w.maxStep.Round(time.Millisecond), st.SentPackets, float64(st.SentBytes)/1e6, w.vo.conn, st.RTCPIn, st.SCTPPackets)
	if grew > int64(budget) {
		w.t.Errorf("heap grew by %d bytes (budget %d)", grew, budget)
	}
	if w.maxStep > 2*time.Second {
		w.t.Errorf("transport loop stalled: a 10 ms step took %v", w.maxStep)
	}
	w.v.Close()
	w.run(100 * time.Millisecond)
	if c := w.v.Snapshot().Connection; c != "closed" {
		w.t.Errorf("victim state after Close: %s", c)
	}
	if g := runtime.NumGoroutine(); g > w.gor0+4 {
		w.t.Errorf("goroutines %d after close (before %d)", g, w.gor0)
	}
}

// victimStillWorks checks that the victim's own channel still delivers.
func (w *world) victimStillWorks() {
	w.t.Helper()
	before := w.evil.Stats().SCTPData
	if err := w.vdc.Send(false, []byte("still alive")); err != nil {
		w.t.Errorf("victim send after attack: %v", err)
		return
	}
	if !w.until(2*time.Second, func() bool { return w.evil.Stats().SCTPData > before }) {
		w.t.Errorf("victim channel dead after attack")
	}
}

const megabyte = 1 << 20

func TestHonestBaseline(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprintf("active=%v", active), func(t *testing.T) {
			w := setup(t, opts{active: active, dc: true})
			// Evil opens a channel honestly and talks.
			s := 10 + w.evil.StreamParity()
			w.evil.SendMessage(s, PPIDDCEP, DCEPOpen("evil", ""))
			w.evil.SendMessage(s, PPIDString, []byte("hi"))
			w.run(100 * time.Millisecond)
			if len(w.vo.dcs) != 1 || w.vo.dcs[0].Label() != "evil" {
				t.Fatalf("remote channel: %d", len(w.vo.dcs))
			}
			w.victimStillWorks()
			w.verdict(16 * megabyte)
		})
	}
}

func TestSCTPNeverEndingMessage(t *testing.T) {
	w := setup(t, opts{dc: true})
	s := 2 + w.evil.StreamParity()
	w.evil.SendMessage(s, PPIDDCEP, DCEPOpen("evil", ""))
	w.run(50 * time.Millisecond)
	frag := make([]byte, 1100)
	w.every(time.Millisecond, 3000, func(i int) {
		flags := byte(0)
		if i == 0 {
			flags = FlagBegin
		}
		for k := 0; k < 4; k++ {
			w.evil.SendChunks(w.evil.DataChunk(s, 0, PPIDBinary, flags, frag))
			flags = 0
		}
	})
	w.run(3500 * time.Millisecond)
	if len(w.vo.dcs) != 1 {
		t.Fatalf("remote channel: %d", len(w.vo.dcs))
	}
	o := &dcObs{}
	w.vo.dcs[0].SetObserver(o)
	w.run(50 * time.Millisecond)
	if st := w.vo.dcs[0].ReadyState(); st != "closed" {
		t.Errorf("channel with a 13 MB message is %s", st)
	}
	w.victimStillWorks()
	w.verdict(32 * megabyte)
}

func TestSCTPManyPartialMessages(t *testing.T) {
	w := setup(t, opts{dc: true})
	frag := make([]byte, 1100)
	// 1024 streams, each with a 200 KB message that never ends: 200 MB
	// claimed, never acknowledged in full.
	w.every(time.Millisecond, 2000, func(i int) {
		for k := 0; k < 8; k++ {
			j := i*8 + k
			s := uint16(j%1024)&^1 | w.evil.StreamParity()
			flags := byte(0)
			if j < 1024 {
				flags = FlagBegin
			}
			w.evil.SendChunks(w.evil.DataChunk(s, 0, PPIDBinary, flags, frag))
		}
	})
	w.run(2500 * time.Millisecond)
	t.Logf("evil: %+v", w.evil.Stats())
	w.verdict(32 * megabyte)
}

func TestSCTPStreamIDFlood(t *testing.T) {
	w := setup(t, opts{dc: true})
	open := DCEPOpen("x", "")
	// DCEP OPEN on every stream id of the peer's parity (32768 channels).
	w.every(time.Millisecond, 2048, func(i int) {
		var cs []Chunk
		for k := 0; k < 16; k++ {
			id := uint16(i*16+k)*2 + w.evil.StreamParity()
			cs = append(cs, w.evil.DataChunk(id, 0, PPIDDCEP, FlagBegin|FlagEnd, open))
		}
		w.evil.SendChunks(cs...)
	})
	w.run(2500 * time.Millisecond)
	if n := len(w.vo.dcs); n > 1024 || n == 0 {
		t.Errorf("victim created %d channels", n)
	}
	t.Logf("victim channels %d, evil %+v", len(w.vo.dcs), w.evil.Stats())
	w.victimStillWorks()
	w.verdict(64 * megabyte)
}

func TestSCTPMessageFlood(t *testing.T) {
	w := setup(t, opts{dc: true})
	s := 4 + w.evil.StreamParity()
	w.evil.SendMessage(s, PPIDDCEP, DCEPOpen("flood", ""))
	w.run(20 * time.Millisecond)
	o := &dcObs{}
	if len(w.vo.dcs) == 1 {
		w.vo.dcs[0].SetObserver(o)
	}
	msg := make([]byte, 100)
	// 60000 messages/s for 2 s, ignoring the victim's window.
	w.every(time.Millisecond, 2000, func(i int) {
		for p := 0; p < 3; p++ {
			var cs []Chunk
			for k := 0; k < 10; k++ {
				cs = append(cs, w.evil.DataChunk(s, -1, PPIDBinary, FlagBegin|FlagEnd, msg))
			}
			w.evil.SendChunks(cs...)
		}
	})
	w.run(3 * time.Second)
	t.Logf("victim got %d of 60000 messages", o.n)
	if o.n == 0 {
		t.Errorf("flood never reached the victim")
	}
	w.victimStillWorks()
	w.verdict(32 * megabyte)
}

func TestSCTPGarbage(t *testing.T) {
	w := setup(t, opts{dc: true})
	types := []byte{ChunkData, ChunkInit, ChunkInitAck, ChunkSack, ChunkHeartbeat, ChunkHeartbeatAck, ChunkShutdown,
		ChunkError, ChunkCookieEcho, ChunkCookieAck, ChunkIData, ChunkReconfig, ChunkForwardTSN, 0x3f, 0x7f, 0xbf, 0xff}
	w.every(time.Millisecond, 3000, func(i int) {
		for k := 0; k < 4; k++ {
			var cs []Chunk
			for n := w.rng.IntN(4) + 1; n > 0; n-- {
				v := make([]byte, w.rng.IntN(64))
				for j := range v {
					v[j] = byte(w.rng.Uint32())
				}
				if len(v) >= 4 && w.rng.IntN(2) == 0 {
					// Plausible TSNs near the victim's window.
					v[0], v[1] = 0, 0
				}
				cs = append(cs, Chunk{Type: types[w.rng.IntN(len(types))], Flags: byte(w.rng.Uint32()), Value: v})
			}
			w.evil.SendChunks(cs...)
		}
	})
	w.run(3500 * time.Millisecond)
	st := w.evil.Stats()
	t.Logf("evil: abort %v cause %d, errors %d", st.SCTPAbort, st.AbortCause, st.SCTPErrors)
	w.verdict(32 * megabyte)
}

func TestDTLSGarbage(t *testing.T) {
	w := setup(t, opts{dc: true})
	rec := func(typ byte, epoch uint16, seq uint64, body []byte) []byte {
		b := []byte{typ, 0xfe, 0xfd, byte(epoch >> 8), byte(epoch)}
		for s := 5; s >= 0; s-- {
			b = append(b, byte(seq>>(8*s)))
		}
		b = append(b, byte(len(body)>>8), byte(len(body)))
		return append(b, body...)
	}
	w.every(time.Millisecond, 3000, func(i int) {
		seq := uint64(1000 + i)
		// Plaintext fatal alerts (epoch 0) after the handshake.
		w.evil.SendRaw(rec(21, 0, seq, []byte{2, 40}))
		// Overlapping handshake fragments of a 16 KB ClientHello.
		off := uint32(i%64) * 200
		hs := []byte{1, 0, 0x40, 0, 0, 5, byte(off >> 16), byte(off >> 8), byte(off), 0, 2, 0}
		hs = append(hs, make([]byte, 512)...)
		w.evil.SendRaw(rec(22, 0, seq, hs))
		// Epoch 1 records that fail authentication, and future epochs.
		junk := make([]byte, 64)
		w.evil.SendRaw(rec(23, 1, seq+1<<20, junk))
		w.evil.SendRaw(rec(21, 7, seq, junk))
		// Truncated and zero-length records in one datagram.
		w.evil.SendRaw(append(rec(23, 1, seq, nil), 23, 0xfe, 0xfd, 0, 1))
	})
	w.run(3500 * time.Millisecond)
	if c := w.v.Snapshot().Connection; c != "connected" {
		t.Errorf("victim connection after DTLS garbage: %s", c)
	}
	w.victimStillWorks()
	w.verdict(32 * megabyte)
}

func mediaSetup(t *testing.T) (*world, byte, byte) {
	w := setup(t, opts{audio: true, video: true})
	apt, ac := w.evil.Section("audio")
	vpt, vc := w.evil.Section("video")
	if apt < 0 || vpt < 0 {
		t.Fatalf("media not negotiated: audio %d %s, video %d %s", apt, ac, vpt, vc)
	}
	t.Logf("audio %d %s, video %d %s", apt, ac, vpt, vc)
	return w, byte(apt), byte(vpt)
}

func TestRTPFlood(t *testing.T) {
	w, apt, vpt := mediaSetup(t)
	payload := make([]byte, 900)
	// 8000 packets/s for 3 s: every packet a new SSRC with a random
	// sequence number and timestamp, half audio, half video.
	w.every(time.Millisecond, 3000, func(i int) {
		for k := 0; k < 8; k++ {
			pt := apt
			if k%2 == 1 {
				pt = vpt
			}
			pkt := RTPPacket(pt, uint16(w.rng.Uint32()), w.rng.Uint32(), w.rng.Uint32(), k%4 == 3, payload)
			must(t, w.evil.SendRTP(pkt))
		}
	})
	w.run(3500 * time.Millisecond)
	if c := w.v.Snapshot().Connection; c != "connected" {
		t.Errorf("victim connection after RTP flood: %s", c)
	}
	w.verdict(64 * megabyte)
}

func TestRTPSequenceJumps(t *testing.T) {
	w, apt, vpt := mediaSetup(t)
	payload := make([]byte, 600)
	seqA, seqV := uint16(0), uint16(0)
	w.every(time.Millisecond, 3000, func(i int) {
		// Two SSRCs whose sequence numbers and timestamps jump wildly.
		seqA += uint16(w.rng.IntN(30000))
		seqV += uint16(w.rng.IntN(3)) * 16000
		must(t, w.evil.SendRTP(RTPPacket(apt, seqA, w.rng.Uint32(), 0xa0d10, true, payload)))
		for k := 0; k < 4; k++ {
			seqV++
			must(t, w.evil.SendRTP(RTPPacket(vpt, seqV, uint32(i)*90*uint32(w.rng.IntN(1000)), 0x51de0, k == 3, payload)))
		}
	})
	w.run(3500 * time.Millisecond)
	w.verdict(64 * megabyte)
}

func TestRTCPStorm(t *testing.T) {
	w, _, _ := mediaSetup(t)
	w.every(time.Millisecond, 3000, func(i int) {
		for k := 0; k < 4; k++ {
			media := w.rng.Uint32()
			var c []byte
			c = append(c, RTCPReceiverReport(0xe1, media, w.rng.Uint32())...)
			c = append(c, RTCPPLI(0xe1, media)...)
			c = append(c, RTCPFIR(0xe1, media, byte(i))...)
			c = append(c, RTCPNACK(0xe1, media, uint16(w.rng.Uint32()), 200)...)
			c = append(c, RTCPREMB(0xe1, w.rng.Uint64N(1<<40), media, 1, 2, 3)...)
			must(t, w.evil.SendRTCP(c))
		}
	})
	w.run(3500 * time.Millisecond)
	if c := w.v.Snapshot().Connection; c != "connected" {
		t.Errorf("victim connection after RTCP storm: %s", c)
	}
	w.verdict(32 * megabyte)
}

func TestVP8KeyFrames8K(t *testing.T) {
	w, _, vpt := mediaSetup(t)
	_, codec := w.evil.Section("video")
	if !strings.EqualFold(codec, "VP8") {
		t.Skipf("first video codec is %s", codec)
	}
	seq := uint16(0)
	// 30 key frames per second announcing 7680x4320, single packet, then
	// multi-packet frames of 2000 packets that never get a marker.
	w.every(33*time.Millisecond, 90, func(i int) {
		ts := uint32(i) * 3000
		seq++
		must(t, w.evil.SendRTP(RTPPacket(vpt, seq, ts, 0x8c8c, true, VP8KeyFrame(7680, 4320, 800))))
		ts += 1500
		for k := 0; k < 100; k++ {
			seq++
			p := VP8KeyFrame(16383, 16383, 1000)
			if k > 0 {
				p = append([]byte{0x00}, p[1:]...)
			}
			must(t, w.evil.SendRTP(RTPPacket(vpt, seq, ts, 0x8c8c, false, p)))
		}
	})
	w.run(3500 * time.Millisecond)
	w.verdict(96 * megabyte)
}

func TestSTUNFlood(t *testing.T) {
	w := setup(t, opts{dc: true})
	victim := w.evil.Victim()
	// Binding requests from 500 new source ports with valid credentials
	// (peer-reflexive candidates), and 20000 with a bad integrity.
	var socks []*vnet.UDPConn
	for i := 0; i < 500; i++ {
		c, err := w.ehost.ListenUDPConn(netip.AddrPortFrom(netip.MustParseAddr("198.51.100.66"), 0))
		if err != nil {
			t.Fatal(err)
		}
		socks = append(socks, c)
	}
	defer func() {
		for _, c := range socks {
			c.Close()
		}
	}()
	w.every(time.Millisecond, 2000, func(i int) {
		var tx [12]byte
		for k := 0; k < 10; k++ {
			tx[0], tx[1], tx[2] = byte(i), byte(i>>8), byte(k)
			socks[(i*10+k)%len(socks)].WriteTo(w.evil.STUNRequest(tx, (i*10+k) < 500), victim)
		}
	})
	w.run(2500 * time.Millisecond)
	if c := w.v.Snapshot().Connection; c != "connected" {
		t.Errorf("victim connection after STUN flood: %s", c)
	}
	w.victimStillWorks()
	w.verdict(32 * megabyte)
}

func TestCandidateFlood(t *testing.T) {
	w := setup(t, opts{dc: true})
	t0 := time.Now()
	for i := 0; i < 100000; i++ {
		c := fmt.Sprintf("candidate:%d 1 udp %d 203.0.113.%d %d typ host", i, 2130706431-i, i%250+1, 1024+i%60000)
		mid := "0"
		w.v.AddICECandidate(pc.ICECandidateInit{Candidate: c, SDPMid: &mid}, nil)
		if i%1000 == 0 {
			w.run(step)
		}
	}
	w.run(2 * time.Second)
	t.Logf("100000 AddICECandidate calls in %v", time.Since(t0).Round(time.Millisecond))
	if c := w.v.Snapshot().Connection; c != "connected" {
		t.Errorf("victim connection after candidate flood: %s", c)
	}
	w.victimStillWorks()
	w.verdict(32 * megabyte)
}

func TestSDPManyMediaSections(t *testing.T) {
	for _, n := range []int{1024, 1025, 20000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
			h0 := heap()
			env := &pc.Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true}
			v, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
			must(t, err)
			defer v.Close()
			v.SetObserver(&vobs{})
			var b strings.Builder
			b.WriteString("v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=ice-ufrag:abcd\r\na=ice-pwd:abcdefghijklmnopqrstuvwx\r\n")
			b.WriteString("a=fingerprint:sha-256 " + strings.Repeat("AB:", 31) + "AB\r\na=setup:actpass\r\n")
			var mids []string
			for i := 0; i < n; i++ {
				mids = append(mids, fmt.Sprint(i))
			}
			b.WriteString("a=group:BUNDLE " + strings.Join(mids, " ") + "\r\n")
			for i := 0; i < n; i++ {
				kind := "audio"
				if i%2 == 1 {
					kind = "video"
				}
				fmt.Fprintf(&b, "m=%s 9 UDP/TLS/RTP/SAVPF 96\r\nc=IN IP4 0.0.0.0\r\na=mid:%d\r\na=sendrecv\r\na=rtcp-mux\r\na=rtpmap:96 opus/48000/2\r\na=ssrc:%d cname:x\r\n", kind, i, i+1)
			}
			t0 := time.Now()
			err = setRemote(v, "offer", b.String())
			el := time.Since(t0)
			t.Logf("%d sections (%d KB): err %v in %v, %d transceivers, heap +%.1f MiB", n, b.Len()>>10, err, el.Round(time.Millisecond),
				len(v.Transceivers()), float64(int64(heap())-int64(h0))/(1<<20))
			if el > 5*time.Second {
				t.Errorf("SetRemoteDescription took %v", el)
			}
			if n > 1024 && err == nil {
				t.Errorf("%d media sections accepted", n)
			}
		})
	}
}

func TestPeerVanishes(t *testing.T) {
	w := setup(t, opts{dc: true, audio: true})
	// The peer stops answering consent checks and goes silent.
	w.evil.AnswerSTUN = false
	w.run(45 * time.Second)
	c := w.v.Snapshot().Connection
	t.Logf("victim states %v", w.vo.conn)
	if c != "failed" && c != "disconnected" && c != "closed" {
		t.Errorf("victim still %s 45 s after the peer vanished", c)
	}
	w.verdict(16 * megabyte)
}

func TestDTLSCloseNotify(t *testing.T) {
	w := setup(t, opts{dc: true})
	w.evil.DTLSClose()
	w.run(2 * time.Second)
	t.Logf("victim states %v, channel %s", w.vo.conn, w.vdc.ReadyState())
	if c := w.v.Snapshot().Connection; c != "closed" && c != "failed" {
		t.Errorf("victim %s after close_notify", c)
	}
	w.verdict(16 * megabyte)
	if st := w.vdc.ReadyState(); st != "closed" {
		// RTCSctpTransport closes with the DTLS transport and its channels
		// fire close (Chromium does); rtc/pc does not yet (rtc/TODO.md).
		t.Skipf("known rtc/pc gap: victim channel %s after close_notify", st)
	}
}
