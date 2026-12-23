package webm

import (
	"encoding/binary"
	"io"
	"math"
	"sync"
	"time"

	"browser/media"
)

// Test-side EBML writer.

func encID(id uint32) []byte {
	switch {
	case id >= 1<<24:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<16:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<8:
		return []byte{byte(id >> 8), byte(id)}
	}
	return []byte{byte(id)}
}

func encSize(n int) []byte {
	for l := 1; l <= 8; l++ {
		if uint64(n) < 1<<(7*l)-1 {
			b := make([]byte, l)
			v := uint64(n) | 1<<(7*l)
			for i := l - 1; i >= 0; i-- {
				b[i] = byte(v)
				v >>= 8
			}
			return b
		}
	}
	panic("size")
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// M builds a master (or binary) element of known size.
func M(id uint32, children ...[]byte) []byte {
	body := cat(children...)
	return cat(encID(id), encSize(len(body)), body)
}

// MU builds a master element of unknown size.
func MU(id uint32, children ...[]byte) []byte {
	return cat(encID(id), []byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, cat(children...))
}

func U(id uint32, v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return M(id, b[i:])
}

func Fl(id uint32, f float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(f))
	return M(id, b[:])
}

func Str(id uint32, s string) []byte { return M(id, []byte(s)) }

func ebmlHeader(doc string) []byte {
	return M(idEBML, U(idEBMLVersion, 1), U(idEBMLReadVersion, 1), U(idEBMLMaxIDLength, 4),
		U(idEBMLMaxSizeLength, 8), Str(idDocType, doc), U(idDocTypeVersion, 4), U(idDocTypeReadVersion, 2))
}

func simpleBlock(track int, rel int16, flags byte, data []byte) []byte {
	return M(idSimpleBlock, cat(encSize(track), []byte{byte(uint16(rel) >> 8), byte(rel), flags}, data))
}

func blockGroup(track int, rel int16, data []byte, extra ...[]byte) []byte {
	blk := M(idBlock, cat(encSize(track), []byte{byte(uint16(rel) >> 8), byte(rel), 0}, data))
	return M(idBlockGroup, append([][]byte{blk}, extra...)...)
}

func videoTrack(num int, codec string, w, h int) []byte {
	return M(idTrackEntry, U(idTrackNumber, uint64(num)), U(idTrackType, 1), Str(idCodecID, codec),
		M(idVideo, U(idPixelWidth, uint64(w)), U(idPixelHeight, uint64(h))))
}

func opusTrack(num int) []byte {
	head := []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	return M(idTrackEntry, U(idTrackNumber, uint64(num)), U(idTrackType, 2), Str(idCodecID, "A_OPUS"),
		M(idCodecPrivate, head), U(idCodecDelay, 6500000), U(idSeekPreRoll, 80000000),
		M(idAudio, Fl(idSamplingFrequency, 48000), U(idChannels, 2)))
}

// memSource is a growing media.Source.
type memSource struct {
	mu       sync.Mutex
	b        []byte
	avail    int
	complete bool
}

func newMem(b []byte) *memSource { return &memSource{b: b, avail: len(b), complete: true} }

func (s *memSource) setAvail(n int) {
	s.mu.Lock()
	s.avail = min(n, len(s.b))
	s.complete = s.avail == len(s.b)
	s.mu.Unlock()
}

func (s *memSource) Size() (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(s.avail), s.complete
}

func (s *memSource) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if off < 0 {
		return 0, io.EOF
	}
	if off >= int64(s.avail) {
		if s.complete {
			return 0, io.EOF
		}
		return 0, media.ErrNeedMore
	}
	n := copy(p, s.b[off:s.avail])
	if n < len(p) {
		if s.complete {
			return n, io.EOF
		}
		return n, media.ErrNeedMore
	}
	return n, nil
}

// collector is a media.SegmentHandler.
type collector struct {
	inits   int
	tracks  []media.Track
	dur     int64
	samples []media.Sample
	calls   int
}

func (c *collector) InitSegment(t []media.Track, d time.Duration) error {
	c.inits++
	c.tracks = t
	c.dur = int64(d)
	return nil
}

func (c *collector) Samples(s []media.Sample) error {
	c.calls++
	c.samples = append(c.samples, s...)
	return nil
}

type discardSink struct{ n int }

func (s *discardSink) InitSegment([]media.Track, time.Duration) error { return nil }
func (s *discardSink) Samples(x []media.Sample) error                 { s.n += len(x); return nil }
