package av1

import (
	"math/bits"
	"sync"
	"sync/atomic"

	"browser/imagecodec/internal/avif/av1/grain"
	"browser/imagecodec/internal/avif/av1/post"
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Video decoding: VideoDecoder keeps the state the specification carries
// from frame to frame (reference frame slots with their saved CDFs, loop
// filter deltas, segmentation data, global motion parameters, motion
// field, film grain parameters) and decodes temporal units of any number
// of frames. Decode (the AVIF still-image entry point) never uses it.

// frameBuf is a reference-counted set of planes: the reconstructed frame
// of a decoded picture (LrFrame), shared by the reference slots that hold
// it and by the output frames handed to the caller. Planes are never
// written once the frame is finished; the buffer goes back to its pool
// when the last holder releases it.
type frameBuf struct {
	planes  [3][]uint16
	strides [3]int
	// w, h: allocated luma size (pool key), padded; subX, subY, numPlanes
	// complete the pool key (a buffer released after a sequence header
	// changed the chroma format must not be reused).
	w, h                  int
	subX, subY, numPlanes int
	refs                  atomic.Int32
	pool                  *bufPool // nil: not pooled
}

func (b *frameBuf) retain() { b.refs.Add(1) }

func (b *frameBuf) release() {
	if b == nil {
		return
	}
	if n := b.refs.Add(-1); n == 0 && b.pool != nil {
		b.pool.put(b)
	}
}

// bufPool recycles frame buffers of one geometry.
type bufPool struct {
	mu         sync.Mutex
	w, h       int
	subX, subY int
	numPlanes  int
	free       []*frameBuf
}

const maxPooledBufs = 4

func (p *bufPool) get(w, h, subX, subY, numPlanes int) (*frameBuf, error) {
	p.mu.Lock()
	if p.w != w || p.h != h || p.subX != subX || p.subY != subY || p.numPlanes != numPlanes {
		p.w, p.h, p.subX, p.subY, p.numPlanes = w, h, subX, subY, numPlanes
		p.free = nil
	}
	if n := len(p.free); n > 0 {
		b := p.free[n-1]
		p.free = p.free[:n-1]
		p.mu.Unlock()
		b.refs.Store(1)
		return b, nil
	}
	p.mu.Unlock()
	b := &frameBuf{w: w, h: h, subX: subX, subY: subY, numPlanes: numPlanes, pool: p}
	for pl := 0; pl < numPlanes; pl++ {
		pw, ph := w, h
		if pl > 0 {
			pw >>= uint(subX)
			ph >>= uint(subY)
		}
		n, ok := common.MulSize(pw, ph)
		if !ok {
			return nil, common.Errorf(common.ErrLimit, "av1: frame too large")
		}
		b.planes[pl] = make([]uint16, n)
		b.strides[pl] = pw
	}
	b.refs.Store(1)
	return b, nil
}

func (p *bufPool) put(b *frameBuf) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b.w != p.w || b.h != p.h || b.subX != p.subX || b.subY != p.subY || b.numPlanes != p.numPlanes ||
		len(p.free) >= maxPooledBufs {
		return
	}
	p.free = append(p.free, b)
}

// savedMotion holds SavedRefFrames / SavedMvs of a reference slot (7.20) at
// 8x8 resolution: entry [y8*w8+x8] is MfRefFrames / MfMvs at mode info
// position (2*y8+1, 2*x8+1), the only positions the decoding process reads.
type savedMotion struct {
	w8, h8    int
	refFrames []int8
	mvs       [][2]int16
}

// refSlot is one of the NUM_REF_FRAMES reference frame slots: the Ref*
// arrays and the saved state of 7.20.
type refSlot struct {
	valid                                  bool
	frameID                                int
	upscaledWidth, frameWidth, frameHeight int
	renderWidth, renderHeight              int
	miCols, miRows                         int
	frameType                              int
	showableFrame                          bool
	bitDepth, subX, subY, numPlanes        int
	orderHint                              int
	savedOrderHints                        [TOTAL_REFS_PER_FRAME]int
	buf                                    *frameBuf
	motion                                 *savedMotion
	gmParams                               [TOTAL_REFS_PER_FRAME][6]int
	segmentIds                             []uint8 // nil: all zero
	cdf                                    *cdfContext
	grain                                  grain.Params
	lfRefDeltas                            [TOTAL_REFS_PER_FRAME]int
	lfModeDeltas                           [2]int
	featureEnabled                         [MAX_SEGMENTS][SEG_LVL_MAX]bool
	featureData                            [MAX_SEGMENTS][SEG_LVL_MAX]int
	colorPrimaries, transfer, matrix, csp  int
	fullRange                              bool
}

