package windows

// Portable parts of the Windows capture backend (capture_wasapi_windows.go,
// capture_mf_windows.go, capture_screen_windows.go, devices_windows.go):
// GUIDs, COM vtable slots, the WAVEFORMATEX(TENSIBLE) codec and the PCM
// converter, Media Foundation media type decoding, the layout of a locked
// frame buffer, the bounded audio capture ring, device id syntax, the
// window-list filter, mouse pointer compositing and thumbnail scaling.
// Everything the OS hands us here (mix formats, media types, buffer
// pitches, pointer shapes) is treated as hostile. No Win32 calls: this file
// is unit-tested and fuzzed on every OS.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// capGUID is a Windows GUID (same memory layout).
type capGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func mkCapGUID(d1 uint32, d2, d3 uint16, d4 ...byte) capGUID {
	g := capGUID{Data1: d1, Data2: d2, Data3: d3}
	copy(g.Data4[:], d4)
	return g
}

// fourccGUID is the Media Foundation / KS subtype GUID of a FOURCC (or a
// D3DFORMAT number): {XXXXXXXX-0000-0010-8000-00AA00389B71}.
func fourccGUID(d1 uint32) capGUID {
	return mkCapGUID(d1, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
}

func fourcc(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

func (g capGUID) String() string {
	return fmt.Sprintf("{%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X}", g.Data1, g.Data2, g.Data3,
		g.Data4[0], g.Data4[1], g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7])
}

// guidFromBytes decodes a GUID from its 16-byte memory form.
func guidFromBytes(b []byte) (capGUID, bool) {
	if len(b) < 16 {
		return capGUID{}, false
	}
	var g capGUID
	g.Data1 = binary.LittleEndian.Uint32(b)
	g.Data2 = binary.LittleEndian.Uint16(b[4:])
	g.Data3 = binary.LittleEndian.Uint16(b[6:])
	copy(g.Data4[:], b[8:16])
	return g, true
}

// --- GUIDs -----------------------------------------------------------------

var (
	capIIDUnknown = mkCapGUID(0x00000000, 0x0000, 0x0000, 0xC0, 0, 0, 0, 0, 0, 0, 0x46)

	// Core Audio.
	iidIAudioClient2       = mkCapGUID(0x726778CD, 0xF60A, 0x4EDA, 0x82, 0xDE, 0xE4, 0x76, 0x10, 0xCD, 0x78, 0xAA)
	iidIAudioCaptureClient = mkCapGUID(0xC8ADBD64, 0xE71E, 0x48A0, 0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17)
	iidIAudioEffectsMgr    = mkCapGUID(0x4460B3AE, 0x4B44, 0x4527, 0x86, 0x76, 0x75, 0x48, 0xA8, 0xAC, 0xD2, 0x60)
	ksSubtypePCM           = fourccGUID(1)
	ksSubtypeFloat         = fourccGUID(3)

	// Audio effect types reported by IAudioEffectsManager (and APOs).
	audioEffectAEC = mkCapGUID(0x6F64ADBE, 0x8211, 0x11E2, 0x8C, 0x70, 0x2C, 0x27, 0xD7, 0xF0, 0x01, 0xFA)
	audioEffectNS  = mkCapGUID(0x6F64ADBF, 0x8211, 0x11E2, 0x8C, 0x70, 0x2C, 0x27, 0xD7, 0xF0, 0x01, 0xFA)
	audioEffectAGC = mkCapGUID(0x6F64ADC0, 0x8211, 0x11E2, 0x8C, 0x70, 0x2C, 0x27, 0xD7, 0xF0, 0x01, 0xFA)

	// Property keys (fmtid; the pid is a separate constant).
	pkeyDeviceFriendlyName = mkCapGUID(0xA45C254E, 0xDF1C, 0x4EFD, 0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0) // pid 14
	pkeyAudioEngineDevFmt  = mkCapGUID(0xF19F064D, 0x082C, 0x4E27, 0xBC, 0x73, 0x68, 0x82, 0xA1, 0xBB, 0x8C, 0x4E) // pid 0
	// noContainerID is the container of devices built into the machine
	// (no physical product to group by).
	noContainerID = mkCapGUID(0x00000000, 0x0000, 0x0000, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)

	pkeyDeviceContainerID = mkCapGUID(0x8C7ED206, 0x3F8A, 0x4827, 0xB3, 0xAB, 0xAE, 0x9E, 0x1F, 0xAE, 0xFC, 0x6C) // pid 2

	// Media Foundation attributes and types.
	mfMTMajorType          = mkCapGUID(0x48EBA18E, 0xF8C9, 0x4687, 0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F)
	mfMTSubtype            = mkCapGUID(0xF7E34C9A, 0x42E8, 0x4714, 0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5)
	mfMTFrameSize          = mkCapGUID(0x1652C33D, 0xD6B2, 0x4012, 0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D)
	mfMTFrameRate          = mkCapGUID(0xC459A2E8, 0x3D2C, 0x4E44, 0xB1, 0x32, 0xFE, 0xE5, 0x15, 0x6C, 0x7B, 0xB0)
	mfMTDefaultStride      = mkCapGUID(0x644B4E48, 0x1E02, 0x4516, 0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6)
	mfMediaTypeVideo       = fourccGUID(fourcc("vids"))
	mfDevSourceType        = mkCapGUID(0xC60AC5FE, 0x252A, 0x478F, 0xA0, 0xEF, 0xBC, 0x8F, 0xA5, 0xF7, 0xCA, 0xD3)
	mfDevSourceVidcap      = mkCapGUID(0x8AC3587A, 0x4AE7, 0x42D8, 0x99, 0xE0, 0x0A, 0x60, 0x13, 0xEE, 0xF9, 0x0F)
	mfDevSourceSymLink     = mkCapGUID(0x58F0AAD8, 0x22BF, 0x4F8A, 0xBB, 0x3D, 0xD2, 0xC4, 0x97, 0x8C, 0x6E, 0x2F)
	mfDevSourceFriendly    = mkCapGUID(0x60D0E559, 0x52F8, 0x4FA2, 0xBB, 0xCE, 0xAC, 0xDB, 0x34, 0xA8, 0xEC, 0x01)
	mfReaderAsyncCallback  = mkCapGUID(0x1E3DBEAC, 0xBB43, 0x4C35, 0xB5, 0x07, 0xCD, 0x64, 0x44, 0x64, 0xC9, 0x65)
	mfReadwriteDisableConv = mkCapGUID(0x98D5B065, 0x1374, 0x4847, 0x8D, 0x5D, 0x31, 0x52, 0x0F, 0xEE, 0x71, 0x56)
	mfReaderDisableDXVA    = mkCapGUID(0xAA456CFD, 0x3943, 0x4A1E, 0xA7, 0x7D, 0x18, 0x38, 0xC0, 0xEA, 0x2E, 0x35)
	iidIMFSourceReaderCB   = mkCapGUID(0xDEEC8D99, 0xFA1D, 0x4D82, 0x84, 0xC2, 0x2C, 0x89, 0x69, 0x94, 0x48, 0x67)
	iidIMFMediaSource      = mkCapGUID(0x279A808D, 0xAEC7, 0x40C8, 0x9C, 0x6B, 0xA6, 0xB4, 0x92, 0xC7, 0x8A, 0x66)
	iidIMF2DBuffer         = mkCapGUID(0x7DC9D5F9, 0x9ED9, 0x44EC, 0x9B, 0xBF, 0x06, 0x00, 0xBB, 0x58, 0x9F, 0xBB)
	iidIMF2DBuffer2        = mkCapGUID(0x33AE5EA6, 0x4316, 0x436F, 0x8D, 0xDD, 0xD7, 0x3D, 0x22, 0xF8, 0x29, 0xEC)

	mfSubNV12  = fourccGUID(fourcc("NV12"))
	mfSubYUY2  = fourccGUID(fourcc("YUY2"))
	mfSubUYVY  = fourccGUID(fourcc("UYVY"))
	mfSubMJPG  = fourccGUID(fourcc("MJPG"))
	mfSubI420  = fourccGUID(fourcc("I420"))
	mfSubIYUV  = fourccGUID(fourcc("IYUV"))
	mfSubRGB32 = fourccGUID(22) // D3DFMT_X8R8G8B8
	mfSubARGB  = fourccGUID(21) // D3DFMT_A8R8G8B8
	mfSubRGB24 = fourccGUID(20) // D3DFMT_R8G8B8

	// Device interface classes of cameras (CM_Register_Notification).
	ksCategoryVideoCamera = mkCapGUID(0xE5323777, 0xF976, 0x4F5B, 0x9B, 0x55, 0xB9, 0x46, 0x99, 0xC4, 0x6E, 0x44)
	ksCategoryVideo       = mkCapGUID(0x6994AD05, 0x93EF, 0x11D0, 0xA3, 0xCC, 0x00, 0xA0, 0xC9, 0x22, 0x31, 0x96)

	// DXGI / D3D11.
	iidIDXGIFactory1   = mkCapGUID(0x770AAE78, 0xF26F, 0x4DBA, 0xA8, 0x29, 0x25, 0x3C, 0x83, 0xD1, 0xB3, 0x87)
	iidIDXGIOutput5    = mkCapGUID(0x80A07424, 0xAB52, 0x42EB, 0x83, 0x3C, 0x0C, 0x42, 0xFD, 0x28, 0x2D, 0x98)
	iidIDXGIOutput1    = mkCapGUID(0x00CDDEA8, 0x939B, 0x4B83, 0xA3, 0x40, 0xA6, 0x85, 0x22, 0x66, 0x66, 0xCC)
	iidID3D11Texture2D = mkCapGUID(0x6F15AAF2, 0xD208, 0x4E89, 0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C)
)

// Property ids of the keys above.
const (
	pidDeviceFriendlyName   = 14
	pidAudioEngineDevFormat = 0
	pidDeviceContainerID    = 2
)

// propVariant is a PROPVARIANT (16 bytes on 32-bit, 24 on 64-bit): the
// value union starts at offset 8; a BLOB is {cbSize uint32; pBlobData}.
type propVariant struct {
	vt uint16
	_  [3]uint16
	v1 uintptr
	v2 uintptr
}

// propertyKey is a PROPERTYKEY (20 bytes).
type propertyKey struct {
	fmtid capGUID
	pid   uint32
}

// --- COM vtable slots ----------------------------------------------------------
//
// Indexes into the vtables, counting IUnknown's three methods. The tests
// check them against the method order of the SDK headers.

const (
	// IMMDeviceEnumerator
	vtEnumEnumAudioEndpoints = 3
	vtEnumGetDevice          = 5
	// IMMDeviceCollection
	vtCollGetCount = 3
	vtCollItem     = 4
	// IMMDevice
	vtDeviceOpenPropertyStore = 4
	vtDeviceGetState          = 6
	// IPropertyStore
	vtPropsGetValue = 5
	// IAudioClient (and IAudioClient2)
	vtClientGetMixFormat        = 8
	vtClient2SetClientProperies = 16
	// IAudioCaptureClient
	vtCaptureGetBuffer         = 3
	vtCaptureReleaseBuffer     = 4
	vtCaptureGetNextPacketSize = 5
	// IAudioEffectsManager
	vtEffectsGetAudioEffects = 5

	// IMFAttributes (also the base of IMFActivate, IMFMediaType, IMFSample)
	vtAttrGetUINT32           = 7
	vtAttrGetUINT64           = 8
	vtAttrGetGUID             = 10
	vtAttrGetAllocatedString  = 13
	vtAttrSetUINT32           = 21
	vtAttrSetGUID             = 24
	vtAttrSetString           = 25
	vtAttrSetUnknown          = 27
	vtActivateActivateObject  = 33
	vtActivateShutdownObject  = 34
	vtSampleGetBufferCount    = 39
	vtSampleGetBufferByIndex  = 40
	vtSampleConvertContiguous = 41
	// IMFMediaSource
	vtSourceShutdown = 12
	// IMFSourceReader
	vtReaderSetStreamSelection   = 4
	vtReaderGetNativeMediaType   = 5
	vtReaderGetCurrentMediaType  = 6
	vtReaderSetCurrentMediaType  = 7
	vtReaderReadSample           = 9
	vtReaderGetServiceForStream  = 11
	vtMediaBufferLock            = 3
	vtMediaBufferUnlock          = 4
	vtMediaBufferGetCurrentLen   = 5
	vt2DBufferLock2D             = 3
	vt2DBufferUnlock2D           = 4
	vt2DBufferGetContiguousLen   = 7
	vt2DBuffer2Lock2DSize        = 10
	vtQueryInterface             = 0
	vtAddRef                     = 1
	vtSourceReaderCBOnReadSample = 3

	// DXGI
	vtObjectGetParent           = 6
	vtFactory1EnumAdapters1     = 12
	vtAdapterEnumOutputs        = 7
	vtAdapter1GetDesc1          = 10
	vtOutputGetDesc             = 7
	vtOutput1DuplicateOutput    = 22
	vtOutput5DuplicateOutput1   = 26
	vtDuplGetDesc               = 7
	vtDuplAcquireNextFrame      = 8
	vtDuplGetFramePointerShape  = 11
	vtDuplReleaseFrame          = 14
	vtD3DDeviceCreateTexture2D  = 5
	vtD3DDeviceGetImmediateCtx  = 40
	vtD3DContextMap             = 14
	vtD3DContextUnmap           = 15
	vtD3DContextCopyResource    = 47
	vtD3DTexture2DGetDesc       = 10
	vtD3DDeviceGetRemovedReason = 39
)

// --- HRESULTs and flags ------------------------------------------------------

const (
	hrEAccessDenied   = 0x80070005
	hrEInvalidArg     = 0x80070057
	hrEOutOfMemory    = 0x8007000E
	hrENotImpl        = 0x80004001
	hrEFail           = 0x80004005
	hrDeviceNotConn   = 0x8007048F // HRESULT_FROM_WIN32(ERROR_DEVICE_NOT_CONNECTED)
	hrDeviceRemoved   = 0x80070651 // HRESULT_FROM_WIN32(ERROR_DEVICE_REMOVED)
	hrGenFailure      = 0x8007001F // HRESULT_FROM_WIN32(ERROR_GEN_FAILURE)
	hrDeviceInUse     = 0x80070020 // HRESULT_FROM_WIN32(ERROR_SHARING_VIOLATION)
	hrBusy            = 0x800700AA // HRESULT_FROM_WIN32(ERROR_BUSY)
	audclntEWrongEP   = 0x88890013 // AUDCLNT_E_WRONG_ENDPOINT_TYPE
	audclntEBufErr    = 0x88890018 // AUDCLNT_E_BUFFER_ERROR
	audclntEExclusive = 0x88890012 // AUDCLNT_E_EXCLUSIVE_MODE_NOT_ALLOWED
	audclntEOutOfOrd  = 0x88890007 // AUDCLNT_E_OUT_OF_ORDER
	audclntEBufSize   = 0x88890016 // AUDCLNT_E_BUFFER_SIZE_ERROR

	mfENoMoreTypes        = 0xC00D36B9
	mfEInvalidStreamNum   = 0xC00D36B3
	mfEShutdown           = 0xC00D3E85
	mfEHWMFTFailedStart   = 0xC00D3704
	mfEVideoRecDevInvalid = 0xC00DABE0
	mfEVideoRecDevPreempt = 0xC00DABE1
	mfENotAvailable       = 0xC00D36B4 // MF_E_NOT_AVAILABLE
	mfEAttributeNotFound  = 0xC00D36E6 // MF_E_ATTRIBUTENOTFOUND

	dxgiErrorAccessLost     = 0x887A0026
	dxgiErrorWaitTimeout    = 0x887A0027
	dxgiErrorUnsupported    = 0x887A0004
	dxgiErrorNotFound       = 0x887A0002
	dxgiErrorNotCurrAvail   = 0x887A0022
	dxgiErrorSessionDiscon  = 0x887A0028
	dxgiErrorDeviceRemoved  = 0x887A0005
	dxgiErrorDeviceReset    = 0x887A0007
	dxgiErrorInvalidCall    = 0x887A0001
	dxgiErrorModeChangeProg = 0x887A0025

	mfSourceReaderFirstVideo = 0xFFFFFFFC
	mfSourceReaderAllStreams = 0xFFFFFFFE
	mfReaderFlagError        = 0x1
	mfReaderFlagEndOfStream  = 0x2
	mfReaderFlagNewStream    = 0x4
	mfReaderFlagNativeChange = 0x10
	mfReaderFlagCurrentChng  = 0x20
	mfReaderFlagStreamTick   = 0x100
)

// --- WAVEFORMATEX(TENSIBLE) --------------------------------------------------

const (
	waveTagPCM        = 1
	waveTagFloat      = 3
	waveTagExtensible = 0xFFFE

	waveFormatExSize  = 18 // WAVEFORMATEX without the extension
	waveFormatExtSize = 40 // WAVEFORMATEXTENSIBLE

	maxWaveChannels = 32
	minWaveRate     = 1000
	maxWaveRate     = 768000
)

var errWaveFormat = errors.New("wasapi: unsupported wave format")

// waveFormat is a decoded mix or device format.
type waveFormat struct {
	Float      bool
	Bits       int // container bits per sample: 8, 16, 24, 32 or 64
	ValidBits  int
	Channels   int
	Rate       int
	BlockAlign int
	Mask       uint32
}

// parseWaveFormat decodes a WAVEFORMATEX or WAVEFORMATEXTENSIBLE blob (as
// returned by IAudioClient::GetMixFormat or the endpoint's device format
// property). Only PCM integer and IEEE float formats are accepted.
func parseWaveFormat(b []byte) (waveFormat, error) {
	var f waveFormat
	if len(b) < waveFormatExSize-2 { // PCMWAVEFORMAT (16 bytes) has no cbSize
		return f, errWaveFormat
	}
	le := binary.LittleEndian
	tag := le.Uint16(b)
	f.Channels = int(le.Uint16(b[2:]))
	f.Rate = int(le.Uint32(b[4:]))
	f.BlockAlign = int(le.Uint16(b[12:]))
	f.Bits = int(le.Uint16(b[14:]))
	f.ValidBits = f.Bits
	switch tag {
	case waveTagPCM:
	case waveTagFloat:
		f.Float = true
	case waveTagExtensible:
		if len(b) < waveFormatExtSize || le.Uint16(b[16:]) < waveFormatExtSize-waveFormatExSize {
			return f, errWaveFormat
		}
		if vb := int(le.Uint16(b[18:])); vb != 0 {
			f.ValidBits = vb
		}
		f.Mask = le.Uint32(b[20:])
		sub, _ := guidFromBytes(b[24:40])
		switch sub {
		case ksSubtypePCM:
		case ksSubtypeFloat:
			f.Float = true
		default:
			return f, errWaveFormat
		}
	default:
		return f, errWaveFormat
	}
	if f.Channels < 1 || f.Channels > maxWaveChannels || f.Rate < minWaveRate || f.Rate > maxWaveRate {
		return f, errWaveFormat
	}
	if f.Float {
		if f.Bits != 32 && f.Bits != 64 {
			return f, errWaveFormat
		}
	} else if f.Bits != 8 && f.Bits != 16 && f.Bits != 24 && f.Bits != 32 {
		return f, errWaveFormat
	}
	if f.ValidBits < 1 || f.ValidBits > f.Bits || f.BlockAlign != f.Channels*f.Bits/8 {
		return f, errWaveFormat
	}
	return f, nil
}

// encodeFloatFormat returns the WAVEFORMATEXTENSIBLE blob of interleaved
// float32 at rate and channels.
func encodeFloatFormat(rate, channels int, mask uint32) []byte {
	b := make([]byte, waveFormatExtSize)
	le := binary.LittleEndian
	le.PutUint16(b, waveTagExtensible)
	le.PutUint16(b[2:], uint16(channels))
	le.PutUint32(b[4:], uint32(rate))
	le.PutUint32(b[8:], uint32(rate*channels*4))
	le.PutUint16(b[12:], uint16(channels*4))
	le.PutUint16(b[14:], 32)
	le.PutUint16(b[16:], waveFormatExtSize-waveFormatExSize)
	le.PutUint16(b[18:], 32)
	le.PutUint32(b[20:], mask)
	g := ksSubtypeFloat
	le.PutUint32(b[24:], g.Data1)
	le.PutUint16(b[28:], g.Data2)
	le.PutUint16(b[30:], g.Data3)
	copy(b[32:], g.Data4[:])
	return b
}

// defaultChannelMask is the WAVE speaker mask of a channel count (1 to 8).
func defaultChannelMask(ch int) uint32 {
	switch ch {
	case 1:
		return 0x4 // front center
	case 2:
		return 0x3
	case 3:
		return 0x7
	case 4:
		return 0x33
	case 5:
		return 0x37
	case 6:
		return 0x3F
	case 7:
		return 0x13F
	case 8:
		return 0x63F
	}
	return 0
}

// pcmConverter turns captured packets of an arbitrary PCM/float format into
// interleaved float32 at the requested rate and channel count: sample
// decoding, channel mapping (average down to mono, first channels for
// stereo, repeat up) and linear resampling. It keeps state across packets.
type pcmConverter struct {
	in      waveFormat
	outRate int
	outCh   int
	frame   []float32 // one decoded input frame
	mapped  []float32 // decoded + mapped packet at the input rate
	rs      linResampler
}

func newPCMConverter(in waveFormat, outRate, outCh int) *pcmConverter {
	c := &pcmConverter{in: in, outRate: outRate, outCh: outCh, frame: make([]float32, in.Channels)}
	c.rs = linResampler{ch: outCh, step: float64(in.Rate) / float64(outRate), prev: make([]float32, outCh)}
	return c
}

// identity reports whether packets need no conversion at all.
func (c *pcmConverter) identity() bool {
	return c.in.Float && c.in.Bits == 32 && c.in.Channels == c.outCh && c.in.Rate == c.outRate
}

// convert decodes frames frames of src (shorter src is truncated to whole
// frames) and appends the converted samples to dst.
func (c *pcmConverter) convert(dst []float32, src []byte, frames int) []float32 {
	ba := c.in.BlockAlign
	if frames < 0 || ba <= 0 {
		return dst
	}
	frames = min(frames, len(src)/ba)
	if c.identity() {
		for i := 0; i < frames*c.outCh; i++ {
			dst = append(dst, clampSample(math.Float32frombits(binary.LittleEndian.Uint32(src[i*4:]))))
		}
		return dst
	}
	c.mapped = c.mapped[:0]
	bps := c.in.Bits / 8
	for i := 0; i < frames; i++ {
		fr := src[i*ba : (i+1)*ba]
		for ch := range c.frame {
			c.frame[ch] = decodeSample(fr[ch*bps:(ch+1)*bps], c.in.Float)
		}
		c.mapped = mapChannels(c.mapped, c.frame, c.outCh)
	}
	if c.in.Rate == c.outRate {
		return append(dst, c.mapped...)
	}
	return c.rs.process(dst, c.mapped)
}

// silence appends frames frames of silence at the input rate.
func (c *pcmConverter) silence(dst []float32, frames int) []float32 {
	if frames <= 0 {
		return dst
	}
	if c.in.Rate == c.outRate {
		for i := 0; i < frames*c.outCh; i++ {
			dst = append(dst, 0)
		}
		return dst
	}
	c.mapped = c.mapped[:0]
	for i := 0; i < frames*c.outCh; i++ {
		c.mapped = append(c.mapped, 0)
	}
	return c.rs.process(dst, c.mapped)
}

func clampSample(v float32) float32 {
	if v != v { // NaN
		return 0
	}
	return max(-1, min(v, 1))
}

// decodeSample decodes one little-endian sample of len(b) bytes.
func decodeSample(b []byte, float bool) float32 {
	le := binary.LittleEndian
	switch len(b) {
	case 1:
		return float32(int(b[0])-128) / 128
	case 2:
		return float32(int16(le.Uint16(b))) / 32768
	case 3:
		v := int32(uint32(b[0])<<8|uint32(b[1])<<16|uint32(b[2])<<24) >> 8
		return float32(v) / 8388608
	case 4:
		if float {
			return clampSample(math.Float32frombits(le.Uint32(b)))
		}
		return float32(float64(int32(le.Uint32(b))) / 2147483648)
	case 8:
		if float {
			v := math.Float64frombits(le.Uint64(b))
			if v != v {
				return 0
			}
			return float32(max(-1, min(v, 1)))
		}
	}
	return 0
}

// mapChannels appends in mapped to outCh channels.
func mapChannels(dst, in []float32, outCh int) []float32 {
	n := len(in)
	switch {
	case n == outCh:
		return append(dst, in...)
	case outCh == 1:
		var s float32
		for _, v := range in {
			s += v
		}
		return append(dst, s/float32(n))
	case n > outCh:
		return append(dst, in[:outCh]...)
	}
	for c := 0; c < outCh; c++ {
		dst = append(dst, in[c%n])
	}
	return dst
}

// linResampler is a streaming linear-interpolation resampler of
// interleaved frames.
type linResampler struct {
	ch   int
	step float64 // input frames per output frame
	t    float64 // position of the next output frame, in input frames after prev
	prev []float32
	have bool
}

// process consumes in (whole frames) and appends the output frames due.
func (r *linResampler) process(dst, in []float32) []float32 {
	ch := r.ch
	n := len(in) / ch
	if n == 0 || r.step <= 0 {
		return dst
	}
	if !r.have {
		copy(r.prev, in[:ch])
		r.have = true
	}
	// Virtual sequence x(0) = prev, x(k) = in[k-1].
	at := func(k, c int) float32 {
		if k == 0 {
			return r.prev[c]
		}
		return in[(k-1)*ch+c]
	}
	for {
		i := int(r.t)
		if i+1 > n {
			break
		}
		frac := float32(r.t - float64(i))
		for c := 0; c < ch; c++ {
			a, b := at(i, c), at(i+1, c)
			dst = append(dst, a+(b-a)*frac)
		}
		r.t += r.step
	}
	r.t -= float64(n)
	if r.t < 0 {
		r.t = 0
	}
	copy(r.prev, in[(n-1)*ch:n*ch])
	return dst
}

// --- audio capture ring ----------------------------------------------------------

// captureRing is the bounded FIFO between a capture thread (Write, never
// blocks; the oldest audio is dropped beyond the capacity) and Read
// (blocks until p is full, io.ReadFull style). It also carries the
// stream's terminal state.
type captureRing struct {
	ch int

	mu      sync.Mutex
	buf     []float32
	r, n    int   // read index and samples queued
	written int64 // frames ever written (including dropped ones)
	lastAt  time.Time
	err     error
	data    chan struct{} // poked on every write (cap 1)
	done    chan struct{}

	readMu sync.Mutex
}

func newCaptureRing(channels, frames int) *captureRing {
	return &captureRing{ch: channels, buf: make([]float32, channels*max(frames, 1)),
		data: make(chan struct{}, 1), done: make(chan struct{})}
}

// Write queues whole frames of p; at is when the last frame of p was
// captured. Writes after Close are ignored.
func (q *captureRing) Write(p []float32, at time.Time) {
	p = p[:len(p)/q.ch*q.ch]
	q.mu.Lock()
	if q.err != nil {
		q.mu.Unlock()
		return
	}
	q.written += int64(len(p) / q.ch)
	q.lastAt = at
	if len(p) > len(q.buf) {
		p = p[len(p)-len(q.buf):]
	}
	if over := q.n + len(p) - len(q.buf); over > 0 {
		q.r = (q.r + over) % len(q.buf)
		q.n -= over
	}
	w := (q.r + q.n) % len(q.buf)
	k := copy(q.buf[w:], p)
	copy(q.buf, p[k:])
	q.n += len(p)
	q.mu.Unlock()
	select {
	case q.data <- struct{}{}:
	default:
	}
}

// Read fills p completely (len(p) a positive multiple of the channel
// count) or returns the close error.
func (q *captureRing) Read(p []float32) (int, error) {
	if len(p) == 0 || len(p)%q.ch != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	q.readMu.Lock()
	defer q.readMu.Unlock()
	got := 0
	for {
		q.mu.Lock()
		if q.err != nil {
			err := q.err
			q.mu.Unlock()
			return 0, err
		}
		k := min(q.n, len(p)-got)
		for k > 0 {
			c := copy(p[got:got+k], q.buf[q.r:min(q.r+k, len(q.buf))])
			q.r = (q.r + c) % len(q.buf)
			q.n -= c
			got += c
			k -= c
		}
		q.mu.Unlock()
		if got == len(p) {
			return got, nil
		}
		select {
		case <-q.data:
		case <-q.done:
		}
	}
}

// Close ends the ring with err (first call wins) and reports whether this
// call closed it.
func (q *captureRing) Close(err error) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return false
	}
	q.err = err
	close(q.done)
	return true
}

