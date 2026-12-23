package rtp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"browser/rtc"
)

func TestHeaderRoundTrip(t *testing.T) {
	for _, prof := range []uint16{0, ProfileOneByte, ProfileTwoByte} {
		h := Header{Marker: true, PayloadType: 96, SequenceNumber: 65535, Timestamp: 0xDEADBEEF, SSRC: 0x01020304,
			CSRC: []uint32{7, 8}, ExtProfile: prof, PaddingLen: 3}
		_ = h.SetExtension(1, []byte{0xAA, 0xBB})
		_ = h.SetExtension(3, []byte("mid0"))
		if prof == ProfileTwoByte {
			_ = h.SetExtension(200, make([]byte, 20))
		}
		pkt, err := AppendPacket(nil, &h, []byte("payload"))
		if err != nil {
			t.Fatal(err)
		}
		var g Header
		if err := g.Unmarshal(pkt); err != nil {
			t.Fatalf("profile %x: %v", prof, err)
		}
		if g.Marker != h.Marker || g.PayloadType != 96 || g.SequenceNumber != 65535 || g.Timestamp != 0xDEADBEEF ||
			g.SSRC != 0x01020304 || len(g.CSRC) != 2 || g.CSRC[1] != 8 || g.PaddingLen != 3 {
			t.Fatalf("profile %x: got %+v", prof, g)
		}
		if !bytes.Equal(g.Payload(pkt), []byte("payload")) {
			t.Fatalf("payload %q", g.Payload(pkt))
		}
		if !bytes.Equal(g.GetExtension(1), []byte{0xAA, 0xBB}) || string(g.GetExtension(3)) != "mid0" {
			t.Fatalf("extensions %+v", g.Ext)
		}
		want := prof
		if want == 0 {
			want = ProfileOneByte
		}
		if g.ExtProfile != want {
			t.Fatalf("profile %x, want %x", g.ExtProfile, want)
		}
	}
}

func TestHeaderKnownBytes(t *testing.T) {
	// V=2 X=1 CC=0, M=1 PT=111, seq 0x1234, ts 0x11223344, ssrc 0x55667788,
	// one-byte extension block: id 1 len 2 (3 bytes: abs-send-time... ) id 3 len 1, padding.
	pkt := []byte{
		0x90, 0xEF, 0x12, 0x34, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
		0xBE, 0xDE, 0x00, 0x02,
		0x12, 0x01, 0x02, 0x03, 0x30, 0x2A, 0x00, 0x00,
		0xDE, 0xAD,
	}
	var h Header
	if err := h.Unmarshal(pkt); err != nil {
		t.Fatal(err)
	}
	if !h.Marker || h.PayloadType != 111 || h.SequenceNumber != 0x1234 || h.PayloadOffset != 24 {
		t.Fatalf("%+v", h)
	}
	if v, ok := ParseAbsSendTime(h.GetExtension(1)); !ok || v != 0x010203 {
		t.Fatalf("abs-send-time %x %v", v, ok)
	}
	if v := h.GetExtension(3); len(v) != 1 || v[0] != 0x2A {
		t.Fatalf("ext 3 %x", v)
	}
	out := make([]byte, h.MarshalSize())
	if _, err := h.MarshalTo(out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, pkt[:24]) {
		t.Fatalf("marshal\n got %x\nwant %x", out, pkt[:24])
	}
}

func TestHeaderRejects(t *testing.T) {
	good := []byte{0x80, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xAB}
	cases := map[string][]byte{
		"short":       good[:11],
		"version":     append([]byte{0x40}, good[1:]...),
		"csrc":        append([]byte{0x8F}, good[1:]...),
		"ext short":   append([]byte{0x90}, good[1:]...),
		"pad zero":    {0xA0, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0x00},
		"pad too big": {0xA0, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0x05},
		"pad none":    {0xA0, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1},
		"ext elem":    {0x90, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xBE, 0xDE, 0, 1, 0x13, 0, 0, 0},
		"ext length":  {0x90, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xBE, 0xDE, 0, 9, 0x10, 0, 0, 0},
	}
	for name, b := range cases {
		var h Header
		err := h.Unmarshal(b)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if !errors.Is(err, rtc.ErrCorrupt) {
			t.Errorf("%s: %v not ErrCorrupt", name, err)
		}
	}
	var h Header
	if err := h.Unmarshal(good); err != nil {
		t.Fatal(err)
	}
}

