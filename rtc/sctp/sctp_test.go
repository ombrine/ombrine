package sctp

import (
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

var lan = vnet.LinkConfig{Delay: 10 * time.Millisecond}

func TestHandshakeSimultaneous(t *testing.T) {
	p := newPair(t, lan, 1, nil)
	p.connect(t)
	if p.A.count(EventConnected) != 1 || p.B.count(EventConnected) != 1 {
		t.Fatalf("connected events: %d %d", p.A.count(EventConnected), p.B.count(EventConnected))
	}
	if p.A.a.peerTag != p.B.a.myTag || p.B.a.peerTag != p.A.a.myTag {
		t.Fatal("tags do not match")
	}
	if !p.A.a.Stats().ZeroChecksum || p.A.a.Stats().Interleaving {
		t.Fatalf("negotiation: %+v", p.A.a.Stats())
	}
	o, i := p.A.a.Streams()
	if o != 1024 || i != 1024 {
		t.Fatalf("streams %d/%d", o, i)
	}
}

func TestHandshakeOneSided(t *testing.T) {
	p := newPair(t, lan, 2, nil)
	p.A.a.Connect(p.clk.Now())
	if err := p.run(t, func() bool { return p.A.a.Connected() && p.B.a.Connected() }, time.Minute); err != nil {
		t.Fatal(err)
	}
	// A late Connect on the passive side is a no-op.
	p.B.a.Connect(p.clk.Now())
	if !p.B.a.Connected() {
		t.Fatal("Connect broke the association")
	}
}

func TestHandshakeImpaired(t *testing.T) {
	for seed := uint64(1); seed <= 40; seed++ {
		link := vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 15 * time.Millisecond, Loss: 0.3, Duplicate: 0.2, Reorder: 0.2}
		p := newPair(t, link, seed, func(side int, c *Config) { c.MaxInitRetransmits = -1 })
		p.connect(t)
		if p.A.count(EventConnected) != 1 || p.B.count(EventConnected) != 1 {
			t.Fatalf("seed %d: connected events: %d %d", seed, p.A.count(EventConnected), p.B.count(EventConnected))
		}
		// A has to agree with B on everything.
		if p.A.a.peerTag != p.B.a.myTag || p.B.a.peerTag != p.A.a.myTag ||
			p.A.a.rcv.cum != p.B.a.myInitialTSN-1 && p.B.a.snd.nextTSN == p.B.a.myInitialTSN {
			t.Fatalf("seed %d: inconsistent state", seed)
		}
	}
}

func TestHandshakeTimeout(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Loss: 1}, 3, nil)
	start := p.clk.Now()
	var died time.Time
	p.A.keep = true
	p.A.onEvent = func(ev Event) {
		if ev.Kind == EventClosed {
			died = p.clk.Now()
		}
	}
	p.A.a.Connect(start)
	_ = p.run(t, func() bool { return !died.IsZero() }, 30*time.Minute)
	evs := p.A.events
	if len(evs) == 0 || evs[len(evs)-1].Kind != EventClosed || !errors.Is(evs[len(evs)-1].Err, ErrTimeout) {
		t.Fatalf("events %+v", evs)
	}
	// 8 retransmissions with exponential back-off from 500 ms: 0.5+1+2+...+64 s.
	el := died.Sub(start)
	if el < 100*time.Second || el > 300*time.Second {
		t.Fatalf("gave up after %v", el)
	}
}

type msgSpec struct {
	stream    uint16
	size      int
	unordered bool
}

// transfer sends msgs from A to B (feeding the queue as it drains) and
// checks that each arrives intact and, for ordered streams, in order.
func transfer(t *testing.T, p *pair, msgs []msgSpec, limit time.Duration) {
	t.Helper()
	next := 0
	idx := map[uint16]int{}  // per-stream send index
	sent := map[[2]int]int{} // (stream, index) -> position in msgs
	p.A.onPoll = func(now time.Time) {
		for next < len(msgs) {
			m := msgs[next]
			i := idx[m.stream]
			err := p.A.a.Send(m.stream, 53, payload(m.stream, i, m.size), SendOptions{Unordered: m.unordered, MaxRetransmits: -1})
			if errors.Is(err, ErrWouldBlock) {
				return
			}
			if err != nil {
				t.Fatalf("send %d: %v", next, err)
			}
			sent[[2]int{int(m.stream), i}] = next
			idx[m.stream] = i + 1
			next++
		}
	}
	got := 0
	lastOrdered := map[uint16]int{}
	seen := map[[2]int]bool{}
	p.B.onEvent = func(ev Event) {
		if ev.Kind != EventMessage {
			return
		}
		if len(ev.Data) < 8 {
			t.Fatalf("short message %d", len(ev.Data))
		}
		s := uint16(ev.Data[0])<<8 | uint16(ev.Data[1])
		i := int(uint32(ev.Data[2])<<24 | uint32(ev.Data[3])<<16 | uint32(ev.Data[4])<<8 | uint32(ev.Data[5]))
		if s != ev.Stream {
			t.Fatalf("message for stream %d arrived on %d", s, ev.Stream)
		}
		k := [2]int{int(s), i}
		if seen[k] {
			t.Fatalf("stream %d message %d delivered twice", s, i)
		}
		seen[k] = true
		pos, ok := sent[k]
		if !ok {
			t.Fatalf("unknown message %v", k)
		}
		if len(ev.Data) != msgs[pos].size {
			t.Fatalf("stream %d message %d: %d bytes, want %d", s, i, len(ev.Data), msgs[pos].size)
		}
		checkPayload(t, ev, s, i)
		if !msgs[pos].unordered {
			if last, ok := lastOrdered[s]; ok && i <= last {
				t.Fatalf("stream %d: message %d after %d", s, i, last)
			}
			lastOrdered[s] = i
		}
		got++
	}
	if err := p.run(t, func() bool { return got == len(msgs) }, limit); err != nil {
		t.Fatalf("got %d of %d: %v\n%s", got, len(msgs), err, p)
	}
}

