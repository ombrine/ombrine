package datachannel

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/sctp"
)

type seeded struct{ r *rand.Rand }

func (s seeded) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(s.r.Uint32())
	}
	return len(p), nil
}

// side is one peer: an association and its manager; channel events are
// collected per side.
type side struct {
	a      *sctp.Association
	m      *Manager
	events []Event
	opened []*Channel // remote-opened channels, in order
	onPoll func()
}

func (s *side) handle(evs []sctp.Event) {
	for _, ev := range evs {
		for _, ce := range s.m.Handle(ev) {
			s.record(ce)
		}
	}
}

func (s *side) record(ce Event) {
	s.events = append(s.events, ce)
	if ce.Kind == EventOpen && ce.Channel.remote {
		s.opened = append(s.opened, ce.Channel)
	}
}

func (s *side) take() {
	for _, ce := range s.m.TakeEvents() {
		s.record(ce)
	}
}

func (s *side) count(k EventKind, c *Channel) int {
	n := 0
	for _, e := range s.events {
		if e.Kind == k && (c == nil || e.Channel == c) {
			n++
		}
	}
	return n
}

func (s *side) messages(c *Channel) []Event {
	var out []Event
	for _, e := range s.events {
		if e.Kind == EventMessage && (c == nil || e.Channel == c) {
			out = append(out, e)
		}
	}
	return out
}

type world struct {
	clk  *vnet.Clock
	link *vnet.Link
	S    [2]*side // 0: DTLS client, 1: DTLS server
}

func newWorld(t testing.TB, link vnet.LinkConfig, seed uint64, mod func(i int, c *sctp.Config)) *world {
	clk := vnet.NewClock(time.Unix(1_700_000_000, 0))
	w := &world{clk: clk, link: vnet.NewLink(clk, link, seed)}
	for i := range w.S {
		c := sctp.Config{Rand: seeded{rand.New(rand.NewPCG(seed, uint64(i)))}, Clock: clk, MaxMessageSize: 262144}
		if mod != nil {
			mod(i, &c)
		}
		a := sctp.New(c)
		w.S[i] = &side{a: a, m: NewManager(a, i == 0, Limits{})}
	}
	return w
}

var errTimeout = errors.New("timeout")

func (w *world) run(t testing.TB, done func() bool, limit time.Duration) error {
	t.Helper()
	end := w.clk.Now().Add(limit)
	hops := [2]*vnet.Hop{w.link.AB, w.link.BA}
	for {
		for _, s := range w.S {
			s.take()
		}
		if done != nil && done() {
			return nil
		}
		var next time.Time
		for round := 0; ; round++ {
			if round > 1000 {
				return fmt.Errorf("livelock")
			}
			busy := false
			for i, s := range w.S {
				if s.onPoll != nil {
					s.onPoll()
				}
				out, n := s.a.Poll(w.clk.Now())
				s.handle(s.a.Events())
				s.take()
				if !n.IsZero() && (next.IsZero() || n.Before(next)) {
					next = n
				}
				peer := w.S[1-i]
				for _, b := range out {
					busy = true
					pkt := b
					hops[i].Send(len(pkt), func() {
						peer.a.HandlePacket(w.clk.Now(), pkt)
						peer.handle(peer.a.Events())
					})
				}
			}
			if !busy {
				break
			}
		}
		now := w.clk.Now()
		if !now.Before(end) {
			if done == nil {
				return nil
			}
			return errTimeout
		}
		if ev, ok := w.clk.Next(); ok && (next.IsZero() || !ev.After(next)) && !ev.After(end) {
			w.clk.Step()
			continue
		}
		if next.IsZero() || next.After(end) {
			next = end
		}
		if !next.After(now) {
			next = now.Add(time.Microsecond)
		}
		w.clk.AdvanceTo(next)
	}
}

