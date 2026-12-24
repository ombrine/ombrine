package hw_test

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

func picture(w, h, seed int) *video.Frame {
	cw, ch := w/2, h/2
	f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: make([]byte, w*h), U: make([]byte, cw*ch), V: make([]byte, cw*ch), YStride: w, UVStride: cw}
	for i := range f.Y {
		f.Y[i] = byte(i*5 + seed*11)
	}
	for i := range f.U {
		f.U[i], f.V[i] = byte(i+seed), byte(200-i)
	}
	return f
}

func pcmStream(w, h, n, keyEvery int) ([][]byte, []*video.Frame) {
	p := &h264.PCMWriter{W: w, H: h}
	var aus [][]byte
	var pics []*video.Frame
	for i := 0; i < n; i++ {
		f := picture(w, h, i)
		aus = append(aus, p.AppendAccessUnit(nil, f.Y, f.U, f.V, f.YStride, f.UVStride, i%keyEvery == 0))
		pics = append(pics, f)
	}
	return aus, pics
}

func samePicture(a, b *video.Frame) bool {
	if a.Width != b.Width || a.Height != b.Height {
		return false
	}
	for r := 0; r < a.Height; r++ {
		if !bytes.Equal(a.Y[r*a.YStride:r*a.YStride+a.Width], b.Y[r*b.YStride:r*b.YStride+b.Width]) {
			return false
		}
	}
	for r := 0; r < a.Height/2; r++ {
		if !bytes.Equal(a.U[r*a.UVStride:r*a.UVStride+a.Width/2], b.U[r*b.UVStride:r*b.UVStride+b.Width/2]) ||
			!bytes.Equal(a.V[r*a.UVStride:r*a.UVStride+a.Width/2], b.V[r*b.UVStride:r*b.UVStride+b.Width/2]) {
			return false
		}
	}
	return true
}

func setup(t *testing.T, bs ...*hwtest.Backend) {
	t.Helper()
	hw.ResetRegistry()
	for _, b := range bs {
		hw.Register(b)
	}
	t.Cleanup(hw.ResetRegistry)
}

func TestDecodeRoundTripAndBudget(t *testing.T) {
	b := &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, b)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Configure(nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	before := hw.BudgetUsed()
	aus, pics := pcmStream(64, 48, 6, 3)
	var got []*video.Frame
	for i, au := range aus {
		fr, err := d.Decode(media.Sample{Data: au, PTS: time.Duration(i) * time.Millisecond, Key: i%3 == 0})
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		got = append(got, fr...)
	}
	got = append(got, d.Flush()...)
	if len(got) != len(pics) {
		t.Fatalf("%d frames, want %d", len(got), len(pics))
	}
	for i := range got {
		if !samePicture(got[i], pics[i]) || got[i].PTS != time.Duration(i)*time.Millisecond {
			t.Fatalf("frame %d differs (pts %v)", i, got[i].PTS)
		}
		if got[i].Color.Matrix != media.MatrixUnspecified {
			t.Errorf("colour %+v", got[i].Color)
		}
	}
	if hw.BudgetUsed()-before != int64(len(got))*64*48*3/2 {
		t.Errorf("budget charged %d", hw.BudgetUsed()-before)
	}
	for _, f := range got {
		f.Release()
		f.Release()
	}
	if hw.BudgetUsed() != before {
		t.Errorf("budget not refunded: %d", hw.BudgetUsed()-before)
	}
}

func TestFallbackToNextBackend(t *testing.T) {
	bad := &hwtest.Backend{ID: "gpu", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAVCC), FailDecode: true}
	good := &hwtest.Backend{ID: "os", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, good, bad) // hardware is tried first regardless of order
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d.Close()
	aus, pics := pcmStream(32, 32, 3, 10)
	for i, au := range aus {
		fr, err := d.Decode(media.Sample{Data: au, Key: i == 0})
		if err != nil || len(fr) != 1 || !samePicture(fr[0], pics[i]) {
			t.Fatalf("frame %d: %v (%d frames)", i, err, len(fr))
		}
	}
	if bad.Decoders.Load() != 1 || good.Frames.Load() != 3 {
		t.Errorf("gpu opened %d, os decoded %d", bad.Decoders.Load(), good.Frames.Load())
	}
}

