// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import "browser/media/codec/video/vp9/internal/lf"

// The loop filter follows libvpx vp9_filter_block_plane_non420 for every
// plane and subsampling (for 4:2:0 and luma it yields the same edges,
// levels and order as libvpx's mask-based ss00/ss11 paths): per 64x64
// superblock in raster order, per plane, first all vertical edges (row by
// row, left to right, each 8x8 edge followed by its internal 4x4 edge),
// then all horizontal edges.

// filterLevel is get_filter_level.
func (fs *frameState) filterLevel(b *blockInfo) uint8 {
	rf := b.refFrame[0]
	if rf < refIntra {
		rf = refIntra
	}
	return fs.lfLvl[b.segID][rf][modeLFLut[b.yMode]]
}

// loopFilterSB filters the superblock at (miRow, miCol).
func loopFilterSB[P pixel](fs *frameState, planes [3][]P, miRow, miCol int) {
	for p := 0; p < 3; p++ {
		lfPlane(fs, planes[p], p, miRow, miCol)
	}
}

func lfPlane[P pixel](fs *frameState, buf []P, plane, miRow, miCol int) {
	h := fs.h
	ssx, ssy := 0, 0
	if plane > 0 {
		ssx, ssy = h.ssx, h.ssy
	}
	rowStep := 1 << uint(ssy)
	colStep := 1 << uint(ssx)
	stride := fs.buf.stride[plane]
	base := ((miRow*8)>>uint(ssy))*stride + ((miCol * 8) >> uint(ssx))
	bd := h.bitDepth

	var mask16, mask8, mask4, mask4int [8]uint32
	var lfl [64]uint8

	for r := 0; r < 8 && miRow+r < fs.miRows; r += rowStep {
		var m16c, m8c, m4c uint32
		for c := 0; c < 8 && miCol+c < fs.miCols; c += colStep {
			b := &fs.blocks[fs.grid[(miRow+r)*fs.miCols+miCol+c]]
			bs := b.bsize
			skipThis := b.skip && b.isInter
			edgeLeft := true
			if num4x4W[bs] > 1 {
				edgeLeft = c&(int(num8x8W[bs])-1) == 0
			}
			skipC := skipThis && !edgeLeft
			edgeAbove := true
			if num4x4H[bs] > 1 {
				edgeAbove = r&(int(num8x8H[bs])-1) == 0
			}
			skipR := skipThis && !edgeAbove
			tx := b.txSize
			if plane > 0 {
				tx = uvTxSize(bs, b.txSize, ssx, ssy)
			}
			borderC := ssx != 0 && miCol+c == fs.miCols-1
			borderR := ssy != 0 && miRow+r == fs.miRows-1
			cc := c >> uint(ssx)
			rr := r >> uint(ssy)
			bit := uint32(1) << uint(cc)
			lvl := fs.filterLevel(b)
			lfl[(r<<3)+cc] = lvl
			if lvl == 0 {
				continue
			}
			switch tx {
			case tx32x32:
				if !skipC && cc&3 == 0 {
					if !borderC {
						m16c |= bit
					} else {
						m8c |= bit
					}
				}
				if !skipR && rr&3 == 0 {
					if !borderR {
						mask16[r] |= bit
					} else {
						mask8[r] |= bit
					}
				}
			case tx16x16:
				if !skipC && cc&1 == 0 {
					if !borderC {
						m16c |= bit
					} else {
						m8c |= bit
					}
				}
				if !skipR && rr&1 == 0 {
					if !borderR {
						mask16[r] |= bit
					} else {
						mask8[r] |= bit
					}
				}
			default:
				if !skipC {
					if tx == tx8x8 || cc&3 == 0 {
						m8c |= bit
					} else {
						m4c |= bit
					}
				}
				if !skipR {
					if tx == tx8x8 || rr&3 == 0 {
						mask8[r] |= bit
					} else {
						mask4[r] |= bit
					}
				}
				if !skipThis && tx < tx8x8 && !borderC {
					mask4int[r] |= bit
				}
			}
		}
		border := ^uint32(0)
		if miCol == 0 {
			border = ^uint32(1)
		}
		off := base + 8*(r>>uint(ssy))*stride
		lfVert(fs, buf, off, stride, m16c&border, m8c&border, m4c&border, mask4int[r], lfl[r<<3:], bd)
	}
	for r := 0; r < 8 && miRow+r < fs.miRows; r += rowStep {
		borderR := ssy != 0 && miRow+r == fs.miRows-1
		m4i := mask4int[r]
		if borderR {
			m4i = 0
		}
		var m16, m8, m4 uint32
		if miRow+r != 0 {
			m16, m8, m4 = mask16[r], mask8[r], mask4[r]
		}
		off := base + 8*(r>>uint(ssy))*stride
		lfHoriz(fs, buf, off, stride, m16, m8, m4, m4i, lfl[r<<3:], bd)
	}
}

