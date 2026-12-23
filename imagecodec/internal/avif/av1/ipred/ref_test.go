package ipred

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// refPredict is a literal, unoptimised transcription of the intra prediction
// process (7.11.2) used to cross-check the optimised Predict on inputs the
// golden test does not cover (for example non-square sizes that are not
// transform sizes). It filters and upsamples both edges exactly as the spec
// does, whether or not the selected zone reads them.
func refPredict(buf []uint16, stride int, prm *Params) {
	const off = 64
	var aboveRow, leftCol [off + 512]int
	at := func(yy, xx int) int { return int(buf[yy*stride+xx]) }
	w, h := 1<<prm.Log2W, 1<<prm.Log2H
	x, y := prm.X, prm.Y
	bd := prm.BitDepth
	maxX, maxY := prm.MaxX, prm.MaxY
	haveLeft, haveAbove := prm.HaveLeft, prm.HaveAbove
	for i := 0; i < w+h; i++ {
		switch {
		case !haveAbove && haveLeft:
			aboveRow[off+i] = at(y, x-1)
		case !haveAbove && !haveLeft:
			aboveRow[off+i] = (1 << (bd - 1)) - 1
		default:
			aboveLimit := x + w - 1
			if prm.HaveAboveRight {
				aboveLimit = x + 2*w - 1
			}
			aboveLimit = min(maxX, aboveLimit)
			aboveRow[off+i] = at(y-1, min(aboveLimit, x+i))
		}
		switch {
		case !haveLeft && haveAbove:
			leftCol[off+i] = at(y-1, x)
		case !haveLeft && !haveAbove:
			leftCol[off+i] = (1 << (bd - 1)) + 1
		default:
			leftLimit := y + h - 1
			if prm.HaveBelowLeft {
				leftLimit = y + 2*h - 1
			}
			leftLimit = min(maxY, leftLimit)
			leftCol[off+i] = at(min(leftLimit, y+i), x-1)
		}
	}
	switch {
	case haveAbove && haveLeft:
		aboveRow[off-1] = at(y-1, x-1)
	case haveAbove:
		aboveRow[off-1] = at(y-1, x)
	case haveLeft:
		aboveRow[off-1] = at(y, x-1)
	default:
		aboveRow[off-1] = 1 << (bd - 1)
	}
	leftCol[off-1] = aboveRow[off-1]
	A := func(i int) int { return aboveRow[off+i] }
	L := func(i int) int { return leftCol[off+i] }
	clip := func(v int) int { return min(max(v, 0), 1<<bd-1) }
	r2 := func(v, n int) int { return (v + (1 << (n - 1))) >> n }

	pred := make([][]int, h)
	for i := range pred {
		pred[i] = make([]int, w)
	}
	mode := prm.Mode
	switch {
	case prm.Plane == 0 && prm.UseFilterIntra:
		var p [7]int
		for i2 := 0; i2 < h>>1; i2++ {
			for j4 := 0; j4 < w>>2; j4++ {
				for i := 0; i < 7; i++ {
					if i < 5 {
						switch {
						case i2 == 0:
							p[i] = A((j4 << 2) + i - 1)
						case j4 == 0 && i == 0:
							p[i] = L((i2 << 1) - 1)
						default:
							p[i] = pred[(i2<<1)-1][(j4<<2)+i-1]
						}
					} else if j4 == 0 {
						p[i] = L((i2 << 1) + i - 5)
					} else {
						p[i] = pred[(i2<<1)+i-5][(j4<<2)-1]
					}
				}
				for i1 := 0; i1 < 2; i1++ {
					for j1 := 0; j1 < 4; j1++ {
						pr := 0
						for i := 0; i < 7; i++ {
							pr += Intra_Filter_Taps[prm.FilterIntraMode][(i1<<2)+j1][i] * p[i]
						}
						pred[(i2<<1)+i1][(j4<<2)+j1] = clip(round2Signed(pr, INTRA_FILTER_SCALE_BITS))
					}
				}
			}
		}
	case mode >= V_PRED && mode <= D67_PRED:
		pAngle := Mode_To_Angle[mode] + prm.AngleDelta*ANGLE_STEP
		upsampleAbove, upsampleLeft := 0, 0
		filterEdge := func(arr *[off + 512]int, sz, strength int) {
			if strength == 0 {
				return
			}
			edge := make([]int, sz)
			for i := range edge {
				edge[i] = arr[off+i-1]
			}
			for i := 1; i < sz; i++ {
				s := 0
				for j := 0; j < INTRA_EDGE_TAPS; j++ {
					k := min(max(i-2+j, 0), sz-1)
					s += Intra_Edge_Kernel[strength-1][j] * edge[k]
				}
				arr[off+i-1] = (s + 8) >> 4
			}
		}
		upsample := func(arr *[off + 512]int, numPx int) {
			dup := make([]int, numPx+3)
			dup[0] = arr[off-1]
			for i := -1; i < numPx; i++ {
				dup[i+2] = arr[off+i]
			}
			dup[numPx+2] = arr[off+numPx-1]
			arr[off-2] = dup[0]
			for i := 0; i < numPx; i++ {
				s := -dup[i] + 9*dup[i+1] + 9*dup[i+2] - dup[i+3]
				arr[off+2*i-1] = clip(r2(s, 4))
				arr[off+2*i] = dup[i+2]
			}
		}
		if prm.EnableIntraEdgeFilter {
			ft := prm.FilterType
			if pAngle != 90 && pAngle != 180 {
				if pAngle > 90 && pAngle < 180 && w+h >= 24 {
					c := r2(L(0)*5+A(-1)*6+A(0)*5, 4)
					aboveRow[off-1], leftCol[off-1] = c, c
				}
				if haveAbove {
					numPx := min(w, maxX-x+1) + 1
					if pAngle < 90 {
						numPx += h
					}
					filterEdge(&aboveRow, numPx, edgeFilterStrength(w, h, ft, pAngle-90))
				}
				if haveLeft {
					numPx := min(h, maxY-y+1) + 1
					if pAngle > 180 {
						numPx += w
					}
					filterEdge(&leftCol, numPx, edgeFilterStrength(w, h, ft, pAngle-180))
				}
			}
			if useUpsample(w, h, ft, pAngle-90) {
				upsampleAbove = 1
				numPx := w
				if pAngle < 90 {
					numPx += h
				}
				upsample(&aboveRow, numPx)
			}
			if useUpsample(w, h, ft, pAngle-180) {
				upsampleLeft = 1
				numPx := h
				if pAngle > 180 {
					numPx += w
				}
				upsample(&leftCol, numPx)
			}
		}
		var dx, dy int
		if pAngle < 90 {
			dx = Dr_Intra_Derivative[pAngle]
		} else if pAngle > 90 && pAngle < 180 {
			dx = Dr_Intra_Derivative[180-pAngle]
		}
		if pAngle > 90 && pAngle < 180 {
			dy = Dr_Intra_Derivative[pAngle-90]
		} else if pAngle > 180 {
			dy = Dr_Intra_Derivative[270-pAngle]
		}
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				switch {
				case pAngle < 90:
					idx := (i + 1) * dx
					base := (idx >> (6 - upsampleAbove)) + (j << upsampleAbove)
					shift := ((idx << upsampleAbove) >> 1) & 0x1F
					maxBaseX := (w + h - 1) << upsampleAbove
					if base < maxBaseX {
						pred[i][j] = r2(A(base)*(32-shift)+A(base+1)*shift, 5)
					} else {
						pred[i][j] = A(maxBaseX)
					}
				case pAngle > 90 && pAngle < 180:
					idx := (j << 6) - (i+1)*dx
					base := idx >> (6 - upsampleAbove)
					if base >= -(1 << upsampleAbove) {
						shift := ((idx << upsampleAbove) >> 1) & 0x1F
						pred[i][j] = r2(A(base)*(32-shift)+A(base+1)*shift, 5)
					} else {
						idx = (i << 6) - (j+1)*dy
						base = idx >> (6 - upsampleLeft)
						shift := ((idx << upsampleLeft) >> 1) & 0x1F
						pred[i][j] = r2(L(base)*(32-shift)+L(base+1)*shift, 5)
					}
				case pAngle > 180:
					idx := (j + 1) * dy
					base := (idx >> (6 - upsampleLeft)) + (i << upsampleLeft)
					shift := ((idx << upsampleLeft) >> 1) & 0x1F
					pred[i][j] = r2(L(base)*(32-shift)+L(base+1)*shift, 5)
				case pAngle == 90:
					pred[i][j] = A(j)
				default:
					pred[i][j] = L(i)
				}
			}
		}
	case mode == SMOOTH_PRED || mode == SMOOTH_V_PRED || mode == SMOOTH_H_PRED:
		wX := smWeights[w : 2*w]
		wY := smWeights[h : 2*h]
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				switch mode {
				case SMOOTH_PRED:
					s := int(wY[i])*A(j) + (256-int(wY[i]))*L(h-1) + int(wX[j])*L(i) + (256-int(wX[j]))*A(w-1)
					pred[i][j] = r2(s, 9)
				case SMOOTH_V_PRED:
					pred[i][j] = r2(int(wY[i])*A(j)+(256-int(wY[i]))*L(h-1), 8)
				default:
					pred[i][j] = r2(int(wX[j])*L(i)+(256-int(wX[j]))*A(w-1), 8)
				}
			}
		}
	case mode == DC_PRED:
		var avg int
		switch {
		case haveLeft && haveAbove:
			sum := 0
			for k := 0; k < h; k++ {
				sum += L(k)
			}
			for k := 0; k < w; k++ {
				sum += A(k)
			}
			sum += (w + h) >> 1
			avg = sum / (w + h)
		case haveLeft:
			sum := 0
			for k := 0; k < h; k++ {
				sum += L(k)
			}
			avg = clip((sum + (h >> 1)) >> prm.Log2H)
		case haveAbove:
			sum := 0
			for k := 0; k < w; k++ {
				sum += A(k)
			}
			avg = clip((sum + (w >> 1)) >> prm.Log2W)
		default:
			avg = 1 << (bd - 1)
		}
		for i := range pred {
			for j := range pred[i] {
				pred[i][j] = avg
			}
		}
	default:
		for i := 0; i < h; i++ {
			for j := 0; j < w; j++ {
				base := A(j) + L(i) - A(-1)
				pLeft, pTop, pTopLeft := abs(base-L(i)), abs(base-A(j)), abs(base-A(-1))
				switch {
				case pLeft <= pTop && pLeft <= pTopLeft:
					pred[i][j] = L(i)
				case pTop <= pTopLeft:
					pred[i][j] = A(j)
				default:
					pred[i][j] = A(-1)
				}
			}
		}
	}
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			buf[(y+i)*stride+x+j] = uint16(pred[i][j])
		}
	}
}

