package vp8enc

// Macroblock encoding: mode decision, prediction, transform,
// quantisation, reconstruction and tokenisation of one macroblock.

// mbWork is per-goroutine scratch for macroblock encoding.
type mbWork struct {
	ps    predScratch
	predY [4][256]byte // candidate 16x16 luma predictions
	predC [2][64]byte  // candidate chroma predictions (U, V)
	coef  [25][16]int16
	lv    [25][16]int16
	dq    [25][16]int16
	eob   [25]int
	ac    [25]bool
	in    [16]int16
	toks  []token
	left  [9]uint8 // token contexts of the macroblock to the left
	sub   [256]byte
}

// residual4 computes src - pred for a 4x4 block.
func residual4(src []byte, so, ss int, pred []byte, po, ps int, out *[16]int16) {
	for y := 0; y < 4; y++ {
		s := src[so : so+4 : so+4]
		p := pred[po : po+4 : po+4]
		out[4*y] = int16(s[0]) - int16(p[0])
		out[4*y+1] = int16(s[1]) - int16(p[1])
		out[4*y+2] = int16(s[2]) - int16(p[2])
		out[4*y+3] = int16(s[3]) - int16(p[3])
		so += ss
		po += ps
	}
}

// encodeMB encodes macroblock (r, c) of the frame.
func (fe *frameEnc) encodeMB(w *mbWork, r, c int) {
	stride := fe.mbCols + 1
	idx := (r+1)*stride + 1 + c
	mi := &fe.mbs[idx]
	*mi = mbInfo{}
	if fe.key {
		fe.decideKeyMB(w, mi, idx, r, c)
	} else {
		fe.decideInterMB(w, mi, idx, r, c)
	}
	fe.mvOut[idx] = mi.mv
	fe.codeResidual(w, mi, r, c)
	fe.tokenizeMB(w, mi, c)
}

// lambdaCost converts a rate in 1/256 bits to distortion units.
func (fe *frameEnc) lambdaCost(rate int32) int32 {
	return int32((int64(rate) * int64(fe.lambda)) >> 8)
}

// intra16Edges gathers the prediction edges of the luma macroblock at
// (r, c) from the reconstruction.
func (fe *frameEnc) intraEdges(p *plane, n, r, c int, above, left []byte, aboveRight bool) {
	edgePixels(p.pix[p.origin:], p.stride, c*n, r*n, n, r, c, fe.mbCols, above, left, aboveRight)
}

// pickIntra16 chooses the best 16x16 luma mode; it leaves the
// prediction of mode m in w.predY[m] and returns the mode and its cost.
func (fe *frameEnc) pickIntra16(w *mbWork, r, c int, modeCost func(m uint8) int32) (uint8, int32) {
	var above [17]byte
	var left [16]byte
	fe.intraEdges(&fe.rec.y, 16, r, c, above[:], left[:], false)
	so := fe.src.y.off(c*16, r*16)
	ss := fe.src.y.stride
	best, bestJ := uint8(modeDC), int32(1<<30)
	for m := uint8(modeDC); m <= modeTM; m++ {
		if (m == modeV && r == 0) || (m == modeH && c == 0) {
			continue // the 127/129 edges rarely beat DC; skip the work
		}
		predictMB(w.predY[m][:], 0, 16, 16, m, above[:], left[:], r > 0, c > 0)
		j := satdN(fe.src.y.pix, so, ss, w.predY[m][:], 0, 16, 16, 16)>>1 + fe.lambdaCost(modeCost(m))
		if j < bestJ {
			best, bestJ = m, j
		}
	}
	return best, bestJ
}

// pickIntraUV chooses the chroma mode and leaves its prediction in
// w.predC.
func (fe *frameEnc) pickIntraUV(w *mbWork, r, c int, probs []uint8) uint8 {
	var au, av [9]byte
	var lu, lv [8]byte
	fe.intraEdges(&fe.rec.u, 8, r, c, au[:], lu[:], false)
	fe.intraEdges(&fe.rec.v, 8, r, c, av[:], lv[:], false)
	so := fe.src.u.off(c*8, r*8)
	ss := fe.src.u.stride
	var pu, pv [64]byte
	best, bestJ := uint8(modeDC), int32(1<<30)
	for m := uint8(modeDC); m <= modeTM; m++ {
		if (m == modeV && r == 0) || (m == modeH && c == 0) {
			continue
		}
		predictMB(pu[:], 0, 8, 8, m, au[:], lu[:], r > 0, c > 0)
		predictMB(pv[:], 0, 8, 8, m, av[:], lv[:], r > 0, c > 0)
		j := satdN(fe.src.u.pix, so, ss, pu[:], 0, 8, 8, 8)>>1 + satdN(fe.src.v.pix, so, ss, pv[:], 0, 8, 8, 8)>>1 +
			fe.lambdaCost(treeCost(uvModeCT, probs, int(m)))
		if j < bestJ {
			best, bestJ = m, j
			w.predC[0], w.predC[1] = pu, pv
		}
	}
	return best
}

