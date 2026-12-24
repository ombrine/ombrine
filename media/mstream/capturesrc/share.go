package capturesrc

import (
	"errors"
	"sync"
	"time"

	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/platform"
)

// Camera sharing. A camera can stream to one consumer only (V4L2 refuses
// a second streaming open with EBUSY, other OSes behave alike), while
// Chromium lets every getUserMedia call, in any tab, use an open camera:
// the device runs once and each request gets tracks of its own, adapted
// by cropping, scaling and frame-rate decimation of the current format.
//
// A camHub owns the open device of one backend id; every Sources.Camera
// call for that id gets a CameraView, an mstream.Source of its own (its
// own end: stopping one page's capture leaves the others running). The
// device closes with its last view. While a view is the hub's only one,
// applyConstraints may switch the device format (mstream.Reconfigurable).
//
// Lock order: hubs.mu, then camHub.mu, then the VideoSource locks.

var hubs struct {
	mu sync.Mutex
	m  map[string]*camHub
}

// camHub is one open camera shared by its views.
type camHub struct {
	id  string
	dev mstream.Device // every native format, for reconfiguration
	gen uint64         // platform.CaptureBackendGeneration at open

	mu    sync.Mutex
	cur   *VideoSource
	views []*CameraView
	gone  bool // device closed or lost: no new views
}

// MaxCameraViews bounds the views (getUserMedia calls) of one open
// camera; past it a request fails with NotReadableError.
const MaxCameraViews = 64

// errTooManyViews refuses a view past MaxCameraViews.
var errTooManyViews = errors.New("capturesrc: too many users of the camera")

// openRetry bounds how long opening waits for a device that is still
// being released (a page closing its capture just before another opens).
var openRetry = 1500 * time.Millisecond

// openCameraRetry opens a camera, retrying while it reports busy.
func openCameraRetry(id string, f mstream.Format) (platform.VideoCapture, error) {
	deadline := time.Now().Add(openRetry)
	wait := 50 * time.Millisecond
	for {
		c, err := platform.OpenCamera(id, platform.VideoFormat{Width: f.Width, Height: f.Height, FPS: f.FPS})
		if err == nil || !errors.Is(err, platform.ErrDeviceBusy) || time.Now().Add(wait).After(deadline) {
			return c, err
		}
		time.Sleep(wait)
		wait = min(2*wait, 400*time.Millisecond)
	}
}

// openSharedCamera returns a view of device d for constraints c: of the
// already open device (its current format only, as Chromium restricts
// an in-use device's capabilities), else of the device opened at the
// selected format.
func openSharedCamera(d mstream.Device, c mstream.Constraints) (*CameraView, error) {
	hubs.mu.Lock()
	defer hubs.mu.Unlock()
	gen := platform.CaptureBackendGeneration()
	if h := hubs.m[d.ID]; h != nil {
		h.mu.Lock()
		if !h.gone && h.cur != nil && h.gen == gen {
			st := h.cur.Settings()
			f := mstream.Format{Width: st.Width, Height: st.Height, FPS: st.FrameRate}
			if len(h.views) >= MaxCameraViews {
				h.mu.Unlock()
				return nil, errTooManyViews
			}
			sel, oe := mstream.SelectTrackSettings(withFormats(d, f), f, c)
			if oe != nil {
				h.mu.Unlock()
				return nil, oe
			}
			sel.Device = d
			v := h.addViewLocked()
			v.setInitial(sel, c)
			h.mu.Unlock()
			return v, nil
		}
		h.mu.Unlock()
		delete(hubs.m, d.ID)
	}
	sel, oe := mstream.SelectSettings([]mstream.Device{d}, mstream.Video, c)
	if oe != nil {
		return nil, oe
	}
	vc, err := openCameraRetry(d.ID, sel.Format)
	if err != nil {
		return nil, err
	}
	src, err := NewVideoSource(vc, d, false)
	if err != nil {
		return nil, err
	}
	h := &camHub{id: d.ID, dev: d, gen: gen}
	if hubs.m == nil {
		hubs.m = map[string]*camHub{}
	}
	hubs.m[d.ID] = h
	h.mu.Lock()
	h.setCurLocked(src)
	v := h.addViewLocked()
	v.setInitial(sel, c)
	h.mu.Unlock()
	return v, nil
}

func withFormats(d mstream.Device, f mstream.Format) mstream.Device {
	d.Formats = []mstream.Format{f}
	return d
}

// SharedCameraUsers returns how many views use the open camera id (tests,
// diagnostics).
func SharedCameraUsers(id string) int {
	hubs.mu.Lock()
	h := hubs.m[id]
	hubs.mu.Unlock()
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.views)
}

func (h *camHub) addViewLocked() *CameraView {
	v := &CameraView{hub: h}
	v.OnWants(func(mstream.Wants) { h.updateAttach(v) })
	h.views = append(h.views, v)
	return v
}

// setCurLocked makes src the running capture and hooks its end and mute.
func (h *camHub) setCurLocked(src *VideoSource) {
	h.cur = src
	// the callbacks may run at once or on the goroutine that stops src
	// while it holds the hub's locks: they take the locks on their own
	// goroutine
	src.OnEnded(func() { go h.curEnded(src) })
	src.OnMuted(func(m bool) {
		go func() {
			h.mu.Lock()
			views := append([]*CameraView(nil), h.views...)
			cur := h.cur
			h.mu.Unlock()
			if cur != src {
				return
			}
			for _, v := range views {
				v.SetMuted(m)
			}
		}()
	})
}

// curEnded: the capture src ended. Unless the hub replaced it on purpose
// (reconfiguration, last view gone), the device is lost: every view ends.
func (h *camHub) curEnded(src *VideoSource) {
	hubs.mu.Lock()
	h.mu.Lock()
	if h.cur != src {
		h.mu.Unlock()
		hubs.mu.Unlock()
		return
	}
	h.cur, h.gone = nil, true
	views := h.views
	h.views = nil
	if hubs.m[h.id] == h {
		delete(hubs.m, h.id)
	}
	h.mu.Unlock()
	hubs.mu.Unlock()
	for _, v := range views {
		v.End()
	}
}

// updateAttach registers v as a sink of the running capture while v has
// sinks of its own (the capture converts frames only while someone
// consumes them).
func (h *camHub) updateAttach(v *CameraView) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cur == nil {
		return
	}
	if v.HasSinks() && !v.Ended() {
		h.cur.AddVideoSink(v, v.Wants())
	} else {
		h.cur.RemoveVideoSink(v)
	}
}

// removeView drops v; the device closes with the last view.
func (h *camHub) removeView(v *CameraView) {
	hubs.mu.Lock()
	h.mu.Lock()
	for i, x := range h.views {
		if x == v {
			h.views = append(h.views[:i:i], h.views[i+1:]...)
			break
		}
	}
	var stop *VideoSource
	if h.cur != nil {
		h.cur.RemoveVideoSink(v)
		if len(h.views) == 0 {
			stop, h.cur, h.gone = h.cur, nil, true
			if hubs.m[h.id] == h {
				delete(hubs.m, h.id)
			}
		}
	}
	h.mu.Unlock()
	hubs.mu.Unlock()
	if stop != nil {
		stop.Stop()
	}
}

// reconfigure reopens the device at f for its only view v.
func (h *camHub) reconfigure(v *CameraView, f mstream.Format) (mstream.Format, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.cur
	if old == nil || len(h.views) != 1 || h.views[0] != v {
		return h.formatLocked(), errors.New("capturesrc: camera is shared")
	}
	prev := old.Settings()
	prevF := mstream.Format{Width: prev.Width, Height: prev.Height, FPS: prev.FrameRate}
	h.cur = nil // curEnded ignores the old capture
	old.Stop()
	src, err := h.openLocked(f)
	if err != nil {
		src, err = h.openLocked(prevF)
		if err != nil {
			h.gone = true
			go v.End() // the device is gone (End runs callbacks: not under h.mu)
			return prevF, err
		}
	}
	h.setCurLocked(src)
	if v.HasSinks() {
		src.AddVideoSink(v, v.Wants())
	}
	return h.formatLocked(), nil
}

func (h *camHub) openLocked(f mstream.Format) (*VideoSource, error) {
	vc, err := openCameraRetry(h.id, f)
	if err != nil {
		return nil, err
	}
	return NewVideoSource(vc, h.dev, false)
}

func (h *camHub) formatLocked() mstream.Format {
	if h.cur == nil {
		return mstream.Format{}
	}
	st := h.cur.Settings()
	return mstream.Format{Width: st.Width, Height: st.Height, FPS: st.FrameRate}
}

// CameraView is one user's source of a shared camera.
type CameraView struct {
	mstream.SourceBase
	hub *camHub
	initial

	mu      sync.Mutex
	stopped bool
}

// OnFrame implements mstream.VideoSink (frames of the running capture).
func (v *CameraView) OnFrame(f *video.Frame, captured time.Time) { v.DeliverVideo(f, captured) }

func (v *CameraView) Kind() mstream.Kind { return mstream.Video }
func (v *CameraView) Remote() bool       { return false }

func (v *CameraView) Label() string { return v.hub.dev.Label }

// Settings are the running capture's (its current native format).
func (v *CameraView) Settings() mstream.Settings {
	h := v.hub
	h.mu.Lock()
	cur := h.cur
	h.mu.Unlock()
	if cur == nil {
		d := h.dev
		return mstream.Settings{DeviceID: d.ID, GroupID: d.GroupID, FacingMode: d.Facing, ResizeMode: mstream.ResizeNone}
	}
	return cur.Settings()
}

// Capabilities are the device's (every native format).
func (v *CameraView) Capabilities() mstream.Capabilities {
	h := v.hub
	h.mu.Lock()
	cur := h.cur
	h.mu.Unlock()
	if cur == nil {
		return mstream.Capabilities{DeviceID: h.dev.ID, GroupID: h.dev.GroupID}
	}
	return cur.Capabilities()
}

// Apply implements mstream.Source (tracks adapt; see Reconfigure).
func (v *CameraView) Apply(mstream.Constraints) error { return nil }

// DeviceFormats implements mstream.Reconfigurable.
func (v *CameraView) DeviceFormats() mstream.Device { return v.hub.dev }

// Exclusive implements mstream.Reconfigurable.
func (v *CameraView) Exclusive() bool {
	h := v.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.views) == 1 && h.views[0] == v && h.cur != nil
}

// Reconfigure implements mstream.Reconfigurable.
func (v *CameraView) Reconfigure(f mstream.Format) (mstream.Format, error) {
	if v.Ended() {
		return mstream.Format{}, mstream.ErrEnded
	}
	return v.hub.reconfigure(v, f)
}

// Stop ends this view (its tracks end); the device closes with the last
// view.
func (v *CameraView) Stop() {
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	v.stopped = true
	v.mu.Unlock()
	v.hub.removeView(v)
	v.End()
}
