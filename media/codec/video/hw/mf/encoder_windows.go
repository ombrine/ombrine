//go:build windows

package mf

import (
	"bytes"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

const (
	profileH264ConstrainedBase = 256
	profileH264Base            = 66
	rateControlCBR             = 0
	rateControlLowDelayVBR     = 4 // eAVEncCommonRateControlMode_LowDelayVBR (Windows 8+)
)

// encoder drives the Microsoft H.264 encoder MFT (software) synchronously.
type encoder struct {
	w        *worker
	t        com
	api      com // ICodecAPI
	cfg      video.EncoderConfig
	info     outputStreamInfo
	seqHdr   []byte
	inBuf    []byte
	out      video.EncodedFrame
	data     []byte
	frameDur time.Duration
	open     bool
	pending  []time.Duration // input PTS not yet returned, oldest first
	apiErrs  []string        // failed ICodecAPI settings (diagnostics)
}

// outputPTS maps an output sample time to an input PTS. Encoders that
// delay frames return them later; their sample time is trusted only when
// it names a pending input (some MFTs return unrelated times), otherwise
// the oldest pending input is used.
func (e *encoder) outputPTS(t time.Duration, ok bool) time.Duration {
	if len(e.pending) == 0 {
		return t
	}
	i := 0
	if ok {
		for j, p := range e.pending {
			if p == t {
				i = j
				break
			}
		}
	}
	p := e.pending[i]
	e.pending = append(e.pending[:i], e.pending[i+1:]...)
	return p
}

func newEncoder(c hw.Capability) (*encoder, error) {
	w, err := newWorker()
	if err != nil {
		return nil, err
	}
	return &encoder{w: w}, nil
}

func (e *encoder) Configure(c video.EncoderConfig) error {
	if c.FPS <= 0 {
		c.FPS = 30
	}
	if c.StartBitrate <= 0 {
		c.StartBitrate = c.Width * c.Height * 3 // ~2.7 Mb/s at 720p
		if c.MaxBitrate > 0 && c.StartBitrate > c.MaxBitrate {
			c.StartBitrate = c.MaxBitrate
		}
	}
	e.cfg = c
	e.frameDur = time.Duration(float64(time.Second) / c.FPS)
	err := e.w.do(callTimeout, func() error {
		e.closeMFT()
		e.pending = e.pending[:0]
		return e.openMFT()
	})
	if err != nil {
		return fmt.Errorf("%w: mf encoder: %v", video.ErrUnsupported, err)
	}
	return nil
}

func (e *encoder) openMFT() error {
	if err := startup(); err != nil {
		return err
	}
	t, err := coCreate(&CLSID_MSH264EncoderMFT, &IID_IMFTransform)
	if err != nil {
		return err
	}
	e.t = t
	c := e.cfg
	// Encoder properties go before the media types: the Microsoft
	// encoder ignores latency, GOP and rate control changes later.
	if api, err := t.queryInterface(&IID_ICodecAPI); err == nil {
		e.api = api
		e.setValue(&CODECAPI_AVLowLatencyMode, variantBool(true))
		if e.setValue(&CODECAPI_AVEncCommonRateControlMode, variantUI4(rateControlLowDelayVBR)) != nil {
			e.setValue(&CODECAPI_AVEncCommonRateControlMode, variantUI4(rateControlCBR))
		}
		e.setValue(&CODECAPI_AVEncCommonMeanBitRate, variantUI4(uint32(c.StartBitrate)))
		e.setValue(&CODECAPI_AVEncMPVDefaultBPictureCount, variantUI4(0))
		e.setValue(&CODECAPI_AVEncMPVGOPSize, variantUI4(uint32(c.FPS*60))) // key frames on demand; one a minute at most
		if c.MaxNALSize > 0 {
			// Slices bounded in bits (mode 1), with headroom for slice
			// headers and emulation prevention bytes. normalize in the
			// hw package checks the result.
			if err := e.setValue(&CODECAPI_AVEncSliceControlMode, variantUI4(1)); err != nil {
				return fmt.Errorf("slice size control: %w", err)
			}
			if err := e.setValue(&CODECAPI_AVEncSliceControlSize, variantUI4(uint32(c.MaxNALSize*8*7/8))); err != nil {
				return fmt.Errorf("slice size: %w", err)
			}
		}
		if c.TemporalLayers > 1 {
			if err := e.setValue(&CODECAPI_AVEncVideoTemporalLayerCount, variantUI4(uint32(c.TemporalLayers))); err != nil {
				return fmt.Errorf("temporal layers: %w", err)
			}
		}
	} else if c.TemporalLayers > 1 || c.MaxNALSize > 0 {
		return errors.New("no ICodecAPI for temporal layers or slice size control")
	}
	fps := uint64(c.FPS*1000 + 0.5)
	out, err := newMediaType()
	if err != nil {
		return err
	}
	defer out.release()
	out.setGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)
	out.setGUID(&MF_MT_SUBTYPE, &MFVideoFormat_H264)
	out.setUINT32(&MF_MT_AVG_BITRATE, uint32(c.StartBitrate))
	out.setUINT64(&MF_MT_FRAME_RATE, fps<<32|1000)
	out.setUINT64(&MF_MT_FRAME_SIZE, uint64(c.Width)<<32|uint64(c.Height))
	out.setUINT32(&MF_MT_INTERLACE_MODE, interlaceProgressive)
	out.setUINT64(&MF_MT_PIXEL_ASPECT_RATIO, 1<<32|1)
	// Constrained Baseline where supported, else Baseline (which the MS
	// encoder writes as constrained-compatible: no FMO/ASO/redundant
	// slices).
	if err := out.setUINT32(&MF_MT_MPEG2_PROFILE, profileH264ConstrainedBase); err != nil {
		return err
	}
	if err := hr(t.call(16, 0, uintptr(out), 0)); err != nil {
		out.setUINT32(&MF_MT_MPEG2_PROFILE, profileH264Base)
		if err := hr(t.call(16, 0, uintptr(out), 0)); err != nil {
			return fmt.Errorf("SetOutputType: %w", err)
		}
	}
	in, err := newMediaType()
	if err != nil {
		return err
	}
	defer in.release()
	in.setGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)
	in.setGUID(&MF_MT_SUBTYPE, &MFVideoFormat_I420)
	in.setUINT64(&MF_MT_FRAME_RATE, fps<<32|1000)
	in.setUINT64(&MF_MT_FRAME_SIZE, uint64(c.Width)<<32|uint64(c.Height))
	in.setUINT32(&MF_MT_INTERLACE_MODE, interlaceProgressive)
	in.setUINT64(&MF_MT_PIXEL_ASPECT_RATIO, 1<<32|1)
	if err := hr(t.call(15, 0, uintptr(in), 0)); err != nil {
		in.setGUID(&MF_MT_SUBTYPE, &MFVideoFormat_IYUV)
		if err := hr(t.call(15, 0, uintptr(in), 0)); err != nil {
			return fmt.Errorf("SetInputType: %w", err)
		}
	}
	if b, err := e.outputType(); err == nil {
		e.seqHdr = b
	}
	e.info, _ = t.outputInfo()
	t.message(msgBeginStreaming, 0)
	t.message(msgStartOfStream, 0)
	e.open = true
	return nil
}

