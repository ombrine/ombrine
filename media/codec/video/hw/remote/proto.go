package remote

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// Protocol limits. Both sides enforce them; the browser also checks every
// value against its own stream limits before it uses it.
const (
	Version = 1

	MaxMessage   = 64 << 10 // bytes per socket message, either direction
	maxString    = 512      // error texts, backend names
	maxBackends  = 16       // per probe reply
	maxCaps      = 64       // capabilities per backend
	maxList      = 32       // profiles / bit depths per capability
	maxConfig    = 32 << 10 // codec configuration record (avcC, av1C, ...)
	maxFmtp      = 32       // SDP format parameters
	maxSessions  = 256      // open decoders + encoders per helper
	MaxFrames    = 32       // frames per reply (more: OpMore)
	maxDim       = media.MaxVideoWidth
	maxChannels  = 16
	maxArena     = 768 << 20
	arenaAlign   = 4096 // arena allocations start on a page
	maxRelease   = 64   // offsets per OpRelease
	minChannel   = 1 << 20
	maxChannel   = 256 << 20
	maxShm       = 1 << 30
	headerSize   = 16
	noChannel    = math.MaxUint32
	maxDuration  = int64(1000 * 24 * time.Hour) // bound on PTS / durations (both signs)
	maxBitrate   = 1 << 30
	maxTemporals = 3
)

// Op is a message type. Numbers are part of the protocol: append, never
// renumber.
type Op uint16

const (
	OpNone Op = iota
	// OpHello (version, channels, channelSize): first message on a new
	// connection; describes the shared memory layout.
	OpHello
	// OpProbe (): the reply lists every backend's capabilities.
	OpProbe
	// OpOpenDecoder (session): backend, accel, codec, stream description,
	// options, configuration record.
	OpOpenDecoder
	// OpDecode (session, channel): one sample at channel offset 0.
	OpDecode
	// OpMore (session, channel): frames the previous reply left pending.
	OpMore
	// OpFlush (session, channel, discard): return (or drop) held frames;
	// the next sample must be a key frame.
	OpFlush
	// OpClose (session): close a decoder or encoder.
	OpClose
	// OpOpenEncoder (session): backend, accel, codec.
	OpOpenEncoder
	// OpEncConfigure (session): video.EncoderConfig.
	OpEncConfigure
	// OpEncode (session, channel): an I420 frame at channel offset 0; the
	// encoded frame comes back at channel offset 0.
	OpEncode
	// OpEncRates (session): bitrate, fps.
	OpEncRates
	// OpEncRecovery (session).
	OpEncRecovery
	// OpEncSpeed (session): speed.
	OpEncSpeed
	// OpPing (): liveness.
	OpPing
	// OpReply: the helper's only message type. token = the request's.
	OpReply
	// OpTest (kind): crash/hang injection, honoured only by test servers.
	OpTest
	// OpRelease (count, offsets...): the browser no longer reads these
	// arena frames. One-way: no reply.
	OpRelease
	// OpSetSurface (session): layerID u32 (0 = ByteBuffer mode, >0 =
	// render directly to hardware Surface layer).
	OpSetSurface
	// OpPresent (session): frameID u64, render bool, delayNs i64.
	// One-way: releases a held Surface output buffer to SurfaceFlinger
	// or drops it.
	OpPresent
	opCount
)

// Header.Flags bits for direct-to-Surface decoding (Android MediaCodec).
const (
	flagSurface       uint16 = 1 // OpOpenDecoder carries trailing surfaceID u32
	flagSurfaceFrames uint16 = 2 // OpReply carries surface-mode frame metadata (no shm copy)
)

func (o Op) String() string {
	names := [...]string{"none", "hello", "probe", "open-decoder", "decode", "more", "flush", "close",
		"open-encoder", "enc-configure", "encode", "enc-rates", "enc-recovery", "enc-speed", "ping", "reply", "test", "release",
		"set-surface", "present"}
	if int(o) < len(names) {
		return names[o]
	}
	return fmt.Sprintf("op(%d)", o)
}

// Status is a reply's result class.
type Status uint32

