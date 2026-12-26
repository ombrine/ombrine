//go:build darwin && !ios

package vt

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"
)

const (
	pixelFormatNV12      = '4'<<24 | '2'<<16 | '0'<<8 | 'v' // kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
	pixelFormatNV12Full  = '4'<<24 | '2'<<16 | '0'<<8 | 'f'
	lockReadOnly         = 1
	blockAssureMemoryNow = 1
	maxSampleBytes       = 64 << 20
	maxParamSets         = 64
)

// Picture is one decoded frame as NV12 planes. The slices point into a
// locked CoreVideo buffer and are valid only during the sink call.
type Picture struct {
	Width, Height int
	Y, UV         []byte
	YStride       int
	UVStride      int
	FullRange     bool
	ID            uint64 // the id passed to Decode
}

// DecoderOptions select hardware or software decoding.
type DecoderOptions struct {
	RequireHardware bool // fail unless a hardware decoder is used
	DisableHardware bool // use Apple's software decoder
	RealTime        bool
}

// Decoder is a VTDecompressionSession for H.264 or HEVC in AVCC/HVCC
// framing with 4-byte lengths.
type Decoder struct {
	codec  Codec
	opts   DecoderOptions
	sink   func(*Picture)
	handle uintptr

	mu      sync.Mutex // serialises the sink with Close
	session uintptr
	fd      uintptr
	closed  bool
	lastErr error
	hw      bool
}

// NewDecoder creates a session from the codec's parameter sets (SPS and
// PPS for H.264; VPS, SPS and PPS for HEVC), without start codes. sink
// receives every decoded picture, in decode order, possibly on a
// VideoToolbox thread.
func NewDecoder(c Codec, paramSets [][]byte, o DecoderOptions, sink func(*Picture)) (*Decoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	if c != H264 && c != HEVC {
		return nil, fmt.Errorf("vt: codec %08x not supported by this binding", uint32(c))
	}
	if c == HEVC && cmVideoFormatDescriptionCreateFromHEVCParameterSets == nil {
		return nil, errors.New("vt: HEVC needs macOS 10.13")
	}
	d := &Decoder{codec: c, opts: o, sink: sink}
	d.handle = newHandle(d)
	fd, err := formatDescription(c, paramSets)
	if err != nil {
		dropHandle(d.handle)
		return nil, err
	}
	if err := d.createSession(fd); err != nil {
		release(fd)
		dropHandle(d.handle)
		return nil, err
	}
	return d, nil
}

func formatDescription(c Codec, ps [][]byte) (uintptr, error) {
	if len(ps) == 0 || len(ps) > maxParamSets {
		return 0, errors.New("vt: parameter set count out of range")
	}
	ptrs := make([]uintptr, len(ps))
	sizes := make([]uintptr, len(ps))
	// The parameter sets are copied into one buffer whose element
	// addresses go into ptrs as integers, which the GC neither updates
	// nor traces: buf (and the two arrays) are pinned for the CoreMedia
	// call, which also keeps a small buf off the movable goroutine stack.
	total := 0
	for _, p := range ps {
		if len(p) == 0 || len(p) > 1<<16 {
			return 0, errors.New("vt: parameter set size out of range")
		}
		total += len(p)
	}
	buf := make([]byte, total)
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&buf[0])
	pin.Pin(&ptrs[0])
	pin.Pin(&sizes[0])
	off := 0
	base := uintptr(unsafe.Pointer(&buf[0]))
	for i, p := range ps {
		copy(buf[off:], p)
		ptrs[i] = base + uintptr(off)
		sizes[i] = uintptr(len(p))
		off += len(p)
	}
	var fd uintptr
	var st int32
	if c == H264 {
		st = cmVideoFormatDescriptionCreateFromH264ParameterSets(0, uintptr(len(ps)), unsafe.Pointer(&ptrs[0]), unsafe.Pointer(&sizes[0]), 4, &fd)
	} else {
		st = cmVideoFormatDescriptionCreateFromHEVCParameterSets(0, uintptr(len(ps)), unsafe.Pointer(&ptrs[0]), unsafe.Pointer(&sizes[0]), 4, 0, &fd)
	}
	if err := status(st); err != nil {
		return 0, fmt.Errorf("vt: format description: %w", err)
	}
	return fd, nil
}

