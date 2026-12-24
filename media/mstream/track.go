package mstream

import (
	"crypto/rand"
	"fmt"
	"image"
	"sync"
	"time"

	"browser/media/codec/video"
)

// ReadyState of a track.
type ReadyState int

// Ready states.
const (
	Live ReadyState = iota
	Ended
)

func (s ReadyState) String() string {
	if s == Ended {
		return "ended"
	}
	return "live"
}

// Track is a MediaStreamTrack's Go side. Goroutine-safe.
//
// A track consumes its source only while it has sinks of its own
// (AddVideoSink/AddAudioSink): it then registers itself as a sink of the
// source and adapts each frame to its settings (crop and scale to the
// target size, frame-rate decimation) or, while disabled, replaces it by
// black frames and silence. Stopping the last track of a local source
// stops the source (closes the device).
type Track struct {
	id   string
	kind Kind
	src  Source

	mu             sync.Mutex
	label          string
	enabled        bool
	muted          bool
	state          ReadyState
	stoppedLocally bool
	contentHint    string
	onEnded        []func()
	onMute         []func(bool)

	constraints Constraints
	settings    Settings
	adapter     AdapterSettings
	hasSettings bool

	vsinks   []VideoSink
	asinks   []AudioSink
	attached bool
	tv       *trackVideo
	ta       *trackAudio
}

// InitialTrackSource is an optional Source extension: a source opened for
// a constraint selection (getUserMedia) gives NewTrack the selected
// settings, scaling and constraints of its tracks.
type InitialTrackSource interface {
	InitialTrack() (sel Selection, c Constraints, ok bool)
}

// NewTrack returns a live, enabled track of src with the source's
// settings (or the selection of an InitialTrackSource).
func NewTrack(src Source) *Track {
	t := &Track{id: newID(), enabled: true}
	if src != nil {
		t.src, t.kind, t.label = src, src.Kind(), src.Label()
		if is, ok := src.(InitialTrackSource); ok {
			if sel, c, ok := is.InitialTrack(); ok {
				t.constraints, t.settings, t.adapter, t.hasSettings = c, sel.Settings, sel.Adapter, true
			}
		}
		retain(src, t)
	}
	return t
}

// NewTrackFromSelection returns a track of src with the settings chosen
// by SelectSettings for constraints c (getUserMedia).
func NewTrackFromSelection(src Source, sel Selection, c Constraints) *Track {
	t := NewTrack(src)
	t.mu.Lock()
	t.constraints, t.settings, t.adapter, t.hasSettings = c, sel.Settings, sel.Adapter, true
	t.mu.Unlock()
	return t
}

// ID is the track id (a UUID).
func (t *Track) ID() string { return t.id }

// Kind is audio or video.
func (t *Track) Kind() Kind { return t.kind }

// Source returns the producing source.
func (t *Track) Source() Source { return t.src }

// Label returns the label.
func (t *Track) Label() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.label
}

// SetLabel replaces the label (remote tracks, Web Audio destinations).
func (t *Track) SetLabel(l string) {
	t.mu.Lock()
	t.label = l
	t.mu.Unlock()
}

// Enabled reports the enabled flag (false: black frames and silence).
func (t *Track) Enabled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.enabled
}

// SetEnabled sets the enabled flag.
func (t *Track) SetEnabled(v bool) {
	t.mu.Lock()
	t.enabled = v
	t.mu.Unlock()
}

// Muted reports whether the source currently delivers no media.
func (t *Track) Muted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.muted
}

// SetMuted is called by the source adapter; it runs the OnMute callbacks
// when the state changes.
func (t *Track) SetMuted(v bool) {
	t.mu.Lock()
	if t.muted == v || t.state == Ended {
		t.mu.Unlock()
		return
	}
	t.muted = v
	fns := append([]func(bool){}, t.onMute...)
	t.mu.Unlock()
	for _, fn := range fns {
		fn(v)
	}
}

// OnMute registers fn to run (on the source's goroutine) when the track
// becomes muted or unmuted.
func (t *Track) OnMute(fn func(muted bool)) {
	t.mu.Lock()
	t.onMute = append(t.onMute, fn)
	t.mu.Unlock()
}

// ReadyState returns live or ended.
func (t *Track) ReadyState() ReadyState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// StoppedLocally reports that the track ended through Stop (no "ended"
// event fires then), not because its source ended.
func (t *Track) StoppedLocally() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stoppedLocally
}

