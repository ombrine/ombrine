package neteq

import (
	"math"
	"sort"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/resample"
	"browser/rtc"
	"browser/rtc/rtp"
)

const (
	rate    = 48000      // output rate and internal timeline
	frame10 = rate / 100 // frames per GetAudio call

	defaultFloor    = 20 * time.Millisecond // design b.5: target floor on a clean network
	defaultMaxDelay = 2 * time.Second
	quantum         = 10 * time.Millisecond // GetAudio granularity, added to the jitter quantile

	accelBand  = 10 * time.Millisecond // accelerate when the delay exceeds target by this
	expandBand = 10 * time.Millisecond // pre-emptively expand when it falls this far below

	maxPayload       = 4096              // larger RTP payloads are dropped
	maxChannels      = 8                 // of the GetAudio output
	maxDecodedFrames = 5760              // 120 ms at 48 kHz per packet
	syncFrames       = 400 * rate / 1000 // sync buffer capacity
	tailFrames       = stretchBlock      // history kept for the fallback expand
	muteAfter        = time.Second       // stop concealing after this much
	ownFadeFrames    = 100 * rate / 1000 // fallback expand fades out over 100 ms
	mergeFrames      = rate / 400        // 2.5 ms cross-fade after a fallback expand
	resyncGap        = time.Second       // larger timestamp gaps restart playout at the new packet
	maxDTXChunk      = frame10
	silentLevel      = 1e-4 // RMS below this counts as silent
)

// Config configures a Stream.
type Config struct {
	// Decoder returns a ready (configured) decoder for a payload type (nil:
	// unknown, the packet is dropped). Called at most once per payload
	// type, from Insert. Decoders that implement audio.Concealer conceal
	// losses themselves (Opus PLC); ConcealFEC (Opus in-band FEC) is used
	// when present. Others get a pitch-repetition fallback.
	Decoder            func(pt uint8) audio.Decoder
	Clock              rtc.Clock
	Limits             rtc.Limits
	MinDelay, MaxDelay time.Duration

	// ClockRate returns the RTP clock rate of a payload type (nil or 0:
	// 48000, Opus).
	ClockRate func(pt uint8) int
	// REDPayloadType is the RFC 2198 redundancy payload type (0: none).
	REDPayloadType uint8
}

// Stats are the getStats inbound-rtp audio counters.
type Stats struct {
	PacketsReceived, PacketsDiscarded uint64
	ConcealedSamples, TotalSamples    uint64
	SilentConcealedSamples            uint64
	InsertedSamples, RemovedSamples   uint64
	JitterBufferDelay                 time.Duration
	JitterBufferEmittedCount          uint64
	TargetDelay                       time.Duration
	AudioLevel                        float64

	// Additions beyond the b.6 skeleton.
	ConcealmentEvents    uint64
	FECSamples           uint64        // recovered from in-band FEC (not counted as concealed)
	DTXSamples           uint64        // comfort noise during sender DTX (not concealed)
	PacketsDuplicated    uint64        // duplicates and redundant copies dropped
	Accelerates          uint64        // accelerate operations
	PreemptiveExpands    uint64        // pre-emptive expand operations
	CurrentDelay         time.Duration // playout delay above the fastest packet, at the last decode
	JitterP95            time.Duration // 95th percentile of the relative arrival delay
	TotalAudioEnergy     float64
	TotalSamplesDuration time.Duration
}

// Playout describes what is being played, for A/V sync.
type Playout struct {
	RTPTimestamp uint32    // codec-clock timestamp of the first sample of the last GetAudio
	At           time.Time // when that GetAudio ran
	ClockRate    int
	Valid        bool // false before the first decoded packet
	// The latest RTCP sender report (OnSenderReport).
	SRNTP  uint64
	SRRTP  uint32
	HaveSR bool
	// Delay is the current jitter-buffer playout delay (CurrentDelay).
	Delay time.Duration
}

type pkt struct {
	seq     int64
	ts      int64 // 48 kHz timeline
	pt      uint8
	primary bool
	arrival time.Time
	data    []byte
}

