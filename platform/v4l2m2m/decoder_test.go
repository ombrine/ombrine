//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"encoding/binary"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

const fakePath = "/dev/video9"

func keySample(w, h int, seed byte) []byte {
	b := []byte{'K', 0, 0, 0, 0, seed}
	binary.LittleEndian.PutUint16(b[1:], uint16(w))
	binary.LittleEndian.PutUint16(b[3:], uint16(h))
	return b
}

func hdrSample(w, h int) []byte { return keySample(w, h, 0)[:5:5] }

func interSample(seed byte) []byte { return []byte{'P', seed} }

var testOpts = DecoderOptions{Timeout: 100 * time.Millisecond}

func openFake(t testing.TB, f *fakeDev, codec Codec, o DecoderOptions) *Decoder {
	t.Helper()
	d, err := openDecoder(f.backend(fakePath), fakePath, codec, o)
	if err != nil {
		t.Fatalf("openDecoder: %v (violations %v)", err, f.violations)
	}
	return d
}

// faultAt returns a fault function choosing v at the n-th (1-based)
// question about site.
func faultAt(site string, n, v int) func(string, int) int {
	seen := 0
	return func(s string, _ int) int {
		if s != site {
			return 0
		}
		seen++
		if seen == n {
			return v
		}
		return 0
	}
}

func checkClean(t *testing.T, f *fakeDev) {
	t.Helper()
	if len(f.violations) > 0 {
		t.Errorf("protocol violations: %v", f.violations)
	}
	if f.maps != f.unmaps {
		t.Errorf("mmap leak: %d maps, %d unmaps", f.maps, f.unmaps)
	}
}

func checkFrame(t *testing.T, fr *video.Frame, w, h int, seed byte, x0, y0 int) {
	t.Helper()
	if fr.Width != w || fr.Height != h {
		t.Fatalf("frame is %dx%d, want %dx%d", fr.Width, fr.Height, w, h)
	}
	if err := video.CheckI420(fr, w, h); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]int{{0, 0}, {w - 1, 0}, {3, 5}, {w - 1, h - 1}} {
		x, y := p[0], p[1]
		if got, want := fr.Y[y*fr.YStride+x], seed+byte(x+x0)+byte(2*(y+y0)); got != want {
			t.Fatalf("Y(%d,%d) = %d, want %d", x, y, got, want)
		}
	}
	cx, cy := x0/2, y0/2
	if got, want := fr.U[0], seed+100+byte(cx+cy); got != want {
		t.Fatalf("U(0,0) = %d, want %d", got, want)
	}
	if got, want := fr.V[fr.UVStride+1], seed+50+byte(cx+1+cy+1); got != want {
		t.Fatalf("V(1,1) = %d, want %d", got, want)
	}
}

func TestDecodeFlow(t *testing.T) {
	cases := []struct {
		mplane bool
		raw    string
	}{
		{false, "NV12"}, {true, "NV12"}, {false, "YU12"}, {true, "YU12"},
		{true, "NM12"}, {true, "YM12"}, {false, "NV21"}, {true, "NM21"}, {false, "YV12"}, {true, "YM21"},
	}
	for _, c := range cases {
		t.Run(c.raw, func(t *testing.T) {
			f := newFakeDecoder(c.mplane, "H264", c.raw)
			d := openFake(t, f, media.CodecH264, testOpts)
			var got []*video.Frame
			seeds := []byte{10, 20, 30, 40, 50}
			for i, s := range seeds {
				var smp []byte
				if i == 0 {
					smp = keySample(318, 180, s)
				} else {
					smp = interSample(s)
				}
				fr, err := d.Decode(smp, time.Duration(i)*40*time.Millisecond, i == 0)
				if err != nil {
					t.Fatalf("Decode %d: %v", i, err)
				}
				got = append(got, fr...)
			}
			got = append(got, d.Flush()...)
			if len(got) != len(seeds) {
				t.Fatalf("got %d frames, want %d (errors %d, violations %v)", len(got), len(seeds), d.Errors, f.violations)
			}
			for i, fr := range got {
				if fr.PTS != time.Duration(i)*40*time.Millisecond {
					t.Errorf("frame %d PTS %v", i, fr.PTS)
				}
				checkFrame(t, fr, 318, 180, seeds[i], 0, 0)
			}
			if w, h := d.Size(); w != 318 || h != 180 {
				t.Errorf("Size = %dx%d", w, h)
			}
			d.Close()
			d.Close()
			checkClean(t, f)
			if !f.closed {
				t.Error("device not closed")
			}
		})
	}
}