const (
	StatusOK Status = iota
	StatusUnsupported
	StatusCorrupt
	StatusTooLarge
	StatusNeedKey
	StatusBudget
	StatusClosed   // unknown or closed session
	StatusProtocol // malformed request
	StatusInternal
	statusCount
)

// errFor maps a status to the video error the browser returns.
func errFor(s Status, msg string) error {
	if s == StatusOK {
		return nil
	}
	var base error
	switch s {
	case StatusUnsupported, StatusClosed, StatusProtocol, StatusInternal:
		base = video.ErrUnsupported
	case StatusTooLarge, StatusBudget:
		base = video.ErrTooLarge
	case StatusNeedKey:
		return video.ErrNeedKeyFrame
	default:
		base = video.ErrCorrupt
	}
	if msg == "" {
		msg = "media helper"
	}
	if s == StatusProtocol || s == StatusInternal {
		// logged, and retried at a later key frame (hw.ErrTransient)
		return fault{transient{base, "media helper: " + msg}}
	}
	return fmt.Errorf("%w: media helper: %s", base, msg)
}

// transient is an error that may pass (hw.ErrTransient) of class base.
type transient struct {
	base error
	msg  string
}

func (e transient) Error() string   { return e.base.Error() + ": " + e.msg }
func (e transient) Unwrap() []error { return []error{e.base, hw.ErrTransient} }

// errFault marks a protocol or internal failure reported by the helper:
// it is logged even where unsupported configurations are not.
var errFault = errors.New("remote: media helper fault")

type fault struct{ transient }

func (e fault) Unwrap() []error { return []error{e.transient, errFault} }

// statusFor classifies a helper-side error.
func statusFor(err error) Status {
	switch {
	case err == nil:
		return StatusOK
	case errors.Is(err, video.ErrNeedKeyFrame):
		return StatusNeedKey
	case errors.Is(err, hw.ErrBudget):
		return StatusBudget
	case errors.Is(err, video.ErrTooLarge):
		return StatusTooLarge
	case errors.Is(err, video.ErrUnsupported):
		return StatusUnsupported
	}
	return StatusCorrupt
}

// Header is the fixed start of every message.
type Header struct {
	Op      Op
	Flags   uint16
	Token   uint32 // request id; echoed by the reply
	Session uint32 // decoder/encoder id chosen by the browser
	Channel uint32 // shared memory channel, noChannel when unused
}

// ErrProtocol: a malformed message.
var ErrProtocol = errors.New("remote: protocol error")

// writer appends little-endian fields to a message.
type writer struct{ b []byte }

func newMessage(h Header) *writer {
	w := &writer{b: make([]byte, 0, 256)}
	w.u16(uint16(h.Op))
	w.u16(h.Flags)
	w.u32(h.Token)
	w.u32(h.Session)
	w.u32(h.Channel)
	return w
}

func (w *writer) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *writer) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *writer) u64(v uint64) { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *writer) int(v int)    { w.u64(uint64(int64(v))) }
func (w *writer) dur(v time.Duration) {
	w.u64(uint64(int64(v)))
}
func (w *writer) bool(v bool) {
	if v {
		w.b = append(w.b, 1)
	} else {
		w.b = append(w.b, 0)
	}
}
func (w *writer) f64(v float64) { w.u64(math.Float64bits(v)) }
func (w *writer) bytes(p []byte) {
	w.u32(uint32(len(p)))
	w.b = append(w.b, p...)
}
func (w *writer) str(s string) {
	if len(s) > maxString {
		s = s[:maxString]
	}
	w.u32(uint32(len(s)))
	w.b = append(w.b, s...)
}
func (w *writer) ints(v []int) {
	if len(v) > maxList {
		v = v[:maxList]
	}
	w.u32(uint32(len(v)))
	for _, x := range v {
		w.int(x)
	}
}

// reader consumes fields; the first failure sticks and every later read
// returns zero values. It never panics and never allocates more than the
// message holds.
type reader struct {
	b   []byte
	err error
}

func (r *reader) fail() {
	if r.err == nil {
		r.err = ErrProtocol
	}
	r.b = nil
}

func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.b) {
		r.fail()
		return nil
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}