// Stream is one remote audio SSRC.
type Stream struct {
	cfg        Config
	maxPackets int
	maxSpan    time.Duration
	maxDelay   time.Duration

	mu        sync.Mutex // insert side and shared state
	seqU      seqUnwrapper
	tsU       tsUnwrapper
	buf       []pkt // sorted by ts
	free      [][]byte
	dm        delayManager
	decs      [128]audio.Decoder
	decTried  [128]bool
	playedTS  int64 // end of the last decoded packet, for late discards
	playing   bool
	resync    bool
	minDelay  time.Duration
	syncDelay time.Duration
	srNTP     uint64
	srRTP     uint32
	haveSR    bool
	stats     Stats
	red       [maxREDBlocks]redBlock
	lastRate  int

	pmu         sync.Mutex // playout side (render loop)
	ch          int
	sb          []float32 // sync buffer backing store
	r, w        int       // unplayed audio is sb[r:w]
	started     bool
	nextTS      int64 // 48 kHz timestamp right after the decoded audio
	lastSeq     int64
	expanded    int // frames concealed since the last decoded packet
	concealRun  int // frames of the current concealment run
	inDTX       bool
	lastPT      uint8
	cur         []byte // payload of the packet being decoded
	cv          []float32
	mono        []float32
	dec         []float32
	tail        []float32 // last tailFrames frames appended (interleaved)
	tailN       int
	ownExp      bool // the last concealment came from the fallback expander
	expLag      int
	expPos      int
	expGain     float32
	expPat      []float32 // fallback expander pattern: one period, interleaved
	rs          *resample.Resampler
	rsIn, rsCh  int
	rsBuf       []float32
	renderTS    int64
	renderAt    time.Time
	renderValid bool
	curDelay    time.Duration
}

// New creates a stream.
func New(c Config) *Stream {
	lim := c.Limits.WithDefaults()
	s := &Stream{cfg: c, maxPackets: lim.MaxAudioJitterPackets, maxSpan: lim.MaxAudioJitterDuration}
	s.maxDelay = c.MaxDelay
	if s.maxDelay <= 0 || s.maxDelay > s.maxSpan {
		s.maxDelay = min(defaultMaxDelay, s.maxSpan)
	}
	s.buf = make([]pkt, 0, s.maxPackets)
	s.cur = make([]byte, 0, maxPayload)
	s.cv = make([]float32, 0, maxDecodedFrames*maxChannels)
	s.mono = make([]float32, syncFrames)
	s.dec = make([]float32, syncFrames/decim+1)
	return s
}

func (s *Stream) clockRate(pt uint8) int {
	if s.cfg.ClockRate != nil {
		if r := s.cfg.ClockRate(pt); r >= 8000 && r <= 192000 {
			return r
		}
	}
	return rate
}

// decoderLocked returns the decoder of pt, creating it on first use.
func (s *Stream) decoderLocked(pt uint8) audio.Decoder {
	pt &= 0x7f
	if !s.decTried[pt] {
		s.decTried[pt] = true
		if s.cfg.Decoder != nil {
			s.decs[pt] = s.cfg.Decoder(pt)
		}
	}
	return s.decs[pt]
}

// Insert adds a packet (transport loop). payload aliases the caller's
// buffer and is copied.
func (s *Stream) Insert(now time.Time, h *rtp.Header, payload []byte) {
	if h == nil || len(payload) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.PacketsReceived++
	seq := s.seqU.unwrap(h.SequenceNumber)
	raw := s.tsU.unwrap(h.Timestamp)
	pt := h.PayloadType & 0x7f
	if s.cfg.REDPayloadType != 0 && pt == s.cfg.REDPayloadType&0x7f {
		n, ok := parseRED(payload, &s.red)
		if !ok {
			s.stats.PacketsDiscarded++
			return
		}
		// Redundant blocks first (older), then the primary.
		for i := 0; i < n; i++ {
			b := s.red[i]
			primary := i == n-1
			bseq := seq - int64(n-1-i)
			s.insertLocked(now, bseq, raw-int64(b.tsOffset), b.pt, b.data, primary)
		}
		return
	}
	s.insertLocked(now, seq, raw, pt, payload, true)
}

