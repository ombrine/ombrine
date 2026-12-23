package av1

import (
	"sync"
	"sync/atomic"

	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Decode decodes the first shown frame of an AV1 bitstream in low-overhead
// OBU format (the payload of an AVIF image item, optionally preceded by the
// sequence header OBU from the av1C configOBUs). The first frame must be a
// key frame or intra-only frame (inter frames are not supported); it is
// returned when it is shown, directly or by show_existing_frame. Later
// frames are ignored. A frame whose data is incomplete is not returned:
// the error wraps ErrTruncated.
//
// The returned frame's planes may come from an internal buffer pool: a
// caller that calls Frame.Release when it no longer reads them lets the
// next Decode reuse the memory.
func Decode(data []byte, o Options) (fr *Frame, err error) {
	sb := getStillBufs()
	d := &decoder{opt: o, still: sb}
	defer func() {
		if r := recover(); r != nil {
			de, ok := r.(decodeError)
			if !ok {
				panic(r)
			}
			fr, err = nil, de.err
		}
		d.frame = nil
		if fr == nil {
			putStillBufs(sb)
			return
		}
		fr.release = func() { putStillBufs(sb) }
	}()
	return d.decode(data)
}

// ParseSequenceHeader finds the first sequence header OBU in data
// (low-overhead OBU format) and returns its essentials.
func ParseSequenceHeader(data []byte) (*SequenceInfo, error) {
	var seq *sequenceHeader
	err := walkOBUs(data, func(obuType int, payload []byte, truncated bool) (bool, error) {
		if obuType != OBU_SEQUENCE_HEADER {
			return true, nil
		}
		s, err := parseSequenceHeader(&bitReader{data: payload})
		if err != nil {
			return false, err
		}
		seq = s
		return false, nil
	}, nil)
	if err != nil {
		return nil, err
	}
	if seq == nil {
		return nil, errFormat("no sequence header")
	}
	return seq.info(), nil
}

func (s *sequenceHeader) info() *SequenceInfo {
	return &SequenceInfo{
		Profile:                 s.seq_profile,
		StillPicture:            s.still_picture,
		ReducedStillPicture:     s.reduced_still_picture_header,
		MaxFrameWidth:           s.max_frame_width_minus_1 + 1,
		MaxFrameHeight:          s.max_frame_height_minus_1 + 1,
		BitDepth:                s.BitDepth,
		Mono:                    s.mono_chrome,
		SubX:                    s.subsampling_x,
		SubY:                    s.subsampling_y,
		ColorPrimaries:          s.color_primaries,
		TransferCharacteristics: s.transfer_characteristics,
		MatrixCoefficients:      s.matrix_coefficients,
		FullRange:               s.color_range,
	}
}

// walkOBUs splits data into OBUs (5.3) and calls fn with each OBU's type and
// payload. ext, if non-nil, receives temporal_id/spatial_id. fn returns
// false to stop. A payload that extends past the end of data is passed
// truncated (with truncated set) and ends the walk.
func walkOBUs(data []byte, fn func(obuType int, payload []byte, truncated bool) (bool, error),
	ext func(temporalID, spatialID int, hasExt bool)) error {
	pos := 0
	for pos < len(data) {
		b := bitReader{data: data[pos:]}
		if b.f(1) != 0 {
			return errFormat("obu_forbidden_bit set")
		}
		obuType := b.f(4)
		hasExt := b.flag()
		hasSize := b.flag()
		b.f(1)
		tid, sid := 0, 0
		if hasExt {
			tid = b.f(3)
			sid = b.f(2)
			b.f(3)
		}
		var obuSize int
		if hasSize {
			v, ok := b.leb128()
			if !ok {
				return errFormat("invalid obu_size")
			}
			if v > uint64(len(data)) {
				v = uint64(len(data)) + 1 // truncated below
			}
			obuSize = int(v)
		} else {
			obuSize = len(data) - pos - 1 - b2i(hasExt)
		}
		if b.overrun {
			return common.Errorf(common.ErrTruncated, "av1: truncated OBU header")
		}
		start := pos + b.bytePos()
		end := start + obuSize
		truncated := false
		if obuSize < 0 || end > len(data) {
			end = len(data)
			truncated = true
		}
		if ext != nil {
			ext(tid, sid, hasExt)
		}
		cont, err := fn(obuType, data[start:end], truncated)
		if err != nil || !cont {
			return err
		}
		if truncated {
			return common.Errorf(common.ErrTruncated, "av1: truncated OBU")
		}
		pos = end
	}
	return nil
}

func (d *decoder) decode(data []byte) (*Frame, error) {
	seenFrameHeader := false
	frameDone := false
	var out *Frame
	outRefresh := 0 // refresh_frame_flags of the frame in out
	nextTile := 0
	hasExt := false
	// framesStarted counts startFrame calls. Only the first frame is ever
	// decoded, so a second frame-sized allocation means a hostile stream
	// (e.g. temporal delimiter + frame header pairs repeated without tile
	// data): the work of one Decode call stays one frame, not one frame
	// per few input bytes.
	framesStarted := 0
	var seqPayload []byte // the active sequence header OBU's payload
	err := walkOBUs(data, func(obuType int, payload []byte, truncated bool) (bool, error) {
		if truncated {
			// A partial frame is never shown.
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
				// Between a frame header and its last tile group the
				// frame state was sized from the active sequence header;
				// a repeat must be identical (7.5), a change is invalid.
				if string(payload) == string(seqPayload) {
					return true, nil
				}
				return false, errFormat("sequence header changes inside a frame")
			}
			s, err := parseSequenceHeader(&bitReader{data: payload})
			if err != nil {
				return false, err
			}
			d.seq, seqPayload = s, payload
		case OBU_TEMPORAL_DELIMITER:
			if seenFrameHeader {
				// A temporal unit cannot end while a frame still waits
				// for tile groups (7.5).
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
			b := &bitReader{data: payload}
			if err := d.parseFrameHeader(b); err != nil {
				return false, err
			}
			if d.fh.show_existing_frame {
				if out != nil && (outRefresh>>uint(d.fh.frame_to_show_map_idx))&1 != 0 {
					frameDone = true
					return false, nil
				}
				return false, errUnsupported("show_existing_frame of a frame that was not decoded")
			}
			if out != nil {
				// Only the first frame is decoded; a hidden first frame
				// must be shown by show_existing_frame.
				return false, errUnsupported("more than one frame before the first shown frame")
			}
			if framesStarted > 0 {
				return false, errUnsupported("more than one frame")
			}
			framesStarted++
			seenFrameHeader = true
			if err := d.startFrame(); err != nil {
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
					fr, err := d.finishFrame()
					if err != nil {
						return false, err
					}
					out, outRefresh = fr, d.fh.refresh_frame_flags
					if d.fh.show_frame {
						frameDone = true
						return false, nil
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
				fr, err := d.finishFrame()
				if err != nil {
					return false, err
				}
				out, outRefresh = fr, d.fh.refresh_frame_flags
				if d.fh.show_frame {
					frameDone = true
					return false, nil
				}
			}
		}
		return true, nil
	}, func(tid, sid int, ext bool) {
		d.temporal_id, d.spatial_id, hasExt = tid, sid, ext
	})
	if err != nil {
		return nil, err
	}
	if frameDone && out != nil {
		return out, nil
	}
	if seenFrameHeader {
		return nil, common.Errorf(common.ErrTruncated, "av1: missing tiles")
	}
	if out != nil {
		return nil, errFormat("first frame is never shown")
	}
	return nil, common.Errorf(common.ErrTruncated, "av1: no frame")
}

// startFrame allocates the frame state after a frame header.
func (d *decoder) startFrame() error {
	fs, err := d.newFrameState()
	if err != nil {
		return err
	}
	d.frame = fs
	d.allocTileContexts()
	return nil
}

// tileGroup implements tile_group_obu() (5.11.1). It returns true when the
// last tile of the frame has been decoded.
func (d *decoder) tileGroup(data []byte, nextTile *int) (bool, error) {
	f := &d.fh
	numTiles := f.TileCols * f.TileRows
	b := &bitReader{data: data}
	startEnd := false
	if numTiles > 1 {
		startEnd = b.flag()
	}
	tgStart, tgEnd := 0, numTiles-1
	if numTiles > 1 && startEnd {
		tileBits := f.TileColsLog2 + f.TileRowsLog2
		tgStart = b.f(tileBits)
		tgEnd = b.f(tileBits)
	}
	b.byteAlign()
	if b.overrun {
		return false, common.Errorf(common.ErrTruncated, "av1: truncated tile group")
	}
	if tgStart != *nextTile || tgEnd < tgStart || tgEnd >= numTiles {
		return false, errFormat("invalid tile group %d..%d", tgStart, tgEnd)
	}
	pos := b.bytePos()
	jobs := d.tileJobs[:0]
	for tileNum := tgStart; tileNum <= tgEnd; tileNum++ {
		var tileData []byte
		if tileNum == tgEnd {
			tileData = data[pos:]
		} else {
			if pos+f.TileSizeBytes > len(data) {
				return false, common.Errorf(common.ErrTruncated, "av1: truncated tile size")
			}
			// le(TileSizeBytes) + 1 in 64 bits: with 4 size bytes the value
			// does not fit a 32-bit int.
			var size64 uint64
			for i := 0; i < f.TileSizeBytes; i++ {
				size64 |= uint64(data[pos+i]) << uint(8*i)
			}
			size64++
			pos += f.TileSizeBytes
			if size64 > uint64(len(data)-pos) {
				return false, common.Errorf(common.ErrTruncated, "av1: truncated tile")
			}
			tileSize := int(size64)
			tileData = data[pos : pos+tileSize]
			pos += tileSize
		}
		jobs = append(jobs, tileJob{num: tileNum, data: tileData})
	}
	d.tileJobs = jobs
	if d.usePipeline() {
		if err := d.decodeTilesPipelined(jobs); err != nil {
			return false, err
		}
	} else if d.threads > 1 && len(jobs) > 1 {
		if err := d.decodeTilesParallel(jobs); err != nil {
			return false, err
		}
	} else {
		for _, j := range jobs {
			d.decodeOneTile(j)
		}
	}
	*nextTile = tgEnd + 1
	return tgEnd == numTiles-1, nil
}

// tileJob is one tile of a tile group.
type tileJob struct {
	num  int
	data []byte
}

// decodeOneTile decodes tile j with d's tile state, including the CDF
// part of exit_symbol().
func (d *decoder) decodeOneTile(j tileJob) {
	f := &d.fh
	d.initTile(j.num/f.TileCols, j.num%f.TileCols, j.data)
	d.decodeTile()
	if d.vs != nil && !f.disable_frame_end_update_cdf && j.num == f.context_update_tile_id {
		// exit_symbol(): Saved*Cdf = Tile*Cdf.
		c := d.tile.cdf
		d.savedCdf = &c
	}
}

// decodeTilesParallel decodes the tiles of jobs on up to d.threads
// goroutines. Tiles are independent: each worker has its own tile state
// (contexts, CDFs, scratch) and writes a disjoint part of the frame
// arrays.
func (d *decoder) decodeTilesParallel(jobs []tileJob) error {
	n := min(d.threads, len(jobs))
	for len(d.workers) < n {
		d.workers = append(d.workers, &decoder{})
	}
	var abort atomic.Bool
	var next atomic.Int32
	var mu sync.Mutex
	var firstErr error
	var saved *cdfContext
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		w := d.workers[i]
		wt, wib := w.tile, w.interBuf
		*w = *d
		w.tile, w.interBuf = wt, wib
		w.workers = nil
		w.abort = &abort
		w.savedCdf = nil
		w.allocTileContexts()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					de, ok := r.(decodeError)
					err := de.err
					if !ok {
						err = errFormat("internal error: %v", r)
					}
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					abort.Store(true)
				}
			}()
			for !abort.Load() {
				k := int(next.Add(1)) - 1
				if k >= len(jobs) {
					return
				}
				w.decodeOneTile(jobs[k])
				if w.savedCdf != nil {
					mu.Lock()
					saved = w.savedCdf
					mu.Unlock()
					w.savedCdf = nil
				}
			}
		}()
	}
	wg.Wait()
	for _, w := range d.workers[:n] {
		// Drop references into this frame.
		w.frame, w.vs, w.seq, w.abort = nil, nil, nil, nil
	}
	if firstErr != nil {
		return firstErr
	}
	if saved != nil {
		d.savedCdf = saved
	}
	return nil
}

// finishFrame runs decode_frame_wrapup (post filters) and the output
// process (film grain) and returns the frame.
func (d *decoder) finishFrame() (*Frame, error) {
	s := d.seq
	f := &d.fh
	planes, strides, err := d.postFilter()
	if err != nil {
		return nil, err
	}
	fr := &Frame{
		Width:                   f.UpscaledWidth,
		Height:                  f.FrameHeight,
		RenderWidth:             f.RenderWidth,
		RenderHeight:            f.RenderHeight,
		BitDepth:                s.BitDepth,
		Mono:                    s.mono_chrome,
		SubX:                    s.subsampling_x,
		SubY:                    s.subsampling_y,
		Planes:                  planes,
		Stride:                  strides,
		ColorPrimaries:          s.color_primaries,
		TransferCharacteristics: s.transfer_characteristics,
		MatrixCoefficients:      s.matrix_coefficients,
		FullRange:               s.color_range,
		ChromaSamplePosition:    s.chroma_sample_position,
	}
	if d.opt.Stop != nil && d.opt.Stop() {
		return nil, common.ErrStopped
	}
	d.applyFilmGrain(fr)
	return fr, nil
}
