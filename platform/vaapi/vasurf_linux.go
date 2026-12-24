//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"time"
	"unsafe"

	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// surfPool manages the decode surfaces of the VP9 and AV1 decoders:
// frames may change size between key frames (VP9 reference scaling, AV1
// frame size override), so surfaces have individual sizes and are
// allocated on demand, bounded by maxPoolSurfaces. A surface is in use
// while a reference slot holds it (refs > 0) or it is the picture being
// decoded; unused surfaces of another size are destroyed when room is
// needed. All methods run on the session executor.
type surfPool struct {
	s     *session
	rt    uint32 // VA_RT_FORMAT_*
	surfs []poolSurface
}

type poolSurface struct {
	id   uint32
	w, h int
	refs int // reference slots holding it
}

// maxPoolSurfaces bounds the surfaces one decoder allocates: 8
// reference slots, the current picture and room for a size change.
const maxPoolSurfaces = 20

// find returns the index of surface id, or -1.
func (p *surfPool) find(id uint32) int {
	for i := range p.surfs {
		if p.surfs[i].id == id {
			return i
		}
	}
	return -1
}

// getX returns an unused surface of exactly w x h, allocating one when
// needed. avoid is a surface that must not be returned (invalidID: none).
func (p *surfPool) getX(w, h int) (uint32, error) {
	for _, sf := range p.surfs {
		if sf.refs == 0 && sf.w == w && sf.h == h {
			return sf.id, nil
		}
	}
	if len(p.surfs) >= maxPoolSurfaces {
		p.trimX(w, h)
	}
	if len(p.surfs) >= maxPoolSurfaces {
		return invalidID, fmt.Errorf("%w: out of decode surfaces", video.ErrCorrupt)
	}
	var id uint32
	if err := p.s.l.check("vaCreateSurfaces", p.s.l.createSurfaces(p.s.dpy, p.rt, uint32(w), uint32(h), &id, 1, nil, 0)); err != nil {
		return invalidID, err
	}
	p.surfs = append(p.surfs, poolSurface{id: id, w: w, h: h})
	p.s.surfaces = append(p.s.surfaces, id) // released with the session
	return id, nil
}

// trimX destroys unused surfaces that are not w x h.
func (p *surfPool) trimX(w, h int) {
	out := p.surfs[:0]
	for _, sf := range p.surfs {
		if sf.refs == 0 && (sf.w != w || sf.h != h) {
			id := sf.id
			p.s.l.destroySurfaces(p.s.dpy, &id, 1)
			for i, x := range p.s.surfaces {
				if x == id {
					p.s.surfaces = append(p.s.surfaces[:i], p.s.surfaces[i+1:]...)
					break
				}
			}
			continue
		}
		out = append(out, sf)
	}
	p.surfs = out
}

// ref and unref track reference slots holding a surface.
func (p *surfPool) ref(id uint32) {
	if i := p.find(id); i >= 0 {
		p.surfs[i].refs++
	}
}

func (p *surfPool) unref(id uint32) {
	if i := p.find(id); i >= 0 && p.surfs[i].refs > 0 {
		p.surfs[i].refs--
	}
}

// size returns a surface's allocated size.
func (p *surfPool) size(id uint32) (int, int, bool) {
	if i := p.find(id); i >= 0 {
		return p.surfs[i].w, p.surfs[i].h, true
	}
	return 0, 0, false
}

// clear forgets the surfaces (after the session released them).
func (p *surfPool) clear() { p.surfs = p.surfs[:0] }

// validImage checks a driver image description for reading a w x h 4:2:0
// picture of fourcc (NV12, or P010 with 2-byte samples).
func validImage(img *vaImage, fourcc uint32, w, h int) bool {
	if img.Format.Fourcc != fourcc || img.NumPlanes < 2 || img.DataSize == 0 || img.DataSize > 1<<30 {
		return false
	}
	bps := 1
	if fourcc == fourccP010 {
		bps = 2
	}
	cw, ch := (w+1)/2, (h+1)/2
	yp, up := int64(img.Pitches[0]), int64(img.Pitches[1])
	yo, uo := int64(img.Offsets[0]), int64(img.Offsets[1])
	yRow, uvRow := int64(bps*w), int64(2*bps*cw)
	if yp < yRow || up < uvRow || int(img.Width) < w || int(img.Height) < h {
		return false
	}
	size := int64(img.DataSize)
	return yo+yp*int64(h-1)+yRow <= size && uo+up*int64(ch-1)+uvRow <= size
}

