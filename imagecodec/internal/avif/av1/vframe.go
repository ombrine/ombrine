package av1

import (
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// startVideoFrame allocates the frame state after a frame header of a
// VideoDecoder frame and runs the header's deferred load processes:
// init_non_coeff_cdfs / init_coeff_cdfs or load_cdfs,
// load_previous_segment_ids and motion_field_estimation.
func (d *decoder) startVideoFrame() error {
	f := &d.fh
	vs := d.vs
	fs, err := d.newFrameState()
	if err != nil {
		return err
	}
	d.frame = fs
	d.allocTileContexts()
	d.savedCdf = nil
	d.postRows = nil
	if f.primary_ref_frame == PRIMARY_REF_NONE {
		d.frameCdf = defaultCDFs[coeffCdfIdx(f.base_q_idx)]
	} else {
		r := &vs.refs[f.ref_frame_idx[f.primary_ref_frame]]
		if r.cdf == nil {
			d.frameCdf = defaultCDFs[coeffCdfIdx(f.base_q_idx)]
		} else {
			c := *r.cdf
			c.clearCounts()
			d.frameCdf = &c
		}
	}
	fs.PrevSegmentIds = nil
	if f.primary_ref_frame != PRIMARY_REF_NONE {
		r := &vs.refs[f.ref_frame_idx[f.primary_ref_frame]]
		if f.segmentation_enabled && r.miCols == f.MiCols && r.miRows == f.MiRows {
			fs.PrevSegmentIds = r.segmentIds
		}
	}
	if f.use_ref_frame_mvs {
		d.motionFieldEstimation()
	}
	return nil
}

// releaseFrame drops the buffer of an unfinished frame.
func (d *decoder) releaseFrame() {
	if d.frame != nil && d.frame.buf != nil {
		d.frame.buf.release()
		d.frame.buf = nil
	}
	d.frame = nil
	d.postRows = nil
}

// finishFrame runs decode_frame_wrapup for a decoded frame (post filters,
// motion field storage, segmentation map carry-over), the reference frame
// update process (7.20) and, when the frame is shown, the output process.
func (v *VideoDecoder) finishFrame() (*Frame, error) {
	d := &v.d
	f := &d.fh
	s := d.seq
	fs := d.frame
	planes, strides, err := d.postFilter()
	if err != nil {
		d.releaseFrame()
		return nil, err
	}
	// LrFrame: in place in the decode buffer, or new planes (superres).
	buf := fs.buf
	if len(planes[0]) == 0 || len(buf.planes[0]) == 0 || &planes[0][0] != &buf.planes[0][0] {
		nb := &frameBuf{planes: planes, strides: strides}
		nb.refs.Store(1)
		buf.release()
		buf = nb
	} else {
		buf.strides = strides
	}
	fs.buf = nil
	d.frame = nil

	if f.refresh_frame_flags != 0 {
		var motion *savedMotion
		if !f.FrameIsIntra {
			d.frame = fs
			motion = d.motionFieldStorage()
			d.frame = nil
		} else {
			motion = &savedMotion{w8: f.MiCols >> 1, h8: f.MiRows >> 1}
		}
		// SegmentIds after step 7 of decode_frame_wrapup.
		var segIds []uint8
		if f.segmentation_enabled {
			if !f.segmentation_update_map {
				segIds = fs.PrevSegmentIds
			} else {
				segIds = append([]uint8(nil), fs.SegmentIds...)
			}
		}
		cdf := d.frameCdf
		if !f.disable_frame_end_update_cdf && d.savedCdf != nil {
			cdf = d.savedCdf
		}
		slot := refSlot{
			valid:           true,
			frameID:         f.current_frame_id,
			upscaledWidth:   f.UpscaledWidth,
			frameWidth:      f.FrameWidth,
			frameHeight:     f.FrameHeight,
			renderWidth:     f.RenderWidth,
			renderHeight:    f.RenderHeight,
			miCols:          f.MiCols,
			miRows:          f.MiRows,
			frameType:       f.frame_type,
			showableFrame:   f.showable_frame,
			bitDepth:        s.BitDepth,
			subX:            s.subsampling_x,
			subY:            s.subsampling_y,
			numPlanes:       s.NumPlanes,
			orderHint:       f.OrderHint,
			savedOrderHints: f.OrderHints,
			buf:             buf,
			motion:          motion,
			gmParams:        f.gm_params,
			segmentIds:      segIds,
			cdf:             cdf,
			grain:           f.grainParams,
			lfRefDeltas:     f.loop_filter_ref_deltas,
			lfModeDeltas:    f.loop_filter_mode_deltas,
			featureEnabled:  f.FeatureEnabled,
			featureData:     f.FeatureData,
		}
		for i := 0; i < NUM_REF_FRAMES; i++ {
			if (f.refresh_frame_flags>>uint(i))&1 != 0 {
				buf.retain()
				v.vs.refs[i].buf.release()
				v.vs.refs[i] = slot
			}
		}
	}
	v.vs.fsCache = fs
	if f.frame_type == KEY_FRAME {
		v.keySeen = true
	}
	var out *Frame
	if f.show_frame {
		if d.opt.Stop != nil && d.opt.Stop() {
			buf.release()
			return nil, common.ErrStopped
		}
		out = v.outputFrame(buf, f.UpscaledWidth, f.FrameHeight, f.RenderWidth, f.RenderHeight, &f.grainParams)
	}
	buf.release()
	return out, nil
}
