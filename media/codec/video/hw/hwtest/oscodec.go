package hwtest

// Shared tests for OS codec backends (Media Foundation, VideoToolbox,
// VA-API): each backend's test file calls these after importing the
// backend.

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
	"browser/media/container/mp4"
)

func caps(t *testing.T) []hw.Capability {
	c := hw.Capabilities()
	t.Logf("backends:\n%s", hw.Describe())
	if len(c) == 0 {
		t.Skip("no OS video codecs here")
	}
	return c
}

func accels(t *testing.T, codec string, encode bool) []hw.Accel {
	return accelsFor(t, codec, encode, 0, 0)
}

// accelsFor lists the acceleration paths for codec that accept w x h
// (0 = any size).
func accelsFor(t *testing.T, codec string, encode bool, w, h int) []hw.Accel {
	var out []hw.Accel
	for _, c := range caps(t) {
		if c.Codec == codec && c.Encode == encode && (w == 0 || w >= c.MinWidth && h >= c.MinHeight) {
			out = append(out, c.Accel)
		}
	}
	return out
}

func withPolicy(t *testing.T, a hw.Accel) {
	if a == hw.AccelHardware {
		hw.SetPolicy(hw.Policy{DisableOSSoftware: true})
	} else {
		hw.SetPolicy(hw.Policy{DisableHardware: true})
	}
	t.Cleanup(func() { hw.SetPolicy(hw.Policy{}) })
}

func pattern(w, h, n int) *video.Frame {
	f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4), YStride: w, UVStride: w / 2}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f.Y[y*w+x] = byte((x + 2*n) ^ (y + n))
		}
	}
	for y := 0; y < h/2; y++ {
		for x := 0; x < w/2; x++ {
			f.U[y*w/2+x] = byte(128 + 40*math.Sin(float64(x+n)/9))
			f.V[y*w/2+x] = byte(128 + 40*math.Cos(float64(y-n)/7))
		}
	}
	return f
}

// PCMDecodeIsExact decodes I_PCM streams, which every decoder must
// reproduce bit-exactly, through each acceleration path.
func PCMDecodeIsExact(t *testing.T) {
	for _, a := range accels(t, media.CodecH264, false) {
		t.Run(a.String(), func(t *testing.T) {
			withPolicy(t, a)
			d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{LowLatency: true})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			w, h := 176, 144
			p := &h264.PCMWriter{W: w, H: h}
			var in []*video.Frame
			var out []*video.Frame
			for i := 0; i < 10; i++ {
				f := pattern(w, h, i)
				in = append(in, f)
				au := p.AppendAccessUnit(nil, f.Y, f.U, f.V, f.YStride, f.UVStride, i%5 == 0)
				fr, err := d.Decode(media.Sample{Data: au, PTS: time.Duration(i) * 33 * time.Millisecond, Key: i%5 == 0})
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				out = append(out, fr...)
			}
			out = append(out, d.Flush()...)
			if len(out) != len(in) {
				t.Fatalf("%d frames out, want %d", len(out), len(in))
			}
			for i := range out {
				if psnr(in[i], out[i]) != math.Inf(1) {
					t.Fatalf("frame %d differs (PSNR %.2f)", i, psnr(in[i], out[i]))
				}
			}
		})
	}
}

func psnr(a, b *video.Frame) float64 {
	if a.Width != b.Width || a.Height != b.Height {
		return 0
	}
	var se float64
	n := 0
	for y := 0; y < a.Height; y++ {
		for x := 0; x < a.Width; x++ {
			d := float64(a.Y[y*a.YStride+x]) - float64(b.Y[y*b.YStride+x])
			se += d * d
			n++
		}
	}
	if se == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(255*255/(se/float64(n)))
}

