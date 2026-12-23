package fake

import (
	"errors"
	"math"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/codec/video"
	"browser/media/mstream"
)

func TestVideoRoundTrip(t *testing.T) {
	enc := &VideoEncoder{KeyInterval: 30}
	if err := enc.Configure(video.EncoderConfig{Width: 320, Height: 180, FPS: 30, StartBitrate: 300_000, TemporalLayers: 3}); err != nil {
		t.Fatal(err)
	}
	dec := &VideoDecoder{}
	var keySize, deltaSize int
	for i := 0; i < 60; i++ {
		f := NewI420(320, 180, 100)
		f.PTS = time.Duration(i) * time.Second / 30
		ef, err := enc.Encode(f, false)
		if err != nil || ef == nil {
			t.Fatalf("frame %d: %v %v", i, ef, err)
		}
		if i%30 == 0 {
			if !ef.Key {
				t.Fatalf("frame %d not key", i)
			}
			keySize = len(ef.Data)
		} else {
			deltaSize = len(ef.Data)
		}
		if i == 5 { // lose one frame
			continue
		}
		out, err := dec.Decode(media.Sample{Data: append([]byte(nil), ef.Data...), PTS: f.PTS})
		if err != nil || len(out) != 1 {
			t.Fatalf("decode %d: %v", i, err)
		}
		if m, ok := ReadMarker(out[0]); !ok || m != uint16(i) {
			t.Fatalf("marker %d ok %v, want %d", m, ok, i)
		}
	}
	if want := 300_000 / 30 / 8; deltaSize != want || keySize != 3*want {
		t.Fatalf("sizes key %d delta %d, want %d/%d", keySize, deltaSize, 3*want, want)
	}
	if frames, gaps := dec.Stats(); frames != 59 || gaps != 1 {
		t.Fatalf("frames %d gaps %d", frames, gaps)
	}
}

func TestVideoTemporalAndForceKey(t *testing.T) {
	enc := &VideoEncoder{}
	_ = enc.Configure(video.EncoderConfig{Width: 64, Height: 64, TemporalLayers: 3})
	var tids []int
	for i := 0; i < 8; i++ {
		ef, _ := enc.Encode(NewI420(64, 64, 0), i == 4)
		tids = append(tids, ef.TemporalID)
		if i == 4 && !ef.Key {
			t.Fatal("forced key ignored")
		}
	}
	want := []int{0, 2, 1, 2, 0, 2, 1, 2}
	for i := range want {
		if tids[i] != want[i] {
			t.Fatalf("tids %v, want %v", tids, want)
		}
	}
	// Resolution change forces a key frame; wrong-size input is refused.
	_ = enc.Configure(video.EncoderConfig{Width: 32, Height: 32, TemporalLayers: 3})
	if _, err := enc.Encode(NewI420(64, 64, 0), false); err == nil {
		t.Fatal("wrong size accepted")
	}
	ef, _ := enc.Encode(NewI420(32, 32, 0), false)
	if !ef.Key {
		t.Fatal("no key after resize")
	}
}

func TestVideoDecoderNeedsKey(t *testing.T) {
	enc := &VideoEncoder{}
	_ = enc.Configure(video.EncoderConfig{Width: 16, Height: 16})
	_, _ = enc.Encode(NewI420(16, 16, 0), false)
	ef, _ := enc.Encode(NewI420(16, 16, 0), false)
	dec := &VideoDecoder{}
	if _, err := dec.Decode(media.Sample{Data: ef.Data}); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("err %v", err)
	}
	if _, err := dec.Decode(media.Sample{Data: []byte("garbage")}); !errors.Is(err, video.ErrCorrupt) {
		t.Fatalf("err %v", err)
	}
}

