// Package webaudio is the rendering engine of the Web Audio API: an
// audio graph of nodes processed in 128-frame render quanta, AudioParam
// automation, real-time output through a platform audio stream (rendered
// on its own goroutine, paced by the device) and offline rendering. The
// JavaScript bindings (webapi) wrap it; this package knows nothing about
// JS. Every value from script is validated and every allocation bounded
// (nodes per context, buffer sizes, automation events).
package webaudio

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// State of a context.
type State int

const (
	StateSuspended State = iota
	StateRunning
	StateClosed
)

func (s State) String() string {
	switch s {
	case StateRunning:
		return "running"
	case StateClosed:
		return "closed"
	}
	return "suspended"
}

// Output is the audio device a real-time context renders to (satisfied
// by platform.AudioStream and the media pipeline's AudioStream). An
// Output that also has Latency() time.Duration reports outputLatency.
type Output interface {
	Write(p []float32) (int, error)
	Pause() error
	Resume() error
	Close() error
}

// Options configure a real-time context.
type Options struct {
	// SampleRate of the context; 0 means DefaultSampleRate.
	SampleRate float64
	// Channels of the destination (device) bus; 0 means 2.
	Channels int
	// Open opens the device when the context first starts running; nil
	// or an error means render without output (paced by the wall clock).
	Open func(sampleRate, channels int) (Output, error)
	// Post runs fn on the script thread (event dispatch, promise
	// resolution). Required.
	Post func(fn func())
}

// DefaultSampleRate is used when neither the page nor the device asks
// for a rate (Chromium uses the device rate; 48 kHz is the common one).
const DefaultSampleRate = 48000

// Sample rate bounds (spec: at least 8000..96000; Chromium 3000..768000).
const (
	MinSampleRate = 3000
	MaxSampleRate = 768000
)

// realtimeChunk is the number of quanta rendered per device write.
const realtimeChunk = 4

// Context is a BaseAudioContext: AudioContext or OfflineAudioContext.
type Context struct {
	mu       sync.Mutex
	cond     *sync.Cond
	rate     float64
	channels int
	frame    int64
	state    State
	dest     *Node
	nodes    map[*Node]struct{}
	order    []*Node
	dirty    bool
	post     func(func())
	pending  []func() // callbacks to post after the current quantum
	scratch  [Quantum]float32
	paramBus Bus

	// Real-time.
	open    func(int, int) (Output, error)
	out     Output
	running bool // render goroutine started
	opened  bool
	// openDone is closed once the device open attempt finished (nil
	// without an opener): outputLatency read right after resume waits
	// for it briefly instead of answering 0.
	openDone chan struct{}

	// Offline.
	offline   bool
	length    int
	rendering bool
	result    *Buffer

	onState func(State)

	// frameNow mirrors frame for lock-free readers (the AudioWorklet
	// realm's currentFrame, read while the renderer holds mu).
	frameNow atomic.Int64
	// qend are the end-of-quantum hooks registered by worklet renderers
	// during the current quantum (WorkletIO.AtQuantumEnd).
	qend     []func()
	qendKeys map[any]struct{}
	// Offline suspensions (OfflineAudioContext.suspend), sorted by frame;
	// suspendedAt is the frame of the suspension in effect (-1: none).
	suspends    []offlineSuspend
	suspendedAt int64
	// muted renders without device output (setSinkId({type: "none"})).
	muted bool
}

type offlineSuspend struct {
	frame int64
	done  func()
}

// ErrClosed is returned by operations on a closed context.
var ErrClosed = errors.New("webaudio: context closed")

// NewContext creates a real-time AudioContext in the suspended state.
func NewContext(o Options) (*Context, error) {
	rate := o.SampleRate
	if rate == 0 {
		rate = DefaultSampleRate
	}
	if !(rate >= MinSampleRate && rate <= MaxSampleRate) {
		return nil, ErrNotSupportedRate
	}
	ch := o.Channels
	if ch <= 0 {
		ch = 2
	}
	ch = min(ch, MaxChannels)
	ctx := newContext(rate, ch, o.Post)
	ctx.open = o.Open
	if o.Open != nil {
		ctx.openDone = make(chan struct{})
	}
	return ctx, nil
}

