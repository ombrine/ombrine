package pc

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/sdp"
)

// negCodec is a negotiated payload type.
type negCodec struct {
	desc  codecDesc // our table entry
	PT    uint8     // the PT both sides use (the offerer's)
	RTXPT uint8     // 0: no RTX
	Fmtp  string    // the remote's format parameters
	FB    []string  // negotiated rtcp-fb
}

// Transceiver is RTCRtpTransceiver.
type Transceiver struct {
	pc   *PeerConnection
	kind mstream.Kind

	// Guarded by pc.mu.
	mid              string
	pendingMid       string // assigned by createOffer, committed by setLocalDescription
	createdBySRD     bool
	direction        string
	currentDirection string
	stopping         bool
	stopped          bool
	fromAddTrack     bool
	codecPrefs       []CodecCapability
	sendCodecs       []negCodec
	recvCodecs       []negCodec
	sendExt          []sdp.Extmap
	recvExt          []sdp.Extmap
	rtcpReducedSize  bool
	remoteSSRCs      []uint32
	remoteStreamIDs  []string
	remoteRIDs       []string
	remoteSim        []uint32 // a=ssrc-group:SIM of the remote description (video)
	remoteSimRTX     []uint32
	sendRIDs         []string // simulcast layers the answer accepted (we offered rids), paused ones included
	pausedRIDs       []string // the accepted layers the answer paused ("~rid", RFC 8853): not sent
	remoteSending    bool     // the remote description lets the peer send to us

	sender   *Sender
	receiver *Receiver
}

func (p *PeerConnection) newTransceiver(kind mstream.Kind, dir string, fromAddTrack bool) *Transceiver {
	t := &Transceiver{pc: p, kind: kind, direction: dir, fromAddTrack: fromAddTrack}
	t.sender = &Sender{t: t, ssrc: randUint32(), rtxSSRC: randUint32(), trackID: newUUID(), encodings: []Encoding{{Active: true}}}
	src := newRemoteSource(kind)
	src.clock, src.sched = rtc.SystemClock, rtc.SystemScheduler
	if p.env.Clock != nil {
		src.clock = p.env.Clock
	}
	if p.env.Scheduler != nil {
		src.sched = p.env.Scheduler
	}
	t.receiver = &Receiver{t: t, source: src, track: mstream.NewTrack(src)}
	t.receiver.track.SetMuted(true)
	p.transceivers = append(p.transceivers, t)
	return t
}

// Mid returns the negotiated mid ("" before negotiation).
func (t *Transceiver) Mid() string {
	t.pc.mu.Lock()
	defer t.pc.mu.Unlock()
	return t.mid
}

// Kind returns the media kind.
func (t *Transceiver) Kind() mstream.Kind { return t.kind }

// Direction returns the preferred direction ("stopped" once stopped).
func (t *Transceiver) Direction() string {
	t.pc.mu.Lock()
	defer t.pc.mu.Unlock()
	if t.stopping || t.stopped {
		return "stopped"
	}
	return t.direction
}

// SetDirection changes the preferred direction (negotiation needed).
func (t *Transceiver) SetDirection(d string) error {
	switch d {
	case "sendrecv", "sendonly", "recvonly", "inactive":
	default:
		return newErr("TypeError", "The provided value '"+d+"' is not a valid enum value of type RTCRtpTransceiverDirection.")
	}
	p := t.pc
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if t.stopping || t.stopped {
		p.mu.Unlock()
		return errState("The transceiver is stopped.")
	}
	changed := t.direction != d
	t.direction = d
	p.mu.Unlock()
	if changed {
		p.updateNegotiationNeeded()
	}
	return nil
}

// CurrentDirection returns the negotiated direction ("" before,
// "stopped" when stopped).
func (t *Transceiver) CurrentDirection() string {
	t.pc.mu.Lock()
	defer t.pc.mu.Unlock()
	if t.stopped {
		return "stopped"
	}
	return t.currentDirection
}

// Stopped reports [[Stopped]]: true once negotiation (or close) completed
// stopping the transceiver, false while only stopping.
func (t *Transceiver) Stopped() bool {
	t.pc.mu.Lock()
	defer t.pc.mu.Unlock()
	return t.stopped
}

// Stop stops the transceiver: the sender stops at once, the m-section is
// rejected in the next negotiation.
func (t *Transceiver) Stop() error {
	p := t.pc
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if t.stopping || t.stopped {
		p.mu.Unlock()
		return nil
	}
	t.stopping = true
	t.direction = "inactive"
	if t.mid == "" {
		t.stopped = true
	}
	p.mu.Unlock()
	t.receiver.track.Stop()
	p.updateNegotiationNeeded()
	return nil
}

