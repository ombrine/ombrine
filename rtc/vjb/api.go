package vjb

import (
	"encoding/base64"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/media"
	"browser/rtc"
	"browser/rtc/rtp"
)

const (
	maxSlotPayload   = 4096     // depacketized bytes per packet
	maxFrameMemory   = 32 << 20 // total bytes of complete frames held
	maxPaddingBridge = 64       // padding packets bridged by continuity
	pidRingSize      = 1024     // remembered delivered picture ids
	keyFrameDelayMin = 200 * time.Millisecond
	idleWait         = 10 * time.Millisecond
	maxFreeFrames    = 8
	maxFreeBufs      = 512
	noID             = -1 << 62 // empty ring entry
)

func ringIdx(v int64, n int) int { return int(((v % int64(n)) + int64(n)) % int64(n)) }

// Config configures a Stream.
type Config struct {
	Codec  string // canonical media.Codec* name
	Clock  rtc.Clock
	Limits rtc.Limits

	// Additions beyond the b.6 skeleton.

	// Fmtp is the codec's SDP format parameters (for the depacketizer).
	Fmtp map[string]string
	// Depacketizer overrides rtp.NewDepacketizer(Codec, Fmtp). It must be
	// stateless across packets (reordering): PacketInfo.Payload holds the
	// bytes this packet contributes to the frame, in sequence order. With
	// neither, the payload is the bitstream and frames end at the marker.
	Depacketizer rtp.Depacketizer
	// ClockRate is the RTP clock rate (0: 90000).
	ClockRate int
	// PlayoutDelayExtID is the header extension id of
	// http://www.webrtc.org/experiments/rtp-hdrext/playout-delay (0: none).
	PlayoutDelayExtID uint8
	// RenderDelay is the time from handing a frame to the sinks to it being
	// on screen (0: 10 ms).
	RenderDelay time.Duration
	// KeyFrame optionally identifies key frames in raw fallback mode (no
	// depacketizer). When nil, raw mode treats the first frame and the
	// first complete frame arriving after a PLI as key frames.
	KeyFrame func(payload []byte) bool
}

// Feedback is what the transport loop must send for this stream. Nack
// aliases a buffer reused by the next Poll.
type Feedback struct {
	Nack            []uint16
	KeyFrameRequest bool
}

// Frame is an assembled, decodable frame.
type Frame struct {
	Sample     media.Sample
	RenderTime time.Time
	Width      int // from the key frame header when known
	Height     int
	TemporalID int
	SpatialID  int
	// Additions.
	RTPTimestamp uint32
	PictureID    int // -1 when absent
}

// Stats are the getStats inbound-rtp video counters.
type Stats struct {
	PacketsReceived, PacketsLost  uint64
	FramesReceived, FramesDropped uint64
	NackCount, PliCount, FirCount uint64
	FreezeCount                   uint64
	JitterBufferDelay             time.Duration
	JitterBufferEmittedCount      uint64
	KeyFramesReceived             uint64

	// Additions beyond the b.6 skeleton.
	PacketsDuplicated    uint64
	PacketsRetransmitted uint64 // inserted with rtx set
	NackedPackets        uint64 // sequence numbers requested (with repeats)
	FramesDelivered      uint64
	BufferFlushes        uint64
	TotalFreezesDuration time.Duration
	Jitter               time.Duration // 97th percentile of frame arrival jitter
	CurrentDelay         time.Duration // applied playout delay
	TargetDelay          time.Duration
	DecodeTime           time.Duration
}

// Playout describes the last frame handed out, for A/V sync.
type Playout struct {
	RTPTimestamp uint32
	At           time.Time // its render time
	ClockRate    int
	Valid        bool
	SRNTP        uint64
	SRRTP        uint32
	HaveSR       bool
}

type frame struct {
	firstSeq, lastSeq int64
	ts                int64
	key               bool
	tid, sid          int
	pid, tl0          int64
	pidBits           int
	layerSync         bool
	nonRef            bool
	flexible          bool
	refDiffs          [3]uint8
	numRefDiffs       int
	nalTypes          uint32
	width, height     int
	firstArrival      time.Time
	lastArrival       time.Time
	rtx               bool
	data              []byte
}

