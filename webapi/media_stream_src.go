package webapi

// MediaStream playback in <video>/<audio> (srcObject) and
// HTMLCanvasElement.captureStream (videoconferencing design seat 12,
// WEB-MEDIA).
//
// srcObject = stream: the element's resource selection hands the stream
// to attachMediaStream instead of fetching; a pipeline.Live shows the
// newest frame of the stream's first video track and mixes its audio
// tracks to the output (or the element's Web Audio route). Events follow
// Chromium's WebMediaPlayerMS: duration +Infinity, metadata when the
// first frame arrived (at once without video), HAVE_ENOUGH_DATA in the
// next task, resize on size changes, no seeking, readyState staying 4 and
// networkState going to IDLE once every track ended.
//
// media.go owns the element; it calls into this file from the
// "object" branch of selectResourceStable (attachMediaStream), teardown
// (detachMediaStream), VideoFrame (liveVideoFrame), autoplayAllowed and
// seek (srcIsMediaStream), play/pause/volume changes (liveSync) and
// mediaClose (closeLiveMedia).

import (
	"bytes"
	"context"
	"image"
	"math"
	"sync"
	"time"

	"browser/dom"
	"browser/js"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/media/pipeline"
)

// liveEl is the live playback state of one element.
type liveEl struct {
	m      *mediaEl
	gen    int
	s      *jsStream
	live   *pipeline.Live
	vt     *mstream.Track
	vsink  *liveVideoSink
	audio  map[*mstream.Track]*liveAudioSink
	meta   bool
	ready  bool // HAVE_ENOUGH_DATA reached
	timer  int
	closed bool
}

type liveVideoSink struct{ l *pipeline.Live }

func (s *liveVideoSink) OnFrame(f *video.Frame, at time.Time) { s.l.PushVideo(f, at) }

type liveAudioSink struct{ in *pipeline.LiveAudioIn }

func (s *liveAudioSink) OnAudio(c *mstream.AudioChunk) { s.in.Push(c.Data, c.SampleRate, c.Channels) }

func (w *Window) lives() map[*mediaEl]*liveEl {
	st := w.msSt()
	if st == nil {
		return nil
	}
	if st.lives == nil {
		st.lives = map[*mediaEl]*liveEl{}
	}
	return st.lives
}

// srcIsMediaStream reports whether the element's srcObject is a
// MediaStream (autoplay exemption, no seeking).
func (m *mediaEl) srcIsMediaStream() bool {
	return !m.srcObject.IsNullish() && m.w.jsStreamOf(m.srcObject) != nil
}

// attachMediaStream starts live playback when srcObject is a
// MediaStream (false: not a stream, the caller goes on).
func (m *mediaEl) attachMediaStream() bool {
	w := m.w
	s := w.jsStreamOf(m.srcObject)
	if s == nil {
		return false
	}
	if old := w.lives()[m]; old != nil {
		old.close()
	}
	le := &liveEl{m: m, gen: m.loadGen, s: s, audio: map[*mstream.Track]*liveAudioSink{}}
	h, _ := w.host.(MediaHost)
	n := m.n
	le.live = pipeline.NewLive(pipeline.LiveConfig{
		Now:    w.host.Now,
		Notify: func() { w.Post("media", le.update) },
		OpenAudio: func(rate, ch int) (pipeline.AudioStream, error) {
			if open := w.mediaAudioRoute(n); open != nil {
				return open(rate, ch)
			}
			if h == nil {
				return nil, errNoAudioHost
			}
			return h.OpenAudio(rate, ch)
		},
	})
	le.live.SetVolume(m.volume, m.muted)
	w.lives()[m] = le
	m.currentSrc = ""
	le.sync()
	le.timer = w.addTimer(float64(timeupdateInterval/time.Millisecond), true, le.update)
	w.Post("media", le.update)
	return true
}

// detachMediaStream stops live playback (element teardown).
func (m *mediaEl) detachMediaStream() {
	if le := m.w.lives()[m]; le != nil {
		le.close()
	}
}

// liveSync applies play/pause and volume changes to live playback.
func (m *mediaEl) liveSync() {
	if le := m.w.lives()[m]; le != nil {
		le.applyState()
	}
}

// closeLiveMedia stops all live playback of the window.
func (w *Window) closeLiveMedia() {
	if w.doc == nil {
		return
	}
	if st, ok := w.doc.Node.UserData(msStateKey).(*msState); ok {
		for _, le := range st.lives {
			le.close()
		}
	}
}