func (q *captureRing) Err() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.err
}

func (q *captureRing) Done() <-chan struct{} { return q.done }

// Buffered returns the frames queued for Read.
func (q *captureRing) Buffered() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n / q.ch
}

// Position returns the frames written so far and when the last was captured.
func (q *captureRing) Position() (int64, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.written, q.lastAt
}

// --- Media Foundation media types --------------------------------------------------

// mfSubtypePix maps a native camera subtype to our pixel format
// (PixUnknown for subtypes we do not take: anything that would need an
// OS decoder or converter).
func mfSubtypePix(g capGUID) ptypes.PixelFormat {
	switch g {
	case mfSubNV12:
		return ptypes.PixNV12
	case mfSubYUY2:
		return ptypes.PixYUY2
	case mfSubUYVY:
		return ptypes.PixUYVY
	case mfSubMJPG:
		return ptypes.PixMJPEG
	case mfSubI420, mfSubIYUV:
		return ptypes.PixI420
	case mfSubRGB32, mfSubARGB:
		return ptypes.PixBGRA
	case mfSubRGB24:
		// MF RGB24 is B, G, R in memory: not our RGB24 order.
		return ptypes.PixUnknown
	}
	return ptypes.PixUnknown
}

// mfVideoFormat decodes MF_MT_SUBTYPE, MF_MT_FRAME_SIZE and MF_MT_FRAME_RATE
// (both packed as hi:lo 32-bit halves). ok is false when the type is not
// a usable native camera format.
func mfVideoFormat(sub capGUID, size, rate uint64, haveRate bool) (ptypes.VideoFormat, bool) {
	f := ptypes.VideoFormat{Pix: mfSubtypePix(sub), Width: int(uint32(size >> 32)), Height: int(uint32(size))}
	if f.Pix == ptypes.PixUnknown || f.Width <= 0 || f.Height <= 0 ||
		f.Width > ptypes.MaxVideoDimension || f.Height > ptypes.MaxVideoDimension {
		return ptypes.VideoFormat{}, false
	}
	if haveRate {
		f.FPS = ratioFPS(rate)
	}
	return f, true
}

