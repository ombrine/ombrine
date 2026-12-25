// Package mse implements the Go side of Media Source Extensions: the
// SourceBuffer byte stream processing (segment parser loop through the
// container packages, the coded frame processing and removal algorithms,
// coded frame eviction), track buffers with buffered ranges, and readers
// through which the playback pipeline pulls coded frames.
//
// The JS bindings (webapi/media_mse.go) own the event and attribute
// behaviour (updating, events, exceptions, readyState transitions of the
// media element); this package is plain Go, driven from the event loop,
// with track buffers safe to read from pipeline goroutines.
package mse

import (
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"browser/media"
	"browser/media/support"
)

// Mode is the SourceBuffer append mode.
type Mode int

const (
	ModeSegments Mode = iota
	ModeSequence
)

// Errors of the append path.
var (
	// ErrParse: the segment parser failed (append error algorithm).
	ErrParse = errors.New("mse: byte stream parse error")
	// ErrInitMismatch: an init segment does not match the first one.
	ErrInitMismatch = errors.New("mse: initialization segment does not match")
	// ErrUnsupportedCodec: an init segment declares a codec we cannot
	// decode, or one the SourceBuffer type did not announce.
	ErrUnsupportedCodec = errors.New("mse: unsupported codec in initialization segment")
	// ErrMediaBeforeInit: a media segment arrived before any init segment.
	ErrMediaBeforeInit = errors.New("mse: media segment before initialization segment")
	// ErrQuota: the buffer is full even after eviction.
	ErrQuota = errors.New("mse: quota exceeded")
)

// Buffer quotas per SourceBuffer, as Chromium (150 MB video, 12 MB audio).
const (
	VideoQuota = 150 << 20
	AudioQuota = 12 << 20
	// MaxSourceBuffers caps addSourceBuffer per MediaSource.
	MaxSourceBuffers = 8
	// MaxAppendSize bounds one appendBuffer call.
	MaxAppendSize = 64 << 20
)

// SourceBuffer is the Go side of one SourceBuffer.
type SourceBuffer struct {
	MIME   string   // container MIME essence ("video/webm")
	Codecs []string // codec strings from the type ("vp09.00.10.08", "opus")

	Mode              Mode
	TimestampOffset   time.Duration
	AppendWindowStart time.Duration
	AppendWindowEnd   time.Duration // math.MaxInt64 = +Infinity

	parser    media.SegmentParser
	format    *media.ContainerFormat
	firstInit bool
	tracks    []*media.Track // from the first init segment (order kept)
	buffers   map[int]*TrackBuffer
	order     []int // track ids in init segment order

	groupStart                time.Duration
	groupStartSet             bool
	groupEnd                  time.Duration
	generateTimestamps        bool
	pendingInit, pendingMedia bool

	// OnInit is called (synchronously, inside Append) after each
	// initialization segment was processed; first reports the first one.
	OnInit func(first bool, tracks []*media.Track, duration time.Duration)
	// Now returns the media element's current playback position (for
	// eviction); may be nil.
	Now   func() time.Duration
	idmap map[int]int // track id of later init segments -> buffer id
	// held: per parser track id, a frame the container gave no duration
	// (WebM SimpleBlocks): it gets the distance to the track's next frame
	// or, at the end of an append, an estimate (as Chromium's WebM
	// cluster parser)
	held map[int]*media.Sample
	// Quota overrides the per-SourceBuffer byte quota (0 = default by kind).
	Quota int

	// per-append bounds (security review 3, M2): the memory the frames of
	// one append may be charged (payload + per-frame overhead, which
	// PrepareAppend's byte count does not see) and the first error.
	appendCharge, appendLimit int
	appendParserBytes         int
	appendErr                 error

	// page budget (budget.go): the charge (nil without a budget) and
	// the bytes of accepted appends not run yet
	charge   *sbCharge
	reserved int64
}

// Infinity is the time value used for an unbounded append window end.
const Infinity = time.Duration(math.MaxInt64)

