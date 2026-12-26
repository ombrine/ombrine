//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"time"
	"unsafe"

	"browser/media/codec/video"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
)

// H264Decoder decodes H.264 on a VA-API device. The bitstream is parsed
// in Go (h264syntax: parameter sets, slice headers, POC, DPB and
// reference lists); the driver gets VA picture, IQ-matrix, slice
// parameter and slice data buffers. Surfaces are identified by their VA
// surface ID, which is also the h264syntax picture ID. Output is read
// back to I420 frames (hw.FrameFromNV12) in display order as the DPB
// bumps pictures.
//
// It implements hw.Decoder. One goroutine drives it; driver calls run
// on the session executor with timeouts.
type H264Decoder struct {
	s    *session
	cap  Capability
	sess *h264syntax.Session

	// lowLatency: real-time stream (hw.DecoderConfig.LowLatency): pictures
	// of streams that cannot reorder are output as soon as they are
	// decoded (h264syntax.Session.LowLatency).
	lowLatency bool

	profile    int32
	codedW     int // MB-aligned frame size of the current surfaces
	codedH     int
	visW, visH int
	cropX      int
	cropY      int

	free []uint32
	pts  map[uint32]time.Duration

	// current picture
	inPic   bool
	picSurf uint32
	picBad  bool
	pp      vaPictureParameterBufferH264
	iq      vaIQMatrixBufferH264
	slices  []vaSliceParameterBufferH264
	data    [][]byte
	arena   []byte

	out    []*video.Frame
	nals   [][]byte
	curPTS time.Duration
	err    error
}

// Limits on per-picture work (hostile streams): slices and slice bytes.
const (
	maxSlicesPerPicture = 1024
	maxPictureBytes     = 32 << 20
)

// SetLowLatency switches real-time output on or off (before the first
// Decode).
func (d *H264Decoder) SetLowLatency(on bool) {
	d.lowLatency = on
	d.sess.LowLatency = on
}

// NewH264Decoder opens a decoder on the first device that decodes H.264.
func NewH264Decoder() (*H264Decoder, error) {
	d, c, err := FindDevice("h264", false)
	if err != nil {
		return nil, err
	}
	return &H264Decoder{s: newSession(d), cap: c, sess: h264syntax.NewSession(h264syntax.Limits{}),
		pts: map[uint32]time.Duration{}}, nil
}

// Decode implements hw.Decoder: au.Data is one Annex B access unit.
func (d *H264Decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if d.s == nil {
		return nil, ErrDeviceLost
	}
	d.out = d.out[:0]
	d.err = nil
	d.curPTS = au.PTS
	// NAL by NAL: picture IDs assigned at PictureStart must be set
	// before the session sees the next NAL.
	var perr error
	var err error
	d.nals, err = h264syntax.SplitAnnexB(d.nals[:0], au.Data, h264syntax.Limits{})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrCorrupt, err)
	}
	for _, nal := range d.nals {
		evs, e := d.sess.Push(nal)
		d.handle(evs)
		if e != nil && perr == nil {
			perr = e
		}
	}
	evs, e := d.sess.EndAccessUnit()
	d.handle(evs)
	if e != nil && perr == nil {
		perr = e
	}
	out := append([]*video.Frame(nil), d.out...)
	if d.err != nil {
		return out, d.err
	}
	if perr != nil && len(out) == 0 {
		return out, fmt.Errorf("%w: %v", video.ErrCorrupt, perr)
	}
	return out, nil
}

// Drain implements hw.Decoder.
func (d *H264Decoder) Drain() []*video.Frame {
	if d.s == nil {
		return nil
	}
	d.out = d.out[:0]
	evs, _ := d.sess.Flush()
	d.handle(evs)
	return append([]*video.Frame(nil), d.out...)
}

// Reset implements hw.Decoder: drop all pictures (no output).
func (d *H264Decoder) Reset() {
	if d.s == nil {
		return
	}
	d.sess = h264syntax.NewSession(h264syntax.Limits{})
	d.sess.LowLatency = d.lowLatency
	d.inPic = false
	d.free = append(d.free[:0], d.s.surfaces...)
	clear(d.pts)
}

// Close implements hw.Decoder.
func (d *H264Decoder) Close() {
	if d.s != nil {
		d.s.close()
		d.s = nil
	}
}

