package aac

import "math"

// Parametric Stereo (ISO/IEC 14496-3 8.6.4): renders the mono SBR
// signal of an HE-AAC v2 stream as stereo in the QMF domain.

const (
	psMaxEnv     = 5
	psMaxPar     = 34
	psMaxSSB     = 91
	psMaxAPBands = 50
	psSlots      = 32
	psMaxDelay   = 14
	psAPLinks    = 3
	psMaxAPDelay = 5
)

var (
	psVLC        [10]*vlc
	psHA, psHB   [46][8][4]float32
	psPdReSmooth [512]float32
	psPdImSmooth [512]float32
	psF20_0_8    [8][8][2]float32
	psF34_0_12   [12][8][2]float32
	psF34_1_8    [8][8][2]float32
	psF34_2_4    [4][8][2]float32
	psQFract     [2][50][3][2]float32
	psPhiFract   [2][50][2]float32
)

var psG1Q2 = [7]float32{0, 0.01899487526049, 0, -0.07293139167538, 0, 0.30596630545168, 0.5}

const (
	huffIIDDf1 = iota
	huffIIDDt1
	huffIIDDf0
	huffIIDDt0
	huffICCDf
	huffICCDt
	huffIPDDf
	huffIPDDt
	huffOPDDf
	huffOPDDt
)

var (
	psNumEnvTab   = [2][4]int{{0, 1, 2, 4}, {1, 2, 3, 4}}
	psNrIIDICCPar = [6]int{10, 20, 34, 10, 20, 34}
	psNrIPDOPDPar = [6]int{5, 11, 17, 5, 11, 17}
	psHuffIID     = [4]int{huffIIDDf0, huffIIDDf1, huffIIDDt0, huffIIDDt1}
	psNrParBands  = [2]int{20, 34}
	psNrIPDBands  = [2]int{11, 17}
	psNrBands     = [2]int{71, 91}
	psDecayCutoff = [2]int{10, 32}
	psNrAPBands   = [2]int{30, 50}
	psShortDelay  = [2]int{42, 62}
)