// ratioFPS converts a packed MF ratio (numerator in the high half) to a
// frame rate rounded to 1/1000, 0 for nonsense.
func ratioFPS(r uint64) float64 {
	num, den := uint32(r>>32), uint32(r)
	if num == 0 || den == 0 {
		return 0
	}
	fps := float64(num) / float64(den)
	if fps > ptypes.MaxVideoFPS || fps < 0.01 {
		return 0
	}
	return math.Round(fps*1000) / 1000
}

// mfFormatEntry is a native media type of a camera stream.
type mfFormatEntry struct {
	Index  int
	Format ptypes.VideoFormat
}

// dedupFormats keeps the first entry of each distinct format, at most
// MaxVideoFormats.
func dedupFormats(in []mfFormatEntry) []mfFormatEntry {
	seen := map[ptypes.VideoFormat]bool{}
	out := in[:0:0]
	for _, e := range in {
		if seen[e.Format] || len(out) >= ptypes.MaxVideoFormats {
			continue
		}
		seen[e.Format] = true
		out = append(out, e)
	}
	return out
}

// --- frame buffer layout ----------------------------------------------------------

// maxFramePitch bounds a buffer pitch an OS buffer may report.
const maxFramePitch = 4 * ptypes.MaxVideoDimension * 2

var errFrameLayout = errors.New("mf: frame buffer does not match its format")

