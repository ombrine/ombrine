package post

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Loop filter process (spec 7.14).

// lfLimits holds limit, blimit and thresh of the adaptive filter strength
// process (7.14.4), already shifted by BitDepth-8 as the filter mask process
// (7.14.6.2) uses them.
type lfLimits struct {
	limit, blimit, thresh int
}

type loopFilter struct {
	f       *Frame
	bdShift int
	lvlTab  [FRAME_LF_COUNT][MAX_SEGMENTS][TOTAL_REFS_PER_FRAME][2]uint8
	limits  [MAX_LOOP_FILTER + 1]lfLimits
	flatThr int // 1 << (BitDepth-8)
	half    int // 0x80 << (BitDepth-8)
	f4lo    int // -(1 << (BitDepth-1))
	f4hi    int // (1 << (BitDepth-1)) - 1
}

// lfBandRows is the height in mode info rows of the bands the loop filter
// is split into for parallel filtering.
const lfBandRows = 16

// loopFilterFrame runs the loop filter on all planes. All vertical edges
// are filtered before the horizontal ones as in the specification (per
// plane; planes are independent). Within a pass the edges do not
// interact: a filter of length n only runs where the transform blocks on
// both sides are at least n samples deep, so no sample one edge modifies
// is read by another edge of the same pass. Bands of rows can therefore be
// filtered concurrently with bit-exact results.
func loopFilterFrame(f *Frame) {
	var lf loopFilter
	lf.init(f)
	var planes [3]int
	np := 0
	for plane := 0; plane < f.NumPlanes; plane++ {
		if plane == 0 || f.LoopFilterLevel[1+plane] != 0 {
			planes[np] = plane
			np++
		}
	}
	nb := (f.MiRows + lfBandRows - 1) / lfBandRows
	for pass := 0; pass < 2; pass++ {
		forEach(f.Threads, np*nb, func(_, i int) {
			b := i % nb
			lf.planePass(planes[i/nb], pass, b*lfBandRows, min(f.MiRows, (b+1)*lfBandRows))
		})
	}
}

func (lf *loopFilter) setBitDepth(bitDepth int) {
	lf.bdShift = bitDepth - 8
	lf.flatThr = 1 << lf.bdShift
	lf.half = 0x80 << lf.bdShift
	lf.f4lo = -(1 << (bitDepth - 1))
	lf.f4hi = (1 << (bitDepth - 1)) - 1
}

func (lf *loopFilter) init(f *Frame) {
	lf.f = f
	lf.setBitDepth(f.BitDepth)
	// Adaptive filter strength process, limit/blimit/thresh part.
	shift := 0
	if f.LoopFilterSharpness > 4 {
		shift = 2
	} else if f.LoopFilterSharpness > 0 {
		shift = 1
	}
	for lvl := 0; lvl <= MAX_LOOP_FILTER; lvl++ {
		var limit int
		if f.LoopFilterSharpness > 0 {
			limit = clip3(1, 9-f.LoopFilterSharpness, lvl>>shift)
		} else {
			limit = max(1, lvl>>shift)
		}
		blimit := 2*(lvl+2) + limit
		thresh := lvl >> 4
		lf.limits[lvl] = lfLimits{limit << lf.bdShift, blimit << lf.bdShift, thresh << lf.bdShift}
	}
	if !f.DeltaLfPresent {
		for i := 0; i < FRAME_LF_COUNT; i++ {
			for seg := 0; seg < MAX_SEGMENTS; seg++ {
				for ref := 0; ref < TOTAL_REFS_PER_FRAME; ref++ {
					for mt := 0; mt < 2; mt++ {
						lf.lvlTab[i][seg][ref][mt] = uint8(lf.selectLevel(seg, ref, mt, 0, i))
					}
				}
			}
		}
	}
}

