//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"time"
	"unsafe"

	"browser/media/codec/video"
)

// session is one VA config + context + surfaces, driven through its own
// executor. Methods whose name ends in "X" must run on the executor
// goroutine (inside s.call).
type session struct {
	d   *Device
	l   *lib
	dpy uintptr
	ex  *executor

	cfg, ctx    uint32
	hasCfg      bool
	hasCtx      bool
	surfaces    []uint32
	surfW       int // allocated surface size (coded, aligned)
	surfH       int
	rtFormat    uint32
	timeout     time.Duration
	deriveOK    int8 // 0 unknown, 1 derive works, -1 use vaGetImage/vaPutImage
	img         vaImage
	hasImg      bool
	nv12        vaImageFormat
	haveNV12Fmt bool
}

func newSession(d *Device) *session {
	return &session{d: d, l: d.l, dpy: d.dpy, ex: newExecutor(), timeout: defaultCallTimeout}
}

// call runs fn on the session's executor with the session timeout.
func (s *session) call(fn func() error) error {
	var ferr error
	if err := s.ex.call(s.timeout, func() { ferr = fn() }); err != nil {
		return err
	}
	return ferr
}

// createConfigX creates the VA config.
func (s *session) createConfigX(profile, ep int32, attribs []vaConfigAttrib) error {
	var p unsafe.Pointer
	if len(attribs) > 0 {
		p = unsafe.Pointer(&attribs[0])
	}
	var id uint32
	if err := s.l.check("vaCreateConfig", s.l.createConfig(s.dpy, profile, ep, p, int32(len(attribs)), &id)); err != nil {
		return err
	}
	s.cfg, s.hasCfg = id, true
	return nil
}

// createSurfacesX allocates n surfaces of w x h (YUV 4:2:0).
func (s *session) createSurfacesX(n, w, h int, rt uint32) error {
	if n <= 0 || n > 64 || w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return fmt.Errorf("vaapi: bad surface request %d x %dx%d", n, w, h)
	}
	ids := make([]uint32, n)
	if err := s.l.check("vaCreateSurfaces", s.l.createSurfaces(s.dpy, rt, uint32(w), uint32(h), &ids[0], uint32(n), nil, 0)); err != nil {
		return err
	}
	s.surfaces = append(s.surfaces, ids...)
	s.surfW, s.surfH, s.rtFormat = w, h, rt
	return nil
}

// createContextX creates the context over all surfaces.
func (s *session) createContextX(w, h int) error {
	var p *uint32
	if len(s.surfaces) > 0 {
		p = &s.surfaces[0]
	}
	var id uint32
	if err := s.l.check("vaCreateContext", s.l.createContext(s.dpy, s.cfg, int32(w), int32(h), progressive, p, int32(len(s.surfaces)), &id)); err != nil {
		return err
	}
	s.ctx, s.hasCtx = id, true
	return nil
}

// releaseX destroys the context, surfaces, image and config.
func (s *session) releaseX() {
	if s.hasImg {
		s.l.destroyImage(s.dpy, s.img.ImageID)
		s.hasImg = false
	}
	if s.hasCtx {
		s.l.destroyContext(s.dpy, s.ctx)
		s.hasCtx = false
	}
	if len(s.surfaces) > 0 {
		s.l.destroySurfaces(s.dpy, &s.surfaces[0], int32(len(s.surfaces)))
		s.surfaces = nil
	}
	if s.hasCfg {
		s.l.destroyConfig(s.dpy, s.cfg)
		s.hasCfg = false
	}
	s.deriveOK = 0
}

// close releases everything and stops the executor.
func (s *session) close() {
	s.call(func() error { s.releaseX(); return nil })
	s.ex.stop()
	if s.d != nil {
		s.d.Release()
		s.d = nil
	}
}

// bufferX creates a parameter or data buffer from Go memory (copied by
// the driver).
func (s *session) bufferX(typ int32, data unsafe.Pointer, size, num int) (uint32, error) {
	if size <= 0 || num <= 0 || size > 256<<20 {
		return 0, fmt.Errorf("vaapi: bad buffer size %d", size)
	}
	var id uint32
	if err := s.l.check("vaCreateBuffer", s.l.createBuffer(s.dpy, s.ctx, typ, uint32(size), uint32(num), data, &id)); err != nil {
		return 0, err
	}
	return id, nil
}

