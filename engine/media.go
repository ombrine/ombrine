package engine

// Media elements: the engine side of <video>/<audio> playback (webapi
// media.go runs the element state machines, media/pipeline decodes).
//
//   - webHost implements webapi.MediaHost (audio output through platform,
//     falling back to a silent real-time sink without a device, and frame
//     change notifications) and webapi.StickyActivationHost (autoplay).
//   - provider implements layout.MediaProvider: current frames, the
//     media's intrinsic size, a paint signature (only the video's rect is
//     repainted per frame: layout makes media items volatile) and the
//     default controls and captions (media/controls).
//   - Clicks on the controls and the keyboard shortcuts of a focused (or
//     last used) media element become webapi.Window.MediaCommand calls.

import (
	"image"
	"math"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/media/controls"
	"browser/media/pipeline"
	"browser/platform"
	"browser/webapi"
)

const (
	fkMediaUI = "engine.media.ui"
	// seekStep and volumeStep are the keyboard shortcut steps.
	seekStep   = 5.0
	volumeStep = 0.05
)

// mediaUI is the engine-side state of one element's default controls.
type mediaUI struct {
	menu    controls.Menu
	hover   bool
	started bool
	vidW    int // intrinsic size last laid out
	vidH    int
	// media_ui.go: last pointer movement over the element (idle hide),
	// the control being dragged and its value, when a drag ended, and the
	// user's "Show controls" choice (0 the attribute decides, 1 shown,
	// -1 hidden)
	lastMove time.Time
	drag     controls.Part
	dragFrac float64
	dragEnd  time.Time
	ctl      int8
}

func mediaUIOf(n *dom.Node) *mediaUI {
	if u, ok := n.UserData(fkMediaUI).(*mediaUI); ok {
		return u
	}
	u := &mediaUI{}
	n.SetUserData(fkMediaUI, u)
	return u
}

// mediaAncestor returns the media element n is (or is inside, for
// fallback content), or nil.
func mediaAncestor(n *dom.Node) *dom.Node {
	for i := 0; n != nil && i < 8; i, n = i+1, n.Parent {
		if isMediaElement(n) {
			return n
		}
	}
	return nil
}

func isMediaElement(n *dom.Node) bool {
	return n != nil && (n.IsHTMLElement("video") || n.IsHTMLElement("audio"))
}

// mediaWindow is the part of *webapi.Window the media glue uses.
type mediaWindow interface {
	VideoFrame(n *dom.Node) (image.Image, uint64)
	MediaElementState(n *dom.Node) (webapi.MediaState, bool)
	MediaCommand(n *dom.Node, cmd string, arg float64)
}

func (ds *docState) mediaWin() mediaWindow {
	if ds == nil || ds.unloaded {
		return nil
	}
	if mw, ok := ds.win.(mediaWindow); ok {
		return mw
	}
	if ds.ipage != nil {
		if ds.imedia == nil {
			ds.imedia = &internalMedia{ds: ds}
		}
		return ds.imedia
	}
	return nil
}

// OpenAudio implements webapi.MediaHost.
func (h webHost) OpenAudio(sampleRate, channels int) (pipeline.AudioStream, error) {
	// a callStream: echo reference, macOS voice output (rtcaudio.go)
	s, warn, err := openPageAudio(platform.AudioConfig{SampleRate: sampleRate, Channels: channels, Name: brand.Name})
	if err != nil {
		return nil, err
	}
	if warn != nil {
		// OpenAudio runs on media goroutines (pipeline audio worker,
		// AudioContext render goroutine): the warning and its flag are
		// loop state. The post is dropped if the page closed or the
		// document went away.
		p, msg := h.ds.p, "no audio output device: media plays silently ("+warn.Error()+")"
		h.ds.post("media", func() {
			if !p.audioWarned {
				p.audioWarned = true
				h.host.Console("warn", msg)
			}
		})
	}
	// tab mute and audible state (media_audio.go), tab audio capture
	// (tabaudio.go)
	return h.ds.p.tapAudio(h.ds.p.wrapAudio(s), sampleRate, channels), nil
}

