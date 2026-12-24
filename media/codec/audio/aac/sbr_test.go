// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// TestSBRHuffmanTables checks every SBR and PS codeword table: the sizes
// of Tables 4.A.79 to 4.A.88 and 8.B.17 to 8.B.21, and that each code is
// prefix-free and complete (Kraft sum exactly one).
func TestSBRHuffmanTables(t *testing.T) {
	tabs := []struct {
		name string
		tab  []uint32
		n    int
	}{
		{"t_env_1_5", sbrHuffTEnv15[:], 121}, {"f_env_1_5", sbrHuffFEnv15[:], 121},
		{"t_bal_1_5", sbrHuffTBal15[:], 49}, {"f_bal_1_5", sbrHuffFBal15[:], 49},
		{"t_env_3_0", sbrHuffTEnv30[:], 63}, {"f_env_3_0", sbrHuffFEnv30[:], 63},
		{"t_bal_3_0", sbrHuffTBal30[:], 25}, {"f_bal_3_0", sbrHuffFBal30[:], 25},
		{"t_noise_3_0", sbrHuffTNoise30[:], 63}, {"t_noise_bal_3_0", sbrHuffTNoiseBal30[:], 25},
		{"iid_df1", psHuffIIDDF1[:], 61}, {"iid_dt1", psHuffIIDDT1[:], 61},
		{"iid_df0", psHuffIIDDF0[:], 29}, {"iid_dt0", psHuffIIDDT0[:], 29},
		{"icc_df", psHuffICCDF[:], 15}, {"icc_dt", psHuffICCDT[:], 15},
		{"ipd_df", psHuffIPDDF[:], 8}, {"ipd_dt", psHuffIPDDT[:], 8},
		{"opd_df", psHuffOPDDF[:], 8}, {"opd_dt", psHuffOPDDT[:], 8},
	}
	for _, tb := range tabs {
		if len(tb.tab) != tb.n {
			t.Errorf("%s: %d entries, want %d", tb.name, len(tb.tab), tb.n)
		}
		var kraft float64
		for i, a := range tb.tab {
			la, ca := a>>24, a&0xffffff
			if la == 0 || la > 24 || ca>>la != 0 {
				t.Fatalf("%s[%d]: bad entry %#x", tb.name, i, a)
			}
			kraft += math.Ldexp(1, -int(la))
			for j, b := range tb.tab {
				lb, cb := b>>24, b&0xffffff
				if i != j && la <= lb && cb>>(lb-la) == ca {
					t.Fatalf("%s: code %d is a prefix of code %d", tb.name, i, j)
				}
			}
		}
		if kraft != 1 {
			t.Errorf("%s: Kraft sum %v", tb.name, kraft)
		}
	}
}

// TestSBRHuffmanDecode decodes every codeword of every table through the
// VLCs the parser uses.
func TestSBRHuffmanDecode(t *testing.T) {
	check := func(name string, tab []uint32, v *vlc, lo int) {
		for i, e := range tab {
			var w bitWriter
			w.put(e&0xffffff, int(e>>24))
			w.put(0, 32)
			r := newBitReader(w.b)
			x, ok := v.decode(&r)
			if !ok || x != i+lo || r.pos != int(e>>24) {
				t.Fatalf("%s[%d]: got %d ok=%v after %d bits", name, i, x, ok, r.pos)
			}
		}
	}
	check("t_env_1_5", sbrHuffTEnv15[:], sbrVLCTEnv15, -60)
	check("f_bal_3_0", sbrHuffFBal30[:], sbrVLCFBal30, -12)
	check("t_noise_3_0", sbrHuffTNoise30[:], sbrVLCTNoise30, -31)
	check("iid_dt1", psHuffIIDDT1[:], psVLCIIDDT[1], -30)
	check("icc_df", psHuffICCDF[:], psVLCICCDF, -7)
	check("opd_dt", psHuffOPDDT[:], psVLCOPDDT, 0)
}

// TestSBRFreqTables computes the frequency band tables for every header
// at every SBR rate and checks their invariants (4.6.18.3.2) whenever the
// header is accepted.
func TestSBRFreqTables(t *testing.T) {
	ok := 0
	for _, fs := range []int{16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000} {
		for start := 0; start < 16; start++ {
			for stop := 0; stop < 16; stop++ {
				for scale := 0; scale < 4; scale++ {
					for alter := 0; alter < 2; alter++ {
						for xover := 0; xover < 8; xover++ {
							h := sbrHeader{startFreq: start, stopFreq: stop, freqScale: scale,
								alterScale: alter, xoverBand: xover, noiseBands: 2, limiterBands: 2}
							var f sbrFreq
							if f.compute(&h, fs) != nil {
								continue
							}
							ok++
							checkFreq(t, &f, &h)
						}
					}
				}
			}
		}
	}
	if ok < 10000 {
		t.Errorf("only %d headers accepted", ok)
	}
}

