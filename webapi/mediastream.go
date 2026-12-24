package webapi

// MediaStream and MediaStreamTrack bindings (Media Capture and Streams;
// videoconferencing design seat 12, WEB-MEDIA). The Go side is
// media/mstream; this file keeps one JS wrapper per Go object and window,
// turns track state changes into events on the page loop, and converts
// constraints, settings and capabilities.
//
// Exposure: MediaStream, MediaStreamTrack, MediaStreamTrackEvent and
// OverconstrainedError exist in every window (as in Chromium; they give
// no device access). navigator.mediaDevices (mediadevices.go) needs a
// CaptureHost and a secure context.

import (
	"math"

	"browser/dom"
	"browser/js"
	"browser/media/mstream"
)

// CaptureIDHost is an optional extension of CaptureHost: it maps backend
// device and group ids to the ids the calling document sees (HMAC per
// origin, design b' "Devices and fingerprinting"). Without it the backend
// ids are shown (tests).
type CaptureIDHost interface {
	PageDeviceID(backendID string) string
}

// msState is the window's MediaStream state (stored on the document node:
// the Window type belongs to the webapi owner).
type msState struct {
	tracks  map[*mstream.Track]*jsTrack
	streams map[*mstream.Stream]*jsStream
	devices *mediaDevicesObj
	lives   map[*mediaEl]*liveEl
}

const msStateKey = "webapi.mediastream"

// maxTrackWrappers bounds the wrappers kept per window; past it ended
// tracks that no stream holds are forgotten.
const maxTrackWrappers = 4096

func (w *Window) msSt() *msState {
	if w.doc == nil {
		return nil
	}
	if st, ok := w.doc.Node.UserData(msStateKey).(*msState); ok {
		return st
	}
	st := &msState{tracks: map[*mstream.Track]*jsTrack{}, streams: map[*mstream.Stream]*jsStream{}}
	w.doc.Node.SetUserData(msStateKey, st)
	return st
}

// jsTrack is the host of a MediaStreamTrack object.
type jsTrack struct {
	Target
	w      *Window
	t      *mstream.Track
	obj    *js.Object
	ended  bool // the page saw readyState "ended"
	canvas *canvasCapture
	// applyQ: applyConstraints calls waiting for one that switches the
	// device format off the event loop (mediadevices.go applyLater)
	applyQ    []func()
	applyBusy bool
}

// jsStream is the host of a MediaStream object.
type jsStream struct {
	Target
	w      *Window
	s      *mstream.Stream
	obj    *js.Object
	active bool
}

func init() {
	rtcMedia = rtcMediaBridge{
		TrackOf: func(w *Window, v js.Value) (*mstream.Track, bool) {
			if jt := w.jsTrackOf(v); jt != nil {
				return jt.t, true
			}
			return nil, false
		},
		StreamOf: func(w *Window, v js.Value) (*mstream.Stream, bool) {
			if js := w.jsStreamOf(v); js != nil {
				return js.s, true
			}
			return nil, false
		},
		WrapTrack:  func(w *Window, t *mstream.Track) js.Value { return w.wrapTrack(t).obj.Value() },
		WrapStream: func(w *Window, s *mstream.Stream) js.Value { return w.wrapStream(s).obj.Value() },
	}
}

func (w *Window) jsTrackOf(v js.Value) *jsTrack {
	if o := v.Object(); o != nil {
		if jt, ok := o.Host().(*jsTrack); ok && jt.w == w {
			return jt
		}
	}
	return nil
}

func (w *Window) jsStreamOf(v js.Value) *jsStream {
	if o := v.Object(); o != nil {
		if s, ok := o.Host().(*jsStream); ok && s.w == w {
			return s
		}
	}
	return nil
}

// wrapTrack returns the window's wrapper of t (one per track).
func (w *Window) wrapTrack(t *mstream.Track) *jsTrack {
	st := w.msSt()
	if jt := st.tracks[t]; jt != nil {
		return jt
	}
	cl := w.classes["MediaStreamTrack"]
	jt := &jsTrack{w: w, t: t}
	jt.obj = w.rt.NewHostObject(cl.JS, jt)
	jt.SetJSObject(jt.obj)
	w.registerTrack(jt)
	return jt
}

