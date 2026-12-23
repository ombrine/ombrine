package pipewire

import (
	"sort"

	"browser/platform/internal/ptypes"
)

// Protocol constants, from src/pipewire/core.h, client.h,
// extensions/client-node.h and the spa/param headers (MIT).

const idInvalid = 0xffffffff

// Object ids. The core (0) and our client object (1) exist implicitly
// after Hello; the others are new_ids this client allocates.
const (
	idCore       = 0
	idClient     = 1
	idRegistry   = 2
	idClientNode = 3
	idLink       = 4
)

// Core methods / events.
const (
	coreHello        = 1
	coreSync         = 2
	corePong         = 3
	coreGetRegistry  = 5
	coreCreateObject = 6

	evCoreInfo       = 0
	evCoreDone       = 1
	evCorePing       = 2
	evCoreError      = 3
	evCoreRemoveID   = 4
	evCoreBoundID    = 5
	evCoreAddMem     = 6
	evCoreRemoveMem  = 7
	evCoreBoundProps = 8
)

const (
	versionCore       = 4
	versionRegistry   = 3
	versionClientNode = 6
	versionLink       = 3
)

// Registry events.
const (
	evRegistryGlobal       = 0
	evRegistryGlobalRemove = 1
)

// Client methods.
const clientUpdateProperties = 2

// ClientNode methods / events.
const (
	cnUpdate     = 2
	cnPortUpdate = 3
	cnSetActive  = 4

	evCNTransport      = 0
	evCNSetParam       = 1
	evCNSetIO          = 2
	evCNEvent          = 3
	evCNCommand        = 4
	evCNAddPort        = 5
	evCNRemovePort     = 6
	evCNPortSetParam   = 7
	evCNPortUseBuffers = 8
	evCNPortSetIO      = 9
	evCNSetActivation  = 10
	evCNPortSetMixInfo = 11

	cnUpdateParams     = 1 << 0
	cnUpdateInfo       = 1 << 1
	cnPortUpdateParams = 1 << 0
	cnPortUpdateInfo   = 1 << 1
)

const (
	typeInterfaceClientNode = "PipeWire:Interface:ClientNode"
	typeInterfaceLink       = "PipeWire:Interface:Link"
	typeInterfaceNode       = "PipeWire:Interface:Node"
)

// SPA object types and params.
const (
	objectFormat       = 0x40003
	objectParamBuffers = 0x40004
	objectParamMeta    = 0x40005
	objectParamIO      = 0x40006
	commandNode        = 0x30002

	paramEnumFormat = 3
	paramFormat     = 4
	paramBuffers    = 5
	paramMeta       = 6
	paramIO         = 7

	paramInfoRead  = 1 << 1
	paramInfoWrite = 1 << 2

	buffersBuffers  = 1
	buffersBlocks   = 2
	buffersSize     = 3
	buffersStride   = 4
	buffersDataType = 6
	metaType        = 1
	metaSize        = 2
	ioID            = 1
	ioSize          = 2

	formatMediaType     = 1
	formatMediaSubtype  = 2
	formatVideoFormat   = 0x20001
	formatVideoModifier = 0x20002
	formatVideoSize     = 0x20003
	formatVideoRate     = 0x20004
	formatVideoMaxRate  = 0x20005

	mediaTypeVideo  = 2
	mediaSubtypeRaw = 1

	commandSuspend = 0
	commandPause   = 1
	commandStart   = 2
)

// Data, meta and io types.
const (
	dataMemPtr = 1
	dataMemFd  = 2
	dataDmaBuf = 3
	dataMemID  = 4

	metaHeader    = 1
	metaVideoCrop = 2

	ioBuffers  = 1
	ioClock    = 3
	ioPosition = 7

	statusNeedData = 1 << 0
	statusHaveData = 1 << 1

	chunkFlagCorrupted = 1 << 0
)

// SPA video formats (enum spa_video_format) this consumer accepts.
const (
	spaI420 = 2
	spaYUY2 = 4
	spaUYVY = 5
	spaRGBx = 7
	spaBGRx = 8
	spaXRGB = 9
	spaXBGR = 10
	spaRGBA = 11
	spaBGRA = 12
	spaRGB  = 15
	spaNV12 = 23
)

// pixOf maps a SPA video format to the RawFrame pixel format delivered
// (xRGB/xBGR are swizzled to BGRA).
func pixOf(f uint32) ptypes.PixelFormat {
	switch f {
	case spaI420:
		return ptypes.PixI420
	case spaNV12:
		return ptypes.PixNV12
	case spaYUY2:
		return ptypes.PixYUY2
	case spaUYVY:
		return ptypes.PixUYVY
	case spaBGRx, spaBGRA, spaXRGB, spaXBGR:
		return ptypes.PixBGRA
	case spaRGBx, spaRGBA:
		return ptypes.PixRGBA
	case spaRGB:
		return ptypes.PixRGB24
	}
	return ptypes.PixUnknown
}

