package grain

import (
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// specRef is a direct, unoptimised transcription of spec 7.18.3 (with the
// full-size noiseStripe and noiseImage arrays) used to cross-check Apply.
type specRef struct {
	p                                *Params
	BitDepth, NumPlanes              int
	subsampling_x, subsampling_y     int
	RandomRegister                   int
	GrainCenter, GrainMin, GrainMax  int
	LumaGrain                        [73][82]int
	CbGrain, CrGrain                 [73][82]int
	ScalingLut                       [3][256]int
	OutY, OutU, OutV                 [][]int
	matrix_coefficients, mono_chrome int
}

func (r *specRef) get_random_number(bits int) int {
	rr := r.RandomRegister
	bit := ((rr >> 0) ^ (rr >> 1) ^ (rr >> 3) ^ (rr >> 12)) & 1
	rr = (rr >> 1) | (bit << 15)
	result := (rr >> (16 - bits)) & ((1 << bits) - 1)
	r.RandomRegister = rr
	return result
}

func refRound2(x, n int) int {
	if n == 0 {
		return x
	}
	return (x + (1 << (n - 1))) >> n
}

func (r *specRef) Clip1(x int) int { return clip3(0, (1<<r.BitDepth)-1, x) }

func b01(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (r *specRef) generateGrain() {
	p := r.p
	shift := 12 - r.BitDepth + p.GrainScaleShift
	for y := 0; y < 73; y++ {
		for x := 0; x < 82; x++ {
			g := 0
			if p.NumYPoints > 0 {
				g = int(Gaussian_Sequence[r.get_random_number(11)])
			}
			r.LumaGrain[y][x] = refRound2(g, shift)
		}
	}
	shift = p.ArCoeffShiftMinus6 + 6
	for y := 3; y < 73; y++ {
		for x := 3; x < 82-3; x++ {
			s := 0
			pos := 0
		outer:
			for deltaRow := -p.ArCoeffLag; deltaRow <= 0; deltaRow++ {
				for deltaCol := -p.ArCoeffLag; deltaCol <= p.ArCoeffLag; deltaCol++ {
					if deltaRow == 0 && deltaCol == 0 {
						break outer
					}
					c := p.ArCoeffsYPlus128[pos] - 128
					s += r.LumaGrain[y+deltaRow][x+deltaCol] * c
					pos++
				}
			}
			r.LumaGrain[y][x] = clip3(r.GrainMin, r.GrainMax, r.LumaGrain[y][x]+refRound2(s, shift))
		}
	}
	if r.mono_chrome != 0 {
		return
	}
	chromaW, chromaH := 82, 73
	if r.subsampling_x != 0 {
		chromaW = 44
	}
	if r.subsampling_y != 0 {
		chromaH = 38
	}
	shift = 12 - r.BitDepth + p.GrainScaleShift
	r.RandomRegister = p.GrainSeed ^ 0xb524
	for y := 0; y < chromaH; y++ {
		for x := 0; x < chromaW; x++ {
			g := 0
			if p.NumCbPoints > 0 || p.ChromaScalingFromLuma {
				g = int(Gaussian_Sequence[r.get_random_number(11)])
			}
			r.CbGrain[y][x] = refRound2(g, shift)
		}
	}
	r.RandomRegister = p.GrainSeed ^ 0x49d8
	for y := 0; y < chromaH; y++ {
		for x := 0; x < chromaW; x++ {
			g := 0
			if p.NumCrPoints > 0 || p.ChromaScalingFromLuma {
				g = int(Gaussian_Sequence[r.get_random_number(11)])
			}
			r.CrGrain[y][x] = refRound2(g, shift)
		}
	}
	shift = p.ArCoeffShiftMinus6 + 6
	for y := 3; y < chromaH; y++ {
		for x := 3; x < chromaW-3; x++ {
			s0, s1, pos := 0, 0, 0
		outer2:
			for deltaRow := -p.ArCoeffLag; deltaRow <= 0; deltaRow++ {
				for deltaCol := -p.ArCoeffLag; deltaCol <= p.ArCoeffLag; deltaCol++ {
					c0 := p.ArCoeffsCbPlus128[pos] - 128
					c1 := p.ArCoeffsCrPlus128[pos] - 128
					if deltaRow == 0 && deltaCol == 0 {
						if p.NumYPoints > 0 {
							luma := 0
							lumaX := ((x - 3) << r.subsampling_x) + 3
							lumaY := ((y - 3) << r.subsampling_y) + 3
							for i := 0; i <= r.subsampling_y; i++ {
								for j := 0; j <= r.subsampling_x; j++ {
									luma += r.LumaGrain[lumaY+i][lumaX+j]
								}
							}
							luma = refRound2(luma, r.subsampling_x+r.subsampling_y)
							s0 += luma * c0
							s1 += luma * c1
						}
						break outer2
					}
					s0 += r.CbGrain[y+deltaRow][x+deltaCol] * c0
					s1 += r.CrGrain[y+deltaRow][x+deltaCol] * c1
					pos++
				}
			}
			r.CbGrain[y][x] = clip3(r.GrainMin, r.GrainMax, r.CbGrain[y][x]+refRound2(s0, shift))
			r.CrGrain[y][x] = clip3(r.GrainMin, r.GrainMax, r.CrGrain[y][x]+refRound2(s1, shift))
		}
	}
}

func (r *specRef) get_x(plane, i int) int {
	p := r.p
	if plane == 0 || p.ChromaScalingFromLuma {
		return p.PointYValue[i]
	} else if plane == 1 {
		return p.PointCbValue[i]
	}
	return p.PointCrValue[i]
}

func (r *specRef) get_y(plane, i int) int {
	p := r.p
	if plane == 0 || p.ChromaScalingFromLuma {
		return p.PointYScaling[i]
	} else if plane == 1 {
		return p.PointCbScaling[i]
	}
	return p.PointCrScaling[i]
}

func (r *specRef) initScaling() {
	p := r.p
	for plane := 0; plane < r.NumPlanes; plane++ {
		var numPoints int
		if plane == 0 || p.ChromaScalingFromLuma {
			numPoints = p.NumYPoints
		} else if plane == 1 {
			numPoints = p.NumCbPoints
		} else {
			numPoints = p.NumCrPoints
		}
		if numPoints == 0 {
			for x := 0; x < 256; x++ {
				r.ScalingLut[plane][x] = 0
			}
		} else {
			for x := 0; x < r.get_x(plane, 0); x++ {
				r.ScalingLut[plane][x] = r.get_y(plane, 0)
			}
			for i := 0; i < numPoints-1; i++ {
				deltaY := r.get_y(plane, i+1) - r.get_y(plane, i)
				deltaX := r.get_x(plane, i+1) - r.get_x(plane, i)
				delta := deltaY * ((65536 + (deltaX >> 1)) / deltaX)
				for x := 0; x < deltaX; x++ {
					v := r.get_y(plane, i) + ((x*delta + 32768) >> 16)
					r.ScalingLut[plane][r.get_x(plane, i)+x] = v
				}
			}
			for x := r.get_x(plane, numPoints-1); x < 256; x++ {
				r.ScalingLut[plane][x] = r.get_y(plane, numPoints-1)
			}
		}
	}
}

func (r *specRef) scale_lut(plane, index int) int {
	shift := r.BitDepth - 8
	x := index >> shift
	rem := index - (x << shift)
	if r.BitDepth == 8 || x == 255 {
		return r.ScalingLut[plane][x]
	}
	start := r.ScalingLut[plane][x]
	end := r.ScalingLut[plane][x+1]
	return start + refRound2((end-start)*rem, shift)
}

func (r *specRef) addNoise(w, h, subX, subY int) {
	p := r.p
	overlap := p.OverlapFlag
	numStripes := (h+1)/2/16 + 2
	// noiseStripe[lumaNum][plane][i][x]; generously sized.
	stripeW := w + 64
	noiseStripe := make([][3][][]int, numStripes)
	for n := range noiseStripe {
		for pl := 0; pl < 3; pl++ {
			noiseStripe[n][pl] = make([][]int, 34)
			for i := range noiseStripe[n][pl] {
				noiseStripe[n][pl][i] = make([]int, stripeW)
			}
		}
	}
	lumaNum := 0
	for y := 0; y < (h+1)/2; y += 16 {
		r.RandomRegister = p.GrainSeed
		r.RandomRegister ^= ((lumaNum*37 + 178) & 255) << 8
		r.RandomRegister ^= ((lumaNum*173 + 105) & 255)
		for x := 0; x < (w+1)/2; x += 16 {
			rnd := r.get_random_number(8)
			offsetX := rnd >> 4
			offsetY := rnd & 15
			for plane := 0; plane < r.NumPlanes; plane++ {
				planeSubX, planeSubY := 0, 0
				if plane > 0 {
					planeSubX, planeSubY = subX, subY
				}
				planeOffsetX := 9 + offsetX*2
				if planeSubX != 0 {
					planeOffsetX = 6 + offsetX
				}
				planeOffsetY := 9 + offsetY*2
				if planeSubY != 0 {
					planeOffsetY = 6 + offsetY
				}
				for i := 0; i < 34>>planeSubY; i++ {
					for j := 0; j < 34>>planeSubX; j++ {
						var g int
						if plane == 0 {
							g = r.LumaGrain[planeOffsetY+i][planeOffsetX+j]
						} else if plane == 1 {
							g = r.CbGrain[planeOffsetY+i][planeOffsetX+j]
						} else {
							g = r.CrGrain[planeOffsetY+i][planeOffsetX+j]
						}
						if planeSubX == 0 {
							if j < 2 && overlap && x > 0 {
								old := noiseStripe[lumaNum][plane][i][x*2+j]
								if j == 0 {
									g = old*27 + g*17
								} else {
									g = old*17 + g*27
								}
								g = clip3(r.GrainMin, r.GrainMax, refRound2(g, 5))
							}
							noiseStripe[lumaNum][plane][i][x*2+j] = g
						} else {
							if j == 0 && overlap && x > 0 {
								old := noiseStripe[lumaNum][plane][i][x+j]
								g = old*23 + g*22
								g = clip3(r.GrainMin, r.GrainMax, refRound2(g, 5))
							}
							noiseStripe[lumaNum][plane][i][x+j] = g
						}
					}
				}
			}
		}
		lumaNum++
	}

	var noiseImage [3][][]int
	for plane := 0; plane < r.NumPlanes; plane++ {
		planeSubX, planeSubY := 0, 0
		if plane > 0 {
			planeSubX, planeSubY = subX, subY
		}
		noiseImage[plane] = make([][]int, (h+planeSubY)>>planeSubY)
		for y := 0; y < (h+planeSubY)>>planeSubY; y++ {
			noiseImage[plane][y] = make([]int, (w+planeSubX)>>planeSubX)
			lumaNum := y >> (5 - planeSubY)
			i := y - (lumaNum << (5 - planeSubY))
			for x := 0; x < (w+planeSubX)>>planeSubX; x++ {
				g := noiseStripe[lumaNum][plane][i][x]
				if planeSubY == 0 {
					if i < 2 && lumaNum > 0 && overlap {
						old := noiseStripe[lumaNum-1][plane][i+32][x]
						if i == 0 {
							g = old*27 + g*17
						} else {
							g = old*17 + g*27
						}
						g = clip3(r.GrainMin, r.GrainMax, refRound2(g, 5))
					}
				} else {
					if i < 1 && lumaNum > 0 && overlap {
						old := noiseStripe[lumaNum-1][plane][i+16][x]
						g = old*23 + g*22
						g = clip3(r.GrainMin, r.GrainMax, refRound2(g, 5))
					}
				}
				noiseImage[plane][y][x] = g
			}
		}
	}

	var minValue, maxLuma, maxChroma int
	if p.ClipToRestrictedRange {
		minValue = 16 << (r.BitDepth - 8)
		maxLuma = 235 << (r.BitDepth - 8)
		if r.matrix_coefficients == MC_IDENTITY {
			maxChroma = maxLuma
		} else {
			maxChroma = 240 << (r.BitDepth - 8)
		}
	} else {
		minValue = 0
		maxLuma = (256 << (r.BitDepth - 8)) - 1
		maxChroma = maxLuma
	}
	ScalingShift := p.GrainScalingMinus8 + 8
	if r.NumPlanes > 1 {
		for y := 0; y < (h+subY)>>subY; y++ {
			for x := 0; x < (w+subX)>>subX; x++ {
				lumaX := x << subX
				lumaY := y << subY
				lumaNextX := min(lumaX+1, w-1)
				var averageLuma int
				if subX != 0 {
					averageLuma = refRound2(r.OutY[lumaY][lumaX]+r.OutY[lumaY][lumaNextX], 1)
				} else {
					averageLuma = r.OutY[lumaY][lumaX]
				}
				if p.NumCbPoints > 0 || p.ChromaScalingFromLuma {
					orig := r.OutU[y][x]
					var merged int
					if p.ChromaScalingFromLuma {
						merged = averageLuma
					} else {
						combined := averageLuma*(p.CbLumaMult-128) + orig*(p.CbMult-128)
						merged = r.Clip1((combined >> 6) + ((p.CbOffset - 256) << (r.BitDepth - 8)))
					}
					noise := noiseImage[1][y][x]
					noise = refRound2(r.scale_lut(1, merged)*noise, ScalingShift)
					r.OutU[y][x] = clip3(minValue, maxChroma, orig+noise)
				}
				if p.NumCrPoints > 0 || p.ChromaScalingFromLuma {
					orig := r.OutV[y][x]
					var merged int
					if p.ChromaScalingFromLuma {
						merged = averageLuma
					} else {
						combined := averageLuma*(p.CrLumaMult-128) + orig*(p.CrMult-128)
						merged = r.Clip1((combined >> 6) + ((p.CrOffset - 256) << (r.BitDepth - 8)))
					}
					noise := noiseImage[2][y][x]
					noise = refRound2(r.scale_lut(2, merged)*noise, ScalingShift)
					r.OutV[y][x] = clip3(minValue, maxChroma, orig+noise)
				}
			}
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			orig := r.OutY[y][x]
			noise := noiseImage[0][y][x]
			noise = refRound2(r.scale_lut(0, orig)*noise, ScalingShift)
			if p.NumYPoints > 0 {
				r.OutY[y][x] = clip3(minValue, maxLuma, orig+noise)
			}
		}
	}
}

// refApply runs the transcription on copies of the planes and returns compact
// output planes.
func refApply(p *Params, planes [3][]uint16, strides [3]int, w, h, subX, subY, bitDepth int, mono bool, mc int) [3][]uint16 {
	r := &specRef{p: p, BitDepth: bitDepth, NumPlanes: 3, subsampling_x: subX, subsampling_y: subY,
		matrix_coefficients: mc}
	if mono {
		r.NumPlanes, r.mono_chrome = 1, 1
	}
	load := func(pl, pw, ph int) [][]int {
		a := make([][]int, ph)
		for y := range a {
			a[y] = make([]int, pw)
			for x := range a[y] {
				a[y][x] = int(planes[pl][y*strides[pl]+x])
			}
		}
		return a
	}
	cw, ch := (w+subX)>>subX, (h+subY)>>subY
	r.OutY = load(0, w, h)
	if !mono {
		r.OutU, r.OutV = load(1, cw, ch), load(2, cw, ch)
	}
	if p.ApplyGrain {
		r.RandomRegister = p.GrainSeed
		r.GrainCenter = 128 << (bitDepth - 8)
		r.GrainMin = -r.GrainCenter
		r.GrainMax = (256 << (bitDepth - 8)) - 1 - r.GrainCenter
		r.generateGrain()
		r.initScaling()
		r.addNoise(w, h, subX, subY)
	}
	var out [3][]uint16
	flat := func(a [][]int) []uint16 {
		var o []uint16
		for _, row := range a {
			for _, v := range row {
				o = append(o, uint16(v))
			}
		}
		return o
	}
	out[0] = flat(r.OutY)
	if !mono {
		out[1], out[2] = flat(r.OutU), flat(r.OutV)
	}
	return out
}

// randomParams draws a parameter set the syntax can produce for the format.
func randomParams(rng *rand.Rand, subX, subY int, mono bool) Params {
	var p Params
	p.ApplyGrain = rng.Intn(16) != 0
	p.GrainSeed = rng.Intn(1 << 16)
	points := func(max int, v, s *[16]int) int {
		n := rng.Intn(max + 1)
		// n distinct increasing values in 0..255.
		perm := rng.Perm(256)[:n]
		sortInts(perm)
		for i := 0; i < n; i++ {
			v[i] = perm[i]
			s[i] = rng.Intn(256)
		}
		return n
	}
	p.NumYPoints = points(14, &p.PointYValue, &p.PointYScaling)
	if !mono {
		p.ChromaScalingFromLuma = rng.Intn(4) == 0
	}
	if !(mono || p.ChromaScalingFromLuma || (subX == 1 && subY == 1 && p.NumYPoints == 0)) {
		p.NumCbPoints = points(10, &p.PointCbValue, &p.PointCbScaling)
		p.NumCrPoints = points(10, &p.PointCrValue, &p.PointCrScaling)
		if subX == 1 && subY == 1 && (p.NumCbPoints == 0) != (p.NumCrPoints == 0) {
			p.NumCbPoints, p.NumCrPoints = 0, 0
		}
	}
	p.GrainScalingMinus8 = rng.Intn(4)
	p.ArCoeffLag = rng.Intn(4)
	for i := range p.ArCoeffsYPlus128 {
		p.ArCoeffsYPlus128[i] = rng.Intn(256)
	}
	for i := range p.ArCoeffsCbPlus128 {
		p.ArCoeffsCbPlus128[i] = rng.Intn(256)
		p.ArCoeffsCrPlus128[i] = rng.Intn(256)
	}
	p.ArCoeffShiftMinus6 = rng.Intn(4)
	p.GrainScaleShift = rng.Intn(4)
	p.CbMult, p.CbLumaMult, p.CbOffset = rng.Intn(256), rng.Intn(256), rng.Intn(512)
	p.CrMult, p.CrLumaMult, p.CrOffset = rng.Intn(256), rng.Intn(256), rng.Intn(512)
	p.OverlapFlag = rng.Intn(2) == 0
	p.ClipToRestrictedRange = rng.Intn(2) == 0
	return p
}

func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// TestMatchesSpecTranscription compares Apply with the literal spec process
// on random parameter sets, formats and frame sizes.
func TestMatchesSpecTranscription(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	n := 300
	if testing.Short() {
		n = 60
	}
	formats := [][3]int{{1, 1, 0}, {1, 0, 0}, {0, 0, 0}, {1, 1, 1}}
	for iter := 0; iter < n; iter++ {
		f := formats[rng.Intn(len(formats))]
		subX, subY, mono := f[0], f[1], f[2] == 1
		bd := []int{8, 10, 12}[rng.Intn(3)]
		w, h := 1+rng.Intn(110), 1+rng.Intn(100)
		mc := rng.Intn(3)
		p := randomParams(rng, subX, subY, mono)
		cw, ch := (w+subX)>>subX, (h+subY)>>subY
		planes, strides := testFrame(uint64(iter)+1000, w, h, cw, ch, bd, mono)
		got, _, err := Apply(&p, planes, strides, w, h, subX, subY, bd, mono, mc)
		if err != nil {
			t.Fatalf("iteration %d: %v", iter, err)
		}
		want := refApply(&p, planes, strides, w, h, subX, subY, bd, mono, mc)
		for pl := 0; pl < 3; pl++ {
			if len(got[pl]) != len(want[pl]) {
				t.Fatalf("iteration %d plane %d: length %d, want %d", iter, pl, len(got[pl]), len(want[pl]))
			}
			for i := range got[pl] {
				if got[pl][i] != want[pl][i] {
					t.Fatalf("iteration %d (%dx%d sub %d,%d mono %v %d-bit, params %+v): plane %d sample %d: %d, want %d",
						iter, w, h, subX, subY, mono, bd, p, pl, i, got[pl][i], want[pl][i])
				}
			}
		}
	}
}

// FuzzApply decodes arbitrary bytes into parameters (often invalid) and a
// small frame; Apply must never panic, and whenever it accepts the input
// its output must equal the spec transcription.
func FuzzApply(f *testing.F) {
	f.Add([]byte{0}, int64(1))
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 255, 128, 64}, int64(7))
	f.Fuzz(func(t *testing.T, data []byte, seed int64) {
		pos := 0
		next := func() int {
			if pos >= len(data) {
				return 0
			}
			v := int(data[pos])
			pos++
			return v
		}
		// Small signed perturbations so out-of-range values are reached.
		val := func(lo, hi int) int { return lo + (next()*(hi-lo+3))/256 - 1 }
		var p Params
		p.ApplyGrain = next()&1 == 0
		p.GrainSeed = next()<<8 | next()
		p.NumYPoints = val(0, 14)
		p.NumCbPoints = val(0, 10)
		p.NumCrPoints = val(0, 10)
		for i := 0; i < 16; i++ {
			p.PointYValue[i], p.PointYScaling[i] = val(0, 255), val(0, 255)
			p.PointCbValue[i], p.PointCbScaling[i] = val(0, 255), val(0, 255)
			p.PointCrValue[i], p.PointCrScaling[i] = val(0, 255), val(0, 255)
		}
		flags := next()
		p.ChromaScalingFromLuma = flags&1 != 0
		p.OverlapFlag = flags&2 != 0
		p.ClipToRestrictedRange = flags&4 != 0
		p.GrainScalingMinus8 = val(0, 3)
		p.ArCoeffLag = val(0, 3)
		p.ArCoeffShiftMinus6 = val(0, 3)
		p.GrainScaleShift = val(0, 3)
		for i := range p.ArCoeffsYPlus128 {
			p.ArCoeffsYPlus128[i] = val(0, 255)
		}
		for i := range p.ArCoeffsCbPlus128 {
			p.ArCoeffsCbPlus128[i], p.ArCoeffsCrPlus128[i] = val(0, 255), val(0, 255)
		}
		p.CbMult, p.CbLumaMult, p.CbOffset = val(0, 255), val(0, 255), val(0, 511)
		p.CrMult, p.CrLumaMult, p.CrOffset = val(0, 255), val(0, 255), val(0, 511)

		rng := rand.New(rand.NewSource(seed))
		subX, subY := rng.Intn(3), rng.Intn(2)
		mono := rng.Intn(4) == 0
		bd := []int{8, 10, 12, 9}[rng.Intn(4)]
		w, h := rng.Intn(70)-1, rng.Intn(70)-1
		mc := rng.Intn(3)
		cw, ch := 1, 1
		if w > 0 && h > 0 && subX <= 1 {
			cw, ch = (w+subX)>>subX, (h+subY)>>subY
		}
		planes, strides := testFrame(uint64(seed), max(w, 1), max(h, 1), cw, ch, min(bd, 12), mono)
		if rng.Intn(8) == 0 && len(planes[0]) > 0 {
			planes[0] = planes[0][:len(planes[0])-1]
		}
		if flags&8 == 0 {
			sanitize(&p, subX, subY, mono)
		}
		out, _, err := Apply(&p, planes, strides, w, h, subX, subY, bd, mono, mc)
		if err != nil {
			return
		}
		want := refApply(&p, planes, strides, w, h, subX, subY, bd, mono, mc)
		for pl := 0; pl < 3; pl++ {
			if len(out[pl]) != len(want[pl]) {
				t.Fatalf("plane %d length %d, want %d", pl, len(out[pl]), len(want[pl]))
			}
			for i := range out[pl] {
				if out[pl][i] != want[pl][i] {
					t.Fatalf("plane %d sample %d: %d, want %d (params %+v)", pl, i, out[pl][i], want[pl][i], p)
				}
			}
		}
	})
}