func (s *Stream) insertLocked(now time.Time, seq, rawTS int64, pt uint8, data []byte, primary bool) {
	if len(data) == 0 || len(data) > maxPayload || s.decoderLocked(pt) == nil {
		if primary {
			s.stats.PacketsDiscarded++
		}
		return
	}
	cr := s.clockRate(pt)
	s.lastRate = cr
	ts := rawTS
	if cr != rate {
		ts = rawTS * rate / int64(cr)
	}
	if primary {
		s.dm.update(now, ts)
	}
	if s.playing && ts < s.playedTS {
		if primary {
			s.stats.PacketsDiscarded++ // too late
		}
		return
	}
	i := sort.Search(len(s.buf), func(i int) bool { return s.buf[i].ts >= ts })
	if i < len(s.buf) && s.buf[i].ts == ts {
		if primary && !s.buf[i].primary {
			// Replace a redundant copy by the primary encoding.
			s.buf[i].data = append(s.buf[i].data[:0], data...)
			s.buf[i].primary, s.buf[i].pt, s.buf[i].seq = true, pt, seq
		} else {
			s.stats.PacketsDuplicated++
		}
		return
	}
	if len(s.buf) >= s.maxPackets || (len(s.buf) > 0 && time.Duration(tsNanos(max(ts, s.buf[len(s.buf)-1].ts)-min(ts, s.buf[0].ts))) > s.maxSpan) {
		// Overflow: flush (NetEq) and restart playout at the next packet.
		s.stats.PacketsDiscarded += uint64(len(s.buf))
		for j := range s.buf {
			s.free = append(s.free, s.buf[j].data[:0])
			s.buf[j].data = nil
		}
		s.buf = s.buf[:0]
		s.resync = true
		i = 0
	}
	var d []byte
	if n := len(s.free); n > 0 {
		d = s.free[n-1]
		s.free = s.free[:n-1]
	} else {
		d = make([]byte, 0, 512)
	}
	d = append(d[:0], data...)
	s.buf = append(s.buf, pkt{})
	copy(s.buf[i+1:], s.buf[i:])
	s.buf[i] = pkt{seq: seq, ts: ts, pt: pt, primary: primary, arrival: now, data: d}
}

// targetLocked returns the current target playout delay.
func (s *Stream) targetLocked() time.Duration {
	t := s.dm.quantile() + quantum
	t = max(t, defaultFloor, s.cfg.MinDelay, s.minDelay)
	t += s.syncDelay
	return min(t, s.maxDelay)
}

// SetMinimumDelay sets jitterBufferTarget / playout-delay min.
func (s *Stream) SetMinimumDelay(d time.Duration) {
	s.mu.Lock()
	s.minDelay = max(0, min(d, s.maxDelay))
	s.mu.Unlock()
}

// SetSyncDelay adds delay for lip sync (driven by vjb.Sync).
func (s *Stream) SetSyncDelay(d time.Duration) {
	s.mu.Lock()
	s.syncDelay = max(0, min(d, s.maxDelay))
	s.mu.Unlock()
}

// Stats returns the counters.
func (s *Stream) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.TargetDelay = s.targetLocked()
	st.JitterP95 = s.dm.quantile()
	return st
}

// OnSenderReport records an RTCP SR mapping for A/V sync.
func (s *Stream) OnSenderReport(ntp uint64, rtpTS uint32) {
	s.mu.Lock()
	s.srNTP, s.srRTP, s.haveSR = ntp, rtpTS, true
	s.mu.Unlock()
}

// Playout reports the timestamp being played (for A/V sync).
func (s *Stream) Playout() Playout {
	s.pmu.Lock()
	ts, at, ok, d := s.renderTS, s.renderAt, s.renderValid, s.curDelay
	s.pmu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	cr := s.lastRate
	if cr == 0 {
		cr = rate
	}
	raw := ts
	if cr != rate {
		raw = ts * int64(cr) / rate
	}
	return Playout{RTPTimestamp: uint32(raw), At: at, ClockRate: cr, Valid: ok,
		SRNTP: s.srNTP, SRRTP: s.srRTP, HaveSR: s.haveSR, Delay: d}
}

// --- playout side ---

func (s *Stream) unplayedFrames() int { return (s.w - s.r) / s.ch }

// reserve makes room for n more samples at the end of the sync buffer.
func (s *Stream) reserve(n int) bool {
	if s.w+n <= len(s.sb) {
		return true
	}
	copy(s.sb, s.sb[s.r:s.w])
	s.w -= s.r
	s.r = 0
	return s.w+n <= len(s.sb)
}

func (s *Stream) appendSync(x []float32) {
	if len(x) == 0 {
		return
	}
	if !s.reserve(len(x)) {
		// Cannot happen with bounded packets; drop the oldest audio.
		drop := min(s.w-s.r, s.w+len(x)-len(s.sb))
		s.r += drop
		if !s.reserve(len(x)) {
			x = x[:len(s.sb)-s.w]
		}
	}
	copy(s.sb[s.w:], x)
	s.w += len(x)
	s.pushTail(x)
}

