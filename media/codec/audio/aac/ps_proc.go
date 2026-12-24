// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import "math"

// Parametric stereo synthesis (ISO/IEC 14496-3 8.6.4) in the QMF domain
// of the SBR tool (Annex 8.A): hybrid analysis of the lowest QMF bands
// (8.6.4.3), decorrelation with transient attenuation (8.6.4.5), mixing
// (8.6.4.6) and hybrid synthesis (8.6.4.7). The unrestricted tool is
// implemented: 20 and 34 stereo band configurations, IPD/OPD and both
// mixing procedures.

const (
	psMaxBands = 91 // NR_BANDS of the 34 band configuration
	psSlots    = sbrCols
)

// psConfig holds the constants of one stereo band configuration
// (8.6.4.5.1) and its hybrid filterbank (Table 8.36).
type psConfig struct {
	nParBands   int // NR_PAR_BANDS
	nBands      int // NR_BANDS
	decayCutoff int
	nAllpass    int
	shortDelay  int
	nHybrid     int // hybrid (sub-QMF) bands
	qmfSplit    int // QMF bands that are split
	qmfOffset   int // hybrid band of QMF band q >= qmfSplit is q + qmfOffset
	kToB        []int8
	conj        [psMaxBands]bool // starred entries of Tables 8.48/8.49
	hybSrc      [32]int          // source QMF band of each hybrid band
	hybFilt     [32][13]complex64
	phiFract    [50]complex64
	qFract      [50][3]complex64
	decay       [50]float32 // a(m) is multiplied in per link
}

var psCfg20, psCfg34 psConfig

// Table 8.39 (filter coefficients and delays of the all-pass links),
// Table 8.42 (q(m)) and Table 8.43 (peak decay factor).
var (
	psLinkA     = [3]float32{0.65143905753106, 0.56471812200776, 0.48954165955695}
	psLinkD     = [3]int{3, 4, 5}
	psLinkQ     = [3]float64{0.43, 0.75, 0.347}
	psPeakDecay = float32(0.76592833836465)
)

// Tables 8.37 and 8.38: hybrid prototype filters.
var (
	psProtoG0_20 = [13]float64{0.00746082949812, 0.02270420949825, 0.04546865930473, 0.07266113929591,
		0.09885108575264, 0.11793710567217, 0.125, 0.11793710567217, 0.09885108575264,
		0.07266113929591, 0.04546865930473, 0.02270420949825, 0.00746082949812}
	psProtoG12_20 = [13]float64{0, 0.01899487526049, 0, -0.07293139167538, 0, 0.30596630545168, 0.5,
		0.30596630545168, 0, -0.07293139167538, 0, 0.01899487526049, 0}
	psProtoG0_34 = [13]float64{0.04081179924692, 0.03812810994926, 0.05144908135699, 0.06399831151592,
		0.07428313801106, 0.08100347892914, 0.08333333333333, 0.08100347892914, 0.07428313801106,
		0.06399831151592, 0.05144908135699, 0.03812810994926, 0.04081179924692}
	psProtoG1_34 = [13]float64{0.01565675600122, 0.03752716391991, 0.05417891378782, 0.08417044116767,
		0.10307344158036, 0.12222452249753, 0.12500000000000, 0.12222452249753, 0.10307344158036,
		0.08417044116767, 0.05417891378782, 0.03752716391991, 0.01565675600122}
	psProtoG234_34 = [13]float64{-0.05908211155639, -0.04871498374946, 0, 0.07778723915851,
		0.16486303567403, 0.23279856662996, 0.25000000000000, 0.23279856662996, 0.16486303567403,
		0.07778723915851, 0, -0.04871498374946, -0.05908211155639}
)

