package webapi

// navigator.mediaDevices (Media Capture and Streams, Screen Capture;
// videoconferencing design seat 12, WEB-MEDIA): getUserMedia,
// getDisplayMedia, enumerateDevices, getSupportedConstraints and the
// devicechange event, plus Chromium's legacy navigator.getUserMedia /
// webkitGetUserMedia.
//
// Exposure: in every secure context, as in Chromium. When the host
// implements CaptureHost and capture is available to the document, the
// host runs the whole permission flow and opens the devices; otherwise
// (WebRTC pref off, opaque origin) the interface lists no devices and
// denies every request (noCapture). This file validates arguments with
// Chromium's errors and turns results into MediaStream objects.

import (
	"browser/js"
	"browser/media/mstream"
)

// installMediaCapture installs the Media Capture bindings: MediaStream
// and MediaStreamTrack everywhere, navigator.mediaDevices when the host
// allows capture, the Web Audio stream nodes and captureStream. Called
// once per window from installExtAPIs (after Web Audio).
func (w *Window) installMediaCapture() {
	if w.wk != nil || w.doc == nil {
		return
	}
	w.installMediaStreams()
	w.installMediaDevices()
	w.installWebAudioStreams()
	w.installCaptureStream()
}

// CaptureAvailability is an optional CaptureHost extension: false hides
// navigator.mediaDevices for this document (WebRTC pref off, opaque
// origin).
type CaptureAvailability interface {
	CaptureAvailable() bool
}

// mediaDevicesObj is the host of the MediaDevices object.
type mediaDevicesObj struct {
	Target
	w      *Window
	obj    *js.Object
	cancel func()
}

// mediaDeviceInfo is the host of MediaDeviceInfo / InputDeviceInfo.
type mediaDeviceInfo struct {
	DeviceEntry
}

func (w *Window) captureHost() (CaptureHost, bool) {
	h, ok := w.host.(CaptureHost)
	return h, ok
}

// mdHost is the CaptureHost behind navigator.mediaDevices: the host's
// when capture is available to the document, else noCapture. Chromium
// exposes mediaDevices in every secure context, and pages wait for
// enumerateDevices (Discord's login page gives up after 40 s when its
// first device list never comes), so with the WebRTC pref off, an opaque
// origin or no capture host at all the interface is still there: no
// devices, every request denied.
func (w *Window) mdHost() CaptureHost {
	host, ok := w.captureHost()
	if !ok {
		return noCapture{w}
	}
	if ca, ok := host.(CaptureAvailability); ok && !ca.CaptureAvailable() {
		return noCapture{w}
	}
	return host
}

// noCapture is the CaptureHost of a document without capture.
type noCapture struct{ w *Window }

func (n noCapture) deny(done func(res CaptureResult)) {
	n.w.Post("mediadevices", func() {
		done(CaptureResult{ErrName: "NotAllowedError", ErrMessage: "Permission denied"})
	})
}

func (n noCapture) RequestCapture(_ CaptureRequest, done func(res CaptureResult)) { n.deny(done) }
func (n noCapture) RequestDisplayCapture(_ DisplayRequest, done func(res CaptureResult)) {
	n.deny(done)
}
func (n noCapture) Devices(done func(devs []DeviceEntry)) {
	n.w.Post("mediadevices", func() { done(nil) })
}
func (noCapture) WatchDevices(func()) func()         { return func() {} }
func (noCapture) PermissionState(name string) string { return "denied" }