// New creates a SourceBuffer for a MIME type with parsed codecs; format
// must have a segment parser.
func New(mimeType string, codecs []string, format *media.ContainerFormat) *SourceBuffer {
	sb := &SourceBuffer{
		MIME:            mimeType,
		Codecs:          codecs,
		AppendWindowEnd: Infinity,
		format:          format,
		buffers:         map[int]*TrackBuffer{},
	}
	if format != nil && format.NewSegmentParser != nil {
		sb.parser = format.NewSegmentParser()
	}
	switch mimeType {
	case "audio/mpeg", "audio/aac":
		// byte streams without timestamps: generate timestamps flag
		sb.generateTimestamps = true
		sb.Mode = ModeSequence
	}
	return sb
}

// GenerateTimestamps reports the generate timestamps flag (mode must stay
// "sequence").
func (sb *SourceBuffer) GenerateTimestamps() bool { return sb.generateTimestamps }

// ChangeType switches the byte stream format (SourceBuffer.changeType).
func (sb *SourceBuffer) ChangeType(mimeType string, codecs []string, format *media.ContainerFormat) {
	sb.MIME, sb.Codecs, sb.format = mimeType, codecs, format
	sb.parser = nil
	if format != nil && format.NewSegmentParser != nil {
		sb.parser = format.NewSegmentParser()
	}
	sb.generateTimestamps = mimeType == "audio/mpeg" || mimeType == "audio/aac"
	if sb.generateTimestamps {
		sb.Mode = ModeSequence
	}
	sb.pendingInit = true
	sb.syncCharge()
}

// SetMode applies the mode setter's state change ("sequence" sets the
// group start timestamp to the group end timestamp).
func (sb *SourceBuffer) SetMode(m Mode) {
	if m == ModeSequence {
		sb.groupStart, sb.groupStartSet = sb.groupEnd, true
	}
	sb.Mode = m
}

// SetTimestampOffset applies the timestampOffset setter (in sequence
// mode the group start timestamp is set to it).
func (sb *SourceBuffer) SetTimestampOffset(t time.Duration) {
	sb.TimestampOffset = t
	if sb.Mode == ModeSequence {
		sb.groupStart, sb.groupStartSet = t, true
	}
}

// FirstInitReceived reports the "first initialization segment received
// flag".
func (sb *SourceBuffer) FirstInitReceived() bool { return sb.firstInit }

// Tracks returns the tracks of the first init segment.
func (sb *SourceBuffer) Tracks() []*media.Track { return sb.tracks }

// TrackBuffer returns the track buffer of a track id.
func (sb *SourceBuffer) TrackBuffer(id int) *TrackBuffer { return sb.buffers[id] }

// TrackBuffers returns the track buffers in init segment order.
func (sb *SourceBuffer) TrackBuffers() []*TrackBuffer {
	out := make([]*TrackBuffer, 0, len(sb.order))
	for _, id := range sb.order {
		out = append(out, sb.buffers[id])
	}
	return out
}

// Buffered returns the intersection of the track buffers' ranges; when
// ended, each track's last range is extended to the highest end time
// first (MSE buffered attribute).
func (sb *SourceBuffer) Buffered(ended bool) media.Ranges {
	if len(sb.order) == 0 {
		return nil
	}
	var highest time.Duration
	all := make([]media.Ranges, 0, len(sb.order))
	for _, id := range sb.order {
		tb := sb.buffers[id]
		r := tb.Ranges()
		all = append(all, r)
		if e := r.End(); e > highest {
			highest = e
		}
	}
	var out media.Ranges
	for i, r := range all {
		if ended && len(r) > 0 {
			r = append(media.Ranges(nil), r...)
			r[len(r)-1].End = highest
		}
		if i == 0 {
			out = r
		} else {
			out = out.Intersect(r)
		}
	}
	return out
}

// HighestEnd returns the highest presentation end time over the track
// buffers.
func (sb *SourceBuffer) HighestEnd() time.Duration {
	var e time.Duration
	for _, tb := range sb.buffers {
		if v := tb.HighestEnd(); v > e {
			e = v
		}
	}
	return e
}

