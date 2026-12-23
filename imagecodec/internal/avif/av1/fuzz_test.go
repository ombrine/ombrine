package av1

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// fuzzLimits keeps fuzz iterations fast while still allowing every vector.
var fuzzLimits = common.Limits{MaxPixels: 1 << 20, MaxWidth: 4096, MaxHeight: 4096}

func addVectorSeeds(f *testing.F, maxSize int) {
	files, _ := filepath.Glob(filepath.Join(vectorDir, "obu", "*.obu"))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err == nil && len(data) <= maxSize {
			f.Add(data)
		}
	}
}

// checkDecodeResult checks the invariants every Decode result must hold.
func checkDecodeResult(t *testing.T, fr *Frame, err error) {
	t.Helper()
	if err != nil {
		if fr != nil {
			t.Fatalf("frame returned with error %v", err)
		}
		if !errors.Is(err, common.ErrFormat) && !errors.Is(err, common.ErrUnsupported) &&
			!errors.Is(err, common.ErrLimit) && !errors.Is(err, common.ErrTruncated) {
			t.Fatalf("unclassified error %v", err)
		}
		return
	}
	if fr == nil || fr.Width <= 0 || fr.Height <= 0 {
		t.Fatalf("bad frame %+v", fr)
	}
	np := 3
	if fr.Mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		if fr.Stride[p] < w || len(fr.Planes[p]) < (h-1)*fr.Stride[p]+w {
			t.Fatalf("plane %d too small: %dx%d stride %d len %d", p, w, h, fr.Stride[p], len(fr.Planes[p]))
		}
		maxV := uint16(1<<uint(fr.BitDepth) - 1)
		for y := 0; y < h; y++ {
			for _, v := range fr.Planes[p][y*fr.Stride[p] : y*fr.Stride[p]+w] {
				if v > maxV {
					t.Fatalf("plane %d sample %d exceeds bit depth %d", p, v, fr.BitDepth)
				}
			}
		}
	}
}

func FuzzAV1(f *testing.F) {
	addVectorSeeds(f, 16<<10)
	f.Fuzz(func(t *testing.T, data []byte) {
		fr, err := Decode(data, Options{Limits: fuzzLimits})
		checkDecodeResult(t, fr, err)
		if _, err := ParseSequenceHeader(data); err != nil && !errors.Is(err, common.ErrFormat) &&
			!errors.Is(err, common.ErrUnsupported) && !errors.Is(err, common.ErrTruncated) {
			t.Fatalf("ParseSequenceHeader: unclassified error %v", err)
		}
	})
}

// TestCorruptVectors flips bytes in, and truncates, every vector: the
// decoder must never panic and must classify every error.
func TestCorruptVectors(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(vectorDir, "obu", "*.obu"))
	if len(files) == 0 {
		t.Skip("no vectors")
	}
	if testing.Short() {
		files = files[:min(len(files), 20)]
	}
	rng := uint32(1)
	next := func() uint32 {
		rng ^= rng << 13
		rng ^= rng >> 17
		rng ^= rng << 5
		return rng
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 8; i++ {
			c := append([]byte(nil), data...)
			for k := 0; k < 1+i; k++ {
				c[next()%uint32(len(c))] ^= byte(1 << (next() % 8))
			}
			fr, err := Decode(c, Options{Limits: fuzzLimits})
			checkDecodeResult(t, fr, err)
		}
		for _, n := range []int{1, 2, 3, len(data) / 3, len(data) / 2, len(data) - 1} {
			if n <= 0 || n >= len(data) {
				continue
			}
			fr, err := Decode(data[:n], Options{Limits: fuzzLimits})
			checkDecodeResult(t, fr, err)
			if err == nil {
				t.Errorf("%s truncated to %d bytes decoded without error", filepath.Base(path), n)
			}
		}
	}
}

