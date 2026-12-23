package post

// A deliberately literal transcription of the specification's pseudo-code
// for 7.14 - 7.17 on whole-frame 2D arrays (CurrFrame, CdefFrame,
// UpscaledCurrFrame, UpscaledCdefFrame, LrFrame), used to check the
// optimised, in-place implementation sample for sample.

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

type refPlanes [3][][]int

type refDec struct {
	f    *Frame
	curr refPlanes
}

func refApply(f *Frame) refPlanes {
	d := &refDec{f: f}
	for p := 0; p < f.NumPlanes; p++ {
		subX, subY := f.planeSub(p)
		w, h := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
		d.curr[p] = make([][]int, h)
		for y := 0; y < h; y++ {
			d.curr[p][y] = make([]int, w)
			for x := 0; x < w; x++ {
				d.curr[p][y][x] = int(f.CurrFrame[p][y*f.Stride[p]+x])
			}
		}
	}
	if f.LoopFilterLevel[0] != 0 || f.LoopFilterLevel[1] != 0 {
		d.loopFilter()
	}
	cdefFrame := d.cdef()
	upCdef := d.upscale(cdefFrame)
	upCurr := d.upscale(d.curr)
	return d.loopRestoration(upCurr, upCdef)
}

func (d *refDec) clone(src refPlanes) refPlanes {
	var out refPlanes
	for p := 0; p < d.f.NumPlanes; p++ {
		out[p] = make([][]int, len(src[p]))
		for y := range src[p] {
			out[p][y] = append([]int(nil), src[p][y]...)
		}
	}
	return out
}

// ---- 7.14 loop filter ----

func (d *refDec) loopFilter() {
	f := d.f
	for plane := 0; plane < f.NumPlanes; plane++ {
		if plane == 0 || f.LoopFilterLevel[1+plane] != 0 {
			for pass := 0; pass < 2; pass++ {
				rowStep, colStep := 1, 1
				if plane > 0 {
					rowStep, colStep = 1<<f.SubsamplingY, 1<<f.SubsamplingX
				}
				for row := 0; row < f.MiRows; row += rowStep {
					for col := 0; col < f.MiCols; col += colStep {
						d.edge(plane, pass, row, col)
					}
				}
			}
		}
	}
}

func (d *refDec) txSize(plane, row, col int) int {
	f := d.f
	if plane == 0 {
		return int(f.LoopfilterTxSizes[0][row*f.MiCols+col])
	}
	return int(f.LoopfilterTxSizes[1][row*(f.MiCols>>f.SubsamplingX)+col])
}

func (d *refDec) edge(plane, pass, row, col int) {
	f := d.f
	subX, subY := f.planeSub(plane)
	dx, dy := 1, 0
	if pass == 1 {
		dx, dy = 0, 1
	}
	x := col * MI_SIZE
	y := row * MI_SIZE
	row |= subY
	col |= subX
	onScreen := true
	if x >= f.FrameWidth || y >= f.FrameHeight || (pass == 0 && x == 0) || (pass == 1 && y == 0) {
		onScreen = false
	}
	if !onScreen {
		return
	}
	xP, yP := x>>subX, y>>subY
	prevRow := row - (dy << subY)
	prevCol := col - (dx << subX)
	miSize := int(f.MiSizes[row*f.MiCols+col])
	txSz := d.txSize(plane, row>>subY, col>>subX)
	planeSize := Subsampled_Size[miSize][subX][subY]
	skip := f.Skips[row*f.MiCols+col] != 0
	isIntra := f.RefFrame0 == nil || f.RefFrame0[row*f.MiCols+col] <= INTRA_FRAME
	prevTxSz := d.txSize(plane, prevRow>>subY, prevCol>>subX)
	isBlockEdge := false
	if pass == 0 && xP%(Num_4x4_Blocks_Wide[planeSize]*4) == 0 {
		isBlockEdge = true
	} else if pass == 1 && yP%(Num_4x4_Blocks_High[planeSize]*4) == 0 {
		isBlockEdge = true
	}
	isTxEdge := false
	if pass == 0 && xP%Tx_Width[txSz] == 0 {
		isTxEdge = true
	} else if pass == 1 && yP%Tx_Height[txSz] == 0 {
		isTxEdge = true
	}
	applyFilter := false
	if !isTxEdge {
		applyFilter = false
	} else if isBlockEdge || !skip || isIntra {
		applyFilter = true
	}
	// 7.14.3 filter size
	var baseSize int
	if pass == 0 {
		baseSize = min(Tx_Width[prevTxSz], Tx_Width[txSz])
	} else {
		baseSize = min(Tx_Height[prevTxSz], Tx_Height[txSz])
	}
	filterSize := min(16, baseSize)
	if plane > 0 {
		filterSize = min(8, baseSize)
	}
	lvl, limit, blimit, thresh := d.strength(row, col, plane, pass)
	if lvl == 0 {
		lvl, limit, blimit, thresh = d.strength(prevRow, prevCol, plane, pass)
	}
	for i := 0; i < MI_SIZE; i++ {
		if applyFilter && lvl > 0 {
			d.sampleFilter(xP+dy*i, yP+dx*i, plane, limit, blimit, thresh, dx, dy, filterSize)
		}
	}
}

