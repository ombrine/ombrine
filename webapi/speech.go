package webapi

// Speech synthesis without a speech engine (window.speechSynthesis,
// SpeechSynthesis, SpeechSynthesisUtterance, SpeechSynthesisVoice,
// SpeechSynthesisEvent, SpeechSynthesisErrorEvent), as Chromium 156 on a
// Linux desktop without voices: windows only, also in insecure contexts.
//
//   - getVoices() is empty; voiceschanged fires once, a task after the
//     object is first used (the platform's voice list arriving, empty).
//   - speak() without sticky user activation queues an "error" event
//     ("not-allowed") and leaves the queue alone. With it the utterance
//     joins the queue and, at its turn, fails with "synthesis-failed"
//     (no engine): pending, speaking and the error events' elapsedTime
//     follow Chromium's queue.
//   - Utterance attributes are IDL floats, clamped as Chromium clamps
//     them (volume 0..1, rate 0.1..10, pitch 0..2).

import (
	"math"

	"browser/dom"
	"browser/js"
)

// maxSpeechQueue bounds the utterance queue (later speak() calls fail
// with "synthesis-failed" at once).
const maxSpeechQueue = 1024

type speechSynth struct {
	Target
	w        *Window
	queue    []*speechUtterance // queue[0] is the one being spoken
	paused   bool
	notified bool // voiceschanged queued
	running  bool // a task processing queue[0] is queued
}

type speechUtterance struct {
	Target
	text, lang          string
	voice               js.Value
	volume, rate, pitch float32
	start               float64 // nowMS when it started
}

var speechErrorCodes = []string{"canceled", "interrupted", "audio-busy", "audio-hardware", "network",
	"synthesis-unavailable", "synthesis-failed", "language-unavailable", "voice-unavailable",
	"text-too-long", "invalid-argument", "not-allowed"}