func (d *H264Decoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

func (d *H264Decoder) handle(evs []h264syntax.Event) {
	for i := range evs {
		ev := &evs[i]
		switch ev.Kind {
		case h264syntax.EventNewSequence:
			d.newSequence(ev)
		case h264syntax.EventPictureStart:
			d.pictureStart(ev)
		case h264syntax.EventSlice:
			d.slice(ev)
		case h264syntax.EventPictureEnd:
			d.pictureEnd()
		case h264syntax.EventOutput:
			d.output(uint32(ev.ID))
		case h264syntax.EventRelease:
			d.release(uint32(ev.ID))
		}
	}
}

// newSequence (re)creates the config, surfaces and context.
func (d *H264Decoder) newSequence(ev *h264syntax.Event) {
	sps := ev.SPS
	w, h := sps.PicWidthInMbs*16, h264FrameHeightMbs(sps)*16
	if w > d.cap.MaxWidth || h > d.cap.MaxHeight {
		d.fail(fmt.Errorf("%w: H.264 %dx%d exceeds the device limit %dx%d", video.ErrUnsupported, w, h, d.cap.MaxWidth, d.cap.MaxHeight))
		return
	}
	cropUnitY := 2
	if !sps.FrameMbsOnly {
		cropUnitY = 4
	}
	cx, cy := 2*sps.CropLeft, cropUnitY*sps.CropTop
	vw, vh := w-2*(sps.CropLeft+sps.CropRight), h-cropUnitY*(sps.CropTop+sps.CropBottom)
	if vw <= 0 || vh <= 0 || cx+vw > w || cy+vh > h {
		d.fail(fmt.Errorf("%w: H.264 cropping", video.ErrCorrupt))
		return
	}
	profile := h264VAProfile(sps)
	n := ev.DPBSize + 2
	if n > 34 {
		n = 34
	}
	d.inPic = false
	err := d.s.call(func() error {
		d.s.releaseX()
		if err := d.s.createConfigX(profile, EntrypointVLD, []vaConfigAttrib{{Type: attribRTFormat, Value: rtFormatYUV420}}); err != nil {
			return err
		}
		if err := d.s.createSurfacesX(n, w, h, rtFormatYUV420); err != nil {
			return err
		}
		return d.s.createContextX(w, h)
	})
	if err != nil {
		d.fail(fmt.Errorf("%w: %v", video.ErrUnsupported, err))
		return
	}
	d.profile, d.codedW, d.codedH = profile, w, h
	d.visW, d.visH, d.cropX, d.cropY = vw, vh, cx, cy
	d.free = append(d.free[:0], d.s.surfaces...)
	clear(d.pts)
}

func (d *H264Decoder) pictureStart(ev *h264syntax.Event) {
	pic := ev.Pic
	d.inPic, d.picBad = true, false
	d.slices, d.data, d.arena = d.slices[:0], d.data[:0], d.arena[:0]
	if !d.s.hasCtx {
		d.picBad = true
		return
	}
	if err := h264CheckSupported(pic.SPS, pic.PPS); err != nil {
		d.fail(err)
		d.picBad = true
	}
	if pic.SecondField {
		d.picSurf = uint32(pic.ID)
	} else {
		if len(d.free) == 0 {
			d.fail(fmt.Errorf("%w: H.264 decoder out of surfaces", video.ErrCorrupt))
			d.picBad = true
			pic.ID = int(d.s.surfaces[0]) // must be valid; the picture is not decoded
			d.picSurf = uint32(pic.ID)
			return
		}
		d.picSurf = d.free[len(d.free)-1]
		d.free = d.free[:len(d.free)-1]
		pic.ID = int(d.picSurf)
		d.pts[d.picSurf] = d.curPTS
	}
	d.pp = vaPictureParameterBufferH264{}
	fillH264PicParams(&d.pp, pic.SPS, pic.PPS, pic.Header)
	d.pp.CurrPic = vaPictureH264{PictureID: d.picSurf, FrameIdx: uint32(pic.FrameNum), TopFieldOrderCnt: pic.RefTopPOC, BottomFieldOrderCnt: pic.RefBottomPOC}
	// Ref*POC: after an MMCO 5 reset, as later pictures reference it (VCN
	// matches DPB entries by POC).
	if pic.Field {
		if pic.Bottom {
			d.pp.CurrPic.Flags |= picH264BottomField
		} else {
			d.pp.CurrPic.Flags |= picH264TopField
		}
	}
	if pic.RefIdc != 0 {
		if pic.LongTermRef {
			d.pp.CurrPic.Flags |= picH264LongTerm
		} else {
			d.pp.CurrPic.Flags |= picH264ShortTerm
		}
	}
	for i := range d.pp.ReferenceFrames {
		d.pp.ReferenceFrames[i] = invalidPic()
	}
	n := 0
	for i := range pic.RefFrames {
		r := &pic.RefFrames[i]
		if r.ID < 0 || n == 16 {
			continue
		}
		dup := false
		for j := 0; j < n; j++ {
			if d.pp.ReferenceFrames[j].PictureID == uint32(r.ID) {
				dup = true
				break
			}
		}
		if !dup {
			d.pp.ReferenceFrames[n] = vaRef(r)
			n++
		}
	}
	fillH264IQMatrix(&d.iq, pic.PPS)
}

func (d *H264Decoder) slice(ev *h264syntax.Event) {
	if !d.inPic || d.picBad {
		return
	}
	if len(d.slices) >= maxSlicesPerPicture || len(d.arena)+len(ev.NAL) > maxPictureBytes {
		d.fail(fmt.Errorf("%w: H.264 picture too large", video.ErrCorrupt))
		d.picBad = true
		return
	}
	var sp vaSliceParameterBufferH264
	fillH264SliceParams(&sp, ev.Header, len(ev.NAL))
	for i := range sp.RefPicList0 {
		sp.RefPicList0[i], sp.RefPicList1[i] = invalidPic(), invalidPic()
	}
	for i := range ev.RefList0 {
		if i < 32 {
			sp.RefPicList0[i] = vaRef(&ev.RefList0[i])
		}
	}
	for i := range ev.RefList1 {
		if i < 32 {
			sp.RefPicList1[i] = vaRef(&ev.RefList1[i])
		}
	}
	d.slices = append(d.slices, sp)
	start := len(d.arena)
	d.arena = append(d.arena, ev.NAL...)
	d.data = append(d.data, d.arena[start:len(d.arena):len(d.arena)])
}

// pictureEnd submits the picture (asynchronous; output syncs).
func (d *H264Decoder) pictureEnd() {
	if !d.inPic {
		return
	}
	d.inPic = false
	if d.picBad || len(d.slices) == 0 {
		return
	}
	// The arena may have been reallocated while appending: re-slice.
	off := 0
	for i := range d.data {
		n := len(d.data[i])
		d.data[i] = d.arena[off : off+n : off+n]
		off += n
	}
	err := d.s.call(func() error {
		l := d.s.l
		var bufs []uint32
		defer func() {
			for _, b := range bufs {
				l.destroyBuffer(d.s.dpy, b)
			}
		}()
		add := func(typ int32, p unsafe.Pointer, size int) error {
			id, err := d.s.bufferX(typ, p, size, 1)
			if err == nil {
				bufs = append(bufs, id)
			}
			return err
		}
		if err := l.check("vaBeginPicture", l.beginPicture(d.s.dpy, d.s.ctx, d.picSurf)); err != nil {
			return err
		}
		ended := false
		defer func() {
			if !ended {
				l.endPicture(d.s.dpy, d.s.ctx)
			}
		}()
		if err := add(bufPictureParameter, unsafe.Pointer(&d.pp), int(unsafe.Sizeof(d.pp))); err != nil {
			return err
		}
		if err := add(bufIQMatrix, unsafe.Pointer(&d.iq), int(unsafe.Sizeof(d.iq))); err != nil {
			return err
		}
		if err := l.check("vaRenderPicture", l.renderPicture(d.s.dpy, d.s.ctx, &bufs[0], int32(len(bufs)))); err != nil {
			return err
		}
		for i := range d.slices {
			n := len(bufs)
			if err := add(bufSliceParameter, unsafe.Pointer(&d.slices[i]), int(unsafe.Sizeof(d.slices[i]))); err != nil {
				return err
			}
			if err := add(bufSliceData, unsafe.Pointer(&d.data[i][0]), len(d.data[i])); err != nil {
				return err
			}
			if err := l.check("vaRenderPicture", l.renderPicture(d.s.dpy, d.s.ctx, &bufs[n], 2)); err != nil {
				return err
			}
		}
		ended = true
		return l.check("vaEndPicture", l.endPicture(d.s.dpy, d.s.ctx))
	})
	if err != nil {
		d.fail(fmt.Errorf("%w: %v", video.ErrCorrupt, err))
	}
}

// output syncs a surface and reads it back.
func (d *H264Decoder) output(id uint32) {
	pts := d.pts[id]
	var f *video.Frame
	err := d.s.call(func() error {
		if err := d.s.syncX(id); err != nil {
			return err
		}
		m, err := d.s.mapSurfaceX(id, d.codedW, d.codedH, true)
		if err != nil {
			return err
		}
		y := m.data[m.yOff+d.cropY*m.yPitch+d.cropX:]
		uv := m.data[m.uvOff+d.cropY/2*m.uvPitch+d.cropX:]
		f, err = hw.FrameFromNV12(y, m.yPitch, uv, m.uvPitch, d.visW, d.visH, pts)
		if uerr := d.s.unmapX(m, id, d.codedW, d.codedH, false); err == nil && uerr != nil {
			if f != nil {
				f.Release()
				f = nil
			}
			err = uerr
		}
		return err
	})
	if err != nil {
		d.fail(fmt.Errorf("%w: readback: %v", video.ErrCorrupt, err))
		return
	}
	d.out = append(d.out, f)
}

func (d *H264Decoder) release(id uint32) {
	for _, s := range d.s.surfaces {
		if s == id {
			d.free = append(d.free, id)
			delete(d.pts, id)
			return
		}
	}
}
