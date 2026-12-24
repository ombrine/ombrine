//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"unsafe"

	"browser/imagecodec/av1video"
	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// AV1Decoder decodes AV1 main profile (8-bit and 10-bit 4:2:0) on a
// VA-API device. The media/codec/video/hw wrapper parses every temporal
// unit with the software decoder's header parser (hw.AccessUnit.AV1:
// sequence and frame headers with the state they load resolved, tile
// positions); this type keeps the 8 reference slots as VA surfaces,
// fills the picture and per-tile slice parameters, submits each frame's
// tile data and reads shown frames back.
//
// Film grain: with av1DriverGrain the driver synthesises grain into a
// separate display surface (VA current_display_picture); otherwise, and
// for show_existing_frame (whose grain the driver never saw), the
// software decoder's grain synthesis runs on the read-back picture.
//
// It implements hw.Decoder. One goroutine drives it; driver calls run
// on the session executor with timeouts.
type AV1Decoder struct {
	s        *session
	profiles map[int]Capability // bit depth (8, 10) -> device capability

	pool    surfPool
	depth   int // bit depth of the config, 0 none
	ctxW    int
	ctxH    int
	slots   [8]uint32 // surface per reference slot (invalidID: empty)
	slotW   [8]int    // upscaled width
	slotH   [8]int
	slotDep [8]int

	pp  vaDecPictureParameterBufferAV1
	sps []vaSliceParameterBufferAV1
}

// av1DriverGrain makes the driver apply film grain (VA
// current_display_picture). The VA interface requires drivers that
// advertise AV1 decode to honour apply_grain; the Go synthesis is used
// when this is false and for show_existing_frame.
var av1DriverGrain = true

// av1RefScaling lets inter frames use references of another size
// (frame size changes without a key frame: libaom/SVT dynamic resize).
// Off: radeonsi (Mesa 25.0, VCN 4) decodes such frames wrongly, and
// there is no VA attribute that says whether a driver scales AV1
// references, so these frames are refused before submission on every
// driver and the stream continues in Go from the next key frame.
var av1RefScaling = false

// av1DeviceProfiles lists the device's AV1 main profile decode
// capabilities by bit depth.
func av1DeviceProfiles(info *DeviceInfo) map[int]Capability {
	m := map[int]Capability{}
	for _, c := range info.Caps {
		if c.Codec != media.CodecAV1 || !c.Decode || c.Profile != ProfileAV1Profile0 {
			continue
		}
		if c.DecodeRTFormats&rtFormatYUV420 != 0 {
			m[8] = c
		}
		if c.DecodeRTFormats&rtFormatYUV420_10 != 0 {
			m[10] = c
		}
	}
	return m
}

// NewAV1Decoder opens a decoder on the first device that decodes AV1.
func NewAV1Decoder() (*AV1Decoder, error) {
	d, _, err := FindDevice(media.CodecAV1, false)
	if err != nil {
		return nil, err
	}
	info := d.Info()
	profiles := av1DeviceProfiles(&info)
	if len(profiles) == 0 {
		d.Release()
		return nil, ErrUnavailable
	}
	v := &AV1Decoder{s: newSession(d), profiles: profiles}
	v.pool.s = v.s
	v.clearSlots()
	return v, nil
}

func (v *AV1Decoder) clearSlots() {
	for i := range v.slots {
		v.slots[i] = invalidID
		v.slotW[i], v.slotH[i], v.slotDep[i] = 0, 0, 0
	}
}