func TestDecodeCompose(t *testing.T) {
	for _, noCompose := range []bool{false, true} {
		f := newFakeDecoder(true, "VP90", "NV12")
		f.visL, f.visT = 2, 4
		f.noCompose = noCompose
		d := openFake(t, f, media.CodecVP9, testOpts)
		fr, err := d.Decode(keySample(300, 170, 7), 0, true)
		if err != nil || len(fr) != 1 {
			t.Fatalf("Decode: %v, %d frames", err, len(fr))
		}
		checkFrame(t, fr[0], 300, 170, 7, 2, 4)
		d.Close()
		checkClean(t, f)
	}
}

func TestDecodeHeaderSeparate(t *testing.T) {
	f := newFakeDecoder(false, "HEVC", "NV12")
	d := openFake(t, f, media.CodecHEVC, testOpts)
	if fr, err := d.Decode(hdrSample(64, 64), 0, true); err != nil || len(fr) != 0 {
		t.Fatalf("header: %v %d", err, len(fr))
	}
	fr, err := d.Decode([]byte{'M'}, 0, false)
	if err != nil || len(fr) != 0 {
		t.Fatalf("metadata: %v %d", err, len(fr))
	}
	fr, err = d.Decode(interSample(3), time.Second, false)
	if err != nil || len(fr) != 1 || fr[0].PTS != time.Second {
		t.Fatalf("picture: %v %v", err, fr)
	}
	d.Close()
	checkClean(t, f)
}

func TestResolutionChange(t *testing.T) {
	for _, mplane := range []bool{false, true} {
		f := newFakeDecoder(mplane, "H264", "NV12")
		d := openFake(t, f, media.CodecH264, testOpts)
		samples := [][]byte{keySample(320, 180, 1), interSample(2), interSample(3), keySample(640, 360, 4), interSample(5), keySample(640, 360, 6), keySample(176, 144, 7)}
		sizes := [][2]int{{320, 180}, {320, 180}, {320, 180}, {640, 360}, {640, 360}, {640, 360}, {176, 144}}
		var got []*video.Frame
		for i, s := range samples {
			fr, err := d.Decode(s, time.Duration(i), s[0] == 'K')
			if err != nil {
				t.Fatalf("Decode %d: %v (%v)", i, err, f.violations)
			}
			got = append(got, fr...)
		}
		got = append(got, d.Flush()...)
		if len(got) != len(samples) {
			t.Fatalf("mplane=%v: %d frames, want %d", mplane, len(got), len(samples))
		}
		for i, fr := range got {
			if fr.PTS != time.Duration(i) || fr.Width != sizes[i][0] || fr.Height != sizes[i][1] {
				t.Errorf("frame %d: PTS %v size %dx%d, want %dx%d", i, fr.PTS, fr.Width, fr.Height, sizes[i][0], sizes[i][1])
			}
			checkFrame(t, fr, sizes[i][0], sizes[i][1], samples[i][len(samples[i])-1], 0, 0)
		}
		d.Close()
		checkClean(t, f)
	}
}

func TestFlushHeldFrames(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		f := newFakeDecoder(true, "H264", "NV12")
		f.latency = 2
		f.noDecCmd = legacy
		d := openFake(t, f, media.CodecH264, testOpts)
		n := 0
		for i := 0; i < 4; i++ {
			s := interSample(byte(i))
			if i == 0 {
				s = keySample(64, 48, 0)
			}
			fr, err := d.Decode(s, time.Duration(i), i == 0)
			if err != nil {
				t.Fatal(err)
			}
			n += len(fr)
		}
		if n != 2 {
			t.Fatalf("legacy=%v: %d frames before the drain, want 2", legacy, n)
		}
		fl := d.Flush()
		if len(fl) != 2 || fl[0].PTS != 2 || fl[1].PTS != 3 {
			t.Fatalf("legacy=%v: Flush returned %d frames", legacy, len(fl))
		}
		// Decoding continues after the drain with the state kept.
		var more []*video.Frame
		for i := 4; i < 8; i++ {
			fr, err := d.Decode(interSample(byte(i)), time.Duration(i), false)
			if err != nil {
				t.Fatalf("after drain: %v", err)
			}
			more = append(more, fr...)
		}
		more = append(more, d.Flush()...)
		if len(more) != 4 || more[0].PTS != 4 || more[3].PTS != 7 {
			t.Fatalf("legacy=%v: %d frames after the drain", legacy, len(more))
		}
		if len(d.Flush()) != 0 {
			t.Fatal("second Flush returned frames")
		}
		d.Close()
		checkClean(t, f)
	}
}