func (e *encoder) outputType() ([]byte, error) {
	var mt com
	if err := hr(e.t.call(18, 0, uintptr(unsafe.Pointer(&mt)))); err != nil {
		return nil, err
	}
	defer mt.release()
	return mt.getBlob(&MF_MT_MPEG_SEQUENCE_HEADER, 4096)
}

func (e *encoder) setValue(key *guid, v variant) error {
	if e.api == 0 {
		return errors.New("no ICodecAPI")
	}
	err := hr(e.api.call(9, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v))))
	if err != nil && len(e.apiErrs) < 16 {
		e.apiErrs = append(e.apiErrs, fmt.Sprintf("%08x: %v", key.Data1, err))
	}
	return err
}

func (e *encoder) closeMFT() {
	if e.t != 0 {
		e.t.message(msgEndOfStream, 0)
		e.t.message(msgEndStreaming, 0)
	}
	e.api.release()
	e.t.release()
	e.api, e.t, e.open = 0, 0, false
}

func (e *encoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	var got bool
	err := e.w.do(callTimeout, func() error {
		if !e.open {
			return errors.New("encoder not configured")
		}
		var err error
		got, err = e.encode(f, forceKey)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: mf encoder: %v", video.ErrCorrupt, err)
	}
	if !got {
		return nil, nil
	}
	return &e.out, nil
}

func (e *encoder) encode(f *video.Frame, forceKey bool) (bool, error) {
	w, h := e.cfg.Width, e.cfg.Height
	cw, ch := w/2, h/2
	n := w*h + 2*cw*ch
	if cap(e.inBuf) < n {
		e.inBuf = make([]byte, n)
	}
	b := e.inBuf[:n]
	for r := 0; r < h; r++ {
		copy(b[r*w:r*w+w], f.Y[r*f.YStride:])
	}
	for r := 0; r < ch; r++ {
		copy(b[w*h+r*cw:w*h+r*cw+cw], f.U[r*f.UVStride:])
		copy(b[w*h+cw*ch+r*cw:w*h+cw*ch+r*cw+cw], f.V[r*f.UVStride:])
	}
	s, err := sampleFromBytes(b, f.PTS, e.frameDur)
	if err != nil {
		return false, err
	}
	defer s.release()
	if forceKey {
		e.setValue(&CODECAPI_AVEncVideoForceKeyFrame, variantUI4(1))
	}
	if err := hr(e.t.call(24, 0, uintptr(s), 0)); err != nil {
		return false, fmt.Errorf("ProcessInput: %w", err)
	}
	e.data = e.data[:0]
	key := false
	got := false
	if len(e.pending) >= 256 {
		e.pending = e.pending[1:]
	}
	e.pending = append(e.pending, f.PTS)
	pts := f.PTS
	for i := 0; i < maxOutputPerInput; i++ {
		var ob outputDataBuffer
		provides := e.info.flags&(outProvidesSamples|outCanProvideSamples) != 0
		var own com
		if !provides {
			size := int(e.info.size)
			if size <= 0 {
				size = n
			}
			buf, err := newMemoryBuffer(size)
			if err != nil {
				return false, err
			}
			own, err = newSample()
			if err != nil {
				buf.release()
				return false, err
			}
			own.call(42, uintptr(buf))
			buf.release()
			ob.sample = own
		}
		var status uint32
		err := hr(e.t.call(25, 0, 1, uintptr(unsafe.Pointer(&ob)), uintptr(unsafe.Pointer(&status))))
		if ob.events != 0 {
			ob.events.release()
		}
		if err != nil {
			if own != 0 {
				own.release()
			}
			if isHR(err, mfETransformNeedMoreInput) {
				break
			}
			if isHR(err, mfETransformStreamChange) {
				continue
			}
			return false, fmt.Errorf("ProcessOutput: %w", err)
		}
		if ob.sample != 0 {
			if v, err := ob.sample.getUINT32(&MFSampleExtension_CleanPoint); err == nil && v != 0 {
				key = true
			}
			if !got {
				t, ok := sampleTimeOK(ob.sample)
				pts = e.outputPTS(t, ok)
			}
			if l, err := lockSample(ob.sample, 0); err == nil {
				if len(e.data)+len(l.data) > 64<<20 {
					l.unlock()
					return false, errors.New("encoder output too large")
				}
				e.data = append(e.data, l.data[l.scan0:]...)
				l.unlock()
				got = true
			}
			if provides {
				ob.sample.release()
			} else {
				own.release()
			}
		}
	}
	if !got {
		return false, nil
	}
	// Make IDRs self-contained: the sequence header (SPS/PPS) from the
	// output type when the encoder did not repeat it in band.
	if key && len(e.seqHdr) > 0 && !bytes.Contains(e.data[:min(len(e.data), 64)], []byte{0, 0, 1, 0x67}) {
		e.data = append(append([]byte(nil), e.seqHdr...), e.data...)
	}
	e.out = video.EncodedFrame{Data: e.data, Key: key, PTS: pts, Width: e.cfg.Width, Height: e.cfg.Height}
	return true, nil
}

func (e *encoder) SetRates(bitrate int, fps float64) {
	if bitrate <= 0 {
		return
	}
	e.w.do(callTimeout, func() error {
		return e.setValue(&CODECAPI_AVEncCommonMeanBitRate, variantUI4(uint32(bitrate)))
	})
}

func (e *encoder) Close() {
	if e.w == nil {
		return
	}
	e.w.do(callTimeout, func() error { e.closeMFT(); return nil })
	e.w.close()
	e.w = nil
}
