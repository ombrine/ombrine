// Package mp4mux writes fragmented MP4 (ISO BMFF) files the way Chromium's
// MediaRecorder does for "video/mp4": ftyp and an empty-sample-table moov
// (mvex/trex per track), then one moof+mdat fragment per video key frame
// (at least every MaxFragmentDuration), each traf with a tfdt and a trun.
// Video is H.264 (avc1 with avcC, length-prefixed samples) and audio Opus
// (Opus sample entry with dOps).
//
// Output is incremental: Take closes the open fragment and returns the
// bytes produced since the previous call. When nothing was ever taken,
// Close also writes the durations into mvhd, tkhd and mdhd, as Chromium
// does for a recording delivered in one blob.
//
// The muxer is driven by one goroutine; inputs are validated and never
// cause a panic. Memory: the open fragment holds at most
// MaxFragmentSamples samples (it is closed when full), each at most
// media.MaxSampleSize bytes.
package mp4mux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"browser/media"
)

// Track describes one track.
type Track struct {
	Video         bool
	Codec         string // media.CodecH264 or media.CodecOpus
	Width, Height int
	SampleRate    int
	Channels      int
	// CodecPrivate is the avcC record (H.264) or the OpusHead (Opus).
	CodecPrivate []byte
}

// MaxFragmentDuration bounds the duration of one fragment.
const MaxFragmentDuration = 5 * time.Second

// MaxFragmentSamples bounds the samples of one fragment.
const MaxFragmentSamples = 4096

// MaxTracks bounds the tracks of one file.
const MaxTracks = 8

// Errors.
var (
	ErrClosed   = errors.New("mp4mux: muxer closed")
	ErrTrack    = errors.New("mp4mux: invalid track")
	ErrTooLarge = errors.New("mp4mux: sample too large")
)

const (
	videoTimescale = 30000
	movieTimescale = 1000
)

type sample struct {
	pts, dur time.Duration
	key      bool
	data     []byte
}

type trackState struct {
	Track
	timescale int64
	pending   []sample
	last      time.Duration // last pts written, -1 before the first
	tkhdDur   int           // offset of the tkhd duration field (-1 unknown)
	mdhdDur   int           // offset of the mdhd duration field
	end       time.Duration // end time of the last sample
}

// Muxer writes one file.
type Muxer struct {
	tracks  []trackState
	video   int
	out     []byte
	base    int64
	taken   bool
	header  bool
	closed  bool
	seq     uint32
	fragAt  time.Duration // pts of the open fragment's first sample
	nSample int
	nBytes  int
	mvhdDur int
}

// New returns a muxer for tracks (video first, as Chromium orders them).
func New(tracks []Track) (*Muxer, error) {
	if len(tracks) == 0 || len(tracks) > MaxTracks {
		return nil, fmt.Errorf("%w: %d tracks", ErrTrack, len(tracks))
	}
	m := &Muxer{video: -1}
	for i, t := range tracks {
		ts := trackState{Track: t, last: -1, tkhdDur: -1, mdhdDur: -1}
		switch {
		case t.Video && t.Codec == media.CodecH264:
			if t.Width < 0 || t.Height < 0 || t.Width > media.MaxVideoWidth || t.Height > media.MaxVideoHeight {
				return nil, fmt.Errorf("%w: video size %dx%d", ErrTrack, t.Width, t.Height)
			}
			ts.timescale = videoTimescale
			if m.video < 0 {
				m.video = i
			}
		case !t.Video && t.Codec == media.CodecOpus:
			if t.SampleRate < 1 || t.SampleRate > media.MaxSampleRate || t.Channels < 1 || t.Channels > 2 {
				return nil, fmt.Errorf("%w: audio %d Hz, %d channels", ErrTrack, t.SampleRate, t.Channels)
			}
			ts.timescale = int64(t.SampleRate)
		default:
			return nil, fmt.Errorf("%w: codec %q", ErrTrack, t.Codec)
		}
		if len(t.CodecPrivate) > 1<<16 {
			return nil, fmt.Errorf("%w: codec private of %d bytes", ErrTrack, len(t.CodecPrivate))
		}
		ts.CodecPrivate = append([]byte(nil), t.CodecPrivate...)
		m.tracks = append(m.tracks, ts)
	}
	return m, nil
}

// SetVideoSize sets the size of video track i (before the header).
func (m *Muxer) SetVideoSize(i, w, h int) {
	if m.header || i < 0 || i >= len(m.tracks) || !m.tracks[i].Video ||
		w < 1 || h < 1 || w > media.MaxVideoWidth || h > media.MaxVideoHeight {
		return
	}
	m.tracks[i].Width, m.tracks[i].Height = w, h
}

