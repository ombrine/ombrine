package hevc

import (
	"testing"
)

type hevcBitWriter struct {
	buf []byte
	cur byte
	n   uint
}

func (w *hevcBitWriter) bit(b int) {
	w.cur = (w.cur << 1) | byte(b&1)
	w.n++
	if w.n == 8 {
		w.buf = append(w.buf, w.cur)
		w.cur, w.n = 0, 0
	}
}

func (w *hevcBitWriter) u(bits int, v uint32) {
	for i := bits - 1; i >= 0; i-- {
		w.bit(int((v >> uint(i)) & 1))
	}
}

func (w *hevcBitWriter) ue(v uint32) {
	x := v + 1
	k := 0
	for t := x; t > 1; t >>= 1 {
		k++
	}
	for i := 0; i < k; i++ {
		w.bit(0)
	}
	w.u(k+1, x)
}

func (w *hevcBitWriter) bytes() []byte {
	if w.n > 0 {
		w.buf = append(w.buf, w.cur<<(8-w.n))
		w.cur, w.n = 0, 0
	}
	// RBSP escape 00 00 00/01/02/03
	var out []byte
	z := 0
	for _, b := range w.buf {
		if z == 2 && b <= 3 {
			out = append(out, 3)
			z = 0
		}
		out = append(out, b)
		if b == 0 {
			z++
		} else {
			z = 0
		}
	}
	return out
}

func buildHEVCSPS(w, h, cropRight, cropBottom uint32, hdr0, hdr1 byte) []byte {
	var bw hevcBitWriter
	bw.u(4, 0) // vps_id
	bw.u(3, 0) // max_sub_layers_minus1 = 0
	bw.bit(1)  // temporal_id_nesting_flag
	// profile_tier_level (maxSub=0): 88 bits
	bw.u(2, 0)  // profile_space
	bw.bit(0)   // tier
	bw.u(5, 1)  // Main profile
	bw.u(32, 0) // compat
	bw.u(4, 0)
	bw.u(32, 0)
	bw.u(12, 0)
	bw.u(8, 120) // level 4.0
	bw.ue(0)     // sps_id
	bw.ue(1)     // chroma_format_idc = 1 (4:2:0)
	bw.ue(w)     // pic_width_in_luma_samples
	bw.ue(h)     // pic_height_in_luma_samples
	if cropRight > 0 || cropBottom > 0 {
		bw.bit(1) // conformance_window_flag
		bw.ue(0)
		bw.ue(cropRight)
		bw.ue(0)
		bw.ue(cropBottom)
	} else {
		bw.bit(0)
	}
	bw.ue(0)  // bit_depth_luma_minus8
	bw.ue(0)  // bit_depth_chroma_minus8
	bw.ue(4)  // log2_max_pic_order_cnt_lsb_minus4
	bw.bit(0) // sub_layer_ordering_info_present_flag
	bw.ue(1)  // max_dec_pic_buffering_minus1
	bw.ue(0)  // max_num_reorder_pics
	bw.ue(0)  // max_latency_increase_plus1
	bw.bit(1) // trailing stop bit
	return append([]byte{hdr0, hdr1}, bw.bytes()...)
}

// TestSecHEVCCodedDimensionCropBypass verifies an HEVC SPS with coded size
// 16888x16888 (285 MP) cropped down to 8x8 cannot bypass maxW/maxH/maxPixels.
func TestSecHEVCCodedDimensionCropBypass(t *testing.T) {
	// 4:2:0 chroma unit = 2 -> crop (16888-8)/2 = 8440
	nal := buildHEVCSPS(16888, 16888, 8440, 8440, byte(NALSPS<<1), 1)
	if _, err := ParseSPS(nal, 1920, 1080, 1920*1080); err == nil {
		t.Fatalf("ParseSPS accepted 16888x16888 coded SPS cropped to 8x8 under 1920x1080 limit")
	}
}

// TestSecHEVCNALTypeLayerIDShortSliceNoPanic verifies NALType and LayerID do
// not panic on empty or 1-byte slices.
func TestSecHEVCNALTypeLayerIDShortSliceNoPanic(t *testing.T) {
	if got := NALType(nil); got >= 0 {
		t.Fatalf("NALType(nil) = %d, want < 0", got)
	}
	if got := LayerID(nil); got >= 0 {
		t.Fatalf("LayerID(nil) = %d, want < 0", got)
	}
	if got := LayerID([]byte{0x42}); got >= 0 {
		t.Fatalf("LayerID(1 byte) = %d, want < 0", got)
	}
}

// TestSecHEVCForbiddenZeroBitAndTemporalIDRejected verifies ParseSPS rejects
// NAL headers with forbidden_zero_bit=1 or nuh_temporal_id_plus1=0.
func TestSecHEVCForbiddenZeroBitAndTemporalIDRejected(t *testing.T) {
	nalFZB := buildHEVCSPS(64, 64, 0, 0, byte(0x80|(NALSPS<<1)), 1)
	if _, err := ParseSPS(nalFZB, 1920, 1080, 1920*1080); err == nil {
		t.Fatalf("ParseSPS accepted SPS with forbidden_zero_bit=1")
	}
	nalTID0 := buildHEVCSPS(64, 64, 0, 0, byte(NALSPS<<1), 0)
	if _, err := ParseSPS(nalTID0, 1920, 1080, 1920*1080); err == nil {
		t.Fatalf("ParseSPS accepted SPS with nuh_temporal_id_plus1=0")
	}
}
