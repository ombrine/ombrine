package v4l2

import (
	"browser/platform/internal/mjpeg"
	"browser/platform/internal/ptypes"
)

// maxBytesPerLine bounds a driver-reported stride.
const maxBytesPerLine = 1 << 16

// frameFormat is the negotiated (S_FMT result) format, validated.
type frameFormat struct {
	w, h      int
	fourcc    uint32
	bpl       int // bytes per line of plane 0 (0 for MJPEG)
	sizeimage int // driver's buffer size hint (bounded)
	need      int // bytes a raw frame needs (0 for MJPEG)
}

// validateFormat checks what the driver negotiated. It fixes a missing
// or too small bytesperline of raw formats to the minimum (as drivers
// that report 0 mean) and refuses formats the frame path cannot handle.
func validateFormat(p pixFormat) (frameFormat, error) {
	if !validDim(p.Width, p.Height) || fourccPix(p.PixelFormat) == ptypes.PixUnknown {
		return frameFormat{}, ptypes.ErrCaptureFormat
	}
	f := frameFormat{w: int(p.Width), h: int(p.Height), fourcc: p.PixelFormat}
	if p.SizeImage <= maxBufferLen {
		f.sizeimage = int(p.SizeImage)
	}
	if isJPEG(f.fourcc) {
		if f.w*f.h > mjpeg.MaxPixels {
			return frameFormat{}, ptypes.ErrCaptureFormat
		}
		return f, nil
	}
	pix := fourccPix(f.fourcc)
	ms := pix.MinStride(0, f.w)
	if p.BytesPerLine > maxBytesPerLine {
		return frameFormat{}, ptypes.ErrCaptureFormat
	}
	f.bpl = max(int(p.BytesPerLine), ms)
	switch f.fourcc {
	case fccYUYV, fccUYVY:
		f.need = f.bpl * f.h
	case fccNV12, fccNV21:
		f.need = f.bpl*f.h + f.bpl*((f.h+1)/2)
	case fccYU12, fccYV12:
		if f.bpl/2 < pix.MinStride(1, f.w) {
			f.bpl = 2 * pix.MinStride(1, f.w)
		}
		f.need = f.bpl*f.h + 2*(f.bpl/2)*((f.h+1)/2)
	}
	if f.need > maxBufferLen {
		return frameFormat{}, ptypes.ErrCaptureFormat
	}
	return f, nil
}

// frameDecoder turns dequeued buffers into RawFrames. The returned frame
// is reused: valid until the next decode.
type frameDecoder struct {
	f   frameFormat
	out ptypes.VideoFormat // delivered format
	raw ptypes.RawFrame
	jf  mjpeg.Frame
}

func newFrameDecoder(f frameFormat, fps float64) *frameDecoder {
	return &frameDecoder{f: f, out: ptypes.VideoFormat{Width: f.w, Height: f.h, FPS: fps, Pix: deliveredPix(f.fourcc)}}
}

// decode builds the frame of buf[:bytesused]; errFrame means the frame
// is dropped (short, corrupt, wrong size).
func (d *frameDecoder) decode(buf []byte, bytesused uint32) (*ptypes.RawFrame, error) {
	if bytesused == 0 || uint64(bytesused) > uint64(len(buf)) {
		return nil, errFrame
	}
	data := buf[:bytesused]
	f := &d.f
	fr := &d.raw
	*fr = ptypes.RawFrame{Format: d.out}
	if isJPEG(f.fourcc) {
		if err := mjpeg.DecodeI420(data, f.w, f.h, &d.jf); err != nil {
			return nil, errFrame
		}
		fr.Planes = [3][]byte{d.jf.Y, d.jf.U, d.jf.V}
		fr.Strides = [3]int{d.jf.YStride, d.jf.CStride, d.jf.CStride}
	} else {
		if len(data) < f.need {
			return nil, errFrame
		}
		ysize := f.bpl * f.h
		switch f.fourcc {
		case fccYUYV, fccUYVY:
			fr.Planes[0], fr.Strides[0] = data[:f.need], f.bpl
		case fccNV12, fccNV21:
			fr.Planes[0], fr.Strides[0] = data[:ysize], f.bpl
			fr.Planes[1], fr.Strides[1] = data[ysize:f.need], f.bpl
		case fccYU12, fccYV12:
			cs := f.bpl / 2
			csize := cs * ((f.h + 1) / 2)
			u, v := data[ysize:ysize+csize], data[ysize+csize:ysize+2*csize]
			if f.fourcc == fccYV12 {
				u, v = v, u
			}
			fr.Planes = [3][]byte{data[:ysize], u, v}
			fr.Strides = [3]int{f.bpl, cs, cs}
		default:
			return nil, errFrame
		}
	}
	if fr.Validate() != nil {
		return nil, errFrame
	}
	return fr, nil
}

type frameError struct{}

func (frameError) Error() string { return "v4l2: frame dropped" }

var errFrame error = frameError{}
