package pc

import (
	"bytes"
	"testing"

	"browser/media"
	"browser/rtc/rtp"
)

// h264NAL is an Annex B access unit of one IDR or non-IDR slice of n
// bytes (large enough to fragment).
func h264NAL(key bool, n int) []byte {
	b := []byte{0, 0, 0, 1, 0x41}
	if key {
		b = []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f, 0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80, 0, 0, 0, 1, 0x65}
	}
	return append(b, bytes.Repeat([]byte{0x5a}, n)...)
}

// TestDependencyDescriptorH264: an H.264 stream with the extension
// negotiated carries libwebrtc's L1T1 descriptor: the structure (with
// the resolution) on the first packet of each key frame, start/end of
// frame on the first/last packet, consecutive frame numbers, template 0
// on key frames and 1 on delta frames.
func TestDependencyDescriptorH264(t *testing.T) {
	pl, err := rtp.NewPayloader("h264", map[string]string{"packetization-mode": "1"})
	if err != nil {
		t.Fatal(err)
	}
	ss := &sendStream{codec: negCodec{desc: codecDesc{Name: media.CodecH264}}, exts: sendExts{dd: 12}, payloader: pl}
	var cur *rtp.DDStructure
	var frame uint16
	for i := range 6 {
		key := i == 0 || i == 4
		u := &rtp.Unit{Data: h264NAL(key, 3000), Key: key, Width: 640, Height: 360}
		var pkts []rtp.DependencyDescriptor
		var sizes []int
		ss.payload(u, func(b []byte, marker bool, ext []byte) {
			if len(ext) == 0 || len(ext) > 16 {
				t.Fatalf("frame %d: extension of %d bytes", i, len(ext))
			}
			d, err := rtp.ParseDependencyDescriptor(ext, cur)
			if err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
			if d.Structure != nil {
				cur = d.Structure
			}
			if d.EndOfFrame != marker {
				t.Errorf("frame %d: end of frame %v, marker %v", i, d.EndOfFrame, marker)
			}
			pkts = append(pkts, d)
			sizes = append(sizes, len(b)+len(ext))
		})
		if len(pkts) < 3 {
			t.Fatalf("frame %d: %d packets", i, len(pkts))
		}
		for j, d := range pkts {
			if d.StartOfFrame != (j == 0) || d.FrameNumber != frame {
				t.Errorf("frame %d packet %d: start %v number %d", i, j, d.StartOfFrame, d.FrameNumber)
			}
			if want := (key && j == 0); (d.Structure != nil) != want {
				t.Errorf("frame %d packet %d: structure %v", i, j, d.Structure != nil)
			}
			if want := map[bool]int{true: 0, false: 1}[key]; d.TemplateID != want {
				t.Errorf("frame %d packet %d: template %d", i, j, d.TemplateID)
			}
			if sizes[j] > rtpPayloadMax {
				t.Errorf("frame %d packet %d: %d bytes with the extension", i, j, sizes[j])
			}
		}
		if s := pkts[0].Structure; key && (s == nil || len(s.Resolutions) != 1 || s.Resolutions[0] != (rtp.DDResolution{Width: 640, Height: 360}) || s.DecodeTargets != 1) {
			t.Errorf("frame %d: structure %+v", i, s)
		}
		frame++
	}
}

// TestDependencyDescriptorOnlyH264: VP8, streams without the extension
// negotiated, and delta frames before any structure carry none.
func TestDependencyDescriptorOnlyH264(t *testing.T) {
	check := func(name, codec string, ext uint8, u *rtp.Unit) {
		t.Helper()
		pl, err := rtp.NewPayloader(codec, map[string]string{"packetization-mode": "1"})
		if err != nil {
			t.Fatal(err)
		}
		ss := &sendStream{codec: negCodec{desc: codecDesc{Name: codec}}, exts: sendExts{dd: ext}, payloader: pl}
		ss.payload(u, func(b []byte, marker bool, dd []byte) {
			if dd != nil {
				t.Errorf("%s: descriptor %x", name, dd)
			}
		})
	}
	check("vp8", media.CodecVP8, 12, &rtp.Unit{Data: bytes.Repeat([]byte{0x10}, 3000), Key: true})
	check("not negotiated", media.CodecH264, 0, &rtp.Unit{Data: h264NAL(true, 3000), Key: true})
	check("delta first", media.CodecH264, 12, &rtp.Unit{Data: h264NAL(false, 3000)})
}
