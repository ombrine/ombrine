package pipeline

import (
	"errors"
	"io"
	"sync"
	"time"

	"browser/media"
)

// MaxProgressiveBytes caps the bytes one progressive resource keeps in
// memory (the whole file is buffered; range requests are a TODO).
const MaxProgressiveBytes = 512 << 20

// ErrSourceTooLarge is reported when a progressive resource exceeds
// MaxProgressiveBytes.
var ErrSourceTooLarge = errors.New("pipeline: media resource too large")

// ByteSource is a growing in-memory media.Source fed by the network
// fetch: Append adds bytes, Finish marks the end. Readers block nowhere:
// ReadAt past the received bytes returns media.ErrNeedMore and the
// pipeline retries when woken.
type ByteSource struct {
	mu       sync.Mutex
	data     []byte
	complete bool
	err      error
	wakers   []func()
	total    int64 // expected size (Content-Length), 0 unknown
	updated  time.Time
}

// NewByteSource returns an empty source; total is the expected size or 0.
func NewByteSource(total int64) *ByteSource {
	if total < 0 || total > MaxProgressiveBytes {
		total = 0
	}
	return &ByteSource{total: total}
}

// NewCompleteSource wraps bytes that are already complete.
func NewCompleteSource(b []byte) *ByteSource {
	return &ByteSource{data: b, complete: true, total: int64(len(b))}
}

// Append adds received bytes. It returns ErrSourceTooLarge beyond the cap.
func (s *ByteSource) Append(b []byte) error {
	s.mu.Lock()
	if len(s.data)+len(b) > MaxProgressiveBytes {
		s.err = ErrSourceTooLarge
		s.mu.Unlock()
		s.wake()
		return ErrSourceTooLarge
	}
	if s.data == nil && s.total > 0 {
		s.data = make([]byte, 0, s.total)
	}
	s.data = append(s.data, b...)
	s.mu.Unlock()
	s.wake()
	return nil
}

// Finish marks the resource complete (err != nil: the download failed;
// what arrived stays readable).
func (s *ByteSource) Finish(err error) {
	s.mu.Lock()
	s.complete = true
	if err != nil && s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.wake()
}

// Err returns the download error, if any.
func (s *ByteSource) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Size implements media.Source.
func (s *ByteSource) Size() (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.data)), s.complete
}

// Total returns the expected size (Content-Length) or the received size
// once complete; 0 when unknown.
func (s *ByteSource) Total() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.complete {
		return int64(len(s.data))
	}
	return s.total
}

// ReadAt implements io.ReaderAt over the received bytes.
func (s *ByteSource) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if off < 0 {
		return 0, media.ErrInvalid
	}
	if off >= int64(len(s.data)) {
		if s.complete {
			return 0, io.EOF
		}
		return 0, media.ErrNeedMore
	}
	n := copy(p, s.data[off:])
	if n < len(p) {
		if s.complete {
			return n, io.EOF
		}
		return n, media.ErrNeedMore
	}
	return n, nil
}

// Head returns up to n leading bytes received so far (sniffing).
func (s *ByteSource) Head(n int) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > len(s.data) {
		n = len(s.data)
	}
	return append([]byte(nil), s.data[:n]...)
}

// OnData registers a function called (on the appending goroutine) after
// every Append and Finish.
func (s *ByteSource) OnData(f func()) {
	s.mu.Lock()
	s.wakers = append(s.wakers, f)
	s.mu.Unlock()
}

func (s *ByteSource) wake() {
	s.mu.Lock()
	ws := append([]func(){}, s.wakers...)
	s.mu.Unlock()
	for _, f := range ws {
		f()
	}
}

// ---------------------------------------------------------------------------

// Reader pulls the coded samples of one track in decode order. MSE track
// buffer readers (mse.Reader) and demuxReader implement it.
type Reader interface {
	Next() (media.Sample, *media.Track, media.ReadStatus)
	Seek(t time.Duration)
	SetWake(func())
	Close()
}

// demuxReader reads one track of a progressive resource through its own
// Demuxer instance (each selected track gets one, so badly interleaved
// files never stall one decoder behind the other's queue).
type demuxReader struct {
	mu       sync.Mutex
	d        media.Demuxer
	track    *media.Track
	seekTo   time.Duration
	needSeek bool
	wake     func()
	src      *ByteSource
	failed   bool
}

func newDemuxReader(d media.Demuxer, t *media.Track, src *ByteSource) *demuxReader {
	r := &demuxReader{d: d, track: t, src: src}
	if src != nil {
		src.OnData(func() {
			r.mu.Lock()
			w := r.wake
			r.mu.Unlock()
			if w != nil {
				w()
			}
		})
	}
	return r
}

func (r *demuxReader) SetWake(f func()) {
	r.mu.Lock()
	r.wake = f
	r.mu.Unlock()
}

func (r *demuxReader) Seek(t time.Duration) {
	r.mu.Lock()
	r.seekTo, r.needSeek = t, true
	r.mu.Unlock()
}

func (r *demuxReader) Close() {}

func (r *demuxReader) Next() (s media.Sample, cfg *media.Track, st media.ReadStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() {
		if e := recover(); e != nil {
			r.failed = true
			s, cfg, st = media.Sample{}, nil, media.ReadError
		}
	}()
	if r.failed {
		return media.Sample{}, nil, media.ReadError
	}
	if r.needSeek {
		err := r.d.Seek(r.seekTo)
		if errors.Is(err, media.ErrNeedMore) {
			return media.Sample{}, nil, media.ReadWait
		}
		if err != nil && !errors.Is(err, io.EOF) {
			r.failed = true
			return media.Sample{}, nil, media.ReadError
		}
		r.needSeek = false
	}
	// samples of other tracks are skipped; each read consumes input, so
	// the loop ends with the data
	for {
		smp, err := r.d.ReadSample()
		switch {
		case err == nil:
		case errors.Is(err, media.ErrNeedMore):
			if r.src != nil && r.src.Err() != nil {
				if _, complete := r.src.Size(); complete {
					return media.Sample{}, nil, media.ReadEOF
				}
			}
			return media.Sample{}, nil, media.ReadWait
		case errors.Is(err, io.EOF):
			return media.Sample{}, nil, media.ReadEOF
		default:
			r.failed = true
			return media.Sample{}, nil, media.ReadError
		}
		if smp.Track == r.track.ID {
			return smp, r.track, media.ReadOK
		}
	}
}