// ContentHint returns the content hint ("", "motion", "detail", "text",
// "speech", "music").
func (t *Track) ContentHint() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.contentHint
}

// SetContentHint sets the content hint.
func (t *Track) SetContentHint(h string) {
	t.mu.Lock()
	t.contentHint = h
	t.mu.Unlock()
}

// OnEnded registers fn to run once when the track ends (Stop, or the
// source ended; StoppedLocally tells which).
func (t *Track) OnEnded(fn func()) {
	t.mu.Lock()
	if t.state == Ended {
		t.mu.Unlock()
		fn()
		return
	}
	t.onEnded = append(t.onEnded, fn)
	t.mu.Unlock()
}

// Settings returns the track's settings: the source's, with the size,
// frame rate and resize mode of this track for video.
func (t *Track) Settings() Settings {
	var s Settings
	if t.src != nil {
		s = t.src.Settings()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hasSettings {
		ts := t.settings
		if t.kind == Video {
			s.Width, s.Height, s.AspectRatio, s.FrameRate, s.ResizeMode = ts.Width, ts.Height, ts.AspectRatio, ts.FrameRate, ts.ResizeMode
		} else {
			dev, grp := s.DeviceID, s.GroupID
			s = ts
			if s.DeviceID == "" {
				s.DeviceID, s.GroupID = dev, grp
			}
		}
	}
	return s
}

// Capabilities returns the source's capabilities.
func (t *Track) Capabilities() Capabilities {
	if t.src == nil {
		return Capabilities{}
	}
	return t.src.Capabilities()
}

// Constraints returns the constraints last applied (getConstraints).
func (t *Track) Constraints() Constraints {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.constraints
}

// Adapter returns the video adapter settings.
func (t *Track) Adapter() AdapterSettings {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.adapter
}

// ApplyConstraints implements applyConstraints. Video tracks pick a new
// size, frame rate and resize mode within the source's native format;
// audio sources cannot be reconfigured, so their current settings must
// satisfy the mandatory values. On failure nothing changes. Empty
// constraints keep the current settings (Chromium).
func (t *Track) ApplyConstraints(c Constraints) *OverconstrainedError {
	if t.ReadyState() == Ended {
		t.mu.Lock()
		t.constraints = c
		t.mu.Unlock()
		return nil
	}
	if c.Empty() {
		t.mu.Lock()
		t.constraints = c
		t.mu.Unlock()
		return nil
	}
	if t.kind == Audio {
		if err := CheckAudioSettings(t.Settings(), c); err != nil {
			return err
		}
		t.mu.Lock()
		t.constraints = c
		t.mu.Unlock()
		return nil
	}
	if f, ok := t.reconfigTarget(c); ok {
		// the only track of an unshared device: switch its native
		// format (reconfig.go); on failure the device keeps its mode
		_, _ = t.src.(Reconfigurable).Reconfigure(f)
	}
	var ss Settings
	if t.src != nil {
		ss = t.src.Settings()
	}
	if ss.Width <= 0 || ss.Height <= 0 {
		ss.Width, ss.Height, ss.FrameRate = DefaultFormat.Width, DefaultFormat.Height, DefaultFormat.FPS
	}
	d := Device{ID: ss.DeviceID, GroupID: ss.GroupID, Facing: ss.FacingMode, Kind: Video}
	sel, err := SelectTrackSettings(d, Format{ss.Width, ss.Height, ss.FrameRate}, c)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.constraints, t.settings, t.adapter, t.hasSettings = c, sel.Settings, sel.Adapter, true
	attached := t.attached && t.kind == Video
	tv := t.tv
	w := t.wantsLocked()
	t.mu.Unlock()
	if attached && t.src != nil {
		t.src.AddVideoSink(tv, w)
	}
	return nil
}

// SetSettings replaces the track settings (sources without constraint
// selection: remote receivers, canvas capture).
func (t *Track) SetSettings(s Settings) {
	t.mu.Lock()
	t.settings, t.hasSettings = s, true
	t.mu.Unlock()
}

// Clone returns a new live track of the same source with the same
// enabled flag, content hint, constraints and settings.
func (t *Track) Clone() *Track {
	c := NewTrack(t.src)
	t.mu.Lock()
	c.label, c.enabled, c.contentHint, c.kind = t.label, t.enabled, t.contentHint, t.kind
	c.constraints, c.settings, c.adapter, c.hasSettings = t.constraints, t.settings, t.adapter, t.hasSettings
	ended := t.state == Ended
	t.mu.Unlock()
	if ended || LiveTracks(t.src) > MaxTracksPerSource {
		c.end(true) // a clone past the bound starts ended
	}
	return c
}

// MaxTracksPerSource bounds the live tracks (clones) of one source; a
// clone past it is born ended.
const MaxTracksPerSource = 4096

// Stop ends the track; stopping the last live track of a local source
// stops the source.
func (t *Track) Stop() { t.end(true) }

// endFromSource ends the track because its source ended.
func (t *Track) endFromSource() { t.end(false) }

func (t *Track) end(local bool) {
	t.mu.Lock()
	if t.state == Ended {
		t.mu.Unlock()
		return
	}
	t.state = Ended
	t.stoppedLocally = local
	fns := t.onEnded
	t.onEnded = nil
	t.onMute = nil
	attached := t.attached
	t.attached = false
	t.vsinks, t.asinks = nil, nil
	tv, ta := t.tv, t.ta
	t.mu.Unlock()
	if attached && t.src != nil {
		if tv != nil {
			t.src.RemoveVideoSink(tv)
		}
		if ta != nil {
			t.src.RemoveAudioSink(ta)
		}
	}
	if t.src != nil {
		release(t.src, t)
	}
	for _, fn := range fns {
		fn()
	}
}

// ---------------------------------------------------------------- sinks

// AddVideoSink attaches a consumer of the track's (adapted) frames, a
// comparable value (sinkeq.go). The first sink makes the track consume
// its source.
func (t *Track) AddVideoSink(s VideoSink) {
	if s == nil || t.kind != Video || !comparableSink(s) {
		return
	}
	t.mu.Lock()
	if t.state == Ended {
		t.mu.Unlock()
		return
	}
	for _, x := range t.vsinks {
		if sameSink(x, s) {
			t.mu.Unlock()
			return
		}
	}
	t.vsinks = append(t.vsinks[:len(t.vsinks):len(t.vsinks)], s)
	t.attachLocked()
}

// RemoveVideoSink detaches s.
func (t *Track) RemoveVideoSink(s VideoSink) {
	t.mu.Lock()
	for i, x := range t.vsinks {
		if sameSink(x, s) {
			t.vsinks = removeAt(t.vsinks, i)
			break
		}
	}
	t.detachIfIdleLocked()
}

// AddAudioSink attaches a consumer of the track's audio.
func (t *Track) AddAudioSink(s AudioSink) {
	if s == nil || t.kind != Audio || !comparableSink(s) {
		return
	}
	t.mu.Lock()
	if t.state == Ended {
		t.mu.Unlock()
		return
	}
	for _, x := range t.asinks {
		if sameSink(x, s) {
			t.mu.Unlock()
			return
		}
	}
	t.asinks = append(t.asinks[:len(t.asinks):len(t.asinks)], s)
	t.attachLocked()
}

// RemoveAudioSink detaches s.
func (t *Track) RemoveAudioSink(s AudioSink) {
	t.mu.Lock()
	for i, x := range t.asinks {
		if sameSink(x, s) {
			t.asinks = removeAt(t.asinks, i)
			break
		}
	}
	t.detachIfIdleLocked()
}

func (t *Track) wantsLocked() Wants {
	return Wants{MaxWidth: t.adapter.TargetWidth, MaxHeight: t.adapter.TargetHeight, MaxFPS: t.adapter.MaxFPS}
}

// attachLocked registers the track with its source (unlocks t.mu).
func (t *Track) attachLocked() {
	if t.attached || t.src == nil {
		t.mu.Unlock()
		return
	}
	t.attached = true
	if t.kind == Video {
		if t.tv == nil {
			t.tv = &trackVideo{t: t}
		}
		tv, w := t.tv, t.wantsLocked()
		t.mu.Unlock()
		t.src.AddVideoSink(tv, w)
		return
	}
	if t.ta == nil {
		t.ta = &trackAudio{t: t}
	}
	ta := t.ta
	t.mu.Unlock()
	t.src.AddAudioSink(ta)
}

// detachIfIdleLocked unregisters from the source when no sink is left
// (unlocks t.mu).
func (t *Track) detachIfIdleLocked() {
	if !t.attached || len(t.vsinks) > 0 || len(t.asinks) > 0 || t.src == nil {
		t.mu.Unlock()
		return
	}
	t.attached = false
	tv, ta := t.tv, t.ta
	t.mu.Unlock()
	if tv != nil {
		t.src.RemoveVideoSink(tv)
	}
	if ta != nil {
		t.src.RemoveAudioSink(ta)
	}
}

// trackVideo is the track's sink on its source: it adapts frames.
type trackVideo struct {
	t *Track

	// producer-goroutine state (one source delivers at a time)
	mu    sync.Mutex
	next  time.Time     // decimation: when the next frame is due
	last  time.Time     // capture time of the previous source frame
	delta time.Duration // source frame interval estimate
	black *video.Frame
}

// keep implements frame-rate decimation: frames are due every 1/maxFPS
// on a fixed schedule, and a source frame is kept when it is the one
// closest to the next due time (within half a source interval).
func (v *trackVideo) keep(captured time.Time, maxFPS float64) bool {
	interval := time.Duration(float64(time.Second) / maxFPS)
	if !v.last.IsZero() {
		if d := captured.Sub(v.last); d > 0 && d < 2*time.Second {
			v.delta = d
		}
	}
	v.last = captured
	if v.next.IsZero() || captured.Sub(v.next) > interval || v.next.Sub(captured) > 2*time.Second {
		// first frame, a gap, or a clock jump: restart the schedule
		v.next = captured.Add(interval)
		return true
	}
	if captured.Add(v.delta / 2).Before(v.next) {
		return false
	}
	v.next = v.next.Add(interval)
	return true
}

func (v *trackVideo) OnFrame(f *video.Frame, captured time.Time) {
	t := v.t
	t.mu.Lock()
	if t.state == Ended || len(t.vsinks) == 0 {
		t.mu.Unlock()
		return
	}
	sinks, ad, enabled := t.vsinks, t.adapter, t.enabled
	t.mu.Unlock()
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return
	}
	v.mu.Lock()
	if ad.MaxFPS > 0 && !v.keep(captured, ad.MaxFPS) {
		v.mu.Unlock()
		return
	}
	w, h := ad.DesiredSize(f.Width, f.Height)
	out := f
	switch {
	case !enabled:
		if v.black == nil || v.black.Width != w || v.black.Height != h {
			v.black = video.NewI420(w, h)
		}
		out = v.black
	case w != f.Width || h != f.Height:
		if f.BitDepth == 8 && f.ChromaShiftX == 1 && f.ChromaShiftY == 1 {
			// frames are immutable once delivered: scale into a new frame
			dst := &video.Frame{Width: w, Height: h}
			video.ScaleI420(dst, f, centerCrop(f.Width, f.Height, w, h), video.ScaleBilinear)
			dst.PTS, dst.Duration, dst.Color = f.PTS, f.Duration, f.Color
			out = dst
		}
	}
	v.mu.Unlock()
	if out == nil {
		return
	}
	for _, s := range sinks {
		s.OnFrame(out, captured)
	}
}

