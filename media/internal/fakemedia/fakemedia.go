// Package fakemedia is a tiny synthetic container and pair of codecs for
// testing the playback pipeline, MSE and the media element without real
// codecs: a file is a header record followed by sample records; video
// samples carry a Y/U/V colour the decoder fills the frame with, audio
// samples a constant level. Importing the package registers the
// container ("fake", MIME video/x-fake and audio/x-fake) and the decoders
// ("fakev", "fakea"). Test-only: never imported by the browser.
package fakemedia

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/support"
)

const (
	CodecV = "fakev"
	CodecA = "fakea"
	magic  = "FAKEMEDIA"
)

// Spec describes a synthetic stream.
type Spec struct {
	Video      bool
	W, H       int
	FPS        int
	KeyEvery   int // key frame interval in frames (default 10)
	Audio      bool
	Rate       int // audio sample rate (default 8000)
	Channels   int // default 1
	AudioFrame time.Duration
	Duration   time.Duration
	NoDuration bool // header without duration (live-like)
	Start      time.Duration
}

func (s *Spec) defaults() {
	if s.FPS <= 0 {
		s.FPS = 30
	}
	if s.KeyEvery <= 0 {
		s.KeyEvery = 10
	}
	if s.Rate <= 0 {
		s.Rate = 8000
	}
	if s.Channels <= 0 {
		s.Channels = 1
	}
	if s.AudioFrame <= 0 {
		s.AudioFrame = 20 * time.Millisecond
	}
	if s.W <= 0 {
		s.W, s.H = 32, 16
	}
}

// Tracks returns the tracks of a spec (video id 1, audio id 2).
func (s Spec) Tracks() []media.Track {
	s.defaults()
	var ts []media.Track
	if s.Video {
		ts = append(ts, media.Track{ID: 1, Kind: media.KindVideo, Codec: CodecV, CodecString: CodecV, Width: s.W, Height: s.H})
	}
	if s.Audio {
		ts = append(ts, media.Track{ID: 2, Kind: media.KindAudio, Codec: CodecA, CodecString: CodecA, SampleRate: s.Rate, Channels: s.Channels})
	}
	return ts
}

// Samples returns the samples of a spec in decode order, interleaved by
// time, between from and to.
func (s Spec) Samples(from, to time.Duration) []media.Sample {
	s.defaults()
	var out []media.Sample
	fd := time.Second / time.Duration(s.FPS)
	vi, ai := 0, 0
	for {
		vt := s.Start + time.Duration(vi)*fd
		at := s.Start + time.Duration(ai)*s.AudioFrame
		vok := s.Video && vt < s.Start+s.Duration
		aok := s.Audio && at < s.Start+s.Duration
		if !vok && !aok {
			break
		}
		if vok && (!aok || vt <= at) {
			if vt >= from && vt < to {
				c := byte(16 + vi%200)
				out = append(out, media.Sample{Track: 1, PTS: vt, DTS: vt, Duration: fd, Key: vi%s.KeyEvery == 0, Data: []byte{c, 128, 128}})
			}
			vi++
		} else {
			if at >= from && at < to {
				lvl := math.Float32bits(float32(ai%10) / 10)
				d := make([]byte, 4)
				binary.LittleEndian.PutUint32(d, lvl)
				out = append(out, media.Sample{Track: 2, PTS: at, DTS: at, Duration: s.AudioFrame, Key: true, Data: d})
			}
			ai++
		}
	}
	return out
}

// Header encodes the init record.
func Header(s Spec) []byte {
	s.defaults()
	b := []byte(magic)
	put := func(v uint64) { b = binary.LittleEndian.AppendUint64(b, v) }
	flags := uint64(0)
	if s.Video {
		flags |= 1
	}
	if s.Audio {
		flags |= 2
	}
	put(flags)
	put(uint64(s.W))
	put(uint64(s.H))
	put(uint64(s.Rate))
	put(uint64(s.Channels))
	if s.NoDuration {
		put(0)
	} else {
		put(uint64(s.Duration))
	}
	return b
}

const headerLen = len(magic) + 6*8

// EncodeSamples encodes sample records.
func EncodeSamples(ss []media.Sample) []byte {
	var b []byte
	for _, s := range ss {
		b = append(b, 'S', byte(s.Track))
		b = binary.LittleEndian.AppendUint64(b, uint64(s.PTS))
		b = binary.LittleEndian.AppendUint64(b, uint64(s.DTS))
		b = binary.LittleEndian.AppendUint64(b, uint64(s.Duration))
		k := byte(0)
		if s.Key {
			k = 1
		}
		b = append(b, k)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(s.Data)))
		b = append(b, s.Data...)
	}
	return b
}

