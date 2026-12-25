package sctp

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"browser/rtc"
)

const (
	// chunkOverhead is charged per buffered fragment on top of its bytes,
	// so floods of tiny fragments are bounded by the reassembly cap too.
	chunkOverhead = 64
	// imsgOverhead accounts for the per-message struct and map allocated in
	// I-DATA mode so 1-byte multi-MID floods cannot amplify real heap usage.
	imsgOverhead = 320
	// maxTSNAhead bounds how far beyond the cumulative TSN a DATA chunk
	// or FORWARD-TSN may reach.
	maxTSNAhead = 1 << 20
	// maxGaps bounds the out-of-order TSN ranges tracked.
	maxGaps = 1024
	// maxGapReport bounds the gap blocks one SACK reports.
	maxGapReport = 128
	maxDupReport = 16
)

type tsnRange struct{ start, end uint32 }

// frag is a buffered DATA fragment (non-interleaved mode).
type frag struct {
	stream uint16
	ppid   uint32
	data   []byte
}

// run is a maximal sequence of consecutive-TSN fragments that belong to
// the same message.
type run struct {
	start, end uint32
	stream     uint16
	ssn        uint16
	unordered  bool
	hasB, hasE bool
	bytes      int
}

type imsgKey struct {
	stream    uint16
	unordered bool
	mid       uint32
}

// imsg is a message being reassembled from I-DATA fragments.
type imsg struct {
	frags   map[uint32][]byte
	ppid    uint32
	haveB   bool
	haveE   bool
	lastFSN uint32
	maxFSN  uint32
	bytes   int
}

type readyMsg struct {
	ppid uint32
	data []byte
}

// inStream is the receive side of one stream.
type inStream struct {
	expected uint32 // next SSN (DATA, 16-bit) or MID (I-DATA) to deliver in order
	ready    map[uint32]*readyMsg
	broken   bool
}

// held is a chunk received for a stream with a deferred reset (RFC 6525
// 5.2.2): it is reassembled once the reset is performed.
type held struct {
	d    dataChunk
	cost int
}

type receiver struct {
	a       *Association
	started bool
	cum     uint32
	gaps    []tsnRange
	dups    []uint32

	pending bool // DATA received and not yet acknowledged
	// invalidReported limits invalid-stream ERRORs to one per received
	// packet (no amplification by a peer sending many such chunks).
	invalidReported bool
	sackNow         bool
	ackAt           time.Time
	pkts            int
	lastRwnd        int

	bytes int // reassembly + ordered-ready + held

	frags    map[uint32]*frag
	runStart map[uint32]*run
	runEnd   map[uint32]*run
	imsgs    map[imsgKey]*imsg
	streams  map[uint16]*inStream

	deferStreams map[uint16]bool // nil: none; empty: all streams
	deferAll     bool
	deferTSN     uint32
	held         []held
}

func (r *receiver) init(a *Association) {
	r.a = a
	r.frags = map[uint32]*frag{}
	r.runStart = map[uint32]*run{}
	r.runEnd = map[uint32]*run{}
	r.imsgs = map[imsgKey]*imsg{}
	r.streams = map[uint16]*inStream{}
	r.lastRwnd = a.lim.ReceiveWindow
}

func (r *receiver) start(cum uint32) {
	if r.started && r.a.st >= stEstablished {
		return
	}
	r.started = true
	r.cum = cum
}

func (r *receiver) stream(id uint16) *inStream {
	st := r.streams[id]
	if st == nil {
		st = &inStream{ready: map[uint32]*readyMsg{}}
		r.streams[id] = st
	}
	return st
}

func (r *receiver) rwnd() int {
	return max(r.a.lim.ReceiveWindow-r.bytes-r.a.eventBytes, 0)
}

// has reports whether tsn was received already.
func (r *receiver) has(tsn uint32) bool {
	if tsnLTE(tsn, r.cum) {
		return true
	}
	i := sort.Search(len(r.gaps), func(i int) bool { return tsnLTE(tsn, r.gaps[i].end) })
	return i < len(r.gaps) && tsnLTE(r.gaps[i].start, tsn)
}

