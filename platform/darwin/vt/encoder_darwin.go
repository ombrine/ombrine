//go:build darwin && !ios

package vt

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"
)

// EncoderConfig configures an H.264 compression session.
type EncoderConfig struct {
	Width, Height   int
	FPS             float64
	Bitrate         int // bits per second
	RequireHardware bool
	DisableHardware bool
	// ConstrainedBaseline asks for Constrained Baseline (macOS 12+);
	// otherwise Baseline. Neither has B-frames.
	ConstrainedBaseline bool
	// MaxSliceBytes bounds slices (packetization-mode 0); 0 = no limit.
	MaxSliceBytes int
	LowLatency    bool // low-latency rate control (macOS 11.3+, hardware)
}

// Encoded is one compressed frame: 4-byte length-prefixed NAL units, and
// the SPS/PPS of key frames.
type Encoded struct {
	Data      []byte
	Key       bool
	PTS       time.Duration
	ParamSets [][]byte
}

// Encoder is a VTCompressionSession producing H.264.
type Encoder struct {
	cfg     EncoderConfig
	handle  uintptr
	session uintptr
	hw      bool

	mu     sync.Mutex
	out    []Encoded
	err    error
	closed bool
}

// NewEncoder creates an H.264 compression session.
func NewEncoder(c EncoderConfig) (*Encoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	if c.Width <= 0 || c.Height <= 0 || c.Width > 8192 || c.Height > 8192 || c.Width&1 != 0 || c.Height&1 != 0 {
		return nil, errors.New("vt: encoder size out of range")
	}
	e := &Encoder{cfg: c}
	e.handle = newHandle(e)
	spec := newDict()
	defer spec.release()
	switch {
	case c.RequireHardware:
		spec.set(kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder, kCFBooleanTrue)
		spec.set(kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder, kCFBooleanTrue)
	case c.DisableHardware:
		spec.set(kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder, kCFBooleanFalse)
	}
	if c.LowLatency && !c.DisableHardware && kVTVideoEncoderSpecification_EnableLowLatencyRateControl != 0 {
		spec.set(kVTVideoEncoderSpecification_EnableLowLatencyRateControl, kCFBooleanTrue)
	}
	src := newDict()
	defer src.release()
	src.setOwned(kCVPixelBufferPixelFormatTypeKey, cfInt(pixelFormatNV12))
	src.setOwned(kCVPixelBufferWidthKey, cfInt(int32(c.Width)))
	src.setOwned(kCVPixelBufferHeightKey, cfInt(int32(c.Height)))
	var s uintptr
	st := vtCompressionSessionCreate(0, int32(c.Width), int32(c.Height), uint32(H264), spec.d, src.d, 0, encodeCallback, e.handle, &s)
	if st != 0 && c.LowLatency && kVTVideoEncoderSpecification_EnableLowLatencyRateControl != 0 {
		// Not every encoder supports low-latency rate control.
		spec.set(kVTVideoEncoderSpecification_EnableLowLatencyRateControl, kCFBooleanFalse)
		st = vtCompressionSessionCreate(0, int32(c.Width), int32(c.Height), uint32(H264), spec.d, src.d, 0, encodeCallback, e.handle, &s)
	}
	if err := status(st); err != nil {
		dropHandle(e.handle)
		return nil, fmt.Errorf("vt: compression session: %w", err)
	}
	e.session = s
	if err := e.configure(); err != nil {
		e.Close()
		return nil, err
	}
	if c.RequireHardware && !e.hw {
		e.Close()
		return nil, errors.New("vt: no hardware encoder")
	}
	return e, nil
}

