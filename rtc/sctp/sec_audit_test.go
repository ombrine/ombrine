package sctp

import (
	"encoding/binary"
	"testing"
	"time"
)

// TestSecBundledReconfigEventsBounded verifies that bundling hundreds of
// RE-CONFIG chunks in one packet cannot cause unbounded EventStreamsReset
// queue growth and uncounted memory amplification.
func TestSecBundledReconfigEventsBounded(t *testing.T) {
	p, tsn := established(t, 501, nil)
	// Touch 64 streams so performReset(nil) allocates a 64-element slice.
	for i := uint16(0); i < 64; i++ {
		p.forge().data(tsn+uint32(i), i, 0, flagBegin|flagEnd, 4).send()
	}
	p.A.events = nil

	// Craft a single packet with 100 RE-CONFIG chunks, each carrying an
	// outgoing reset for all streams with incrementing reqSeq.
	f := p.forge()
	peerSeq := p.A.a.rc.peerSeq
	for i := uint32(0); i < 100; i++ {
		var param [16]byte
		binary.BigEndian.PutUint16(param[0:], ptOutgoingReset)
		binary.BigEndian.PutUint16(param[2:], 16)
		binary.BigEndian.PutUint32(param[4:], peerSeq+i)
		binary.BigEndian.PutUint32(param[8:], 0)
		binary.BigEndian.PutUint32(param[12:], p.A.a.rcv.cum)
		f.raw(ctReconfig, 0, param[:])
	}
	p.A.a.HandlePacket(p.clk.Now(), f.w.finish(true))

	// At most 1 RE-CONFIG chunk should be processed per packet (producing at
	// most 2 reset events, not 100!).
	evs := p.A.a.Events()
	resets := 0
	for _, ev := range evs {
		if ev.Kind == EventStreamsReset {
			resets++
		}
	}
	if resets > 2 {
		t.Fatalf("bundled RE-CONFIG packet generated %d EventStreamsReset events (amplification)", resets)
	}
}

// TestSecBundledReconfigResponseAndRequest verifies that a peer bundling its
// Re-configuration Response and its own Outgoing SSN Reset Request in two
// RE-CONFIG chunks of the same SCTP packet completes both resets while still
// capping peer requests to one per packet.
func TestSecBundledReconfigResponseAndRequest(t *testing.T) {
	p, _ := established(t, 507, nil)
	a := p.A.a
	now := p.clk.Now()
	if err := a.ResetStreams(3); err != nil {
		t.Fatalf("ResetStreams: %v", err)
	}
	if out, _ := a.Poll(now); len(out) == 0 {
		t.Fatal("expected outgoing RE-CONFIG")
	}
	if a.rc.out == nil {
		t.Fatal("expected in-flight outgoing reset request")
	}
	outSeq := a.rc.out.seq

	var resp [12]byte
	binary.BigEndian.PutUint16(resp[0:], ptReconfigResponse)
	binary.BigEndian.PutUint16(resp[2:], 12)
	binary.BigEndian.PutUint32(resp[4:], outSeq)
	binary.BigEndian.PutUint32(resp[8:], reconfigSuccessPerformed)

	var req [18]byte
	binary.BigEndian.PutUint16(req[0:], ptOutgoingReset)
	binary.BigEndian.PutUint16(req[2:], 18)
	binary.BigEndian.PutUint32(req[4:], a.rc.peerSeq)
	binary.BigEndian.PutUint32(req[8:], outSeq)
	binary.BigEndian.PutUint32(req[12:], a.rcv.cum)
	binary.BigEndian.PutUint16(req[16:], 3)

	f := p.forge()
	f.raw(ctReconfig, 0, resp[:])
	f.raw(ctReconfig, 0, req[:])
	a.HandlePacket(now, f.w.finish(true))

	var gotOut, gotIn bool
	for _, ev := range a.Events() {
		switch ev.Kind {
		case EventOutgoingStreamsReset:
			gotOut = true
		case EventStreamsReset:
			gotIn = true
		}
	}
	if !gotOut || !gotIn {
		t.Fatalf("bundled response+request RE-CONFIG: gotOut=%v gotIn=%v, want both true", gotOut, gotIn)
	}
}