// record marks tsn received; false when the gap table is full.
func (r *receiver) record(tsn uint32) bool {
	if tsn == r.cum+1 {
		r.cum++
		r.mergeFront()
		return true
	}
	i := sort.Search(len(r.gaps), func(i int) bool { return tsnLT(tsn, r.gaps[i].start) })
	left := i > 0 && r.gaps[i-1].end+1 == tsn
	right := i < len(r.gaps) && r.gaps[i].start == tsn+1
	switch {
	case left && right:
		r.gaps[i-1].end = r.gaps[i].end
		r.gaps = slices.Delete(r.gaps, i, i+1)
	case left:
		r.gaps[i-1].end = tsn
	case right:
		r.gaps[i].start = tsn
	default:
		if len(r.gaps) >= maxGaps {
			return false
		}
		r.gaps = slices.Insert(r.gaps, i, tsnRange{tsn, tsn})
	}
	return true
}

func (r *receiver) mergeFront() {
	n := 0
	for n < len(r.gaps) && tsnLTE(r.gaps[n].start, r.cum+1) {
		if tsnLT(r.cum, r.gaps[n].end) {
			r.cum = r.gaps[n].end
		}
		n++
	}
	if n > 0 {
		r.gaps = slices.Delete(r.gaps, 0, n)
	}
}

func (r *receiver) dup(tsn uint32) {
	r.a.stats.DuplicateTSNs++
	if len(r.dups) < maxDupReport {
		r.dups = append(r.dups, tsn)
	}
	r.pending = true
	r.sackNow = true
}

func (r *receiver) onData(now time.Time, d *dataChunk) {
	a := r.a
	if !r.started {
		return
	}
	tsn := d.tsn
	if r.has(tsn) {
		r.dup(tsn)
		return
	}
	if tsn-r.cum > maxTSNAhead {
		a.stats.DroppedChunks++
		return
	}
	cost := len(d.data) + chunkOverhead
	if a.useIData && !(d.begin() && d.end()) {
		k := imsgKey{stream: d.stream, unordered: d.unordered(), mid: d.mid}
		if r.imsgs[k] == nil {
			cost += imsgOverhead
		}
	}
	total := r.bytes + a.eventBytes
	switch {
	case total+cost > a.lim.MaxReassembly:
		a.stats.DroppedChunks++
		if tsn == r.cum+1 && a.eventBytes == 0 {
			// Everything buffered is waiting for data the peer does not
			// send while the next in-order chunk cannot be stored: the
			// association cannot make progress.
			a.abort(causeOutOfResource, "reassembly buffer exhausted")
		}
		return
	case total+cost > a.lim.ReceiveWindow && tsn != r.cum+1:
		a.stats.DroppedChunks++
		return
	}
	if !r.record(tsn) {
		a.stats.DroppedChunks++
		return
	}
	r.pending = true
	if len(r.gaps) > 0 || d.flags&flagImmediate != 0 {
		r.sackNow = true
	}
	if int(d.stream) >= int(a.numIn) {
		if !r.invalidReported {
			r.invalidReported = true
			r.sendInvalidStream(d.stream)
		}
		return
	}
	a.stats.BytesReceived += uint64(len(d.data))
	st := r.stream(d.stream)
	if st.broken {
		return
	}
	c := *d
	c.data = append([]byte(nil), d.data...)
	if r.deferStreams != nil && (r.deferAll || r.deferStreams[d.stream]) && tsnLT(r.deferTSN, tsn) {
		r.held = append(r.held, held{d: c, cost: cost})
		r.bytes += cost
		return
	}
	r.insert(&c)
}

func (r *receiver) sendInvalidStream(id uint16) {
	a := r.a
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 32)
	off := w.beginChunk(ctError, 0)
	w.u16(causeInvalidStream)
	w.u16(8)
	w.u16(id)
	w.u16(0)
	w.endChunk(off)
	a.queueCtl(w.finish(a.zc()))
}

// insert adds a received chunk (data owned) to reassembly.
func (r *receiver) insert(d *dataChunk) {
	if r.a.useIData {
		r.insertI(d)
	} else {
		r.insertD(d)
	}
}

func compatible(x, y *run) bool {
	return x.stream == y.stream && x.unordered == y.unordered && (x.unordered || x.ssn == y.ssn)
}

