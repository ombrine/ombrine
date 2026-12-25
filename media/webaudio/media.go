package webaudio

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/mix"
	"browser/media/codec/audio/resample"
)

// ---- MediaElementAudioSourceNode ----

// mediaSource renders what the element's pipeline writes to its sink.
type mediaSource struct {
	mu   sync.Mutex
	sink *MediaSink
}

// NewMediaElementSource creates a MediaElementAudioSourceNode. The media
// pipeline routes the element's audio into it by opening a sink
// (OpenMediaSink) instead of the audio device.
func (ctx *Context) NewMediaElementSource() (*Node, error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	ms := &mediaSource{}
	n, err := ctx.newNode("MediaElementAudioSourceNode", 0, 1, 2, ModeMax, InterpSpeakers, ms)
	if err != nil {
		return nil, err
	}
	return n, nil
}

// OpenMediaSink returns a sink for the element's decoded audio at
// sampleRate/channels, replacing any previous sink of n. It satisfies
// the pipeline's AudioStream (and platform.AudioStream's core methods):
// Write blocks while the context has not consumed earlier audio, and
// Position reports the frames the context has rendered, so the
// element's A/V clock follows the context.
func OpenMediaSink(n *Node, sampleRate, channels int) (*MediaSink, error) {
	ms, ok := n.proc.(*mediaSource)
	if !ok {
		return nil, ErrInvalidState
	}
	if channels < 1 || channels > MaxChannels || sampleRate < MinSampleRate || sampleRate > MaxSampleRate {
		return nil, ErrNotSupportedRate
	}
	ctxRate := int(n.ctx.rate + 0.5)
	s := &MediaSink{
		inRate: sampleRate, outRate: ctxRate, channels: channels,
		rs:   resample.New(channels, sampleRate, ctxRate),
		done: make(chan struct{}),
	}
	s.capFrames = ctxRate / 2 // 500 ms of buffering
	s.cond = sync.NewCond(&s.mu)
	ms.mu.Lock()
	old := ms.sink
	ms.sink = s
	ms.mu.Unlock()
	if old != nil {
		old.Close()
	}
	n.ctx.mu.Lock()
	n.ctx.activate(n)
	n.ctx.mu.Unlock()
	return s, nil
}

// MediaSink is the element side of a MediaElementAudioSourceNode.
type MediaSink struct {
	inRate, outRate, channels int
	rs                        *resample.Resampler

	mu        sync.Mutex
	cond      *sync.Cond
	ring      []float32 // interleaved frames at outRate, oldest first
	capFrames int
	consumed  int64 // frames (outRate) rendered by the context
	paused    bool
	closed    bool
	done      chan struct{}
	tmp       []float32
}

// Write queues interleaved samples at the sink's input rate.
func (s *MediaSink) Write(p []float32) (int, error) {
	n := len(p) - len(p)%s.channels
	s.mu.Lock()
	defer s.mu.Unlock()
	for off := 0; off < n; {
		if s.closed {
			return off, ErrClosed
		}
		// Feed in chunks so the ring never overshoots much.
		chunk := min(n-off, 1024*s.channels)
		for len(s.ring)/s.channels >= s.capFrames && !s.closed {
			s.cond.Wait()
		}
		if s.closed {
			return off, ErrClosed
		}
		s.tmp = s.rs.Process(s.tmp[:0], p[off:off+chunk])
		s.ring = append(s.ring, s.tmp...)
		off += chunk
	}
	return n, nil
}

// Position reports the frames (at the input rate) the context played.
func (s *MediaSink) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consumed * int64(s.inRate) / int64(s.outRate), time.Now()
}

// Pause stops consumption (the node outputs silence).
func (s *MediaSink) Pause() error {
	s.mu.Lock()
	s.paused = true
	s.mu.Unlock()
	return nil
}

// Resume restarts consumption.
func (s *MediaSink) Resume() error {
	s.mu.Lock()
	s.paused = false
	s.mu.Unlock()
	return nil
}

// Flush discards queued audio.
func (s *MediaSink) Flush() error {
	s.mu.Lock()
	s.ring = s.ring[:0]
	s.rs.Reset()
	s.cond.Broadcast()
	s.mu.Unlock()
	return nil
}

// Close detaches the sink; pending writes fail.
func (s *MediaSink) Close() error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.done)
		s.cond.Broadcast()
	}
	s.mu.Unlock()
	return nil
}

// Latency returns the queued duration.
func (s *MediaSink) Latency() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Duration(float64(len(s.ring)/s.channels) / float64(s.outRate) * float64(time.Second))
}

// Done is closed after Close.
func (s *MediaSink) Done() <-chan struct{} { return s.done }

func (m *mediaSource) active() bool { return false }

func (m *mediaSource) process(n *Node, _, out []*Bus, _ int64) {
	m.mu.Lock()
	s := m.sink
	m.mu.Unlock()
	o := out[0]
	if s == nil {
		o.zero(1)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.channels
	o.zero(ch)
	if s.paused || s.closed {
		return
	}
	frames := min(Quantum, len(s.ring)/ch)
	if frames == 0 {
		return
	}
	o.silent = false
	for i := 0; i < frames; i++ {
		for c := 0; c < ch; c++ {
			o.ch[c][i] = s.ring[i*ch+c]
		}
	}
	k := copy(s.ring, s.ring[frames*ch:])
	s.ring = s.ring[:k]
	s.consumed += int64(frames)
	s.cond.Broadcast()
}

// ---- decodeAudioData ----

// ErrEncoding is returned when the data is not decodable audio
// (EncodingError).
var ErrEncoding = errors.New("webaudio: unable to decode audio data")

type bytesSource []byte

func (b bytesSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, io.EOF
	}
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b bytesSource) Size() (int64, bool) { return int64(len(b)), true }