// frameLayout says where the planes of a frame lie in a locked buffer of
// memLen bytes. Offsets are relative to the start of that memory block.
type frameLayout struct {
	Off    [3]int
	Len    [3]int
	Stride [3]int
	// Flip: a single-plane bottom-up image; row r starts at
	// Off[0] - r*Stride[0] (Off[0] is the top row).
	Flip bool
}

// computeLayout finds the planes of a w x h frame of pix in a buffer of
// memLen bytes whose top row starts at scan0 with the given pitch
// (negative for bottom-up images, as IMF2DBuffer reports them). MJPEG
// frames use memLen bytes from offset 0. Every offset and length is
// checked against memLen.
func computeLayout(pix ptypes.PixelFormat, w, h, memLen, scan0, pitch int) (frameLayout, error) {
	return computeLayoutRows(pix, w, h, h, memLen, scan0, pitch)
}

// computeLayoutRows is computeLayout for planar buffers whose luma plane
// is allocated with rows >= h rows (hardware surfaces padded to a multiple
// of 16): the chroma planes start after rows rows.
func computeLayoutRows(pix ptypes.PixelFormat, w, h, rowsArg, memLen, scan0, pitch int) (frameLayout, error) {
	var l frameLayout
	if rowsArg < h || rowsArg > h+64 {
		return l, errFrameLayout
	}
	if w <= 0 || h <= 0 || w > ptypes.MaxVideoDimension || h > ptypes.MaxVideoDimension || memLen <= 0 {
		return l, errFrameLayout
	}
	if pix == ptypes.PixMJPEG {
		l.Len[0] = memLen
		return l, nil
	}
	n := pix.Planes()
	if n == 0 || pitch == 0 || pitch > maxFramePitch || pitch < -maxFramePitch || scan0 < 0 || scan0 >= memLen {
		return l, errFrameLayout
	}
	if pitch < 0 {
		if n != 1 {
			return l, errFrameLayout
		}
		st := -pitch
		ms := pix.MinStride(0, w)
		if st < ms || scan0+ms > memLen || scan0-st*(h-1) < 0 {
			return l, errFrameLayout
		}
		l.Off[0], l.Stride[0], l.Len[0], l.Flip = scan0, st, ms, true
		return l, nil
	}
	off := scan0
	for i := 0; i < n; i++ {
		st := pitch
		if i > 0 && pix == ptypes.PixI420 {
			st = (pitch + 1) / 2
		}
		ms, rows := pix.MinStride(i, w), pix.PlaneRows(i, h)
		if st < ms {
			return l, errFrameLayout
		}
		need := st*(rows-1) + ms
		if off > memLen || need > memLen-off {
			return l, errFrameLayout
		}
		l.Off[i], l.Stride[i], l.Len[i] = off, st, need
		off += st * pix.PlaneRows(i, rowsArg) // allocated rows (padded surfaces)
	}
	return l, nil
}