// Stream is one remote video stream (primary SSRC + RTX + FEC). Insert
// and Poll run on the transport loop, NextFrame on the decode goroutine.
type Stream struct {
	cfg   Config
	lim   rtc.Limits
	dep   rtp.Depacketizer
	raw   bool
	clock int

	mu       sync.Mutex
	slots    []slot
	seqU     seqUnwrapper
	tsU      tsUnwrapper
	pidU     idUnwrapper
	tl0U     idUnwrapper
	highest  int64
	firstSeq int64
	started  bool
	received uint64
	frames   []*frame // complete frames, sorted by firstSeq
	frameMem int
	freeFr   []*frame
	freeBuf  [][]byte // packet payload buffers
	nack     nackList
	tm       timing
	rtt      time.Duration

	delivered   bool
	lastLast    int64 // last seq of the last delivered frame
	lastFirst   int64
	lastTS      int64
	pidRing     [pidRingSize]int64
	tl0Ring     [256]int64
	tl0PID      [256]int64
	tl0SyncPID  [256][4]int64 // latest delivered base/layer-sync pid per (tl0, tid)
	h264        bool
	h264SeenSPS bool
	h264SeenPPS bool
	rawAwaitKey bool
	rawKeySince time.Time
	rawKeySeq   int64

	needKey    bool
	stuckSince time.Time
	lastKeyReq time.Time
	haveKeyReq bool

	lastRender  time.Time
	haveRender  bool
	avgInterval time.Duration
	playTS      uint32
	playAt      time.Time
	playValid   bool
	srNTP       uint64
	srRTP       uint32
	haveSR      bool

	ready chan struct{}
	stats Stats
}

// New creates a stream.
func New(c Config) *Stream {
	lim := c.Limits.WithDefaults()
	s := &Stream{cfg: c, lim: lim, clock: c.ClockRate, ready: make(chan struct{}, 1)}
	if s.clock <= 0 || s.clock > 1_000_000 {
		s.clock = 90000
	}
	s.dep = c.Depacketizer
	if s.dep == nil {
		if d, err := rtp.NewDepacketizer(c.Codec, c.Fmtp); err == nil && d != nil {
			s.dep = d
		} else {
			s.dep, s.raw = rawDepacketizer{}, true
		}
	}
	s.slots = make([]slot, lim.MaxPacketBufferPackets)
	s.nack.init(lim.MaxNACKList)
	rd := c.RenderDelay
	if rd <= 0 {
		rd = defaultRenderDelay
	}
	s.tm.init(s.clock, rd)
	s.rtt = defaultRTT
	for i := range s.pidRing {
		s.pidRing[i] = noID
	}
	for i := range s.tl0Ring {
		s.tl0Ring[i], s.tl0PID[i] = noID, noID
		for t := range s.tl0SyncPID[i] {
			s.tl0SyncPID[i][t] = noID
		}
	}
	if c.Codec == media.CodecH264 {
		s.h264 = true
		s.h264SeenSPS, s.h264SeenPPS = parseH264Sprop(c.Fmtp["sprop-parameter-sets"])
	}
	return s
}

// parseH264Sprop checks whether SDP sprop-parameter-sets carries an SPS
// (NAL type 7) and PPS (NAL type 8).
func parseH264Sprop(sprop string) (hasSPS, hasPPS bool) {
	if sprop == "" {
		return false, false
	}
	parts := strings.Split(sprop, ",")
	if len(parts) > 16 {
		parts = parts[:16]
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || len(p) > 4096 {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(p)
		if err != nil {
			b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(p, "="))
		}
		if err != nil || len(b) == 0 {
			continue
		}
		switch b[0] & 0x1f {
		case 7:
			hasSPS = true
		case 8:
			hasPPS = true
		}
	}
	return hasSPS, hasPPS
}

// Ready is signalled (non-blocking, capacity 1) when Insert completes a
// frame, so the decode goroutine can wait on it instead of polling.
func (s *Stream) Ready() <-chan struct{} { return s.ready }

func (s *Stream) slotOf(seq int64) *slot {
	n := int64(len(s.slots))
	return &s.slots[((seq%n)+n)%n]
}

