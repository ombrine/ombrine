// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

// Package vp9 is a pure-Go VP9 decoder (profiles 0-3, 8/10/12-bit,
// 4:2:0 / 4:2:2 / 4:4:0 / 4:4:4), bit-exact with libvpx. It registers
// itself with media/codec/video for media.CodecVP9.
//
// Structure: the uncompressed and compressed headers are parsed on the
// calling goroutine; tiles are then decoded by a small job scheduler
// (sched.go) in three stages per superblock row: entropy parsing (mode
// info + coefficients, one sequential stream per tile column), recon-
// struction (prediction + inverse transform, wavefront over superblock
// rows inside a tile column) and the loop filter (row-parallel, pipelined
// behind reconstruction). Reference frames are refcounted buffers from a
// pool; frames handed to the caller are never written again.
package vp9

import (
	"errors"
	"fmt"
	"runtime"
	"sync"

	"browser/media"
	"browser/media/codec/video"
)

type pixel interface{ uint8 | uint16 }

func init() {
	video.Register(media.CodecVP9, func() video.Decoder { return New(video.Options{}) })
	video.RegisterCaps(media.CodecVP9, video.Caps{Profiles: []int{0, 1, 2, 3}, BitDepths: []int{8, 10, 12}})
}

// Decoder decodes one VP9 stream. It implements video.Decoder and
// video.Tunable. Not safe for concurrent use (one driving goroutine).
type Decoder struct {
	opts                  video.Options
	maxW, maxH, maxPixels int
	threads               int

	refs [8]*frameBuf
	fc   [4]frameContext
	cur  frameContext

	lf  loopFilterParams
	seg segmentation

	// Colour config carried from the last intra frame (libvpx cm->...).
	bitDepth, ssx, ssy     int
	colorSpace, colorRange int
	profile                int // VP9 profile of the active sequence (from intra frames)

	// State of the previous decoded frame (libvpx last_*).
	lastFrameType int
	lastIntraOnly bool
	lastShowFrame bool
	lastW, lastH  int
	haveDecoded   bool // a frame has been decoded since the last key frame wait

	segMaps      [2][]uint8 // [cur] written by this frame, [1-cur] = last
	segCur       int
	segMI        int // mi_rows*mi_cols the maps are sized for
	clearSegMaps bool

	mvs       [2][]mvRef // [mvCur] = this frame, other = previous frame
	mvCur     int
	mvMI      int
	prevMvsOK bool // the previous frame's MVs were written

	needKey bool
	pool    bufPool
	box     *schedBox   // worker pool; stopped by Close or, if never closed, a GC cleanup
	fs      *frameState // reused per-frame storage
	closed  bool
	noLF    bool // tests: skip the loop filter

	containerColor *media.ColorInfo // from SetContainerColor; nil = none
}

// SetContainerColor implements video.ContainerColorSetter.
func (d *Decoder) SetContainerColor(c media.ColorInfo) {
	d.containerColor = &c
}

// New returns a decoder with the given options.
func New(o video.Options) *Decoder {
	d := &Decoder{needKey: true, box: &schedBox{}}
	// Workers do not reference the Decoder, so an unclosed decoder is
	// still collected; the cleanup then stops its goroutines.
	runtime.AddCleanup(d, func(b *schedBox) { b.stop() }, d.box)
	d.pool.max = 10
	d.SetOptions(o)
	d.lf.setDefaultDeltas()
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
	if d.box.s != nil && d.box.s.nworkers != d.threads {
		d.box.stop()
	}
}

// Configure implements video.Decoder (VP9 needs no configuration).
func (d *Decoder) Configure(cfg []byte, width, height int) error { return nil }

// Close stops the worker goroutines and drops all references.
func (d *Decoder) Close() {
	d.Flush()
	d.box.stop()
	d.fs = nil
	d.closed = true
}

// Flush drops all inter-frame state; the next sample must be a key frame
// (or an intra-only frame, as libvpx allows).
func (d *Decoder) Flush() []*video.Frame {
	for i := range d.refs {
		d.refs[i].release()
		d.refs[i] = nil
	}
	d.needKey = true
	d.haveDecoded = false
	d.prevMvsOK = false
	d.lastShowFrame = false
	return nil
}

