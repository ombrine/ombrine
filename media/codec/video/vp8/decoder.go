// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package vp8 is a pure-Go VP8 decoder (RFC 6386), bit-exact with
// libvpx. It registers itself with media/codec/video for media.CodecVP8.
//
// Structure: the frame header and the per-macroblock modes are read from
// the first partition; coefficient tokens come from 1, 2, 4 or 8 token
// partitions (macroblock row r uses partition r mod n). Reconstruction
// writes into a fresh pooled buffer (intra prediction reads the unfiltered
// picture), and the loop filter runs one macroblock row behind. With
// several threads, rows are decoded by a pipeline of row jobs (sched.go).
// Reference frames (last, golden, altref) are refcounted buffers; frames
// handed to the caller are never written again.
package vp8

import (
	"errors"
	"fmt"

	"browser/media"
	"browser/media/codec/video"
)

func init() {
	video.Register(media.CodecVP8, func() video.Decoder { return New(video.Options{}) })
	video.RegisterCaps(media.CodecVP8, video.Caps{Profiles: []int{0, 1, 2, 3}, BitDepths: []int{8}})
}

// Decoder decodes one VP8 stream. It implements video.Decoder and
// video.Tunable. Not safe for concurrent use (one driving goroutine).
type Decoder struct {
	opts                  video.Options
	maxW, maxH, maxPixels int
	threads               int

	fc, savedFC    entropyContext
	seg            segmentation
	lfDeltaEnabled bool
	refLFDeltas    [4]int8
	modeLFDeltas   [4]int8

	refs           [4]*frameBuf // [refLast], [refGolden], [refAltRef]
	w, h           int
	hscale, vscale int
	mbs            []mbInfo // (mbRows+1) x (mbCols+1) with border
	mbCols, mbRows int

	needKey bool
	pool    bufPool
	fs      *frameState
	sched   *scheduler
	closed  bool
}

// New returns a decoder with the given options.
func New(o video.Options) *Decoder {
	d := &Decoder{needKey: true}
	d.pool.max = 8
	d.fc.setDefaults()
	d.SetOptions(o)
	return d
}

// SetOptions implements video.Tunable.
func (d *Decoder) SetOptions(o video.Options) {
	d.opts = o
	d.maxW, d.maxH, d.maxPixels = o.Limits()
	d.threads = o.Threads
	if d.threads <= 0 {
		d.threads = video.DefaultThreads()
	}
	if d.threads > 64 {
		d.threads = 64
	}
}

// Configure implements video.Decoder (VP8 needs no configuration).
func (d *Decoder) Configure(cfg []byte, width, height int) error { return nil }

// Flush drops all inter-frame state; the next sample must be a key frame.
func (d *Decoder) Flush() []*video.Frame {
	for i := range d.refs {
		d.refs[i].release()
		d.refs[i] = nil
	}
	d.needKey = true
	return nil
}

// Close releases the references and scratch memory.
func (d *Decoder) Close() {
	d.Flush()
	d.fs = nil
	d.mbs = nil
	d.closed = true
}

func (d *Decoder) String() string { return fmt.Sprintf("vp8.Decoder(threads=%d)", d.threads) }

// Decode implements video.Decoder: it decodes one sample (one frame) and
// returns it when shown. A zero-length sample is a dropped frame: nothing
// is decoded or returned (the previous picture stays on screen).
func (d *Decoder) Decode(s media.Sample) (out []*video.Frame, err error) {
	defer video.Guard(&err, func() {
		for _, f := range out {
			f.Release()
		}
		out = nil
		d.fs = nil
		d.Flush()
	})
	if d.closed {
		return nil, errors.New("vp8: decoder closed")
	}
	if len(s.Data) == 0 {
		return nil, nil
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, video.ErrTooLarge
	}
	fb, err := d.decodeFrame(s.Data)
	if fb != nil {
		vf := fb.toVideoFrame()
		fb.release()
		vf.PTS = s.PTS
		vf.Duration = s.Duration
		out = append(out, vf)
	}
	return out, err
}

