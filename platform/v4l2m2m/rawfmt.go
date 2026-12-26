//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// rawKind describes a supported raw 4:2:0 8-bit format.
type rawKind struct {
	fourcc  uint32
	memPl   int  // memory planes (1 = contiguous)
	semi    bool // interleaved chroma (NV12 family)
	swapUV  bool // V before U (NV21, YV12)
	needsMP bool // only usable with the multi-planar API
}

// rawKinds in order of preference (decoder capture and encoder input).
var rawKinds = []rawKind{
	{fourcc: pixNV12, memPl: 1, semi: true},
	{fourcc: pixYUV420, memPl: 1},
	{fourcc: pixNV12M, memPl: 2, semi: true, needsMP: true},
	{fourcc: pixYUV420M, memPl: 3, needsMP: true},
	{fourcc: pixNV21, memPl: 1, semi: true, swapUV: true},
	{fourcc: pixNV21M, memPl: 2, semi: true, swapUV: true, needsMP: true},
	{fourcc: pixYVU420, memPl: 1, swapUV: true},
	{fourcc: pixYVU420M, memPl: 3, swapUV: true, needsMP: true},
}

func rawKindOf(f uint32, mplane bool) (rawKind, bool) {
	for _, k := range rawKinds {
		if k.fourcc == f && (mplane || !k.needsMP) {
			return k, true
		}
	}
	return rawKind{}, false
}

// rawLayout is a validated raw buffer format.
type rawLayout struct {
	kind          rawKind
	width, height int    // buffer size (G_FMT)
	bpl           [3]int // bytes per line of the Y, chroma (U or UV) and V planes
	sizeimage     [3]int // per memory plane, as reported
	vis           v4l2Rect
	color         media.ColorInfo
}

// limits are frame size limits.
type limits struct{ w, h, pix int }

func (l limits) withDefaults() limits {
	if l.w <= 0 || l.w > media.MaxVideoWidth {
		l.w = media.MaxVideoWidth
	}
	if l.h <= 0 || l.h > media.MaxVideoHeight {
		l.h = media.MaxVideoHeight
	}
	if l.pix <= 0 || l.pix > media.MaxVideoPixels {
		l.pix = media.MaxVideoPixels
	}
	return l
}

func (l limits) ok(w, h int) bool {
	return w > 0 && h > 0 && w <= l.w && h <= l.h && int64(w)*int64(h) <= int64(l.pix)
}

// parseRaw validates a raw format returned by G_FMT / S_FMT.
func parseRaw(f *v4l2Format, mplane bool, lim limits) (rawLayout, error) {
	var l rawLayout
	var fourccV uint32
	if mplane {
		p := f.pixMp()
		fourccV = p.Pixelformat
		l.width, l.height = int(p.Width), int(p.Height)
		k, ok := rawKindOf(fourccV, true)
		if !ok {
			return l, errUnsupportedRaw(fourccV)
		}
		if int(p.NumPlanes) != k.memPl {
			return l, devErrf("format %s has %d planes, want %d", fourccString(fourccV), p.NumPlanes, k.memPl)
		}
		l.kind = k
		for i := 0; i < k.memPl; i++ {
			l.bpl[i] = int(p.PlaneFmt[i].Bytesperline)
			l.sizeimage[i] = int(p.PlaneFmt[i].Sizeimage)
		}
		l.color = v4l2ColorInfo(p.Colorspace, uint32(p.YcbcrEnc), uint32(p.Quantization), uint32(p.XferFunc))
	} else {
		p := f.pix()
		fourccV = p.Pixelformat
		l.width, l.height = int(p.Width), int(p.Height)
		k, ok := rawKindOf(fourccV, false)
		if !ok {
			return l, errUnsupportedRaw(fourccV)
		}
		l.kind = k
		l.bpl[0] = int(p.Bytesperline)
		l.sizeimage[0] = int(p.Sizeimage)
		l.color = v4l2ColorInfo(p.Colorspace, p.YcbcrEnc, p.Quantization, p.XferFunc)
	}
	if !lim.ok(l.width, l.height) {
		return l, devErrf("raw format size %dx%d out of limits", l.width, l.height)
	}
	if l.kind.memPl == 1 {
		// Contiguous formats: chroma strides follow from the luma stride.
		if l.kind.semi {
			l.bpl[1] = l.bpl[0]
		} else {
			l.bpl[1], l.bpl[2] = l.bpl[0]/2, l.bpl[0]/2
		}
	} else if l.kind.semi {
		l.bpl[2] = 0
	}
	cw := (l.width + 1) / 2
	if l.bpl[0] < l.width || l.bpl[0] > maxStride {
		return l, devErrf("luma bytesperline %d for width %d", l.bpl[0], l.width)
	}
	if l.kind.semi {
		if l.bpl[1] < 2*cw || l.bpl[1] > maxStride {
			return l, devErrf("chroma bytesperline %d for width %d", l.bpl[1], l.width)
		}
	} else if l.bpl[1] < cw || l.bpl[2] < cw || l.bpl[1] > maxStride || l.bpl[2] > maxStride {
		return l, devErrf("chroma bytesperline %d/%d for width %d", l.bpl[1], l.bpl[2], l.width)
	}
	for i := 0; i < l.kind.memPl; i++ {
		if l.sizeimage[i] < 0 || l.sizeimage[i] > maxPlaneLen {
			return l, devErrf("sizeimage %d", l.sizeimage[i])
		}
	}
	l.vis = v4l2Rect{Width: uint32(l.width), Height: uint32(l.height)}
	return l, nil
}