func TestReset(t *testing.T) {
	f := newFakeDecoder(true, "VP80", "NV12")
	f.latency = 1
	d := openFake(t, f, media.CodecVP8, testOpts)
	for i := 0; i < 3; i++ {
		s := interSample(byte(i))
		if i == 0 {
			s = keySample(32, 32, 0)
		}
		if _, err := d.Decode(s, time.Duration(i), i == 0); err != nil {
			t.Fatal(err)
		}
	}
	d.Reset()
	if _, err := d.Decode(interSample(9), 9, false); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Fatalf("inter frame after Reset: %v", err)
	}
	if _, err := d.Decode(keySample(32, 32, 5), 10, true); err != nil {
		t.Fatal(err)
	}
	fr := d.Flush()
	if len(fr) != 1 || fr[0].PTS != 10 {
		t.Fatalf("after reset: %d frames", len(fr))
	}
	d.Close()
	checkClean(t, f)
}

func TestDecodeErrorFlag(t *testing.T) {
	f := newFakeDecoder(false, "H264", "NV12")
	d := openFake(t, f, media.CodecH264, testOpts)
	var n int
	for i, s := range [][]byte{keySample(64, 64, 1), {'E'}, interSample(2)} {
		fr, err := d.Decode(s, time.Duration(i), i == 0)
		if err != nil {
			t.Fatal(err)
		}
		n += len(fr)
	}
	if n != 2 || d.Errors != 2 { // CAPTURE and OUTPUT both flagged
		t.Fatalf("%d frames, %d errors", n, d.Errors)
	}
	d.Close()
	checkClean(t, f)
}

func TestDecodeInputValidation(t *testing.T) {
	f := newFakeDecoder(false, "H264", "NV12")
	d := openFake(t, f, media.CodecH264, testOpts)
	if _, err := d.Decode(nil, 0, true); !errors.Is(err, video.ErrCorrupt) {
		t.Errorf("empty sample: %v", err)
	}
	if _, err := d.Decode(make([]byte, MaxSampleSize+1), 0, true); !errors.Is(err, video.ErrTooLarge) {
		t.Errorf("huge sample: %v", err)
	}
	if _, err := d.Decode(make([]byte, 5<<20), 0, true); !errors.Is(err, video.ErrTooLarge) {
		t.Errorf("sample bigger than the buffer: %v", err)
	}
	if _, err := d.Decode(interSample(1), 0, false); !errors.Is(err, video.ErrNeedKeyFrame) {
		t.Errorf("first sample not key: %v", err)
	}
	if _, err := d.Decode(keySample(64, 64, 1), 0, true); err != nil {
		t.Errorf("decoder unusable after input errors: %v", err)
	}
	d.Close()
	if _, err := d.Decode(keySample(64, 64, 1), 0, true); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: %v", err)
	}
	if d.Flush() != nil {
		t.Error("Flush after Close")
	}
	d.Reset()
	checkClean(t, f)
}

func TestDecoderOpenFailures(t *testing.T) {
	f := newFakeDecoder(false, "H264", "NV12")
	if _, err := openDecoder(f.backend(fakePath), fakePath, "theora", testOpts); !errors.Is(err, ErrUnsupported) {
		t.Errorf("unknown codec: %v", err)
	}
	if _, err := openDecoder(f.backend(fakePath), "/dev/video0", media.CodecH264, testOpts); !errors.Is(err, ErrNoDevice) {
		t.Errorf("missing node: %v", err)
	}
	f.outFmts = f.outFmts[:1]
	if _, err := openDecoder(f.backend(fakePath), fakePath, media.CodecVP9, testOpts); !errors.Is(err, ErrUnsupported) {
		t.Errorf("codec not offered: %v", err)
	}
	checkClean(t, f)
	w := newFakeDecoder(false, "H264")
	w.mode = fakeWebcam
	if _, err := openDecoder(w.backend(fakePath), fakePath, media.CodecH264, testOpts); !errors.Is(err, ErrNoDevice) {
		t.Errorf("webcam: %v", err)
	}
	if !w.closed {
		t.Error("webcam handle left open")
	}
}