func TestOneByteStopAndPadding(t *testing.T) {
	pkt := []byte{0x90, 0x60, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xBE, 0xDE, 0, 2,
		0x00, 0x10, 0x07, 0xF0, 0x20, 0x01, 0x02, 0x03}
	var h Header
	if err := h.Unmarshal(pkt); err != nil {
		t.Fatal(err)
	}
	if len(h.Ext) != 1 || h.Ext[0].ID != 1 || h.Ext[0].Value[0] != 7 {
		t.Fatalf("%+v", h.Ext)
	}
}

func TestUnmarshalNoAlloc(t *testing.T) {
	h := Header{PayloadType: 96, CSRC: []uint32{1, 2, 3}}
	_ = h.SetExtension(1, []byte{1, 2, 3})
	_ = h.SetExtension(2, []byte{1, 2})
	pkt, _ := AppendPacket(nil, &h, make([]byte, 1000))
	var g Header
	n := testing.AllocsPerRun(100, func() {
		if err := g.Unmarshal(pkt); err != nil {
			t.Fatal(err)
		}
	})
	if n != 0 {
		t.Fatalf("Unmarshal allocates %v", n)
	}
}

func TestExtensionValues(t *testing.T) {
	v := AbsSendTime(1500 * time.Millisecond)
	if d := AbsSendTimeDuration(v); d < 1499*time.Millisecond || d > 1501*time.Millisecond {
		t.Fatalf("abs-send-time %v", d)
	}
	b := PutPlayoutDelay(nil, 100*time.Millisecond, 400*time.Millisecond)
	if mn, mx, ok := ParsePlayoutDelay(b); !ok || mn != 100*time.Millisecond || mx != 400*time.Millisecond {
		t.Fatalf("playout delay %v %v", mn, mx)
	}
	o := VideoOrientation{BackCamera: true, Flip: true, Rotation: 270}
	if g, ok := ParseVideoOrientation(PutVideoOrientation(nil, o)); !ok || g != o {
		t.Fatalf("cvo %+v", g)
	}
	if voice, l, ok := ParseAudioLevel(PutAudioLevel(nil, true, 30)); !ok || !voice || l != 30 {
		t.Fatal("audio level")
	}
	if s, _, has, ok := ParseTransportSeq(PutTransportSeq(nil, 0xFFFE)); !ok || has || s != 0xFFFE {
		t.Fatal("transport seq")
	}
	act := AbsCaptureTime{NTP: 0x0102030405060708, ClockOffset: -5, HasOffset: true}
	if g, ok := ParseAbsCaptureTime(PutAbsCaptureTime(nil, act)); !ok || g != act {
		t.Fatal("abs-capture-time")
	}
	if v, ok := ParseTOffset([]byte{0xFF, 0xFF, 0xFE}); !ok || v != -2 {
		t.Fatal("toffset")
	}
	if !ValidRID([]byte("hi-1_x")) || ValidRID([]byte("a b")) || ValidRID(nil) {
		t.Fatal("rid validation")
	}
}

func TestUnwrappers(t *testing.T) {
	var u SeqUnwrapper
	seqs := []uint16{65534, 65535, 0, 1, 65535, 2}
	want := []int64{65534, 65535, 65536, 65537, 65535, 65538}
	for i, s := range seqs {
		if g := u.Unwrap(s); g != want[i] {
			t.Fatalf("seq %d: %d want %d", s, g, want[i])
		}
	}
	var tu TimestampUnwrapper
	if tu.Unwrap(0xFFFFFF00) != 0xFFFFFF00 || tu.Unwrap(0x10) != 0x100000010 {
		t.Fatal("ts unwrap")
	}
}

type pkt struct {
	payload []byte
	marker  bool
}

func payloadAll(p Payloader, u *Unit, mtu int) []pkt {
	var out []pkt
	p.Payload(u, mtu, func(b []byte, m bool) {
		out = append(out, pkt{append([]byte(nil), b...), m})
	})
	return out
}