// centerCrop returns the centred region of a sw x sh frame with the
// aspect ratio of dw x dh (Chromium crops to the target aspect, then
// scales).
func centerCrop(sw, sh, dw, dh int) image.Rectangle {
	// compare sw/sh with dw/dh in integers
	if int64(sw)*int64(dh) > int64(dw)*int64(sh) {
		cw := int(int64(sh) * int64(dw) / int64(dh))
		cw = max(1, min(cw, sw))
		x := (sw - cw) / 2
		return image.Rect(x, 0, x+cw, sh)
	}
	ch := int(int64(sw) * int64(dh) / int64(dw))
	ch = max(1, min(ch, sh))
	y := (sh - ch) / 2
	return image.Rect(0, y, sw, y+ch)
}

// trackAudio is the track's sink on its source: silence while disabled.
type trackAudio struct {
	t       *Track
	mu      sync.Mutex
	silence []float32
}

func (a *trackAudio) OnAudio(c *AudioChunk) {
	t := a.t
	t.mu.Lock()
	if t.state == Ended || len(t.asinks) == 0 {
		t.mu.Unlock()
		return
	}
	sinks, enabled := t.asinks, t.enabled
	t.mu.Unlock()
	if c == nil {
		return
	}
	out := c
	var tmp AudioChunk
	if !enabled {
		a.mu.Lock()
		if cap(a.silence) < len(c.Data) {
			a.silence = make([]float32, len(c.Data))
		}
		s := a.silence[:len(c.Data)]
		clear(s)
		a.mu.Unlock()
		tmp = *c
		tmp.Data = s
		out = &tmp
	}
	for _, s := range sinks {
		s.OnAudio(out)
	}
}

