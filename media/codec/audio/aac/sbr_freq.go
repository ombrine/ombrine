// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import (
	"errors"
	"math"
	"sort"
)

// SBR frequency band tables (ISO/IEC 14496-3 4.6.18.3.2) and the patch
// layout of the HF generator (4.6.18.6.3), derived from an sbr_header().

// sbrHeader holds the fields of sbr_header() (Table 4.63). Fields of the
// optional parts take their default values when the part is absent
// (Note 3 of Table 4.63).
type sbrHeader struct {
	ampRes       int // bs_amp_res
	startFreq    int // bs_start_freq
	stopFreq     int // bs_stop_freq
	xoverBand    int // bs_xover_band
	freqScale    int // bs_freq_scale (default 2)
	alterScale   int // bs_alter_scale (default 1)
	noiseBands   int // bs_noise_bands (default 2)
	limiterBands int // bs_limiter_bands (default 2)
	limiterGains int // bs_limiter_gains (default 2)
	interpolFreq int // bs_interpol_freq (default 1)
	smoothing    int // bs_smoothing_mode (default 1)
}

// needsReset reports whether h differs from p in one of the fields that
// trigger a reset of the SBR tool (4.6.18.3.1).
func (h *sbrHeader) needsReset(p *sbrHeader) bool {
	return h.startFreq != p.startFreq || h.stopFreq != p.stopFreq ||
		h.freqScale != p.freqScale || h.alterScale != p.alterScale ||
		h.xoverBand != p.xoverBand || h.noiseBands != p.noiseBands
}

// Limits of the tables. The QMF bank has 64 bands, so no table has more
// than 64 bands; NQ is limited to 5 by 4.6.18.3.6. That subclause also
// limits the number of patches to 5, but widely used encoders (including
// the 3GPP aacPlus conformance streams) produce headers that need 6 with
// a low crossover, so more are accepted; the bound only keeps the tables
// fixed-size.
const (
	sbrMaxBands   = 64
	sbrMaxNoise   = 5
	sbrMaxPatches = 16
	sbrMaxLim     = sbrMaxBands/2 + sbrMaxPatches // NLow + numPatches - 1, rounded up
)

// sbrFreq holds the frequency band tables of one header.
type sbrFreq struct {
	fs int // FsSBR, the SBR sampling frequency

	k0, k2 int // first and last QMF subband of the master table
	kx, m  int // first subband and width of the SBR range

	nMaster int
	fMaster [sbrMaxBands + 1]int

	n      [2]int                  // NLow, NHigh (indexed by frequency resolution)
	fTable [2][sbrMaxBands + 1]int // fTableLow, fTableHigh
	nQ     int                     // noise floor bands
	fNoise [sbrMaxNoise + 1]int    // fTableNoise
	nL     int                     // limiter bands
	fLim   [sbrMaxLim + 2]int      // fTableLim
	lowHi  [sbrMaxBands + 1]int    // i with fTableHigh(i) == fTableLow(k)
	hiLow  [sbrMaxBands + 1]int    // i with fTableLow(i) <= fTableHigh(k) < fTableLow(i+1)

	numPatches int
	patchNum   [sbrMaxPatches + 1]int // patchNumSubbands
	patchStart [sbrMaxPatches + 1]int // patchStartSubband

	// Per QMF subband k (kx <= k < kx+M): the envelope band at each
	// frequency resolution, the noise floor band and the limiter band
	// that contain k.
	bandOf  [2][sbrMaxBands]uint8
	noiseOf [sbrMaxBands]uint8
	limOf   [sbrMaxBands]uint8
}

var errSBRHeader = errors.New("aac: unusable SBR header")

// nint is NINT() of the specification: rounding to the nearest integer.
func nint(x float64) int { return int(math.Floor(x + 0.5)) }

// sbrOffsetRow selects the row of the start frequency offset table
// (sbrOffset, 4.6.18.3.2.1) for FsSBR.
func sbrOffsetRow(fs int) int {
	switch {
	case fs < 22050:
		return 0 // 16000
	case fs < 24000:
		return 1 // 22050
	case fs < 32000:
		return 2 // 24000
	case fs < 44100:
		return 3 // 32000
	case fs <= 64000:
		return 4 // 44100 ... 64000
	}
	return 5 // > 64000
}