func (r *reader) u16() uint16 {
	p := r.take(2)
	if p == nil {
		return 0
	}
	return binary.LittleEndian.Uint16(p)
}

func (r *reader) u32() uint32 {
	p := r.take(4)
	if p == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(p)
}

func (r *reader) u64() uint64 {
	p := r.take(8)
	if p == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(p)
}

// int reads a signed value and checks lo <= v <= hi.
func (r *reader) int(lo, hi int64) int {
	v := int64(r.u64())
	if r.err != nil {
		return 0
	}
	if v < lo || v > hi {
		r.fail()
		return 0
	}
	return int(v)
}

func (r *reader) dur() time.Duration {
	return time.Duration(r.int(-maxDuration, maxDuration))
}

func (r *reader) bool() bool {
	p := r.take(1)
	if p == nil {
		return false
	}
	if p[0] > 1 {
		r.fail()
		return false
	}
	return p[0] == 1
}

func (r *reader) f64(lo, hi float64) float64 {
	v := math.Float64frombits(r.u64())
	if r.err != nil {
		return 0
	}
	if !(v >= lo && v <= hi) { // also rejects NaN
		r.fail()
		return 0
	}
	return v
}

func (r *reader) bytes(max int) []byte {
	n := r.u32()
	if r.err != nil {
		return nil
	}
	if int64(n) > int64(max) {
		r.fail()
		return nil
	}
	return r.take(int(n))
}

func (r *reader) str() string { return string(r.bytes(maxString)) }

func (r *reader) ints(lo, hi int64) []int {
	n := r.u32()
	if r.err != nil {
		return nil
	}
	if n > maxList {
		r.fail()
		return nil
	}
	if n == 0 {
		return nil
	}
	out := make([]int, 0, n)
	for i := uint32(0); i < n && r.err == nil; i++ {
		out = append(out, r.int(lo, hi))
	}
	return out
}

// done reports the sticky error, or ErrProtocol when bytes are left over.
func (r *reader) done() error {
	if r.err == nil && len(r.b) != 0 {
		r.err = ErrProtocol
	}
	return r.err
}

// parseHeader splits a message into its header and body.
func parseHeader(msg []byte) (Header, *reader, error) {
	if len(msg) < headerSize || len(msg) > MaxMessage {
		return Header{}, nil, ErrProtocol
	}
	r := &reader{b: msg}
	h := Header{Op: Op(r.u16()), Flags: r.u16(), Token: r.u32(), Session: r.u32(), Channel: r.u32()}
	if h.Op == OpNone || h.Op >= opCount {
		return h, nil, ErrProtocol
	}
	return h, r, nil
}

// Capabilities.

func writeCap(w *writer, c hw.Capability) {
	w.str(c.Codec)
	w.bool(c.Encode)
	w.int(int(c.Accel))
	w.bool(c.Profiles != nil)
	w.ints(c.Profiles)
	w.ints(c.BitDepths)
	w.int(c.MaxWidth)
	w.int(c.MaxHeight)
	w.int(c.MinWidth)
	w.int(c.MinHeight)
	w.bool(c.AnySize)
	w.int(c.MaxLevel)
	w.int(int(c.Framing))
	w.bool(c.DecodeOrder)
	w.bool(c.Interlaced)
	w.int(c.MaxTemporalLayers)
	w.bool(c.SliceSizeLimit)
	w.bool(c.LowLatency)
}

var knownCodecs = map[string]bool{media.CodecH264: true, media.CodecHEVC: true, media.CodecVP8: true,
	media.CodecVP9: true, media.CodecAV1: true}

