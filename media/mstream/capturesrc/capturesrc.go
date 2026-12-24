// Package capturesrc turns platform capture devices into mstream sources
// and runs getUserMedia device selection over platform device lists.
//
// It is the only part of media/mstream that imports platform (design
// b.1: mstream itself is imported by rtc/pc and rtc/audiodevice, which
// must not depend on platform). Layering decision (WEB-MEDIA with
// CAPTURE, recorded in rtc/TODO.md): constraint selection lives in
// mstream over plain mstream.Device values; this package converts
// platform.DeviceInfo, opens the chosen device and wraps it.
//
// Owner: WEB-MEDIA (videoconferencing design, seat 12).
package capturesrc

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/platform"
)

// Devices converts platform devices into selection candidates (audio
// outputs are dropped).
func Devices(infos []platform.DeviceInfo) []mstream.Device {
	out := make([]mstream.Device, 0, len(infos))
	for _, d := range infos {
		md := mstream.Device{ID: d.ID, GroupID: d.GroupID, Label: d.Label, Facing: d.Facing,
			SampleRate: d.SampleRate, Channels: d.Channels}
		switch d.Kind {
		case platform.VideoInput:
			md.Kind = mstream.Video
			for _, f := range d.Formats {
				if f.Width > 0 && f.Height > 0 {
					md.Formats = append(md.Formats, mstream.Format{Width: f.Width, Height: f.Height, FPS: f.FPS})
				}
			}
			md.Formats = dedupeFormats(md.Formats)
		case platform.AudioInput:
			md.Kind = mstream.Audio
		default:
			continue
		}
		out = append(out, md)
	}
	return out
}

// dedupeFormats drops formats that differ only by pixel format (the
// converter hides it; platform.BestVideoFormat picks the cheapest).
func dedupeFormats(fs []mstream.Format) []mstream.Format {
	var out []mstream.Format
	for _, f := range fs {
		dup := false
		for _, g := range out {
			if g == f {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, f)
		}
	}
	return out
}

// SelectSettings is contract b.6's entry point over platform devices:
// the chosen backend device id and track settings, or the constraint
// that cannot be satisfied. (b.6 had no kind argument: the device list
// holds every kind, so the caller says which one it asks for.)
func SelectSettings(devs []platform.DeviceInfo, kind mstream.Kind, c mstream.Constraints) (device string, s mstream.Settings, err *mstream.OverconstrainedError) {
	sel, err := mstream.SelectSettings(Devices(devs), kind, c)
	if err != nil {
		return "", mstream.Settings{}, err
	}
	return sel.Device.ID, sel.Settings, nil
}

// ---------------------------------------------------------------- errors

// Error is a capture failure as the DOM reports it.
type Error struct {
	Name       string // NotAllowedError, NotFoundError, NotReadableError, OverconstrainedError, AbortError
	Message    string
	Constraint string // OverconstrainedError
}

func (e *Error) Error() string { return e.Name + ": " + e.Message }

// DOMError maps a platform capture error to the DOMException Chromium
// raises for getUserMedia.
func DOMError(err error, kind mstream.Kind) *Error {
	src := "video"
	if kind == mstream.Audio {
		src = "audio"
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, platform.ErrCaptureDenied):
		return &Error{Name: "NotAllowedError", Message: "Permission denied by system"}
	case errors.Is(err, platform.ErrDeviceNotFound), errors.Is(err, platform.ErrNoCapture):
		return &Error{Name: "NotFoundError", Message: "Requested device not found"}
	}
	var oe *mstream.OverconstrainedError
	if errors.As(err, &oe) {
		return &Error{Name: "OverconstrainedError", Constraint: oe.Constraint}
	}
	return &Error{Name: "NotReadableError", Message: "Could not start " + src + " source"}
}

// ---------------------------------------------------------------- request

// Request is a resolved getUserMedia request (the permission decision
// already made): what to open.
type Request struct {
	Audio, Video                       bool
	AudioConstraints, VideoConstraints mstream.Constraints
	// AudioDevice/VideoDevice restrict selection to one backend id (the
	// device the user picked in the prompt), "" for any.
	AudioDevice, VideoDevice string
	// Clock for synthetic sources (nil: real time).
	Now func() time.Time
}