// Decode implements video.Decoder: it decodes one sample (a frame or a
// superframe) and returns the frames to show.
func (d *Decoder) Decode(s media.Sample) (out []*video.Frame, err error) {
	defer video.Guard(&err, func() {
		for _, f := range out {
			f.Release()
		}
		out = nil
		if d.fs != nil {
			d.fs.fail(errAbort)
		}
		d.box.stop()
		d.fs = nil
		d.Flush()
	})
	if d.closed {
		return nil, errors.New("vp9: decoder closed")
	}
	data := s.Data
	if len(data) == 0 {
		return nil, nil
	}
	if len(data) > media.MaxSampleSize {
		return nil, video.ErrTooLarge
	}
	sizes, err := parseSuperframeIndex(data)
	if err != nil {
		return nil, err
	}
	emit := func(fb *frameBuf) {
		vf := fb.toVideoFrame(d.containerColor)
		out = append(out, vf)
	}
	var firstErr error
	if sizes != nil {
		off := 0
		for _, sz := range sizes {
			if sz > len(data)-off {
				return out, video.Corruptf("vp9: invalid frame size in superframe index")
			}
			fb, _, e := d.decodeFrame(data[off : off+sz])
			if fb != nil {
				emit(fb)
				fb.release()
			}
			if e != nil {
				firstErr = e
				break
			}
			off += sz
		}
	} else {
		// Without an index libvpx decodes frames back to back while data
		// remains; cap the count like a superframe (8) so that a small
		// sample cannot expand into thousands of frames.
		for n := 0; len(data) > 0; n++ {
			if n == maxFramesPerSample {
				firstErr = video.Corruptf("vp9: too many frames in one sample")
				break
			}
			fb, used, e := d.decodeFrame(data)
			if fb != nil {
				emit(fb)
				fb.release()
			}
			if e != nil {
				firstErr = e
				break
			}
			if used <= 0 || used > len(data) {
				break
			}
			data = data[used:]
			// Account for suboptimal termination by the encoder (libvpx).
			for len(data) > 0 && data[0] == 0 {
				data = data[1:]
			}
		}
	}
	// Only the shown frame of a sample carries its PTS (libvpx returns at
	// most one frame per sample in practice).
	for _, f := range out {
		f.PTS = s.PTS
		f.Duration = s.Duration
	}
	return out, firstErr
}

// parseSuperframeIndex is vp9_parse_superframe_index: nil sizes when the
// sample has no index.
func parseSuperframeIndex(data []byte) ([]int, error) {
	n := len(data)
	marker := data[n-1]
	if marker&0xe0 != 0xc0 {
		return nil, nil
	}
	frames := int(marker&7) + 1
	mag := int((marker>>3)&3) + 1
	idx := 2 + mag*frames
	if n < idx {
		return nil, video.Corruptf("vp9: truncated superframe index")
	}
	if data[n-idx] != marker {
		return nil, video.Corruptf("vp9: superframe index marker mismatch")
	}
	sizes := make([]int, frames)
	p := n - idx + 1
	avail := uint64(n - idx)
	var sum uint64
	for i := 0; i < frames; i++ {
		var v uint32
		for j := 0; j < mag; j++ {
			v |= uint32(data[p]) << (8 * uint(j))
			p++
		}
		if uint64(v) > avail-sum {
			return nil, video.Corruptf("vp9: invalid frame size in superframe index")
		}
		sum += uint64(v)
		sizes[i] = int(v)
	}
	return sizes, nil
}

// decodeFrame decodes one frame. It returns the buffer to show (with one
// reference for the caller, or nil) and the bytes consumed.
func (d *Decoder) decodeFrame(data []byte) (show *frameBuf, used int, err error) {
	var h frameHeader
	if err := d.parseUncompressedHeader(data, &h); err != nil {
		return nil, 0, err
	}
	if h.showExisting {
		used = 1
		if h.profile > 2 {
			used = 2
		}
		fb := d.refs[h.existingIdx]
		if fb == nil {
			return nil, used, video.Corruptf("vp9: show_existing_frame of an empty slot")
		}
		if d.needKey {
			return nil, used, video.ErrNeedKeyFrame
		}
		fb.addRef()
		// libvpx: cm->last_show_frame and prev_frame are not updated, the
		// filter level is reset (irrelevant here).
		return fb, used, nil
	}
	if d.needKey && !h.isIntra() {
		return nil, len(data), video.ErrNeedKeyFrame
	}
	if h.isIntra() && h.frameType != keyFrame && d.needKey {
		// libvpx need_resync: an intra-only frame resets the reference map.
		for i := range d.refs {
			d.refs[i].release()
			d.refs[i] = nil
		}
	}
	if h.headerSize+h.compressedSize > len(data) {
		return nil, 0, video.Corruptf("vp9: truncated packet or corrupt header length")
	}
	fb, end, err := d.decodeFrameBody(data, &h)
	if err != nil {
		if fb != nil {
			fb.release()
		}
		return nil, 0, err
	}
	used = end
	// Reference updates (swap_frame_buffers).
	for i := 0; i < 8; i++ {
		if h.refreshFlags&(1<<uint(i)) != 0 {
			fb.addRef()
			d.refs[i].release()
			d.refs[i] = fb
		}
	}
	d.needKey = false
	d.lastShowFrame = h.showFrame
	if d.seg.enabled {
		d.segCur ^= 1
	}
	d.prevMvsOK = !h.isIntra()
	d.mvCur ^= 1
	d.lastW, d.lastH = h.width, h.height
	if h.showFrame {
		return fb, used, nil
	}
	fb.release()
	return nil, used, nil
}