func (d *refDec) strength(row, col, plane, pass int) (lvl, limit, blimit, thresh int) {
	f := d.f
	mi := row*f.MiCols + col
	segment := 0
	if f.SegmentIds != nil {
		segment = int(f.SegmentIds[mi])
	}
	ref := INTRA_FRAME
	mode := 0
	if f.RefFrame0 != nil {
		ref = int(f.RefFrame0[mi])
		mode = int(f.YModes[mi])
	}
	modeType := 0
	if mode >= NEARESTMV && mode != GLOBALMV && mode != GLOBAL_GLOBALMV {
		modeType = 1
	}
	deltaLF := 0
	if f.DeltaLfPresent {
		if !f.DeltaLfMulti {
			deltaLF = int(f.DeltaLFs[0][mi])
		} else {
			i := pass
			if plane > 0 {
				i = plane + 1
			}
			deltaLF = int(f.DeltaLFs[i][mi])
		}
	}
	// 7.14.5
	i := pass
	if plane > 0 {
		i = plane + 1
	}
	baseFilterLevel := clip3(0, MAX_LOOP_FILTER, deltaLF+f.LoopFilterLevel[i])
	lvlSeg := baseFilterLevel
	feature := SEG_LVL_ALT_LF_Y_V + i
	if f.SegmentationEnabled && f.FeatureEnabled[segment][feature] {
		lvlSeg = f.FeatureData[segment][feature] + lvlSeg
		lvlSeg = clip3(0, MAX_LOOP_FILTER, lvlSeg)
	}
	if f.LoopFilterDeltaEnabled {
		nShift := lvlSeg >> 5
		if ref == INTRA_FRAME {
			lvlSeg = lvlSeg + (f.LoopFilterRefDeltas[INTRA_FRAME] << nShift)
		} else {
			lvlSeg = lvlSeg + (f.LoopFilterRefDeltas[ref] << nShift) + (f.LoopFilterModeDeltas[modeType] << nShift)
		}
		lvlSeg = clip3(0, MAX_LOOP_FILTER, lvlSeg)
	}
	lvl = lvlSeg
	shift := 0
	if f.LoopFilterSharpness > 4 {
		shift = 2
	} else if f.LoopFilterSharpness > 0 {
		shift = 1
	}
	if f.LoopFilterSharpness > 0 {
		limit = clip3(1, 9-f.LoopFilterSharpness, lvl>>shift)
	} else {
		limit = max(1, lvl>>shift)
	}
	blimit = 2*(lvl+2) + limit
	thresh = lvl >> 4
	return
}

