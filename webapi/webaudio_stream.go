package webapi

// MediaStreamAudioSourceNode and MediaStreamAudioDestinationNode
// (videoconferencing design seat 12, WEB-MEDIA), over the Web Audio
// bindings of webaudio.go and the MediaStream bindings of mediastream.go.
//
// MediaStreamAudioSourceNode reuses the engine's external-input node (the
// one behind MediaElementAudioSourceNode, ctx.NewMediaElementSource) and
// feeds it from an mstream.AudioSink on the stream's first audio track.
// Sinks run on the capture goroutine, which must never block, while
// MediaSink.Write blocks once its 500 ms ring is full (a suspended or
// closed context consumes nothing). The feed therefore keeps the ring
// under maxStreamLag: when the context falls behind it flushes the stale
// audio before writing, so Write never waits and a resumed context plays
// recent audio. No goroutine is needed.
//
// MediaStreamAudioDestinationNode (one input, no output, channelCount 2
// "explicit", a .stream with one audio track labelled
// "MediaStreamAudioDestinationNode") is the engine's stream destination
// tap (ctx.NewStreamDestination): each rendered quantum of its input is
// copied, on the render goroutine, into 10 ms interleaved chunks, and a
// delivery goroutine hands them to the track's sinks (an RTCRtpSender, a
// MediaStreamAudioSourceNode of any context, a MediaRecorder): sinks
// never run under the engine lock, which a sink feeding a node of the
// same context would take. At most destQueueChunks chunks wait; past
// that the oldest are dropped (a stalled consumer gets recent audio).

import (
	"crypto/rand"
	"fmt"
	"sort"
	"sync"
	"time"

	"browser/js"
	"browser/media/mstream"
	"browser/media/webaudio"
)

// maxStreamLag bounds the audio a MediaStreamAudioSourceNode queues in
// the engine; past it the queued audio is dropped (the context is not
// consuming: suspended, closed or stalled).
const maxStreamLag = 200 * time.Millisecond

// maxStreamChunk bounds one chunk written to the engine (a source sends
// 10 ms chunks; this keeps a misbehaving one from filling the ring).
const maxStreamChunk = 100 * time.Millisecond

// installWebAudioStreams defines the MediaStream Web Audio nodes (after
// installWebAudio and installMediaStreams).
func (w *Window) installWebAudioStreams() {
	ac := w.classes["AudioContext"]
	if ac == nil || w.classes["AudioNode"] == nil || w.classes["MediaStream"] == nil {
		return
	}
	nodeOf := func(c *Call) *audioNodeHost { return HostAs[*audioNodeHost](c) }

	// -- MediaStreamAudioSourceNode --
	const srcKind = "MediaStreamAudioSourceNode"
	src := w.DefineClass(srcKind, "AudioNode", func(c *Call) js.Value {
		c.Need(2)
		ch, ok := ArgHost[*audioCtxHost](c, 0)
		if !ok || ch.offline {
			c.TypeError("Failed to construct '%s': parameter 1 is not of type 'AudioContext'.", srcKind)
		}
		o := c.Obj(1)
		if o == nil {
			c.TypeError("Failed to construct '%s': The provided value is not of type 'MediaStreamAudioSourceOptions'.", srcKind)
		}
		sv := c.Get(o, "mediaStream")
		if sv.IsUndefined() {
			c.TypeError("Failed to construct '%s': Failed to read the 'mediaStream' property from 'MediaStreamAudioSourceOptions': Required member is undefined.", srcKind)
		}
		s := w.jsStreamOf(sv)
		if s == nil {
			c.TypeError("Failed to construct '%s': Failed to read the 'mediaStream' property from 'MediaStreamAudioSourceOptions': Failed to convert value to 'MediaStream'.", srcKind)
		}
		w.waBuildStreamSource(c, ch, c.This.Object(), s, "Failed to construct '"+srcKind+"': ")
		return js.Undefined
	}, 2)
	src.Getter("mediaStream", func(c *Call) js.Value { return nodeOf(c).media })

	ac.Method("createMediaStreamSource", 1, func(c *Call) js.Value {
		c.Need(1)
		s := w.jsStreamOf(c.Arg(0))
		if s == nil {
			c.TypeError("Failed to execute 'createMediaStreamSource' on 'AudioContext': parameter 1 is not of type 'MediaStream'.")
		}
		o := w.rt.NewHostObject(w.classes[srcKind].JS, nil)
		w.waBuildStreamSource(c, HostAs[*audioCtxHost](c), o, s, "Failed to execute 'createMediaStreamSource' on 'AudioContext': ")
		return o.Value()
	})

	// -- MediaStreamAudioDestinationNode --
	const dstKind = "MediaStreamAudioDestinationNode"
	dst := w.DefineClass(dstKind, "AudioNode", func(c *Call) js.Value {
		c.Need(1)
		ch, ok := ArgHost[*audioCtxHost](c, 0)
		if !ok || ch.offline {
			c.TypeError("Failed to construct '%s': parameter 1 is not of type 'AudioContext'.", dstKind)
		}
		h := w.waBuildStreamDestination(c, ch, c.This.Object())
		w.waApplyOptions(c, h, c.Arg(1))
		return js.Undefined
	}, 1)
	dst.Getter("stream", func(c *Call) js.Value { return nodeOf(c).media })
	// The engine node has an output (a GainNode stands in, see above);
	// the interface has none.
	dst.Getter("numberOfOutputs", func(c *Call) js.Value { return Int(0) })
	dst.Method("connect", 1, func(c *Call) js.Value {
		c.Need(1)
		c.DOMError("IndexSizeError", fmt.Sprintf("Failed to execute 'connect' on 'AudioNode': output index (%d) exceeds number of outputs (0).", c.ULongOr(1, 0)))
		return js.Undefined
	})

	ac.Method("createMediaStreamDestination", 0, func(c *Call) js.Value {
		o := w.rt.NewHostObject(w.classes[dstKind].JS, nil)
		w.waBuildStreamDestination(c, HostAs[*audioCtxHost](c), o)
		return o.Value()
	})
}