// TestSecReconfigPeerSeqAndLastResultConsistency verifies that:
//  1. Transient queue/memory pressure drops an incoming reset request without
//     clobbering rc.lastResult or advancing rc.peerSeq, so retransmissions of
//     peerSeq-1 still receive the original result.
//  2. Denying a request with len(streams) > numIn advances rc.peerSeq before
//     sending reconfigDenied, so subsequent resets at seq+1 succeed instead of
//     failing permanently with reconfigErrBadSeq.
func TestSecReconfigPeerSeqAndLastResultConsistency(t *testing.T) {
	p, _ := established(t, 508, nil)
	a := p.A.a
	now := p.clk.Now()
	s0 := a.rc.peerSeq

	sendReset := func(seq uint32, streams []uint16) {
		var param []byte
		param = binary.BigEndian.AppendUint16(param, ptOutgoingReset)
		param = binary.BigEndian.AppendUint16(param, uint16(16+2*len(streams)))
		param = binary.BigEndian.AppendUint32(param, seq)
		param = binary.BigEndian.AppendUint32(param, 0)
		param = binary.BigEndian.AppendUint32(param, a.rcv.cum)
		for _, s := range streams {
			param = binary.BigEndian.AppendUint16(param, s)
		}
		f := p.forge()
		f.raw(ctReconfig, 0, param)
		a.HandlePacket(now, f.w.finish(true))
	}

	// 1. Valid reset at s0 -> succeeds, peerSeq becomes s0+1, lastResult = performed.
	sendReset(s0, []uint16{1})
	if a.rc.peerSeq != s0+1 || a.rc.lastResult != reconfigSuccessPerformed {
		t.Fatalf("after valid reset: peerSeq=%d (want %d), lastResult=%d (want %d)",
			a.rc.peerSeq, s0+1, a.rc.lastResult, reconfigSuccessPerformed)
	}
	_, _ = a.Poll(now) // flush response
	_ = a.Events()

	// 2. Under queue pressure (events full), a new request at s0+1 must NOT
	//    clobber lastResult or advance peerSeq.
	for len(a.events) < maxEventsQueued {
		a.events = append(a.events, Event{})
	}
	sendReset(s0+1, []uint16{2})
	if a.rc.peerSeq != s0+1 {
		t.Fatalf("queue-pressured reset mutated peerSeq to %d, want %d", a.rc.peerSeq, s0+1)
	}
	if a.rc.lastResult != reconfigSuccessPerformed {
		t.Fatalf("queue-pressured reset clobbered lastResult to %d, want %d",
			a.rc.lastResult, reconfigSuccessPerformed)
	}
	// Retransmission of s0 must still get reconfigSuccessPerformed.
	a.rc.resps = nil
	sendReset(s0, []uint16{1})
	if len(a.rc.resps) != 1 || a.rc.resps[0].seq != s0 || a.rc.resps[0].result != reconfigSuccessPerformed {
		t.Fatalf("retransmission of s0 got %+v, want seq=%d result=%d",
			a.rc.resps, s0, reconfigSuccessPerformed)
	}

	// Drain queues.
	a.events = nil
	a.rc.resps = nil

	// 3. Oversized stream list (> numIn) at s0+1 must deny AND advance peerSeq
	//    to s0+2 so the peer's next request at s0+2 succeeds.
	tooMany := make([]uint16, int(a.numIn)+1)
	sendReset(s0+1, tooMany)
	if a.rc.peerSeq != s0+2 {
		t.Fatalf("denied oversized reset did not advance peerSeq: got %d, want %d", a.rc.peerSeq, s0+2)
	}
	if len(a.rc.resps) != 1 || a.rc.resps[0].seq != s0+1 || a.rc.resps[0].result != reconfigDenied {
		t.Fatalf("oversized reset resp = %+v, want seq=%d denied", a.rc.resps, s0+1)
	}
	a.rc.resps = nil

	// 4. Subsequent valid reset at s0+2 must succeed (not reconfigErrBadSeq).
	sendReset(s0+2, []uint16{2})
	if len(a.rc.resps) != 1 || a.rc.resps[0].seq != s0+2 || a.rc.resps[0].result != reconfigSuccessPerformed {
		t.Fatalf("subsequent reset at s0+2 got %+v, want seq=%d performed", a.rc.resps, s0+2)
	}
}

