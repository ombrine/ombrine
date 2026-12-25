package pc

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/rtp"
	"browser/rtc/sdp"
	"browser/rtc/vjb"
)

type stubVideoDecoder struct {
	frames []*video.Frame
}

func (d *stubVideoDecoder) Configure([]byte, int, int) error            { return nil }
func (d *stubVideoDecoder) Decode(media.Sample) ([]*video.Frame, error) { return d.frames, nil }
func (d *stubVideoDecoder) Flush() []*video.Frame                       { return nil }
func (d *stubVideoDecoder) Close()                                      {}

type countingVideoSink struct {
	n int
}

func (s *countingVideoSink) OnFrame(*video.Frame, time.Time) { s.n++ }

// TestSecDecodeEnforcesMaxVideoDimsAndNilFrame verifies that decodeSample:
//  1. Enforces Limits.MaxVideoWidth / MaxVideoHeight / MaxVideoPixels before
//     Configure and before publishing decoded frames.
//  2. Does not panic if a decoder returns a nil *video.Frame element.
func TestSecDecodeEnforcesMaxVideoDimsAndNilFrame(t *testing.T) {
	lim := rtc.DefaultLimits()
	lim.MaxVideoWidth = 640
	lim.MaxVideoHeight = 480
	lim.MaxVideoPixels = 640 * 480

	p := &PeerConnection{
		env:    &Env{Clock: rtc.SystemClock, Inline: true},
		limits: lim,
		budget: rtc.NewBudget(nil, rtc.PageCaps(lim)),
	}
	tc := &transportController{p: p}
	src := newRemoteSource(mstream.Video)
	rx := &rxState{
		t: &Transceiver{receiver: &Receiver{source: src}},
	}
	jb := vjb.New(vjb.Config{Limits: lim})

	// Case 1: oversized dimensions (4096x2160 > 640x480) must be rejected.
	d1 := &decodeWorker{
		tc:    tc,
		rx:    rx,
		jb:    jb,
		codec: negCodec{desc: codecDesc{Name: "test-sec-oversize"}},
		dec:   &stubVideoDecoder{frames: []*video.Frame{{Width: 4096, Height: 2160}}},
	}
	sink := &countingVideoSink{}
	src.AddVideoSink(sink, mstream.Wants{})
	d1.decodeSample(media.Sample{Key: true, Data: []byte{1}}, 4096, 2160, time.Now())
	if sink.n != 0 {
		t.Fatalf("decodeSample published %d oversized 4096x2160 frames exceeding MaxVideoWidth=640", sink.n)
	}

	// Case 2: decoder returning a nil *video.Frame element must NOT panic.
	d2 := &decodeWorker{
		tc:    tc,
		rx:    rx,
		jb:    jb,
		codec: negCodec{desc: codecDesc{Name: "test-sec-nil"}},
		dec:   &stubVideoDecoder{frames: []*video.Frame{nil}},
	}
	d2.decodeSample(media.Sample{Key: true, Data: []byte{1}}, 320, 240, time.Now())
}