// Tables 8.40 and 8.41: f_center of the hybrid bands; the remaining
// all-pass bands use k + 1/2 - 7 (20 bands) or k + 1/2 - 27 (34 bands).
var (
	psFCenter20 = [10]float64{-3. / 8, -1. / 8, 1. / 8, 3. / 8, 5. / 8, 7. / 8, 5. / 4, 7. / 4, 9. / 4, 11. / 4}
	psFCenter34 = [32]float64{1. / 12, 3. / 12, 5. / 12, 7. / 12, 9. / 12, 11. / 12, 13. / 12, 15. / 12,
		17. / 12, -5. / 12, -3. / 12, -1. / 12, 17. / 8, 19. / 8, 5. / 8, 7. / 8, 9. / 8, 11. / 8, 13. / 8,
		15. / 8, 9. / 4, 11. / 4, 13. / 4, 7. / 4, 17. / 4, 11. / 4, 13. / 4, 15. / 4, 17. / 4, 19. / 4,
		21. / 4, 15. / 4}
)

// typeA returns the complex hybrid filter G_q of Q sub-subbands
// (8.6.4.3): g[n] exp(j 2 pi/Q (q+1/2)(n-6)).
func typeA(g *[13]float64, q, Q int) (h [13]complex64) {
	for n := range h {
		a := 2 * math.Pi / float64(Q) * (float64(q) + 0.5) * float64(n-6)
		h[n] = complex(float32(g[n]*math.Cos(a)), float32(g[n]*math.Sin(a)))
	}
	return
}

// typeB returns the real hybrid filter g[n] cos(2 pi/Q q (n-6)).
func typeB(g *[13]float64, q, Q int) (h [13]complex64) {
	for n := range h {
		a := 2 * math.Pi / float64(Q) * float64(q) * float64(n-6)
		h[n] = complex(float32(g[n]*math.Cos(a)), 0)
	}
	return
}

func addFilt(a, b [13]complex64) (h [13]complex64) {
	for n := range h {
		h[n] = a[n] + b[n]
	}
	return
}

func init() {
	c := &psCfg20
	*c = psConfig{nParBands: 20, nBands: 71, decayCutoff: 10, nAllpass: 30, shortDelay: 42,
		nHybrid: 10, qmfSplit: 3, qmfOffset: 7, kToB: psKToI20[:]}
	// Figure 8.20: QMF band 0 into 8 (s4 = G2+G5, s5 = G3+G4), bands 1
	// and 2 into 2 (band 1 reversed).
	g := &psProtoG0_20
	c.hybFilt[0], c.hybFilt[1] = typeA(g, 6, 8), typeA(g, 7, 8)
	c.hybFilt[2], c.hybFilt[3] = typeA(g, 0, 8), typeA(g, 1, 8)
	c.hybFilt[4] = addFilt(typeA(g, 2, 8), typeA(g, 5, 8))
	c.hybFilt[5] = addFilt(typeA(g, 3, 8), typeA(g, 4, 8))
	c.hybFilt[6], c.hybFilt[7] = typeB(&psProtoG12_20, 1, 2), typeB(&psProtoG12_20, 0, 2)
	c.hybFilt[8], c.hybFilt[9] = typeB(&psProtoG12_20, 0, 2), typeB(&psProtoG12_20, 1, 2)
	c.hybSrc = [32]int{0, 0, 0, 0, 0, 0, 1, 1, 2, 2}
	c.conj[0], c.conj[1] = true, true
	for k := 0; k < c.nAllpass; k++ {
		fc := float64(k) + 0.5 - 7
		if k < 10 {
			fc = psFCenter20[k]
		}
		c.setAllpass(k, fc)
	}

	c = &psCfg34
	*c = psConfig{nParBands: 34, nBands: 91, decayCutoff: 32, nAllpass: 50, shortDelay: 62,
		nHybrid: 32, qmfSplit: 5, qmfOffset: 27, kToB: psKToI34[:]}
	// Figure 8.22: QMF band 0 into 12, band 1 into 8, bands 2..4 into 4.
	k := 0
	for q := 0; q < 12; q++ {
		c.hybFilt[k], c.hybSrc[k] = typeA(&psProtoG0_34, q, 12), 0
		k++
	}
	for q := 0; q < 8; q++ {
		c.hybFilt[k], c.hybSrc[k] = typeA(&psProtoG1_34, q, 8), 1
		k++
	}
	for band := 2; band < 5; band++ {
		for q := 0; q < 4; q++ {
			c.hybFilt[k], c.hybSrc[k] = typeA(&psProtoG234_34, q, 4), band
			k++
		}
	}
	c.conj[9], c.conj[10], c.conj[11] = true, true, true
	for k := 0; k < c.nAllpass; k++ {
		fc := float64(k) + 0.5 - 27
		if k < 32 {
			fc = psFCenter34[k]
		}
		c.setAllpass(k, fc)
	}
}