// TestDecoderDeviceFaults injects one bogus driver answer at a time and
// checks the session fails cleanly (an error, no panic, no leak) or
// carries on.
func TestDecoderDeviceFaults(t *testing.T) {
	sites := map[string]int{"querycap": 8, "enumfmt": 10, "reqbufs": 8, "querybuf": 12, "gfmt": 12, "gselection": 8,
		"gctrl": 8, "dqbuf": 24, "dqevent": 10, "poll": 12, "mmap": 6, "errno": 40, "process": 10}
	for site, n := range sites {
		for v := 1; v < n; v++ {
			for at := 1; at <= 6; at += 5 {
				f := newFakeDecoder(v%2 == 0, "H264", "NV12")
				f.fault = faultAt(site, at, v)
				d, err := openDecoder(f.backend(fakePath), fakePath, media.CodecH264, testOpts)
				if err != nil {
					if !errors.Is(err, ErrDevice) && !errors.Is(err, ErrTimeout) && !errors.Is(err, ErrNoDevice) && !errors.Is(err, ErrUnsupported) {
						t.Errorf("%s=%d@%d: open error %v not classified", site, v, at, err)
					}
					checkClean(t, f)
					continue
				}
				for i := 0; i < 6; i++ {
					s := interSample(byte(i))
					if i == 0 || i == 3 {
						s = keySample(64+32*(i/3), 48, byte(i))
					}
					_, _ = d.Decode(s, time.Duration(i), i == 0 || i == 3)
				}
				d.Flush()
				d.Reset()
				_, _ = d.Decode(keySample(64, 48, 1), 0, true)
				d.Close()
				if f.maps != f.unmaps {
					t.Errorf("%s=%d@%d: %d maps, %d unmaps", site, v, at, f.maps, f.unmaps)
				}
			}
		}
	}
}

func TestDecoderBogusCaptureFormat(t *testing.T) {
	// The driver's default CAPTURE format is a tiled one we cannot
	// convert: the decoder picks NV12 from the enumerated list.
	f := newFakeDecoder(true, "H264", "NV12", "YU12")
	f.fault = faultAt("gfmt", 1, 4)
	d := openFake(t, f, media.CodecH264, testOpts)
	fr, err := d.Decode(keySample(64, 32, 9), 0, true)
	if err != nil || len(fr) != 1 {
		t.Fatalf("%v, %d frames", err, len(fr))
	}
	checkFrame(t, fr[0], 64, 32, 9, 0, 0)
	d.Close()
	checkClean(t, f)

	// Only unconvertible formats: a clean ErrUnsupported.
	f = newFakeDecoder(true, "H264", "NV12")
	f.capFmts = []v4l2Fmtdesc{fmtd("Q08C", false)}
	f.fault = faultAt("gfmt", 1, 4)
	d = openFake(t, f, media.CodecH264, testOpts)
	if _, err := d.Decode(keySample(64, 32, 9), 0, true); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
	d.Close()
	checkClean(t, f)
}

func TestDecoderLimits(t *testing.T) {
	f := newFakeDecoder(true, "H264", "NV12")
	o := testOpts
	o.MaxWidth, o.MaxHeight = 320, 240
	d := openFake(t, f, media.CodecH264, o)
	if _, err := d.Decode(keySample(640, 480, 1), 0, true); !errors.Is(err, ErrDevice) {
		t.Fatalf("oversized stream: %v", err)
	}
	if _, err := d.Decode(keySample(64, 48, 1), 0, true); err == nil {
		t.Fatal("error is not sticky")
	}
	d.Close()
	checkClean(t, f)
}