// markStopped stops everything without negotiation (close, rejection).
func (t *Transceiver) markStopped() {
	p := t.pc
	p.mu.Lock()
	already := t.stopped
	t.stopping, t.stopped = true, true
	t.currentDirection = ""
	p.mu.Unlock()
	if !already {
		t.receiver.track.Stop()
		t.receiver.source.Stop()
	}
}

// Sender returns the sender.
func (t *Transceiver) Sender() *Sender { return t.sender }

// Receiver returns the receiver.
func (t *Transceiver) Receiver() *Receiver { return t.receiver }

// SetCodecPreferences orders and filters the codecs offered; nil or empty
// restores the default.
func (t *Transceiver) SetCodecPreferences(codecs []CodecCapability) error {
	p := t.pc
	if len(codecs) > 0 {
		caps := capabilities(p.probeFunc(), t.kind, false).Codecs
		caps = append(caps, capabilities(p.probeFunc(), t.kind, true).Codecs...)
		media := 0
		for _, c := range codecs {
			found := false
			for _, k := range caps {
				if strings.EqualFold(k.MimeType, c.MimeType) && k.ClockRate == c.ClockRate &&
					(c.Channels == 0 || k.Channels == c.Channels) && (c.SDPFmtpLine == "" || k.SDPFmtpLine == c.SDPFmtpLine) {
					found = true
					break
				}
			}
			if !found {
				return newErr("InvalidModificationError", "Invalid codec preferences: invalid codec with name \""+c.MimeType+"\".")
			}
			sub := strings.ToLower(c.MimeType)
			if !strings.HasSuffix(sub, "/rtx") && !strings.HasSuffix(sub, "/red") && !strings.HasSuffix(sub, "/ulpfec") {
				media++
			}
		}
		if media == 0 {
			return newErr("InvalidModificationError", "Invalid codec preferences: Missing codec from codec capabilities.")
		}
	}
	p.mu.Lock()
	t.codecPrefs = append([]CodecCapability(nil), codecs...)
	p.mu.Unlock()
	return nil
}

func (p *PeerConnection) probeFunc() CodecProbe {
	if p.env.Codecs != nil {
		return p.env.Codecs
	}
	return defaultProbe
}

// Sender is RTCRtpSender.
type Sender struct {
	t        *Transceiver
	track    *mstream.Track
	streams  []string
	trackID  string // msid track id (stable even when the track is replaced)
	ssrc     uint32
	rtxSSRC  uint32
	everUsed bool

	encodings []Encoding
	txnID     string

	// Legacy (SSRC) simulcast from a=ssrc-group:SIM in the applied local
	// description (SDP munging, as lib-jitsi-meet does): layer SSRCs low
	// to high and their FID (RTX) partners, 0 when none.
	sim, simRTX []uint32
	legacyEncs  bool // encodings were created for sim (reset when sim goes away)

	xform atomic.Pointer[TransformPort] // encoded transform (transform.go)
}

// layerActive reports whether encoding i (rid when simulcast) sends:
// active in the parameters and not paused by the answer (p.mu held).
func (s *Sender) layerActive(i int, rid string) bool {
	if rid != "" && slices.Contains(s.t.pausedRIDs, rid) {
		return false
	}
	if i < len(s.encodings) {
		return s.encodings[i].Active
	}
	return true
}

// Track returns the track being sent (nil when none).
func (s *Sender) Track() *mstream.Track {
	s.t.pc.mu.Lock()
	defer s.t.pc.mu.Unlock()
	return s.track
}

// ReplaceTrack swaps the track without renegotiation (the kinds must
// match).
func (s *Sender) ReplaceTrack(t *mstream.Track, done func(error)) {
	p := s.t.pc
	fail := func(e *Error) {
		if done != nil {
			p.env.post(func() { done(e) })
		}
	}
	if t != nil && t.Kind() != s.t.kind {
		fail(newErr("TypeError", "Kind of track does not match the sender's kind."))
		return
	}
	p.do(func() {
		p.mu.Lock()
		if s.t.stopping || s.t.stopped {
			p.mu.Unlock()
			fail(errState("The transceiver is stopped."))
			return
		}
		s.track = t
		if t != nil {
			s.everUsed = true
		}
		tc := p.tc
		p.mu.Unlock()
		if tc != nil {
			tc.senderTrackChanged(s)
		}
		if done != nil {
			p.env.post(func() { done(nil) })
		}
	}, func() { fail(errState("The RTCPeerConnection's signalingState is 'closed'.")) })
}