// compute derives all tables from header h at SBR sampling frequency fs.
// It returns errSBRHeader when the header violates a limit the decoder
// relies on (4.6.18.3.6); the tables are then unusable.
func (f *sbrFreq) compute(h *sbrHeader, fs int) error {
	*f = sbrFreq{fs: fs}
	if fs <= 0 {
		return errSBRHeader
	}
	// k0 (4.6.18.3.2.1).
	var startMin, stopMin int
	switch {
	case fs < 32000:
		startMin, stopMin = nint(3000*128/float64(fs)), nint(6000*128/float64(fs))
	case fs < 64000:
		startMin, stopMin = nint(4000*128/float64(fs)), nint(8000*128/float64(fs))
	default:
		startMin, stopMin = nint(5000*128/float64(fs)), nint(10000*128/float64(fs))
	}
	k0 := startMin + int(sbrOffset[sbrOffsetRow(fs)*16+h.startFreq])
	// k2.
	var k2 int
	switch {
	case h.stopFreq < 14:
		var dk [13]int
		for p := 0; p <= 12; p++ {
			a := float64(stopMin) * math.Pow(64/float64(stopMin), float64(p+1)/13)
			b := float64(stopMin) * math.Pow(64/float64(stopMin), float64(p)/13)
			dk[p] = nint(a) - nint(b)
		}
		sort.Ints(dk[:])
		k2 = stopMin
		for i := 0; i < h.stopFreq; i++ {
			k2 += dk[i]
		}
		k2 = min(64, k2)
	case h.stopFreq == 14:
		k2 = min(64, 2*k0)
	default:
		k2 = min(64, 3*k0)
	}
	if k0 <= 0 || k2 <= k0 || k0 >= 64 {
		return errSBRHeader
	}
	f.k0, f.k2 = k0, k2
	if h.freqScale == 0 {
		if !f.masterLinear(h) {
			return errSBRHeader
		}
	} else if !f.masterLog(h) {
		return errSBRHeader
	}
	if h.xoverBand >= f.nMaster {
		return errSBRHeader
	}

	// Derived tables (4.6.18.3.2.2).
	nHigh := f.nMaster - h.xoverBand
	nLow := nHigh/2 + (nHigh - 2*(nHigh/2))
	f.n = [2]int{nLow, nHigh}
	for k := 0; k <= nHigh; k++ {
		f.fTable[1][k] = f.fMaster[k+h.xoverBand]
	}
	f.kx = f.fTable[1][0]
	f.m = f.fTable[1][nHigh] - f.kx
	// The QMF analysis has 32 bands: the SBR range must start within
	// them (kx <= 32) and end within the 64 synthesis bands.
	if f.kx > 32 || f.kx+f.m > 64 || f.m <= 0 {
		return errSBRHeader
	}
	odd := nHigh & 1
	for k := 0; k <= nLow; k++ {
		i := 0
		if k != 0 {
			i = 2*k - odd
		}
		f.fTable[0][k] = f.fTable[1][i]
	}
	nq := 1
	if h.noiseBands > 0 {
		nq = max(1, nint(float64(h.noiseBands)*math.Log(float64(k2)/float64(f.kx))/math.Ln2))
	}
	if nq > sbrMaxNoise {
		return errSBRHeader
	}
	f.nQ = nq
	i := 0
	for k := 0; k <= nq; k++ {
		if k != 0 {
			i += (nLow - i) / (nq + 1 - k)
		}
		f.fNoise[k] = f.fTable[0][i]
	}
	// Index maps between the low and high resolution tables, used by
	// time-differential envelope decoding (4.6.18.3.4).
	for k := 0; k <= nLow; k++ {
		for j := 0; j <= nHigh; j++ {
			if f.fTable[1][j] == f.fTable[0][k] {
				f.lowHi[k] = j
				break
			}
		}
	}
	for k := 0; k <= nHigh; k++ {
		j := 0
		for j+1 < nLow && f.fTable[0][j+1] <= f.fTable[1][k] {
			j++
		}
		f.hiLow[k] = j
	}

	if !f.patches() {
		return errSBRHeader
	}
	f.limiter(h)
	f.mapBands()
	return nil
}