// videoState is the inter-frame state of a VideoDecoder.
type videoState struct {
	refs [NUM_REF_FRAMES]refSlot
	pool bufPool
	// fsCache is the mode info state of the previous frame, whose arrays
	// the next frame reuses.
	fsCache *frameState
	// post keeps the post filters' buffers between frames.
	post post.Cache
}

// VideoOptions configures a VideoDecoder.
type VideoOptions struct {
	Options
	// Threads bounds the goroutines one frame decode uses (tiles and post
	// filter rows). 0 or 1 = decode on the calling goroutine only.
	Threads int
}

// VideoDecoder decodes an AV1 video bitstream (low-overhead OBU format),
// one temporal unit at a time. It is not safe for concurrent use.
type VideoDecoder struct {
	opt VideoOptions
	d   decoder
	vs  videoState
	// seqPayload is the active sequence header OBU's payload.
	seqPayload []byte
	// keySeen: a key frame has been decoded since creation / Reset
	// (inter frames before it are dropped).
	keySeen bool
}

// NewVideoDecoder returns a decoder with empty reference state.
func NewVideoDecoder(o VideoOptions) *VideoDecoder {
	v := &VideoDecoder{opt: o}
	v.d.opt = o.Options
	v.d.vs = &v.vs
	v.d.threads = o.Threads
	return v
}

// ErrNeedKeyFrame is returned (it wraps common.ErrFormat) when an inter
// or intra-only frame arrives before the first key frame (after creation,
// Reset or a seek): the caller should skip to the next key frame.
var ErrNeedKeyFrame = common.Errorf(common.ErrFormat, "av1: inter frame before the first key frame")

// Reset drops all reference state (before a seek); the sequence header
// is kept.
func (v *VideoDecoder) Reset() {
	for i := range v.vs.refs {
		v.vs.refs[i].buf.release()
		v.vs.refs[i] = refSlot{}
	}
	v.vs.fsCache = nil
	v.d.pipe = nil
	v.d.workers = nil
	v.keySeen = false
}

// SetSequenceHeader parses the OBUs in data (for example the av1C
// configOBUs) and makes the first sequence header found active.
func (v *VideoDecoder) SetSequenceHeader(data []byte) error {
	found := false
	err := walkOBUs(data, func(obuType int, payload []byte, truncated bool) (bool, error) {
		if obuType != OBU_SEQUENCE_HEADER || truncated {
			return true, nil
		}
		s, err := parseSequenceHeader(&bitReader{data: payload})
		if err != nil {
			return false, err
		}
		v.setSeq(s, payload)
		found = true
		return false, nil
	}, nil)
	if err != nil {
		return err
	}
	if !found {
		return errFormat("no sequence header")
	}
	return nil
}

func (v *VideoDecoder) setSeq(s *sequenceHeader, payload []byte) {
	if v.d.seq != nil && string(payload) == string(v.seqPayload) {
		return
	}
	v.d.seq = s
	v.seqPayload = append(v.seqPayload[:0], payload...)
}

// SequenceInfo returns the active sequence header's essentials, or nil.
func (v *VideoDecoder) SequenceInfo() *SequenceInfo {
	if v.d.seq == nil {
		return nil
	}
	return v.d.seq.info()
}

// Close releases the reference frames.
func (v *VideoDecoder) Close() { v.Reset() }