// Parameters returns the send parameters (getParameters).
func (s *Sender) Parameters() SendParameters {
	p := s.t.pc
	p.mu.Lock()
	defer p.mu.Unlock()
	s.txnID = newUUID()
	sp := SendParameters{TransactionID: s.txnID, Encodings: append([]Encoding(nil), s.encodings...),
		RTCPCName: p.cname, RTCPReducedSize: s.t.rtcpReducedSize, DegradationPreference: "balanced"}
	for _, c := range s.t.sendCodecs {
		sp.Codecs = append(sp.Codecs, CodecParameters{PayloadType: c.PT, MimeType: s.t.kind.String() + "/" + c.desc.SDPName,
			ClockRate: c.desc.ClockRate, Channels: c.desc.Channels, SDPFmtpLine: c.Fmtp})
	}
	for _, e := range s.t.sendExt {
		sp.HeaderExtensions = append(sp.HeaderExtensions, HeaderExtensionParameters{URI: e.URI, ID: e.ID})
	}
	return sp
}

// SetParameters applies send parameters (only the mutable fields: per
// encoding active, maxBitrate, maxFramerate, scaleResolutionDownBy,
// priority, scalabilityMode; degradationPreference).
func (s *Sender) SetParameters(sp SendParameters, done func(error)) {
	p := s.t.pc
	fail := func(e *Error) {
		if done != nil {
			p.env.post(func() { done(e) })
		}
	}
	p.mu.Lock()
	if s.t.stopping || s.t.stopped {
		p.mu.Unlock()
		fail(errState("The transceiver is stopped."))
		return
	}
	if s.txnID == "" || sp.TransactionID != s.txnID {
		p.mu.Unlock()
		fail(newErr("InvalidStateError", "Failed to execute 'setParameters' on 'RTCRtpSender': Read-only field modified in setParameters()."))
		return
	}
	if len(sp.Encodings) != len(s.encodings) {
		p.mu.Unlock()
		fail(newErr("InvalidModificationError", "Read-only field modified in setParameters()."))
		return
	}
	for i := range sp.Encodings {
		if sp.Encodings[i].RID != s.encodings[i].RID {
			p.mu.Unlock()
			fail(newErr("InvalidModificationError", "Read-only field modified in setParameters()."))
			return
		}
		if e := sp.Encodings[i]; (e.ScaleResolutionDownBy != 0 && e.ScaleResolutionDownBy < 1) || e.MaxBitrate < 0 || e.MaxFramerate < 0 {
			p.mu.Unlock()
			fail(newErr("RangeError", "Attempted to set RtpParameters with invalid values."))
			return
		}
	}
	s.encodings = append([]Encoding(nil), sp.Encodings...)
	s.txnID = ""
	tc := p.tc
	p.mu.Unlock()
	if tc != nil {
		p.do(func() { tc.senderParamsChanged(s) }, nil)
	}
	if done != nil {
		p.env.post(func() { done(nil) })
	}
}

// SetStreams changes the associated stream ids (negotiation needed).
func (s *Sender) SetStreams(ids ...string) error {
	p := s.t.pc
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if s.t.stopping || s.t.stopped {
		p.mu.Unlock()
		return errState("The transceiver is stopped.")
	}
	dedup := make([]string, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(dedup, id) {
			dedup = append(dedup, id)
		}
	}
	s.streams = dedup
	p.mu.Unlock()
	p.updateNegotiationNeeded()
	return nil
}

// Receiver is RTCRtpReceiver.
type Receiver struct {
	t      *Transceiver
	track  *mstream.Track
	source *remoteSource

	mu          sync.Mutex
	bufferDelay time.Duration

	xform atomic.Pointer[TransformPort] // encoded transform (transform.go)
}

// Track returns the remote track.
func (r *Receiver) Track() *mstream.Track { return r.track }

