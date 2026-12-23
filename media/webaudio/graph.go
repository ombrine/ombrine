package webaudio

import (
	"errors"
	"math"
)

// Quantum is the render quantum size in frames.
const Quantum = 128

// MaxChannels is the largest channel count of a bus or buffer.
const MaxChannels = 32

// MaxNodes bounds the live nodes of one context (hostile pages).
const MaxNodes = 20000

// ChannelCountMode of a node's inputs.
type ChannelCountMode int

const (
	ModeMax ChannelCountMode = iota
	ModeClampedMax
	ModeExplicit
)

// ChannelInterpretation of a node's inputs.
type ChannelInterpretation int

const (
	InterpSpeakers ChannelInterpretation = iota
	InterpDiscrete
)

// Errors (mapped to DOMExceptions by the binding).
var (
	ErrIndexSize     = errors.New("webaudio: index out of range") // IndexSizeError
	ErrInvalidState  = errors.New("webaudio: invalid state")      // InvalidStateError
	ErrInvalidAccess = errors.New("webaudio: invalid access")     // InvalidAccessError
	ErrNotConnected  = errors.New("webaudio: not connected")      // InvalidAccessError
	ErrTooManyNodes  = errors.New("webaudio: too many nodes")     // NotSupportedError
)

// Bus is one input or output of a node for one render quantum.
type Bus struct {
	ch     [][Quantum]float32
	silent bool
}

// Channels returns the bus channel count.
func (b *Bus) Channels() int { return len(b.ch) }

// Channel returns channel c's samples.
func (b *Bus) Channel(c int) []float32 { return b.ch[c][:] }

// setChannels resizes the bus (contents undefined until written).
func (b *Bus) setChannels(n int) {
	n = max(1, min(n, MaxChannels))
	if cap(b.ch) >= n {
		b.ch = b.ch[:n]
	} else {
		b.ch = make([][Quantum]float32, n)
	}
}

// zero silences the bus with n channels.
func (b *Bus) zero(n int) {
	b.setChannels(n)
	for c := range b.ch {
		b.ch[c] = [Quantum]float32{}
	}
	b.silent = true
}

type conn struct {
	node   *Node
	output int
}

type outConn struct {
	node  *Node  // destination node (nil for params)
	input int    // destination input index
	param *Param // destination param (nil for nodes)
}

// processor is a node type's DSP.
type processor interface {
	// process renders one quantum: in has one mixed bus per input; out
	// one bus per output, to be sized and filled.
	process(n *Node, in []*Bus, out []*Bus, frame int64)
}

// tailer is implemented by processors that must keep running without
// connections (scheduled sources until they end, analysers).
type tailer interface {
	active() bool
}

// Node is an AudioNode. Methods that mutate the graph take the context
// lock themselves.
type Node struct {
	ctx         *Context
	Kind        string
	inputs      [][]conn
	outs        [][]outConn
	count       int // channelCount
	mode        ChannelCountMode
	interp      ChannelInterpretation
	minCount    int // lowest allowed channelCount
	maxCount    int
	fixed       bool // channelCount/mode cannot change (e.g. AnalyserNode no; ChannelSplitter yes)
	noMax       bool // channelCountMode "max" is NotSupported (StereoPanner, DynamicsCompressor)
	fixedInterp bool // channelInterpretation cannot change (ChannelSplitter)
	params      []*Param
	proc        processor
	inBus       []*Bus
	outBus      []*Bus
	live        bool // member of ctx.nodes
	mark        int  // scratch for ordering
}

func (ctx *Context) newNode(kind string, nIn, nOut, count int, mode ChannelCountMode, interp ChannelInterpretation, p processor) (*Node, error) {
	if len(ctx.nodes) >= MaxNodes {
		return nil, ErrTooManyNodes
	}
	n := &Node{
		ctx: ctx, Kind: kind,
		inputs: make([][]conn, nIn), outs: make([][]outConn, nOut),
		count: count, mode: mode, interp: interp,
		minCount: 1, maxCount: MaxChannels,
		proc: p,
	}
	n.inBus = make([]*Bus, nIn)
	for i := range n.inBus {
		n.inBus[i] = &Bus{}
		n.inBus[i].zero(1)
	}
	n.outBus = make([]*Bus, nOut)
	for i := range n.outBus {
		n.outBus[i] = &Bus{}
		n.outBus[i].zero(1)
	}
	return n, nil
}

// Context returns the node's context.
func (n *Node) Context() *Context { return n.ctx }

// NumberOfInputs and NumberOfOutputs.
func (n *Node) NumberOfInputs() int  { return len(n.inputs) }
func (n *Node) NumberOfOutputs() int { return len(n.outs) }

