package vaapi

import (
	"reflect"
	"testing"
)

// cLayout is sizeof and the offsetof of every member, in declaration
// order, printed by a C compiler (gcc, x86-64 and aarch64 LP64) for the
// libva 2.22 headers (dev-only checker, not part of the repository).
// Misc parameter structs include the 4-byte VAEncMiscParameterBuffer
// type header; their member offsets are not listed.
var cLayout = []struct {
	v       any
	size    uintptr
	offsets []uintptr
}{
	{vaConfigAttrib{}, 8, []uintptr{0, 4}},
	{vaImageFormat{}, 48, []uintptr{0, 4, 8, 12, 16, 20, 24, 28, 32}},
	{vaImage{}, 120, []uintptr{0, 4, 52, 56, 58, 60, 64, 68, 80, 92, 96, 100, 104}},
	{vaCodedBufferSegment{}, 48, []uintptr{0, 4, 8, 12, 16, 24, 32}},
	{vaPictureH264{}, 36, []uintptr{0, 4, 8, 12, 16, 20}},
	{vaPictureParameterBufferH264{}, 672, []uintptr{0, 36, 612, 614, 616, 617, 618, 620, 624, 625, 626, 628, 629, 630, 631, 632, 636, 640}},
	{vaIQMatrixBufferH264{}, 240, []uintptr{0, 96, 224}},
	{vaSliceParameterBufferH264{}, 3128, []uintptr{0, 4, 8, 12, 14, 16, 17, 18, 19, 20, 21, 22, 23, 24, 28, 1180, 2332, 2333, 2334, 2336, 2400, 2464, 2466, 2594, 2722, 2724, 2788, 2852, 2854, 2982, 3112}},
	{vaEncSequenceParameterBufferH264{}, 1132, []uintptr{0, 1, 4, 8, 12, 16, 20, 24, 26, 28, 32, 33, 34, 36, 40, 44, 1068, 1072, 1076, 1080, 1084, 1088, 1092, 1096, 1100, 1104, 1108, 1112, 1116}},
	{vaEncPictureParameterBufferH264{}, 648, []uintptr{0, 36, 612, 616, 617, 618, 620, 622, 623, 624, 625, 626, 628, 632}},
	{vaEncSliceParameterBufferH264{}, 3140, []uintptr{0, 4, 8, 12, 13, 14, 16, 20, 24, 32, 33, 34, 35, 36, 1188, 2340, 2341, 2342, 2344, 2408, 2472, 2474, 2602, 2730, 2732, 2796, 2860, 2862, 2990, 3118, 3119, 3120, 3121, 3122, 3124}},
	{vaEncMiscRateControl{}, 64, []uintptr{}},
	{vaEncMiscFrameRate{}, 28, []uintptr{}},
	{vaEncMiscHRD{}, 28, []uintptr{}},
	{vaEncMiscTemporalLayers{}, 156, []uintptr{}},
	{vaEncPackedHeaderParameterBuffer{}, 28, []uintptr{0, 4, 8, 12}},
}

func TestABILayout(t *testing.T) {
	for _, c := range cLayout {
		typ := reflect.TypeOf(c.v)
		if typ.Size() != c.size {
			t.Errorf("%s: Go size %d, C size %d", typ.Name(), typ.Size(), c.size)
		}
		if len(c.offsets) == 0 {
			continue
		}
		if typ.NumField() != len(c.offsets) {
			t.Errorf("%s: %d Go fields, %d C members", typ.Name(), typ.NumField(), len(c.offsets))
			continue
		}
		for i, off := range c.offsets {
			if f := typ.Field(i); f.Offset != off {
				t.Errorf("%s.%s: Go offset %d, C offset %d", typ.Name(), f.Name, f.Offset, off)
			}
		}
	}
}