var errAbort = errors.New("vp9: aborted")

// maxFramesPerSample bounds the frames decoded from one sample without a
// superframe index (an index holds at most 8).
const maxFramesPerSample = 8

// decodeFrameBody decodes the compressed header and the tiles.
func (d *Decoder) decodeFrameBody(data []byte, h *frameHeader) (*frameBuf, int, error) {
	lastFrameType := d.lastFrameType
	lastIntraOnly := d.lastIntraOnly
	d.lastFrameType = h.frameType
	d.lastIntraOnly = h.intraOnly

	usePrevMvs := !h.errorRes && h.width == d.lastW && h.height == d.lastH &&
		!lastIntraOnly && d.lastShowFrame && lastFrameType != keyFrame && d.prevMvsOK && d.haveDecoded

	d.cur = d.fc[h.contextIdx]
	if !d.cur.initialized {
		return nil, 0, video.Corruptf("vp9: uninitialized entropy context")
	}
	fs := d.prepareFrame(h)
	cdata := data[h.headerSize : h.headerSize+h.compressedSize]
	if err := d.readCompressedHeader(cdata, h, fs); err != nil {
		return nil, 0, err
	}
	fs.usePrevMvs = usePrevMvs
	if err := d.setupFrame(fs, data[h.headerSize+h.compressedSize:]); err != nil {
		return nil, 0, err
	}
	fb := d.pool.get(h.width, h.height, h.ssx, h.ssy, h.bitDepth)
	fb.colorSpace, fb.colorRange = h.colorSpace, h.colorRange
	fb.renderW, fb.renderH = h.renderW, h.renderH
	fs.buf = fb
	if d.box.s == nil {
		d.box.s = newScheduler(d.threads)
	}
	end, err := d.box.s.runFrame(fs)
	d.haveDecoded = true
	if err != nil {
		return fb, 0, err
	}
	// Backward adaptation.
	if !h.errorRes && !h.parallelMode {
		var total frameCounts
		for _, t := range fs.tiles {
			addCounts(&total, &t.counts)
		}
		pre := &d.fc[h.contextIdx]
		adaptCoefProbs(&d.cur, pre, &total, h.isIntra(), lastFrameType == keyFrame)
		if !h.isIntra() {
			adaptModeProbs(&d.cur, pre, &total, h.interpFilter == filterSwitchable, fs.txMode == txModeSelect)
			adaptMVProbs(&d.cur, pre, &total, h.allowHP)
		}
	}
	if h.refreshContext {
		d.fc[h.contextIdx] = d.cur
	}
	return fb, end, nil
}