func checkFreq(t *testing.T, f *sbrFreq, h *sbrHeader) {
	t.Helper()
	inc := func(name string, a []int) {
		for i := 1; i < len(a); i++ {
			if a[i] <= a[i-1] {
				t.Fatalf("%+v fs %d: %s not increasing: %v", *h, f.fs, name, a)
			}
		}
	}
	inc("fMaster", f.fMaster[:f.nMaster+1])
	inc("fTableHigh", f.fTable[1][:f.n[1]+1])
	inc("fTableLow", f.fTable[0][:f.n[0]+1])
	// NQ may exceed NLow, which repeats borders of fTableNoise.
	for i := 1; i <= f.nQ; i++ {
		if f.fNoise[i] < f.fNoise[i-1] {
			t.Fatalf("%+v fs %d: fTableNoise decreasing: %v", *h, f.fs, f.fNoise[:f.nQ+1])
		}
	}
	inc("fTableLim", f.fLim[:f.nL+1])
	if f.kx > 32 || f.kx+f.m > 64 || f.m <= 0 || f.nQ < 1 || f.nQ > 5 {
		t.Fatalf("%+v fs %d: kx %d M %d NQ %d", *h, f.fs, f.kx, f.m, f.nQ)
	}
	top := f.kx + f.m
	if f.fTable[0][f.n[0]] != top || f.fNoise[f.nQ] != top || f.fTable[0][0] != f.kx ||
		f.fNoise[0] != f.kx || f.fLim[0] != f.kx {
		t.Fatalf("%+v fs %d: tables do not span kx..kx+M", *h, f.fs)
	}
	// Figure 4.41 may drop the top limiter border when it is not a patch
	// border (the last patch was dropped by Figure 4.48).
	if f.fLim[f.nL] > top {
		t.Fatalf("%+v fs %d: limiter table ends at %d, SBR range at %d", *h, f.fs, f.fLim[f.nL], top)
	}
	// The patches fill kx..kx+M from source bands below k0 (4.6.18.6.3).
	k := f.kx
	for i := 0; i < f.numPatches; i++ {
		if f.patchNum[i] <= 0 || f.patchStart[i] < 0 || f.patchStart[i]+f.patchNum[i] > f.k0 {
			t.Fatalf("%+v fs %d: patch %d source %d+%d, k0 %d", *h, f.fs, i, f.patchStart[i], f.patchNum[i], f.k0)
		}
		k += f.patchNum[i]
	}
	if k < top-2 || k > top {
		t.Fatalf("%+v fs %d: patches end at %d, SBR range at %d", *h, f.fs, k, top)
	}
}

// TestSBRCRC compares sbrCRC with a plain polynomial division by
// x^10 + x^9 + x^5 + x^4 + x + 1 (4.5.2.8.1 Table 4.60).
func TestSBRCRC(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for n := 0; n < 200; n++ {
		b := make([]byte, 1+rng.Intn(40))
		rng.Read(b)
		from := rng.Intn(8)
		to := from + rng.Intn(8*len(b)-from+1)
		// Remainder of message(x) * x^10 modulo the generator.
		bits := make([]byte, 0, to-from+10)
		for i := from; i < to; i++ {
			bits = append(bits, b[i>>3]>>(7-uint(i&7))&1)
		}
		bits = append(bits, make([]byte, 10)...)
		const gen uint32 = 0x633
		for i := 0; i+10 < len(bits); i++ {
			if bits[i] == 1 {
				for j := 0; j <= 10; j++ {
					bits[i+j] ^= byte(gen >> uint(10-j) & 1)
				}
			}
		}
		var want uint32
		for _, x := range bits[len(bits)-10:] {
			want = want<<1 | uint32(x)
		}
		if got := sbrCRC(b, from, to); got != want {
			t.Fatalf("bits %d..%d: crc %#x, want %#x", from, to, got, want)
		}
	}
}