func TestDecoderTimeout(t *testing.T) {
	// A device that stops answering mid-stream.
	f := newFakeDecoder(true, "H264", "NV12")
	d := openFake(t, f, media.CodecH264, testOpts)
	if _, err := d.Decode(keySample(64, 48, 1), 0, true); err != nil {
		t.Fatal(err)
	}
	f.stuck = true
	start := time.Now()
	if _, err := d.Decode(interSample(2), 1, false); !errors.Is(err, ErrTimeout) {
		t.Fatalf("stuck device: %v", err)
	}
	d.Flush()
	d.Close()
	if time.Since(start) > time.Second {
		t.Fatalf("stuck device took %v", time.Since(start))
	}
	// A device that never consumes input: the OUTPUT queue fills up and
	// Decode times out instead of blocking.
	f = newFakeDecoder(true, "H264", "NV12")
	f.fault = func(site string, n int) int {
		if site == "process" {
			return 1
		}
		return 0
	}
	d = openFake(t, f, media.CodecH264, testOpts)
	var err error
	for i := 0; i < 10 && err == nil; i++ {
		_, err = d.Decode(keySample(64, 48, 1), time.Duration(i), true)
	}
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("stalled device: %v", err)
	}
	d.Close()
	checkClean(t, f)
}

func TestTimestampMap(t *testing.T) {
	var m tsMap
	tv := make([]v4l2Timeval, 300)
	for i := range tv {
		tv[i] = m.add(time.Duration(i) * time.Millisecond)
	}
	if got := m.lookup(tv[299]); got != 299*time.Millisecond {
		t.Fatalf("lookup newest: %v", got)
	}
	if got := m.lookup(tv[0]); got != 299*time.Millisecond {
		t.Fatalf("evicted entry should map to the last PTS, got %v", got)
	}
	if got := m.lookup(tv[100]); got != 100*time.Millisecond {
		t.Fatalf("lookup 100: %v", got)
	}
	for _, bad := range []v4l2Timeval{{Sec: -1}, {Usec: -1}, {Usec: 1000000}, {Sec: 1 << 30}, {}} {
		if got := m.lookup(bad); got != 100*time.Millisecond {
			t.Fatalf("bogus %v -> %v", bad, got)
		}
	}
}

type trackingAlloc struct {
	arena  []byte
	off    int
	allocs atomic.Int32
	frees  atomic.Int32
}

func (a *trackingAlloc) Alloc(n int) ([]byte, func(), bool) {
	n = (n + 63) &^ 63
	if a.off+n > len(a.arena) {
		return nil, nil, false
	}
	b := a.arena[a.off : a.off+n : a.off+n]
	a.off += n
	a.allocs.Add(1)
	return b, func() { a.frees.Add(1) }, true
}

func (a *trackingAlloc) owns(b []byte) bool {
	if len(b) == 0 || len(a.arena) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	lo := uintptr(unsafe.Pointer(&a.arena[0]))
	return p >= lo && p < lo+uintptr(len(a.arena))
}

// TestDecodeUsesFrameAllocator verifies decoded frames come from
// hw.NewFrame (so they land in the media helper's shared frame arena
// and respect the memory budget), and that discarded frames are released.
func TestDecodeUsesFrameAllocator(t *testing.T) {
	alloc := &trackingAlloc{arena: make([]byte, 4<<20)}
	hw.SetFrameAllocator(alloc)
	t.Cleanup(func() { hw.SetFrameAllocator(nil) })

	for _, raw := range []string{"NV12", "NV21", "YU12", "YV12"} {
		f := newFakeDecoder(false, "H264", raw)
		d := openFake(t, f, media.CodecH264, testOpts)
		fr, err := d.Decode(keySample(64, 48, 7), time.Millisecond, true)
		if err != nil || len(fr) != 1 {
			t.Fatalf("%s: Decode: %v (%d frames)", raw, err, len(fr))
		}
		checkFrame(t, fr[0], 64, 48, 7, 0, 0)
		if !alloc.owns(fr[0].Y) {
			t.Errorf("%s: decoded frame Y does not come from hw.FrameAllocator", raw)
		}
		fr[0].Release()
		d.Close()
		checkClean(t, f)
	}
	if alloc.allocs.Load() != 4 || alloc.frees.Load() != 4 {
		t.Fatalf("allocs=%d frees=%d, want 4/4", alloc.allocs.Load(), alloc.frees.Load())
	}

	// Verify queued frames dropped by Reset or Close are released.
	f := newFakeDecoder(false, "H264", "NV12")
	d := openFake(t, f, media.CodecH264, testOpts)
	fr, err := d.Decode(keySample(64, 48, 3), 0, true)
	if err != nil || len(fr) != 1 {
		t.Fatalf("Decode: %v (%d frames)", err, len(fr))
	}
	// Put the frame back into d.frames to simulate pending frames dropped on Reset/Close.
	d.mu.Lock()
	d.frames = append(d.frames, fr[0])
	d.mu.Unlock()
	d.Reset()
	if alloc.frees.Load() != 5 {
		t.Errorf("Reset did not release pending frame: frees=%d want 5", alloc.frees.Load())
	}
	d.Close()
	checkClean(t, f)
}