// readCompressedHeader is read_compressed_header.
func (d *Decoder) readCompressedHeader(data []byte, h *frameHeader, fs *frameState) error {
	var r boolDecoder
	if !r.init(data) {
		return video.Corruptf("vp9: compressed header marker bit set")
	}
	fc := &d.cur
	if h.lossless {
		fs.txMode = txModeOnly4x4
	} else {
		fs.txMode = r.readLiteral(2)
		if fs.txMode == txModeAllow32x32 {
			fs.txMode += r.readBit()
		}
	}
	if fs.txMode == txModeSelect {
		for i := 0; i < 2; i++ {
			diffUpdateProb(&r, &fc.tx8x8[i][0])
		}
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				diffUpdateProb(&r, &fc.tx16x16[i][j])
			}
		}
		for i := 0; i < 2; i++ {
			for j := 0; j < 3; j++ {
				diffUpdateProb(&r, &fc.tx32x32[i][j])
			}
		}
	}
	maxTx := int(txModeToBiggest[fs.txMode])
	for t := 0; t <= maxTx; t++ {
		if r.readBit() != 0 {
			cp := &fc.coef[t]
			for i := 0; i < 2; i++ {
				for j := 0; j < 2; j++ {
					for k := 0; k < 6; k++ {
						nctx := 6
						if k == 0 {
							nctx = 3
						}
						for l := 0; l < nctx; l++ {
							for m := 0; m < 3; m++ {
								diffUpdateProb(&r, &cp[i][j][k][l][m])
							}
						}
					}
				}
			}
		}
	}
	for k := 0; k < 3; k++ {
		diffUpdateProb(&r, &fc.skip[k])
	}
	if !h.isIntra() {
		for i := 0; i < 7; i++ {
			for j := 0; j < 3; j++ {
				diffUpdateProb(&r, &fc.interMode[i][j])
			}
		}
		if h.interpFilter == filterSwitchable {
			for j := 0; j < 4; j++ {
				for i := 0; i < 2; i++ {
					diffUpdateProb(&r, &fc.switchableInterp[j][i])
				}
			}
		}
		for i := 0; i < 4; i++ {
			diffUpdateProb(&r, &fc.intraInter[i])
		}
		// Reference mode.
		fs.referenceMode = singleReference
		compAllowed := h.signBias[refGolden] != h.signBias[refLast] || h.signBias[refAltref] != h.signBias[refLast]
		if compAllowed {
			if r.readBit() != 0 {
				if r.readBit() != 0 {
					fs.referenceMode = referenceModeSelect
				} else {
					fs.referenceMode = compoundReference
				}
			}
		}
		if fs.referenceMode != singleReference {
			sb := h.signBias
			if sb[refLast] == sb[refGolden] {
				fs.compFixedRef, fs.compVarRef = refAltref, [2]int{refLast, refGolden}
			} else if sb[refLast] == sb[refAltref] {
				fs.compFixedRef, fs.compVarRef = refGolden, [2]int{refLast, refAltref}
			} else {
				fs.compFixedRef, fs.compVarRef = refLast, [2]int{refGolden, refAltref}
			}
		}
		if fs.referenceMode == referenceModeSelect {
			for i := 0; i < 5; i++ {
				diffUpdateProb(&r, &fc.compInter[i])
			}
		}
		if fs.referenceMode != compoundReference {
			for i := 0; i < 5; i++ {
				diffUpdateProb(&r, &fc.singleRef[i][0])
				diffUpdateProb(&r, &fc.singleRef[i][1])
			}
		}
		if fs.referenceMode != singleReference {
			for i := 0; i < 5; i++ {
				diffUpdateProb(&r, &fc.compRef[i])
			}
		}
		for j := 0; j < 4; j++ {
			for i := 0; i < 9; i++ {
				diffUpdateProb(&r, &fc.yMode[j][i])
			}
		}
		for j := 0; j < 16; j++ {
			for i := 0; i < 3; i++ {
				diffUpdateProb(&r, &fc.partition[j][i])
			}
		}
		// MV probs.
		updateMVProbs(&r, fc.mvJoints[:])
		for i := 0; i < 2; i++ {
			c := &fc.mvComp[i]
			c.sign = updateOne(&r, c.sign)
			updateMVProbs(&r, c.classes[:])
			updateMVProbs(&r, c.class0[:])
			updateMVProbs(&r, c.bits[:])
		}
		for i := 0; i < 2; i++ {
			c := &fc.mvComp[i]
			for j := 0; j < 2; j++ {
				updateMVProbs(&r, c.class0FP[j][:])
			}
			updateMVProbs(&r, c.fp[:])
		}
		if h.allowHP {
			for i := 0; i < 2; i++ {
				c := &fc.mvComp[i]
				c.class0HP = updateOne(&r, c.class0HP)
				c.hp = updateOne(&r, c.hp)
			}
		}
	}
	if r.hasError() {
		return video.Corruptf("vp9: compressed header is corrupted")
	}
	return nil
}

func updateOne(r *boolDecoder, p uint8) uint8 {
	if r.read(252) != 0 {
		return uint8(r.readLiteral(7)<<1 | 1)
	}
	return p
}

func (d *Decoder) String() string { return fmt.Sprintf("vp9.Decoder(threads=%d)", d.threads) }

// schedBox owns the decoder's scheduler.
type schedBox struct {
	mu sync.Mutex
	s  *scheduler
}

func (b *schedBox) stop() {
	b.mu.Lock()
	if b.s != nil {
		b.s.stop()
		b.s = nil
	}
	b.mu.Unlock()
}