// selectLevel is the adaptive filter strength selection process (7.14.5);
// i is ( plane == 0 ) ? pass : ( plane + 1 ).
func (lf *loopFilter) selectLevel(segment, ref, modeType, deltaLF, i int) int {
	f := lf.f
	baseFilterLevel := clip3(0, MAX_LOOP_FILTER, deltaLF+f.LoopFilterLevel[i])
	lvlSeg := baseFilterLevel
	feature := SEG_LVL_ALT_LF_Y_V + i
	if f.SegmentationEnabled && f.FeatureEnabled[segment][feature] {
		lvlSeg = clip3(0, MAX_LOOP_FILTER, f.FeatureData[segment][feature]+lvlSeg)
	}
	if f.LoopFilterDeltaEnabled {
		nShift := uint(lvlSeg>>5) & 31
		if ref == INTRA_FRAME {
			lvlSeg += f.LoopFilterRefDeltas[INTRA_FRAME] << nShift
		} else {
			lvlSeg += (f.LoopFilterRefDeltas[ref] << nShift) + (f.LoopFilterModeDeltas[modeType] << nShift)
		}
		lvlSeg = clip3(0, MAX_LOOP_FILTER, lvlSeg)
	}
	return lvlSeg
}

// level returns lvl of the adaptive filter strength process (7.14.4) for the
// mode info block at index mi.
func (lf *loopFilter) level(mi, i int) int {
	f := lf.f
	seg := 0
	if f.SegmentIds != nil {
		seg = int(f.SegmentIds[mi] & (MAX_SEGMENTS - 1))
	}
	ref, modeType := INTRA_FRAME, 0
	if f.RefFrame0 != nil {
		ref = int(f.RefFrame0[mi])
		if ref <= INTRA_FRAME {
			ref = INTRA_FRAME
		} else {
			if ref >= TOTAL_REFS_PER_FRAME {
				ref = TOTAL_REFS_PER_FRAME - 1
			}
			mode := int(f.YModes[mi])
			if mode >= NEARESTMV && mode != GLOBALMV && mode != GLOBAL_GLOBALMV {
				modeType = 1
			}
		}
	}
	if !f.DeltaLfPresent {
		return int(lf.lvlTab[i][seg][ref][modeType])
	}
	var deltaLF int
	if !f.DeltaLfMulti {
		deltaLF = int(f.DeltaLFs[0][mi])
	} else {
		deltaLF = int(f.DeltaLFs[i][mi])
	}
	return lf.selectLevel(seg, ref, modeType, deltaLF, i)
}