// TestSecUnsignalledSSRCFloodDoesNotBlockSignalled verifies that flooding
// unsignalled SSRCs is capped at Limits.MaxUnsignalledSSRCs (with eviction)
// and cannot prevent subsequent signalled SSRCs from binding.
func TestSecUnsignalledSSRCFloodDoesNotBlockSignalled(t *testing.T) {
	lim := rtc.DefaultLimits()
	lim.MaxUnsignalledSSRCs = 4
	p := &PeerConnection{
		env:    &Env{Clock: rtc.SystemClock, Inline: true},
		limits: lim,
	}
	tr := &Transceiver{mid: "0"}
	rx := &rxState{
		t:      tr,
		midExt: 1,
	}
	tc := &transportController{
		p:         p,
		rx:        map[*Transceiver]*rxState{tr: rx},
		bySSRC:    map[uint32]*rxState{},
		signalled: map[uint32]*rxState{},
	}

	// Flood 200 distinct unsignalled SSRCs carrying MID "0".
	for ssrc := uint32(1); ssrc <= 200; ssrc++ {
		h := &rtp.Header{
			SSRC:       ssrc,
			ExtProfile: rtp.ProfileOneByte,
			Ext:        []rtp.Extension{{ID: 1, Value: []byte("0")}},
		}
		tc.bindSSRC(h)
	}
	if len(tc.bySSRC) > lim.MaxUnsignalledSSRCs {
		t.Fatalf("unsignalled SSRC table grew to %d exceeding MaxUnsignalledSSRCs=%d",
			len(tc.bySSRC), lim.MaxUnsignalledSSRCs)
	}
	// A newly signalled SSRC must always succeed in binding.
	tc.bindSignalled(0xdeadbeef, rx)
	if tc.bySSRC[0xdeadbeef] != rx {
		t.Fatalf("bindSignalled failed after unsignalled SSRC flood")
	}
}

// TestSecFirstTransportFollowsBundleTag verifies that firstTransport selects
// the BUNDLE-tag m-section (e.g. mid "1" in "a=group:BUNDLE 1 0") rather than
// blindly taking m-line 0.
func TestSecFirstTransportFollowsBundleTag(t *testing.T) {
	raw := "v=0\r\n" +
		"o=- 1 1 IN IP4 127.0.0.1\r\n" +
		"s=-\r\n" +
		"t=0 0\r\n" +
		"a=group:BUNDLE 1 0\r\n" +
		"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:0\r\n" +
		"m=video 9 UDP/TLS/RTP/SAVPF 96\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:1\r\n" +
		"a=ice-ufrag:tagufrag\r\n" +
		"a=ice-pwd:tagpassword123456789012\r\n" +
		"a=fingerprint:sha-256 00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\n" +
		"a=setup:actpass\r\n"
	s, err := sdp.Parse(raw, rtc.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	tr := firstTransport(s)
	if tr.Ufrag != "tagufrag" {
		t.Fatalf("firstTransport returned ufrag=%q from m-line 0 instead of BUNDLE-tag mid '1' ('tagufrag')", tr.Ufrag)
	}
}

// TestSecAlternatingSSRCsRateLimited verifies that rapidly alternating between
// two SSRCs bound to one video transceiver does not respawn decodeWorker on
// every packet.
func TestSecAlternatingSSRCsRateLimited(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	lim := rtc.DefaultLimits()
	p := &PeerConnection{
		env:    &Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true},
		limits: lim,
		budget: rtc.NewBudget(nil, rtc.PageCaps(lim)),
		loop:   newLoop(true, clk.Scheduler()),
	}
	src := newRemoteSource(mstream.Video)
	tr := &Transceiver{pc: p, mid: "0", kind: mstream.Video, receiver: &Receiver{source: src, track: mstream.NewTrack(src)}}
	rx := &rxState{
		t:      tr,
		kind:   mstream.Video,
		midExt: 1,
		codecs: map[uint8]negCodec{96: {PT: 96, desc: codecDesc{Name: media.CodecVP8, ClockRate: 90000}}},
		rtxApt: map[uint8]uint8{},
	}
	tc := &transportController{
		p:         p,
		rx:        map[*Transceiver]*rxState{tr: rx},
		bySSRC:    map[uint32]*rxState{0x11111111: rx, 0x22222222: rx},
		signalled: map[uint32]*rxState{0x11111111: rx, 0x22222222: rx},
	}

	var prevDec *decodeWorker
	spawns := 0
	for i := 0; i < 100; i++ {
		ssrc := uint32(0x11111111)
		if i%2 == 1 {
			ssrc = 0x22222222
		}
		h := rtp.Header{
			PayloadType:    96,
			SequenceNumber: uint16(i + 1),
			Timestamp:      uint32(i * 3000),
			SSRC:           ssrc,
			Marker:         true,
		}
		pkt, err := rtp.AppendPacket(nil, &h, []byte{0x10, 0x00, 0x00, 0x00})
		if err != nil {
			t.Fatal(err)
		}
		p.loop.do(func() {
			tc.handleRTP(pkt)
			if rx.dec != prevDec {
				spawns++
				prevDec = rx.dec
			}
		})
		clk.Advance(time.Millisecond)
	}
	p.loop.close(func() {
		if rx.dec != nil {
			rx.dec.stop()
		}
	}, time.Second)
	if spawns > 5 {
		t.Fatalf("alternating SSRCs spawned %d decodeWorkers over 100ms (decoder storm)", spawns)
	}
}