func (w *Window) installMediaDevices() {
	if !w.secureContext() || w.classes["MediaDevices"] != nil {
		return
	}
	host := w.mdHost()
	nav := w.classes["Navigator"]
	if nav == nil {
		return
	}
	di := w.DefineClass("MediaDeviceInfo", "", nil, 0)
	dh := func(c *Call) *mediaDeviceInfo { return HostAs[*mediaDeviceInfo](c) }
	di.Getter("deviceId", func(c *Call) js.Value { return Str(dh(c).DeviceID) })
	di.Getter("kind", func(c *Call) js.Value { return Str(dh(c).Kind) })
	di.Getter("label", func(c *Call) js.Value { return Str(dh(c).Label) })
	di.Getter("groupId", func(c *Call) js.Value { return Str(dh(c).GroupID) })
	di.Method("toJSON", 0, func(c *Call) js.Value {
		d := dh(c)
		return w.PlainObject("deviceId", d.DeviceID, "kind", d.Kind, "label", d.Label, "groupId", d.GroupID).Value()
	})
	idi := w.DefineClass("InputDeviceInfo", "MediaDeviceInfo", nil, 0)
	idi.Method("getCapabilities", 0, func(c *Call) js.Value {
		d := dh(c)
		if d.DeviceID == "" {
			return w.rt.NewObject().Value()
		}
		return w.PlainObject("deviceId", d.DeviceID, "groupId", d.GroupID).Value()
	})

	md := w.DefineClass("MediaDevices", "EventTarget", nil, 0)
	md.Handlers("devicechange")
	md.Method("getSupportedConstraints", 0, func(c *Call) js.Value {
		o := w.rt.NewObject()
		for _, n := range mstream.SupportedConstraints {
			o.DefineDataProperty(n, js.Bool(true), true, true, true)
		}
		return o.Value()
	})
	md.PromiseMethod("getUserMedia", 0, func(c *Call) js.Value {
		return w.getUserMedia(c, c.Arg(0), "Failed to execute 'getUserMedia' on 'MediaDevices': ", nil, nil)
	})
	md.PromiseMethod("getDisplayMedia", 0, func(c *Call) js.Value { return w.getDisplayMedia(c) })
	md.PromiseMethod("enumerateDevices", 0, func(c *Call) js.Value {
		p, resolve, _ := w.rt.NewPromise()
		host.Devices(func(devs []DeviceEntry) {
			w.Post("mediadevices", func() {
				vals := make([]js.Value, 0, len(devs))
				for _, d := range devs {
					cl := w.classes["MediaDeviceInfo"]
					if d.Kind == "audioinput" || d.Kind == "videoinput" {
						cl = w.classes["InputDeviceInfo"]
					}
					vals = append(vals, w.rt.NewHostObject(cl.JS, &mediaDeviceInfo{d}).Value())
				}
				resolve(w.NewArray(vals...))
			})
		})
		return p.Value()
	})
	md.Method("setCaptureHandleConfig", 0, func(c *Call) js.Value { return js.Undefined })

	nav.Getter("mediaDevices", func(c *Call) js.Value { return w.mediaDevices(host).obj.Value() })
	legacy := func(name string) {
		nav.Method(name, 3, func(c *Call) js.Value {
			pfx := "Failed to execute '" + name + "' on 'Navigator': "
			if len(c.Args) < 3 {
				c.TypeError(pfx+"3 arguments required, but only %d present.", len(c.Args))
			}
			ok, fail := c.Arg(1), c.Arg(2)
			if !ok.IsCallable() {
				c.TypeError("%sThe callback provided as parameter 2 is not a function.", pfx)
			}
			if !fail.IsCallable() {
				c.TypeError("%sThe callback provided as parameter 3 is not a function.", pfx)
			}
			w.getUserMedia(c, c.Arg(0), pfx, ok.Object(), fail.Object())
			return js.Undefined
		})
	}
	legacy("getUserMedia")
	legacy("webkitGetUserMedia")
}

// mediaDevices returns the window's MediaDevices object, watching device
// changes from its creation on.
func (w *Window) mediaDevices(host CaptureHost) *mediaDevicesObj {
	st := w.msSt()
	if st.devices != nil {
		return st.devices
	}
	d := &mediaDevicesObj{w: w}
	d.obj = w.rt.NewHostObject(w.classes["MediaDevices"].JS, d)
	d.SetJSObject(d.obj)
	st.devices = d
	d.cancel = host.WatchDevices(func() {
		w.Post("mediadevices", func() { w.FireEvent(d, "devicechange", false, false) })
	})
	return d
}