// SetCodecPrivate replaces the configuration of track i (before the
// header).
func (m *Muxer) SetCodecPrivate(i int, p []byte) {
	if m.header || i < 0 || i >= len(m.tracks) || len(p) > 1<<16 {
		return
	}
	m.tracks[i].CodecPrivate = append([]byte(nil), p...)
}

// HeaderWritten reports whether ftyp and moov were written.
func (m *Muxer) HeaderWritten() bool { return m.header }

// Pending returns the bytes waiting to be taken, including the open
// fragment's samples.
func (m *Muxer) Pending() int { return len(m.out) + m.nBytes }

// Written returns the bytes produced so far (taken or not; the open
// fragment not included).
func (m *Muxer) Written() int64 { return m.base + int64(len(m.out)) }

// Take closes the open fragment and returns the bytes produced since the
// last call.
func (m *Muxer) Take() []byte {
	m.flush()
	if len(m.out) == 0 {
		return nil
	}
	b := m.out
	m.base += int64(len(b))
	m.out = nil
	m.taken = true
	return b
}

// Close ends the file (see the package comment).
func (m *Muxer) Close() {
	if m.closed {
		return
	}
	m.WriteHeader()
	m.flush()
	m.closed = true
	if m.taken || m.base != 0 {
		return
	}
	var dur time.Duration
	for i := range m.tracks {
		t := &m.tracks[i]
		dur = max(dur, t.end)
		if t.mdhdDur >= 0 && t.mdhdDur+4 <= len(m.out) {
			binary.BigEndian.PutUint32(m.out[t.mdhdDur:], uint32(min(int64(t.end)*t.timescale/int64(time.Second), 1<<32-1)))
		}
		if t.tkhdDur >= 0 && t.tkhdDur+4 <= len(m.out) {
			binary.BigEndian.PutUint32(m.out[t.tkhdDur:], uint32(min(t.end.Milliseconds(), 1<<32-1)))
		}
	}
	if m.mvhdDur > 0 && m.mvhdDur+4 <= len(m.out) {
		binary.BigEndian.PutUint32(m.out[m.mvhdDur:], uint32(min(dur.Milliseconds(), 1<<32-1)))
	}
}

// Write adds one sample of track i at pts (from the start of the
// recording) lasting dur; key marks a sync sample (audio samples always
// are). Timestamps are kept non-decreasing per track.
func (m *Muxer) Write(i int, pts, dur time.Duration, key bool, data []byte) error {
	if m.closed {
		return ErrClosed
	}
	if i < 0 || i >= len(m.tracks) {
		return ErrTrack
	}
	if len(data) > media.MaxSampleSize {
		return ErrTooLarge
	}
	m.WriteHeader()
	t := &m.tracks[i]
	if !t.Video {
		key = true
	}
	pts = max(pts, 0)
	pts = min(pts, 1<<62)
	if pts < t.last {
		pts = t.last
	}
	dur = max(0, min(dur, 10*time.Second))
	if m.nSample > 0 && ((i == m.video && key) || pts-m.fragAt >= MaxFragmentDuration ||
		m.nSample >= MaxFragmentSamples || m.nBytes+len(data) > media.MaxSampleSize) {
		m.flush()
	}
	if m.nSample == 0 {
		m.fragAt = pts
	}
	t.last = pts
	t.end = max(t.end, pts+dur)
	t.pending = append(t.pending, sample{pts, dur, key, append([]byte(nil), data...)})
	m.nSample++
	m.nBytes += len(data)
	return nil
}

// ---------------------------------------------------------------- boxes

// box appends a box of type typ whose body body() appends.
func box(b []byte, typ string, body func([]byte) []byte) []byte {
	start := len(b)
	b = append(b, 0, 0, 0, 0)
	b = append(b, typ...)
	b = body(b)
	binary.BigEndian.PutUint32(b[start:], uint32(len(b)-start))
	return b
}

// fullBox appends a full box (version and flags).
func fullBox(b []byte, typ string, version byte, flags uint32, body func([]byte) []byte) []byte {
	return box(b, typ, func(b []byte) []byte {
		b = append(b, version, byte(flags>>16), byte(flags>>8), byte(flags))
		return body(b)
	})
}

func u16(b []byte, v int) []byte    { return binary.BigEndian.AppendUint16(b, uint16(v)) }
func u32(b []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(b, v) }
func zeros(b []byte, n int) []byte  { return append(b, make([]byte, n)...) }

var matrix = []uint32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}