func errUnsupportedRaw(f uint32) error {
	return video.Unsupportedf("v4l2m2m: raw format %s", fourccString(f))
}

// setVisible applies a selection rectangle when it lies inside the
// buffer (otherwise the whole buffer stays visible).
func (l *rawLayout) setVisible(r v4l2Rect) bool {
	if r.Left < 0 || r.Top < 0 || r.Width == 0 || r.Height == 0 ||
		int64(r.Left)+int64(r.Width) > int64(l.width) || int64(r.Top)+int64(r.Height) > int64(l.height) {
		return false
	}
	r.Left &^= 1 // chroma sits on even positions
	r.Top &^= 1
	l.vis = r
	return true
}

// planeLayout returns the memory plane index, offset and length of color
// plane c (0 = Y, 1 = U or UV, 2 = V) for a buffer of the layout's size.
func (l *rawLayout) planeLayout(c int) (mem, off, n int) {
	ch := (l.height + 1) / 2
	ySize := l.bpl[0] * l.height
	if l.kind.memPl > 1 {
		if c == 0 {
			return 0, 0, ySize
		}
		return c, 0, l.bpl[c] * ch
	}
	switch c {
	case 0:
		return 0, 0, ySize
	case 1:
		return 0, ySize, l.bpl[1] * ch
	}
	return 0, ySize + l.bpl[1]*ch, l.bpl[2] * ch
}

// minPlaneBytes returns the bytes memory plane p must hold.
func (l *rawLayout) minPlaneBytes(p int) int {
	n := 0
	for c := 0; c < 3; c++ {
		if c == 2 && l.kind.semi {
			break
		}
		mem, off, sz := l.planeLayout(c)
		if mem == p {
			n = max(n, off+sz)
		}
	}
	return n
}

// colorPlane returns color plane c of a buffer (nil when too short).
func (l *rawLayout) colorPlane(data [maxPlanes][]byte, c int) []byte {
	mem, off, n := l.planeLayout(c)
	b := data[mem]
	if off < 0 || n < 0 || off+n > len(b) {
		return nil
	}
	return b[off : off+n : off+n]
}

