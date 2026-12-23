package pipewire

import (
	"browser/platform/internal/ptypes"
)

// Frame assembly: turn a buffer the producer queued into a RawFrame,
// honouring the chunk metadata (offset modulo maxsize, size, stride),
// the VideoCrop meta and the plane layout of the format. Everything read
// from shared memory is bounds-checked; RawFrame.Validate is the last
// gate before a frame reaches the consumer.

type frameBuilder struct {
	scratch [3][]byte // copies for unsealed memory and swizzled formats
	frame   ptypes.RawFrame
	skipped int
}

type planeRef struct {
	mem    []byte
	stride int
}

// chunkOf reads data d's chunk; ok is false for a corrupted, empty or
// out-of-range chunk.
func chunkOf(b *buffer, d *bufData) (mem []byte, stride int, ok bool) {
	r := b.region.mem
	if d.mem == nil || d.maxsize <= 0 || !r.ok(d.chunk, chunkSize) {
		return nil, 0, false
	}
	off := int(r.load32(d.chunk)) % d.maxsize
	size := int(r.load32(d.chunk + 4))
	stride = int(int32(r.load32(d.chunk + 8)))
	flags := r.load32(d.chunk + 12)
	if flags&chunkFlagCorrupted != 0 || size <= 0 || stride < 0 {
		return nil, 0, false
	}
	if size > d.maxsize-off {
		size = d.maxsize - off
	}
	if len(d.mem) < off+size {
		return nil, 0, false
	}
	return d.mem[off : off+size], stride, true
}

// planes locates the planes of format f in buffer b.
func planes(b *buffer, f *videoFormat) (out [3]planeRef, ok bool) {
	pix := pixOf(f.spa)
	n := pix.Planes()
	if len(b.datas) == 0 {
		return out, false
	}
	if len(b.datas) >= n && n > 1 {
		// One data block per plane.
		for i := 0; i < n; i++ {
			mem, st, ok := chunkOf(b, &b.datas[i])
			if !ok {
				return out, false
			}
			if st == 0 {
				st = pix.MinStride(i, f.width)
			}
			out[i] = planeRef{mem, st}
		}
		return out, true
	}
	mem, st, ok := chunkOf(b, &b.datas[0])
	if !ok {
		return out, false
	}
	if st == 0 {
		st = pix.MinStride(0, f.width)
	}
	out[0] = planeRef{mem, st}
	if n == 1 {
		return out, true
	}
	// All planes in one block, laid out back to back (the SPA/GStreamer
	// default): chroma strides follow the luma stride.
	h := f.height
	ysize := st * h
	switch pix {
	case ptypes.PixNV12:
		if ysize > len(mem) {
			return out, false
		}
		out[1] = planeRef{mem[ysize:], st}
	case ptypes.PixI420:
		cst := (st + 1) / 2
		csize := cst * ((h + 1) / 2)
		if ysize > len(mem) || ysize+csize > len(mem) {
			return out, false
		}
		out[1] = planeRef{mem[ysize : ysize+csize], cst}
		out[2] = planeRef{mem[ysize+csize:], cst}
	}
	return out, true
}

// crop reads the VideoCrop meta; ok is false when absent or not a
// proper sub-rectangle.
func crop(b *buffer, f *videoFormat) (x, y, w, h int, ok bool) {
	if b.cropOff < 0 {
		return 0, 0, 0, 0, false
	}
	r := b.region.mem
	if !r.ok(b.cropOff, metaRegionSize) {
		return 0, 0, 0, 0, false
	}
	x = int(int32(r.load32(b.cropOff)))
	y = int(int32(r.load32(b.cropOff + 4)))
	cw := r.load32(b.cropOff + 8)
	ch := r.load32(b.cropOff + 12)
	if cw == 0 || ch == 0 || x < 0 || y < 0 || cw > uint32(f.width) || ch > uint32(f.height) {
		return 0, 0, 0, 0, false
	}
	w, h = int(cw), int(ch)
	if x > f.width-w || y > f.height-h {
		return 0, 0, 0, 0, false
	}
	if x == 0 && y == 0 && w == f.width && h == f.height {
		return 0, 0, 0, 0, false
	}
	switch pixOf(f.spa) {
	case ptypes.PixI420, ptypes.PixNV12:
		x, y = x&^1, y&^1
	case ptypes.PixYUY2, ptypes.PixUYVY:
		x &^= 1
	}
	return x, y, w, h, true
}