// bmodeFromMB maps a neighbouring macroblock's mode to the subblock mode
// used as a context (decoder modes.go, libvpx above_block_mode).
func bmodeFromMB(m *mbInfo, b int) uint8 {
	switch m.yMode {
	case modeBPred:
		return m.bmodes[b]
	case modeDC:
		return bDC
	case modeV:
		return bVE
	case modeH:
		return bHE
	case modeTM:
		return bTM
	}
	return bDC
}

// bpredModes lists the subblock modes tried, by speed.
var bpredModes = [][]uint8{
	{bDC, bTM, bVE, bHE, bLD, bRD, bVR, bVL, bHD, bHU},
	{bDC, bTM, bVE, bHE, bLD, bRD, bVR, bVL, bHD, bHU},
	{bDC, bTM, bVE, bHE},
	{bDC, bTM, bVE, bHE},
}

// tryBPred predicts and reconstructs a B_PRED macroblock in a workspace
// (decoder reconBPred layout), choosing each subblock mode by SATD plus
// mode cost. It returns the total cost; the reconstruction is left in
// w.sub (16x16) and the levels in w.lv[0..15].
func (fe *frameEnc) tryBPred(w *mbWork, mi *mbInfo, idx, r, c int, budget int32) int32 {
	const ws = 32
	var ws_ [17 * ws]byte
	var above [21]byte
	var left [16]byte
	fe.intraEdges(&fe.rec.y, 16, r, c, above[:], left[:], true)
	copy(ws_[:21], above[:])
	for i := 0; i < 16; i++ {
		ws_[(i+1)*ws] = left[i]
	}
	for _, rr := range [3]int{4, 8, 12} {
		copy(ws_[rr*ws+17:rr*ws+21], above[17:21])
	}
	stride := fe.mbCols + 1
	aboveMB := &fe.mbs[idx-stride]
	leftMB := &fe.mbs[idx-1]
	so := fe.src.y.off(c*16, r*16)
	ss := fe.src.y.stride
	q := &fe.q.b[qY1]
	total := fe.lambdaCost(fe.bpredHeaderCost)
	modes := bpredModes[min(fe.speed, len(bpredModes)-1)]
	var pred [16]byte
	for b := 0; b < 16; b++ {
		br, bc := b>>2, b&3
		var a [9]byte
		copy(a[:], ws_[br*4*ws+bc*4:br*4*ws+bc*4+9])
		var l [4]byte
		for i := 0; i < 4; i++ {
			l[i] = ws_[(br*4+1+i)*ws+bc*4]
		}
		var probs []uint8
		if fe.key {
			var ac, lc uint8
			if b < 4 {
				ac = bmodeFromMB(aboveMB, b+12)
			} else {
				ac = mi.bmodes[b-4]
			}
			if b&3 == 0 {
				lc = bmodeFromMB(leftMB, b+3)
			} else {
				lc = mi.bmodes[b-1]
			}
			probs = kfBmodeProbs[ac][lc][:]
		} else {
			probs = bmodeProbs[:]
		}
		sbo := so + br*4*ss + bc*4
		bestM, bestJ := uint8(bDC), int32(1<<30)
		for _, m := range modes {
			predict4x4(pred[:], 0, 4, m, &a, &l)
			j := satd4(fe.src.y.pix, sbo, ss, pred[:], 0, 4)>>1 + fe.lambdaCost(treeCost(bmodeCT, probs, int(m)))
			if j < bestJ {
				bestM, bestJ = m, j
			}
		}
		mi.bmodes[b] = bestM
		total += bestJ
		if total > budget {
			return total
		}
		off := (br*4+1)*ws + bc*4 + 1
		predict4x4(ws_[:], off, ws, bestM, &a, &l)
		residual4(fe.src.y.pix, sbo, ss, ws_[:], off, ws, &w.in)
		fdct4x4(&w.in, &w.coef[b])
		w.eob[b], w.ac[b] = quantizeBlock(&w.coef[b], q, 0, &w.lv[b], &w.dq[b])
		if w.eob[b] != 0 {
			blockAdd(&w.dq[b], w.ac[b], ws_[:], off, ws)
		}
	}
	for y := 0; y < 16; y++ {
		copy(w.sub[y*16:y*16+16], ws_[(y+1)*ws+1:(y+1)*ws+17])
	}
	return total
}