// MediaFrameChanged implements webapi.MediaHost: the element's frame,
// controls or captions changed. A change of the media's intrinsic size
// lays the element out again; anything else repaints its rect (the
// item's signature changes, see provider.MediaState).
func (h webHost) MediaFrameChanged(n *dom.Node) {
	ds := h.ds
	if ds.unloaded || n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc {
		return
	}
	if n.IsHTMLElement("video") {
		if mw := ds.mediaWin(); mw != nil {
			if st, ok := mw.MediaElementState(n); ok {
				u := mediaUIOf(n)
				if st.VideoWidth != u.vidW || st.VideoHeight != u.vidH {
					u.vidW, u.vidH = st.VideoWidth, st.VideoHeight
					ds.imgChanged(n) // rebuilds the element's box (natural size)
				}
				if !st.Paused {
					u.started = true
				}
			}
		}
	}
	ds.p.dirty = true
}

// autoplayNoGesture is Chromium's --autoplay-policy=no-user-gesture-required
// (the -autoplay command-line flag, for test harnesses): every document
// counts as activated for autoplay and AudioContext.
var autoplayNoGesture atomic.Bool

// SetAutoplayWithoutGesture turns the autoplay policy off for this process.
func SetAutoplayWithoutGesture(on bool) { autoplayNoGesture.Store(on) }

// HasStickyActivation implements webapi.StickyActivationHost (autoplay
// and AudioContext). As Chromium's AutoplayPolicy::IsDocumentAllowedToPlay,
// an ancestor's activation counts only while every frame on the way up
// has the "autoplay" permissions-policy feature (default allowlist
// 'self'): same-origin frames inherit it, a cross-origin frame needs
// allow="autoplay" (security review 3, M5). Without the gesture
// requirement (Chromium's --autoplay-policy=no-user-gesture-required)
// the feature still decides for frames (WPT autoplay-*-permissions-policy);
// the site setting "Allow audio and video" (autoplay.go) is the same.
func (h webHost) HasStickyActivation() bool {
	if h.ds.autoplayMode() == AutoplayAllow {
		return h.ds.parent == nil || h.ds.featureEnabled(featAutoplay)
	}
	for d, i := h.ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.stickyActivation || d.stickyBeforeNav {
			return true
		}
		if d.parent != nil && !d.featureEnabled(featAutoplay) {
			return false
		}
	}
	return false
}

// SandboxedAutomaticFeatures implements webapi.AutomaticFeaturesHost: a
// sandbox without allow-scripts sets the sandboxed automatic features
// flag (no autoplay attribute processing).
func (h webHost) SandboxedAutomaticFeatures() bool {
	return h.ds.sandbox.on && !h.ds.sandbox.scripts
}

// MediaFrame implements layout.MediaProvider.
func (pr provider) MediaFrame(n *dom.Node) image.Image {
	mw := pr.ds.mediaWin()
	if mw == nil {
		return nil
	}
	img, _ := mw.VideoFrame(n)
	return img
}

// scaledMediaWindow is the part of *webapi.Window that converts video
// frames at the painted size.
type scaledMediaWindow interface {
	VideoFrameScaled(n *dom.Node, w, h int) (image.Image, uint64)
	VideoFrameGen(n *dom.Node) uint64
}

// MediaFrameScaled implements layout.MediaFrameScaler.
func (pr provider) MediaFrameScaled(n *dom.Node, w, h int) image.Image {
	mw := pr.ds.mediaWin()
	if mw == nil {
		return nil
	}
	if sw, ok := mw.(scaledMediaWindow); ok {
		img, _ := sw.VideoFrameScaled(n, w, h)
		return img
	}
	img, _ := mw.VideoFrame(n)
	return img
}

// MediaSize implements layout.MediaProvider.
func (pr provider) MediaSize(n *dom.Node) (w, h int) {
	mw := pr.ds.mediaWin()
	if mw == nil {
		return 0, 0
	}
	st, ok := mw.MediaElementState(n)
	if !ok {
		return 0, 0
	}
	return st.VideoWidth, st.VideoHeight
}

// controlsState builds the controls' state of n.
func (ds *docState) controlsState(n *dom.Node) (*controls.State, bool) {
	mw := ds.mediaWin()
	if mw == nil {
		return nil, false
	}
	st, ok := mw.MediaElementState(n)
	if !ok {
		return nil, false
	}
	u := mediaUIOf(n)
	if !st.Paused {
		u.started = true
	}
	s := &controls.State{
		Audio: n.IsHTMLElement("audio"), Controls: mediaControlsShown(n),
		Paused: st.Paused, Ended: st.Ended, Muted: st.Muted, Waiting: st.Waiting, Error: st.Error,
		Started: u.started || st.Current > 0, Current: st.Current, Duration: st.Duration,
		Volume: st.Volume, Rate: st.Rate, Buffered: st.Buffered, Captions: st.Captions,
		CaptionShowing: st.CaptionShowing, Menu: u.menu, CueLines: st.CueText,
		Fullscreen: ds.p.fullscreenElementOf(ds) == n,
	}
	s.Visible = mediaVisible(u, st.Paused)
	if u.drag == controls.Timeline {
		s.Seeking, s.SeekFrac = true, u.dragFrac
	}
	return s, true
}

