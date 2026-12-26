//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

// videodev2.h UAPI subset: constants, struct layouts and ioctl numbers.
//
// Layout rules (checked against gcc/clang output in layout_test.go):
// C "long" and pointers are Go int / uintptr (4 bytes on 386 and arm, 8 on
// the 64-bit ports), struct timeval / timespec are two longs (the classic
// 32-bit time ABI on 386 and arm, which the kernel keeps as the
// *_TIME32 ioctl variants), unions are byte arrays placed at the offset
// the C compiler uses. The one layout that differs between 386 and arm is
// struct v4l2_event (its union holds an __s64, which arm EABI aligns to 8
// and i386 to 4): evPad / evTail come from abi_{64,386,arm}.go.
//
// ioctl numbers are derived from the Go struct sizes with the generic
// _IOC encoding (the encoding of every port this file builds on).

import "unsafe"

const (
	iocNone  = 0
	iocWrite = 1
	iocRead  = 2
)

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | uintptr('V')<<8 | nr }

const ptrSize = unsafe.Sizeof(uintptr(0))

// Buffer types, memory, fields.
const (
	bufTypeVideoCapture       = 1
	bufTypeVideoOutput        = 2
	bufTypeVideoCaptureMplane = 9
	bufTypeVideoOutputMplane  = 10

	memoryMMAP = 1
	fieldNone  = 1
)

// Capabilities (v4l2_capability.capabilities / device_caps).
const (
	capVideoCapture       = 0x00000001
	capVideoOutput        = 0x00000002
	capVideoCaptureMplane = 0x00001000
	capVideoOutputMplane  = 0x00002000
	capVideoM2MMplane     = 0x00004000
	capVideoM2M           = 0x00008000
	capStreaming          = 0x04000000
	capDeviceCaps         = 0x80000000
)

// Format flags (v4l2_fmtdesc.flags).
const (
	fmtFlagCompressed = 0x0001
)

// Buffer flags.
const (
	bufFlagMapped        = 0x00000001
	bufFlagQueued        = 0x00000002
	bufFlagDone          = 0x00000004
	bufFlagKeyframe      = 0x00000008
	bufFlagPframe        = 0x00000010
	bufFlagBframe        = 0x00000020
	bufFlagError         = 0x00000040
	bufFlagTimestampCopy = 0x00004000
	bufFlagLast          = 0x00100000
)

// Events.
const (
	eventEOS             = 2
	eventSourceChange    = 5
	eventSrcChResolution = 1
)

// Selection targets.
const (
	selTgtCrop    = 0x0000
	selTgtCompose = 0x0100
)

// Decoder / encoder commands.
const (
	decCmdStart = 0
	decCmdStop  = 1
	encCmdStart = 0
	encCmdStop  = 1
)

// Frame size types (v4l2_frmsizeenum.type).
const (
	frmsizeDiscrete   = 1
	frmsizeContinuous = 2
	frmsizeStepwise   = 3
)

// Colour metadata (enum v4l2_colorspace, v4l2_xfer_func,
// v4l2_ycbcr_encoding, v4l2_quantization in videodev2.h).
const (
	v4l2ColorspaceDefault     = 0
	v4l2ColorspaceSMPTE170M   = 1
	v4l2ColorspaceSMPTE240M   = 2
	v4l2ColorspaceRec709      = 3
	v4l2Colorspace470SystemM  = 5
	v4l2Colorspace470SystemBG = 6
	v4l2ColorspaceJPEG        = 7
	v4l2ColorspaceSRGB        = 8
	v4l2ColorspaceOPRGB       = 9
	v4l2ColorspaceBT2020      = 10
	v4l2ColorspaceRaw         = 11
	v4l2ColorspaceDCIP3       = 12

	v4l2XferFuncDefault   = 0
	v4l2XferFunc709       = 1
	v4l2XferFuncSRGB      = 2
	v4l2XferFuncOPRGB     = 3
	v4l2XferFuncSMPTE240M = 4
	v4l2XferFuncNone      = 5
	v4l2XferFuncDCIP3     = 6
	v4l2XferFuncSMPTE2084 = 7

	v4l2YcbcrEncDefault        = 0
	v4l2YcbcrEnc601            = 1
	v4l2YcbcrEnc709            = 2
	v4l2YcbcrEncXV601          = 3
	v4l2YcbcrEncXV709          = 4
	v4l2YcbcrEncSYCC           = 5
	v4l2YcbcrEncBT2020         = 6
	v4l2YcbcrEncBT2020ConstLum = 7
	v4l2YcbcrEncSMPTE240M      = 8

	v4l2QuantizationDefault   = 0
	v4l2QuantizationFullRange = 1
	v4l2QuantizationLimRange  = 2
)