func (w *world) connect(t testing.TB) {
	t.Helper()
	for _, s := range w.S {
		s.a.Connect(w.clk.Now())
	}
	if err := w.run(t, func() bool { return w.S[0].a.Connected() && w.S[1].a.Connected() }, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func u16(v uint16) *uint16 { return &v }

var lan = vnet.LinkConfig{Delay: 10 * time.Millisecond}

func TestInBandOpenAndMessages(t *testing.T) {
	w := newWorld(t, lan, 1, nil)
	// Created before the association connects: opens on connect.
	c, err := w.S[0].m.Open(Init{Label: "chat", Protocol: "proto", Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.ID() != 0 || c.State() != Connecting {
		t.Fatalf("id %d state %v", c.ID(), c.State())
	}
	if err := c.Send(false, []byte("x")); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("send while connecting: %v", err)
	}
	w.connect(t)
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	r := w.S[1].opened[0]
	if r.Label() != "chat" || r.Protocol() != "proto" || !r.Ordered() || r.ID() != 0 || r.Negotiated() {
		t.Fatalf("remote channel %+v", r.init)
	}
	if c.State() != Open || w.S[0].count(EventOpen, c) != 1 {
		t.Fatalf("local state %v", c.State())
	}
	// String, binary, empty string, empty binary, both directions.
	msgs := []struct {
		bin  bool
		data []byte
	}{{false, []byte("hello")}, {true, []byte{0, 1, 2}}, {false, nil}, {true, nil}, {true, make([]byte, 262144)}}
	for _, m := range msgs {
		if err := c.Send(m.bin, m.data); err != nil {
			t.Fatal(err)
		}
		if err := r.Send(m.bin, m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.run(t, func() bool { return len(w.S[1].messages(r)) == len(msgs) && len(w.S[0].messages(c)) == len(msgs) }, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, s := range w.S {
		for i, e := range s.messages(nil) {
			if e.Binary != msgs[i].bin || !bytes.Equal(e.Data, msgs[i].data) && len(msgs[i].data) > 0 || len(e.Data) != len(msgs[i].data) {
				t.Fatalf("message %d: binary %v len %d", i, e.Binary, len(e.Data))
			}
		}
	}
	// The ACK arrived.
	if !c.acked {
		t.Fatal("no DCEP ACK")
	}
	// Over the peer's max-message-size.
	if err := c.Send(true, make([]byte, 262145)); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("oversize: %v", err)
	}
}

func TestIDParity(t *testing.T) {
	w := newWorld(t, lan, 2, nil)
	w.connect(t)
	var cl, sv []*Channel
	for i := 0; i < 5; i++ {
		a, _ := w.S[0].m.Open(Init{Label: "c", Ordered: true})
		b, _ := w.S[1].m.Open(Init{Label: "s", Ordered: true})
		cl, sv = append(cl, a), append(sv, b)
	}
	for i := range cl {
		if cl[i].ID() != 2*i || sv[i].ID() != 2*i+1 {
			t.Fatalf("ids %d %d", cl[i].ID(), sv[i].ID())
		}
	}
	if err := w.run(t, func() bool { return len(w.S[0].opened) == 5 && len(w.S[1].opened) == 5 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	// A negotiated id colliding with an existing channel is refused.
	if _, err := w.S[0].m.Open(Init{Negotiated: true, ID: u16(2)}); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("collision: %v", err)
	}
	if _, err := w.S[0].m.Open(Init{Negotiated: true, ID: u16(1024)}); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("id over limit: %v", err)
	}
	if _, err := w.S[0].m.Open(Init{Negotiated: true}); err == nil {
		t.Fatal("negotiated without id")
	}
	if _, err := w.S[0].m.Open(Init{MaxRetransmits: u16(1), MaxPacketLifeTime: u16(1)}); err == nil {
		t.Fatal("both reliability options")
	}
}

func TestNegotiated(t *testing.T) {
	w := newWorld(t, lan, 3, nil)
	a, _ := w.S[0].m.Open(Init{Label: "ping", Negotiated: true, ID: u16(0), Ordered: true})
	b, _ := w.S[1].m.Open(Init{Label: "ping", Negotiated: true, ID: u16(0), Ordered: true})
	w.connect(t)
	if a.State() != Open || b.State() != Open {
		t.Fatalf("states %v %v", a.State(), b.State())
	}
	_ = a.Send(false, []byte("ping"))
	if err := w.run(t, func() bool { return len(w.S[1].messages(b)) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(w.S[1].opened) != 0 {
		t.Fatal("negotiated channel announced as remote-opened")
	}
	// Created after connect: open right away (event via TakeEvents).
	c, _ := w.S[0].m.Open(Init{Label: "late", Negotiated: true, ID: u16(9)})
	if c.State() != Open {
		t.Fatal("late negotiated channel not open")
	}
}

func TestCloseBothDirections(t *testing.T) {
	for initiator := 0; initiator < 2; initiator++ {
		w := newWorld(t, vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: 0.05}, 4, nil)
		w.connect(t)
		c, _ := w.S[0].m.Open(Init{Label: "x", Ordered: true})
		if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		r := w.S[1].opened[0]
		chans := [2]*Channel{c, r}
		// Pending data is delivered before the close completes.
		for i := 0; i < 10; i++ {
			_ = chans[initiator].Send(true, make([]byte, 5000))
		}
		chans[initiator].Close()
		if chans[initiator].State() != Closing {
			t.Fatal("not closing")
		}
		if err := w.run(t, func() bool { return c.State() == Closed && r.State() == Closed }, time.Minute); err != nil {
			t.Fatalf("initiator %d: %v / %v", initiator, c.State(), r.State())
		}
		other := 1 - initiator
		if got := len(w.S[other].messages(chans[other])); got != 10 {
			t.Fatalf("delivered %d of 10 before close", got)
		}
		if w.S[other].count(EventClosing, chans[other]) != 1 {
			t.Fatal("no closing event on the remote side")
		}
		for i := range w.S {
			if w.S[i].count(EventClosed, chans[i]) != 1 || w.S[i].m.Len() != 0 {
				t.Fatalf("side %d: closed events %d, %d channels left", i, w.S[i].count(EventClosed, chans[i]), w.S[i].m.Len())
			}
		}
		// The id can be reused.
		c2, _ := w.S[0].m.Open(Init{Label: "again", Ordered: true})
		if c2.ID() != 0 {
			t.Fatalf("id %d not reused", c2.ID())
		}
		if err := w.run(t, func() bool { return len(w.S[1].opened) == 2 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		_ = c2.Send(false, []byte("after"))
		if err := w.run(t, func() bool { return len(w.S[1].messages(w.S[1].opened[1])) == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnreliableChannels(t *testing.T) {
	w := newWorld(t, vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.15}, 5, nil)
	w.connect(t)
	rexmit, _ := w.S[0].m.Open(Init{Label: "rexmit0", MaxRetransmits: u16(0)})
	timed, _ := w.S[0].m.Open(Init{Label: "timed", Ordered: true, MaxPacketLifeTime: u16(50)})
	rel, _ := w.S[0].m.Open(Init{Label: "reliable", Ordered: false})
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 3 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, r := range w.S[1].opened {
		switch r.Label() {
		case "rexmit0":
			if r.MaxRetransmits() == nil || *r.MaxRetransmits() != 0 || r.Ordered() {
				t.Fatal("rexmit0 parameters lost")
			}
		case "timed":
			if r.MaxPacketLifeTime() == nil || *r.MaxPacketLifeTime() != 50 || !r.Ordered() {
				t.Fatal("timed parameters lost")
			}
		}
	}
	// One message per channel every 20 ms (30 kB/s, well under what the
	// lossy link carries), so timed messages expire only when lost.
	const n = 500
	sent := 0
	nextAt := w.clk.Now()
	w.S[0].onPoll = func() {
		for sent < n && !w.clk.Now().Before(nextAt) {
			for _, c := range []*Channel{rexmit, timed, rel} {
				if err := c.Send(true, make([]byte, 200)); err != nil {
					t.Fatal(err)
				}
			}
			sent++
			nextAt = nextAt.Add(20 * time.Millisecond)
		}
	}
	tick := w.clk.Now()
	for i := 0; i < n; i++ {
		tick = tick.Add(20 * time.Millisecond)
		w.clk.At(tick, func() {})
	}
	byLabel := func(l string) int {
		for _, r := range w.S[1].opened {
			if r.Label() == l {
				return len(w.S[1].messages(r))
			}
		}
		return -1
	}
	if err := w.run(t, func() bool { return byLabel("reliable") == n }, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	_ = w.run(t, nil, 10*time.Second)
	if g := byLabel("rexmit0"); g >= n || g < n/2 {
		t.Fatalf("rexmit0 got %d", g)
	}
	if g := byLabel("timed"); g >= n || g < n/2 {
		t.Fatalf("timed got %d", g)
	}
	t.Logf("of %d: rexmit0 %d, timed %d, reliable %d", n, byLabel("rexmit0"), byLabel("timed"), byLabel("reliable"))
}

func TestManyChannels(t *testing.T) {
	w := newWorld(t, lan, 6, nil)
	w.connect(t)
	var cs []*Channel
	for i := 0; i < 512; i++ {
		c, err := w.S[0].m.Open(Init{Label: fmt.Sprint(i), Ordered: true})
		if err != nil {
			t.Fatalf("channel %d: %v", i, err)
		}
		cs = append(cs, c)
	}
	// Ids of our parity are exhausted at 1024/2.
	if _, err := w.S[0].m.Open(Init{Label: "one too many"}); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("513th: %v", err)
	}
	// The other side fills the odd ids: 1024 channels in all.
	for i := 0; i < 512; i++ {
		if _, err := w.S[1].m.Open(Init{Label: fmt.Sprint(i), Ordered: true}); err != nil {
			t.Fatalf("server channel %d: %v", i, err)
		}
	}
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 512 && len(w.S[0].opened) == 512 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	for i, c := range cs {
		_ = c.Send(false, []byte(fmt.Sprint(i)))
	}
	if err := w.run(t, func() bool { return len(w.S[1].messages(nil)) == 512 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	if w.S[0].m.Len() != 1024 || w.S[1].m.Len() != 1024 {
		t.Fatalf("channels %d %d", w.S[0].m.Len(), w.S[1].m.Len())
	}
}

func TestBufferedAmount(t *testing.T) {
	w := newWorld(t, vnet.LinkConfig{Delay: 10 * time.Millisecond, BandwidthBps: 10_000_000, QueueBytes: 64 << 10}, 7, nil)
	w.connect(t)
	c, _ := w.S[0].m.Open(Init{Label: "bulk", Ordered: true})
	c.SetBufferedAmountLowThreshold(1 << 20)
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	// 100 MiB with bufferedAmount back-pressure: send while below 8 MiB.
	const total = 100 << 20
	sent := 0
	maxBuf := 0
	chunk := make([]byte, 64<<10)
	w.S[0].onPoll = func() {
		for sent < total && c.BufferedAmount() < 8<<20 {
			if err := c.Send(true, chunk); err != nil {
				t.Fatal(err)
			}
			sent += len(chunk)
		}
		maxBuf = max(maxBuf, c.BufferedAmount())
	}
	start := w.clk.Now()
	total2 := 0
	w.S[1].onPoll = func() {
		for _, e := range w.S[1].events {
			if e.Kind == EventMessage {
				total2 += len(e.Data)
			}
		}
		w.S[1].events = w.S[1].events[:0]
	}
	if err := w.run(t, func() bool {
		for _, e := range w.S[1].events {
			if e.Kind == EventMessage {
				total2 += len(e.Data)
			}
		}
		w.S[1].events = w.S[1].events[:0]
		return total2 == total
	}, time.Hour); err != nil {
		t.Fatalf("%v: got %d of %d", err, total2, total)
	}
	el := w.clk.Now().Sub(start)
	if maxBuf > 9<<20 {
		t.Fatalf("bufferedAmount reached %d", maxBuf)
	}
	if n := w.S[0].count(EventBufferedAmountLow, c); n == 0 {
		t.Fatal("no bufferedamountlow events")
	}
	t.Logf("100 MiB over a 10 Mb/s link in %v virtual (%.1f Mb/s)", el, float64(total)*8/el.Seconds()/1e6)
	// Over the 16 MiB cap: OperationError.
	for c.BufferedAmount()+len(chunk) <= 16<<20 {
		_ = c.Send(true, chunk)
	}
	if err := c.Send(true, chunk); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("over cap: %v", err)
	}
}

func TestAssociationClosedClosesChannels(t *testing.T) {
	w := newWorld(t, lan, 8, nil)
	w.connect(t)
	c, _ := w.S[0].m.Open(Init{Label: "x"})
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	w.S[1].a.Close()
	w.S[1].handle(w.S[1].a.Events())
	if err := w.run(t, func() bool { return c.State() == Closed }, time.Minute); err != nil {
		t.Fatal(err)
	}
	if w.S[1].opened[0].State() != Closed {
		t.Fatal("remote channel not closed")
	}
	if _, err := w.S[0].m.Open(Init{}); !errors.Is(err, rtc.ErrClosed) {
		t.Fatalf("open after close: %v", err)
	}
}

func TestOversizeClosesChannel(t *testing.T) {
	w := newWorld(t, lan, 9, func(i int, c *sctp.Config) {
		c.MaxMessageSize = 1 << 20
		c.Limits.MaxMessageSize = 64 << 10
	})
	w.connect(t)
	c, _ := w.S[0].m.Open(Init{Label: "big", Ordered: true})
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	_ = c.Send(true, make([]byte, 100<<10))
	if err := w.run(t, func() bool { return c.State() == Closed && w.S[1].opened[0].State() == Closed }, time.Minute); err != nil {
		t.Fatalf("%v %v", c.State(), w.S[1].opened[0].State())
	}
}

func TestStreamErrorEmitsClosingImmediately(t *testing.T) {
	w := newWorld(t, lan, 12, nil)
	w.connect(t)
	c, err := w.S[0].m.Open(Init{Label: "err", Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.run(t, func() bool { return len(w.S[1].opened) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	r := w.S[1].opened[0]
	evs := w.S[1].m.Handle(sctp.Event{Kind: sctp.EventStreamError, Stream: uint16(r.ID()), Err: rtc.ErrTooLarge})
	if r.State() != Closing {
		t.Fatalf("state after EventStreamError = %v, want Closing", r.State())
	}
	gotClosing := false
	for _, ev := range evs {
		if ev.Kind == EventClosing && ev.Channel == r {
			gotClosing = true
		}
	}
	if !gotClosing {
		t.Fatalf("EventStreamError did not emit EventClosing: got %+v", evs)
	}
	_ = c
}

func TestRemoteOpenValidation(t *testing.T) {
	w := newWorld(t, lan, 10, nil)
	w.connect(t)
	srv := w.S[1].a
	// Wrong parity: the server opens an even id with a hand-made OPEN.
	c := &Channel{init: Init{Label: "evil", Ordered: true}}
	if err := srv.Send(4, PPIDDCEP, c.openMessage(), sctp.SendOptions{MaxRetransmits: -1}); err != nil {
		t.Fatal(err)
	}
	// Truncated OPEN and unknown channel type on odd ids.
	_ = srv.Send(5, PPIDDCEP, []byte{dcepOpen, 0, 0, 1, 0, 0, 0, 0, 0, 200, 0, 0}, sctp.SendOptions{MaxRetransmits: -1})
	_ = srv.Send(7, PPIDDCEP, []byte{dcepOpen, 0x55, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}, sctp.SendOptions{MaxRetransmits: -1})
	// Data on a stream with no channel, deprecated PPIDs.
	_ = srv.Send(9, PPIDString, []byte("orphan"), sctp.SendOptions{MaxRetransmits: -1})
	_ = srv.Send(9, PPIDBinaryPart, []byte("old"), sctp.SendOptions{MaxRetransmits: -1})
	_ = w.run(t, nil, 2*time.Second)
	if len(w.S[0].opened) != 0 || len(w.S[0].messages(nil)) != 0 {
		t.Fatalf("accepted %d channels, %d messages", len(w.S[0].opened), len(w.S[0].messages(nil)))
	}
}

func FuzzDCEP(f *testing.F) {
	c := &Channel{init: Init{Label: "chat", Protocol: "p", MaxRetransmits: u16(3)}}
	f.Add(c.openMessage())
	f.Add([]byte{dcepAck})
	f.Add([]byte{dcepOpen, 0x82, 1, 0, 0, 0, 0, 100, 0, 2, 0, 1, 'a', 'b', 'c'})
	f.Fuzz(func(t *testing.T, b []byte) {
		in, err := parseOpen(b)
		if err == nil {
			// Round trip.
			c := &Channel{init: in}
			in2, err := parseOpen(c.openMessage())
			if err != nil || in2.Label != in.Label || in2.Protocol != in.Protocol || in2.Ordered != in.Ordered {
				t.Fatalf("round trip: %v %+v %+v", err, in, in2)
			}
		}
		// Into a live manager as a remote OPEN on an odd id.
		w := newWorld(t, lan, 11, nil)
		w.connect(t)
		_ = w.S[1].a.Send(3, PPIDDCEP, append([]byte(nil), b...), sctp.SendOptions{MaxRetransmits: -1})
		_ = w.S[1].a.Send(3, PPIDString, []byte("x"), sctp.SendOptions{MaxRetransmits: -1})
		_ = w.run(t, nil, time.Second)
		if len(w.S[0].opened) > 1 {
			t.Fatal("more than one channel")
		}
	})
}