// Open selects and opens the devices of r and returns one track per
// requested kind (audio first, as Chromium orders getTracks()). On
// failure nothing stays open.
func Open(r Request) ([]*mstream.Track, *Error) {
	infos, err := platform.Devices()
	if err != nil {
		return nil, DOMError(err, mstream.Video)
	}
	devs := Devices(infos)
	type pick struct {
		kind mstream.Kind
		sel  mstream.Selection
		c    mstream.Constraints
	}
	var picks []pick
	for _, k := range []struct {
		want bool
		kind mstream.Kind
		c    mstream.Constraints
		only string
	}{{r.Audio, mstream.Audio, r.AudioConstraints, r.AudioDevice}, {r.Video, mstream.Video, r.VideoConstraints, r.VideoDevice}} {
		if !k.want {
			continue
		}
		cands := devs
		if k.only != "" {
			cands = nil
			for _, d := range devs {
				if d.ID == k.only {
					cands = append(cands, d)
				}
			}
		}
		if !hasKind(cands, k.kind) {
			return nil, &Error{Name: "NotFoundError", Message: "Requested device not found"}
		}
		sel, oe := mstream.SelectSettings(cands, k.kind, k.c)
		if oe != nil {
			return nil, &Error{Name: "OverconstrainedError", Constraint: oe.Constraint}
		}
		picks = append(picks, pick{k.kind, sel, k.c})
	}
	var tracks []*mstream.Track
	for _, p := range picks {
		var src mstream.Source
		var err error
		var t *mstream.Track
		if p.kind == mstream.Audio {
			src, err = OpenMicrophone(p.sel)
		} else {
			src, err = openSharedCamera(p.sel.Device, p.c) // share.go
		}
		if err != nil {
			for _, t := range tracks {
				t.Stop()
			}
			return nil, DOMError(err, p.kind)
		}
		if p.kind == mstream.Audio {
			t = mstream.NewTrackFromSelection(src, p.sel, p.c)
		} else {
			t = mstream.NewTrack(src) // the view's selection (the shared format)
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func hasKind(devs []mstream.Device, k mstream.Kind) bool {
	for _, d := range devs {
		if d.Kind == k {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- camera

// VideoSource is a camera or screen capture as an mstream.Source: it
// converts every frame to I420 on the backend goroutine (only while some
// track consumes it) and hands it to the sinks.
type VideoSource struct {
	mstream.SourceBase
	cap      platform.VideoCapture
	label    string
	settings mstream.Settings
	caps     mstream.Capabilities
	initial

	mu      sync.Mutex
	stopped bool
	errs    int
}

// OpenCamera opens the camera of a video selection at its native format.
func OpenCamera(sel mstream.Selection) (*VideoSource, error) {
	f := sel.Format
	c, err := platform.OpenCamera(sel.Device.ID, platform.VideoFormat{Width: f.Width, Height: f.Height, FPS: f.FPS})
	if err != nil {
		return nil, err
	}
	return NewVideoSource(c, sel.Device, false)
}

// NewVideoSource wraps an open capture (camera or screen) and starts it.
func NewVideoSource(c platform.VideoCapture, d mstream.Device, display bool) (*VideoSource, error) {
	f := c.Format()
	s := &VideoSource{cap: c, label: d.Label}
	s.settings = mstream.Settings{DeviceID: d.ID, GroupID: d.GroupID, Width: f.Width, Height: f.Height,
		FrameRate: f.FPS, FacingMode: d.Facing, ResizeMode: mstream.ResizeNone}
	if f.Height > 0 {
		s.settings.AspectRatio = float64(f.Width) / float64(f.Height)
	}
	maxW, maxH, maxFPS := f.Width, f.Height, f.FPS
	for _, g := range d.Formats {
		maxW, maxH, maxFPS = max(maxW, g.Width), max(maxH, g.Height), max(maxFPS, g.FPS)
	}
	s.caps = mstream.Capabilities{DeviceID: d.ID, GroupID: d.GroupID,
		Width: mstream.Range{Min: 1, Max: float64(maxW)}, Height: mstream.Range{Min: 1, Max: float64(maxH)},
		AspectRatio: mstream.Range{Min: 1 / float64(max(maxH, 1)), Max: float64(maxW)},
		FrameRate:   mstream.Range{Min: 1, Max: maxFPS}, ResizeMode: []string{mstream.ResizeNone, mstream.ResizeCropAndScale}}
	if d.Facing != "" {
		s.caps.FacingMode = []string{d.Facing}
	} else {
		s.caps.FacingMode = []string{}
	}
	if display {
		s.caps.FacingMode = nil
	}
	if err := c.Start(s.deliver); err != nil {
		c.Close()
		return nil, err
	}
	go func() {
		<-c.Done()
		s.End()
	}()
	return s, nil
}

// maxConvertErrors ends the source after this many consecutive frames
// that could not be converted (a broken device).
const maxConvertErrors = 30

func (s *VideoSource) deliver(rf *platform.RawFrame) {
	if !s.HasSinks() {
		return
	}
	if err := rf.Validate(); err != nil {
		s.badFrame()
		return
	}
	src := &video.RawImage{Format: pixFormat(rf.Format.Pix), Width: rf.Format.Width, Height: rf.Format.Height,
		Planes: rf.Planes, Strides: rf.Strides, Rotation: rf.Rotation}
	f := &video.Frame{}
	if err := video.ConvertToI420(f, src); err != nil {
		s.badFrame()
		return
	}
	s.mu.Lock()
	s.errs = 0
	s.mu.Unlock()
	s.DeliverVideo(f, rf.Captured)
}

func (s *VideoSource) badFrame() {
	s.mu.Lock()
	s.errs++
	bad := s.errs >= maxConvertErrors
	s.mu.Unlock()
	if bad {
		s.Stop()
	}
}

func pixFormat(p platform.PixelFormat) video.PixelFormat {
	switch p {
	case platform.PixI420:
		return video.PixI420
	case platform.PixNV12:
		return video.PixNV12
	case platform.PixNV21:
		return video.PixNV21
	case platform.PixYUY2:
		return video.PixYUY2
	case platform.PixUYVY:
		return video.PixUYVY
	case platform.PixMJPEG:
		return video.PixMJPEG
	case platform.PixBGRA:
		return video.PixBGRA
	case platform.PixRGBA:
		return video.PixRGBA
	case platform.PixRGB24:
		return video.PixRGB24
	}
	return video.PixelFormat(-1)
}

func (s *VideoSource) Kind() mstream.Kind                 { return mstream.Video }
func (s *VideoSource) Label() string                      { return s.label }
func (s *VideoSource) Remote() bool                       { return false }
func (s *VideoSource) Capabilities() mstream.Capabilities { return s.caps }
func (s *VideoSource) Settings() mstream.Settings         { return s.settings }
func (s *VideoSource) Apply(c mstream.Constraints) error  { return nil }

// Stop closes the device.
func (s *VideoSource) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()
	s.cap.Close()
	s.End()
}

// Err is why the capture ended (nil after Stop).
func (s *VideoSource) Err() error { return s.cap.Err() }

// ---------------------------------------------------------------- microphone

// AudioSource is a microphone as an mstream.Source: a reader goroutine
// pulls 10 ms buffers and hands them to the sinks.
type AudioSource struct {
	mstream.SourceBase
	cap      platform.AudioCapture
	label    string
	settings mstream.Settings
	caps     mstream.Capabilities
	initial

	mu      sync.Mutex
	stopped bool
	done    chan struct{}
}

// OpenMicrophone opens the microphone of an audio selection. When the
// selection runs audio processing the OS is asked for its communications
// path (the process audio engine, rtc/audiodevice, replaces this source
// once it lands).
func OpenMicrophone(sel mstream.Selection) (*AudioSource, error) {
	st := sel.Settings
	c, err := platform.OpenAudioInput(platform.AudioCaptureConfig{DeviceID: sel.Device.ID, SampleRate: st.SampleRate,
		Channels: st.ChannelCount, Voice: sel.Processing})
	if err != nil {
		return nil, err
	}
	return NewAudioSource(c, sel.Device, st), nil
}

// NewAudioSource wraps an open capture and starts its reader.
func NewAudioSource(c platform.AudioCapture, d mstream.Device, st mstream.Settings) *AudioSource {
	cfg := c.Config()
	st.SampleRate, st.ChannelCount = cfg.SampleRate, cfg.Channels
	if st.SampleSize == 0 {
		st.SampleSize = mstream.DefaultSampleSize
	}
	if st.Latency == 0 {
		st.Latency = mstream.DefaultAudioLatency
	}
	st.DeviceID, st.GroupID = d.ID, d.GroupID
	s := &AudioSource{cap: c, label: d.Label, settings: st, done: make(chan struct{})}
	nativeRate := float64(max(d.SampleRate, 1))
	if d.SampleRate <= 0 {
		nativeRate = float64(cfg.SampleRate)
	}
	s.caps = mstream.Capabilities{DeviceID: d.ID, GroupID: d.GroupID,
		SampleRate:       mstream.Range{Min: min(nativeRate, mstream.ProcessedSampleRate), Max: max(nativeRate, mstream.ProcessedSampleRate)},
		SampleSize:       mstream.Range{Min: mstream.DefaultSampleSize, Max: mstream.DefaultSampleSize},
		ChannelCount:     mstream.Range{Min: 1, Max: float64(max(d.Channels, 1, cfg.Channels))},
		Latency:          mstream.Range{Min: st.Latency, Max: st.Latency},
		EchoCancellation: []bool{true, false}, EchoCancellationModes: []string{"remote-only"},
		AutoGainControl: []bool{true, false}, NoiseSuppression: []bool{true, false}, VoiceIsolation: []bool{false}}
	if d.NoProcessing {
		s.caps.EchoCancellation, s.caps.EchoCancellationModes = []bool{false}, nil
		s.caps.AutoGainControl, s.caps.NoiseSuppression = []bool{false}, []bool{false}
	}
	go s.run()
	return s
}

func (s *AudioSource) run() {
	defer close(s.done)
	cfg := s.cap.Config()
	frames := cfg.Frames
	if frames <= 0 {
		frames = cfg.SampleRate / 100
	}
	buf := make([]float32, frames*cfg.Channels)
	for {
		n, err := s.cap.Read(buf)
		if err != nil {
			s.End()
			return
		}
		if n <= 0 {
			continue
		}
		// Latency is the age of the next frame Read would return: the
		// first frame of this buffer is that plus the buffer's duration
		_, at := s.cap.Position()
		if at.IsZero() {
			at = time.Now()
		}
		captured := at.Add(-s.cap.Latency() - time.Duration(n/cfg.Channels)*time.Second/time.Duration(cfg.SampleRate))
		ch := mstream.AudioChunk{Data: buf[:n], SampleRate: cfg.SampleRate, Channels: cfg.Channels, Captured: captured}
		s.DeliverAudio(&ch)
	}
}

func (s *AudioSource) Kind() mstream.Kind                 { return mstream.Audio }
func (s *AudioSource) Label() string                      { return s.label }
func (s *AudioSource) Remote() bool                       { return false }
func (s *AudioSource) Capabilities() mstream.Capabilities { return s.caps }
func (s *AudioSource) Settings() mstream.Settings         { return s.settings }
func (s *AudioSource) Apply(c mstream.Constraints) error  { return nil }

// Stop closes the device and waits (bounded) for the reader.
func (s *AudioSource) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()
	s.cap.Close()
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
	s.End()
}

// String describes the source (debugging).
func (s *AudioSource) String() string {
	return fmt.Sprintf("mic %s %d Hz x%d", s.settings.DeviceID, s.settings.SampleRate, s.settings.ChannelCount)
}

// ---------------------------------------------------------------- engine adapters

// initial carries the selection a source was opened for
// (mstream.InitialTrackSource).
type initial struct {
	sel  mstream.Selection
	cons mstream.Constraints
	ok   bool
}

func (i *initial) setInitial(sel mstream.Selection, c mstream.Constraints) {
	i.sel, i.cons, i.ok = sel, c, true
}

// InitialTrack implements mstream.InitialTrackSource.
func (i *initial) InitialTrack() (mstream.Selection, mstream.Constraints, bool) {
	return i.sel, i.cons, i.ok
}

// Sources builds sources for devices the engine already chose
// (engine.CaptureSources: engine.SetCaptureSources(capturesrc.Sources{})).
// Constraint selection runs within the device; tracks made with
// mstream.NewTrack get the selected settings and scaling.
type Sources struct{}

// Camera opens dev at the format selected for c, or shares it when it
// is already open (share.go).
func (Sources) Camera(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	devs := Devices([]platform.DeviceInfo{dev})
	if len(devs) != 1 || devs[0].Kind != mstream.Video {
		return nil, platform.ErrDeviceNotFound
	}
	// an open camera is shared (share.go)
	return openSharedCamera(devs[0], c)
}

// Microphone opens dev with the settings selected for c.
func (Sources) Microphone(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	devs := Devices([]platform.DeviceInfo{dev})
	sel, oe := mstream.SelectSettings(devs, mstream.Audio, c)
	if oe != nil {
		return nil, oe
	}
	s, err := OpenMicrophone(sel)
	if err != nil {
		return nil, err
	}
	s.setInitial(sel, c)
	return s, nil
}

// Display wraps an opened screen, window or tab capture; c (max/ideal
// only, checked by the binding) scales it down.
func (Sources) Display(vc platform.VideoCapture, label, surface string, c mstream.Constraints) (mstream.Source, error) {
	f := vc.Format()
	d := mstream.Device{ID: "screen:" + surface, Kind: mstream.Video, Label: label, Display: true,
		Formats: []mstream.Format{{Width: f.Width, Height: f.Height, FPS: f.FPS}}}
	s, err := NewVideoSource(vc, d, true)
	if err != nil {
		return nil, err
	}
	s.settings.DisplaySurface, s.settings.LogicalSurface = surface, true
	s.settings.FacingMode, s.caps.DisplaySurface = "", surface
	if sel, oe := mstream.SelectTrackSettings(d, d.Formats[0], c); oe == nil {
		sel.Settings.DisplaySurface, sel.Settings.LogicalSurface, sel.Settings.FacingMode = surface, true, ""
		s.setInitial(sel, c)
	}
	return s, nil
}
