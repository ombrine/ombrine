package vp8enc

// Motion search: a hexagon search on full pixels from the best of a few
// predictors (zero, near vectors, the co-located vector of the previous
// frame), a small diamond refinement, then half- and quarter-pixel steps
// on the real 6-tap prediction (libvpx vp8_hex_search and
// vp8_find_best_sub_pixel_step in spirit).

var (
	hexPattern     = [6][2]int{{-2, 0}, {-1, -2}, {1, -2}, {2, 0}, {1, 2}, {-1, 2}}
	diamondPattern = [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}}
)

// searchBounds is the full-pixel vector range (in pixels) of a search.
type searchBounds struct {
	minX, maxX, minY, maxY int
}

func (b *searchBounds) contains(x, y int) bool {
	return x >= b.minX && x <= b.maxX && y >= b.minY && y <= b.maxY
}

// fullPel rounds a 1/8-pel component to full pixels.
func fullPel(v int16) int { return (int(v) + 4) >> 3 }

// motionSearch returns the best vector (1/8 pel units, even) for the
// 16x16 luma block at (r, c) in ref, and whether one was found inside
// the bounds that need no clamping.
func (fe *frameEnc) motionSearch(w *mbWork, ref *frame, r, c int, n *nearMVs, e *mbEdges, prev mv) (mv, bool) {
	x0, y0 := c*16, r*16
	so := fe.src.y.off(x0, y0)
	ss := fe.src.y.stride
	sp := fe.src.y.pix
	rp := ref.y.pix
	rs := ref.y.stride
	// Vectors that need no clamping, a difference to best that fits the
	// 10-bit long form, and the search window.
	rng := fe.searchRange
	b := searchBounds{
		minX: max((e.left-128+7)>>3, (int(n.best.col)-2*maxMVDiff+7)>>3),
		maxX: min((e.right+128)>>3, (int(n.best.col)+2*maxMVDiff)>>3),
		minY: max((e.top-128+7)>>3, (int(n.best.row)-2*maxMVDiff+7)>>3),
		maxY: min((e.bottom+128)>>3, (int(n.best.row)+2*maxMVDiff)>>3),
	}
	if b.minX > b.maxX || b.minY > b.maxY {
		return mv{}, false
	}
	cost := func(x, y int, limit int32) int32 {
		m := mv{row: int16(y * 8), col: int16(x * 8)}
		rate := fe.lambdaCost(mvCost(m, n.best))
		if rate >= limit {
			return 1 << 30
		}
		return sad16(sp, so, ss, rp, ref.y.off(x0+x, y0+y), rs, limit-rate) + rate
	}
	bx, by := 0, 0
	bestC := int32(1 << 30)
	if b.contains(0, 0) {
		bestC = cost(0, 0, bestC)
	}
	for _, m := range [4]mv{n.nearest, n.near, n.best, prev} {
		x, y := fullPel(m.col), fullPel(m.row)
		if (x == bx && y == by && bestC < 1<<30) || !b.contains(x, y) {
			continue
		}
		if cc := cost(x, y, bestC); cc < bestC {
			bx, by, bestC = x, y, cc
		}
	}
	if bestC >= 1<<30 {
		return mv{}, false
	}
	// Restrict the window around the start point.
	b.minX, b.maxX = max(b.minX, bx-rng), min(b.maxX, bx+rng)
	b.minY, b.maxY = max(b.minY, by-rng), min(b.maxY, by+rng)
	if bestC > fe.earlyExit {
		for it := 0; it < 2*rng; it++ {
			cx, cy := bx, by
			for _, d := range hexPattern {
				x, y := cx+d[0], cy+d[1]
				if !b.contains(x, y) {
					continue
				}
				if cc := cost(x, y, bestC); cc < bestC {
					bx, by, bestC = x, y, cc
				}
			}
			if bx == cx && by == cy {
				break
			}
		}
		for it := 0; it < 8; it++ {
			cx, cy := bx, by
			for _, d := range diamondPattern {
				x, y := cx+d[0], cy+d[1]
				if !b.contains(x, y) {
					continue
				}
				if cc := cost(x, y, bestC); cc < bestC {
					bx, by, bestC = x, y, cc
				}
			}
			if bx == cx && by == cy {
				break
			}
		}
	}
	best := mv{row: int16(by * 8), col: int16(bx * 8)}
	if fe.subpel == 0 || bestC <= fe.earlyExit {
		return best, true
	}
	// Sub-pixel refinement, measured on the bilinear approximation of
	// the prediction (libvpx vp8_find_best_sub_pixel_step).
	subCost := func(m mv, limit int32) int32 {
		if !mvInBounds(m, e) || !mvDiffOK(m, n.best) {
			return 1 << 30
		}
		rate := fe.lambdaCost(mvCost(m, n.best))
		if rate >= limit {
			return 1 << 30
		}
		ro := ref.y.off(x0+int(m.col>>3), y0+int(m.row>>3))
		return sadBilinear16(sp, so, ss, rp, ro, rs, int(m.col&7), int(m.row&7), limit-rate) + rate
	}
	steps := [2]int16{4, 2}
	for si := 0; si < fe.subpel && si < 2; si++ {
		st := steps[si]
		c0 := best
		l := subCost(mv{row: c0.row, col: c0.col - st}, bestC)
		rr := subCost(mv{row: c0.row, col: c0.col + st}, bestC)
		u := subCost(mv{row: c0.row - st, col: c0.col}, bestC)
		d := subCost(mv{row: c0.row + st, col: c0.col}, bestC)
		dc, dr := -st, -st
		hc, vc := l, u
		if rr < l {
			dc, hc = st, rr
		}
		if d < u {
			dr, vc = st, d
		}
		if hc < bestC {
			best, bestC = mv{row: c0.row, col: c0.col + dc}, hc
		}
		if vc < bestC {
			best, bestC = mv{row: c0.row + dr, col: c0.col}, vc
		}
		if dg := subCost(mv{row: c0.row + dr, col: c0.col + dc}, bestC); dg < bestC {
			best, bestC = mv{row: c0.row + dr, col: c0.col + dc}, dg
		}
	}
	return best, true
}

// mvDiffOK reports whether m - best fits the vector coding range.
func mvDiffOK(m, best mv) bool {
	dr := int(m.row) - int(best.row)
	dc := int(m.col) - int(best.col)
	return dr >= -2*maxMVDiff && dr <= 2*maxMVDiff && dc >= -2*maxMVDiff && dc <= 2*maxMVDiff
}