func (r *receiver) insertD(d *dataChunk) {
	tsn := d.tsn
	r.frags[tsn] = &frag{stream: d.stream, ppid: d.ppid, data: d.data}
	r.bytes += len(d.data) + chunkOverhead
	ru := &run{start: tsn, end: tsn, stream: d.stream, ssn: d.ssn, unordered: d.unordered(),
		hasB: d.begin(), hasE: d.end(), bytes: len(d.data)}
	if l := r.runEnd[tsn-1]; l != nil && compatible(l, ru) && !l.hasE && !ru.hasB {
		delete(r.runEnd, l.end)
		l.end = tsn
		l.hasE = ru.hasE
		l.bytes += ru.bytes
		ru = l
	} else {
		r.runStart[tsn] = ru
	}
	if rt := r.runStart[tsn+1]; rt != nil && compatible(ru, rt) && !ru.hasE && !rt.hasB {
		delete(r.runStart, rt.start)
		ru.end = rt.end
		ru.hasE = rt.hasE
		ru.bytes += rt.bytes
	}
	r.runEnd[ru.end] = ru
	if ru.bytes > r.a.lim.MaxMessageSize {
		r.breakStream(ru.stream)
		return
	}
	if ru.hasB && ru.hasE {
		r.completeRun(ru)
	}
}

// dropRun frees a run's fragments.
func (r *receiver) dropRun(ru *run) {
	delete(r.runStart, ru.start)
	delete(r.runEnd, ru.end)
	for t := ru.start; ; t++ {
		if f := r.frags[t]; f != nil {
			r.bytes -= len(f.data) + chunkOverhead
			delete(r.frags, t)
		}
		if t == ru.end {
			break
		}
	}
}

func (r *receiver) completeRun(ru *run) {
	data := make([]byte, 0, ru.bytes)
	var ppid uint32
	for t := ru.start; ; t++ {
		f := r.frags[t]
		if t == ru.start {
			ppid = f.ppid
		}
		data = append(data, f.data...)
		r.bytes -= len(f.data) + chunkOverhead
		delete(r.frags, t)
		if t == ru.end {
			break
		}
	}
	delete(r.runStart, ru.start)
	delete(r.runEnd, ru.end)
	if ru.unordered {
		r.deliver(ru.stream, ppid, data)
		return
	}
	r.addReady(ru.stream, uint32(ru.ssn), ppid, data)
}

func (r *receiver) addReady(id uint16, seq uint32, ppid uint32, data []byte) {
	st := r.stream(id)
	if r.seqLT(seq, st.expected) || st.ready[seq] != nil {
		return // stale or duplicate message number
	}
	st.ready[seq] = &readyMsg{ppid: ppid, data: data}
	r.bytes += len(data) + chunkOverhead
	r.deliverOrdered(id, st)
}

func (r *receiver) seqLT(a, b uint32) bool {
	if r.a.useIData {
		return tsnLT(a, b)
	}
	return ssnLT(uint16(a), uint16(b))
}

func (r *receiver) seqNext(s uint32) uint32 {
	if r.a.useIData {
		return s + 1
	}
	return uint32(uint16(s + 1))
}

func (r *receiver) deliverOrdered(id uint16, st *inStream) {
	for {
		m := st.ready[st.expected]
		if m == nil {
			return
		}
		delete(st.ready, st.expected)
		r.bytes -= len(m.data) + chunkOverhead
		st.expected = r.seqNext(st.expected)
		r.deliver(id, m.ppid, m.data)
	}
}

func (r *receiver) deliver(id uint16, ppid uint32, data []byte) {
	r.a.stats.MessagesReceived++
	r.a.pushEvent(Event{Kind: EventMessage, Stream: id, PPID: ppid, Data: data})
}