func TestAVCCInputAndNeedKey(t *testing.T) {
	b := &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAVCC)}
	setup(t, b)
	p := &h264.PCMWriter{W: 48, H: 32}
	cfg, err := h264.AppendAVCConfig(nil, p.SPS(), [][]byte{p.PPS()})
	if err != nil {
		t.Fatal(err)
	}
	aus, _ := pcmStream(48, 32, 4, 2)
	toAVCC := func(annexB []byte) []byte {
		nals, _ := h264.SplitNALs(nil, annexB, h264.AnnexB, 16, 1<<20)
		var out []byte
		for _, n := range nals {
			if n.Type == h264.NALSPS || n.Type == h264.NALPPS {
				continue
			}
			out, _ = h264.AppendLengthPrefixed(out, n.Data, 4)
		}
		return out
	}
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d.Close()
	if err := d.Configure(cfg, 48, 32); err != nil {
		t.Fatal(err)
	}
	for i, au := range aus {
		if _, err := d.Decode(media.Sample{Data: toAVCC(au), Key: i%2 == 0}); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	if b.Frames.Load() != 4 {
		t.Errorf("decoded %d frames", b.Frames.Load())
	}
}

func TestReorderByPTS(t *testing.T) {
	caps := hwtest.H264Caps(hw.AccelHardware, hw.FramingAVCC)
	caps[0].DecodeOrder = true
	b := &hwtest.Backend{ID: "vt", Caps: caps}
	setup(t, b)
	data, err := os.ReadFile("../h264/testdata/high.h264")
	if err != nil {
		t.Fatal(err)
	}
	nals, _ := h264.SplitNALs(nil, data, h264.AnnexB, 1<<16, 1<<24)
	// Rebuild access units at AUDs, with the PTS order of the stream
	// (decode order I P B B ... per GOP from the MP4 timeline).
	pts := []int{0, 4, 2, 1, 3, 7, 5, 6, 8, 12, 10, 9, 11, 15, 13, 14}
	var aus [][]byte
	var cur []byte
	vcl := false
	for _, n := range nals {
		if n.Type == h264.NALAUD && vcl {
			aus = append(aus, cur)
			cur, vcl = nil, false
		}
		vcl = vcl || n.IsVCL()
		cur = h264.AppendAnnexB(cur, n.Data)
	}
	aus = append(aus, cur)
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d.Close()
	var out []time.Duration
	for i, au := range aus {
		fr, err := d.Decode(media.Sample{Data: au, PTS: time.Duration(pts[i]), Key: i%8 == 0})
		if err != nil {
			t.Fatalf("AU %d: %v", i, err)
		}
		for _, f := range fr {
			out = append(out, f.PTS)
		}
	}
	for _, f := range d.Flush() {
		out = append(out, f.PTS)
	}
	if len(out) != 16 {
		t.Fatalf("%d frames", len(out))
	}
	for i, p := range out {
		if p != time.Duration(i) {
			t.Fatalf("output order %v", out)
		}
	}
}

func TestNeedKeyFrame(t *testing.T) {
	b := &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, b)
	data, err := os.ReadFile("../h264/testdata/cb.h264")
	if err != nil {
		t.Fatal(err)
	}
	nals, _ := h264.SplitNALs(nil, data, h264.AnnexB, 1<<16, 1<<24)
	var params, p1 []byte
	pics := 0
	for _, n := range nals {
		switch {
		case n.Type == h264.NALSPS || n.Type == h264.NALPPS:
			params = h264.AppendAnnexB(params, n.Data)
		case n.Type == h264.NALAUD:
			pics++
		case n.IsVCL() && pics == 2:
			p1 = h264.AppendAnnexB(p1, n.Data) // second picture: P slices
		}
	}
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d.Close()
	if _, err := d.Decode(media.Sample{Data: params}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decode(media.Sample{Data: p1}); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("want ErrNeedKeyFrame, got %v", err)
	}
	if b.Decoders.Load() != 0 {
		t.Error("backend opened without a key frame")
	}
}

func TestLimits(t *testing.T) {
	b := &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, b)
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Options: video.Options{MaxWidth: 32}})
	aus, _ := pcmStream(64, 48, 1, 1)
	if _, err := d.Decode(media.Sample{Data: aus[0], Key: true}); !errors.Is(err, video.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	if b.Decoders.Load() != 0 {
		t.Error("backend opened for an oversized stream")
	}
	// Garbage never reaches the backend.
	d2, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	for _, g := range [][]byte{{0, 0, 1, 0x65, 0xff}, {1, 2, 3}, {0, 0, 1, 0x67, 0x42}} {
		if _, err := d2.Decode(media.Sample{Data: g, Key: true}); err == nil {
			t.Errorf("garbage %x accepted", g)
		}
	}
	if b.Decoders.Load() != 0 {
		t.Error("backend opened for garbage")
	}
}

