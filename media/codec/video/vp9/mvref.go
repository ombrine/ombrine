// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

// isInside checks a candidate position against the tile (libvpx is_inside).
func (t *tileState) isInside(bc *blockCtx, dr, dc int) bool {
	r := bc.miRow + dr
	c := bc.miCol + dc
	return !(r < 0 || c < t.colStart || r >= t.fs.miRows || c >= t.colEnd)
}

func (t *tileState) candidate(bc *blockCtx, dr, dc int) *blockInfo {
	fs := t.fs
	return &fs.blocks[fs.grid[(bc.miRow+dr)*fs.miCols+bc.miCol+dc]]
}

// modeContext is get_mode_context.
func (t *tileState) modeContext(bc *blockCtx, search *[8][2]int8) int {
	counter := 0
	for i := 0; i < 2; i++ {
		dr, dc := int(search[i][0]), int(search[i][1])
		if t.isInside(bc, dr, dc) {
			counter += int(mode2Counter[t.candidate(bc, dr, dc).yMode])
		}
	}
	c := int(counterToContext[counter])
	if c > 6 {
		c = 6
	}
	return c
}

func clampMV(m mv, minC, maxC, minR, maxR int) mv {
	c := int(m.col)
	if c < minC {
		c = minC
	} else if c > maxC {
		c = maxC
	}
	r := int(m.row)
	if r < minR {
		r = minR
	} else if r > maxR {
		r = maxR
	}
	return mv{int16(r), int16(c)}
}

const mvBorder = 16 << 3

func clampMVRef(m mv, bc *blockCtx) mv {
	return clampMV(m, bc.toLeft-mvBorder, bc.toRight+mvBorder, bc.toTop-mvBorder, bc.toBottom+mvBorder)
}

func scaleMVSign(cand *blockInfo, which int, refFrame int8, signBias *[4]bool) mv {
	m := cand.mv[which]
	if signBias[cand.refFrame[which]] != signBias[refFrame] {
		m.row, m.col = -m.row, -m.col
	}
	return m
}

// mvList accumulates candidates with libvpx's ADD_MV_REF_LIST_EB rules.
type mvList struct {
	list       *[2]mv
	count      int
	earlyBreak bool
	done       bool
}

func (l *mvList) add(m mv) {
	if l.count != 0 {
		if m != l.list[0] {
			l.list[l.count] = m
			l.count++
			l.done = true
		}
	} else {
		l.list[0] = m
		l.count = 1
		if l.earlyBreak {
			l.done = true
		}
	}
}

// subBlockMV is get_sub_block_mv.
func subBlockMV(cand *blockInfo, which, searchCol, block int) mv {
	if block >= 0 && cand.bsize < block8x8 {
		return cand.bmv[idxNColumnToSubblock[block][b2i(searchCol == 0)]][which]
	}
	return cand.mv[which]
}

// findMVRefs is dec_find_mv_refs; it returns the number of valid entries
// (1 or 2) of list after clamping.
func (t *tileState) findMVRefs(bc *blockCtx, mode uint8, refFrame int8, search *[8][2]int8, list *[2]mv, block int) int {
	fs := t.fs
	signBias := &fs.h.signBias
	*list = [2]mv{}
	l := mvList{list: list, earlyBreak: mode != nearMv}
	differentRefFound := false
	var prev *mvRef
	if fs.usePrevMvs {
		prev = &fs.prevMvs[bc.miRow*fs.miCols+bc.miCol]
	}

	i := 0
	if block >= 0 {
		for ; i < 2 && !l.done; i++ {
			dr, dc := int(search[i][0]), int(search[i][1])
			if t.isInside(bc, dr, dc) {
				cand := t.candidate(bc, dr, dc)
				differentRefFound = true
				if cand.refFrame[0] == refFrame {
					l.add(subBlockMV(cand, 0, dc, block))
				} else if cand.refFrame[1] == refFrame {
					l.add(subBlockMV(cand, 1, dc, block))
				}
			}
		}
		if l.done {
			goto done
		}
		i = 2
	}
	for ; i < 8; i++ {
		dr, dc := int(search[i][0]), int(search[i][1])
		if t.isInside(bc, dr, dc) {
			cand := t.candidate(bc, dr, dc)
			differentRefFound = true
			if cand.refFrame[0] == refFrame {
				l.add(cand.mv[0])
			} else if cand.refFrame[1] == refFrame {
				l.add(cand.mv[1])
			}
			if l.done {
				goto done
			}
		}
	}
	if prev != nil {
		if prev.refFrame[0] == refFrame {
			l.add(prev.mv[0])
		} else if prev.refFrame[1] == refFrame {
			l.add(prev.mv[1])
		}
		if l.done {
			goto done
		}
	}
	if differentRefFound {
		for i := 0; i < 8; i++ {
			dr, dc := int(search[i][0]), int(search[i][1])
			if t.isInside(bc, dr, dc) {
				cand := t.candidate(bc, dr, dc)
				if cand.isInter {
					if cand.refFrame[0] != refFrame {
						l.add(scaleMVSign(cand, 0, refFrame, signBias))
						if l.done {
							goto done
						}
					}
					if cand.hasSecondRef() && cand.refFrame[1] != refFrame && cand.mv[1] != cand.mv[0] {
						l.add(scaleMVSign(cand, 1, refFrame, signBias))
						if l.done {
							goto done
						}
					}
				}
			}
		}
	}
	if prev != nil {
		if prev.refFrame[0] != refFrame && prev.refFrame[0] > refIntra {
			m := prev.mv[0]
			if signBias[prev.refFrame[0]] != signBias[refFrame] {
				m.row, m.col = -m.row, -m.col
			}
			l.add(m)
			if l.done {
				goto done
			}
		}
		if prev.refFrame[1] > refIntra && prev.refFrame[1] != refFrame && prev.mv[1] != prev.mv[0] {
			m := prev.mv[1]
			if signBias[prev.refFrame[1]] != signBias[refFrame] {
				m.row, m.col = -m.row, -m.col
			}
			l.add(m)
			if l.done {
				goto done
			}
		}
	}
	if mode == nearMv {
		l.count = 2
	} else {
		l.count = 1
	}
done:
	for k := 0; k < l.count; k++ {
		list[k] = clampMVRef(list[k], bc)
	}
	return l.count
}

// appendSub8x8MVs is append_sub8x8_mvs_for_idx.
func (t *tileState) appendSub8x8MVs(bc *blockCtx, search *[8][2]int8, bmode uint8, block, ref int) mv {
	b := bc.b
	var list [2]mv
	switch block {
	case 0:
		n := t.findMVRefs(bc, bmode, b.refFrame[ref], search, &list, block)
		return list[n-1]
	case 1, 2:
		if bmode == nearestMv {
			return b.bmv[0][ref]
		}
		t.findMVRefs(bc, bmode, b.refFrame[ref], search, &list, block)
		for n := 0; n < 2; n++ {
			if b.bmv[0][ref] != list[n] {
				return list[n]
			}
		}
		return mv{}
	default:
		if bmode == nearestMv {
			return b.bmv[2][ref]
		}
		if b.bmv[2][ref] != b.bmv[1][ref] {
			return b.bmv[1][ref]
		}
		if b.bmv[2][ref] != b.bmv[0][ref] {
			return b.bmv[0][ref]
		}
		t.findMVRefs(bc, bmode, b.refFrame[ref], search, &list, block)
		for n := 0; n < 2; n++ {
			if b.bmv[2][ref] != list[n] {
				return list[n]
			}
		}
		return mv{}
	}
}