func (s *Stream) get(seq int64) *slot {
	sl := s.slotOf(seq)
	if sl.used && sl.seq == seq {
		return sl
	}
	return nil
}

// Insert adds a packet; rtx marks a repaired (de-RTXed) packet.
func (s *Stream) Insert(now time.Time, h *rtp.Header, payload []byte, rtx bool) {
	if h == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.PacketsReceived++
	if rtx {
		s.stats.PacketsRetransmitted++
	}
	seq := s.seqU.unwrap(h.SequenceNumber)
	ts := s.tsU.unwrap(h.Timestamp)
	if s.cfg.PlayoutDelayExtID != 0 {
		s.playoutDelayExt(h)
	}
	if !s.started {
		s.started, s.firstSeq, s.highest = true, seq, seq-1
	}
	if s.delivered && seq <= s.lastLast {
		s.stats.PacketsDuplicated++ // late or duplicate of a delivered frame
		s.nack.remove(seq)
		return
	}
	if sl := s.get(seq); sl != nil {
		s.stats.PacketsDuplicated++
		return
	}
	if seq < s.firstSeq {
		s.firstSeq = seq
	}
	// NACK bookkeeping.
	switch {
	case seq > s.highest:
		if seq > s.highest+1 {
			if !s.nack.add(now, s.highest+1, seq-1) {
				s.nack.clear()
				s.requestKeyLocked()
			}
		}
		s.highest = seq
	default:
		listed, sent, detected := s.nack.remove(seq)
		if listed && !sent && !rtx {
			s.nack.addReorder(now.Sub(detected))
		}
	}
	s.received++

	info, err := s.dep.Push(h, payload)
	sl := s.slotOf(seq)
	if sl.used && !sl.padding && !sl.done && !(s.delivered && sl.seq <= s.lastLast) {
		if sl.seq > seq {
			return // far older than what is buffered
		}
		// The ring wrapped onto a packet still waiting: the buffer is full.
		s.flushLocked()
		sl = s.slotOf(seq)
	}
	buf := sl.data[:0]
	if buf == nil {
		if n := len(s.freeBuf); n > 0 {
			buf = s.freeBuf[n-1][:0]
			s.freeBuf = s.freeBuf[:n-1]
		}
	}
	*sl = slot{used: true, seq: seq, ts: ts, arrival: now, rtx: rtx, pid: noID, tl0: noID, data: buf}
	if err != nil || len(info.Payload) == 0 {
		sl.padding = true
		if err == nil && (info.StartOfFrame || info.EndOfFrame) && len(payload) > 0 {
			sl.padding = false // an empty but meaningful packet
		}
	}
	if !sl.padding {
		if len(info.Payload) > maxSlotPayload {
			sl.padding = true // oversized: treat as lost content
		} else {
			sl.data = append(sl.data, info.Payload...)
		}
		sl.start, sl.end, sl.key = info.StartOfFrame, info.EndOfFrame || h.Marker, info.Key
		sl.tid, sl.sid = max(info.TemporalID, 0), max(info.SpatialID, 0)
		sl.layerSync, sl.nonRef = info.LayerSync, info.NonReference
		sl.flexible, sl.refDiffs, sl.numRefDiffs = info.Flexible, info.RefDiffs, info.NumRefDiffs
		sl.nalTypes = info.H264NALTypes
		sl.width, sl.height = info.Width, info.Height
		if info.PictureID >= 0 {
			bits := info.PictureIDBits
			if bits != 7 {
				bits = 15
			}
			sl.pidBits = bits
			sl.pid = s.pidU.unwrap(info.PictureID, bits)
		}
		if info.TL0PicIdx >= 0 {
			sl.tl0 = s.tl0U.unwrap(info.TL0PicIdx, 8)
		}
		s.assembleLocked(now, seq)
	}
	// Padding can make a waiting frame continuous; nothing to assemble.
}

func (s *Stream) playoutDelayExt(h *rtp.Header) {
	for _, e := range h.Ext {
		if e.ID == s.cfg.PlayoutDelayExtID && len(e.Value) >= 3 {
			v := uint32(e.Value[0])<<16 | uint32(e.Value[1])<<8 | uint32(e.Value[2])
			mn := time.Duration(v>>12) * 10 * time.Millisecond
			mx := time.Duration(v&0xfff) * 10 * time.Millisecond
			if mn <= mx {
				s.tm.minPlayout, s.tm.maxPlayout = mn, mx
			}
			return
		}
	}
}