// Stub: reports unavailable as Chromium does without a speech engine:
// getVoices() is empty and every utterance fails. A real implementation
// needs an OS text-to-speech backend (speech-dispatcher, AVSpeechSynthesizer,
// SAPI) and audio output; see webapi/TODO.md.
func (w *Window) installSpeech() {
	win := w.classes["Window"]
	if w.wk != nil || win == nil || w.classes["SpeechSynthesis"] != nil {
		return
	}
	ss := w.DefineClass("SpeechSynthesis", "EventTarget", nil, 0)
	ssOf := func(c *Call) *speechSynth { return HostAs[*speechSynth](c) }
	ss.Getter("pending", func(c *Call) js.Value { return Bool(len(ssOf(c).queue) > 1) })
	ss.Getter("speaking", func(c *Call) js.Value { return Bool(len(ssOf(c).queue) > 0) })
	ss.Getter("paused", func(c *Call) js.Value { return Bool(ssOf(c).paused) })
	ss.Handlers("voiceschanged")
	ss.Method("cancel", 0, func(c *Call) js.Value {
		s := ssOf(c)
		q := s.queue
		s.queue = nil
		for i, u := range q {
			code := "canceled"
			if i == 0 {
				code = "interrupted"
			}
			u := u
			w.Post("speech", func() { s.fireError(u, code, float32(w.nowMS()-u.start)) })
		}
		return js.Undefined
	})
	ss.Method("getVoices", 0, func(c *Call) js.Value {
		ssOf(c)
		return w.NewArray()
	})
	ss.Method("pause", 0, func(c *Call) js.Value {
		if s := ssOf(c); len(s.queue) > 0 {
			s.paused = true
		}
		return js.Undefined
	})
	ss.Method("resume", 0, func(c *Call) js.Value {
		ssOf(c).paused = false
		return js.Undefined
	})
	ss.Method("speak", 1, func(c *Call) js.Value {
		s := ssOf(c)
		u, ok := ArgHost[*speechUtterance](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'speak' on 'SpeechSynthesis': parameter 1 is not of type 'SpeechSynthesisUtterance'.")
		}
		if !w.hasBeenActive() {
			// Chromium refuses speech before the first user activation;
			// elapsedTime counts from the time origin (the utterance never
			// started)
			el := float32(w.nowMS())
			w.Post("speech", func() { s.fireError(u, "not-allowed", el) })
			return js.Undefined
		}
		if len(s.queue) >= maxSpeechQueue {
			w.Post("speech", func() { s.fireError(u, "synthesis-failed", 0) })
			return js.Undefined
		}
		s.queue = append(s.queue, u)
		s.run()
		return js.Undefined
	})

	ut := w.DefineClass("SpeechSynthesisUtterance", "EventTarget", func(c *Call) js.Value {
		u := &speechUtterance{voice: js.Null, volume: 1, rate: 1, pitch: 1}
		if c.Has(0) {
			u.text = c.Str(0)
		}
		u.SetJSObject(c.This.Object())
		c.This.Object().SetHost(u)
		return js.Undefined
	}, 0)
	utOf := func(c *Call) *speechUtterance { return HostAs[*speechUtterance](c) }
	ut.Prop("text", func(c *Call) js.Value { return Str(utOf(c).text) }, func(c *Call, v js.Value) { utOf(c).text = w.toStr(v) })
	ut.Prop("lang", func(c *Call) js.Value { return Str(utOf(c).lang) }, func(c *Call, v js.Value) { utOf(c).lang = w.toStr(v) })
	ut.Prop("voice", func(c *Call) js.Value { return utOf(c).voice }, func(c *Call, v js.Value) {
		u := utOf(c)
		if !v.IsNull() {
			// no SpeechSynthesisVoice object ever exists here
			c.TypeError("Failed to set the 'voice' property on 'SpeechSynthesisUtterance': Failed to convert value to 'SpeechSynthesisVoice'.")
		}
		u.voice = js.Null
	})
	float := func(name string, field func(u *speechUtterance) *float32, lo, hi float32) {
		ut.Prop(name, func(c *Call) js.Value { return Num(float64(*field(utOf(c)))) }, func(c *Call, v js.Value) {
			u := utOf(c)
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("Failed to set the '%s' property on 'SpeechSynthesisUtterance': The provided float value is non-finite.", name)
			}
			x := float32(f)
			if x < lo {
				x = lo
			} else if x > hi {
				x = hi
			}
			*field(u) = x
		})
	}
	float("volume", func(u *speechUtterance) *float32 { return &u.volume }, 0, 1)
	float("rate", func(u *speechUtterance) *float32 { return &u.rate }, 0.1, 10)
	float("pitch", func(u *speechUtterance) *float32 { return &u.pitch }, 0, 2)
	ut.Handlers("start", "end", "error", "pause", "resume", "mark", "boundary")

	w.defineShellMembers(w.DefineClass("SpeechSynthesisVoice", "", nil, 0), "voiceURI:g name:g lang:g localService:g default:g")
	w.installSpeechEvents()

	var obj *js.Object
	win.Getter("speechSynthesis", func(c *Call) js.Value {
		if obj == nil {
			s := &speechSynth{w: w}
			obj = w.rt.NewHostObject(ss.JS, s)
			s.SetJSObject(obj)
		}
		s := obj.Host().(*speechSynth)
		if !s.notified {
			// the voice list arrives (empty) a task later, once
			s.notified = true
			w.Post("speech", func() { w.FireEvent(s, "voiceschanged", false, false) })
		}
		return obj.Value()
	})
}

// run processes the head of the queue in a task: with no speech engine
// it fails at once ("synthesis-failed"), then the next one starts.
func (s *speechSynth) run() {
	if s.running || len(s.queue) == 0 {
		return
	}
	w := s.w
	s.running = true
	u := s.queue[0]
	u.start = w.nowMS()
	w.Post("speech", func() {
		s.running = false
		if len(s.queue) == 0 || s.queue[0] != u {
			s.run() // canceled meanwhile
			return
		}
		s.queue = s.queue[1:]
		if len(s.queue) == 0 {
			s.paused = false
		}
		s.fireError(u, "synthesis-failed", float32(w.nowMS()-u.start))
		s.run()
	})
}