type bufferedParser interface {
	BufferedBytes() int
}

func (sb *SourceBuffer) tbBytes() int {
	n := 0
	for _, tb := range sb.buffers {
		n += tb.Bytes()
	}
	return n
}

func (sb *SourceBuffer) parserBytes() int {
	if bp, ok := sb.parser.(bufferedParser); ok {
		return bp.BufferedBytes()
	}
	return 0
}

// Bytes returns the coded bytes held, including pinned track configs and
// any partial segment bytes buffered by the parser.
func (sb *SourceBuffer) Bytes() int {
	return sb.tbBytes() + sb.parserBytes()
}

func (sb *SourceBuffer) quota() int {
	if sb.Quota > 0 {
		return sb.Quota
	}
	for _, t := range sb.tracks {
		if t.Kind == media.KindVideo {
			return VideoQuota
		}
	}
	if strings.HasPrefix(sb.MIME, "video/") && len(sb.tracks) == 0 {
		return VideoQuota
	}
	return AudioQuota
}

// PrepareAppend runs the coded frame eviction of the prepare append
// algorithm for n new bytes; ErrQuota means the buffer stays full. With
// a page budget (SetBudget) the n bytes are also reserved in it until
// the append ran (Append) or was cancelled (CancelAppend).
func (sb *SourceBuffer) PrepareAppend(n int) error {
	if n < 0 || n > MaxAppendSize {
		return ErrQuota
	}
	q := sb.quota()
	if have := sb.Bytes(); have+n > q {
		sb.evict(have + n - q)
		if sb.Bytes()+n > q {
			return ErrQuota
		}
	}
	if !sb.reserveBudget(n) {
		return ErrQuota
	}
	return nil
}

// evict runs the coded frame eviction for need bytes.
func (sb *SourceBuffer) evict(need int) {
	var cur time.Duration
	if sb.Now != nil {
		cur = sb.Now()
	}
	for _, tb := range sb.buffers {
		if need <= 0 {
			break
		}
		need -= tb.evict(need, cur)
	}
}

// Remove runs the coded frame removal algorithm on every track buffer.
func (sb *SourceBuffer) Remove(start, end time.Duration) {
	for _, id := range sb.order {
		tb := sb.buffers[id]
		tb.removeRange(start, end)
		// removal may split a run: the next append needs a RAP when it
		// continues inside the removed window
		tb.needRAP = true
	}
	sb.syncCharge()
}

// Abort resets the parser state (SourceBuffer.abort()) and the append
// window.
func (sb *SourceBuffer) Abort() {
	sb.ResetParserState()
	sb.AppendWindowStart = 0
	sb.AppendWindowEnd = Infinity
}

// ResetParserState discards partial segments and resets the coded frame
// processing state.
func (sb *SourceBuffer) ResetParserState() {
	if sb.parser != nil {
		sb.parser.Reset()
	}
	if sb.Mode == ModeSequence {
		sb.groupStart, sb.groupStartSet = sb.groupEnd, true
	}
	for _, tb := range sb.buffers {
		tb.resetProcessing()
	}
	sb.syncCharge()
}

// SetEOS propagates the MediaSource ended state to the track buffers.
func (sb *SourceBuffer) SetEOS(eos bool) {
	for _, tb := range sb.buffers {
		tb.setEOS(eos)
	}
}

