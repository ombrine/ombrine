package av1

import (
	"browser/imagecodec/internal/avif/av1/mc"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Inter prediction driver (7.11.3.1 - 7.11.3.3, 7.11.3.9, 7.11.3.15): the
// parts of the inter prediction process that depend on decoder state. The
// sample processes live in package mc.

// interScratch holds the per-worker buffers of inter prediction.
type interScratch struct {
	preds [2][]int32 // 128 x 128, stride w
	mask  []uint8    // 128 x 128
	obmc  []uint16   // 64 x 64
	// maskRef/maskStride: the Mask array of the current block (a wedge
	// table or mask).
	maskRef    []uint8
	maskStride int
	// ref is the reference plane of the current prediction (kept here so
	// that passing it to package mc does not allocate).
	ref mc.Plane
}

func newInterScratch() *interScratch {
	return &interScratch{
		preds: [2][]int32{make([]int32, 128*128), make([]int32, 128*128)},
		mask:  make([]uint8, 128*128),
		obmc:  make([]uint16, 64*64),
	}
}

var quantDistWeight = [4][2]int{{2, 3}, {2, 5}, {2, 7}, {1, MAX_FRAME_DISTANCE}}
var quantDistLookup = [4][2]int{{9, 7}, {11, 5}, {12, 4}, {13, 3}}

// predictInterBlock is the inter part of compute_prediction() (5.11.33)
// for an inter block of an inter frame.
func (d *decoder) predictInterBlock() {
	s := d.seq
	f := &d.fh
	t := &d.tile
	fs := d.frame
	if t.scratch == nil {
		t.scratch = newInterScratch()
	}
	sbMask := 15
	if s.use_128x128_superblock {
		sbMask = 31
	}
	subBlockMiRow := t.MiRow & sbMask
	subBlockMiCol := t.MiCol & sbMask
	t.IsInterIntra = t.RefFrame[1] == INTRA_FRAME
	np := 1
	if t.HasChroma {
		np = 3
	}
	for plane := 0; plane < np; plane++ {
		planeSz := d.getPlaneResidualSize(t.MiSize, plane)
		num4x4W := Num_4x4_Blocks_Wide[planeSz]
		num4x4H := Num_4x4_Blocks_High[planeSz]
		subX, subY := 0, 0
		if plane > 0 {
			subX, subY = s.subsampling_x, s.subsampling_y
		}
		baseX := (t.MiCol >> uint(subX)) * MI_SIZE
		baseY := (t.MiRow >> uint(subY)) * MI_SIZE
		candRow := (t.MiRow >> uint(subY)) << uint(subY)
		candCol := (t.MiCol >> uint(subX)) << uint(subX)
		if t.IsInterIntra {
			mode := SMOOTH_PRED
			switch t.interintra_mode {
			case II_DC_PRED:
				mode = DC_PRED
			case II_V_PRED:
				mode = V_PRED
			case II_H_PRED:
				mode = H_PRED
			}
			bd := &t.BlockDecoded[plane]
			p := &t.iprm
			p.Plane = plane
			p.X, p.Y = baseX, baseY
			if plane == 0 {
				p.HaveLeft, p.HaveAbove = t.AvailL, t.AvailU
			} else {
				p.HaveLeft, p.HaveAbove = t.AvailLChroma, t.AvailUChroma
			}
			p.HaveAboveRight = bd[(subBlockMiRow>>uint(subY))-1+1][(subBlockMiCol>>uint(subX))+num4x4W+1]
			p.HaveBelowLeft = bd[(subBlockMiRow>>uint(subY))+num4x4H+1][(subBlockMiCol>>uint(subX))-1+1]
			p.Mode = mode
			p.Log2W = MI_SIZE_LOG2 + Mi_Width_Log2[planeSz]
			p.Log2H = MI_SIZE_LOG2 + Mi_Height_Log2[planeSz]
			p.MaxX = ((f.MiCols * MI_SIZE) >> uint(subX)) - 1
			p.MaxY = ((f.MiRows * MI_SIZE) >> uint(subY)) - 1
			p.BitDepth = s.BitDepth
			p.UseFilterIntra = false
			p.AngleDelta = 0
			p.EnableIntraEdgeFilter = s.enable_intra_edge_filter
			p.FilterType = 0
			if s.enable_intra_edge_filter {
				p.FilterType = d.getFilterType(plane)
			}
			pl := &fs.planes[plane]
			t.predictor.Predict(pl.pix, pl.stride, p)
		}
		predW := Block_Width[t.MiSize] >> uint(subX)
		predH := Block_Height[t.MiSize] >> uint(subY)
		someUseIntra := false
		for r := 0; r < num4x4H<<uint(subY); r++ {
			for c := 0; c < num4x4W<<uint(subX); c++ {
				row, col := candRow+r, candCol+c
				if row >= t.MiRow && col >= t.MiCol {
					continue // the current block
				}
				if fs.RefFrames[d.miIndex(row, col)][0] == INTRA_FRAME {
					someUseIntra = true
				}
			}
		}
		if someUseIntra {
			predW, predH = num4x4W*4, num4x4H*4
			candRow, candCol = t.MiRow, t.MiCol
		}
		r := 0
		for y := 0; y < num4x4H*4; y += predH {
			c := 0
			for x := 0; x < num4x4W*4; x += predW {
				d.predictInter(plane, baseX+x, baseY+y, predW, predH, candRow+r, candCol+c)
				c++
			}
			r++
		}
	}
}

// miIndex returns the mode info index of (row, col), failing the decode
// when it is outside the frame (never for conformant streams).
func (d *decoder) miIndex(row, col int) int {
	f := &d.fh
	if row < 0 || col < 0 || row >= f.MiRows || col >= f.MiCols {
		d.fail(errFormat("mode info position outside the frame"))
	}
	return row*f.MiCols + col
}

// refPlane returns the reference plane of refFrame (LAST_FRAME ..
// ALTREF_FRAME) for plane, with lastX/lastY as in 7.11.3.4.
func (d *decoder) refPlane(refFrame, plane int) (*refSlot, *mc.Plane) {
	f := &d.fh
	s := d.seq
	if refFrame < LAST_FRAME || refFrame > ALTREF_FRAME {
		d.fail(errFormat("invalid reference frame"))
	}
	r := &d.vs.refs[f.ref_frame_idx[refFrame-LAST_FRAME]]
	if r.buf == nil || len(r.buf.planes[plane]) == 0 {
		d.fail(errFormat("missing reference frame"))
	}
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	ref := &d.tile.scratch.ref
	*ref = mc.Plane{
		Pix:    r.buf.planes[plane],
		Stride: r.buf.strides[plane],
		LastX:  ((r.upscaledWidth + subX) >> uint(subX)) - 1,
		LastY:  ((r.frameHeight + subY) >> uint(subY)) - 1,
		// Hint only: a stream switching bit depth mid-sequence gets wrong
		// predictions, never a panic.
		BitDepth: s.BitDepth,
	}
	return r, ref
}

// scaleMv implements the motion vector scaling process (7.11.3.3).
func (d *decoder) scaleMv(r *refSlot, plane, x, y int, mv [2]int16) (startX, startY, stepX, stepY int) {
	f := &d.fh
	s := d.seq
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	xScale := ((r.upscaledWidth << REF_SCALE_SHIFT) + f.FrameWidth/2) / f.FrameWidth
	yScale := ((r.frameHeight << REF_SCALE_SHIFT) + f.FrameHeight/2) / f.FrameHeight
	const halfSample = 1 << (SUBPEL_BITS - 1)
	origX := (x << SUBPEL_BITS) + ((2 * int(mv[1])) >> uint(subX)) + halfSample
	origY := (y << SUBPEL_BITS) + ((2 * int(mv[0])) >> uint(subY)) + halfSample
	baseX := origX*xScale - (halfSample << REF_SCALE_SHIFT)
	baseY := origY*yScale - (halfSample << REF_SCALE_SHIFT)
	const off = (1 << (SCALE_SUBPEL_BITS - SUBPEL_BITS)) / 2
	startX = round2Signed(baseX, REF_SCALE_SHIFT+SUBPEL_BITS-SCALE_SUBPEL_BITS) + off
	startY = round2Signed(baseY, REF_SCALE_SHIFT+SUBPEL_BITS-SCALE_SUBPEL_BITS) + off
	stepX = round2Signed(xScale, REF_SCALE_SHIFT-SCALE_SUBPEL_BITS)
	stepY = round2Signed(yScale, REF_SCALE_SHIFT-SCALE_SUBPEL_BITS)
	return
}

// predictInter implements predict_inter (7.11.3.1) for the w x h region
// at (x, y) of plane using the motion info at (candRow, candCol).
func (d *decoder) predictInter(plane, x, y, w, h, candRow, candCol int) {
	s := d.seq
	f := &d.fh
	t := &d.tile
	fs := d.frame
	ib := t.scratch
	o := d.miIndex(candRow, candCol)
	rf := fs.RefFrames[o]
	isCompound := rf[1] > INTRA_FRAME
	bd := s.BitDepth
	round0, round1 := 3, 11
	if isCompound {
		round1 = 7
	}
	if bd == 12 {
		round0 += 2
		if !isCompound {
			round1 -= 2
		}
	}
	postRound := 2*FILTER_BITS - (round0 + round1)
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	pl := &fs.planes[plane]
	dstOff := y*pl.stride + x
	if y < 0 || x < 0 || x+w > pl.stride || (y+h-1)*pl.stride+x+w > len(pl.pix) {
		d.fail(errFormat("prediction outside the frame buffer"))
	}
	dst := pl.pix[dstOff:]
	single := !isCompound && !t.IsInterIntra
	isGlobalMode := t.YMode == GLOBALMV || t.YMode == GLOBAL_GLOBALMV
	filt := fs.InterpFilters[o]
	for refList := 0; refList < 1+b2i(isCompound); refList++ {
		refFrame := int(rf[refList])
		r, ref := d.refPlane(refFrame, plane)
		globalValid := false
		if isGlobalMode && f.GmType[refFrame] > TRANSLATION {
			_, _, _, _, globalValid = mc.SetupShear(&f.gm_params[refFrame])
		}
		var warp *[6]int
		switch {
		case w < 8 || h < 8:
		case f.force_integer_mv:
		case t.motion_mode == LOCALWARP && t.LocalValid:
			warp = &t.LocalWarpParams
		case isGlobalMode && f.GmType[refFrame] > TRANSLATION && !d.isScaled(refFrame) && globalValid:
			warp = &f.gm_params[refFrame]
		}
		if warp != nil {
			for i8 := 0; i8 <= (h-1)>>3; i8++ {
				for j8 := 0; j8 <= (w-1)>>3; j8++ {
					if single {
						mc.BlockWarpPixels(dst[i8*8*pl.stride+j8*8:], pl.stride, ref, warp,
							x+j8*8, y+i8*8, subX, subY, round0, round1, postRound, bd)
					} else {
						mc.BlockWarp(ib.preds[refList][i8*8*w+j8*8:], w, ref, warp,
							x+j8*8, y+i8*8, subX, subY, round0, round1, bd)
					}
				}
			}
			continue
		}
		startX, startY, stepX, stepY := d.scaleMv(r, plane, x, y, fs.Mvs[o][refList])
		if single {
			mc.BlockInterPixels(dst, pl.stride, ref, startX, startY, stepX, stepY, w, h,
				int(filt[1]), int(filt[0]), round0, round1, postRound, bd)
		} else {
			mc.BlockInter(ib.preds[refList], w, ref, startX, startY, stepX, stepY, w, h,
				int(filt[1]), int(filt[0]), round0, round1)
		}
	}
	if !single {
		p0, p1 := ib.preds[0], ib.preds[1]
		switch {
		case t.compound_type == COMPOUND_WEDGE && plane == 0:
			ib.maskRef = mc.WedgeMask(t.MiSize, t.wedge_sign, t.wedge_index)
			ib.maskStride = Block_Width[t.MiSize]
			if ib.maskRef == nil {
				d.fail(errFormat("invalid wedge"))
			}
		case t.compound_type == COMPOUND_INTRA:
			mc.IntraModeVariantMask(ib.mask, w, w, h, t.interintra_mode)
			ib.maskRef, ib.maskStride = ib.mask, w
		case t.compound_type == COMPOUND_DIFFWTD && plane == 0:
			mc.DifferenceWeightMask(ib.mask, w, p0, p1, w, w, h, t.mask_type, bd, postRound)
			ib.maskRef, ib.maskStride = ib.mask, w
		}
		switch {
		case !isCompound && !t.IsInterIntra:
		case t.compound_type == COMPOUND_AVERAGE:
			mc.Average(dst, pl.stride, p0, p1, w, w, h, postRound, bd)
		case t.compound_type == COMPOUND_DISTANCE:
			fwd, bck := d.distanceWeights(rf)
			mc.DistWeighted(dst, pl.stride, p0, p1, w, w, h, fwd, bck, postRound, bd)
		case t.IsInterIntra && !t.wedge_interintra:
			mc.MaskBlendInterIntra(dst, pl.stride, p0, w, ib.maskRef, ib.maskStride, w, h, postRound, bd)
		case t.IsInterIntra:
			mc.MaskBlendInterIntraSub(dst, pl.stride, p0, w, ib.maskRef, ib.maskStride, w, h, subX, subY, postRound, bd)
		default:
			mc.MaskBlendCompound(dst, pl.stride, p0, p1, w, ib.maskRef, ib.maskStride, w, h, subX, subY, postRound, bd)
		}
	}
	if t.motion_mode == OBMC {
		d.overlappedMotionCompensation(plane, w, h, round0, round1)
	}
}

// localWarpParams computes LocalWarpParams / LocalValid of a LOCALWARP
// block (the warp estimation step of 7.11.3.1, done once per block when
// its mode info is complete; the parameters only depend on the block).
func (d *decoder) localWarpParams() {
	t := &d.tile
	mp := &d.mvp
	n := min(mp.NumSamples, LEAST_SQUARES_SAMPLES_MAX)
	t.LocalWarpParams, t.LocalValid = mc.WarpEstimation(mp.CandList[:n],
		Block_Width[t.MiSize], Block_Height[t.MiSize], t.MiRow, t.MiCol, t.Mv[0])
	if t.LocalValid {
		_, _, _, _, t.LocalValid = mc.SetupShear(&t.LocalWarpParams)
	}
}

// distanceWeights implements the distance weights process (7.11.3.15).
func (d *decoder) distanceWeights(rf [2]int8) (fwd, bck int) {
	f := &d.fh
	var dist [2]int
	for refList := 0; refList < 2; refList++ {
		h := f.OrderHints[clip3(0, TOTAL_REFS_PER_FRAME-1, int(rf[refList]))]
		dist[refList] = clip3(0, MAX_FRAME_DISTANCE, abs(d.getRelativeDist(h, f.OrderHint)))
	}
	d0, d1 := dist[1], dist[0]
	order := b2i(d0 <= d1)
	if d0 == 0 || d1 == 0 {
		return quantDistLookup[3][order], quantDistLookup[3][1-order]
	}
	i := 0
	for ; i < 3; i++ {
		c0 := quantDistWeight[i][order]
		c1 := quantDistWeight[i][1-order]
		if order != 0 {
			if d0*c0 > d1*c1 {
				break
			}
		} else if d0*c0 < d1*c1 {
			break
		}
	}
	return quantDistLookup[i][order], quantDistLookup[i][1-order]
}

// overlappedMotionCompensation implements 7.11.3.9 for plane (w x h is
// the plane size of the block).
func (d *decoder) overlappedMotionCompensation(plane, w, h, round0, round1 int) {
	s := d.seq
	f := &d.fh
	t := &d.tile
	fs := d.frame
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	if t.AvailU && d.getPlaneResidualSize(t.MiSize, plane) >= BLOCK_8X8 {
		w4 := Num_4x4_Blocks_Wide[t.MiSize]
		nCount := 0
		nLimit := min(4, Mi_Width_Log2[t.MiSize])
		for x4 := t.MiCol; nCount < nLimit && x4 < min(f.MiCols, t.MiCol+w4); {
			candRow := t.MiRow - 1
			candCol := x4 | 1
			o := d.miIndex(candRow, candCol)
			step4 := clip3(2, 16, Num_4x4_Blocks_Wide[fs.miSize(o)])
			if fs.RefFrames[o][0] > INTRA_FRAME {
				nCount++
				predW := min(w, (step4*MI_SIZE)>>uint(subX))
				predH := min(h>>1, 32>>uint(subY))
				d.predictOverlap(plane, o, x4, t.MiRow, predW, predH, true, round0, round1)
			}
			x4 += step4
		}
	}
	if t.AvailL {
		h4 := Num_4x4_Blocks_High[t.MiSize]
		nCount := 0
		nLimit := min(4, Mi_Height_Log2[t.MiSize])
		for y4 := t.MiRow; nCount < nLimit && y4 < min(f.MiRows, t.MiRow+h4); {
			candCol := t.MiCol - 1
			candRow := y4 | 1
			o := d.miIndex(candRow, candCol)
			step4 := clip3(2, 16, Num_4x4_Blocks_High[fs.miSize(o)])
			if fs.RefFrames[o][0] > INTRA_FRAME {
				nCount++
				predW := min(w>>1, 32>>uint(subX))
				predH := min(h, (step4*MI_SIZE)>>uint(subY))
				d.predictOverlap(plane, o, t.MiCol, y4, predW, predH, false, round0, round1)
			}
			y4 += step4
		}
	}
}

// predictOverlap implements predict_overlap() of 7.11.3.9 with the
// blending process of 7.11.3.10.
func (d *decoder) predictOverlap(plane, o, x4, y4, predW, predH int, above bool, round0, round1 int) {
	s := d.seq
	t := &d.tile
	fs := d.frame
	ib := t.scratch
	subX, subY := 0, 0
	if plane > 0 {
		subX, subY = s.subsampling_x, s.subsampling_y
	}
	if predW <= 0 || predH <= 0 || predW*predH > len(ib.obmc) {
		return
	}
	r, ref := d.refPlane(int(fs.RefFrames[o][0]), plane)
	predX := (x4 * 4) >> uint(subX)
	predY := (y4 * 4) >> uint(subY)
	startX, startY, stepX, stepY := d.scaleMv(r, plane, predX, predY, fs.Mvs[o][0])
	filt := fs.InterpFilters[o]
	postRound := 2*FILTER_BITS - (round0 + round1)
	mc.BlockInterPixels(ib.obmc, predW, ref, startX, startY, stepX, stepY, predW, predH,
		int(filt[1]), int(filt[0]), round0, round1, postRound, s.BitDepth)
	pl := &fs.planes[plane]
	if (predY+predH-1)*pl.stride+predX+predW > len(pl.pix) || predX+predW > pl.stride {
		d.fail(errFormat("prediction outside the frame buffer"))
	}
	mc.OverlapBlend(pl.pix[predY*pl.stride+predX:], pl.stride, ib.obmc, predW, predW, predH, above)
}