// ---------------------------------------------------------------- source refs

// srcRef is the shared state of the tracks of one source.
type srcRef struct {
	tracks map[*Track]struct{}
}

var (
	refsMu sync.Mutex
	refs   = map[Source]*srcRef{}
)

func retain(src Source, t *Track) {
	refsMu.Lock()
	r := refs[src]
	first := r == nil
	if first {
		r = &srcRef{tracks: map[*Track]struct{}{}}
		refs[src] = r
	}
	r.tracks[t] = struct{}{}
	refsMu.Unlock()
	if first {
		src.OnEnded(func() { sourceEnded(src) })
		src.OnMuted(func(m bool) { sourceMuted(src, m) })
	}
}

func tracksOf(src Source) []*Track {
	refsMu.Lock()
	defer refsMu.Unlock()
	r := refs[src]
	if r == nil {
		return nil
	}
	out := make([]*Track, 0, len(r.tracks))
	for t := range r.tracks {
		out = append(out, t)
	}
	return out
}

func sourceEnded(src Source) {
	for _, t := range tracksOf(src) {
		t.endFromSource()
	}
	refsMu.Lock()
	delete(refs, src)
	refsMu.Unlock()
}

func sourceMuted(src Source, m bool) {
	for _, t := range tracksOf(src) {
		t.SetMuted(m)
	}
}