// setAllpass computes the fractional delays and the decay slope of
// all-pass band k (8.6.4.5.2).
func (c *psConfig) setAllpass(k int, fc float64) {
	c.phiFract[k] = cis(-math.Pi * 0.39 * fc)
	for m := 0; m < 3; m++ {
		c.qFract[k][m] = cis(-math.Pi * psLinkQ[m] * fc)
	}
	g := float32(1)
	if k > c.decayCutoff {
		g = max(0, 1-0.05*float32(k-c.decayCutoff))
	}
	c.decay[k] = g
}

// qmfBand returns the QMF band of hybrid band k.
func (c *psConfig) qmfBand(k int) int {
	if k < c.nHybrid {
		return c.hybSrc[k]
	}
	return k - c.qmfOffset
}

// psState is the PS tool of one element.
type psState struct {
	cur     psParams
	hdrSeen bool // a ps_data() header has been read
	started bool // stereo output may start (8.6.5.1)
	valid   bool // cur holds this frame's decoded element
	lastIID [psMaxPar]int
	lastICC [psMaxPar]int
	lastIPD [psMaxPhas]int
	lastOPD [psMaxPhas]int

	cfg     *psConfig
	prevPS  bool                     // the previous frame had ps_data()
	hist    [5][6]complex64          // last 6 subsamples of QMF bands 0..4
	hPrev   [4][psMaxPar]complex64   // h11, h12, h21, h22 at the end of the previous frame
	phHist  [2][2][psMaxPhas]float64 // [ipd/opd][age] previous phases
	hEnv    [psMaxEnv][4][psMaxPar]complex64
	in      [5][psSlots + 12]complex64 // hybrid analysis input
	dl2     [psMaxBands][2]complex64   // z^-2 of the all-pass bands
	link    [psMaxBands][3][5]complex64
	long    [psMaxBands][14]complex64 // delay lines of the other bands
	pos2    int
	posLink [3]int
	posLong int
	peak    [psMaxPar]float32
	pSmooth [psMaxPar]float32
	dSmooth [psMaxPar]float32
	s, d    [psMaxBands]complex64
}

func newPSState() *psState {
	s := &psState{}
	s.reset()
	return s
}

// reset clears all PS state (Reset of the tool).
func (s *psState) reset() {
	*s = psState{cfg: &psCfg20}
	s.initH()
}

// initH sets the mixing matrix "of the previous frame" for the first
// stereo frame (8.6.4.6.4 initialises H(k, n_-1) to zero). The value used
// is the one of the default parameters (all indices zero: IID 0 dB, ICC
// 1), h11 = h12 = 1 and h21 = h22 = 0, which is also what the mono output
// before the start of stereo decoding corresponds to; the conformance
// references switch to stereo without a fade from silence.
func (s *psState) initH() {
	for b := 0; b < psMaxPar; b++ {
		s.hPrev[0][b], s.hPrev[1][b] = 1, 1
		s.hPrev[2][b], s.hPrev[3][b] = 0, 0
	}
}

// resetDecorrelator clears the decorrelator and transient detector state
// of hybrid bands k >= from.
func (s *psState) resetDecorrelator(from int) {
	for k := from; k < psMaxBands; k++ {
		s.dl2[k] = [2]complex64{}
		s.link[k] = [3][5]complex64{}
		s.long[k] = [14]complex64{}
	}
	if from == 0 {
		s.peak = [psMaxPar]float32{}
		s.pSmooth = [psMaxPar]float32{}
		s.dSmooth = [psMaxPar]float32{}
	}
}

// feed keeps the hybrid history current while PS is not running.
func (s *psState) feed(x *[sbrCols][64]complex64, _ *[6][5]complex64) {
	for q := 0; q < 5; q++ {
		for i := 0; i < 6; i++ {
			s.hist[q][i] = x[sbrCols-6+i][q]
		}
	}
	s.prevPS = false
}