func initPSTables() {
	tab := psHuffTab[:]
	for i := range psVLC {
		n := psHuffSizes[i]
		root := uint(9)
		if i > 5 {
			root = 5
		}
		psVLC[i] = buildVLC(root, codesFromLengths(tab[:2*n], psHuffOffsets[i]))
		tab = tab[2*n:]
	}
	ipdSin := [8]float64{0, math.Sqrt2 / 2, 1, math.Sqrt2 / 2, 0, -math.Sqrt2 / 2, -1, -math.Sqrt2 / 2}
	ipdCos := [8]float64{1, math.Sqrt2 / 2, 0, -math.Sqrt2 / 2, -1, -math.Sqrt2 / 2, 0, math.Sqrt2 / 2}
	for p0 := 0; p0 < 8; p0++ {
		for p1 := 0; p1 < 8; p1++ {
			for p2 := 0; p2 < 8; p2++ {
				re := 0.25*ipdCos[p0] + 0.5*ipdCos[p1] + ipdCos[p2]
				im := 0.25*ipdSin[p0] + 0.5*ipdSin[p1] + ipdSin[p2]
				mag := 1 / math.Hypot(im, re)
				psPdReSmooth[p0*64+p1*8+p2] = float32(re * mag)
				psPdImSmooth[p0*64+p1*8+p2] = float32(im * mag)
			}
		}
	}
	iidDequant := [46]float64{
		0.05623413251903, 0.12589254117942, 0.19952623149689, 0.31622776601684,
		0.44668359215096, 0.63095734448019, 0.79432823472428, 1,
		1.25892541179417, 1.58489319246111, 2.23872113856834, 3.16227766016838,
		5.01187233627272, 7.94328234724282, 17.7827941003892,
		0.00316227766017, 0.00562341325190, 0.01, 0.01778279410039,
		0.03162277660168, 0.05623413251903, 0.07943282347243, 0.11220184543020,
		0.15848931924611, 0.22387211385683, 0.31622776601684, 0.39810717055350,
		0.50118723362727, 0.63095734448019, 0.79432823472428, 1,
		1.25892541179417, 1.58489319246111, 1.99526231496888, 2.51188643150958,
		3.16227766016838, 4.46683592150963, 6.30957344480193, 8.91250938133745,
		12.5892541179417, 17.7827941003892, 31.6227766016838, 56.2341325190349,
		100, 177.827941003892, 316.227766016837,
	}
	iccInvQ := [8]float64{1, 0.937, 0.84118, 0.60092, 0.36764, 0, -0.589, -1}
	acosICC := [8]float64{0, 0.35685527, 0.57133466, 0.92614472, 1.1943263, math.Pi / 2, 2.2006171, math.Pi}
	for iid := 0; iid < 46; iid++ {
		c := iidDequant[iid]
		c1 := math.Sqrt2 / math.Sqrt(1+c*c)
		c2 := c * c1
		for icc := 0; icc < 8; icc++ {
			alpha := 0.5 * acosICC[icc]
			beta := alpha * (c1 - c2) * (math.Sqrt2 / 2)
			psHA[iid][icc] = [4]float32{
				float32(c2 * math.Cos(beta+alpha)), float32(c1 * math.Cos(beta-alpha)),
				float32(c2 * math.Sin(beta+alpha)), float32(c1 * math.Sin(beta-alpha)),
			}
			rho := math.Max(iccInvQ[icc], 0.05)
			a := 0.5 * math.Atan2(2*c*rho, c*c-1)
			mu := c + 1/c
			mu = math.Sqrt(1 + (4*rho*rho-4)/(mu*mu))
			gamma := math.Atan(math.Sqrt((1 - mu) / (1 + mu)))
			if a < 0 {
				a += math.Pi / 2
			}
			psHB[iid][icc] = [4]float32{
				float32(math.Sqrt2 * math.Cos(a) * math.Cos(gamma)),
				float32(math.Sqrt2 * math.Sin(a) * math.Cos(gamma)),
				float32(-math.Sqrt2 * math.Sin(a) * math.Sin(gamma)),
				float32(math.Sqrt2 * math.Cos(a) * math.Sin(gamma)),
			}
		}
	}
	fCenter20 := []int{-3, -1, 1, 3, 5, 7, 10, 14, 18, 22}
	fCenter34 := []int{2, 6, 10, 14, 18, 22, 26, 30, 34, -10, -6, -2, 51, 57, 15, 21, 27, 33, 39, 45, 54, 66, 78, 42, 102, 66, 78, 90, 102, 114, 126, 90}
	links := [3]float64{0.43, 0.75, 0.347}
	const gainDelay = 0.39
	for is34 := 0; is34 < 2; is34++ {
		for k := 0; k < psNrAPBands[is34]; k++ {
			var fc float64
			if is34 == 0 {
				if k < len(fCenter20) {
					fc = float64(fCenter20[k]) * 0.125
				} else {
					fc = float64(k) - 6.5
				}
			} else {
				if k < len(fCenter34) {
					fc = float64(fCenter34[k]) / 24
				} else {
					fc = float64(k) - 26.5
				}
			}
			for m := 0; m < psAPLinks; m++ {
				th := -math.Pi * links[m] * fc
				psQFract[is34][k][m] = [2]float32{float32(math.Cos(th)), float32(math.Sin(th))}
			}
			th := -math.Pi * gainDelay * fc
			psPhiFract[is34][k] = [2]float32{float32(math.Cos(th)), float32(math.Sin(th))}
		}
	}
	g0Q8 := []float64{0.00746082949812, 0.02270420949825, 0.04546865930473, 0.07266113929591, 0.09885108575264, 0.11793710567217, 0.125}
	g0Q12 := []float64{0.04081179924692, 0.03812810994926, 0.05144908135699, 0.06399831151592, 0.07428313801106, 0.08100347892914, 0.08333333333333}
	g1Q8 := []float64{0.01565675600122, 0.03752716391991, 0.05417891378782, 0.08417044116767, 0.10307344158036, 0.12222452249753, 0.125}
	g2Q4 := []float64{-0.05908211155639, -0.04871498374946, 0.0, 0.07778723915851, 0.16486303567403, 0.23279856662996, 0.25}
	makeFilters(psF20_0_8[:], g0Q8)
	makeFilters(psF34_0_12[:], g0Q12)
	makeFilters(psF34_1_8[:], g1Q8)
	makeFilters(psF34_2_4[:], g2Q4)
}

func makeFilters(f [][8][2]float32, proto []float64) {
	bands := len(f)
	for q := 0; q < bands; q++ {
		for n := 0; n < 7; n++ {
			th := 2 * math.Pi * (float64(q) + 0.5) * float64(n-6) / float64(bands)
			f[q][n] = [2]float32{float32(proto[n] * math.Cos(th)), float32(proto[n] * -math.Sin(th))}
		}
	}
}

type psDecoder struct {
	start         bool
	enableIID     bool
	iidQuant      int
	nrIIDPar      int
	nrIPDOPDPar   int
	enableICC     bool
	iccMode       int
	nrICCPar      int
	enableExt     bool
	frameClass    int
	numEnvOld     int
	numEnv        int
	enableIPDOPD  bool
	border        [psMaxEnv + 2]int
	iid, icc      [psMaxEnv + 1][psMaxPar]int8
	ipd, opd      [psMaxEnv + 1][psMaxPar]int8
	is34, is34Old bool

	inBuf                                          [5][44][2]float32
	delay                                          [psMaxSSB][psSlots + psMaxDelay][2]float32
	apDelay                                        [psMaxAPBands][psAPLinks][psSlots + psMaxAPDelay][2]float32
	peakDecayNrg, powerSmooth, peakDecayDiffSmooth [34]float32
	h11, h12, h21, h22                             [2][psMaxEnv + 1][psMaxPar]float32
	lbuf, rbuf                                     [psMaxSSB][32][2]float32
	opdHist, ipdHist                               [psMaxPar]int8
	power, transGain                               [34][psSlots]float32
}

// psDebug, when set by tests, is called for every PS header.
var psDebug func(*psDecoder)

func newPSDecoder() *psDecoder { return &psDecoder{} }

