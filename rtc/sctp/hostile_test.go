package sctp

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

// forge builds a packet from B's side of p to A (valid tag, zero
// checksum, which A accepts since it offered RFC 9653).
type forge struct {
	p *pair
	w *packetWriter
}

func (p *pair) forge() *forge {
	return &forge{p: p, w: newPacketWriter(5000, 5000, p.A.a.myTag, 65536)}
}

func (f *forge) data(tsn uint32, stream, ssn uint16, flags uint8, n int) *forge {
	off := f.w.beginChunk(ctData, flags)
	f.w.u32(tsn)
	f.w.u16(stream)
	f.w.u16(ssn)
	f.w.u32(53)
	f.w.bytes(make([]byte, n))
	f.w.endChunk(off)
	return f
}

func (f *forge) raw(typ, flags uint8, v []byte) *forge {
	off := f.w.beginChunk(typ, flags)
	f.w.bytes(v)
	f.w.endChunk(off)
	return f
}

// send delivers the packet to A and lets A answer (answers are dropped).
func (f *forge) send() {
	a := f.p.A
	a.HandlePacket(f.p.clk.Now(), f.w.finish(true))
	a.Poll(f.p.clk.Now())
	f.w = newPacketWriter(5000, 5000, f.p.A.a.myTag, 65536)
}

// established returns a pair where B is only used for its handshake: the
// test then plays B by hand.
func established(t *testing.T, seed uint64, mod func(side int, c *Config)) (*pair, uint32) {
	p := newPair(t, lan, seed, mod)
	p.connect(t)
	_ = p.run(t, nil, time.Second)
	return p, p.B.a.snd.nextTSN // next TSN B would use
}

func TestHostileNeverEndingMessage(t *testing.T) {
	p, tsn := established(t, 40, nil)
	// One message: a B fragment then middle fragments forever, in order.
	f := p.forge().data(tsn, 1, 0, flagBegin, 1000)
	f.send()
	for i := 1; i < 2000; i++ {
		p.forge().data(tsn+uint32(i), 1, 0, 0, 1000).send()
	}
	if p.A.count(EventStreamError) != 1 {
		t.Fatalf("stream error events %d", p.A.count(EventStreamError))
	}
	if b := p.A.a.rcv.bytes; b != 0 {
		t.Fatalf("holding %d bytes", b)
	}
	if !p.A.a.Connected() {
		t.Fatal("association died")
	}
	// The TSNs were acknowledged (the peer can move on).
	if p.A.a.rcv.cum != tsn+1999 {
		t.Fatalf("cum %d, want %d", p.A.a.rcv.cum, tsn+1999)
	}
}

func TestHostileManyPartialMessages(t *testing.T) {
	// Begin fragments on 1000 streams, each never completed, in TSN
	// order: the reassembly cap is reached, then the association aborts
	// (nothing it holds can ever complete).
	p, tsn := established(t, 41, nil)
	var closed error
	p.A.onEvent = func(ev Event) {
		if ev.Kind == EventClosed {
			closed = ev.Err
		}
	}
	for i := 0; i < 4000 && closed == nil; i++ {
		p.forge().data(tsn+uint32(i), uint16(i%1000), 0, flagBegin, 1100).send()
		if b := p.A.a.rcv.bytes; b > p.A.a.lim.MaxReassembly {
			t.Fatalf("holding %d bytes", b)
		}
	}
	if closed == nil {
		t.Fatalf("not aborted; holding %d bytes", p.A.a.rcv.bytes)
	}
}

func TestHostileOutOfOrderFlood(t *testing.T) {
	p, tsn := established(t, 42, nil)
	// Never send tsn itself: everything is out of order, every other
	// TSN, far ahead.
	for i := 0; i < 5000; i++ {
		p.forge().data(tsn+1+2*uint32(i), uint16(i%7), uint16(i), flagBegin|flagEnd, 500).send()
	}
	r := &p.A.a.rcv
	if r.bytes > p.A.a.lim.ReceiveWindow+chunkOverhead+600 {
		t.Fatalf("holding %d bytes beyond the window", r.bytes)
	}
	if len(r.gaps) > maxGaps {
		t.Fatalf("%d gaps", len(r.gaps))
	}
	// TSNs beyond the window jump are refused.
	p.forge().data(tsn+maxTSNAhead+10, 1, 0, flagBegin|flagEnd, 10).send()
	if r.has(tsn + maxTSNAhead + 10) {
		t.Fatal("accepted a TSN beyond the window")
	}
}