func depacketizeAll(t *testing.T, d Depacketizer, pkts []pkt, ts uint32, seq uint16) ([]byte, []PacketInfo) {
	t.Helper()
	var frame []byte
	var infos []PacketInfo
	for i, p := range pkts {
		h := Header{Timestamp: ts, SequenceNumber: seq + uint16(i), Marker: p.marker}
		info, err := d.Push(&h, p.payload)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		frame = append(frame, info.Payload...)
		infos = append(infos, info)
	}
	return frame, infos
}

func TestVP8RoundTrip(t *testing.T) {
	data := make([]byte, 3000)
	data[0] = 0x10 // key frame (P=0), show
	copy(data[3:], []byte{0x9d, 0x01, 0x2a})
	binary.LittleEndian.PutUint16(data[6:], 640)
	binary.LittleEndian.PutUint16(data[8:], 480)
	for i := 10; i < len(data); i++ {
		data[i] = byte(i)
	}
	p, _ := NewPayloader("VP8", nil)
	d, _ := NewDepacketizer("vp8", nil)
	for f := 0; f < 3; f++ {
		u := &Unit{Data: data, Key: f == 0, TemporalID: f % 2, LayerSync: f == 1}
		pkts := payloadAll(p, u, 1200)
		if len(pkts) != 3 {
			t.Fatalf("%d packets", len(pkts))
		}
		for _, q := range pkts {
			if len(q.payload) > 1200 {
				t.Fatalf("packet %d bytes", len(q.payload))
			}
		}
		frame, infos := depacketizeAll(t, d, pkts, uint32(f), 0)
		if !bytes.Equal(frame, data) {
			t.Fatal("frame mismatch")
		}
		if !infos[0].StartOfFrame || infos[1].StartOfFrame || !infos[2].EndOfFrame || infos[0].PictureID != f || infos[0].PictureIDBits != 15 {
			t.Fatalf("frame %d infos %+v", f, infos[0])
		}
		if !infos[0].Key || infos[0].Width != 640 || infos[0].Height != 480 {
			t.Fatalf("key info %+v", infos[0])
		}
		if f == 1 && (infos[0].TemporalID != 1 || !infos[0].LayerSync || infos[0].TL0PicIdx != 0) {
			t.Fatalf("temporal info %+v", infos[0])
		}
	}
}

func TestVP9RoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte{1, 2, 3, 4, 5}, 700)
	p, _ := NewPayloader("vp9", nil)
	d, _ := NewDepacketizer("vp9", nil)
	for f := 0; f < 2; f++ {
		u := &Unit{Data: data, Key: f == 0, Width: 1280, Height: 720}
		pkts := payloadAll(p, u, 1000)
		frame, infos := depacketizeAll(t, d, pkts, uint32(f), 0)
		if !bytes.Equal(frame, data) {
			t.Fatal("frame mismatch")
		}
		last := infos[len(infos)-1]
		if !infos[0].StartOfFrame || !last.EndOfFrame || !last.EndOfPicture || infos[0].Key != (f == 0) {
			t.Fatalf("infos %+v / %+v", infos[0], last)
		}
		if f == 0 && (infos[0].Width != 1280 || infos[0].Height != 720) {
			t.Fatalf("ss %+v", infos[0])
		}
		for _, q := range pkts {
			if len(q.payload) > 1000 {
				t.Fatalf("packet %d bytes", len(q.payload))
			}
		}
	}
	// Flexible mode with reference diffs (hand-built descriptor).
	info, err := ParseVP9Descriptor([]byte{0x80 | 0x40 | 0x20 | 0x10 | 0x08, 0x85, 0x01, 0x22, 0x03, 0x04, 0xAA})
	if err != nil || !info.Flexible || info.NumRefDiffs != 2 || info.RefDiffs[0] != 1 || info.RefDiffs[1] != 2 ||
		info.SpatialID != 1 || info.TemporalID != 1 || info.PictureID != 0x501 {
		t.Fatalf("flexible %+v %v", info, err)
	}
}

