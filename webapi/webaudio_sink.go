package webapi

// Audio output selection: AudioContext.sinkId / setSinkId / onsinkchange
// and the device check HTMLMediaElement.setSinkId shares (media.go).
//
// The platform audio backends open the system default output only
// (platform.AudioConfig has no device field; PulseAudio and macOS do not
// list outputs, WASAPI lists them but cannot open one by id). So a sink
// id is accepted when it is "" or "default", or the id of the first
// audiooutput enumerateDevices lists (taken as the system default, the
// only output with fake devices); audio keeps playing on the default
// device. Any other listed output fails with AbortError (it exists but
// cannot be switched to), an unknown id with NotFoundError. Routing to a
// chosen device needs a platform API: webapi/TODO.md "Audio output
// devices". setSinkId({type: "none"}) renders without output (the engine
// writes silence to the device).

import (
	"browser/dom"
	"browser/js"
)

// waCheckSink resolves sink id against the audio outputs and calls done
// on the event loop with "" (accepted) or a DOMException name and message.
func (w *Window) waCheckSink(id string, done func(errName, msg string)) {
	if id == "" || id == "default" {
		w.Post("webaudio", func() { done("", "") })
		return
	}
	host, ok := w.captureHost()
	if !ok {
		w.Post("webaudio", func() { done("NotFoundError", "Requested device not found") })
		return
	}
	host.Devices(func(devs []DeviceEntry) {
		w.Post("webaudio", func() {
			first := true
			for _, d := range devs {
				if d.Kind != "audiooutput" {
					continue
				}
				if d.DeviceID != "" && d.DeviceID == id {
					if first {
						done("", "")
					} else {
						done("AbortError", "Switching to this audio output device is not supported: audio plays on the default device.")
					}
					return
				}
				first = false
			}
			done("NotFoundError", "Requested device not found")
		})
	})
}

// installAudioSink adds sinkId, setSinkId and onsinkchange to AudioContext.
func (w *Window) installAudioSink(ac *Class) {
	if ac == nil || !w.secureContext() {
		return
	}
	ctxOf := func(c *Call) *audioCtxHost { return HostAs[*audioCtxHost](c) }
	type sinkInfo struct{}
	si := w.DefineClass("AudioSinkInfo", "", nil, 0)
	si.Getter("type", func(c *Call) js.Value {
		HostAs[*sinkInfo](c)
		return Str("none")
	})
	ac.Getter("sinkId", func(c *Call) js.Value {
		h := ctxOf(c)
		if h.sinkID.IsUndefined() {
			return Str("")
		}
		return h.sinkID
	})
	ac.Handlers("sinkchange")
	ac.PromiseMethod("setSinkId", 1, func(c *Call) js.Value {
		const errPre = "Failed to execute 'setSinkId' on 'AudioContext': "
		h := ctxOf(c)
		c.Need(1)
		arg := c.Arg(0)
		none, id := false, ""
		if o := arg.Object(); o != nil {
			tv := c.Get(o, "type")
			if tv.IsUndefined() {
				c.TypeError(errPre + "Failed to read the 'type' property from 'AudioSinkOptions': Required member is undefined.")
			}
			if w.toStr(tv) != "none" {
				c.TypeError(errPre + "The provided value is not a valid enum value of type AudioSinkType.")
			}
			none = true
		} else {
			id = c.Str(0)
		}
		if h.ctx.State().String() == "closed" {
			return w.RejectedPromise(DOMErr("InvalidStateError", errPre+"The AudioContext is closed."))
		}
		p, resolve, reject := w.NewPromise()
		apply := func() {
			old := h.sinkID
			if none {
				h.sinkID = w.rt.NewHostObject(si.JS, &sinkInfo{}).Value()
			} else {
				h.sinkID = Str(id)
			}
			h.ctx.SetOutputMuted(none)
			changed := none || !old.IsString() || old.StringValue() != id
			if old.IsUndefined() && id == "" && !none {
				changed = false
			}
			resolve(js.Undefined)
			if changed {
				w.FireEvent(h, "sinkchange", false, false)
			}
		}
		if none {
			w.Post("webaudio", apply)
			return p.Value()
		}
		w.waCheckSink(id, func(errName, msg string) {
			if errName != "" {
				reject(w.ErrorValue(DOMErr(errName, errPre+msg)))
				return
			}
			apply()
		})
		return p.Value()
	})
}

// mediaSinkID is an HTMLMediaElement's sinkId ("" for the default).
func (w *Window) mediaSinkID(n *dom.Node) string {
	waMu.Lock()
	defer waMu.Unlock()
	if st := webAudioStates[w]; st != nil {
		return st.sinks[n]
	}
	return ""
}

// setMediaSinkID records a media element's accepted sinkId.
func (w *Window) setMediaSinkID(n *dom.Node, id string) {
	st := w.webAudioSt()
	waMu.Lock()
	defer waMu.Unlock()
	if id == "" {
		delete(st.sinks, n)
		return
	}
	if st.sinks == nil {
		st.sinks = map[*dom.Node]string{}
	}
	if len(st.sinks) < 1<<16 {
		st.sinks[n] = id
	}
}
