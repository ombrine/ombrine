package webaudio

// AudioWorkletNode engine side. The script side (the processor running in
// the AudioWorkletGlobalScope's JS realm) is a WorkletRenderer supplied by
// the binding; this file only does the graph work: channel layout of the
// inputs and outputs, the AudioParams of the parameterDescriptors, the
// "actively processing" rules and the end-of-quantum hooks the binding
// uses for its microtask checkpoint.

import "errors"

// MaxWorkletPorts bounds numberOfInputs and numberOfOutputs of one
// AudioWorkletNode (hostile pages; the spec has no limit, Chromium none
// below this in practice).
const MaxWorkletPorts = 64

// MaxWorkletParams bounds the parameterDescriptors of one processor.
const MaxWorkletParams = 256

// ErrWorkletOptions is returned for invalid AudioWorkletNode port options
// (NotSupportedError; the binding checks the IndexSizeError case first).
var ErrWorkletOptions = errors.New("webaudio: invalid AudioWorkletNode options")

// WorkletRenderer is the script side of an AudioWorkletNode. Process runs
// on the render goroutine with the context lock held, once per quantum in
// which the node is actively processing. It must not call Context, Node or
// Param methods (the lock is held) and must bound its own running time.
// The slices of io are valid only during the call. keep is the processor's
// return value (true: keep processing without active inputs); ok=false
// means the processor is dead (it threw, overran its budget or could not
// be constructed): the node outputs silence from this quantum on.
type WorkletRenderer interface {
	Process(io *WorkletIO) (keep, ok bool)
}

// WorkletIO is the data of one Process call.
type WorkletIO struct {
	// Frame is the context frame of the quantum's first sample.
	Frame int64
	// Inputs[i] is nil when input i has no actively processing connection
	// (the processor sees zero channels), else one read-only slice of
	// Quantum samples per channel.
	Inputs [][][]float32
	// Outputs[o][c] are zero-filled slices of Quantum samples for the
	// renderer to write.
	Outputs [][][]float32
	// Params[k] holds the k-th parameter's values for the quantum:
	// Quantum values, or a single value when constant over the quantum.
	Params [][]float32

	ctx *Context
}

// AtQuantumEnd runs fn once at the end of the current quantum, after
// every node was processed (fn runs with the context lock held, under the
// same rules as Process). Calls with the same key in one quantum run fn
// once.
func (io *WorkletIO) AtQuantumEnd(key any, fn func()) {
	ctx := io.ctx
	if ctx == nil {
		return
	}
	if ctx.qendKeys == nil {
		ctx.qendKeys = map[any]struct{}{}
	}
	if _, ok := ctx.qendKeys[key]; ok {
		return
	}
	ctx.qendKeys[key] = struct{}{}
	ctx.qend = append(ctx.qend, fn)
}

// ParamDescriptor is an AudioParamDescriptor.
type ParamDescriptor struct {
	Name          string
	Default       float64
	Min, Max      float64
	Rate          AutomationRate
}

// WorkletOptions configure a new AudioWorkletNode.
type WorkletOptions struct {
	Inputs, Outputs int
	// OutputChannels gives each output's channel count (outputChannelCount);
	// nil means dynamic: the input's computed channel count for one input
	// and one output, else one channel per output.
	OutputChannels []int
	Params         []ParamDescriptor
}

type workletProc struct {
	r     WorkletRenderer
	outCh []int
	io    WorkletIO
	keep  bool // the active source flag: the last return value of process()
	dead  bool
	chans [][]float32 // backing store of io.Inputs/io.Outputs slices
}

