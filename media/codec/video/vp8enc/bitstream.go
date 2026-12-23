package vp8enc

import (
	"errors"
	"sync"
)

// Bitstream writing (RFC 6386 sections 9 and 19): frame tag, key frame
// start code and size, the first partition (frame header and per
// macroblock modes) and the token partitions.

// frameProbs are the probabilities chosen for one frame.
type frameProbs struct {
	coef                         coefProbs
	coefUpd                      [numCtx][11]bool
	skip, intra, last, golden    uint8
	nIntra, nLast, nGolden, nAlt int
}

// maxFirstPartition is the largest first partition the 19-bit size field
// can describe (a variable for tests).
var maxFirstPartition = 1<<19 - 1

var errFrameTooLarge = errors.New("vp8enc: first partition too large")

// computeProbs gathers counts and chooses the frame's probabilities.
func (fe *frameEnc) computeProbs(fp *frameProbs) {
	counts := &fe.counts
	*counts = [numCtx][11][2]uint32{}
	for r := 0; r < fe.mbRows; r++ {
		for _, t := range fe.tokens[r] {
			countToken(counts, t)
		}
	}
	chooseCoefProbs(counts, &fp.coef, &fp.coefUpd)
	stride := fe.mbCols + 1
	nSkip, nIntra, nLast, nGolden, nAlt := 0, 0, 0, 0, 0
	for r := 0; r < fe.mbRows; r++ {
		for c := 0; c < fe.mbCols; c++ {
			mi := &fe.mbs[(r+1)*stride+1+c]
			if mi.skip {
				nSkip++
			}
			switch mi.ref {
			case refIntra:
				nIntra++
			case refLast:
				nLast++
			case refGolden:
				nGolden++
			default:
				nAlt++
			}
		}
	}
	total := fe.mbRows * fe.mbCols
	fp.skip = binaryProb(total-nSkip, nSkip)
	fp.intra = binaryProb(nIntra, total-nIntra)
	fp.last = binaryProb(nLast, nGolden+nAlt)
	fp.golden = binaryProb(nGolden, nAlt)
	fp.nIntra, fp.nLast, fp.nGolden, fp.nAlt = nIntra, nLast, nGolden, nAlt
}

// writeHeader writes the frame header into the first partition.
func (fe *frameEnc) writeHeader(e *boolEncoder, fp *frameProbs) {
	if fe.key {
		e.putBit(false) // color space: BT.601
		e.putBit(false) // clamping required
	}
	e.putBit(false) // segmentation off
	e.putBit(false) // normal loop filter
	e.putLiteral(fe.filterLevel, 6)
	e.putLiteral(0, 3) // sharpness
	e.putBit(true)     // loop filter deltas enabled
	if fe.key {
		e.putBit(true) // update the deltas
		for _, d := range refLFDeltas {
			e.putBit(true)
			e.putSigned(int(d), 6)
		}
		for _, d := range modeLFDeltas {
			e.putBit(true)
			e.putSigned(int(d), 6)
		}
	} else {
		e.putBit(false)
	}
	e.putLiteral(fe.log2Parts, 2)
	e.putLiteral(fe.q.qi, 7)
	for i := 0; i < 5; i++ {
		e.putOptionalSigned(0, 4) // y1dc, y2dc, y2ac, uvdc, uvac deltas
	}
	if !fe.key {
		e.putBit(fe.refreshGolden)
		e.putBit(fe.refreshAlt)
		if !fe.refreshGolden {
			e.putLiteral(0, 2) // no buffer copy
		}
		if !fe.refreshAlt {
			e.putLiteral(0, 2)
		}
		e.putBit(false) // sign bias golden
		e.putBit(false) // sign bias altref
	}
	// Error resilience: the probabilities of this frame are not kept, so
	// every frame starts from the defaults (libvpx error-resilient mode).
	e.putBit(false) // refresh_entropy_probs
	if !fe.key {
		e.putBit(fe.refreshLast)
	}
	for i := 0; i < numCtx; i++ {
		for l := 0; l < 11; l++ {
			u := fp.coefUpd[i][l]
			e.putBool(u, coefUpdateFlat[i][l])
			if u {
				e.putLiteral(int(fp.coef[i][l]), 8)
			}
		}
	}
	e.putBit(true) // mb_no_coeff_skip
	e.putLiteral(int(fp.skip), 8)
	if !fe.key {
		e.putLiteral(int(fp.intra), 8)
		e.putLiteral(int(fp.last), 8)
		e.putLiteral(int(fp.golden), 8)
		e.putBit(false) // no intra 16x16 probability update
		e.putBit(false) // no chroma probability update
		for i := 0; i < 2; i++ {
			for j := 0; j < mvpCount; j++ {
				e.putBool(false, mvUpdateProbs[i][j])
			}
		}
	}
}

