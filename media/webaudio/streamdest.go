package webaudio

import "time"

// ---- MediaStreamAudioDestinationNode tap ----

type streamDest struct {
	fn   func(bus [][]float32, frames int, at time.Time)
	bufs [][]float32
}

// NewStreamDestination creates a node with one input and zero outputs
// (channelCount 2, ModeExplicit, InterpSpeakers) that is rendered while
// the context runs, connected or not. Each rendered quantum of its input,
// mixed to the node's channelCount, is passed to fn on the render
// goroutine with the context lock held: bus[c][:frames], valid during the
// call only; at is the wall-clock time of the render. fn must not block
// and must not call back into the context (copy and hand off). It is not
// called while the context is suspended or after Close.
func (ctx *Context) NewStreamDestination(fn func(bus [][]float32, frames int, at time.Time)) (*Node, error) {
	if fn == nil {
		return nil, ErrInvalidState
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	s := &streamDest{fn: fn}
	n, err := ctx.newNode("MediaStreamAudioDestinationNode", 1, 0, 2, ModeExplicit, InterpSpeakers, s)
	if err != nil {
		return nil, err
	}
	ctx.activateForce(n)
	return n, nil
}

func (s *streamDest) active() bool { return true }

func (s *streamDest) process(n *Node, in, _ []*Bus, _ int64) {
	b := in[0]
	s.bufs = s.bufs[:0]
	for c := range b.ch {
		s.bufs = append(s.bufs, b.ch[c][:])
	}
	s.fn(s.bufs, Quantum, time.Now())
}