func readCap(r *reader) hw.Capability {
	var c hw.Capability
	c.Codec = r.str()
	if r.err == nil && !knownCodecs[c.Codec] {
		r.fail()
	}
	c.Encode = r.bool()
	c.Accel = hw.Accel(r.int(int64(hw.AccelUnknown), int64(hw.AccelSoftware)))
	hasProfiles := r.bool()
	c.Profiles = r.ints(0, 255)
	if hasProfiles && c.Profiles == nil {
		c.Profiles = []int{}
	}
	c.BitDepths = r.ints(8, 16)
	c.MaxWidth = r.int(0, maxDim)
	c.MaxHeight = r.int(0, maxDim)
	c.MinWidth = r.int(0, maxDim)
	c.MinHeight = r.int(0, maxDim)
	c.AnySize = r.bool()
	c.MaxLevel = r.int(0, 255)
	c.Framing = hw.Framing(r.int(int64(hw.FramingAnnexB), int64(hw.FramingParsed)))
	c.DecodeOrder = r.bool()
	c.Interlaced = r.bool()
	c.MaxTemporalLayers = r.int(0, 8)
	c.SliceSizeLimit = r.bool()
	c.LowLatency = r.bool()
	return c
}

// BackendCaps is one backend's probe result as the helper reports it.
type BackendCaps struct {
	Name string
	Caps []hw.Capability
	Err  string
}

func writeProbe(w *writer, list []BackendCaps) {
	if len(list) > maxBackends {
		list = list[:maxBackends]
	}
	w.u32(uint32(len(list)))
	for _, b := range list {
		w.str(b.Name)
		w.str(b.Err)
		caps := b.Caps
		if len(caps) > maxCaps {
			caps = caps[:maxCaps]
		}
		w.u32(uint32(len(caps)))
		for _, c := range caps {
			writeCap(w, c)
		}
	}
}

func readProbe(r *reader) []BackendCaps {
	n := r.u32()
	if n > maxBackends {
		r.fail()
		return nil
	}
	var out []BackendCaps
	for i := uint32(0); i < n && r.err == nil; i++ {
		b := BackendCaps{Name: r.str(), Err: r.str()}
		if r.err == nil && !validName(b.Name) {
			r.fail()
		}
		nc := r.u32()
		if nc > maxCaps {
			r.fail()
			break
		}
		for j := uint32(0); j < nc && r.err == nil; j++ {
			b.Caps = append(b.Caps, readCap(r))
		}
		out = append(out, b)
	}
	return out
}