// decideKeyMB chooses the modes of a key frame macroblock.
func (fe *frameEnc) decideKeyMB(w *mbWork, mi *mbInfo, idx, r, c int) {
	mi.ref = refIntra
	m16, j16 := fe.pickIntra16(w, r, c, func(m uint8) int32 { return treeCost(kfYmodeCT, kfYmodeProbs[:], int(m)) })
	mi.yMode = m16
	if j16 > fe.bpredThreshold && !fe.noBPred {
		if jb := fe.tryBPred(w, mi, idx, r, c, j16); jb < j16 {
			mi.yMode = modeBPred
		}
	}
	mi.uvMode = fe.pickIntraUV(w, r, c, kfUVModeProbs[:])
}

// candidate is an inter prediction choice.
type candidate struct {
	ref  uint8
	mode uint8
	mv   mv
	j    int32
}

// decideInterMB chooses the modes of an inter frame macroblock.
func (fe *frameEnc) decideInterMB(w *mbWork, mi *mbInfo, idx, r, c int) {
	stride := fe.mbCols + 1
	e := edgesOf(r, c, fe.mbRows, fe.mbCols)
	n := findNearMVs(fe.mbs, stride, idx, &e)
	so := fe.src.y.off(c*16, r*16)
	ss := fe.src.y.stride
	x0, y0 := c*16, r*16
	best := candidate{j: 1 << 30}
	try := func(ref uint8, mode uint8, m mv, rate int32) {
		f := fe.refs[ref]
		var d int32
		if m.row&7 == 0 && m.col&7 == 0 {
			d = satdN(fe.src.y.pix, so, ss, f.y.pix, f.y.off(x0+int(m.col>>3), y0+int(m.row>>3)), f.y.stride, 16, 16) >> 1
		} else {
			predictInter(&w.ps, w.predY[0][:], 0, 16, &f.y, x0+int(m.col>>3), y0+int(m.row>>3), int(m.col&7), int(m.row&7), 16, 16)
			d = satdN(fe.src.y.pix, so, ss, w.predY[0][:], 0, 16, 16, 16) >> 1
		}
		j := d + fe.lambdaCost(rate+fe.refCost[ref])
		if j < best.j {
			best = candidate{ref: ref, mode: mode, mv: m, j: j}
		}
	}
	zeroCost := interModeCost(&n, modeZero)
	pr := fe.primary
	try(pr, modeZero, mv{}, zeroCost)
	// Static macroblocks: nothing else can win by much.
	static := best.j < fe.staticThreshold
	if !static {
		if !n.nearest.isZero() {
			try(pr, modeNearest, n.nearest, interModeCost(&n, modeNearest))
		}
		if !n.near.isZero() && n.near != n.nearest {
			try(pr, modeNear, n.near, interModeCost(&n, modeNear))
		}
		nm, ok := fe.motionSearch(w, fe.refs[pr], r, c, &n, &e, fe.prevMV[idx])
		if ok && nm != n.nearest && nm != n.near && !nm.isZero() && mvInBounds(nm, &e) && mvDiffOK(nm, n.best) {
			try(pr, modeNew, nm, interModeCost(&n, modeNew)+mvCost(nm, n.best))
		}
	}
	for ref := uint8(refLast); ref <= refAltRef; ref++ {
		if ref != pr && fe.useRef[ref] {
			try(ref, modeZero, mv{}, zeroCost)
			if !static && !n.nearest.isZero() {
				try(ref, modeNearest, n.nearest, interModeCost(&n, modeNearest))
			}
		}
	}
	// Intra when prediction is poor.
	if best.j > fe.intraThreshold {
		m16, j16 := fe.pickIntra16(w, r, c, func(m uint8) int32 { return treeCost(ymodeCT, defaultYmodeProbs[:], int(m)) + fe.refCost[refIntra] })
		if j16 < best.j {
			mi.ref = refIntra
			mi.yMode = m16
			if fe.speed <= 1 && !fe.noBPred {
				if jb := fe.tryBPred(w, mi, idx, r, c, j16); jb < j16 {
					mi.yMode = modeBPred
				}
			}
			mi.uvMode = fe.pickIntraUV(w, r, c, defaultUVModeProbs[:])
			return
		}
	}
	mi.ref = best.ref
	mi.yMode = best.mode
	mi.mv = best.mv
}