// psMap20to34 is Table 8.45 (34 bands from 20): each entry lists one or
// two source indices that are averaged.
var psMap20to34 = [34][2]int8{
	{0, 0}, {0, 1}, {1, 1}, {2, 2}, {2, 3}, {3, 3}, {4, 4}, {4, 4}, {5, 5}, {5, 5},
	{6, 6}, {7, 7}, {8, 8}, {8, 8}, {9, 9}, {9, 9}, {10, 10}, {11, 11}, {12, 12}, {13, 13},
	{14, 14}, {14, 14}, {15, 15}, {15, 15}, {16, 16}, {16, 16}, {17, 17}, {17, 17}, {18, 18}, {18, 18},
	{18, 18}, {18, 18}, {19, 19}, {19, 19},
}

// mapIndex maps the parameter indices src to the grid of len(dst)
// bands (Table 8.45): 10 to 20 duplicates every index, 20 to 34 averages
// with C integer division, and 10 to 34 goes through 20. The IPD/OPD
// grids (5, 11 and 17 bands) are the same mappings truncated; bands
// without a transmitted parameter get index 0.
func mapIndex(src []int, dst []int) {
	n, m := len(src), len(dst)
	get := func(i int) int {
		if i < n {
			return src[i]
		}
		return 0
	}
	switch {
	case n == m:
		copy(dst, src)
	case m <= 20: // 10 to 20 (5 to 11)
		for b := range dst {
			dst[b] = get(b / 2)
		}
	default: // 10 or 20 to 34 (5 or 11 to 17)
		var mid [20]int
		for b := range mid {
			if n <= 10 {
				mid[b] = get(b / 2)
			} else {
				mid[b] = get(b)
			}
		}
		for b := range dst {
			e := psMap20to34[b]
			dst[b] = (mid[e[0]] + mid[e[1]]) / 2
		}
	}
}

// Quantisation grids: Tables 8.25, 8.26 (IID, dB) and 8.28 (ICC).
var (
	psIIDDefault = [15]float64{-25, -18, -14, -10, -7, -4, -2, 0, 2, 4, 7, 10, 14, 18, 25}
	psIIDFine    = [31]float64{-50, -45, -40, -35, -30, -25, -22, -19, -16, -13, -10, -8, -6, -4, -2,
		0, 2, 4, 6, 8, 10, 13, 16, 19, 22, 25, 30, 35, 40, 45, 50}
	psICCTab = [8]float64{1, 0.937, 0.84118, 0.60092, 0.36764, 0, -0.589, -1}
)

// mixMatrix computes h11, h12, h21, h22 of one stereo band (8.6.4.6.2).
func mixMatrix(iidDB, rho float64, rb bool) (h11, h12, h21, h22 float64) {
	c := math.Pow(10, iidDB/20)
	if !rb {
		c1 := math.Sqrt(2 / (1 + c*c))
		c2 := c * c1
		alpha := 0.5 * math.Acos(rho)
		beta := alpha * (c1 - c2) / math.Sqrt2
		return math.Cos(alpha+beta) * c2, math.Cos(beta-alpha) * c1,
			math.Sin(alpha+beta) * c2, math.Sin(beta-alpha) * c1
	}
	rho = math.Max(rho, 0.05)
	alpha := math.Pi / 4
	if c != 1 {
		alpha = 0.5 * math.Atan(2*c*rho/(c*c-1))
	}
	alpha -= math.Floor(alpha/(math.Pi/2)) * (math.Pi / 2)
	mu := 1 + (4*rho*rho-4)/((c+1/c)*(c+1/c))
	sm := math.Sqrt(math.Max(mu, 0))
	gamma := math.Atan(math.Sqrt((1 - sm) / (1 + sm)))
	return math.Sqrt2 * math.Cos(alpha) * math.Cos(gamma), math.Sqrt2 * math.Sin(alpha) * math.Cos(gamma),
		-math.Sqrt2 * math.Sin(alpha) * math.Sin(gamma), math.Sqrt2 * math.Cos(alpha) * math.Sin(gamma)
}