// validName accepts short lowercase backend identifiers.
func validName(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Decoder open request.

type openDecoder struct {
	Backend   string
	Accel     hw.Accel
	Codec     string
	Profile   int
	Level     int
	Depth     int
	Width     int
	Height    int
	Low       bool
	Opts      video.Options
	Config    []byte // codec configuration record for VP9/AV1; nil for H.264/HEVC (Annex B in band)
	SurfaceID uint32 // non-zero when Header.Flags has flagSurface
}

func writeOpenDecoder(w *writer, o openDecoder) {
	w.str(o.Backend)
	w.int(int(o.Accel))
	w.str(o.Codec)
	w.int(o.Profile)
	w.int(o.Level)
	w.int(o.Depth)
	w.int(o.Width)
	w.int(o.Height)
	w.bool(o.Low)
	w.int(o.Opts.Threads)
	w.int(o.Opts.MaxWidth)
	w.int(o.Opts.MaxHeight)
	w.int(o.Opts.MaxPixels)
	w.bool(o.Opts.NoFilmGrain)
	w.bool(o.Opts.SkipLoopFilter)
	w.bool(o.Opts.LowLatency)
	w.bytes(o.Config)
	if o.SurfaceID != 0 {
		w.u32(o.SurfaceID)
	}
}

func readOpenDecoder(r *reader) openDecoder {
	return readOpenDecoderFlags(r, 0)
}

func readOpenDecoderFlags(r *reader, flags uint16) openDecoder {
	var o openDecoder
	o.Backend = r.str()
	o.Accel = hw.Accel(r.int(int64(hw.AccelUnknown), int64(hw.AccelSoftware)))
	o.Codec = r.str()
	o.Profile = r.int(-1, 255)
	o.Level = r.int(-1, 255)
	o.Depth = r.int(0, 16)
	o.Width = r.int(0, maxDim)
	o.Height = r.int(0, maxDim)
	o.Low = r.bool()
	o.Opts.Threads = r.int(0, 64)
	o.Opts.MaxWidth = r.int(0, maxDim)
	o.Opts.MaxHeight = r.int(0, maxDim)
	o.Opts.MaxPixels = r.int(0, media.MaxVideoPixels)
	o.Opts.NoFilmGrain = r.bool()
	o.Opts.SkipLoopFilter = r.bool()
	o.Opts.LowLatency = r.bool()
	if c := r.bytes(maxConfig); len(c) > 0 {
		o.Config = append([]byte(nil), c...)
	}
	if flags&flagSurface != 0 {
		o.SurfaceID = r.u32()
		if r.err == nil && o.SurfaceID == 0 {
			r.fail()
		}
	}
	if r.err == nil && (!validName(o.Backend) || !knownCodecs[o.Codec]) {
		r.fail()
	}
	return o
}

// Surface-mode frames and presentation messages.

type surfaceFrameDesc struct {
	Width, Height int
	DispW, DispH  int
	PTS, Dur      time.Duration
	FrameID       uint64
}

type surfaceFramesReply struct {
	Frames []surfaceFrameDesc
	More   bool
}

func writeSurfaceFrames(w *writer, fr surfaceFramesReply) {
	w.u32(uint32(len(fr.Frames)))
	for _, f := range fr.Frames {
		w.int(f.Width)
		w.int(f.Height)
		w.int(f.DispW)
		w.int(f.DispH)
		w.dur(f.PTS)
		w.dur(f.Dur)
		w.u64(f.FrameID)
	}
	w.bool(fr.More)
}

func readSurfaceFrames(r *reader) surfaceFramesReply {
	var fr surfaceFramesReply
	n := r.u32()
	if n > MaxFrames {
		r.fail()
		return fr
	}
	for i := uint32(0); i < n && r.err == nil; i++ {
		var f surfaceFrameDesc
		f.Width = r.int(1, maxDim)
		f.Height = r.int(1, maxDim)
		f.DispW = r.int(0, 4*maxDim)
		f.DispH = r.int(0, 4*maxDim)
		f.PTS = r.dur()
		f.Dur = r.dur()
		f.FrameID = r.u64()
		if r.err == nil && (f.FrameID == 0 || int64(f.Width)*int64(f.Height) > media.MaxVideoPixels) {
			r.fail()
		}
		fr.Frames = append(fr.Frames, f)
	}
	fr.More = r.bool()
	return fr
}

type presentMsg struct {
	FrameID uint64
	Render  bool
	Delay   time.Duration
}

func writePresent(w *writer, p presentMsg) {
	w.u64(p.FrameID)
	w.bool(p.Render)
	w.dur(p.Delay)
}

func readPresent(r *reader) presentMsg {
	return presentMsg{FrameID: r.u64(), Render: r.bool(), Delay: r.dur()}
}

// Samples and frames.

type sampleMsg struct {
	PTS, Dur time.Duration
	Key      bool
	Len      int // bytes at channel offset 0
}

func writeSample(w *writer, s sampleMsg) {
	w.dur(s.PTS)
	w.dur(s.Dur)
	w.bool(s.Key)
	w.int(s.Len)
}

func readSample(r *reader, chanSize int) sampleMsg {
	return sampleMsg{PTS: r.dur(), Dur: r.dur(), Key: r.bool(), Len: r.int(0, int64(min(chanSize, media.MaxSampleSize)))}
}

// frameDesc describes one decoded 4:2:0 frame at Offset in the request's
// channel, or (Shared) in the frame arena: tightly packed planes Y (w*h),
// U and V (ceil(w/2)*ceil(h/2) each), one byte per sample at 8 bits, two
// (little endian) at 10 and 12 bits. An arena frame stays the browser's
// until it sends OpRelease with its offset.
type frameDesc struct {
	Width, Height int
	DispW, DispH  int
	Depth         int
	Shared        bool
	Offset        int
	PTS, Dur      time.Duration
	Color         media.ColorInfo
}

// frameBytes is the packed size of a frame; ok is false for impossible
// sizes.
func frameBytes(w, h, depth int) (n int, ok bool) {
	if w <= 0 || h <= 0 || w > maxDim || h > maxDim || int64(w)*int64(h) > media.MaxVideoPixels {
		return 0, false
	}
	es := 1
	switch depth {
	case 8:
	case 10, 12:
		es = 2
	default:
		return 0, false
	}
	cw, ch := (w+1)/2, (h+1)/2
	return (w*h + 2*cw*ch) * es, true
}

func writeFrame(w *writer, f frameDesc) {
	w.int(f.Width)
	w.int(f.Height)
	w.int(f.DispW)
	w.int(f.DispH)
	w.int(f.Depth)
	w.bool(f.Shared)
	w.int(f.Offset)
	w.dur(f.PTS)
	w.dur(f.Dur)
	w.int(int(f.Color.Matrix))
	w.int(f.Color.Primaries)
	w.int(f.Color.Transfer)
	w.bool(f.Color.FullRange)
}

func readFrame(r *reader, chanSize, arenaSize int) frameDesc {
	var f frameDesc
	f.Width = r.int(1, maxDim)
	f.Height = r.int(1, maxDim)
	f.DispW = r.int(0, 4*maxDim)
	f.DispH = r.int(0, 4*maxDim)
	f.Depth = r.int(8, 12)
	f.Shared = r.bool()
	limit := chanSize
	if f.Shared {
		limit = arenaSize
	}
	f.Offset = r.int(0, int64(limit))
	f.PTS = r.dur()
	f.Dur = r.dur()
	f.Color.Matrix = media.MatrixCoefficients(r.int(0, 255))
	f.Color.Primaries = r.int(0, 255)
	f.Color.Transfer = r.int(0, 255)
	f.Color.FullRange = r.bool()
	if r.err != nil {
		return f
	}
	n, ok := frameBytes(f.Width, f.Height, f.Depth)
	// The planes must lie inside the channel (arena); 16-bit planes start
	// on an even offset, arena frames on an allocation boundary.
	if !ok || f.Offset+n > limit || (f.Depth > 8 && f.Offset%2 != 0) || (f.Shared && f.Offset%arenaAlign != 0) {
		r.fail()
	}
	return f
}

// Decode replies: status, message, then (on success) the frames and a
// "more pending" flag.
type framesReply struct {
	Frames []frameDesc
	More   bool
}

func writeFrames(w *writer, fr framesReply) {
	w.u32(uint32(len(fr.Frames)))
	for _, f := range fr.Frames {
		writeFrame(w, f)
	}
	w.bool(fr.More)
}

func readFrames(r *reader, chanSize, arenaSize int) framesReply {
	var fr framesReply
	n := r.u32()
	if n > MaxFrames {
		r.fail()
		return fr
	}
	for i := uint32(0); i < n && r.err == nil; i++ {
		fr.Frames = append(fr.Frames, readFrame(r, chanSize, arenaSize))
	}
	fr.More = r.bool()
	if r.err == nil {
		// Frames of one reply must not overlap (a compromised helper
		// could only make pixels alias, but this keeps the layout honest).
		for i := range fr.Frames {
			a := fr.Frames[i]
			an, _ := frameBytes(a.Width, a.Height, a.Depth)
			for j := i + 1; j < len(fr.Frames); j++ {
				b := fr.Frames[j]
				if a.Shared != b.Shared {
					continue
				}
				bn, _ := frameBytes(b.Width, b.Height, b.Depth)
				if a.Offset < b.Offset+bn && b.Offset < a.Offset+an {
					r.fail()
					return fr
				}
			}
		}
	}
	return fr
}

// Encoder messages.

type openEncoder struct {
	Backend string
	Accel   hw.Accel
	Codec   string
}

func writeOpenEncoder(w *writer, o openEncoder) {
	w.str(o.Backend)
	w.int(int(o.Accel))
	w.str(o.Codec)
}

func readOpenEncoder(r *reader) openEncoder {
	o := openEncoder{Backend: r.str(), Accel: hw.Accel(r.int(int64(hw.AccelUnknown), int64(hw.AccelSoftware))), Codec: r.str()}
	if r.err == nil && (!validName(o.Backend) || !knownCodecs[o.Codec]) {
		r.fail()
	}
	return o
}

func writeEncoderConfig(w *writer, c video.EncoderConfig) {
	w.int(c.Width)
	w.int(c.Height)
	w.f64(c.FPS)
	w.int(c.StartBitrate)
	w.int(c.MinBitrate)
	w.int(c.MaxBitrate)
	w.int(c.TemporalLayers)
	w.int(c.Threads)
	w.bool(c.Screen)
	w.int(c.MaxNALSize)
	keys := make([]string, 0, len(c.Fmtp))
	for k := range c.Fmtp {
		keys = append(keys, k)
	}
	if len(keys) > maxFmtp {
		keys = keys[:maxFmtp]
	}
	w.u32(uint32(len(keys)))
	for _, k := range keys {
		w.str(k)
		w.str(c.Fmtp[k])
	}
}

func readEncoderConfig(r *reader) video.EncoderConfig {
	var c video.EncoderConfig
	c.Width = r.int(1, maxDim)
	c.Height = r.int(1, maxDim)
	c.FPS = r.f64(0, 240)
	c.StartBitrate = r.int(0, maxBitrate)
	c.MinBitrate = r.int(0, maxBitrate)
	c.MaxBitrate = r.int(0, maxBitrate)
	c.TemporalLayers = r.int(0, maxTemporals)
	c.Threads = r.int(0, 64)
	c.Screen = r.bool()
	c.MaxNALSize = r.int(0, media.MaxSampleSize)
	n := r.u32()
	if n > maxFmtp {
		r.fail()
		return c
	}
	if n > 0 {
		c.Fmtp = make(map[string]string, n)
	}
	for i := uint32(0); i < n && r.err == nil; i++ {
		k := r.str()
		c.Fmtp[k] = r.str()
	}
	return c
}

type encodeReq struct {
	Width, Height int
	PTS, Dur      time.Duration
	ForceKey      bool
}

func writeEncodeReq(w *writer, e encodeReq) {
	w.int(e.Width)
	w.int(e.Height)
	w.dur(e.PTS)
	w.dur(e.Dur)
	w.bool(e.ForceKey)
}

func readEncodeReq(r *reader, chanSize int) encodeReq {
	e := encodeReq{Width: r.int(1, maxDim), Height: r.int(1, maxDim), PTS: r.dur(), Dur: r.dur(), ForceKey: r.bool()}
	if r.err == nil {
		if n, ok := frameBytes(e.Width, e.Height, 8); !ok || n > chanSize {
			r.fail()
		}
	}
	return e
}

// encodeReply: whether a frame came out, then its fields; the data is at
// channel offset 0.
type encodeReply struct {
	Has        bool
	Len        int
	Key        bool
	PTS        time.Duration
	Width      int
	Height     int
	TemporalID int
	LayerSync  bool
	Droppable  bool
	QP         int
}

func writeEncodeReply(w *writer, e encodeReply) {
	w.bool(e.Has)
	w.int(e.Len)
	w.bool(e.Key)
	w.dur(e.PTS)
	w.int(e.Width)
	w.int(e.Height)
	w.int(e.TemporalID)
	w.bool(e.LayerSync)
	w.bool(e.Droppable)
	w.int(e.QP)
}

func readEncodeReply(r *reader, chanSize int) encodeReply {
	return encodeReply{Has: r.bool(), Len: r.int(0, int64(min(chanSize, media.MaxSampleSize))), Key: r.bool(), PTS: r.dur(),
		Width: r.int(0, maxDim), Height: r.int(0, maxDim), TemporalID: r.int(0, 7), LayerSync: r.bool(),
		Droppable: r.bool(), QP: r.int(-1, 255)} // QP -1: not reported
}

// Replies.

// replyHead is the start of every reply body.
type replyHead struct {
	Status Status
	Msg    string
}

func newReply(h Header, st Status, msg string) *writer {
	w := newMessage(Header{Op: OpReply, Token: h.Token, Session: h.Session, Channel: h.Channel})
	w.u32(uint32(st))
	w.str(msg)
	return w
}

func readReplyHead(r *reader) replyHead {
	st := Status(r.u32())
	if st >= statusCount {
		r.fail()
	}
	return replyHead{Status: st, Msg: r.str()}
}

// Test injection kinds (OpTest; only servers built with AllowTest obey).
const (
	TestCrash = 1 + iota // exit at once
	TestHang             // stop answering
	TestPanic            // panic in the request goroutine (recovered: the helper exits)
)