func (s *Stream) pushTail(x []float32) {
	n := len(s.tail)
	if len(x) >= n {
		copy(s.tail, x[len(x)-n:])
	} else {
		copy(s.tail, s.tail[len(x):])
		copy(s.tail[n-len(x):], x)
	}
	s.tailN = min(s.tailN+len(x)/s.ch, tailFrames)
}

func (s *Stream) setChannels(ch int) {
	s.ch = ch
	s.sb = make([]float32, syncFrames*ch)
	s.tail = make([]float32, tailFrames*ch)
	s.expPat = make([]float32, maxLag*ch)
	s.r, s.w, s.tailN = 0, 0, 0
	s.rs = nil
}

// GetAudio fills out with 10 ms (480 frames x channels at 48 kHz),
// decoding or concealing; muted reports silence (render loop).
func (s *Stream) GetAudio(now time.Time, out []float32) (muted bool) {
	ch := len(out) / frame10
	if ch < 1 || ch > maxChannels || len(out) != ch*frame10 {
		clear(out)
		return true
	}
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if ch != s.ch {
		s.setChannels(ch)
	}
	var acc chunkStats
	for s.unplayedFrames() < frame10 {
		if !s.step(now, &acc) {
			break
		}
	}
	if s.unplayedFrames() < frame10 {
		// Not started yet.
		clear(out)
		return true
	}
	if ts := s.nextTS - int64(s.unplayedFrames()); !s.renderValid || ts > s.renderTS {
		s.renderTS = ts
	}
	s.renderAt = now
	s.renderValid = true
	copy(out, s.sb[s.r:s.r+frame10*ch])
	s.r += frame10 * ch
	if s.r == s.w {
		s.r, s.w = 0, 0
	}
	var e float64
	peak := float32(0)
	for _, v := range out {
		e += float64(v) * float64(v)
		if a := float32(math.Abs(float64(v))); a > peak {
			peak = a
		}
	}
	rms := math.Sqrt(e / float64(len(out)))
	muted = acc.concealed >= frame10 && (rms < silentLevel || s.concealRun*int(time.Second/rate) >= int(muteAfter))

	s.mu.Lock()
	st := &s.stats
	st.TotalSamples += frame10
	st.ConcealedSamples += uint64(acc.concealed)
	if acc.concealed > 0 && rms < silentLevel {
		st.SilentConcealedSamples += uint64(acc.concealed)
	}
	st.ConcealmentEvents += uint64(acc.events)
	st.InsertedSamples += uint64(acc.inserted)
	st.RemovedSamples += uint64(acc.removed)
	st.FECSamples += uint64(acc.fec)
	st.DTXSamples += uint64(acc.dtx)
	st.Accelerates += uint64(acc.accel)
	st.PreemptiveExpands += uint64(acc.pexp)
	st.JitterBufferDelay += acc.jbDelay
	st.JitterBufferEmittedCount += uint64(acc.emitted)
	st.AudioLevel = float64(min(peak, 1))
	st.TotalAudioEnergy += rms * rms * float64(frame10) / rate
	st.TotalSamplesDuration += quantum
	st.CurrentDelay = s.curDelay
	s.mu.Unlock()
	return muted
}

type chunkStats struct {
	concealed, events, inserted, removed, fec, dtx int
	accel, pexp, emitted                           int
	jbDelay                                        time.Duration
}

// popLocked removes the head packet; its payload moves to s.cur.
func (s *Stream) popLocked() pkt {
	p := s.buf[0]
	copy(s.buf, s.buf[1:])
	s.buf[len(s.buf)-1] = pkt{}
	s.buf = s.buf[:len(s.buf)-1]
	s.free = append(s.free, s.cur[:0])
	s.cur = p.data
	p.data = nil
	return p
}

