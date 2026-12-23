// Package grain implements AV1 film grain synthesis (AV1 specification
// section 7.18.3): the random number process, grain template generation with
// auto-regressive filtering, the scaling lookup tables and the add-noise
// process with 32x32 blocks and optional overlap blending.
//
// The output is bit-exact with the specification's reference process (and so
// with dav1d and libaom). Noise is generated block by block, as dav1d does,
// instead of through the spec's full-size noiseStripe/noiseImage arrays; the
// result is identical.
//
// Every value of Params is accepted without panicking: Apply validates the
// parameters and the plane geometry before touching any sample.
package grain

import (
	"errors"
	"sync"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Params holds film_grain_params() (spec 5.9.30 / 6.8.20) with spec field
// names, after load_grain_params / update_grain handling by the core: it is
// the set of values in effect for the frame. Fields that the syntax does not
// read for a frame must be zero (as reset_grain_params() makes them) or at
// least within their syntax range.
type Params struct {
	ApplyGrain bool
	GrainSeed  int // 16 bits

	NumYPoints    int // 0..14
	PointYValue   [16]int
	PointYScaling [16]int

	ChromaScalingFromLuma bool

	NumCbPoints    int // 0..10
	PointCbValue   [16]int
	PointCbScaling [16]int
	NumCrPoints    int // 0..10
	PointCrValue   [16]int
	PointCrScaling [16]int

	GrainScalingMinus8 int // 0..3
	ArCoeffLag         int // 0..3
	ArCoeffsYPlus128   [24]int
	ArCoeffsCbPlus128  [25]int
	ArCoeffsCrPlus128  [25]int
	ArCoeffShiftMinus6 int // 0..3
	GrainScaleShift    int // 0..3

	CbMult, CbLumaMult, CbOffset int // 8, 8, 9 bits
	CrMult, CrLumaMult, CrOffset int // 8, 8, 9 bits

	OverlapFlag           bool
	ClipToRestrictedRange bool
}

var (
	errParams   = errors.New("av1/grain: film grain parameters out of range")
	errGeometry = errors.New("av1/grain: invalid frame geometry")
)

func inRange(v, lo, hi int) bool { return v >= lo && v <= hi }

func validPoints(n, max int, values, scaling *[16]int) bool {
	if !inRange(n, 0, max) {
		return false
	}
	for i := 0; i < n; i++ {
		if !inRange(values[i], 0, 255) || !inRange(scaling[i], 0, 255) {
			return false
		}
		// Spec 6.8.20: point values must be strictly increasing.
		if i > 0 && values[i] <= values[i-1] {
			return false
		}
	}
	return true
}

// Validate reports an error for any value that film_grain_params() cannot
// produce: counts above their conformance limits (num_y_points <= 14,
// num_cb_points/num_cr_points <= 10), point values that are not strictly
// increasing, fields outside their bit widths, and chroma points signalled
// together with chroma_scaling_from_luma. It does not check the
// subsampling-dependent rules; Apply does those.
func (p *Params) Validate() error {
	if p == nil {
		return errParams
	}
	ok := inRange(p.GrainSeed, 0, 0xffff) &&
		validPoints(p.NumYPoints, 14, &p.PointYValue, &p.PointYScaling) &&
		validPoints(p.NumCbPoints, 10, &p.PointCbValue, &p.PointCbScaling) &&
		validPoints(p.NumCrPoints, 10, &p.PointCrValue, &p.PointCrScaling) &&
		!(p.ChromaScalingFromLuma && (p.NumCbPoints > 0 || p.NumCrPoints > 0)) &&
		inRange(p.GrainScalingMinus8, 0, 3) &&
		inRange(p.ArCoeffLag, 0, 3) &&
		inRange(p.ArCoeffShiftMinus6, 0, 3) &&
		inRange(p.GrainScaleShift, 0, 3) &&
		inRange(p.CbMult, 0, 255) && inRange(p.CbLumaMult, 0, 255) && inRange(p.CbOffset, 0, 511) &&
		inRange(p.CrMult, 0, 255) && inRange(p.CrLumaMult, 0, 255) && inRange(p.CrOffset, 0, 511)
	if !ok {
		return errParams
	}
	for _, c := range p.ArCoeffsYPlus128 {
		if !inRange(c, 0, 255) {
			return errParams
		}
	}
	for i := range p.ArCoeffsCbPlus128 {
		if !inRange(p.ArCoeffsCbPlus128[i], 0, 255) || !inRange(p.ArCoeffsCrPlus128[i], 0, 255) {
			return errParams
		}
	}
	return nil
}

// Grain template sizes (spec 7.18.3.3).
const (
	grainW    = 82
	grainH    = 73
	subGrainW = 44
	subGrainH = 38
	blockSize = 32 // luma size of a noise block (spec 7.18.3.5)
)

// scalingSize is the size of the expanded scaling tables: one entry per
// sample value for every bit depth up to 12. Samples are looked up with
// v&(scalingSize-1), which is exact for in-range samples.
const scalingSize = 4096

// synth holds the per-frame state; reused through a pool.
type synth struct {
	bitDepth           int
	grainMin, grainMax int
	luma, cb, cr       [grainH][grainW]int16
	scaling            [3][scalingSize]uint8
	blk                [blockSize][blockSize]int16
	avg                [blockSize]int32
}

var synthPool = sync.Pool{New: func() any { return new(synth) }}

// random implements the random number process (spec 7.18.3.2).
func random(state *uint32, bits uint) int {
	r := *state
	bit := (r ^ r>>1 ^ r>>3 ^ r>>12) & 1
	r = r>>1 | bit<<15
	*state = r
	return int(r>>(16-bits)) & (1<<bits - 1)
}

func round2(x int, n uint) int {
	if n == 0 {
		return x
	}
	return (x + 1<<(n-1)) >> n
}

func clip3(lo, hi, x int) int {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

// Apply returns new planes with film grain added (spec OutY/OutU/OutV); the
// inputs are not modified. w, h: UpscaledWidth x FrameHeight (luma);
// planes/strides: the decoded frame; mono: NumPlanes == 1;
// matrixCoefficients: from the color config (MC_IDENTITY changes the chroma
// clipping range).
//
// The returned planes are compact: stride equals the plane width (w for
// luma, (w+subX)>>subX for chroma). For mono frames only plane 0 is
// returned. When ApplyGrain is false the result is a plain copy.
func Apply(p *Params, planes [3][]uint16, strides [3]int, w, h, subX, subY, bitDepth int, mono bool,
	matrixCoefficients int) ([3][]uint16, [3]int, error) {
	var out [3][]uint16
	var outStrides [3]int
	if err := p.Validate(); err != nil {
		return out, outStrides, err
	}
	if bitDepth != 8 && bitDepth != 10 && bitDepth != 12 {
		return out, outStrides, errGeometry
	}
	if w <= 0 || h <= 0 || subX < 0 || subX > 1 || subY < 0 || subY > subX {
		return out, outStrides, errGeometry
	}
	numPlanes := 3
	if mono {
		numPlanes = 1
	}
	var pw, ph [3]int
	for pl := 0; pl < numPlanes; pl++ {
		pw[pl], ph[pl] = w, h
		if pl > 0 {
			pw[pl], ph[pl] = (w+subX)>>subX, (h+subY)>>subY
		}
		if !planeFits(len(planes[pl]), strides[pl], pw[pl], ph[pl]) {
			return out, outStrides, errGeometry
		}
	}
	// Spec 6.8.20: for 4:2:0 either both chroma planes get noise or neither.
	if p.ApplyGrain && !mono && subX == 1 && subY == 1 && (p.NumCbPoints == 0) != (p.NumCrPoints == 0) {
		return out, outStrides, errParams
	}

	doY := p.ApplyGrain && p.NumYPoints > 0
	doCb := p.ApplyGrain && !mono && (p.NumCbPoints > 0 || p.ChromaScalingFromLuma)
	doCr := p.ApplyGrain && !mono && (p.NumCrPoints > 0 || p.ChromaScalingFromLuma)
	doPlane := [3]bool{doY, doCb, doCr}

	// Planes without noise are copied; the add-noise loops write every
	// sample of the others.
	for pl := 0; pl < numPlanes; pl++ {
		dst := make([]uint16, pw[pl]*ph[pl])
		if !doPlane[pl] {
			for y := 0; y < ph[pl]; y++ {
				copy(dst[y*pw[pl]:(y+1)*pw[pl]], planes[pl][y*strides[pl]:])
			}
		}
		out[pl], outStrides[pl] = dst, pw[pl]
	}
	if !doY && !doCb && !doCr {
		return out, outStrides, nil
	}

	s := synthPool.Get().(*synth)
	defer synthPool.Put(s)
	s.bitDepth = bitDepth
	grainCenter := 128 << (bitDepth - 8)
	s.grainMin = -grainCenter
	s.grainMax = (256 << (bitDepth - 8)) - 1 - grainCenter

	s.generateLuma(p)
	if doCb || doCr {
		s.generateChroma(p, subX, subY, doCb, doCr)
	}
	if doY {
		s.initScaling(0, p.NumYPoints, &p.PointYValue, &p.PointYScaling)
	}
	if doCb {
		if p.ChromaScalingFromLuma {
			s.initScaling(1, p.NumYPoints, &p.PointYValue, &p.PointYScaling)
		} else {
			s.initScaling(1, p.NumCbPoints, &p.PointCbValue, &p.PointCbScaling)
		}
	}
	if doCr {
		if p.ChromaScalingFromLuma {
			s.initScaling(2, p.NumYPoints, &p.PointYValue, &p.PointYScaling)
		} else {
			s.initScaling(2, p.NumCrPoints, &p.PointCrValue, &p.PointCrScaling)
		}
	}

	var minValue, maxLuma, maxChroma int
	if p.ClipToRestrictedRange {
		minValue = 16 << (bitDepth - 8)
		maxLuma = 235 << (bitDepth - 8)
		if matrixCoefficients == MC_IDENTITY {
			maxChroma = maxLuma
		} else {
			maxChroma = 240 << (bitDepth - 8)
		}
	} else {
		minValue = 0
		maxLuma = (256 << (bitDepth - 8)) - 1
		maxChroma = maxLuma
	}

	// Chroma reads the luma samples before noise, so it uses the input plane.
	if doCb {
		s.addNoiseChroma(p, 1, out[1], planes[1], strides[1], planes[0], strides[0],
			w, h, subX, subY, &s.cb, minValue, maxChroma)
	}
	if doCr {
		s.addNoiseChroma(p, 2, out[2], planes[2], strides[2], planes[0], strides[0],
			w, h, subX, subY, &s.cr, minValue, maxChroma)
	}
	if doY {
		s.addNoiseLuma(p, out[0], planes[0], strides[0], w, h, minValue, maxLuma)
	}
	return out, outStrides, nil
}

// planeFits reports whether a plane of pw x ph samples with the given stride
// fits in n samples, without integer overflow.
func planeFits(n, stride, pw, ph int) bool {
	if pw <= 0 || ph <= 0 || stride < pw || n < pw {
		return false
	}
	return ph-1 <= (n-pw)/stride
}

// generateLuma creates LumaGrain (spec 7.18.3.3). When num_y_points is 0 the
// luma template is never read (chroma ignores it too), so it is left zero.
func (s *synth) generateLuma(p *Params) {
	if p.NumYPoints == 0 {
		s.luma = [grainH][grainW]int16{}
		return
	}
	shift := uint(12 - s.bitDepth + p.GrainScaleShift)
	rnd := uint32(p.GrainSeed)
	for y := 0; y < grainH; y++ {
		row := &s.luma[y]
		for x := range row {
			row[x] = int16(round2(int(Gaussian_Sequence[random(&rnd, 11)]), shift))
		}
	}

	lag := p.ArCoeffLag
	if lag == 0 {
		// The filter would only clip to [GrainMin, GrainMax], a no-op:
		// |Gaussian_Sequence| <= 1752, so |Round2(g, 12 - BitDepth)| is
		// always below GrainCenter.
		return
	}
	var coeffs [24]int
	for i := range coeffs {
		coeffs[i] = p.ArCoeffsYPlus128[i] - 128
	}
	arShift := uint(p.ArCoeffShiftMinus6 + 6)
	for y := 3; y < grainH; y++ {
		for x := 3; x < grainW-3; x++ {
			sum := 0
			pos := 0
			for dy := -lag; dy <= 0; dy++ {
				row := &s.luma[y+dy]
				for dx := -lag; dx <= lag; dx++ {
					if dy == 0 && dx == 0 {
						break
					}
					sum += int(row[x+dx]) * coeffs[pos]
					pos++
				}
			}
			s.luma[y][x] = int16(clip3(s.grainMin, s.grainMax, int(s.luma[y][x])+round2(sum, arShift)))
		}
	}
}

// generateChroma creates CbGrain and CrGrain (spec 7.18.3.3). A template that
// is never read is skipped.
func (s *synth) generateChroma(p *Params, subX, subY int, doCb, doCr bool) {
	chromaW, chromaH := grainW, grainH
	if subX != 0 {
		chromaW = subGrainW
	}
	if subY != 0 {
		chromaH = subGrainH
	}
	shift := uint(12 - s.bitDepth + p.GrainScaleShift)
	arShift := uint(p.ArCoeffShiftMinus6 + 6)
	lag := p.ArCoeffLag
	numPosLuma := 2 * lag * (lag + 1)

	gen := func(buf *[grainH][grainW]int16, seed int, coeffsPlus128 *[25]int) {
		rnd := uint32(p.GrainSeed ^ seed)
		for y := 0; y < chromaH; y++ {
			for x := 0; x < chromaW; x++ {
				buf[y][x] = int16(round2(int(Gaussian_Sequence[random(&rnd, 11)]), shift))
			}
		}
		var coeffs [25]int
		for i := range coeffs {
			coeffs[i] = coeffsPlus128[i] - 128
		}
		lumaCoeff := coeffs[numPosLuma]
		useLuma := p.NumYPoints > 0
		if numPosLuma == 0 && !useLuma {
			return // the filter would only clip, a no-op (see generateLuma)
		}
		for y := 3; y < chromaH; y++ {
			for x := 3; x < chromaW-3; x++ {
				sum := 0
				pos := 0
				for dy := -lag; dy < 0; dy++ {
					row := &buf[y+dy]
					for dx := -lag; dx <= lag; dx++ {
						sum += int(row[x+dx]) * coeffs[pos]
						pos++
					}
				}
				row := &buf[y]
				for dx := -lag; dx < 0; dx++ {
					sum += int(row[x+dx]) * coeffs[pos]
					pos++
				}
				if useLuma {
					luma := 0
					lumaX := ((x - 3) << subX) + 3
					lumaY := ((y - 3) << subY) + 3
					for i := 0; i <= subY; i++ {
						for j := 0; j <= subX; j++ {
							luma += int(s.luma[lumaY+i][lumaX+j])
						}
					}
					luma = round2(luma, uint(subX+subY))
					sum += luma * lumaCoeff
				}
				row[x] = int16(clip3(s.grainMin, s.grainMax, int(row[x])+round2(sum, arShift)))
			}
		}
	}
	if doCb {
		gen(&s.cb, 0xb524, &p.ArCoeffsCbPlus128)
	}
	if doCr {
		gen(&s.cr, 0x49d8, &p.ArCoeffsCrPlus128)
	}
}

// initScaling builds ScalingLut[plane] (spec 7.18.3.4) and expands it to one
// entry per sample value with the scale_lut interpolation (spec 7.18.3.5),
// so the add-noise loops need a single table lookup.
func (s *synth) initScaling(plane, numPoints int, values, scaling *[16]int) {
	var lut [256]int
	if numPoints > 0 {
		for x := 0; x < values[0]; x++ {
			lut[x] = scaling[0]
		}
		for i := 0; i < numPoints-1; i++ {
			deltaY := scaling[i+1] - scaling[i]
			deltaX := values[i+1] - values[i] // > 0, checked by Validate
			delta := deltaY * ((65536 + (deltaX >> 1)) / deltaX)
			for x := 0; x < deltaX; x++ {
				lut[(values[i]+x)&255] = scaling[i] + ((x*delta + 32768) >> 16)
			}
		}
		for x := values[numPoints-1]; x < 256; x++ {
			lut[x] = scaling[numPoints-1]
		}
	}
	t := &s.scaling[plane]
	shift := uint(s.bitDepth - 8)
	n := 256 << shift
	for index := 0; index < n; index++ {
		x := index >> shift
		var v int
		if shift == 0 || x == 255 {
			v = lut[x]
		} else {
			rem := index - (x << shift)
			start, end := lut[x], lut[x+1]
			v = start + round2((end-start)*rem, shift)
		}
		t[index] = uint8(v)
	}
	// Entries above the bit depth's range are only reached by out-of-range
	// samples; give them the top value.
	for index := n; index < scalingSize; index++ {
		t[index] = t[n-1]
	}
}

// Overlap blending weights (spec 7.18.3.5): two samples (27/17, 17/27)
// without subsampling, one sample (23/22) along a subsampled direction.
var (
	weightsFull = [2][2]int{{27, 17}, {17, 27}}
	weightsSub  = [2][2]int{{23, 22}, {23, 22}}
)

func stripeSeed(grainSeed, row int) uint32 {
	r := uint32(grainSeed)
	r ^= uint32((row*37+178)&255) << 8
	r ^= uint32((row*173 + 105) & 255)
	return r
}

// buildBlock fills s.blk[0:bh][0:bw] with the noise of one block (the spec's
// noiseImage restricted to the block): the template region chosen by the
// block's random offset, blended with the left block over the first
// columns and with the block above over the first rows when overlap
// applies. off[col][row] holds the random bytes: col 0 = this block, col 1 =
// the block to the left; row 0 = this stripe, row 1 = the stripe above.
func (s *synth) buildBlock(lut *[grainH][grainW]int16, off *[2][2]int, sx, sy, bw, bh, xstart, ystart int) {
	bwFull := blockSize >> sx // template distance to the next block column
	bhFull := blockSize >> sy
	wx := &weightsFull
	if sx != 0 {
		wx = &weightsSub
	}
	wy := &weightsFull
	if sy != 0 {
		wy = &weightsSub
	}
	gmin, gmax := s.grainMin, s.grainMax

	ox, oy := offX(off[0][0], sx), offY(off[0][0], sy)
	for y := 0; y < bh; y++ {
		copy(s.blk[y][:bw], lut[oy+y][ox:ox+bw])
	}
	if xstart > 0 {
		lx, ly := offX(off[1][0], sx)+bwFull, offY(off[1][0], sy)
		for y := 0; y < bh; y++ {
			for x := 0; x < xstart; x++ {
				s.blk[y][x] = blend(int(lut[ly+y][lx+x]), int(s.blk[y][x]), &wx[x], gmin, gmax)
			}
		}
	}
	if ystart > 0 {
		tx, ty := offX(off[0][1], sx), offY(off[0][1], sy)+bhFull
		tlx, tly := offX(off[1][1], sx)+bwFull, offY(off[1][1], sy)+bhFull
		for y := 0; y < ystart; y++ {
			for x := 0; x < bw; x++ {
				top := int(lut[ty+y][tx+x])
				if x < xstart {
					top = int(blend(int(lut[tly+y][tlx+x]), top, &wx[x], gmin, gmax))
				}
				s.blk[y][x] = blend(top, int(s.blk[y][x]), &wy[y], gmin, gmax)
			}
		}
	}
}

// offX and offY give the template position of a block from its random byte
// (spec 7.18.3.5 planeOffsetX/planeOffsetY, minus nothing: the spec's 9 and
// 6 equal 3 + 2*3 and 3 + 1*3).
func offX(r, sx int) int { return 3 + (2>>sx)*(3+(r>>4)) }
func offY(r, sy int) int { return 3 + (2>>sy)*(3+(r&15)) }

// blend mixes an overlapping noise sample old with g (spec 7.18.3.5).
func blend(old, g int, w *[2]int, gmin, gmax int) int16 {
	return int16(max(gmin, min(gmax, (old*w[0]+g*w[1]+16)>>5)))
}

// addNoiseLuma adds noise to the luma plane (spec 7.18.3.5, last loop).
func (s *synth) addNoiseLuma(p *Params, dst, src []uint16, srcStride, w, h, minValue, maxValue int) {
	scalingShift := uint(p.GrainScalingMinus8 + 8)
	rnd := 1 << (scalingShift - 1)
	scaling := &s.scaling[0]
	for row := 0; row*blockSize < h; row++ {
		bh := min(blockSize, h-row*blockSize)
		overlapRow := p.OverlapFlag && row > 0
		seed := [2]uint32{stripeSeed(p.GrainSeed, row), stripeSeed(p.GrainSeed, row-1)}
		var off [2][2]int
		ystart := 0
		if overlapRow {
			ystart = min(2, bh)
		}
		for bx := 0; bx < w; bx += blockSize {
			bw := min(blockSize, w-bx)
			off[1] = off[0]
			off[0][0] = random(&seed[0], 8)
			if overlapRow {
				off[0][1] = random(&seed[1], 8)
			}
			xstart := 0
			if p.OverlapFlag && bx > 0 {
				xstart = min(2, bw)
			}
			s.buildBlock(&s.luma, &off, 0, 0, bw, bh, xstart, ystart)
			for y := 0; y < bh; y++ {
				ly := row*blockSize + y
				srow := src[ly*srcStride+bx:][:bw]
				noiseRow(dst[ly*w+bx:][:bw], srow, s.blk[y][:bw], scaling, rnd, scalingShift, minValue, maxValue)
			}
		}
	}
}

// addNoiseChroma adds noise to chroma plane pl (1 = Cb, 2 = Cr) (spec
// 7.18.3.5). luma is the luma plane before noise.
func (s *synth) addNoiseChroma(p *Params, pl int, dst, src []uint16, srcStride int, luma []uint16, lumaStride int,
	w, h, sx, sy int, lut *[grainH][grainW]int16, minValue, maxValue int) {
	cw := (w + sx) >> sx
	scalingShift := uint(p.GrainScalingMinus8 + 8)
	rnd := 1 << (scalingShift - 1)
	scaling := &s.scaling[pl]
	maxPix := 1<<s.bitDepth - 1
	bdShift := uint(s.bitDepth - 8)
	mult, lumaMult, offset := p.CbMult-128, p.CbLumaMult-128, p.CbOffset-256
	if pl == 2 {
		mult, lumaMult, offset = p.CrMult-128, p.CrLumaMult-128, p.CrOffset-256
	}
	offset <<= bdShift
	fromLuma := p.ChromaScalingFromLuma
	bwFull := blockSize >> sx
	bhFull := blockSize >> sy
	avg := &s.avg

	for row := 0; row*blockSize < h; row++ {
		bh := (min(blockSize, h-row*blockSize) + sy) >> sy
		overlapRow := p.OverlapFlag && row > 0
		seed := [2]uint32{stripeSeed(p.GrainSeed, row), stripeSeed(p.GrainSeed, row-1)}
		var off [2][2]int
		ystart := 0
		if overlapRow {
			ystart = min(2>>sy, bh)
		}
		for bx := 0; bx < cw; bx += bwFull {
			bw := min(bwFull, cw-bx)
			off[1] = off[0]
			off[0][0] = random(&seed[0], 8)
			if overlapRow {
				off[0][1] = random(&seed[1], 8)
			}
			xstart := 0
			if p.OverlapFlag && bx > 0 {
				xstart = min(2>>sx, bw)
			}
			s.buildBlock(lut, &off, sx, sy, bw, bh, xstart, ystart)
			for y := 0; y < bh; y++ {
				cy := row*bhFull + y
				srow := src[cy*srcStride+bx:][:bw]
				drow := dst[cy*cw+bx:][:len(srow)]
				g := s.blk[y][:len(srow)]
				a := avg[:len(srow)]
				// averageLuma for the block row; the last column of an odd
				// width repeats the final luma sample (lumaNextX = w - 1).
				lrow := luma[(cy<<sy)*lumaStride:][:w]
				if sx == 0 {
					for x := range a {
						a[x] = int32(lrow[bx+x])
					}
				} else {
					n := len(a)
					if (bx+n-1)*2+1 > w-1 {
						n--
						lx := (bx + n) * 2
						a[n] = int32(lrow[lx])
					}
					l := lrow[bx*2 : (bx+n)*2]
					for x := 0; x < n; x++ {
						a[x] = (int32(l[2*x]) + int32(l[2*x+1]) + 1) >> 1
					}
				}
				if !fromLuma {
					// merged = Clip1((combined >> 6) + offset), stored in a.
					for x, v := range srow {
						combined := int(a[x])*lumaMult + int(v)*mult
						a[x] = int32(max(0, min(maxPix, (combined>>6)+offset)))
					}
				}
				noiseRowIdx(drow, srow, a, g, scaling, rnd, scalingShift, minValue, maxValue)
			}
		}
	}
}

// noiseRow adds scaled noise g to the luma samples src and clips:
// dst = Clip3(minValue, maxValue, src + Round2(scaling[src] * g, shift)).
func noiseRow(dst, src []uint16, g []int16, scaling *[scalingSize]uint8, rnd int, shift uint, minValue, maxValue int) {
	dst = dst[:len(src)]
	g = g[:len(src)]
	shift &= 31
	for x, v := range src {
		noise := (int(scaling[v&(scalingSize-1)])*int(g[x]) + rnd) >> shift
		dst[x] = uint16(max(minValue, min(maxValue, int(v)+noise)))
	}
}

// noiseRowIdx is noiseRow with a separate scaling index per sample (chroma:
// averageLuma or the merged value).
func noiseRowIdx(dst, src []uint16, idx []int32, g []int16, scaling *[scalingSize]uint8, rnd int, shift uint, minValue, maxValue int) {
	dst = dst[:len(src)]
	idx = idx[:len(src)]
	g = g[:len(src)]
	shift &= 31
	for x, v := range src {
		noise := (int(scaling[idx[x]&(scalingSize-1)])*int(g[x]) + rnd) >> shift
		dst[x] = uint16(max(minValue, min(maxValue, int(v)+noise)))
	}
}