func (d *refDec) sampleFilter(x, y, plane, limit, blimit, thresh, dx, dy, filterSize int) {
	f := d.f
	F := d.curr[plane]
	at := func(k int) int { return F[y+dy*k][x+dx*k] }
	q0, q1, q2, q3 := at(0), at(1), at(2), at(3)
	p0, p1, p2, p3 := at(-1), at(-2), at(-3), at(-4)
	bd := f.BitDepth
	hevMask := false
	threshBd := thresh << (bd - 8)
	hevMask = hevMask || abs(p1-p0) > threshBd
	hevMask = hevMask || abs(q1-q0) > threshBd
	var filterLen int
	switch {
	case filterSize == 4:
		filterLen = 4
	case plane != 0:
		filterLen = 6
	case filterSize == 8:
		filterLen = 8
	default:
		filterLen = 16
	}
	limitBd := limit << (bd - 8)
	blimitBd := blimit << (bd - 8)
	mask := false
	mask = mask || abs(p1-p0) > limitBd
	mask = mask || abs(q1-q0) > limitBd
	mask = mask || abs(p0-q0)*2+abs(p1-q1)/2 > blimitBd
	if filterLen >= 6 {
		mask = mask || abs(p2-p1) > limitBd
		mask = mask || abs(q2-q1) > limitBd
	}
	if filterLen >= 8 {
		mask = mask || abs(p3-p2) > limitBd
		mask = mask || abs(q3-q2) > limitBd
	}
	filterMask := !mask
	thresholdBd := 1 << (bd - 8)
	flatMask := false
	if filterSize >= 8 {
		m := false
		m = m || abs(p1-p0) > thresholdBd
		m = m || abs(q1-q0) > thresholdBd
		m = m || abs(p2-p0) > thresholdBd
		m = m || abs(q2-q0) > thresholdBd
		if filterLen >= 8 {
			m = m || abs(p3-p0) > thresholdBd
			m = m || abs(q3-q0) > thresholdBd
		}
		flatMask = !m
	}
	flatMask2 := false
	if filterSize >= 16 {
		q4, q5, q6 := at(4), at(5), at(6)
		p4, p5, p6 := at(-5), at(-6), at(-7)
		m := false
		m = m || abs(p6-p0) > thresholdBd
		m = m || abs(q6-q0) > thresholdBd
		m = m || abs(p5-p0) > thresholdBd
		m = m || abs(q5-q0) > thresholdBd
		m = m || abs(p4-p0) > thresholdBd
		m = m || abs(q4-q0) > thresholdBd
		flatMask2 = !m
	}
	switch {
	case !filterMask:
	case filterSize == 4 || !flatMask:
		d.narrow(hevMask, x, y, plane, dx, dy)
	case filterSize == 8 || !flatMask2:
		d.wide(x, y, plane, dx, dy, 3)
	default:
		d.wide(x, y, plane, dx, dy, 4)
	}
}

func (d *refDec) narrow(hevMask bool, x, y, plane, dx, dy int) {
	bd := d.f.BitDepth
	F := d.curr[plane]
	c4 := func(v int) int { return clip3(-(1 << (bd - 1)), (1<<(bd-1))-1, v) }
	q0 := F[y][x]
	q1 := F[y+dy][x+dx]
	p0 := F[y-dy][x-dx]
	p1 := F[y-dy*2][x-dx*2]
	o := 0x80 << (bd - 8)
	ps1, ps0, qs0, qs1 := p1-o, p0-o, q0-o, q1-o
	filter := 0
	if hevMask {
		filter = c4(ps1 - qs1)
	}
	filter = c4(filter + 3*(qs0-ps0))
	filter1 := c4(filter+4) >> 3
	filter2 := c4(filter+3) >> 3
	F[y][x] = c4(qs0-filter1) + o
	F[y-dy][x-dx] = c4(ps0+filter2) + o
	if !hevMask {
		filter = round2(filter1, 1)
		F[y+dy][x+dx] = c4(qs1-filter) + o
		F[y-dy*2][x-dx*2] = c4(ps1+filter) + o
	}
}

func (d *refDec) wide(x, y, plane, dx, dy, log2Size int) {
	F := d.curr[plane]
	var n, n2 int
	switch {
	case log2Size == 4:
		n = 6
	case plane == 0:
		n = 3
	default:
		n = 2
	}
	if log2Size == 3 && plane == 0 {
		n2 = 0
	} else {
		n2 = 1
	}
	out := map[int]int{}
	for i := -n; i < n; i++ {
		t := 0
		for j := -n; j <= n; j++ {
			p := clip3(-(n + 1), n, i+j)
			tap := 1
			if abs(j) <= n2 {
				tap = 2
			}
			t += F[y+p*dy][x+p*dx] * tap
		}
		out[i] = round2(t, log2Size)
	}
	for i := -n; i < n; i++ {
		F[y+i*dy][x+i*dx] = out[i]
	}
}

// ---- 7.15 CDEF ----