// liveVideoFrame implements VideoFrame for live playback (ok=false: the
// element plays no MediaStream).
func (w *Window) liveVideoFrame(m *mediaEl) (image.Image, uint64, bool) {
	le := w.lives()[m]
	if le == nil {
		return nil, 0, false
	}
	if !le.meta || le.vt == nil && le.live.Update().FrameGen == 0 {
		return nil, 0, true
	}
	img := le.live.CurrentFrame()
	if img == nil {
		return nil, 0, true
	}
	return img, m.frameGen, true
}

// VideoFrameScaled is VideoFrame for painting at w x h device pixels:
// the frame (live MediaStream or decoded file) is converted straight to
// that size when it is smaller than the frame
// (pipeline.Live/Player.CurrentFrameScaled), else VideoFrame's image.
func (w *Window) VideoFrameScaled(n *dom.Node, dw, dh int) (image.Image, uint64) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w {
		return nil, 0
	}
	if le := w.lives()[m]; le != nil {
		if !le.liveHasFrame() {
			return nil, 0
		}
		if img := le.live.CurrentFrameScaled(dw, dh); img != nil {
			return img, m.frameGen
		}
		return nil, 0
	}
	if m.player == nil || m.showPoster && m.n.HasAttribute("poster") {
		return nil, 0
	}
	if img := m.player.CurrentFrameScaled(dw, dh); img != nil {
		return img, m.frameGen
	}
	return nil, 0
}

// VideoFrameGen is the generation VideoFrame reports, without converting
// a frame (paint signatures).
func (w *Window) VideoFrameGen(n *dom.Node) uint64 {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w {
		return 0
	}
	if le := w.lives()[m]; le != nil {
		if !le.liveHasFrame() || !le.live.HasCurrentFrame() {
			return 0
		}
		return m.frameGen
	}
	// (HasSoftwareFrame: a frame presented to a hardware video layer has
	// no pixels; while on the layer the engine keeps a stable generation,
	// media.go MediaState)
	if m.player == nil || m.showPoster && m.n.HasAttribute("poster") || !m.player.HasSoftwareFrame() {
		return 0
	}
	return m.frameGen
}

// VideoFrameOpaque reports whether n shows a decoded frame of its media
// (opaque: the decoders have no alpha), not a poster, nothing or a
// MediaStream frame (a canvas capture may be translucent). The engine
// then skips painting what lies under it.
func (w *Window) VideoFrameOpaque(n *dom.Node) bool {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || w.lives()[m] != nil {
		return false
	}
	return m.player != nil && !(m.showPoster && m.n.HasAttribute("poster")) && m.player.HasSoftwareFrame()
}

// liveHasFrame is liveVideoFrame's check that a frame may show.
func (le *liveEl) liveHasFrame() bool {
	return le.meta && (le.vt != nil || le.live.Update().FrameGen != 0)
}

func (le *liveEl) close() {
	if le.closed {
		return
	}
	le.closed = true
	if le.vt != nil {
		le.vt.RemoveVideoSink(le.vsink)
		le.vt, le.vsink = nil, nil
	}
	for t, s := range le.audio {
		t.RemoveAudioSink(s)
		s.in.Remove()
	}
	le.audio = nil
	le.live.Close()
	w := le.m.w
	if le.timer != 0 {
		w.clearTimer(le.timer)
		le.timer = 0
	}
	if st, ok := w.doc.Node.UserData(msStateKey).(*msState); ok && st.lives[le.m] == le {
		delete(st.lives, le.m)
	}
}

// sync attaches the stream's current tracks: the first live video track
// (video elements) and every live audio track.
func (le *liveEl) sync() {
	if le.closed {
		return
	}
	var vt *mstream.Track
	live := map[*mstream.Track]bool{}
	for _, t := range le.s.s.Tracks() {
		if t.ReadyState() != mstream.Live {
			continue
		}
		switch t.Kind() {
		case mstream.Video:
			if vt == nil && le.m.video {
				vt = t
			}
		case mstream.Audio:
			live[t] = true
		}
	}
	if vt != le.vt {
		if le.vt != nil {
			le.vt.RemoveVideoSink(le.vsink)
		}
		le.vt, le.vsink = vt, nil
		if vt != nil {
			le.vsink = &liveVideoSink{l: le.live}
			vt.AddVideoSink(le.vsink)
		} else {
			le.live.ResetVideo()
		}
	}
	for t, s := range le.audio {
		if !live[t] {
			t.RemoveAudioSink(s)
			s.in.Remove()
			delete(le.audio, t)
		}
	}
	for t := range live {
		if le.audio[t] == nil {
			in := le.live.AudioInput()
			if in == nil {
				continue
			}
			s := &liveAudioSink{in: in}
			le.audio[t] = s
			t.AddAudioSink(s)
		}
	}
	m := le.m
	if le.meta && le.vt == nil && len(le.audio) == 0 && m.networkState == netLoading {
		m.networkState = netIdle
	}
}