func (p *psDecoder) resetState() {
	*p = psDecoder{}
}

func (p *psDecoder) clearPars() {
	p.iid = [psMaxEnv + 1][psMaxPar]int8{}
	p.icc = [psMaxEnv + 1][psMaxPar]int8{}
	p.ipd = [psMaxEnv + 1][psMaxPar]int8{}
	p.opd = [psMaxEnv + 1][psMaxPar]int8{}
}

// read parses ps_data() from at most left bits and returns the bits
// consumed (all of them on error, with PS disabled).
func (p *psDecoder) read(rr *bitReader, left int) int {
	r := *rr
	startPos := r.pos
	fail := func() int {
		p.start = false
		p.clearPars()
		rr.skip(left)
		return left
	}
	header := r.bit()
	if header {
		p.enableIID = r.bit()
		if p.enableIID {
			mode := r.readInt(3)
			if mode > 5 {
				return fail()
			}
			p.nrIIDPar = psNrIIDICCPar[mode]
			p.iidQuant = 0
			if mode > 2 {
				p.iidQuant = 1
			}
			p.nrIPDOPDPar = psNrIPDOPDPar[mode]
		}
		p.enableICC = r.bit()
		if p.enableICC {
			p.iccMode = r.readInt(3)
			if p.iccMode > 5 {
				return fail()
			}
			p.nrICCPar = psNrIIDICCPar[p.iccMode]
		}
		p.enableExt = r.bit()
	}
	p.frameClass = r.readInt(1)
	p.numEnvOld = p.numEnv
	p.numEnv = psNumEnvTab[p.frameClass][r.read(2)]
	p.border[0] = -1
	if p.frameClass != 0 {
		for e := 1; e <= p.numEnv; e++ {
			p.border[e] = r.readInt(5)
			if p.border[e] < p.border[e-1] {
				return fail()
			}
		}
	} else {
		shift := [5]uint{0, 0, 1, 0, 2}[p.numEnv]
		for e := 1; e <= p.numEnv; e++ {
			p.border[e] = (e*psSlots)>>shift - 1
		}
	}
	if p.enableIID {
		for e := 0; e < p.numEnv; e++ {
			dt := r.flag()
			if !p.readPar(&r, &p.iid, p.nrIIDPar, psHuffIID[2*dt+p.iidQuant], e, dt != 0, 0, int8(7+8*p.iidQuant), false) {
				return fail()
			}
		}
	} else {
		p.iid = [psMaxEnv + 1][psMaxPar]int8{}
	}
	if p.enableICC {
		for e := 0; e < p.numEnv; e++ {
			dt := r.flag()
			t := huffICCDf
			if dt != 0 {
				t = huffICCDt
			}
			if !p.readPar(&r, &p.icc, p.nrICCPar, t, e, dt != 0, 0, 7, true) {
				return fail()
			}
		}
	} else {
		p.icc = [psMaxEnv + 1][psMaxPar]int8{}
	}
	if p.enableExt {
		cnt := r.readInt(4)
		if cnt == 15 {
			cnt += r.readInt(8)
		}
		cnt *= 8
		for cnt > 7 && !r.overrun() {
			id := r.readInt(2)
			used := 0
			if id == 0 {
				pos := r.pos
				p.enableIPDOPD = r.bit()
				if p.enableIPDOPD {
					for e := 0; e < p.numEnv; e++ {
						dt := r.flag()
						t := huffIPDDf
						if dt != 0 {
							t = huffIPDDt
						}
						p.readPar(&r, &p.ipd, p.nrIPDOPDPar, t, e, dt != 0, 7, 0, false)
						dt = r.flag()
						t = huffOPDDf
						if dt != 0 {
							t = huffOPDDt
						}
						p.readPar(&r, &p.opd, p.nrIPDOPDPar, t, e, dt != 0, 7, 0, false)
					}
				}
				r.read(1)
				used = r.pos - pos
			}
			cnt -= 2 + used
		}
		if cnt < 0 {
			return fail()
		}
		r.skip(cnt)
	}
	// Fix up envelopes: the last border must reach the frame end.
	if p.numEnv == 0 || p.border[p.numEnv] < psSlots-1 {
		src := p.numEnvOld - 1
		if p.numEnv != 0 {
			src = p.numEnv - 1
		}
		if src >= 0 && src != p.numEnv {
			if p.enableIID {
				p.iid[p.numEnv] = p.iid[src]
			}
			if p.enableICC {
				p.icc[p.numEnv] = p.icc[src]
			}
			if p.enableIPDOPD {
				p.ipd[p.numEnv] = p.ipd[src]
				p.opd[p.numEnv] = p.opd[src]
			}
		}
		lim := int8(7 + 8*p.iidQuant)
		if p.enableIID {
			for b := 0; b < p.nrIIDPar; b++ {
				if v := p.iid[p.numEnv][b]; v > lim || v < -lim {
					return fail()
				}
			}
		}
		if p.enableICC {
			for b := 0; b < p.nrICCPar; b++ {
				if v := p.icc[p.numEnv][b]; v < 0 || v > 7 {
					return fail()
				}
			}
		}
		p.numEnv++
		p.border[p.numEnv] = psSlots - 1
	}
	p.is34Old = p.is34
	if p.enableIID || p.enableICC {
		p.is34 = (p.enableIID && p.nrIIDPar == 34) || (p.enableICC && p.nrICCPar == 34)
	}
	if !p.enableIPDOPD {
		p.ipd = [psMaxEnv + 1][psMaxPar]int8{}
		p.opd = [psMaxEnv + 1][psMaxPar]int8{}
	}
	if header {
		p.start = true
		if psDebug != nil {
			psDebug(p)
		}
	}
	used := r.pos - startPos
	if used > left || r.overrun() {
		return fail()
	}
	rr.pos = r.pos
	return used
}