// expGolomb is a test helper writing an SPS.
type bw struct {
	b   []byte
	pos int
}

func (w *bw) u(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		if w.pos%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 1 << (7 - uint(w.pos%8))
		}
		w.pos++
	}
}

func (w *bw) ue(v uint32) {
	v++
	n := 0
	for x := v; x > 1; x >>= 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, v)
}

func makeSPS(profile uint32, wmbs, hmbs, cropBottom uint32) []byte {
	w := &bw{}
	w.u(8, 0x67)
	w.u(8, profile)
	w.u(8, 0)
	w.u(8, 31)
	w.ue(0)
	if profile == 100 {
		w.ue(1) // chroma 4:2:0
		w.ue(0)
		w.ue(0)
		w.u(1, 0)
		w.u(1, 0)
	}
	w.ue(0) // log2_max_frame_num_minus4
	w.ue(2) // poc type 2
	w.ue(1) // max refs
	w.u(1, 0)
	w.ue(wmbs - 1)
	w.ue(hmbs - 1)
	w.u(1, 1) // frame_mbs_only
	w.u(1, 1)
	if cropBottom > 0 {
		w.u(1, 1)
		w.ue(0)
		w.ue(0)
		w.ue(0)
		w.ue(cropBottom)
	} else {
		w.u(1, 0)
	}
	w.u(1, 0) // vui
	w.u(1, 1) // rbsp stop bit
	// Insert emulation prevention where needed.
	var out []byte
	zeros := 0
	for _, c := range w.b {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func TestH264SPSSize(t *testing.T) {
	if w, h, ok := ParseH264SPSSize(makeSPS(66, 80, 45, 0)); !ok || w != 1280 || h != 720 {
		t.Fatalf("baseline %d x %d %v", w, h, ok)
	}
	if w, h, ok := ParseH264SPSSize(makeSPS(100, 120, 68, 4)); !ok || w != 1920 || h != 1080 {
		t.Fatalf("high %d x %d %v", w, h, ok)
	}
}

func TestH264RoundTrip(t *testing.T) {
	sps := makeSPS(66, 40, 23, 4) // 640 x 360
	pps := []byte{0x68, 0xCE, 0x3C, 0x80}
	idr := make([]byte, 5000)
	idr[0] = 0x65
	for i := 1; i < len(idr); i++ {
		idr[i] = byte(i*7 + 1)
	}
	var au []byte
	au = append(au, 0, 0, 0, 1, 0x09, 0xF0) // AUD, dropped
	au = append(au, 0, 0, 0, 1)
	au = append(au, sps...)
	au = append(au, 0, 0, 1)
	au = append(au, pps...)
	au = append(au, 0, 0, 0, 1)
	au = append(au, idr...)
	p, _ := NewPayloader("H264", map[string]string{"packetization-mode": "1"})
	pkts := payloadAll(p, &Unit{Data: au, Key: true}, 1200)
	if pkts[0].payload[0]&0x1F != h264NALSTAPA {
		t.Fatalf("first packet type %d, want STAP-A", pkts[0].payload[0]&0x1F)
	}
	if pkts[1].payload[0]&0x1F != h264NALFUA || !pkts[len(pkts)-1].marker {
		t.Fatal("expected FU-A with marker at the end")
	}
	d, _ := NewDepacketizer("h264", nil)
	frame, infos := depacketizeAll(t, d, pkts, 90000, 10)
	var want []byte
	for _, n := range [][]byte{sps, pps, idr} {
		want = append(want, 0, 0, 0, 1)
		want = append(want, n...)
	}
	if !bytes.Equal(frame, want) {
		t.Fatalf("frame mismatch: %d vs %d bytes", len(frame), len(want))
	}
	if infos[0].Width != 640 || infos[0].Height != 360 || infos[0].H264NALTypes&(1<<7|1<<8) != 1<<7|1<<8 {
		t.Fatalf("info %+v", infos[0])
	}
	if !infos[1].Key || !infos[0].StartOfFrame || infos[1].StartOfFrame {
		t.Fatalf("flags %+v %+v", infos[0], infos[1])
	}
	// Mode 0: one NAL per packet.
	p0, _ := NewPayloader("h264", map[string]string{"packetization-mode": "0"})
	if n := len(payloadAll(p0, &Unit{Data: au}, 1200)); n != 3 {
		t.Fatalf("mode 0: %d packets", n)
	}
	if _, err := NewPayloader("h264", map[string]string{"packetization-mode": "2"}); err == nil {
		t.Fatal("mode 2 accepted")
	}
	// Refused aggregation types.
	for _, typ := range []byte{25, 26, 27, 29, 30, 31, 0} {
		if _, err := d.Push(&Header{}, []byte{typ, 1, 2, 3}); err == nil {
			t.Errorf("type %d accepted", typ)
		}
	}
}

func TestAV1RoundTrip(t *testing.T) {
	obu := func(typ byte, payload []byte) []byte {
		b := []byte{typ<<3 | 0x02}
		b = appendLEB128(b, uint64(len(payload)))
		return append(b, payload...)
	}
	seqHdr := obu(av1OBUSequenceHeader, []byte{0, 0, 0, 0x42, 0xAB})
	frame := make([]byte, 4000)
	for i := range frame {
		frame[i] = byte(i)
	}
	var tu []byte
	tu = append(tu, obu(av1OBUTemporalDelimiter, nil)...)
	tu = append(tu, seqHdr...)
	tu = append(tu, obu(6, frame)...) // OBU_FRAME
	p, _ := NewPayloader("AV1", nil)
	pkts := payloadAll(p, &Unit{Data: tu, Key: true}, 1200)
	if len(pkts) < 4 || pkts[0].payload[0]&0x08 == 0 || !pkts[len(pkts)-1].marker {
		t.Fatalf("%d packets, agg %x", len(pkts), pkts[0].payload[0])
	}
	for _, q := range pkts {
		if len(q.payload) > 1200 {
			t.Fatalf("packet %d bytes", len(q.payload))
		}
	}
	d, _ := NewDepacketizer("av1", nil)
	got, infos := depacketizeAll(t, d, pkts, 1, 100)
	want := append(append([]byte(nil), seqHdr...), obu(6, frame)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("temporal unit mismatch: %d vs %d", len(got), len(want))
	}
	if !infos[0].NewSequence || !infos[0].Key {
		t.Fatal("N bit")
	}
	// A lost middle packet drops the fragmented OBU without error.
	d2, _ := NewDepacketizer("av1", nil)
	out := 0
	for i, q := range pkts {
		if i == 1 {
			continue
		}
		info, err := d2.Push(&Header{SequenceNumber: uint16(200 + i), Timestamp: 2, Marker: q.marker}, q.payload)
		if err != nil {
			t.Fatal(err)
		}
		out += len(info.Payload)
	}
	if out != len(seqHdr) {
		t.Fatalf("after loss got %d bytes, want only the sequence header (%d)", out, len(seqHdr))
	}
}

func TestREDRoundTrip(t *testing.T) {
	p, err := NewPayloader("red", map[string]string{"": "111/111/111"})
	if err != nil {
		t.Fatal(err)
	}
	var last []byte
	for i := 0; i < 4; i++ {
		u := &Unit{Data: bytes.Repeat([]byte{byte(i + 1)}, 50+i), Timestamp: uint32(960 * i)}
		pkts := payloadAll(p, u, 1200)
		last = pkts[0].payload
	}
	var blocks []REDBlock
	if err := ParseRED(last, func(b REDBlock) { blocks = append(blocks, b) }); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 || blocks[0].TSOffset != 1920 || blocks[1].TSOffset != 960 || !blocks[2].Primary ||
		len(blocks[2].Data) != 53 || blocks[0].Data[0] != 2 || blocks[0].PT != 111 {
		t.Fatalf("%+v", blocks)
	}
	if err := ParseRED([]byte{0x80 | 111, 0, 0}, func(REDBlock) {}); err == nil {
		t.Fatal("truncated RED accepted")
	}
}

func TestRTX(t *testing.T) {
	var ids ExtensionMap
	ids.Set(4, ExtRID)
	ids.Set(5, ExtRepairedRID)
	h := Header{PayloadType: 96, SequenceNumber: 77, Timestamp: 5, SSRC: 1}
	_ = h.SetExtension(4, []byte("hi"))
	b, err := RTXPacket(nil, &h, []byte("media"), 97, 2, 9, 4, 5)
	if err != nil {
		t.Fatal(err)
	}
	var g Header
	if err := g.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	osn, orig, err := ParseRTX(g.Payload(b))
	if err != nil || osn != 77 || string(orig) != "media" || g.PayloadType != 97 || g.SSRC != 2 || g.SequenceNumber != 9 {
		t.Fatalf("%v %d %q %+v", err, osn, orig, g)
	}
	if string(ids.Lookup(&g, ExtRepairedRID)) != "hi" || ids.Lookup(&g, ExtRID) != nil {
		t.Fatal("repaired-rid not swapped in")
	}
}

func TestULPFECRecovery(t *testing.T) {
	var pkts [][]byte
	for i := 0; i < 5; i++ {
		h := Header{PayloadType: 96, SequenceNumber: uint16(65533 + i), Timestamp: uint32(1000 + i), SSRC: 42, Marker: i == 4}
		pl := bytes.Repeat([]byte{byte(i)}, 100+i*13)
		b, _ := AppendPacket(nil, &h, pl)
		pkts = append(pkts, b)
	}
	fec, err := ULPFECEncode(pkts)
	if err != nil {
		t.Fatal(err)
	}
	for lost := 0; lost < 5; lost++ {
		r := &FECReceiver{SSRC: 42}
		var got []byte
		emit := func(b []byte) { got = append([]byte(nil), b...) }
		for i, p := range pkts {
			if i != lost {
				r.AddMedia(p, emit)
			}
		}
		if err := r.AddFEC(fec, emit); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, pkts[lost]) {
			t.Fatalf("lost %d: recovered %x\nwant %x", lost, got, pkts[lost])
		}
	}
	// FEC first, media after: recovery when the set is complete but one.
	r := &FECReceiver{SSRC: 42}
	n := 0
	_ = r.AddFEC(fec, func([]byte) { n++ })
	for i := 1; i < 5; i++ {
		r.AddMedia(pkts[i], func([]byte) { n++ })
	}
	if n != 1 || r.Recovered != 1 {
		t.Fatalf("recovered %d", n)
	}
}

func TestDependencyDescriptorRoundTrip(t *testing.T) {
	// L1T3: three templates, decode targets per temporal layer, one chain.
	s := &DDStructure{
		TemplateIDOffset: 5, DecodeTargets: 3, Chains: 1, ProtectedBy: []int{0, 0, 0},
		Templates: []DDTemplate{
			{SpatialID: 0, TemporalID: 0, DTIs: []uint8{DTISwitch, DTISwitch, DTISwitch}, FDiffs: []int{4}, ChainDiffs: []int{4}},
			{SpatialID: 0, TemporalID: 1, DTIs: []uint8{DTINotPresent, DTIDiscardable, DTISwitch}, FDiffs: []int{2}, ChainDiffs: []int{2}},
			{SpatialID: 0, TemporalID: 2, DTIs: []uint8{DTINotPresent, DTINotPresent, DTIDiscardable}, FDiffs: []int{1}, ChainDiffs: []int{1}},
		},
		Resolutions: []DDResolution{{1280, 720}},
	}
	d := DependencyDescriptor{StartOfFrame: true, EndOfFrame: true, TemplateID: 5, FrameNumber: 1000, Structure: s}
	b, err := AppendDependencyDescriptor(nil, &d, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseDependencyDescriptor(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.Structure == nil || len(g.Structure.Templates) != 3 || g.FrameNumber != 1000 || g.ActiveDecodeTargets != 7 ||
		g.Structure.Resolutions[0] != (DDResolution{1280, 720}) || g.Structure.Templates[1].DTIs[1] != DTIDiscardable ||
		g.Structure.Chains != 1 || g.Structure.TemplateIDOffset != 5 {
		t.Fatalf("%+v %+v", g, g.Structure)
	}
	// A later packet using template 7 (T2) with custom fdiffs.
	d2 := DependencyDescriptor{TemplateID: 7, FrameNumber: 1003, FDiffs: []int{1, 300}}
	b2, err := AppendDependencyDescriptor(nil, &d2, s)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := ParseDependencyDescriptor(b2, g.Structure)
	if err != nil || g2.TemporalID != 2 || len(g2.FDiffs) != 2 || g2.FDiffs[1] != 300 {
		t.Fatalf("%+v %v", g2, err)
	}
	// Minimal 3-byte form.
	d3 := DependencyDescriptor{TemplateID: 6, FrameNumber: 1002}
	b3, _ := AppendDependencyDescriptor(nil, &d3, s)
	if len(b3) != 3 {
		t.Fatalf("minimal form %d bytes", len(b3))
	}
	if _, err := ParseDependencyDescriptor(b3, nil); err == nil {
		t.Fatal("parsed without a structure")
	}
}

func TestVLARoundTrip(t *testing.T) {
	v := VideoLayersAllocation{StreamIndex: 1, Streams: 3, HasResolution: true, Layers: []VLALayer{
		{Stream: 0, Spatial: 0, TargetKbps: []uint32{100, 150}, Width: 320, Height: 180, FPS: 30},
		{Stream: 1, Spatial: 0, TargetKbps: []uint32{300, 500}, Width: 640, Height: 360, FPS: 30},
		{Stream: 2, Spatial: 0, TargetKbps: []uint32{1200, 2000}, Width: 1280, Height: 720, FPS: 30},
	}}
	b, err := AppendVideoLayersAllocation(nil, &v)
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseVideoLayersAllocation(b)
	if err != nil || g.Streams != 3 || g.StreamIndex != 1 || len(g.Layers) != 3 || g.Layers[2].TargetKbps[1] != 2000 ||
		g.Layers[1].Width != 640 || g.Layers[0].FPS != 30 {
		t.Fatalf("%+v %v", g, err)
	}
	if g, err := ParseVideoLayersAllocation([]byte{0}); err != nil || len(g.Layers) != 0 {
		t.Fatal("empty form")
	}
}

func TestStreamBinder(t *testing.T) {
	b := &StreamBinder{MIDID: 1, RIDID: 2, RRIDID: 3, MaxDynamic: 2,
		RIDLayers: map[string]map[string]int{"0": {"q": 0, "h": 1, "f": 2}}}
	b.AddStatic(100, Binding{MID: "1", Layer: 0})
	h := Header{SSRC: 5}
	_ = h.SetExtension(1, []byte("0"))
	_ = h.SetExtension(2, []byte("h"))
	if bnd, ok := b.Lookup(&h); !ok || bnd.RID != "h" || bnd.Layer != 1 || bnd.MID != "0" {
		t.Fatalf("%+v", bnd)
	}
	// Later packets without extensions keep the binding.
	h2 := Header{SSRC: 5}
	if bnd, ok := b.Lookup(&h2); !ok || bnd.RID != "h" {
		t.Fatal("binding lost")
	}
	// Repaired stream.
	h3 := Header{SSRC: 6}
	_ = h3.SetExtension(3, []byte("h"))
	if bnd, ok := b.Lookup(&h3); !ok || !bnd.Repair || bnd.RID != "h" {
		t.Fatalf("%+v", bnd)
	}
	// Static SSRC (SIM group) is not overridden.
	h4 := Header{SSRC: 100}
	_ = h4.SetExtension(2, []byte("f"))
	if bnd, _ := b.Lookup(&h4); bnd.MID != "1" || bnd.RID != "" {
		t.Fatalf("static overridden: %+v", bnd)
	}
	// The dynamic cap evicts the oldest learned binding.
	h5 := Header{SSRC: 7}
	_ = h5.SetExtension(1, []byte("0"))
	_ = h5.SetExtension(2, []byte("q"))
	b.Lookup(&h5)
	if _, ok := b.Lookup(&Header{SSRC: 5}); ok {
		t.Fatal("cap not enforced")
	}
	if s, ok := b.SSRCOf("0", "q", false); !ok || s != 7 {
		t.Fatal("SSRCOf")
	}
}
