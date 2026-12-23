package aac

import "math"

// SBR signal processing: QMF banks, HF generation and adjustment
// (ISO/IEC 14496-3 4.6.18.4 - 4.6.18.7).

const envAdjOffset = 2 // t_HFAdj

var (
	qmfWinDS [320]float32 // analysis window c[2n]
	// analysis: W[k] = sum_n u[n] * 2 exp(i pi/64 (k+0.5)(2n-0.5)),
	// computed as an inverse 64-point FFT of u[n] exp(i pi n/64) followed
	// by a post-twiddle 2 exp(-i pi (k+0.5)/128).
	anaPreC, anaPreS   [64]float32
	anaPostC, anaPostS [32]float32
)

func initQMFTables() {
	for i := range qmfWinDS {
		qmfWinDS[i] = qmfWindow[2*i]
	}
	for n := 0; n < 64; n++ {
		a := math.Pi * float64(n) / 64
		anaPreC[n] = float32(math.Cos(a))
		anaPreS[n] = float32(math.Sin(a))
	}
	for k := 0; k < 32; k++ {
		a := -math.Pi * (float64(k) + 0.5) / 128
		anaPostC[k] = float32(2 * math.Cos(a))
		anaPostS[k] = float32(2 * math.Sin(a))
	}
}

// analysis runs the 32-band analysis QMF over 1024 input samples into
// W (32 time slots).
func (s *sbrDecoder) analysis(c *sbrChannel, in []float32, W *[32][32][2]float32) {
	x := c.anaX
	copy(x, x[1024:1024+288])
	copy(x[288:], in[:1024])
	z := s.z[:]
	var u [64]float32
	for l := 0; l < 32; l++ {
		xs := x[l*32 : l*32+320]
		for n := 0; n < 320; n++ {
			z[n] = qmfWinDS[n] * xs[319-n]
		}
		for n := 0; n < 64; n++ {
			u[n] = z[n] + z[n+64] + z[n+128] + z[n+192] + z[n+256]
		}
		s.anaMatrix(&u, &W[l])
	}
}

// anaMatrix computes W[k] = sum_n u[n] 2 exp(i pi/64 (k+0.5)(2n-0.5)),
// k < 32.
func (s *sbrDecoder) anaMatrix(u *[64]float32, w *[32][2]float32) {
	yr, yi := s.anaRe[:], s.anaIm[:]
	for n := 0; n < 64; n++ {
		yr[n] = u[n] * anaPreC[n]
		yi[n] = u[n] * anaPreS[n]
	}
	s.anaFFT.transform(yi, yr) // swapped: inverse direction
	for k := 0; k < 32; k++ {
		c, sn := anaPostC[k], anaPostS[k]
		w[k][0] = yr[k]*c - yi[k]*sn
		w[k][1] = yr[k]*sn + yi[k]*c
	}
}

// synthesis runs the 64-band synthesis QMF over 32 slots of X into 2048
// output samples.
func (s *sbrDecoder) synthesis(c *sbrChannel, X *[38][64][2]float32, out []float32) {
	v0 := c.synV
	if s.down {
		s.synthesisDS(c, X, out)
		return
	}
	for l := 0; l < 32; l++ {
		if c.synOff < 128 {
			saved := 1280 - 128
			copy(v0[synBufSize-saved:], v0[:saved])
			c.synOff = synBufSize - saved - 128
		} else {
			c.synOff -= 128
		}
		v := v0[c.synOff : c.synOff+1280]
		s.synMatrix(&X[l], v[:128])
		o := out[l*64 : l*64+64]
		w := qmfWindow[:]
		for n := 0; n < 64; n++ {
			o[n] = v[n]*w[n] + v[192+n]*w[64+n] + v[256+n]*w[128+n] + v[448+n]*w[192+n] +
				v[512+n]*w[256+n] + v[704+n]*w[320+n] + v[768+n]*w[384+n] + v[960+n]*w[448+n] +
				v[1024+n]*w[512+n] + v[1216+n]*w[576+n]
		}
	}
}