// Control classes, ids and values (v4l2-controls.h).
const (
	ctrlClassUser  = 0x00980000
	ctrlClassCodec = 0x00990000
	cidBase        = ctrlClassUser | 0x900
	cidCodecBase   = ctrlClassCodec | 0x900

	cidMinBuffersForCapture = cidBase + 39
	cidMinBuffersForOutput  = cidBase + 40

	cidGOPSize            = cidCodecBase + 203
	cidBitrateMode        = cidCodecBase + 206
	cidBitrate            = cidCodecBase + 207
	cidBitratePeak        = cidCodecBase + 208
	cidFrameRCEnable      = cidCodecBase + 215
	cidHeaderMode         = cidCodecBase + 216
	cidMBRCEnable         = cidCodecBase + 218
	cidRepeatSeqHeader    = cidCodecBase + 226
	cidForceKeyFrame      = cidCodecBase + 229
	cidH264MinQP          = cidCodecBase + 353
	cidH264MaxQP          = cidCodecBase + 354
	cidH264IPeriod        = cidCodecBase + 358
	cidH264Level          = cidCodecBase + 359
	cidH264Profile        = cidCodecBase + 363
	cidVPXMinQP           = cidCodecBase + 507
	cidVPXMaxQP           = cidCodecBase + 508
	cidHEVCMinQP          = cidCodecBase + 600
	cidHEVCMaxQP          = cidCodecBase + 601
	cidPrependSPSPPSToIDR = cidCodecBase + 644
	cidDecDisplayDelay    = cidCodecBase + 653
	cidDecDisplayDelayOn  = cidCodecBase + 654

	bitrateModeVBR = 0
	bitrateModeCBR = 1

	headerModeSeparate         = 0
	headerModeJoinedWith1stFrm = 1

	h264ProfileBaseline            = 0
	h264ProfileConstrainedBaseline = 1
	h264ProfileMain                = 2
	h264ProfileHigh                = 4

	ctrlFlagDisabled = 0x0001
	ctrlFlagReadOnly = 0x0004
	ctrlFlagInactive = 0x0010
)