// registerTrack records a new wrapper and forwards its track's events.
func (w *Window) registerTrack(jt *jsTrack) {
	st := w.msSt()
	if len(st.tracks) >= maxTrackWrappers {
		w.pruneTracks(st)
	}
	t := jt.t
	st.tracks[t] = jt
	jt.ended = t.ReadyState() == mstream.Ended
	t.OnEnded(func() { w.Post("mediastream", func() { w.trackEnded(jt) }) })
	t.OnMute(func(m bool) {
		w.Post("mediastream", func() {
			if jt.ended {
				return
			}
			name := "unmute"
			if m {
				name = "mute"
			}
			w.FireEvent(jt, name, false, false)
		})
	})
}

// pruneTracks drops wrappers of ended tracks no stream holds.
func (w *Window) pruneTracks(st *msState) {
	held := map[*mstream.Track]bool{}
	for s := range st.streams {
		for _, t := range s.Tracks() {
			held[t] = true
		}
	}
	for t, jt := range st.tracks {
		if jt.ended && !held[t] {
			delete(st.tracks, t)
		}
	}
}

// trackEnded runs on the page loop after t ended: "ended" fires only when
// the source ended (not after stop()), then the streams holding it may
// become inactive.
func (w *Window) trackEnded(jt *jsTrack) {
	if !jt.ended {
		jt.ended = true
		if !jt.t.StoppedLocally() {
			w.FireEvent(jt, "ended", false, false)
		}
	}
	w.updateStreamsActive()
	for _, le := range w.lives() {
		le.update()
	}
}

// updateStreamsActive fires "inactive"/"active" on streams whose state
// changed (Chromium still fires both).
func (w *Window) updateStreamsActive() {
	st := w.msSt()
	for _, s := range st.streams {
		a := s.s.Active()
		if a == s.active {
			continue
		}
		s.active = a
		if a {
			w.FireEvent(s, "active", false, false)
		} else {
			w.FireEvent(s, "inactive", false, false)
		}
	}
}

// wrapStream returns the window's wrapper of s.
func (w *Window) wrapStream(s *mstream.Stream) *jsStream {
	st := w.msSt()
	if x := st.streams[s]; x != nil {
		return x
	}
	x := &jsStream{w: w, s: s, active: s.Active()}
	x.obj = w.rt.NewHostObject(w.classes["MediaStream"].JS, x)
	x.SetJSObject(x.obj)
	w.addStream(st, x)
	return x
}

// maxStreamWrappers bounds the streams tracked per window for
// active/inactive events; past it inactive streams are forgotten (they
// keep working, but fire no further active/inactive events).
const maxStreamWrappers = 4096

func (w *Window) addStream(st *msState, x *jsStream) {
	if len(st.streams) >= maxStreamWrappers {
		for s, y := range st.streams {
			if !y.active && !s.Active() {
				delete(st.streams, s)
			}
		}
		if len(st.streams) >= maxStreamWrappers {
			return // all active: this one fires no active/inactive events
		}
	}
	st.streams[x.s] = x
}

// NewMediaStreamValue wraps Go tracks in a new MediaStream object (used by
// getUserMedia and other producers).
func (w *Window) newStreamValue(tracks []*mstream.Track) js.Value {
	return w.wrapStream(mstream.NewStream(tracks...)).obj.Value()
}

// StopMediaCapture stops every capture track of the window (navigation,
// tab close, Page.StopCapture; for the engine). Tracks end with "ended"
// events as when the device goes away.
func (w *Window) StopMediaCapture() {
	if w.doc == nil {
		return
	}
	st, ok := w.doc.Node.UserData(msStateKey).(*msState)
	if !ok {
		return
	}
	for t := range st.tracks {
		if src := t.Source(); src != nil && !src.Remote() && !src.Settings().Generated {
			src.Stop()
		}
	}
}