const recHead = 2 + 24 + 1 + 4

// File encodes a whole progressive file.
func File(s Spec) []byte {
	s.defaults()
	return append(Header(s), EncodeSamples(s.Samples(0, s.Start+s.Duration+time.Hour))...)
}

func parseHeader(b []byte) (Spec, error) {
	if len(b) < headerLen {
		return Spec{}, media.ErrNeedMore
	}
	if string(b[:len(magic)]) != magic {
		return Spec{}, media.ErrInvalid
	}
	g := func(i int) uint64 { return binary.LittleEndian.Uint64(b[len(magic)+8*i:]) }
	s := Spec{Video: g(0)&1 != 0, Audio: g(0)&2 != 0, W: int(g(1)), H: int(g(2)), Rate: int(g(3)), Channels: int(g(4)), Duration: time.Duration(g(5))}
	if s.W > 4096 || s.H > 4096 || s.Rate > 192000 || s.Channels > 8 {
		return Spec{}, media.ErrInvalid
	}
	if s.Duration == 0 {
		s.NoDuration = true
	}
	return s, nil
}

func parseRecord(b []byte) (media.Sample, int, error) {
	if len(b) < recHead {
		return media.Sample{}, 0, media.ErrNeedMore
	}
	if b[0] != 'S' {
		return media.Sample{}, 0, media.ErrInvalid
	}
	n := int(binary.LittleEndian.Uint32(b[27:]))
	if n > 1<<20 {
		return media.Sample{}, 0, media.ErrInvalid
	}
	if len(b) < recHead+n {
		return media.Sample{}, 0, media.ErrNeedMore
	}
	s := media.Sample{Track: int(b[1]), PTS: time.Duration(binary.LittleEndian.Uint64(b[2:])), DTS: time.Duration(binary.LittleEndian.Uint64(b[10:])),
		Duration: time.Duration(binary.LittleEndian.Uint64(b[18:])), Key: b[26] == 1, Data: append([]byte(nil), b[recHead:recHead+n]...)}
	return s, recHead + n, nil
}

// demuxer over a media.Source.
type demuxer struct {
	src  media.Source
	spec Spec
	off  int64
}

func open(src media.Source) (media.Demuxer, error) {
	h := make([]byte, headerLen)
	n, err := src.ReadAt(h, 0)
	if n < headerLen {
		if err == nil || errors.Is(err, media.ErrNeedMore) {
			return nil, media.ErrNeedMore
		}
		return nil, media.ErrInvalid
	}
	s, err := parseHeader(h)
	if err != nil {
		return nil, err
	}
	return &demuxer{src: src, spec: s, off: int64(headerLen)}, nil
}

func (d *demuxer) Tracks() []media.Track { return d.spec.Tracks() }
func (d *demuxer) Duration() time.Duration {
	if d.spec.NoDuration {
		return 0
	}
	return d.spec.Duration
}

func (d *demuxer) ReadSample() (media.Sample, error) {
	head := make([]byte, recHead)
	n, err := d.src.ReadAt(head, d.off)
	if n < recHead {
		if n == 0 && errors.Is(err, io.EOF) {
			return media.Sample{}, io.EOF
		}
		if errors.Is(err, io.EOF) {
			return media.Sample{}, media.ErrInvalid
		}
		return media.Sample{}, media.ErrNeedMore
	}
	ln := int(binary.LittleEndian.Uint32(head[27:]))
	if ln > 1<<20 {
		return media.Sample{}, media.ErrInvalid
	}
	full := make([]byte, recHead+ln)
	n, err = d.src.ReadAt(full, d.off)
	if n < len(full) {
		if errors.Is(err, io.EOF) {
			return media.Sample{}, media.ErrInvalid
		}
		return media.Sample{}, media.ErrNeedMore
	}
	s, k, err := parseRecord(full)
	if err != nil {
		return media.Sample{}, err
	}
	d.off += int64(k)
	return s, nil
}

func (d *demuxer) Seek(t time.Duration) error {
	// rescan from the start for the last key frame <= t per track (the
	// earliest of them across tracks)
	off := int64(headerLen)
	best := off
	for {
		head := make([]byte, recHead)
		n, _ := d.src.ReadAt(head, off)
		if n < recHead {
			break
		}
		ln := int64(binary.LittleEndian.Uint32(head[27:]))
		pts := time.Duration(binary.LittleEndian.Uint64(head[2:]))
		if pts > t {
			break
		}
		if head[26] == 1 && head[1] == 1 || !d.spec.Video {
			best = off
		}
		off += int64(recHead) + ln
	}
	d.off = best
	return nil
}

