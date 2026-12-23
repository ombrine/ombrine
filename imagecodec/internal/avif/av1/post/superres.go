package post

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Upscaling process (spec 7.16).

// upscaler holds the per-plane constants of the upscaling process.
type upscaler struct {
	srcW      int // miW * MI_SIZE: samples readable in a source row
	dstW      int // upscaledPlaneW
	stepX     int
	initialX  int // initialSubpelX
	pixMax    int
	positions []int32 // per output x: srcXPx - SUPERRES_FILTER_OFFSET
	filters   []uint8 // per output x: srcXSubpel
}

func newUpscaler(f *Frame, p int) *upscaler {
	subX, _ := f.planeSub(p)
	downscaledPlaneW := round2(f.FrameWidth, subX)
	upscaledPlaneW := round2(f.UpscaledWidth, subX)
	stepX := ((downscaledPlaneW << SUPERRES_SCALE_BITS) + (upscaledPlaneW / 2)) / upscaledPlaneW
	err := (upscaledPlaneW * stepX) - (downscaledPlaneW << SUPERRES_SCALE_BITS)
	initialSubpelX := (-((upscaledPlaneW-downscaledPlaneW)<<(SUPERRES_SCALE_BITS-1))+upscaledPlaneW/2)/upscaledPlaneW +
		(1 << (SUPERRES_EXTRA_BITS - 1)) - err/2
	initialSubpelX &= SUPERRES_SCALE_MASK
	u := &upscaler{
		srcW:     (f.MiCols >> subX) * MI_SIZE,
		dstW:     upscaledPlaneW,
		stepX:    stepX,
		initialX: initialSubpelX,
		pixMax:   (1 << f.BitDepth) - 1,
	}
	u.positions = make([]int32, upscaledPlaneW)
	u.filters = make([]uint8, upscaledPlaneW)
	for x := 0; x < upscaledPlaneW; x++ {
		srcX := -(1 << SUPERRES_SCALE_BITS) + initialSubpelX + x*stepX
		u.positions[x] = int32((srcX >> SUPERRES_SCALE_BITS) - SUPERRES_FILTER_OFFSET)
		u.filters[x] = uint8((srcX & SUPERRES_SCALE_MASK) >> SUPERRES_EXTRA_BITS)
	}
	return u
}

// row upscales one row: src holds at least srcW samples, dst dstW.
func (u *upscaler) row(dst, src []uint16) {
	src = src[:u.srcW]
	dst = dst[:u.dstW]
	maxX := u.srcW - 1
	for x := range dst {
		pos := int(u.positions[x])
		filt := &Upscale_Filter[u.filters[x]&(SUPERRES_FILTER_SHIFTS-1)]
		sum := 0
		if pos >= 0 && pos+SUPERRES_FILTER_TAPS-1 <= maxX {
			s := src[pos : pos+SUPERRES_FILTER_TAPS]
			sum = int(s[0])*filt[0] + int(s[1])*filt[1] + int(s[2])*filt[2] + int(s[3])*filt[3] +
				int(s[4])*filt[4] + int(s[5])*filt[5] + int(s[6])*filt[6] + int(s[7])*filt[7]
		} else {
			for k := 0; k < SUPERRES_FILTER_TAPS; k++ {
				sum += int(src[clip3(0, maxX, pos+k)]) * filt[k]
			}
		}
		dst[x] = uint16(clip3(0, u.pixMax, (sum+(1<<(FILTER_BITS-1)))>>FILTER_BITS))
	}
}

// upscalePlane upscales plane p of CurrFrame into a new buffer of
// upscaledPlaneW x planeH samples.
func upscalePlane(f *Frame, p int) ([]uint16, int) {
	_, subY := f.planeSub(p)
	u := newUpscaler(f, p)
	planeH := round2(f.FrameHeight, subY)
	out := make([]uint16, u.dstW*planeH)
	src := f.CurrFrame[p]
	stride := f.Stride[p]
	const band = 32
	forEach(f.Threads, (planeH+band-1)/band, func(_, b int) {
		for y := b * band; y < min(planeH, (b+1)*band); y++ {
			u.row(out[y*u.dstW:], src[y*stride:])
		}
	})
	return out, u.dstW
}