func (d *refDec) cdef() refPlanes {
	f := d.f
	cdefFrame := d.clone(d.curr)
	for r := 0; r < f.MiRows; r += 2 {
		for c := 0; c < f.MiCols; c += 2 {
			baseR, baseC := r&^15, c&^15
			idx := -1
			if f.CdefEnabled {
				idx = int(f.CdefIdx[(baseR>>4)*CdefCols(f.MiCols)+(baseC>>4)])
			}
			d.cdefBlock(cdefFrame, r, c, idx)
		}
	}
	return cdefFrame
}

func (d *refDec) cdefBlock(cdefFrame refPlanes, r, c, idx int) {
	f := d.f
	if idx == -1 {
		return // the copy was made by clone
	}
	coeffShift := f.BitDepth - 8
	sk := func(r, c int) bool { return f.Skips[r*f.MiCols+c] != 0 }
	skip := sk(r, c) && sk(r+1, c) && sk(r, c+1) && sk(r+1, c+1)
	if skip {
		return
	}
	yDir, vr := d.cdefDirection(r, c)
	priStr := f.CdefYPriStrength[idx] << coeffShift
	secStr := f.CdefYSecStrength[idx] << coeffShift
	dir := yDir
	if priStr == 0 {
		dir = 0
	}
	varStr := 0
	if (vr >> 6) != 0 {
		varStr = min(floorLog2(vr>>6), 12)
	}
	if vr != 0 {
		priStr = (priStr*(4+varStr) + 8) >> 4
	} else {
		priStr = 0
	}
	damping := f.CdefDamping + coeffShift
	d.cdefFilter(cdefFrame, 0, r, c, priStr, secStr, damping, dir)
	if f.NumPlanes == 1 {
		return
	}
	priStr = f.CdefUVPriStrength[idx] << coeffShift
	secStr = f.CdefUVSecStrength[idx] << coeffShift
	dir = Cdef_Uv_Dir[f.SubsamplingX][f.SubsamplingY][yDir]
	if priStr == 0 {
		dir = 0
	}
	damping = f.CdefDamping + coeffShift - 1
	d.cdefFilter(cdefFrame, 1, r, c, priStr, secStr, damping, dir)
	d.cdefFilter(cdefFrame, 2, r, c, priStr, secStr, damping, dir)
}

func (d *refDec) cdefDirection(r, c int) (yDir, vr int) {
	f := d.f
	var cost [8]int
	var partial [8][15]int
	bestCost := 0
	x0 := c << MI_SIZE_LOG2
	y0 := r << MI_SIZE_LOG2
	for i := 0; i < 8; i++ {
		for j := 0; j < 8; j++ {
			x := (d.curr[0][y0+i][x0+j] >> (f.BitDepth - 8)) - 128
			partial[0][i+j] += x
			partial[1][i+j/2] += x
			partial[2][i] += x
			partial[3][3+i-j/2] += x
			partial[4][7+i-j] += x
			partial[5][3-i/2+j] += x
			partial[6][j] += x
			partial[7][i/2+j] += x
		}
	}
	for i := 0; i < 8; i++ {
		cost[2] += partial[2][i] * partial[2][i]
		cost[6] += partial[6][i] * partial[6][i]
	}
	cost[2] *= Div_Table[8]
	cost[6] *= Div_Table[8]
	for i := 0; i < 7; i++ {
		cost[0] += (partial[0][i]*partial[0][i] + partial[0][14-i]*partial[0][14-i]) * Div_Table[i+1]
		cost[4] += (partial[4][i]*partial[4][i] + partial[4][14-i]*partial[4][14-i]) * Div_Table[i+1]
	}
	cost[0] += partial[0][7] * partial[0][7] * Div_Table[8]
	cost[4] += partial[4][7] * partial[4][7] * Div_Table[8]
	for i := 1; i < 8; i += 2 {
		for j := 0; j < 4+1; j++ {
			cost[i] += partial[i][3+j] * partial[i][3+j]
		}
		cost[i] *= Div_Table[8]
		for j := 0; j < 4-1; j++ {
			cost[i] += (partial[i][j]*partial[i][j] + partial[i][10-j]*partial[i][10-j]) * Div_Table[2*j+2]
		}
	}
	for i := 0; i < 8; i++ {
		if cost[i] > bestCost {
			bestCost = cost[i]
			yDir = i
		}
	}
	vr = (bestCost - cost[(yDir+4)&7]) >> 10
	return
}

