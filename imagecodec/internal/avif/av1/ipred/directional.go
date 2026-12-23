package ipred

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// directional is the directional intra prediction process (7.11.2.4),
// including the filter corner (7.11.2.7), edge filter strength selection
// (7.11.2.9), edge upsample selection (7.11.2.10), edge upsample (7.11.2.11)
// and edge filter (7.11.2.12) processes. AboveRow/LeftCol have been built
// for indices -1..w+h-1.
//
// Edges that the selected zone never reads are not filtered or upsampled:
// the spec processes them, but the result cannot influence the prediction
// (AboveRow and LeftCol are separate arrays, and the filters only write the
// array they are applied to).
func (p *Predictor) directional(buf []uint16, stride int, prm *Params, w, h, maxV int) {
	x, y := prm.X, prm.Y
	pAngle := Mode_To_Angle[prm.Mode] + prm.AngleDelta*ANGLE_STEP
	upsampleAbove, upsampleLeft := 0, 0
	usesAbove := pAngle < 180 // zones 1 and 2, and pAngle == 90
	usesLeft := pAngle > 90   // zones 2 and 3, and pAngle == 180
	o := edgeOff
	if prm.EnableIntraEdgeFilter {
		filterType := 0
		if prm.FilterType != 0 {
			filterType = 1
		}
		if pAngle != 90 && pAngle != 180 {
			if pAngle > 90 && pAngle < 180 && w+h >= 24 {
				// 7.11.2.7 filter corner.
				s := int(p.left[o])*5 + int(p.above[o-1])*6 + int(p.above[o])*5
				c := uint16((s + 8) >> 4)
				p.left[o-1] = c
				p.above[o-1] = c
			}
			if prm.HaveAbove && usesAbove {
				strength := edgeFilterStrength(w, h, filterType, pAngle-90)
				numPx := min(w, prm.MaxX-x+1) + 1
				if pAngle < 90 {
					numPx += h
				}
				p.edgeFilter(&p.above, numPx, strength)
			}
			if prm.HaveLeft && usesLeft {
				strength := edgeFilterStrength(w, h, filterType, pAngle-180)
				numPx := min(h, prm.MaxY-y+1) + 1
				if pAngle > 180 {
					numPx += w
				}
				p.edgeFilter(&p.left, numPx, strength)
			}
		}
		if usesAbove && useUpsample(w, h, filterType, pAngle-90) {
			upsampleAbove = 1
			numPx := w
			if pAngle < 90 {
				numPx += h
			}
			p.edgeUpsample(&p.above, numPx, maxV)
		}
		if usesLeft && useUpsample(w, h, filterType, pAngle-180) {
			upsampleLeft = 1
			numPx := h
			if pAngle > 180 {
				numPx += w
			}
			p.edgeUpsample(&p.left, numPx, maxV)
		}
	}

	pos := y*stride + x
	switch {
	case pAngle < 90:
		p.zone1(buf[pos:], stride, w, h, Dr_Intra_Derivative[pAngle], upsampleAbove)
	case pAngle > 90 && pAngle < 180:
		p.zone2(buf[pos:], stride, w, h, Dr_Intra_Derivative[180-pAngle],
			Dr_Intra_Derivative[pAngle-90], upsampleAbove, upsampleLeft)
	case pAngle > 180:
		p.zone3(buf[pos:], stride, w, h, Dr_Intra_Derivative[270-pAngle], upsampleLeft)
	case pAngle == 90:
		src := p.above[o : o+w]
		for i := 0; i < h; i++ {
			copy(buf[pos:pos+w], src)
			pos += stride
		}
	default: // pAngle == 180
		for i := 0; i < h; i++ {
			fill16(buf[pos:pos+w], p.left[o+i])
			pos += stride
		}
	}
}

// zone1 predicts 0 < pAngle < 90 from AboveRow only. dst starts at the
// block's top-left sample.
func (p *Predictor) zone1(dst []uint16, stride, w, h, dx, upsampleAbove int) {
	above := p.above[edgeOff:]
	maxBaseX := (w + h - 1) << upsampleAbove
	edgeV := above[maxBaseX]
	pos := 0
	for i := 0; i < h; i++ {
		idx := (i + 1) * dx
		base := idx >> (6 - upsampleAbove)
		shift := ((idx << upsampleAbove) >> 1) & 0x1F
		row := dst[pos : pos+w]
		for j := range row {
			if base >= maxBaseX {
				fill16(row[j:], edgeV)
				break
			}
			row[j] = uint16((int(above[base])*(32-shift) + int(above[base+1])*shift + 16) >> 5)
			base += 1 << upsampleAbove
		}
		pos += stride
	}
}

