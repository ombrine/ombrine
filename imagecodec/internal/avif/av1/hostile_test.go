package av1

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// stillSeqOBU returns a reduced still picture sequence header OBU for a
// w x h 8-bit frame, 4:2:0 or monochrome.
func stillSeqOBU(w, h int, mono bool) []byte {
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
	if mono {
		bw.put(1, 1) // mono_chrome
		bw.put(0, 1) // color_description_present_flag
		bw.put(0, 1) // color_range
	} else {
		bw.put(0, 1) // mono_chrome
		bw.put(0, 1) // color_description_present_flag
		bw.put(0, 1) // color_range
		bw.put(0, 2) // chroma_sample_position
		bw.put(0, 1) // separate_uv_delta_q
	}
	bw.put(0, 1) // film_grain_params_present
	bw.trailing()
	return obuBytes(OBU_SEQUENCE_HEADER, bw.bytes())
}

func obuBytes(typ int, payload []byte) []byte {
	out := []byte{byte(typ<<3 | 2)}
	out = appendLeb128(out, len(payload))
	return append(out, payload...)
}

// zeroFrameHeader is an intra frame header for stillSeqOBU streams:
// uniform tiles (one tile), base_q_idx 0 (lossless), nothing else.
var zeroFrameHeader = []byte{0x10, 0, 0, 0, 0, 0, 0, 0}

// TestRepeatedFrameHeaders: temporal delimiter + frame header pairs
// without tile data used to allocate a whole frame each (about 18 MiB of
// work per 10 input bytes at this size). Only one frame may be started per
// Decode: the stream fails at once.
func TestRepeatedFrameHeaders(t *testing.T) {
	data := stillSeqOBU(2048, 2048, false)
	fh := obuBytes(OBU_FRAME_HEADER, zeroFrameHeader)
	for i := 0; i < 50; i++ {
		data = append(data, OBU_TEMPORAL_DELIMITER<<3|2, 0)
		data = append(data, fh...)
	}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	start := time.Now()
	fr, err := Decode(data, Options{})
	d := time.Since(start)
	runtime.ReadMemStats(&m1)
	if fr != nil || !errors.Is(err, common.ErrFormat) {
		t.Errorf("got frame %v, err %v; want a format error", fr != nil, err)
	}
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > 64<<20 {
		t.Errorf("%d input bytes allocated %d MiB (one frame is ~18 MiB)", len(data), alloc>>20)
	}
	if d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

// TestSequenceHeaderInsideFrame: a sequence header between a frame header
// and its tile group must not change the format the frame state was
// allocated for (it used to cause index panics); an identical repeat is
// allowed.
func TestSequenceHeaderInsideFrame(t *testing.T) {
	tiles := obuBytes(OBU_TILE_GROUP, make([]byte, 256))
	fh := obuBytes(OBU_FRAME_HEADER, zeroFrameHeader)
	for _, c := range []struct{ a, b bool }{{true, false}, {false, true}} {
		s1, s2 := stillSeqOBU(256, 256, c.a), stillSeqOBU(256, 256, c.b)
		data := append(append(append(append([]byte(nil), s1...), fh...), s2...), tiles...)
		fr, err := Decode(data, Options{})
		if fr != nil || !errors.Is(err, common.ErrFormat) || !strings.Contains(err.Error(), "sequence header") {
			t.Errorf("mono %v -> %v: frame %v, err %v; want a sequence header error", c.a, c.b, fr != nil, err)
		}
	}
	s := stillSeqOBU(256, 256, false)
	plain := append(append(append([]byte(nil), s...), fh...), tiles...)
	repeat := append(append(append(append([]byte(nil), s...), fh...), s...), tiles...)
	fr1, err1 := Decode(plain, Options{})
	fr2, err2 := Decode(repeat, Options{})
	if (fr1 == nil) != (fr2 == nil) || (err1 == nil) != (err2 == nil) {
		t.Errorf("identical sequence header repeat: (%v, %v), without it (%v, %v)", fr2 != nil, err2, fr1 != nil, err1)
	}
}

// TestWideFrameIntraPredicted: frames wider than 16128 samples are within
// the limits; intra prediction used to be skipped silently for them (luma
// left at zero instead of the DC prediction of a lossless zero-residual
// frame, 128).
func TestWideFrameIntraPredicted(t *testing.T) {
	for _, w := range []int{16120, 16384} {
		// four tiles at these widths (63 or 64 superblocks each), one
		// size byte each (tile_size_bytes_minus_1 is 0)
		tg := []byte{0} // tile_start_and_end_present_flag = 0
		for i := 0; i < 3; i++ {
			tg = append(tg, 0xff)
			tg = append(tg, make([]byte, 256)...)
		}
		tg = append(tg, make([]byte, 256)...)
		data := append(append(stillSeqOBU(w, 64, false), obuBytes(OBU_FRAME_HEADER, zeroFrameHeader)...), obuBytes(OBU_TILE_GROUP, tg)...)
		fr, err := Decode(data, Options{Limits: common.Limits{MaxWidth: 32768, MaxHeight: 32768, MaxPixels: 24_000_000}})
		if err != nil {
			t.Fatalf("width %d: %v", w, err)
		}
		zero := 0
		for x := 0; x < fr.Width; x++ {
			if fr.Planes[0][x] == 0 {
				zero++
			}
		}
		if zero > fr.Width/2 {
			t.Errorf("width %d: %d of %d samples of the first row are 0 (not predicted)", w, zero, fr.Width)
		}
	}
}