// step produces some audio into the sync buffer; false when it cannot
// (playout has not started).
func (s *Stream) step(now time.Time, acc *chunkStats) bool {
	s.mu.Lock()
	if s.resync && len(s.buf) > 0 {
		s.resync = false
		if s.started {
			s.nextTS = s.buf[0].ts
			s.expanded = 0
		}
	}
	// Too-late packets. After a DTX pause the next packet resumes playout
	// wherever it lands.
	if s.started && s.inDTX && len(s.buf) > 0 && s.buf[0].ts < s.nextTS && s.buf[0].ts >= s.playedTS {
		s.nextTS = s.buf[0].ts
	}
	for s.started && len(s.buf) > 0 && s.buf[0].ts < s.nextTS {
		s.popLocked()
		s.stats.PacketsDiscarded++
	}
	target := s.targetLocked()
	if !s.started {
		if len(s.buf) == 0 {
			s.mu.Unlock()
			return false
		}
		s.started = true
		s.nextTS = s.buf[0].ts
		s.lastSeq = s.buf[0].seq - 1
		// Build the initial delay with silence (free: nothing played yet),
		// so playout starts exactly at the target.
		if exp, ok := s.dm.expectedArrival(s.buf[0].ts); ok {
			if pad := target - now.Sub(exp) - time.Duration(s.unplayedFrames())*time.Second/rate; pad > 0 {
				s.mu.Unlock()
				s.appendSilence(min(int(int64(pad)*rate/int64(time.Second)), syncFrames/2))
				return true
			}
		}
	}
	if len(s.buf) == 0 {
		dtx := s.inDTX
		s.mu.Unlock()
		if dtx {
			// Sender DTX: time goes on; the first packet after the pause
			// resets the timeline (see the late-packet loop above).
			s.comfortNoise(acc, frame10)
			s.nextTS += frame10
		} else {
			s.expand(acc, frame10)
		}
		return true
	}
	p := s.buf[0]
	gap := p.ts - s.nextTS
	if gap > int64(resyncGap/time.Second*rate) {
		// Stream restart or a long outage: start over at the new packet.
		s.nextTS, gap, s.expanded = p.ts, 0, 0
	}
	if gap > 0 {
		contiguous := p.seq == s.lastSeq+1
		dec := s.decs[p.pt]
		if contiguous || s.inDTX {
			s.mu.Unlock()
			n := int(min(gap, maxDTXChunk))
			s.comfortNoise(acc, n)
			s.nextTS += int64(n)
			return true
		}
		fec, hasFEC := dec.(fecDecoder)
		remaining := int(gap) - s.expanded
		// Opus carries FEC (LBRR) only in SILK and hybrid packets (TOC
		// configurations 0-15).
		if hasFEC && remaining >= minLag && remaining <= maxDecodedFrames && len(p.data) > 0 && p.data[0]>>3 < 16 {
			// Reconstruct the gap from the next packet's in-band FEC (the
			// part before the FEC frame is PLC inside the decoder).
			p = s.popLocked()
			exp, _ := s.dm.expectedArrival(p.ts)
			s.mu.Unlock()
			b, err := fec.ConcealFEC(media.Sample{Data: s.cur}, time.Duration(remaining)*time.Second/rate)
			got := s.appendDecoded(b, err)
			acc.fec += got
			if got < remaining {
				s.expand(acc, remaining-got)
			}
			s.nextTS = p.ts
			s.expanded = 0
			// Then the packet itself.
			s.decodePacket(now, p, exp, target, acc)
			return true
		}
		s.mu.Unlock()
		if s.expanded < int(gap) {
			s.expand(acc, frame10)
			return true
		}
		// Gap covered by concealment: skip the lost timestamps.
		s.nextTS = p.ts
		return true
	}
	p = s.popLocked()
	exp, ok := s.dm.expectedArrival(p.ts)
	if !ok {
		exp = now
	}
	s.mu.Unlock()
	s.decodePacket(now, p, exp, target, acc)
	return true
}

type fecDecoder interface {
	ConcealFEC(next media.Sample, dur time.Duration) (*audio.Buffer, error)
}