// getUserMedia implements MediaDevices.getUserMedia and the legacy
// callback forms (ok/fail non-nil: callbacks instead of a promise).
func (w *Window) getUserMedia(c *Call, arg js.Value, pfx string, ok, fail *js.Object) js.Value {
	var p *js.Object
	var resolve, reject func(js.Value)
	if ok == nil {
		p, resolve, reject = w.rt.NewPromise()
	} else {
		resolve = func(v js.Value) { w.callCallback(ok, v) }
		reject = func(v js.Value) { w.callCallback(fail, v) }
	}
	done := func() js.Value {
		if p != nil {
			return p.Value()
		}
		return js.Undefined
	}
	host := w.mdHost()
	o := arg.Object()
	if !arg.IsNullish() && o == nil {
		reject(w.ErrorValue(TypeErr("%sThe provided value is not of type 'MediaStreamConstraints'.", pfx)))
		return done()
	}
	var av, vv js.Value = js.Undefined, js.Undefined
	if o != nil {
		av, vv = c.Get(o, "audio"), c.Get(o, "video")
	}
	ac, aok, aerr := mstream.ParseConstraints(jsCV{w, av})
	vc, vok, verr := mstream.ParseConstraints(jsCV{w, vv})
	if aerr != nil || verr != nil {
		err := aerr
		if err == nil {
			err = verr
		}
		reject(w.ErrorValue(TypeErr("%s%s", pfx, err.Error())))
		return done()
	}
	if !aok && !vok {
		reject(w.ErrorValue(TypeErr("%sAt least one of audio and video must be requested", pfx)))
		return done()
	}
	for _, cs := range []mstream.Constraints{ac, vc} {
		if n := mstream.UnsupportedMandatory(cs); n != "" {
			reject(w.ErrorValue(TypeErr("%sMandatory %s constraints are not supported", pfx, n)))
			return done()
		}
	}
	if !w.fullyActive() {
		reject(w.newDOMException("InvalidStateError", "The document is not fully active."))
		return done()
	}
	req := CaptureRequest{Audio: aok, Video: vok, AudioConstraints: ac, VideoConstraints: vc, UserGesture: w.hasTransientActivation()}
	host.RequestCapture(req, func(res CaptureResult) {
		w.Post("mediadevices", func() { w.settleCapture(res, resolve, reject) })
	})
	return done()
}

// settleCapture resolves or rejects a capture request on the page loop.
func (w *Window) settleCapture(res CaptureResult, resolve, reject func(js.Value)) {
	if res.ErrName != "" || len(res.Tracks) == 0 {
		for _, t := range res.Tracks {
			t.Stop()
		}
		name := res.ErrName
		if name == "" {
			name = "NotFoundError"
		}
		reject(w.captureErrorValue(name, res.ErrMessage, res.Constraint))
		return
	}
	if w.closed || !w.fullyActive() {
		for _, t := range res.Tracks {
			t.Stop()
		}
		return
	}
	resolve(w.newStreamValue(res.Tracks))
}

// callCallback calls a legacy success/error callback, reporting
// exceptions.
func (w *Window) callCallback(fn *js.Object, v js.Value) {
	if fn == nil {
		return
	}
	if _, err := w.rt.Call(fn.Value(), js.Undefined, v); err != nil {
		w.reportException(err)
	}
}