// DecodeAudioData decodes a complete audio file (any registered
// container and codec: callers link them, e.g. via media/all) and
// resamples it to rate. It runs on the caller's goroutine (the binding
// calls it off the script thread). The result is capped at
// MaxBufferSamples.
func DecodeAudioData(data []byte, rate float64) (buf *Buffer, err error) {
	defer func() {
		if r := recover(); r != nil {
			buf, err = nil, fmt.Errorf("%w: internal error: %v", ErrEncoding, r)
		}
	}()
	if !(rate >= MinSampleRate && rate <= MaxSampleRate) {
		return nil, ErrNotSupportedRate
	}
	head := data[:min(len(data), 4096)]
	cf := media.SniffContainer(head)
	if cf == nil || cf.Open == nil {
		return nil, ErrEncoding
	}
	dmx, err := cf.Open(bytesSource(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncoding, err)
	}
	var track *media.Track
	for _, t := range dmx.Tracks() {
		if t.Kind == media.KindAudio {
			t := t
			track = &t
			break
		}
	}
	if track == nil {
		return nil, ErrEncoding
	}
	dec := audio.New(track.Codec)
	if dec == nil {
		return nil, fmt.Errorf("%w: no decoder for %s", ErrEncoding, track.Codec)
	}
	defer dec.Close()
	if err := dec.Configure(track.Config, track.SampleRate, track.Channels); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncoding, err)
	}

	var (
		pcm      []float32 // interleaved at srcRate/srcCh
		srcRate  int
		srcCh    int
		srcL     audio.Layout
		mixer    *mix.Mixer
		conv     *resample.Resampler
		convRate int
		tmp      []float32
		decoded  int
	)
	maxIter := len(data) + 4096
	for iter := 0; iter < maxIter; iter++ {
		s, err := dmx.ReadSample()
		if err == io.EOF {
			break
		}
		if err != nil {
			if decoded > 0 {
				break // truncated file: keep what decoded (as browsers do)
			}
			return nil, fmt.Errorf("%w: %v", ErrEncoding, err)
		}
		if s.Track != track.ID {
			continue
		}
		b, err := dec.Decode(s)
		if err != nil || b == nil || b.Channels < 1 || b.SampleRate < 1 {
			continue
		}
		if srcRate == 0 {
			srcRate, srcCh, srcL = b.SampleRate, b.Channels, b.LayoutOf()
		}
		data := b.Data[:b.Frames()*b.Channels]
		// Format change mid-stream (implicit SBR, chained Ogg): convert
		// to the first format.
		if b.Channels != srcCh {
			if mixer != nil {
				// A chained stream can change channel count more than
				// once: rebuild for each new input format.
				if in, _ := mixer.Channels(); in != b.Channels {
					mixer = nil
				}
			}
			if mixer == nil {
				mixer = mix.New(b.Channels, b.LayoutOf(), srcCh, srcL)
			}
			if mixer == nil {
				continue
			}
			tmp = mixer.Mix(tmp[:0], data)
			data = tmp
		}
		if b.SampleRate != srcRate {
			if conv == nil || convRate != b.SampleRate {
				conv, convRate = resample.New(srcCh, b.SampleRate, srcRate), b.SampleRate
			}
			if conv == nil {
				return nil, ErrEncoding
			}
			if est := int64(conv.OutputFrames(len(data)/srcCh)) * int64(srcCh); est < 0 || int64(len(pcm))+est > MaxBufferSamples {
				return nil, ErrBufferTooLarge
			}
			data = conv.Process(nil, data)
		}
		if int64(len(pcm))+int64(len(data)) > MaxBufferSamples {
			return nil, ErrBufferTooLarge
		}
		pcm = append(pcm, data...)
		decoded++
	}
	if srcRate == 0 || len(pcm) < srcCh {
		return nil, ErrEncoding
	}
	outRate := int(rate + 0.5)
	if srcRate != outRate {
		r := resample.New(srcCh, srcRate, outRate)
		if r == nil {
			return nil, ErrEncoding
		}
		if est := int64(r.OutputFrames(len(pcm)/srcCh)) * int64(srcCh); est > MaxBufferSamples {
			return nil, ErrBufferTooLarge
		}
		// OutputFrames is loose at extreme ratios (it scales the filter
		// history by outRate/srcRate: 215 MB for 5 frames at 1 Hz), so
		// preallocate the expected length and let append grow the rest.
		want := int64(len(pcm)/srcCh)*int64(outRate)/int64(srcRate) + 64
		out := r.Process(make([]float32, 0, min(want, MaxBufferSamples/int64(srcCh))*int64(srcCh)), pcm)
		pcm = r.Flush(out)
	}
	frames := len(pcm) / srcCh
	res, err := NewBuffer(srcCh, frames, rate)
	if err != nil {
		return nil, err
	}
	for f := 0; f < frames; f++ {
		for c := 0; c < srcCh; c++ {
			res.Data[c][f] = pcm[f*srcCh+c]
		}
	}
	return res, nil
}
