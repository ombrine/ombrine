package grain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// grainCase is one film grain run on a synthetic frame.
type grainCase struct {
	vec        int // index into libaomGrainVectors
	w, h       int
	subX, subY int
	bitDepth   int
	mono       bool
	mc         int           // matrix_coefficients
	mod        func(*Params) // optional change to the parameter set
	want       string        // first 16 hex digits of the SHA-256 of dav1d's output
}

func noOverlap(p *Params)   { p.OverlapFlag = false }
func withOverlap(p *Params) { p.OverlapFlag = true }
func restricted(p *Params)  { p.ClipToRestrictedRange = true }

// lumaOnly drops the chroma scaling points, as the syntax does for 4:2:0
// streams with num_y_points == 0 or for parameter sets without chroma.
func lumaOnly(p *Params) { p.NumCbPoints, p.NumCrPoints = 0, 0 }

// scalingFromLuma switches a parameter set to chroma_scaling_from_luma.
func scalingFromLuma(p *Params) {
	p.ChromaScalingFromLuma = true
	p.NumCbPoints, p.NumCrPoints = 0, 0
}

// cbOnly keeps noise on Cb only (allowed for 4:4:4 and 4:2:2).
func cbOnly(p *Params) { p.NumCrPoints = 0 }

// The expected hashes come from dav1d's C film grain (filmgrain_tmpl.c and
// fg_apply_tmpl.c, compiled with gcc outside the repository) run on the same
// inputs; set GRAIN_DUMP_DIR to write the inputs in that tool's format.
var grainCases = []grainCase{
	// All 16 libaom parameter sets, 8-bit 4:2:0, odd frame size.
	{vec: 0, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "f2f29eb0f36fd0bc"},
	{vec: 1, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "49891ed06d1720fb"},
	{vec: 2, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "5c6604d7b7b8023e"},
	{vec: 3, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "d295e18fcd67704e"},
	{vec: 4, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "611247628d8001b7"},
	{vec: 5, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "90a5cbad88ead169"},
	{vec: 6, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "74bde73d59029b7b"},
	{vec: 7, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "5038327f57ec510e"},
	{vec: 8, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "112ee1a8fcc3d3a2"},
	{vec: 9, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "9b7410c17059cf04"},
	{vec: 10, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "a22168e7d4c90d77"},
	{vec: 11, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "7629ae3c741b7903"},
	{vec: 12, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "5a846d56eb507efa"},
	{vec: 13, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "9fcdd962ea61b7e4"},
	{vec: 14, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "22bf539a66dfb455"},
	{vec: 15, w: 97, h: 75, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "c4f05081f098e359"},

	// 10-bit 4:2:0 and 4:4:4, with and without overlap.
	{vec: 0, w: 130, h: 67, subX: 1, subY: 1, bitDepth: 10, mc: 1, mod: withOverlap, want: "7d8fa2b75b4c5638"},
	{vec: 3, w: 130, h: 67, subX: 1, subY: 1, bitDepth: 10, mc: 1, want: "429209e99dc454a3"},
	{vec: 3, w: 130, h: 67, subX: 1, subY: 1, bitDepth: 10, mc: 1, mod: noOverlap, want: "61e2c29c4a023ffe"},
	{vec: 1, w: 71, h: 66, subX: 0, subY: 0, bitDepth: 10, mc: 1, want: "b2e523a6819904af"},
	{vec: 1, w: 71, h: 66, subX: 0, subY: 0, bitDepth: 10, mc: 1, mod: noOverlap, want: "89f73eb8d2ad3e65"},
	{vec: 15, w: 71, h: 66, subX: 0, subY: 0, bitDepth: 8, mc: 1, want: "d8edac70238efaa1"},
	{vec: 15, w: 71, h: 66, subX: 0, subY: 0, bitDepth: 8, mc: 1, mod: noOverlap, want: "bfac15c15f0f519e"},
	{vec: 10, w: 71, h: 66, subX: 0, subY: 0, bitDepth: 8, mc: 1, mod: cbOnly, want: "590afdd68bc94543"},

	// chroma_scaling_from_luma (vector 15 uses it; others converted).
	{vec: 14, w: 64, h: 64, subX: 1, subY: 1, bitDepth: 10, mc: 1, want: "2ba9de5a6cdcf9aa"},
	{vec: 14, w: 65, h: 33, subX: 0, subY: 0, bitDepth: 10, mc: 1, want: "cd19c072084d8878"},
	{vec: 4, w: 99, h: 41, subX: 1, subY: 1, bitDepth: 8, mc: 1, mod: scalingFromLuma, want: "17523f87e70814e0"},
	{vec: 4, w: 99, h: 41, subX: 1, subY: 0, bitDepth: 12, mc: 1, mod: scalingFromLuma, want: "90c7a7d9a8b1e504"},

	// 4:2:2 and 12-bit.
	{vec: 2, w: 77, h: 70, subX: 1, subY: 0, bitDepth: 10, mc: 1, want: "765fd7584cb19c8c"},
	{vec: 11, w: 77, h: 70, subX: 1, subY: 0, bitDepth: 8, mc: 1, mod: cbOnly, want: "7068b5c1a69f22e0"},
	{vec: 0, w: 77, h: 70, subX: 1, subY: 1, bitDepth: 12, mc: 1, want: "510983de0dbda038"},
	{vec: 1, w: 77, h: 70, subX: 0, subY: 0, bitDepth: 12, mc: 1, mod: restricted, want: "6778028f7b0e9d0c"},

	// Restricted range with MC_IDENTITY (chroma clips at 235).
	{vec: 4, w: 50, h: 40, subX: 0, subY: 0, bitDepth: 8, mc: 0, want: "a77b6ee9f80ca731"},
	{vec: 4, w: 50, h: 40, subX: 0, subY: 0, bitDepth: 10, mc: 0, want: "f670fed2dbfa73c5"},

	// Monochrome.
	{vec: 12, w: 70, h: 45, subX: 1, subY: 1, bitDepth: 8, mono: true, mc: 2, want: "b57c65974e724d0c"},
	{vec: 13, w: 70, h: 45, subX: 1, subY: 1, bitDepth: 10, mono: true, mc: 2, want: "43616d8de62fff4e"},

	// Luma only, and tiny frames.
	{vec: 5, w: 1, h: 1, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "24e26fef31e1f1bb"},
	{vec: 1, w: 2, h: 3, subX: 1, subY: 1, bitDepth: 10, mc: 1, want: "ae806271c27aaf60"},
	{vec: 1, w: 33, h: 33, subX: 1, subY: 1, bitDepth: 8, mc: 1, want: "d9aa94566444ef3f"},
	{vec: 7, w: 34, h: 35, subX: 0, subY: 0, bitDepth: 8, mc: 1, mod: lumaOnly, want: "243af602b5e1988c"},
}