func refConstrain(diff, threshold, damping int) int {
	if threshold == 0 {
		return 0
	}
	dampingAdj := max(0, damping-floorLog2(threshold))
	sign := 1
	if diff < 0 {
		sign = -1
	}
	return sign * clip3(0, abs(diff), threshold-(abs(diff)>>dampingAdj))
}

func (d *refDec) cdefFilter(cdefFrame refPlanes, plane, r, c, priStr, secStr, damping, dir int) {
	f := d.f
	coeffShift := f.BitDepth - 8
	subX, subY := f.planeSub(plane)
	x0 := (c * MI_SIZE) >> subX
	y0 := (r * MI_SIZE) >> subY
	w := 8 >> subX
	h := 8 >> subY
	getAt := func(i, j, dir, k, sign int) (int, bool) {
		y := y0 + i + sign*Cdef_Directions[dir][k][0]
		x := x0 + j + sign*Cdef_Directions[dir][k][1]
		candidateR := (y << subY) >> MI_SIZE_LOG2
		candidateC := (x << subX) >> MI_SIZE_LOG2
		if candidateC >= 0 && candidateC < f.MiCols && candidateR >= 0 && candidateR < f.MiRows {
			return d.curr[plane][y][x], true
		}
		return 0, false
	}
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			sum := 0
			x := d.curr[plane][y0+i][x0+j]
			mx, mn := x, x
			for k := 0; k < 2; k++ {
				for sign := -1; sign <= 1; sign += 2 {
					p, ok := getAt(i, j, dir, k, sign)
					if ok {
						sum += Cdef_Pri_Taps[(priStr>>coeffShift)&1][k] * refConstrain(p-x, priStr, damping)
						mx = max(p, mx)
						mn = min(p, mn)
					}
					for dirOff := -2; dirOff <= 2; dirOff += 4 {
						s, ok := getAt(i, j, (dir+dirOff)&7, k, sign)
						if ok {
							sum += Cdef_Sec_Taps[(priStr>>coeffShift)&1][k] * refConstrain(s-x, secStr, damping)
							mx = max(s, mx)
							mn = min(s, mn)
						}
					}
				}
			}
			neg := 0
			if sum < 0 {
				neg = 1
			}
			cdefFrame[plane][y0+i][x0+j] = clip3(mn, mx, x+((8+sum-neg)>>4))
		}
	}
}

// ---- 7.16 upscaling ----

func (d *refDec) upscale(frame refPlanes) refPlanes {
	f := d.f
	if !f.UseSuperres {
		return frame
	}
	var out refPlanes
	for plane := 0; plane < f.NumPlanes; plane++ {
		subX, subY := f.planeSub(plane)
		downscaledPlaneW := round2(f.FrameWidth, subX)
		upscaledPlaneW := round2(f.UpscaledWidth, subX)
		planeH := round2(f.FrameHeight, subY)
		stepX := ((downscaledPlaneW << SUPERRES_SCALE_BITS) + (upscaledPlaneW / 2)) / upscaledPlaneW
		err := (upscaledPlaneW * stepX) - (downscaledPlaneW << SUPERRES_SCALE_BITS)
		initialSubpelX := (-((upscaledPlaneW-downscaledPlaneW)<<(SUPERRES_SCALE_BITS-1))+upscaledPlaneW/2)/upscaledPlaneW +
			(1 << (SUPERRES_EXTRA_BITS - 1)) - err/2
		initialSubpelX &= SUPERRES_SCALE_MASK
		miW := f.MiCols >> subX
		minX := 0
		maxX := miW*MI_SIZE - 1
		out[plane] = make([][]int, planeH)
		for y := 0; y < planeH; y++ {
			out[plane][y] = make([]int, upscaledPlaneW)
			for x := 0; x < upscaledPlaneW; x++ {
				srcX := -(1 << SUPERRES_SCALE_BITS) + initialSubpelX + x*stepX
				srcXPx := srcX >> SUPERRES_SCALE_BITS
				srcXSubpel := (srcX & SUPERRES_SCALE_MASK) >> SUPERRES_EXTRA_BITS
				sum := 0
				for k := 0; k < SUPERRES_FILTER_TAPS; k++ {
					sampleX := clip3(minX, maxX, srcXPx+(k-SUPERRES_FILTER_OFFSET))
					px := frame[plane][y][sampleX]
					sum += px * Upscale_Filter[srcXSubpel][k]
				}
				out[plane][y][x] = clip3(0, (1<<f.BitDepth)-1, round2(sum, FILTER_BITS))
			}
		}
	}
	return out
}