func (d *Decoder) createSession(fd uintptr) error {
	spec := newDict()
	defer spec.release()
	switch {
	case d.opts.RequireHardware:
		spec.set(kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder, kCFBooleanTrue)
		spec.set(kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder, kCFBooleanTrue)
	case d.opts.DisableHardware:
		spec.set(kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder, kCFBooleanFalse)
	}
	attrs := newDict()
	defer attrs.release()
	attrs.setOwned(kCVPixelBufferPixelFormatTypeKey, cfInt(pixelFormatNV12))
	cb := decompressionCallbackRecord{callback: decodeCallback, refcon: d.handle}
	var s uintptr
	if err := status(vtDecompressionSessionCreate(0, fd, spec.d, attrs.d, &cb, &s)); err != nil {
		return fmt.Errorf("vt: decompression session: %w", err)
	}
	d.session, d.fd = s, fd
	if d.opts.RealTime && kVTDecompressionPropertyKey_RealTime != 0 {
		vtSessionSetProperty(s, kVTDecompressionPropertyKey_RealTime, kCFBooleanTrue)
	}
	d.hw = false
	if kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder != 0 {
		var v uintptr
		if vtSessionCopyProperty(s, kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder, 0, &v) == 0 && v != 0 {
			d.hw = cfBooleanGetValue(v)
			cfRelease(v)
		}
	}
	if d.opts.RequireHardware && !d.hw {
		d.invalidate()
		return errors.New("vt: no hardware decoder for this stream")
	}
	return nil
}

func (d *Decoder) invalidate() {
	if d.session != 0 {
		vtDecompressionSessionWaitForAsynchronousFrames(d.session)
		vtDecompressionSessionInvalidate(d.session)
		cfRelease(d.session)
		d.session = 0
	}
	release(d.fd)
	d.fd = 0
}

// UsingHardware reports whether VideoToolbox picked a hardware decoder.
func (d *Decoder) UsingHardware() bool { return d.hw }

// SetParameterSets switches to new parameter sets, recreating the session
// when the current one cannot accept them. Pending frames are emitted
// first.
func (d *Decoder) SetParameterSets(ps [][]byte) error {
	fd, err := formatDescription(d.codec, ps)
	if err != nil {
		return err
	}
	if d.session != 0 && vtDecompressionSessionCanAcceptFormatDescription(d.session, fd) {
		release(d.fd)
		d.fd = fd
		return nil
	}
	d.invalidate()
	if err := d.createSession(fd); err != nil {
		release(fd)
		return err
	}
	return nil
}

// Decode submits one access unit (4-byte length-prefixed NAL units) and
// waits for the session to emit what it can. Decoded pictures reach the
// sink before Decode returns.
func (d *Decoder) Decode(data []byte, id uint64) error {
	if d.session == 0 {
		return errors.New("vt: decoder closed")
	}
	if len(data) == 0 || len(data) > maxSampleBytes {
		return errors.New("vt: sample size out of range")
	}
	var bb uintptr
	if err := status(cmBlockBufferCreateWithMemoryBlock(0, 0, uintptr(len(data)), 0, 0, 0, uintptr(len(data)), blockAssureMemoryNow, &bb)); err != nil {
		return fmt.Errorf("vt: block buffer: %w", err)
	}
	defer cfRelease(bb)
	if err := status(cmBlockBufferReplaceDataBytes(unsafe.Pointer(&data[0]), bb, 0, uintptr(len(data)))); err != nil {
		return fmt.Errorf("vt: block buffer copy: %w", err)
	}
	size := uintptr(len(data))
	var sb uintptr
	if err := status(cmSampleBufferCreateReady(0, bb, d.fd, 1, 0, 0, 1, unsafe.Pointer(&size), &sb)); err != nil {
		return fmt.Errorf("vt: sample buffer: %w", err)
	}
	defer cfRelease(sb)
	d.mu.Lock()
	d.lastErr = nil
	d.mu.Unlock()
	var info uint32
	if err := status(vtDecompressionSessionDecodeFrame(d.session, sb, 0, uintptr(id), &info)); err != nil {
		return fmt.Errorf("vt: decode: %w", err)
	}
	vtDecompressionSessionWaitForAsynchronousFrames(d.session)
	d.mu.Lock()
	err := d.lastErr
	d.mu.Unlock()
	return err
}

