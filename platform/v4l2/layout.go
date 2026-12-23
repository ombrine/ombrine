package v4l2

import (
	"encoding/binary"
	"strings"
)

// Kernel ABI of the V4L2 structures this package uses, encoded as byte
// arrays with explicit offsets per architecture (no Go struct mirrors, so
// the layouts are testable on every GOOS/GOARCH). Offsets are those of
// include/uapi/linux/videodev2.h; they were checked by compiling a probe
// against the header for x86_64, i386, aarch64 and armv7 (see
// layout_test.go for the asserted values).
//
// Only two structures differ between architectures:
//
//   - struct v4l2_format: its 200-byte union contains struct v4l2_window,
//     which holds pointers, so the union is pointer-aligned: fmt is at
//     offset 8 (size 208) on 64-bit and at 4 (size 204) on 32-bit.
//   - struct v4l2_buffer: struct timeval timestamp (two longs) is
//     long-aligned and union m holds an unsigned long / pointer. 64-bit:
//     timestamp @24 (after 4 bytes of padding), timecode @40, sequence
//     @56, memory @60, m @64, length @72, reserved2 @76, request_fd @80,
//     size 88. 32-bit with the classic 32-bit time_t (what Go's syscall
//     package uses and what every kernel accepts, natively or through the
//     *_TIME32 compat ioctls): timestamp @20, timecode @28, sequence @44,
//     memory @48, m @52, length @56, reserved2 @60, request_fd @64, size
//     68. (A libc built with 64-bit time_t on 386 would use 76 bytes, on
//     arm 80; this package never does.)

// layout describes the ABI of one architecture.
type layout struct {
	arch  string
	order binary.ByteOrder
	long  int // sizeof(long) == sizeof(void *)
	ioc   iocStyle

	formatSize, formatFmt int // struct v4l2_format: size, offset of fmt

	bufSize      int // struct v4l2_buffer
	bufTimestamp int // struct timeval timestamp (tv_sec, tv_usec: longs)
	bufSequence  int
	bufMemory    int
	bufM         int // union m (offset is its first __u32)
	bufLength    int

	req ioctlSet
}

// iocStyle selects the _IOC encoding of include/uapi/asm-generic/ioctl.h
// (x86, arm, arm64, riscv, loongarch, s390) or of the powerpc/mips
// variants (13 size bits, 3 direction bits, _IOC_NONE = 1, READ = 2,
// WRITE = 4).
type iocStyle int

const (
	iocGeneric iocStyle = iota
	iocPPCMIPS
)

const (
	iocWrite = 1 // _IOC_WRITE (generic)
	iocRead  = 2 // _IOC_READ (generic)
)

// ioc computes _IOC(dir, type, nr, size), dir given in generic encoding.
func (s iocStyle) ioc(dir, typ, nr, size uint32) uintptr {
	if s == iocPPCMIPS {
		var d uint32
		if dir&iocRead != 0 {
			d |= 2
		}
		if dir&iocWrite != 0 {
			d |= 4
		}
		if d == 0 {
			d = 1
		}
		return uintptr(d<<29 | (size&0x1fff)<<16 | typ<<8 | nr)
	}
	return uintptr(dir<<30 | (size&0x3fff)<<16 | typ<<8 | nr)
}

func (s iocStyle) iowr(nr, size int) uintptr {
	return s.ioc(iocRead|iocWrite, 'V', uint32(nr), uint32(size))
}
func (s iocStyle) ior(nr, size int) uintptr { return s.ioc(iocRead, 'V', uint32(nr), uint32(size)) }
func (s iocStyle) iow(nr, size int) uintptr { return s.ioc(iocWrite, 'V', uint32(nr), uint32(size)) }

// ioctlSet holds the request numbers (VIDIOC_*).
type ioctlSet struct {
	querycap, enumFmt, gFmt, sFmt, reqbufs, querybuf, qbuf, dqbuf         uintptr
	streamon, streamoff, gParm, sParm, enumFrameSizes, enumFrameIntervals uintptr
}

