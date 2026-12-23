package sctp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

// seededRand is a deterministic io.Reader for tags, TSNs and cookie keys.
type seededRand struct{ r *rand.Rand }

func (s seededRand) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(s.r.Uint32())
	}
	return len(p), nil
}

func newRand(seed uint64) seededRand { return seededRand{rand.New(rand.NewPCG(seed, seed*7+1))} }

// ep wraps an association as a pctest.Endpoint: it drains events into
// onEvent after every call and lets a test feed data on every Poll.
type ep struct {
	t       testing.TB
	a       *Association
	name    string
	events  []Event
	onEvent func(e Event)
	onPoll  func(now time.Time)
	keep    bool // keep events in ep.events (default true unless onEvent set)
	maxEv   int  // NextEvents batch (0: all)
	check   bool // run invariant checks after each call
}

func (e *ep) drain() {
	for {
		evs := e.a.NextEvents(e.maxEv)
		if len(evs) == 0 {
			return
		}
		for _, ev := range evs {
			if e.onEvent != nil {
				e.onEvent(ev)
			}
			if e.keep || e.onEvent == nil {
				e.events = append(e.events, ev)
			}
		}
		if e.maxEv > 0 {
			return
		}
	}
}

func (e *ep) HandlePacket(now time.Time, b []byte) {
	e.a.HandlePacket(now, b)
	if e.check {
		checkInvariants(e.t, e.a)
	}
	e.drain()
}

func (e *ep) Poll(now time.Time) ([][]byte, time.Time) {
	if e.onPoll != nil {
		e.onPoll(now)
	}
	out, next := e.a.Poll(now)
	if e.check {
		checkInvariants(e.t, e.a)
	}
	e.drain()
	return out, next
}

func (e *ep) count(k EventKind) int {
	n := 0
	for _, ev := range e.events {
		if ev.Kind == k {
			n++
		}
	}
	return n
}

func (e *ep) messages() []Event {
	var out []Event
	for _, ev := range e.events {
		if ev.Kind == EventMessage {
			out = append(out, ev)
		}
	}
	return out
}

type pair struct {
	clk  *vnet.Clock
	link *vnet.Link
	A, B *ep
	// filter, when set, sees every packet before the link (from is 0 for
	// A, 1 for B) and may change or drop it.
	filter func(from int, b []byte) []byte
}

var errTimeout = errors.New("condition not reached in time")