// waBuildStreamSource creates the engine node of a
// MediaStreamAudioSourceNode for stream s and attaches its host to o.
// The node plays the audio track with the smallest id (Web Audio spec,
// as Chromium), chosen now: later track changes of s do not matter.
func (w *Window) waBuildStreamSource(c *Call, ch *audioCtxHost, o *js.Object, s *jsStream, errPrefix string) *audioNodeHost {
	var audio []*mstream.Track
	for _, t := range s.s.Tracks() {
		if t.Kind() == mstream.Audio {
			audio = append(audio, t)
		}
	}
	if len(audio) == 0 {
		c.DOMError("InvalidStateError", errPrefix+"MediaStream has no audio track")
	}
	sort.Slice(audio, func(i, j int) bool { return audio[i].ID() < audio[j].ID() })
	track := audio[0]

	n, err := ch.ctx.NewMediaElementSource()
	if err != nil {
		c.Throw(waErr(err))
	}
	n.Kind = "MediaStreamAudioSourceNode" // read only by the bindings (messages)
	h := &audioNodeHost{w: w, ch: ch, n: n, params: map[string]*js.Object{}, buffer: js.Undefined, media: s.obj.Value(), curve: js.Null}
	h.SetJSObject(o)
	o.SetHost(h)

	f := &streamFeed{node: n, ctx: ch.ctx, track: track}
	track.AddAudioSink(f)
	track.OnEnded(f.stop) // runs now if the track already ended
	return h
}

// waBuildStreamDestination creates a MediaStreamAudioDestinationNode and
// its stream (see the file comment: the track carries no audio yet).
func (w *Window) waBuildStreamDestination(c *Call, ch *audioCtxHost, o *js.Object) *audioNodeHost {
	src := &destSource{id: randomDeviceID(), rate: int(ch.ctx.SampleRate() + 0.5)}
	feed := newDestFeed(src, ch.ctx)
	n, err := ch.ctx.NewStreamDestination(feed.onQuantum)
	if err != nil {
		feed.stop()
		c.Throw(waErr(err))
	}
	t := mstream.NewTrack(src)
	t.SetSettings(src.Settings())
	sv := w.newStreamValue([]*mstream.Track{t})

	h := &audioNodeHost{w: w, ch: ch, n: n, params: map[string]*js.Object{}, buffer: js.Undefined, media: sv, curve: js.Null}
	h.SetJSObject(o)
	o.SetHost(h)
	return h
}

// ---------------------------------------------------------------- source feed

// streamFeed is the AudioSink a MediaStreamAudioSourceNode puts on its
// track: it writes the track's chunks into the node's MediaSink without
// ever blocking (see the file comment).
type streamFeed struct {
	node  *webaudio.Node
	ctx   *webaudio.Context
	track *mstream.Track

	mu       sync.Mutex
	sink     *webaudio.MediaSink
	rate, ch int
	chunks   int
	closed   bool
}

// OnAudio implements mstream.AudioSink (on the capture goroutine).
func (f *streamFeed) OnAudio(c *mstream.AudioChunk) {
	if c == nil || c.Channels < 1 || c.Channels > webaudio.MaxChannels ||
		c.SampleRate < webaudio.MinSampleRate || c.SampleRate > webaudio.MaxSampleRate {
		return
	}
	data := c.Data
	data = data[:len(data)-len(data)%c.Channels]
	if max := int(int64(c.SampleRate)*int64(maxStreamChunk)/int64(time.Second)) * c.Channels; len(data) > max {
		data = data[len(data)-max:]
	}
	if len(data) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	// A closed context never consumes again: let go of the track (once a
	// second, State takes the context lock the renderer holds).
	if f.chunks++; f.chunks%100 == 0 && f.ctx.State() == webaudio.StateClosed {
		f.closeLocked()
		go f.track.RemoveAudioSink(f)
		return
	}
	if f.sink == nil || f.rate != c.SampleRate || f.ch != c.Channels {
		if f.sink != nil {
			f.sink.Close()
		}
		s, err := webaudio.OpenMediaSink(f.node, c.SampleRate, c.Channels)
		if err != nil {
			f.sink = nil
			f.closed = true
			go f.track.RemoveAudioSink(f)
			return
		}
		f.sink, f.rate, f.ch = s, c.SampleRate, c.Channels
	}
	// Only this feed writes to the sink, so the queue can only shrink
	// between Latency and Write: with at most maxStreamLag plus one chunk
	// queued, Write stays below the 500 ms at which it would block.
	if f.sink.Latency() > maxStreamLag {
		f.sink.Flush()
	}
	f.sink.Write(data)
}