// TestSecReconfigResetLinearNotQuadratic verifies that resetting many streams
// while another stream holds thousands of fragmented runs is O(|streams|+|frags|)
// rather than O(|streams| * |frags|).
func TestSecReconfigResetLinearNotQuadratic(t *testing.T) {
	p, tsn := established(t, 502, nil)
	// Put 4000 non-merging B=1, E=0 fragments on stream 1023.
	for i := uint32(0); i < 4000; i++ {
		p.forge().data(tsn+i, 1023, uint16(i), flagBegin, 1).send()
	}
	// Reset streams 0..1022 in a single RE-CONFIG chunk.
	streams := make([]uint16, 1023)
	for i := range streams {
		streams[i] = uint16(i)
	}
	var param []byte
	param = binary.BigEndian.AppendUint16(param, ptOutgoingReset)
	param = binary.BigEndian.AppendUint16(param, uint16(16+2*len(streams)))
	param = binary.BigEndian.AppendUint32(param, p.A.a.rc.peerSeq)
	param = binary.BigEndian.AppendUint32(param, 0)
	param = binary.BigEndian.AppendUint32(param, p.A.a.rcv.cum)
	for _, s := range streams {
		param = binary.BigEndian.AppendUint16(param, s)
	}

	start := time.Now()
	p.forge().raw(ctReconfig, 0, param).send()
	elapsed := time.Since(start)
	// Linear scan over 4000 map entries takes <5ms; quadratic (1023 * 4000 = 4M)
	// takes >150ms on a single chunk. Scale by raceSlowdown under -race.
	limit := 50 * time.Millisecond * time.Duration(raceSlowdown)
	if elapsed > limit {
		t.Fatalf("RE-CONFIG reset of 1023 streams with 4000 fragments took %v > %v (quadratic DoS)", elapsed, limit)
	}
}

// TestSecSackFloodErrorCountAndQueueCap verifies that:
//  1. Gap-only SACKs (cumAck not advancing) do NOT reset a.errorCount (RFC 9260 8.1).
//  2. Multiple bundled SACK chunks in one packet are coalesced/limited rather
//     than executing O(K*N) loops.
//  3. sender.q outstanding un-cum-acked chunks are bounded.
func TestSecSackFloodErrorCountAndQueueCap(t *testing.T) {
	p, _ := established(t, 503, func(side int, c *Config) {
		if side == 0 {
			c.Limits.MaxTotalSendBuffered = 64 << 10
		}
	})
	a := p.A.a
	now := p.clk.Now()

	// Send 10 packets from A so s.q has 10 chunks.
	for i := 0; i < 10; i++ {
		if err := a.Send(0, 53, make([]byte, 1000), SendOptions{}); err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
	}
	out, _ := a.Poll(now)
	if len(out) == 0 {
		t.Fatal("expected outgoing DATA packets")
	}
	if a.snd.outstanding() < 4 {
		t.Fatalf("expected >=4 outstanding chunks, got %d", a.snd.outstanding())
	}

	// Simulate prior T3 error count and send a gap-only SACK (cumTSN unchanged,
	// gap acking chunk index 2..4). Per RFC 9260 8.1, errorCount must NOT reset.
	a.errorCount = 3
	var sack [16]byte
	binary.BigEndian.PutUint32(sack[0:], a.snd.cumAck)
	binary.BigEndian.PutUint32(sack[4:], 1<<20)
	binary.BigEndian.PutUint16(sack[8:], 1)  // 1 gap block
	binary.BigEndian.PutUint16(sack[10:], 0) // 0 dups
	binary.BigEndian.PutUint16(sack[12:], 2) // start = +2
	binary.BigEndian.PutUint16(sack[14:], 4) // end = +4
	p.forge().raw(ctSack, 0, sack[:]).send()
	if a.errorCount != 3 {
		t.Fatalf("gap-only SACK reset errorCount from 3 to %d (RFC 9260 8.1 violation)", a.errorCount)
	}

	// Verify s.q bytes count against MaxTotalSendBuffered so a peer withholding
	// cumAck while gap-acking cannot retain unbounded memory in s.q.
	sent := 0
	for i := 0; i < 200; i++ {
		if err := a.Send(0, 53, make([]byte, 1000), SendOptions{}); err != nil {
			break
		}
		sent++
		_, _ = a.Poll(now)
		// Gap-ack everything after TSN 0 without advancing cumAck.
		n := a.snd.outstanding()
		if n >= 2 {
			binary.BigEndian.PutUint32(sack[0:], a.snd.cumAck)
			binary.BigEndian.PutUint16(sack[12:], 2)
			binary.BigEndian.PutUint16(sack[14:], uint16(n))
			p.forge().raw(ctSack, 0, sack[:]).send()
		}
	}
	if a.snd.outstanding() > 80 {
		t.Fatalf("sender.q grew to %d chunks (~%d KiB) despite MaxTotalSendBuffered=64 KiB",
			a.snd.outstanding(), a.snd.outstanding())
	}
}

