package hw

import (
	"math"
	"testing"
)

// TestSecHWFrameFromNV12OverflowNoPanic verifies FrameFromNV12, FrameFromI420,
// and FrameFromP010 reject overflowing stride*height arithmetic instead of
// bypassing length validation and panicking on slice bounds.
func TestSecHWFrameFromNV12OverflowNoPanic(t *testing.T) {
	// On 64-bit: h=2, yStride=math.MaxInt -> (h-1)*yStride + w overflows int!
	small := make([]byte, 16)
	if _, err := FrameFromNV12(small, math.MaxInt, small, 4, 2, 2, 0); err == nil {
		t.Fatalf("FrameFromNV12 accepted overflowing yStride=MaxInt with 16-byte buffer")
	}
	if _, err := FrameFromI420(small, math.MaxInt, small, small, 2, 2, 2, 0); err == nil {
		t.Fatalf("FrameFromI420 accepted overflowing yStride=MaxInt with 16-byte buffer")
	}
	if _, err := FrameFromP010(small, math.MaxInt, small, 8, 2, 2, 0); err == nil {
		t.Fatalf("FrameFromP010 accepted overflowing yStride=MaxInt with 16-byte buffer")
	}
}

// TestSecHWHEVCChromaBitDepth12Rejected verifies the HEVC pre-parser rejects
// streams with BitDepthLuma=8 and BitDepthChroma=12 (unsupported by 8/10-bit
// hardware backends).
func TestSecHWHEVCChromaBitDepth12Rejected(t *testing.T) {
	// Build a minimal Annex B VPS + SPS (8-bit luma, 12-bit chroma) + PPS + IDR slice.
	var vps []byte
	vps = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0x95, 0x98, 0x09}
	// Craft SPS with bit_depth_luma_minus8=0 (8-bit), bit_depth_chroma_minus8=4 (12-bit).
	sps := buildSecHEVCSPS(64, 64, 0, 4)
	// Craft PPS (id=0, sps=0): nal header (34<<1=0x44, 0x01), ue(0)=1, ue(0)=1, stop=1 -> 0xe0
	pps := []byte{0x44, 0x01, 0xe0}
	// Craft IDR_W_RADL slice (type=19 -> 19<<1=0x26, 0x01): first_slice=1, no_output=0, pps_id=ue(0)=1 -> 0b1010_0000 = 0xa0
	idr := []byte{0x26, 0x01, 0xa0}

	var au []byte
	for _, n := range [][]byte{vps, sps, pps, idr} {
		au = append(au, 0, 0, 0, 1)
		au = append(au, n...)
	}
	st := newHEVCState(1920, 1080, 1920*1080)
	if _, err := st.parse(au); err == nil {
		t.Fatalf("HEVC pre-parser accepted 8-bit luma / 12-bit chroma stream")
	}
}

func buildSecHEVCSPS(w, h, blMinus8, bcMinus8 uint32) []byte {
	var buf []byte
	var cur byte
	var n uint
	bit := func(b int) {
		cur = (cur << 1) | byte(b&1)
		n++
		if n == 8 {
			buf = append(buf, cur)
			cur, n = 0, 0
		}
	}
	u := func(bits int, v uint32) {
		for i := bits - 1; i >= 0; i-- {
			bit(int((v >> uint(i)) & 1))
		}
	}
	ue := func(v uint32) {
		x := v + 1
		k := 0
		for t := x; t > 1; t >>= 1 {
			k++
		}
		for i := 0; i < k; i++ {
			bit(0)
		}
		u(k+1, x)
	}
	u(4, 0) // vps_id
	u(3, 0) // max_sub_layers_minus1
	bit(1)  // temporal_id_nesting_flag
	// profile_tier_level (88 bits)
	u(2, 0)
	bit(0)
	u(5, 1)
	u(32, 0)
	u(4, 0)
	u(32, 0)
	u(12, 0)
	u(8, 120)
	ue(0)        // sps_id
	ue(1)        // chroma_format_idc = 1 (4:2:0)
	ue(w)        // width
	ue(h)        // height
	bit(0)       // conformance_window_flag
	ue(blMinus8) // bit_depth_luma_minus8
	ue(bcMinus8) // bit_depth_chroma_minus8
	ue(4)        // log2_max_pic_order_cnt_lsb_minus4
	bit(0)       // sub_layer_ordering_info_present_flag
	ue(1)        // max_dec_pic_buffering_minus1
	ue(0)        // max_num_reorder_pics
	ue(0)        // max_latency_increase_plus1
	bit(1)       // stop bit
	if n > 0 {
		buf = append(buf, cur<<(8-n))
	}
	// RBSP escape
	out := []byte{0x42, 0x01} // SPS NAL header (33<<1=0x42, tid=1)
	z := 0
	for _, b := range buf {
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