// testFrame builds deterministic pseudo-random planes covering the full
// sample range.
func testFrame(seed uint64, w, h, cw, ch, bitDepth int, mono bool) ([3][]uint16, [3]int) {
	var planes [3][]uint16
	var strides [3]int
	state := seed*0x9e3779b97f4a7c15 + 1
	next := func() uint64 {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		return state
	}
	n := 3
	if mono {
		n = 1
	}
	for pl := 0; pl < n; pl++ {
		pw, ph := w, h
		if pl > 0 {
			pw, ph = cw, ch
		}
		stride := pw + 5 // padding that must be ignored
		buf := make([]uint16, stride*ph)
		for i := range buf {
			buf[i] = uint16(next() & (1<<bitDepth - 1))
		}
		planes[pl], strides[pl] = buf, stride
	}
	return planes, strides
}

func (c *grainCase) params() Params {
	p := libaomGrainVectors[c.vec]
	if c.mod != nil {
		c.mod(&p)
	}
	if c.mono {
		p.ChromaScalingFromLuma = false
		p.NumCbPoints, p.NumCrPoints = 0, 0
	}
	return p
}

func hashPlanes(out [3][]uint16) string {
	h := sha256.New()
	var b [2]byte
	for _, pl := range out {
		for _, v := range pl {
			binary.LittleEndian.PutUint16(b[:], v)
			h.Write(b[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// dumpCase writes the case in the format of the dav1d comparison tool:
// int32 header fields followed by the compact planes as uint16.
func dumpCase(t *testing.T, dir string, i int, c *grainCase, p *Params, planes [3][]uint16, strides [3]int) {
	var buf []byte
	put := func(v int32) { buf = binary.LittleEndian.AppendUint32(buf, uint32(v)) }
	put(0x46475231)
	for _, v := range []int{c.w, c.h, c.subX, c.subY, c.bitDepth} {
		put(int32(v))
	}
	put(b2i(c.mono))
	put(int32(c.mc))
	put(b2i(p.ApplyGrain))
	put(int32(p.GrainSeed))
	putPts := func(n int, v, s *[16]int) {
		put(int32(n))
		for _, x := range v {
			put(int32(x))
		}
		for _, x := range s {
			put(int32(x))
		}
	}
	putPts(p.NumYPoints, &p.PointYValue, &p.PointYScaling)
	put(b2i(p.ChromaScalingFromLuma))
	putPts(p.NumCbPoints, &p.PointCbValue, &p.PointCbScaling)
	putPts(p.NumCrPoints, &p.PointCrValue, &p.PointCrScaling)
	put(int32(p.GrainScalingMinus8))
	put(int32(p.ArCoeffLag))
	for _, x := range p.ArCoeffsYPlus128 {
		put(int32(x))
	}
	for _, x := range p.ArCoeffsCbPlus128 {
		put(int32(x))
	}
	for _, x := range p.ArCoeffsCrPlus128 {
		put(int32(x))
	}
	put(int32(p.ArCoeffShiftMinus6))
	put(int32(p.GrainScaleShift))
	for _, x := range []int{p.CbMult, p.CbLumaMult, p.CbOffset, p.CrMult, p.CrLumaMult, p.CrOffset} {
		put(int32(x))
	}
	put(b2i(p.OverlapFlag))
	put(b2i(p.ClipToRestrictedRange))
	n := 3
	if c.mono {
		n = 1
	}
	for pl := 0; pl < n; pl++ {
		pw, ph := c.w, c.h
		if pl > 0 {
			pw, ph = (c.w+c.subX)>>c.subX, (c.h+c.subY)>>c.subY
		}
		for y := 0; y < ph; y++ {
			for x := 0; x < pw; x++ {
				buf = binary.LittleEndian.AppendUint16(buf, planes[pl][y*strides[pl]+x])
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("case%02d.bin", i)), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMatchesDav1d(t *testing.T) {
	dumpDir := os.Getenv("GRAIN_DUMP_DIR")
	for i := range grainCases {
		c := &grainCases[i]
		p := c.params()
		cw, ch := (c.w+c.subX)>>c.subX, (c.h+c.subY)>>c.subY
		planes, strides := testFrame(uint64(i+1), c.w, c.h, cw, ch, c.bitDepth, c.mono)
		if dumpDir != "" {
			dumpCase(t, dumpDir, i, c, &p, planes, strides)
		}
		orig := hashPlanes(planes)
		out, outStrides, err := Apply(&p, planes, strides, c.w, c.h, c.subX, c.subY, c.bitDepth, c.mono, c.mc)
		if err != nil {
			t.Errorf("case %d: %v", i, err)
			continue
		}
		if hashPlanes(planes) != orig {
			t.Errorf("case %d: input planes were modified", i)
		}
		if outStrides[0] != c.w || len(out[0]) != c.w*c.h {
			t.Errorf("case %d: luma plane geometry %d/%d", i, outStrides[0], len(out[0]))
		}
		got := hashPlanes(out)
		if got != c.want {
			t.Errorf("case %d (vector %d, %dx%d, sub %d,%d, %d-bit): hash %s, want %s",
				i, c.vec+1, c.w, c.h, c.subX, c.subY, c.bitDepth, got, c.want)
		}
	}
}

func TestValidateRejectsImpossibleValues(t *testing.T) {
	base := libaomGrainVectors[0]
	if err := base.Validate(); err != nil {
		t.Fatalf("valid parameters rejected: %v", err)
	}
	bad := []struct {
		name string
		mod  func(*Params)
	}{
		{"too many luma points", func(p *Params) { p.NumYPoints = 15 }},
		{"negative luma points", func(p *Params) { p.NumYPoints = -1 }},
		{"too many cb points", func(p *Params) { p.NumCbPoints = 11 }},
		{"too many cr points", func(p *Params) { p.NumCrPoints = 11 }},
		{"repeated luma point", func(p *Params) { p.PointYValue[3] = p.PointYValue[2] }},
		{"decreasing cb point", func(p *Params) { p.PointCbValue[1] = 2; p.PointCbValue[2] = 1 }},
		{"point value above 255", func(p *Params) { p.PointCrValue[8] = 256 }},
		{"negative scaling", func(p *Params) { p.PointYScaling[0] = -1 }},
		{"seed above 16 bits", func(p *Params) { p.GrainSeed = 1 << 16 }},
		{"scaling shift", func(p *Params) { p.GrainScalingMinus8 = 4 }},
		{"lag", func(p *Params) { p.ArCoeffLag = 4 }},
		{"ar shift", func(p *Params) { p.ArCoeffShiftMinus6 = -1 }},
		{"grain scale shift", func(p *Params) { p.GrainScaleShift = 4 }},
		{"luma coefficient", func(p *Params) { p.ArCoeffsYPlus128[23] = 256 }},
		{"chroma coefficient", func(p *Params) { p.ArCoeffsCrPlus128[24] = -1 }},
		{"cb offset", func(p *Params) { p.CbOffset = 512 }},
		{"cr mult", func(p *Params) { p.CrMult = 256 }},
		{"chroma points with scaling from luma", func(p *Params) { p.ChromaScalingFromLuma = true }},
	}
	for _, b := range bad {
		p := base
		b.mod(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", b.name)
		}
	}
	var nilParams *Params
	if nilParams.Validate() == nil {
		t.Error("nil parameters accepted")
	}
}

func TestApplyRejectsBadGeometry(t *testing.T) {
	p := libaomGrainVectors[1]
	planes, strides := testFrame(1, 16, 16, 8, 8, 8, false)
	ok := func(w, h, sx, sy, bd int) error {
		_, _, err := Apply(&p, planes, strides, w, h, sx, sy, bd, false, 1)
		return err
	}
	if err := ok(16, 16, 1, 1, 8); err != nil {
		t.Fatalf("valid frame rejected: %v", err)
	}
	for _, g := range [][5]int{
		{0, 16, 1, 1, 8}, {16, -1, 1, 1, 8}, {22, 16, 1, 1, 8}, {16, 17, 1, 1, 8},
		{16, 16, 0, 1, 8}, {16, 16, 2, 1, 8}, {16, 16, 1, 1, 9}, {16, 16, 0, 0, 8},
		{math.MaxInt / 2, math.MaxInt / 2, 1, 1, 8},
	} {
		if ok(g[0], g[1], g[2], g[3], g[4]) == nil {
			t.Errorf("geometry %v accepted", g)
		}
	}
	// 4:2:0 requires noise on both chroma planes or neither.
	q := p
	q.NumCrPoints = 0
	if _, _, err := Apply(&q, planes, strides, 16, 16, 1, 1, 8, false, 1); err == nil {
		t.Error("4:2:0 with Cb points only accepted")
	}
	// Short planes.
	short := planes
	short[2] = short[2][:7*strides[2]+7] // one sample short of 8 rows of 8
	if _, _, err := Apply(&p, short, strides, 16, 16, 1, 1, 8, false, 1); err == nil {
		t.Error("short chroma plane accepted")
	}
	// Huge stride must not overflow.
	big := strides
	big[0] = math.MaxInt - 3
	if _, _, err := Apply(&p, planes, big, 16, 16, 1, 1, 8, false, 1); err == nil {
		t.Error("overflowing stride accepted")
	}
}

func TestApplyGrainOffCopies(t *testing.T) {
	p := libaomGrainVectors[0]
	p.ApplyGrain = false
	planes, strides := testFrame(3, 20, 10, 10, 5, 10, false)
	out, st, err := Apply(&p, planes, strides, 20, 10, 1, 1, 10, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	for pl := 0; pl < 3; pl++ {
		pw, ph := 20, 10
		if pl > 0 {
			pw, ph = 10, 5
		}
		if st[pl] != pw {
			t.Fatalf("plane %d stride %d", pl, st[pl])
		}
		for y := 0; y < ph; y++ {
			for x := 0; x < pw; x++ {
				if out[pl][y*pw+x] != planes[pl][y*strides[pl]+x] {
					t.Fatalf("plane %d differs at %d,%d", pl, x, y)
				}
			}
		}
	}
}

// TestOutOfRangeSamples feeds samples above the bit depth's range (which a
// conformant decoder never produces) and checks nothing panics.
func TestOutOfRangeSamples(t *testing.T) {
	for _, bd := range []int{8, 10, 12} {
		for v := range libaomGrainVectors {
			p := libaomGrainVectors[v]
			planes, strides := testFrame(uint64(v), 37, 35, 19, 18, 16, false)
			if _, _, err := Apply(&p, planes, strides, 37, 35, 1, 1, bd, false, 0); err != nil {
				t.Fatalf("vector %d: %v", v+1, err)
			}
		}
	}
}

// TestScalingTableMatchesSpec checks the expanded scaling table against a
// direct transcription of the spec's scale_lut function.
func TestScalingTableMatchesSpec(t *testing.T) {
	for _, bd := range []int{8, 10, 12} {
		for v := range libaomGrainVectors {
			p := &libaomGrainVectors[v]
			if p.NumYPoints == 0 {
				continue
			}
			s := &synth{bitDepth: bd}
			s.initScaling(0, p.NumYPoints, &p.PointYValue, &p.PointYScaling)
			var lut [256]int
			for x := 0; x < 256; x++ {
				// Piecewise linear per spec 7.18.3.4, written independently.
				n := p.NumYPoints
				switch {
				case x < p.PointYValue[0]:
					lut[x] = p.PointYScaling[0]
				case x >= p.PointYValue[n-1]:
					lut[x] = p.PointYScaling[n-1]
				default:
					i := 0
					for p.PointYValue[i+1] <= x {
						i++
					}
					dX := p.PointYValue[i+1] - p.PointYValue[i]
					dY := p.PointYScaling[i+1] - p.PointYScaling[i]
					delta := dY * ((65536 + dX>>1) / dX)
					lut[x] = p.PointYScaling[i] + (((x-p.PointYValue[i])*delta + 32768) >> 16)
				}
			}
			shift := bd - 8
			for index := 0; index < 1<<bd; index++ {
				x := index >> shift
				want := lut[x]
				if bd != 8 && x != 255 {
					rem := index - x<<shift
					want = lut[x] + round2((lut[x+1]-lut[x])*rem, uint(shift))
				}
				if int(s.scaling[0][index]) != want {
					t.Fatalf("vector %d, %d-bit, index %d: %d, want %d", v+1, bd, index, s.scaling[0][index], want)
				}
			}
		}
	}
}

// TestRandomNumberProcess checks the LFSR against values computed by hand
// from the spec's get_random_number.
func TestRandomNumberProcess(t *testing.T) {
	state := uint32(1)
	// r=1: bit = 1, r = 0x8000, result(8) = 0x80.
	if got := random(&state, 8); got != 0x80 || state != 0x8000 {
		t.Fatalf("got %#x state %#x", got, state)
	}
	// r=0x8000: bit = 0, r = 0x4000, result(11) = 0x200.
	if got := random(&state, 11); got != 0x200 || state != 0x4000 {
		t.Fatalf("got %#x state %#x", got, state)
	}
}

func BenchmarkApply1000x1000(b *testing.B) {
	p := libaomGrainVectors[3]
	planes, strides := testFrame(7, 1000, 1000, 500, 500, 8, false)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := Apply(&p, planes, strides, 1000, 1000, 1, 1, 8, false, 1); err != nil {
			b.Fatal(err)
		}
	}
}

func TestApplySpeed(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	p := libaomGrainVectors[3]
	planes, strides := testFrame(7, 1000, 1000, 500, 500, 8, false)
	start := time.Now()
	if _, _, err := Apply(&p, planes, strides, 1000, 1000, 1, 1, 8, false, 1); err != nil {
		t.Fatal(err)
	}
	t.Logf("1000x1000 4:2:0: %v", time.Since(start))
}

// BenchmarkNoiseRowKernel measures the per-sample kernel alone on a reused
// buffer (1M samples per op).
func BenchmarkNoiseRowKernel(b *testing.B) {
	planes, _ := testFrame(7, 1000, 1000, 1, 1, 8, true)
	dst := make([]uint16, len(planes[0]))
	var scaling [scalingSize]uint8
	for i := range scaling {
		scaling[i] = uint8(i * 7)
	}
	var g [32]int16
	for i := range g {
		g[i] = int16(i*13 - 200)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		src := planes[0]
		for o := 0; o+32 <= len(src); o += 32 {
			noiseRow(dst[o:o+32], src[o:o+32], g[:], &scaling, 1024, 11, 16, 235)
		}
	}
}