// synMatrix computes the 128 new V samples of one slot:
// v[n] = 1/64 sum_k Re(X[k] exp(i pi/128 (k+0.5)(2n-255))), with two
// half IMDCTs as in FFmpeg.
func (s *sbrDecoder) synMatrix(x *[64][2]float32, v []float32) {
	re, im := s.synRe[:], s.synIm[:]
	for k := 0; k < 64; k += 2 {
		re[k], re[k+1] = -x[k][0], -x[k+1][0]
		im[k], im[k+1] = -x[k][1], x[k+1][1]
	}
	a, b := s.synA[:], s.synB[:]
	s.synMDCT.transformHalf(a, re)
	s.synMDCT.transformHalf(b, im)
	v = v[:128]
	for i := 0; i < 64; i++ {
		v[i] = b[i] - a[63-i]
		v[127-i] = b[i] + a[63-i]
	}
}

// synMatrixDS computes the 64 new V samples of one slot of the
// downsampled bank: v[n] = 1/64 sum_{k<32} Re(X[k] exp(i pi/64
// (k+0.5)(2n-127.5))).
func (s *sbrDecoder) synMatrixDS(x *[64][2]float32, v []float32) {
	in := s.synRe[:]
	for n := 0; n < 32; n++ {
		in[n] = x[n][0]
		in[32+n] = -x[31-n][1]
	}
	y := s.synA[:]
	s.synMDCT.transformHalf(y, in)
	v = v[:64]
	for i := 0; i < 32; i++ {
		v[i] = y[63-2*i]
		v[63-i] = -y[62-2*i]
	}
}

// synthesisDS is the downsampled (32-band) synthesis QMF used for
// single-rate SBR: 32 slots of the lower 32 bands into 1024 samples.
func (s *sbrDecoder) synthesisDS(c *sbrChannel, X *[38][64][2]float32, out []float32) {
	v0 := c.synV
	const saved = (1280 - 128) / 2
	for l := 0; l < 32; l++ {
		if c.synOff < 64 {
			copy(v0[synBufSize-saved:], v0[:saved])
			c.synOff = synBufSize - saved - 64
		} else {
			c.synOff -= 64
		}
		v := v0[c.synOff : c.synOff+640]
		s.synMatrixDS(&X[l], v[:64])
		o := out[l*32 : l*32+32]
		w := qmfWinDS[:]
		for n := 0; n < 32; n++ {
			o[n] = v[n]*w[n] + v[96+n]*w[32+n] + v[128+n]*w[64+n] + v[224+n]*w[96+n] +
				v[256+n]*w[128+n] + v[352+n]*w[160+n] + v[384+n]*w[192+n] + v[480+n]*w[224+n] +
				v[512+n]*w[256+n] + v[608+n]*w[288+n]
		}
	}
}

// apply runs SBR for the frame: l (and r for a channel pair) are the
// core outputs (frameLen samples), outL/outR receive 2*frameLen samples.
// With ps, a mono element is rendered to stereo with Parametric Stereo.
func (s *sbrDecoder) apply(l, r, outL, outR []float32, ps bool) {
	if !s.pushed {
		s.kx[0] = s.kx[1]
		s.m[0] = s.m[1]
	} else {
		s.pushed = false
	}
	if s.start && !s.ready {
		// A header without data: keep the previous frame's parameters.
	}
	if s.start && s.ready {
		s.dequant()
	}
	nch := 1
	if s.stereo {
		nch = 2
	}
	for ch := 0; ch < nch; ch++ {
		c := &s.ch[ch]
		in := l
		if ch == 1 {
			in = r
		}
		s.analysis(c, in, &c.W[c.ypos])
		s.lfGen(c)
		c.ypos ^= 1
		if s.start && s.ready && c.numEnv > 0 {
			s.inverseFilter()
			s.chirp(c)
			s.hfGen(c)
			if s.mapping(c) {
				s.envEstimate(c)
				s.gainCalc(c)
				s.hfAssemble(c)
			}
		}
		s.xGen(c, ch)
	}
	s.ready = false
	if ps {
		if s.ps != nil && s.ps.start {
			s.ps.apply(&s.X[0], &s.X[1], s.kx[1]+s.m[1])
		} else {
			s.X[1] = s.X[0]
		}
		nch = 2
	}
	s.synthesis(&s.ch[0], &s.X[0], outL)
	if nch == 2 {
		s.synthesis(&s.ch[1], &s.X[1], outR)
	}
}