func (r *receiver) insertI(d *dataChunk) {
	k := imsgKey{stream: d.stream, unordered: d.unordered(), mid: d.mid}
	m := r.imsgs[k]
	if m == nil {
		if !k.unordered && tsnLT(d.mid, r.stream(d.stream).expected) {
			return // already delivered or skipped
		}
		m = &imsg{frags: map[uint32][]byte{}}
		r.imsgs[k] = m
		r.bytes += imsgOverhead
	}
	if _, dup := m.frags[d.fsn]; dup {
		return
	}
	if m.haveE && d.fsn > m.lastFSN {
		return
	}
	if d.end() {
		if m.haveE || m.maxFSN > d.fsn {
			return
		}
		m.haveE = true
		m.lastFSN = d.fsn
	}
	if d.begin() {
		m.haveB = true
		m.ppid = d.ppid
	}
	m.frags[d.fsn] = d.data
	m.maxFSN = max(m.maxFSN, d.fsn)
	m.bytes += len(d.data)
	r.bytes += len(d.data) + chunkOverhead
	if m.bytes > r.a.lim.MaxMessageSize || d.fsn > uint32(r.a.lim.MaxMessageSize) {
		r.breakStream(d.stream)
		return
	}
	if !m.haveB || !m.haveE || uint32(len(m.frags)) != m.lastFSN+1 {
		return
	}
	data := make([]byte, 0, m.bytes)
	for f := uint32(0); f <= m.lastFSN; f++ {
		data = append(data, m.frags[f]...)
	}
	r.dropIMsg(k, m)
	if k.unordered {
		r.deliver(k.stream, m.ppid, data)
		return
	}
	r.addReady(k.stream, k.mid, m.ppid, data)
}

func (r *receiver) dropIMsg(k imsgKey, m *imsg) {
	r.bytes -= m.bytes + len(m.frags)*chunkOverhead + imsgOverhead
	delete(r.imsgs, k)
}

// breakStream discards the reassembly state of a stream after the peer
// exceeded our max-message-size on it.
func (r *receiver) breakStream(id uint16) {
	st := r.stream(id)
	if st.broken {
		return
	}
	st.broken = true
	r.clearStream(id, st)
	r.a.pushEvent(Event{Kind: EventStreamError, Stream: id,
		Err: fmt.Errorf("sctp: inbound message over %d bytes on stream %d: %w", r.a.lim.MaxMessageSize, id, rtc.ErrTooLarge)})
}

// clearStream frees every partial and undelivered message of a stream.
func (r *receiver) clearStream(id uint16, st *inStream) {
	for _, ru := range r.runStart {
		if ru.stream == id {
			r.dropRun(ru)
		}
	}
	for k, m := range r.imsgs {
		if k.stream == id {
			r.dropIMsg(k, m)
		}
	}
	for k, m := range st.ready {
		r.bytes -= len(m.data) + chunkOverhead
		delete(st.ready, k)
	}
}

func (r *receiver) onForwardTSN(now time.Time, f *forwardTSN) {
	r.pending = true
	r.sackNow = true
	if !r.started || tsnLTE(f.newCum, r.cum) {
		return
	}
	if f.newCum-r.cum > maxTSNAhead {
		r.a.stats.BadPackets++
		return
	}
	r.cum = f.newCum
	r.mergeFront()
	if !r.a.useIData {
		// Every fragment at or below the new cumulative TSN belongs to
		// an abandoned message (a live message's fragments are
		// consecutive and cannot straddle an abandoned range). Runs
		// above it, now below r.cum after merging received gaps, are
		// live.
		for _, ru := range r.runStart {
			if tsnLTE(ru.start, f.newCum) {
				r.dropRun(ru)
			}
		}
		last := map[uint16]uint16{}
		for _, s := range f.streams {
			if v, ok := last[s.stream]; !ok || ssnLT(v, s.ssn) {
				last[s.stream] = s.ssn
			}
		}
		for id, ssn := range last {
			if int(id) < int(r.a.numIn) {
				r.skipTo(id, uint32(ssn))
			}
		}
		return
	}
	last := map[uint16]uint32{}
	for _, s := range f.streams {
		if s.unordered {
			k := imsgKey{stream: s.stream, unordered: true, mid: s.mid}
			if m := r.imsgs[k]; m != nil {
				r.dropIMsg(k, m)
			}
			continue
		}
		if v, ok := last[s.stream]; !ok || tsnLT(v, s.mid) {
			last[s.stream] = s.mid
		}
	}
	if len(last) > 0 {
		for k, m := range r.imsgs {
			if v, ok := last[k.stream]; ok && !k.unordered && tsnLTE(k.mid, v) {
				r.dropIMsg(k, m)
			}
		}
		for id, mid := range last {
			if int(id) < int(r.a.numIn) {
				r.skipTo(id, mid)
			}
		}
	}
}