// paddedRows guesses the allocated luma rows of a planar 4:2:0 buffer:
// h, or h rounded up to 16 when the buffer is exactly that large.
func paddedRows(pix ptypes.PixelFormat, h, pitch, avail int) int {
	if pix.Planes() < 2 || pitch <= 0 || h%16 == 0 {
		return h
	}
	ah := (h + 15) &^ 15
	if avail == pitch*ah*3/2 {
		return ah
	}
	return h
}

// lock2DSpan returns the memory a w x h frame with the given pitch spans
// relative to the start of its top row (start <= 0, for bottom-up
// images), for buffers that report only a scanline pointer and a pitch.
func lock2DSpan(pix ptypes.PixelFormat, w, h, pitch int) (start, n int, ok bool) {
	scan0 := 0
	if pitch < 0 {
		if pitch < -maxFramePitch || h <= 0 || h > ptypes.MaxVideoDimension {
			return 0, 0, false
		}
		scan0 = -pitch * (h - 1)
	}
	l, err := computeLayout(pix, w, h, math.MaxInt32, scan0, pitch)
	if err != nil || pix == ptypes.PixMJPEG {
		return 0, 0, false
	}
	if l.Flip {
		return -scan0, scan0 + l.Len[0], true
	}
	end := 0
	for i := 0; i < 3; i++ {
		end = max(end, l.Off[i]+l.Len[i])
	}
	return 0, end, true
}