// Append runs the segment parser loop over data. On error the caller runs
// the append error algorithm (reset parser state, endOfStream("decode")).
func (sb *SourceBuffer) Append(data []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = ErrParse
		}
	}()
	// the append's reservation (PrepareAppend) becomes the charge of
	// what it stored
	defer func() {
		sb.reserved = max(0, sb.reserved-int64(len(data)))
		sb.syncCharge()
	}()
	if sb.parser == nil {
		return ErrParse
	}
	h := &handler{sb: sb}
	// the frames stored by one append may bring the memory charged
	// (payload + frameOverhead per frame, which PrepareAppend's byte
	// count does not see) to the quota plus the append's size and some
	// slack, no further: tiny frames cost far more than their payload
	tbBase := sb.tbBytes()
	base := tbBase + sb.parserBytes()
	sb.appendCharge, sb.appendLimit, sb.appendParserBytes, sb.appendErr = tbBase, max(sb.quota(), base)+len(data)+1<<20, 0, nil
	if room, ok := sb.budgetRoom(); ok {
		// and no further than the page budget allows (budget.go)
		sb.appendLimit = max(1, min(sb.appendLimit, base+room))
	}
	for _, tb := range sb.buffers {
		tb.work = 0
	}
	defer sb.wakeAll() // readers retry once per append, not per frame
	defer sb.flushHeld()
	e := sb.parser.Append(data, h)
	sb.flushHeld()
	if sb.appendErr != nil {
		return sb.appendErr
	}
	if e != nil {
		if h.err != nil {
			return h.err
		}
		if errors.Is(e, media.ErrNeedMore) {
			return nil
		}
		return ErrParse
	}
	return h.err
}

func (sb *SourceBuffer) wakeAll() {
	for _, id := range sb.order {
		if tb := sb.buffers[id]; tb != nil {
			tb.wake()
		}
	}
}

type handler struct {
	sb  *SourceBuffer
	err error
}

func (h *handler) InitSegment(tracks []media.Track, duration time.Duration) error {
	err := h.sb.initSegment(tracks, duration)
	if err != nil {
		h.err = err
	}
	return err
}

func (h *handler) Samples(s []media.Sample) error {
	sb := h.sb
	if !sb.firstInit {
		h.err = ErrMediaBeforeInit
		return h.err
	}
	sb.appendParserBytes = sb.parserBytes()
	for i := range s {
		sb.feed(s[i])
		if sb.appendErr != nil {
			h.err = sb.appendErr
			return h.err
		}
	}
	return nil
}

// Default durations of frames whose duration is unknown and cannot be
// estimated from other frames (Chromium's WebM cluster parser).
const (
	defaultAudioFrameDur = 23 * time.Millisecond
	defaultVideoFrameDur = 63 * time.Millisecond
)

// feed passes a parsed frame to the coded frame processing, holding
// frames without a duration until the next frame of their track.
func (sb *SourceBuffer) feed(s media.Sample) {
	if prev := sb.held[s.Track]; prev != nil {
		delete(sb.held, s.Track)
		if d := s.DTS - prev.DTS; d > 0 && d < 10*time.Second {
			prev.Duration = d
		} else {
			prev.Duration = sb.estimateDur(prev.Track)
		}
		sb.processFrame(*prev)
	}
	if s.Duration <= 0 && !sb.generateTimestamps {
		if sb.held == nil {
			sb.held = map[int]*media.Sample{}
		}
		if len(sb.held) < media.MaxTracks {
			cp := s
			sb.held[s.Track] = &cp
			return
		}
	}
	sb.processFrame(s)
}

// flushHeld processes the held frames with estimated durations.
func (sb *SourceBuffer) flushHeld() {
	if len(sb.held) == 0 {
		return
	}
	ids := make([]int, 0, len(sb.held))
	for id := range sb.held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		f := sb.held[id]
		delete(sb.held, id)
		f.Duration = sb.estimateDur(id)
		sb.processFrame(*f)
	}
}

func (sb *SourceBuffer) estimateDur(track int) time.Duration {
	id := track
	if b, ok := sb.idmap[id]; ok {
		id = b
	}
	tb := sb.buffers[id]
	if tb == nil {
		return defaultAudioFrameDur
	}
	tb.mu.Lock()
	d := tb.maxDur
	tb.mu.Unlock()
	if d > 0 {
		return d
	}
	if tb.kind == media.KindVideo {
		return defaultVideoFrameDur
	}
	return defaultAudioFrameDur
}