// toFrame converts a decoded buffer's visible rectangle into a new I420
// frame.
func (l *rawLayout) toFrame(data [maxPlanes][]byte) (*video.Frame, error) {
	y := l.colorPlane(data, 0)
	c1 := l.colorPlane(data, 1)
	var c2 []byte
	if !l.kind.semi {
		c2 = l.colorPlane(data, 2)
		if c2 == nil {
			return nil, devErrf("decoded buffer too short")
		}
	}
	if y == nil || c1 == nil {
		return nil, devErrf("decoded buffer too short")
	}
	x0, y0 := int(l.vis.Left), int(l.vis.Top)
	w, h := int(l.vis.Width), int(l.vis.Height)
	img := &video.RawImage{Width: w, Height: h}
	img.Planes[0] = y[y0*l.bpl[0]+x0:]
	img.Strides[0] = l.bpl[0]
	if l.kind.semi {
		img.Format = video.PixNV12
		if l.kind.swapUV {
			img.Format = video.PixNV21
		}
		img.Planes[1] = c1[(y0/2)*l.bpl[1]+x0:]
		img.Strides[1] = l.bpl[1]
	} else {
		img.Format = video.PixI420
		u, v := c1, c2
		ub, vb := l.bpl[1], l.bpl[2]
		if l.kind.swapUV {
			u, v, ub, vb = v, u, vb, ub
		}
		img.Planes[1] = u[(y0/2)*ub+x0/2:]
		img.Planes[2] = v[(y0/2)*vb+x0/2:]
		img.Strides[1], img.Strides[2] = ub, vb
	}
	f, err := hw.NewFrame(w, h, 0)
	if err != nil {
		return nil, err
	}
	if err := video.ConvertToI420(f, img); err != nil {
		f.Release()
		return nil, err
	}
	f.Color = l.color
	return f, nil
}

// v4l2ColorInfo maps V4L2 CAPTURE format colour fields to ISO/IEC 23091-4
// (H.273) ColorInfo. When the driver reports no colour metadata (all
// DEFAULT or unrecognised), the zero ColorInfo is returned so the hw
// wrapper can apply bitstream VUI or container metadata instead.
func v4l2ColorInfo(cs, ycbcr, quant, xfer uint32) media.ColorInfo {
	var ci media.ColorInfo
	knownCS := true
	switch cs {
	case v4l2ColorspaceSMPTE170M:
		ci.Primaries = 6
	case v4l2ColorspaceSMPTE240M:
		ci.Primaries = 7
	case v4l2ColorspaceRec709, v4l2ColorspaceSRGB, v4l2ColorspaceJPEG:
		ci.Primaries = 1
	case v4l2Colorspace470SystemM:
		ci.Primaries = 4
	case v4l2Colorspace470SystemBG:
		ci.Primaries = 5
	case v4l2ColorspaceBT2020:
		ci.Primaries = 9
	case v4l2ColorspaceDCIP3:
		ci.Primaries = 11
	case v4l2ColorspaceOPRGB, v4l2ColorspaceRaw:
		ci.Primaries = 2
	default:
		knownCS = false
	}
	if ycbcr == v4l2YcbcrEncDefault && knownCS {
		switch cs {
		case v4l2ColorspaceRec709, v4l2ColorspaceDCIP3:
			ycbcr = v4l2YcbcrEnc709
		case v4l2ColorspaceBT2020:
			ycbcr = v4l2YcbcrEncBT2020
		case v4l2ColorspaceSMPTE240M:
			ycbcr = v4l2YcbcrEncSMPTE240M
		default:
			ycbcr = v4l2YcbcrEnc601
		}
	}
	switch ycbcr {
	case v4l2YcbcrEnc601, v4l2YcbcrEncXV601, v4l2YcbcrEncSYCC:
		ci.Matrix = media.MatrixBT601
	case v4l2YcbcrEnc709, v4l2YcbcrEncXV709:
		ci.Matrix = media.MatrixBT709
	case v4l2YcbcrEncBT2020:
		ci.Matrix = media.MatrixBT2020NCL
	case v4l2YcbcrEncBT2020ConstLum:
		ci.Matrix = media.MatrixBT2020CL
	case v4l2YcbcrEncSMPTE240M:
		ci.Matrix = media.MatrixSMPTE240
	}
	if xfer == v4l2XferFuncDefault && knownCS {
		switch cs {
		case v4l2ColorspaceOPRGB:
			xfer = v4l2XferFuncOPRGB
		case v4l2ColorspaceSMPTE240M:
			xfer = v4l2XferFuncSMPTE240M
		case v4l2ColorspaceDCIP3:
			xfer = v4l2XferFuncDCIP3
		case v4l2ColorspaceRaw:
			xfer = v4l2XferFuncNone
		case v4l2ColorspaceSRGB, v4l2ColorspaceJPEG:
			xfer = v4l2XferFuncSRGB
		default:
			xfer = v4l2XferFunc709
		}
	}
	switch xfer {
	case v4l2XferFunc709:
		ci.Transfer = 1
	case v4l2XferFuncSRGB:
		ci.Transfer = 13
	case v4l2XferFuncSMPTE240M:
		ci.Transfer = 7
	case v4l2XferFuncNone:
		ci.Transfer = 8
	case v4l2XferFuncDCIP3:
		ci.Transfer = 17
	case v4l2XferFuncSMPTE2084:
		ci.Transfer = 16
	case v4l2XferFuncOPRGB:
		ci.Transfer = 2
	}
	switch quant {
	case v4l2QuantizationFullRange:
		ci.FullRange = true
	case v4l2QuantizationLimRange:
		ci.FullRange = false
	case v4l2QuantizationDefault:
		ci.FullRange = cs == v4l2ColorspaceJPEG
	}
	if ci.Matrix == 0 && ci.Primaries == 0 && ci.Transfer == 0 && !ci.FullRange {
		return media.ColorInfo{}
	}
	if ci.Matrix == 0 {
		ci.Matrix = media.MatrixUnspecified
	}
	if ci.Primaries == 0 {
		ci.Primaries = 2
	}
	if ci.Transfer == 0 {
		ci.Transfer = 2
	}
	return ci
}