// readPar decodes one envelope of IID/ICC/IPD/OPD parameters.
func (p *psDecoder) readPar(r *bitReader, par *[psMaxEnv + 1][psMaxPar]int8, num, table, e int, dt bool, mask int, lim int8, unsigned bool) bool {
	v := psVLC[table]
	if dt {
		prev := e - 1
		if e == 0 {
			prev = p.numEnvOld - 1
		}
		if prev < 0 {
			prev = 0
		}
		for b := 0; b < num; b++ {
			d, ok := v.decode(r)
			if !ok {
				return false
			}
			val := int(par[prev][b]) + d
			if mask != 0 {
				val &= mask
			}
			par[e][b] = int8(val)
			if !parOK(val, lim, unsigned, mask) {
				return false
			}
		}
		return true
	}
	val := 0
	for b := 0; b < num; b++ {
		d, ok := v.decode(r)
		if !ok {
			return false
		}
		val += d
		if mask != 0 {
			val &= mask
		}
		par[e][b] = int8(val)
		if !parOK(val, lim, unsigned, mask) {
			return false
		}
	}
	return true
}

func parOK(v int, lim int8, unsigned bool, mask int) bool {
	if mask != 0 {
		return true
	}
	if unsigned {
		return v >= 0 && v <= int(lim)
	}
	return v >= -int(lim) && v <= int(lim)
}

// apply renders l (mono input, also the left output) and r (right
// output) in the QMF domain; top is the highest used QMF band.
func (p *psDecoder) apply(l, r *[38][64][2]float32, top int) {
	is34 := 0
	if p.is34 {
		is34 = 1
	}
	top += psNrBands[is34] - 64
	if top < 0 {
		top = 0
	}
	for k := top; k < psNrBands[is34]; k++ {
		p.delay[k] = [psSlots + psMaxDelay][2]float32{}
	}
	for k := top; k < psNrAPBands[is34]; k++ {
		p.apDelay[k] = [psAPLinks][psSlots + psMaxAPDelay][2]float32{}
	}
	p.hybridAnalysis(l, is34)
	p.decorrelate(is34)
	p.stereoProcessing(is34)
	p.hybridSynthesis(l, &p.lbuf, is34)
	p.hybridSynthesis(r, &p.rbuf, is34)
}

// hybridFilter computes the n complex sub-subband outputs of one QMF band
// at one time slot (in points at 13 consecutive samples).
func hybridFilter(dst [][2]float32, in [][2]float32, filter [][8][2]float32) {
	var inre0, inre1, inim0, inim1 [6]float32
	for j := 0; j < 6; j++ {
		inre0[j] = in[j][0] + in[12-j][0]
		inre1[j] = in[j][1] - in[12-j][1]
		inim0[j] = in[j][1] + in[12-j][1]
		inim1[j] = in[j][0] - in[12-j][0]
	}
	for i := range dst {
		f := &filter[i]
		sr := f[6][0] * in[6][0]
		si := f[6][0] * in[6][1]
		for j := 0; j < 6; j++ {
			sr += f[j][0]*inre0[j] - f[j][1]*inre1[j]
			si += f[j][0]*inim0[j] + f[j][1]*inim1[j]
		}
		dst[i] = [2]float32{sr, si}
	}
}

func (p *psDecoder) hybridAnalysis(L *[38][64][2]float32, is34 int) {
	for i := 0; i < 5; i++ {
		for j := 0; j < 38; j++ {
			p.inBuf[i][j+6] = L[j][i]
		}
	}
	out := &p.lbuf
	var tmp [12][2]float32
	if is34 == 1 {
		type sub struct {
			band   int
			first  int
			filter [][8][2]float32
		}
		subs := [5]sub{{0, 0, psF34_0_12[:]}, {1, 12, psF34_1_8[:]}, {2, 20, psF34_2_4[:]}, {3, 24, psF34_2_4[:]}, {4, 28, psF34_2_4[:]}}
		for _, s := range subs {
			n := len(s.filter)
			for i := 0; i < 32; i++ {
				hybridFilter(tmp[:n], p.inBuf[s.band][i:i+13], s.filter)
				for q := 0; q < n; q++ {
					out[s.first+q][i] = tmp[q]
				}
			}
		}
		for k := 5; k < 64; k++ {
			for j := 0; j < 32; j++ {
				out[k+27][j] = L[j][k]
			}
		}
	} else {
		for i := 0; i < 32; i++ {
			hybridFilter(tmp[:8], p.inBuf[0][i:i+13], psF20_0_8[:])
			out[0][i] = tmp[6]
			out[1][i] = tmp[7]
			out[2][i] = tmp[0]
			out[3][i] = tmp[1]
			out[4][i] = [2]float32{tmp[2][0] + tmp[5][0], tmp[2][1] + tmp[5][1]}
			out[5][i] = [2]float32{tmp[3][0] + tmp[4][0], tmp[3][1] + tmp[4][1]}
		}
		hybrid2(p.inBuf[1][:], out[6:8], true)
		hybrid2(p.inBuf[2][:], out[8:10], false)
		for k := 3; k < 64; k++ {
			for j := 0; j < 32; j++ {
				out[k+7][j] = L[j][k]
			}
		}
	}
	for i := 0; i < 5; i++ {
		copy(p.inBuf[i][:6], p.inBuf[i][32:38])
	}
}