// segment parser for MSE.
type parser struct {
	buf  []byte
	init bool
}

func (p *parser) Reset() { p.buf = nil }

func (p *parser) Append(b []byte, h media.SegmentHandler) error {
	p.buf = append(p.buf, b...)
	for len(p.buf) > 0 {
		if len(p.buf) >= len(magic) && string(p.buf[:len(magic)]) == magic {
			s, err := parseHeader(p.buf)
			if err != nil {
				if errors.Is(err, media.ErrNeedMore) {
					return nil
				}
				return err
			}
			p.buf = p.buf[headerLen:]
			d := s.Duration
			if s.NoDuration {
				d = 0
			}
			if err := h.InitSegment(s.Tracks(), d); err != nil {
				return err
			}
			continue
		}
		var batch []media.Sample
		for len(p.buf) > 0 && p.buf[0] == 'S' {
			s, n, err := parseRecord(p.buf)
			if errors.Is(err, media.ErrNeedMore) {
				break
			}
			if err != nil {
				return err
			}
			batch = append(batch, s)
			p.buf = p.buf[n:]
		}
		if len(batch) > 0 {
			if err := h.Samples(batch); err != nil {
				return err
			}
			continue
		}
		if len(p.buf) > 0 && p.buf[0] != 'S' && p.buf[0] != magic[0] {
			return media.ErrInvalid
		}
		return nil
	}
	return nil
}

// ---------------------------------------------------------------------------
// decoders

type vdec struct {
	w, h   int
	gotKey bool
}

func (d *vdec) Configure(cfg []byte, w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("fakev: no size")
	}
	d.w, d.h = w, h
	return nil
}

func (d *vdec) Decode(s media.Sample) ([]*video.Frame, error) {
	if len(s.Data) < 3 {
		return nil, video.Corruptf("short sample")
	}
	if s.Key {
		d.gotKey = true
	}
	if !d.gotKey {
		return nil, video.ErrNeedKeyFrame
	}
	cw, ch := (d.w+1)/2, (d.h+1)/2
	f := &video.Frame{Width: d.w, Height: d.h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1, YStride: d.w, UVStride: cw,
		Y: make([]byte, d.w*d.h), U: make([]byte, cw*ch), V: make([]byte, cw*ch), PTS: s.PTS, Duration: s.Duration,
		Color: media.ColorInfo{Matrix: media.MatrixBT601, FullRange: true}}
	fill(f.Y, s.Data[0])
	fill(f.U, s.Data[1])
	fill(f.V, s.Data[2])
	return []*video.Frame{f}, nil
}

func fill(b []byte, v byte) {
	for i := range b {
		b[i] = v
	}
}

func (d *vdec) Flush() []*video.Frame { d.gotKey = false; return nil }
func (d *vdec) Close()                {}

type adec struct{ rate, ch int }

func (d *adec) Configure(cfg []byte, rate, ch int) error {
	if rate <= 0 || ch <= 0 {
		return fmt.Errorf("fakea: bad format")
	}
	d.rate, d.ch = rate, ch
	return nil
}

func (d *adec) Decode(s media.Sample) (*audio.Buffer, error) {
	if len(s.Data) < 4 {
		return nil, audio.Corruptf("short")
	}
	lvl := math.Float32frombits(binary.LittleEndian.Uint32(s.Data))
	n := int(s.Duration.Seconds() * float64(d.rate))
	if n <= 0 || n > 1<<16 {
		return nil, audio.Corruptf("bad duration")
	}
	data := make([]float32, n*d.ch)
	for i := range data {
		data[i] = lvl
	}
	return &audio.Buffer{PTS: s.PTS, SampleRate: d.rate, Channels: d.ch, Data: data}, nil
}

func (d *adec) Flush() {}
func (d *adec) Close() {}

var once sync.Once

// Register registers the fake container and codecs (idempotent; also
// done by init).
func Register() {
	once.Do(func() {
		media.RegisterContainer(&media.ContainerFormat{
			Name:             "fake",
			MIMETypes:        []string{"video/x-fake", "audio/x-fake"},
			Sniff:            func(h []byte) bool { return len(h) >= len(magic) && string(h[:len(magic)]) == magic },
			Open:             open,
			NewSegmentParser: func() media.SegmentParser { return &parser{} },
		})
		video.Register(CodecV, func() video.Decoder { return &vdec{} })
		audio.Register(CodecA, func() audio.Decoder { return &adec{} })
		support.RegisterTestContainer("video/x-fake", "fake", true, []string{CodecV, CodecA})
		support.RegisterTestContainer("audio/x-fake", "fake", false, []string{CodecA})
	})
}

func init() { Register() }