// sanitize moves fuzzed parameters into the set the syntax can produce, so
// most fuzz inputs reach the comparison with the transcription.
func sanitize(p *Params, subX, subY int, mono bool) {
	c := func(v, lo, hi int) int { return max(lo, min(hi, v)) }
	pts := func(n *int, max int, v, s *[16]int) {
		*n = c(*n, 0, max)
		prev := -1
		for i := 0; i < *n; i++ {
			v[i] = c(v[i], prev+1, 255)
			if v[i] <= prev {
				*n = i
				break
			}
			prev = v[i]
			s[i] = c(s[i], 0, 255)
		}
	}
	p.GrainSeed &= 0xffff
	pts(&p.NumYPoints, 14, &p.PointYValue, &p.PointYScaling)
	pts(&p.NumCbPoints, 10, &p.PointCbValue, &p.PointCbScaling)
	pts(&p.NumCrPoints, 10, &p.PointCrValue, &p.PointCrScaling)
	if mono || p.ChromaScalingFromLuma || (subX == 1 && subY == 1 && p.NumYPoints == 0) {
		p.NumCbPoints, p.NumCrPoints = 0, 0
	}
	if mono {
		p.ChromaScalingFromLuma = false
	}
	if subX == 1 && subY == 1 && (p.NumCbPoints == 0) != (p.NumCrPoints == 0) {
		p.NumCbPoints, p.NumCrPoints = 0, 0
	}
	p.GrainScalingMinus8 = c(p.GrainScalingMinus8, 0, 3)
	p.ArCoeffLag = c(p.ArCoeffLag, 0, 3)
	p.ArCoeffShiftMinus6 = c(p.ArCoeffShiftMinus6, 0, 3)
	p.GrainScaleShift = c(p.GrainScaleShift, 0, 3)
	for i := range p.ArCoeffsYPlus128 {
		p.ArCoeffsYPlus128[i] = c(p.ArCoeffsYPlus128[i], 0, 255)
	}
	for i := range p.ArCoeffsCbPlus128 {
		p.ArCoeffsCbPlus128[i] = c(p.ArCoeffsCbPlus128[i], 0, 255)
		p.ArCoeffsCrPlus128[i] = c(p.ArCoeffsCrPlus128[i], 0, 255)
	}
	p.CbMult, p.CbLumaMult, p.CbOffset = c(p.CbMult, 0, 255), c(p.CbLumaMult, 0, 255), c(p.CbOffset, 0, 511)
	p.CrMult, p.CrLumaMult, p.CrOffset = c(p.CrMult, 0, 255), c(p.CrLumaMult, 0, 255), c(p.CrOffset, 0, 511)
}
