package engine

import (
	"image"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/media/container/wav"
	"browser/media/pipeline"
	"browser/netload"
	"browser/webapi"
)

// Script-free audio playback for internal about: pages (nullWindow).
//
// Internal pages run with no JavaScript realm (doc.go), so ds.win is a
// nullWindow and does not implement mediaWindow. internalMedia supplies
// mediaWindow for <audio> elements on top-level internal pages using
// media/pipeline directly:
//   - Only data: URLs are accepted, bounded to maxInternalAudioBytes,
//     so an internal page never touches the network or filesystem.
//   - Playback never autoplays and honours preload="none": nothing is
//     decoded and no audio device is opened until the user clicks Play
//     or uses a media keyboard shortcut.
//   - Audio output goes through webHost.OpenAudio, so tab muting and
//     the audible indicator work as on ordinary pages.

const (
	maxInternalAudioElems = 16
	maxInternalAudioBytes = 256 << 10
)

type internalMedia struct {
	ds     *docState
	elems  map[*dom.Node]*internalAudio
	closed atomic.Bool
}

type internalAudio struct {
	im      *internalMedia
	n       *dom.Node
	player  *pipeline.Player
	timer   *time.Timer
	paused  bool
	ended   bool
	muted   bool
	waiting bool
	err     bool
	volume  float64
	rate    float64
	pos     float64
	dur     float64
}

func (im *internalMedia) validNode(n *dom.Node) bool {
	return im != nil && !im.closed.Load() && im.ds != nil && !im.ds.unloaded &&
		n != nil && n.IsHTMLElement("audio") && n.IsConnected() && n.OwnerDocument == im.ds.doc
}

func (im *internalMedia) elem(n *dom.Node) *internalAudio {
	if !im.validNode(n) {
		return nil
	}
	if el := im.elems[n]; el != nil {
		return el
	}
	if len(im.elems) >= maxInternalAudioElems {
		return nil
	}
	if im.elems == nil {
		im.elems = map[*dom.Node]*internalAudio{}
	}
	el := &internalAudio{
		im:     im,
		n:      n,
		paused: true,
		volume: 1,
		rate:   1,
		dur:    math.NaN(),
	}
	im.elems[n] = el
	return el
}

// VideoFrame implements mediaWindow (audio only).
func (im *internalMedia) VideoFrame(*dom.Node) (image.Image, uint64) { return nil, 0 }

// MediaElementState implements mediaWindow.
func (im *internalMedia) MediaElementState(n *dom.Node) (webapi.MediaState, bool) {
	if !im.validNode(n) {
		return webapi.MediaState{}, false
	}
	el := im.elems[n]
	if el == nil {
		return webapi.MediaState{
			Paused:         true,
			Duration:       math.NaN(),
			Volume:         1,
			Rate:           1,
			HasAudio:       true,
			CaptionShowing: -1,
		}, true
	}
	st := webapi.MediaState{
		Paused:         el.paused,
		Ended:          el.ended,
		Muted:          el.muted,
		Waiting:        el.waiting,
		Current:        el.pos,
		Duration:       el.dur,
		Volume:         el.volume,
		Rate:           el.rate,
		HasAudio:       true,
		Error:          el.err,
		CaptionShowing: -1,
	}
	if el.player != nil && !math.IsNaN(el.dur) && el.dur > 0 {
		st.Buffered = [][2]float64{{0, el.dur}}
	}
	return st, true
}

// MediaCommand implements mediaWindow.
func (im *internalMedia) MediaCommand(n *dom.Node, cmd string, arg float64) {
	el := im.elem(n)
	if el == nil {
		return
	}
	switch cmd {
	case "toggle":
		if el.paused || el.ended {
			el.play()
		} else {
			el.pause()
		}
	case "play":
		el.play()
	case "pause":
		el.pause()
	case "seek":
		el.seek(arg)
	case "seekby":
		el.seek(el.pos + arg)
	case "volume":
		if math.IsNaN(arg) || math.IsInf(arg, 0) {
			return
		}
		v := math.Max(0, math.Min(1, arg))
		el.volume = v
		if el.player != nil {
			el.player.SetVolume(el.volume, el.muted)
		}
		im.ds.p.dirty = true
	case "togglemute":
		el.muted = !el.muted
		if el.player != nil {
			el.player.SetVolume(el.volume, el.muted)
		}
		im.ds.p.dirty = true
	case "rate":
		if arg >= 0.0625 && arg <= 16 {
			el.rate = arg
			if el.player != nil {
				el.player.SetRate(el.rate)
			}
			im.ds.p.dirty = true
		}
	}
}