func (w *Window) getDisplayMedia(c *Call) js.Value {
	const pfx = "Failed to execute 'getDisplayMedia' on 'MediaDevices': "
	host := w.mdHost()
	arg := c.Arg(0)
	o := arg.Object()
	if !arg.IsNullish() && o == nil {
		return w.RejectedPromise(TypeErr("%sThe provided value is not of type 'DisplayMediaStreamOptions'.", pfx))
	}
	get := func(name string) js.Value {
		if o == nil {
			return js.Undefined
		}
		return c.Get(o, name)
	}
	// dictionary members in lexicographic order
	av := get("audio")
	pct := get("preferCurrentTab")
	sbs, ssw, sa := get("selfBrowserSurface"), get("surfaceSwitching"), get("systemAudio")
	vv := get("video")
	if vv.IsUndefined() {
		vv = js.Bool(true) // video defaults to true
	}
	ac, aok, aerr := mstream.ParseConstraints(jsCV{w, av})
	vc, vok, verr := mstream.ParseConstraints(jsCV{w, vv})
	if aerr != nil {
		return w.RejectedPromise(TypeErr("%s%s", pfx, aerr.Error()))
	}
	if verr != nil {
		return w.RejectedPromise(TypeErr("%s%s", pfx, verr.Error()))
	}
	if !vok {
		return w.RejectedPromise(TypeErr("%seither audio or video must be requested", pfx))
	}
	for _, cs := range []mstream.Constraints{ac, vc} {
		if len(cs.Advanced) > 0 {
			return w.RejectedPromise(TypeErr("%sAdvanced constraints are not supported", pfx))
		}
		for _, k := range cs.Basic {
			if k.Min != nil {
				return w.RejectedPromise(TypeErr("%smin constraints are not supported", pfx))
			}
		}
		for _, k := range cs.Basic {
			if k.ExactNum != nil || len(k.Exact) > 0 || k.ExactBool != nil {
				return w.RejectedPromise(TypeErr("%sexact constraints are not supported", pfx))
			}
		}
	}
	if !w.fullyActive() {
		return w.RejectedPromise(DOMErr("InvalidStateError", "The document is not fully active."))
	}
	if !w.hasTransientActivation() {
		return w.RejectedPromise(DOMErr("InvalidStateError", "getDisplayMedia() requires transient activation (user gesture)."))
	}
	// the host consumes the activation (engine: RequestDisplayCapture)
	enumOr := func(v js.Value, allowed ...string) string {
		if v.IsUndefined() {
			return ""
		}
		s := w.toStr(v)
		for _, a := range allowed {
			if s == a {
				return s
			}
		}
		c.TypeError("%sThe provided value '%s' is not a valid enum value.", pfx, s)
		return ""
	}
	req := DisplayRequest{Video: vok, Audio: aok, VideoConstraints: vc, AudioConstraints: ac,
		PreferCurrentTab:   c.RT.ToBoolean(pct),
		SelfBrowserSurface: enumOr(sbs, "include", "exclude"),
		SurfaceSwitching:   enumOr(ssw, "include", "exclude"),
		SystemAudio:        enumOr(sa, "include", "exclude")}
	p, resolve, reject := w.rt.NewPromise()
	host.RequestDisplayCapture(req, func(res CaptureResult) {
		w.Post("mediadevices", func() { w.settleCapture(res, resolve, reject) })
	})
	return p.Value()
}

// maxQueuedApply bounds the applyConstraints calls of one track waiting
// for a device reconfiguration.
const maxQueuedApply = 64

// applyLater runs applyConstraints of jt off the event loop (it reopens
// the camera at another format, which blocks), after the calls queued
// before it; finish runs on the loop.
func (w *Window) applyLater(jt *jsTrack, c mstream.Constraints, finish func(*mstream.OverconstrainedError)) {
	if len(jt.applyQ) >= maxQueuedApply {
		finish(&mstream.OverconstrainedError{Constraint: ""})
		return
	}
	jt.applyQ = append(jt.applyQ, func() {
		t := jt.t
		go func() {
			var oe *mstream.OverconstrainedError
			func() {
				defer func() {
					if recover() != nil {
						oe = &mstream.OverconstrainedError{}
					}
				}()
				oe = t.ApplyConstraints(c)
			}()
			w.Post("media", func() {
				finish(oe)
				w.applyNext(jt)
			})
		}()
	})
	if !jt.applyBusy {
		w.applyNext(jt)
	}
}

// applyNext starts the next queued applyConstraints call of jt.
func (w *Window) applyNext(jt *jsTrack) {
	if len(jt.applyQ) == 0 {
		jt.applyBusy = false
		return
	}
	fn := jt.applyQ[0]
	jt.applyQ[0] = nil
	jt.applyQ = jt.applyQ[1:]
	jt.applyBusy = true
	fn()
}

// CaptureActiveHost is an optional Host extension: true while the page
// captures the camera or microphone for this document's top-level
// origin. Such a document may start audio without a user gesture (an
// AudioContext starts "running"), so pre-join microphone meters work as
// in Chromium.
type CaptureActiveHost interface {
	CapturingMedia() bool
}

// capturingMedia reports the capture autoplay exception.
func (w *Window) capturingMedia() bool {
	h, ok := w.host.(CaptureActiveHost)
	return ok && h.CapturingMedia()
}
