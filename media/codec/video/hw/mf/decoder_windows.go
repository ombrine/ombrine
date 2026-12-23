//go:build windows

package mf

import (
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// debug ($BROWSER_MF_DEBUG) logs output format negotiation to stderr.
var debug = os.Getenv("BROWSER_MF_DEBUG") != ""

// decoder is a Media Foundation decoder MFT driven synchronously on its
// worker thread.
type decoder struct {
	w          *worker
	t          com // IMFTransform
	dev        *d3dDevice
	hardware   bool
	info       outputStreamInfo
	outSample  com // client-allocated output sample (when the MFT does not provide them)
	outBufSize int

	// Current output format.
	frameW, frameH int // MF_MT_FRAME_SIZE (coded, aligned)
	stride         int
	visX, visY     int // visible rectangle inside the frame
	visW, visH     int
	cfgCrop        [4]int // fallback crop from the SPS: x0, y0, w, h

	out []*video.Frame
	err error
}

func subtypeFor(codec string) (*guid, error) {
	switch codec {
	case media.CodecH264:
		return &MFVideoFormat_H264, nil
	case media.CodecHEVC:
		return &MFVideoFormat_HEVC, nil
	case media.CodecVP9:
		return &MFVideoFormat_VP90, nil
	case media.CodecAV1:
		return &MFVideoFormat_AV1, nil
	}
	return nil, video.ErrUnsupported
}

func newDecoder(c hw.Capability, cfg hw.DecoderConfig) (*decoder, error) {
	sub, err := subtypeFor(cfg.Codec)
	if err != nil {
		return nil, err
	}
	w, err := newWorker()
	if err != nil {
		return nil, err
	}
	d := &decoder{w: w, hardware: c.Accel == hw.AccelHardware}
	if cfg.SPS != nil {
		x0, y0, x1, y1 := cfg.SPS.CropRect()
		d.cfgCrop = [4]int{x0, y0, x1 - x0, y1 - y0}
	} else {
		d.cfgCrop = [4]int{0, 0, cfg.Width, cfg.Height}
	}
	err = w.do(callTimeout, func() error { return d.open(sub, cfg) })
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("%w: mf: %v", video.ErrUnsupported, err)
	}
	return d, nil
}

func (d *decoder) open(sub *guid, cfg hw.DecoderConfig) error {
	if err := startup(); err != nil {
		return err
	}
	var err error
	if cfg.Codec == media.CodecH264 {
		d.t, err = coCreate(&CLSID_MSH264DecoderMFT, &IID_IMFTransform)
	} else {
		d.t, err = firstDecoder(sub)
	}
	if err != nil {
		return err
	}
	var attrs com
	if hr(d.t.call(8, uintptr(unsafe.Pointer(&attrs)))) == nil && attrs != 0 {
		if cfg.LowLatency {
			attrs.setUINT32(&MF_LOW_LATENCY, 1)
		}
		if d.hardware {
			if v, err := attrs.getUINT32(&MF_SA_D3D11_AWARE); err != nil || v == 0 {
				attrs.release()
				return errors.New("decoder is not D3D11 aware")
			}
		}
		attrs.release()
	}
	if d.hardware {
		dev, err := newD3DDevice()
		if err != nil {
			return err
		}
		d.dev = dev
		if err := d.t.message(msgSetD3DManager, uintptr(dev.manager)); err != nil {
			return fmt.Errorf("set D3D manager: %w", err)
		}
	}
	in, err := newMediaType()
	if err != nil {
		return err
	}
	defer in.release()
	in.setGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)
	in.setGUID(&MF_MT_SUBTYPE, sub)
	if cfg.CodedWidth > 0 {
		in.setUINT64(&MF_MT_FRAME_SIZE, uint64(cfg.CodedWidth)<<32|uint64(cfg.CodedHeight))
	} else if cfg.Width > 0 {
		in.setUINT64(&MF_MT_FRAME_SIZE, uint64(cfg.Width)<<32|uint64(cfg.Height))
	}
	in.setUINT32(&MF_MT_INTERLACE_MODE, interlaceProgressive)
	if err := hr(d.t.call(15, 0, uintptr(in), 0)); err != nil {
		return fmt.Errorf("SetInputType: %w", err)
	}
	if err := d.negotiateOutput(); err != nil {
		return err
	}
	d.t.message(msgBeginStreaming, 0)
	d.t.message(msgStartOfStream, 0)
	return nil
}

