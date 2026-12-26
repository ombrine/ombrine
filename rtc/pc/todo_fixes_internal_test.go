package pc

import (
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/codec/audio"
	"browser/media/mstream"
	"browser/rtc/rtcp"
	"browser/rtc/rtp"
	"browser/rtc/sdp"
)

// TestPlayoutDelayAndJitterBufferTargetWiring verifies that the negotiated
// playout-delay extension id is passed to vjb.Config and that
// Receiver.SetJitterBufferTarget forwards to neteq.SetMinimumDelay.
func TestPlayoutDelayAndJitterBufferTargetWiring(t *testing.T) {
	AddTestCodecs()
	fake.Register()
	fake.RegisterAudio()

	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	capTr := &captureTransport{}
	env := &Env{
		Clock:        clk,
		Scheduler:    clk.Scheduler(),
		Inline:       true,
		NewTransport: func(bool) (Transport, error) { return capTr, nil },
		Codecs: func(k mstream.Kind, _ bool) []string {
			if k == mstream.Audio {
				return []string{TestAudioCodec}
			}
			return []string{TestVideoCodec}
		},
	}
	p, err := New(env, Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	ta, err := p.AddTransceiver(mstream.Audio, nil, TransceiverInit{Direction: "recvonly"})
	if err != nil {
		t.Fatal(err)
	}
	tv, err := p.AddTransceiver(mstream.Video, nil, TransceiverInit{Direction: "recvonly"})
	if err != nil {
		t.Fatal(err)
	}

	// Build a minimal rxState directly via updateMedia path by setting negotiated fields.
	p.mu.Lock()
	ta.mid, ta.currentDirection = "0", "recvonly"
	ta.recvCodecs = []negCodec{{desc: codecDesc{Name: TestAudioCodec, SDPName: "opus", Kind: mstream.Audio, ClockRate: 48000, Channels: 2}, PT: 111}}
	tv.mid, tv.currentDirection = "1", "recvonly"
	tv.recvCodecs = []negCodec{{desc: codecDesc{Name: TestVideoCodec, SDPName: "VP8", Kind: mstream.Video, ClockRate: 90000, RTPFormat: "vp8"}, PT: 96}}
	tv.recvExt = []sdp.Extmap{{ID: 5, URI: extPlayoutDelay}}
	p.ensureTransport()
	ctrl := p.tc
	ctrl.tr = &captureTransport{}
	p.mu.Unlock()

	// Set jitterBufferTarget BEFORE audio packets arrive.
	ta.Receiver().SetJitterBufferTarget(180 * time.Millisecond)

	ctrl.updateMedia()

	// Feed one audio packet so neteq is instantiated.
	var ah rtp.Header
	ah.PayloadType, ah.SequenceNumber, ah.Timestamp, ah.SSRC = 111, 1, 960, 0x1111
	apkt, err := rtp.AppendPacket(nil, &ah, []byte{1, 2, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.handleRTP(apkt)

	rxA := ctrl.rx[ta]
	if rxA == nil || rxA.neteq == nil {
		t.Fatal("audio neteq not created")
	}
	if got := rxA.neteq.Stats().TargetDelay; got < 180*time.Millisecond {
		t.Fatalf("neteq TargetDelay = %v, want >= 180ms from SetJitterBufferTarget", got)
	}
	// Live update after neteq already exists.
	ta.Receiver().SetJitterBufferTarget(240 * time.Millisecond)
	if got := rxA.neteq.Stats().TargetDelay; got < 240*time.Millisecond {
		t.Fatalf("neteq TargetDelay after live update = %v, want >= 240ms", got)
	}

	// Feed one video packet with playout-delay extension (min=0, max=0) and verify vjb applied it.
	nowV := clk.Now()
	var vh rtp.Header
	vh.PayloadType, vh.SequenceNumber, vh.Timestamp, vh.SSRC, vh.Marker = 96, 1, 3000, 0x2222, true
	vh.ExtProfile = rtp.ProfileOneByte
	_ = vh.SetExtension(5, []byte{0, 0, 0})
	// Minimal VP8 key frame payload.
	vpay := []byte{0x90, 0x80, 0x80, 0x01, 0x00, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x01, 0xf0, 0x00}
	vpkt, err := rtp.AppendPacket(nil, &vh, vpay)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.handleRTP(vpkt)

	rxV := ctrl.rx[tv]
	if rxV == nil || rxV.vjb == nil {
		t.Fatal("video vjb not created")
	}
	if rxV.playoutDelayExt != 5 {
		t.Fatalf("rxV.playoutDelayExt = %d, want 5", rxV.playoutDelayExt)
	}
	if f, _ := rxV.vjb.NextFrame(nowV); f != nil {
		if !f.RenderTime.Equal(nowV) {
			t.Fatalf("playout-delay 0/0 extension not applied: RenderTime=%v want %v", f.RenderTime, nowV)
		}
	} else if pl := rxV.vjb.Playout(); !pl.Valid || !pl.At.Equal(nowV) {
		t.Fatalf("playout-delay 0/0 extension not applied: playout=%+v want At=%v", pl, nowV)
	}
}

// TestFIRFallbackWhenPLINotNegotiated verifies that pollRx sends an RTCP FIR
// when ccm fir is negotiated without nack pli.
func TestFIRFallbackWhenPLINotNegotiated(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	env := &Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true}
	p, err := New(env, Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	tv, err := p.AddTransceiver(mstream.Video, nil, TransceiverInit{Direction: "recvonly"})
	if err != nil {
		t.Fatal(err)
	}
	capTr := &captureTransport{}
	p.mu.Lock()
	tv.mid, tv.currentDirection = "0", "recvonly"
	tv.recvCodecs = []negCodec{{desc: codecDesc{Name: "vp8", SDPName: "VP8", Kind: mstream.Video, ClockRate: 90000}, PT: 96, FB: []string{"ccm fir"}}}
	p.ensureTransport()
	ctrl := p.tc
	ctrl.tr = capTr
	p.mu.Unlock()

	ctrl.updateMedia()

	var vh rtp.Header
	vh.PayloadType, vh.SequenceNumber, vh.Timestamp, vh.SSRC, vh.Marker = 96, 1, 3000, 0x3333, true
	vpay := []byte{0x90, 0x80, 0x80, 0x01, 0x01, 0x00, 0x00, 0x00} // non-key frame
	vpkt, _ := rtp.AppendPacket(nil, &vh, vpay)
	ctrl.handleRTP(vpkt)

	rxV := ctrl.rx[tv]
	if rxV == nil || rxV.vjb == nil {
		t.Fatal("vjb not created")
	}
	rxV.vjb.RequestKeyFrame()
	ctrl.pollRx(rxV)

	gotFIR, gotPLI := false, false
	for _, pkt := range capTr.rtcp {
		_ = rtcp.UnmarshalLimit(pkt, 16, func(pk rtcp.Packet) {
			switch pk.(type) {
			case *rtcp.FIR:
				gotFIR = true
			case *rtcp.PLI:
				gotPLI = true
			}
		})
	}
	if !gotFIR || gotPLI {
		t.Fatalf("expected FIR without PLI when only ccm fir negotiated; gotFIR=%v gotPLI=%v", gotFIR, gotPLI)
	}
}

// TestLipSyncWiring verifies that audio and video receivers sharing a remote
// msid stream synchronize playout via vjb.Sync when periodic RTCP reports run.
func TestLipSyncWiring(t *testing.T) {
	AddTestCodecs()
	fake.Register()
	fake.RegisterAudio()

	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	capTr := &captureTransport{}
	env := &Env{
		Clock:        clk,
		Scheduler:    clk.Scheduler(),
		Inline:       true,
		NewTransport: func(bool) (Transport, error) { return capTr, nil },
		Codecs: func(k mstream.Kind, _ bool) []string {
			if k == mstream.Audio {
				return []string{TestAudioCodec}
			}
			return []string{TestVideoCodec}
		},
	}
	p, err := New(env, Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	// Apply a remote offer with audio and video in the same msid stream "av1".
	offerSDP := "v=0\r\n" +
		"o=- 1 1 IN IP4 127.0.0.1\r\n" +
		"s=-\r\n" +
		"t=0 0\r\n" +
		"a=group:BUNDLE 0 1\r\n" +
		"m=audio 9 UDP/TLS/RTP/SAVPF 63\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:0\r\n" +
		"a=ice-ufrag:ufrag123\r\n" +
		"a=ice-pwd:password1234567890123456\r\n" +
		"a=fingerprint:sha-256 00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00\r\n" +
		"a=setup:actpass\r\n" +
		"a=sendonly\r\n" +
		"a=msid:av1 trackA\r\n" +
		"a=rtcp-mux\r\n" +
		"a=rtpmap:63 X-FAKE-AUDIO/48000/2\r\n" +
		"a=ssrc:1001 cname:remote\r\n" +
		"m=video 9 UDP/TLS/RTP/SAVPF 120\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:1\r\n" +
		"a=ice-ufrag:ufrag123\r\n" +
		"a=ice-pwd:password1234567890123456\r\n" +
		"a=fingerprint:sha-256 00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00:00\r\n" +
		"a=setup:actpass\r\n" +
		"a=sendonly\r\n" +
		"a=msid:av1 trackV\r\n" +
		"a=rtcp-mux\r\n" +
		"a=rtpmap:120 X-FAKE-VIDEO/90000\r\n" +
		"a=ssrc:2002 cname:remote\r\n"

	var opErr error
	p.SetRemoteDescription("offer", offerSDP, func(e error) { opErr = e })
	if opErr != nil {
		t.Fatalf("SRD: %v", opErr)
	}
	var ans string
	p.CreateAnswer(func(s string, e error) { ans, opErr = s, e })
	if opErr != nil {
		t.Fatalf("CreateAnswer: %v", opErr)
	}
	p.SetLocalDescription("answer", ans, func(e error) { opErr = e })
	if opErr != nil {
		t.Fatalf("SLD: %v", opErr)
	}
	ctrl := p.tc

	var rxA, rxV *rxState
	for _, rx := range ctrl.rx {
		if rx.kind == mstream.Audio {
			rxA = rx
		} else {
			rxV = rx
		}
	}
	if rxA == nil || rxV == nil {
		t.Fatalf("missing rx states: audio=%v video=%v", rxA, rxV)
	}

	// Insert audio and video packets so neteq and vjb initialize and have valid Playout().
	enc, err := audio.NewEncoder(TestAudioCodec)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := enc.Configure(audio.EncoderConfig{SampleRate: 48000, Channels: 2, FrameDuration: 20 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	apayBuf := make([]byte, 256)
	an, err := enc.Encode(make([]float32, 960*2), apayBuf)
	if err != nil {
		t.Fatal(err)
	}
	now := clk.Now()
	var ah rtp.Header
	ah.PayloadType, ah.SequenceNumber, ah.Timestamp, ah.SSRC = 63, 1, 48000, 1001
	apkt, _ := rtp.AppendPacket(nil, &ah, apayBuf[:an])
	ctrl.handleRTP(apkt)
	pcm := make([]float32, 960)
	for i := 0; i < 5; i++ {
		clk.Advance(10 * time.Millisecond)
		rxA.t.receiver.ReadAudio(clk.Now(), pcm)
	}
	if !rxA.neteq.Playout().Valid {
		t.Fatal("audio neteq Playout not valid after feeding fake audio packet")
	}

	var vh rtp.Header
	vh.PayloadType, vh.SequenceNumber, vh.Timestamp, vh.SSRC, vh.Marker = 120, 1, 90000, 2002, true
	vpay := []byte{0x90, 0x80, 0x80, 0x01, 0x00, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x01, 0xf0, 0x00}
	vpkt, _ := rtp.AppendPacket(nil, &vh, vpay)
	ctrl.handleRTP(vpkt)
	clk.Advance(30 * time.Millisecond)
	_, _ = rxV.vjb.NextFrame(clk.Now())

	// Feed RTCP SenderReports showing audio was captured 200 ms AFTER video
	// for the same playout instant (video is 200 ms late, or audio 200 ms late).
	srTime := now
	srAudio := &rtcp.SenderReport{SSRC: 1001, NTPTime: ntpTime(srTime.Add(-200 * time.Millisecond)), RTPTime: 48000}
	srVideo := &rtcp.SenderReport{SSRC: 2002, NTPTime: ntpTime(srTime), RTPTime: 90000}
	srBytes, err := rtcp.Marshal(nil, srAudio, srVideo)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.handleRTCP(srBytes)

	baseVideoTarget := rxV.vjb.Stats().TargetDelay
	baseAudioTarget := rxA.neteq.Stats().TargetDelay

	// Run periodic report ticks (where lip sync updates).
	for i := 0; i < 4; i++ {
		ctrl.sendReports()
	}

	afterVideoTarget := rxV.vjb.Stats().TargetDelay
	afterAudioTarget := rxA.neteq.Stats().TargetDelay
	if afterVideoTarget == baseVideoTarget && afterAudioTarget == baseAudioTarget {
		t.Fatalf("lip sync did not adjust playout target (video %v->%v, audio %v->%v)",
			baseVideoTarget, afterVideoTarget, baseAudioTarget, afterAudioTarget)
	}
}

type captureTransport struct {
	rtcp [][]byte
}

func (c *captureTransport) WriteRTP([]byte) error { return nil }
func (c *captureTransport) WriteRTCP(b []byte) error {
	c.rtcp = append(c.rtcp, append([]byte(nil), b...))
	return nil
}
func (c *captureTransport) WriteSCTP([]byte) error      { return nil }
func (c *captureTransport) SetHandler(TransportHandler) {}
func (c *captureTransport) State() TransportState       { return TransportConnected }
func (c *captureTransport) Close() error                { return nil }