func appendMatrix(b []byte) []byte {
	for _, v := range matrix {
		b = u32(b, v)
	}
	return b
}

// WriteHeader writes ftyp and moov (once; Write calls it).
func (m *Muxer) WriteHeader() {
	if m.header || m.closed {
		return
	}
	m.header = true
	b := m.out
	b = box(b, "ftyp", func(b []byte) []byte {
		b = append(b, "isom"...)
		b = u32(b, 0x200)
		b = append(b, "isomiso6iso2"...)
		if m.video >= 0 {
			b = append(b, "avc1"...)
		}
		return append(b, "mp41"...)
	})
	b = box(b, "moov", func(b []byte) []byte {
		b = fullBox(b, "mvhd", 0, 0, func(b []byte) []byte {
			b = u32(b, 0) // creation time
			b = u32(b, 0) // modification time
			b = u32(b, movieTimescale)
			m.mvhdDur = int(m.base) + len(b)
			b = u32(b, 0) // duration (unknown)
			b = u32(b, 0x00010000)
			b = u16(b, 0x0100)
			b = zeros(b, 10)
			b = appendMatrix(b)
			b = zeros(b, 24)
			return u32(b, uint32(len(m.tracks)+1))
		})
		for i := range m.tracks {
			b = m.trak(b, i)
		}
		return box(b, "mvex", func(b []byte) []byte {
			for i := range m.tracks {
				b = fullBox(b, "trex", 0, 0, func(b []byte) []byte {
					b = u32(b, uint32(i+1))
					b = u32(b, 1) // sample description index
					b = u32(b, 0)
					b = u32(b, 0)
					return u32(b, 0)
				})
			}
			return b
		})
	})
	m.out = b
}

func (m *Muxer) trak(b []byte, i int) []byte {
	t := &m.tracks[i]
	return box(b, "trak", func(b []byte) []byte {
		b = fullBox(b, "tkhd", 0, 3, func(b []byte) []byte {
			b = u32(b, 0)
			b = u32(b, 0)
			b = u32(b, uint32(i+1))
			b = u32(b, 0)
			t.tkhdDur = int(m.base) + len(b)
			b = u32(b, 0) // duration
			b = zeros(b, 8)
			b = u16(b, 0) // layer
			b = u16(b, 0) // alternate group
			vol := 0x0100
			if t.Video {
				vol = 0
			}
			b = u16(b, vol)
			b = u16(b, 0)
			b = appendMatrix(b)
			w, h := t.Width, t.Height
			if !t.Video {
				w, h = 0, 0
			}
			b = u32(b, uint32(w)<<16)
			return u32(b, uint32(h)<<16)
		})
		return box(b, "mdia", func(b []byte) []byte {
			b = fullBox(b, "mdhd", 0, 0, func(b []byte) []byte {
				b = u32(b, 0)
				b = u32(b, 0)
				b = u32(b, uint32(t.timescale))
				t.mdhdDur = int(m.base) + len(b)
				b = u32(b, 0)
				b = u16(b, 0x55c4) // "und"
				return u16(b, 0)
			})
			handler, name := "soun", "SoundHandler"
			if t.Video {
				handler, name = "vide", "VideoHandler"
			}
			b = fullBox(b, "hdlr", 0, 0, func(b []byte) []byte {
				b = u32(b, 0)
				b = append(b, handler...)
				b = zeros(b, 12)
				b = append(b, name...)
				return append(b, 0)
			})
			return box(b, "minf", func(b []byte) []byte {
				if t.Video {
					b = fullBox(b, "vmhd", 0, 1, func(b []byte) []byte { return zeros(b, 8) })
				} else {
					b = fullBox(b, "smhd", 0, 0, func(b []byte) []byte { return zeros(b, 4) })
				}
				b = box(b, "dinf", func(b []byte) []byte {
					return fullBox(b, "dref", 0, 0, func(b []byte) []byte {
						b = u32(b, 1)
						return fullBox(b, "url ", 0, 1, func(b []byte) []byte { return b })
					})
				})
				return box(b, "stbl", func(b []byte) []byte {
					b = fullBox(b, "stsd", 0, 0, func(b []byte) []byte {
						b = u32(b, 1)
						return m.sampleEntry(b, t)
					})
					b = fullBox(b, "stts", 0, 0, func(b []byte) []byte { return u32(b, 0) })
					b = fullBox(b, "stsc", 0, 0, func(b []byte) []byte { return u32(b, 0) })
					b = fullBox(b, "stsz", 0, 0, func(b []byte) []byte { return zeros(b, 8) })
					return fullBox(b, "stco", 0, 0, func(b []byte) []byte { return u32(b, 0) })
				})
			})
		})
	})
}