func (el *internalAudio) ensureLoaded() bool {
	if el.player != nil {
		return true
	}
	src := mediaURL(el.n)
	if len(src) < 5 || !strings.EqualFold(src[:5], "data:") {
		el.err = true
		el.im.ds.p.dirty = true
		return false
	}
	d, err := netload.ParseDataURL(src, maxInternalAudioBytes)
	if err != nil || len(d.Data) == 0 {
		el.err = true
		el.im.ds.p.dirty = true
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(d.MIMEType.Essence()))
	if !strings.HasPrefix(ct, "audio/") && !wav.Sniff(d.Data) {
		el.err = true
		el.im.ds.p.dirty = true
		return false
	}
	p := pipeline.New(pipeline.Config{
		OpenAudio: webHost{el.im.ds.h}.OpenAudio,
		Notify:    func() { el.im.scheduleUpdate(el) },
	})
	p.SetVolume(el.volume, el.muted)
	p.SetRate(el.rate)
	p.OpenProgressive(pipeline.NewCompleteSource(d.Data), ct)
	el.player = p
	el.err = false
	return true
}

func (el *internalAudio) play() {
	if !el.ensureLoaded() {
		return
	}
	if el.ended {
		el.ended = false
		el.pos = 0
		el.player.Seek(0)
	}
	el.paused = false
	el.player.Play()
	el.update()
}

func (el *internalAudio) pause() {
	el.paused = true
	el.waiting = false
	el.stopTimer()
	if el.player != nil {
		el.player.Pause()
		el.pos = el.player.Position().Seconds()
	}
	el.im.ds.p.dirty = true
}

func (el *internalAudio) seek(sec float64) {
	if el.player == nil || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return
	}
	if sec < 0 {
		sec = 0
	}
	if !math.IsNaN(el.dur) && el.dur > 0 && sec > el.dur {
		sec = el.dur
	}
	el.ended = false
	el.pos = sec
	el.player.Seek(time.Duration(sec * float64(time.Second)))
	el.im.ds.p.dirty = true
}

func (im *internalMedia) scheduleUpdate(el *internalAudio) {
	if im == nil || im.closed.Load() || im.ds == nil {
		return
	}
	im.ds.post("media", func() {
		if im.closed.Load() || im.elems[el.n] != el {
			return
		}
		el.update()
	})
}

func (el *internalAudio) stopTimer() {
	if el.timer != nil {
		el.timer.Stop()
		el.timer = nil
	}
}

func (el *internalAudio) update() {
	if el.im.closed.Load() || el.player == nil {
		return
	}
	st := el.player.Update()
	if st.Metadata && st.Duration > 0 && st.Duration != pipeline.DurationInf {
		el.dur = st.Duration.Seconds()
	}
	el.pos = st.Position.Seconds()
	el.waiting = st.Waiting
	if st.Err != nil {
		el.err = true
		el.paused = true
		el.waiting = false
		el.stopTimer()
		el.im.ds.p.dirty = true
		return
	}
	if st.Ended {
		el.ended = true
		el.paused = true
		el.waiting = false
		if !math.IsNaN(el.dur) && el.dur > 0 {
			el.pos = el.dur
		}
		el.stopTimer()
		el.im.ds.p.dirty = true
		return
	}
	el.im.ds.p.dirty = true
	if !el.paused {
		wake := st.NextWake
		if wake <= 0 || wake > 80*time.Millisecond {
			wake = 80 * time.Millisecond
		}
		if wake < 20*time.Millisecond {
			wake = 20 * time.Millisecond
		}
		el.stopTimer()
		el.timer = time.AfterFunc(wake, func() { el.im.scheduleUpdate(el) })
	}
}

func (im *internalMedia) close() {
	if im == nil || !im.closed.CompareAndSwap(false, true) {
		return
	}
	for n, el := range im.elems {
		el.stopTimer()
		if el.player != nil {
			el.player.Close()
			el.player = nil
		}
		delete(im.elems, n)
	}
}