func TestHostileDuplicateFlood(t *testing.T) {
	p, tsn := established(t, 43, nil)
	p.forge().data(tsn, 1, 0, flagBegin|flagEnd, 100).send()
	for i := 0; i < 10000; i++ {
		f := p.forge()
		for j := 0; j < 50; j++ {
			f.data(tsn, 1, 0, flagBegin|flagEnd, 4)
		}
		f.send()
	}
	if len(p.A.a.rcv.dups) > maxDupReport || p.A.count(EventMessage) != 1 {
		t.Fatalf("dups %d messages %d", len(p.A.a.rcv.dups), p.A.count(EventMessage))
	}
}

func TestHostileSacks(t *testing.T) {
	p, _ := established(t, 44, nil)
	a := p.A.a
	for i := 0; i < 50; i++ {
		_ = a.Send(1, 51, make([]byte, 1000), SendOptions{MaxRetransmits: -1})
	}
	a.Poll(p.clk.Now()) // in flight now, never delivered (we play B)
	sack := func(cum uint32, gaps [][2]uint16, arwnd uint32) []byte {
		v := make([]byte, 12+4*len(gaps))
		binary.BigEndian.PutUint32(v, cum)
		binary.BigEndian.PutUint32(v[4:], arwnd)
		binary.BigEndian.PutUint16(v[8:], uint16(len(gaps)))
		for i, g := range gaps {
			binary.BigEndian.PutUint16(v[12+4*i:], g[0])
			binary.BigEndian.PutUint16(v[14+4*i:], g[1])
		}
		return v
	}
	base := a.snd.cumAck
	// Acknowledges TSNs never sent: ignored.
	p.forge().raw(ctSack, 0, sack(base+1000, nil, 1<<20)).send()
	if a.snd.cumAck != base {
		t.Fatal("accepted a cumulative ack beyond what was sent")
	}
	// Overlapping and descending gap blocks: ignored.
	p.forge().raw(ctSack, 0, sack(base, [][2]uint16{{2, 10}, {5, 20}}, 1<<20)).send()
	p.forge().raw(ctSack, 0, sack(base, [][2]uint16{{30, 40}, {2, 10}}, 1<<20)).send()
	if a.snd.chunkAt(base + 3).acked {
		t.Fatal("accepted overlapping gap blocks")
	}
	// Huge number of gap blocks reaching far beyond what was sent.
	var gs [][2]uint16
	for i := 0; i < 300; i++ {
		gs = append(gs, [2]uint16{uint16(2 + 200*i), uint16(100 + 200*i)})
	}
	p.forge().raw(ctSack, 0, sack(base, gs, 1<<20)).send()
	// Truncated gap list: dropped.
	v := sack(base, nil, 0)
	binary.BigEndian.PutUint16(v[8:], 1000)
	p.forge().raw(ctSack, 0, v).send()
	// Zero window, huge window.
	p.forge().raw(ctSack, 0, sack(base, nil, 0xffffffff)).send()
	checkInvariants(t, a)
	if !a.Connected() {
		t.Fatal("died")
	}
}

func TestHostileForwardTSN(t *testing.T) {
	p, tsn := established(t, 45, nil)
	a := p.A.a
	cum := a.rcv.cum
	// Jump beyond the window: ignored.
	v := make([]byte, 4)
	binary.BigEndian.PutUint32(v, cum+maxTSNAhead+5)
	p.forge().raw(ctForwardTSN, 0, v).send()
	if a.rcv.cum != cum {
		t.Fatal("forward TSN beyond the window accepted")
	}
	// Many stream entries, ordered stream skip far ahead.
	v = make([]byte, 4+4*300)
	binary.BigEndian.PutUint32(v, tsn+5)
	for i := 0; i < 300; i++ {
		binary.BigEndian.PutUint16(v[4+4*i:], uint16(i%2000))
		binary.BigEndian.PutUint16(v[6+4*i:], uint16(30000+i))
	}
	p.forge().raw(ctForwardTSN, 0, v).send()
	if a.rcv.cum != tsn+5 {
		t.Fatalf("cum %d want %d", a.rcv.cum, tsn+5)
	}
	// Wrong type for the mode: abort.
	p.forge().raw(ctIForwardTSN, 0, v[:4]).send()
	if a.Connected() {
		t.Fatal("I-FORWARD-TSN accepted without I-DATA")
	}
}