// fireError fires an error event (SpeechSynthesisErrorEvent) at u.
func (s *speechSynth) fireError(u *speechUtterance, code string, elapsed float32) {
	w := s.w
	if u.JSObject() == nil || w.closed {
		return
	}
	w.FireEventData(u, "error", "SpeechSynthesisErrorEvent", false, false, &EventData{Values: map[string]js.Value{
		"utterance": u.JSObject().Value(), "charIndex": Int(0), "charLength": Int(0),
		"elapsedTime": Num(float64(elapsed)), "name": Str(""), "error": Str(code),
	}})
}

// installSpeechEvents defines SpeechSynthesisEvent and
// SpeechSynthesisErrorEvent.
func (w *Window) installSpeechEvents() {
	ctor := func(iface string, isError bool) Fn {
		return func(c *Call) js.Value {
			pfx := "Failed to construct '" + iface + "': "
			if len(c.Args) < 2 {
				c.TypeError("%s2 arguments required, but only %d present.", pfx, len(c.Args))
			}
			e := dom.NewEvent(c.Str(0), false, false)
			e.Interface = iface
			d := &EventData{wrapper: c.This.Object(), wrapperW: w}
			e.Detail = d
			dictName := iface + "Init"
			dict := dictObj(c, c.Arg(1), pfx, dictName)
			w.initEventDict(c, e, dict)
			// SpeechSynthesisEventInit members, in WebIDL order
			in := func(key string) string {
				return pfx + "Failed to read the '" + key + "' property from '" + dictName + "': "
			}
			d.setValue("charIndex", Num(float64(toUint32(w.toNum(member(c, dict, "charIndex"))))))
			d.setValue("charLength", Num(float64(toUint32(w.toNum(member(c, dict, "charLength"))))))
			el := 0.0
			if v := member(c, dict, "elapsedTime"); !v.IsUndefined() {
				el = w.toNum(v)
				if math.IsNaN(el) || math.IsInf(el, 0) {
					c.TypeError("%s", in("elapsedTime")+"The provided float value is non-finite.")
				}
			}
			d.setValue("elapsedTime", Num(float64(float32(el))))
			name := ""
			if v := member(c, dict, "name"); !v.IsUndefined() {
				name = w.toStr(v)
			}
			d.setValue("name", Str(name))
			uv := member(c, dict, "utterance")
			if uv.IsUndefined() {
				c.TypeError("%s", in("utterance")+"Required member is undefined.")
			}
			if o := uv.Object(); o == nil || func() bool { _, ok := o.Host().(*speechUtterance); return !ok }() {
				c.TypeError("%s", in("utterance")+"Failed to convert value to 'SpeechSynthesisUtterance'.")
			}
			d.setValue("utterance", uv)
			if isError {
				ev := member(c, dict, "error")
				if ev.IsUndefined() {
					c.TypeError("%s", in("error")+"Required member is undefined.")
				}
				code := w.toStr(ev)
				valid := false
				for _, x := range speechErrorCodes {
					valid = valid || x == code
				}
				if !valid {
					c.TypeError("%s", in("error")+"The provided value '"+code+"' is not a valid enum value of type SpeechSynthesisErrorCode.")
				}
				d.setValue("error", Str(code))
			}
			c.This.Object().SetHost(e)
			return js.Undefined
		}
	}
	val := func(name string, def js.Value) Fn {
		return func(c *Call) js.Value {
			if d := eventData(HostAs[*dom.Event](c)); d != nil {
				if v := d.value(name); !v.IsUndefined() {
					return v
				}
			}
			return def
		}
	}
	se := w.DefineClass("SpeechSynthesisEvent", "Event", ctor("SpeechSynthesisEvent", false), 2)
	se.Getter("utterance", val("utterance", js.Null))
	se.Getter("charIndex", val("charIndex", Int(0)))
	se.Getter("charLength", val("charLength", Int(0)))
	se.Getter("elapsedTime", val("elapsedTime", Int(0)))
	se.Getter("name", val("name", Str("")))
	ee := w.DefineClass("SpeechSynthesisErrorEvent", "SpeechSynthesisEvent", ctor("SpeechSynthesisErrorEvent", true), 2)
	ee.Getter("error", val("error", Str("")))
}
