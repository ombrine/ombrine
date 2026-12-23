package fake

import (
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

// VideoCodec is the codec name the fakes register under with Register.
const VideoCodec = "x-fake-video"

// Encoded frames start with a 10-byte VP8-shaped prefix, so they can
// travel over the VP8 RTP payload format and be classified by VP8
// depacketizers: a frame tag whose bit 0 is clear on key frames, the key
// frame start code 9d 01 2a, and width and height (little-endian 14 bits).
// The fake header follows at offset 10 (big-endian), then padding:
//
//	0  "FKV1"
//	4  width  uint16
//	6  height uint16
//	8  counter uint32
//	12 flags  uint8 (bit 0 key, bit 1 layer sync, bit 2 droppable)
//	13 temporal id uint8
//	14 PTS in microseconds int64
//	22 header end
const (
	vp8Prefix      = 10
	videoHeaderLen = 22
)

var videoMagic = [4]byte{'F', 'K', 'V', '1'}

// VideoEncoder is a fake video.Encoder.
type VideoEncoder struct {
	mu      sync.Mutex
	cfg     video.EncoderConfig
	bitrate int
	fps     float64
	counter uint32
	needKey bool
	closed  bool
	// KeyInterval forces a key frame every n frames (0: only the first
	// and on request).
	KeyInterval int
	// DropEvery drops every n-th frame through rate control (0: never).
	DropEvery int
	buf       []byte
}

var _ video.Encoder = (*VideoEncoder)(nil)

// Configure implements video.Encoder.
func (e *VideoEncoder) Configure(c video.EncoderConfig) error {
	if c.Width <= 0 || c.Height <= 0 || c.Width > 0xffff || c.Height > 0xffff {
		return fmt.Errorf("fake: bad size %dx%d: %w", c.Width, c.Height, video.ErrUnsupported)
	}
	if c.TemporalLayers < 0 || c.TemporalLayers > 3 {
		return fmt.Errorf("fake: %d temporal layers: %w", c.TemporalLayers, video.ErrUnsupported)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c.Width != e.cfg.Width || c.Height != e.cfg.Height || c.TemporalLayers != e.cfg.TemporalLayers {
		e.needKey = true
	}
	e.cfg = c
	e.bitrate = c.StartBitrate
	if e.bitrate <= 0 {
		e.bitrate = 500_000
	}
	e.fps = c.FPS
	if e.fps <= 0 {
		e.fps = 30
	}
	return nil
}

// SetRates implements video.Encoder.
func (e *VideoEncoder) SetRates(bitrate int, fps float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if bitrate > 0 {
		e.bitrate = bitrate
	}
	if fps > 0 {
		e.fps = fps
	}
}

// Close implements video.Encoder.
func (e *VideoEncoder) Close() {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
}

// Encode implements video.Encoder.
func (e *VideoEncoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, fmt.Errorf("fake: encoder closed: %w", video.ErrUnsupported)
	}
	if e.cfg.Width == 0 {
		return nil, fmt.Errorf("fake: not configured: %w", video.ErrUnsupported)
	}
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	n := e.counter
	e.counter++
	key := forceKey || e.needKey || n == 0 || (e.KeyInterval > 0 && int(n)%e.KeyInterval == 0)
	if !key && e.DropEvery > 0 && int(n)%e.DropEvery == e.DropEvery-1 {
		return nil, nil
	}
	e.needKey = false
	tid := 0
	if l := e.cfg.TemporalLayers; l == 2 {
		tid = int(n % 2)
	} else if l == 3 {
		tid = [4]int{0, 2, 1, 2}[n%4]
	}
	if key {
		tid = 0
	}
	size := int(float64(e.bitrate) / e.fps / 8)
	if key {
		size *= 3
	}
	if size < vp8Prefix+videoHeaderLen {
		size = vp8Prefix + videoHeaderLen
	}
	if size > 4<<20 {
		size = 4 << 20
	}
	if cap(e.buf) < size {
		e.buf = make([]byte, size)
	}
	out := e.buf[:size]
	clear(out)
	if !key {
		out[0] = 1 // VP8 frame tag: inter frame
	}
	out[3], out[4], out[5] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(out[6:], uint16(e.cfg.Width)&0x3FFF)
	binary.LittleEndian.PutUint16(out[8:], uint16(e.cfg.Height)&0x3FFF)
	b := out[vp8Prefix:]
	copy(b, videoMagic[:])
	binary.BigEndian.PutUint16(b[4:], uint16(e.cfg.Width))
	binary.BigEndian.PutUint16(b[6:], uint16(e.cfg.Height))
	binary.BigEndian.PutUint32(b[8:], n)
	var flags byte
	if key {
		flags |= 1
	}
	layerSync := key || tid == 0
	if layerSync {
		flags |= 2
	}
	droppable := tid == e.cfg.TemporalLayers-1 && tid > 0
	if droppable {
		flags |= 4
	}
	b[12] = flags
	b[13] = byte(tid)
	binary.BigEndian.PutUint64(b[14:], uint64(f.PTS/time.Microsecond))
	return &video.EncodedFrame{
		Data: out, Key: key, PTS: f.PTS, Width: e.cfg.Width, Height: e.cfg.Height,
		TemporalID: tid, LayerSync: layerSync, Droppable: droppable, QP: 30,
	}, nil
}

// VideoHeader is the parsed header of a fake encoded frame.
type VideoHeader struct {
	Width, Height int
	Counter       uint32
	Key           bool
	LayerSync     bool
	Droppable     bool
	TemporalID    int
	PTS           time.Duration
}

// ParseVideo parses a fake encoded frame.
func ParseVideo(b []byte) (VideoHeader, error) {
	if len(b) < vp8Prefix+videoHeaderLen || [4]byte(b[vp8Prefix:vp8Prefix+4]) != videoMagic {
		return VideoHeader{}, video.Corruptf("fake: not a fake video frame (%d bytes)", len(b))
	}
	b = b[vp8Prefix:]
	if len(b) < videoHeaderLen {
		return VideoHeader{}, video.Corruptf("fake: not a fake video frame (%d bytes)", len(b))
	}
	h := VideoHeader{
		Width:      int(binary.BigEndian.Uint16(b[4:])),
		Height:     int(binary.BigEndian.Uint16(b[6:])),
		Counter:    binary.BigEndian.Uint32(b[8:]),
		Key:        b[12]&1 != 0,
		LayerSync:  b[12]&2 != 0,
		Droppable:  b[12]&4 != 0,
		TemporalID: int(b[13]),
		PTS:        time.Duration(binary.BigEndian.Uint64(b[14:])) * time.Microsecond,
	}
	if h.Width == 0 || h.Height == 0 {
		return VideoHeader{}, video.Corruptf("fake: zero size")
	}
	return h, nil
}

// VideoDecoder is a fake video.Decoder: it checks the header, requires a
// key frame first, counts gaps in the counter sequence, and outputs a
// mid-grey I420 frame carrying the counter as a marker (ReadMarker).
type VideoDecoder struct {
	// MaxWidth/MaxHeight bound the output (0: 3840x2160).
	MaxWidth, MaxHeight int

	mu      sync.Mutex
	haveKey bool
	last    uint32
	started bool
	gaps    int
	frames  int
}

var _ video.Decoder = (*VideoDecoder)(nil)

// Configure implements video.Decoder.
func (d *VideoDecoder) Configure(cfg []byte, width, height int) error { return nil }

// Decode implements video.Decoder.
func (d *VideoDecoder) Decode(s media.Sample) ([]*video.Frame, error) {
	h, err := ParseVideo(s.Data)
	if err != nil {
		return nil, err
	}
	mw, mh := d.MaxWidth, d.MaxHeight
	if mw <= 0 {
		mw = 3840
	}
	if mh <= 0 {
		mh = 2160
	}
	if h.Width > mw || h.Height > mh {
		return nil, fmt.Errorf("fake: %dx%d: %w", h.Width, h.Height, video.ErrTooLarge)
	}
	d.mu.Lock()
	if !h.Key && !d.haveKey {
		d.mu.Unlock()
		return nil, video.ErrNeedKeyFrame
	}
	if h.Key {
		d.haveKey = true
	}
	if d.started && h.Counter != d.last+1 && h.Counter > d.last {
		d.gaps += int(h.Counter - d.last - 1)
	}
	d.started, d.last = true, h.Counter
	d.frames++
	d.mu.Unlock()
	f := NewI420(h.Width, h.Height, 128)
	f.PTS = s.PTS
	WriteMarker(f, uint16(h.Counter))
	return []*video.Frame{f}, nil
}

// Flush implements video.Decoder.
func (d *VideoDecoder) Flush() []*video.Frame {
	d.mu.Lock()
	d.haveKey, d.started = false, false
	d.mu.Unlock()
	return nil
}

// Close implements video.Decoder.
func (d *VideoDecoder) Close() {}

// Stats returns the frames decoded and the counter gaps seen.
func (d *VideoDecoder) Stats() (frames, gaps int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.frames, d.gaps
}

// Register registers the fake video encoder and decoder under VideoCodec.
func Register() {
	video.RegisterEncoder(VideoCodec, func() video.Encoder { return &VideoEncoder{} })
	video.Register(VideoCodec, func() video.Decoder { return &VideoDecoder{} })
}

// NewI420 returns a w x h 8-bit 4:2:0 frame filled with luma y and
// neutral chroma.
func NewI420(w, h int, y byte) *video.Frame {
	cw, ch := (w+1)/2, (h+1)/2
	f := &video.Frame{
		Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: make([]byte, w*h), U: make([]byte, cw*ch), V: make([]byte, cw*ch),
		YStride: w, UVStride: cw,
	}
	for i := range f.Y {
		f.Y[i] = y
	}
	for i := range f.U {
		f.U[i], f.V[i] = 128, 128
	}
	return f
}

// Marker geometry: 16 blocks of markerBlock x markerBlock luma pixels in
// a row at the top-left corner, bit 15 first; white = 1, black = 0.
const markerBlock = 8

// WriteMarker draws v into f's luma plane (frames narrower than 128 or
// shorter than 8 pixels get a truncated code).
func WriteMarker(f *video.Frame, v uint16) {
	for bit := 0; bit < 16; bit++ {
		val := byte(16)
		if v&(1<<(15-bit)) != 0 {
			val = 235
		}
		for y := 0; y < markerBlock && y < f.Height; y++ {
			row := f.Y[y*f.YStride:]
			for x := bit * markerBlock; x < (bit+1)*markerBlock && x < f.Width; x++ {
				row[x] = val
			}
		}
	}
}

// ReadMarker decodes the marker by thresholding the centre of each block;
// ok is false when the frame is too small to hold it.
func ReadMarker(f *video.Frame) (v uint16, ok bool) {
	if f == nil || f.Width < 16*markerBlock || f.Height < markerBlock || f.HighBitDepth() {
		return 0, false
	}
	c := markerBlock / 2
	for bit := 0; bit < 16; bit++ {
		if f.Y[c*f.YStride+bit*markerBlock+c] >= 128 {
			v |= 1 << (15 - bit)
		}
	}
	return v, true
}