func TestAudioRoundTripAndDTX(t *testing.T) {
	enc := &AudioEncoder{}
	if err := enc.Setup(48000, 1, 20*time.Millisecond, 32000, true); err != nil {
		t.Fatal(err)
	}
	src := NewAudioSource(vnet.NewClock(time.Time{}), 48000)
	pcm := make([]float32, enc.FrameSamples())
	for i := range pcm {
		pcm[i] = src.Sample(int64(i + 48000/10))
	}
	dst := make([]byte, 1500)
	n, err := enc.Encode(pcm, dst)
	if err != nil || n != 32000/50/8 {
		t.Fatalf("n %d err %v", n, err)
	}
	dec := &AudioDecoder{}
	buf, err := dec.Decode(media.Sample{Data: dst[:n]})
	if err != nil || buf.Frames() != 960 {
		t.Fatalf("decode: %v %v", buf, err)
	}
	// RMS of the 0.25 sine is 0.177; the decoder reproduces it.
	var sum float64
	for _, v := range buf.Data {
		sum += float64(v) * float64(v)
	}
	if rms := math.Sqrt(sum / float64(len(buf.Data))); math.Abs(rms-0.177) > 0.01 {
		t.Fatalf("rms %v", rms)
	}
	clear(pcm)
	if n, _ := enc.Encode(pcm, dst); n > 2 {
		t.Fatalf("DTX frame of %d bytes", n)
	}
	if _, err := enc.Encode(pcm[:10], dst); err == nil {
		t.Fatal("short frame accepted")
	}
}

func TestVideoSourceTiming(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	src := NewVideoSource(clk, 320, 240, 30)
	sink := &FrameSink{}
	src.AddVideoSink(sink, mstream.Wants{})
	track := mstream.NewTrack(src)
	if track.Kind() != mstream.Video || track.Label() != "fake-camera-0" {
		t.Fatal("track metadata")
	}
	src.Start()
	clk.Advance(time.Second)
	if n := sink.Count(); n < 30 || n > 31 {
		t.Fatalf("%d frames in 1 s", n)
	}
	for i, m := range sink.Markers {
		if m != uint16(i) {
			t.Fatalf("marker %d = %d", i, m)
		}
	}
	ended := false
	src.OnEnded(func() { ended = true })
	src.Stop()
	before := sink.Count()
	clk.Advance(time.Second)
	if !ended || sink.Count() != before {
		t.Fatal("frames after Stop")
	}
}

func TestAudioSourceChunks(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	src := NewAudioSource(clk, 48000)
	col := &AudioCollector{}
	src.AddAudioSink(col)
	src.Start()
	clk.Advance(2 * time.Second)
	if col.Chunks != 200 || len(col.Samples) != 96000 {
		t.Fatalf("chunks %d samples %d", col.Chunks, len(col.Samples))
	}
	// Burst at the start of each second, tone elsewhere: count zero
	// crossings in two 50 ms windows.
	zc := func(a []float32) int {
		n := 0
		for i := 1; i < len(a); i++ {
			if (a[i-1] < 0) != (a[i] < 0) {
				n++
			}
		}
		return n
	}
	if b, tn := zc(col.Samples[48000:50400]), zc(col.Samples[52000:54400]); b < 95 || b > 105 || tn < 40 || tn > 48 {
		t.Fatalf("zero crossings burst %d tone %d", b, tn)
	}
}

func FuzzParseFake(f *testing.F) {
	enc := &VideoEncoder{}
	_ = enc.Configure(video.EncoderConfig{Width: 16, Height: 16})
	ef, _ := enc.Encode(NewI420(16, 16, 0), false)
	f.Add(append([]byte(nil), ef.Data...))
	f.Add([]byte("FKA1\x00\x00\x00\x01\x00\x00\xbb\x80\x01\x00\xc8\x10"))
	f.Fuzz(func(t *testing.T, b []byte) {
		vd := &VideoDecoder{MaxWidth: 256, MaxHeight: 256}
		_, _ = vd.Decode(media.Sample{Data: b})
		ad := &AudioDecoder{}
		_, _ = ad.Decode(media.Sample{Data: b})
	})
}