// initSegment implements the initialization segment received algorithm
// (the Go parts: track checks, track buffer creation, config updates).
func (sb *SourceBuffer) initSegment(tracks []media.Track, duration time.Duration) error {
	if len(tracks) == 0 || len(tracks) > media.MaxTracks {
		return ErrParse
	}
	ts := make([]*media.Track, 0, len(tracks))
	for i := range tracks {
		t := tracks[i]
		if t.Kind != media.KindAudio && t.Kind != media.KindVideo {
			continue // text tracks in WebM/MP4 are ignored (as Chromium)
		}
		ts = append(ts, &t)
	}
	if len(ts) == 0 {
		return ErrParse
	}
	if !sb.firstInit {
		for _, t := range ts {
			if !CodecSupported(t) || !sb.codecAnnounced(t) {
				return ErrUnsupportedCodec
			}
		}
		var added int
		for _, t := range ts {
			added += len(t.Config)
		}
		if sb.appendLimit > 0 && sb.appendCharge+added > sb.appendLimit {
			return ErrQuota
		}
		sb.tracks = ts
		sb.order = sb.order[:0]
		for _, t := range ts {
			sb.buffers[t.ID] = newTrackBuffer(t)
			sb.order = append(sb.order, t.ID)
		}
		sb.appendCharge += added
		sb.firstInit = true
		sb.pendingInit = false
		if sb.OnInit != nil {
			sb.OnInit(true, ts, duration)
		}
		return nil
	}
	// subsequent init segments: same number of tracks per kind; ids may
	// change only with one track of that kind
	count := func(list []*media.Track, k media.TrackKind) int {
		n := 0
		for _, t := range list {
			if t.Kind == k {
				n++
			}
		}
		return n
	}
	for _, k := range []media.TrackKind{media.KindAudio, media.KindVideo} {
		if count(ts, k) != count(sb.tracks, k) {
			return ErrInitMismatch
		}
	}
	remap := map[int]int{} // new id -> buffer id
	for _, t := range ts {
		// (an id now naming a track of the other kind is a changed id:
		// audio and video swapping ids must not swap buffers)
		if tb, ok := sb.buffers[t.ID]; ok && tb.kind == t.Kind {
			remap[t.ID] = t.ID
			continue
		}
		if count(ts, t.Kind) != 1 {
			return ErrInitMismatch
		}
		for _, old := range sb.tracks {
			if old.Kind == t.Kind {
				remap[t.ID] = old.ID
			}
		}
	}
	for _, t := range ts {
		if !CodecSupported(t) {
			return ErrUnsupportedCodec
		}
	}
	var added int
	for _, t := range ts {
		added += len(t.Config)
	}
	if sb.appendLimit > 0 && sb.appendCharge+added > sb.appendLimit {
		return ErrQuota
	}
	for _, t := range ts {
		bid := remap[t.ID]
		tb := sb.buffers[bid]
		nt := *t
		nt.ID = bid
		delta := tb.setCfg(&nt)
		sb.appendCharge += delta
		tb.needRAP = true
	}
	sb.idmap = remap
	sb.pendingInit = false
	if sb.OnInit != nil {
		sb.OnInit(false, ts, duration)
	}
	return nil
}

// codecAnnounced reports whether a track's codec was listed in the
// SourceBuffer type's codecs parameter (when one was given).
func (sb *SourceBuffer) codecAnnounced(t *media.Track) bool {
	if len(sb.Codecs) == 0 {
		return true
	}
	for _, c := range sb.Codecs {
		if canon, ok := CanonicalCodec(c); ok && canon == t.Codec {
			return true
		}
	}
	return false
}