// hybrid2 splits one band into two with the real symmetric filter g1_Q2.
func hybrid2(in [][2]float32, out [][32][2]float32, reverse bool) {
	f := &psG1Q2
	a, b := 0, 1
	if reverse {
		a, b = 1, 0
	}
	for i := 0; i < 32; i++ {
		x := in[i:]
		reIn := f[6] * x[6][0]
		imIn := f[6] * x[6][1]
		var reOp, imOp float32
		for j := 0; j < 6; j += 2 {
			reOp += f[j+1] * (x[j+1][0] + x[12-j-1][0])
			imOp += f[j+1] * (x[j+1][1] + x[12-j-1][1])
		}
		out[a][i] = [2]float32{reIn + reOp, imIn + imOp}
		out[b][i] = [2]float32{reIn - reOp, imIn - imOp}
	}
}

func (p *psDecoder) hybridSynthesis(out *[38][64][2]float32, in *[psMaxSSB][32][2]float32, is34 int) {
	if is34 == 1 {
		for n := 0; n < 32; n++ {
			var o [5][2]float32
			for i := 0; i < 12; i++ {
				o[0][0] += in[i][n][0]
				o[0][1] += in[i][n][1]
			}
			for i := 0; i < 8; i++ {
				o[1][0] += in[12+i][n][0]
				o[1][1] += in[12+i][n][1]
			}
			for i := 0; i < 4; i++ {
				o[2][0] += in[20+i][n][0]
				o[2][1] += in[20+i][n][1]
				o[3][0] += in[24+i][n][0]
				o[3][1] += in[24+i][n][1]
				o[4][0] += in[28+i][n][0]
				o[4][1] += in[28+i][n][1]
			}
			copy(out[n][:5], o[:])
			for k := 5; k < 64; k++ {
				out[n][k] = in[k+27][n]
			}
		}
		return
	}
	for n := 0; n < 32; n++ {
		var o0, o1, o2 [2]float32
		for i := 0; i < 6; i++ {
			o0[0] += in[i][n][0]
			o0[1] += in[i][n][1]
		}
		o1 = [2]float32{in[6][n][0] + in[7][n][0], in[6][n][1] + in[7][n][1]}
		o2 = [2]float32{in[8][n][0] + in[9][n][0], in[8][n][1] + in[9][n][1]}
		out[n][0], out[n][1], out[n][2] = o0, o1, o2
		for k := 3; k < 64; k++ {
			out[n][k] = in[k+7][n]
		}
	}
}