// stop runs when the track ended: the node outputs silence from now on.
func (f *streamFeed) stop() {
	f.mu.Lock()
	f.closeLocked()
	f.mu.Unlock()
}

func (f *streamFeed) closeLocked() {
	f.closed = true
	if f.sink != nil {
		f.sink.Close()
		f.sink = nil
	}
}

// ---------------------------------------------------------------- destination source

// destSource is the source of a MediaStreamAudioDestinationNode's track:
// 10 ms chunks at the context's rate (destFeed).
type destSource struct {
	mstream.SourceBase
	id   string
	rate int
}

func (s *destSource) Kind() mstream.Kind { return mstream.Audio }
func (s *destSource) Label() string      { return "MediaStreamAudioDestinationNode" }
func (s *destSource) Remote() bool       { return false }

func (s *destSource) Capabilities() mstream.Capabilities {
	return mstream.Capabilities{DeviceID: s.id}
}

func (s *destSource) Settings() mstream.Settings {
	return mstream.Settings{DeviceID: s.id, ChannelCount: 2, Latency: mstream.DefaultAudioLatency,
		SampleRate: s.rate, SampleSize: mstream.DefaultSampleSize, Generated: true}
}

func (s *destSource) Apply(mstream.Constraints) error { return nil }
func (s *destSource) Stop()                           { s.End() }

// randomDeviceID returns a 64-hex-digit id like Chromium's device ids.
func randomDeviceID() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x", b[:])
}

// destQueueChunks bounds the chunks waiting for the delivery goroutine.
const destQueueChunks = 50

// destFeed re-chunks a MediaStreamAudioDestinationNode's rendered input
// and delivers it to its track's sinks off the render goroutine.
type destFeed struct {
	src  *destSource
	ctx  *webaudio.Context
	per  int // frames per chunk (10 ms)
	wake chan struct{}
	done chan struct{}
	once sync.Once

	mu    sync.Mutex
	buf   []float32 // interleaved frames not yet chunked
	chans int
	queue [][]float32
	qch   []int
}

func newDestFeed(src *destSource, ctx *webaudio.Context) *destFeed {
	f := &destFeed{src: src, ctx: ctx, per: max(1, src.rate/100), wake: make(chan struct{}, 1), done: make(chan struct{})}
	src.OnEnded(f.stop)
	go f.run()
	return f
}

// onQuantum is the engine tap (render goroutine, engine lock held).
func (f *destFeed) onQuantum(bus [][]float32, frames int, _ time.Time) {
	if !f.src.HasSinks() || len(bus) == 0 {
		return
	}
	f.mu.Lock()
	if len(bus) != f.chans {
		f.buf, f.chans = f.buf[:0], len(bus)
	}
	nch := f.chans
	for i := 0; i < frames; i++ {
		for c := 0; c < nch; c++ {
			f.buf = append(f.buf, bus[c][i])
		}
	}
	ready := false
	for len(f.buf) >= f.per*nch {
		chunk := append([]float32(nil), f.buf[:f.per*nch]...)
		k := copy(f.buf, f.buf[f.per*nch:])
		f.buf = f.buf[:k]
		if len(f.queue) >= destQueueChunks {
			f.queue, f.qch = f.queue[1:], f.qch[1:]
		}
		f.queue = append(f.queue, chunk)
		f.qch = append(f.qch, nch)
		ready = true
	}
	f.mu.Unlock()
	if ready {
		select {
		case f.wake <- struct{}{}:
		default:
		}
	}
}

// run delivers queued chunks until the track ends or the context closes.
func (f *destFeed) run() {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-f.done:
			return
		case <-tick.C:
			if f.ctx.State() == webaudio.StateClosed {
				return
			}
		case <-f.wake:
			f.mu.Lock()
			q, qc := f.queue, f.qch
			f.queue, f.qch = nil, nil
			f.mu.Unlock()
			for i, d := range q {
				f.src.DeliverAudio(&mstream.AudioChunk{Data: d, SampleRate: f.src.rate, Channels: qc[i], Captured: time.Now()})
			}
		}
	}
}

func (f *destFeed) stop() { f.once.Do(func() { close(f.done) }) }
