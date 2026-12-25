package gfx

import "testing"

func TestBlendUnboundedCopyFastPathMatchesFloat(t *testing.T) {
	const n = 256
	src := make([]uint8, 4*n)
	dst := make([]uint8, 4*n)
	want := make([]uint8, 4*n)
	clip := make([]uint8, n)
	for i := 0; i < n; i++ {
		sa := uint8((i*7 + 13) & 255)
		da := uint8((i*11 + 5) & 255)
		src[4*i] = uint8(uint32((i*3)&255) * uint32(sa) / 255)
		src[4*i+1] = uint8(uint32((i*5)&255) * uint32(sa) / 255)
		src[4*i+2] = uint8(uint32((i*17)&255) * uint32(sa) / 255)
		src[4*i+3] = sa
		dst[4*i] = uint8(uint32((i*19)&255) * uint32(da) / 255)
		dst[4*i+1] = uint8(uint32((i*23)&255) * uint32(da) / 255)
		dst[4*i+2] = uint8(uint32((i*29)&255) * uint32(da) / 255)
		dst[4*i+3] = da
		clip[i] = uint8(i)
	}
	copy(want, dst)
	// Reference via float loop (passing full coverage slice bypasses the cov==nil fast path).
	fullCov := make([]uint8, n)
	for i := range fullCov {
		fullCov[i] = 255
	}
	blendUnbounded(Copy, want, premul{}, src, fullCov, clip, n)
	blendUnbounded(Copy, dst, premul{}, src, nil, clip, n)
	for i := range dst {
		d := int(dst[i]) - int(want[i])
		if d < -1 || d > 1 {
			t.Fatalf("clip=%d chan=%d: got %d want %d", i/4, i%4, dst[i], want[i])
		}
		if i%4 == 3 && (dst[i-3] > dst[i] || dst[i-2] > dst[i] || dst[i-1] > dst[i]) {
			t.Fatalf("pixel %d not premultiplied: %v", i/4, dst[i-3:i+1])
		}
	}
	// nil clip copies src verbatim.
	dst2 := make([]uint8, 4*n)
	blendUnbounded(Copy, dst2, premul{}, src, nil, nil, n)
	for i := range dst2 {
		if dst2[i] != src[i] {
			t.Fatalf("nil clip mismatch at byte %d: got %d want %d", i, dst2[i], src[i])
		}
	}
}