// defaultFormats is the preference order without a wanted pixel format:
// the 32-bit RGB layouts compositors share natively first, then YUV
// (cameras), then the formats that need a copy or are rare.
var defaultFormats = []uint32{spaBGRx, spaBGRA, spaRGBx, spaRGBA, spaNV12, spaI420, spaYUY2, spaUYVY, spaXRGB, spaXBGR, spaRGB}

// formatOrder returns the SPA formats in preference order for want.
func formatOrder(want ptypes.PixelFormat) []uint32 {
	if want == ptypes.PixUnknown {
		return defaultFormats
	}
	out := make([]uint32, 0, len(defaultFormats))
	for _, f := range defaultFormats {
		if pixOf(f) == want {
			out = append(out, f)
		}
	}
	for _, f := range defaultFormats {
		if pixOf(f) != want {
			out = append(out, f)
		}
	}
	return out
}

// enumFormats builds one EnumFormat object per pixel format in
// preference order. No modifier is offered, so producers fall back to
// shared-memory buffers instead of DMA-BUF.
func enumFormats(want ptypes.VideoFormat) []any {
	w, h := want.Width, want.Height
	if w <= 0 || h <= 0 || w > ptypes.MaxVideoDimension || h > ptypes.MaxVideoDimension {
		w, h = 1920, 1080
	}
	fps := uint32(30)
	if want.FPS >= 1 && want.FPS <= ptypes.MaxVideoFPS {
		fps = uint32(want.FPS + 0.5)
	}
	maxDim := uint32(ptypes.MaxVideoDimension)
	var out []any
	for _, f := range formatOrder(want.Pix) {
		out = append(out, Object{Type: objectFormat, ID: paramEnumFormat, Props: []Prop{
			{Key: formatMediaType, Value: ID(mediaTypeVideo)},
			{Key: formatMediaSubtype, Value: ID(mediaSubtypeRaw)},
			{Key: formatVideoFormat, Value: ID(f)},
			{Key: formatVideoSize, Value: ChoiceOf(ChoiceRange,
				Rectangle{uint32(w), uint32(h)}, Rectangle{1, 1}, Rectangle{maxDim, maxDim})},
			{Key: formatVideoRate, Value: ChoiceOf(ChoiceRange,
				Fraction{fps, 1}, Fraction{0, 1}, Fraction{ptypes.MaxVideoFPS, 1})},
		}})
	}
	return out
}

// bufferParams builds the Buffers, Meta and IO params of the input port.
// Only memfd and plain memory are accepted.
func bufferParams() []any {
	return []any{
		Object{Type: objectParamBuffers, ID: paramBuffers, Props: []Prop{
			{Key: buffersBuffers, Value: ChoiceOf(ChoiceRange, int32(8), int32(2), int32(maxBuffers))},
			{Key: buffersDataType, Value: ChoiceOf(ChoiceFlags, int32(1<<dataMemFd|1<<dataMemPtr))},
		}},
		Object{Type: objectParamMeta, ID: paramMeta, Props: []Prop{
			{Key: metaType, Value: ID(metaHeader)},
			{Key: metaSize, Value: int32(metaHeaderSize)},
		}},
		Object{Type: objectParamMeta, ID: paramMeta, Props: []Prop{
			{Key: metaType, Value: ID(metaVideoCrop)},
			{Key: metaSize, Value: int32(metaRegionSize)},
		}},
		Object{Type: objectParamIO, ID: paramIO, Props: []Prop{
			{Key: ioID, Value: ID(ioBuffers)},
			{Key: ioSize, Value: int32(ioBuffersSize)},
		}},
	}
}

// videoFormat is a negotiated (fixed) raw video format.
type videoFormat struct {
	spa           uint32
	width, height int
	rate          Fraction
	maxRate       Fraction
}