// fromFrame writes an I420 frame (validated by video.CheckI420) into an
// encoder input buffer and returns the bytes used per memory plane.
// Padding rows and columns are filled by edge replication.
func (l *rawLayout) fromFrame(f *video.Frame, data [maxPlanes][]byte) ([]int, error) {
	w, h := f.Width, f.Height
	if w > l.width || h > l.height {
		return nil, devErrf("frame %dx%d larger than the input format %dx%d", w, h, l.width, l.height)
	}
	var planes [3][]byte
	for c := 0; c < 3; c++ {
		if c == 2 && l.kind.semi {
			break
		}
		if planes[c] = l.colorPlane(data, c); planes[c] == nil {
			return nil, devErrf("input buffer too short")
		}
	}
	cw, ch := (w+1)/2, (h+1)/2
	bw, bh := l.width, l.height
	bcw, bch := (bw+1)/2, (bh+1)/2
	// Luma.
	for r := 0; r < bh; r++ {
		src := f.Y[min(r, h-1)*f.YStride:][:w]
		dst := planes[0][r*l.bpl[0]:][:bw]
		copy(dst, src)
		fill(dst[w:], src[w-1])
	}
	u, v := f.U, f.V
	if l.kind.swapUV {
		u, v = v, u
	}
	for r := 0; r < bch; r++ {
		sr := min(r, ch-1) * f.UVStride
		su, sv := u[sr:][:cw], v[sr:][:cw]
		if l.kind.semi {
			dst := planes[1][r*l.bpl[1]:][:2*bcw]
			for i := 0; i < bcw; i++ {
				j := min(i, cw-1)
				dst[2*i], dst[2*i+1] = su[j], sv[j]
			}
		} else {
			du := planes[1][r*l.bpl[1]:][:bcw]
			dv := planes[2][r*l.bpl[2]:][:bcw]
			copy(du, su)
			fill(du[cw:], su[cw-1])
			copy(dv, sv)
			fill(dv[cw:], sv[cw-1])
		}
	}
	used := make([]int, l.kind.memPl)
	for p := range used {
		used[p] = l.minPlaneBytes(p)
	}
	return used, nil
}

func fill(b []byte, v byte) {
	for i := range b {
		b[i] = v
	}
}
