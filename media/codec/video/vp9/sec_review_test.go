package vp9

import (
	"testing"

	"browser/media/codec/video"
)

// TestSecVP9SuperframeNegativeSize32BitNoPanic verifies Frames rejects a 4-byte
// superframe frame size >= 0x80000000 without overflowing signed 32-bit int
// and panicking on slice bounds (on GOARCH=386).
func TestSecVP9SuperframeNegativeSize32BitNoPanic(t *testing.T) {
	// marker = 0xc0 | (mag-1)<<3 | (frames-1) -> mag=4 (3<<3=0x18), frames=1 (0) => 0xd8
	// index = [0xd8, 0x01, 0x00, 0x00, 0x80, 0xd8] (size = 0x80000001)
	data := []byte{0x00, 0xd8, 0x01, 0x00, 0x00, 0x80, 0xd8}
	if _, err := Frames(nil, data); err == nil {
		t.Fatalf("Frames accepted superframe with size 0x80000001")
	}
}

// TestSecVP9SuperframeOverlapsIndexRejected verifies a superframe whose frame
// sizes consume bytes belonging to the superframe index trailer is rejected.
func TestSecVP9SuperframeOverlapsIndexRejected(t *testing.T) {
	// marker = 0xc0 (mag=1, frames=1). Trailer is 3 bytes: [0xc0, sz, 0xc0].
	// Payload is 2 bytes, total len=5. Setting sz=4 overlaps trailer!
	data := []byte{0xaa, 0xbb, 0xc0, 0x04, 0xc0}
	if _, err := Frames(nil, data); err == nil {
		t.Fatalf("Frames accepted superframe frame size overlapping trailer index")
	}
}

type secVP9BitWriter struct {
	buf []byte
	cur byte
	n   uint
}

func (w *secVP9BitWriter) u(bits int, v uint32) {
	for i := bits - 1; i >= 0; i-- {
		w.cur = (w.cur << 1) | byte((v>>uint(i))&1)
		w.n++
		if w.n == 8 {
			w.buf = append(w.buf, w.cur)
			w.cur, w.n = 0, 0
		}
	}
}

func (w *secVP9BitWriter) align() {
	if w.n > 0 {
		w.buf = append(w.buf, w.cur<<(8-w.n))
		w.cur, w.n = 0, 0
	}
}

func buildVP9KeyFrameProfile0() []byte {
	var w secVP9BitWriter
	w.u(2, 2) // frame_marker = 2
	w.u(1, 0) // profile_low = 0
	w.u(1, 0) // profile_high = 0
	w.u(1, 0) // show_existing = 0
	w.u(1, 0) // frame_type = keyFrame (0)
	w.u(1, 1) // show_frame = 1
	w.u(1, 1) // error_resilient = 1
	// sync code
	w.u(8, 0x49)
	w.u(8, 0x83)
	w.u(8, 0x42)
	// color config (profile 0): cs=0 (3 bits), range=0 (1 bit)
	w.u(3, 0)
	w.u(1, 0)
	// frame size: 16x16
	w.u(16, 15)
	w.u(16, 15)
	w.u(1, 0) // render_and_frame_size_different = 0
	w.u(2, 0) // frame_context_idx = 0
	// loop filter: level(6)=0, sharpness(3)=0, delta_enabled(1)=0
	w.u(6, 0)
	w.u(3, 0)
	w.u(1, 0)
	// quant: baseQ(8)=10, yDC(1)=0, uvDC(1)=0, uvAC(1)=0
	w.u(8, 10)
	w.u(1, 0)
	w.u(1, 0)
	w.u(1, 0)
	// segmentation: enabled(1)=0
	w.u(1, 0)
	// tile info: minLog2TileCols=0, maxLog2TileCols=0 -> no bits for cols
	// log2_tile_rows: 1 bit (0)
	w.u(1, 0)
	// header_size_in_bytes (16 bits) = 1
	w.u(16, 1)
	w.align()
	// compressed header (1 byte, marker bit 0) + 1 tile (1 byte, marker bit 0)
	w.buf = append(w.buf, 0x00, 0x00)
	return w.buf
}

func buildVP9InterFrameProfile1() []byte {
	var w secVP9BitWriter
	w.u(2, 2) // frame_marker = 2
	w.u(1, 1) // profile_low = 1 -> profile 1 (mismatch!)
	w.u(1, 0) // profile_high = 0
	w.u(1, 0) // show_existing = 0
	w.u(1, 1) // frame_type = interFrame (1)
	w.u(1, 1) // show_frame = 1
	w.u(1, 1) // error_resilient = 1
	w.u(8, 0) // refresh_frame_flags = 0
	// ref_frame_idx (3*3=9 bits) + sign_bias (3 bits)
	for i := 0; i < 3; i++ {
		w.u(3, 0)
		w.u(1, 0)
	}
	w.u(1, 1) // frame_size_with_refs: found at ref 0
	w.u(1, 0) // render_and_frame_size_different = 0
	w.u(1, 0) // allow_high_precision_mv = 0
	w.u(1, 1) // is_filter_switchable = 1
	w.u(2, 0) // frame_context_idx = 0
	// loop filter: 6+3+1
	w.u(6, 0)
	w.u(3, 0)
	w.u(1, 0)
	// quant: 8+1+1+1
	w.u(8, 10)
	w.u(1, 0)
	w.u(1, 0)
	w.u(1, 0)
	// seg: 0
	w.u(1, 0)
	// tile rows: 0
	w.u(1, 0)
	// header_size_in_bytes = 1
	w.u(16, 1)
	w.align()
	w.buf = append(w.buf, 0x00, 0x00)
	return w.buf
}

// TestSecVP9InterFrameProfileMismatchRejected verifies an inter frame cannot
// switch VP9 profile (e.g. profile 0 keyframe -> profile 1 inter frame).
func TestSecVP9InterFrameProfileMismatchRejected(t *testing.T) {
	hp := NewHeaderParser(video.Options{})
	var fh FrameHeader
	if err := hp.Parse(buildVP9KeyFrameProfile0(), &fh); err != nil {
		t.Fatalf("parse keyframe: %v", err)
	}
	if err := hp.Parse(buildVP9InterFrameProfile1(), &fh); err == nil {
		t.Fatalf("HeaderParser accepted profile 1 inter frame referencing profile 0 keyframe")
	}
}