// parseFormat reads a fixed Format object; ok is false for anything
// that is not raw video of a supported format and sane size.
func parseFormat(o *Object) (videoFormat, bool) {
	var f videoFormat
	if o == nil || o.Type != objectFormat {
		return f, false
	}
	mt, _ := o.Prop(formatMediaType)
	st, _ := o.Prop(formatMediaSubtype)
	if t, ok := asID(mt); !ok || t != mediaTypeVideo {
		return f, false
	}
	if t, ok := asID(st); !ok || t != mediaSubtypeRaw {
		return f, false
	}
	if _, mod := o.Prop(formatVideoModifier); mod {
		return f, false // DMA-BUF only
	}
	vf, _ := o.Prop(formatVideoFormat)
	sz, _ := o.Prop(formatVideoSize)
	id, ok1 := asID(vf)
	r, ok2 := asRect(sz)
	if !ok1 || !ok2 || pixOf(id) == ptypes.PixUnknown {
		return f, false
	}
	if r.Width == 0 || r.Height == 0 || r.Width > ptypes.MaxVideoDimension || r.Height > ptypes.MaxVideoDimension {
		return f, false
	}
	f.spa, f.width, f.height = id, int(r.Width), int(r.Height)
	if v, ok := o.Prop(formatVideoRate); ok {
		f.rate, _ = asFraction(v)
	}
	if v, ok := o.Prop(formatVideoMaxRate); ok {
		f.maxRate, _ = asFraction(v)
	}
	return f, true
}

func fracFPS(fr Fraction) float64 {
	if fr.Denom == 0 || fr.Num == 0 {
		return 0
	}
	v := float64(fr.Num) / float64(fr.Denom)
	if v > ptypes.MaxVideoFPS {
		return ptypes.MaxVideoFPS
	}
	return v
}

// ptypesFormat converts to the API format (FPS from the frame rate, or
// the maximum rate for variable-rate streams such as screencasts).
func (f videoFormat) ptypesFormat() ptypes.VideoFormat {
	fps := fracFPS(f.rate)
	if fps == 0 {
		fps = fracFPS(f.maxRate)
	}
	return ptypes.VideoFormat{Width: f.width, Height: f.height, FPS: fps, Pix: pixOf(f.spa)}
}

// Message payload builders.

func sortedDict(m map[string]string) [][2]string {
	kv := make([][2]string, 0, len(m))
	for k, v := range m {
		kv = append(kv, [2]string{k, v})
	}
	sort.Slice(kv, func(i, j int) bool { return kv[i][0] < kv[j][0] })
	return kv
}

func payload(fields ...any) []byte {
	b, err := Encode(Struct(fields))
	if err != nil {
		panic("pipewire: building a message: " + err.Error()) // our own values: a bug
	}
	return b
}

func msgHello() []byte { return payload(int32(versionCore)) }

func msgSync(id, seq uint32) []byte { return payload(int32(id), int32(seq)) }

func msgPong(id, seq uint32) []byte { return payload(int32(id), int32(seq)) }

func msgGetRegistry(newID uint32) []byte {
	return payload(int32(versionRegistry), int32(newID))
}

func msgCreateObject(factory, typ string, version uint32, props map[string]string, newID uint32) []byte {
	return payload(factory, typ, int32(version), encodeDict(sortedDict(props)), int32(newID))
}

func msgUpdateProperties(props map[string]string) []byte {
	return payload(encodeDict(sortedDict(props)))
}

func msgSetActive(active bool) []byte { return payload(active) }

// msgNodeUpdate is ClientNode.Update with the node info: one input port,
// no params of its own.
func msgNodeUpdate(props map[string]string) []byte {
	info := Struct{int32(1), int32(0), int64(1 | 2 | 4), int64(0)}
	kv := sortedDict(props)
	info = append(info, int32(len(kv)))
	for _, p := range kv {
		info = append(info, p[0], p[1])
	}
	info = append(info, int32(0))
	return payload(int32(cnUpdateParams|cnUpdateInfo), int32(0), info)
}

// msgPortUpdate is ClientNode.PortUpdate of input port 0 with its full
// param list (the server replaces all params on every update).
func msgPortUpdate(params []any, props map[string]string) []byte {
	f := Struct{int32(0), int32(0), int32(cnPortUpdateParams | cnPortUpdateInfo), int32(len(params))}
	f = append(f, params...)
	info := Struct{int64(1 | 2 | 4 | 8), int64(0), int32(0), int32(1)}
	kv := sortedDict(props)
	info = append(info, int32(len(kv)))
	for _, p := range kv {
		info = append(info, p[0], p[1])
	}
	pinfo := [][2]uint32{
		{paramEnumFormat, paramInfoRead},
		{paramMeta, paramInfoRead},
		{paramIO, paramInfoRead},
		{paramFormat, paramInfoWrite},
		{paramBuffers, paramInfoRead},
	}
	info = append(info, int32(len(pinfo)))
	for _, p := range pinfo {
		info = append(info, ID(p[0]), int32(p[1]))
	}
	f = append(f, info)
	return payload(f...)
}