// envelopeH computes the mixing vectors h of envelope e of p for the
// current configuration, including the smoothed IPD/OPD phases
// (8.6.4.6.3).
func (s *psState) envelopeH(p *psParams, e int, h *[4][psMaxPar]complex64) {
	nb := s.cfg.nParBands
	var iid, icc [psMaxPar]int
	nIID, nICC := 20, 20
	if p.enableIID {
		nIID = p.nrIID()
	}
	if p.enableICC {
		nICC = p.nrICC()
	}
	mapIndex(p.iid[e][:nIID], iid[:nb])
	mapIndex(p.icc[e][:nICC], icc[:nb])
	fine := p.iidMode >= 3
	rb := p.iccMode >= 3
	for b := 0; b < nb; b++ {
		var db float64
		if fine {
			db = psIIDFine[min(max(iid[b]+15, 0), 30)]
		} else {
			db = psIIDDefault[min(max(iid[b]+7, 0), 14)]
		}
		h11, h12, h21, h22 := mixMatrix(db, psICCTab[min(max(icc[b], 0), 7)], rb)
		h[0][b] = complex(float32(h11), 0)
		h[1][b] = complex(float32(h12), 0)
		h[2][b] = complex(float32(h21), 0)
		h[3][b] = complex(float32(h22), 0)
	}
	// Phases: the IPD/OPD grid has 11 (17) bands for 20 (34) stereo
	// bands; higher bands have no phase.
	nPh := 11
	if nb == 34 {
		nPh = 17
	}
	var ipd, opd [psMaxPhas]int
	if p.enableIPDOPD {
		n := p.nrIPDOPD()
		mapIndex(p.ipd[e][:n], ipd[:nPh])
		mapIndex(p.opd[e][:n], opd[:nPh])
	}
	for b := 0; b < nPh; b++ {
		ip := float64(ipd[b]&7) * math.Pi / 4
		op := float64(opd[b]&7) * math.Pi / 4
		if p.enableIPDOPD {
			// Smoothing over the two previous parameter positions.
			ph := func(cur, p1, p2 float64) float64 {
				re := 0.25*math.Cos(p2) + 0.5*math.Cos(p1) + math.Cos(cur)
				im := 0.25*math.Sin(p2) + 0.5*math.Sin(p1) + math.Sin(cur)
				return math.Atan2(im, re)
			}
			phIPD := ph(ip, s.phHist[0][0][b], s.phHist[0][1][b])
			phOPD := ph(op, s.phHist[1][0][b], s.phHist[1][1][b])
			r1 := cis(phOPD)
			r2 := cis(phOPD - phIPD)
			h[0][b] *= r1
			h[2][b] *= r1
			h[1][b] *= r2
			h[3][b] *= r2
		}
		s.phHist[0][1][b], s.phHist[0][0][b] = s.phHist[0][0][b], ip
		s.phHist[1][1][b], s.phHist[1][0][b] = s.phHist[1][0][b], op
	}
}

// mapH maps the previous frame's h vectors between the 20 and 34 band
// configurations (Tables 8.45, 8.46).
func (s *psState) mapH(to34 bool) {
	var out [4][psMaxPar]complex64
	for i := 0; i < 4; i++ {
		h := &s.hPrev[i]
		if to34 {
			for b := 0; b < 34; b++ {
				e := psMap20to34[b]
				out[i][b] = (h[e[0]] + h[e[1]]) / 2
			}
		} else {
			o := &out[i]
			o[0] = (2*h[0] + h[1]) / 3
			o[1] = (h[1] + 2*h[2]) / 3
			o[2] = (2*h[3] + h[4]) / 3
			o[3] = (h[4] + 2*h[5]) / 3
			o[4] = (h[6] + h[7]) / 2
			o[5] = (h[8] + h[9]) / 2
			o[6] = h[10]
			o[7] = h[11]
			o[8] = (h[12] + h[13]) / 2
			o[9] = (h[14] + h[15]) / 2
			o[10] = h[16]
			o[11] = h[17]
			o[12] = h[18]
			o[13] = h[19]
			o[14] = (h[20] + h[21]) / 2
			o[15] = (h[22] + h[23]) / 2
			o[16] = (h[24] + h[25]) / 2
			o[17] = (h[26] + h[27]) / 2
			o[18] = (h[28] + h[29] + h[30] + h[31]) / 4
			o[19] = (h[32] + h[33]) / 2
		}
	}
	s.hPrev = out
}