// dequant converts the decoded envelope and noise floor values
// (4.6.18.3.5).
func (s *sbrDecoder) dequant() {
	if s.stereo && s.coupling {
		c0, c1 := &s.ch[0], &s.ch[1]
		pan := 24
		if c0.ampRes != 0 {
			pan = 12
		}
		for e := 1; e <= c0.numEnv; e++ {
			for k := 0; k < s.n[c0.freqRes[e]]; k++ {
				var t1, t2 float64
				if c0.ampRes != 0 {
					t1 = math.Exp2(float64(c0.envQ[e][k] + 7))
					t2 = math.Exp2(float64(pan - c1.envQ[e][k]))
				} else {
					t1 = math.Exp2(float64(c0.envQ[e][k])/2 + 7)
					t2 = math.Exp2(float64(pan-c1.envQ[e][k]) / 2)
				}
				if t1 > 1e20 {
					t1 = 1
				}
				fac := t1 / (1 + t2)
				c0.env[e][k] = float32(fac)
				c1.env[e][k] = float32(fac * t2)
			}
		}
		for e := 1; e <= c0.numNoise; e++ {
			for k := 0; k < s.nQ; k++ {
				t1 := math.Exp2(float64(6 - c0.noiseQ[e][k] + 1))
				t2 := math.Exp2(float64(12 - c1.noiseQ[e][k]))
				fac := t1 / (1 + t2)
				c0.noise[e][k] = float32(fac)
				c1.noise[e][k] = float32(fac * t2)
			}
		}
		return
	}
	nch := 1
	if s.stereo {
		nch = 2
	}
	for ch := 0; ch < nch; ch++ {
		c := &s.ch[ch]
		for e := 1; e <= c.numEnv; e++ {
			for k := 0; k < s.n[c.freqRes[e]]; k++ {
				var v float64
				if c.ampRes != 0 {
					v = math.Exp2(float64(c.envQ[e][k] + 6))
				} else {
					v = math.Exp2(float64(c.envQ[e][k])/2 + 6)
				}
				if v > 1e20 {
					v = 1
				}
				c.env[e][k] = float32(v)
			}
		}
		for e := 1; e <= c.numNoise; e++ {
			for k := 0; k < s.nQ; k++ {
				c.noise[e][k] = float32(math.Exp2(float64(6 - c.noiseQ[e][k])))
			}
		}
	}
}

// lfGen builds X_low: 8 slots of the previous frame followed by the 32
// slots of this frame.
func (s *sbrDecoder) lfGen(c *sbrChannel) {
	cur := &c.W[c.ypos]
	prev := &c.W[c.ypos^1]
	for k := 0; k < 32; k++ {
		s.xLow[k] = [40][2]float32{}
	}
	for k := 0; k < s.kx[1]; k++ {
		for i := 8; i < 40; i++ {
			s.xLow[k][i] = cur[i-8][k]
		}
	}
	for k := 0; k < s.kx[0] && k < 32; k++ {
		for i := 0; i < 8; i++ {
			s.xLow[k][i] = prev[i+24][k]
		}
	}
}