// ChannelCount returns channelCount.
func (n *Node) ChannelCount() int { return n.count }

// ChannelCountMode returns channelCountMode.
func (n *Node) ChannelCountMode() ChannelCountMode { return n.mode }

// ChannelInterpretation returns channelInterpretation.
func (n *Node) ChannelInterpretation() ChannelInterpretation { return n.interp }

// SetChannelCount sets channelCount (ErrNotSupported / ErrInvalidState).
func (n *Node) SetChannelCount(c int) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if c < n.minCount || c > n.maxCount {
		if n.fixed {
			return ErrInvalidState
		}
		return ErrNotSupported // spec: NotSupportedError
	}
	if n.fixed && c != n.count {
		return ErrInvalidState
	}
	n.count = c
	return nil
}

// SetChannelCountMode sets channelCountMode.
func (n *Node) SetChannelCountMode(m ChannelCountMode) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if n.fixed && m != n.mode {
		return ErrInvalidState
	}
	if n.noMax && m == ModeMax {
		return ErrNotSupported
	}
	n.mode = m
	return nil
}

// SetChannelInterpretation sets channelInterpretation (ErrInvalidState
// for nodes where it is fixed).
func (n *Node) SetChannelInterpretation(i ChannelInterpretation) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if n.fixedInterp && i != n.interp {
		return ErrInvalidState
	}
	n.interp = i
	return nil
}

// Params returns the node's AudioParams.
func (n *Node) Params() []*Param { return n.params }