func TestEncoderNormalisesAndFailsOver(t *testing.T) {
	gpu := &hwtest.Backend{ID: "gpu", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB), FailEncodeAfter: 2}
	sw := &hwtest.Backend{ID: "sw", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, gpu, sw)
	e := hw.NewEncoder(media.CodecH264)
	defer e.Close()
	err := e.Configure(video.EncoderConfig{Width: 64, Height: 48, FPS: 30, TemporalLayers: 1,
		Fmtp: map[string]string{"profile-level-id": "42e01f", "packetization-mode": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	e.SetRates(500000, 30)
	v := h264.NewValidator(h264.Limits{})
	var ok, failed int
	for i := 0; i < 8; i++ {
		f := picture(64, 48, i)
		f.PTS = time.Duration(i)
		ef, err := e.Encode(f, i == 5)
		if err != nil {
			failed++
			continue
		}
		ok++
		au, err := v.Parse(ef.Data, h264.AnnexB)
		if err != nil {
			t.Fatalf("frame %d output: %v", i, err)
		}
		if ef.Key != au.IDR || (ef.Key && (!au.HasSPS || !au.HasPPS)) {
			t.Fatalf("frame %d: key %v idr %v sps %v", i, ef.Key, au.IDR, au.HasSPS)
		}
		if ef.PTS != f.PTS || ef.Width != 64 || ef.Height != 48 {
			t.Fatalf("frame %d metadata %+v", i, ef)
		}
		out := make([]byte, 64*48*3/2)
		if !h264.DecodePCM(au, out[:64*48], out[64*48:64*48+32*24], out[64*48+32*24:], 64, 32) ||
			!bytes.Equal(out[:64*48], f.Y) {
			t.Fatalf("frame %d does not round-trip", i)
		}
	}
	if failed != 3 || ok != 5 || sw.Encoders.Load() != 1 {
		t.Errorf("ok %d failed %d sw encoders %d", ok, failed, sw.Encoders.Load())
	}
	// Wrong frame size is rejected without reaching the backend.
	if _, err := e.Encode(picture(32, 32, 0), false); err == nil {
		t.Error("mis-sized frame accepted")
	}
	// Packetization mode 0 needs a slice size limit the fake lacks.
	e2 := hw.NewEncoder(media.CodecH264)
	if err := e2.Configure(video.EncoderConfig{Width: 64, Height: 48, Fmtp: map[string]string{"packetization-mode": "0"}}); !errors.Is(err, video.ErrUnsupported) {
		t.Errorf("mode 0: %v", err)
	}
}

func TestInstallRegistersCaps(t *testing.T) {
	b := &hwtest.Backend{ID: "fake", Caps: hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)}
	setup(t, b)
	hw.RegisterReady()
	for s, want := range map[string]bool{"avc1.42E01E": true, "avc1.4D401F": true, "avc1.640028": true, "avc1.F4001E": false} {
		if got := video.SupportsCodecString(s); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
	if d := video.New(media.CodecH264); d == nil {
		t.Fatal("no registered H.264 decoder")
	}
	enc, err := video.NewEncoder(media.CodecH264)
	if err != nil || enc == nil {
		t.Fatal(err)
	}
}

type panicky struct{ hwtest.Backend }

type panicDecoder struct{}

func (panicDecoder) Decode(*hw.AccessUnit) ([]*video.Frame, error) { panic("boom") }
func (panicDecoder) Drain() []*video.Frame                         { return nil }
func (panicDecoder) Reset()                                        {}
func (panicDecoder) Close()                                        {}

func (p *panicky) NewDecoder(hw.Capability, hw.DecoderConfig) (hw.Decoder, error) {
	return panicDecoder{}, nil
}

func TestBackendPanicIsContained(t *testing.T) {
	p := &panicky{hwtest.Backend{ID: "panicky", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)}}
	hw.ResetRegistry()
	hw.Register(p)
	t.Cleanup(hw.ResetRegistry)
	d, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	aus, _ := pcmStream(32, 32, 2, 1)
	for _, au := range aus {
		if _, err := d.Decode(media.Sample{Data: au, Key: true}); !errors.Is(err, video.ErrCorrupt) && !errors.Is(err, video.ErrUnsupported) {
			t.Fatalf("got %v", err)
		}
	}
}

// TestLowLatencyOutput: a real-time decoder (video.Options.LowLatency,
// the registry path WebRTC uses) opens the backend in low-latency mode
// and does not hold Baseline frames for reordering on backends that
// return decode order; the default holds them for the DPB.
func TestLowLatencyOutput(t *testing.T) {
	caps := hwtest.H264Caps(hw.AccelHardware, hw.FramingAVCC)
	caps[0].DecodeOrder = true
	b := &hwtest.Backend{ID: "vt", Caps: caps}
	setup(t, b)
	hw.RegisterReady()
	aus := baselinePOC0(t, 8)
	for _, low := range []bool{false, true} {
		d := video.NewWithOptions(media.CodecH264, video.Options{LowLatency: low})
		if d == nil {
			t.Fatal("no registered H.264 decoder")
		}
		if err := d.Configure(nil, 32, 32); err != nil {
			t.Fatal(err)
		}
		held := 0
		for i, au := range aus {
			fr, err := d.Decode(media.Sample{Data: au, PTS: time.Duration(i), Key: i == 0})
			if err != nil {
				t.Fatalf("low=%v AU %d: %v", low, i, err)
			}
			held += 1 - len(fr)
			for _, f := range fr {
				f.Release()
			}
			if low && held != 0 {
				t.Fatalf("low latency: %d frames held after AU %d", held, i)
			}
		}
		if got := b.LastDecoderConfig().LowLatency; got != low {
			t.Fatalf("backend opened with LowLatency %v, want %v", got, low)
		}
		if !low && held == 0 {
			t.Fatal("default mode held no frames: the test no longer distinguishes the modes")
		}
		if r, ok := d.(video.ImplementationReporter); !ok {
			t.Fatal("hw decoder does not report its implementation")
		} else if name, hard := r.Implementation(); name != "vt" || !hard {
			t.Fatalf("Implementation() = %q, %v", name, hard)
		}
		for _, f := range d.Flush() {
			f.Release()
		}
		d.Close()
	}
}

// baselinePOC0 is a 32x32 Constrained Baseline stream without VUI and
// with POC type 0 (so the default reorder depth is the DPB size): an
// I_PCM IDR then all-skip P pictures, one access unit per element.
func baselinePOC0(t *testing.T, n int) [][]byte {
	t.Helper()
	sps := &h264syntax.SPS{
		ProfileIdc: 66, ConstraintFlags: 0xe0, LevelIdc: 10,
		ChromaFormatIdc: 1, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxFrameNum: 4, PicOrderCntType: 0, Log2MaxPOCLsb: 6,
		MaxNumRefFrames: 1, PicWidthInMbs: 2, PicHeightInMapUnits: 2,
		FrameMbsOnly: true, Direct8x8Inference: true,
	}
	for i := range sps.ScalingList4x4 {
		for j := range sps.ScalingList4x4[i] {
			sps.ScalingList4x4[i][j] = 16
		}
	}
	for i := range sps.ScalingList8x8 {
		for j := range sps.ScalingList8x8[i] {
			sps.ScalingList8x8[i][j] = 16
		}
	}
	pps := &h264syntax.PPS{NumSliceGroups: 1, NumRefIdxL0DefaultActive: 1, NumRefIdxL1DefaultActive: 1, PicInitQP: 26, PicInitQS: 26}
	spsNAL, err := h264syntax.WriteSPS(sps)
	if err != nil {
		t.Fatal(err)
	}
	ppsNAL, err := h264syntax.WritePPS(pps, sps)
	if err != nil {
		t.Fatal(err)
	}
	slice := func(h *h264syntax.SliceHeader, data func(w *h264syntax.BitWriter)) []byte {
		var w h264syntax.BitWriter
		if err := h264syntax.WriteSliceHeader(&w, h, sps, pps); err != nil {
			t.Fatal(err)
		}
		data(&w)
		w.TrailingBits()
		return h264syntax.Escape(nil, w.Bytes())
	}
	pcm := func(w *h264syntax.BitWriter) {
		for mb := 0; mb < 4; mb++ {
			w.UE(25) // I_PCM
			w.AlignZero()
			for i := 0; i < 384; i++ {
				w.U(8, uint32(16+(mb*50+i)%200))
			}
		}
	}
	skipAll := func(w *h264syntax.BitWriter) { w.UE(4) }
	aus := [][]byte{h264syntax.AppendAnnexB(nil, spsNAL, ppsNAL, slice(&h264syntax.SliceHeader{
		NALRefIdc: 3, NALType: h264syntax.NALSliceIDR, IDR: true, SliceTypeRaw: 7, SliceType: h264syntax.SliceI}, pcm))}
	for k := 1; k < n; k++ {
		aus = append(aus, h264syntax.AppendAnnexB(nil, slice(&h264syntax.SliceHeader{
			NALRefIdc: 2, NALType: h264syntax.NALSlice, SliceTypeRaw: 5, SliceType: h264syntax.SliceP, FrameNum: k % 16,
			PicOrderCntLsb: (2 * k) % 64, NumRefIdxL0Active: 1}, skipAll)))
	}
	return aus
}