// planePass runs the edge loop filter process (7.14.2) for every edge of one
// plane in one direction whose mode info row is in [rowLo, rowHi) (rowLo a
// multiple of 2).
func (lf *loopFilter) planePass(plane, pass, rowLo, rowHi int) {
	f := lf.f
	subX, subY := f.planeSub(plane)
	rowStep, colStep := 1<<subY, 1<<subX
	buf := f.CurrFrame[plane]
	stride := f.Stride[plane]
	txs := f.LoopfilterTxSizes[min(plane, 1)]
	txCols := f.MiCols >> subX
	lvlIdx := pass
	if plane > 0 {
		lvlIdx = plane + 1
	}
	dx, dy := 1, 0
	step, along := 1, stride // step: across the edge; along: along it
	if pass == 1 {
		dx, dy = 0, 1
		step, along = stride, 1
	}
	isChroma := plane > 0
	for row := rowLo; row < rowHi; row += rowStep {
		y := row * MI_SIZE
		if y >= f.FrameHeight {
			break
		}
		if pass == 1 && y == 0 {
			continue
		}
		r := row | subY
		yP := y >> subY
		prevR := r - (dy << subY)
		for col, next := 0, 0; col < f.MiCols; col = next {
			next = col + colStep
			x := col * MI_SIZE
			if x >= f.FrameWidth {
				break
			}
			if pass == 0 && x == 0 {
				continue
			}
			c := col | subX
			xP := x >> subX
			prevC := c - (dx << subX)
			mi := r*f.MiCols + c
			miSize := int(f.MiSizes[mi])
			if miSize >= BLOCK_SIZES {
				miSize = BLOCK_4X4
			}
			txSz := int(txs[(r>>subY)*txCols+(c>>subX)])
			if txSz >= TX_SIZES_ALL {
				txSz = TX_4X4
			}
			prevTxSz := int(txs[(prevR>>subY)*txCols+(prevC>>subX)])
			if prevTxSz >= TX_SIZES_ALL {
				prevTxSz = TX_4X4
			}
			planeSize := Subsampled_Size[miSize][subX][subY]
			var isBlockEdge, isTxEdge bool
			var baseSize int
			if pass == 0 {
				bw := MI_SIZE
				if planeSize < BLOCK_SIZES {
					bw = Num_4x4_Blocks_Wide[planeSize] * MI_SIZE
				}
				isBlockEdge = xP&(bw-1) == 0
				isTxEdge = xP&(Tx_Width[txSz]-1) == 0
				baseSize = min(Tx_Width[prevTxSz], Tx_Width[txSz])
			} else {
				bh := MI_SIZE
				if planeSize < BLOCK_SIZES {
					bh = Num_4x4_Blocks_High[planeSize] * MI_SIZE
				}
				isBlockEdge = yP&(bh-1) == 0
				isTxEdge = yP&(Tx_Height[txSz]-1) == 0
				baseSize = min(Tx_Height[prevTxSz], Tx_Height[txSz])
			}
			if !isTxEdge {
				// No edge anywhere else in this transform block on this
				// row (pass 1) / before its right end (pass 0): transform
				// blocks are aligned to their size, so skip to the next
				// column a transform block can start at.
				tw := Tx_Width[txSz]
				next = col + ((tw-(xP&(tw-1)))>>2)*colStep
				continue
			}
			if !isBlockEdge && f.Skips[mi] != 0 && f.RefFrame0 != nil && f.RefFrame0[mi] > INTRA_FRAME {
				continue // applyFilter == 0
			}
			lvl := lf.level(mi, lvlIdx)
			if lvl == 0 {
				lvl = lf.level(prevR*f.MiCols+prevC, lvlIdx)
				if lvl == 0 {
					continue
				}
			}
			filterSize := min(16, baseSize)
			if isChroma {
				filterSize = min(8, baseSize)
			}
			lim := &lf.limits[lvl]
			pos := yP*stride + xP
			switch {
			case filterSize == 4:
				for i := 0; i < MI_SIZE; i++ {
					lf.filter4(buf, pos+i*along, step, lim)
				}
			case isChroma:
				for i := 0; i < MI_SIZE; i++ {
					lf.filter6(buf, pos+i*along, step, lim)
				}
			case filterSize == 8:
				for i := 0; i < MI_SIZE; i++ {
					lf.filter8(buf, pos+i*along, step, lim)
				}
			default:
				for i := 0; i < MI_SIZE; i++ {
					lf.filter16(buf, pos+i*along, step, lim)
				}
			}
		}
	}
}

// The sample filtering process (7.14.6) for one sample position, split by
// filterLen. pos is the index of q0 and st the distance between successive
// samples across the edge (1 for vertical edges, the stride for horizontal
// ones). The callers guarantee every touched index is inside the plane.

// filter4: filterSize 4 (filterLen 4).
func (lf *loopFilter) filter4(b []uint16, pos, st int, lim *lfLimits) {
	p1, p0 := int(b[pos-2*st]), int(b[pos-st])
	q0, q1 := int(b[pos]), int(b[pos+st])
	if abs(p1-p0) > lim.limit || abs(q1-q0) > lim.limit || abs(p0-q0)*2+abs(p1-q1)/2 > lim.blimit {
		return
	}
	hev := abs(p1-p0) > lim.thresh || abs(q1-q0) > lim.thresh
	lf.narrow(b, pos, st, hev, p1, p0, q0, q1)
}