// Param returns the named AudioParam or nil.
func (n *Node) Param(name string) *Param {
	for _, p := range n.params {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// Connect connects output to dest's input.
func (n *Node) Connect(dest *Node, output, input int) error {
	if dest.ctx != n.ctx {
		return ErrInvalidAccess
	}
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if output < 0 || output >= len(n.outs) || input < 0 || input >= len(dest.inputs) {
		return ErrIndexSize
	}
	for _, c := range dest.inputs[input] {
		if c.node == n && c.output == output {
			return nil // already connected
		}
	}
	dest.inputs[input] = append(dest.inputs[input], conn{n, output})
	n.outs[output] = append(n.outs[output], outConn{node: dest, input: input})
	n.ctx.activate(n)
	n.ctx.activate(dest)
	n.ctx.dirty = true
	return nil
}

// ConnectParam connects output to an AudioParam.
func (n *Node) ConnectParam(p *Param, output int) error {
	if p.ctx != n.ctx {
		return ErrInvalidAccess
	}
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if output < 0 || output >= len(n.outs) {
		return ErrIndexSize
	}
	for _, c := range p.inputs {
		if c.node == n && c.output == output {
			return nil
		}
	}
	p.inputs = append(p.inputs, conn{n, output})
	n.outs[output] = append(n.outs[output], outConn{param: p})
	n.ctx.activate(n)
	if owner := n.ctx.paramOwner(p); owner != nil {
		n.ctx.activate(owner)
	}
	n.ctx.dirty = true
	return nil
}

// Disconnect removes connections from n. output < 0 means all outputs;
// dest/param nil means every destination; input < 0 means every input
// of dest. It returns ErrNotConnected when a specific connection was
// requested and does not exist, ErrIndexSize for a bad output.
func (n *Node) Disconnect(output int, dest *Node, input int, param *Param) error {
	n.ctx.mu.Lock()
	defer n.ctx.mu.Unlock()
	if output >= len(n.outs) {
		return ErrIndexSize
	}
	if dest != nil && input >= len(dest.inputs) {
		return ErrIndexSize
	}
	found := false
	for o := range n.outs {
		if output >= 0 && o != output {
			continue
		}
		kept := n.outs[o][:0]
		for _, c := range n.outs[o] {
			match := false
			switch {
			case dest == nil && param == nil:
				match = true
			case dest != nil && c.node == dest && (input < 0 || c.input == input):
				match = true
			case param != nil && c.param == param:
				match = true
			}
			if !match {
				kept = append(kept, c)
				continue
			}
			found = true
			if c.node != nil {
				c.node.inputs[c.input] = removeConn(c.node.inputs[c.input], n, o)
				n.ctx.maybeDeactivate(c.node)
			} else {
				c.param.inputs = removeConn(c.param.inputs, n, o)
			}
		}
		n.outs[o] = kept
	}
	n.ctx.dirty = true
	n.ctx.maybeDeactivate(n)
	if !found && (dest != nil || param != nil) {
		return ErrNotConnected
	}
	return nil
}

func removeConn(cs []conn, n *Node, output int) []conn {
	k := cs[:0]
	for _, c := range cs {
		if c.node != n || c.output != output {
			k = append(k, c)
		}
	}
	return k
}

// computedChannels returns the channel count input i mixes to.
func (n *Node) computedChannels(i int) int {
	if n.mode == ModeExplicit {
		return n.count
	}
	m := 0
	for _, c := range n.inputs[i] {
		if c.node.live {
			m = max(m, c.node.outBus[c.output].Channels())
		}
	}
	if m == 0 {
		m = 1
	}
	if n.mode == ModeClampedMax {
		m = min(m, n.count)
	}
	return m
}

// mixInputs sums every connection into n.inBus[i] with up/down-mixing.
func (n *Node) mixInputs() {
	for i := range n.inputs {
		b := n.inBus[i]
		nch := n.computedChannels(i)
		b.zero(nch)
		for _, c := range n.inputs[i] {
			if !c.node.live || c.node.mark == markCycle {
				continue
			}
			src := c.node.outBus[c.output]
			if src.silent {
				continue
			}
			mixInto(b, src, n.interp)
			b.silent = false
		}
	}
}

const sqrtHalf = float32(math.Sqrt2 / 2)

// mixInto adds src into dst (dst's channel count fixed) per the Web
// Audio up/down-mixing rules.
func mixInto(dst, src *Bus, interp ChannelInterpretation) {
	in, out := src.Channels(), dst.Channels()
	if in == out {
		for c := 0; c < in; c++ {
			addTo(dst.ch[c][:], src.ch[c][:], 1)
		}
		return
	}
	if interp == InterpSpeakers {
		ok := true
		switch {
		case in == 1 && out == 2:
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[1][:], src.ch[0][:], 1)
		case in == 1 && out == 4:
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[1][:], src.ch[0][:], 1)
		case in == 1 && out == 6:
			addTo(dst.ch[2][:], src.ch[0][:], 1)
		case in == 2 && (out == 4 || out == 6):
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[1][:], src.ch[1][:], 1)
		case in == 4 && out == 6:
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[1][:], src.ch[1][:], 1)
			addTo(dst.ch[4][:], src.ch[2][:], 1)
			addTo(dst.ch[5][:], src.ch[3][:], 1)
		case in == 2 && out == 1:
			addTo(dst.ch[0][:], src.ch[0][:], 0.5)
			addTo(dst.ch[0][:], src.ch[1][:], 0.5)
		case in == 4 && out == 1:
			for c := 0; c < 4; c++ {
				addTo(dst.ch[0][:], src.ch[c][:], 0.25)
			}
		case in == 6 && out == 1:
			addTo(dst.ch[0][:], src.ch[0][:], sqrtHalf)
			addTo(dst.ch[0][:], src.ch[1][:], sqrtHalf)
			addTo(dst.ch[0][:], src.ch[2][:], 1)
			addTo(dst.ch[0][:], src.ch[4][:], 0.5)
			addTo(dst.ch[0][:], src.ch[5][:], 0.5)
		case in == 4 && out == 2:
			addTo(dst.ch[0][:], src.ch[0][:], 0.5)
			addTo(dst.ch[0][:], src.ch[2][:], 0.5)
			addTo(dst.ch[1][:], src.ch[1][:], 0.5)
			addTo(dst.ch[1][:], src.ch[3][:], 0.5)
		case in == 6 && out == 2:
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[0][:], src.ch[2][:], sqrtHalf)
			addTo(dst.ch[0][:], src.ch[4][:], sqrtHalf)
			addTo(dst.ch[1][:], src.ch[1][:], 1)
			addTo(dst.ch[1][:], src.ch[2][:], sqrtHalf)
			addTo(dst.ch[1][:], src.ch[5][:], sqrtHalf)
		case in == 6 && out == 4:
			addTo(dst.ch[0][:], src.ch[0][:], 1)
			addTo(dst.ch[0][:], src.ch[2][:], sqrtHalf)
			addTo(dst.ch[1][:], src.ch[1][:], 1)
			addTo(dst.ch[1][:], src.ch[2][:], sqrtHalf)
			addTo(dst.ch[2][:], src.ch[4][:], 1)
			addTo(dst.ch[3][:], src.ch[5][:], 1)
		default:
			ok = false
		}
		if ok {
			return
		}
	}
	// Discrete: copy the common channels.
	for c := 0; c < min(in, out); c++ {
		addTo(dst.ch[c][:], src.ch[c][:], 1)
	}
}

func addTo(dst, src []float32, g float32) {
	src = src[:len(dst)]
	if g == 1 {
		for i := range dst {
			dst[i] += src[i]
		}
		return
	}
	for i := range dst {
		dst[i] += g * src[i]
	}
}

const (
	markNone = iota
	markVisiting
	markDone
	markCycle
)
