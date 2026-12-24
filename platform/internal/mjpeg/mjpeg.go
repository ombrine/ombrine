// Package mjpeg decodes the JPEG frames of MJPEG cameras (V4L2, Media
// Foundation) into I420.
//
// Many USB (UVC) cameras send JPEG frames without a DHT segment: the
// AVI1/MJPEG convention is that the standard Huffman tables of ITU T.81
// Annex K.3 apply. InjectDHT inserts them. Frames are untrusted device
// output: Scan walks the marker structure in bounded linear time and
// rejects everything but 8-bit baseline/extended-sequential Huffman JPEG
// with at most MaxScans scans, so a decode costs at most a few passes over
// a frame of the negotiated size. The common camera variants are decoded
// by a fast path straight into I420 (fast.go); others use the standard
// library's image/jpeg (pure Go). Both give the same image up to IDCT
// rounding (at most a level or two per sample).
package mjpeg

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
)

// Limits.
const (
	MaxPixels   = 4096 * 2304 // largest decoded frame (width*height)
	MaxScans    = 4           // SOS segments per frame (cameras send 1)
	maxSegments = 1024        // marker segments before the first SOS
)

// Errors returned by Scan and DecodeI420.
var (
	ErrFormat      = errors.New("mjpeg: malformed or truncated JPEG")
	ErrUnsupported = errors.New("mjpeg: unsupported JPEG variant")
	ErrSize        = errors.New("mjpeg: frame size differs from the negotiated size")
)

// Info describes a frame's marker structure.
type Info struct {
	Width, Height int
	Components    int  // 1 (grey) or 3 (YCbCr)
	HasDHT        bool // a DHT segment precedes the first scan
	Scans         int
	End           int // offset just past EOI
}

// Scan walks the markers of a JPEG frame: SOI, segments, entropy-coded
// scans, EOI. It requires one SOF0/SOF1 with 8-bit samples and 1 or 3
// components before the first SOS, at most MaxScans scans and an EOI.
func Scan(b []byte) (Info, error) {
	var in Info
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return in, ErrFormat
	}
	pos, segs, sof := 2, 0, false
	for {
		if pos+1 >= len(b) {
			return in, ErrFormat // no EOI
		}
		if b[pos] != 0xFF {
			return in, ErrFormat
		}
		m := b[pos+1]
		if m == 0xFF { // fill byte
			pos++
			continue
		}
		switch {
		case m == 0xD9: // EOI
			if in.Scans == 0 {
				return in, ErrFormat
			}
			in.End = pos + 2
			return in, nil
		case m == 0xD8 || m == 0x00:
			return in, ErrFormat
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7): // TEM, stray RSTn: no length
			pos += 2
			continue
		}
		if pos+4 > len(b) {
			return in, ErrFormat
		}
		segs++
		if segs > maxSegments {
			return in, ErrFormat
		}
		l := int(b[pos+2])<<8 | int(b[pos+3])
		if l < 2 || pos+2+l > len(b) {
			return in, ErrFormat
		}
		seg := b[pos+4 : pos+2+l]
		switch {
		case m == 0xC0 || m == 0xC1: // SOF0, SOF1
			if sof || len(seg) < 6 {
				return in, ErrFormat
			}
			sof = true
			if seg[0] != 8 {
				return in, ErrUnsupported
			}
			in.Height = int(seg[1])<<8 | int(seg[2])
			in.Width = int(seg[3])<<8 | int(seg[4])
			in.Components = int(seg[5])
			if in.Components != 1 && in.Components != 3 {
				return in, ErrUnsupported
			}
			if len(seg) < 6+3*in.Components || in.Width == 0 || in.Height == 0 {
				return in, ErrFormat
			}
		case m >= 0xC2 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC:
			return in, ErrUnsupported // progressive, lossless, arithmetic
		case m == 0xC4:
			if in.Scans == 0 {
				in.HasDHT = true
			}
		case m == 0xDA: // SOS
			if !sof {
				return in, ErrFormat
			}
			in.Scans++
			if in.Scans > MaxScans {
				return in, ErrUnsupported
			}
			// Skip the entropy-coded data up to the next marker that is
			// not a stuffed 0xFF00 or a restart marker.
			p := pos + 2 + l
			for {
				i := bytes.IndexByte(b[p:], 0xFF)
				if i < 0 || p+i+1 >= len(b) {
					return in, ErrFormat
				}
				p += i
				n := b[p+1]
				if n == 0x00 || (n >= 0xD0 && n <= 0xD7) {
					p += 2
					continue
				}
				if n == 0xFF {
					p++
					continue
				}
				break
			}
			pos = p
			continue
		}
		pos += 2 + l
	}
}

