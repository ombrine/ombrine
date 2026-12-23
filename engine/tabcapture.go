package engine

import (
	"image"
	"sync"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/platform"
)

// Capture sources built into the engine: "this tab" for getDisplayMedia
// (frames of the page's own rendering, no OS capture), and minimal
// adapters from platform captures to mstream sources, used until WEB-MEDIA
// registers its own (SetCaptureSources). Owner: PERM-UI.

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
			s.vsinks = append(s.vsinks[:i], s.vsinks[i+1:]...)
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
			s.asinks = append(s.asinks[:i], s.asinks[i+1:]...)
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
	s.set = mstream.Settings{FrameRate: fps, DisplaySurface: "browser", ResizeMode: "none"}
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
// Built-in adapters for platform captures

type builtinSources struct{}

func (builtinSources) Camera(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	want := platform.VideoFormat{}
	if w, ok := numIdeal(c, "width"); ok {
		want.Width = int(w)
	}
	if h, ok := numIdeal(c, "height"); ok {
		want.Height = int(h)
	}
	if f, ok := numIdeal(c, "frameRate"); ok {
		want.FPS = f
	}
	if want.Width > tabCaptureMaxDim || want.Height > tabCaptureMaxDim || want.Width < 0 || want.Height < 0 {
		want = platform.VideoFormat{}
	}
	if want.FPS < 0 || want.FPS > 120 {
		want.FPS = 0
	}
	vc, err := platform.OpenCamera(dev.ID, want)
	if err != nil {
		return nil, err
	}
	s := newRawVideoSource(vc, dev.Label, "")
	s.set.DeviceID, s.set.GroupID = dev.ID, groupOf(dev)
	if err := s.start(); err != nil {
		_ = vc.Close()
		return nil, err
	}
	return s, nil
}

func (builtinSources) Microphone(dev platform.DeviceInfo, c mstream.Constraints) (mstream.Source, error) {
	ac, err := platform.OpenAudioInput(platform.AudioCaptureConfig{DeviceID: dev.ID, SampleRate: 48000, Channels: 1, Voice: true})
	if err != nil {
		return nil, err
	}
	s := &rawAudioSource{ac: ac}
	s.kind = mstream.Audio
	s.label = dev.Label
	cfg := ac.Config()
	s.set = mstream.Settings{DeviceID: dev.ID, GroupID: groupOf(dev), SampleRate: cfg.SampleRate, ChannelCount: cfg.Channels, SampleSize: 16}
	go s.run()
	return s, nil
}

func (builtinSources) Display(vc platform.VideoCapture, label, surface string, c mstream.Constraints) (mstream.Source, error) {
	s := newRawVideoSource(vc, label, surface)
	if err := s.start(); err != nil {
		return nil, err
	}
	return s, nil
}

func numIdeal(c mstream.Constraints, name string) (float64, bool) {
	k, ok := c.Basic[name]
	if !ok {
		return 0, false
	}
	switch {
	case k.ExactNum != nil:
		return *k.ExactNum, true
	case k.IdealNum != nil:
		return *k.IdealNum, true
	case k.Max != nil:
		return *k.Max, true
	case k.Min != nil:
		return *k.Min, true
	}
	return 0, false
}

// rawVideoSource adapts a platform.VideoCapture: frames are converted to
// I420 on the capture goroutine.
type rawVideoSource struct {
	srcBase
	vc   platform.VideoCapture
	once sync.Once
}

func newRawVideoSource(vc platform.VideoCapture, label, surface string) *rawVideoSource {
	s := &rawVideoSource{vc: vc}
	s.kind = mstream.Video
	s.label = label
	f := vc.Format()
	s.set = mstream.Settings{Width: f.Width, Height: f.Height, FrameRate: f.FPS, DisplaySurface: surface, ResizeMode: "none"}
	if f.Height > 0 {
		s.set.AspectRatio = float64(f.Width) / float64(f.Height)
	}
	return s
}

func (s *rawVideoSource) start() error {
	if err := s.vc.Start(s.frame); err != nil {
		return err
	}
	go func() {
		<-s.vc.Done()
		s.end()
	}()
	return nil
}

func (s *rawVideoSource) frame(rf *platform.RawFrame) {
	if rf == nil || s.isEnded() {
		return
	}
	pf, ok := videoPix(rf.Format.Pix)
	if !ok {
		return
	}
	f := video.NewI420(max(1, rf.Format.Width), max(1, rf.Format.Height))
	src := &video.RawImage{Format: pf, Width: rf.Format.Width, Height: rf.Format.Height,
		Planes: rf.Planes, Strides: rf.Strides, Rotation: rf.Rotation}
	if err := video.ConvertToI420(f, src); err != nil {
		return
	}
	s.deliverVideo(f, rf.Captured)
}

func (s *rawVideoSource) Stop() {
	s.once.Do(func() { _ = s.vc.Close() })
	s.end()
}

// videoPix maps a capture pixel format to the converter's.
func videoPix(p platform.PixelFormat) (video.PixelFormat, bool) {
	switch p {
	case platform.PixI420:
		return video.PixI420, true
	case platform.PixNV12:
		return video.PixNV12, true
	case platform.PixNV21:
		return video.PixNV21, true
	case platform.PixYUY2:
		return video.PixYUY2, true
	case platform.PixUYVY:
		return video.PixUYVY, true
	case platform.PixBGRA:
		return video.PixBGRA, true
	case platform.PixRGBA:
		return video.PixRGBA, true
	case platform.PixRGB24:
		return video.PixRGB24, true
	case platform.PixMJPEG:
		return video.PixMJPEG, true
	}
	return 0, false
}

// rawAudioSource reads 10 ms buffers from a platform.AudioCapture.
type rawAudioSource struct {
	srcBase
	ac   platform.AudioCapture
	once sync.Once
}

func (s *rawAudioSource) run() {
	defer s.end()
	cfg := s.ac.Config()
	n := cfg.Frames * cfg.Channels
	if n <= 0 || n > 48000*8 {
		n = 480 * max(1, cfg.Channels)
	}
	buf := make([]float32, n)
	for {
		if _, err := s.ac.Read(buf); err != nil {
			return
		}
		s.deliverAudio(&mstream.AudioChunk{Data: buf, SampleRate: cfg.SampleRate, Channels: cfg.Channels, Captured: time.Now()})
	}
}

func (s *rawAudioSource) Stop() {
	s.once.Do(func() { _ = s.ac.Close() })
	s.end()
}