// TestSecAudioSSRCFloodAndUnknownPTNoReset verifies that:
//  1. Rapidly flooding distinct unsignalled audio SSRCs does not reallocate
//     neteq.Stream on every packet.
//  2. A packet with an unknown payload type on a new SSRC does not reset an
//     active audio receiver's ssrc or neteq stream.
func TestSecAudioSSRCFloodAndUnknownPTNoReset(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	lim := rtc.DefaultLimits()
	p := &PeerConnection{
		env:    &Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true},
		limits: lim,
		budget: rtc.NewBudget(nil, rtc.PageCaps(lim)),
		loop:   newLoop(true, clk.Scheduler()),
	}
	src := newRemoteSource(mstream.Audio)
	tr := &Transceiver{pc: p, mid: "0", kind: mstream.Audio, receiver: &Receiver{source: src, track: mstream.NewTrack(src)}}
	rx := &rxState{
		t:      tr,
		kind:   mstream.Audio,
		midExt: 1,
		codecs: map[uint8]negCodec{111: {PT: 111, desc: codecDesc{Name: media.CodecOpus, ClockRate: 48000, Channels: 2}}},
		rtxApt: map[uint8]uint8{},
	}
	tc := &transportController{
		p:         p,
		rx:        map[*Transceiver]*rxState{tr: rx},
		bySSRC:    map[uint32]*rxState{},
		signalled: map[uint32]*rxState{},
	}

	// Establish active audio stream on SSRC 0x1000.
	sendAudio := func(ssrc uint32, pt uint8, seq uint16) {
		h := rtp.Header{
			PayloadType:    pt,
			SequenceNumber: seq,
			Timestamp:      uint32(seq) * 960,
			SSRC:           ssrc,
			ExtProfile:     rtp.ProfileOneByte,
			Ext:            []rtp.Extension{{ID: 1, Value: []byte("0")}},
		}
		pkt, err := rtp.AppendPacket(nil, &h, []byte{0xf8, 0xff, 0xfe})
		if err != nil {
			t.Fatal(err)
		}
		p.loop.do(func() { tc.handleRTP(pkt) })
	}

	sendAudio(0x1000, 111, 1)
	if rx.neteq == nil || rx.ssrc != 0x1000 {
		t.Fatalf("initial audio packet did not initialize neteq/ssrc")
	}
	activeNetEq := rx.neteq

	// An unknown payload type (PT 99) on a different SSRC must NOT reset the
	// active stream's ssrc or neteq.
	clk.Advance(time.Second)
	sendAudio(0x9999, 99, 1)
	if rx.ssrc != 0x1000 || rx.neteq != activeNetEq {
		t.Fatalf("unknown payload type reset active audio stream: ssrc=%#x neteqChanged=%v",
			rx.ssrc, rx.neteq != activeNetEq)
	}

	// Now flood 100 distinct unsignalled SSRCs over 100ms; neteq reallocations
	// must be rate-limited (at most 1 switch in 250ms, not 100).
	seen := map[any]struct{}{rx.neteq: {}}
	for i := 0; i < 100; i++ {
		sendAudio(uint32(0x2000+i), 111, uint16(i+1))
		if rx.neteq != nil {
			seen[rx.neteq] = struct{}{}
		}
		clk.Advance(time.Millisecond)
	}
	if len(seen) > 3 {
		t.Fatalf("audio SSRC flood allocated %d distinct neteq.Stream instances over 100ms", len(seen))
	}
	p.loop.close(nil, time.Second)
}