// lfVert is filter_selectively_vert.
func lfVert[P pixel](fs *frameState, s []P, off, stride int, m16, m8, m4, m4i uint32, lfl []uint8, bd int) {
	for mask := m16 | m8 | m4 | m4i; mask != 0; mask >>= 1 {
		l := lfl[0]
		mbl, lim, hev := fs.lfMblim[l], fs.lfLim[l], fs.lfHev[l]
		if mask&1 != 0 {
			switch {
			case m16&1 != 0:
				lf.Filter16(s, off, 1, stride, 8, mbl, lim, hev, bd)
			case m8&1 != 0:
				lf.Filter8(s, off, 1, stride, 8, mbl, lim, hev, bd)
			case m4&1 != 0:
				lf.Filter4(s, off, 1, stride, 8, mbl, lim, hev, bd)
			}
		}
		if m4i&1 != 0 {
			lf.Filter4(s, off+4, 1, stride, 8, mbl, lim, hev, bd)
		}
		off += 8
		lfl = lfl[1:]
		m16 >>= 1
		m8 >>= 1
		m4 >>= 1
		m4i >>= 1
	}
}

// lfHoriz is filter_selectively_horiz (including its use of the first
// block's level for a 16-wide dual filter).
func lfHoriz[P pixel](fs *frameState, s []P, off, stride int, m16, m8, m4, m4i uint32, lfl []uint8, bd int) {
	var count uint
	for mask := m16 | m8 | m4 | m4i; mask != 0; mask >>= count {
		l := lfl[0]
		mbl, lim, hev := fs.lfMblim[l], fs.lfLim[l], fs.lfHev[l]
		count = 1
		if mask&1 != 0 {
			switch {
			case m16&1 != 0:
				if m16&3 == 3 {
					lf.Filter16(s, off, stride, 1, 16, mbl, lim, hev, bd)
					count = 2
				} else {
					lf.Filter16(s, off, stride, 1, 8, mbl, lim, hev, bd)
				}
			case m8&1 != 0 || m4&1 != 0:
				f := lf.Filter8[P]
				pair := m8&3 == 3
				if m8&1 == 0 {
					f = lf.Filter4[P]
					pair = m4&3 == 3
				}
				if pair {
					ln := lfl[1]
					mbln, limn, hevn := fs.lfMblim[ln], fs.lfLim[ln], fs.lfHev[ln]
					f(s, off, stride, 1, 8, mbl, lim, hev, bd)
					f(s, off+8, stride, 1, 8, mbln, limn, hevn, bd)
					if m4i&3 == 3 {
						lf.Filter4(s, off+4*stride, stride, 1, 8, mbl, lim, hev, bd)
						lf.Filter4(s, off+4*stride+8, stride, 1, 8, mbln, limn, hevn, bd)
					} else if m4i&1 != 0 {
						lf.Filter4(s, off+4*stride, stride, 1, 8, mbl, lim, hev, bd)
					} else if m4i&2 != 0 {
						lf.Filter4(s, off+4*stride+8, stride, 1, 8, mbln, limn, hevn, bd)
					}
					count = 2
				} else {
					f(s, off, stride, 1, 8, mbl, lim, hev, bd)
					if m4i&1 != 0 {
						lf.Filter4(s, off+4*stride, stride, 1, 8, mbl, lim, hev, bd)
					}
				}
			default:
				lf.Filter4(s, off+4*stride, stride, 1, 8, mbl, lim, hev, bd)
			}
		}
		off += 8 * int(count)
		lfl = lfl[count:]
		m16 >>= count
		m8 >>= count
		m4 >>= count
		m4i >>= count
	}
}