// filter6: chroma with filterSize 8 (filterLen 6).
func (lf *loopFilter) filter6(b []uint16, pos, st int, lim *lfLimits) {
	p2, p1, p0 := int(b[pos-3*st]), int(b[pos-2*st]), int(b[pos-st])
	q0, q1, q2 := int(b[pos]), int(b[pos+st]), int(b[pos+2*st])
	l := lim.limit
	if abs(p1-p0) > l || abs(q1-q0) > l || abs(p0-q0)*2+abs(p1-q1)/2 > lim.blimit ||
		abs(p2-p1) > l || abs(q2-q1) > l {
		return
	}
	t := lf.flatThr
	if abs(p1-p0) <= t && abs(q1-q0) <= t && abs(p2-p0) <= t && abs(q2-q0) <= t {
		// Wide filter, log2Size 3, n 2, n2 1.
		b[pos-2*st] = uint16((p2*3 + p1*2 + p0*2 + q0 + 4) >> 3)
		b[pos-st] = uint16((p2 + p1*2 + p0*2 + q0*2 + q1 + 4) >> 3)
		b[pos] = uint16((p1 + p0*2 + q0*2 + q1*2 + q2 + 4) >> 3)
		b[pos+st] = uint16((p0 + q0*2 + q1*2 + q2*3 + 4) >> 3)
		return
	}
	hev := abs(p1-p0) > lim.thresh || abs(q1-q0) > lim.thresh
	lf.narrow(b, pos, st, hev, p1, p0, q0, q1)
}

// filter8: luma with filterSize 8 (filterLen 8).
func (lf *loopFilter) filter8(b []uint16, pos, st int, lim *lfLimits) {
	p3, p2, p1, p0 := int(b[pos-4*st]), int(b[pos-3*st]), int(b[pos-2*st]), int(b[pos-st])
	q0, q1, q2, q3 := int(b[pos]), int(b[pos+st]), int(b[pos+2*st]), int(b[pos+3*st])
	l := lim.limit
	if abs(p1-p0) > l || abs(q1-q0) > l || abs(p0-q0)*2+abs(p1-q1)/2 > lim.blimit ||
		abs(p2-p1) > l || abs(q2-q1) > l || abs(p3-p2) > l || abs(q3-q2) > l {
		return
	}
	t := lf.flatThr
	if abs(p1-p0) <= t && abs(q1-q0) <= t && abs(p2-p0) <= t && abs(q2-q0) <= t &&
		abs(p3-p0) <= t && abs(q3-q0) <= t {
		lf.wide8(b, pos, st, p3, p2, p1, p0, q0, q1, q2, q3)
		return
	}
	hev := abs(p1-p0) > lim.thresh || abs(q1-q0) > lim.thresh
	lf.narrow(b, pos, st, hev, p1, p0, q0, q1)
}