// frameState is the per-frame decoding state (reused between frames).
type frameState struct {
	h              frameHeader
	br             boolDecoder // first partition
	parts          [8]boolDecoder
	mbCols, mbRows int
	mbs            []mbInfo
	seg            segmentation
	fc             *entropyContext
	dq             [4]segDequant
	lfLevels       [4][4][4]uint8
	lfp            lfParams
	filter         bool
	refs           [4]*frameBuf
	dst            *frameBuf
	aboveCtx       [][9]uint8

	// single-threaded scratch
	coef    mbCoeffs
	scratch predScratch
}

// scaledSize applies the VP8 scaling hint (RFC 6386 section 9.2).
func scaledSize(v, scale int) int {
	switch scale {
	case 1:
		return v * 5 / 4
	case 2:
		return v * 5 / 3
	case 3:
		return v * 2
	}
	return v
}

// decodeFrame decodes one frame and returns the buffer to show (with one
// reference for the caller) or nil.
func (d *Decoder) decodeFrame(data []byte) (*frameBuf, error) {
	if d.fs == nil {
		d.fs = &frameState{}
	}
	fs := d.fs
	fs.h = frameHeader{}
	h := &fs.h
	off, err := parseFrameTag(data, h)
	if err != nil {
		return nil, err
	}
	if !h.keyFrame && d.needKey {
		return nil, video.ErrNeedKeyFrame
	}
	w, hh := d.w, d.h
	if h.keyFrame {
		w, hh = h.width, h.height
		if w == 0 || hh == 0 {
			return nil, video.Corruptf("vp8: invalid frame size %dx%d", w, hh)
		}
		if w > d.maxW || hh > d.maxH || w*hh > d.maxPixels {
			return nil, fmt.Errorf("%w: vp8 frame %dx%d", video.ErrTooLarge, w, hh)
		}
		if w != d.w || hh != d.h || d.mbs == nil {
			// New geometry: the old references are useless (a key frame
			// refreshes them all) and the mode info restarts from zero.
			d.Flush()
			d.w, d.h = w, hh
			d.mbCols, d.mbRows = (w+15)>>4, (hh+15)>>4
			d.mbs = make([]mbInfo, (d.mbCols+1)*(d.mbRows+1))
		}
		d.hscale, d.vscale = h.hscale, h.vscale
	} else {
		for r := refLast; r <= refAltRef; r++ {
			if d.refs[r] == nil || d.refs[r].w != w || d.refs[r].h != hh {
				return nil, video.ErrNeedKeyFrame
			}
		}
	}
	fs.mbCols, fs.mbRows = d.mbCols, d.mbRows
	fs.mbs = d.mbs
	if err := d.parseHeader(data, off, h, &fs.br); err != nil {
		if h.keyFrame {
			d.needKey = true
		}
		return nil, err
	}
	failed := true
	defer func() {
		if failed && h.keyFrame {
			d.needKey = true
		}
	}()
	fs.seg = d.seg
	fs.fc = &d.fc
	d.setupDequant(fs)
	fs.filter = h.filterLevel != 0
	if fs.filter {
		d.filterLevels(h, &fs.lfLevels)
		fs.lfp.init(h.sharpness, h.keyFrame)
	}
	for i := 0; i < h.numPartitions; i++ {
		fs.parts[i].init(h.partitionData[i])
	}
	for r := refLast; r <= refAltRef; r++ {
		fs.refs[r] = d.refs[r]
	}
	dst := d.pool.get(w, hh)
	dst.dispW, dst.dispH = 0, 0
	if d.hscale != 0 || d.vscale != 0 {
		dst.dispW, dst.dispH = scaledSize(w, d.hscale), scaledSize(hh, d.vscale)
	}
	fs.dst = dst
	if cap(fs.aboveCtx) < fs.mbCols {
		fs.aboveCtx = make([][9]uint8, fs.mbCols)
	}
	fs.aboveCtx = fs.aboveCtx[:fs.mbCols]
	clear(fs.aboveCtx)

	threads := d.threads
	if threads > 1 && fs.mbRows > 1 {
		if d.sched == nil || d.sched.workers != threads {
			d.sched = newScheduler(threads)
		}
		d.sched.run(fs)
	} else {
		fs.decodeSerial()
	}
	fs.refs = [4]*frameBuf{}
	fs.dst = nil

	corrupt := fs.br.overrun()
	for i := 0; i < h.numPartitions; i++ {
		corrupt = corrupt || fs.parts[i].overrun()
	}
	if !h.refreshEntropy {
		d.fc = d.savedFC
	}
	if corrupt && d.needKey {
		dst.release()
		return nil, video.Corruptf("vp8: a stream must start with a complete key frame")
	}
	failed = false
	d.needKey = false
	// Reference updates (libvpx swap_frame_buffers).
	if h.copyToAlt == 1 || h.copyToAlt == 2 {
		src := d.refs[refLast]
		if h.copyToAlt == 2 {
			src = d.refs[refGolden]
		}
		d.setRef(refAltRef, src)
	}
	if h.copyToGolden == 1 || h.copyToGolden == 2 {
		src := d.refs[refLast]
		if h.copyToGolden == 2 {
			src = d.refs[refAltRef]
		}
		d.setRef(refGolden, src)
	}
	if h.refreshGolden {
		d.setRef(refGolden, dst)
	}
	if h.refreshAlt {
		d.setRef(refAltRef, dst)
	}
	if h.refreshLast {
		d.setRef(refLast, dst)
	}
	if !h.showFrame {
		dst.release()
		return nil, nil
	}
	return dst, nil
}

