package pctest

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc/pc"
)

func TestPipeDelayAndOrder(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	p := NewPipe(clk, vnet.LinkConfig{Delay: 30 * time.Millisecond}, 1)
	start := clk.Now()
	for i := 0; i < 5; i++ {
		if err := p.A.Send([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(29 * time.Millisecond)
	if n := p.B.Pending(); n != 0 {
		t.Fatalf("delivered early: %d", n)
	}
	clk.AdvanceTo(start.Add(30 * time.Millisecond))
	for i := 0; i < 5; i++ {
		d, ok := p.B.Recv()
		if !ok || d[0] != byte(i) {
			t.Fatalf("packet %d: %v %v", i, d, ok)
		}
	}
	if _, ok := p.A.Recv(); ok {
		t.Fatal("A received its own packet")
	}
}

func TestPipeCopiesAndClose(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	p := NewPipe(clk, vnet.LinkConfig{Delay: time.Millisecond}, 1)
	buf := []byte{1, 2, 3}
	_ = p.A.Send(buf)
	buf[0] = 9
	clk.Advance(time.Millisecond)
	d, _ := p.B.Recv()
	if d[0] != 1 {
		t.Fatal("Send did not copy")
	}
	_ = p.A.Send([]byte{4})
	p.B.Close()
	clk.Advance(time.Millisecond)
	if p.B.Pending() != 0 {
		t.Fatal("closed End queued a packet")
	}
	p.A.Close()
	if err := p.A.Send([]byte{1}); err == nil {
		t.Fatal("Send after Close succeeded")
	}
}

func TestPipeQueueBound(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	p := NewPipe(clk, vnet.LinkConfig{}, 1)
	for i := 0; i < MaxQueue+10; i++ {
		_ = p.A.Send([]byte{0})
	}
	clk.Advance(time.Millisecond)
	if p.B.Pending() != MaxQueue || p.B.Dropped() != 10 {
		t.Fatalf("pending %d dropped %d", p.B.Pending(), p.B.Dropped())
	}
}

// arq is a toy reliable sender/receiver: the sender sends messages 0..n-1
// one at a time and retransmits after rto until acknowledged.
type arq struct {
	sender    bool
	n, next   int
	rto       time.Duration
	deadline  time.Time
	sendNow   bool
	got       map[int]bool
	acks      []int
	sentCount int
}

func (e *arq) HandlePacket(now time.Time, b []byte) {
	if len(b) != 5 {
		return
	}
	v := int(binary.BigEndian.Uint32(b[1:]))
	if e.sender {
		if b[0] == 'A' && v == e.next {
			e.next++
			e.sendNow = true
		}
		return
	}
	if b[0] == 'D' {
		e.got[v] = true
		e.acks = append(e.acks, v)
	}
}

func (e *arq) Poll(now time.Time) ([][]byte, time.Time) {
	if !e.sender {
		var out [][]byte
		for _, v := range e.acks {
			b := make([]byte, 5)
			b[0] = 'A'
			binary.BigEndian.PutUint32(b[1:], uint32(v))
			out = append(out, b)
		}
		e.acks = nil
		return out, time.Time{}
	}
	if e.next >= e.n {
		return nil, time.Time{}
	}
	if e.sendNow || e.deadline.IsZero() || !now.Before(e.deadline) {
		e.sendNow = false
		e.deadline = now.Add(e.rto)
		e.sentCount++
		b := make([]byte, 5)
		b[0] = 'D'
		binary.BigEndian.PutUint32(b[1:], uint32(e.next))
		return [][]byte{b}, e.deadline
	}
	return nil, e.deadline
}

func TestRunReliableUnderLoss(t *testing.T) {
	for _, loss := range []float64{0, 0.02, 0.10, 0.30} {
		clk := vnet.NewClock(time.Time{})
		p := NewPipe(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 5 * time.Millisecond, Loss: loss, Duplicate: 0.01}, 7)
		s := &arq{sender: true, n: 200, rto: 100 * time.Millisecond}
		r := &arq{got: map[int]bool{}}
		start := clk.Now()
		err := Run(clk, p, s, r, func() bool { return s.next >= s.n }, 10*time.Minute)
		if err != nil {
			t.Fatalf("loss %v: %v", loss, err)
		}
		if len(r.got) != 200 {
			t.Fatalf("loss %v: got %d", loss, len(r.got))
		}
		el := clk.Now().Sub(start)
		// 200 round trips of >= 40 ms each.
		if el < 200*40*time.Millisecond {
			t.Fatalf("loss %v: finished impossibly fast: %v", loss, el)
		}
		t.Logf("loss %.0f%%: %v virtual, %d transmissions", loss*100, el, s.sentCount)
	}
}

func TestRunDeterministic(t *testing.T) {
	run := func() (time.Duration, int) {
		clk := vnet.NewClock(time.Time{})
		p := NewPipe(clk, vnet.LinkConfig{Delay: 10 * time.Millisecond, Jitter: 10 * time.Millisecond, Loss: 0.2}, 42)
		s := &arq{sender: true, n: 100, rto: 50 * time.Millisecond}
		r := &arq{got: map[int]bool{}}
		start := clk.Now()
		if err := Run(clk, p, s, r, func() bool { return s.next >= s.n }, time.Hour); err != nil {
			t.Fatal(err)
		}
		return clk.Now().Sub(start), s.sentCount
	}
	d1, n1 := run()
	d2, n2 := run()
	if d1 != d2 || n1 != n2 {
		t.Fatalf("not deterministic: %v/%d vs %v/%d", d1, n1, d2, n2)
	}
}

func TestRunTimeout(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	p := NewPipe(clk, vnet.LinkConfig{Loss: 1}, 1)
	s := &arq{sender: true, n: 1, rto: 100 * time.Millisecond}
	r := &arq{got: map[int]bool{}}
	start := clk.Now()
	err := Run(clk, p, s, r, func() bool { return s.next >= s.n }, 5*time.Second)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if got := clk.Now().Sub(start); got != 5*time.Second {
		t.Fatalf("stopped at %v", got)
	}
	if s.sentCount < 45 || s.sentCount > 55 {
		t.Fatalf("retransmissions %d, want about 50", s.sentCount)
	}
}

type chatty struct{}

func (chatty) HandlePacket(time.Time, []byte) {}
func (chatty) Poll(now time.Time) ([][]byte, time.Time) {
	return [][]byte{{1}}, time.Time{}
}

func TestRunLivelock(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	p := NewPipe(clk, vnet.LinkConfig{}, 1)
	err := Run(clk, p, chatty{}, Funcs{}, nil, time.Second)
	if err == nil || errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want livelock", err)
	}
}

func TestTransportDemux(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	a, b, p := NewTransportPair(clk, vnet.LinkConfig{Delay: 5 * time.Millisecond}, 3)
	var rtp, rtcp, sctp [][]byte
	var states []pc.TransportState
	b.SetHandler(pc.TransportHandler{
		RTP:         func(x []byte) { rtp = append(rtp, append([]byte(nil), x...)) },
		RTCP:        func(x []byte) { rtcp = append(rtcp, append([]byte(nil), x...)) },
		SCTP:        func(x []byte) { sctp = append(sctp, append([]byte(nil), x...)) },
		StateChange: func(s pc.TransportState) { states = append(states, s) },
	})
	if a.State() != pc.TransportConnected {
		t.Fatal("not connected")
	}
	_ = a.WriteRTP([]byte{0x80, 1})
	_ = a.WriteRTCP([]byte{0x80, 200})
	_ = a.WriteSCTP([]byte{0x13, 0x88})
	_ = p.A.Send([]byte{99, 1}) // garbage tag
	_ = p.A.Send(nil)           // empty datagram
	clk.Advance(5 * time.Millisecond)
	if len(rtp) != 1 || rtp[0][1] != 1 || len(rtcp) != 1 || rtcp[0][1] != 200 || len(sctp) != 1 || sctp[0][1] != 0x88 {
		t.Fatalf("demux: rtp %v rtcp %v sctp %v", rtp, rtcp, sctp)
	}
	if b.Unknown() != 2 {
		t.Fatalf("unknown = %d", b.Unknown())
	}
	b.SetState(pc.TransportDisconnected)
	_ = a.WriteRTP([]byte{0x80, 2})
	clk.Advance(5 * time.Millisecond)
	if len(rtp) != 1 {
		t.Fatal("delivered while disconnected")
	}
	_ = a.Close()
	if err := a.WriteRTP([]byte{1}); err == nil {
		t.Fatal("write after close")
	}
	if len(states) != 1 || states[0] != pc.TransportDisconnected {
		t.Fatalf("states %v", states)
	}
}

func TestTransportRTPOverLossyLink(t *testing.T) {
	clk := vnet.NewClock(time.Time{})
	a, b, p := NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: 0.1, BandwidthBps: 2_000_000, QueueBytes: 32 << 10}, 9)
	got := 0
	b.SetHandler(pc.TransportHandler{RTP: func([]byte) { got++ }})
	pkt := make([]byte, 1200)
	// 1000 packets at 1 ms spacing = 9.6 Mb/s offered into a 2 Mb/s link.
	for i := 0; i < 1000; i++ {
		_ = a.WriteRTP(pkt)
		clk.Advance(time.Millisecond)
	}
	clk.Advance(time.Second)
	st := p.A.Stats()
	if st.QueueDropped == 0 || st.Lost == 0 || got == 0 || got >= 1000 {
		t.Fatalf("got %d, stats %+v", got, st)
	}
	if uint64(got) != st.Delivered {
		t.Fatalf("got %d, delivered %d", got, st.Delivered)
	}
}
