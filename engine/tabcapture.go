package engine

import (
	"image"
	"slices"
	"sync"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/media/mstream/capturesrc"
	"browser/platform"
)

// Capture sources built into the engine: "this tab" for getDisplayMedia
// (frames of the page's own rendering, no OS capture), and the default
// adapters from platform captures to mstream sources (capturesrc; an
// embedder may replace them with SetCaptureSources). Owner: PERM-UI.

// srcBase is the sink fan-out and end/mute bookkeeping shared by the
// built-in sources. Goroutine-safe.
type srcBase struct {
	kind  mstream.Kind
	label string

	mu      sync.Mutex
	vsinks  []mstream.VideoSink
	asinks  []mstream.AudioSink
	onEnded []func()
	onMuted []func(bool)
	ended   bool
	muted   bool
	set     mstream.Settings
}

func (s *srcBase) Kind() mstream.Kind              { return s.kind }
func (s *srcBase) Label() string                   { return s.label }
func (s *srcBase) Remote() bool                    { return false }
func (s *srcBase) Apply(mstream.Constraints) error { return nil }

func (s *srcBase) Capabilities() mstream.Capabilities {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := mstream.Capabilities{DeviceID: s.set.DeviceID, GroupID: s.set.GroupID}
	if s.kind == mstream.Video {
		c.Width = mstream.Range{Min: 1, Max: float64(max(1, s.set.Width))}
		c.Height = mstream.Range{Min: 1, Max: float64(max(1, s.set.Height))}
		c.FrameRate = mstream.Range{Min: 0, Max: s.set.FrameRate}
		c.ResizeMode = []string{"none"}
	} else {
		c.SampleRate = mstream.Range{Min: float64(s.set.SampleRate), Max: float64(s.set.SampleRate)}
		c.ChannelCount = mstream.Range{Min: float64(s.set.ChannelCount), Max: float64(s.set.ChannelCount)}
		c.EchoCancellation = []bool{false}
		c.AutoGainControl = []bool{false}
		c.NoiseSuppression = []bool{false}
	}
	return c
}

func (s *srcBase) Settings() mstream.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set
}

func (s *srcBase) AddVideoSink(k mstream.VideoSink, _ mstream.Wants) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.vsinks {
		if x == k {
			return
		}
	}
	if len(s.vsinks) < 64 {
		s.vsinks = append(s.vsinks, k)
	}
}

func (s *srcBase) RemoveVideoSink(k mstream.VideoSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, x := range s.vsinks {
		if x == k {
			s.vsinks = slices.Delete(s.vsinks, i, i+1) // clears the vacated slot
			return
		}
	}
}

func (s *srcBase) AddAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.asinks {
		if x == k {
			return
		}
	}
	if len(s.asinks) < 64 {
		s.asinks = append(s.asinks, k)
	}
}

func (s *srcBase) RemoveAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, x := range s.asinks {
		if x == k {
			s.asinks = slices.Delete(s.asinks, i, i+1)
			return
		}
	}
}

func (s *srcBase) OnEnded(fn func()) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		fn()
		return
	}
	s.onEnded = append(s.onEnded, fn)
	s.mu.Unlock()
}

func (s *srcBase) OnMuted(fn func(bool)) {
	s.mu.Lock()
	s.onMuted = append(s.onMuted, fn)
	s.mu.Unlock()
}

func (s *srcBase) isEnded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// end marks the source ended and runs the callbacks once.
func (s *srcBase) end() {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	fns := s.onEnded
	s.onEnded, s.vsinks, s.asinks = nil, nil, nil
	s.mu.Unlock()
	for _, fn := range fns {
		func() {
			defer func() { _ = recover() }()
			fn()
		}()
	}
}

func (s *srcBase) setMuted(m bool) {
	s.mu.Lock()
	if s.muted == m || s.ended {
		s.mu.Unlock()
		return
	}
	s.muted = m
	fns := append([]func(bool){}, s.onMuted...)
	s.mu.Unlock()
	for _, fn := range fns {
		func() {
			defer func() { _ = recover() }()
			fn(m)
		}()
	}
}