// filter16: luma with filterSize 16 (filterLen 16).
func (lf *loopFilter) filter16(b []uint16, pos, st int, lim *lfLimits) {
	p3, p2, p1, p0 := int(b[pos-4*st]), int(b[pos-3*st]), int(b[pos-2*st]), int(b[pos-st])
	q0, q1, q2, q3 := int(b[pos]), int(b[pos+st]), int(b[pos+2*st]), int(b[pos+3*st])
	l := lim.limit
	if abs(p1-p0) > l || abs(q1-q0) > l || abs(p0-q0)*2+abs(p1-q1)/2 > lim.blimit ||
		abs(p2-p1) > l || abs(q2-q1) > l || abs(p3-p2) > l || abs(q3-q2) > l {
		return
	}
	t := lf.flatThr
	if abs(p1-p0) <= t && abs(q1-q0) <= t && abs(p2-p0) <= t && abs(q2-q0) <= t &&
		abs(p3-p0) <= t && abs(q3-q0) <= t {
		p6, p5, p4 := int(b[pos-7*st]), int(b[pos-6*st]), int(b[pos-5*st])
		q4, q5, q6 := int(b[pos+4*st]), int(b[pos+5*st]), int(b[pos+6*st])
		if abs(p6-p0) <= t && abs(q6-q0) <= t && abs(p5-p0) <= t && abs(q5-q0) <= t &&
			abs(p4-p0) <= t && abs(q4-q0) <= t {
			// Wide filter, log2Size 4, n 6, n2 1.
			b[pos-6*st] = uint16((p6*7 + p5*2 + p4*2 + p3 + p2 + p1 + p0 + q0 + 8) >> 4)
			b[pos-5*st] = uint16((p6*5 + p5*2 + p4*2 + p3*2 + p2 + p1 + p0 + q0 + q1 + 8) >> 4)
			b[pos-4*st] = uint16((p6*4 + p5 + p4*2 + p3*2 + p2*2 + p1 + p0 + q0 + q1 + q2 + 8) >> 4)
			b[pos-3*st] = uint16((p6*3 + p5 + p4 + p3*2 + p2*2 + p1*2 + p0 + q0 + q1 + q2 + q3 + 8) >> 4)
			b[pos-2*st] = uint16((p6*2 + p5 + p4 + p3 + p2*2 + p1*2 + p0*2 + q0 + q1 + q2 + q3 + q4 + 8) >> 4)
			b[pos-st] = uint16((p6 + p5 + p4 + p3 + p2 + p1*2 + p0*2 + q0*2 + q1 + q2 + q3 + q4 + q5 + 8) >> 4)
			b[pos] = uint16((p5 + p4 + p3 + p2 + p1 + p0*2 + q0*2 + q1*2 + q2 + q3 + q4 + q5 + q6 + 8) >> 4)
			b[pos+st] = uint16((p4 + p3 + p2 + p1 + p0 + q0*2 + q1*2 + q2*2 + q3 + q4 + q5 + q6*2 + 8) >> 4)
			b[pos+2*st] = uint16((p3 + p2 + p1 + p0 + q0 + q1*2 + q2*2 + q3*2 + q4 + q5 + q6*3 + 8) >> 4)
			b[pos+3*st] = uint16((p2 + p1 + p0 + q0 + q1 + q2*2 + q3*2 + q4*2 + q5 + q6*4 + 8) >> 4)
			b[pos+4*st] = uint16((p1 + p0 + q0 + q1 + q2 + q3*2 + q4*2 + q5*2 + q6*5 + 8) >> 4)
			b[pos+5*st] = uint16((p0 + q0 + q1 + q2 + q3 + q4*2 + q5*2 + q6*7 + 8) >> 4)
			return
		}
		lf.wide8(b, pos, st, p3, p2, p1, p0, q0, q1, q2, q3)
		return
	}
	hev := abs(p1-p0) > lim.thresh || abs(q1-q0) > lim.thresh
	lf.narrow(b, pos, st, hev, p1, p0, q0, q1)
}

// wide8 is the wide filter process with log2Size 3 for luma (n 3, n2 0).
func (lf *loopFilter) wide8(b []uint16, pos, st, p3, p2, p1, p0, q0, q1, q2, q3 int) {
	b[pos-3*st] = uint16((p3*3 + p2*2 + p1 + p0 + q0 + 4) >> 3)
	b[pos-2*st] = uint16((p3*2 + p2 + p1*2 + p0 + q0 + q1 + 4) >> 3)
	b[pos-st] = uint16((p3 + p2 + p1 + p0*2 + q0 + q1 + q2 + 4) >> 3)
	b[pos] = uint16((p2 + p1 + p0 + q0*2 + q1 + q2 + q3 + 4) >> 3)
	b[pos+st] = uint16((p1 + p0 + q0 + q1*2 + q2 + q3*2 + 4) >> 3)
	b[pos+2*st] = uint16((p0 + q0 + q1 + q2*2 + q3*3 + 4) >> 3)
}

// narrow is the narrow filter process (7.14.6.3).
func (lf *loopFilter) narrow(b []uint16, pos, st int, hev bool, p1, p0, q0, q1 int) {
	lo, hi, half := lf.f4lo, lf.f4hi, lf.half
	ps1, ps0, qs0, qs1 := p1-half, p0-half, q0-half, q1-half
	filter := 0
	if hev {
		filter = clip3(lo, hi, ps1-qs1)
	}
	filter = clip3(lo, hi, filter+3*(qs0-ps0))
	filter1 := clip3(lo, hi, filter+4) >> 3
	filter2 := clip3(lo, hi, filter+3) >> 3
	b[pos] = uint16(clip3(lo, hi, qs0-filter1) + half)
	b[pos-st] = uint16(clip3(lo, hi, ps0+filter2) + half)
	if !hev {
		filter = (filter1 + 1) >> 1
		b[pos+st] = uint16(clip3(lo, hi, qs1-filter) + half)
		b[pos-2*st] = uint16(clip3(lo, hi, ps1+filter) + half)
	}
}
