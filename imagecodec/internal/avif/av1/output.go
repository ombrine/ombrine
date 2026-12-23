package av1

import (
	"browser/imagecodec/internal/avif/av1/grain"
	"browser/imagecodec/internal/avif/av1/post"
)

// postFilter runs decode_frame_wrapup's in-loop filters (loop filter,
// CDEF, superres upscaling, loop restoration) and returns the final planes.
func (d *decoder) postFilter() ([3][]uint16, [3]int, error) {
	if r := d.postRows; r != nil {
		d.postRows = nil
		planes, strides := r.Planes()
		return planes, strides, nil
	}
	return post.Apply(d.postFrame())
}

// postFrame returns the post filter input for the current frame.
func (d *decoder) postFrame() *post.Frame {
	s := d.seq
	f := &d.fh
	fs := d.frame
	pf := &post.Frame{
		MiRows:                 f.MiRows,
		MiCols:                 f.MiCols,
		FrameWidth:             f.FrameWidth,
		FrameHeight:            f.FrameHeight,
		UpscaledWidth:          f.UpscaledWidth,
		SubsamplingX:           s.subsampling_x,
		SubsamplingY:           s.subsampling_y,
		NumPlanes:              s.NumPlanes,
		BitDepth:               s.BitDepth,
		UseSuperres:            f.use_superres,
		SuperresDenom:          f.SuperresDenom,
		MiSizes:                fs.MiSizes,
		Skips:                  fs.Skips,
		YModes:                 fs.YModes,
		RefFrame0:              fs.RefFrame0,
		SegmentIds:             fs.SegmentIds,
		DeltaLFs:               fs.DeltaLFs,
		LoopfilterTxSizes:      fs.LoopfilterTxSizes,
		LoopFilterLevel:        f.loop_filter_level,
		LoopFilterSharpness:    f.loop_filter_sharpness,
		LoopFilterDeltaEnabled: f.loop_filter_delta_enabled,
		LoopFilterRefDeltas:    f.loop_filter_ref_deltas,
		LoopFilterModeDeltas:   f.loop_filter_mode_deltas,
		DeltaLfPresent:         f.delta_lf_present,
		DeltaLfMulti:           f.delta_lf_multi,
		SegmentationEnabled:    f.segmentation_enabled,
		FeatureEnabled:         f.FeatureEnabled,
		FeatureData:            f.FeatureData,
		CdefEnabled:            !(f.CodedLossless || f.allow_intrabc || !s.enable_cdef),
		CdefDamping:            f.CdefDamping,
		CdefBits:               f.cdef_bits,
		CdefYPriStrength:       f.cdef_y_pri_strength,
		CdefYSecStrength:       f.cdef_y_sec_strength,
		CdefUVPriStrength:      f.cdef_uv_pri_strength,
		CdefUVSecStrength:      f.cdef_uv_sec_strength,
		CdefIdx:                fs.CdefIdx,
		FrameRestorationType:   f.FrameRestorationType,
		LoopRestorationSize:    f.LoopRestorationSize,
		LrUnits:                fs.LrUnits,
	}
	for p := 0; p < s.NumPlanes; p++ {
		pf.CurrFrame[p] = fs.planes[p].pix
		pf.Stride[p] = fs.planes[p].stride
	}
	pf.Stop = d.opt.Stop
	pf.Threads = d.threads
	if d.vs != nil {
		pf.Cache = &d.vs.post
	} else if d.still != nil {
		pf.Cache = &d.still.post
	}
	return pf
}

// applyFilmGrain applies film grain synthesis (7.18.3) to fr in place when
// the frame header asks for it.
func (d *decoder) applyFilmGrain(fr *Frame) {
	g := &d.fh.grainParams
	if !g.ApplyGrain || d.opt.NoFilmGrain {
		return
	}
	if g.Validate() != nil {
		return // non-conformant parameters: show the frame without grain
	}
	planes, strides, err := grain.Apply(g, fr.Planes, fr.Stride, fr.Width, fr.Height, fr.SubX, fr.SubY,
		fr.BitDepth, fr.Mono, fr.MatrixCoefficients)
	if err != nil {
		return
	}
	fr.Planes, fr.Stride = planes, strides
}