// ---- 7.17 loop restoration ----

type refLr struct {
	d                        *refDec
	upCurr, upCdef, lrFrame  refPlanes
	stripeStartY, stripeEndY int
	planeEndX, planeEndY     int
}

func (d *refDec) loopRestoration(upCurr, upCdef refPlanes) refPlanes {
	f := d.f
	lr := &refLr{d: d, upCurr: upCurr, upCdef: upCdef, lrFrame: d.clone(upCdef)}
	if !f.usesLr() {
		return lr.lrFrame
	}
	for y := 0; y < f.FrameHeight; y += MI_SIZE {
		for x := 0; x < f.UpscaledWidth; x += MI_SIZE {
			for plane := 0; plane < f.NumPlanes; plane++ {
				if f.FrameRestorationType[plane] != RESTORE_NONE {
					lr.block(plane, y>>MI_SIZE_LOG2, x>>MI_SIZE_LOG2)
				}
			}
		}
	}
	return lr.lrFrame
}

func (lr *refLr) block(plane, row, col int) {
	f := lr.d.f
	lumaY := row * MI_SIZE
	stripeNum := (lumaY + 8) / 64
	subX, subY := f.planeSub(plane)
	lr.stripeStartY = (-8 + stripeNum*64) >> subY
	lr.stripeEndY = lr.stripeStartY + (64 >> subY) - 1
	unitSize := f.LoopRestorationSize[plane]
	unitRows := CountUnitsInFrame(unitSize, round2(f.FrameHeight, subY))
	unitCols := CountUnitsInFrame(unitSize, round2(f.UpscaledWidth, subX))
	unitRow := min(unitRows-1, ((row*MI_SIZE+8)>>subY)/unitSize)
	unitCol := min(unitCols-1, ((col*MI_SIZE)>>subX)/unitSize)
	lr.planeEndX = round2(f.UpscaledWidth, subX) - 1
	lr.planeEndY = round2(f.FrameHeight, subY) - 1
	x := (col * MI_SIZE) >> subX
	y := (row * MI_SIZE) >> subY
	w := min(MI_SIZE>>subX, lr.planeEndX-x+1)
	h := min(MI_SIZE>>subY, lr.planeEndY-y+1)
	u := &f.LrUnits[plane][unitRow*unitCols+unitCol]
	switch u.Type {
	case RESTORE_WIENER:
		lr.wiener(plane, u, x, y, w, h)
	case RESTORE_SGRPROJ:
		lr.selfGuided(plane, u, x, y, w, h)
	}
}

func (lr *refLr) src(plane, x, y int) int {
	x = min(lr.planeEndX, x)
	x = max(0, x)
	y = min(lr.planeEndY, y)
	y = max(0, y)
	if y < lr.stripeStartY {
		y = max(lr.stripeStartY-2, y)
		return lr.upCurr[plane][y][x]
	} else if y > lr.stripeEndY {
		y = min(lr.stripeEndY+2, y)
		return lr.upCurr[plane][y][x]
	}
	return lr.upCdef[plane][y][x]
}

func (lr *refLr) selfGuided(plane int, u *LrUnit, x, y, w, h int) {
	f := lr.d.f
	set := int(u.SgrSet)
	flt0 := lr.boxFilter(plane, x, y, w, h, set, 0)
	flt1 := lr.boxFilter(plane, x, y, w, h, set, 1)
	w0 := int(u.SgrXqd[0])
	w1 := int(u.SgrXqd[1])
	w2 := (1 << SGRPROJ_PRJ_BITS) - w0 - w1
	r0 := Sgr_Params[set][0]
	r1 := Sgr_Params[set][2]
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			uu := lr.upCdef[plane][y+i][x+j] << SGRPROJ_RST_BITS
			v := w1 * uu
			if r0 != 0 {
				v += w0 * flt0[i][j]
			} else {
				v += w0 * uu
			}
			if r1 != 0 {
				v += w2 * flt1[i][j]
			} else {
				v += w2 * uu
			}
			s := round2(v, SGRPROJ_RST_BITS+SGRPROJ_PRJ_BITS)
			lr.lrFrame[plane][y+i][x+j] = clip3(0, (1<<f.BitDepth)-1, s)
		}
	}
}

