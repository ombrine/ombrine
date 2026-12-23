package sctp

import (
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

// countMsgs counts EventMessage per stream at an endpoint.
func countMsgs(e *ep) map[uint16]int {
	m := map[uint16]int{}
	for _, ev := range e.events {
		if ev.Kind == EventMessage {
			m[ev.Stream]++
		}
	}
	return m
}

func TestPartialReliabilityMaxRetransmits0(t *testing.T) {
	for _, il := range []bool{false, true} {
		p := newPair(t, vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.1}, 21, func(side int, c *Config) { c.EnableInterleaving = il })
		p.connect(t)
		const n = 2000
		// Stream 1: unreliable unordered; stream 2: unreliable ordered;
		// stream 3: reliable ordered (must all arrive, in order).
		for i := 0; i < n; i++ {
			s := uint16(1 + i%3)
			o := SendOptions{MaxRetransmits: 0, Unordered: s == 1}
			if s == 3 {
				o.MaxRetransmits = -1
			}
			size := 100
			if i%50 == 0 {
				size = 5000 // fragmented: a lost fragment abandons the message
			}
			if err := p.A.a.Send(s, 53, payload(s, i, size), o); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.run(t, func() bool { return countMsgs(p.B)[3] == n/3 && p.A.a.snd.idle() }, 10*time.Minute); err != nil {
			t.Fatalf("il=%v: %v %v\n%s", il, err, countMsgs(p.B), p)
		}
		got := countMsgs(p.B)
		st := p.A.a.Stats()
		if got[1] >= n/3 || got[2] >= n/3 || got[1] < n/3*7/10 || got[2] < n/3*7/10 {
			t.Fatalf("il=%v: unreliable streams got %v of %d each", il, got, n/3)
		}
		if st.MessagesAbandoned == 0 || st.ForwardTSNSent == 0 {
			t.Fatalf("il=%v: %+v", il, st)
		}
		// Ordered unreliable stream: still in order.
		last := -1
		for _, ev := range p.B.messages() {
			if ev.Stream != 2 && ev.Stream != 3 {
				continue
			}
			i := int(binary.BigEndian.Uint32(ev.Data[2:]))
			if ev.Stream == 3 {
				continue
			}
			if i <= last {
				t.Fatalf("il=%v: ordered unreliable out of order: %d after %d", il, i, last)
			}
			last = i
		}
		// Receiver state drained: nothing left in reassembly.
		if b := p.B.a.rcv.bytes; b != 0 {
			t.Fatalf("il=%v: receiver still holds %d bytes", il, b)
		}
		t.Logf("il=%v: got %v of %d each; abandoned %d, forward-tsn %d, rtx %d", il, got, n/3, st.MessagesAbandoned, st.ForwardTSNSent, st.ChunksRetransmitted)
	}
}

func TestPartialReliabilityLifetime(t *testing.T) {
	// A 100 kb/s link with a 300 ms lifetime: most messages expire in the
	// send queue (never sent) or in flight.
	p := newPair(t, vnet.LinkConfig{Delay: 50 * time.Millisecond, BandwidthBps: 100_000, QueueBytes: 16 << 10}, 22, nil)
	p.connect(t)
	const n = 500
	for i := 0; i < n; i++ {
		if err := p.A.a.Send(1, 53, payload(1, i, 1000), SendOptions{Lifetime: 300 * time.Millisecond, MaxRetransmits: -1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.run(t, func() bool { return p.A.a.snd.idle() }, 5*time.Minute); err != nil {
		t.Fatalf("%v\n%s", err, p)
	}
	got := countMsgs(p.B)[1]
	if got == 0 || got > 100 {
		t.Fatalf("got %d messages", got)
	}
	if p.A.a.Stats().MessagesAbandoned+uint64(got) != n {
		t.Fatalf("abandoned %d + got %d != %d", p.A.a.Stats().MessagesAbandoned, got, n)
	}
}

func TestStreamReset(t *testing.T) {
	for _, il := range []bool{false, true} {
		p := newPair(t, vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: 0.05}, 23, func(side int, c *Config) { c.EnableInterleaving = il })
		p.connect(t)
		for i := 0; i < 20; i++ {
			_ = p.A.a.Send(4, 51, payload(4, i, 3000), SendOptions{MaxRetransmits: -1})
		}
		if err := p.A.a.ResetStreams(4); err != nil {
			t.Fatal(err)
		}
		if err := p.A.a.Send(4, 51, []byte("late"), SendOptions{}); !errors.Is(err, rtc.ErrClosed) {
			t.Fatalf("send while resetting: %v", err)
		}
		if err := p.run(t, func() bool { return p.A.count(EventOutgoingStreamsReset) == 1 }, time.Minute); err != nil {
			t.Fatalf("%v\n%s", err, p)
		}
		// The queued messages arrived before the reset.
		if got := countMsgs(p.B)[4]; got != 20 {
			t.Fatalf("got %d before reset", got)
		}
		var resetAt int
		for i, ev := range p.B.events {
			if ev.Kind == EventStreamsReset {
				if !slices.Equal(ev.Streams, []uint16{4}) {
					t.Fatalf("reset streams %v", ev.Streams)
				}
				resetAt = i
			}
		}
		if resetAt == 0 {
			t.Fatal("peer saw no reset")
		}
		// The stream works again with SSN/MID restarting at 0.
		if st := p.A.a.snd.streams[4]; st.nextSSN != 0 || st.nextMID != 0 {
			t.Fatal("sequence not reset")
		}
		for i := 0; i < 5; i++ {
			if err := p.A.a.Send(4, 51, payload(4, 100+i, 2000), SendOptions{MaxRetransmits: -1}); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.run(t, func() bool { return countMsgs(p.B)[4] == 25 }, time.Minute); err != nil {
			t.Fatalf("after reset: %v (%d)", err, countMsgs(p.B)[4])
		}
		// Reset in the other direction too (as data channel close does).
		if err := p.B.a.ResetStreams(4); err != nil {
			t.Fatal(err)
		}
		if err := p.run(t, func() bool { return p.B.count(EventOutgoingStreamsReset) == 1 && p.A.count(EventStreamsReset) == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStreamResetDeferred makes the reset request overtake data: the peer
// must hold the request (in progress) until the data arrived, and must
// not deliver the post-reset messages (SSN 0 again) too early.
func TestStreamResetDeferred(t *testing.T) {
	for _, il := range []bool{false, true} {
		p := newPair(t, vnet.LinkConfig{Delay: 10 * time.Millisecond}, 24, func(side int, c *Config) { c.EnableInterleaving = il })
		p.connect(t)
		dropData := true
		p.filter = func(from int, b []byte) []byte {
			// Drop A's DATA packets once while letting RE-CONFIG through.
			if from == 0 && dropData && len(b) > 12 && (b[12] == ctData || b[12] == ctIData) {
				return nil
			}
			return b
		}
		for i := 0; i < 3; i++ {
			_ = p.A.a.Send(6, 51, payload(6, i, 500), SendOptions{MaxRetransmits: -1})
		}
		_ = p.A.a.ResetStreams(6)
		// Run until the request was answered "in progress".
		if err := p.run(t, func() bool { return p.B.a.rc.deferred != nil }, 5*time.Second); err != nil {
			t.Fatalf("no deferred reset: %v", err)
		}
		dropData = false
		if err := p.run(t, func() bool { return p.A.count(EventOutgoingStreamsReset) == 1 }, time.Minute); err != nil {
			t.Fatalf("%v\n%s", err, p)
		}
		// Now post-reset data on the same stream.
		for i := 0; i < 3; i++ {
			_ = p.A.a.Send(6, 51, payload(6, 10+i, 500), SendOptions{MaxRetransmits: -1})
		}
		if err := p.run(t, func() bool { return countMsgs(p.B)[6] == 6 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		var order []int
		reset := -1
		for _, ev := range p.B.events {
			switch ev.Kind {
			case EventMessage:
				order = append(order, int(binary.BigEndian.Uint32(ev.Data[2:])))
			case EventStreamsReset:
				reset = len(order)
			}
		}
		if !slices.Equal(order, []int{0, 1, 2, 10, 11, 12}) || reset != 3 {
			t.Fatalf("il=%v: order %v, reset after %d", il, order, reset)
		}
	}
}

func TestOversizeInbound(t *testing.T) {
	for _, il := range []bool{false, true} {
		p := newPair(t, lan, 25, func(side int, c *Config) {
			c.EnableInterleaving = il
			c.MaxMessageSize = 1 << 20 // A believes B takes 1 MiB
			c.Limits.MaxMessageSize = 64 << 10
		})
		p.connect(t)
		_ = p.A.a.Send(2, 53, payload(2, 0, 100<<10), SendOptions{MaxRetransmits: -1})
		_ = p.A.a.Send(3, 53, payload(3, 0, 1000), SendOptions{MaxRetransmits: -1})
		if err := p.run(t, func() bool { return p.B.count(EventStreamError) == 1 && countMsgs(p.B)[3] == 1 && p.A.a.snd.idle() }, time.Minute); err != nil {
			t.Fatalf("%v\n%s", err, p)
		}
		var e Event
		for _, ev := range p.B.events {
			if ev.Kind == EventStreamError {
				e = ev
			}
		}
		if e.Stream != 2 || !errors.Is(e.Err, rtc.ErrTooLarge) || countMsgs(p.B)[2] != 0 {
			t.Fatalf("il=%v: event %+v", il, e)
		}
		if p.B.a.rcv.bytes != 0 {
			t.Fatalf("il=%v: %d bytes held", il, p.B.a.rcv.bytes)
		}
		// Later data on stream 2 is discarded until the peer resets it.
		_ = p.A.a.Send(2, 53, payload(2, 1, 100), SendOptions{MaxRetransmits: -1})
		_ = p.A.a.ResetStreams(2)
		if err := p.run(t, func() bool { return p.A.count(EventOutgoingStreamsReset) == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		_ = p.A.a.Send(2, 53, payload(2, 2, 100), SendOptions{MaxRetransmits: -1})
		if err := p.run(t, func() bool { return countMsgs(p.B)[2] == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
}

func TestT3BackoffAbort(t *testing.T) {
	p := newPair(t, lan, 26, func(side int, c *Config) { c.HeartbeatInterval = -1 })
	p.connect(t)
	p.link.SetConfig(vnet.LinkConfig{Loss: 1})
	var died time.Time
	var err error
	p.A.onEvent = func(ev Event) {
		if ev.Kind == EventClosed {
			died, err = p.clk.Now(), ev.Err
		}
	}
	start := p.clk.Now()
	_ = p.A.a.Send(0, 51, []byte("hello"), SendOptions{MaxRetransmits: -1})
	_ = p.run(t, func() bool { return !died.IsZero() }, time.Hour)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err %v", err)
	}
	// RTO after the handshake is about 220 ms (minimum); 11 timeouts with
	// doubling: 0.22 * (2^11 - 1) ~ 450 s, capped at 60 s per step.
	el := died.Sub(start)
	if el < 100*time.Second || el > 600*time.Second {
		t.Fatalf("aborted after %v", el)
	}
	if st := p.A.a.Stats(); st.T3Expiries != 11 {
		t.Fatalf("T3 expiries %d", st.T3Expiries)
	}
}

func TestUnlimitedRetransmissions(t *testing.T) {
	p := newPair(t, lan, 27, func(side int, c *Config) { c.MaxRetransmissions = -1; c.HeartbeatInterval = -1 })
	p.connect(t)
	p.link.SetConfig(vnet.LinkConfig{Loss: 1})
	_ = p.A.a.Send(0, 51, []byte("hello"), SendOptions{MaxRetransmits: -1})
	_ = p.run(t, nil, 2*time.Hour)
	if p.A.count(EventClosed) != 0 {
		t.Fatal("aborted with unlimited retransmissions")
	}
	p.link.SetConfig(lan)
	if err := p.run(t, func() bool { return countMsgs(p.B)[0] == 1 }, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestRestartRefused(t *testing.T) {
	p := newPair(t, lan, 28, nil)
	p.connect(t)
	// A fresh association with B's ports and a new tag tries to restart A.
	c := New(Config{Rand: newRand(999)})
	c.Connect(p.clk.Now())
	out, _ := c.Poll(p.clk.Now())
	_ = p.run(t, nil, time.Second)          // settle (delayed SACKs)
	p.A.a.HandlePacket(p.clk.Now(), out[0]) // INIT
	if p.A.a.Stats().RestartsRefused != 1 {
		t.Fatal("INIT on an established association not refused")
	}
	if o, _ := p.A.a.Poll(p.clk.Now()); len(o) != 0 {
		t.Fatalf("answered a restart INIT with %d packets", len(o))
	}
	// A forged COOKIE ECHO (wrong HMAC) is discarded too.
	bad := p.B.a.makeCookie(p.clk.Now(), &initChunk{initiateTag: 77, numOut: 1, numIn: 1})
	w := newPacketWriter(5000, 5000, p.A.a.myTag, 128)
	off := w.beginChunk(ctCookieEcho, 0)
	w.bytes(bad)
	w.endChunk(off)
	p.A.a.HandlePacket(p.clk.Now(), w.finish(false))
	if !p.A.a.Connected() || p.A.a.peerTag != p.B.a.myTag {
		t.Fatal("association disturbed")
	}
	// The association still works.
	_ = p.A.a.Send(1, 51, payload(1, 0, 100), SendOptions{MaxRetransmits: -1})
	if err := p.run(t, func() bool { return countMsgs(p.B)[1] == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownGraceful(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: 0.1}, 29, nil)
	p.connect(t)
	for i := 0; i < 50; i++ {
		_ = p.A.a.Send(1, 51, payload(1, i, 2000), SendOptions{MaxRetransmits: -1})
	}
	p.A.a.Shutdown()
	if err := p.A.a.Send(1, 51, []byte{1}, SendOptions{}); !errors.Is(err, rtc.ErrClosed) {
		t.Fatalf("send during shutdown: %v", err)
	}
	if err := p.run(t, func() bool { return p.A.count(EventClosed) == 1 && p.B.count(EventClosed) == 1 }, 5*time.Minute); err != nil {
		t.Fatalf("%v A %s B %s", err, p.A.a.State(), p.B.a.State())
	}
	if countMsgs(p.B)[1] != 50 {
		t.Fatalf("delivered %d of 50 before shutdown", countMsgs(p.B)[1])
	}
	for _, e := range []*ep{p.A, p.B} {
		if ev := e.events[len(e.events)-1]; ev.Kind != EventClosed || ev.Err != nil {
			t.Fatalf("%s: %+v", e.name, ev)
		}
	}
}

func TestAbortByPeer(t *testing.T) {
	p := newPair(t, lan, 30, nil)
	p.connect(t)
	p.A.a.Close()
	if err := p.run(t, func() bool { return p.B.count(EventClosed) == 1 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	ev := p.B.events[len(p.B.events)-1]
	if !errors.Is(ev.Err, ErrAborted) {
		t.Fatalf("B closed with %v", ev.Err)
	}
	if p.A.events[len(p.A.events)-1].Err != nil {
		t.Fatal("local close reported an error")
	}
}

func TestZeroChecksum(t *testing.T) {
	for _, off := range []bool{false, true} {
		p := newPair(t, lan, 31, func(side int, c *Config) { c.NoZeroChecksum = off && side == 1 })
		var zero, crc int
		p.filter = func(from int, b []byte) []byte {
			if from == 0 && b[12] == ctData {
				if binary.LittleEndian.Uint32(b[8:]) == 0 {
					zero++
				} else {
					crc++
				}
			}
			return b
		}
		p.connect(t)
		_ = p.A.a.Send(1, 51, payload(1, 0, 100), SendOptions{})
		if err := p.run(t, func() bool { return countMsgs(p.B)[1] == 1 }, time.Minute); err != nil {
			t.Fatal(err)
		}
		if off && (zero != 0 || crc != 1) || !off && (zero != 1 || crc != 0) {
			t.Fatalf("off=%v: zero %d crc %d", off, zero, crc)
		}
	}
	// A corrupted packet with a CRC is dropped; one with checksum 0 is
	// accepted only when we offered zero checksums.
	p := newPair(t, lan, 32, func(side int, c *Config) { c.NoZeroChecksum = true })
	p.connect(t)
	w := newPacketWriter(5000, 5000, p.A.a.myTag, 64)
	o := w.beginChunk(ctHeartbeat, 0)
	w.param(ptHeartbeatInfo, []byte{1, 2, 3, 4})
	w.endChunk(o)
	pkt := w.finish(true)
	p.A.a.HandlePacket(p.clk.Now(), pkt)
	if p.A.a.Stats().BadPackets != 1 {
		t.Fatal("zero checksum accepted without offering it")
	}
}

func TestManyStreams(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Delay: 5 * time.Millisecond, Loss: 0.01}, 33, nil)
	p.connect(t)
	for s := 0; s < 1024; s++ {
		if err := p.A.a.Send(uint16(s), 51, payload(uint16(s), 0, 300), SendOptions{MaxRetransmits: -1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.A.a.Send(1024, 51, []byte{1}, SendOptions{}); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("stream 1024: %v", err)
	}
	if err := p.run(t, func() bool { return len(countMsgs(p.B)) == 1024 }, time.Minute); err != nil {
		t.Fatal(err)
	}
	ids := make([]uint16, 1024)
	for i := range ids {
		ids[i] = uint16(i)
	}
	if err := p.A.a.ResetStreams(ids...); err != nil {
		t.Fatal(err)
	}
	n := 0
	p.A.onEvent = func(ev Event) {
		if ev.Kind == EventOutgoingStreamsReset {
			n += len(ev.Streams)
		}
	}
	if err := p.run(t, func() bool { return n == 1024 }, time.Minute); err != nil {
		t.Fatalf("%d streams reset: %v", n, err)
	}
}

func TestHeartbeat(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Delay: 40 * time.Millisecond}, 34, func(side int, c *Config) { c.HeartbeatInterval = 5 * time.Second })
	p.connect(t)
	_ = p.run(t, nil, time.Minute)
	if s := p.A.a.Stats().SRTT; s < 75*time.Millisecond || s > 90*time.Millisecond {
		t.Fatalf("srtt from heartbeats %v", s)
	}
	// A peer that stops answering heartbeats is declared dead.
	p.link.SetConfig(vnet.LinkConfig{Loss: 1})
	_ = p.run(t, func() bool { return p.A.count(EventClosed) == 1 }, time.Hour)
	if p.A.count(EventClosed) != 1 {
		t.Fatal("silent peer not detected")
	}
}

// TestSlowReader: the owner drains one event per call; the receive window
// back-pressures the sender and nothing is lost or over the caps.
func TestSlowReader(t *testing.T) {
	p := newPair(t, vnet.LinkConfig{Delay: 5 * time.Millisecond}, 35, nil)
	p.B.maxEv = 1
	p.connect(t)
	const n = 200
	for i := 0; i < n; i++ {
		if err := p.A.a.Send(1, 53, payload(1, i, 60000), SendOptions{MaxRetransmits: -1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.run(t, func() bool { return countMsgs(p.B)[1] == n }, 10*time.Minute); err != nil {
		t.Fatalf("%v: %d\n%s", err, countMsgs(p.B)[1], p)
	}
	if d := p.B.a.Stats().DroppedChunks; d > 0 {
		t.Logf("dropped %d chunks (window probes)", d)
	}
}