// ErrNotSupportedRate is returned for sample rates out of range
// (NotSupportedError).
var ErrNotSupportedRate = errors.New("webaudio: unsupported sample rate")

// NewOfflineContext creates an OfflineAudioContext rendering length
// frames of channels channels at rate.
func NewOfflineContext(channels, length int, rate float64, post func(func())) (*Context, error) {
	if channels < 1 || channels > MaxChannels || length < 1 {
		return nil, ErrNotSupportedRate
	}
	if !(rate >= MinSampleRate && rate <= MaxSampleRate) {
		return nil, ErrNotSupportedRate
	}
	if int64(channels)*int64(length) > MaxBufferSamples {
		return nil, ErrBufferTooLarge
	}
	ctx := newContext(rate, channels, post)
	ctx.offline = true
	ctx.length = length
	return ctx, nil
}

func newContext(rate float64, channels int, post func(func())) *Context {
	if post == nil {
		post = func(fn func()) { fn() }
	}
	ctx := &Context{rate: rate, channels: channels, nodes: map[*Node]struct{}{}, post: post, suspendedAt: -1}
	ctx.cond = sync.NewCond(&ctx.mu)
	d, _ := ctx.newNode("AudioDestinationNode", 1, 0, channels, ModeExplicit, InterpSpeakers, destProc{})
	d.maxCount = channels
	ctx.dest = d
	ctx.activateForce(d)
	return ctx
}

type destProc struct{}

func (destProc) process(*Node, []*Bus, []*Bus, int64) {}

// Destination returns the destination node.
func (ctx *Context) Destination() *Node { return ctx.dest }

// SampleRate returns the context rate.
func (ctx *Context) SampleRate() float64 { return ctx.rate }

// Offline reports whether this is an OfflineAudioContext.
func (ctx *Context) Offline() bool { return ctx.offline }

// Length returns an offline context's length in frames.
func (ctx *Context) Length() int { return ctx.length }

// MaxChannelCount returns the destination's maxChannelCount.
func (ctx *Context) MaxChannelCount() int { return ctx.channels }

// CurrentTime returns the context time in seconds (frames rendered).
func (ctx *Context) CurrentTime() float64 {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.currentTimeLocked()
}

func (ctx *Context) currentTimeLocked() float64 { return float64(ctx.frame) / ctx.rate }

// CurrentFrame returns the number of frames rendered so far without
// taking the context lock (safe while a render quantum is in progress:
// it then reports the frame of that quantum's start).
func (ctx *Context) CurrentFrame() int64 { return ctx.frameNow.Load() }

// SetOutputMuted makes a real-time context render silence to its device
// (true) or its graph's output again (false).
func (ctx *Context) SetOutputMuted(m bool) {
	ctx.mu.Lock()
	ctx.muted = m
	ctx.mu.Unlock()
}

// State returns the context state.
func (ctx *Context) State() State {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.state
}

// OnStateChange registers fn, called on the script thread after each
// state change (statechange event).
func (ctx *Context) OnStateChange(fn func(State)) {
	ctx.mu.Lock()
	ctx.onState = fn
	ctx.mu.Unlock()
}

func (ctx *Context) setStateLocked(s State) {
	if ctx.state == s {
		return
	}
	ctx.state = s
	if fn := ctx.onState; fn != nil {
		ctx.post(func() { fn(s) })
	}
	ctx.cond.Broadcast()
}

// BaseLatency is the render chunk duration in seconds.
func (ctx *Context) BaseLatency() float64 { return float64(realtimeChunk*Quantum) / ctx.rate }

// outputOpenWait bounds how long OutputLatency waits for a device that
// is being opened (Chromium opens the sink while constructing the
// context, so its first read already has the device latency).
var outputOpenWait = 200 * time.Millisecond

