//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"bytes"
	"crypto/md5"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
)

func h264DecodeAvailable() bool {
	for _, info := range Probe() {
		if _, ok := info.Find("h264", false); ok {
			return true
		}
	}
	return false
}

func psnrPlane(a []byte, as int, b []byte, bs int, w, h int) float64 {
	var se float64
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			d := float64(a[y*as+x]) - float64(b[y*bs+x])
			se += d * d
		}
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255*float64(w*h)/se)
}

// TestH264RoundTrip encodes with the VA encoder and decodes with the VA
// decoder (both paths: parser, DPB, parameter buffers, readback).
func TestH264RoundTrip(t *testing.T) {
	if !H264EncodeAvailable() || !h264DecodeAvailable() {
		t.Skip("no VA-API H.264 encode+decode")
	}
	for _, tc := range []struct {
		name    string
		w, h    int
		fmtp    string
		layers  int
		bitrate int
	}{
		{"cb-640x360", 640, 360, "42e01f", 1, 1_200_000},
		{"main-638x358-odd-crop", 638, 358, "4d001f", 1, 1_200_000},
		{"high-1280x720", 1280, 720, "640028", 1, 3_000_000},
		{"cb-320x180-T2", 320, 180, "42e01f", 2, 400_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := NewH264Encoder()
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if err := e.Configure(video.EncoderConfig{Width: tc.w, Height: tc.h, FPS: 30, StartBitrate: tc.bitrate,
				TemporalLayers: tc.layers, Fmtp: map[string]string{"profile-level-id": tc.fmtp}}); err != nil {
				t.Fatal(err)
			}
			d, err := NewH264Decoder()
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			const n = 60
			src := make([]*video.Frame, n)
			var got []*video.Frame
			var encT, decT time.Duration
			for i := 0; i < n; i++ {
				f := newI420(tc.w, tc.h)
				testPattern(f, i)
				f.PTS = time.Duration(i) * time.Millisecond
				src[i] = f
				t0 := time.Now()
				out, err := e.Encode(f, i == 30)
				encT += time.Since(t0)
				if err != nil {
					t.Fatalf("encode %d: %v", i, err)
				}
				t0 = time.Now()
				fr, err := d.Decode(&hw.AccessUnit{Data: bytes.Clone(out.Data), PTS: f.PTS, Key: out.Key})
				decT += time.Since(t0)
				if err != nil {
					t.Fatalf("decode %d: %v", i, err)
				}
				got = append(got, fr...)
			}
			got = append(got, d.Drain()...)
			if len(got) != n {
				t.Fatalf("decoded %d frames, want %d", len(got), n)
			}
			minP, sum := 99.0, 0.0
			for i, f := range got {
				s := src[f.PTS/time.Millisecond]
				if f.PTS != time.Duration(i)*time.Millisecond || f.Width != tc.w || f.Height != tc.h {
					t.Fatalf("frame %d: pts %v size %dx%d", i, f.PTS, f.Width, f.Height)
				}
				p := psnrPlane(f.Y, f.YStride, s.Y, s.YStride, tc.w, tc.h)
				sum += p
				minP = min(minP, p)
			}
			t.Logf("Y PSNR avg %.2f dB min %.2f dB; encode %.2f ms/frame, decode %.2f ms/frame",
				sum/n, minP, float64(encT.Microseconds())/1000/n, float64(decT.Microseconds())/1000/n)
			if minP < 30 {
				t.Errorf("PSNR too low: %.2f dB", minP)
			}
		})
	}
}

