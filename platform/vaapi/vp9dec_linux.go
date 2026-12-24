//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/vp9"
)

// VP9Decoder decodes VP9 profile 0 (8-bit) and profile 2 (10-bit) 4:2:0
// on a VA-API device. The media/codec/video/hw wrapper splits samples
// into frames and parses every uncompressed header with the software
// decoder's parser (hw.AccessUnit.VP9); this type keeps the 8 reference
// slots as VA surfaces, builds the picture and slice (segment) parameter
// buffers, passes each frame whole as slice data (the driver parses the
// compressed header and tiles) and reads shown frames back (NV12 to
// I420, P010 to 10-bit planar).
//
// It implements hw.Decoder. One goroutine drives it; driver calls run
// on the session executor with timeouts.
type VP9Decoder struct {
	s        *session
	profiles map[int]Capability // VP9 profile -> device capability

	pool    surfPool
	profile int32 // VA profile of the config, -1 none
	ctxW    int   // context size
	ctxH    int
	slots   [8]uint32 // surface per reference slot (invalidID: empty)
	slotW   [8]int
	slotH   [8]int

	pp vaDecPictureParameterBufferVP9
	sp vaSliceParameterBufferVP9
}

// vp9Min is the smallest frame the VA path takes; smaller streams (and
// frames that scale below it) decode in Go, which is cheap at that size.
const vp9MinSize = 64

// vp9DeviceProfiles lists the device's VP9 decode capabilities by VP9
// profile.
func vp9DeviceProfiles(info *DeviceInfo) map[int]Capability {
	m := map[int]Capability{}
	for _, c := range info.Caps {
		if c.Codec != media.CodecVP9 || !c.Decode {
			continue
		}
		switch {
		case c.Profile == ProfileVP9Profile0 && c.DecodeRTFormats&rtFormatYUV420 != 0:
			m[0] = c
		case c.Profile == ProfileVP9Profile2 && c.DecodeRTFormats&rtFormatYUV420_10 != 0:
			m[2] = c
		}
	}
	return m
}

// NewVP9Decoder opens a decoder on the first device that decodes VP9.
func NewVP9Decoder() (*VP9Decoder, error) {
	d, _, err := FindDevice(media.CodecVP9, false)
	if err != nil {
		return nil, err
	}
	info := d.Info()
	profiles := vp9DeviceProfiles(&info)
	if len(profiles) == 0 {
		d.Release()
		return nil, ErrUnavailable
	}
	v := &VP9Decoder{s: newSession(d), profiles: profiles, profile: -1}
	v.pool.s = v.s
	v.clearSlots()
	return v, nil
}

func (v *VP9Decoder) clearSlots() {
	for i := range v.slots {
		v.slots[i] = invalidID
		v.slotW[i], v.slotH[i] = 0, 0
	}
}

