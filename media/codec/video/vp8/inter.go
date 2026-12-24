// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Inter prediction (RFC 6386 section 14, libvpx reconinter.c / filter.c).
//
// Reference frames have no border: libvpx extends each reference by 32
// pixels (16 for chroma) replicating the macroblock-aligned edge, and
// bounds motion vectors so that predictions stay inside that border.
// Clamping coordinates into the aligned plane is equivalent there, and
// keeps any vector a hostile stream produces memory safe.

// plane is one reference plane (macroblock-aligned size).
type plane struct {
	pix    []byte
	stride int
	w, h   int
}

// predScratch is per-goroutine scratch for edge emulation and filtering.
type predScratch struct {
	edge [21 * 21]byte
	tmp  [21 * 16]byte
	btmp [17 * 16]int32
}

// predictInter writes the w x h prediction at integer position (x, y)
// with 1/8 fractional offsets (fx, fy) from ref into dst.
func predictInter(s *predScratch, dst []byte, doff, dstride int, ref *plane, x, y, fx, fy, w, h int, bilinear bool) {
	src := ref.pix
	sstride := ref.stride
	soff := 0
	if x-2 >= 0 && y-2 >= 0 && x+w+3 <= ref.w && y+h+3 <= ref.h {
		soff = y*sstride + x
	} else {
		// Build an edge-replicated (w+5) x (h+5) window around the block.
		ew := w + 5
		for j := 0; j < h+5; j++ {
			yy := clampInt(y-2+j, 0, ref.h-1)
			row := ref.pix[yy*ref.stride : yy*ref.stride+ref.w]
			e := s.edge[j*ew : j*ew+ew]
			for i := range e {
				e[i] = row[clampInt(x-2+i, 0, ref.w-1)]
			}
		}
		src = s.edge[:]
		sstride = ew
		soff = 2*ew + 2
	}
	if fx == 0 && fy == 0 {
		for j := 0; j < h; j++ {
			copy(dst[doff+j*dstride:doff+j*dstride+w], src[soff+j*sstride:soff+j*sstride+w])
		}
		return
	}
	if bilinear {
		bilinearPredict(s, dst, doff, dstride, src, soff, sstride, fx, fy, w, h)
		return
	}
	sixtapPredict(s, dst, doff, dstride, src, soff, sstride, fx, fy, w, h)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// clampMVToBorder is libvpx clamp_mv_to_umv_border.
func clampMVToBorder(m mv, e *mbEdges) mv {
	col, row := int(m.col), int(m.row)
	if col < e.left-(19<<3) {
		col = e.left - (16 << 3)
	} else if col > e.right+(18<<3) {
		col = e.right + (16 << 3)
	}
	if row < e.top-(19<<3) {
		row = e.top - (16 << 3)
	} else if row > e.bottom+(18<<3) {
		row = e.bottom + (16 << 3)
	}
	return mv{row: int16(row), col: int16(col)}
}

// clampUVMVToBorder is libvpx clamp_uvmv_to_umv_border.
func clampUVMVToBorder(m mv, e *mbEdges) mv {
	col, row := int(m.col), int(m.row)
	if 2*col < e.left-(19<<3) {
		col = (e.left - (16 << 3)) >> 1
	}
	if 2*col > e.right+(18<<3) {
		col = (e.right + (16 << 3)) >> 1
	}
	if 2*row < e.top-(19<<3) {
		row = (e.top - (16 << 3)) >> 1
	}
	if 2*row > e.bottom+(18<<3) {
		row = (e.bottom + (16 << 3)) >> 1
	}
	return mv{row: int16(row), col: int16(col)}
}

// predictInterMB builds the prediction of an inter macroblock into dst
// (libvpx vp8_build_inter_predictors_mb).
func (fs *frameState) predictInterMB(s *predScratch, mi *mbInfo, r, c int) {
	refb := fs.refs[mi.ref]
	dst := fs.dst
	bil := fs.h.bilinear
	e := fs.edges(r, c)
	yref := plane{pix: refb.y, stride: refb.yStride, w: refb.aw, h: refb.ah}
	uref := plane{pix: refb.u, stride: refb.uvStride, w: refb.aw >> 1, h: refb.ah >> 1}
	vref := plane{pix: refb.v, stride: refb.uvStride, w: refb.aw >> 1, h: refb.ah >> 1}
	x0, y0 := c*16, r*16
	yoff := y0*dst.yStride + x0
	uvoff := (y0>>1)*dst.uvStride + (x0 >> 1)
	fullMask := int16(-1)
	if fs.h.fullPixel {
		fullMask = ^int16(7)
	}
	if mi.yMode != modeSplit {
		m := mi.mv
		if mi.needClamp {
			m = clampMVToBorder(m, &e)
		}
		predictInter(s, dst.y, yoff, dst.yStride, &yref, x0+int(m.col>>3), y0+int(m.row>>3), int(m.col&7), int(m.row&7), 16, 16, bil)
		// Chroma: round away from zero, halve (truncating), mask.
		ur := int(m.row)
		uc := int(m.col)
		ur += 1 | (ur >> 31)
		uc += 1 | (uc >> 31)
		um := mv{row: int16(ur/2) & fullMask, col: int16(uc/2) & fullMask}
		cx, cy := x0>>1+int(um.col>>3), y0>>1+int(um.row>>3)
		predictInter(s, dst.u, uvoff, dst.uvStride, &uref, cx, cy, int(um.col&7), int(um.row&7), 8, 8, bil)
		predictInter(s, dst.v, uvoff, dst.uvStride, &vref, cx, cy, int(um.col&7), int(um.row&7), 8, 8, bil)
		return
	}
	if mi.partitioning < 3 {
		for _, b := range [4]int{0, 2, 8, 10} {
			m := mi.bmvs[b]
			if mi.needClamp {
				m = clampMVToBorder(m, &e)
			}
			bx, by := x0+(b&3)*4, y0+(b>>2)*4
			predictInter(s, dst.y, by*dst.yStride+bx, dst.yStride, &yref, bx+int(m.col>>3), by+int(m.row>>3), int(m.col&7), int(m.row&7), 8, 8, bil)
		}
	} else {
		for b := 0; b < 16; b++ {
			m := mi.bmvs[b]
			if mi.needClamp {
				m = clampMVToBorder(m, &e)
			}
			bx, by := x0+(b&3)*4, y0+(b>>2)*4
			predictInter(s, dst.y, by*dst.yStride+bx, dst.yStride, &yref, bx+int(m.col>>3), by+int(m.row>>3), int(m.col&7), int(m.row&7), 4, 4, bil)
		}
	}
	// Chroma MVs: average of the 4 luma MVs of each 8x8 quadrant.
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			yb := i*8 + j*2
			var um mv
			t := int(mi.bmvs[yb].row) + int(mi.bmvs[yb+1].row) + int(mi.bmvs[yb+4].row) + int(mi.bmvs[yb+5].row)
			t += 4 + ((t >> 31) * 8)
			um.row = int16(t/8) & fullMask
			t = int(mi.bmvs[yb].col) + int(mi.bmvs[yb+1].col) + int(mi.bmvs[yb+4].col) + int(mi.bmvs[yb+5].col)
			t += 4 + ((t >> 31) * 8)
			um.col = int16(t/8) & fullMask
			if mi.needClamp {
				um = clampUVMVToBorder(um, &e)
			}
			bx, by := x0>>1+j*4, y0>>1+i*4
			off := by*dst.uvStride + bx
			cx, cy := bx+int(um.col>>3), by+int(um.row>>3)
			predictInter(s, dst.u, off, dst.uvStride, &uref, cx, cy, int(um.col&7), int(um.row&7), 4, 4, bil)
			predictInter(s, dst.v, off, dst.uvStride, &vref, cx, cy, int(um.col&7), int(um.row&7), 4, 4, bil)
		}
	}
}