// decodePacket decodes p (payload in s.cur), appends it and applies the
// time-stretch decision.
func (s *Stream) decodePacket(now time.Time, p pkt, exp time.Time, target time.Duration, acc *chunkStats) {
	s.mu.Lock()
	dec := s.decs[p.pt]
	s.mu.Unlock()
	before := s.unplayedFrames()
	delay := now.Sub(exp) + time.Duration(before)*time.Second/rate
	s.curDelay = delay
	var b *audio.Buffer
	var err error
	if dec != nil {
		b, err = dec.Decode(media.Sample{Data: s.cur, Key: true})
	}
	if s.ownExp && s.expanded > 0 {
		s.mergeInto(b, err)
	}
	got := s.appendDecoded(b, err)
	if got == 0 && err == nil && b == nil {
		// Decoder priming: keep the timeline with silence of one packet.
		got = s.appendSilence(frame10 * 2)
	} else if got == 0 {
		// Undecodable: conceal its duration instead.
		s.expand(acc, frame10*2)
		got = frame10 * 2
	}
	s.inDTX = len(s.cur) <= 2
	s.lastPT = p.pt
	jb := now.Sub(p.arrival) + time.Duration(before)*time.Second/rate
	acc.jbDelay += jb * time.Duration(got)
	acc.emitted += got
	s.nextTS = p.ts + int64(got)
	s.lastSeq = p.seq
	s.expanded = 0
	s.concealRun = 0
	s.ownExp = false
	s.mu.Lock()
	s.playing, s.playedTS = true, s.nextTS
	s.mu.Unlock()

	// Time-stretch decision (NetEq DecisionLogic, on the playout delay).
	switch {
	case delay > target+accelBand:
		excess := delay - target
		for ops := 0; ops < 4 && excess >= time.Duration(minLag)*time.Second/rate; ops++ {
			removed := s.timeStretch(true, excess)
			if removed == 0 {
				break
			}
			acc.removed += removed
			acc.accel++
			excess -= time.Duration(removed) * time.Second / rate
			if excess < 50*time.Millisecond {
				break // fast accelerate only for large excess
			}
		}
	case delay < target-expandBand:
		if n := s.timeStretch(false, target-delay); n > 0 {
			acc.inserted += n
			acc.pexp++
		}
	}
}

// timeStretch removes (accelerate) or inserts one pitch period at the
// start of the unplayed audio; it returns the frames changed.
func (s *Stream) timeStretch(accel bool, amount time.Duration) int {
	frames := s.unplayedFrames()
	hi := min(maxLag, frames/2)
	if accel {
		hi = min(hi, max(int(int64(amount)*rate/int64(time.Second)), minLag))
	}
	if hi < minLag {
		return 0
	}
	x := downmix(s.mono, s.sb[s.r:s.w], s.ch, 2*hi)
	lag, corr, passive := findPeriod(x, minLag, hi, s.dec)
	if !passive && corr < corrThreshold {
		return 0
	}
	if accel {
		s.w = s.r + accelerateAt(s.sb[s.r:s.w], s.ch, lag)
		return lag
	}
	if !s.reserve(lag * s.ch) {
		return 0
	}
	g := expandAt(s.sb[s.r:s.w:len(s.sb)], s.ch, lag)
	s.w = s.r + len(g)
	return lag
}

// appendDecoded converts a decoded buffer to the output format and
// appends it; it returns the frames appended.
func (s *Stream) appendDecoded(b *audio.Buffer, err error) int {
	x := s.convert(b, err)
	s.appendSync(x)
	return len(x) / s.ch
}

func (s *Stream) appendSilence(n int) int {
	for left := n; left > 0; {
		k := min(left, cap(s.cv)/s.ch)
		x := s.cv[:k*s.ch]
		clear(x)
		s.appendSync(x)
		left -= k
	}
	return n
}

// convert maps a decoded buffer to 48 kHz and s.ch channels in s.cv.
func (s *Stream) convert(b *audio.Buffer, err error) []float32 {
	if err != nil || b == nil || b.Channels < 1 || b.SampleRate < 8000 || b.SampleRate > 192000 || len(b.Data) < b.Channels {
		return s.cv[:0]
	}
	src := b.Data[:b.Frames()*b.Channels]
	srcCh := b.Channels
	if b.SampleRate != rate {
		if s.rs == nil || s.rsIn != b.SampleRate || s.rsCh != srcCh {
			s.rs = resample.New(srcCh, b.SampleRate, rate)
			s.rsIn, s.rsCh = b.SampleRate, srcCh
		}
		s.rsBuf = s.rs.Process(s.rsBuf[:0], src)
		src = s.rsBuf
	}
	n := min(len(src)/srcCh, maxDecodedFrames)
	out := s.cv[:n*s.ch]
	switch {
	case srcCh == s.ch:
		copy(out, src[:n*srcCh])
	case s.ch == 1:
		inv := 1 / float32(srcCh)
		for i := 0; i < n; i++ {
			var v float32
			for c := 0; c < srcCh; c++ {
				v += src[i*srcCh+c]
			}
			out[i] = v * inv
		}
	default:
		for i := 0; i < n; i++ {
			for c := 0; c < s.ch; c++ {
				out[i*s.ch+c] = src[i*srcCh+c%srcCh]
			}
		}
	}
	for i, v := range out {
		if v != v || v > 4 || v < -4 { // NaN or absurd: keep the mixer sane
			out[i] = 0
		}
	}
	return out
}