// TestSecVideoCodecSwitchRateLimited verifies that alternating between two
// negotiated video payload types on the same SSRC does not respawn decodeWorker
// on every packet.
func TestSecVideoCodecSwitchRateLimited(t *testing.T) {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	lim := rtc.DefaultLimits()
	p := &PeerConnection{
		env:    &Env{Clock: clk, Scheduler: clk.Scheduler(), Inline: true},
		limits: lim,
		budget: rtc.NewBudget(nil, rtc.PageCaps(lim)),
		loop:   newLoop(true, clk.Scheduler()),
	}
	src := newRemoteSource(mstream.Video)
	tr := &Transceiver{pc: p, mid: "0", kind: mstream.Video, receiver: &Receiver{source: src, track: mstream.NewTrack(src)}}
	rx := &rxState{
		t:    tr,
		kind: mstream.Video,
		codecs: map[uint8]negCodec{
			96: {PT: 96, desc: codecDesc{Name: media.CodecVP8, ClockRate: 90000}},
			98: {PT: 98, desc: codecDesc{Name: media.CodecVP9, ClockRate: 90000}},
		},
		rtxApt: map[uint8]uint8{},
	}
	tc := &transportController{
		p:         p,
		rx:        map[*Transceiver]*rxState{tr: rx},
		bySSRC:    map[uint32]*rxState{0x11111111: rx},
		signalled: map[uint32]*rxState{0x11111111: rx},
	}

	var prevDec *decodeWorker
	spawns := 0
	for i := 0; i < 100; i++ {
		pt := uint8(96)
		if i%2 == 1 {
			pt = 98
		}
		h := rtp.Header{
			PayloadType:    pt,
			SequenceNumber: uint16(i + 1),
			Timestamp:      uint32(i * 3000),
			SSRC:           0x11111111,
			Marker:         true,
		}
		pkt, err := rtp.AppendPacket(nil, &h, []byte{0x10, 0x00, 0x00, 0x00})
		if err != nil {
			t.Fatal(err)
		}
		p.loop.do(func() {
			tc.handleRTP(pkt)
			if rx.dec != prevDec {
				spawns++
				prevDec = rx.dec
			}
		})
		clk.Advance(time.Millisecond)
	}
	p.loop.close(func() {
		if rx.dec != nil {
			rx.dec.stop()
		}
	}, time.Second)
	if spawns > 5 {
		t.Fatalf("alternating video payload types spawned %d decodeWorkers over 100ms (decoder storm)", spawns)
	}
}