// Decode implements hw.Decoder: au.VP9 holds the sample's frames.
func (v *VP9Decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if v.s == nil {
		return nil, ErrDeviceLost
	}
	var out []*video.Frame
	for i := range au.VP9 {
		f, err := v.decodeFrame(&au.VP9[i], au)
		if f != nil {
			out = append(out, f)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (v *VP9Decoder) decodeFrame(fr *hw.VP9Frame, au *hw.AccessUnit) (*video.Frame, error) {
	h := fr.Header
	if h == nil || len(fr.Data) != h.Size {
		return nil, fmt.Errorf("%w: VP9 frame without header", video.ErrCorrupt)
	}
	c, ok := v.profiles[h.Profile]
	if !ok {
		return nil, fmt.Errorf("%w: VP9 profile %d not decoded by the device", video.ErrUnsupported, h.Profile)
	}
	if err := vp9CheckSupported(h, c.MaxWidth, c.MaxHeight); err != nil {
		return nil, err
	}
	p010 := h.Profile == 2
	if h.ShowExisting {
		id := v.slots[h.ExistingIdx]
		if id == invalidID {
			return nil, fmt.Errorf("%w: VP9 show_existing_frame of an empty slot", video.ErrCorrupt)
		}
		return v.read(id, v.slotW[h.ExistingIdx], v.slotH[h.ExistingIdx], p010, h, au)
	}
	if h.Width < vp9MinSize || h.Height < vp9MinSize {
		return nil, fmt.Errorf("%w: VP9 %dx%d below the hardware minimum", video.ErrUnsupported, h.Width, h.Height)
	}
	vaProfile, _ := vp9VAProfile(h.Profile)
	rt := uint32(rtFormatYUV420)
	if p010 {
		rt = rtFormatYUV420_10
	}
	intra := h.KeyFrame || h.IntraOnly
	if !v.s.hasCtx || vaProfile != v.profile || h.Width > v.ctxW || h.Height > v.ctxH {
		// A new config and context: only at a key frame, which refreshes
		// every slot and resets every probability context (the driver's
		// state goes with the old context).
		if !h.KeyFrame {
			return nil, fmt.Errorf("%w: VP9 format or size change outside a key frame", video.ErrUnsupported)
		}
		if err := v.setup(vaProfile, rt, h.Width, h.Height); err != nil {
			return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
	}
	var refs [8]uint32
	for i := range refs {
		refs[i] = v.slots[i]
	}
	if !intra {
		for _, r := range h.RefIdx {
			if v.slots[r] == invalidID {
				return nil, fmt.Errorf("%w: VP9 reference slot %d is empty", video.ErrCorrupt, r)
			}
			// Same check as the parser (2x down to 16x up), against the
			// sizes of the surfaces actually decoded.
			rw, rh := v.slotW[r], v.slotH[r]
			if 2*h.Width < rw || 2*h.Height < rh || h.Width > 16*rw || h.Height > 16*rh {
				return nil, fmt.Errorf("%w: VP9 reference scale out of range", video.ErrCorrupt)
			}
		}
	}
	fillVP9PicParams(&v.pp, h, &refs)
	fillVP9SliceParams(&v.sp, h, len(fr.Data))
	var target uint32
	err := v.s.call(func() error {
		var err error
		target, err = v.pool.getX(h.Width, h.Height)
		if err != nil {
			return err
		}
		return v.submitX(target, fr.Data)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrCorrupt, err)
	}
	for i := 0; i < 8; i++ {
		if h.RefreshFlags&(1<<uint(i)) != 0 {
			if v.slots[i] != invalidID {
				v.pool.unref(v.slots[i])
			}
			v.slots[i], v.slotW[i], v.slotH[i] = target, h.Width, h.Height
			v.pool.ref(target)
		}
	}
	if !h.ShowFrame {
		return nil, nil
	}
	return v.read(target, h.Width, h.Height, p010, h, au)
}

// setup (re)creates the config and context for a key frame.
func (v *VP9Decoder) setup(profile int32, rt uint32, w, h int) error {
	err := v.s.call(func() error {
		v.s.releaseX()
		v.pool.clear()
		v.pool.rt = rt
		if err := v.s.createConfigX(profile, EntrypointVLD, []vaConfigAttrib{{Type: attribRTFormat, Value: rt}}); err != nil {
			return err
		}
		id, err := v.pool.getX(w, h)
		if err != nil {
			return err
		}
		_ = id
		return v.s.createContextX(w, h)
	})
	v.clearSlots()
	if err != nil {
		v.profile = -1
		return err
	}
	v.profile, v.ctxW, v.ctxH = profile, w, h
	return nil
}

// submitX renders one frame into target (executor goroutine).
func (v *VP9Decoder) submitX(target uint32, data []byte) error {
	s := v.s
	l := s.l
	var bufs [3]uint32
	nb := 0
	defer func() {
		for _, b := range bufs[:nb] {
			l.destroyBuffer(s.dpy, b)
		}
	}()
	add := func(typ int32, p unsafe.Pointer, size int) error {
		id, err := s.bufferX(typ, p, size, 1)
		if err == nil {
			bufs[nb] = id
			nb++
		}
		return err
	}
	if err := add(bufPictureParameter, unsafe.Pointer(&v.pp), int(unsafe.Sizeof(v.pp))); err != nil {
		return err
	}
	if err := add(bufSliceParameter, unsafe.Pointer(&v.sp), int(unsafe.Sizeof(v.sp))); err != nil {
		return err
	}
	if err := add(bufSliceData, unsafe.Pointer(&data[0]), len(data)); err != nil {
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
func (v *VP9Decoder) read(id uint32, w, h int, p010 bool, hdr *vp9.FrameHeader, au *hw.AccessUnit) (*video.Frame, error) {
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
	f.DisplayWidth, f.DisplayHeight = hdr.RenderWidth, hdr.RenderHeight
	return f, nil
}

// Drain implements hw.Decoder (frames are output as they are decoded).
func (v *VP9Decoder) Drain() []*video.Frame { return nil }

// Reset implements hw.Decoder: forget the references (the surfaces stay
// allocated for the next key frame).
func (v *VP9Decoder) Reset() {
	for i := range v.slots {
		if v.slots[i] != invalidID {
			v.pool.unref(v.slots[i])
		}
	}
	v.clearSlots()
}

// Close implements hw.Decoder.
func (v *VP9Decoder) Close() {
	if v.s != nil {
		v.s.close()
		v.s = nil
	}
}