// inverseFilter computes the linear prediction coefficients of the low
// band (4.6.18.6.2).
func (s *sbrDecoder) inverseFilter() {
	for k := 0; k < s.k0 && k < 32; k++ {
		x := &s.xLow[k]
		var phi [3][2][2]float32
		// autocorrelation (as in the reference decoders)
		rs2 := x[0][0]*x[2][0] + x[0][1]*x[2][1]
		is2 := x[0][0]*x[2][1] - x[0][1]*x[2][0]
		var rs1, is1, rs0 float32
		for i := 1; i < 38; i++ {
			rs0 += x[i][0]*x[i][0] + x[i][1]*x[i][1]
			rs1 += x[i][0]*x[i+1][0] + x[i][1]*x[i+1][1]
			is1 += x[i][0]*x[i+1][1] - x[i][1]*x[i+1][0]
			rs2 += x[i][0]*x[i+2][0] + x[i][1]*x[i+2][1]
			is2 += x[i][0]*x[i+2][1] - x[i][1]*x[i+2][0]
		}
		phi[0][1][0] = rs2
		phi[0][1][1] = is2
		phi[2][1][0] = rs0 + x[0][0]*x[0][0] + x[0][1]*x[0][1]
		phi[1][0][0] = rs0 + x[38][0]*x[38][0] + x[38][1]*x[38][1]
		phi[1][1][0] = rs1 + x[0][0]*x[1][0] + x[0][1]*x[1][1]
		phi[1][1][1] = is1 + x[0][0]*x[1][1] - x[0][1]*x[1][0]
		phi[0][0][0] = rs1 + x[38][0]*x[39][0] + x[38][1]*x[39][1]
		phi[0][0][1] = is1 + x[38][0]*x[39][1] - x[38][1]*x[39][0]

		dk := phi[2][1][0]*phi[1][0][0] - (phi[1][1][0]*phi[1][1][0]+phi[1][1][1]*phi[1][1][1])/1.000001
		a1 := &s.alpha1[k]
		a0 := &s.alpha0[k]
		if dk == 0 {
			a1[0], a1[1] = 0, 0
		} else {
			tr := phi[0][0][0]*phi[1][1][0] - phi[0][0][1]*phi[1][1][1] - phi[0][1][0]*phi[1][0][0]
			ti := phi[0][0][0]*phi[1][1][1] + phi[0][0][1]*phi[1][1][0] - phi[0][1][1]*phi[1][0][0]
			a1[0] = tr / dk
			a1[1] = ti / dk
		}
		if phi[1][0][0] == 0 {
			a0[0], a0[1] = 0, 0
		} else {
			tr := phi[0][0][0] + a1[0]*phi[1][1][0] + a1[1]*phi[1][1][1]
			ti := phi[0][0][1] + a1[1]*phi[1][1][0] - a1[0]*phi[1][1][1]
			a0[0] = -tr / phi[1][0][0]
			a0[1] = -ti / phi[1][0][0]
		}
		if a1[0]*a1[0]+a1[1]*a1[1] >= 16 || a0[0]*a0[0]+a0[1]*a0[1] >= 16 ||
			isBad(a0[0]) || isBad(a0[1]) || isBad(a1[0]) || isBad(a1[1]) {
			*a0 = [2]float32{}
			*a1 = [2]float32{}
		}
	}
}

func isBad(f float32) bool { return f != f || f > 1e30 || f < -1e30 }

func (s *sbrDecoder) chirp(c *sbrChannel) {
	bwTab := [4]float32{0, 0.75, 0.9, 0.98}
	for i := 0; i < s.nQ; i++ {
		var nb float32
		if c.invfMode[0][i]+c.invfMode[1][i] == 1 {
			nb = 0.6
		} else {
			nb = bwTab[c.invfMode[0][i]]
		}
		if nb < c.bw[i] {
			nb = 0.75*nb + 0.25*c.bw[i]
		} else {
			nb = 0.90625*nb + 0.09375*c.bw[i]
		}
		if nb < 0.015625 {
			nb = 0
		}
		c.bw[i] = nb
	}
}

// hfGen transposes the low band into the high band (4.6.18.6.3).
func (s *sbrDecoder) hfGen(c *sbrChannel) {
	k := s.kx[1]
	g := 0
	start := 2*c.tEnv[0] + envAdjOffset
	end := 2*c.tEnv[c.numEnv] + envAdjOffset
	if end > 40 {
		end = 40
	}
	for j := 0; j < s.numPatches; j++ {
		for x := 0; x < s.patchNum[j] && k < 64; x, k = x+1, k+1 {
			p := s.patchStart[j] + x
			for g <= s.nQ && k >= s.fNoise[g] {
				g++
			}
			g--
			if g < 0 {
				g = 0
			}
			bw := c.bw[g]
			a1r := s.alpha1[p][0] * bw * bw
			a1i := s.alpha1[p][1] * bw * bw
			a0r := s.alpha0[p][0] * bw
			a0i := s.alpha0[p][1] * bw
			xl := &s.xLow[p]
			xh := &s.xHigh[k]
			for i := start; i < end; i++ {
				xh[i][0] = xl[i-2][0]*a1r - xl[i-2][1]*a1i + xl[i-1][0]*a0r - xl[i-1][1]*a0i + xl[i][0]
				xh[i][1] = xl[i-2][1]*a1r + xl[i-2][0]*a1i + xl[i-1][1]*a0r + xl[i-1][0]*a0i + xl[i][1]
			}
		}
	}
	for ; k < s.kx[1]+s.m[1] && k < 64; k++ {
		s.xHigh[k] = [40][2]float32{}
	}
}