func (m *Muxer) sampleEntry(b []byte, t *trackState) []byte {
	if t.Video {
		return box(b, "avc1", func(b []byte) []byte {
			b = zeros(b, 6)
			b = u16(b, 1) // data reference index
			b = zeros(b, 16)
			w, h := t.Width, t.Height
			if w < 1 || h < 1 {
				w, h = 640, 480
			}
			b = u16(b, w)
			b = u16(b, h)
			b = u32(b, 0x00480000)
			b = u32(b, 0x00480000)
			b = u32(b, 0)
			b = u16(b, 1) // frame count
			b = zeros(b, 32)
			b = u16(b, 0x18)
			b = u16(b, 0xffff)
			if len(t.CodecPrivate) > 0 {
				b = box(b, "avcC", func(b []byte) []byte { return append(b, t.CodecPrivate...) })
			}
			return b
		})
	}
	return box(b, "Opus", func(b []byte) []byte {
		b = zeros(b, 6)
		b = u16(b, 1)
		b = zeros(b, 8)
		b = u16(b, t.Channels)
		b = u16(b, 16)
		b = zeros(b, 4)
		b = u32(b, uint32(min(t.SampleRate, 65535))<<16)
		return box(b, "dOps", func(b []byte) []byte {
			pre, rate, gain := 0, 48000, 0
			if h := t.CodecPrivate; len(h) >= 19 && string(h[:8]) == "OpusHead" {
				pre = int(binary.LittleEndian.Uint16(h[10:]))
				rate = int(binary.LittleEndian.Uint32(h[12:]))
				gain = int(binary.LittleEndian.Uint16(h[16:]))
			}
			b = append(b, 0, byte(t.Channels))
			b = u16(b, pre)
			b = u32(b, uint32(rate))
			b = u16(b, gain)
			return append(b, 0) // mapping family 0
		})
	})
}

// flush writes the open fragment as moof+mdat.
func (m *Muxer) flush() {
	if m.nSample == 0 {
		return
	}
	m.seq++
	b := m.out
	moofStart := len(b)
	var offsets []int // per track with samples: offset of the trun data_offset field
	var order []int
	b = box(b, "moof", func(b []byte) []byte {
		b = fullBox(b, "mfhd", 0, 0, func(b []byte) []byte { return u32(b, m.seq) })
		for i := range m.tracks {
			t := &m.tracks[i]
			if len(t.pending) == 0 {
				continue
			}
			order = append(order, i)
			b = box(b, "traf", func(b []byte) []byte {
				b = fullBox(b, "tfhd", 0, 0x020000, func(b []byte) []byte { return u32(b, uint32(i+1)) })
				b = fullBox(b, "tfdt", 1, 0, func(b []byte) []byte {
					return binary.BigEndian.AppendUint64(b, uint64(t.ticks(t.pending[0].pts)))
				})
				return fullBox(b, "trun", 0, 0x000701, func(b []byte) []byte {
					b = u32(b, uint32(len(t.pending)))
					offsets = append(offsets, len(b))
					b = u32(b, 0) // data offset, patched below
					for k, s := range t.pending {
						d := t.ticks(s.pts+s.dur) - t.ticks(s.pts)
						if k+1 < len(t.pending) {
							d = t.ticks(t.pending[k+1].pts) - t.ticks(s.pts)
						}
						b = u32(b, uint32(max(0, min(d, 1<<32-1))))
						b = u32(b, uint32(len(s.data)))
						flags := uint32(0x02000000) // depends on no other sample
						if !s.key {
							flags = 0x01010000 // depends on others, not a sync sample
						}
						b = u32(b, flags)
					}
					return b
				})
			})
		}
		return b
	})
	// mdat: the samples of each traf in order
	dataStart := len(b) + 8
	pos := dataStart
	for k, i := range order {
		binary.BigEndian.PutUint32(b[offsets[k]:], uint32(pos-moofStart))
		for _, s := range m.tracks[i].pending {
			pos += len(s.data)
		}
	}
	b = u32(b, uint32(pos-dataStart+8))
	b = append(b, "mdat"...)
	for _, i := range order {
		t := &m.tracks[i]
		for k := range t.pending {
			b = append(b, t.pending[k].data...)
			t.pending[k] = sample{}
		}
		t.pending = t.pending[:0]
	}
	m.out = b
	m.nSample, m.nBytes = 0, 0
}

// ticks converts d to the track's timescale.
func (t *trackState) ticks(d time.Duration) int64 {
	return int64(d/time.Microsecond) * t.timescale / 1000000
}