// TestSecDecodePixelRateZeroDimsAndResolutionUpgrade verifies that
// ResDecodePixelRate is charged against decoded frame dimensions even when:
//  1. The depacketizer reports 0x0 dimensions (AV1, VP9 without SS).
//  2. The stream upgrades resolution mid-stream (e.g. 16x16 -> 1920x1080).
func TestSecDecodePixelRateZeroDimsAndResolutionUpgrade(t *testing.T) {
	lim := rtc.DefaultLimits()
	lim.MaxDecodePixelsPerSecond = 640 * 480 * 30

	mkWorker := func(dec video.Decoder) (*decodeWorker, *rtc.Budget, *countingVideoSink) {
		bud := rtc.NewBudget(nil, rtc.PageCaps(lim))
		p := &PeerConnection{
			env:    &Env{Clock: rtc.SystemClock, Inline: true},
			limits: lim,
			budget: bud,
		}
		tc := &transportController{p: p}
		src := newRemoteSource(mstream.Video)
		sink := &countingVideoSink{}
		src.AddVideoSink(sink, mstream.Wants{})
		rx := &rxState{t: &Transceiver{receiver: &Receiver{source: src}}}
		jb := vjb.New(vjb.Config{Limits: lim})
		d := &decodeWorker{
			tc:    tc,
			rx:    rx,
			jb:    jb,
			codec: negCodec{desc: codecDesc{Name: "test-sec-pxrate"}},
			dec:   dec,
		}
		return d, bud, sink
	}

	// Case 1a: 0x0 depacketizer dimensions (AV1/VP9) decoding a 1920x1080 frame
	// exceeds MaxDecodePixelsPerSecond (640x480x30) and must be rejected.
	d1, bud1, sink1 := mkWorker(&stubVideoDecoder{frames: []*video.Frame{{Width: 1920, Height: 1080}}})
	d1.decodeSample(media.Sample{Key: true, Data: []byte{1}}, 0, 0, time.Now())
	if sink1.n != 0 {
		t.Fatalf("0x0 depacketizer dims bypassed ResDecodePixelRate and published %d 1080p frames", sink1.n)
	}
	if used := bud1.Used(rtc.ResDecodePixelRate); used != 0 {
		t.Fatalf("ResDecodePixelRate leaked after budget rejection: used=%d", used)
	}
	if d1.dec != nil {
		t.Fatalf("decoder was not closed after ResDecodePixelRate rejection")
	}

	// Case 1b: 0x0 depacketizer dimensions decoding a 320x240 frame within budget
	// succeeds and charges 320*240*30.
	d1b, bud1b, sink1b := mkWorker(&stubVideoDecoder{frames: []*video.Frame{{Width: 320, Height: 240}}})
	d1b.decodeSample(media.Sample{Key: true, Data: []byte{1}}, 0, 0, time.Now())
	if sink1b.n != 1 {
		t.Fatalf("within-budget 320x240 frame published=%d, want 1", sink1b.n)
	}
	if want := int64(320 * 240 * 30); bud1b.Used(rtc.ResDecodePixelRate) != want {
		t.Fatalf("ResDecodePixelRate used=%d, want %d", bud1b.Used(rtc.ResDecodePixelRate), want)
	}
	d1b.closeDecoder()
	if used := bud1b.Used(rtc.ResDecodePixelRate); used != 0 {
		t.Fatalf("ResDecodePixelRate not released on closeDecoder: used=%d", used)
	}

	// Case 2: mid-stream resolution upgrade from 16x16 to 1920x1080 must charge
	// the delta and fail when exceeding MaxDecodePixelsPerSecond.
	dec2 := &stubVideoDecoder{frames: []*video.Frame{{Width: 16, Height: 16}}}
	d2, bud2, sink2 := mkWorker(dec2)
	d2.decodeSample(media.Sample{Key: true, Data: []byte{1}}, 16, 16, time.Now())
	if sink2.n != 1 || bud2.Used(rtc.ResDecodePixelRate) != 16*16*30 {
		t.Fatalf("initial 16x16 frame: published=%d used=%d", sink2.n, bud2.Used(rtc.ResDecodePixelRate))
	}
	dec2.frames = []*video.Frame{{Width: 1920, Height: 1080}}
	d2.decodeSample(media.Sample{Key: true, Data: []byte{2}}, 16, 16, time.Now())
	if sink2.n != 1 {
		t.Fatalf("mid-stream upgrade to 1920x1080 bypassed ResDecodePixelRate: published=%d, want 1", sink2.n)
	}
	if used := bud2.Used(rtc.ResDecodePixelRate); used != 0 {
		t.Fatalf("ResDecodePixelRate leaked after mid-stream upgrade rejection: used=%d", used)
	}
	if d2.dec != nil {
		t.Fatalf("decoder was not closed after mid-stream ResDecodePixelRate rejection")
	}
}