// Decode decodes one temporal unit and returns the frames it shows, in
// output order (normally zero or one). Frames are immutable; call
// Frame.Release when done with one so its buffer can be recycled. On
// error the frames of the unit decoded so far are still returned and the
// decoder stays usable (references keep their previous contents).
func (v *VideoDecoder) Decode(data []byte) (out []*Frame, err error) {
	d := &v.d
	defer func() {
		if r := recover(); r != nil {
			de, ok := r.(decodeError)
			if !ok {
				panic(r)
			}
			err = de.err
		}
		d.releaseFrame()
	}()
	seenFrameHeader := false
	nextTile := 0
	hasExt := false
	// Every frame of the unit costs at least one frame header; bound the
	// number of frames one call decodes (a temporal unit holds at most
	// one shown frame plus hidden frames for the 7 other slots).
	frames := 0
	const maxFramesPerTU = 2 * NUM_REF_FRAMES
	err = walkOBUs(data, func(obuType int, payload []byte, truncated bool) (bool, error) {
		if truncated {
			return false, common.Errorf(common.ErrTruncated, "av1: data ends inside an OBU")
		}
		if obuType != OBU_SEQUENCE_HEADER && obuType != OBU_TEMPORAL_DELIMITER && d.seq != nil &&
			d.seq.OperatingPointIdc != 0 && hasExt {
			inTemporalLayer := (d.seq.OperatingPointIdc>>uint(d.temporal_id))&1 != 0
			inSpatialLayer := (d.seq.OperatingPointIdc>>uint(d.spatial_id+8))&1 != 0
			if !inTemporalLayer || !inSpatialLayer {
				return true, nil // drop_obu()
			}
		}
		switch obuType {
		case OBU_SEQUENCE_HEADER:
			if seenFrameHeader {
				if string(payload) == string(v.seqPayload) {
					return true, nil
				}
				return false, errFormat("sequence header changes inside a frame")
			}
			s, err := parseSequenceHeader(&bitReader{data: payload})
			if err != nil {
				return false, err
			}
			v.setSeq(s, payload)
		case OBU_TEMPORAL_DELIMITER:
			if seenFrameHeader {
				return false, errFormat("temporal delimiter inside a frame")
			}
		case OBU_FRAME_HEADER, OBU_REDUNDANT_FRAME_HEADER, OBU_FRAME:
			if d.seq == nil {
				return false, errFormat("frame before sequence header")
			}
			if seenFrameHeader {
				if obuType == OBU_FRAME {
					return false, errFormat("unexpected frame OBU")
				}
				return true, nil // frame_header_copy()
			}
			if obuType == OBU_REDUNDANT_FRAME_HEADER {
				// A redundant copy of a header whose frame we already
				// finished (or lost): nothing to do.
				return true, nil
			}
			if frames >= maxFramesPerTU {
				return false, errFormat("too many frames in a temporal unit")
			}
			frames++
			b := &bitReader{data: payload}
			if err := d.parseFrameHeader(b); err != nil {
				if !v.keySeen && (!d.fh.frameTypeKnown || d.fh.frame_type != KEY_FRAME) {
					// Typically an inter frame referring to slots that
					// are still empty after a seek.
					return false, ErrNeedKeyFrame
				}
				return false, err
			}
			if d.fh.show_existing_frame {
				fr, err := v.showExisting()
				if err != nil {
					return false, err
				}
				if fr != nil {
					out = append(out, fr)
				}
				return true, nil
			}
			if !d.fh.FrameIsIntra && !v.keySeen {
				return false, ErrNeedKeyFrame
			}
			if d.fh.frame_type == INTRA_ONLY_FRAME && !v.keySeen {
				return false, ErrNeedKeyFrame
			}
			seenFrameHeader = true
			if err := d.startVideoFrame(); err != nil {
				return false, err
			}
			nextTile = 0
			if obuType == OBU_FRAME {
				b.byteAlign()
				pos := b.bytePos()
				if pos > len(payload) {
					return false, common.Errorf(common.ErrTruncated, "av1: truncated frame OBU")
				}
				done, err := d.tileGroup(payload[pos:], &nextTile)
				if err != nil {
					return false, err
				}
				if done {
					seenFrameHeader = false
					fr, err := v.finishFrame()
					if err != nil {
						return false, err
					}
					if fr != nil {
						out = append(out, fr)
					}
				}
			}
		case OBU_TILE_GROUP:
			if !seenFrameHeader || d.frame == nil {
				return false, errFormat("tile group without frame header")
			}
			done, err := d.tileGroup(payload, &nextTile)
			if err != nil {
				return false, err
			}
			if done {
				seenFrameHeader = false
				fr, err := v.finishFrame()
				if err != nil {
					return false, err
				}
				if fr != nil {
					out = append(out, fr)
				}
			}
		}
		return true, nil
	}, func(tid, sid int, ext bool) {
		d.temporal_id, d.spatial_id, hasExt = tid, sid, ext
	})
	if err == nil && seenFrameHeader {
		err = common.Errorf(common.ErrTruncated, "av1: temporal unit ends inside a frame")
	}
	// With several spatial layers in the operating point, a temporal unit
	// shows one frame per layer: output only the last (highest) one, as
	// the output process (7.18.1) and libaom/dav1d do by default.
	if len(out) > 1 && d.seq != nil && bits.OnesCount(uint(d.seq.OperatingPointIdc>>8)) > 1 {
		for _, fr := range out[:len(out)-1] {
			fr.Release()
		}
		out = out[len(out)-1:]
	}
	return out, err
}