// imageFormatX returns the VA image format for fourcc.
func (s *session) imageFormatX(fourcc uint32) (vaImageFormat, error) {
	nf := int(s.l.maxNumImageFormats(s.dpy))
	if nf <= 0 || nf > maxImageFormats {
		nf = maxImageFormats
	}
	fmts := make([]vaImageFormat, nf)
	var n int32
	if err := s.l.check("vaQueryImageFormats", s.l.queryImageFormats(s.dpy, unsafe.Pointer(&fmts[0]), &n)); err != nil {
		return vaImageFormat{}, err
	}
	if n < 0 || int(n) > nf {
		return vaImageFormat{}, fmt.Errorf("vaapi: bad image format count %d", n)
	}
	for _, f := range fmts[:n] {
		if f.Fourcc == fourcc {
			return f, nil
		}
	}
	return vaImageFormat{}, fmt.Errorf("%w: no image format %#x", ErrUnavailable, fourcc)
}

// readPictureX waits for surface and copies its top-left w x h area into
// a new frame: 8-bit I420 from NV12, 10-bit planar from P010.
func (s *session) readPictureX(surface uint32, w, h int, p010 bool, pts time.Duration) (*video.Frame, error) {
	if err := s.syncX(surface); err != nil {
		return nil, err
	}
	fourcc := uint32(fourccNV12)
	if p010 {
		fourcc = fourccP010
	}
	var img vaImage
	derived := false
	if s.deriveOK >= 0 {
		if s.l.deriveImage(s.dpy, surface, unsafe.Pointer(&img)) == statusSuccess {
			if validImage(&img, fourcc, w, h) {
				derived = true
				s.deriveOK = 1
			} else {
				s.l.destroyImage(s.dpy, img.ImageID)
				s.deriveOK = -1
			}
		} else {
			s.deriveOK = -1
		}
	}
	if !derived {
		f, err := s.imageFormatX(fourcc)
		if err != nil {
			return nil, err
		}
		img = vaImage{}
		if err := s.l.check("vaCreateImage", s.l.createImage(s.dpy, unsafe.Pointer(&f), int32(w), int32(h), unsafe.Pointer(&img))); err != nil {
			return nil, err
		}
		if !validImage(&img, fourcc, w, h) {
			s.l.destroyImage(s.dpy, img.ImageID)
			return nil, fmt.Errorf("vaapi: driver returned an invalid image")
		}
		if err := s.l.check("vaGetImage", s.l.getImage(s.dpy, surface, 0, 0, uint32(w), uint32(h), img.ImageID)); err != nil {
			s.l.destroyImage(s.dpy, img.ImageID)
			return nil, err
		}
	}
	defer s.l.destroyImage(s.dpy, img.ImageID)
	var ptr unsafe.Pointer
	if err := s.l.check("vaMapBuffer", s.l.mapBuffer(s.dpy, img.Buf, &ptr)); err != nil || ptr == nil {
		if err == nil {
			err = fmt.Errorf("vaapi: vaMapBuffer returned NULL")
		}
		return nil, err
	}
	data := unsafe.Slice((*byte)(ptr), int(img.DataSize))
	y, uv := data[img.Offsets[0]:], data[img.Offsets[1]:]
	var f *video.Frame
	var err error
	if p010 {
		f, err = hw.FrameFromP010(y, int(img.Pitches[0]), uv, int(img.Pitches[1]), w, h, pts)
	} else {
		f, err = hw.FrameFromNV12(y, int(img.Pitches[0]), uv, int(img.Pitches[1]), w, h, pts)
	}
	if uerr := s.l.check("vaUnmapBuffer", s.l.unmapBuffer(s.dpy, img.Buf)); err == nil && uerr != nil {
		f.Release()
		f, err = nil, uerr
	}
	return f, err
}