func (p *psDecoder) decorrelate(is34 int) {
	kToI := psKToI20[:]
	if is34 == 1 {
		kToI = psKToI34[:]
	}
	const transientImpact = 1.5
	const aSmooth = 0.25
	const peakDecayFactor = 0.76592833836465
	const decaySlope = 0.05
	if p.is34 != p.is34Old {
		p.peakDecayNrg = [34]float32{}
		p.powerSmooth = [34]float32{}
		p.peakDecayDiffSmooth = [34]float32{}
		p.delay = [psMaxSSB][psSlots + psMaxDelay][2]float32{}
		p.apDelay = [psMaxAPBands][psAPLinks][psSlots + psMaxAPDelay][2]float32{}
	}
	p.power = [34][psSlots]float32{}
	s := &p.lbuf
	for k := 0; k < psNrBands[is34]; k++ {
		i := kToI[k]
		pw := &p.power[i]
		for n := 0; n < 32; n++ {
			pw[n] += s[k][n][0]*s[k][n][0] + s[k][n][1]*s[k][n][1]
		}
	}
	for i := 0; i < psNrParBands[is34]; i++ {
		for n := 0; n < 32; n++ {
			decayed := peakDecayFactor * p.peakDecayNrg[i]
			pw := p.power[i][n]
			if decayed > pw {
				p.peakDecayNrg[i] = decayed
			} else {
				p.peakDecayNrg[i] = pw
			}
			p.powerSmooth[i] += aSmooth * (pw - p.powerSmooth[i])
			p.peakDecayDiffSmooth[i] += aSmooth * (p.peakDecayNrg[i] - pw - p.peakDecayDiffSmooth[i])
			denom := transientImpact * p.peakDecayDiffSmooth[i]
			if denom > p.powerSmooth[i] {
				p.transGain[i][n] = p.powerSmooth[i] / denom
			} else {
				p.transGain[i][n] = 1
			}
		}
	}
	a := [3]float32{0.65143905753106, 0.56471812200776, 0.48954165955695}
	out := &p.rbuf
	k := 0
	for ; k < psNrAPBands[is34]; k++ {
		b := kToI[k]
		g := float32(1 - decaySlope*float64(k-psDecayCutoff[is34]))
		if g < 0 {
			g = 0
		} else if g > 1 {
			g = 1
		}
		dl := &p.delay[k]
		copy(dl[:psMaxDelay], dl[32:32+psMaxDelay])
		copy(dl[psMaxDelay:], s[k][:])
		ap := &p.apDelay[k]
		for m := 0; m < psAPLinks; m++ {
			copy(ap[m][:5], ap[m][32:37])
		}
		var ag [3]float32
		for m := range ag {
			ag[m] = a[m] * g
		}
		phi := psPhiFract[is34][k]
		qf := &psQFract[is34][k]
		tg := &p.transGain[b]
		for n := 0; n < 32; n++ {
			d := dl[psMaxDelay-2+n]
			inRe := d[0]*phi[0] - d[1]*phi[1]
			inIm := d[0]*phi[1] + d[1]*phi[0]
			for m := 0; m < psAPLinks; m++ {
				aRe := ag[m] * inRe
				aIm := ag[m] * inIm
				ld := ap[m][n+2-m]
				apdRe, apdIm := inRe, inIm
				inRe = ld[0]*qf[m][0] - ld[1]*qf[m][1] - aRe
				inIm = ld[0]*qf[m][1] + ld[1]*qf[m][0] - aIm
				ap[m][n+5] = [2]float32{apdRe + ag[m]*inRe, apdIm + ag[m]*inIm}
			}
			out[k][n] = [2]float32{tg[n] * inRe, tg[n] * inIm}
		}
	}
	for ; k < psNrBands[is34]; k++ {
		i := kToI[k]
		dl := &p.delay[k]
		copy(dl[:psMaxDelay], dl[32:32+psMaxDelay])
		copy(dl[psMaxDelay:], s[k][:])
		d := 1
		if k < psShortDelay[is34] {
			d = 14
		}
		tg := &p.transGain[i]
		for n := 0; n < 32; n++ {
			x := dl[psMaxDelay-d+n]
			out[k][n] = [2]float32{x[0] * tg[n], x[1] * tg[n]}
		}
	}
}

func map20To34(dst, src *[psMaxPar]int8, full bool) {
	var m [psMaxPar]int8
	if full {
		m[33], m[32] = src[19], src[19]
		m[31], m[30], m[29], m[28] = src[18], src[18], src[18], src[18]
		m[27], m[26] = src[17], src[17]
		m[25], m[24] = src[16], src[16]
		m[23], m[22] = src[15], src[15]
		m[21], m[20] = src[14], src[14]
		m[19] = src[13]
		m[18] = src[12]
		m[17] = src[11]
	}
	m[16] = src[10]
	m[15], m[14] = src[9], src[9]
	m[13], m[12] = src[8], src[8]
	m[11] = src[7]
	m[10] = src[6]
	m[9], m[8] = src[5], src[5]
	m[7], m[6] = src[4], src[4]
	m[5] = src[3]
	m[4] = (src[2] + src[3]) / 2
	m[3] = src[2]
	m[2] = src[1]
	m[1] = (src[0] + src[1]) / 2
	m[0] = src[0]
	*dst = m
}

func map10To34(dst, src *[psMaxPar]int8, full bool) {
	var m [psMaxPar]int8
	if full {
		for i := 28; i <= 33; i++ {
			m[i] = src[9]
		}
		for i := 24; i <= 27; i++ {
			m[i] = src[8]
		}
		for i := 20; i <= 23; i++ {
			m[i] = src[7]
		}
		m[19], m[18] = src[6], src[6]
		m[17], m[16] = src[5], src[5]
	}
	m[15], m[14], m[13], m[12] = src[4], src[4], src[4], src[4]
	m[11], m[10] = src[3], src[3]
	m[9], m[8], m[7], m[6] = src[2], src[2], src[2], src[2]
	m[5], m[4], m[3] = src[1], src[1], src[1]
	m[2], m[1], m[0] = src[0], src[0], src[0]
	*dst = m
}

func map34To20(dst, src *[psMaxPar]int8, full bool) {
	var m [psMaxPar]int8
	m[0] = (2*src[0] + src[1]) / 3
	m[1] = (src[1] + 2*src[2]) / 3
	m[2] = (2*src[3] + src[4]) / 3
	m[3] = (src[4] + 2*src[5]) / 3
	m[4] = (src[6] + src[7]) / 2
	m[5] = (src[8] + src[9]) / 2
	m[6] = src[10]
	m[7] = src[11]
	m[8] = (src[12] + src[13]) / 2
	m[9] = (src[14] + src[15]) / 2
	m[10] = src[16]
	if full {
		m[11] = src[17]
		m[12] = src[18]
		m[13] = src[19]
		m[14] = (src[20] + src[21]) / 2
		m[15] = (src[22] + src[23]) / 2
		m[16] = (src[24] + src[25]) / 2
		m[17] = (src[26] + src[27]) / 2
		m[18] = (src[28] + src[29] + src[30] + src[31]) / 4
		m[19] = (src[32] + src[33]) / 2
	}
	*dst = m
}