// process renders the mono QMF signal x (32 subsamples) as stereo: the
// left channel replaces x, the right one goes to xr. look holds the next
// 6 subsamples of QMF bands 0..4 (XLow look-ahead, 8.A.3); top is the
// first QMF band above the SBR range (kx + M).
func (s *psState) process(x *[sbrCols][64]complex64, look *[6][5]complex64, xr *[sbrCols][64]complex64, psFrame bool, top int) {
	p := &s.cur
	have := psFrame && s.valid
	// Stereo band configuration (8.6.4.6.1, Table 8.44).
	cfg := s.cfg
	if have && (p.enableIID || p.enableICC) {
		nIID, nICC := 20, 20
		if p.enableIID {
			nIID = p.nrIID()
		}
		if p.enableICC {
			nICC = p.nrICC()
		}
		cfg = &psCfg20
		if nIID == 34 || nICC == 34 {
			cfg = &psCfg34
		}
	}
	if cfg != s.cfg {
		// Table 8.47: map h, reset the decorrelator and the phase history.
		s.cfg = cfg
		s.mapH(cfg == &psCfg34)
		s.resetDecorrelator(0)
		s.phHist = [2][2][psMaxPhas]float64{}
	}
	if !s.prevPS {
		s.resetDecorrelator(0)
	} else {
		s.resetDecorrelator(min(top+cfg.qmfOffset, psMaxBands))
	}
	s.prevPS = have

	// Mixing vectors at the parameter positions.
	numEnv := 0
	if have {
		numEnv = p.numEnv
	}
	for e := 0; e < numEnv; e++ {
		s.envelopeH(p, e, &s.hEnv[e])
	}

	// Hybrid analysis input: 6 past, 32 current and 6 future subsamples.
	for q := 0; q < 5; q++ {
		in := &s.in[q]
		copy(in[:6], s.hist[q][:])
		for l := 0; l < sbrCols; l++ {
			in[6+l] = x[l][q]
		}
		for l := 0; l < 6; l++ {
			in[6+sbrCols+l] = look[l][q]
		}
		copy(s.hist[q][:], in[sbrCols:sbrCols+6])
	}

	nb := cfg.nBands
	var hCur [4][psMaxPar]complex64
	for n := 0; n < psSlots; n++ {
		// Mixing vectors for subsample n (8.6.4.6.4).
		s.interpH(&hCur, n, numEnv, p)
		row := &x[n]
		// Hybrid analysis (8.6.4.3).
		for k := 0; k < cfg.nHybrid; k++ {
			src := &s.in[cfg.hybSrc[k]]
			f := &cfg.hybFilt[k]
			var acc complex64
			for m := 0; m < 13; m++ {
				acc += f[m] * src[n+12-m]
			}
			s.s[k] = acc
		}
		for k := cfg.nHybrid; k < nb; k++ {
			s.s[k] = row[k-cfg.qmfOffset]
		}
		s.decorrelate(cfg, nb)
		// Mixing and hybrid synthesis (8.6.4.6.2, 8.6.4.7).
		var l, r [64]complex64
		for k := 0; k < nb; k++ {
			b := cfg.kToB[k]
			h11, h12, h21, h22 := hCur[0][b], hCur[1][b], hCur[2][b], hCur[3][b]
			if cfg.conj[k] {
				h11, h12, h21, h22 = cconj(h11), cconj(h12), cconj(h21), cconj(h22)
			}
			q := cfg.qmfBand(k)
			l[q] += h11*s.s[k] + h21*s.d[k]
			r[q] += h12*s.s[k] + h22*s.d[k]
		}
		copy(row[:], l[:])
		xr[n] = r
	}
	if numEnv > 0 {
		s.hPrev = s.hEnv[numEnv-1]
	}
}

func cconj(z complex64) complex64 { return complex(real(z), -imag(z)) }