// isStart reports whether the packet in sl begins a frame.
func (s *Stream) isStart(sl *slot) bool {
	if sl.start {
		return true
	}
	prev := s.get(sl.seq - 1)
	if prev == nil {
		return sl.seq == s.firstSeq && s.raw
	}
	return prev.padding || prev.done || prev.ts != sl.ts || prev.end
}

// assembleLocked finds the frame around seq and moves it to the frame
// list when all its packets are present.
func (s *Stream) assembleLocked(now time.Time, seq int64) {
	cur := s.get(seq)
	maxPk := int64(s.lim.MaxFramePackets)
	// Backward to the start.
	first := seq
	for {
		sl := s.get(first)
		if sl == nil || sl.padding || sl.done || sl.ts != cur.ts {
			return
		}
		if s.isStart(sl) {
			break
		}
		first--
		if seq-first >= maxPk {
			return
		}
	}
	// Forward to the end.
	last := seq
	for {
		sl := s.get(last)
		if sl == nil || sl.padding || sl.done || sl.ts != cur.ts {
			return
		}
		if sl.end {
			break
		}
		if nx := s.get(last + 1); nx != nil && (nx.ts != sl.ts || nx.start || nx.done) {
			break // the next packet begins another frame
		}
		last++
		if last-first >= maxPk {
			return
		}
	}
	f := s.newFrame()
	f.firstSeq, f.lastSeq, f.ts = first, last, cur.ts
	head := s.get(first)
	f.key, f.tid, f.sid = head.key, head.tid, head.sid
	f.pid, f.pidBits, f.tl0 = head.pid, head.pidBits, head.tl0
	f.layerSync, f.nonRef = head.layerSync, head.nonRef
	f.flexible, f.refDiffs, f.numRefDiffs = head.flexible, head.refDiffs, head.numRefDiffs
	f.width, f.height = head.width, head.height
	f.firstArrival = head.arrival
	size := 0
	for q := first; q <= last; q++ {
		size += len(s.get(q).data)
	}
	if size > s.lim.MaxFrameBytes {
		// Too large: drop its packets and ask for a key frame.
		for q := first; q <= last; q++ {
			sl := s.get(q)
			sl.done = true
			s.recycle(sl)
		}
		s.freeFrame(f)
		s.requestKeyLocked()
		return
	}
	for q := first; q <= last; q++ {
		sl := s.get(q)
		f.data = append(f.data, sl.data...)
		s.recycle(sl)
		f.key = f.key || sl.key
		f.nalTypes |= sl.nalTypes
		if sl.arrival.Before(f.firstArrival) {
			f.firstArrival = sl.arrival
		}
		if sl.arrival.After(f.lastArrival) {
			f.lastArrival = sl.arrival
		}
		f.rtx = f.rtx || sl.rtx
		if sl.width > 0 && f.width == 0 {
			f.width, f.height = sl.width, sl.height
		}
		sl.done = true
	}
	if s.h264 && f.key {
		hasSPS := s.h264SeenSPS || f.nalTypes&(1<<7) != 0
		hasPPS := s.h264SeenPPS || f.nalTypes&(1<<8) != 0
		if !hasSPS || !hasPPS {
			// An IDR without SPS and PPS cannot be decoded; request a key frame
			// that includes parameter sets instead of feeding it to the decoder.
			f.key = false
			s.requestKeyLocked()
		}
	}
	if s.raw {
		if s.cfg.KeyFrame != nil {
			f.key = s.cfg.KeyFrame(f.data)
		} else if (!s.delivered && len(s.frames) == 0) ||
			(s.rawAwaitKey && first > s.rawKeySeq && !f.lastArrival.Before(s.rawKeySince)) {
			f.key = true // keyUnknown: first frame or recovery frame after a PLI
			s.rawAwaitKey = false
		}
	}
	s.stats.FramesReceived++
	if f.key {
		s.stats.KeyFramesReceived++
	}
	s.tm.onFrame(f.lastArrival, f.ts, f.rtx)
	i := sort.Search(len(s.frames), func(i int) bool { return s.frames[i].firstSeq >= f.firstSeq })
	s.frames = append(s.frames, nil)
	copy(s.frames[i+1:], s.frames[i:])
	s.frames[i] = f
	s.frameMem += len(f.data)
	// Frame buffer limits (count, duration, memory).
	minTS, maxTS := s.frames[0].ts, s.frames[0].ts
	for _, fr := range s.frames[1:] {
		if fr.ts < minTS {
			minTS = fr.ts
		}
		if fr.ts > maxTS {
			maxTS = fr.ts
		}
	}
	span := time.Duration(s.tm.tsNanos(maxTS - minTS))
	if len(s.frames) > s.lim.MaxFrameBufferFrames || span < 0 || span > s.lim.MaxFrameBufferDuration || s.frameMem > maxFrameMemory {
		s.flushLocked()
		return
	}
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// recycle returns a slot's payload buffer to the free list.
func (s *Stream) recycle(sl *slot) {
	if sl.data != nil && len(s.freeBuf) < maxFreeBufs {
		s.freeBuf = append(s.freeBuf, sl.data[:0])
	}
	sl.data = nil
}

func (s *Stream) newFrame() *frame {
	if n := len(s.freeFr); n > 0 {
		f := s.freeFr[n-1]
		s.freeFr = s.freeFr[:n-1]
		d := f.data[:0]
		*f = frame{data: d}
		return f
	}
	return &frame{}
}

func (s *Stream) freeFrame(f *frame) {
	if len(s.freeFr) < maxFreeFrames {
		s.freeFr = append(s.freeFr, f)
	}
}

// flushLocked drops every buffered packet and frame and asks for a key
// frame (overflow of a limit).
func (s *Stream) flushLocked() {
	for i := range s.slots {
		s.slots[i].used = false
		s.recycle(&s.slots[i])
	}
	for _, f := range s.frames {
		s.stats.FramesDropped++
		s.freeFrame(f)
	}
	s.frames = s.frames[:0]
	s.frameMem = 0
	s.nack.clear()
	s.stats.BufferFlushes++
	s.requestKeyLocked()
}

func (s *Stream) requestKeyLocked() {
	s.needKey = true
}

// RequestKeyFrame asks for a key frame (decoder error); rate limited.
func (s *Stream) RequestKeyFrame() {
	s.mu.Lock()
	s.requestKeyLocked()
	s.mu.Unlock()
}

// decodableLocked reports whether f can be decoded after what has been
// delivered.
func (s *Stream) decodableLocked(f *frame) bool {
	if f.key {
		return true
	}
	if !s.delivered {
		return false
	}
	if f.pid != noID {
		if f.flexible {
			if f.numRefDiffs > 0 {
				for i := 0; i < f.numRefDiffs; i++ {
					ref := f.pid - int64(f.refDiffs[i])
					if s.pidRing[ringIdx(ref, pidRingSize)] != ref {
						return false
					}
				}
				return true
			}
			return s.pidRing[ringIdx(f.pid-1, pidRingSize)] == f.pid-1
		}
		if f.tl0 != noID {
			if f.tid == 0 {
				return s.tl0Ring[ringIdx(f.tl0-1, 256)] == f.tl0-1
			}
			idx := ringIdx(f.tl0, 256)
			if s.tl0Ring[idx] != f.tl0 {
				return false
			}
			if f.layerSync {
				return true
			}
			p0 := s.tl0PID[idx]
			if f.tid > 0 && f.tid < 4 && s.tl0SyncPID[idx][f.tid] > p0 {
				p0 = s.tl0SyncPID[idx][f.tid]
			}
			if f.pid-p0 > maxPaddingBridge || f.pid <= p0 {
				return false
			}
			for p := p0 + 1; p < f.pid; p++ {
				if s.pidRing[ringIdx(p, pidRingSize)] != p {
					return false
				}
			}
			return true
		}
		return s.pidRing[ringIdx(f.pid-1, pidRingSize)] == f.pid-1
	}
	// Generic: sequence continuity, bridging received padding.
	q := s.lastLast + 1
	for n := 0; q < f.firstSeq; q, n = q+1, n+1 {
		sl := s.get(q)
		if n >= maxPaddingBridge || sl == nil || !sl.padding {
			return false
		}
	}
	return q == f.firstSeq
}

// candidateLocked returns the index of the first decodable frame, or -1.
func (s *Stream) candidateLocked() int {
	for i, f := range s.frames {
		if s.decodableLocked(f) {
			return i
		}
	}
	return -1
}

// Poll returns feedback to send and the next deadline.
func (s *Stream) Poll(now time.Time) (fb Feedback, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seqs, expired, nackNext := s.nack.poll(now, s.rtt)
	if len(seqs) > 0 {
		fb.Nack = seqs
		s.stats.NackCount++
		s.stats.NackedPackets += uint64(len(seqs))
	}
	if expired > 0 {
		s.needKey = true
	}
	next = nackNext
	// Stalled: frames are waiting but none is decodable.
	stuck := s.needKey || (len(s.frames) > 0 && s.candidateLocked() < 0)
	if !stuck {
		s.stuckSince = time.Time{}
	} else {
		if s.stuckSince.IsZero() {
			s.stuckSince = now
		}
		delay := max(keyFrameDelayMin, 3*s.rtt)
		if s.needKey {
			delay = 0
		}
		due := s.stuckSince.Add(delay)
		if s.haveKeyReq {
			due = maxTime(due, s.lastKeyReq.Add(s.lim.KeyFrameRequestInterval))
		}
		if !due.After(now) {
			fb.KeyFrameRequest = true
			s.stats.PliCount++
			s.lastKeyReq, s.haveKeyReq = now, true
			s.needKey = false
			if s.raw {
				s.rawAwaitKey, s.rawKeySince, s.rawKeySeq = true, now, s.highest
			}
			due = now.Add(s.lim.KeyFrameRequestInterval)
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return fb, next
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// NextFrame returns the next frame due for decoding, or how long to wait.
// The frame's Sample.Data stays valid until it is passed to Release (or
// forever if it never is).
func (s *Stream) NextFrame(now time.Time) (f *Frame, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.candidateLocked()
	cur := s.tm.update(now)
	if i < 0 {
		return nil, idleWait
	}
	fr := s.frames[i]
	rt := s.tm.renderTime(now, fr.ts)
	decodeAt := rt.Add(-s.tm.decodeTime() - s.tm.renderDelay)
	if d := decodeAt.Sub(now); d > 0 {
		return nil, min(d, time.Second)
	}
	// Deliver fr; older frames are now useless.
	for j := 0; j < i; j++ {
		s.stats.FramesDropped++
		s.frameMem -= len(s.frames[j].data)
		s.freeFrame(s.frames[j])
	}
	s.frameMem -= len(fr.data)
	copy(s.frames, s.frames[i+1:])
	for j := len(s.frames) - i - 1; j < len(s.frames); j++ {
		s.frames[j] = nil
	}
	s.frames = s.frames[:len(s.frames)-i-1]
	// Packets of older, incomplete frames are useless too.
	for q := s.lastLast + 1; s.delivered && q < fr.firstSeq && fr.firstSeq-q <= int64(len(s.slots)); q++ {
		if sl := s.get(q); sl != nil {
			sl.used = false
			s.recycle(sl)
		}
	}
	s.nack.dropBefore(fr.firstSeq)
	s.delivered = true
	s.lastLast, s.lastFirst, s.lastTS = fr.lastSeq, fr.firstSeq, fr.ts
	if fr.pid != noID {
		s.pidRing[ringIdx(fr.pid, pidRingSize)] = fr.pid
		if fr.tl0 != noID {
			idx := ringIdx(fr.tl0, 256)
			if fr.tid == 0 {
				s.tl0Ring[idx] = fr.tl0
				s.tl0PID[idx] = fr.pid
				for t := range s.tl0SyncPID[idx] {
					s.tl0SyncPID[idx][t] = fr.pid
				}
			} else if fr.layerSync && fr.tid < 4 && s.tl0Ring[idx] == fr.tl0 {
				for t := fr.tid; t < 4; t++ {
					if fr.pid > s.tl0SyncPID[idx][t] {
						s.tl0SyncPID[idx][t] = fr.pid
					}
				}
			}
		}
	}
	if s.h264 {
		if fr.nalTypes&(1<<7) != 0 {
			s.h264SeenSPS = true
		}
		if fr.nalTypes&(1<<8) != 0 {
			s.h264SeenPPS = true
		}
	}
	if fr.key {
		s.needKey = false
	}
	// Freeze detection (WebRTC stats definition).
	if s.haveRender {
		iv := rt.Sub(s.lastRender)
		if s.avgInterval > 0 && iv >= max(3*s.avgInterval, s.avgInterval+150*time.Millisecond) {
			s.stats.FreezeCount++
			s.stats.TotalFreezesDuration += iv
		} else if iv > 0 {
			if s.avgInterval == 0 {
				s.avgInterval = iv
			} else {
				s.avgInterval = (s.avgInterval*7 + iv) / 8
			}
		}
	}
	s.lastRender, s.haveRender = rt, true
	s.stats.FramesDelivered++
	s.stats.JitterBufferDelay += now.Sub(fr.firstArrival)
	s.stats.JitterBufferEmittedCount++
	s.stats.CurrentDelay = cur
	s.playTS, s.playAt, s.playValid = uint32(fr.ts), rt, true

	out := &Frame{
		Sample: media.Sample{
			PTS:  time.Duration(s.tm.tsNanos(fr.ts)),
			Key:  fr.key,
			Data: fr.data,
		},
		RenderTime:   rt,
		Width:        fr.width,
		Height:       fr.height,
		TemporalID:   fr.tid,
		SpatialID:    fr.sid,
		RTPTimestamp: uint32(fr.ts),
		PictureID:    -1,
	}
	out.Sample.DTS = out.Sample.PTS
	if fr.pid != noID {
		mask := int64(0x7fff)
		if fr.pidBits == 7 {
			mask = 0x7f
		}
		out.PictureID = int(fr.pid & mask)
	}
	fr.data = nil
	s.freeFrame(fr)
	return out, 0
}

// Release returns a delivered frame's buffer for reuse.
func (s *Stream) Release(f *Frame) {
	if f == nil || cap(f.Sample.Data) == 0 || cap(f.Sample.Data) > 1<<20 {
		return
	}
	s.mu.Lock()
	for _, fr := range s.freeFr {
		if fr.data == nil {
			fr.data = f.Sample.Data[:0]
			break
		}
	}
	s.mu.Unlock()
	f.Sample.Data = nil
}

// SetSyncOffset delays rendering for lip sync.
func (s *Stream) SetSyncOffset(d time.Duration) {
	s.mu.Lock()
	s.tm.syncOffset = max(0, min(d, maxTargetDelay))
	s.mu.Unlock()
}

// SetRTT sets the round-trip time used for NACK repeats.
func (s *Stream) SetRTT(d time.Duration) {
	if d <= 0 || d > 10*time.Second {
		return
	}
	s.mu.Lock()
	s.rtt = d
	s.mu.Unlock()
}

// ReportDecodeTime records how long the decoder took for one frame.
func (s *Stream) ReportDecodeTime(d time.Duration) {
	s.mu.Lock()
	s.tm.addDecodeTime(d)
	s.mu.Unlock()
}

// OnSenderReport records an RTCP SR mapping for A/V sync.
func (s *Stream) OnSenderReport(ntp uint64, rtpTS uint32) {
	s.mu.Lock()
	s.srNTP, s.srRTP, s.haveSR = ntp, rtpTS, true
	s.mu.Unlock()
}

// Playout reports the last frame handed out (for A/V sync).
func (s *Stream) Playout() Playout {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Playout{RTPTimestamp: s.playTS, At: s.playAt, ClockRate: s.clock, Valid: s.playValid,
		SRNTP: s.srNTP, SRRTP: s.srRTP, HaveSR: s.haveSR}
}

// Stats returns the counters.
func (s *Stream) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	if s.started {
		exp := uint64(s.highest - s.firstSeq + 1)
		if exp > s.received {
			st.PacketsLost = exp - s.received
		}
	}
	st.Jitter = s.tm.jitter()
	st.TargetDelay = s.tm.target()
	st.DecodeTime = s.tm.decodeTime()
	return st
}