// Parameters returns the negotiated receive parameters (getParameters).
func (r *Receiver) Parameters() SendParameters {
	p := r.t.pc
	p.mu.Lock()
	defer p.mu.Unlock()
	sp := SendParameters{RTCPReducedSize: r.t.rtcpReducedSize}
	for _, c := range r.t.recvCodecs {
		sp.Codecs = append(sp.Codecs, CodecParameters{PayloadType: c.PT, MimeType: r.t.kind.String() + "/" + c.desc.SDPName,
			ClockRate: c.desc.ClockRate, Channels: c.desc.Channels, SDPFmtpLine: c.Fmtp})
	}
	for _, e := range r.t.recvExt {
		sp.HeaderExtensions = append(sp.HeaderExtensions, HeaderExtensionParameters{URI: e.URI, ID: e.ID})
	}
	return sp
}

// SetJitterBufferTarget sets the receiver's minimum playout delay.
func (r *Receiver) SetJitterBufferTarget(d time.Duration) {
	if d < 0 {
		d = 0
	}
	r.mu.Lock()
	r.bufferDelay = d
	r.mu.Unlock()
	if r.t == nil || r.t.pc == nil {
		return
	}
	p := r.t.pc
	p.mu.Lock()
	tc := p.tc
	p.mu.Unlock()
	if tc == nil {
		return
	}
	p.loop.do(func() {
		if tc.closed {
			return
		}
		if rx := tc.rx[r.t]; rx != nil && rx.neteq != nil {
			rx.neteq.SetMinimumDelay(d)
		}
	})
}

// remoteSource is the mstream.Source of a remote track: the receive path
// publishes decoded frames and audio to its sinks.
type remoteSource struct {
	kind mstream.Kind

	mu      sync.Mutex
	vsinks  map[mstream.VideoSink]mstream.Wants
	asinks  map[mstream.AudioSink]struct{}
	ended   bool
	onEnded []func()
	onMuted []func(bool)
	width   int
	height  int
	pull    audioPuller // the remote audio stream (neteq), nil until packets arrive
	chunk   []float32

	// Playout clock of a remote audio track: while the track has audio
	// sinks (a media element, a Web Audio source node), a 10 ms timer
	// pulls the jitter buffer and pushes the chunks to the sinks, which
	// render it (the element's output, its volume and mute).
	clock    rtc.Clock
	sched    rtc.Scheduler
	pullStop func() bool
	pullGen  int
	pullNext time.Time
}

// audioPuller is the playout side of the audio jitter buffer.
type audioPuller interface {
	GetAudio(now time.Time, out []float32) (muted bool)
}

func (s *remoteSource) setAudio(a audioPuller) {
	s.mu.Lock()
	s.pull = a
	s.mu.Unlock()
}

// GetAudio is the pull side of a remote audio track (audiodevice.PullSource:
// the render loop pulls 10 ms of 48 kHz stereo). The chunk is also given
// to the track's audio sinks. It reports false when nothing is playing.
func (s *remoteSource) GetAudio(now time.Time, out []float32) bool {
	s.mu.Lock()
	a := s.pull
	ended := s.ended
	s.mu.Unlock()
	if a == nil || ended {
		clear(out)
		return false
	}
	muted := a.GetAudio(now, out)
	s.mu.Lock()
	sinks := make([]mstream.AudioSink, 0, len(s.asinks))
	for k := range s.asinks {
		sinks = append(sinks, k)
	}
	s.mu.Unlock()
	if len(sinks) > 0 {
		c := &mstream.AudioChunk{Data: out, SampleRate: 48000, Channels: 2, Captured: now}
		for _, k := range sinks {
			k.OnAudio(c)
		}
	}
	return !muted
}

// publishVideo hands a decoded frame to the sinks.
func (s *remoteSource) publishVideo(f *video.Frame, at time.Time) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.width, s.height = f.Width, f.Height
	sinks := make([]mstream.VideoSink, 0, len(s.vsinks))
	for k := range s.vsinks {
		sinks = append(sinks, k)
	}
	s.mu.Unlock()
	for _, k := range sinks {
		k.OnFrame(f, at)
	}
}

var _ mstream.Source = (*remoteSource)(nil)

func newRemoteSource(kind mstream.Kind) *remoteSource { return &remoteSource{kind: kind} }

// startPullLocked arms the playout timer (mu held).
func (s *remoteSource) startPullLocked() {
	if s.kind != mstream.Audio || s.sched == nil || s.pullStop != nil || s.ended || len(s.asinks) == 0 {
		return
	}
	s.pullGen++
	s.pullNext = s.clock.Now().Add(audioTick)
	gen, buf := s.pullGen, make([]float32, 960) // 10 ms, 48 kHz stereo
	s.pullStop = s.sched.AfterFunc(audioTick, func() { s.pullTick(gen, buf) })
}