// dhtSegment is a DHT marker segment holding the four tables of ITU T.81
// Annex K.3 (Table K.3 to K.6): luminance DC (class 0, id 0),
// luminance AC (1, 0), chrominance DC (0, 1), chrominance AC (1, 1).
var dhtSegment = buildDHT()

type huffSpec struct {
	tc, th byte
	counts [16]byte
	vals   []byte
}

var annexK = []huffSpec{
	{0, 0, [16]byte{0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0},
		[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
	{1, 0, [16]byte{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 0x7d}, []byte{
		0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12, 0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
		0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08, 0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
		0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
		0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
		0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
		0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
		0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
		0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
		0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
		0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
		0xf9, 0xfa}},
	{0, 1, [16]byte{0, 3, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0},
		[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
	{1, 1, [16]byte{0, 2, 1, 2, 4, 4, 3, 4, 7, 5, 4, 4, 0, 1, 2, 0x77}, []byte{
		0x00, 0x01, 0x02, 0x03, 0x11, 0x04, 0x05, 0x21, 0x31, 0x06, 0x12, 0x41, 0x51, 0x07, 0x61, 0x71,
		0x13, 0x22, 0x32, 0x81, 0x08, 0x14, 0x42, 0x91, 0xa1, 0xb1, 0xc1, 0x09, 0x23, 0x33, 0x52, 0xf0,
		0x15, 0x62, 0x72, 0xd1, 0x0a, 0x16, 0x24, 0x34, 0xe1, 0x25, 0xf1, 0x17, 0x18, 0x19, 0x1a, 0x26,
		0x27, 0x28, 0x29, 0x2a, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48,
		0x49, 0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68,
		0x69, 0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87,
		0x88, 0x89, 0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5,
		0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3,
		0xc4, 0xc5, 0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda,
		0xe2, 0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
		0xf9, 0xfa}},
}

func buildDHT() []byte {
	body := []byte{}
	for _, s := range annexK {
		body = append(body, s.tc<<4|s.th)
		body = append(body, s.counts[:]...)
		body = append(body, s.vals...)
	}
	l := len(body) + 2
	return append([]byte{0xFF, 0xC4, byte(l >> 8), byte(l)}, body...)
}

// InjectDHT returns jpeg with the Annex K Huffman tables inserted after
// SOI when it has no DHT segment before its first scan (built in
// scratch[:0] when its capacity suffices, else in a new buffer), or
// jpeg itself when it has one or is not a well-formed frame (Scan
// rejects it later).
func InjectDHT(jpeg, scratch []byte) []byte {
	in, err := Scan(jpeg)
	if err != nil || in.HasDHT {
		return jpeg
	}
	return inject(jpeg[:in.End], scratch)
}

func inject(b, scratch []byte) []byte {
	out := append(scratch[:0], b[:2]...)
	out = append(out, dhtSegment...)
	return append(out, b[2:]...)
}

// Frame is an I420 picture reused across decodes: DecodeI420 grows the
// planes as needed and keeps the injection scratch buffer.
type Frame struct {
	Width, Height int
	Y, U, V       []byte
	YStride       int // = Width
	CStride       int // = (Width+1)/2, also for V
	scratch       []byte
	fd            *fastDec // fast.go state, reused
}

func grow(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

// DecodeI420 decodes one frame that must be w x h into dst. It returns
// ErrSize when the frame's SOF size differs (before any decoding work),
// ErrFormat/ErrUnsupported for corrupt, truncated or unsupported frames,
// and never panics.
func DecodeI420(jpg []byte, w, h int, dst *Frame) (err error) {
	if w <= 0 || h <= 0 || w > 1<<16 || h > 1<<16 || w*h > MaxPixels {
		return ErrSize
	}
	in, err := Scan(jpg)
	if err != nil {
		return err
	}
	if in.Width != w || in.Height != h {
		return ErrSize
	}
	data := jpg[:in.End]
	if !in.HasDHT {
		dst.scratch = inject(data, dst.scratch)
		data = dst.scratch
	}
	defer func() {
		if r := recover(); r != nil { // defence in depth: neither decoder should panic
			err = ErrFormat
		}
	}()
	cw, ch := (w+1)/2, (h+1)/2
	dst.Width, dst.Height, dst.YStride, dst.CStride = w, h, w, cw
	dst.Y = grow(dst.Y, w*h)
	dst.U = grow(dst.U, cw*ch)
	dst.V = grow(dst.V, cw*ch)
	// The fast path (fast.go) handles what cameras send; anything it
	// skips or rejects goes through image/jpeg as before.
	if decodeFast(data, dst) == nil {
		if in.Components == 1 {
			for i := range dst.U {
				dst.U[i], dst.V[i] = 128, 128
			}
		}
		return nil
	}
	return decodeStd(data, dst)
}

// decodeStd decodes with image/jpeg into dst (planes sized for its
// Width x Height).
func decodeStd(data []byte, dst *Frame) error {
	w, h := dst.Width, dst.Height
	m, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return ErrFormat
	}
	if m.Bounds() != image.Rect(0, 0, w, h) {
		return ErrFormat
	}
	switch m := m.(type) {
	case *image.YCbCr:
		return ycbcrToI420(m, dst)
	case *image.Gray:
		for y := 0; y < h; y++ {
			copy(dst.Y[y*w:y*w+w], m.Pix[y*m.Stride:y*m.Stride+w])
		}
		for i := range dst.U {
			dst.U[i], dst.V[i] = 128, 128
		}
		return nil
	}
	return ErrUnsupported
}

// ycbcrToI420 converts any chroma subsampling to 4:2:0: 4:2:0 is copied,
// 4:2:2 (the usual UVC layout) and 4:4:4 are averaged, others are point
// sampled.
func ycbcrToI420(m *image.YCbCr, dst *Frame) error {
	w, h := dst.Width, dst.Height
	cw, ch := dst.CStride, (h+1)/2
	if m.YStride < w || len(m.Y) < m.YStride*(h-1)+w {
		return ErrFormat
	}
	for y := 0; y < h; y++ {
		copy(dst.Y[y*w:y*w+w], m.Y[y*m.YStride:y*m.YStride+w])
	}
	// Source chroma plane size for the ratio (rect starts at 0, 0).
	var scw, sch int
	switch m.SubsampleRatio {
	case image.YCbCrSubsampleRatio420:
		scw, sch = cw, ch
	case image.YCbCrSubsampleRatio422:
		scw, sch = cw, h
	case image.YCbCrSubsampleRatio444:
		scw, sch = w, h
	case image.YCbCrSubsampleRatio440:
		scw, sch = w, ch
	case image.YCbCrSubsampleRatio411:
		scw, sch = (w+3)/4, h
	case image.YCbCrSubsampleRatio410:
		scw, sch = (w+3)/4, ch
	default:
		return ErrUnsupported
	}
	cs := m.CStride
	if cs < scw || len(m.Cb) < cs*(sch-1)+scw || len(m.Cr) < cs*(sch-1)+scw {
		return ErrFormat
	}
	switch m.SubsampleRatio {
	case image.YCbCrSubsampleRatio420:
		for y := 0; y < ch; y++ {
			copy(dst.U[y*cw:y*cw+cw], m.Cb[y*cs:y*cs+cw])
			copy(dst.V[y*cw:y*cw+cw], m.Cr[y*cs:y*cs+cw])
		}
	case image.YCbCrSubsampleRatio422:
		for y := 0; y < ch; y++ {
			r0, r1 := 2*y*cs, min(2*y+1, h-1)*cs
			for x := 0; x < cw; x++ {
				dst.U[y*cw+x] = byte((int(m.Cb[r0+x]) + int(m.Cb[r1+x]) + 1) >> 1)
				dst.V[y*cw+x] = byte((int(m.Cr[r0+x]) + int(m.Cr[r1+x]) + 1) >> 1)
			}
		}
	case image.YCbCrSubsampleRatio444:
		for y := 0; y < ch; y++ {
			r0, r1 := 2*y*cs, min(2*y+1, h-1)*cs
			for x := 0; x < cw; x++ {
				x0, x1 := 2*x, min(2*x+1, w-1)
				dst.U[y*cw+x] = byte((int(m.Cb[r0+x0]) + int(m.Cb[r0+x1]) + int(m.Cb[r1+x0]) + int(m.Cb[r1+x1]) + 2) >> 2)
				dst.V[y*cw+x] = byte((int(m.Cr[r0+x0]) + int(m.Cr[r0+x1]) + int(m.Cr[r1+x0]) + int(m.Cr[r1+x1]) + 2) >> 2)
			}
		}
	default:
		for y := 0; y < ch; y++ {
			for x := 0; x < cw; x++ {
				i := m.COffset(2*x, 2*y)
				if i < 0 || i >= len(m.Cb) || i >= len(m.Cr) {
					return ErrFormat
				}
				dst.U[y*cw+x], dst.V[y*cw+x] = m.Cb[i], m.Cr[i]
			}
		}
	}
	return nil
}