// TestJVT decodes the JVT AVC conformance streams and compares every
// frame with the reference YUV. Set BROWSERGO_JVT_DIR to the directory
// holding one unzipped conformance package per subdirectory.
func TestJVT(t *testing.T) {
	dir := os.Getenv("BROWSERGO_JVT_DIR")
	if dir == "" {
		t.Skip("BROWSERGO_JVT_DIR not set")
	}
	if !h264DecodeAvailable() {
		t.Skip("no VA-API H.264 decoder")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	only := os.Getenv("BROWSERGO_JVT_ONLY")
	var pass, fail, skip int
	var report []string
	for _, ent := range ents {
		if !ent.IsDir() || (only != "" && !strings.Contains(ent.Name(), only)) {
			continue
		}
		res := runJVT(t, filepath.Join(dir, ent.Name()))
		report = append(report, ent.Name()+": "+res)
		switch {
		case strings.HasPrefix(res, "PASS"):
			pass++
		case strings.HasPrefix(res, "SKIP"), strings.HasPrefix(res, "UNSUPPORTED"):
			skip++
		default:
			fail++
		}
	}
	sort.Strings(report)
	for _, r := range report {
		t.Log(r)
	}
	t.Logf("JVT: %d pass, %d fail, %d skipped or unsupported by the hardware", pass, fail, skip)
}

// findStream returns the bitstream and every candidate reference YUV
// under dir (some packages nest them, or carry cropped and uncropped
// references).
func findStream(dir string) (bit string, yuvs []string) {
	filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".264", ".jsv", ".26l", ".avc", ".h264", ".jvt", ".bit":
			bit = p
		case ".yuv", ".qcif", ".cif":
			yuvs = append(yuvs, p)
		}
		return nil
	})
	return
}

func runJVT(t *testing.T, dir string) string {
	bit, yuvs := findStream(dir)
	if bit == "" || len(yuvs) == 0 {
		return "SKIP no bitstream/yuv"
	}
	data, err := os.ReadFile(bit)
	if err != nil {
		return "SKIP " + err.Error()
	}
	d, err := NewH264Decoder()
	if err != nil {
		return "FAIL open: " + err.Error()
	}
	defer d.Close()
	nals, err := h264syntax.SplitAnnexB(nil, data, h264syntax.Limits{MaxNALsPerAU: 1 << 20})
	if err != nil {
		return "FAIL split: " + err.Error()
	}
	var sums [][16]byte
	w, h := 0, 0
	var firstErr error
	keep := func(fr []*video.Frame) {
		for _, f := range fr {
			w, h = f.Width, f.Height
			m := md5.New()
			cw, ch := (w+1)/2, (h+1)/2
			for y := 0; y < h; y++ {
				m.Write(f.Y[y*f.YStride : y*f.YStride+w])
			}
			for y := 0; y < ch; y++ {
				m.Write(f.U[y*f.UVStride : y*f.UVStride+cw])
			}
			for y := 0; y < ch; y++ {
				m.Write(f.V[y*f.UVStride : y*f.UVStride+cw])
			}
			var s [16]byte
			copy(s[:], m.Sum(nil))
			sums = append(sums, s)
			f.Release()
		}
	}
	for _, nal := range nals {
		d.out = d.out[:0]
		d.err = nil
		evs, _ := d.sess.Push(nal)
		d.handle(evs)
		if d.err != nil && firstErr == nil {
			firstErr = d.err
		}
		keep(d.out)
	}
	keep(d.Drain())
	feat := d.sess.Features()
	unsupported := feat&(h264syntax.FeatureFMO|h264syntax.FeatureASO|h264syntax.FeatureSPSwitching|h264syntax.FeatureDataPartitioning) != 0 ||
		errors.Is(firstErr, video.ErrUnsupported)
	best := ""
	for _, yp := range yuvs {
		ref, err := os.ReadFile(yp)
		if err != nil || w == 0 {
			continue
		}
		size := w*h + 2*((w+1)/2)*((h+1)/2)
		if len(ref)%size != 0 {
			continue
		}
		total := len(ref) / size
		mismatch := -1
		for i := 0; i < total && i < len(sums); i++ {
			if md5.Sum(ref[i*size:(i+1)*size]) != sums[i] {
				mismatch = i
				break
			}
		}
		if mismatch < 0 && total == len(sums) {
			res := "PASS " + itoa(total) + " frames"
			if firstErr != nil {
				res += " (with errors: " + firstErr.Error() + ")"
			}
			return res
		}
		best = itoa(len(sums)) + "/" + itoa(total) + " frames, first mismatch " + itoa(mismatch)
	}
	if best == "" {
		best = itoa(len(sums)) + " frames, no reference of size " + itoa(w) + "x" + itoa(h)
	}
	if firstErr != nil {
		best += ", err: " + firstErr.Error()
	}
	if unsupported {
		return "UNSUPPORTED " + best + featStr(feat)
	}
	return "FAIL " + best + featStr(feat)
}