// contiguousScan0 returns the offset of the top row in a contiguous buffer
// of h rows of |pitch| bytes (the last row for bottom-up images).
func contiguousScan0(pitch, h int) int {
	if pitch >= 0 || h <= 0 {
		return 0
	}
	return -pitch * (h - 1)
}

// fillFrame points f's planes into mem according to l. For a flipped
// layout the rows are copied top-down into *scratch (grown as needed).
// It returns ErrCaptureFormat if the result does not validate.
func fillFrame(f *ptypes.RawFrame, mem []byte, l frameLayout, scratch *[]byte) error {
	w, h := f.Format.Width, f.Format.Height
	f.Planes, f.Strides = [3][]byte{}, [3]int{}
	if l.Flip {
		ms := l.Len[0]
		need := ms * h
		if cap(*scratch) < need {
			*scratch = make([]byte, need)
		}
		dst := (*scratch)[:need]
		for r := 0; r < h; r++ {
			o := l.Off[0] - r*l.Stride[0]
			if o < 0 || o+ms > len(mem) {
				return ptypes.ErrCaptureFormat
			}
			copy(dst[r*ms:(r+1)*ms], mem[o:o+ms])
		}
		f.Planes[0], f.Strides[0] = dst, ms
	} else {
		for i := 0; i < 3; i++ {
			if l.Len[i] == 0 {
				continue
			}
			if l.Off[i] < 0 || l.Off[i]+l.Len[i] > len(mem) {
				return ptypes.ErrCaptureFormat
			}
			f.Planes[i], f.Strides[i] = mem[l.Off[i]:l.Off[i]+l.Len[i]], l.Stride[i]
		}
	}
	_ = w
	return f.Validate()
}