// applyState passes the element's play state and volume to the player.
func (le *liveEl) applyState() {
	if le.closed {
		return
	}
	m := le.m
	le.live.SetVolume(m.volume, m.muted)
	le.live.SetPlaying(le.ready && !m.paused && m.err == nil)
}

// update runs on the page loop after a new frame, every timeupdate
// interval and after play state changes.
func (le *liveEl) update() {
	m := le.m
	if le.closed || m.loadGen != le.gen || m.w.closed {
		return
	}
	le.sync()
	ls := le.live.Update()
	if !le.meta {
		hasTracks := le.vt != nil || len(le.audio) > 0
		if le.vt != nil && !ls.HasFrame || !hasTracks {
			return
		}
		le.meta = true
		m.duration = math.Inf(1)
		m.videoW, m.videoH = ls.Width, ls.Height
		m.readyState = haveMetadata
		m.fire("durationchange")
		if m.video && ls.HasFrame {
			m.fire("resize")
		}
		m.fire("loadedmetadata")
		m.frameGen = ls.FrameGen
		m.repaint()
		gen := m.loadGen
		m.w.Post("media", func() {
			if le.closed || m.loadGen != gen {
				return
			}
			le.ready = true
			m.setReadyState(haveEnoughData)
			le.applyState()
		})
		return
	}
	if !le.ready {
		return
	}
	le.applyState()
	if m.video && ls.HasFrame && (ls.Width != m.videoW || ls.Height != m.videoH) {
		m.videoW, m.videoH = ls.Width, ls.Height
		m.fire("resize")
	}
	if ls.FrameGen != m.frameGen && ls.HasFrame {
		m.frameGen = ls.FrameGen
		m.decoded = ls.Frames
		m.dropped = ls.Dropped
		m.repaint()
		m.runRVFC(pipeline.State{FrameGen: ls.FrameGen, Position: ls.Position})
	}
	m.officialPos = ls.Position.Seconds()
	m.posCached = false
	now := m.w.host.Now()
	if m.potentiallyPlaying() && now.Sub(m.lastTU) >= timeupdateInterval {
		m.lastTU = now
		m.fire("timeupdate")
	}
}

// ---------------------------------------------------------------- captureStream

// canvasCapture is the state of a canvas.captureStream() track.
type canvasCapture struct {
	node  *dom.Node
	src   *canvasSource
	fps   float64 // <0: unset (capture on change), 0: requestFrame only
	timer int
	want  bool // requestFrame() asked for a frame
	prev  []byte
}

// canvasSource is the mstream source of a canvas capture track.
type canvasSource struct {
	mstream.SourceBase
	set mstream.Settings
}

func (s *canvasSource) Kind() mstream.Kind                 { return mstream.Video }
func (s *canvasSource) Label() string                      { return "" }
func (s *canvasSource) Remote() bool                       { return false }
func (s *canvasSource) Capabilities() mstream.Capabilities { return mstream.Capabilities{} }
func (s *canvasSource) Settings() mstream.Settings         { return s.set }
func (s *canvasSource) Apply(mstream.Constraints) error    { return nil }
func (s *canvasSource) Stop()                              { s.End() }

// maxCaptureFPS bounds canvas capture rates.
const maxCaptureFPS = 240

const maxCanvasCaptureTracks = 32

var (
	canvasCaptureMu    sync.Mutex
	canvasCaptureCount = map[*Window]int{}
)

func (w *Window) acquireCanvasCapture() bool {
	canvasCaptureMu.Lock()
	defer canvasCaptureMu.Unlock()
	if canvasCaptureCount[w] >= maxCanvasCaptureTracks {
		return false
	}
	canvasCaptureCount[w]++
	return true
}

func (w *Window) releaseCanvasCapture() {
	canvasCaptureMu.Lock()
	if n := canvasCaptureCount[w] - 1; n <= 0 {
		delete(canvasCaptureCount, w)
	} else {
		canvasCaptureCount[w] = n
	}
	canvasCaptureMu.Unlock()
}