// stopPullLocked disarms it (mu held).
func (s *remoteSource) stopPullLocked() {
	if s.pullStop != nil {
		s.pullStop()
		s.pullStop = nil
	}
	s.pullGen++
}

const audioTick = 10 * time.Millisecond

func (s *remoteSource) pullTick(gen int, buf []float32) {
	s.mu.Lock()
	if gen != s.pullGen || s.ended || len(s.asinks) == 0 {
		s.mu.Unlock()
		return
	}
	now := s.clock.Now()
	// Pull every chunk that is due (bounded catch-up after a stall), then
	// re-arm for the next 10 ms boundary.
	n := 0
	for !s.pullNext.After(now) && n < 5 {
		s.pullNext = s.pullNext.Add(audioTick)
		n++
	}
	if now.Sub(s.pullNext) > 100*time.Millisecond || s.pullNext.Sub(now) > 2*audioTick {
		s.pullNext = now.Add(audioTick) // clock jump: resynchronise
	}
	s.pullStop = nil
	s.mu.Unlock()
	for i := 0; i < n; i++ {
		s.GetAudio(now, buf)
	}
	// Re-arm only after pulling, so ticks never overlap (sinks see one
	// producer goroutine at a time).
	s.mu.Lock()
	if gen == s.pullGen && !s.ended && len(s.asinks) > 0 && s.pullStop == nil {
		wait := s.pullNext.Sub(s.clock.Now())
		if wait < 0 {
			wait = 0
		}
		s.pullStop = s.sched.AfterFunc(wait, func() { s.pullTick(gen, buf) })
	}
	s.mu.Unlock()
}

func (s *remoteSource) Kind() mstream.Kind { return s.kind }
func (s *remoteSource) Label() string      { return "remote " + s.kind.String() }
func (s *remoteSource) Remote() bool       { return true }

func (s *remoteSource) AddVideoSink(k mstream.VideoSink, w mstream.Wants) {
	s.mu.Lock()
	if s.vsinks == nil {
		s.vsinks = map[mstream.VideoSink]mstream.Wants{}
	}
	s.vsinks[k] = w
	s.mu.Unlock()
}

func (s *remoteSource) RemoveVideoSink(k mstream.VideoSink) {
	s.mu.Lock()
	delete(s.vsinks, k)
	s.mu.Unlock()
}

func (s *remoteSource) AddAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	if s.asinks == nil {
		s.asinks = map[mstream.AudioSink]struct{}{}
	}
	s.asinks[k] = struct{}{}
	s.startPullLocked()
	s.mu.Unlock()
}

func (s *remoteSource) RemoveAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	delete(s.asinks, k)
	if len(s.asinks) == 0 {
		s.stopPullLocked()
	}
	s.mu.Unlock()
}

// hasVideoSinks reports whether anyone displays the track (undisplayed
// remote video is not decoded).
func (s *remoteSource) hasVideoSinks() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.vsinks) > 0
}

func (s *remoteSource) Capabilities() mstream.Capabilities { return mstream.Capabilities{} }

func (s *remoteSource) Settings() mstream.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return mstream.Settings{Width: s.width, Height: s.height}
}

func (s *remoteSource) Apply(c mstream.Constraints) error { return nil }

func (s *remoteSource) Stop() {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.stopPullLocked()
	fns := s.onEnded
	s.onEnded = nil
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func (s *remoteSource) OnEnded(fn func()) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		fn()
		return
	}
	s.onEnded = append(s.onEnded, fn)
	s.mu.Unlock()
}

func (s *remoteSource) OnMuted(fn func(bool)) {
	s.mu.Lock()
	s.onMuted = append(s.onMuted, fn)
	s.mu.Unlock()
}

// newUUID returns a random UUIDv4.
func newUUID() string {
	var b [16]byte
	u := randUint64()
	v := randUint64()
	for i := 0; i < 8; i++ {
		b[i] = byte(u >> (8 * i))
		b[8+i] = byte(v >> (8 * i))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	const hx = "0123456789abcdef"
	out := make([]byte, 0, 36)
	for i, c := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hx[c>>4], hx[c&15])
	}
	return string(out)
}

// ReadAudio pulls 10 ms of remote audio (480 frames of 48 kHz stereo) from
// the receiver's jitter buffer, as the audio render loop does; for
// receivers without an audio engine (tests, recorders).
func (r *Receiver) ReadAudio(now time.Time, out []float32) bool {
	return r.source.GetAudio(now, out)
}