// processFrame implements the coded frame processing algorithm for one
// frame.
func (sb *SourceBuffer) processFrame(s media.Sample) {
	id := s.Track
	if sb.idmap != nil {
		if b, ok := sb.idmap[id]; ok {
			id = b
		}
	}
	tb := sb.buffers[id]
	if tb == nil || len(s.Data) == 0 || len(s.Data) > media.MaxSampleSize || sb.appendErr != nil {
		return
	}
	s.Track = id
	if s.Duration < 0 {
		s.Duration = 0
	}
	if s.Duration == 0 && tb.lastDur > 0 {
		s.Duration = tb.lastDur
	}
	if tb.kind == media.KindAudio {
		// every audio frame is a random access point (Chromium)
		s.Key = true
	}
	if sb.generateTimestamps {
		s.PTS, s.DTS = 0, 0
	}
	for loops := 0; loops < 3; loops++ {
		pts, dts := s.PTS, s.DTS
		if sb.Mode == ModeSequence && sb.groupStartSet {
			sb.TimestampOffset = satSub(sb.groupStart, pts)
			sb.groupEnd = sb.groupStart
			for _, b := range sb.buffers {
				b.needRAP = true
			}
			sb.groupStartSet = false
		}
		if sb.TimestampOffset != 0 {
			pts = satAdd(pts, sb.TimestampOffset)
			dts = satAdd(dts, sb.TimestampOffset)
		}
		if tb.lastDTSSet && (dts < tb.lastDTS || satSub(dts, tb.lastDTS) > satAdd(tb.lastDur, tb.lastDur)) {
			if sb.Mode == ModeSegments {
				sb.groupEnd = pts
			} else {
				sb.groupStart, sb.groupStartSet = sb.groupEnd, true
			}
			for _, b := range sb.buffers {
				b.resetProcessing()
			}
			continue
		}
		frameEnd := satAdd(pts, s.Duration)
		if tb.kind == media.KindAudio && pts < sb.AppendWindowStart && frameEnd > sb.AppendWindowStart && frameEnd <= sb.AppendWindowEnd {
			// partial append window trimming (Chromium): an audio frame
			// straddling the window start is kept from the window start,
			// its leading part discarded after decoding (e.g. the Opus
			// codec delay making the first WebM block start at -6.5 ms)
			trim := sb.AppendWindowStart - pts
			s.DiscardFront += trim
			s.Duration -= trim
			pts, dts = sb.AppendWindowStart, max(dts, sb.AppendWindowStart)
		}
		// (a frame ending or decoded at the int64 limit has no representable
		// range or gap comparison: dropped like one outside the window)
		if pts < sb.AppendWindowStart || frameEnd > sb.AppendWindowEnd || frameEnd >= Infinity-time.Second || dts >= Infinity-time.Second {
			tb.needRAP = true
			return
		}
		if pts < 0 || dts < -time.Hour {
			return // negative presentation timestamps are dropped
		}
		if tb.needRAP {
			if !s.Key {
				return
			}
			tb.needRAP = false
		}
		s.PTS, s.DTS = pts, dts
		cf := codedFrame{Sample: s, cfg: tb.cfgSnapshot()}
		if sb.appendLimit > 0 && sb.appendCharge+sb.appendParserBytes+cf.cost() > sb.appendLimit {
			sb.appendErr = ErrQuota
			return
		}
		// (tb.bytes is written only on this goroutine: reading it here
		// without the lock is race-free)
		before := tb.bytes
		tb.add(cf)
		sb.appendCharge += tb.bytes - before
		if tb.work > maxAppendWork {
			sb.appendErr = ErrParse
		}
		if frameEnd > sb.groupEnd {
			sb.groupEnd = frameEnd
		}
		if sb.generateTimestamps {
			sb.TimestampOffset = frameEnd
		}
		return
	}
}

func (tb *TrackBuffer) cfgSnapshot() *media.Track {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.cfg
}

func satAdd(a, b time.Duration) time.Duration {
	c := a + b
	if (b > 0 && c < a) || (b < 0 && c > a) {
		if b > 0 {
			return Infinity
		}
		return -Infinity
	}
	return c
}

func satSub(a, b time.Duration) time.Duration {
	if b == math.MinInt64 {
		if a < 0 {
			return a - b
		}
		return Infinity
	}
	return satAdd(a, -b)
}

// CodecSupported reports whether a decoder exists for the track.
func CodecSupported(t *media.Track) bool { return support.TrackPlayable(t) }

// CanonicalCodec maps a codecs-parameter entry to a canonical codec name.
func CanonicalCodec(s string) (string, bool) { return support.CanonicalCodec(s) }