// syncX waits for the surface, with a driver-side timeout when the
// library supports it.
func (s *session) syncX(surface uint32) error {
	if s.l.syncSurface2 != nil {
		st := s.l.syncSurface2(s.dpy, surface, uint64(s.timeout/2))
		if st != statusUnimplemented {
			return s.l.check("vaSyncSurface2", st)
		}
	}
	return s.l.check("vaSyncSurface", s.l.syncSurface(s.dpy, surface))
}

// nv12FormatX finds the NV12 image format.
func (s *session) nv12FormatX() (vaImageFormat, error) {
	if s.haveNV12Fmt {
		return s.nv12, nil
	}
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
		if f.Fourcc == fourccNV12 {
			s.nv12, s.haveNV12Fmt = f, true
			return f, nil
		}
	}
	return vaImageFormat{}, fmt.Errorf("%w: no NV12 image format", ErrUnavailable)
}

// mappedImage is a mapped VA image with validated plane geometry.
type mappedImage struct {
	data            []byte
	yOff, uvOff     int
	yPitch, uvPitch int
	derived         bool
	img             vaImage
}

// validNV12 checks the driver's image description against the size we
// will read (w x h visible area).
func validNV12(img *vaImage, w, h int) bool {
	if img.Format.Fourcc != fourccNV12 || img.NumPlanes < 2 || img.DataSize == 0 || img.DataSize > 1<<30 {
		return false
	}
	cw, ch := (w+1)&^1, (h+1)/2
	yp, up := int(img.Pitches[0]), int(img.Pitches[1])
	yo, uo := int64(img.Offsets[0]), int64(img.Offsets[1])
	if yp < w || up < cw || int(img.Width) < w || int(img.Height) < h {
		return false
	}
	size := int64(img.DataSize)
	if yo+int64(yp)*int64(h-1)+int64(w) > size || uo+int64(up)*int64(ch-1)+int64(cw) > size {
		return false
	}
	return true
}

// mapSurfaceX maps surface as NV12 for reading (read=true) or writing.
// For writing with vaGetImage/vaPutImage the caller must call
// putImageX after filling the buffer.
func (s *session) mapSurfaceX(surface uint32, w, h int, read bool) (*mappedImage, error) {
	m := &mappedImage{}
	if s.deriveOK >= 0 {
		var img vaImage
		if s.l.deriveImage(s.dpy, surface, unsafe.Pointer(&img)) == statusSuccess {
			if validNV12(&img, w, h) {
				m.img, m.derived = img, true
				s.deriveOK = 1
			} else {
				s.l.destroyImage(s.dpy, img.ImageID)
				s.deriveOK = -1
			}
		} else {
			s.deriveOK = -1
		}
	}
	if !m.derived {
		if !s.hasImg {
			f, err := s.nv12FormatX()
			if err != nil {
				return nil, err
			}
			if err := s.l.check("vaCreateImage", s.l.createImage(s.dpy, unsafe.Pointer(&f), int32(s.surfW), int32(s.surfH), unsafe.Pointer(&s.img))); err != nil {
				return nil, err
			}
			if !validNV12(&s.img, s.surfW, s.surfH) {
				s.l.destroyImage(s.dpy, s.img.ImageID)
				s.img = vaImage{}
				return nil, fmt.Errorf("vaapi: driver returned an invalid NV12 image")
			}
			s.hasImg = true
		}
		m.img = s.img
		if read {
			if err := s.l.check("vaGetImage", s.l.getImage(s.dpy, surface, 0, 0, uint32(s.surfW), uint32(s.surfH), s.img.ImageID)); err != nil {
				return nil, err
			}
		}
	}
	var p unsafe.Pointer
	if err := s.l.check("vaMapBuffer", s.l.mapBuffer(s.dpy, m.img.Buf, &p)); err != nil || p == nil {
		if m.derived {
			s.l.destroyImage(s.dpy, m.img.ImageID)
		}
		if err == nil {
			err = fmt.Errorf("vaapi: vaMapBuffer returned NULL")
		}
		return nil, err
	}
	m.data = unsafe.Slice((*byte)(p), int(m.img.DataSize))
	m.yOff, m.uvOff = int(m.img.Offsets[0]), int(m.img.Offsets[1])
	m.yPitch, m.uvPitch = int(m.img.Pitches[0]), int(m.img.Pitches[1])
	return m, nil
}