// release drops t; the last track of a local source stops it.
func release(src Source, t *Track) {
	refsMu.Lock()
	r := refs[src]
	last := false
	if r != nil {
		delete(r.tracks, t)
		if len(r.tracks) == 0 {
			delete(refs, src)
			last = true
		}
	}
	refsMu.Unlock()
	if last && !src.Remote() {
		src.Stop()
	}
}

// LiveTracks returns how many live tracks use src (tests, capture
// indicators).
func LiveTracks(src Source) int {
	refsMu.Lock()
	defer refsMu.Unlock()
	if r := refs[src]; r != nil {
		return len(r.tracks)
	}
	return 0
}

// ---------------------------------------------------------------- stream

// Stream is a MediaStream's Go side: an id and a set of tracks.
// Goroutine-safe.
type Stream struct {
	id string

	mu     sync.Mutex
	tracks []*Track
}

// MaxStreamTracks bounds the tracks of one stream (addTrack from a page).
const MaxStreamTracks = 1024

// NewStream returns a stream with a fresh id holding tracks.
func NewStream(tracks ...*Track) *Stream {
	return NewStreamWithID(newID(), tracks...)
}

// NewStreamWithID returns a stream with a given id (remote streams take
// the msid stream id).
func NewStreamWithID(id string, tracks ...*Track) *Stream {
	s := &Stream{id: id}
	for _, t := range tracks {
		s.AddTrack(t)
	}
	return s
}

// ID returns the stream id.
func (s *Stream) ID() string { return s.id }

// Tracks returns the tracks in insertion order.
func (s *Stream) Tracks() []*Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Track(nil), s.tracks...)
}

// AddTrack adds t unless present (or the stream is full); it reports
// whether t was added.
func (s *Stream) AddTrack(t *Track) bool {
	if t == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.tracks {
		if x == t {
			return false
		}
	}
	if len(s.tracks) >= MaxStreamTracks {
		return false
	}
	s.tracks = append(s.tracks, t)
	return true
}

// RemoveTrack removes t; it reports whether t was there.
func (s *Stream) RemoveTrack(t *Track) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, x := range s.tracks {
		if x == t {
			s.tracks = removeAt(s.tracks, i)
			return true
		}
	}
	return false
}

// Active reports whether any track is live.
func (s *Stream) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tracks {
		if t.ReadyState() == Live {
			return true
		}
	}
	return false
}

// newID returns a random UUIDv4 string.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