// NewWorkletNode creates an AudioWorkletNode (channelCount 2, "max",
// "speakers"; the binding applies the AudioNodeOptions), then
// StartWorklet starts processing it: like Chromium's automatic pull, the
// node is processed from then on, connected or not, until its processor
// is dead or returned false without active inputs.
func (ctx *Context) NewWorkletNode(o WorkletOptions, r WorkletRenderer) (*Node, error) {
	if o.Inputs < 0 || o.Outputs < 0 || o.Inputs > MaxWorkletPorts || o.Outputs > MaxWorkletPorts ||
		(o.Inputs == 0 && o.Outputs == 0) || len(o.Params) > MaxWorkletParams || r == nil {
		return nil, ErrWorkletOptions
	}
	if o.OutputChannels != nil {
		if len(o.OutputChannels) != o.Outputs {
			return nil, ErrIndexSize
		}
		for _, c := range o.OutputChannels {
			if c < 1 || c > MaxChannels {
				return nil, ErrWorkletOptions
			}
		}
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	p := &workletProc{r: r, keep: true}
	if o.OutputChannels != nil {
		p.outCh = append([]int(nil), o.OutputChannels...)
	}
	n, err := ctx.newNode("AudioWorkletNode", o.Inputs, o.Outputs, 2, ModeMax, InterpSpeakers, p)
	if err != nil {
		return nil, err
	}
	for _, d := range o.Params {
		ctx.addParam(n, d.Name, d.Default, d.Min, d.Max, d.Rate)
	}
	p.io = WorkletIO{ctx: ctx, Inputs: make([][][]float32, o.Inputs), Outputs: make([][][]float32, o.Outputs),
		Params: make([][]float32, len(o.Params))}
	return n, nil
}

// StartWorklet sets the initial values of an AudioWorkletNode's
// parameters (parameterData; missing names are ignored) and starts
// processing it.
func StartWorklet(n *Node, initial map[string]float64) {
	ctx := n.ctx
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if _, ok := n.proc.(*workletProc); !ok {
		return
	}
	for k, v := range initial {
		if p := n.Param(k); p != nil {
			p.SetValue(v)
		}
	}
	ctx.activateForce(n)
}

// active implements tailer: a live processor that asked to be kept alive.
func (p *workletProc) active() bool { return !p.dead && p.keep }

// WorkletDead reports whether n is an AudioWorkletNode whose processor is
// dead (tests).
func WorkletDead(n *Node) bool {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	p, ok := n.proc.(*workletProc)
	return ok && p.dead
}

// inputActive reports whether input i has an actively processing
// connection: a live source node that is not in a muted cycle and is not
// a scheduled source that has ended.
func (n *Node) inputActive(i int) bool {
	for _, c := range n.inputs[i] {
		if !c.node.live || c.node.mark == markCycle {
			continue
		}
		if s, ok := c.node.proc.(SourceNode); ok && s.scheduled().ended {
			continue
		}
		return true
	}
	return false
}

func (p *workletProc) process(n *Node, in, out []*Bus, frame int64) {
	for o, b := range out {
		nch := 1
		switch {
		case p.outCh != nil:
			nch = p.outCh[o]
		case len(in) == 1 && len(out) == 1:
			nch = in[0].Channels()
		}
		b.zero(nch)
	}
	if p.dead {
		return
	}
	io := &p.io
	io.Frame = frame
	p.chans = p.chans[:0]
	active := false
	for i, b := range in {
		if !n.inputActive(i) {
			io.Inputs[i] = nil
			continue
		}
		active = true
		start := len(p.chans)
		for c := range b.ch {
			p.chans = append(p.chans, b.ch[c][:])
		}
		io.Inputs[i] = p.chans[start:len(p.chans):len(p.chans)]
	}
	if !p.keep && !active {
		return
	}
	for o, b := range out {
		start := len(p.chans)
		for c := range b.ch {
			p.chans = append(p.chans, b.ch[c][:])
		}
		io.Outputs[o] = p.chans[start:len(p.chans):len(p.chans)]
	}
	for k, prm := range n.params {
		if prm.constantValue || prm.Rate == KRate || constantSlice(prm.values[:]) {
			io.Params[k] = prm.values[:1]
		} else {
			io.Params[k] = prm.values[:]
		}
	}
	keep, ok := p.r.Process(io)
	if !ok {
		p.dead = true
		for _, b := range out {
			b.zero(b.Channels())
		}
		return
	}
	p.keep = keep
	for _, b := range out {
		b.silent = false
	}
}

// constantSlice reports whether all of v equal v[0] (a-rate automation
// that is flat over the quantum is passed as one value, as in Chromium).
func constantSlice(v []float32) bool {
	for _, x := range v[1:] {
		if x != v[0] {
			return false
		}
	}
	return true
}