// mapping maps envelope, noise and sinusoid data to QMF bands
// (4.6.18.7.2); false when the tables are inconsistent.
func (s *sbrDecoder) mapping(c *sbrChannel) bool {
	kx := s.kx[1]
	for e := 1; e < 8; e++ {
		c.sIdxMapped[e] = [48]bool{}
	}
	for e := 0; e < c.numEnv; e++ {
		res := c.freqRes[e+1]
		ilim := s.n[res]
		table := s.fLow[:]
		if res != 0 {
			table = s.fHigh[:]
		}
		if table[0] != kx {
			s.turnOff()
			return false
		}
		for i := 0; i < ilim; i++ {
			for m := table[i]; m < table[i+1]; m++ {
				s.eOrigMapped[e][m-kx] = c.env[e+1][i]
			}
		}
		k := 0
		if c.numNoise > 1 && c.tEnv[e] >= c.tQ[1] {
			k = 1
		}
		for i := 0; i < s.nQ; i++ {
			for m := s.fNoise[i]; m < s.fNoise[i+1]; m++ {
				s.qMapped[e][m-kx] = c.noise[k+1][i]
			}
		}
		if c.addHarmFlag {
			for i := 0; i < s.n[1]; i++ {
				mid := (s.fHigh[i] + s.fHigh[i+1]) >> 1
				c.sIdxMapped[e+1][mid-kx] = c.addHarm[i] && (e >= c.eA[1] || c.sIdxMapped[0][mid-kx])
			}
		}
		for i := 0; i < ilim; i++ {
			present := false
			for m := table[i]; m < table[i+1]; m++ {
				if c.sIdxMapped[e+1][m-kx] {
					present = true
					break
				}
			}
			for m := table[i]; m < table[i+1]; m++ {
				s.sMapped[e][m-kx] = present
			}
		}
	}
	c.sIdxMapped[0] = c.sIdxMapped[c.numEnv]
	return true
}

func (s *sbrDecoder) envEstimate(c *sbrChannel) {
	kx := s.kx[1]
	if s.interpFreq != 0 {
		for e := 0; e < c.numEnv; e++ {
			recip := 0.5 / float32(c.tEnv[e+1]-c.tEnv[e])
			ilb := 2*c.tEnv[e] + envAdjOffset
			iub := 2*c.tEnv[e+1] + envAdjOffset
			if ilb >= 40 {
				return
			}
			if iub > 40 {
				iub = 40
			}
			for m := 0; m < s.m[1]; m++ {
				xh := &s.xHigh[m+kx]
				var sum float32
				for i := ilb; i < iub; i++ {
					sum += xh[i][0]*xh[i][0] + xh[i][1]*xh[i][1]
				}
				s.eCurr[e][m] = sum * recip
			}
		}
		return
	}
	for e := 0; e < c.numEnv; e++ {
		envSize := 2 * (c.tEnv[e+1] - c.tEnv[e])
		ilb := 2*c.tEnv[e] + envAdjOffset
		iub := 2*c.tEnv[e+1] + envAdjOffset
		if ilb >= 40 {
			return
		}
		if iub > 40 {
			iub = 40
		}
		table := s.fLow[:]
		if c.freqRes[e+1] != 0 {
			table = s.fHigh[:]
		}
		for p := 0; p < s.n[c.freqRes[e+1]]; p++ {
			var sum float32
			for k := table[p]; k < table[p+1]; k++ {
				xh := &s.xHigh[k]
				for i := ilb; i < iub; i++ {
					sum += xh[i][0]*xh[i][0] + xh[i][1]*xh[i][1]
				}
			}
			sum /= float32(envSize * (table[p+1] - table[p]))
			for k := table[p]; k < table[p+1]; k++ {
				s.eCurr[e][k-kx] = sum
			}
		}
	}
}