// expand conceals n frames: decoder PLC when available, else pitch
// repetition of the recent audio fading out.
func (s *Stream) expand(acc *chunkStats, n int) {
	if s.concealRun == 0 {
		acc.events++
	}
	acc.concealed += n
	s.expanded += n
	s.concealRun += n
	if time.Duration(s.concealRun)*time.Second/rate > muteAfter {
		s.appendSilence(n)
		return
	}
	s.mu.Lock()
	dec := s.lastDecoder()
	s.mu.Unlock()
	if c, ok := dec.(audio.Concealer); ok {
		b, err := c.Conceal(time.Duration(n) * time.Second / rate)
		x := s.convert(b, err)
		if len(x) > 0 {
			if len(x)/s.ch > n {
				x = x[:n*s.ch]
			}
			s.appendSync(x)
			if got := len(x) / s.ch; got < n {
				s.appendSilence(n - got)
			}
			s.ownExp = false
			return
		}
	}
	s.ownExpand(n)
}

// lastDecoder returns the decoder of the most recently decoded payload
// type (mu held).
func (s *Stream) lastDecoder() audio.Decoder { return s.decs[s.lastPT&0x7f] }

// comfortNoise fills n frames during sender DTX (decoder CNG/PLC, or
// silence).
func (s *Stream) comfortNoise(acc *chunkStats, n int) {
	acc.dtx += n
	s.mu.Lock()
	dec := s.lastDecoder()
	s.mu.Unlock()
	if c, ok := dec.(audio.Concealer); ok {
		b, err := c.Conceal(time.Duration(n) * time.Second / rate)
		x := s.convert(b, err)
		if len(x)/s.ch > n {
			x = x[:n*s.ch]
		}
		s.appendSync(x)
		if got := len(x) / s.ch; got < n {
			s.appendSilence(n - got)
		}
		return
	}
	s.appendSilence(n)
}

// ownExpand is the fallback concealment: repeat the last pitch period
// with a linear fade to silence.
func (s *Stream) ownExpand(n int) {
	ch := s.ch
	if !s.ownExp {
		s.ownExp = true
		s.expPos = 0
		s.expGain = 1
		s.expLag = 0
		if s.tailN >= stretchBlock {
			t := s.tail[(tailFrames-stretchBlock)*ch:]
			x := downmix(s.mono, t, ch, stretchBlock)
			lag, _, _ := findPeriod(x, minLag, maxLag, s.dec)
			s.expLag = lag
			copy(s.expPat, s.tail[(tailFrames-lag)*ch:])
		}
	}
	if !s.reserve(n * ch) {
		return
	}
	out := s.sb[s.w : s.w+n*ch]
	step := float32(1) / ownFadeFrames
	for i := 0; i < n; i++ {
		g := s.expGain
		for c := 0; c < ch; c++ {
			v := float32(0)
			if s.expLag > 0 {
				v = s.expPat[s.expPos*ch+c] * g
			}
			out[i*ch+c] = v
		}
		if s.expLag > 0 {
			s.expPos = (s.expPos + 1) % s.expLag
		}
		s.expGain = max(0, s.expGain-step)
	}
	s.w += n * ch
	s.pushTail(out)
}

// mergeInto cross-fades the start of a decoded buffer from the
// continuation of the fallback expander (NetEq Merge, simplified).
func (s *Stream) mergeInto(b *audio.Buffer, err error) {
	if err != nil || b == nil || b.Channels != s.ch || b.SampleRate != rate || s.expLag == 0 {
		return
	}
	ch := s.ch
	n := min(mergeFrames, b.Frames())
	pos, g := s.expPos, s.expGain
	for i := 0; i < n; i++ {
		w := (float32(i) + 0.5) / float32(n)
		for c := 0; c < ch; c++ {
			k := i*ch + c
			b.Data[k] = (1-w)*s.expPat[pos*ch+c]*g + w*b.Data[k]
		}
		pos = (pos + 1) % s.expLag
	}
}