// OutputLatency estimates the device latency in seconds: the output
// stream's queued audio plus the OS stream latency (WASAPI, PulseAudio,
// AudioQueue). While the device is being opened for a running context
// it waits up to outputOpenWait for it.
func (ctx *Context) OutputLatency() float64 {
	ctx.mu.Lock()
	out, done := ctx.out, ctx.openDone
	wait := out == nil && done != nil && ctx.state == StateRunning
	ctx.mu.Unlock()
	if wait {
		t := time.NewTimer(outputOpenWait)
		select {
		case <-done:
		case <-t.C:
		}
		t.Stop()
		ctx.mu.Lock()
		out = ctx.out
		ctx.mu.Unlock()
	}
	if l, ok := out.(interface{ Latency() time.Duration }); ok {
		return l.Latency().Seconds()
	}
	return 0
}

// Do runs fn with the context lock held: the binding uses it for param
// automation calls, which must not race with rendering.
func (ctx *Context) Do(fn func()) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	fn()
}

// Resume starts (or restarts) real-time rendering.
func (ctx *Context) Resume() error {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if ctx.offline {
		return ErrInvalidState
	}
	switch ctx.state {
	case StateClosed:
		return ErrClosed
	case StateRunning:
		return nil
	}
	if ctx.out != nil {
		ctx.out.Resume()
	}
	ctx.setStateLocked(StateRunning)
	if !ctx.running {
		ctx.running = true
		go ctx.run()
	}
	return nil
}

// Suspend stops real-time rendering (the clock stops).
func (ctx *Context) Suspend() error {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if ctx.offline {
		return ErrInvalidState
	}
	if ctx.state == StateClosed {
		return ErrClosed
	}
	if ctx.state == StateRunning && ctx.out != nil {
		ctx.out.Pause()
	}
	ctx.setStateLocked(StateSuspended)
	return nil
}

// Close stops rendering for good and releases the device.
func (ctx *Context) Close() error {
	ctx.mu.Lock()
	if ctx.state == StateClosed {
		ctx.mu.Unlock()
		return nil
	}
	ctx.setStateLocked(StateClosed)
	out := ctx.out
	ctx.out = nil
	ctx.mu.Unlock()
	if out != nil {
		out.Close()
	}
	return nil
}

// run is the real-time render loop.
func (ctx *Context) run() {
	var buf []float32
	start := time.Now()
	var renderedNoOut int64
	for {
		ctx.mu.Lock()
		for ctx.state == StateSuspended {
			ctx.cond.Wait()
		}
		if ctx.state == StateClosed {
			ctx.mu.Unlock()
			return
		}
		if !ctx.opened {
			ctx.opened = true
			if ctx.open != nil {
				open := ctx.open
				ctx.mu.Unlock()
				out, err := open(int(ctx.rate), ctx.channels)
				ctx.mu.Lock()
				if ctx.openDone != nil {
					close(ctx.openDone)
				}
				if err == nil && out != nil {
					if ctx.state == StateClosed {
						out.Close()
					} else {
						ctx.out = out
						if ctx.state == StateSuspended {
							out.Pause()
						}
					}
				}
				ctx.mu.Unlock()
				continue
			}
		}
		ch := ctx.channels
		if cap(buf) < realtimeChunk*Quantum*ch {
			buf = make([]float32, realtimeChunk*Quantum*ch)
		}
		buf = buf[:realtimeChunk*Quantum*ch]
		for q := 0; q < realtimeChunk; q++ {
			ctx.renderQuantumLocked()
			b := ctx.dest.inBus[0]
			for c := 0; c < ch; c++ {
				src := b.ch[min(c, b.Channels()-1)][:]
				if c >= b.Channels() {
					src = ctx.scratch[:]
					ctx.scratch = [Quantum]float32{}
				}
				if ctx.muted {
					for i := range src {
						buf[(q*Quantum+i)*ch+c] = 0
					}
					continue
				}
				for i, v := range src {
					buf[(q*Quantum+i)*ch+c] = clampSample(v)
				}
			}
		}
		posts := ctx.pending
		ctx.pending = nil
		out := ctx.out
		ctx.mu.Unlock()
		for _, p := range posts {
			ctx.post(p)
		}
		if out != nil {
			if _, err := out.Write(buf); err != nil {
				// Device lost: continue silently on the wall clock.
				ctx.mu.Lock()
				if ctx.out == out {
					ctx.out = nil
				}
				ctx.mu.Unlock()
				out.Close()
				start = time.Now()
				renderedNoOut = 0
			}
			continue
		}
		// No device: pace by the wall clock.
		renderedNoOut += realtimeChunk * Quantum
		due := start.Add(time.Duration(float64(renderedNoOut) / ctx.rate * float64(time.Second)))
		if d := time.Until(due); d > 0 {
			time.Sleep(d)
		} else if d < -time.Second {
			start, renderedNoOut = time.Now(), 0
		}
	}
}