func (s *sbrDecoder) gainCalc(c *sbrChannel) {
	limGain := [4]float32{0.70795, 1.0, 1.41254, 10000000000}
	const eps = 1.1920929e-07 // FLT_EPSILON
	const fltMin = 1.17549435e-38
	kx := s.kx[1]
	for e := 0; e < c.numEnv; e++ {
		delta := float32(1)
		if e == c.eA[1] || e == c.eA[0] {
			delta = 0
		}
		for k := 0; k < s.nLim; k++ {
			lo, hi := s.fLim[k]-kx, s.fLim[k+1]-kx
			if lo < 0 {
				lo = 0
			}
			if hi > 48 {
				hi = 48
			}
			for m := lo; m < hi; m++ {
				temp := s.eOrigMapped[e][m] / (1 + s.qMapped[e][m])
				s.qM[e][m] = sqrtf(temp * s.qMapped[e][m])
				sidx := float32(0)
				if c.sIdxMapped[e+1][m] {
					sidx = 1
				}
				s.sM[e][m] = sqrtf(temp * sidx)
				if !s.sMapped[e][m] {
					s.gain[e][m] = sqrtf(s.eOrigMapped[e][m] / ((1 + s.eCurr[e][m]) * (1 + s.qMapped[e][m]*delta)))
				} else {
					s.gain[e][m] = sqrtf(s.eOrigMapped[e][m] * s.qMapped[e][m] / ((1 + s.eCurr[e][m]) * (1 + s.qMapped[e][m])))
				}
				s.gain[e][m] += fltMin
			}
			var sum0, sum1 float32
			for m := lo; m < hi; m++ {
				sum0 += s.eOrigMapped[e][m]
				sum1 += s.eCurr[e][m]
			}
			gainMax := limGain[s.limGains] * sqrtf((eps+sum0)/(eps+sum1))
			if gainMax > 100000 {
				gainMax = 100000
			}
			for m := lo; m < hi; m++ {
				qmMax := s.qM[e][m] * gainMax / s.gain[e][m]
				if qmMax < s.qM[e][m] {
					s.qM[e][m] = qmMax
				}
				if gainMax < s.gain[e][m] {
					s.gain[e][m] = gainMax
				}
			}
			sum0, sum1 = 0, 0
			for m := lo; m < hi; m++ {
				sum0 += s.eOrigMapped[e][m]
				sum1 += s.eCurr[e][m]*s.gain[e][m]*s.gain[e][m] + s.sM[e][m]*s.sM[e][m]
				if delta != 0 && s.sM[e][m] == 0 {
					sum1 += s.qM[e][m] * s.qM[e][m]
				}
			}
			boost := sqrtf((eps + sum0) / (eps + sum1))
			if boost > 1.584893192 {
				boost = 1.584893192
			}
			for m := lo; m < hi; m++ {
				s.gain[e][m] *= boost
				s.qM[e][m] *= boost
				s.sM[e][m] *= boost
			}
		}
	}
}

func sqrtf(x float32) float32 { return float32(math.Sqrt(float64(x))) }

var hSmooth = [5]float32{0.33333333333333, 0.30150283239582, 0.21816949906249, 0.11516383427084, 0.03183050093751}