// hostileSeqHeader returns a reduced still picture sequence header OBU for
// a w x h 8-bit 4:2:0 frame followed by a frame OBU with the given payload.
func hostileStream(w, h int, frame []byte) []byte {
	var bw bitWriter
	bw.put(0, 3)  // seq_profile
	bw.put(1, 1)  // still_picture
	bw.put(1, 1)  // reduced_still_picture_header
	bw.put(31, 5) // seq_level_idx[0]
	bw.put(15, 4) // frame_width_bits_minus_1
	bw.put(15, 4) // frame_height_bits_minus_1
	bw.put(uint32(w-1), 16)
	bw.put(uint32(h-1), 16)
	bw.put(0, 1) // use_128x128_superblock
	bw.put(1, 1) // enable_filter_intra
	bw.put(1, 1) // enable_intra_edge_filter
	bw.put(0, 1) // enable_superres
	bw.put(0, 1) // enable_cdef
	bw.put(0, 1) // enable_restoration
	bw.put(0, 1) // high_bitdepth
	bw.put(0, 1) // mono_chrome
	bw.put(0, 1) // color_description_present_flag
	bw.put(0, 1) // color_range
	bw.put(0, 2) // chroma_sample_position
	bw.put(0, 1) // separate_uv_delta_q
	bw.put(0, 1) // film_grain_params_present
	bw.trailing()
	seq := bw.bytes()
	out := []byte{OBU_SEQUENCE_HEADER<<3 | 2, byte(len(seq))}
	out = append(out, seq...)
	out = append(out, OBU_FRAME<<3|2)
	out = appendLeb128(out, len(frame))
	return append(out, frame...)
}

type bitWriter struct {
	buf  []byte
	nbit int
}

func (w *bitWriter) put(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.nbit%8 == 0 {
			w.buf = append(w.buf, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.buf[len(w.buf)-1] |= 0x80 >> uint(w.nbit%8)
		}
		w.nbit++
	}
}

func (w *bitWriter) trailing() {
	w.put(1, 1)
	for w.nbit%8 != 0 {
		w.put(0, 1)
	}
}

func (w *bitWriter) bytes() []byte { return w.buf }

func appendLeb128(b []byte, v int) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
		} else {
			return append(b, c)
		}
	}
}

// TestHostileSizes checks that huge declared frames are rejected by the
// limits before any allocation, and that a large frame with almost no data
// (every symbol decodes from zero padding) is rejected quickly as truncated
// or decoded within a bounded time.
func TestHostileSizes(t *testing.T) {
	frame := make([]byte, 64)
	for _, sz := range [][2]int{{65536, 65536}, {65536, 1}, {1, 65536}, {20000, 20000}} {
		data := hostileStream(sz[0], sz[1], frame)
		start := time.Now()
		_, err := Decode(data, Options{})
		if !errors.Is(err, common.ErrLimit) && !errors.Is(err, common.ErrFormat) && !errors.Is(err, common.ErrTruncated) {
			t.Errorf("%dx%d: got %v", sz[0], sz[1], err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%dx%d: took %v", sz[0], sz[1], d)
		}
		info, err := ParseSequenceHeader(data)
		if err != nil || info.MaxFrameWidth != sz[0] || info.MaxFrameHeight != sz[1] {
			t.Errorf("ParseSequenceHeader %dx%d: %+v %v", sz[0], sz[1], info, err)
		}
	}
	// 4096x4096 within the limits: decodes garbage-free zero-padded
	// symbols across the whole frame; it must finish in bounded time.
	// Frame header bits: disable_cdf_update=0, allow_screen_content_tools=0,
	// render_and_frame_size_different=0, uniform_tile_spacing_flag=1, then
	// zeros (one tile, base_q_idx 0: a lossless frame).
	frame[0] = 0x10
	data := hostileStream(4096, 4096, frame)
	start := time.Now()
	fr, err := Decode(data, Options{})
	checkDecodeResult(t, fr, err)
	t.Logf("4096x4096 zero-data frame: %v in %v", err, time.Since(start))
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("4096x4096 zero-data frame took %v", d)
	}
}
