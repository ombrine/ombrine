package vp8enc

// Coefficient tokens (RFC 6386 section 13; libvpx tokenize.c and
// bitstream.c pack_tokens). Macroblocks are tokenised as they are
// encoded; the tokens are entropy coded after the frame, once the
// coefficient probabilities have been chosen from the frame's counts.

// token is one coded coefficient decision.
type token struct {
	v     int16 // level (ignored for EOB)
	ctx   uint8 // probability set: type*24 + band*3 + context
	flags uint8
}

const (
	tfEOB     = 1 // end of block
	tfSkipEOB = 2 // the EOB branch is not coded (after a ZERO token)
)

// numCtx is the number of coefficient probability sets (4 types x 8
// bands x 3 contexts).
const numCtx = 4 * 8 * 3

type coefProbs [numCtx][11]uint8

func defaultCoefProbsFlat() (p coefProbs) {
	for i := 0; i < 4; i++ {
		for j := 0; j < 8; j++ {
			for k := 0; k < 3; k++ {
				p[i*24+j*3+k] = defaultCoefProbs[i][j][k]
			}
		}
	}
	return p
}

var (
	defaultCoefFlat = defaultCoefProbsFlat()
	coefUpdateFlat  = func() (p coefProbs) {
		for i := 0; i < 4; i++ {
			for j := 0; j < 8; j++ {
				for k := 0; k < 3; k++ {
					p[i*24+j*3+k] = coefUpdateProbs[i][j][k]
				}
			}
		}
		return p
	}()
)

func ctxOf(typ, band, c int) uint8 { return uint8(typ*24 + band*3 + c) }

// tokenizeBlock appends the tokens of one block (levels in natural order,
// coding from zigzag position first, eob from quantizeBlock) with initial
// context c. It reports whether the block has a non-zero level.
func tokenizeBlock(toks []token, lv *[16]int16, typ, first, eob, c int) ([]token, bool) {
	if eob == 0 {
		return append(toks, token{ctx: ctxOf(typ, int(coefBands[first]), c), flags: tfEOB}), false
	}
	skip := uint8(0)
	pos := first
	for ; pos < eob; pos++ {
		v := lv[zigzag[pos]]
		toks = append(toks, token{v: v, ctx: ctxOf(typ, int(coefBands[pos]), c), flags: skip})
		switch {
		case v == 0:
			c, skip = 0, tfSkipEOB
		case v == 1 || v == -1:
			c, skip = 1, 0
		default:
			c, skip = 2, 0
		}
	}
	if pos < 16 {
		toks = append(toks, token{ctx: ctxOf(typ, int(coefBands[pos]), c), flags: tfEOB})
	}
	return toks, true
}

// Extra-bit base values of the DCT_VAL_CATEGORY tokens 3..6.
var catBase = [4]int{11, 19, 35, 67}

// putToken codes one token with probabilities p.
func putToken(e *boolEncoder, p *[11]uint8, t token) {
	if t.flags&tfSkipEOB == 0 {
		e.putBool(t.flags&tfEOB == 0, p[0])
	}
	if t.flags&tfEOB != 0 {
		return
	}
	v := int(t.v)
	a := v
	if a < 0 {
		a = -a
	}
	e.putBool(a != 0, p[1])
	if a == 0 {
		return
	}
	e.putBool(a != 1, p[2])
	if a > 1 {
		if a <= 4 {
			e.putBool(false, p[3])
			e.putBool(a != 2, p[4])
			if a != 2 {
				e.putBool(a == 4, p[5])
			}
		} else if a <= 10 {
			e.putBool(true, p[3])
			e.putBool(false, p[6])
			e.putBool(a > 6, p[7])
			if a <= 6 {
				e.putBool(a == 6, 159)
			} else {
				x := a - 7
				e.putBool(x&2 != 0, 165)
				e.putBool(x&1 != 0, 145)
			}
		} else {
			e.putBool(true, p[3])
			e.putBool(true, p[6])
			cat := 3
			for cat > 0 && a < catBase[cat] {
				cat--
			}
			e.putBool(cat >= 2, p[8])
			e.putBool(cat&1 != 0, p[9+cat>>1])
			probs := catProbs[cat]
			x := a - catBase[cat]
			for i, pr := range probs {
				e.putBool((x>>uint(len(probs)-1-i))&1 != 0, pr)
			}
		}
	}
	e.putBit(v < 0)
}

// countToken adds the branch decisions of t to counts (per probability
// set, per tree node: [false, true]).
func countToken(counts *[numCtx][11][2]uint32, t token) {
	n := &counts[t.ctx]
	if t.flags&tfSkipEOB == 0 {
		if t.flags&tfEOB != 0 {
			n[0][0]++
			return
		}
		n[0][1]++
	}
	a := int(t.v)
	if a < 0 {
		a = -a
	}
	if a == 0 {
		n[1][0]++
		return
	}
	n[1][1]++
	if a == 1 {
		n[2][0]++
		return
	}
	n[2][1]++
	switch {
	case a <= 4:
		n[3][0]++
		if a == 2 {
			n[4][0]++
			return
		}
		n[4][1]++
		if a == 3 {
			n[5][0]++
		} else {
			n[5][1]++
		}
	case a <= 10:
		n[3][1]++
		n[6][0]++
		if a <= 6 {
			n[7][0]++
		} else {
			n[7][1]++
		}
	default:
		n[3][1]++
		n[6][1]++
		cat := 3
		for cat > 0 && a < catBase[cat] {
			cat--
		}
		if cat >= 2 {
			n[8][1]++
		} else {
			n[8][0]++
		}
		if cat&1 != 0 {
			n[9+cat>>1][1]++
		} else {
			n[9+cat>>1][0]++
		}
	}
}

// chooseCoefProbs picks the frame's coefficient probabilities from the
// branch counts: a probability is updated (relative to the defaults,
// since every frame starts from them) when the bits saved exceed the
// cost of signalling the update (libvpx vp8_update_coef_probs).
func chooseCoefProbs(counts *[numCtx][11][2]uint32, out *coefProbs, upd *[numCtx][11]bool) {
	*out = defaultCoefFlat
	for i := 0; i < numCtx; i++ {
		for l := 0; l < 11; l++ {
			n0, n1 := int(counts[i][l][0]), int(counts[i][l][1])
			upd[i][l] = false
			if n0+n1 == 0 {
				continue
			}
			old := defaultCoefFlat[i][l]
			np := binaryProb(n0, n1)
			if np == old {
				continue
			}
			up := coefUpdateFlat[i][l]
			savings := branchCost(n0, n1, old) - branchCost(n0, n1, np) -
				int64(costBool(true, up)+8*256-costBool(false, up))
			if savings > 0 {
				out[i][l] = np
				upd[i][l] = true
			}
		}
	}
}