// codeResidual predicts the chosen modes into the reconstruction,
// transforms and quantises the residual and reconstructs.
func (fe *frameEnc) codeResidual(w *mbWork, mi *mbInfo, r, c int) {
	rec := fe.rec
	x0, y0 := c*16, r*16
	yo := rec.y.off(x0, y0)
	ys := rec.y.stride
	uo := rec.u.off(x0>>1, y0>>1)
	us := rec.u.stride
	if mi.yMode == modeBPred {
		clear(w.eob[16:])
		clear(w.ac[16:])
	} else {
		clear(w.eob[:])
		clear(w.ac[:])
	}
	if mi.ref != refIntra {
		predictInterMB(&w.ps, fe.refs[mi.ref], mi.mv, r, c, rec)
	} else {
		if mi.yMode == modeBPred {
			for y := 0; y < 16; y++ {
				copy(rec.y.pix[yo+y*ys:yo+y*ys+16], w.sub[y*16:y*16+16])
			}
		} else {
			p := &w.predY[mi.yMode]
			for y := 0; y < 16; y++ {
				copy(rec.y.pix[yo+y*ys:yo+y*ys+16], p[y*16:y*16+16])
			}
		}
		for y := 0; y < 8; y++ {
			copy(rec.u.pix[uo+y*us:uo+y*us+8], w.predC[0][y*8:y*8+8])
			copy(rec.v.pix[uo+y*us:uo+y*us+8], w.predC[1][y*8:y*8+8])
		}
	}
	src := fe.src
	so := src.y.off(x0, y0)
	ss := src.y.stride
	if mi.yMode != modeBPred {
		var dcs, dcOut [16]int16
		for b := 0; b < 16; b++ {
			bo := (b>>2)*4*ss + (b&3)*4
			po := (b>>2)*4*ys + (b&3)*4
			residual4(src.y.pix, so+bo, ss, rec.y.pix, yo+po, ys, &w.in)
			fdct4x4(&w.in, &w.coef[b])
			dcs[b] = w.coef[b][0]
		}
		fwht4x4(&dcs, &w.coef[24])
		w.eob[24], w.ac[24] = quantizeBlock(&w.coef[24], &fe.q.b[qY2], 0, &w.lv[24], &w.dq[24])
		invWHT(&w.dq[24], !w.ac[24], &dcOut)
		for b := 0; b < 16; b++ {
			w.eob[b], w.ac[b] = quantizeBlock(&w.coef[b], &fe.q.b[qY1], 1, &w.lv[b], &w.dq[b])
			w.dq[b][0] = dcOut[b]
			po := (b>>2)*4*ys + (b&3)*4
			blockAdd(&w.dq[b], w.ac[b], rec.y.pix, yo+po, ys)
		}
	}
	// B_PRED luma was reconstructed by tryBPred (levels in w.lv, eob/ac
	// kept from there).
	sco := src.u.off(x0>>1, y0>>1)
	scs := src.u.stride
	for i := 16; i < 24; i++ {
		b := i & 3
		sp, rp := src.u.pix, rec.u.pix
		if i >= 20 {
			sp, rp = src.v.pix, rec.v.pix
		}
		bo := (b>>1)*4*scs + (b&1)*4
		po := (b>>1)*4*us + (b&1)*4
		residual4(sp, sco+bo, scs, rp, uo+po, us, &w.in)
		fdct4x4(&w.in, &w.coef[i])
		w.eob[i], w.ac[i] = quantizeBlock(&w.coef[i], &fe.q.b[qUV], 0, &w.lv[i], &w.dq[i])
		blockAdd(&w.dq[i], w.ac[i], rp, uo+po, us)
	}
	skip := true
	for i := range w.eob {
		if w.eob[i] != 0 {
			skip = false
			break
		}
	}
	mi.skip = skip
}

// tokenizeMB appends the macroblock's tokens to w.toks and updates the
// token contexts (decoder decodeMBTokens / resetTokenContext).
func (fe *frameEnc) tokenizeMB(w *mbWork, mi *mbInfo, c int) {
	above := &fe.aboveCtx[c]
	left := &w.left
	hasY2 := mi.yMode != modeBPred
	if mi.skip {
		for i := 0; i < 8; i++ {
			above[i], left[i] = 0, 0
		}
		if hasY2 {
			above[8], left[8] = 0, 0
		}
		return
	}
	nzf := func(nz bool) uint8 {
		if nz {
			return 1
		}
		return 0
	}
	first, typ := 0, btYDC
	if hasY2 {
		var nz bool
		w.toks, nz = tokenizeBlock(w.toks, &w.lv[24], btY2, 0, w.eob[24], int(above[8]+left[8]))
		above[8], left[8] = nzf(nz), nzf(nz)
		first, typ = 1, btYNoDC
	}
	for i := 0; i < 16; i++ {
		a := &above[i&3]
		l := &left[i>>2]
		var nz bool
		w.toks, nz = tokenizeBlock(w.toks, &w.lv[i], typ, first, w.eob[i], int(*a+*l))
		*a, *l = nzf(nz), nzf(nz)
	}
	for i := 16; i < 24; i++ {
		ai := 4 + (i & 1)
		li := 4 + ((i & 3) >> 1)
		if i > 19 {
			ai += 2
			li += 2
		}
		var nz bool
		w.toks, nz = tokenizeBlock(w.toks, &w.lv[i], btUV, 0, w.eob[i], int(above[ai]+left[li]))
		above[ai], left[li] = nzf(nz), nzf(nz)
	}
}