func map10To20(dst, src *[psMaxPar]int8, full bool) {
	var m [psMaxPar]int8
	b := 4
	if full {
		b = 9
	}
	for ; b >= 0; b-- {
		m[2*b+1], m[2*b] = src[b], src[b]
	}
	*dst = m
}

func mapVal34To20(p *[psMaxPar]float32) {
	p[0] = (2*p[0] + p[1]) * 0.33333333
	p[1] = (p[1] + 2*p[2]) * 0.33333333
	p[2] = (2*p[3] + p[4]) * 0.33333333
	p[3] = (p[4] + 2*p[5]) * 0.33333333
	p[4] = (p[6] + p[7]) * 0.5
	p[5] = (p[8] + p[9]) * 0.5
	p[6] = p[10]
	p[7] = p[11]
	p[8] = (p[12] + p[13]) * 0.5
	p[9] = (p[14] + p[15]) * 0.5
	p[10] = p[16]
	p[11] = p[17]
	p[12] = p[18]
	p[13] = p[19]
	p[14] = (p[20] + p[21]) * 0.5
	p[15] = (p[22] + p[23]) * 0.5
	p[16] = (p[24] + p[25]) * 0.5
	p[17] = (p[26] + p[27]) * 0.5
	p[18] = (p[28] + p[29] + p[30] + p[31]) * 0.25
	p[19] = (p[32] + p[33]) * 0.5
}

func mapVal20To34(p *[psMaxPar]float32) {
	p[33] = p[19]
	p[32] = p[19]
	p[31] = p[18]
	p[30] = p[18]
	p[29] = p[18]
	p[28] = p[18]
	p[27] = p[17]
	p[26] = p[17]
	p[25] = p[16]
	p[24] = p[16]
	p[23] = p[15]
	p[22] = p[15]
	p[21] = p[14]
	p[20] = p[14]
	p[19] = p[13]
	p[18] = p[12]
	p[17] = p[11]
	p[16] = p[10]
	p[15] = p[9]
	p[14] = p[9]
	p[13] = p[8]
	p[12] = p[8]
	p[11] = p[7]
	p[10] = p[6]
	p[9] = p[5]
	p[8] = p[5]
	p[7] = p[4]
	p[6] = p[4]
	p[5] = p[3]
	p[4] = (p[2] + p[3]) * 0.5
	p[3] = p[2]
	p[2] = p[1]
	p[1] = (p[0] + p[1]) * 0.5
}

// remap converts parameters to the band resolution in use.
func remap(dst, src *[psMaxEnv + 1][psMaxPar]int8, numPar, numEnv int, is34, full bool) *[psMaxEnv + 1][psMaxPar]int8 {
	if is34 {
		switch numPar {
		case 20, 11:
			for e := 0; e < numEnv; e++ {
				map20To34(&dst[e], &src[e], full)
			}
			return dst
		case 10, 5:
			for e := 0; e < numEnv; e++ {
				map10To34(&dst[e], &src[e], full)
			}
			return dst
		}
		return src
	}
	switch numPar {
	case 34, 17:
		for e := 0; e < numEnv; e++ {
			map34To20(&dst[e], &src[e], full)
		}
		return dst
	case 10, 5:
		for e := 0; e < numEnv; e++ {
			map10To20(&dst[e], &src[e], full)
		}
		return dst
	}
	return src
}