// hfAssemble applies the gains, noise floor and sinusoids to the
// transposed high band into Y (4.6.18.7.5).
func (s *sbrDecoder) hfAssemble(c *sbrChannel) {
	hSL := 0
	if s.smoothing == 0 {
		hSL = 4
	}
	kx := s.kx[1]
	mMax := s.m[1]
	Y := &c.Y[c.ypos]
	idxNoise := c.fIdxNoise
	idxSine := c.fIdxSine
	t0 := 2 * c.tEnv[0]
	if s.resetTabs {
		for i := 0; i < hSL; i++ {
			copy(c.gTemp[i+t0][:mMax], s.gain[0][:mMax])
			copy(c.qTemp[i+t0][:mMax], s.qM[0][:mMax])
		}
	} else if hSL != 0 {
		for i := 0; i < 4; i++ {
			c.gTemp[i+t0] = c.gTemp[i+2*c.tEnvOld]
			c.qTemp[i+t0] = c.qTemp[i+2*c.tEnvOld]
		}
	}
	for e := 0; e < c.numEnv; e++ {
		for i := 2 * c.tEnv[e]; i < 2*c.tEnv[e+1]; i++ {
			copy(c.gTemp[hSL+i][:mMax], s.gain[e][:mMax])
			copy(c.qTemp[hSL+i][:mMax], s.qM[e][:mMax])
		}
	}
	var gFiltTab, qFiltTab [48]float32
	phiSign := float32(1 - 2*(kx&1))
	for e := 0; e < c.numEnv; e++ {
		transient := e == c.eA[0] || e == c.eA[1]
		for i := 2 * c.tEnv[e]; i < 2*c.tEnv[e+1]; i++ {
			var gFilt, qFilt []float32
			if hSL != 0 && !transient {
				gFilt, qFilt = gFiltTab[:mMax], qFiltTab[:mMax]
				idx1 := i + hSL
				for m := 0; m < mMax; m++ {
					var gs, qs float32
					for j := 0; j <= hSL; j++ {
						gs += c.gTemp[idx1-j][m] * hSmooth[j]
						qs += c.qTemp[idx1-j][m] * hSmooth[j]
					}
					gFilt[m] = gs
					qFilt[m] = qs
				}
			} else {
				gFilt = c.gTemp[i+hSL][:mMax]
				qFilt = c.qTemp[i][:mMax]
			}
			xi := i + envAdjOffset
			yi := &Y[i]
			for m := 0; m < mMax; m++ {
				xh := &s.xHigh[kx+m][xi]
				yi[kx+m][0] = xh[0] * gFilt[m]
				yi[kx+m][1] = xh[1] * gFilt[m]
			}
			// Sinusoid phase: (1,0), (0,phi), (-1,0), (0,-phi) with phi
			// alternating in sign across bands.
			var ps0, ps1 float32
			switch idxSine {
			case 0:
				ps0 = 1
			case 1:
				ps1 = phiSign
			case 2:
				ps0 = -1
			case 3:
				ps1 = -phiSign
			}
			sm := s.sM[e][:mMax]
			noise := idxNoise
			for m := 0; m < mMax; m++ {
				noise = (noise + 1) & 0x1ff
				y := &yi[kx+m]
				if sm[m] != 0 || transient {
					y[0] += sm[m] * ps0
					y[1] += sm[m] * ps1
				} else {
					y[0] += qFilt[m] * sbrNoiseTable[2*noise]
					y[1] += qFilt[m] * sbrNoiseTable[2*noise+1]
				}
				ps1 = -ps1
			}
			idxNoise = (idxNoise + mMax) & 0x1ff
			idxSine = (idxSine + 1) & 3
		}
	}
	c.fIdxNoise = idxNoise
	c.fIdxSine = idxSine
}

// xGen assembles the 64-band QMF matrix X for synthesis (4.6.18.8).
func (s *sbrDecoder) xGen(c *sbrChannel, ch int) {
	X := &s.X[ch]
	*X = [38][64][2]float32{}
	y0 := &c.Y[c.ypos^1] // previous frame
	y1 := &c.Y[c.ypos]
	iTemp := 2*c.tEnvOld - 32
	if iTemp < 0 {
		iTemp = 0
	}
	if iTemp > 6 {
		iTemp = 6
	}
	k := 0
	for ; k < s.kx[0] && k < 32; k++ {
		for i := 0; i < iTemp; i++ {
			X[i][k] = s.xLow[k][i+envAdjOffset]
		}
	}
	for ; k < s.kx[0]+s.m[0] && k < 64; k++ {
		for i := 0; i < iTemp; i++ {
			X[i][k] = y0[i+32][k]
		}
	}
	for k = 0; k < s.kx[1] && k < 32; k++ {
		for i := iTemp; i < 38; i++ {
			X[i][k] = s.xLow[k][i+envAdjOffset]
		}
	}
	for ; k < s.kx[1]+s.m[1] && k < 64; k++ {
		for i := iTemp; i < 32; i++ {
			X[i][k] = y1[i][k]
		}
	}
}