func (e *Encoder) configure() error {
	c, s := e.cfg, e.session
	set := func(name string, k, v uintptr, required bool) error {
		if k == 0 {
			if required {
				return fmt.Errorf("vt: property %s unavailable", name)
			}
			return nil
		}
		if err := status(vtSessionSetProperty(s, k, v)); err != nil && required {
			return fmt.Errorf("vt: %s: %w", name, err)
		}
		return nil
	}
	if err := set("RealTime", kVTCompressionPropertyKey_RealTime, kCFBooleanTrue, false); err != nil {
		return err
	}
	prof := kVTProfileLevel_H264_Baseline_AutoLevel
	if c.ConstrainedBaseline && kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel != 0 {
		prof = kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel
	}
	if err := set("ProfileLevel", kVTCompressionPropertyKey_ProfileLevel, prof, true); err != nil {
		if prof == kVTProfileLevel_H264_Baseline_AutoLevel {
			return err
		}
		if err := set("ProfileLevel", kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_H264_Baseline_AutoLevel, true); err != nil {
			return err
		}
	}
	if err := set("AllowFrameReordering", kVTCompressionPropertyKey_AllowFrameReordering, kCFBooleanFalse, true); err != nil {
		return err
	}
	fps := c.FPS
	if fps <= 0 {
		fps = 30
	}
	n := cfFloat(fps)
	set("ExpectedFrameRate", kVTCompressionPropertyKey_ExpectedFrameRate, n, false)
	release(n)
	n = cfInt(int32(fps * 60))
	set("MaxKeyFrameInterval", kVTCompressionPropertyKey_MaxKeyFrameInterval, n, false)
	release(n)
	if err := e.SetBitrate(c.Bitrate); err != nil {
		return err
	}
	if c.MaxSliceBytes > 0 {
		n := cfInt(int32(c.MaxSliceBytes))
		err := set("MaxH264SliceBytes", kVTCompressionPropertyKey_MaxH264SliceBytes, n, true)
		release(n)
		if err != nil {
			return err
		}
	}
	vtCompressionSessionPrepareToEncodeFrames(s)
	// A session created with RequireHardwareAcceleratedVideoEncoder is
	// hardware: VideoToolbox refuses to create it otherwise. Low-latency
	// rate control sessions do not support the property below
	// (kVTPropertyNotSupportedErr on an M2 with macOS 26), so keep that
	// answer unless the property says otherwise.
	e.hw = c.RequireHardware
	if kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder != 0 {
		var v uintptr
		if vtSessionCopyProperty(s, kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder, 0, &v) == 0 && v != 0 {
			e.hw = cfBooleanGetValue(v)
			cfRelease(v)
		}
	}
	return nil
}

// UsingHardware reports whether a hardware encoder was picked.
func (e *Encoder) UsingHardware() bool { return e.hw }

// SetBitrate changes the average bitrate.
func (e *Encoder) SetBitrate(bps int) error {
	if bps <= 0 {
		return nil
	}
	n := cfInt(int32(min(bps, 1<<30)))
	defer release(n)
	return status(vtSessionSetProperty(e.session, kVTCompressionPropertyKey_AverageBitRate, n))
}