// TestSBRQMFRoundTrip runs the 32-band analysis bank into the 32-band
// synthesis bank (4.6.18.4.1, 4.6.18.4.3), which together are close to a
// pure delay, and the 64-band synthesis, which doubles the rate.
func TestSBRQMFRoundTrip(t *testing.T) {
	q := newSBRQMF()
	var ana [320]float32
	var syn, syn64 [1280]float32
	const n = 32 * 64
	in := make([]float32, n)
	for i := range in {
		in[i] = float32(0.5*math.Sin(2*math.Pi*0.0371*float64(i)) + 0.25*math.Sin(2*math.Pi*0.31*float64(i)))
	}
	out := make([]float32, n)
	out64 := make([]float32, 2*n)
	var X, X64 [64]complex64
	for l := 0; l < n/32; l++ {
		q.analyze(&ana, in[32*l:32*l+32], X[:32])
		q.synthesizeDown(&syn, X[:32], out[32*l:32*l+32])
		copy(X64[:32], X[:32])
		q.synthesize(&syn64, X64[:], out64[64*l:64*l+64])
	}
	best, bestD := -1.0, 0
	for d := 0; d < 600; d++ {
		var sig, noise float64
		for i := 1000; i < n-d; i++ {
			r := float64(in[i])
			e := float64(out[i+d]) - r
			sig += r * r
			noise += e * e
		}
		if s := 10 * math.Log10(sig/noise); s > best {
			best, bestD = s, d
		}
	}
	// The banks are not perfect reconstruction: aliasing stays near
	// -60 dB.
	if best < 50 {
		t.Errorf("32-band round trip: SNR %.1f dB at delay %d", best, bestD)
	}
	// At the doubled rate every other sample corresponds to an input
	// sample (the content is below the core Nyquist frequency).
	best64, d64 := -1.0, 0
	for d := 0; d < 1200; d++ {
		var sig, noise float64
		for i := 1000; 2*i+d < 2*n; i++ {
			r := float64(in[i])
			e := float64(out64[2*i+d]) - r
			sig += r * r
			noise += e * e
		}
		if s := 10 * math.Log10(sig/noise); s > best64 {
			best64, d64 = s, d
		}
	}
	if best64 < 50 {
		t.Errorf("64-band synthesis: SNR %.1f dB at delay %d", best64, d64)
	}
}