// interpH sets h to the mixing vectors of subsample n: linear
// interpolation between parameter positions, from the previous frame's
// last vectors before the first position and constant after the last
// one (8.6.4.6.4). Without new parameters the previous vectors are held
// (8.6.4.6.5).
func (s *psState) interpH(h *[4][psMaxPar]complex64, n, numEnv int, p *psParams) {
	nb := s.cfg.nParBands
	if numEnv == 0 {
		*h = s.hPrev
		return
	}
	last := numEnv - 1
	if n > p.border[last] {
		*h = s.hEnv[last]
		return
	}
	e := 0
	for e < last && n > p.border[e] {
		e++
	}
	var a, b *[4][psMaxPar]complex64
	var n0, n1 int
	if e == 0 {
		// The previous frame's last parameter position is its subsample
		// numQMFSlots-1 (or earlier, with H held up to there), i.e.
		// position -1 of this frame.
		a, b, n0, n1 = &s.hPrev, &s.hEnv[0], -1, p.border[0]
	} else {
		a, b, n0, n1 = &s.hEnv[e-1], &s.hEnv[e], p.border[e-1], p.border[e]
	}
	if n1 <= n0 {
		*h = *b
		return
	}
	w := complex(float32(n-n0)/float32(n1-n0), 0)
	for i := 0; i < 4; i++ {
		for k := 0; k < nb; k++ {
			h[i][k] = a[i][k] + w*(b[i][k]-a[i][k])
		}
	}
}

// decorrelate computes d_k(n) from s_k(n) for one subsample: transient
// detection (8.6.4.5.3), all-pass or delay filtering (8.6.4.5.2) and
// transient attenuation (8.6.4.5.4).
func (s *psState) decorrelate(cfg *psConfig, nb int) {
	var pw [psMaxPar]float32
	for k := 0; k < nb; k++ {
		v := s.s[k]
		pw[cfg.kToB[k]] += real(v)*real(v) + imag(v)*imag(v)
	}
	var gt [psMaxPar]float32
	const aSmooth, gamma = 0.25, 1.5
	for i := 0; i < cfg.nParBands; i++ {
		pk := psPeakDecay * s.peak[i]
		if pk < pw[i] {
			pk = pw[i]
		}
		s.peak[i] = pk
		s.pSmooth[i] = aSmooth*pw[i] + (1-aSmooth)*s.pSmooth[i]
		s.dSmooth[i] = aSmooth*(pk-pw[i]) + (1-aSmooth)*s.dSmooth[i]
		gt[i] = 1
		if gamma*s.dSmooth[i] > s.pSmooth[i] {
			gt[i] = s.pSmooth[i] / (gamma * s.dSmooth[i])
		}
	}
	p2 := s.pos2
	for k := 0; k < cfg.nAllpass && k < nb; k++ {
		in := s.s[k]
		a := s.dl2[k][p2] * cfg.phiFract[k] // s(n-2)
		s.dl2[k][p2] = in
		for m := 0; m < 3; m++ {
			A := psLinkA[m] * cfg.decay[k]
			Q := cfg.qFract[k][m]
			buf := &s.link[k][m]
			wd := Q * buf[s.posLink[m]] // Q w(n-d)
			w := a + complex(A, 0)*wd
			a = wd - complex(A, 0)*w
			buf[s.posLink[m]] = w
		}
		s.d[k] = a * complex(gt[cfg.kToB[k]], 0)
	}
	pl := s.posLong
	for k := cfg.nAllpass; k < nb; k++ {
		in := s.s[k]
		var out complex64
		if k < cfg.shortDelay {
			out = s.long[k][pl]
			s.long[k][pl] = in
		} else {
			out = s.long[k][0]
			s.long[k][0] = in
		}
		s.d[k] = out * complex(gt[cfg.kToB[k]], 0)
	}
	s.pos2 = (p2 + 1) & 1
	for m := 0; m < 3; m++ {
		s.posLink[m]++
		if s.posLink[m] == psLinkD[m] {
			s.posLink[m] = 0
		}
	}
	s.posLong++
	if s.posLong == 14 {
		s.posLong = 0
	}
}