// Flush emits every pending picture.
func (d *Decoder) Flush() {
	if d.session != 0 {
		vtDecompressionSessionWaitForAsynchronousFrames(d.session)
	}
}

// Close invalidates the session; the sink is not called afterwards.
func (d *Decoder) Close() {
	d.invalidate()
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	dropHandle(d.handle)
}

// onDecoded is the VTDecompressionOutputCallback. The trailing CMTime
// arguments are not read (purego callbacks take no structs).
func onDecoded(refcon, frameRefcon, st, flags, image uintptr) {
	d, _ := lookupHandle(refcon).(*Decoder)
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	if int32(st) != 0 {
		d.lastErr = fmt.Errorf("vt: decode callback: %w", Status(int32(st)))
		return
	}
	if image == 0 {
		return // dropped frame
	}
	p, err := lockPicture(image)
	if err != nil {
		d.lastErr = err
		return
	}
	p.ID = uint64(frameRefcon)
	func() {
		defer func() {
			if r := recover(); r != nil {
				d.lastErr = fmt.Errorf("vt: sink: %v", r)
			}
		}()
		d.sink(p)
	}()
	cvPixelBufferUnlockBaseAddress(image, lockReadOnly)
}

// lockPicture locks an NV12 pixel buffer and describes its planes; the
// caller unlocks it.
func lockPicture(pb uintptr) (*Picture, error) {
	pf := cvPixelBufferGetPixelFormatType(pb)
	if pf != pixelFormatNV12 && pf != pixelFormatNV12Full {
		return nil, fmt.Errorf("vt: unexpected pixel format %08x", pf)
	}
	if cvPixelBufferGetPlaneCount(pb) != 2 {
		return nil, errors.New("vt: expected two planes")
	}
	if cvPixelBufferLockBaseAddress(pb, lockReadOnly) != 0 {
		return nil, errors.New("vt: cannot lock pixel buffer")
	}
	w, h := int(cvPixelBufferGetWidth(pb)), int(cvPixelBufferGetHeight(pb))
	y, ys, yh := cvPixelBufferGetBaseAddressOfPlane(pb, 0), int(cvPixelBufferGetBytesPerRowOfPlane(pb, 0)), int(cvPixelBufferGetHeightOfPlane(pb, 0))
	uv, uvs, uvh := cvPixelBufferGetBaseAddressOfPlane(pb, 1), int(cvPixelBufferGetBytesPerRowOfPlane(pb, 1)), int(cvPixelBufferGetHeightOfPlane(pb, 1))
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 || y == 0 || uv == 0 || ys < w || uvs < (w+1)&^1 || yh < h || uvh < (h+1)/2 {
		cvPixelBufferUnlockBaseAddress(pb, lockReadOnly)
		return nil, fmt.Errorf("vt: implausible pixel buffer %dx%d strides %d/%d", w, h, ys, uvs)
	}
	return &Picture{
		Width: w, Height: h,
		Y:       unsafe.Slice((*byte)(ptrOf(y)), ys*yh),
		UV:      unsafe.Slice((*byte)(ptrOf(uv)), uvs*uvh),
		YStride: ys, UVStride: uvs,
		FullRange: pf == pixelFormatNV12Full,
	}, nil
}

// ptrOf converts a C address to a pointer (vet-clean form).
func ptrOf(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }
