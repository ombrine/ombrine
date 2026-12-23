package webapi

// WebRTC bindings: the bridge to the MediaStream bindings.
//
// MediaStream and MediaStreamTrack are WEB-MEDIA's classes (seat 12,
// webapi/mediastream.go). The RTC bindings need four conversions; WEB-MEDIA
// installs them by setting rtcMedia from an init function of its file
// (requested in webapi/TODO.md). Until then the fallbacks below accept JS
// objects whose host value is the mstream object itself and wrap Go objects
// with the MediaStreamTrack / MediaStream classes when those exist, keeping
// one wrapper per Go object and window.

import (
	"browser/js"
	"browser/media/mstream"
)

// rtcMediaBridge converts between MediaStream(Track) JS objects and their
// Go side.
type rtcMediaBridge struct {
	TrackOf  func(w *Window, v js.Value) (*mstream.Track, bool)
	StreamOf func(w *Window, v js.Value) (*mstream.Stream, bool)
	// WrapTrack and WrapStream return the window's wrapper (one per Go
	// object, created on first use).
	WrapTrack  func(w *Window, t *mstream.Track) js.Value
	WrapStream func(w *Window, s *mstream.Stream) js.Value
}

// rtcMedia is set by the MediaStream bindings. It is used only when the
// window has their classes (installed before installRTC); otherwise, and
// for nil fields, the fallbacks below apply.
var rtcMedia rtcMediaBridge

func (w *Window) rtcTrackOf(v js.Value) (*mstream.Track, bool) {
	if rtcMedia.TrackOf != nil && w.classes["MediaStreamTrack"] != nil {
		return rtcMedia.TrackOf(w, v)
	}
	if o := v.Object(); o != nil {
		t, ok := o.Host().(*mstream.Track)
		return t, ok && t != nil
	}
	return nil, false
}

func (w *Window) rtcStreamOf(v js.Value) (*mstream.Stream, bool) {
	if rtcMedia.StreamOf != nil && w.classes["MediaStream"] != nil {
		return rtcMedia.StreamOf(w, v)
	}
	if o := v.Object(); o != nil {
		s, ok := o.Host().(*mstream.Stream)
		return s, ok && s != nil
	}
	return nil, false
}

func (w *Window) rtcWrapTrack(t *mstream.Track) js.Value {
	if t == nil {
		return js.Null
	}
	if rtcMedia.WrapTrack != nil && w.classes["MediaStreamTrack"] != nil {
		return rtcMedia.WrapTrack(w, t)
	}
	st := w.rtcState()
	if o := st.trackWrappers[t]; o != nil {
		return o.Value()
	}
	cl := w.classes["MediaStreamTrack"]
	if cl == nil {
		cl = st.fallbackTrack
	}
	o := w.rt.NewHostObject(cl.JS, t)
	st.trackWrappers[t] = o
	return o.Value()
}

func (w *Window) rtcWrapStream(s *mstream.Stream) js.Value {
	if s == nil {
		return js.Null
	}
	if rtcMedia.WrapStream != nil && w.classes["MediaStream"] != nil {
		return rtcMedia.WrapStream(w, s)
	}
	st := w.rtcState()
	if o := st.streamWrappers[s]; o != nil {
		return o.Value()
	}
	cl := w.classes["MediaStream"]
	if cl == nil {
		cl = st.fallbackStream
	}
	o := w.rt.NewHostObject(cl.JS, s)
	st.streamWrappers[s] = o
	return o.Value()
}

// installRTCMediaFallback defines minimal hidden MediaStream /
// MediaStreamTrack classes used only when WEB-MEDIA's are absent (remote
// tracks still need an object for RTCTrackEvent.track).
func (w *Window) installRTCMediaFallback(st *rtcWindowState) {
	if w.classes["MediaStreamTrack"] == nil {
		cl := w.HiddenClass("RTCMediaStreamTrackFallback", "EventTarget")
		th := func(c *Call) *mstream.Track { return HostAs[*mstream.Track](c) }
		cl.Getter("id", func(c *Call) js.Value { return Str(th(c).ID()) })
		cl.Getter("kind", func(c *Call) js.Value { return Str(th(c).Kind().String()) })
		cl.Getter("label", func(c *Call) js.Value { return Str(th(c).Label()) })
		cl.Getter("readyState", func(c *Call) js.Value { return Str(th(c).ReadyState().String()) })
		cl.Getter("muted", func(c *Call) js.Value { return Bool(th(c).Muted()) })
		cl.Prop("enabled", func(c *Call) js.Value { return Bool(th(c).Enabled()) },
			func(c *Call, v js.Value) { th(c).SetEnabled(c.RT.ToBoolean(v)) })
		cl.Method("stop", 0, func(c *Call) js.Value { th(c).Stop(); return js.Undefined })
		st.fallbackTrack = cl
	}
	if w.classes["MediaStream"] == nil {
		cl := w.HiddenClass("RTCMediaStreamFallback", "EventTarget")
		sh := func(c *Call) *mstream.Stream { return HostAs[*mstream.Stream](c) }
		cl.Getter("id", func(c *Call) js.Value { return Str(sh(c).ID()) })
		tracks := func(c *Call, kind mstream.Kind) js.Value {
			var vals []js.Value
			for _, t := range sh(c).Tracks() {
				if kind == 0 || t.Kind() == kind {
					vals = append(vals, w.rtcWrapTrack(t))
				}
			}
			return w.NewArray(vals...)
		}
		cl.Method("getTracks", 0, func(c *Call) js.Value { return tracks(c, 0) })
		cl.Method("getAudioTracks", 0, func(c *Call) js.Value { return tracks(c, mstream.Audio) })
		cl.Method("getVideoTracks", 0, func(c *Call) js.Value { return tracks(c, mstream.Video) })
		st.fallbackStream = cl
	}
}