func firstDecoder(sub *guid) (com, error) {
	in := regType{MFMediaType_Video, *sub}
	list, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, enumSync|enumLocal|enumSortFilter, &in, nil)
	if err != nil {
		return 0, err
	}
	defer releaseAll(list)
	for _, a := range list {
		if t, err := activate(a); err == nil {
			return t, nil
		}
	}
	return 0, errors.New("no decoder MFT")
}

// negotiateOutput selects NV12 and reads the frame geometry.
func (d *decoder) negotiateOutput() error {
	mt, err := d.t.setOutputSubtype(&MFVideoFormat_NV12)
	if err != nil {
		return fmt.Errorf("NV12 output: %w", err)
	}
	defer mt.release()
	size, err := mt.getUINT64(&MF_MT_FRAME_SIZE)
	if err != nil {
		// Before the first sequence header some decoders report no size;
		// it arrives with the stream change.
		size = 0
	}
	d.frameW, d.frameH = int(size>>32), int(uint32(size))
	d.stride = d.frameW
	if s, err := mt.getUINT32(&MF_MT_DEFAULT_STRIDE); err == nil && int32(s) > 0 {
		d.stride = int(int32(s))
	}
	d.visX, d.visY, d.visW, d.visH = d.cfgCrop[0], d.cfgCrop[1], d.cfgCrop[2], d.cfgCrop[3]
	if b, err := mt.getBlob(&MF_MT_MINIMUM_DISPLAY_APERTURE, 64); err == nil && len(b) >= 16 {
		// MFVideoArea: OffsetX {fract uint16; value int16}, OffsetY, Area {cx, cy int32}.
		x := int(int16(uint16(b[2]) | uint16(b[3])<<8))
		y := int(int16(uint16(b[6]) | uint16(b[7])<<8))
		cx := int(int32(uint32(b[8]) | uint32(b[9])<<8 | uint32(b[10])<<16 | uint32(b[11])<<24))
		cy := int(int32(uint32(b[12]) | uint32(b[13])<<8 | uint32(b[14])<<16 | uint32(b[15])<<24))
		switch {
		case cx == d.cfgCrop[2] && cy == d.cfgCrop[3] && d.visX+d.visW <= d.frameW && d.visY+d.visH <= d.frameH:
			// Same size as the validated SPS cropping, inside the full
			// coded frame: keep its offsets (the Microsoft decoder
			// reports a zero offset for left/top cropping). Decoders
			// that already removed the left/top part (Wine) return a
			// smaller frame and fall through to the aperture.
		case x >= 0 && y >= 0 && cx > 0 && cy > 0:
			d.visX, d.visY, d.visW, d.visH = x, y, cx, cy
		}
	}
	if d.frameW > 0 && (d.visX+d.visW > d.frameW || d.visY+d.visH > d.frameH || d.visW <= 0) {
		d.visX, d.visY, d.visW, d.visH = 0, 0, d.frameW, d.frameH
	}
	d.info, err = d.t.outputInfo()
	if err != nil {
		return err
	}
	if debug {
		ap, _ := mt.getBlob(&MF_MT_MINIMUM_DISPLAY_APERTURE, 64)
		fmt.Fprintf(os.Stderr, "mf: output %dx%d stride %d visible (%d,%d) %dx%d aperture %x sps crop %v info %+v\n",
			d.frameW, d.frameH, d.stride, d.visX, d.visY, d.visW, d.visH, ap, d.cfgCrop, d.info)
	}
	if d.outSample != 0 {
		d.outSample.release()
		d.outSample = 0
	}
	return nil
}