// Encode compresses one I420 frame and returns what the session emitted
// (normally that frame: reordering is off and frames are completed
// synchronously).
func (e *Encoder) Encode(y, u, v []byte, yStride, uvStride int, pts time.Duration, forceKey bool) ([]Encoded, error) {
	w, h := e.cfg.Width, e.cfg.Height
	cw, ch := w/2, h/2
	if yStride < w || uvStride < cw || len(y) < (h-1)*yStride+w || len(u) < (ch-1)*uvStride+cw || len(v) < (ch-1)*uvStride+cw {
		return nil, errors.New("vt: frame planes too small")
	}
	var pb uintptr
	if pool := vtCompressionSessionGetPixelBufferPool(e.session); pool != 0 {
		cvPixelBufferPoolCreatePixelBuffer(0, pool, &pb)
	}
	if pb == 0 {
		if err := status(cvPixelBufferCreate(0, uintptr(w), uintptr(h), pixelFormatNV12, 0, &pb)); err != nil {
			return nil, fmt.Errorf("vt: pixel buffer: %w", err)
		}
	}
	defer cfRelease(pb)
	if cvPixelBufferLockBaseAddress(pb, 0) != 0 {
		return nil, errors.New("vt: cannot lock pixel buffer")
	}
	ok := cvPixelBufferGetPixelFormatType(pb) == pixelFormatNV12 && cvPixelBufferGetPlaneCount(pb) == 2 &&
		int(cvPixelBufferGetWidth(pb)) == w && int(cvPixelBufferGetHeight(pb)) == h
	if ok {
		dy, dys := cvPixelBufferGetBaseAddressOfPlane(pb, 0), int(cvPixelBufferGetBytesPerRowOfPlane(pb, 0))
		duv, duvs := cvPixelBufferGetBaseAddressOfPlane(pb, 1), int(cvPixelBufferGetBytesPerRowOfPlane(pb, 1))
		ok = dy != 0 && duv != 0 && dys >= w && duvs >= w &&
			int(cvPixelBufferGetHeightOfPlane(pb, 0)) >= h && int(cvPixelBufferGetHeightOfPlane(pb, 1)) >= ch
		if ok {
			ydst := unsafe.Slice((*byte)(ptrOf(dy)), dys*h)
			uvdst := unsafe.Slice((*byte)(ptrOf(duv)), duvs*ch)
			for r := 0; r < h; r++ {
				copy(ydst[r*dys:r*dys+w], y[r*yStride:])
			}
			for r := 0; r < ch; r++ {
				row := uvdst[r*duvs : r*duvs+w]
				us, vs := u[r*uvStride:r*uvStride+cw], v[r*uvStride:r*uvStride+cw]
				for x := 0; x < cw; x++ {
					row[2*x], row[2*x+1] = us[x], vs[x]
				}
			}
		}
	}
	cvPixelBufferUnlockBaseAddress(pb, 0)
	if !ok {
		return nil, errors.New("vt: unexpected pixel buffer layout")
	}
	props := dict{}
	if forceKey {
		props = newDict().set(kVTEncodeFrameOptionKey_ForceKeyFrame, kCFBooleanTrue)
		defer props.release()
	}
	e.mu.Lock()
	e.out, e.err = e.out[:0], nil
	e.mu.Unlock()
	dur := cmTime{}
	if e.cfg.FPS > 0 {
		dur = timeOf(int64(float64(time.Second) / e.cfg.FPS))
	}
	var info uint32
	if err := status(vtCompressionSessionEncodeFrame(e.session, pb, timeOf(int64(pts)), dur, props.d, 0, &info)); err != nil {
		return nil, fmt.Errorf("vt: encode: %w", err)
	}
	if err := status(vtCompressionSessionCompleteFrames(e.session, cmTime{})); err != nil {
		return nil, fmt.Errorf("vt: complete frames: %w", err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.out
	e.out = nil
	return out, e.err
}

// Close invalidates the session.
func (e *Encoder) Close() {
	if e.session != 0 {
		vtCompressionSessionInvalidate(e.session)
		cfRelease(e.session)
		e.session = 0
	}
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	dropHandle(e.handle)
}

// onEncoded is the VTCompressionOutputCallback.
func onEncoded(refcon, frameRefcon, st, flags, sb uintptr) {
	e, _ := lookupHandle(refcon).(*Encoder)
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	if int32(st) != 0 {
		e.err = fmt.Errorf("vt: encode callback: %w", Status(int32(st)))
		return
	}
	if sb == 0 {
		return // frame dropped by rate control
	}
	bb := cmSampleBufferGetDataBuffer(sb)
	if bb == 0 {
		return
	}
	n := int(cmBlockBufferGetDataLength(bb))
	if n <= 0 || n > maxSampleBytes {
		e.err = errors.New("vt: encoded frame size out of range")
		return
	}
	data := make([]byte, n)
	if cmBlockBufferCopyDataBytes(bb, 0, uintptr(n), unsafe.Pointer(&data[0])) != 0 {
		e.err = errors.New("vt: cannot read encoded frame")
		return
	}
	enc := Encoded{Data: data, Key: true}
	if att := cmSampleBufferGetSampleAttachmentsArray(sb, false); att != 0 && cfArrayGetCount(att) > 0 {
		if d := cfArrayGetValueAtIndex(att, 0); d != 0 {
			if v := cfDictionaryGetValue(d, kCMSampleAttachmentKey_NotSync); v != 0 && cfBooleanGetValue(v) {
				enc.Key = false
			}
		}
	}
	t := cmSampleBufferGetPresentationTimeStamp(sb)
	if t.Flags&cmTimeValid != 0 && t.Timescale > 0 {
		enc.PTS = time.Duration(t.Value) * time.Second / time.Duration(t.Timescale)
	}
	if enc.Key {
		if fd := cmSampleBufferGetFormatDescription(sb); fd != 0 {
			var count uintptr
			var nal int32
			if cmVideoFormatDescriptionGetH264ParameterSetAtIndex(fd, 0, nil, nil, &count, &nal) == 0 && count <= maxParamSets {
				for i := uintptr(0); i < count; i++ {
					var p, sz uintptr
					if cmVideoFormatDescriptionGetH264ParameterSetAtIndex(fd, i, &p, &sz, nil, nil) == 0 && p != 0 && sz > 0 && sz <= 1<<16 {
						enc.ParamSets = append(enc.ParamSets, append([]byte(nil), unsafe.Slice((*byte)(ptrOf(p)), sz)...))
					}
				}
			}
		}
	}
	if len(e.out) < 16 {
		e.out = append(e.out, enc)
	}
}

// SliceSizeLimitSupported reports whether the slice size property exists.
func SliceSizeLimitSupported() bool {
	return Load() == nil && kVTCompressionPropertyKey_MaxH264SliceBytes != 0
}
