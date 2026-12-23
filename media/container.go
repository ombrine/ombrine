package media

import (
	"io"
	"sync"
	"time"
)

// Source is the byte source of a progressive (non-MSE) resource. While the
// resource downloads, Size grows; ReadAt past the bytes received so far
// returns ErrNeedMore (the pipeline waits and retries), past the final
// size io.EOF.
type Source interface {
	io.ReaderAt
	// Size returns the bytes available so far and whether that is the
	// complete resource.
	Size() (n int64, complete bool)
}

// Demuxer reads a whole-file container (progressive playback:
// <video src=file.webm>, <audio src=podcast.mp3>).
type Demuxer interface {
	Tracks() []Track
	// Duration of the presentation; 0 when unknown (live, no Cues/mvhd).
	Duration() time.Duration
	// ReadSample returns the next sample in decode order across all tracks
	// (interleaved as in the file). io.EOF at the end; ErrNeedMore when the
	// Source has not received the bytes yet (call again later).
	ReadSample() (Sample, error)
	// Seek positions the demuxer so that, for every track, the next samples
	// start at the last random access point at or before t.
	Seek(t time.Duration) error
}

// SegmentHandler receives what a SegmentParser finds.
type SegmentHandler interface {
	// InitSegment is called for every initialization segment (WebM EBML
	// header + Segment Info + Tracks; MP4 ftyp+moov). duration 0 = unknown.
	InitSegment(tracks []Track, duration time.Duration) error
	// Samples delivers coded frames of a media segment (WebM Cluster, MP4
	// moof+mdat) in the order they appear. Data slices are owned by the
	// receiver (the parser does not reuse them).
	Samples(s []Sample) error
}

// SegmentParser is the incremental byte-stream parser MSE SourceBuffers
// use (the "segment parser loop"). Append may be called with arbitrary
// chunk boundaries; the parser buffers partial structures (bounded).
type SegmentParser interface {
	// Append feeds the next bytes of the byte stream. An error is a parse
	// failure (the SourceBuffer runs the append error algorithm).
	Append(b []byte, h SegmentHandler) error
	// Reset discards partially parsed data (SourceBuffer.abort(),
	// "reset parser state"); the last init segment stays known.
	Reset()
}

// ContainerFormat registers a container implementation.
type ContainerFormat struct {
	Name string // "webm", "mp4", "mp3", "ogg", "wav", "flac", "adts"
	// MIME types (lowercase, no parameters) this container answers for.
	MIMETypes []string
	// Sniff reports whether the first bytes look like this container
	// (MIME sniffing for media, used when Content-Type is missing/generic).
	Sniff func(head []byte) bool
	// Open creates a demuxer over a progressive source; nil if the format
	// does not support progressive playback.
	Open func(src Source) (Demuxer, error)
	// NewSegmentParser creates an MSE byte-stream parser; nil if the format
	// is not an MSE byte stream format.
	NewSegmentParser func() SegmentParser
}

// Decoders register in media/codec/video and media/codec/audio.
var (
	regMu      sync.RWMutex
	containers []*ContainerFormat
)

// RegisterContainer adds a container format (called from the container
// package's init).
func RegisterContainer(f *ContainerFormat) {
	regMu.Lock()
	defer regMu.Unlock()
	for i, c := range containers {
		if c.Name == f.Name {
			containers[i] = f
			return
		}
	}
	containers = append(containers, f)
}

// Containers lists registered container formats.
func Containers() []*ContainerFormat {
	regMu.RLock()
	defer regMu.RUnlock()
	return append([]*ContainerFormat(nil), containers...)
}

// ContainerForMIME returns the container registered for a MIME type
// (lowercase essence, e.g. "video/webm").
func ContainerForMIME(mime string) *ContainerFormat {
	regMu.RLock()
	defer regMu.RUnlock()
	for _, c := range containers {
		for _, m := range c.MIMETypes {
			if m == mime {
				return c
			}
		}
	}
	return nil
}

// SniffContainer picks a container from the first bytes of a resource.
func SniffContainer(head []byte) *ContainerFormat {
	regMu.RLock()
	defer regMu.RUnlock()
	for _, c := range containers {
		if c.Sniff != nil && c.Sniff(head) {
			return c
		}
	}
	return nil
}