func clampSample(v float32) float32 {
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	if v != v {
		return 0
	}
	return v
}

// StartRendering renders an offline context on a goroutine and calls
// done on the script thread with the result.
func (ctx *Context) StartRendering(done func(*Buffer, error)) error {
	ctx.mu.Lock()
	if !ctx.offline || ctx.rendering || ctx.state == StateClosed {
		ctx.mu.Unlock()
		return ErrInvalidState
	}
	ctx.rendering = true
	ctx.setStateLocked(StateRunning)
	ctx.mu.Unlock()
	go func() {
		res, _ := NewBuffer(ctx.channels, ctx.length, ctx.rate)
		for f := 0; f < ctx.length; f += Quantum {
			ctx.mu.Lock()
			ctx.offlineSuspendLocked()
			if ctx.state == StateClosed {
				ctx.mu.Unlock()
				ctx.post(func() { done(nil, ErrClosed) })
				return
			}
			ctx.renderQuantumLocked()
			b := ctx.dest.inBus[0]
			n := min(Quantum, ctx.length-f)
			for c := 0; c < ctx.channels; c++ {
				if c < b.Channels() {
					copy(res.Data[c][f:f+n], b.ch[c][:n])
				}
			}
			posts := ctx.pending
			ctx.pending = nil
			ctx.mu.Unlock()
			for _, p := range posts {
				ctx.post(p)
			}
		}
		ctx.mu.Lock()
		ctx.result = res
		ctx.setStateLocked(StateClosed)
		ctx.mu.Unlock()
		ctx.post(func() { done(res, nil) })
	}()
	return nil
}

// offlineSuspendLocked implements a suspension scheduled at the current
// frame: the state becomes suspended, the suspend promise is resolved
// (done, on the script thread) and rendering waits for ResumeOffline or
// Close. mu held.
func (ctx *Context) offlineSuspendLocked() {
	for len(ctx.suspends) > 0 && ctx.suspends[0].frame <= ctx.frame {
		s := ctx.suspends[0]
		ctx.suspends = ctx.suspends[1:]
		if s.frame != ctx.frame || ctx.state == StateClosed {
			continue
		}
		ctx.suspendedAt = ctx.frame
		ctx.setStateLocked(StateSuspended)
		if s.done != nil {
			// post without the lock: a synchronous post (tests) may call
			// back into the context
			ctx.mu.Unlock()
			ctx.post(s.done)
			ctx.mu.Lock()
		}
		for ctx.state == StateSuspended {
			ctx.cond.Wait()
		}
	}
	ctx.suspendedAt = -1
}

