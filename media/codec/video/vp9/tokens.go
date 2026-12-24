// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

// decodeTokens reads the coefficients of all transform blocks of a
// non-skipped block (in libvpx order: planes, then raster order of
// transform blocks inside the visible area), appending them to the
// row's coefficient stream. It returns the sum of the eobs.
func (t *tileState) decodeTokens(bc *blockCtx, row *sbData) int {
	fs := t.fs
	h := fs.h
	b := bc.b
	eobTotal := 0
	for p := 0; p < 3; p++ {
		ssx, ssy := 0, 0
		txSize := b.txSize
		if p > 0 {
			ssx, ssy = h.ssx, h.ssy
			txSize = uvTxSize(b.bsize, b.txSize, ssx, ssy)
		}
		n4w := (bc.bw << 1) >> uint(ssx)
		n4h := (bc.bh << 1) >> uint(ssy)
		maxW, maxH := n4w, n4h
		if bc.toRight < 0 {
			maxW += bc.toRight >> uint(5+ssx)
		}
		if bc.toBottom < 0 {
			maxH += bc.toBottom >> uint(5+ssy)
		}
		step := 1 << txSize
		above := fs.aboveNz[p][(bc.miCol*2)>>uint(ssx):]
		left := t.leftNz[p][((bc.miRow*2)&15)>>uint(ssy):]
		ptype := 0
		if p > 0 {
			ptype = 1
		}
		dq := &fs.segDQ[b.segID][ptype]
		for r := 0; r < maxH; r += step {
			for c := 0; c < maxW; c += step {
				var so *scanOrder
				txType := 0
				if p == 0 && !b.isInter && !h.lossless {
					mode := b.yMode
					if b.bsize < block8x8 {
						mode = b.subModes[(r<<1)+c]
					}
					txType = int(intraModeToTxType[mode])
				}
				so = &scanOrders[txSize][txType]
				// Entropy context from the above/left nonzero flags.
				ctx := 0
				for i := 0; i < step; i++ {
					if c+i < len(above) && above[c+i] != 0 {
						ctx = 1
						break
					}
				}
				for i := 0; i < step; i++ {
					if r+i < len(left) && left[r+i] != 0 {
						ctx++
						break
					}
				}
				eob := t.decodeCoefs(row, ptype, b.isInter, int(txSize), so, dq, ctx)
				eobTotal += eob
				nz := uint8(0)
				if eob > 0 {
					nz = 1
				}
				for i := 0; i < step; i++ {
					v := nz
					if c+i >= maxW {
						v = 0
					}
					if c+i < len(above) {
						above[c+i] = v
					}
				}
				for i := 0; i < step; i++ {
					v := nz
					if r+i >= maxH {
						v = 0
					}
					if r+i < len(left) {
						left[r+i] = v
					}
				}
			}
		}
	}
	return eobTotal
}

// decodeCoefs is libvpx decode_coefs: it decodes one transform block and
// appends [eob, n, (pos, value)*n] (or [0]) to row.coefs.
func (t *tileState) decodeCoefs(row *sbData, ptype int, isInter bool, txSize int, so *scanOrder, dq *[2]int32, ctx int) int {
	fs := t.fs
	counting := fs.counting
	ref := b2i(isInter)
	probs := &fs.fc.coef[txSize][ptype][ref]
	var cnt *[6][6][4]uint32
	var eobBr *[6][6]uint32
	if counting {
		cnt = &t.counts.coef[txSize][ptype][ref]
		eobBr = &t.counts.eobBranch[txSize][ptype][ref]
	}
	maxEob := 16 << uint(txSize<<1)
	scan := so.scan
	nb := so.neighbors
	var band []uint8
	if txSize == tx4x4 {
		band = coefbandTrans4x4[:]
	} else {
		band = coefbandTrans8x8plus[:]
	}
	dqShift := uint(0)
	if txSize == tx32x32 {
		dqShift = 1
	}
	cat6Bits := 14
	cat6 := cat6Prob[4:]
	switch fs.h.bitDepth {
	case 10:
		cat6Bits = 16
		cat6 = cat6Prob[2:]
	case 12:
		cat6Bits = 18
		cat6 = cat6Prob[:]
	}
	tc := &t.tokenCache
	bd := &t.bd

	hdr := len(row.coefs)
	row.coefs = append(row.coefs, 0, 0)
	dqv := dq[0]
	c := 0
	n := 0
	for c < maxEob {
		bnd := int(band[c])
		prob := &probs[bnd][ctx]
		if counting {
			eobBr[bnd][ctx]++
		}
		if bd.read(int(prob[0])) == 0 {
			if counting {
				cnt[bnd][ctx][3]++
			}
			break
		}
		for bd.read(int(prob[1])) == 0 {
			if counting {
				cnt[bnd][ctx][0]++
			}
			dqv = dq[1]
			tc[scan[c]] = 0
			c++
			if c >= maxEob {
				goto end
			}
			ctx = (1 + int(tc[nb[2*c]]) + int(tc[nb[2*c+1]])) >> 1
			bnd = int(band[c])
			prob = &probs[bnd][ctx]
		}
		var v int64
		if bd.read(int(prob[2])) == 0 {
			if counting {
				cnt[bnd][ctx][1]++
			}
			tc[scan[c]] = 1
			v = int64(dqv) >> dqShift
		} else {
			if counting {
				cnt[bnd][ctx][2]++
			}
			p := &pareto8Full[prob[2]-1]
			var val int
			if bd.read(int(p[0])) != 0 {
				if bd.read(int(p[3])) != 0 {
					tc[scan[c]] = 5
					if bd.read(int(p[5])) != 0 {
						if bd.read(int(p[7])) != 0 {
							val = 67 + readCoeffBits(bd, cat6[:cat6Bits])
						} else {
							val = 35 + readCoeffBits(bd, cat5Prob[:])
						}
					} else if bd.read(int(p[6])) != 0 {
						val = 19 + readCoeffBits(bd, cat4Prob[:])
					} else {
						val = 11 + readCoeffBits(bd, cat3Prob[:])
					}
				} else {
					tc[scan[c]] = 4
					if bd.read(int(p[4])) != 0 {
						val = 7 + readCoeffBits(bd, cat2Prob[:])
					} else {
						val = 5 + readCoeffBits(bd, cat1Prob[:])
					}
				}
				v = (int64(val) * int64(dqv)) >> dqShift
			} else if bd.read(int(p[1])) != 0 {
				tc[scan[c]] = 3
				v = (int64(3+bd.read(int(p[2]))) * int64(dqv)) >> dqShift
			} else {
				tc[scan[c]] = 2
				v = (2 * int64(dqv)) >> dqShift
			}
		}
		if bd.read(128) != 0 {
			v = -v
		}
		row.coefs = append(row.coefs, int32(scan[c]), int32(v))
		n++
		c++
		ctx = (1 + int(tc[nb[2*c]]) + int(tc[nb[2*c+1]])) >> 1
		dqv = dq[1]
	}
end:
	if c == 0 {
		row.coefs = row.coefs[:hdr+1]
		row.coefs[hdr] = 0
		return 0
	}
	row.coefs[hdr] = int32(c)
	row.coefs[hdr+1] = int32(n)
	return c
}

func readCoeffBits(bd *boolDecoder, probs []uint8) int {
	v := 0
	for _, p := range probs {
		v = v<<1 | bd.read(int(p))
	}
	return v
}