// zone2 predicts 90 < pAngle < 180 from AboveRow, LeftCol and the corner.
// For every valid angle and size the indices stay within the elements the
// spec defines (TestDirectionalIndexRanges checks this arithmetically).
func (p *Predictor) zone2(dst []uint16, stride, w, h, dx, dy, upsampleAbove, upsampleLeft int) {
	above := p.above[:]
	left := p.left[:]
	o := edgeOff
	pos := 0
	for i := 0; i < h; i++ {
		row := dst[pos : pos+w]
		idxA := -(i + 1) * dx
		// The spec uses AboveRow when base >= -(1 << upsampleAbove), i.e.
		// when idx >> (6 - upsampleAbove) >= -(1 << upsampleAbove), which
		// is idx >= -64 for both upsampling settings. idx grows with j, so
		// the columns j < jSplit read LeftCol and the rest read AboveRow.
		jSplit := 0
		if t := -64 - idxA; t > 0 {
			jSplit = min((t+63)>>6, w)
		}
		for j := 0; j < jSplit; j++ {
			idx := (i << 6) - (j+1)*dy
			base := idx >> (6 - upsampleLeft)
			shift := ((idx << upsampleLeft) >> 1) & 0x1F
			row[j] = uint16((int(left[o+base])*(32-shift) + int(left[o+base+1])*shift + 16) >> 5)
		}
		for j := jSplit; j < w; j++ {
			idx := (j << 6) + idxA
			base := idx >> (6 - upsampleAbove)
			shift := ((idx << upsampleAbove) >> 1) & 0x1F
			row[j] = uint16((int(above[o+base])*(32-shift) + int(above[o+base+1])*shift + 16) >> 5)
		}
		pos += stride
	}
}

// zone3 predicts 180 < pAngle < 270 from LeftCol only. The spec walks the
// block column by column; the base index and the shift depend only on the
// column, so they are tabulated and the block is written row by row.
func (p *Predictor) zone3(dst []uint16, stride, w, h, dy, upsampleLeft int) {
	left := p.left[edgeOff:]
	var shifts [64]int32
	bases := p.col[:w]
	for j := range bases {
		idx := (j + 1) * dy
		bases[j] = int32(idx >> (6 - upsampleLeft))
		shifts[j] = int32(((idx << upsampleLeft) >> 1) & 0x1F)
	}
	pos := 0
	for i := 0; i < h; i++ {
		row := dst[pos : pos+w]
		off := i << upsampleLeft
		for j := range row {
			base := int(bases[j]) + off
			shift := int(shifts[j])
			row[j] = uint16((int(left[base])*(32-shift) + int(left[base+1])*shift + 16) >> 5)
		}
		pos += stride
	}
}

// edgeFilterStrength is the intra edge filter strength selection process
// (7.11.2.9).
func edgeFilterStrength(w, h, filterType, delta int) int {
	d := abs(delta)
	blkWh := w + h
	strength := 0
	if filterType == 0 {
		switch {
		case blkWh <= 8:
			if d >= 56 {
				strength = 1
			}
		case blkWh <= 16:
			if d >= 40 {
				strength = 1
			}
		case blkWh <= 24:
			if d >= 8 {
				strength = 1
			}
			if d >= 16 {
				strength = 2
			}
			if d >= 32 {
				strength = 3
			}
		case blkWh <= 32:
			strength = 1
			if d >= 4 {
				strength = 2
			}
			if d >= 32 {
				strength = 3
			}
		default:
			strength = 3
		}
	} else {
		switch {
		case blkWh <= 8:
			if d >= 40 {
				strength = 1
			}
			if d >= 64 {
				strength = 2
			}
		case blkWh <= 16:
			if d >= 20 {
				strength = 1
			}
			if d >= 48 {
				strength = 2
			}
		case blkWh <= 24:
			if d >= 4 {
				strength = 3
			}
		default:
			strength = 3
		}
	}
	return strength
}

// useUpsample is the intra edge upsample selection process (7.11.2.10).
func useUpsample(w, h, filterType, delta int) bool {
	d := abs(delta)
	if d <= 0 || d >= 40 {
		return false
	}
	if filterType == 0 {
		return w+h <= 16
	}
	return w+h <= 8
}

// edgeFilter is the intra edge filter process (7.11.2.12) applied to arr
// (AboveRow or LeftCol, element i stored at edgeOff+i) with size sz.
func (p *Predictor) edgeFilter(arr *[edgeLen]uint16, sz, strength int) {
	if strength == 0 || sz < 2 || sz > edgeLen-edgeOff+1 {
		return
	}
	edge := p.edge[:sz]
	copy(edge, arr[edgeOff-1:edgeOff-1+sz])
	k := &Intra_Edge_Kernel[strength-1]
	out := arr[edgeOff-1 : edgeOff-1+sz]
	last := sz - 1
	for i := 1; i < sz; i++ {
		s := 0
		for j := 0; j < INTRA_EDGE_TAPS; j++ {
			idx := i - 2 + j
			if idx < 0 {
				idx = 0
			} else if idx > last {
				idx = last
			}
			s += k[j] * int(edge[idx])
		}
		out[i] = uint16((s + 8) >> 4)
	}
}

// edgeUpsample is the intra edge upsample process (7.11.2.11): on entry
// elements -1..numPx-1 of arr are valid, on exit -2..2*numPx-2 hold the
// upsampled edge.
func (p *Predictor) edgeUpsample(arr *[edgeLen]uint16, numPx, maxV int) {
	if numPx < 1 || 2*numPx-2 >= edgeLen-edgeOff || numPx+3 > edgeLen {
		return
	}
	o := edgeOff
	dup := p.edge[:numPx+3]
	dup[0] = arr[o-1]
	copy(dup[1:numPx+2], arr[o-1:o+numPx])
	dup[numPx+2] = arr[o+numPx-1]
	arr[o-2] = dup[0]
	for i := 0; i < numPx; i++ {
		s := -int(dup[i]) + 9*int(dup[i+1]) + 9*int(dup[i+2]) - int(dup[i+3])
		arr[o+2*i-1] = clip1((s+8)>>4, maxV)
		arr[o+2*i] = dup[i+2]
	}
}