// DecodeMP4 decodes the first track of an MP4 (h264/testdata/high.mp4:
// High profile with B-pyramid, 100x60; hevc/testdata/hevc8.mp4: Main,
// 96x64) through every acceleration path for codec and checks frame
// count, size and presentation order.
func DecodeMP4(t *testing.T, path, codec string, w, h int) {
	as := accels(t, codec, false)
	if len(as) == 0 {
		t.Skipf("no OS decoder for %s", codec)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dm, err := mp4.Open(memSource(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := dm.Tracks()[0]
	var samples []media.Sample
	for {
		s, err := dm.ReadSample()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, s)
	}
	for _, a := range as {
		t.Run(a.String(), func(t *testing.T) {
			withPolicy(t, a)
			d, err := hw.NewDecoder(codec, hw.DecoderOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if err := d.Configure(tr.Config, 0, 0); err != nil {
				t.Fatal(err)
			}
			var pts []time.Duration
			for i, s := range samples {
				fr, err := d.Decode(s)
				if err != nil {
					t.Fatalf("sample %d: %v", i, err)
				}
				for _, f := range fr {
					pts = append(pts, f.PTS)
					if f.Width != w || f.Height != h {
						t.Fatalf("frame size %dx%d", f.Width, f.Height)
					}
				}
			}
			for _, f := range d.Flush() {
				pts = append(pts, f.PTS)
			}
			if len(pts) != len(samples) {
				t.Fatalf("%d frames for %d samples", len(pts), len(samples))
			}
			for i := 1; i < len(pts); i++ {
				if pts[i] <= pts[i-1] {
					t.Fatalf("output not in presentation order: %v", pts)
				}
			}
		})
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

// EncodeDecodeRoundTrip encodes 60 frames (bitrate change, forced key
// frame) and decodes them, checking PSNR.
func EncodeDecodeRoundTrip(t *testing.T) {
	w, h := 320, 240
	if v := os.Getenv("BROWSERGO_HW_ENC_SIZE"); v != "" {
		fmt.Sscanf(v, "%dx%d", &w, &h)
	}
	// 1 Mb/s at 320x240, scaled with the area; 30% of it from frame 30.
	rate := int(int64(1_000_000) * int64(w*h) / (320 * 240))
	encs := accelsFor(t, media.CodecH264, true, w, h)
	if len(encs) == 0 {
		t.Skipf("no H.264 encoder for %dx%d", w, h)
	}
	for _, a := range encs {
		t.Run(a.String(), func(t *testing.T) {
			withPolicy(t, a)
			e := hw.NewEncoder(media.CodecH264)
			defer e.Close()
			fmtp := map[string]string{"profile-level-id": "42e01f", "packetization-mode": "1"}
			n, wantFrames := 60, 55
			if underWine() {
				// Wine's encoder MFT wraps x264 with its default
				// settings: High profile, B-frames, 50 frames of
				// lookahead, and no ICodecAPI.
				fmtp, n, wantFrames = map[string]string{"packetization-mode": "1"}, 120, 60
			}
			err := e.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30, StartBitrate: rate, TemporalLayers: 1, Fmtp: fmtp})
			if err != nil {
				t.Fatal(err)
			}
			hw.SetPolicy(hw.Policy{})
			d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{LowLatency: true})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var src []*video.Frame
			decoded := 0
			var minPSNR = math.Inf(1)
			bytes, keys, frames := 0, 0, 0
			start := time.Now()
			for i := 0; i < n; i++ {
				f := pattern(w, h, i)
				f.PTS = time.Duration(i) * 33 * time.Millisecond
				src = append(src, f)
				if i == 30 {
					e.SetRates(rate*3/10, 30)
				}
				ef, err := e.Encode(f, i == 45)
				if err != nil {
					t.Fatalf("encode %d: %v", i, err)
				}
				if ef == nil {
					continue
				}
				frames++
				bytes += len(ef.Data)
				if ef.Key {
					keys++
				}
				if i == 45 && !ef.Key && !underWine() {
					t.Errorf("forced key frame %d is not a key frame", i)
				}
				fr, err := d.Decode(media.Sample{Data: append([]byte(nil), ef.Data...), PTS: ef.PTS, Key: ef.Key})
				if err != nil {
					t.Fatalf("decode %d: %v", i, err)
				}
				for _, o := range fr {
					idx := int(o.PTS / (33 * time.Millisecond))
					if p := psnr(src[idx], o); p < minPSNR {
						minPSNR = p
					}
					decoded++
				}
			}
			el := time.Since(start)
			t.Logf("%s: %d frames, %d keys, %d bytes, min PSNR %.1f dB, %.1f ms/frame (encode+decode)",
				a, frames, keys, bytes, minPSNR, float64(el.Microseconds())/1000/float64(n))
			if frames < wantFrames || decoded < frames-2 || minPSNR < 28 {
				t.Fatalf("frames %d decoded %d min PSNR %.1f", frames, decoded, minPSNR)
			}
		})
	}
}

// RunConformance runs the JVT conformance streams unpacked under
// $BROWSERGO_JVT_DIR (one directory per zip); BROWSERGO_JVT_MATCH filters
// by substring.
func RunConformance(t *testing.T) {
	dir := os.Getenv("BROWSERGO_JVT_DIR")
	if dir == "" {
		t.Skip("BROWSERGO_JVT_DIR not set")
	}
	m := os.Getenv("BROWSERGO_JVT_MATCH")
	for _, a := range accels(t, media.CodecH264, false) {
		t.Run(a.String(), func(t *testing.T) {
			withPolicy(t, a)
			res := Conformance(dir, func(n string) bool { return m == "" || strings.Contains(n, m) }, t.Logf)
			pass, skip := 0, 0
			for _, r := range res {
				if r.Passed() {
					pass++
				}
				if r.Skipped != "" {
					skip++
				}
			}
			t.Logf("%s: %d/%d bit-exact, %d skipped (unsupported)", a, pass, len(res), skip)
		})
	}
}