// refCfL is a literal transcription of 7.11.5.
func refCfL(chroma []uint16, cstride int, luma []uint16, lstride int, startX, startY, txSz, subX, subY,
	maxLumaW, maxLumaH, alpha, bitDepth int) {
	w, h := Tx_Width[txSz], Tx_Height[txSz]
	L := make([][]int, h)
	lumaAvg := 0
	for i := 0; i < h; i++ {
		L[i] = make([]int, w)
		lumaY := min((startY+i)<<subY, maxLumaH-(1<<subY))
		for j := 0; j < w; j++ {
			lumaX := min((startX+j)<<subX, maxLumaW-(1<<subX))
			t := 0
			for dy := 0; dy <= subY; dy++ {
				for dx := 0; dx <= subX; dx++ {
					t += int(luma[(lumaY+dy)*lstride+lumaX+dx])
				}
			}
			v := t << (3 - subX - subY)
			L[i][j] = v
			lumaAvg += v
		}
	}
	n := Tx_Width_Log2[txSz] + Tx_Height_Log2[txSz]
	lumaAvg = (lumaAvg + (1 << (n - 1))) >> n
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			p := (startY+i)*cstride + startX + j
			dc := int(chroma[p])
			scaled := round2Signed(alpha*(L[i][j]-lumaAvg), 6)
			chroma[p] = uint16(min(max(dc+scaled, 0), 1<<bitDepth-1))
		}
	}
}