func (p *psDecoder) stereoProcessing(is34i int) {
	is34 := is34i == 1
	kToI := psKToI20[:]
	if is34 {
		kToI = psKToI34[:]
	}
	H := [4]*[2][psMaxEnv + 1][psMaxPar]float32{&p.h11, &p.h12, &p.h21, &p.h22}
	lut := &psHA
	if p.iccMode >= 3 {
		lut = &psHB
	}
	if p.numEnvOld > 0 && p.numEnvOld <= psMaxEnv+1 {
		for _, h := range H {
			h[0][0] = h[0][p.numEnvOld]
			h[1][0] = h[1][p.numEnvOld]
		}
	}
	var iidBuf, iccBuf, ipdBuf, opdBuf [psMaxEnv + 1][psMaxPar]int8
	iid := remap(&iidBuf, &p.iid, p.nrIIDPar, p.numEnv, is34, true)
	icc := remap(&iccBuf, &p.icc, p.nrICCPar, p.numEnv, is34, true)
	ipd, opd := &ipdBuf, &opdBuf
	if p.enableIPDOPD {
		ipd = remap(&ipdBuf, &p.ipd, p.nrIPDOPDPar, p.numEnv, is34, false)
		opd = remap(&opdBuf, &p.opd, p.nrIPDOPDPar, p.numEnv, is34, false)
	}
	if is34 && !p.is34Old {
		for _, h := range H {
			mapVal20To34(&h[0][0])
			mapVal20To34(&h[1][0])
		}
		p.ipdHist = [psMaxPar]int8{}
		p.opdHist = [psMaxPar]int8{}
	} else if !is34 && p.is34Old {
		for _, h := range H {
			mapVal34To20(&h[0][0])
			mapVal34To20(&h[1][0])
		}
		p.ipdHist = [psMaxPar]int8{}
		p.opdHist = [psMaxPar]int8{}
	}
	is := 0
	if is34 {
		is = 1
	}
	for e := 0; e < p.numEnv; e++ {
		for b := 0; b < psNrParBands[is]; b++ {
			ii := int(iid[e][b]) + 7 + 23*p.iidQuant
			ic := int(icc[e][b])
			if ii < 0 || ii >= 46 || ic < 0 || ic >= 8 {
				ii, ic = 7+23*p.iidQuant, 0
			}
			h := lut[ii][ic]
			h11, h12, h21, h22 := h[0], h[1], h[2], h[3]
			if p.enableIPDOPD && b < psNrIPDBands[is] {
				opdIdx := int(p.opdHist[b])*8 + int(opd[e][b]&7)
				ipdIdx := int(p.ipdHist[b])*8 + int(ipd[e][b]&7)
				opdRe, opdIm := psPdReSmooth[opdIdx], psPdImSmooth[opdIdx]
				ipdRe, ipdIm := psPdReSmooth[ipdIdx], psPdImSmooth[ipdIdx]
				p.opdHist[b] = int8(opdIdx & 0x3f)
				p.ipdHist[b] = int8(ipdIdx & 0x3f)
				adjRe := opdRe*ipdRe + opdIm*ipdIm
				adjIm := opdIm*ipdRe - opdRe*ipdIm
				p.h11[1][e+1][b] = h11 * opdIm
				p.h12[1][e+1][b] = h12 * adjIm
				p.h21[1][e+1][b] = h21 * opdIm
				p.h22[1][e+1][b] = h22 * adjIm
				h11 *= opdRe
				h12 *= adjRe
				h21 *= opdRe
				h22 *= adjRe
			}
			p.h11[0][e+1][b] = h11
			p.h12[0][e+1][b] = h12
			p.h21[0][e+1][b] = h21
			p.h22[0][e+1][b] = h22
		}
		start := p.border[e]
		stop := p.border[e+1]
		width := float32(1)
		if stop-start != 0 {
			width = 1 / float32(stop-start)
		}
		for k := 0; k < psNrBands[is]; k++ {
			b := kToI[k]
			var h, hs [2][4]float32
			h[0] = [4]float32{p.h11[0][e][b], p.h12[0][e][b], p.h21[0][e][b], p.h22[0][e][b]}
			hs[0] = [4]float32{(p.h11[0][e+1][b] - h[0][0]) * width, (p.h12[0][e+1][b] - h[0][1]) * width,
				(p.h21[0][e+1][b] - h[0][2]) * width, (p.h22[0][e+1][b] - h[0][3]) * width}
			if stop <= start || start+1 < 0 || stop+1 > 32 {
				continue
			}
			l := p.lbuf[k][start+1 : stop+1]
			r := p.rbuf[k][start+1 : stop+1]
			if !p.enableIPDOPD {
				h0, h1, h2, h3 := h[0][0], h[0][1], h[0][2], h[0][3]
				for n := range l {
					lr, li := l[n][0], l[n][1]
					rr, ri := r[n][0], r[n][1]
					h0 += hs[0][0]
					h1 += hs[0][1]
					h2 += hs[0][2]
					h3 += hs[0][3]
					l[n] = [2]float32{h0*lr + h2*rr, h0*li + h2*ri}
					r[n] = [2]float32{h1*lr + h3*rr, h1*li + h3*ri}
				}
				continue
			}
			neg := float32(1)
			if (is34 && k <= 13 && k >= 9) || (!is34 && k <= 1) {
				neg = -1
			}
			h[1] = [4]float32{neg * p.h11[1][e][b], neg * p.h12[1][e][b], neg * p.h21[1][e][b], neg * p.h22[1][e][b]}
			hs[1] = [4]float32{(p.h11[1][e+1][b] - h[1][0]) * width, (p.h12[1][e+1][b] - h[1][1]) * width,
				(p.h21[1][e+1][b] - h[1][2]) * width, (p.h22[1][e+1][b] - h[1][3]) * width}
			for n := range l {
				lr, li := l[n][0], l[n][1]
				rr, ri := r[n][0], r[n][1]
				for j := 0; j < 4; j++ {
					h[0][j] += hs[0][j]
					h[1][j] += hs[1][j]
				}
				l[n] = [2]float32{h[0][0]*lr + h[0][2]*rr - h[1][0]*li - h[1][2]*ri,
					h[0][0]*li + h[0][2]*ri + h[1][0]*lr + h[1][2]*rr}
				r[n] = [2]float32{h[0][1]*lr + h[0][3]*rr - h[1][1]*li - h[1][3]*ri,
					h[0][1]*li + h[0][3]*ri + h[1][1]*lr + h[1][3]*rr}
			}
		}
	}
}