// Decode implements hw.Decoder: au.AV1 holds the parsed temporal unit.
func (v *AV1Decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if v.s == nil {
		return nil, ErrDeviceLost
	}
	if au.AV1 == nil || au.AV1.TU == nil {
		return nil, fmt.Errorf("%w: AV1 unit without headers", video.ErrCorrupt)
	}
	tu := au.AV1.TU
	var out []*video.Frame
	for i := range tu.Frames {
		f, err := v.decodeFrame(tu.Seq, &tu.Frames[i], au)
		if f != nil {
			out = append(out, f)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (v *AV1Decoder) decodeFrame(seq *av1video.SeqHeader, fr *av1video.ParsedFrame, au *hw.AccessUnit) (*video.Frame, error) {
	h := &fr.Header
	if seq == nil {
		return nil, fmt.Errorf("%w: AV1 frame without sequence header", video.ErrCorrupt)
	}
	c, ok := v.profiles[seq.BitDepth]
	if !ok {
		return nil, fmt.Errorf("%w: AV1 %d-bit not decoded by the device", video.ErrUnsupported, seq.BitDepth)
	}
	if err := av1CheckSupported(seq, h, c.MaxWidth, c.MaxHeight); err != nil {
		return nil, err
	}
	p010 := seq.BitDepth == 10
	grain := seq.FilmGrainParamsPresent && h.FilmGrain.ApplyGrain
	if h.ShowExistingFrame {
		idx := h.FrameToShowMapIdx
		id := v.slots[idx]
		if id == invalidID || v.slotDep[idx] != seq.BitDepth {
			return nil, fmt.Errorf("%w: AV1 show_existing_frame of an empty slot", video.ErrCorrupt)
		}
		f, err := v.read(id, v.slotW[idx], v.slotH[idx], p010, h, au)
		if err == nil && grain {
			err = applyGrain(f, &h.FilmGrain, seq)
		}
		if err != nil {
			if f != nil {
				f.Release()
			}
			return nil, err
		}
		if h.FrameType == 0 { // a key frame: it refreshes every slot
			w, hh := v.slotW[idx], v.slotH[idx]
			for i := range v.slots {
				v.setSlot(i, id, w, hh, seq.BitDepth)
			}
		}
		return f, nil
	}
	if len(fr.Tiles) != h.TileCols*h.TileRows || len(fr.Tiles) == 0 {
		return nil, fmt.Errorf("%w: AV1 frame with %d tiles", video.ErrCorrupt, len(fr.Tiles))
	}
	// The frame's tile data, as one slice data buffer.
	base, end := fr.Tiles[0].Offset, 0
	for _, t := range fr.Tiles {
		if t.Offset < base || t.Size <= 0 || t.Offset+t.Size > len(au.Data) {
			return nil, fmt.Errorf("%w: AV1 tile outside the sample", video.ErrCorrupt)
		}
		end = max(end, t.Offset+t.Size)
	}
	w, fh := h.UpscaledWidth, h.FrameHeight
	rt := uint32(rtFormatYUV420)
	if p010 {
		rt = rtFormatYUV420_10
	}
	intra := h.FrameType == 0 || h.FrameType == 2
	if !v.s.hasCtx || seq.BitDepth != v.depth || w > v.ctxW || fh > v.ctxH {
		// A new config and context: only at a key frame (the driver's
		// state goes with the old context).
		if h.FrameType != 0 {
			return nil, fmt.Errorf("%w: AV1 format or size change outside a key frame", video.ErrUnsupported)
		}
		cw := min(max(w, seq.MaxFrameWidth), c.MaxWidth)
		ch := min(max(fh, seq.MaxFrameHeight), c.MaxHeight)
		if err := v.setup(rt, seq.BitDepth, cw, ch); err != nil {
			return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
	}
	var refs [8]uint32
	for i := range refs {
		refs[i] = v.slots[i]
	}
	if !intra {
		for _, r := range h.RefFrameIdx {
			if v.slots[r] == invalidID || v.slotDep[r] != seq.BitDepth {
				return nil, fmt.Errorf("%w: AV1 reference slot %d is empty", video.ErrCorrupt, r)
			}
			rw, rh := v.slotW[r], v.slotH[r]
			if 2*h.FrameWidth < rw || 2*fh < rh || h.FrameWidth > 16*rw || fh > 16*rh {
				return nil, fmt.Errorf("%w: AV1 reference scale out of range", video.ErrCorrupt)
			}
			if !av1RefScaling && (rw != w || rh != fh) {
				return nil, fmt.Errorf("%w: AV1 scaled reference (%dx%d from %dx%d)", video.ErrUnsupported, w, fh, rw, rh)
			}
		}
	}
	if cap(v.sps) < len(fr.Tiles) {
		v.sps = make([]vaSliceParameterBufferAV1, len(fr.Tiles))
	}
	sps := v.sps[:len(fr.Tiles)]
	fillAV1SliceParams(sps, fr.Tiles, base)
	data := au.Data[base:end]
	driverGrain := grain && av1DriverGrain && h.ShowFrame
	var target, disp uint32
	err := v.s.call(func() error {
		var err error
		target, err = v.pool.getX(w, fh)
		if err != nil {
			return err
		}
		disp = target
		if driverGrain {
			v.pool.ref(target)
			disp, err = v.pool.getX(w, fh)
			v.pool.unref(target)
			if err != nil {
				return err
			}
		}
		fillAV1PicParams(&v.pp, seq, h, target, disp, &refs)
		if grain && !driverGrain {
			v.pp.FilmGrainInfo = vaFilmGrainStructAV1{}
		}
		return v.submitX(target, sps, data)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrCorrupt, err)
	}
	for i := 0; i < 8; i++ {
		if h.RefreshFrameFlags&(1<<uint(i)) != 0 {
			v.setSlot(i, target, w, fh, seq.BitDepth)
		}
	}
	if !h.ShowFrame {
		return nil, nil
	}
	f, err := v.read(disp, w, fh, p010, h, au)
	if err == nil && grain && !driverGrain {
		err = applyGrain(f, &h.FilmGrain, seq)
	}
	if err != nil {
		if f != nil {
			f.Release()
		}
		return nil, err
	}
	return f, nil
}

func (v *AV1Decoder) setSlot(i int, id uint32, w, h, depth int) {
	v.pool.ref(id)
	if v.slots[i] != invalidID {
		v.pool.unref(v.slots[i])
	}
	v.slots[i], v.slotW[i], v.slotH[i], v.slotDep[i] = id, w, h, depth
}

// setup (re)creates the config and context for a key frame.
func (v *AV1Decoder) setup(rt uint32, depth, w, h int) error {
	err := v.s.call(func() error {
		v.s.releaseX()
		v.pool.clear()
		v.pool.rt = rt
		if err := v.s.createConfigX(ProfileAV1Profile0, EntrypointVLD, []vaConfigAttrib{{Type: attribRTFormat, Value: rt}}); err != nil {
			return err
		}
		if _, err := v.pool.getX(w, h); err != nil {
			return err
		}
		return v.s.createContextX(w, h)
	})
	v.clearSlots()
	if err != nil {
		v.depth = 0
		return err
	}
	v.depth, v.ctxW, v.ctxH = depth, w, h
	return nil
}

// submitX renders one frame into target (executor goroutine).
func (v *AV1Decoder) submitX(target uint32, sps []vaSliceParameterBufferAV1, data []byte) error {
	s := v.s
	l := s.l
	var bufs [3]uint32
	nb := 0
	defer func() {
		for _, b := range bufs[:nb] {
			l.destroyBuffer(s.dpy, b)
		}
	}()
	add := func(typ int32, p unsafe.Pointer, size, num int) error {
		id, err := s.bufferX(typ, p, size, num)
		if err == nil {
			bufs[nb] = id
			nb++
		}
		return err
	}
	if err := add(bufPictureParameter, unsafe.Pointer(&v.pp), int(unsafe.Sizeof(v.pp)), 1); err != nil {
		return err
	}
	if err := add(bufSliceParameter, unsafe.Pointer(&sps[0]), int(unsafe.Sizeof(sps[0])), len(sps)); err != nil {
		return err
	}
	if err := add(bufSliceData, unsafe.Pointer(&data[0]), len(data), 1); err != nil {
		return err
	}
	if err := l.check("vaBeginPicture", l.beginPicture(s.dpy, s.ctx, target)); err != nil {
		return err
	}
	if err := l.check("vaRenderPicture", l.renderPicture(s.dpy, s.ctx, &bufs[0], int32(nb))); err != nil {
		l.endPicture(s.dpy, s.ctx)
		return err
	}
	return l.check("vaEndPicture", l.endPicture(s.dpy, s.ctx))
}

// read syncs surface and reads the shown frame back.
func (v *AV1Decoder) read(id uint32, w, h int, p010 bool, hdr *av1video.FrameHeader, au *hw.AccessUnit) (*video.Frame, error) {
	var f *video.Frame
	err := v.s.call(func() error {
		var err error
		f, err = v.s.readPictureX(id, w, h, p010, au.PTS)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: readback: %v", video.ErrCorrupt, err)
	}
	f.Duration = au.Dur
	if hdr.RenderWidth != w || hdr.RenderHeight != h {
		f.DisplayWidth, f.DisplayHeight = hdr.RenderWidth, hdr.RenderHeight
	}
	return f, nil
}

// Drain implements hw.Decoder (frames are output as they are decoded).
func (v *AV1Decoder) Drain() []*video.Frame { return nil }

// Reset implements hw.Decoder: forget the references.
func (v *AV1Decoder) Reset() {
	for i := range v.slots {
		if v.slots[i] != invalidID {
			v.pool.unref(v.slots[i])
		}
	}
	v.clearSlots()
}

// Close implements hw.Decoder.
func (v *AV1Decoder) Close() {
	if v.s != nil {
		v.s.close()
		v.s = nil
	}
}
