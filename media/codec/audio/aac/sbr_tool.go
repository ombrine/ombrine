// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

// The SBR tool of one channel element (ISO/IEC 14496-3 4.6.18), with the
// PS tool (8.6.4, Annex 8.A) for the single channel element of an HE-AAC
// v2 stream. It implements sbrTool (ext.go). Decoding of one frame:
//
//	Parse:      sbr_extension_data() -> header, frequency tables, grid,
//	            envelope and noise floor scalefactors (sbr_parse.go)
//	Synthesize: QMF analysis of the core output (sbr_qmf.go), HF
//	            generation and adjustment (sbr_hf.go), PS (ps_*.go),
//	            QMF synthesis.
//
// Frames without (valid) SBR data after a usable header repeat the last
// envelope; before the first usable header, and for LFEs, the tool only
// resamples (the "upsampling and delay adjustment" of 4.5.2.8.2.1).

func init() {
	initSBRHuffman()
	initPSHuffman()
	newSBRTool = newSBRElem
}

// sbrChan is the state of one SBR channel.
type sbrChan struct {
	fd       sbrFrameData // data of the current frame
	haveData bool         // fd holds decoded data (for concealment)
	// References for time-differential decoding: the last envelope and
	// noise floor of the previous frame.
	prevEnv   [sbrMaxBands]int
	prevRes   int
	prevNoise [sbrMaxNoise]int

	ana  [320]float32  // analysis delay line
	syn  [1280]float32 // synthesis delay line
	xLow [sbrCols + sbrHFGen][32]complex64
	xh   [xhSlots][64]complex64

	bw         [sbrMaxNoise]float32 // bwArray of the previous frame
	prevInvf   [sbrMaxNoise]int
	gHist      [4][sbrMaxBands]float32 // last four G_LimBoost, newest first
	qHist      [4][sbrMaxBands]float32
	histOK     bool
	sinePrev   [sbrMaxBands]bool // S_IndexMapped of the previous frame's last envelope
	prevLA     int
	prevLE     int
	indexNoise int
	indexSine  int
	// Previous frame's SBR range and end border (for X, 4.6.18.5).
	prevKx, prevM, prevEnd int
}

// sbrElem implements sbrTool.
type sbrElem struct {
	p    sbrParams
	nch  int  // channels carrying SBR data
	down bool // downsampled synthesis

	hdr     sbrHeader
	haveHdr bool
	freq    sbrFreq
	freqOK  bool
	reset   bool // a header reset waits for the next Synthesize

	fresh    bool // Parse decoded this frame's data
	coupling bool

	ch    [2]sbrChan
	saved [2]sbrFrameData // Parse's backup of ch[].fd
	qmf   *sbrQMF
	x     [sbrCols][64]complex64 // X of the channel being synthesized

	// PS (only for the element of a mono stream rendered as stereo).
	ps       *psState
	psFrame  bool // ps_data() seen in this frame
	synR     [1280]float32
	xr       [sbrCols][64]complex64
	psActive bool
}

func newSBRElem(p sbrParams) sbrTool {
	t := &sbrElem{p: p, nch: 1, qmf: newSBRQMF()}
	if p.Channels == 2 {
		t.nch = 2
	}
	t.down = p.OutRate == p.CoreRate
	if p.StereoOut && t.nch == 1 {
		t.ps = newPSState()
	}
	t.Reset()
	return t
}

// Reset implements sbrTool. The header and frequency tables stay valid
// (the stream configuration does not change on a seek); all signal state
// is cleared.
func (t *sbrElem) Reset() {
	for c := range t.ch {
		ch := &t.ch[c]
		*ch = sbrChan{}
		ch.prevKx = 32
		// No transient position in the frame before the first one (the
		// conformance references treat l'A as absent at start-up).
		ch.prevLA = -1
	}
	t.synR = [1280]float32{}
	t.fresh = false
	t.reset = true
	t.psFrame = false
	t.psActive = false
	if t.ps != nil {
		t.ps.reset()
	}
}

// resetSignal clears the state a header reset invalidates: only the
// gain and noise smoothing history (4.6.18.7.6; indexNoise is cleared in
// hfAdjust). The chirp factors, bs_invf_mode', S'IndexMapped and l'A
// carry over a reset (4.6.18.6.2, 4.6.18.7.2): the spec sets them to zero
// only for the first frame.
func (c *sbrChan) resetSignal() {
	c.histOK = false
}

// conceal replaces the frame data of c by a one-envelope frame that
// repeats the last envelope and noise floor, aligned to the end of the
// previous frame. It returns false when there is nothing to repeat.
func (t *sbrElem) conceal(c *sbrChan) bool {
	if !c.haveData {
		return false
	}
	d := &c.fd
	g := &d.grid
	if g.numEnv < 1 || g.numEnv > sbrMaxEnv {
		return false
	}
	last, lastQ := g.numEnv-1, g.numNoise-1
	res := g.freqRes[last]
	d.eOrig[0] = d.eOrig[last]
	d.qOrig[0] = d.qOrig[lastQ]
	start := min(max(c.prevEnd-sbrSlots, 0), 3)
	*g = sbrGrid{class: sbrVarFix, numEnv: 1, numNoise: 1, lA: -1}
	g.freqRes[0] = res
	g.tE[0], g.tE[1] = start, sbrSlots
	g.tQ[0], g.tQ[1] = start, sbrSlots
	return true
}