// pageID maps a backend device/group id to the id this document sees.
func (w *Window) pageID(id string) string {
	if id == "" {
		return ""
	}
	if h, ok := w.host.(CaptureIDHost); ok {
		return h.PageDeviceID(id)
	}
	return id
}

// ---------------------------------------------------------------- constraints

// jsCV is an mstream.Value over a JS value (read inside a binding call:
// getters that throw propagate as the call's exception).
type jsCV struct {
	w *Window
	v js.Value
}

func (j jsCV) Kind() mstream.ValueKind {
	switch {
	case j.v.IsUndefined():
		return mstream.VUndefined
	case j.v.IsNull():
		return mstream.VNull
	case j.v.IsBool():
		return mstream.VBool
	case j.v.IsNumber():
		return mstream.VNumber
	case j.v.IsString():
		return mstream.VString
	case j.v.IsObject():
		if j.v.Object().IsArray() {
			return mstream.VArray
		}
		return mstream.VObject
	}
	return mstream.VString
}

func (j jsCV) Bool() bool   { return j.w.rt.ToBoolean(j.v) }
func (j jsCV) Num() float64 { return j.w.toNum(j.v) }
func (j jsCV) Str() string {
	s := j.w.toStr(j.v)
	if len(s) > mstream.MaxConstraintString {
		s = s[:mstream.MaxConstraintString]
	}
	return s
}

func (j jsCV) Get(name string) mstream.Value {
	o := j.v.Object()
	if o == nil {
		return jsCV{j.w, js.Undefined}
	}
	return jsCV{j.w, j.w.get(o, name)}
}

func (j jsCV) Len() int {
	o := j.v.Object()
	if o == nil || !o.IsArray() {
		return 0
	}
	n := j.w.toNum(j.w.get(o, "length"))
	if math.IsNaN(n) || n < 0 {
		return 0
	}
	return int(math.Min(n, 1<<20))
}

func (j jsCV) Index(i int) mstream.Value {
	o := j.v.Object()
	if o == nil {
		return jsCV{j.w, js.Undefined}
	}
	v, err := o.Index(j.w.rt, i)
	if err != nil {
		panic(throwSignal{err})
	}
	return jsCV{j.w, v}
}

// parseTrackConstraints converts a MediaTrackConstraints argument.
func (w *Window) parseTrackConstraints(c *Call, v js.Value, prefix string) (mstream.Constraints, bool) {
	cons, ok, err := mstream.ParseConstraints(jsCV{w, v})
	if err != nil {
		c.TypeError("%s%s", prefix, err.Error())
	}
	return cons, ok
}

// constraintValue renders one constraint as getConstraints() does: a
// bare value for an ideal-only constraint, else an object of its members
// in lexicographic order.
func (w *Window) constraintValue(k mstream.Constraint) js.Value {
	strs := func(s []string) js.Value {
		if len(s) == 1 {
			return Str(s[0])
		}
		return w.StrArray(s)
	}
	onlyIdeal := k.ExactNum == nil && k.Min == nil && k.Max == nil && k.ExactBool == nil && len(k.Exact) == 0
	if onlyIdeal {
		switch {
		case k.IdealNum != nil:
			return Num(*k.IdealNum)
		case k.IdealBool != nil:
			return Bool(*k.IdealBool)
		case len(k.Ideal) > 0:
			return strs(k.Ideal)
		}
	}
	o := w.rt.NewObject()
	set := func(name string, v js.Value) { o.DefineDataProperty(name, v, true, true, true) }
	switch {
	case k.ExactNum != nil:
		set("exact", Num(*k.ExactNum))
	case k.ExactBool != nil:
		set("exact", Bool(*k.ExactBool))
	case len(k.Exact) > 0:
		set("exact", strs(k.Exact))
	}
	switch {
	case k.IdealNum != nil:
		set("ideal", Num(*k.IdealNum))
	case k.IdealBool != nil:
		set("ideal", Bool(*k.IdealBool))
	case len(k.Ideal) > 0:
		set("ideal", strs(k.Ideal))
	}
	if k.Max != nil {
		set("max", Num(*k.Max))
	}
	if k.Min != nil {
		set("min", Num(*k.Min))
	}
	return o.Value()
}

