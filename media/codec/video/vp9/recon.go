// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import (
	"sync/atomic"

	"browser/media/codec/video/vp9/internal/ipred"
	"browser/media/codec/video/vp9/internal/itx"
	"browser/media/codec/video/vp9/internal/mc"
)

// emuSize bounds the edge-emulation buffer: a 64-wide block with a 2:1
// scaled reference reads ((63*32+15)>>4)+1+7 = 135 samples per row.
const emuSize = 144

// workerScratch is per-worker reconstruction scratch memory.
type workerScratch struct {
	coef  [32 * 32]int32
	emu8  [emuSize * emuSize]uint8
	emu16 [emuSize * emuSize]uint16
}

// reconRow reconstructs superblock row sbRow of tile column t.
func reconRow[P pixel](fs *frameState, ws *workerScratch, t *tileState, sbRow int) {
	row := &t.ring[sbRow%len(t.ring)]
	pidx := t.col*fs.sbRows + sbRow
	pprog := &fs.parseProg[pidx]
	rprog := &fs.reconProg[pidx]
	var above *atomic.Int32
	if sbRow > 0 {
		above = &fs.reconProg[pidx-1]
	}
	pl := planes[P](fs.buf)
	nsb := int32((t.colEnd - t.colStart + 7) >> 3)
	for i := int32(0); i < nsb; i++ {
		if !fs.waitProg(pprog, i+1) {
			return
		}
		if above != nil && !fs.waitProg(above, i+1) {
			return
		}
		sb := &row.sbs[i]
		cp := 0
		for _, bi := range sb.blocks {
			cp = reconBlock(fs, ws, t, pl, &fs.blocks[bi], sb.coefs, cp)
		}
		fs.publish(rprog, i+1)
	}
}