// MediaHardwareLayer implements layout.MediaHardwareLayerer.
func (pr provider) MediaHardwareLayer(n *dom.Node) bool {
	if pr.ds == nil || pr.ds.parent != nil || n == nil {
		return false
	}
	return pr.ds.p.vlayers.active[n]
}

// MediaFrameOpaque implements layout.MediaFrameOpaquer.
func (pr provider) MediaFrameOpaque(n *dom.Node) bool {
	if pr.MediaHardwareLayer(n) {
		return true
	}
	ow, ok := pr.ds.mediaWin().(interface{ VideoFrameOpaque(*dom.Node) bool })
	return ok && ow.VideoFrameOpaque(n)
}

// MediaState implements layout.MediaProvider.
func (pr provider) MediaState(n *dom.Node) uint64 {
	mw := pr.ds.mediaWin()
	if mw == nil {
		return 1
	}
	hw := pr.MediaHardwareLayer(n)
	var gen uint64
	if hw {
		// Hardware layer: frames bypass page paint, so keep a stable
		// sentinel to avoid invalidating tile bands on each video frame.
		gen = 1 << 62
	} else if sw, ok := mw.(scaledMediaWindow); ok {
		gen = sw.VideoFrameGen(n) // without converting the frame
	} else {
		_, gen = mw.VideoFrame(n)
	}
	s, ok := pr.ds.controlsState(n)
	if !ok {
		return 1 + gen
	}
	if hw && !s.Audio && len(s.CueLines) == 0 {
		// No browser-drawn overlay over this hardware video (no controls,
		// or auto-hidden default controls during steady playback): do not
		// hash Current/Buffered so timeupdate never invalidates the video
		// band or overlapping CSS filter groups.
		if !s.Controls {
			return gen
		}
		if s.Started && !s.Waiting && !s.Error && !s.Visible && !s.Paused {
			return gen + 1
		}
	}
	return controls.Sig(s)*31 + gen
}