// fourcc returns the V4L2 pixel format code of a four-character string.
func fourcc(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

// fourccString renders a pixel format code for messages (non-printable
// bytes become '?').
func fourccString(f uint32) string {
	b := []byte{byte(f), byte(f >> 8), byte(f >> 16), byte(f >> 24)}
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

// Pixel formats.
var (
	pixH264    = fourcc("H264")
	pixHEVC    = fourcc("HEVC")
	pixVP8     = fourcc("VP80")
	pixVP9     = fourcc("VP90")
	pixAV1     = fourcc("AV01") // stateful AV1 (AV1F is the stateless parsed format)
	pixNV12    = fourcc("NV12")
	pixNV21    = fourcc("NV21")
	pixNV12M   = fourcc("NM12")
	pixNV21M   = fourcc("NM21")
	pixYUV420  = fourcc("YU12")
	pixYVU420  = fourcc("YV12")
	pixYUV420M = fourcc("YM12")
	pixYVU420M = fourcc("YM21")
)

const (
	maxPlanes = 8 // VIDEO_MAX_PLANES
)

type v4l2Capability struct {
	Driver       [16]byte
	Card         [32]byte
	BusInfo      [32]byte
	Version      uint32
	Capabilities uint32
	DeviceCaps   uint32
	Reserved     [3]uint32
}

type v4l2Fmtdesc struct {
	Index       uint32
	Type        uint32
	Flags       uint32
	Description [32]byte
	Pixelformat uint32
	MbusCode    uint32
	Reserved    [3]uint32
}

// v4l2Frmsizeenum: U holds discrete {width, height} or stepwise
// {min_width, max_width, step_width, min_height, max_height, step_height}.
type v4l2Frmsizeenum struct {
	Index       uint32
	PixelFormat uint32
	Type        uint32
	U           [6]uint32
	Reserved    [2]uint32
}

type v4l2PixFormat struct {
	Width        uint32
	Height       uint32
	Pixelformat  uint32
	Field        uint32
	Bytesperline uint32
	Sizeimage    uint32
	Colorspace   uint32
	Priv         uint32
	Flags        uint32
	YcbcrEnc     uint32
	Quantization uint32
	XferFunc     uint32
}

// v4l2PlanePixFormat and v4l2PixFormatMplane are __packed in C; their
// natural Go layout has no holes, so the sizes (20 and 192) match.
type v4l2PlanePixFormat struct {
	Sizeimage    uint32
	Bytesperline uint32
	Reserved     [6]uint16
}

type v4l2PixFormatMplane struct {
	Width        uint32
	Height       uint32
	Pixelformat  uint32
	Field        uint32
	Colorspace   uint32
	PlaneFmt     [maxPlanes]v4l2PlanePixFormat
	NumPlanes    uint8
	Flags        uint8
	YcbcrEnc     uint8
	Quantization uint8
	XferFunc     uint8
	Reserved     [7]uint8
}

// v4l2Format: the fmt union holds struct v4l2_window (pointers), so it is
// pointer-aligned: offset 8 on 64-bit ports, 4 on 32-bit ones.
type v4l2Format struct {
	Type uint32
	_    [ptrSize - 4]byte
	Fmt  [200]byte
}

func (f *v4l2Format) pix() *v4l2PixFormat { return (*v4l2PixFormat)(unsafe.Pointer(&f.Fmt[0])) }
func (f *v4l2Format) pixMp() *v4l2PixFormatMplane {
	return (*v4l2PixFormatMplane)(unsafe.Pointer(&f.Fmt[0]))
}

type v4l2Requestbuffers struct {
	Count        uint32
	Type         uint32
	Memory       uint32
	Capabilities uint32
	Flags        uint8
	Reserved     [3]uint8
}

// v4l2Plane: m is a union of __u32 mem_offset, unsigned long userptr and
// __s32 fd; M holds it (mem_offset is its low 32 bits on these
// little-endian ports).
type v4l2Plane struct {
	Bytesused  uint32
	Length     uint32
	M          uintptr
	DataOffset uint32
	Reserved   [11]uint32
}

type v4l2Timeval struct {
	Sec  int // C long
	Usec int // C long
}

type v4l2Timecode struct {
	Type     uint32
	Flags    uint32
	Frames   uint8
	Seconds  uint8
	Minutes  uint8
	Hours    uint8
	Userbits [4]uint8
}

// v4l2Buffer: M is the union of __u32 offset, unsigned long userptr,
// struct v4l2_plane *planes and __s32 fd. RequestFD shares its slot with
// a reserved __u32.
type v4l2Buffer struct {
	Index     uint32
	Type      uint32
	Bytesused uint32
	Flags     uint32
	Field     uint32
	Timestamp v4l2Timeval
	Timecode  v4l2Timecode
	Sequence  uint32
	Memory    uint32
	M         uintptr
	Length    uint32
	Reserved2 uint32
	RequestFD int32
}

// v4l2Event: see evPad / evTail in abi_<arch>.go.
type v4l2Event struct {
	Type      uint32
	_         [evPad]byte
	U         [64]byte
	Pending   uint32
	Sequence  uint32
	Timestamp [2]int // struct timespec {tv_sec, tv_nsec}, C longs
	ID        uint32
	// Reserved is __u32 reserved[8], plus evTail/4 words of trailing
	// padding (a trailing zero-size field would make Go pad the struct).
	Reserved [8 + evTail/4]uint32
}

type v4l2EventSubscription struct {
	Type     uint32
	ID       uint32
	Flags    uint32
	Reserved [5]uint32
}

// v4l2ExtControl is __packed in C (20 bytes everywhere): the 8-byte
// value union sits at offset 12. Only 32-bit values are used here: Value
// is the union's low half, ValueHi its high half.
type v4l2ExtControl struct {
	ID        uint32
	Size      uint32
	Reserved2 uint32
	Value     int32
	ValueHi   uint32
}

type v4l2ExtControls struct {
	Which     uint32 // ctrl_class
	Count     uint32
	ErrorIdx  uint32
	RequestFD int32
	Reserved  uint32
	Controls  *v4l2ExtControl
}

type v4l2Control struct {
	ID    uint32
	Value int32
}

type v4l2Queryctrl struct {
	ID           uint32
	Type         uint32
	Name         [32]byte
	Minimum      int32
	Maximum      int32
	Step         int32
	DefaultValue int32
	Flags        uint32
	Reserved     [2]uint32
}

// v4l2DecoderCmd: the union (stop.pts __u64, start {speed, format}, raw
// data[16]) starts at offset 8 on every port.
type v4l2DecoderCmd struct {
	Cmd   uint32
	Flags uint32
	Raw   [16]uint32
}

type v4l2EncoderCmd struct {
	Cmd   uint32
	Flags uint32
	Raw   [8]uint32
}

type v4l2Rect struct {
	Left   int32
	Top    int32
	Width  uint32
	Height uint32
}

type v4l2Selection struct {
	Type     uint32
	Target   uint32
	Flags    uint32
	R        v4l2Rect
	Reserved [9]uint32
}

type v4l2Fract struct {
	Numerator   uint32
	Denominator uint32
}

type v4l2Outputparm struct {
	Capability   uint32
	Outputmode   uint32
	Timeperframe v4l2Fract
	Extendedmode uint32
	Writebuffers uint32
	Reserved     [4]uint32
}

type v4l2Streamparm struct {
	Type uint32
	Parm [200]byte // union {v4l2_captureparm, v4l2_outputparm, raw_data[200]}
}

func (p *v4l2Streamparm) output() *v4l2Outputparm {
	return (*v4l2Outputparm)(unsafe.Pointer(&p.Parm[0]))
}

// ioctl request numbers.
const (
	vidiocQuerycap        = iocRead<<30 | unsafe.Sizeof(v4l2Capability{})<<16 | 'V'<<8 | 0
	vidiocEnumFmt         = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Fmtdesc{})<<16 | 'V'<<8 | 2
	vidiocGFmt            = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Format{})<<16 | 'V'<<8 | 4
	vidiocSFmt            = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Format{})<<16 | 'V'<<8 | 5
	vidiocReqbufs         = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Requestbuffers{})<<16 | 'V'<<8 | 8
	vidiocQuerybuf        = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Buffer{})<<16 | 'V'<<8 | 9
	vidiocQbuf            = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Buffer{})<<16 | 'V'<<8 | 15
	vidiocDqbuf           = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Buffer{})<<16 | 'V'<<8 | 17
	vidiocStreamon        = iocWrite<<30 | unsafe.Sizeof(int32(0))<<16 | 'V'<<8 | 18
	vidiocStreamoff       = iocWrite<<30 | unsafe.Sizeof(int32(0))<<16 | 'V'<<8 | 19
	vidiocGParm           = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Streamparm{})<<16 | 'V'<<8 | 21
	vidiocSParm           = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Streamparm{})<<16 | 'V'<<8 | 22
	vidiocGCtrl           = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Control{})<<16 | 'V'<<8 | 27
	vidiocQueryctrl       = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Queryctrl{})<<16 | 'V'<<8 | 36
	vidiocSExtCtrls       = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2ExtControls{})<<16 | 'V'<<8 | 72
	vidiocEnumFramesizes  = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Frmsizeenum{})<<16 | 'V'<<8 | 74
	vidiocEncoderCmd      = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2EncoderCmd{})<<16 | 'V'<<8 | 77
	vidiocDqevent         = iocRead<<30 | unsafe.Sizeof(v4l2Event{})<<16 | 'V'<<8 | 89
	vidiocSubscribeEvent  = iocWrite<<30 | unsafe.Sizeof(v4l2EventSubscription{})<<16 | 'V'<<8 | 90
	vidiocGSelection      = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Selection{})<<16 | 'V'<<8 | 94
	vidiocSSelection      = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2Selection{})<<16 | 'V'<<8 | 95
	vidiocDecoderCmd      = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2DecoderCmd{})<<16 | 'V'<<8 | 96
	vidiocTryDecoderCmd   = (iocRead|iocWrite)<<30 | unsafe.Sizeof(v4l2DecoderCmd{})<<16 | 'V'<<8 | 97
	vidiocUnsubscribeEvnt = iocWrite<<30 | unsafe.Sizeof(v4l2EventSubscription{})<<16 | 'V'<<8 | 91
)