func (w *Window) installCaptureStream() {
	cv := w.classes["HTMLCanvasElement"]
	mt := w.classes["MediaStreamTrack"]
	if cv == nil || mt == nil || w.classes["CanvasCaptureMediaStreamTrack"] != nil {
		return
	}
	ct := w.DefineClass("CanvasCaptureMediaStreamTrack", "MediaStreamTrack", nil, 0)
	ct.Getter("canvas", func(c *Call) js.Value {
		jt := HostAs[*jsTrack](c)
		if jt.canvas == nil {
			return js.Null
		}
		return w.Wrap(jt.canvas.node)
	})
	ct.Method("requestFrame", 0, func(c *Call) js.Value {
		jt := HostAs[*jsTrack](c)
		if jt.canvas != nil {
			jt.canvas.want = true
			cc := jt.canvas
			w.Post("canvascapture", func() { w.captureCanvasFrame(cc) })
		}
		return js.Undefined
	})
	cv.Method("captureStream", 0, func(c *Call) js.Value {
		const pfx = "Failed to execute 'captureStream' on 'HTMLCanvasElement': "
		n := c.Node()
		fps := -1.0
		if c.Has(0) && !c.Arg(0).IsUndefined() {
			fps = c.Num(0)
			if math.IsNaN(fps) || math.IsInf(fps, 0) {
				c.TypeError("%sThe provided double value is non-finite.", pfx)
			}
			if fps < 0 {
				c.DOMError("NotSupportedError", "Given frame rate is not supported.")
			}
		}
		if s := w.surfaceOf(n, false); s != nil && s.ctx != nil && !s.ctx.OriginClean() {
			c.DOMError("SecurityError", pfx+"Canvas is not origin-clean.")
		}
		if !w.acquireCanvasCapture() {
			c.DOMError("QuotaExceededError", pfx+"Too many active canvas capture streams.")
		}
		width, height := canvasDim(n, "width", 300), canvasDim(n, "height", 150)
		if s := w.surfaceOf(n, false); s != nil {
			width, height = s.width, s.height
		}
		rate := fps
		if rate < 0 {
			rate = 60
		}
		src := &canvasSource{set: mstream.Settings{Width: width, Height: height,
			FrameRate: rate, ResizeMode: mstream.ResizeNone, Generated: true}}
		if height > 0 {
			src.set.AspectRatio = float64(width) / float64(height)
		}
		t := mstream.NewTrack(src)
		cc := &canvasCapture{node: n, src: src, fps: fps}
		jt := &jsTrack{w: w, t: t, canvas: cc}
		jt.obj = w.rt.NewHostObject(ct.JS, jt)
		jt.SetJSObject(jt.obj)
		w.registerTrack(jt)
		period := 1000.0 / 60
		if fps > 0 {
			period = 1000.0 / math.Min(fps, maxCaptureFPS)
		}
		if fps != 0 {
			cc.timer = w.addTimer(period, true, func() { w.captureCanvasFrame(cc) })
		}
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(w.releaseCanvasCapture) }
		var stopCtx func() bool
		if w.ctx != nil {
			stopCtx = context.AfterFunc(w.ctx, release)
		}
		t.OnEnded(func() {
			if stopCtx != nil {
				stopCtx()
			}
			release()
			w.Post("canvascapture", func() {
				if cc.timer != 0 {
					w.clearTimer(cc.timer)
					cc.timer = 0
				}
				cc.prev = nil
			})
		})
		return w.newStreamValue([]*mstream.Track{t})
	})
}

// captureCanvasFrame delivers the canvas content as a frame when it
// changed since the last one or requestFrame() asked.
func (w *Window) captureCanvasFrame(cc *canvasCapture) {
	if cc.src.Ended() || !cc.src.HasSinks() && !cc.want {
		return
	}
	force := cc.want
	cc.want = false
	s := w.surfaceOf(cc.node, false)
	if s == nil || s.ctx == nil || s.width == 0 || s.height == 0 {
		return
	}
	if !s.ctx.OriginClean() {
		return // tainted after capture started: Chromium stops sending
	}
	s.syncSize()
	b := s.ctx.Bitmap()
	if b == nil || b.Rect.Empty() {
		return
	}
	if !force && cc.prev != nil && bytes.Equal(cc.prev, b.Pix) {
		return // frames are sent when the canvas changed (at most fps)
	}
	cc.prev = append(cc.prev[:0], b.Pix...)
	f := video.NewI420(b.Rect.Dx(), b.Rect.Dy())
	err := video.ConvertToI420(f, &video.RawImage{Format: video.PixRGBA, Width: b.Rect.Dx(), Height: b.Rect.Dy(),
		Planes: [3][]byte{b.Pix}, Strides: [3]int{b.Stride}})
	if err != nil {
		return
	}
	cc.src.DeliverVideo(f, w.host.Now())
}