// TestDecodeColorInfo checks that CAPTURE format colour metadata
// (colorspace, ycbcr_enc, quantization, xfer_func) populates Frame.Color
// for both single-planar and multi-planar queues.
func TestDecodeColorInfo(t *testing.T) {
	cases := []struct {
		name                   string
		cs, ycbcr, quant, xfer uint32
		want                   media.ColorInfo
	}{
		{
			name: "default_unspecified",
			want: media.ColorInfo{},
		},
		{
			name: "rec709_defaults",
			cs:   3, // V4L2_COLORSPACE_REC709
			want: media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 1, Transfer: 1, FullRange: false},
		},
		{
			name: "smpte170m_defaults",
			cs:   1, // V4L2_COLORSPACE_SMPTE170M
			want: media.ColorInfo{Matrix: media.MatrixBT601, Primaries: 6, Transfer: 1, FullRange: false},
		},
		{
			name: "470bg_defaults",
			cs:   6, // V4L2_COLORSPACE_470_SYSTEM_BG
			want: media.ColorInfo{Matrix: media.MatrixBT601, Primaries: 5, Transfer: 1, FullRange: false},
		},
		{
			name: "jpeg_full_range",
			cs:   7, // V4L2_COLORSPACE_JPEG
			want: media.ColorInfo{Matrix: media.MatrixBT601, Primaries: 1, Transfer: 13, FullRange: true},
		},
		{
			name: "bt2020_pq",
			cs:   10, // V4L2_COLORSPACE_BT2020
			xfer: 7,  // V4L2_XFER_FUNC_SMPTE2084
			want: media.ColorInfo{Matrix: media.MatrixBT2020NCL, Primaries: 9, Transfer: 16, FullRange: false},
		},
		{
			name:  "bt2020_cl_full",
			cs:    10, // V4L2_COLORSPACE_BT2020
			ycbcr: 7,  // V4L2_YCBCR_ENC_BT2020_CONST_LUM
			quant: 1,  // V4L2_QUANTIZATION_FULL_RANGE
			want:  media.ColorInfo{Matrix: media.MatrixBT2020CL, Primaries: 9, Transfer: 1, FullRange: true},
		},
		{
			name:  "rec709_full_range_override",
			cs:    3, // V4L2_COLORSPACE_REC709
			quant: 1, // V4L2_QUANTIZATION_FULL_RANGE
			want:  media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 1, Transfer: 1, FullRange: true},
		},
		{
			name:  "unknown_values_safe",
			cs:    99,
			ycbcr: 99,
			quant: 99,
			xfer:  99,
			want:  media.ColorInfo{},
		},
	}
	for _, mplane := range []bool{false, true} {
		for _, tc := range cases {
			f := newFakeDecoder(mplane, "H264", "NV12")
			f.colorspace, f.ycbcrEnc, f.quantization, f.xferFunc = tc.cs, tc.ycbcr, tc.quant, tc.xfer
			d := openFake(t, f, media.CodecH264, testOpts)
			fr, err := d.Decode(keySample(64, 48, 1), 0, true)
			if err != nil || len(fr) != 1 {
				t.Fatalf("mplane=%v %s: Decode: %v (%d frames)", mplane, tc.name, err, len(fr))
			}
			if fr[0].Color != tc.want {
				t.Errorf("mplane=%v %s: Color = %+v, want %+v", mplane, tc.name, fr[0].Color, tc.want)
			}
			fr[0].Release()
			d.Close()
			checkClean(t, f)
		}
	}
}