// sbrTestFrame writes one sbr_extension_data() for a single channel
// element: an optional header (Table 4.63, bs_amp_res = 0), a FIXFIX grid
// with one envelope at high frequency resolution, all scalefactors equal
// to env (envelope) and noise (noise floor), no sinusoids. nHigh and nQ
// are the band counts of the header's tables.
func sbrTestFrame(hdr bool, env, noise, nHigh, nQ int) ([]byte, int) {
	var w bitWriter
	w.put(b2u(hdr), 1) // bs_header_flag
	if hdr {
		w.put(0, 1) // bs_amp_res
		w.put(5, 4) // bs_start_freq
		w.put(9, 4) // bs_stop_freq
		w.put(0, 3) // bs_xover_band
		w.put(0, 2) // bs_reserved
		w.put(0, 1) // bs_header_extra_1
		w.put(0, 1) // bs_header_extra_2
	}
	w.put(0, 1) // bs_data_extra
	w.put(0, 2) // bs_frame_class = FIXFIX
	w.put(0, 2) // one envelope
	w.put(1, 1) // bs_freq_res
	w.put(0, 1) // bs_df_env
	w.put(0, 1) // bs_df_noise
	for i := 0; i < nQ; i++ {
		w.put(0, 2) // bs_invf_mode
	}
	w.put(uint32(env), 7) // FIXFIX with one envelope: 1.5 dB steps
	zero := sbrHuffFEnv15[60]
	for i := 1; i < nHigh; i++ {
		w.put(zero&0xffffff, int(zero>>24))
	}
	w.put(uint32(noise), 5)
	zero = sbrHuffFEnv30[31]
	for i := 1; i < nQ; i++ {
		w.put(zero&0xffffff, int(zero>>24))
	}
	w.put(0, 1) // bs_add_harmonic_flag
	w.put(0, 1) // bs_extended_data
	return w.b, w.n
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// TestSBRSynthesizeLevel decodes synthetic SBR frames over a noise core
// and checks that the regenerated high band follows the transmitted
// envelope: 4 more 1.5 dB steps raise it by 6 dB.
func TestSBRSynthesizeLevel(t *testing.T) {
	h := sbrHeader{startFreq: 5, stopFreq: 9, freqScale: 2, alterScale: 1, noiseBands: 2,
		limiterBands: 2, limiterGains: 2, interpolFreq: 1, smoothing: 1}
	var f sbrFreq
	if err := f.compute(&h, 44100); err != nil {
		t.Fatal(err)
	}
	level := func(env int) (float64, float64) {
		tool := newSBRTool(sbrParams{CoreRate: 22050, OutRate: 44100, Channels: 1})
		rng := rand.New(rand.NewSource(1))
		core := make([]float32, 1024)
		out := make([]float32, 2048)
		var lo, hi float64
		for fr := 0; fr < 12; fr++ {
			for i := range core {
				core[i] = float32(rng.NormFloat64() * 0.5)
			}
			p, n := sbrTestFrame(fr == 0, env, 30, f.n[1], f.nQ)
			if err := tool.Parse(p, n, false); err != nil {
				t.Fatalf("frame %d: %v", fr, err)
			}
			tool.Synthesize([2][]float32{core}, [2][]float32{out})
			if fr < 4 {
				continue
			}
			// Band energies via the analysis bank of the output.
			l, h := bandEnergy(out, f.kx, f.kx+f.m)
			lo += l
			hi += h
		}
		return lo, hi
	}
	lo1, hi1 := level(2)
	lo2, hi2 := level(6)
	t.Logf("kx %d M %d: lo %g %g hi %g %g", f.kx, f.m, lo1, lo2, hi1, hi2)
	if hi1 <= 0 || math.IsNaN(hi1) || math.IsNaN(hi2) {
		t.Fatalf("no high band: %g %g", hi1, hi2)
	}
	if d := 10 * math.Log10(lo2/lo1); math.Abs(d) > 0.01 {
		t.Errorf("low band changed by %.2f dB", d)
	}
	if d := 10 * math.Log10(hi2/hi1); math.Abs(d-6.02) > 0.5 {
		t.Errorf("high band rose by %.2f dB, want 6", d)
	}
}

// bandEnergy returns the energy of x (one frame at the SBR rate) below
// and inside the QMF bands [k0, k1), leaving out one band at each edge.
func bandEnergy(x []float32, k0, k1 int) (lo, hi float64) {
	n := len(x)
	re := make([]float32, n)
	im := make([]float32, n)
	for i, v := range x { // Hann window against leakage between the bands
		re[i] = v * float32(0.5-0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
	}
	newFFT(n).transform(re, im)
	for b := 1; b < n/2; b++ {
		e := float64(re[b])*float64(re[b]) + float64(im[b])*float64(im[b])
		k := b * 64 / (n / 2) // QMF band of bin b
		switch {
		case k < k0-1:
			lo += e
		case k >= k0+1 && k < k1-1:
			hi += e
		}
	}
	return
}

// TestSBRNoAllocs checks that decoding a frame allocates nothing.
func TestSBRNoAllocs(t *testing.T) {
	tool := newSBRTool(sbrParams{CoreRate: 22050, OutRate: 44100, Channels: 1, StereoOut: true})
	core := make([]float32, 1024)
	out := [2][]float32{make([]float32, 2048), make([]float32, 2048)}
	h := sbrHeader{startFreq: 5, stopFreq: 9, freqScale: 2, alterScale: 1, noiseBands: 2}
	var f sbrFreq
	if err := f.compute(&h, 44100); err != nil {
		t.Fatal(err)
	}
	p, n := sbrTestFrame(true, 30, 10, f.n[1], f.nQ)
	allocs := testing.AllocsPerRun(20, func() {
		tool.Parse(p, n, false)
		tool.Synthesize([2][]float32{core}, out)
	})
	if allocs != 0 {
		t.Errorf("%v allocations per frame", allocs)
	}
}

// TestPSMixMatrix checks the mixing matrices of 8.6.4.6.2: the default
// parameters pass the mono signal to both channels, both procedures keep
// the total power, and a positive IID favours the left channel.
func TestPSMixMatrix(t *testing.T) {
	for _, rb := range []bool{false, true} {
		h11, h12, h21, h22 := mixMatrix(0, 1, rb)
		if math.Abs(h11-1) > 1e-9 || math.Abs(h12-1) > 1e-9 || math.Abs(h21) > 1e-9 || math.Abs(h22) > 1e-9 {
			t.Errorf("rb=%v: default matrix %v %v %v %v", rb, h11, h12, h21, h22)
		}
		for _, iid := range psIIDFine {
			for _, icc := range psICCTab {
				h11, h12, h21, h22 := mixMatrix(iid, icc, rb)
				if p := h11*h11 + h12*h12 + h21*h21 + h22*h22; math.Abs(p-2) > 1e-9 {
					t.Fatalf("rb=%v iid %v icc %v: power %v", rb, iid, icc, p)
				}
				if iid > 0 && h11*h11+h21*h21 <= h12*h12+h22*h22 {
					t.Fatalf("rb=%v iid %v icc %v: right louder", rb, iid, icc)
				}
			}
		}
	}
}

// TestPSIdentity runs the PS tool with default parameters: hybrid
// analysis followed by synthesis is transparent (8.6.4.3, 8.6.4.7) and
// both channels carry the input.
func TestPSIdentity(t *testing.T) {
	for _, iidMode := range []int{0, 3} { // 20 and 34 stereo bands
		s := newPSState()
		s.cur = psParams{enableIID: true, iidMode: iidMode, frameClass: 1, numEnv: 1}
		s.cur.border[0] = sbrCols - 1
		s.valid, s.started = true, true
		rng := rand.New(rand.NewSource(5))
		var x, xr, in [sbrCols][64]complex64
		var look [6][5]complex64
		for fr := 0; fr < 3; fr++ {
			for l := range in {
				for k := 0; k < 40; k++ {
					in[l][k] = complex(float32(rng.NormFloat64()), float32(rng.NormFloat64()))
				}
			}
			x = in
			s.process(&x, &look, &xr, true, 40)
			for l := range in {
				for k := 0; k < 64; k++ {
					if d := x[l][k] - in[l][k]; real(d)*real(d)+imag(d)*imag(d) > 1e-8 {
						t.Fatalf("mode %d frame %d slot %d band %d: left %v, input %v", iidMode, fr, l, k, x[l][k], in[l][k])
					}
					if d := xr[l][k] - in[l][k]; real(d)*real(d)+imag(d)*imag(d) > 1e-8 {
						t.Fatalf("mode %d frame %d slot %d band %d: right %v, input %v", iidMode, fr, l, k, xr[l][k], in[l][k])
					}
				}
			}
		}
	}
}

// FuzzSBRTool feeds arbitrary payloads to the SBR/PS tool. The first
// byte selects the element type and rates, the rest is cut into
// sbr_extension_data() payloads. Nothing may panic, hang or produce
// non-finite samples.
func FuzzSBRTool(f *testing.F) {
	h := sbrHeader{startFreq: 5, stopFreq: 9, freqScale: 2, alterScale: 1, noiseBands: 2}
	var fq sbrFreq
	fq.compute(&h, 44100)
	p, _ := sbrTestFrame(true, 30, 10, fq.n[1], fq.nQ)
	f.Add(append([]byte{0, byte(len(p))}, p...))
	f.Add(append([]byte{5, byte(len(p))}, p...))
	f.Add([]byte{2, 8, 0xff, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 2 || len(b) > 1<<14 {
			return
		}
		sel := b[0]
		rates := []int{8000, 11025, 16000, 22050, 24000, 32000, 44100, 48000}
		prm := sbrParams{CoreRate: rates[sel&7], Channels: 1 + int(sel>>3&1)}
		prm.OutRate = 2 * prm.CoreRate
		if sel&0x10 != 0 {
			prm.OutRate = prm.CoreRate
		}
		prm.StereoOut = prm.Channels == 1 && sel&0x20 != 0
		crc := sel&0x40 != 0
		tool := newSBRTool(prm)
		n := 2048
		if prm.OutRate == prm.CoreRate {
			n = 1024
		}
		core := [2][]float32{make([]float32, 1024), make([]float32, 1024)}
		out := [2][]float32{make([]float32, n), nil}
		if prm.Channels == 2 || prm.StereoOut {
			out[1] = make([]float32, n)
		}
		for i := range core[0] {
			core[0][i] = float32(math.Sin(float64(i) * 0.3))
			core[1][i] = float32(math.Cos(float64(i) * 0.7))
		}
		t0 := time.Now()
		rest := b[1:]
		for len(rest) > 0 {
			ln := min(int(rest[0]), len(rest)-1)
			payload := rest[1 : 1+ln]
			rest = rest[1+ln:]
			tool.Parse(payload, 8*len(payload)-int(sel>>7)*4, crc)
			tool.Synthesize(core, out)
			for c := range out {
				for _, v := range out[c] {
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						t.Fatalf("non-finite output %v", v)
					}
				}
			}
		}
		if time.Since(t0) > 10*time.Second {
			t.Fatalf("too slow: %v", time.Since(t0))
		}
	})
}