// --- device ids --------------------------------------------------------------------

const (
	idPrefixWASAPI  = "wasapi:"
	idPrefixMF      = "mf:"
	idPrefixMonitor = "win:monitor:"
	idPrefixWindow  = "win:window:"

	maxEndpointID = 1024 // UTF-16 units of an endpoint id or symbolic link
)

// splitDeviceID returns the OS id of a backend id with the given prefix
// ("" with ok for the empty "default" id).
func splitDeviceID(id, prefix string) (osID string, ok bool) {
	if id == "" {
		return "", true
	}
	if !strings.HasPrefix(id, prefix) || len(id) == len(prefix) || len(id) > len(prefix)+4*maxEndpointID ||
		strings.ContainsRune(id, 0) {
		return "", false
	}
	return id[len(prefix):], true
}

// parseDisplayID decodes "win:monitor:<n>" and "win:window:<hwnd>".
func parseDisplayID(id string) (kind ptypes.DisplayKind, n uint64, ok bool) {
	var s string
	switch {
	case strings.HasPrefix(id, idPrefixMonitor):
		kind, s = ptypes.DisplayMonitor, id[len(idPrefixMonitor):]
	case strings.HasPrefix(id, idPrefixWindow):
		kind, s = ptypes.DisplayWindow, id[len(idPrefixWindow):]
	default:
		return 0, 0, false
	}
	if s == "" || len(s) > 20 || (len(s) > 1 && s[0] == '0') {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return kind, v, true
}

func monitorID(n int) string    { return idPrefixMonitor + strconv.Itoa(n) }
func windowID(h uint64) string  { return idPrefixWindow + strconv.FormatUint(h, 10) }
func monitorTitle(n int) string { return "Screen " + strconv.Itoa(n) }

// displayNumber extracts k from a GDI device name "\\.\DISPLAYk".
func displayNumber(dev string) (int, bool) {
	const p = `\\.\DISPLAY`
	if !strings.HasPrefix(dev, p) {
		return 0, false
	}
	s := dev[len(p):]
	if s == "" || len(s) > 4 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// consentDenied reports whether a CapabilityAccessManager ConsentStore
// "Value" string denies access.
func consentDenied(v string) bool { return strings.EqualFold(strings.TrimSpace(v), "Deny") }

// --- window list filter --------------------------------------------------------------

const (
	wsExToolWindow = 0x00000080
	wsExNoActivate = 0x08000000
	wsExAppWindowC = 0x00040000
)

// windowCandidate is what the window enumeration learns about a top-level
// window.
type windowCandidate struct {
	Visible  bool
	Cloaked  bool
	OwnPID   bool // belongs to our own process
	Owned    bool // has an owner window
	ExStyle  uint32
	Title    string
	Class    string
	Width    int
	Height   int
	Minimzed bool
}

// shellClasses are desktop and shell windows that are never offered.
var shellClasses = map[string]bool{
	"Progman": true, "WorkerW": true, "Shell_TrayWnd": true, "Shell_SecondaryTrayWnd": true,
	"Windows.UI.Core.CoreWindow": true, "ApplicationManager_ImmersiveShellWindow": true,
}

// windowCapturable decides whether a window is listed as a capture source:
// visible, not cloaked, not ours, titled, a real application window (no
// tool windows, no owned popups unless marked as app windows), not a shell
// surface, and not degenerate in size.
func windowCapturable(c windowCandidate) bool {
	if !c.Visible || c.Cloaked || c.OwnPID || strings.TrimSpace(c.Title) == "" || shellClasses[c.Class] {
		return false
	}
	if c.ExStyle&wsExToolWindow != 0 {
		return false
	}
	if c.Owned && c.ExStyle&wsExAppWindowC == 0 {
		return false
	}
	if c.ExStyle&wsExNoActivate != 0 && c.ExStyle&wsExAppWindowC == 0 {
		return false
	}
	if !c.Minimzed && (c.Width < 8 || c.Height < 8) {
		return false
	}
	return true
}

// --- pointer compositing (desktop duplication) --------------------------------------

const (
	pointerMonochrome  = 1
	pointerColor       = 2
	pointerMaskedColor = 4

	maxPointerSide = 256
)

// pointerShape is a mouse pointer shape from
// IDXGIOutputDuplication::GetFramePointerShape.
type pointerShape struct {
	Type          int
	Width, Height int // Height counts both masks for monochrome shapes
	Pitch         int
	HotX, HotY    int
	Data          []byte
}

// valid checks the shape's dimensions against its data.
func (s *pointerShape) valid() bool {
	if s.Width <= 0 || s.Height <= 0 || s.Width > maxPointerSide || s.Height > 2*maxPointerSide || s.Pitch <= 0 ||
		s.Pitch > 4*maxPointerSide {
		return false
	}
	switch s.Type {
	case pointerMonochrome:
		if s.Height%2 != 0 || s.Pitch < (s.Width+7)/8 {
			return false
		}
	case pointerColor, pointerMaskedColor:
		if s.Pitch < s.Width*4 {
			return false
		}
	default:
		return false
	}
	return len(s.Data) >= s.Pitch*s.Height
}

// drawPointer composites the pointer with its top-left corner at (x, y)
// (the hotspot already subtracted) into a BGRA image.
func drawPointer(dst []byte, stride, w, h int, s *pointerShape, x, y int) {
	if !s.valid() || stride < w*4 || len(dst) < stride*(h-1)+w*4 || w <= 0 || h <= 0 {
		return
	}
	sh := s.Height
	if s.Type == pointerMonochrome {
		sh /= 2
	}
	for py := 0; py < sh; py++ {
		dy := y + py
		if dy < 0 || dy >= h {
			continue
		}
		for px := 0; px < s.Width; px++ {
			dx := x + px
			if dx < 0 || dx >= w {
				continue
			}
			d := dst[dy*stride+dx*4 : dy*stride+dx*4+4]
			switch s.Type {
			case pointerMonochrome:
				bit := byte(0x80 >> (px % 8))
				and := s.Data[py*s.Pitch+px/8]&bit != 0
				xor := s.Data[(py+sh)*s.Pitch+px/8]&bit != 0
				for c := 0; c < 3; c++ {
					v := d[c]
					if !and {
						v = 0
					}
					if xor {
						v ^= 0xFF
					}
					d[c] = v
				}
			case pointerColor:
				p := s.Data[py*s.Pitch+px*4 : py*s.Pitch+px*4+4]
				a := int(p[3])
				for c := 0; c < 3; c++ {
					d[c] = byte((int(p[c])*a + int(d[c])*(255-a) + 127) / 255)
				}
			case pointerMaskedColor:
				p := s.Data[py*s.Pitch+px*4 : py*s.Pitch+px*4+4]
				if p[3] == 0 {
					d[0], d[1], d[2] = p[0], p[1], p[2]
				} else {
					d[0] ^= p[0]
					d[1] ^= p[1]
					d[2] ^= p[2]
				}
			}
		}
	}
}

// --- Win32 / DXGI / D3D11 structures ------------------------------------------------

// capRect is a RECT.
type capRect struct{ Left, Top, Right, Bottom int32 }

func (r capRect) rectangle() image.Rectangle {
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

// monitorInfoEx is MONITORINFOEXW (104 bytes).
type monitorInfoEx struct {
	CbSize  uint32
	Monitor capRect
	Work    capRect
	Flags   uint32
	Device  [32]uint16
}

// cursorInfo is CURSORINFO (24 bytes on 64-bit, 20 on 32-bit).
type cursorInfo struct {
	CbSize uint32
	Flags  uint32
	Cursor uintptr
	X, Y   int32
}

// capIconInfo is ICONINFO (32 bytes on 64-bit, 20 on 32-bit).
type capIconInfo struct {
	FIcon      int32
	XHot, YHot uint32
	Mask       uintptr
	Color      uintptr
}

// dxgiOutputDesc is DXGI_OUTPUT_DESC (96 bytes on 64-bit, 92 on 32-bit).
type dxgiOutputDesc struct {
	DeviceName [32]uint16
	Desktop    capRect
	Attached   int32
	Rotation   uint32
	Monitor    uintptr
}

// dxgiFrameInfo is DXGI_OUTDUPL_FRAME_INFO (48 bytes).
type dxgiFrameInfo struct {
	LastPresentTime       int64
	LastMouseUpdateTime   int64
	AccumulatedFrames     uint32
	RectsCoalesced        int32
	ProtectedMaskedOut    int32
	PointerX, PointerY    int32
	PointerVisible        int32
	TotalMetadataSize     uint32
	PointerShapeBufferLen uint32
}

// dxgiPointerShapeInfo is DXGI_OUTDUPL_POINTER_SHAPE_INFO (24 bytes).
type dxgiPointerShapeInfo struct {
	Type, Width, Height, Pitch uint32
	HotX, HotY                 int32
}

// d3dTexture2DDesc is D3D11_TEXTURE2D_DESC (44 bytes).
type d3dTexture2DDesc struct {
	Width, Height, MipLevels, ArraySize, Format uint32
	SampleCount, SampleQuality                  uint32
	Usage, BindFlags, CPUAccessFlags, MiscFlags uint32
}

// d3dMapped is D3D11_MAPPED_SUBRESOURCE (16 bytes on 64-bit, 12 on 32-bit).
type d3dMapped struct {
	Data       uintptr
	RowPitch   uint32
	DepthPitch uint32
}

// dxgiRotation returns the clockwise rotation (degrees) that turns a
// duplicated surface of an output with DXGI_MODE_ROTATION r upright.
func dxgiRotation(r uint32) int {
	switch r {
	case 2: // ROTATE90
		return 270
	case 3: // ROTATE180
		return 180
	case 4: // ROTATE270
		return 90
	}
	return 0
}

// --- thumbnails ------------------------------------------------------------------------

// thumbSize scales (w, h) to fit maxSz keeping the aspect ratio (never up).
func thumbSize(w, h int, maxSz image.Point) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	mw, mh := maxSz.X, maxSz.Y
	if mw <= 0 {
		mw = w
	}
	if mh <= 0 {
		mh = h
	}
	mw, mh = min(mw, 4096), min(mh, 4096)
	if w <= mw && h <= mh {
		return w, h
	}
	tw, th := mw, int(int64(h)*int64(mw)/int64(w))
	if th > mh {
		tw, th = int(int64(w)*int64(mh)/int64(h)), mh
	}
	return max(tw, 1), max(th, 1)
}

// scaleBGRA box-samples a BGRA(X) image into an opaque RGBA thumbnail
// that fits maxSz.
func scaleBGRA(src []byte, stride, w, h int, maxSz image.Point) *image.RGBA {
	if w <= 0 || h <= 0 || stride < w*4 || len(src) < stride*(h-1)+w*4 {
		return nil
	}
	tw, th := thumbSize(w, h, maxSz)
	img := image.NewRGBA(image.Rect(0, 0, tw, th))
	for ty := 0; ty < th; ty++ {
		y0, y1 := ty*h/th, max((ty+1)*h/th, ty*h/th+1)
		for tx := 0; tx < tw; tx++ {
			x0, x1 := tx*w/tw, max((tx+1)*w/tw, tx*w/tw+1)
			// Sample at most 4x4 points of the box.
			var b, g, r, n int
			sy := max(1, (y1-y0)/4)
			sx := max(1, (x1-x0)/4)
			for y := y0; y < y1; y += sy {
				for x := x0; x < x1; x += sx {
					o := y*stride + x*4
					b += int(src[o])
					g += int(src[o+1])
					r += int(src[o+2])
					n++
				}
			}
			o := img.PixOffset(tx, ty)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = byte(r/n), byte(g/n), byte(b/n), 0xFF
		}
	}
	return img
}