// build assembles the frame of buffer b in format f; nil when the buffer
// does not hold a valid frame. Memory a producer could truncate under us
// (an unsealed memfd) is copied first, so that the consumer never reads
// memory that can fault; so are xRGB/xBGR, swizzled to BGRA.
func (fb *frameBuilder) build(b *buffer, f *videoFormat) *ptypes.RawFrame {
	if b.hdrOff >= 0 && b.region.mem.ok(b.hdrOff, metaHeaderSize) {
		if b.region.mem.load32(b.hdrOff)&(1<<1) != 0 { // SPA_META_HEADER_FLAG_CORRUPTED
			fb.skipped++
			return nil
		}
	}
	pl, ok := planes(b, f)
	if !ok {
		fb.skipped++
		return nil
	}
	pix := pixOf(f.spa)
	w, h := f.width, f.height
	x0, y0 := 0, 0
	if cx, cy, cw, ch, ok := crop(b, f); ok {
		x0, y0, w, h = cx, cy, cw, ch
	}
	fr := &fb.frame
	*fr = ptypes.RawFrame{Format: ptypes.VideoFormat{Width: w, Height: h, FPS: f.ptypesFormat().FPS, Pix: pix}}
	sealed := true
	for i := range b.datas {
		if b.datas[i].mem != nil && !b.datas[i].sealed {
			sealed = false
		}
	}
	for i := 0; i < pix.Planes(); i++ {
		p := pl[i]
		// Offset of the crop origin in plane i.
		xb, yr := x0, y0
		switch {
		case i > 0 && (pix == ptypes.PixI420):
			xb, yr = x0/2, y0/2
		case i > 0 && pix == ptypes.PixNV12:
			xb, yr = x0, y0/2 // interleaved UV: x0 is even, 2 bytes per pair
		}
		bpp := 1
		switch pix {
		case ptypes.PixBGRA, ptypes.PixRGBA:
			bpp = 4
		case ptypes.PixRGB24:
			bpp = 3
		case ptypes.PixYUY2, ptypes.PixUYVY:
			bpp = 2
		}
		start := yr*p.stride + xb*bpp
		if start < 0 || start > len(p.mem) {
			fb.skipped++
			return nil
		}
		rows := pix.PlaneRows(i, h)
		ms := pix.MinStride(i, w)
		need := p.stride*(rows-1) + ms
		if p.stride < ms || need > len(p.mem)-start {
			fb.skipped++
			return nil
		}
		fr.Planes[i] = p.mem[start : start+need]
		fr.Strides[i] = p.stride
	}
	if f.spa == spaXRGB || f.spa == spaXBGR {
		fb.swizzle(fr, f.spa == spaXRGB)
	} else if !sealed {
		for i := 0; i < pix.Planes(); i++ {
			fb.scratch[i] = append(fb.scratch[i][:0], fr.Planes[i]...)
			fr.Planes[i] = fb.scratch[i]
		}
	}
	if fr.Validate() != nil {
		fb.skipped++
		return nil
	}
	return fr
}

// swizzle converts xRGB (bytes X R G B) or xBGR (X B G R) to BGRA into
// scratch.
func (fb *frameBuilder) swizzle(fr *ptypes.RawFrame, xrgb bool) {
	w, h, st := fr.Format.Width, fr.Format.Height, fr.Strides[0]
	src := fr.Planes[0]
	out := fb.scratch[0][:0]
	if cap(out) < w*4*h {
		out = make([]byte, 0, w*4*h)
	}
	out = out[:w*4*h]
	for y := 0; y < h; y++ {
		s := src[y*st : y*st+w*4]
		d := out[y*w*4 : (y+1)*w*4]
		for x := 0; x < w*4; x += 4 {
			if xrgb {
				d[x], d[x+1], d[x+2], d[x+3] = s[x+3], s[x+2], s[x+1], 0xff
			} else {
				d[x], d[x+1], d[x+2], d[x+3] = s[x+1], s[x+2], s[x+3], 0xff
			}
		}
	}
	fb.scratch[0] = out
	fr.Planes[0], fr.Strides[0] = out, w*4
}