func (s *srcBase) deliverVideo(f *video.Frame, at time.Time) {
	s.mu.Lock()
	sinks := append([]mstream.VideoSink(nil), s.vsinks...)
	s.mu.Unlock()
	for _, k := range sinks {
		func() {
			defer func() { _ = recover() }()
			k.OnFrame(f, at)
		}()
	}
}

func (s *srcBase) deliverAudio(c *mstream.AudioChunk) {
	s.mu.Lock()
	sinks := append([]mstream.AudioSink(nil), s.asinks...)
	s.mu.Unlock()
	for _, k := range sinks {
		func() {
			defer func() { _ = recover() }()
			k.OnAudio(c)
		}()
	}
}

// ---------------------------------------------------------------------------
// This tab

// Tab capture limits.
const (
	tabCaptureFPS    = 15
	tabCaptureMaxFPS = 30
	tabCaptureMaxDim = 3840
)

// tabCaptureSource delivers the page's rendered frames (CSS content only,
// no browser chrome). While the tab is hidden nothing is rendered and the
// source is muted.
type tabCaptureSource struct {
	srcBase
	p    *Page
	stop chan struct{}
	once sync.Once
	busy bool   // a conversion is in flight (loop goroutine)
	seq  uint64 // paintSeq of the last delivered frame (loop goroutine)
}

func newTabCaptureSource(p *Page, c mstream.Constraints) *tabCaptureSource {
	fps := float64(tabCaptureFPS)
	if fr, ok := c.Basic["frameRate"]; ok {
		if fr.IdealNum != nil && *fr.IdealNum > 0 {
			fps = *fr.IdealNum
		}
		if fr.Max != nil && *fr.Max > 0 && *fr.Max < fps {
			fps = *fr.Max
		}
	}
	fps = min(max(fps, 1), tabCaptureMaxFPS)
	s := &tabCaptureSource{p: p, stop: make(chan struct{})}
	s.kind = mstream.Video
	s.label = "web-contents-media-stream://" + newToken()
	s.set = mstream.Settings{DeviceID: s.label, FrameRate: fps, DisplaySurface: "browser", ResizeMode: "none"}
	// the size is known before the first frame (getSettings right after
	// getDisplayMedia resolves): the last frame's, else the viewport's
	w, h := p.devW, p.devH
	if fr := p.frame; fr != nil {
		w, h = fr.Bounds().Dx(), fr.Bounds().Dy()
	}
	if w > 0 && h > 0 && w <= tabCaptureMaxDim && h <= tabCaptureMaxDim {
		s.set.Width, s.set.Height, s.set.AspectRatio = w, h, float64(w)/float64(h)
	}
	go s.run(time.Duration(float64(time.Second) / fps))
	return s
}

// ManagesLifetime: no; the registry stops the tab source after its last
// track.
func (s *tabCaptureSource) Stop() {
	s.once.Do(func() { close(s.stop) })
	s.end()
}

func (s *tabCaptureSource) run(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			if !s.p.post("media", s.grab) {
				s.Stop() // page closed
				return
			}
		}
	}
}