// run drives both endpoints on the virtual clock (as the transport loop
// does: poll after every delivery) until done or limit passes.
func (p *pair) run(t testing.TB, done func() bool, limit time.Duration) error {
	t.Helper()
	end := p.clk.Now().Add(limit)
	eps := [2]*ep{p.A, p.B}
	hops := [2]*vnet.Hop{p.link.AB, p.link.BA}
	for {
		if done != nil && done() {
			return nil
		}
		var next time.Time
		for round := 0; ; round++ {
			if round > 1000 {
				return fmt.Errorf("livelock at %v", p.clk.Now())
			}
			now := p.clk.Now()
			busy := false
			for i, e := range eps {
				out, n := e.Poll(now)
				if i == 0 {
					next = n
				} else {
					next = earliest(next, n)
				}
				for _, b := range out {
					busy = true
					if p.filter != nil {
						if b = p.filter(i, b); b == nil {
							continue
						}
					}
					peer := eps[1-i]
					pkt := b
					hops[i].Send(len(pkt), func() { peer.HandlePacket(p.clk.Now(), pkt) })
				}
			}
			if !busy {
				break
			}
		}
		now := p.clk.Now()
		if !now.Before(end) {
			if done == nil {
				return nil
			}
			return errTimeout
		}
		if ev, ok := p.clk.Next(); ok && (next.IsZero() || !ev.After(next)) && !ev.After(end) {
			p.clk.Step()
			continue
		}
		if next.IsZero() || next.After(end) {
			next = end
		}
		if !next.After(now) {
			next = now.Add(time.Microsecond)
		}
		p.clk.AdvanceTo(next)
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

func newPair(t testing.TB, link vnet.LinkConfig, seed uint64, mod func(side int, c *Config)) *pair {
	t.Helper()
	clk := vnet.NewClock(time.Unix(1_700_000_000, 0))
	p := &pair{clk: clk, link: vnet.NewLink(clk, link, seed)}
	mk := func(side int) *ep {
		c := Config{Rand: newRand(seed*31 + uint64(side)), Clock: clk, MaxMessageSize: 262144}
		if mod != nil {
			mod(side, &c)
		}
		return &ep{t: t, a: New(c), name: string(rune('A' + side)), check: true}
	}
	p.A, p.B = mk(0), mk(1)
	return p
}

func (p *pair) connect(t testing.TB) {
	t.Helper()
	now := p.clk.Now()
	p.A.a.Connect(now)
	p.B.a.Connect(now)
	if err := p.run(t, func() bool { return p.A.a.Connected() && p.B.a.Connected() }, 2*time.Minute); err != nil {
		t.Fatalf("connect: %v (A %s, B %s)", err, p.A.a.State(), p.B.a.State())
	}
}

// payload returns deterministic content for message i of stream s.
func payload(s uint16, i, n int) []byte {
	b := make([]byte, n)
	var hdr [8]byte
	binary.BigEndian.PutUint16(hdr[:], s)
	binary.BigEndian.PutUint32(hdr[2:], uint32(i))
	r := rand.New(rand.NewPCG(uint64(s)<<32|uint64(i), 99))
	for j := range b {
		b[j] = byte(r.Uint32())
	}
	copy(b, hdr[:min(n, 8)])
	return b
}

func checkPayload(t testing.TB, ev Event, s uint16, i int) {
	t.Helper()
	want := payload(s, i, len(ev.Data))
	if !bytes.Equal(ev.Data, want) {
		t.Fatalf("stream %d message %d corrupted (len %d)", s, i, len(ev.Data))
	}
}

// checkInvariants recomputes the accounting the association keeps
// incrementally.
func checkInvariants(t testing.TB, a *Association) {
	t.Helper()
	// Receiver bytes.
	r := &a.rcv
	n := 0
	for _, f := range r.frags {
		n += len(f.data) + chunkOverhead
	}
	for _, m := range r.imsgs {
		n += m.bytes + len(m.frags)*chunkOverhead
	}
	for _, st := range r.streams {
		for _, m := range st.ready {
			n += len(m.data) + chunkOverhead
		}
	}
	for _, h := range r.held {
		n += h.cost
	}
	if n != r.bytes {
		t.Fatalf("receiver bytes %d, recomputed %d", r.bytes, n)
	}
	if r.bytes+a.eventBytes > a.lim.MaxReassembly+a.mtu {
		t.Fatalf("receiver holds %d bytes (+%d events) over the cap %d", r.bytes, a.eventBytes, a.lim.MaxReassembly)
	}
	for i := 1; i < len(r.gaps); i++ {
		if !tsnLT(r.gaps[i-1].end+1, r.gaps[i].start) {
			t.Fatalf("gaps not sorted/disjoint: %v", r.gaps)
		}
	}
	if len(r.gaps) > 0 && !tsnLT(r.cum+1, r.gaps[0].start) {
		t.Fatalf("first gap %v touches cum %d", r.gaps[0], r.cum)
	}
	ev := 0
	for _, e := range a.events {
		ev += len(e.Data) + eventOverhead
	}
	if ev != a.eventBytes {
		t.Fatalf("event bytes %d, recomputed %d", a.eventBytes, ev)
	}
	// Sender.
	s := &a.snd
	fl, rtx := 0, 0
	for i, c := range s.q[s.qHead:] {
		if c.tsn != s.cumAck+1+uint32(i) {
			t.Fatalf("send queue TSN %d at index %d (cum %d)", c.tsn, i, s.cumAck)
		}
		if c.inFlight {
			fl += len(c.data)
		}
		if c.rtx {
			rtx++
		}
		if c.inFlight && (c.rtx || c.abandon || c.acked) {
			t.Fatalf("chunk %d in flight and rtx=%v abandon=%v acked=%v", c.tsn, c.rtx, c.abandon, c.acked)
		}
	}
	if fl != s.flight || rtx != s.rtxCount {
		t.Fatalf("flight %d/%d rtx %d/%d", s.flight, fl, s.rtxCount, rtx)
	}
	var tot int64
	for _, st := range s.streams {
		var b int64
		for _, m := range st.queue {
			b += int64(len(m.data) - m.off)
		}
		if s.cur != nil && s.cur.s == st {
			b += int64(len(s.cur.data) - s.cur.off)
		}
		if b != st.buffered {
			t.Fatalf("stream %d buffered %d, recomputed %d", st.id, st.buffered, b)
		}
		tot += b
	}
	if tot != s.total {
		t.Fatalf("total buffered %d, recomputed %d", s.total, tot)
	}
	if s.cwnd < a.mtu {
		t.Fatalf("cwnd %d below MTU", s.cwnd)
	}
}

func (p *pair) String() string {
	return fmt.Sprintf("A %s %+v\nB %s %+v", p.A.a.State(), p.A.a.Stats(), p.B.a.State(), p.B.a.Stats())
}