func (d *Decoder) setRef(i int, f *frameBuf) {
	if f != nil {
		f.addRef()
	}
	d.refs[i].release()
	d.refs[i] = f
}

// setupDequant computes the per-segment dequantisation factors
// (libvpx vp8cx_init_de_quantizer + vp8_mb_init_dequantizer).
func (d *Decoder) setupDequant(fs *frameState) {
	h := &fs.h
	q := func(i int) int {
		if i < 0 {
			return 0
		}
		if i > 127 {
			return 127
		}
		return i
	}
	for s := 0; s < 4; s++ {
		qi := h.qIndex
		if fs.seg.enabled {
			if fs.seg.absDelta {
				qi = int(fs.seg.data[0][s])
			} else {
				qi += int(fs.seg.data[0][s])
			}
			qi = q(qi)
		}
		dq := &fs.dq[s]
		dq.y1[0] = dcQLookup[q(qi+h.y1dc)]
		dq.y1[1] = acQLookup[q(qi)]
		dq.y2[0] = dcQLookup[q(qi+h.y2dc)] * 2
		y2ac := acQLookup[q(qi+h.y2ac)] * 101581 >> 16
		if y2ac < 8 {
			y2ac = 8
		}
		dq.y2[1] = y2ac
		uvdc := dcQLookup[q(qi+h.uvdc)]
		if uvdc > 132 {
			uvdc = 132
		}
		dq.uv[0] = uvdc
		dq.uv[1] = acQLookup[q(qi+h.uvac)]
	}
}

// decodeSerial decodes the frame on the calling goroutine, filtering
// each row after the next one is reconstructed (libvpx decode_mb_rows).
func (fs *frameState) decodeSerial() {
	var left [9]uint8
	for r := 0; r < fs.mbRows; r++ {
		fs.parseModes(r)
		br := &fs.parts[r&(fs.h.numPartitions-1)]
		left = [9]uint8{}
		for c := 0; c < fs.mbCols; c++ {
			fs.tokensMB(br, r, c, &left, &fs.coef)
			fs.reconMB(&fs.scratch, r, c, &fs.coef)
		}
		if fs.filter && r > 0 {
			for c := 0; c < fs.mbCols; c++ {
				fs.filterMB(r-1, c)
			}
		}
	}
	if fs.filter {
		for c := 0; c < fs.mbCols; c++ {
			fs.filterMB(fs.mbRows-1, c)
		}
	}
}

func (fs *frameState) mb(r, c int) *mbInfo {
	return &fs.mbs[(r+1)*(fs.mbCols+1)+1+c]
}