// outputFrame builds the output Frame for reference slot data r holding
// buf (the shown frame), applying film grain g to a copy when asked.
func (v *VideoDecoder) outputFrame(buf *frameBuf, w, h, renderW, renderH int, g *grain.Params) *Frame {
	s := v.d.seq
	fr := &Frame{
		Width:                   w,
		Height:                  h,
		RenderWidth:             renderW,
		RenderHeight:            renderH,
		BitDepth:                s.BitDepth,
		Mono:                    s.mono_chrome,
		SubX:                    s.subsampling_x,
		SubY:                    s.subsampling_y,
		Planes:                  buf.planes,
		Stride:                  buf.strides,
		ColorPrimaries:          s.color_primaries,
		TransferCharacteristics: s.transfer_characteristics,
		MatrixCoefficients:      s.matrix_coefficients,
		FullRange:               s.color_range,
		ChromaSamplePosition:    s.chroma_sample_position,
	}
	if g != nil && g.ApplyGrain && !v.opt.NoFilmGrain && g.Validate() == nil {
		planes, strides, err := grain.Apply(g, fr.Planes, fr.Stride, fr.Width, fr.Height, fr.SubX, fr.SubY,
			fr.BitDepth, fr.Mono, fr.MatrixCoefficients)
		if err == nil {
			fr.Planes, fr.Stride = planes, strides
			return fr
		}
	}
	buf.retain()
	fr.release = buf.release
	return fr
}

// showExisting handles a frame header with show_existing_frame = 1: the
// output process for the slot, and for a key frame the reference frame
// loading process (7.21) followed by the reference update process (7.20)
// with all slots refreshed.
func (v *VideoDecoder) showExisting() (*Frame, error) {
	d := &v.d
	f := &d.fh
	r := &v.vs.refs[f.frame_to_show_map_idx]
	if r.buf == nil {
		return nil, errFormat("show_existing_frame of an empty slot")
	}
	if r.frameType != KEY_FRAME && !v.keySeen {
		return nil, ErrNeedKeyFrame
	}
	if r.bitDepth != d.seq.BitDepth || r.subX != d.seq.subsampling_x || r.subY != d.seq.subsampling_y ||
		r.numPlanes != d.seq.NumPlanes {
		return nil, errFormat("shown frame format differs from the sequence")
	}
	var g *grain.Params
	if d.seq.film_grain_params_present {
		g = &f.grainParams
	}
	fr := v.outputFrame(r.buf, r.upscaledWidth, r.frameHeight, r.renderWidth, r.renderHeight, g)
	if r.frameType == KEY_FRAME {
		// Loading process then refresh of every slot: all slots become
		// copies of this one (refresh_frame_flags = allFrames).
		src := *r
		src.grain = f.grainParams
		for i := range v.vs.refs {
			if &v.vs.refs[i] == r {
				continue
			}
			src.buf.retain()
			v.vs.refs[i].buf.release()
			v.vs.refs[i] = src
		}
		r.grain = f.grainParams
		v.keySeen = true
	}
	return fr, nil
}