// unmapX unmaps (and for a written non-derived image, uploads) m.
func (s *session) unmapX(m *mappedImage, surface uint32, w, h int, write bool) error {
	m.data = nil
	err := s.l.check("vaUnmapBuffer", s.l.unmapBuffer(s.dpy, m.img.Buf))
	if m.derived {
		s.l.destroyImage(s.dpy, m.img.ImageID)
		return err
	}
	if write && err == nil {
		err = s.l.check("vaPutImage", s.l.putImage(s.dpy, surface, m.img.ImageID, 0, 0, uint32(s.surfW), uint32(s.surfH), 0, 0, uint32(s.surfW), uint32(s.surfH)))
	}
	return err
}

// readFrameX reads the visible w x h area of surface into an I420 frame.
func (s *session) readFrameX(surface uint32, w, h int, dst *video.Frame) error {
	m, err := s.mapSurfaceX(surface, w, h, true)
	if err != nil {
		return err
	}
	cerr := video.NV12ToI420(dst, m.data[m.yOff:], m.yPitch, m.data[m.uvOff:], m.uvPitch, w, h)
	if err := s.unmapX(m, surface, w, h, false); err != nil {
		return err
	}
	return cerr
}

// writeFrameX uploads an I420 frame (already checked with CheckI420)
// into surface as NV12, padding the coded area by edge replication.
func (s *session) writeFrameX(surface uint32, f *video.Frame) error {
	w, h := f.Width, f.Height
	maxW, maxH := s.surfW, s.surfH
	m, err := s.mapSurfaceX(surface, s.surfW, s.surfH, false)
	if err != nil {
		// Some drivers expose a derived image only of the visible size.
		maxW, maxH = w, h
		m, err = s.mapSurfaceX(surface, w, h, false)
		if err != nil {
			return err
		}
	}
	pw, ph := min(int(m.img.Width), maxW), min(int(m.img.Height), maxH)
	i420ToNV12Padded(m.data[m.yOff:], m.yPitch, m.data[m.uvOff:], m.uvPitch, pw, ph, f)
	return s.unmapX(m, surface, pw, ph, true)
}

// newI420 allocates an I420 frame.
func newI420(w, h int) *video.Frame { return video.NewI420(w, h) }

// i420ToNV12Padded writes f into an NV12 buffer of pw x ph, replicating
// the right and bottom edges into the padding.
func i420ToNV12Padded(y []byte, yPitch int, uv []byte, uvPitch int, pw, ph int, f *video.Frame) {
	w, h := f.Width, f.Height
	for r := 0; r < ph; r++ {
		sr := min(r, h-1)
		src := f.Y[sr*f.YStride : sr*f.YStride+w]
		row := y[r*yPitch : r*yPitch+pw]
		n := copy(row, src)
		last := src[w-1]
		for i := n; i < pw; i++ {
			row[i] = last
		}
	}
	cw, ch := (w+1)/2, (h+1)/2
	pcw, pch := (pw+1)/2, (ph+1)/2
	for r := 0; r < pch; r++ {
		sr := min(r, ch-1)
		u := f.U[sr*f.UVStride : sr*f.UVStride+cw]
		v := f.V[sr*f.UVStride : sr*f.UVStride+cw]
		row := uv[r*uvPitch : r*uvPitch+2*pcw]
		for i := 0; i < pcw; i++ {
			si := min(i, cw-1)
			row[2*i] = u[si]
			row[2*i+1] = v[si]
		}
	}
}