// Synthesize implements sbrTool.
func (t *sbrElem) Synthesize(core, out [2][]float32) {
	active := t.freqOK && !t.p.LFE
	reset := t.reset
	t.reset = false
	if reset {
		for c := range t.ch {
			t.ch[c].resetSignal()
		}
	}
	fresh := t.fresh
	t.fresh = false
	psFrame := t.psFrame
	t.psFrame = false
	f := &t.freq
	for c := 0; c < t.nch; c++ {
		ch := &t.ch[c]
		src := core[c]
		if len(src) < 1024 {
			src = nil
		}
		// Analysis (4.6.18.4.1): this frame's subband samples go to
		// XLow slots tHFGen..tHFGen+31.
		var zero [32]float32
		for l := 0; l < sbrCols; l++ {
			in := zero[:]
			if src != nil {
				in = src[32*l : 32*l+32]
			}
			t.qmf.analyze(&ch.ana, in, ch.xLow[l+sbrHFGen][:])
		}
		sbr := active && (fresh || t.conceal(ch))
		kx, m := 32, 0
		if sbr {
			kx, m = f.kx, f.m
			for s := sbrHFGen; s < sbrCols+sbrHFGen; s++ {
				for k := kx; k < 32; k++ {
					ch.xLow[s][k] = 0
				}
			}
			t.hfGenerate(ch)
			t.hfAdjust(ch, reset)
		}
		// X (4.6.18.5): low band from XLow, high band from Y; the first
		// lTemp subsamples use the previous frame's range.
		lTemp := min(max(sbrRate*ch.prevEnd-sbrCols, 0), sbrCols)
		for l := 0; l < sbrCols; l++ {
			lk, lm := kx, m
			if l < lTemp {
				lk, lm = ch.prevKx, ch.prevM
			}
			row := &t.x[l]
			s := l + sbrHFAdj
			for k := 0; k < lk; k++ {
				row[k] = ch.xLow[s][k]
			}
			for k := lk; k < lk+lm; k++ {
				row[k] = ch.xh[s][k]
			}
			for k := lk + lm; k < 64; k++ {
				row[k] = 0
			}
		}
		if sbr {
			ch.prevKx, ch.prevM, ch.prevEnd = kx, m, ch.fd.grid.tE[ch.fd.grid.numEnv]
		} else {
			ch.prevKx, ch.prevM, ch.prevEnd = 32, 0, sbrSlots
		}
		// Synthesis (4.6.18.4.2/3), through PS for a stereo-rendered SCE.
		if t.ps != nil && c == 0 {
			t.synthesizePS(ch, out, psFrame, kx+m)
		} else {
			t.synthesizeChan(&ch.syn, &t.x, out[c])
		}
		// Keep the parts of XLow and Y that belong to the next frame.
		copy(ch.xLow[:sbrHFGen], ch.xLow[sbrCols:])
		n := copy(ch.xh[:], ch.xh[sbrCols:])
		for s := n; s < xhSlots; s++ {
			ch.xh[s] = [64]complex64{}
		}
	}
}

// synthesizeChan runs the synthesis bank over the 32 subsamples of x.
func (t *sbrElem) synthesizeChan(v *[1280]float32, x *[sbrCols][64]complex64, out []float32) {
	if t.down {
		for l := 0; l < sbrCols; l++ {
			t.qmf.synthesizeDown(v, x[l][:], out[32*l:32*l+32])
		}
		return
	}
	for l := 0; l < sbrCols; l++ {
		t.qmf.synthesize(v, x[l][:], out[64*l:64*l+64])
	}
}

// synthesizePS renders the mono SBR signal in t.x as stereo: through the
// PS tool once ps_data() has been seen, otherwise as two copies
// (8.A.1).
func (t *sbrElem) synthesizePS(ch *sbrChan, out [2][]float32, psFrame bool, top int) {
	p := t.ps
	// The hybrid analysis looks 6 subsamples ahead into XLow (8.A.3).
	var look [6][5]complex64
	for l := 0; l < 6; l++ {
		for k := 0; k < 5; k++ {
			look[l][k] = ch.xLow[sbrCols+sbrHFAdj+l][k]
		}
	}
	if !t.psActive && psFrame && p.ready() {
		// Start PS: the right synthesis bank continues from the left one.
		t.psActive = true
		t.synR = ch.syn
	}
	if !t.psActive {
		p.feed(&t.x, &look)
		t.synthesizeChan(&ch.syn, &t.x, out[0])
		if out[1] != nil {
			copy(out[1], out[0])
		}
		return
	}
	p.process(&t.x, &look, &t.xr, psFrame, top)
	t.synthesizeChan(&ch.syn, &t.x, out[0])
	if out[1] != nil {
		t.synthesizeChan(&t.synR, &t.xr, out[1])
	}
}