// skipTo delivers the complete ordered messages up to seq, skips the
// missing ones, and continues in-order delivery after seq.
func (r *receiver) skipTo(id uint16, seq uint32) {
	st := r.stream(id)
	if r.seqLT(seq, st.expected) {
		return
	}
	var keys []uint32
	for k := range st.ready {
		if !r.seqLT(k, st.expected) && !r.seqLT(seq, k) {
			keys = append(keys, k)
		}
	}
	base := st.expected
	sort.Slice(keys, func(i, j int) bool { return keys[i]-base < keys[j]-base })
	for _, k := range keys {
		m := st.ready[k]
		delete(st.ready, k)
		r.bytes -= len(m.data) + chunkOverhead
		r.deliver(id, m.ppid, m.data)
	}
	st.expected = r.seqNext(seq)
	r.deliverOrdered(id, st)
}

// deferReset starts deferred reset processing for streams (nil: all).
func (r *receiver) deferReset(streams []uint16, lastTSN uint32) {
	r.deferStreams = map[uint16]bool{}
	r.deferAll = len(streams) == 0
	for _, s := range streams {
		r.deferStreams[s] = true
	}
	r.deferTSN = lastTSN
}

// performReset resets incoming streams (nil: all) and replays the chunks
// held back for them. It returns the streams reset.
func (r *receiver) performReset(streams []uint16) []uint16 {
	all := len(streams) == 0
	if all {
		for id := range r.streams {
			streams = append(streams, id)
		}
		slices.Sort(streams)
	}
	// Single pass over runStart and imsgs so resetting many streams is
	// O(|streams| + |frags|) instead of O(|streams| * |frags|).
	resetSet := make(map[uint16]bool, len(streams))
	for _, id := range streams {
		resetSet[id] = true
	}
	for _, ru := range r.runStart {
		if all || resetSet[ru.stream] {
			r.dropRun(ru)
		}
	}
	for k, m := range r.imsgs {
		if all || resetSet[k.stream] {
			r.dropIMsg(k, m)
		}
	}
	for _, id := range streams {
		st := r.stream(id)
		for k, m := range st.ready {
			r.bytes -= len(m.data) + chunkOverhead
			delete(st.ready, k)
		}
		st.expected = 0
		st.broken = false
	}
	r.deferStreams = nil
	r.deferAll = false
	h := r.held
	r.held = nil
	for i := range h {
		r.bytes -= h[i].cost
		if st := r.streams[h[i].d.stream]; st == nil || !st.broken {
			r.insert(&h[i].d)
		}
	}
	return streams
}

func (r *receiver) afterPacket(now time.Time) {
	r.invalidReported = false
	r.pkts++
	if r.pkts >= 2 {
		r.sackNow = true
	}
	if r.pending && !r.sackNow && r.ackAt.IsZero() {
		r.ackAt = now.Add(min(delayedAckMax, r.a.rto/2))
	}
}

func (r *receiver) timers(now time.Time) {
	if due(r.ackAt, now) {
		r.ackAt = time.Time{}
		if r.pending {
			r.sackNow = true
		}
	}
}

// windowOpened is called when the owner drained events: a window update
// is sent when the advertised window grew substantially.
func (r *receiver) windowOpened() {
	w := r.rwnd()
	l := r.a.lim.ReceiveWindow
	if r.lastRwnd < l/2 && w-r.lastRwnd >= max(2*r.a.mtu, l/8) {
		r.pending = true
		r.sackNow = true
	}
}

func (r *receiver) writeSack(w *packetWriter) {
	a := r.a
	rwnd := r.rwnd()
	room := (a.mtu - w.len() - 16) / 4
	ng := min(len(r.gaps), maxGapReport, room)
	for ng > 0 && r.gaps[ng-1].end-r.cum > 65535 {
		ng--
	}
	nd := min(len(r.dups), max(room-ng, 0))
	off := w.beginChunk(ctSack, 0)
	w.u32(r.cum)
	w.u32(uint32(rwnd))
	w.u16(uint16(ng))
	w.u16(uint16(nd))
	for _, g := range r.gaps[:ng] {
		w.u16(uint16(g.start - r.cum))
		w.u16(uint16(g.end - r.cum))
	}
	for _, t := range r.dups[:nd] {
		w.u32(t)
	}
	w.endChunk(off)
	r.pending = false
	r.sackNow = false
	r.ackAt = time.Time{}
	r.pkts = 0
	r.dups = r.dups[:0]
	r.lastRwnd = rwnd
}
