// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// mbCoeffs holds the dequantised coefficients (natural order) of one
// macroblock: 16 luma blocks, 4 U, 4 V, then the Y2 block, and libvpx's
// per-block eob values (which select the full or DC-only transform).
type mbCoeffs struct {
	coef [25][16]int16
	eob  [25]uint8
}

// clear zeroes the blocks that hold coefficients.
func (m *mbCoeffs) clear() {
	for i := range m.eob {
		if m.eob[i] != 0 {
			m.coef[i] = [16]int16{}
			m.eob[i] = 0
		}
	}
}

// segDequant are the dequantisation factors of one segment.
type segDequant struct {
	y1, y2, uv [2]int32 // [dc, ac]
}

// getCoeffs decodes the tokens of one block (libvpx GetCoeffs) starting
// at position n with context ctx, storing dequantised coefficients.
// It returns the position after the last decoded token (0 when the block
// is empty).
func getCoeffs(br *boolDecoder, prob *[8][3][11]uint8, ctx, n int, dq [2]int32, out *[16]int16) int {
	p := &prob[n][ctx]
	if !br.readBool(p[0]) {
		return 0
	}
	for {
		n++
		if !br.readBool(p[1]) {
			p = &prob[coefBands[n]][0]
		} else {
			var v int
			if !br.readBool(p[2]) {
				p = &prob[coefBands[n]][1]
				v = 1
			} else {
				if !br.readBool(p[3]) {
					if !br.readBool(p[4]) {
						v = 2
					} else {
						v = 3 + br.read(p[5])
					}
				} else if !br.readBool(p[6]) {
					if !br.readBool(p[7]) {
						v = 5 + br.read(159)
					} else {
						v = 7 + 2*br.read(165)
						v += br.read(145)
					}
				} else {
					b1 := br.read(p[8])
					b0 := br.read(p[9+b1])
					cat := 2*b1 + b0
					v = 0
					for _, pr := range catProbs[cat] {
						v += v + br.read(pr)
					}
					v += 3 + (8 << uint(cat))
				}
				p = &prob[coefBands[n]][2]
			}
			if br.readBool(128) {
				v = -v
			}
			j := zigzag[n-1]
			q := dq[1]
			if j == 0 {
				q = dq[0]
			}
			out[j] = int16(int32(int16(v)) * q)
			if n == 16 || !br.readBool(p[0]) {
				return n
			}
		}
		if n == 16 {
			return 16
		}
	}
}

// decodeMBTokens is libvpx vp8_decode_mb_tokens: above/left are the 9
// entropy contexts (4 Y, 2 U, 2 V, Y2). It returns libvpx's eobtotal.
func decodeMBTokens(br *boolDecoder, fc *entropyContext, hasY2 bool, above, left *[9]uint8, dq *segDequant, m *mbCoeffs) int {
	total := 0
	first := 0
	var yProb *[8][3][11]uint8
	ydq := dq.y1
	if hasY2 {
		ctx := int(above[8] + left[8])
		nz := getCoeffs(br, &fc.coef[btY2], ctx, 0, dq.y2, &m.coef[24])
		f := uint8(0)
		if nz > 0 {
			f = 1
		}
		above[8], left[8] = f, f
		m.eob[24] = uint8(nz)
		total += nz - 16
		yProb = &fc.coef[btYNoDC]
		first = 1
	} else {
		yProb = &fc.coef[btYDC]
	}
	for i := 0; i < 16; i++ {
		a := &above[i&3]
		l := &left[i>>2]
		nz := getCoeffs(br, yProb, int(*a+*l), first, ydq, &m.coef[i])
		f := uint8(0)
		if nz > 0 {
			f = 1
		}
		*a, *l = f, f
		nz += first
		m.eob[i] = uint8(nz)
		total += nz
	}
	uvProb := &fc.coef[btUV]
	for i := 16; i < 24; i++ {
		ai := 4 + (i & 1)
		li := 4 + ((i & 3) >> 1)
		if i > 19 {
			ai += 2
			li += 2
		}
		a := &above[ai]
		l := &left[li]
		nz := getCoeffs(br, uvProb, int(*a+*l), 0, dq.uv, &m.coef[i])
		f := uint8(0)
		if nz > 0 {
			f = 1
		}
		*a, *l = f, f
		m.eob[i] = uint8(nz)
		total += nz
	}
	return total
}

// resetTokenContext is libvpx vp8_reset_mb_tokens_context (a skipped
// macroblock): the Y2 context is only cleared when the macroblock has Y2.
func resetTokenContext(above, left *[9]uint8, hasY2 bool) {
	for i := 0; i < 8; i++ {
		above[i] = 0
		left[i] = 0
	}
	if hasY2 {
		above[8], left[8] = 0, 0
	}
}