func TestHostileReconfig(t *testing.T) {
	p, _ := established(t, 46, nil)
	a := p.A.a
	req := func(seq uint32, last uint32, streams int) []byte {
		v := make([]byte, 0, 32+2*streams)
		v = binary.BigEndian.AppendUint16(v, ptOutgoingReset)
		v = binary.BigEndian.AppendUint16(v, uint16(16+2*streams))
		v = binary.BigEndian.AppendUint32(v, seq)
		v = binary.BigEndian.AppendUint32(v, 0)
		v = binary.BigEndian.AppendUint32(v, last)
		for i := 0; i < streams; i++ {
			v = binary.BigEndian.AppendUint16(v, uint16(i*7))
		}
		for len(v)%4 != 0 {
			v = append(v, 0)
		}
		return v
	}
	seq := a.rc.peerSeq
	for i := 0; i < 1000; i++ {
		p.forge().raw(ctReconfig, 0, req(seq+uint32(i)*3, a.rcv.cum+uint32(i), 2000)).send()
	}
	// A future last-TSN far beyond the window is denied.
	p.forge().raw(ctReconfig, 0, req(a.rc.peerSeq, a.rcv.cum+maxTSNAhead+100, 1)).send()
	if a.rc.deferred != nil {
		t.Fatal("deferred a reset for a TSN beyond the window")
	}
	if len(a.rc.resps) > maxRespQueue || !a.Connected() {
		t.Fatalf("responses %d", len(a.rc.resps))
	}
}

func TestHostileNeverAcks(t *testing.T) {
	// The peer completes the handshake and then never acknowledges: the
	// sender keeps at most cwnd in flight, refuses sends over the
	// buffer caps, and gives up after the retransmission limit.
	p, _ := established(t, 47, func(side int, c *Config) { c.HeartbeatInterval = -1 })
	a := p.A.a
	var err error
	for err == nil {
		err = a.Send(1, 51, make([]byte, 60000), SendOptions{MaxRetransmits: -1})
	}
	if !errors.Is(err, ErrWouldBlock) || a.BufferedAmount(1) > 16<<20 {
		t.Fatalf("err %v buffered %d", err, a.BufferedAmount(1))
	}
	p.link.SetConfig(vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: 1})
	maxFlight := 0
	p.A.onPoll = func(time.Time) { maxFlight = max(maxFlight, a.snd.flight) }
	_ = p.run(t, func() bool { return p.A.count(EventClosed) > 0 }, time.Hour)
	if p.A.count(EventClosed) != 1 {
		t.Fatal("never gave up")
	}
	if maxFlight > 20*a.mtu {
		t.Fatalf("flight reached %d", maxFlight)
	}
}

func TestHostileUnknownChunks(t *testing.T) {
	p, _ := established(t, 48, nil)
	a := p.A.a
	// 0x7f: stop and report; 0xff: skip and report; 0x3f: stop silently.
	for _, typ := range []uint8{0x3f, 0x7f, 0xbf, 0xff} {
		for i := 0; i < 200; i++ {
			p.forge().raw(typ, 0, make([]byte, 600)).send()
		}
	}
	if len(a.ctlOut) > maxCtlQueue || !a.Connected() {
		t.Fatal("unbounded error reports or died")
	}
	// Bad chunk lengths, truncated headers.
	for _, b := range [][]byte{
		{0x13, 0x88, 0x13, 0x88, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff},
		{0x13, 0x88, 0x13, 0x88, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2},
		{0x13, 0x88},
	} {
		a.HandlePacket(p.clk.Now(), b)
	}
	if !a.Connected() {
		t.Fatal("died on malformed packets")
	}
}