// mapBands fills bandOf, noiseOf and limOf. All tables start at kx and
// end at kx+M.
func (f *sbrFreq) mapBands() {
	for r := 0; r < 2; r++ {
		b := 0
		for k := f.kx; k < f.kx+f.m; k++ {
			for b+1 < f.n[r] && f.fTable[r][b+1] <= k {
				b++
			}
			f.bandOf[r][k] = uint8(b)
		}
	}
	b := 0
	for k := f.kx; k < f.kx+f.m; k++ {
		for b+1 < f.nQ && f.fNoise[b+1] <= k {
			b++
		}
		f.noiseOf[k] = uint8(b)
	}
	b = 0
	for k := f.kx; k < f.kx+f.m; k++ {
		for b+1 < f.nL && f.fLim[b+1] <= k {
			b++
		}
		f.limOf[k] = uint8(b)
	}
}

// masterLinear builds fMaster for bs_freq_scale = 0 (Figure 4.39).
func (f *sbrFreq) masterLinear(h *sbrHeader) bool {
	k0, k2 := f.k0, f.k2
	dk := 1
	var numBands int
	if h.alterScale == 0 {
		numBands = 2 * ((k2 - k0) / (dk * 2))
	} else {
		dk = 2
		numBands = 2 * nint(float64(k2-k0)/float64(dk*2))
	}
	if numBands <= 0 || numBands > sbrMaxBands {
		return false
	}
	var vDk [sbrMaxBands]int
	for k := 0; k < numBands; k++ {
		vDk[k] = dk
	}
	k2Diff := k2 - (k0 + numBands*dk)
	if k2Diff != 0 {
		incr, k := -1, numBands-1
		if k2Diff < 0 {
			incr, k = 1, 0
		}
		// Each step moves k2Diff one closer to zero; |k2Diff| < numBands
		// because numBands*dk is within dk of k2-k0.
		for k2Diff != 0 && k >= 0 && k < numBands {
			vDk[k] -= incr
			k += incr
			k2Diff += incr
		}
	}
	f.fMaster[0] = k0
	for k := 1; k <= numBands; k++ {
		if vDk[k-1] <= 0 {
			return false
		}
		f.fMaster[k] = f.fMaster[k-1] + vDk[k-1]
	}
	f.nMaster = numBands
	return true
}

// masterLog builds fMaster for bs_freq_scale > 0 (Figure 4.40).
func (f *sbrFreq) masterLog(h *sbrHeader) bool {
	k0, k2 := f.k0, f.k2
	bands := [3]float64{12, 10, 8}[h.freqScale-1]
	warp := 1.0
	if h.alterScale != 0 {
		warp = 1.3
	}
	twoRegions := float64(k2)/float64(k0) > 2.2449
	k1 := k2
	if twoRegions {
		k1 = 2 * k0
	}
	num0 := 2 * nint(bands*math.Log(float64(k1)/float64(k0))/(2*math.Ln2))
	if num0 <= 0 || num0 > sbrMaxBands {
		return false
	}
	var vDk0, vDk1 [sbrMaxBands]int
	logBands(vDk0[:num0], k0, k1)
	sort.Ints(vDk0[:num0])
	f.fMaster[0] = k0
	for k := 1; k <= num0; k++ {
		if vDk0[k-1] <= 0 {
			return false
		}
		f.fMaster[k] = f.fMaster[k-1] + vDk0[k-1]
	}
	if !twoRegions {
		f.nMaster = num0
		return true
	}
	num1 := 2 * nint(bands*math.Log(float64(k2)/float64(k1))/(2*math.Ln2*warp))
	if num1 <= 0 || num0+num1 > sbrMaxBands {
		return false
	}
	logBands(vDk1[:num1], k1, k2)
	sort.Ints(vDk1[:num1])
	if vDk1[0] < vDk0[num0-1] {
		change := vDk0[num0-1] - vDk1[0]
		if lim := (vDk1[num1-1] - vDk1[0]) / 2; change > lim {
			change = lim
		}
		vDk1[0] += change
		vDk1[num1-1] -= change
		sort.Ints(vDk1[:num1])
	}
	for k := 1; k <= num1; k++ {
		if vDk1[k-1] <= 0 {
			return false
		}
		f.fMaster[num0+k] = f.fMaster[num0+k-1] + vDk1[k-1]
	}
	f.nMaster = num0 + num1
	return true
}

