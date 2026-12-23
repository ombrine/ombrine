package pctest

import (
	"errors"
	"fmt"
	"time"

	"browser/internal/rtctest/vnet"
)

// Endpoint is a sans-I/O protocol endpoint: sctp.Association has exactly
// this shape.
type Endpoint interface {
	HandlePacket(now time.Time, b []byte)
	// Poll returns datagrams to send and the next deadline (zero: none).
	Poll(now time.Time) (out [][]byte, next time.Time)
}

// Funcs adapts an endpoint of another shape (for example dtls.Conn, whose
// HandlePacket also returns application data) to Endpoint.
type Funcs struct {
	Handle func(now time.Time, b []byte)
	PollFn func(now time.Time) (out [][]byte, next time.Time)
}

// HandlePacket implements Endpoint.
func (f Funcs) HandlePacket(now time.Time, b []byte) {
	if f.Handle != nil {
		f.Handle(now, b)
	}
}

// Poll implements Endpoint.
func (f Funcs) Poll(now time.Time) ([][]byte, time.Time) {
	if f.PollFn == nil {
		return nil, time.Time{}
	}
	return f.PollFn(now)
}

// ErrTimeout is returned by Run when the condition did not hold within the
// virtual-time limit.
var ErrTimeout = errors.New("pctest: condition not reached in time")

// maxPollRounds bounds how often Run re-polls endpoints at one instant
// (an endpoint that keeps producing output without time passing is
// livelocked).
const maxPollRounds = 1000

// Run connects a to p.A and b to p.B and drives both on clk: it polls the
// endpoints, sends their output, advances the clock to the next deadline
// or delivery, hands deliveries to HandlePacket, and repeats until done
// returns true (nil) or limit of virtual time has passed (ErrTimeout).
// done may be nil (run for the whole limit). Run restores the Ends'
// receivers to queueing when it returns.
func Run(clk *vnet.Clock, p *Pipe, a, b Endpoint, done func() bool, limit time.Duration) error {
	end := clk.Now().Add(limit)
	p.A.SetReceiver(func(d []byte) { a.HandlePacket(clk.Now(), d) })
	p.B.SetReceiver(func(d []byte) { b.HandlePacket(clk.Now(), d) })
	defer p.A.SetReceiver(nil)
	defer p.B.SetReceiver(nil)
	for {
		if done != nil && done() {
			return nil
		}
		var next time.Time
		for round := 0; ; round++ {
			if round >= maxPollRounds {
				return fmt.Errorf("pctest: endpoints livelocked at %v", clk.Now())
			}
			now := clk.Now()
			outA, nextA := a.Poll(now)
			outB, nextB := b.Poll(now)
			for _, d := range outA {
				_ = p.A.Send(d)
			}
			for _, d := range outB {
				_ = p.B.Send(d)
			}
			next = earliest(nextA, nextB)
			if len(outA) == 0 && len(outB) == 0 {
				break
			}
		}
		if t, ok := clk.Next(); ok {
			next = earliest(next, t)
		}
		now := clk.Now()
		if !now.Before(end) {
			if done == nil {
				return nil
			}
			return ErrTimeout
		}
		if next.IsZero() || next.After(end) {
			next = end
		}
		if !next.After(now) {
			// A deadline at the current instant: run what is due now
			// (deliveries) and poll again. The poll loop above already
			// consumed the endpoints' output, so this cannot spin: an
			// endpoint reporting a past deadline is polled once per
			// clock event.
			if !clk.Step() {
				clk.AdvanceTo(now.Add(time.Microsecond))
			}
			continue
		}
		clk.AdvanceTo(next)
	}
}

func earliest(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case b.Before(a):
		return b
	}
	return a
}