// Sizes of the architecture-independent structures.
const (
	capabilitySize = 104 // struct v4l2_capability
	fmtdescSize    = 64  // struct v4l2_fmtdesc
	pixFormatSize  = 48  // struct v4l2_pix_format (inside v4l2_format.fmt)
	reqbufsSize    = 20  // struct v4l2_requestbuffers
	streamparmSize = 204 // struct v4l2_streamparm (__u32 type + 200-byte union)
	frmsizeSize    = 44  // struct v4l2_frmsizeenum
	frmivalSize    = 52  // struct v4l2_frmivalenum
	intSize        = 4   // int argument of STREAMON/STREAMOFF
)

func newLayout(arch string, order binary.ByteOrder, long int, ioc iocStyle) *layout {
	l := &layout{arch: arch, order: order, long: long, ioc: ioc}
	if long == 8 {
		l.formatSize, l.formatFmt = 208, 8
		l.bufSize, l.bufTimestamp, l.bufSequence, l.bufMemory, l.bufM, l.bufLength = 88, 24, 56, 60, 64, 72
	} else {
		l.formatSize, l.formatFmt = 204, 4
		l.bufSize, l.bufTimestamp, l.bufSequence, l.bufMemory, l.bufM, l.bufLength = 68, 20, 44, 48, 52, 56
	}
	l.req = ioctlSet{
		querycap:           ioc.ior(0, capabilitySize),
		enumFmt:            ioc.iowr(2, fmtdescSize),
		gFmt:               ioc.iowr(4, l.formatSize),
		sFmt:               ioc.iowr(5, l.formatSize),
		reqbufs:            ioc.iowr(8, reqbufsSize),
		querybuf:           ioc.iowr(9, l.bufSize),
		qbuf:               ioc.iowr(15, l.bufSize),
		dqbuf:              ioc.iowr(17, l.bufSize),
		streamon:           ioc.iow(18, intSize),
		streamoff:          ioc.iow(19, intSize),
		gParm:              ioc.iowr(21, streamparmSize),
		sParm:              ioc.iowr(22, streamparmSize),
		enumFrameSizes:     ioc.iowr(74, frmsizeSize),
		enumFrameIntervals: ioc.iowr(75, frmivalSize),
	}
	return l
}

// layoutFor returns the ABI of a Go GOARCH, or nil when unknown.
func layoutFor(goarch string) *layout {
	le, be := binary.ByteOrder(binary.LittleEndian), binary.ByteOrder(binary.BigEndian)
	switch goarch {
	case "amd64", "arm64", "riscv64", "loong64":
		return newLayout(goarch, le, 8, iocGeneric)
	case "s390x":
		return newLayout(goarch, be, 8, iocGeneric)
	case "ppc64le", "mips64le":
		return newLayout(goarch, le, 8, iocPPCMIPS)
	case "ppc64", "mips64":
		return newLayout(goarch, be, 8, iocPPCMIPS)
	case "386", "arm":
		return newLayout(goarch, le, 4, iocGeneric)
	case "mipsle":
		return newLayout(goarch, le, 4, iocPPCMIPS)
	case "mips":
		return newLayout(goarch, be, 4, iocPPCMIPS)
	}
	return nil
}

// Constants of videodev2.h.
const (
	bufTypeVideoCapture = 1 // V4L2_BUF_TYPE_VIDEO_CAPTURE
	memoryMMAP          = 1 // V4L2_MEMORY_MMAP
	fieldAny            = 0 // V4L2_FIELD_ANY

	capVideoCapture      = 0x00000001 // V4L2_CAP_VIDEO_CAPTURE
	capVideoCaptureMPL   = 0x00001000 // V4L2_CAP_VIDEO_CAPTURE_MPLANE
	capMetaCapture       = 0x00800000 // V4L2_CAP_META_CAPTURE
	capStreaming         = 0x04000000 // V4L2_CAP_STREAMING
	capDeviceCaps        = 0x80000000 // V4L2_CAP_DEVICE_CAPS
	capTimePerFrame      = 0x1000     // V4L2_CAP_TIMEPERFRAME (v4l2_captureparm.capability)
	fmtFlagEmulated      = 0x0002     // V4L2_FMT_FLAG_EMULATED (libv4l only)
	bufFlagError         = 0x00000040 // V4L2_BUF_FLAG_ERROR
	bufFlagTimestampMask = 0x0000e000 // V4L2_BUF_FLAG_TIMESTAMP_MASK
	bufFlagTimestampMono = 0x00002000 // V4L2_BUF_FLAG_TIMESTAMP_MONOTONIC

	frmsizeDiscrete   = 1 // V4L2_FRMSIZE_TYPE_DISCRETE
	frmsizeContinuous = 2 // V4L2_FRMSIZE_TYPE_CONTINUOUS
	frmsizeStepwise   = 3 // V4L2_FRMSIZE_TYPE_STEPWISE
	frmivalDiscrete   = 1 // V4L2_FRMIVAL_TYPE_DISCRETE
	frmivalContinuous = 2 // V4L2_FRMIVAL_TYPE_CONTINUOUS
	frmivalStepwise   = 3 // V4L2_FRMIVAL_TYPE_STEPWISE
)