// logBands fills d with the band widths of a logarithmic split of
// [a, b) into len(d) bands (the vDk0/vDk1 loops of Figure 4.40).
func logBands(d []int, a, b int) {
	r := float64(b) / float64(a)
	n := float64(len(d))
	for k := range d {
		d[k] = nint(float64(a)*math.Pow(r, float64(k+1)/n)) - nint(float64(a)*math.Pow(r, float64(k)/n))
	}
}

// patches runs the patch construction of Figure 4.48. It fails when more
// than sbrMaxPatches patches would be needed or the construction does
// not reach the top of the SBR range.
func (f *sbrFreq) patches() bool {
	k0, kx, m := f.k0, f.kx, f.m
	msb, usb := k0, kx
	n := 0
	goalSb := nint(2.048e6 / float64(f.fs))
	k := f.nMaster
	if goalSb < kx+m {
		k = 0
		for i := 0; i <= f.nMaster && f.fMaster[i] < goalSb; i++ {
			k = i + 1
		}
		k = min(k, f.nMaster)
	}
	// Every pass either adds a patch or lowers msb to kx, so a valid
	// header finishes in a few passes; the bound only stops hostile ones.
	for pass := 0; pass < 4*sbrMaxBands; pass++ {
		j := k
		sb := f.fMaster[j]
		odd := (sb - 2 + k0) & 1
		for sb > k0-1+msb-odd {
			if j == 0 {
				return false
			}
			j--
			sb = f.fMaster[j]
			odd = (sb - 2 + k0) & 1
		}
		num := max(sb-usb, 0)
		if n > sbrMaxPatches {
			return false
		}
		f.patchNum[n] = num
		f.patchStart[n] = k0 - odd - num
		if num > 0 {
			if f.patchStart[n] < 0 {
				return false
			}
			usb, msb = sb, sb
			n++
		} else {
			msb = kx
		}
		if f.fMaster[k]-sb < 3 {
			k = f.nMaster
		}
		if sb == kx+m {
			if n > 1 && f.patchNum[n-1] < 3 {
				n--
			}
			if n == 0 || n > sbrMaxPatches {
				return false
			}
			f.numPatches = n
			return true
		}
	}
	return false
}

// limiter builds fTableLim (4.6.18.3.2.3, Figure 4.41).
func (f *sbrFreq) limiter(h *sbrHeader) {
	nLow := f.n[0]
	if h.limiterBands == 0 {
		f.fLim[0], f.fLim[1] = f.fTable[0][0], f.fTable[0][nLow]
		f.nL = 1
		return
	}
	limBands := [3]float64{1.2, 2, 3}[h.limiterBands-1]
	var borders [sbrMaxPatches + 1]int
	borders[0] = f.kx
	for k := 1; k <= f.numPatches; k++ {
		borders[k] = borders[k-1] + f.patchNum[k-1]
	}
	isBorder := func(v int) bool {
		for k := 0; k <= f.numPatches; k++ {
			if borders[k] == v {
				return true
			}
		}
		return false
	}
	var tab [sbrMaxLim + 2]int
	copy(tab[:], f.fTable[0][:nLow+1])
	for k := 1; k < f.numPatches; k++ {
		tab[nLow+k] = borders[k]
	}
	nrLim := nLow + f.numPatches - 1
	sort.Ints(tab[:nrLim+1])
	remove := func(i int) {
		copy(tab[i:nrLim+1], tab[i+1:nrLim+1])
		nrLim--
	}
	for k := 1; k <= nrLim; {
		// All entries are >= kx >= k0 > 0, so the ratio is defined.
		nOct := math.Log2(float64(tab[k]) / float64(tab[k-1]))
		if nOct*limBands >= 0.49 {
			k++
			continue
		}
		switch {
		case tab[k] == tab[k-1] || !isBorder(tab[k]):
			remove(k)
		case !isBorder(tab[k-1]):
			remove(k - 1)
		default:
			k++
		}
	}
	f.nL = nrLim
	copy(f.fLim[:], tab[:nrLim+1])
}