// tokensMB decodes the coefficients of macroblock (r, c) into m.
func (fs *frameState) tokensMB(br *boolDecoder, r, c int, left *[9]uint8, m *mbCoeffs) {
	mi := fs.mb(r, c)
	hasY2 := mi.yMode != modeBPred && mi.yMode != modeSplit
	above := &fs.aboveCtx[c]
	if mi.skip {
		resetTokenContext(above, left, hasY2)
		return
	}
	if br.overrun() {
		// libvpx stops reading tokens once a partition is exhausted.
		return
	}
	total := decodeMBTokens(br, fs.fc, hasY2, above, left, &fs.dq[mi.segment&3], m)
	mi.skip = total == 0
}

// reconMB predicts macroblock (r, c) and adds its residual, then clears
// the coefficients in m.
func (fs *frameState) reconMB(s *predScratch, r, c int, m *mbCoeffs) {
	mi := fs.mb(r, c)
	f := fs.dst
	x0, y0 := c*16, r*16
	ys, uvs := f.yStride, f.uvStride
	yoff := y0*ys + x0
	uvoff := (y0>>1)*uvs + x0>>1
	if mi.ref == refIntra {
		var above [21]byte
		var left [16]byte
		edgePixels(f.u, uvs, x0>>1, y0>>1, 8, r, c, fs.mbCols, above[:9], left[:8], false)
		predictMB(f.u, uvoff, uvs, 8, mi.uvMode, above[:9], left[:8], r > 0, c > 0)
		edgePixels(f.v, uvs, x0>>1, y0>>1, 8, r, c, fs.mbCols, above[:9], left[:8], false)
		predictMB(f.v, uvoff, uvs, 8, mi.uvMode, above[:9], left[:8], r > 0, c > 0)
		if mi.yMode != modeBPred {
			edgePixels(f.y, ys, x0, y0, 16, r, c, fs.mbCols, above[:17], left[:16], false)
			predictMB(f.y, yoff, ys, 16, mi.yMode, above[:17], left[:16], r > 0, c > 0)
		} else {
			edgePixels(f.y, ys, x0, y0, 16, r, c, fs.mbCols, above[:21], left[:16], true)
			fs.reconBPred(mi, m, above[:], left[:], yoff, ys)
		}
	} else {
		fs.predictInterMB(s, mi, r, c)
	}
	if !mi.skip {
		if mi.yMode != modeBPred {
			if mi.yMode != modeSplit {
				invWHT(m)
			}
			for i := 0; i < 16; i++ {
				blockAdd(m, i, f.y, yoff+(i>>2)*4*ys+(i&3)*4, ys)
			}
		}
		for i := 16; i < 24; i++ {
			b := i & 3
			p := f.u
			if i >= 20 {
				p = f.v
			}
			blockAdd(m, i, p, uvoff+(b>>1)*4*uvs+(b&1)*4, uvs)
		}
	}
	m.clear()
}

// reconBPred predicts and reconstructs the 16 subblocks of a B_PRED
// macroblock in a workspace: row 0 holds the above-left pixel, 16 above
// and 4 above-right pixels (copied down to rows 4, 8 and 12 for the
// right column, libvpx intra_prediction_down_copy), column 0 the left
// pixels.
func (fs *frameState) reconBPred(mi *mbInfo, m *mbCoeffs, above, left []byte, yoff, ys int) {
	const ws = 32
	var w [17 * ws]byte
	copy(w[:21], above[:21])
	for i := 0; i < 16; i++ {
		w[(i+1)*ws] = left[i]
	}
	for _, rr := range [3]int{4, 8, 12} {
		copy(w[rr*ws+17:rr*ws+21], above[17:21])
	}
	for b := 0; b < 16; b++ {
		br, bc := b>>2, b&3
		var a [9]byte
		copy(a[:], w[br*4*ws+bc*4:br*4*ws+bc*4+9])
		var l [4]byte
		for i := 0; i < 4; i++ {
			l[i] = w[(br*4+1+i)*ws+bc*4]
		}
		off := (br*4+1)*ws + bc*4 + 1
		predict4x4(w[:], off, ws, mi.bmodes[b], &a, &l)
		if !mi.skip && m.eob[b] != 0 {
			blockAdd(m, b, w[:], off, ws)
		}
	}
	f := fs.dst
	for y := 0; y < 16; y++ {
		copy(f.y[yoff+y*ys:yoff+y*ys+16], w[(y+1)*ws+1:(y+1)*ws+17])
	}
}