// writeModes writes the per-macroblock modes into the first partition.
func (fe *frameEnc) writeModes(e *boolEncoder, fp *frameProbs) {
	stride := fe.mbCols + 1
	for r := 0; r < fe.mbRows; r++ {
		for c := 0; c < fe.mbCols; c++ {
			idx := (r+1)*stride + 1 + c
			mi := &fe.mbs[idx]
			e.putBool(mi.skip, fp.skip)
			if fe.key {
				e.putTree(kfYmodeCT, kfYmodeProbs[:], int(mi.yMode))
				if mi.yMode == modeBPred {
					above := &fe.mbs[idx-stride]
					left := &fe.mbs[idx-1]
					for b := 0; b < 16; b++ {
						var a, l uint8
						if b < 4 {
							a = bmodeFromMB(above, b+12)
						} else {
							a = mi.bmodes[b-4]
						}
						if b&3 == 0 {
							l = bmodeFromMB(left, b+3)
						} else {
							l = mi.bmodes[b-1]
						}
						e.putTree(bmodeCT, kfBmodeProbs[a][l][:], int(mi.bmodes[b]))
					}
				}
				e.putTree(uvModeCT, kfUVModeProbs[:], int(mi.uvMode))
				continue
			}
			e.putBool(mi.ref != refIntra, fp.intra)
			if mi.ref == refIntra {
				e.putTree(ymodeCT, defaultYmodeProbs[:], int(mi.yMode))
				if mi.yMode == modeBPred {
					for b := 0; b < 16; b++ {
						e.putTree(bmodeCT, bmodeProbs[:], int(mi.bmodes[b]))
					}
				}
				e.putTree(uvModeCT, defaultUVModeProbs[:], int(mi.uvMode))
				continue
			}
			e.putBool(mi.ref != refLast, fp.last)
			if mi.ref != refLast {
				e.putBool(mi.ref == refAltRef, fp.golden)
			}
			ed := edgesOf(r, c, fe.mbRows, fe.mbCols)
			n := findNearMVs(fe.mbs, stride, idx, &ed)
			putInterMode(e, &n, mi.yMode)
			if mi.yMode == modeNew {
				putMV(e, mi.mv, n.best)
			}
		}
	}
}

// packPartition entropy codes the tokens of token partition k.
func (fe *frameEnc) packPartition(k int, fp *frameProbs) []byte {
	e := &fe.partEnc[k]
	e.init(fe.partBuf[k])
	n := 1 << fe.log2Parts
	for r := k; r < fe.mbRows; r += n {
		for _, t := range fe.tokens[r] {
			putToken(e, &fp.coef[t.ctx], t)
		}
	}
	b := e.finish()
	fe.partBuf[k] = b
	return b
}

// assemble writes the complete frame into dst (reused) and returns it.
func (fe *frameEnc) assemble(dst []byte, fp *frameProbs, parallel bool) ([]byte, error) {
	n := 1 << fe.log2Parts
	var partsArr [8][]byte
	parts := partsArr[:n]
	if parallel && n > 1 {
		var wg sync.WaitGroup
		var perr any
		var mu sync.Mutex
		for k := 1; k < n; k++ {
			wg.Add(1)
			go func(k int) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						mu.Lock()
						perr = r
						mu.Unlock()
					}
				}()
				parts[k] = fe.packPartition(k, fp)
			}(k)
		}
		parts[0] = fe.packPartition(0, fp)
		wg.Wait()
		if perr != nil {
			panic(perr)
		}
	} else {
		for k := 0; k < n; k++ {
			parts[k] = fe.packPartition(k, fp)
		}
	}
	e := &fe.firstEnc
	e.init(fe.firstBuf)
	fe.writeHeader(e, fp)
	fe.writeModes(e, fp)
	first := e.finish()
	fe.firstBuf = first
	if len(first) > maxFirstPartition {
		return nil, errFrameTooLarge
	}
	size := 3 + len(first) + 3*(n-1)
	if fe.key {
		size += 7
	}
	for _, p := range parts {
		size += len(p)
	}
	if cap(dst) < size {
		dst = make([]byte, 0, size+size/4)
	}
	dst = dst[:0]
	tag := len(first) << 5
	tag |= 1 << 4 // show_frame
	if !fe.key {
		tag |= 1
	}
	dst = append(dst, byte(tag), byte(tag>>8), byte(tag>>16))
	if fe.key {
		dst = append(dst, 0x9d, 0x01, 0x2a,
			byte(fe.width), byte(fe.width>>8), byte(fe.height), byte(fe.height>>8))
	}
	dst = append(dst, first...)
	for k := 0; k < n-1; k++ {
		l := len(parts[k])
		dst = append(dst, byte(l), byte(l>>8), byte(l>>16))
	}
	for _, p := range parts {
		dst = append(dst, p...)
	}
	return dst, nil
}