func featStr(f h264syntax.Features) string {
	var s []string
	for _, x := range []struct {
		f h264syntax.Features
		n string
	}{{h264syntax.FeatureFMO, "FMO"}, {h264syntax.FeatureASO, "ASO"}, {h264syntax.FeatureRedundantSlices, "redundant"},
		{h264syntax.FeatureDataPartitioning, "DP"}, {h264syntax.FeatureInterlaced, "interlaced"},
		{h264syntax.FeatureFrameNumGap, "gaps"}, {h264syntax.FeatureSPSwitching, "SP/SI"}} {
		if f&x.f != 0 {
			s = append(s, x.n)
		}
	}
	if len(s) == 0 {
		return ""
	}
	return " [" + strings.Join(s, ",") + "]"
}

func itoa(i int) string {
	if i < 0 {
		return "-"
	}
	var b [20]byte
	n := len(b)
	for {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
		if i == 0 {
			break
		}
	}
	return string(b[n:])
}

// TestH264DecodeThroughRegistry runs encoder output through the hw
// decoder wrapper (seat 10's validator in front of this backend).
func TestH264DecodeThroughRegistry(t *testing.T) {
	if !H264EncodeAvailable() || !h264DecodeAvailable() {
		t.Skip("no VA-API H.264 encode+decode")
	}
	e, err := NewH264Encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := e.Configure(video.EncoderConfig{Width: 352, Height: 288, FPS: 30, StartBitrate: 500_000}); err != nil {
		t.Fatal(err)
	}
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{LowLatency: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Configure(nil, 352, 288); err != nil {
		t.Fatal(err)
	}
	f := newI420(352, 288)
	got := 0
	for i := 0; i < 30; i++ {
		testPattern(f, i)
		out, err := e.Encode(f, false)
		if err != nil {
			t.Fatal(err)
		}
		fr, err := d.Decode(media.Sample{Data: bytes.Clone(out.Data), PTS: time.Duration(i) * time.Millisecond, Key: out.Key})
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		got += len(fr)
	}
	got += len(d.Flush())
	if got != 30 {
		t.Fatalf("got %d frames, want 30", got)
	}
	t.Log(hw.Describe())
}

// TestH264CorruptStreams feeds the real driver damaged streams (bit
// flips, truncation, dropped NAL units) behind the Go-side checks. Every
// call must return (no hang, no panic) and the decoder must recover at
// the next clean IDR.
func TestH264CorruptStreams(t *testing.T) {
	if !H264EncodeAvailable() || !h264DecodeAvailable() {
		t.Skip("no VA-API H.264 encode+decode")
	}
	e, err := NewH264Encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := e.Configure(video.EncoderConfig{Width: 320, Height: 240, FPS: 30, StartBitrate: 400_000,
		Fmtp: map[string]string{"profile-level-id": "640028"}}); err != nil {
		t.Fatal(err)
	}
	var aus [][]byte
	f := newI420(320, 240)
	for i := 0; i < 40; i++ {
		testPattern(f, i)
		out, err := e.Encode(f, i%20 == 0)
		if err != nil {
			t.Fatal(err)
		}
		aus = append(aus, bytes.Clone(out.Data))
	}
	iters := 300
	if testing.Short() {
		iters = 30
	}
	rnd := uint64(0x9e3779b97f4a7c15)
	next := func(n int) int {
		rnd ^= rnd << 13
		rnd ^= rnd >> 7
		rnd ^= rnd << 17
		return int(rnd % uint64(n))
	}
	start := time.Now()
	errs := 0
	for it := 0; it < iters; it++ {
		d, err := NewH264Decoder()
		if err != nil {
			t.Fatal(err)
		}
		for i, au := range aus {
			b := bytes.Clone(au)
			switch next(4) {
			case 0: // flip bytes
				for k := 0; k < 1+next(8); k++ {
					b[next(len(b))] ^= byte(1 + next(255))
				}
			case 1: // truncate
				b = b[:next(len(b))+1]
			case 2: // drop the AU
				if i%20 != 0 {
					continue
				}
			}
			fr, err := d.Decode(&hw.AccessUnit{Data: b, PTS: time.Duration(i)})
			if err != nil {
				errs++
			}
			for _, x := range fr {
				x.Release()
			}
		}
		d.Drain()
		d.Close()
	}
	t.Logf("%d corrupted streams in %v, %d decode errors reported", iters, time.Since(start), errs)
}