// reconBlock reconstructs one block and returns the new coefficient
// stream position.
func reconBlock[P pixel](fs *frameState, ws *workerScratch, t *tileState, pl [3][]P, b *blockInfo, coefs []int32, cp int) int {
	h := fs.h
	miRow, miCol := int(b.miRow), int(b.miCol)
	bw := int(num8x8W[b.bsize])
	bh := int(num8x8H[b.bsize])
	bwl := int(bWidthLog2[b.bsize]) // log2 of the width in 4x4 units
	if b.bsize < block8x8 {
		bwl = 1
	}
	toRight := (fs.miCols - bw - miCol) * 64
	toBottom := (fs.miRows - bh - miRow) * 64
	bd := h.bitDepth

	if !b.isInter {
		haveAboveMI := miRow > 0
		haveLeftMI := miCol > t.colStart
		for p := 0; p < 3; p++ {
			ssx, ssy := 0, 0
			txSize := b.txSize
			mode := b.yMode
			if p > 0 {
				ssx, ssy = h.ssx, h.ssy
				txSize = uvTxSize(b.bsize, b.txSize, ssx, ssy)
				mode = b.uvMode
			}
			n4w := (bw << 1) >> uint(ssx)
			n4h := (bh << 1) >> uint(ssy)
			maxW, maxH := n4w, n4h
			if toRight < 0 {
				maxW += toRight >> uint(5+ssx)
			}
			if toBottom < 0 {
				maxH += toBottom >> uint(5+ssy)
			}
			step := 1 << txSize
			bwPlane := 1 << uint(bwl-ssx)
			stride := fs.buf.stride[p]
			x0 := (miCol * 8) >> uint(ssx)
			y0 := (miRow * 8) >> uint(ssy)
			maxX := ((fs.miCols * 8) >> uint(ssx)) - 1
			maxY := ((fs.miRows * 8) >> uint(ssy)) - 1
			for r := 0; r < maxH; r += step {
				for c := 0; c < maxW; c += step {
					m := mode
					if p == 0 && b.bsize < block8x8 {
						m = b.subModes[(r<<1)+c]
					}
					blk := ipred.Block{
						X: x0 + 4*c, Y: y0 + 4*r, TxSize: int(txSize), Mode: int(m),
						HaveLeft:       c > 0 || haveLeftMI,
						HaveAbove:      r > 0 || haveAboveMI,
						HaveAboveRight: c+step < bwPlane,
						MaxX:           maxX, MaxY: maxY, BitDepth: bd,
					}
					ipred.Predict(pl[p], stride, &blk)
					if !b.skip {
						txType := 0
						if p == 0 && !h.lossless {
							txType = int(intraModeToTxType[m])
						}
						cp = addResidual(ws, pl[p], (y0+4*r)*stride+x0+4*c, stride, coefs, cp, int(txSize), txType, h.lossless, bd)
					}
				}
			}
		}
		return cp
	}

	// Inter prediction.
	isCompound := b.hasSecondRef()
	for ref := 0; ref < 1+b2i(isCompound); ref++ {
		rf := int(b.refFrame[ref])
		if rf < refLast || rf > refAltref {
			continue
		}
		refBuf := fs.refs[rf-1]
		sf := &fs.sf[rf-1]
		if refBuf == nil || !sf.valid() {
			continue
		}
		refPlanes := planes[P](refBuf)
		scaled := sf.scaled()
		for p := 0; p < 3; p++ {
			ssx, ssy := 0, 0
			if p > 0 {
				ssx, ssy = h.ssx, h.ssy
			}
			n4w := (bw << 1) >> uint(ssx)
			n4h := (bh << 1) >> uint(ssy)
			if b.bsize < block8x8 {
				n4w = 2 >> uint(ssx)
				n4h = 2 >> uint(ssy)
			}
			pb := predBlock{
				fs: fs, b: b, plane: p, ssx: ssx, ssy: ssy,
				bw: 4 * n4w, bh: 4 * n4h, ref: refBuf, sf: sf, scaled: scaled,
				avg: ref == 1, toRight: toRight, toBottom: toBottom,
			}
			if b.bsize < block8x8 {
				i := 0
				for y := 0; y < n4h; y++ {
					for x := 0; x < n4w; x++ {
						m := averageSplitMVs(ssx, ssy, b, ref, i)
						i++
						interPredict(ws, &pb, pl[p], refPlanes[p], 4*x, 4*y, 4, 4, m)
					}
				}
			} else {
				interPredict(ws, &pb, pl[p], refPlanes[p], 0, 0, 4*n4w, 4*n4h, b.mv[ref])
			}
		}
	}
	if b.skip {
		return cp
	}
	for p := 0; p < 3; p++ {
		ssx, ssy := 0, 0
		txSize := b.txSize
		if p > 0 {
			ssx, ssy = h.ssx, h.ssy
			txSize = uvTxSize(b.bsize, b.txSize, ssx, ssy)
		}
		n4w := (bw << 1) >> uint(ssx)
		n4h := (bh << 1) >> uint(ssy)
		maxW, maxH := n4w, n4h
		if toRight < 0 {
			maxW += toRight >> uint(5+ssx)
		}
		if toBottom < 0 {
			maxH += toBottom >> uint(5+ssy)
		}
		step := 1 << txSize
		stride := fs.buf.stride[p]
		x0 := (miCol * 8) >> uint(ssx)
		y0 := (miRow * 8) >> uint(ssy)
		for r := 0; r < maxH; r += step {
			for c := 0; c < maxW; c += step {
				cp = addResidual(ws, pl[p], (y0+4*r)*stride+x0+4*c, stride, coefs, cp, int(txSize), 0, h.lossless, bd)
			}
		}
	}
	return cp
}