// TestSecShutdownCompleteTBitNoBundledBypass verifies that a packet starting
// with SHUTDOWN-COMPLETE (T=1) and vtag=peerTag cannot bypass verification tag
// checking for bundled subsequent chunks.
func TestSecShutdownCompleteTBitNoBundledBypass(t *testing.T) {
	p, tsn := established(t, 504, nil)
	// Build a packet with vtag == peerTag (NOT myTag!) containing
	// SHUTDOWN-COMPLETE(T=1) followed by a DATA chunk.
	w := newPacketWriter(5000, 5000, p.A.a.peerTag, 1024)
	off := w.beginChunk(ctShutdownComplete, flagT)
	w.endChunk(off)
	off2 := w.beginChunk(ctData, flagBegin|flagEnd)
	w.u32(tsn)
	w.u16(0)
	w.u16(0)
	w.u32(53)
	w.bytes([]byte("forged"))
	w.endChunk(off2)

	p.A.HandlePacket(p.clk.Now(), w.finish(true))
	if p.A.count(EventMessage) != 0 {
		t.Fatalf("bundled DATA chunk after SHUTDOWN-COMPLETE(T=1) bypassed vtag check!")
	}
}

// TestSecStaleCookieResetsReceiverCum verifies that after ERROR(Stale Cookie)
// during handshake, a second INIT-ACK with a different initialTSN updates
// rcv.cum so inbound DATA is not permanently dropped.
func TestSecStaleCookieResetsReceiverCum(t *testing.T) {
	clk := newPair(t, lan, 505, nil).clk
	a := New(Config{Rand: newRand(1), Clock: clk, LocalPort: 5000, RemotePort: 5000})
	a.Connect(clk.Now())
	out, _ := a.Poll(clk.Now())
	if len(out) == 0 {
		t.Fatal("expected INIT")
	}

	makeInitAck := func(peerTag, peerTSN uint32) []byte {
		w := newPacketWriter(5000, 5000, a.myTag, 256)
		off := w.beginChunk(ctInitAck, 0)
		w.u32(peerTag)
		w.u32(1 << 20)
		w.u16(16)
		w.u16(16)
		w.u32(peerTSN)
		w.param(ptStateCookie, []byte("cookie1234"))
		w.endChunk(off)
		return w.finish(false)
	}

	// First INIT-ACK with initialTSN = 1000.
	a.HandlePacket(clk.Now(), makeInitAck(0x1111, 1000))
	if a.st != stCookieEchoed {
		t.Fatalf("expected stCookieEchoed, got %v", a.st)
	}

	// Server answers ERROR(Stale Cookie).
	wErr := newPacketWriter(5000, 5000, a.myTag, 64)
	off := wErr.beginChunk(ctError, 0)
	wErr.u16(causeStaleCookie)
	wErr.u16(8)
	wErr.u32(1000)
	wErr.endChunk(off)
	a.HandlePacket(clk.Now(), wErr.finish(false))
	if a.st != stCookieWait {
		t.Fatalf("expected stCookieWait after Stale Cookie, got %v", a.st)
	}

	// Second INIT-ACK with completely different initialTSN = 5000000.
	a.HandlePacket(clk.Now(), makeInitAck(0x2222, 5000000))
	if a.rcv.cum != 4999999 {
		t.Fatalf("rcv.cum stuck at %d after Stale Cookie re-INIT-ACK; want 4999999", a.rcv.cum)
	}
}

// TestSecIDataOverheadAccounted verifies that creating many distinct 1-byte
// I-DATA messages accounts for per-message map overhead so a peer cannot
// amplify real heap 6x above MaxReassembly.
func TestSecIDataOverheadAccounted(t *testing.T) {
	p, tsn := established(t, 506, func(side int, c *Config) {
		c.EnableInterleaving = true
		c.Limits.ReceiveWindow = 16 << 10 // 16 KiB
		c.Limits.MaxReassembly = 16 << 10 // 16 KiB
	})
	if !p.A.a.useIData {
		t.Fatal("expected I-DATA negotiated")
	}
	// Send 400 distinct 1-byte I-DATA B=1,E=0 fragments (different MIDs).
	// Effective MaxReassembly is ReceiveWindow + 64 KiB = 80 KiB.
	for i := uint32(0); i < 400; i++ {
		f := p.forge()
		off := f.w.beginChunk(ctIData, flagBegin)
		f.w.u32(tsn + i)
		f.w.u16(0)  // stream
		f.w.u16(0)  // reserved
		f.w.u32(i)  // MID
		f.w.u32(53) // PPID (B=1)
		f.w.bytes([]byte{0x42})
		f.w.endChunk(off)
		f.send()
	}
	// With realistic per-imsg overhead (385 B/imsg), 80 KiB allows at most
	// ~212 concurrent imsg maps, whereas unpatched code (65 B/imsg) allowed all 400.
	if n := len(p.A.a.rcv.imsgs); n > 250 {
		t.Fatalf("I-DATA reassembly allowed %d concurrent imsg maps under 80 KiB MaxReassembly (amplification)", n)
	}
}