func (w *Window) constraintSetObject(cs mstream.ConstraintSet, adv []mstream.ConstraintSet, withAdv bool) *js.Object {
	o := w.rt.NewObject()
	names := cs.Names()
	if withAdv && len(adv) > 0 {
		names = append(names, "advanced")
		sortStrings(names)
	}
	for _, n := range names {
		if n == "advanced" {
			vals := make([]js.Value, 0, len(adv))
			for _, a := range adv {
				vals = append(vals, w.constraintSetObject(a, nil, false).Value())
			}
			o.DefineDataProperty(n, w.NewArray(vals...), true, true, true)
			continue
		}
		o.DefineDataProperty(n, w.constraintValue(cs[n]), true, true, true)
	}
	return o
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// translateIDs replaces page-visible device/group ids in c by the
// track's backend ids so that selection compares like with like.
func (w *Window) translateIDs(c mstream.Constraints, s mstream.Settings) mstream.Constraints {
	if _, ok := w.host.(CaptureIDHost); !ok {
		return c
	}
	fix := func(cs mstream.ConstraintSet) mstream.ConstraintSet {
		out := make(mstream.ConstraintSet, len(cs))
		for name, k := range cs {
			if name == "deviceId" || name == "groupId" {
				backend := s.DeviceID
				if name == "groupId" {
					backend = s.GroupID
				}
				page := w.pageID(backend)
				m := func(l []string) []string {
					r := make([]string, len(l))
					for i, x := range l {
						if x == page {
							x = backend
						} else if x == backend {
							x = "\x00" + x // a backend id typed by the page never matches
						}
						r[i] = x
					}
					return r
				}
				k.Exact, k.Ideal = m(k.Exact), m(k.Ideal)
			}
			out[name] = k
		}
		return out
	}
	r := mstream.Constraints{Basic: fix(c.Basic)}
	for _, a := range c.Advanced {
		r.Advanced = append(r.Advanced, fix(a))
	}
	return r
}

// ---------------------------------------------------------------- settings

func rangeObj(w *Window, r mstream.Range) js.Value {
	return w.PlainObject("max", r.Max, "min", r.Min).Value()
}

func boolsVal(w *Window, b []bool, extra []string) js.Value {
	vals := make([]js.Value, 0, len(b)+len(extra))
	for _, x := range b {
		vals = append(vals, Bool(x))
	}
	for _, x := range extra {
		vals = append(vals, Str(x))
	}
	return w.NewArray(vals...)
}

// settingsObject renders MediaTrackSettings (members in lexicographic
// order, only those that apply to the kind).
func (w *Window) settingsObject(t *mstream.Track, s mstream.Settings) js.Value {
	var kv []any
	if t.Kind() == mstream.Audio {
		var ec any = s.EchoCancellation
		if s.EchoCancellationMode != "" {
			ec = s.EchoCancellationMode
		}
		if s.Generated {
			return w.PlainObject("channelCount", s.ChannelCount, "deviceId", s.DeviceID, "latency", s.Latency,
				"sampleRate", s.SampleRate, "sampleSize", s.SampleSize).Value()
		}
		kv = []any{"autoGainControl", s.AutoGainControl, "channelCount", s.ChannelCount, "deviceId", w.pageID(s.DeviceID)}
		kv = append(kv, "echoCancellation", w.ToJS(ec))
		if s.GroupID != "" {
			kv = append(kv, "groupId", w.pageID(s.GroupID))
		}
		kv = append(kv, "latency", s.Latency, "noiseSuppression", s.NoiseSuppression, "sampleRate", s.SampleRate,
			"sampleSize", s.SampleSize)
		if s.SuppressLocalAudioPlayback != nil {
			kv = append(kv, "suppressLocalAudioPlayback", *s.SuppressLocalAudioPlayback)
		}
		kv = append(kv, "voiceIsolation", s.VoiceIsolation)
		return w.PlainObject(kv...).Value()
	}
	ar := s.AspectRatio
	if ar == 0 && s.Height > 0 {
		ar = float64(s.Width) / float64(s.Height)
	}
	kv = []any{"aspectRatio", ar}
	if s.CursorMode != "" {
		kv = append(kv, "cursor", s.CursorMode)
	}
	if s.Generated {
		kv = append(kv, "deviceId", s.DeviceID)
	} else {
		kv = append(kv, "deviceId", w.pageID(s.DeviceID))
	}
	if s.DisplaySurface != "" {
		kv = append(kv, "displaySurface", s.DisplaySurface)
	}
	if s.FacingMode != "" {
		kv = append(kv, "facingMode", s.FacingMode)
	}
	kv = append(kv, "frameRate", s.FrameRate)
	if s.GroupID != "" {
		kv = append(kv, "groupId", w.pageID(s.GroupID))
	}
	kv = append(kv, "height", s.Height)
	if s.DisplaySurface != "" {
		kv = append(kv, "logicalSurface", s.LogicalSurface)
	}
	if s.ResizeMode != "" {
		kv = append(kv, "resizeMode", s.ResizeMode)
	}
	kv = append(kv, "width", s.Width)
	return w.PlainObject(kv...).Value()
}

func (w *Window) capabilitiesObject(t *mstream.Track, c mstream.Capabilities) js.Value {
	o := w.rt.NewObject()
	set := func(n string, v js.Value) { o.DefineDataProperty(n, v, true, true, true) }
	if t.Kind() == mstream.Audio {
		if len(c.AutoGainControl) > 0 {
			set("autoGainControl", boolsVal(w, c.AutoGainControl, nil))
		}
		if c.ChannelCount.Max >= c.ChannelCount.Min && c.ChannelCount.Max > 0 {
			set("channelCount", rangeObj(w, c.ChannelCount))
		}
		set("deviceId", Str(w.pageID(c.DeviceID)))
		if len(c.EchoCancellation) > 0 {
			set("echoCancellation", boolsVal(w, c.EchoCancellation, c.EchoCancellationModes))
		}
		if c.GroupID != "" {
			set("groupId", Str(w.pageID(c.GroupID)))
		}
		if c.Latency.Max >= c.Latency.Min && c.Latency.Max > 0 {
			set("latency", rangeObj(w, c.Latency))
		}
		if len(c.NoiseSuppression) > 0 {
			set("noiseSuppression", boolsVal(w, c.NoiseSuppression, nil))
		}
		if c.SampleRate.Max >= c.SampleRate.Min && c.SampleRate.Max > 0 {
			set("sampleRate", rangeObj(w, c.SampleRate))
		}
		if c.SampleSize.Max >= c.SampleSize.Min && c.SampleSize.Max > 0 {
			set("sampleSize", rangeObj(w, c.SampleSize))
		}
		if len(c.VoiceIsolation) > 0 {
			set("voiceIsolation", boolsVal(w, c.VoiceIsolation, nil))
		}
		return o.Value()
	}
	if c.AspectRatio.Max >= c.AspectRatio.Min && c.AspectRatio.Max > 0 {
		set("aspectRatio", rangeObj(w, c.AspectRatio))
	}
	set("deviceId", Str(w.pageID(c.DeviceID)))
	if c.DisplaySurface != "" {
		set("displaySurface", Str(c.DisplaySurface))
	}
	if c.FacingMode != nil {
		set("facingMode", w.StrArray(c.FacingMode))
	}
	if c.FrameRate.Max >= c.FrameRate.Min && c.FrameRate.Max > 0 {
		set("frameRate", rangeObj(w, c.FrameRate))
	}
	if c.GroupID != "" {
		set("groupId", Str(w.pageID(c.GroupID)))
	}
	if c.Height.Max >= c.Height.Min && c.Height.Max > 0 {
		set("height", rangeObj(w, c.Height))
	}
	if len(c.ResizeMode) > 0 {
		set("resizeMode", w.StrArray(c.ResizeMode))
	}
	if c.Width.Max >= c.Width.Min && c.Width.Max > 0 {
		set("width", rangeObj(w, c.Width))
	}
	return o.Value()
}

// ---------------------------------------------------------------- errors

// overconstrainedHost is the host of OverconstrainedError objects.
type overconstrainedHost struct {
	dom.DOMException
	constraint string
}

func (w *Window) newOverconstrained(constraint, msg string) js.Value {
	e := &overconstrainedHost{DOMException: dom.DOMException{Name: "OverconstrainedError", Message: msg}, constraint: constraint}
	return w.rt.NewHostObject(w.classes["OverconstrainedError"].JS, e).Value()
}

// captureErrorValue converts a CaptureResult error to the JS value to
// reject with.
func (w *Window) captureErrorValue(name, msg, constraint string) js.Value {
	if name == "OverconstrainedError" {
		return w.newOverconstrained(constraint, msg)
	}
	if name == "TypeError" {
		return w.ErrorValue(TypeErr("%s", msg))
	}
	if name == "" {
		name = "AbortError"
	}
	return w.newDOMException(name, msg)
}

// ---------------------------------------------------------------- install

var videoHints = map[string]bool{"": true, "motion": true, "detail": true, "text": true}
var audioHints = map[string]bool{"": true, "speech": true, "speech-recognition": true, "music": true}

// installMediaStreams defines MediaStream, MediaStreamTrack,
// MediaStreamTrackEvent and OverconstrainedError (once per window).
func (w *Window) installMediaStreams() {
	if w.classes["MediaStreamTrack"] != nil || w.classes["EventTarget"] == nil || w.doc == nil {
		return
	}
	// OverconstrainedError(constraint, message)
	oe := w.DefineClass("OverconstrainedError", "DOMException", func(c *Call) js.Value {
		c.Need(1)
		e := &overconstrainedHost{DOMException: dom.DOMException{Name: "OverconstrainedError", Message: c.StrOr(1, "")}, constraint: c.Str(0)}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	oh := func(c *Call) *overconstrainedHost { return HostAs[*overconstrainedHost](c) }
	oe.Getter("constraint", func(c *Call) js.Value { return Str(oh(c).constraint) })
	// DOMException's accessors only know their own host types
	oe.Getter("name", func(c *Call) js.Value { return Str(oh(c).Name) })
	oe.Getter("message", func(c *Call) js.Value { return Str(oh(c).Message) })
	oe.Getter("code", func(c *Call) js.Value { return Int(0) })

	// MediaStreamTrackEvent(type, {track})
	te := w.DefineClass("MediaStreamTrackEvent", "Event", func(c *Call) js.Value {
		const pfx = "Failed to construct 'MediaStreamTrackEvent': "
		if len(c.Args) < 2 {
			c.TypeError(pfx+"2 arguments required, but only %d present.", len(c.Args))
		}
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "MediaStreamTrackEvent"
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if dict == nil && !c.Arg(1).IsNullish() {
			c.TypeError(pfx + "The provided value is not of type 'MediaStreamTrackEventInit'.")
		}
		w.initEventDict(c, e, dict)
		tv := js.Undefined
		if dict != nil {
			tv = c.Get(dict, "track")
		}
		if tv.IsUndefined() {
			c.TypeError(pfx + "Failed to read the 'track' property from 'MediaStreamTrackEventInit': Required member is undefined.")
		}
		if w.jsTrackOf(tv) == nil {
			c.TypeError(pfx + "Failed to read the 'track' property from 'MediaStreamTrackEventInit': Failed to convert value to 'MediaStreamTrack'.")
		}
		d.setValue("track", tv)
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 2)
	te.Getter("track", func(c *Call) js.Value {
		if d := eventData(HostAs[*dom.Event](c)); d != nil {
			if v := d.value("track"); !v.IsUndefined() {
				return v
			}
		}
		return js.Null
	})

	w.installMediaStreamTrack()
	w.installMediaStream()
}

func (w *Window) installMediaStreamTrack() {
	mt := w.DefineClass("MediaStreamTrack", "EventTarget", nil, 0)
	th := func(c *Call) *jsTrack { return HostAs[*jsTrack](c) }
	mt.Getter("kind", func(c *Call) js.Value { return Str(th(c).t.Kind().String()) })
	mt.Getter("id", func(c *Call) js.Value { return Str(th(c).t.ID()) })
	mt.Getter("label", func(c *Call) js.Value { return Str(th(c).t.Label()) })
	mt.Prop("enabled", func(c *Call) js.Value { return Bool(th(c).t.Enabled()) },
		func(c *Call, v js.Value) { th(c).t.SetEnabled(c.RT.ToBoolean(v)) })
	mt.Getter("muted", func(c *Call) js.Value { return Bool(th(c).t.Muted()) })
	mt.Getter("readyState", func(c *Call) js.Value {
		jt := th(c)
		if jt.ended || jt.t.ReadyState() == mstream.Ended && jt.t.StoppedLocally() {
			return Str("ended")
		}
		return Str("live")
	})
	mt.Prop("contentHint", func(c *Call) js.Value { return Str(th(c).t.ContentHint()) }, func(c *Call, v js.Value) {
		jt := th(c)
		h := w.toStr(v)
		ok := videoHints[h]
		if jt.t.Kind() == mstream.Audio {
			ok = audioHints[h]
		}
		if ok {
			jt.t.SetContentHint(h)
		}
	})
	mt.Handlers("ended", "mute", "unmute", "capturehandlechange")
	mt.Method("clone", 0, func(c *Call) js.Value {
		jt := th(c)
		nt := w.wrapTrack(jt.t.Clone())
		nt.ended = jt.ended || jt.t.ReadyState() == mstream.Ended
		return nt.obj.Value()
	})
	mt.Method("stop", 0, func(c *Call) js.Value {
		jt := th(c)
		jt.ended = true
		jt.t.Stop()
		return js.Undefined
	})
	mt.Method("getCapabilities", 0, func(c *Call) js.Value {
		jt := th(c)
		return w.capabilitiesObject(jt.t, jt.t.Capabilities())
	})
	mt.Method("getSettings", 0, func(c *Call) js.Value {
		jt := th(c)
		return w.settingsObject(jt.t, jt.t.Settings())
	})
	mt.Method("getConstraints", 0, func(c *Call) js.Value {
		jt := th(c)
		cons := jt.t.Constraints()
		return w.constraintSetObject(cons.Basic, cons.Advanced, true).Value()
	})
	mt.Method("getCaptureHandle", 0, func(c *Call) js.Value { return js.Null })
	mt.PromiseMethod("applyConstraints", 0, func(c *Call) js.Value {
		jt := th(c)
		v := c.Arg(0)
		if !v.IsNullish() && v.Object() == nil {
			return w.RejectedPromise(TypeErr("%s", "Failed to execute 'applyConstraints' on 'MediaStreamTrack': The provided value is not of type 'MediaTrackConstraints'."))
		}
		cons, _, err := mstream.ParseConstraints(jsCV{w, v})
		if err != nil {
			return w.RejectedPromise(TypeErr("Failed to execute 'applyConstraints' on 'MediaStreamTrack': %s", err.Error()))
		}
		p, resolve, reject := w.rt.NewPromise()
		tc := w.translateIDs(cons, jt.t.Settings())
		finish := func(oe *mstream.OverconstrainedError) {
			if oe != nil {
				reject(w.newOverconstrained(oe.Constraint, ""))
			} else {
				resolve(js.Undefined)
			}
		}
		if jt.applyBusy || jt.t.WouldReconfigure(tc) {
			w.applyLater(jt, tc, finish) // a device reopen: off the loop, in order
		} else {
			finish(jt.t.ApplyConstraints(tc))
		}
		return p.Value()
	})
}

func (w *Window) installMediaStream() {
	ms := w.DefineClass("MediaStream", "EventTarget", func(c *Call) js.Value {
		const pfx = "Failed to construct 'MediaStream': "
		var tracks []*mstream.Track
		if c.Has(0) {
			a := c.Arg(0)
			if s := w.jsStreamOf(a); s != nil {
				tracks = s.s.Tracks()
			} else {
				if a.Object() == nil {
					c.TypeError(pfx + "The provided value cannot be converted to a sequence.")
				}
				c.iterate(a, mstream.MaxStreamTracks, func(x js.Value) {
					jt := w.jsTrackOf(x)
					if jt == nil {
						c.TypeError(pfx + "Failed to convert value to 'MediaStreamTrack'.")
					}
					tracks = append(tracks, jt.t)
				})
			}
		}
		s := mstream.NewStream(tracks...)
		x := &jsStream{w: w, s: s, active: s.Active()}
		x.obj = c.This.Object()
		x.SetJSObject(x.obj)
		x.obj.SetHost(x)
		w.addStream(w.msSt(), x)
		return js.Undefined
	}, 0)
	// webkitMediaStream: Chromium's legacy alias
	w.global.DefineDataProperty("webkitMediaStream", ms.Ctor().Value(), true, false, true)
	sh := func(c *Call) *jsStream { return HostAs[*jsStream](c) }
	ms.Getter("id", func(c *Call) js.Value { return Str(sh(c).s.ID()) })
	ms.Getter("active", func(c *Call) js.Value { return Bool(sh(c).s.Active()) })
	tracks := func(c *Call, kind mstream.Kind) js.Value {
		var vals []js.Value
		for _, t := range sh(c).s.Tracks() {
			if kind == 0 || t.Kind() == kind {
				vals = append(vals, w.wrapTrack(t).obj.Value())
			}
		}
		return w.NewArray(vals...)
	}
	ms.Method("getTracks", 0, func(c *Call) js.Value { return tracks(c, 0) })
	ms.Method("getAudioTracks", 0, func(c *Call) js.Value { return tracks(c, mstream.Audio) })
	ms.Method("getVideoTracks", 0, func(c *Call) js.Value { return tracks(c, mstream.Video) })
	ms.Method("getTrackById", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Str(0)
		for _, t := range sh(c).s.Tracks() {
			if t.ID() == id {
				return w.wrapTrack(t).obj.Value()
			}
		}
		return js.Null
	})
	trackArg := func(c *Call, op string) *jsTrack {
		c.Need(1)
		jt := w.jsTrackOf(c.Arg(0))
		if jt == nil {
			c.TypeError("Failed to execute '%s' on 'MediaStream': parameter 1 is not of type 'MediaStreamTrack'.", op)
		}
		return jt
	}
	ms.Method("addTrack", 1, func(c *Call) js.Value {
		jt := trackArg(c, "addTrack")
		s := sh(c)
		s.s.AddTrack(jt.t)
		w.streamChanged(s)
		return js.Undefined
	})
	ms.Method("removeTrack", 1, func(c *Call) js.Value {
		jt := trackArg(c, "removeTrack")
		s := sh(c)
		s.s.RemoveTrack(jt.t)
		w.streamChanged(s)
		return js.Undefined
	})
	ms.Method("clone", 0, func(c *Call) js.Value {
		var ts []*mstream.Track
		for _, t := range sh(c).s.Tracks() {
			nt := t.Clone()
			w.wrapTrack(nt).ended = nt.ReadyState() == mstream.Ended
			ts = append(ts, nt)
		}
		return w.newStreamValue(ts)
	})
	ms.Handlers("addtrack", "removetrack", "active", "inactive")
}

// streamChanged records the active state after addTrack/removeTrack (no
// events fire for changes made by script, as in Chromium).
func (w *Window) streamChanged(s *jsStream) { s.active = s.s.Active() }

// FireStreamTrackEvent fires addtrack/removetrack for a change the
// browser made (remote streams; for the RTC bindings).
func (w *Window) fireStreamTrackEvent(s *mstream.Stream, t *mstream.Track, added bool) {
	x := w.wrapStream(s)
	name := "removetrack"
	if added {
		name = "addtrack"
	}
	x.active = s.Active()
	w.FireEventData(x, name, "MediaStreamTrackEvent", false, false,
		&EventData{Values: map[string]js.Value{"track": w.wrapTrack(t).obj.Value()}})
}