// addResidual consumes one transform block entry of the coefficient
// stream and adds its inverse transform at dst[off].
func addResidual[P pixel](ws *workerScratch, dst []P, off, stride int, coefs []int32, cp, txSize, txType int, lossless bool, bd int) int {
	if cp >= len(coefs) {
		return cp
	}
	eob := int(coefs[cp])
	cp++
	if eob <= 0 {
		return cp
	}
	if cp >= len(coefs) {
		return cp
	}
	n := int(coefs[cp])
	cp++
	if n < 0 || cp+2*n > len(coefs) {
		return len(coefs)
	}
	c := &ws.coef
	nn := 16 << uint(txSize<<1)
	pairs := coefs[cp : cp+2*n]
	for i := 0; i < len(pairs); i += 2 {
		pos := int(pairs[i])
		if uint(pos) < uint(nn) {
			c[pos] = pairs[i+1]
		}
	}
	if lossless {
		itx.AddWHT(dst, off, stride, c[:16], eob, bd)
	} else {
		itx.Add(dst, off, stride, c[:nn], txSize, txType, eob, bd)
	}
	for i := 0; i < len(pairs); i += 2 {
		pos := int(pairs[i])
		if uint(pos) < uint(nn) {
			c[pos] = 0
		}
	}
	return cp + 2*n
}

func roundMVCompQ4(v int) int {
	if v < 0 {
		return (v - 2) / 4
	}
	return (v + 2) / 4
}

func roundMVCompQ2(v int) int {
	if v < 0 {
		return (v - 1) / 2
	}
	return (v + 1) / 2
}

// averageSplitMVs is libvpx average_split_mvs (including its 4:2:2 block
// indexing).
func averageSplitMVs(ssx, ssy int, b *blockInfo, ref, block int) mv {
	switch ssx<<1 | ssy {
	case 0:
		return b.bmv[block][ref]
	case 1:
		return avgMV2(b.bmv[block][ref], b.bmv[(block+2)&3][ref])
	case 2:
		return avgMV2(b.bmv[block][ref], b.bmv[(block+1)&3][ref])
	default:
		m := &b.bmv
		r := int(m[0][ref].row) + int(m[1][ref].row) + int(m[2][ref].row) + int(m[3][ref].row)
		c := int(m[0][ref].col) + int(m[1][ref].col) + int(m[2][ref].col) + int(m[3][ref].col)
		return mv{int16(roundMVCompQ4(r)), int16(roundMVCompQ4(c))}
	}
}

func avgMV2(a, b mv) mv {
	return mv{int16(roundMVCompQ2(int(a.row) + int(b.row))), int16(roundMVCompQ2(int(a.col) + int(b.col)))}
}

// predBlock holds the per-plane parameters of dec_build_inter_predictors.
type predBlock struct {
	fs                *frameState
	b                 *blockInfo
	plane, ssx, ssy   int
	bw, bh            int // block size in plane pixels
	ref               *frameBuf
	sf                *scaleFactors
	scaled, avg       bool
	toRight, toBottom int
}

