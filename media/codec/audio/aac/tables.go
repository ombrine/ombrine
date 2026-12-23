package aac

import (
	"math"
	"sync"
)

// Spectral codebook properties (Table 4.A.1 header).
type codebook struct {
	dim      int  // 4 or 2 values per codeword
	unsigned bool // sign bits follow the codeword
	mod      int  // values per dimension
	off      int  // value = digit - off
	vlc      *vlc
	vals     [][4]int8
}

var (
	tablesOnce   sync.Once
	sfVLC        *vlc
	codebooks    [12]codebook // index 1..11
	pow43Tab     []float32    // |q|^(4/3), q < maxQuant
	sfGainTab    [256]float32 // 2^((sf-100)/4)
	sineLong     []float32    // 1024
	sineShort    []float32    // 128
	kbdLong      []float32
	kbdShort     []float32
	sineLong960  []float32
	sineShort120 []float32
	kbdLong960   []float32
	kbdShort120  []float32
)

const maxQuant = 8191 + 16*4 + 1 // escape maximum plus pulses

func initTables() {
	tablesOnce.Do(buildTables)
}

func buildTables() {
	sf := make([]vlcCode, len(scalefactorCodes))
	for i := range sf {
		sf[i] = vlcCode{code: scalefactorCodes[i], len: int(scalefactorBits[i]), sym: i}
	}
	sfVLC = buildVLC(9, sf)

	codes := [12][]uint16{nil, spectralCodes1[:], spectralCodes2[:], spectralCodes3[:], spectralCodes4[:],
		spectralCodes5[:], spectralCodes6[:], spectralCodes7[:], spectralCodes8[:], spectralCodes9[:],
		spectralCodes10[:], spectralCodes11[:]}
	bits := [12][]uint8{nil, spectralBits1[:], spectralBits2[:], spectralBits3[:], spectralBits4[:],
		spectralBits5[:], spectralBits6[:], spectralBits7[:], spectralBits8[:], spectralBits9[:],
		spectralBits10[:], spectralBits11[:]}
	props := [12]struct {
		dim      int
		unsigned bool
		mod, off int
	}{
		{},
		{4, false, 3, 1}, {4, false, 3, 1}, {4, true, 3, 0}, {4, true, 3, 0},
		{2, false, 9, 4}, {2, false, 9, 4}, {2, true, 8, 0}, {2, true, 8, 0},
		{2, true, 13, 0}, {2, true, 13, 0}, {2, true, 17, 0},
	}
	for cb := 1; cb <= 11; cb++ {
		p := props[cb]
		c := &codebooks[cb]
		c.dim, c.unsigned, c.mod, c.off = p.dim, p.unsigned, p.mod, p.off
		vc := make([]vlcCode, len(codes[cb]))
		for i := range vc {
			vc[i] = vlcCode{code: uint32(codes[cb][i]), len: int(bits[cb][i]), sym: i}
		}
		c.vlc = buildVLC(9, vc)
		c.vals = make([][4]int8, len(codes[cb]))
		for i := range c.vals {
			v := i
			if p.dim == 4 {
				c.vals[i][3] = int8(v%p.mod - p.off)
				v /= p.mod
				c.vals[i][2] = int8(v%p.mod - p.off)
				v /= p.mod
				c.vals[i][1] = int8(v%p.mod - p.off)
				v /= p.mod
				c.vals[i][0] = int8(v - p.off)
			} else {
				c.vals[i][1] = int8(v%p.mod - p.off)
				c.vals[i][0] = int8(v/p.mod - p.off)
			}
		}
	}

	pow43Tab = make([]float32, maxQuant+1)
	for i := range pow43Tab {
		pow43Tab[i] = float32(math.Pow(float64(i), 4.0/3.0))
	}
	for i := range sfGainTab {
		sfGainTab[i] = float32(math.Exp2(float64(i-100) / 4))
	}
	sineLong = sineWindow(1024)
	sineShort = sineWindow(128)
	sineLong960 = sineWindow(960)
	sineShort120 = sineWindow(120)
	kbdLong = kbdWindow(1024, 4)
	kbdShort = kbdWindow(128, 6)
	kbdLong960 = kbdWindow(960, 4)
	kbdShort120 = kbdWindow(120, 6)
	initSBRTables()
}

// sineWindow returns the rising half (n values) of a sine window of
// length 2n.
func sineWindow(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(math.Sin(math.Pi / float64(2*n) * (float64(i) + 0.5)))
	}
	return w
}

// kbdWindow returns the rising half (n values) of a Kaiser-Bessel derived
// window of length 2n.
func kbdWindow(n int, alpha float64) []float32 {
	k := make([]float64, n+1)
	sum := 0.0
	for j := 0; j <= n; j++ {
		x := 2*float64(j)/float64(n) - 1
		k[j] = besselI0(math.Pi * alpha * math.Sqrt(1-x*x))
		sum += k[j]
	}
	w := make([]float32, n)
	acc := 0.0
	for i := 0; i < n; i++ {
		acc += k[i]
		w[i] = float32(math.Sqrt(acc / sum))
	}
	return w
}

func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 64; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
		if term < sum*1e-17 {
			break
		}
	}
	return sum
}