// Decode implements hw.Decoder.
func (d *decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	d.out = nil
	err := d.w.do(callTimeout, func() error { return d.decode(au) })
	out := d.out
	d.out = nil
	if err != nil {
		for _, f := range out {
			f.Release()
		}
		if errors.Is(err, errStuck) {
			return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
		return nil, fmt.Errorf("%w: mf: %v", video.ErrCorrupt, err)
	}
	return out, nil
}

func (d *decoder) decode(au *hw.AccessUnit) error {
	if au.H264 != nil && au.H264.SPS != nil {
		// Applies at the next stream change (new sequence).
		x0, y0, x1, y1 := au.H264.SPS.CropRect()
		d.cfgCrop = [4]int{x0, y0, x1 - x0, y1 - y0}
	}
	s, err := sampleFromBytes(au.Data, au.PTS, au.Dur)
	if err != nil {
		return err
	}
	defer s.release()
	if au.Key {
		s.setUINT32(&MFSampleExtension_CleanPoint, 1)
	}
	for try := 0; try < 2; try++ {
		err = hr(d.t.call(24, 0, uintptr(s), 0))
		if err == nil {
			break
		}
		if !isHR(err, mfENotAccepting) {
			return fmt.Errorf("ProcessInput: %w", err)
		}
		if err := d.pull(); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	return d.pull()
}

// pull collects every frame the MFT has ready.
func (d *decoder) pull() error {
	for i := 0; i < maxOutputPerInput; i++ {
		var ob outputDataBuffer
		provides := d.info.flags&(outProvidesSamples|outCanProvideSamples) != 0
		if !provides {
			// A fresh sample per call: the Microsoft decoder fails
			// (E_FAIL) when an output sample is reused.
			if d.outSample != 0 {
				d.outSample.release()
				d.outSample = 0
			}
			size := int(d.info.size)
			if size <= 0 {
				size = d.frameW * d.frameH * 3 / 2
			}
			if size <= 0 || size > 512<<20 {
				return errors.New("output buffer size out of range")
			}
			buf, err := newMemoryBuffer(size)
			if err != nil {
				return err
			}
			s, err := newSample()
			if err != nil {
				buf.release()
				return err
			}
			s.call(42, uintptr(buf))
			buf.release()
			d.outSample, d.outBufSize = s, size
			ob.sample = d.outSample
		}
		var status uint32
		err := hr(d.t.call(25, 0, 1, uintptr(unsafe.Pointer(&ob)), uintptr(unsafe.Pointer(&status))))
		if ob.events != 0 {
			ob.events.release()
		}
		switch {
		case err == nil:
		case isHR(err, mfETransformNeedMoreInput):
			return nil
		case isHR(err, mfETransformStreamChange):
			if err := d.negotiateOutput(); err != nil {
				return err
			}
			continue
		default:
			return fmt.Errorf("ProcessOutput: %w", err)
		}
		if ob.sample == 0 {
			continue
		}
		f, ferr := d.readFrame(ob.sample)
		if provides {
			ob.sample.release()
		}
		if ferr != nil {
			return ferr
		}
		d.out = append(d.out, f)
	}
	return errors.New("decoder produced too many frames for one input")
}

func (d *decoder) readFrame(s com) (*video.Frame, error) {
	if d.frameW <= 0 || d.frameH <= 0 {
		return nil, errors.New("frame size unknown")
	}
	l, err := lockSample(s, d.stride)
	if err != nil {
		return nil, err
	}
	defer l.unlock()
	pitch := l.pitch
	if pitch < d.frameW {
		return nil, errors.New("pitch smaller than the frame")
	}
	// NV12: Y rows of the frame height, then interleaved chroma.
	yEnd := l.scan0 + pitch*d.frameH
	uvEnd := yEnd + pitch*((d.frameH+1)/2)
	if uvEnd > len(l.data) {
		return nil, fmt.Errorf("buffer of %d bytes too small for %dx%d pitch %d", len(l.data), d.frameW, d.frameH, pitch)
	}
	y := l.data[l.scan0+d.visY*pitch+d.visX : yEnd]
	uv := l.data[yEnd+(d.visY/2)*pitch+d.visX&^1 : uvEnd]
	return hw.FrameFromNV12(y, pitch, uv, pitch, d.visW, d.visH, sampleTime(s))
}

// Drain implements hw.Decoder.
func (d *decoder) Drain() []*video.Frame {
	d.out = nil
	d.w.do(callTimeout, func() error {
		if err := d.t.message(msgDrain, 0); err != nil {
			return err
		}
		return d.pull()
	})
	out := d.out
	d.out = nil
	return out
}

// Reset implements hw.Decoder.
func (d *decoder) Reset() {
	d.w.do(callTimeout, func() error { return d.t.message(msgFlush, 0) })
}

// Close implements hw.Decoder.
func (d *decoder) Close() {
	if d.w == nil {
		return
	}
	d.w.do(callTimeout, func() error {
		if d.t != 0 {
			d.t.message(msgEndOfStream, 0)
			d.t.message(msgEndStreaming, 0)
			d.t.release()
			d.t = 0
		}
		if d.outSample != 0 {
			d.outSample.release()
			d.outSample = 0
		}
		if d.dev != nil {
			d.dev.release()
			d.dev = nil
		}
		return nil
	})
	d.w.close()
	d.w = nil
}

var _ = time.Second