// interPredict is dec_build_inter_predictors for one w x h area at
// (x, y) inside the block.
func interPredict[P pixel](ws *workerScratch, pb *predBlock, dstPlane, refPlane []P, x, y, w, h int, m mv) {
	fs := pb.fs
	b := pb.b
	miRow, miCol := int(b.miRow), int(b.miCol)
	ssx, ssy := pb.ssx, pb.ssy
	dstStride := fs.buf.stride[pb.plane]
	px0 := (miCol * 8) >> uint(ssx)
	py0 := (miRow * 8) >> uint(ssy)
	dstOff := (py0+y)*dstStride + px0 + x

	ref := pb.ref
	fw, fh := ref.w, ref.h
	if pb.plane > 0 {
		fw = (ref.w + ref.ssx) >> uint(ref.ssx)
		fh = (ref.h + ref.ssy) >> uint(ref.ssy)
	}
	refStride := ref.stride[pb.plane]
	filter := int(b.filter)
	if filter > filterBilinear {
		filter = filterRegular
	}

	var x0, y0, smvRow, smvCol, xs, ys int
	if pb.scaled {
		sf := pb.sf
		// clamp_mv_to_umv_border_sb
		toLeft := -(miCol * 64)
		toTop := -(miRow * 64)
		spelLeft := (4 + pb.bw) << 4
		spelRight := spelLeft - 16
		spelTop := (4 + pb.bh) << 4
		spelBottom := spelTop - 16
		cr := int(int16(int(m.row) * (1 << uint(1-ssy))))
		cc := int(int16(int(m.col) * (1 << uint(1-ssx))))
		cc = clampInt(cc, toLeft*(1<<uint(1-ssx))-spelLeft, pb.toRight*(1<<uint(1-ssx))+spelRight)
		cr = clampInt(cr, toTop*(1<<uint(1-ssy))-spelTop, pb.toBottom*(1<<uint(1-ssy))+spelBottom)
		x0 = sf.scaleX(px0 + x)
		y0 = sf.scaleY(py0 + y)
		xOff := sf.scaleX((miCol*8+x)<<4) & 15
		yOff := sf.scaleY((miRow*8+y)<<4) & 15
		smvCol = sf.scaleX(cc) + xOff
		smvRow = sf.scaleY(cr) + yOff
		xs, ys = sf.xStep, sf.yStep
	} else {
		x0 = px0 + x
		y0 = py0 + y
		smvRow = int(m.row) * (1 << uint(1-ssy))
		smvCol = int(m.col) * (1 << uint(1-ssx))
		xs, ys = 16, 16
	}
	subX := smvCol & 15
	subY := smvRow & 15
	x0 += smvCol >> 4
	y0 += smvRow >> 4

	// Source area read by the filters.
	x1 := x0 + ((subX + (w-1)*xs) >> 4)
	y1 := y0 + ((subY + (h-1)*ys) >> 4)
	ex0, ey0, ex1, ey1 := x0-3, y0-3, x1+4, y1+4
	bdepth := fs.h.bitDepth
	if ex0 >= 0 && ey0 >= 0 && ex1 < fw && ey1 < fh {
		refOff := y0*refStride + x0
		if pb.scaled {
			mc.PredictScaled(dstPlane, dstOff, dstStride, refPlane, refOff, refStride, w, h, subX, xs, subY, ys, filter, pb.avg, bdepth)
		} else {
			mc.Predict(dstPlane, dstOff, dstStride, refPlane, refOff, refStride, w, h, subX, subY, filter, pb.avg, bdepth)
		}
		return
	}
	// Edge emulation: replicate the reference's crop edges.
	bw := ex1 - ex0 + 1
	bh := ey1 - ey0 + 1
	if bw > emuSize || bh > emuSize || fw <= 0 || fh <= 0 {
		return
	}
	var emu []P
	var z P
	switch any(z).(type) {
	case uint8:
		emu = any(ws.emu8[:]).([]P)
	default:
		emu = any(ws.emu16[:]).([]P)
	}
	for r := 0; r < bh; r++ {
		sy := clampInt(ey0+r, 0, fh-1)
		srow := refPlane[sy*refStride : sy*refStride+fw]
		drow := emu[r*emuSize : r*emuSize+bw]
		left := 0
		if ex0 < 0 {
			left = min(-ex0, bw)
		}
		right := 0
		if ex1 >= fw {
			right = min(ex1-fw+1, bw)
		}
		copyN := bw - left - right
		for i := 0; i < left; i++ {
			drow[i] = srow[0]
		}
		if copyN > 0 {
			copy(drow[left:left+copyN], srow[ex0+left:ex0+left+copyN])
		} else {
			copyN = 0
		}
		v := srow[fw-1]
		for i := left + copyN; i < bw; i++ {
			drow[i] = v
		}
	}
	refOff := 3*emuSize + 3
	if pb.scaled {
		mc.PredictScaled(dstPlane, dstOff, dstStride, emu, refOff, emuSize, w, h, subX, xs, subY, ys, filter, pb.avg, bdepth)
	} else {
		mc.Predict(dstPlane, dstOff, dstStride, emu, refOff, emuSize, w, h, subX, subY, filter, pb.avg, bdepth)
	}
}