// SuspendAt schedules OfflineAudioContext.suspend(t): rendering stops
// before the quantum containing t (rounded up to a quantum boundary) and
// done runs on the script thread. ErrInvalidState for a real-time or
// finished context, a time at or past the end, a frame already rendered
// or one already scheduled; ErrRange for a negative or non-finite t.
func (ctx *Context) SuspendAt(t float64, done func()) error {
	if !(t >= 0) || math.IsInf(t, 0) {
		return ErrRange
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if !ctx.offline || ctx.state == StateClosed {
		return ErrInvalidState
	}
	f := math.Round(t * ctx.rate)
	f = math.Ceil(f/Quantum) * Quantum
	if f >= float64(ctx.length) {
		return ErrInvalidState
	}
	frame := int64(f)
	if frame < ctx.frame || frame == ctx.suspendedAt {
		return ErrInvalidState
	}
	i := 0
	for i < len(ctx.suspends) && ctx.suspends[i].frame < frame {
		i++
	}
	if i < len(ctx.suspends) && ctx.suspends[i].frame == frame {
		return ErrInvalidState
	}
	if len(ctx.suspends) >= 1<<16 {
		return ErrTooMany
	}
	ctx.suspends = append(ctx.suspends, offlineSuspend{})
	copy(ctx.suspends[i+1:], ctx.suspends[i:])
	ctx.suspends[i] = offlineSuspend{frame: frame, done: done}
	return nil
}

// ResumeOffline resumes an OfflineAudioContext suspended by SuspendAt
// (ErrInvalidState before startRendering or after the end).
func (ctx *Context) ResumeOffline() error {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if !ctx.offline || !ctx.rendering || ctx.state == StateClosed {
		return ErrInvalidState
	}
	if ctx.state == StateSuspended {
		ctx.setStateLocked(StateRunning)
	}
	return nil
}

// RenderQuanta renders n quanta synchronously and returns the
// destination output (tests and the offline path).
func (ctx *Context) RenderQuanta(n int) [][]float32 {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	out := make([][]float32, ctx.channels)
	for q := 0; q < n; q++ {
		ctx.renderQuantumLocked()
		b := ctx.dest.inBus[0]
		for c := range out {
			if c < b.Channels() {
				out[c] = append(out[c], b.ch[c][:]...)
			} else {
				out[c] = append(out[c], make([]float32, Quantum)...)
			}
		}
	}
	posts := ctx.pending
	ctx.pending = nil
	go func() {
		for _, p := range posts {
			ctx.post(p)
		}
	}()
	return out
}

// later queues fn to run on the script thread after this quantum.
func (ctx *Context) later(fn func()) {
	if len(ctx.pending) < 4096 {
		ctx.pending = append(ctx.pending, fn)
	}
}

// activate adds n to the processed set.
func (ctx *Context) activate(n *Node) {
	if !n.live {
		ctx.activateForce(n)
	}
}

func (ctx *Context) activateForce(n *Node) {
	n.live = true
	ctx.nodes[n] = struct{}{}
	ctx.dirty = true
}

// maybeDeactivate drops n from the processed set when nothing connects
// to or from it and it has no tail.
func (ctx *Context) maybeDeactivate(n *Node) {
	if !n.live || n == ctx.dest {
		return
	}
	for _, in := range n.inputs {
		if len(in) > 0 {
			return
		}
	}
	for _, o := range n.outs {
		if len(o) > 0 {
			return
		}
	}
	for _, p := range n.params {
		if len(p.inputs) > 0 {
			return
		}
	}
	if t, ok := n.proc.(tailer); ok && t.active() {
		return
	}
	n.live = false
	delete(ctx.nodes, n)
	ctx.dirty = true
}

func (ctx *Context) paramOwner(p *Param) *Node { return p.owner }

// computeOrder sorts the live nodes so that every node comes after the
// nodes feeding it (inputs and param inputs). Nodes in cycles go last,
// marked markCycle (their output is treated as silence).
func (ctx *Context) computeOrder() {
	for n := range ctx.nodes {
		if d, ok := n.proc.(*delay); ok {
			d.split = false
		}
	}
	if ctx.kahn() {
		// Cycles: split the DelayNodes inside them (their output no longer
		// depends on this quantum's input) and order again; nodes still in
		// cycles are muted.
		any := false
		for n := range ctx.nodes {
			if d, ok := n.proc.(*delay); ok && n.mark == markCycle {
				d.split = true
				any = true
			}
		}
		if any {
			ctx.kahn()
		}
	}
	ctx.dirty = false
}

// kahn orders the live nodes topologically (out-edges of split delays do
// not count) and reports whether some were left in cycles.
func (ctx *Context) kahn() bool {
	ctx.order = ctx.order[:0]
	indeg := make(map[*Node]int, len(ctx.nodes))
	for n := range ctx.nodes {
		n.mark = markNone
		d := 0
		for _, in := range n.inputs {
			for _, c := range in {
				if c.node.live && !isSplit(c.node) {
					d++
				}
			}
		}
		for _, p := range n.params {
			for _, c := range p.inputs {
				if c.node.live && !isSplit(c.node) {
					d++
				}
			}
		}
		indeg[n] = d
	}
	queue := make([]*Node, 0, len(ctx.nodes))
	for n, d := range indeg {
		if d == 0 {
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		n.mark = markDone
		ctx.order = append(ctx.order, n)
		if isSplit(n) {
			continue
		}
		for _, outs := range n.outs {
			for _, oc := range outs {
				dst := oc.node
				if oc.param != nil {
					dst = oc.param.owner
				}
				if dst == nil || !dst.live {
					continue
				}
				indeg[dst]--
				if indeg[dst] == 0 {
					queue = append(queue, dst)
				}
			}
		}
	}
	cyc := false
	for n := range ctx.nodes {
		if n.mark != markDone {
			n.mark = markCycle
			ctx.order = append(ctx.order, n)
			cyc = true
		}
	}
	return cyc
}

func isSplit(n *Node) bool {
	d, ok := n.proc.(*delay)
	return ok && d.split
}

// renderQuantumLocked processes one quantum.
func (ctx *Context) renderQuantumLocked() {
	if ctx.dirty {
		ctx.computeOrder()
	}
	frame := ctx.frame
	var ended []*Node
	// Split delays (in cycles) produce their output first, from audio
	// written in earlier quanta.
	for _, n := range ctx.order {
		if d, ok := n.proc.(*delay); ok && d.split && n.live && n.mark != markCycle {
			for _, p := range n.params {
				p.compute(frame)
			}
			d.ensure(1)
			d.read(n, n.outBus[0], Quantum)
		}
	}
	for _, n := range ctx.order {
		if !n.live {
			continue
		}
		n.mixInputs()
		if !isSplit(n) {
			for _, p := range n.params {
				p.compute(frame)
			}
		}
		n.proc.process(n, n.inBus, n.outBus, frame)
		if n.mark == markCycle {
			for _, b := range n.outBus {
				b.zero(b.Channels())
			}
		}
		if t, ok := n.proc.(tailer); ok && !t.active() {
			ended = append(ended, n)
		}
	}
	if len(ctx.qend) > 0 {
		hooks := ctx.qend
		ctx.qend = nil
		clear(ctx.qendKeys)
		for _, fn := range hooks {
			fn()
		}
	}
	ctx.frame += Quantum
	ctx.frameNow.Store(ctx.frame)
	for _, n := range ended {
		ctx.maybeDeactivate(n)
	}
}

// mixParamInputs sums a param's modulation inputs down-mixed to mono.
func (ctx *Context) mixParamInputs(p *Param) []float32 {
	b := &ctx.paramBus
	b.zero(1)
	any := false
	for _, c := range p.inputs {
		if !c.node.live || c.node.mark == markCycle {
			continue
		}
		src := c.node.outBus[c.output]
		if src.silent {
			continue
		}
		mixInto(b, src, InterpSpeakers)
		any = true
	}
	if !any {
		return nil
	}
	return b.ch[0][:]
}

// MaxBufferSamples bounds one AudioBuffer (channels * length): 2^27
// samples = 512 MB.
const MaxBufferSamples = 1 << 27

// ErrBufferTooLarge is returned when a buffer would exceed the cap.
var ErrBufferTooLarge = errors.New("webaudio: buffer too large")

// Buffer is an AudioBuffer: planar float32 channels.
type Buffer struct {
	Rate   float64
	Length int
	Data   [][]float32
}

// NewBuffer allocates a silent buffer (NotSupportedError on bad sizes).
func NewBuffer(channels, length int, rate float64) (*Buffer, error) {
	if channels < 1 || channels > MaxChannels || length < 1 || !(rate >= MinSampleRate && rate <= MaxSampleRate) {
		return nil, ErrNotSupportedRate
	}
	if int64(channels)*int64(length) > MaxBufferSamples {
		return nil, ErrBufferTooLarge
	}
	b := &Buffer{Rate: rate, Length: length, Data: make([][]float32, channels)}
	for c := range b.Data {
		b.Data[c] = make([]float32, length)
	}
	return b, nil
}

// Duration returns the buffer length in seconds.
func (b *Buffer) Duration() float64 { return float64(b.Length) / b.Rate }

// Channels returns the channel count.
func (b *Buffer) Channels() int { return len(b.Data) }

var _ = math.Pi