func (l *layout) u32(b []byte, off int) uint32      { return l.order.Uint32(b[off:]) }
func (l *layout) put32(b []byte, off int, v uint32) { l.order.PutUint32(b[off:], v) }
func (l *layout) long64(b []byte, off int) int64 {
	if l.long == 8 {
		return int64(l.order.Uint64(b[off:]))
	}
	return int64(int32(l.order.Uint32(b[off:])))
}

// cstr returns the NUL-terminated string of a fixed-size char array.
func cstr(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// capability is struct v4l2_capability: driver[16] @0, card[32] @16,
// bus_info[32] @48, version @80, capabilities @84, device_caps @88,
// reserved[3] @92.
type capability struct {
	Driver, Card, BusInfo  string
	Version, Caps, DevCaps uint32
}

func (l *layout) decodeCapability(b []byte) capability {
	return capability{Driver: cstr(b[0:16]), Card: cstr(b[16:48]), BusInfo: cstr(b[48:80]),
		Version: l.u32(b, 80), Caps: l.u32(b, 84), DevCaps: l.u32(b, 88)}
}

func (l *layout) encodeCapability(c capability) []byte {
	b := make([]byte, capabilitySize)
	copy(b[0:15], c.Driver)
	copy(b[16:47], c.Card)
	copy(b[48:79], c.BusInfo)
	l.put32(b, 80, c.Version)
	l.put32(b, 84, c.Caps)
	l.put32(b, 88, c.DevCaps)
	return b
}

// effectiveCaps returns the capabilities of the opened node.
func (c capability) effectiveCaps() uint32 {
	if c.Caps&capDeviceCaps != 0 {
		return c.DevCaps
	}
	return c.Caps
}

// fmtdesc is struct v4l2_fmtdesc: index @0, type @4, flags @8,
// description[32] @12, pixelformat @44, mbus_code @48, reserved[3] @52.
type fmtdesc struct {
	Index, Type, Flags uint32
	Description        string
	PixelFormat        uint32
}

func (l *layout) encodeFmtdesc(d fmtdesc) []byte {
	b := make([]byte, fmtdescSize)
	l.put32(b, 0, d.Index)
	l.put32(b, 4, d.Type)
	l.put32(b, 8, d.Flags)
	copy(b[12:43], d.Description)
	l.put32(b, 44, d.PixelFormat)
	return b
}

func (l *layout) decodeFmtdesc(b []byte) fmtdesc {
	return fmtdesc{Index: l.u32(b, 0), Type: l.u32(b, 4), Flags: l.u32(b, 8), Description: cstr(b[12:44]),
		PixelFormat: l.u32(b, 44)}
}

// pixFormat is struct v4l2_pix_format: width @0, height @4, pixelformat
// @8, field @12, bytesperline @16, sizeimage @20, colorspace @24, priv
// @28, flags @32, ycbcr_enc @36, quantization @40, xfer_func @44.
type pixFormat struct {
	Width, Height, PixelFormat, Field, BytesPerLine, SizeImage, Colorspace uint32
}

func (l *layout) putPixFormat(b []byte, p pixFormat) {
	l.put32(b, 0, p.Width)
	l.put32(b, 4, p.Height)
	l.put32(b, 8, p.PixelFormat)
	l.put32(b, 12, p.Field)
	l.put32(b, 16, p.BytesPerLine)
	l.put32(b, 20, p.SizeImage)
	l.put32(b, 24, p.Colorspace)
}

func (l *layout) pixFormatAt(b []byte) pixFormat {
	return pixFormat{Width: l.u32(b, 0), Height: l.u32(b, 4), PixelFormat: l.u32(b, 8), Field: l.u32(b, 12),
		BytesPerLine: l.u32(b, 16), SizeImage: l.u32(b, 20), Colorspace: l.u32(b, 24)}
}

// encodeFormat builds struct v4l2_format: type @0, fmt.pix @formatFmt.
func (l *layout) encodeFormat(typ uint32, p pixFormat) []byte {
	b := make([]byte, l.formatSize)
	l.put32(b, 0, typ)
	l.putPixFormat(b[l.formatFmt:], p)
	return b
}

func (l *layout) decodeFormat(b []byte) (typ uint32, p pixFormat) {
	return l.u32(b, 0), l.pixFormatAt(b[l.formatFmt:])
}

// requestBuffers is struct v4l2_requestbuffers: count @0, type @4,
// memory @8, capabilities @12, flags (__u8) @16, reserved[3] @17.
type requestBuffers struct{ Count, Type, Memory, Capabilities uint32 }

func (l *layout) encodeReqbufs(r requestBuffers) []byte {
	b := make([]byte, reqbufsSize)
	l.put32(b, 0, r.Count)
	l.put32(b, 4, r.Type)
	l.put32(b, 8, r.Memory)
	l.put32(b, 12, r.Capabilities)
	return b
}

func (l *layout) decodeReqbufs(b []byte) requestBuffers {
	return requestBuffers{Count: l.u32(b, 0), Type: l.u32(b, 4), Memory: l.u32(b, 8), Capabilities: l.u32(b, 12)}
}

// buffer is struct v4l2_buffer: index @0, type @4, bytesused @8, flags
// @12, field @16, then the architecture-dependent part (see the top of
// this file).
type buffer struct {
	Index, Type, BytesUsed, Flags, Field uint32
	Sec, Usec                            int64
	Sequence, Memory, Offset, Length     uint32
}

func (l *layout) encodeBuffer(v buffer) []byte {
	b := make([]byte, l.bufSize)
	l.put32(b, 0, v.Index)
	l.put32(b, 4, v.Type)
	l.put32(b, 8, v.BytesUsed)
	l.put32(b, 12, v.Flags)
	l.put32(b, 16, v.Field)
	if l.long == 8 {
		l.order.PutUint64(b[l.bufTimestamp:], uint64(v.Sec))
		l.order.PutUint64(b[l.bufTimestamp+8:], uint64(v.Usec))
	} else {
		l.put32(b, l.bufTimestamp, uint32(v.Sec))
		l.put32(b, l.bufTimestamp+4, uint32(v.Usec))
	}
	l.put32(b, l.bufSequence, v.Sequence)
	l.put32(b, l.bufMemory, v.Memory)
	l.put32(b, l.bufM, v.Offset)
	l.put32(b, l.bufLength, v.Length)
	return b
}

func (l *layout) decodeBuffer(b []byte) buffer {
	return buffer{Index: l.u32(b, 0), Type: l.u32(b, 4), BytesUsed: l.u32(b, 8), Flags: l.u32(b, 12),
		Field: l.u32(b, 16), Sec: l.long64(b, l.bufTimestamp), Usec: l.long64(b, l.bufTimestamp+l.long),
		Sequence: l.u32(b, l.bufSequence), Memory: l.u32(b, l.bufMemory), Offset: l.u32(b, l.bufM),
		Length: l.u32(b, l.bufLength)}
}

// streamParm is struct v4l2_streamparm with the capture member of the
// union: type @0, parm.capture.capability @4, capturemode @8,
// timeperframe.numerator @12, timeperframe.denominator @16,
// extendedmode @20, readbuffers @24, reserved[4] @28.
type streamParm struct{ Type, Capability, CaptureMode, Num, Den uint32 }

func (l *layout) encodeStreamParm(s streamParm) []byte {
	b := make([]byte, streamparmSize)
	l.put32(b, 0, s.Type)
	l.put32(b, 4, s.Capability)
	l.put32(b, 8, s.CaptureMode)
	l.put32(b, 12, s.Num)
	l.put32(b, 16, s.Den)
	return b
}

func (l *layout) decodeStreamParm(b []byte) streamParm {
	return streamParm{Type: l.u32(b, 0), Capability: l.u32(b, 4), CaptureMode: l.u32(b, 8), Num: l.u32(b, 12),
		Den: l.u32(b, 16)}
}

// frmSize is struct v4l2_frmsizeenum: index @0, pixel_format @4, type @8,
// union @12 { discrete {width @12, height @16}; stepwise {min_width @12,
// max_width @16, step_width @20, min_height @24, max_height @28,
// step_height @32} }, reserved[2] @36. For a discrete size MinW/MinH hold
// width/height.
type frmSize struct {
	Index, PixelFormat, Type             uint32
	MinW, MaxW, StepW, MinH, MaxH, StepH uint32
}

func (l *layout) encodeFrmSize(f frmSize) []byte {
	b := make([]byte, frmsizeSize)
	l.put32(b, 0, f.Index)
	l.put32(b, 4, f.PixelFormat)
	l.put32(b, 8, f.Type)
	if f.Type == frmsizeDiscrete {
		l.put32(b, 12, f.MinW)
		l.put32(b, 16, f.MinH)
	} else {
		for i, v := range [6]uint32{f.MinW, f.MaxW, f.StepW, f.MinH, f.MaxH, f.StepH} {
			l.put32(b, 12+4*i, v)
		}
	}
	return b
}

func (l *layout) decodeFrmSize(b []byte) frmSize {
	f := frmSize{Index: l.u32(b, 0), PixelFormat: l.u32(b, 4), Type: l.u32(b, 8)}
	if f.Type == frmsizeDiscrete {
		f.MinW, f.MinH = l.u32(b, 12), l.u32(b, 16)
		f.MaxW, f.MaxH = f.MinW, f.MinH
		return f
	}
	f.MinW, f.MaxW, f.StepW = l.u32(b, 12), l.u32(b, 16), l.u32(b, 20)
	f.MinH, f.MaxH, f.StepH = l.u32(b, 24), l.u32(b, 28), l.u32(b, 32)
	return f
}

// frmIval is struct v4l2_frmivalenum: index @0, pixel_format @4, width
// @8, height @12, type @16, union @20 { discrete {numerator @20,
// denominator @24}; stepwise {min @20, max @28, step @36} (each a
// struct v4l2_fract) }, reserved[2] @44. For a discrete interval
// MinNum/MinDen hold it.
type frmIval struct {
	Index, PixelFormat, Width, Height, Type uint32
	MinNum, MinDen, MaxNum, MaxDen          uint32
}

func (l *layout) encodeFrmIval(f frmIval) []byte {
	b := make([]byte, frmivalSize)
	l.put32(b, 0, f.Index)
	l.put32(b, 4, f.PixelFormat)
	l.put32(b, 8, f.Width)
	l.put32(b, 12, f.Height)
	l.put32(b, 16, f.Type)
	l.put32(b, 20, f.MinNum)
	l.put32(b, 24, f.MinDen)
	if f.Type != frmivalDiscrete {
		l.put32(b, 28, f.MaxNum)
		l.put32(b, 32, f.MaxDen)
	}
	return b
}

func (l *layout) decodeFrmIval(b []byte) frmIval {
	f := frmIval{Index: l.u32(b, 0), PixelFormat: l.u32(b, 4), Width: l.u32(b, 8), Height: l.u32(b, 12),
		Type: l.u32(b, 16), MinNum: l.u32(b, 20), MinDen: l.u32(b, 24)}
	if f.Type == frmivalDiscrete {
		f.MaxNum, f.MaxDen = f.MinNum, f.MinDen
	} else {
		f.MaxNum, f.MaxDen = l.u32(b, 28), l.u32(b, 32)
	}
	return f
}

// intArg encodes the int argument of STREAMON/STREAMOFF.
func (l *layout) intArg(v uint32) []byte {
	b := make([]byte, intSize)
	l.put32(b, 0, v)
	return b
}