func (lr *refLr) boxFilter(plane, x, y, w, h, set, pass int) [][]int {
	f := lr.d.f
	r := Sgr_Params[set][pass*2+0]
	if r == 0 {
		return nil
	}
	eps := Sgr_Params[set][pass*2+1]
	A := map[[2]int]int{}
	B := map[[2]int]int{}
	n := (2*r + 1) * (2*r + 1)
	n2e := n * n * eps
	s := ((1 << SGRPROJ_MTABLE_BITS) + n2e/2) / n2e
	for i := -1; i < h+1; i++ {
		for j := -1; j < w+1; j++ {
			a, b := 0, 0
			for dy := -r; dy <= r; dy++ {
				for dx := -r; dx <= r; dx++ {
					c := lr.src(plane, x+j+dx, y+i+dy)
					a += c * c
					b += c
				}
			}
			a = round2(a, 2*(f.BitDepth-8))
			dd := round2(b, f.BitDepth-8)
			p := max(0, a*n-dd*dd)
			z := int(round2i64(int64(p)*int64(s), SGRPROJ_MTABLE_BITS))
			var a2 int
			if z >= 255 {
				a2 = 256
			} else if z == 0 {
				a2 = 1
			} else {
				a2 = ((z << SGRPROJ_SGR_BITS) + (z / 2)) / (z + 1)
			}
			oneOverN := ((1 << SGRPROJ_RECIP_BITS) + (n / 2)) / n
			b2 := int64((1<<SGRPROJ_SGR_BITS)-a2) * int64(b) * int64(oneOverN)
			A[[2]int{i, j}] = a2
			B[[2]int{i, j}] = int(round2i64(b2, SGRPROJ_RECIP_BITS))
		}
	}
	F := make([][]int, h)
	for i := 0; i < h; i++ {
		F[i] = make([]int, w)
		shift := 5
		if pass == 0 && (i&1) != 0 {
			shift = 4
		}
		for j := 0; j < w; j++ {
			a, b := 0, 0
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					var weight int
					if pass == 0 {
						if ((i + dy) & 1) != 0 {
							if dx == 0 {
								weight = 6
							} else {
								weight = 5
							}
						} else {
							weight = 0
						}
					} else {
						if dx == 0 || dy == 0 {
							weight = 4
						} else {
							weight = 3
						}
					}
					a += weight * A[[2]int{i + dy, j + dx}]
					b += weight * B[[2]int{i + dy, j + dx}]
				}
			}
			v := a*lr.upCdef[plane][y+i][x+j] + b
			F[i][j] = round2(v, SGRPROJ_SGR_BITS+shift-SGRPROJ_RST_BITS)
		}
	}
	return F
}

func (lr *refLr) wiener(plane int, u *LrUnit, x, y, w, h int) {
	f := lr.d.f
	interRound0, interRound1 := 3, 11
	if f.BitDepth == 12 {
		interRound0, interRound1 = 5, 9
	}
	var vfilter, hfilter [7]int
	wienerCoeff(&u.Wiener[0], &vfilter)
	wienerCoeff(&u.Wiener[1], &hfilter)
	offset := 1 << (f.BitDepth + FILTER_BITS - interRound0 - 1)
	limit := (1 << (f.BitDepth + 1 + FILTER_BITS - interRound0)) - 1
	intermediate := make([][]int, h+6)
	for r := 0; r < h+6; r++ {
		intermediate[r] = make([]int, w)
		for c := 0; c < w; c++ {
			s := 0
			for t := 0; t < 7; t++ {
				s += hfilter[t] * lr.src(plane, x+c+t-3, y+r-3)
			}
			v := round2(s, interRound0)
			intermediate[r][c] = clip3(-offset, limit-offset, v)
		}
	}
	for r := 0; r < h; r++ {
		for c := 0; c < w; c++ {
			s := 0
			for t := 0; t < 7; t++ {
				s += vfilter[t] * intermediate[r+t][c]
			}
			v := round2(s, interRound1)
			lr.lrFrame[plane][y+r][x+c] = clip3(0, (1<<f.BitDepth)-1, v)
		}
	}
}

// round2i64 is Round2 on int64 (products that overflow 32-bit int).
func round2i64(x int64, n int) int64 {
	if n == 0 {
		return x
	}
	return (x + (1 << (n - 1))) >> n
}