// PaintMediaOverlay implements layout.MediaProvider.
func (pr provider) PaintMediaOverlay(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool {
	s, ok := pr.ds.controlsState(n)
	if !ok {
		return false
	}
	controls.Paint(c, pr.ds.fontDB(), content, s)
	return s.Controls
}

// mediaHoverChanged repaints media elements the pointer entered or left
// (their controls show while hovered).
func (ds *docState) mediaHoverChanged(old, cur *dom.Node) {
	set := func(n *dom.Node, on bool) {
		for i := 0; n != nil && i < 64; i, n = i+1, n.Parent {
			if isMediaElement(n) {
				if u, ok := n.UserData(fkMediaUI).(*mediaUI); ok || on {
					if !ok {
						u = mediaUIOf(n)
					}
					if u.hover != on {
						u.hover = on
						ds.p.dirty = true
					}
				}
				return
			}
		}
	}
	set(old, false)
	set(cur, true)
}

// mediaClick handles a click on a media element with controls: it
// reports true when the controls consumed it.
func (ds *docState) mediaClick(n *dom.Node, d *MouseDetail) bool {
	if !isMediaElement(n) || !mediaControlsShown(n) || d == nil {
		return false
	}
	if mediaClickAfterDrag(n) {
		return true // the release of a seek bar or volume drag (media_ui.go)
	}
	mw := ds.mediaWin()
	t := ds.layoutTree()
	if mw == nil || t == nil {
		return false
	}
	r, ok := t.ContentBox(n)
	if !ok {
		return false
	}
	s, ok := ds.controlsState(n)
	if !ok {
		return false
	}
	u := mediaUIOf(n)
	ds.lastMedia = n
	part, val := controls.HitTest(r, s, d.PageX, d.PageY)
	menu := u.menu
	u.menu = controls.MenuNone
	ds.p.dirty = true
	switch part {
	case controls.Play, controls.OverlayPlay, controls.Video:
		mw.MediaCommand(n, "toggle", 0)
	case controls.Timeline:
		if dur := s.Duration; dur > 0 && !math.IsInf(dur, 0) {
			mw.MediaCommand(n, "seek", val*dur)
		}
	case controls.Mute:
		mw.MediaCommand(n, "togglemute", 0)
	case controls.Volume:
		mw.MediaCommand(n, "volume", val)
		if s.Muted && val > 0 {
			mw.MediaCommand(n, "togglemute", 0)
		}
	case controls.Captions:
		if menu != controls.MenuCaptions {
			u.menu = controls.MenuCaptions
		}
	case controls.Speed:
		if menu != controls.MenuSpeed {
			u.menu = controls.MenuSpeed
		}
	case controls.Fullscreen:
		ds.mediaToggleFullscreen(n)
	case controls.MenuItem:
		i := int(val)
		switch menu {
		case controls.MenuSpeed:
			if i >= 0 && i < len(controls.Rates) {
				mw.MediaCommand(n, "rate", controls.Rates[i])
			}
		case controls.MenuCaptions:
			mw.MediaCommand(n, "captions", float64(i-1)) // -1: off
		}
	case controls.Panel:
	default:
		return false
	}
	return true
}

func (ds *docState) mediaToggleFullscreen(n *dom.Node) {
	if ds.p.fullscreenElementOf(ds) == n {
		ds.p.exitFullscreenOf(ds)
		return
	}
	_ = ds.requestFullscreen(n)
}

// mediaKey runs the keyboard shortcuts of the media element f (focused)
// or, when nothing is focused, the media element whose controls were
// used last. It reports true when it handled the key.
func (ds *docState) mediaKey(f *dom.Node, key string, ctrl, alt, meta bool) bool {
	if ctrl || alt || meta {
		return false
	}
	n := f
	if !isMediaElement(n) {
		if f != nil && f != ds.doc.Body() && f != ds.doc.DocumentElement() {
			return false
		}
		n = ds.lastMedia
	}
	if !isMediaElement(n) || !n.IsConnected() || n.OwnerDocument != ds.doc || !mediaControlsShown(n) {
		return false
	}
	mw := ds.mediaWin()
	if mw == nil {
		return false
	}
	st, ok := mw.MediaElementState(n)
	if !ok {
		return false
	}
	switch key {
	case " ", "k", "K", "MediaPlayPause":
		mw.MediaCommand(n, "toggle", 0)
	case "ArrowLeft", "j", "J":
		mw.MediaCommand(n, "seekby", -seekStep)
	case "ArrowRight", "l", "L":
		mw.MediaCommand(n, "seekby", seekStep)
	case "Home":
		mw.MediaCommand(n, "seek", 0)
	case "End":
		if st.Duration > 0 && !math.IsInf(st.Duration, 0) {
			mw.MediaCommand(n, "seek", st.Duration)
		}
	case "ArrowUp":
		mw.MediaCommand(n, "volume", math.Min(1, st.Volume+volumeStep))
	case "ArrowDown":
		mw.MediaCommand(n, "volume", math.Max(0, st.Volume-volumeStep))
	case "m", "M":
		mw.MediaCommand(n, "togglemute", 0)
	case "f", "F":
		if n.IsHTMLElement("video") {
			ds.mediaToggleFullscreen(n)
		}
	case "c", "C":
		if len(st.Captions) > 0 {
			next := -1
			if st.CaptionShowing < 0 {
				next = 0
			}
			mw.MediaCommand(n, "captions", float64(next))
		}
	case ">":
		mw.MediaCommand(n, "rate", nextRate(st.Rate, 1))
	case "<":
		mw.MediaCommand(n, "rate", nextRate(st.Rate, -1))
	case "Escape":
		if u, ok := n.UserData(fkMediaUI).(*mediaUI); ok && u.menu != controls.MenuNone {
			u.menu = controls.MenuNone
		} else {
			return false
		}
	default:
		return false
	}
	mediaUIOf(n).lastMove = time.Now() // the controls show (media_ui.go)
	ds.p.dirty = true
	return true
}

func nextRate(cur float64, dir int) float64 {
	rs := controls.Rates
	if dir > 0 {
		for _, r := range rs {
			if r > cur+1e-9 {
				return r
			}
		}
		return rs[len(rs)-1]
	}
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i] < cur-1e-9 {
			return rs[i]
		}
	}
	return rs[0]
}