// grab copies the latest rendered frame (loop goroutine) and converts it
// off the loop.
func (s *tabCaptureSource) grab() {
	p := s.p
	if s.isEnded() || s.busy {
		return
	}
	if len(p.vlayers.comm) > 0 {
		// hardware video layers are holes in p.frame: repaint, and
		// updateVideoLayers puts the videos back in software while the
		// tab is captured (videolayer.go)
		p.invalidate()
	}
	fr := p.frame
	if p.hidden || fr == nil {
		s.setMuted(true)
		return
	}
	s.setMuted(false)
	if p.paintSeq == s.seq && s.seq != 0 {
		return
	}
	b := fr.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > tabCaptureMaxDim || h > tabCaptureMaxDim {
		return
	}
	s.seq = p.paintSeq
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		o := (y+b.Min.Y-fr.Rect.Min.Y)*fr.Stride + (b.Min.X-fr.Rect.Min.X)*4
		copy(pix[y*w*4:(y+1)*w*4], fr.Pix[o:o+w*4])
	}
	s.busy = true
	at := time.Now()
	go func() {
		defer p.post("media", func() { s.busy = false })
		f := video.NewI420(w, h)
		if err := video.ConvertToI420(f, &video.RawImage{Format: video.PixRGBA, Width: w, Height: h,
			Planes: [3][]byte{pix}, Strides: [3]int{w * 4}}); err != nil {
			return
		}
		s.mu.Lock()
		s.set.Width, s.set.Height = w, h
		if h > 0 {
			s.set.AspectRatio = float64(w) / float64(h)
		}
		s.mu.Unlock()
		s.deliverVideo(f, at)
	}()
}

// tabThumbnail returns a small copy of the page's last rendered frame for
// the picker (nil if none). Loop goroutine.
func (p *Page) tabThumbnail(maxSize image.Point) *image.RGBA {
	fr := p.frame
	if fr == nil || maxSize.X <= 0 || maxSize.Y <= 0 {
		return nil
	}
	b := fr.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	sc := min(float64(maxSize.X)/float64(w), float64(maxSize.Y)/float64(h), 1)
	tw, th := max(1, int(float64(w)*sc)), max(1, int(float64(h)*sc))
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		sy := b.Min.Y + y*h/th
		for x := 0; x < tw; x++ {
			sx := b.Min.X + x*w/tw
			si := fr.PixOffset(sx, sy)
			di := out.PixOffset(x, y)
			copy(out.Pix[di:di+4], fr.Pix[si:si+4])
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Platform captures: media/mstream/capturesrc

// builtinSources opens platform devices with capturesrc (constraint
// selection within the device, scaling, frame-rate decimation, audio
// processing settings). The engine has already chosen the device
// (pickDevice), so deviceId and groupId are dropped from the constraints
// (the page's ids are per-origin hashes the device list does not hold),
// and the device gets the group id the engine reports for it.
type builtinSources struct{}

func (builtinSources) Camera(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	dev.GroupID = groupOf(dev)
	return capturesrc.Sources{}.Camera(dev, withoutIDs(c))
}

func (builtinSources) Microphone(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	dev.GroupID = groupOf(dev)
	c = withoutIDs(c)
	// processing (echo cancellation, noise suppression, gain control)
	// runs in the process audio engine, against what pages play
	// (rtcaudio.go); unprocessed capture stays with capturesrc
	sel, oe := mstream.SelectSettings(capturesrc.Devices([]platform.DeviceInfo{dev}), mstream.Audio, c)
	if oe != nil {
		return nil, oe
	}
	if sel.Processing {
		return processedMic(dev, sel, c)
	}
	return capturesrc.Sources{}.Microphone(dev, c)
}

func (builtinSources) Display(vc platform.VideoCapture, label, surface string, c mstream.Constraints) (mstream.Source, error) {
	return capturesrc.Sources{}.Display(vc, label, surface, withoutIDs(c))
}

// withoutIDs copies c without its deviceId and groupId constraints.
func withoutIDs(c mstream.Constraints) mstream.Constraints {
	strip := func(cs mstream.ConstraintSet) mstream.ConstraintSet {
		_, d := cs["deviceId"]
		_, g := cs["groupId"]
		if !d && !g {
			return cs
		}
		out := make(mstream.ConstraintSet, len(cs))
		for k, v := range cs {
			if k != "deviceId" && k != "groupId" {
				out[k] = v
			}
		}
		return out
	}
	out := mstream.Constraints{Basic: strip(c.Basic)}
	if len(c.Advanced) > 0 {
		out.Advanced = make([]mstream.ConstraintSet, len(c.Advanced))
		for i, cs := range c.Advanced {
			out.Advanced[i] = strip(cs)
		}
	}
	return out
}