func mixedMessages(seed uint64, n int, streams int, maxSize int, unorderedFrac float64) []msgSpec {
	r := rand.New(rand.NewPCG(seed, 5))
	msgs := make([]msgSpec, n)
	for i := range msgs {
		size := 8 + r.IntN(1400)
		if r.IntN(10) == 0 {
			size = 8 + r.IntN(maxSize-8)
		}
		s := uint16(r.IntN(streams))
		// A stream is either ordered or unordered (as data channels are).
		msgs[i] = msgSpec{stream: s, size: size, unordered: float64(s)/float64(streams) < unorderedFrac}
	}
	return msgs
}

func TestTransferImpaired(t *testing.T) {
	cases := []struct {
		name string
		link vnet.LinkConfig
	}{
		{"clean", vnet.LinkConfig{Delay: 10 * time.Millisecond}},
		{"loss2", vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.02}},
		{"loss10", vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.10}},
		{"reorder-dup", vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 20 * time.Millisecond, Reorder: 0.2, Duplicate: 0.1}},
		{"everything", vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 10 * time.Millisecond, Loss: 0.05, Reorder: 0.1, Duplicate: 0.05,
			BandwidthBps: 20_000_000, QueueBytes: 128 << 10}},
	}
	for _, tc := range cases {
		for _, il := range []bool{false, true} {
			name := tc.name
			if il {
				name += "-idata"
			}
			t.Run(name, func(t *testing.T) {
				p := newPair(t, tc.link, 7, func(side int, c *Config) { c.EnableInterleaving = il; c.MaxRetransmissions = -1 })
				p.connect(t)
				if p.A.a.useIData != il {
					t.Fatal("interleaving not negotiated as configured")
				}
				msgs := mixedMessages(11, 1500, 8, 262144, 0.25)
				start := p.clk.Now()
				transfer(t, p, msgs, 30*time.Minute)
				st := p.A.a.Stats()
				t.Logf("%v virtual; A: rtx %d fast %d T3 %d cwnd %d srtt %v; B dup %d dropped %d",
					p.clk.Now().Sub(start), st.ChunksRetransmitted, st.FastRetransmits, st.T3Expiries, st.Cwnd, st.SRTT,
					p.B.a.Stats().DuplicateTSNs, p.B.a.Stats().DroppedChunks)
			})
		}
	}
}

func TestBidirectional(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Delay: 15 * time.Millisecond, Loss: 0.05, Duplicate: 0.05}, 9, nil)
	p.connect(t)
	const n = 300
	gotA, gotB := 0, 0
	for i := 0; i < n; i++ {
		if err := p.A.a.Send(uint16(i%4), 51, payload(uint16(i%4), i, 1+i*37%5000), SendOptions{MaxRetransmits: -1}); err != nil {
			t.Fatal(err)
		}
		if err := p.B.a.Send(uint16(i%3), 51, payload(uint16(i%3), i, 1+i*53%7000), SendOptions{MaxRetransmits: -1}); err != nil {
			t.Fatal(err)
		}
	}
	p.A.onEvent = func(ev Event) {
		if ev.Kind == EventMessage {
			gotA++
		}
	}
	p.B.onEvent = func(ev Event) {
		if ev.Kind == EventMessage {
			gotB++
		}
	}
	if err := p.run(t, func() bool { return gotA == n && gotB == n }, 10*time.Minute); err != nil {
		t.Fatalf("A got %d, B got %d: %v", gotA, gotB, err)
	}
}

func TestSendErrors(t *testing.T) {
	p := newPair(t, lan, 4, func(side int, c *Config) {
		c.MaxMessageSize = 1000
		c.Limits.MaxSendBuffered = 10000
	})
	a := p.A.a
	if err := a.Send(0, 51, nil, SendOptions{}); !errors.Is(err, rtc.ErrCorrupt) {
		t.Fatalf("empty: %v", err)
	}
	if err := a.Send(0, 51, make([]byte, 1001), SendOptions{}); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if err := a.Send(5000, 51, []byte{1}, SendOptions{}); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("stream range: %v", err)
	}
	for i := 0; i < 10; i++ {
		if err := a.Send(0, 51, make([]byte, 1000), SendOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Send(0, 51, []byte{1}, SendOptions{}); !errors.Is(err, ErrWouldBlock) {
		t.Fatalf("over buffer: %v", err)
	}
	if a.BufferedAmount(0) != 10000 {
		t.Fatalf("buffered %d", a.BufferedAmount(0))
	}
	if err := a.Send(1, 51, []byte{1}, SendOptions{}); err != nil {
		t.Fatalf("other stream: %v", err)
	}
	a.SetBufferedAmountLowThreshold(0, 5000)
	p.connect(t)
	if err := p.run(t, func() bool { return a.BufferedAmount(0) == 0 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	if p.A.count(EventBufferedAmountLow) != 2 { // stream 0 crossing 5000, stream 1 reaching 0
		t.Fatalf("low events %d", p.A.count(EventBufferedAmountLow))
	}
	a.Close()
	if err := a.Send(0, 51, []byte{1}, SendOptions{}); !errors.Is(err, rtc.ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
}
