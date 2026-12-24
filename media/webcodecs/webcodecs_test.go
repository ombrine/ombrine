package webcodecs

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"testing"

	"browser/media"
	_ "browser/media/all"
	"browser/media/codec/video"
	"browser/media/container/mp4"
	"browser/media/container/webm"
)

func TestParseVideoCodec(t *testing.T) {
	ok := []string{"vp8", "vp09.00.10.08", "vp09.02.10.10", "vp09.01.20.08.02", "vp09.00.10.08.01.01.01.01.00",
		"av01.0.04M.08", "av01.0.08M.10", "av01.1.00M.08", "av01.2.00H.12", "av01.0.04M.08.0.110.01.01.01.0",
		"avc1.42001E", "avc1.4d401f", "avc1.640028", "avc3.42E01E"}
	bad := []string{"vp9", "Vp09.00.10.08", "vp08.00.10.08", "vP8", "vp09.99.99.08", "vp09.00.10.10", "vp09.02.10.08",
		"vp09.00.10", "av01.9.99M.08", "av01.0.04X.08", "av01.0.04M.12", "av01.0.04M", "avc1.FF000b", "avc1.4D401D",
		"avc1", "  vp09.00.10.08  ", "video/webm; codecs=\"vp8\"", "bogus", "", "vp09.00.10.08.04", "vp09.00.10.08.01.00"}
	for _, s := range ok {
		if _, k := ParseVideoCodec(s); !k {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if _, k := ParseVideoCodec(s); k {
			t.Errorf("%q accepted", s)
		}
	}
	vc, _ := ParseVideoCodec("vp09.03.10.12.03")
	if vc.Profile != 3 || vc.BitDepth != 12 || vc.Chroma != 444 {
		t.Errorf("vp09 fields: %+v", vc)
	}
}

func TestParseAudioCodec(t *testing.T) {
	for _, s := range []string{"opus", "vorbis", "flac", "mp3", "mp4a.40.2", "mp4a.40.02", "mp4a.67", "mp4a.40.5", "mp4a.40.29", "alaw", "ulaw", "pcm-s16", "pcm-f32"} {
		if _, ok := ParseAudioCodec(s); !ok {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range []string{"Opus", "opus.123", "mp4a.FF.9", " opus ", "aac", "pcm-s8", "vp8"} {
		if _, ok := ParseAudioCodec(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
	ac, _ := ParseAudioCodec("opus")
	if !AudioDecoderSupported(ac, 48000, 2) || !AudioDecoderSupported(ac, 48000, 6) || AudioDecoderSupported(ac, 48000, 0) {
		t.Error("opus support answers")
	}
	if !AudioDescriptionOK(ac, 2, 0) || AudioDescriptionOK(ac, 6, 0) || AudioDescriptionOK(ac, 3, 9) || !AudioDescriptionOK(ac, 3, 24) {
		t.Error("opus description rules")
	}
	if !AudioEncoderSupported(ac, 48000, 2) || AudioEncoderSupported(ac, 48000, 3) {
		t.Error("opus encoder answers")
	}
}

// TestBufferLayouts checks VideoFrame buffer construction and copyTo
// with custom layouts, rects and the error paths.
func TestBufferLayouts(t *testing.T) {
	// 4x2 I420 with padded strides: Y stride 6, U and V stride 3
	src := []byte{
		0, 1, 2, 3, 99, 99, // Y row 0
		4, 5, 6, 7, 99, 99, // Y row 1
		100, 101, 99, // U
		200, 201, 99, // V
	}
	layout := []PlaneLayout{{0, 6}, {12, 3}, {15, 3}}
	f, vis, err := NewFrameFromBuffer(src, BufferInit{Format: I420, CodedWidth: 4, CodedHeight: 2, Layout: layout})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Unref()
	if vis != (Rect{0, 0, 4, 2}) {
		t.Fatalf("visible %v", vis)
	}
	r, format, l, n, err := f.PrepareCopy(vis, CopyOptions{})
	if err != nil || n != 12 || format != I420 {
		t.Fatalf("prepare: %v %d %v", err, n, format)
	}
	dst := make([]byte, n)
	f.CopyTo(dst, r, format, l)
	if want := []byte{0, 1, 2, 3, 4, 5, 6, 7, 100, 101, 200, 201}; !bytes.Equal(dst, want) {
		t.Errorf("tight copy %v", dst)
	}
	// right half into a custom layout
	r, format, l, n, err = f.PrepareCopy(vis, CopyOptions{Rect: &Rect{2, 0, 2, 2}, Layout: []PlaneLayout{{0, 3}, {10, 1}, {15, 1}}})
	if err != nil || n != 16 {
		t.Fatalf("prepare rect: %v %d", err, n)
	}
	dst = make([]byte, n)
	f.CopyTo(dst, r, format, l)
	if want := []byte{2, 3, 0, 6, 7, 0, 0, 0, 0, 0, 101, 0, 0, 0, 0, 201}; !bytes.Equal(dst, want) {
		t.Errorf("rect copy %v", dst)
	}
	// errors
	if _, _, _, _, err := f.PrepareCopy(vis, CopyOptions{Rect: &Rect{1, 0, 2, 2}}); !errors.Is(err, ErrType) {
		t.Errorf("odd rect: %v", err)
	}
	if _, _, _, _, err := f.PrepareCopy(vis, CopyOptions{Layout: []PlaneLayout{{0, 2}, {8, 2}, {10, 2}}}); !errors.Is(err, ErrType) {
		t.Errorf("short stride: %v", err)
	}
	if _, _, _, _, err := f.PrepareCopy(vis, CopyOptions{Layout: []PlaneLayout{{0, 4}, {4, 2}, {10, 2}}}); !errors.Is(err, ErrType) {
		t.Errorf("overlap: %v", err)
	}
	if _, _, _, _, err := f.PrepareCopy(vis, CopyOptions{Format: NV12}); !errors.Is(err, ErrNotSupported) {
		t.Errorf("I420->NV12: %v", err)
	}
	if _, _, err := NewFrameFromBuffer(src[:10], BufferInit{Format: I420, CodedWidth: 4, CodedHeight: 2}); !errors.Is(err, ErrType) {
		t.Errorf("short data: %v", err)
	}
	if _, _, err := NewFrameFromBuffer(src, BufferInit{Format: I420, CodedWidth: 0, CodedHeight: 2}); !errors.Is(err, ErrType) {
		t.Errorf("zero size: %v", err)
	}
	if _, _, err := NewFrameFromBuffer(src, BufferInit{Format: I420, CodedWidth: 1 << 20, CodedHeight: 1 << 20}); err == nil {
		t.Error("huge frame accepted")
	}
	if n, err := AllocationSize(Rect{0, 0, 4, 2}, NV12, nil); err != nil || n != 12 {
		t.Errorf("NV12 size %d %v", n, err)
	}
	if n, err := AllocationSize(Rect{0, 0, 3, 3}, I420, nil); err != nil || n != 9+2*4 {
		t.Errorf("odd I420 size %d %v", n, err)
	}
	if n, err := AllocationSize(Rect{0, 0, 2, 2}, I420P10, nil); err != nil || n != 2*(4+1+1) {
		t.Errorf("I420P10 size %d %v", n, err)
	}
}

// TestCopyToRGB checks the YUV to RGB conversion and swizzles.
func TestCopyToRGB(t *testing.T) {
	// limited-range BT.709: Y 235 is white, Y 16 black, chroma neutral
	src := []byte{235, 235, 16, 16, 128, 128}
	f, vis, err := NewFrameFromBuffer(src, BufferInit{Format: I420, CodedWidth: 2, CodedHeight: 2,
		Layout: []PlaneLayout{{0, 2}, {4, 1}, {5, 1}}})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Unref()
	for _, tc := range []struct {
		format PixelFormat
		want   []byte
	}{
		{RGBA, []byte{255, 255, 255, 255, 255, 255, 255, 255, 0, 0, 0, 255, 0, 0, 0, 255}},
		{BGRX, []byte{255, 255, 255, 255, 255, 255, 255, 255, 0, 0, 0, 255, 0, 0, 0, 255}},
	} {
		r, format, l, n, err := f.PrepareCopy(vis, CopyOptions{Format: tc.format})
		if err != nil || n != 16 {
			t.Fatalf("%v: %v %d", tc.format, err, n)
		}
		dst := make([]byte, n)
		f.CopyTo(dst, r, format, l)
		if !bytes.Equal(dst, tc.want) {
			t.Errorf("%v: %v", tc.format, dst)
		}
	}
	// RGBA -> BGRA swizzle
	rgba, vis2, err := NewFrameFromBuffer([]byte{1, 2, 3, 4}, BufferInit{Format: RGBA, CodedWidth: 1, CodedHeight: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer rgba.Unref()
	r, format, l, n, _ := rgba.PrepareCopy(vis2, CopyOptions{Format: BGRA})
	dst := make([]byte, n)
	rgba.CopyTo(dst, r, format, l)
	if !bytes.Equal(dst, []byte{3, 2, 1, 4}) {
		t.Errorf("swizzle %v", dst)
	}
}

func TestAudioConversion(t *testing.T) {
	s16 := make([]byte, 8)
	for i, v := range []int16{0, 32767, -32768, 16384} {
		binary.LittleEndian.PutUint16(s16[2*i:], uint16(v))
	}
	a, err := NewAudio(S16, 8000, 2, 2, s16)
	if err != nil {
		t.Fatal(err)
	}
	// plane 1 of f32-planar: the right channel
	o := AudioCopyOptions{Plane: 1, FrameCount: -1, Format: F32Planar}
	n, err := a.CopySize(o)
	if err != nil || n != 8 {
		t.Fatalf("size %d %v", n, err)
	}
	dst := make([]byte, n)
	if err := a.CopyTo(dst, o); err != nil {
		t.Fatal(err)
	}
	got := []float32{math.Float32frombits(binary.LittleEndian.Uint32(dst)), math.Float32frombits(binary.LittleEndian.Uint32(dst[4:]))}
	if got[0] != 1 || got[1] != float32(16384.0/32767) {
		t.Errorf("s16->f32 %v", got)
	}
	if _, err := a.CopySize(AudioCopyOptions{Plane: 1, FrameCount: -1}); !errors.Is(err, ErrRange) {
		t.Errorf("interleaved plane 1: %v", err)
	}
	if _, err := a.CopySize(AudioCopyOptions{FrameOffset: 3, FrameCount: -1}); !errors.Is(err, ErrRange) {
		t.Errorf("offset past end: %v", err)
	}
	if _, err := NewAudio(F32, 8000, 4, 2, make([]byte, 8)); err == nil {
		t.Error("short data accepted")
	}
	// integer to integer goes through float, as Chromium (oracle values)
	o = AudioCopyOptions{Plane: 1, FrameCount: -1, Format: S32Planar}
	if err := a.CopyTo(dst, o); err != nil {
		t.Fatal(err)
	}
	if g0, g1 := int32(binary.LittleEndian.Uint32(dst)), int32(binary.LittleEndian.Uint32(dst[4:])); g0 != 2147483647 || g1 != 1073774592 {
		t.Errorf("s16->s32 %d %d", g0, g1)
	}
	u8 := make([]byte, 4)
	if err := a.CopyTo(u8, AudioCopyOptions{FrameCount: -1, Format: U8}); err != nil {
		t.Fatal(err)
	}
	if string(u8) != string([]byte{128, 255, 0, 191}) {
		t.Errorf("s16->u8 %v", u8)
	}
	if a.DurationMicros() != 250 {
		t.Errorf("duration %d", a.DurationMicros())
	}
}

type memSource []byte

func (m memSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (m memSource) Size() (int64, bool) { return int64(len(m)), true }

// decodeClip decodes the video track of a clip frame by frame and
// returns the frame count and a SHA-256 over every frame's I420 copy
// (with its timestamp).
func decodeClip(t *testing.T, path string, open func(media.Source) (media.Demuxer, error)) (int, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	d, err := open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	var tr media.Track
	for _, x := range d.Tracks() {
		if x.Kind == media.KindVideo {
			tr = x
		}
	}
	cs := tr.CodecString
	if cs == "vp9" { // WebM without CodecPrivate: the app supplies the full string
		cs = "vp09.00.10.08"
	}
	vc, ok := ParseVideoCodec(cs)
	if !ok {
		t.Fatalf("codec string %q", tr.CodecString)
	}
	var dec VideoDecoder
	if err := dec.Configure(VideoDecoderConfig{Codec: vc, Description: tr.Config, CodedWidth: tr.Width, CodedHeight: tr.Height}); err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	h := sha256.New()
	frames := 0
	sum := func(out []DecodedFrame) {
		for _, o := range out {
			vis := Rect{W: o.Frame.CodedWidth, H: o.Frame.CodedHeight}
			r, format, l, n, err := o.Frame.PrepareCopy(vis, CopyOptions{})
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, n)
			o.Frame.CopyTo(b, r, format, l)
			binary.Write(h, binary.LittleEndian, o.Timestamp)
			h.Write(b)
			o.Frame.Unref()
			frames++
		}
	}
	first := true
	for {
		s, err := d.ReadSample()
		if err != nil {
			break
		}
		if s.Track != tr.ID {
			continue
		}
		if first {
			if key, ok := IsKeyFrame(vc.Codec, s.Data, 0); ok && !key {
				t.Errorf("first sample not detected as key")
			}
			first = false
		}
		out, err := dec.Decode(Chunk{Key: s.Key, Timestamp: s.PTS.Microseconds(), Data: s.Data})
		if err != nil {
			t.Fatal(err)
		}
		sum(out)
	}
	sum(dec.Flush())
	// the plain decoder must give the same planes (8-bit 4:2:0 clips)
	ref := video.New(vc.Codec)
	if ref == nil {
		t.Fatal("no decoder")
	}
	defer ref.Close()
	if err := ref.Configure(tr.Config, tr.Width, tr.Height); err != nil {
		t.Fatal(err)
	}
	d2, _ := open(memSource(data))
	rh := sha256.New()
	refSum := func(fs []*video.Frame) {
		for _, v := range fs {
			binary.Write(rh, binary.LittleEndian, v.PTS.Microseconds())
			cw, ch := (v.Width+1)/2, (v.Height+1)/2
			for y := 0; y < v.Height; y++ {
				rh.Write(v.Y[y*v.YStride : y*v.YStride+v.Width])
			}
			for y := 0; y < ch; y++ {
				rh.Write(v.U[y*v.UVStride : y*v.UVStride+cw])
			}
			for y := 0; y < ch; y++ {
				rh.Write(v.V[y*v.UVStride : y*v.UVStride+cw])
			}
			v.Release()
		}
	}
	for {
		s, err := d2.ReadSample()
		if err != nil {
			break
		}
		if s.Track == tr.ID {
			fs, err := ref.Decode(s)
			if err != nil {
				t.Fatal(err)
			}
			refSum(fs)
		}
	}
	refSum(ref.Flush())
	if got, want := hex.EncodeToString(h.Sum(nil)), hex.EncodeToString(rh.Sum(nil)); got != want {
		t.Errorf("%s: WebCodecs frames differ from the plain decoder's", path)
	}
	return frames, hex.EncodeToString(h.Sum(nil))
}

// TestDecodeClips decodes known clips through the WebCodecs decoder and
// compares frame checksums (I420 planes and timestamps).
func TestDecodeClips(t *testing.T) {
	for _, c := range []struct {
		path   string
		open   func(media.Source) (media.Demuxer, error)
		frames int
		sum    string
	}{
		{"../../testdata/oracle/media/clip-vp9.webm", func(s media.Source) (media.Demuxer, error) { return webm.Open(s) }, wantVP9Frames, wantVP9Sum},
		{"../../testdata/oracle/media/clip-av1.mp4", func(s media.Source) (media.Demuxer, error) { return mp4.Open(s) }, wantAV1Frames, wantAV1Sum},
	} {
		n, sum := decodeClip(t, c.path, c.open)
		if n != c.frames || sum != c.sum {
			t.Errorf("%s: %d frames, sum %s; want %d, %s", c.path, n, sum, c.frames, c.sum)
		}
	}
}

// TestVP8RoundTrip encodes a gradient with the VP8 encoder and decodes
// it back.
func TestVP8RoundTrip(t *testing.T) {
	const w, h = 64, 48
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := 4 * (y*w + x)
			pix[i], pix[i+1], pix[i+2], pix[i+3] = byte(x*4), byte(y*5), 128, 255
		}
	}
	src, vis, err := NewFrameFromBuffer(pix, BufferInit{Format: RGBA, CodedWidth: w, CodedHeight: h})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Unref()
	vc, _ := ParseVideoCodec("vp8")
	var enc VideoEncoder
	if err := enc.Configure(VideoEncoderConfig{Codec: vc, Width: w, Height: h, Bitrate: 1_000_000, Framerate: 30}); err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	var dec VideoDecoder
	if err := dec.Configure(VideoDecoderConfig{Codec: vc}); err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	for i := 0; i < 3; i++ {
		ch, err := enc.Encode(src, vis, int64(i)*33333, 33333, true, false)
		if err != nil || ch == nil {
			t.Fatalf("encode %d: %v", i, err)
		}
		if (i == 0) != ch.Key || (i == 0) != ch.NewConfig {
			t.Errorf("frame %d key %v newConfig %v", i, ch.Key, ch.NewConfig)
		}
		out, err := dec.Decode(Chunk{Key: ch.Key, Timestamp: ch.Timestamp, Data: ch.Data})
		if err != nil || len(out) != 1 {
			t.Fatalf("decode %d: %v %d", i, err, len(out))
		}
		img := out[0].Frame.ToNRGBA(Rect{W: w, H: h})
		var diff, cnt float64
		for k := 0; k < len(pix); k += 4 {
			for c := 0; c < 3; c++ {
				diff += math.Abs(float64(img.Pix[k+c]) - float64(pix[k+c]))
				cnt++
			}
		}
		if diff/cnt > 6 || out[0].Timestamp != int64(i)*33333 {
			t.Errorf("frame %d: mean error %.1f, ts %d", i, diff/cnt, out[0].Timestamp)
		}
		out[0].Frame.Unref()
	}
}

func TestDecoderErrors(t *testing.T) {
	vc, _ := ParseVideoCodec("vp8")
	var dec VideoDecoder
	if _, err := dec.Decode(Chunk{Key: true, Data: []byte{1}}); !errors.Is(err, ErrDecode) {
		t.Errorf("unconfigured: %v", err)
	}
	if err := dec.Configure(VideoDecoderConfig{Codec: vc}); err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	if _, err := dec.Decode(Chunk{Key: true, Data: []byte{0x10, 0x02, 0, 0x9d, 1, 0x2a, 0x40, 0, 0x40, 0, 0xff}}); !errors.Is(err, ErrDecode) {
		t.Errorf("garbage: %v", err)
	}
	hv, _ := ParseVideoCodec("avc1.42001E")
	var hd VideoDecoder
	if err := hd.Configure(VideoDecoderConfig{Codec: hv, Description: []byte{1, 2}}); err == nil {
		hd.Close()
		t.Error("bad avcC accepted")
	}
}

// FuzzVideoDecode feeds arbitrary chunks to the WebCodecs video decoders:
// they must return errors, never panic or hang.
func FuzzVideoDecode(f *testing.F) {
	f.Add(byte(0), []byte{0x10, 0x02, 0, 0x9d, 1, 0x2a, 0x40, 0, 0x40, 0, 0xff})
	f.Add(byte(1), []byte{0x82, 0x49, 0x83, 0x42, 0x00, 0x13, 0xf0, 0x0e, 0xf6})
	f.Add(byte(2), []byte{0x12, 0x00, 0x0a, 0x0a, 0x00, 0x00, 0x00, 0x02, 0xaf, 0xff, 0x9b, 0x5f, 0x30, 0x08})
	codecs := []string{"vp8", "vp09.00.10.08", "av01.0.04M.08"}
	f.Fuzz(func(t *testing.T, which byte, data []byte) {
		vc, _ := ParseVideoCodec(codecs[int(which)%len(codecs)])
		var dec VideoDecoder
		if err := dec.Configure(VideoDecoderConfig{Codec: vc}); err != nil {
			t.Skip(err)
		}
		defer dec.Close()
		IsKeyFrame(vc.Codec, data, 0)
		// the same data as a key chunk, then twice as delta
		for i := 0; i < 3; i++ {
			out, err := dec.Decode(Chunk{Key: i == 0, Timestamp: int64(i), Data: data})
			for _, o := range out {
				o.Frame.Unref()
			}
			if err != nil {
				return
			}
		}
		for _, o := range dec.Flush() {
			o.Frame.Unref()
		}
	})
}

// FuzzFrameBuffer builds frames from arbitrary buffer inits and copies
// them out with arbitrary rects and formats.
func FuzzFrameBuffer(f *testing.F) {
	f.Add(byte(1), uint16(4), uint16(2), uint16(0), uint16(0), uint16(2), uint16(2), byte(0), make([]byte, 12))
	f.Add(byte(7), uint16(3), uint16(3), uint16(1), uint16(1), uint16(2), uint16(2), byte(15), make([]byte, 40))
	f.Fuzz(func(t *testing.T, fmtB byte, w, h, rx, ry, rw, rh uint16, dstB byte, data []byte) {
		format := PixelFormat(int(fmtB) % int(BGRX+1))
		if format == FormatNone {
			return
		}
		fr, vis, err := NewFrameFromBuffer(data, BufferInit{Format: format, CodedWidth: int(w % 512), CodedHeight: int(h % 512)})
		if err != nil {
			return
		}
		defer fr.Unref()
		dst := PixelFormat(int(dstB) % int(BGRX+1))
		o := CopyOptions{Format: dst, Rect: &Rect{int(rx % 512), int(ry % 512), int(rw % 512), int(rh % 512)}}
		r, df, l, n, err := fr.PrepareCopy(vis, o)
		if err != nil {
			return
		}
		if n > 64<<20 {
			t.Fatalf("allocation %d for a frame of %d bytes", n, len(data))
		}
		b := make([]byte, n)
		fr.CopyTo(b, r, df, l)
		fr.DrawImage(vis, int(rw%64)+1, int(rh%64)+1, int(dstB%4)*90, dstB&1 == 1)
		if v := fr.I420For(vis, 16, 16); v != nil {
			v.Release()
		}
	})
}

// FuzzAudioData checks AudioData construction and copies.
func FuzzAudioData(f *testing.F) {
	f.Add(byte(1), uint16(2), uint16(4), byte(0), uint16(0), int16(-1), byte(7), make([]byte, 16))
	f.Fuzz(func(t *testing.T, fmtB byte, ch, frames uint16, plane byte, off uint16, cnt int16, dstB byte, data []byte) {
		sf := SampleFormat(int(fmtB) % int(F32Planar+1))
		a, err := NewAudio(sf, 48000, int(frames), int(ch%300), data)
		if err != nil {
			return
		}
		o := AudioCopyOptions{Plane: int(plane), FrameOffset: int(off), FrameCount: int(cnt), Format: SampleFormat(int(dstB) % int(F32Planar+1))}
		n, err := a.CopySize(o)
		if err != nil {
			return
		}
		if n > 64<<20 {
			t.Fatalf("copy size %d", n)
		}
		if err := a.CopyTo(make([]byte, n), o); err != nil {
			t.Fatal(err)
		}
	})
}
