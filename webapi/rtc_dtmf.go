package webapi

// WebRTC bindings: RTCDTMFSender (webrtc-pc section 7): the tone buffer,
// its playout on the window's timers, and tonechange events. Tones are sent
// as RFC 4733 telephone events by the core when it supports them
// (rtcDTMFInserter); without that, canInsertDTMF is false and insertDTMF
// throws InvalidStateError, as Chromium does when telephone-event was not
// negotiated.

import (
	"strings"
	"time"

	"browser/js"
	"browser/media/mstream"
)

// DTMF timing limits (webrtc-pc 7.2: duration 40 to 6000 ms, gap at least
// 30 ms; Chromium also caps the gap at 6000 ms).
const (
	rtcDTMFMinDuration = 40
	rtcDTMFMaxDuration = 6000
	rtcDTMFMinGap      = 30
	rtcDTMFMaxGap      = 6000
	rtcDTMFCommaDelay  = 2000
	rtcDTMFMaxBuffer   = 4096
)

// rtcDTMFSender is the host of RTCDTMFSender objects.
type rtcDTMFSender struct {
	Target
	snd      *rtcSenderJS
	buffer   string
	duration int
	gap      int
	timer    int // pending playout timer id (0: none)
}

func (s *rtcSenderJS) dtmfValue() js.Value {
	if s.tx.kind != mstream.Audio {
		return js.Null
	}
	if s.dtmf == nil {
		w := s.pcj.w
		d := &rtcDTMFSender{snd: s, duration: 100, gap: 70}
		d.SetJSObject(w.rt.NewHostObject(w.classes["RTCDTMFSender"].JS, d))
		s.dtmf = d
	}
	return s.dtmf.JSObject().Value()
}

func (d *rtcDTMFSender) canInsert() bool {
	s := d.snd
	if s.pcj.closed || s.tx.isStopped() {
		return false
	}
	switch s.tx.t.CurrentDirection() {
	case "sendrecv", "sendonly":
	default:
		return false
	}
	if in, ok := s.s.(rtcDTMFInserter); ok {
		return in.CanInsertDTMF()
	}
	return false
}

func (w *Window) installRTCDTMF() {
	cl := w.DefineClass("RTCDTMFSender", "EventTarget", nil, 0)
	dh := func(c *Call) *rtcDTMFSender { return HostAs[*rtcDTMFSender](c) }
	cl.Getter("canInsertDTMF", func(c *Call) js.Value { return Bool(dh(c).canInsert()) })
	cl.Getter("toneBuffer", func(c *Call) js.Value { return Str(dh(c).buffer) })
	cl.Handlers("tonechange")
	cl.Method("insertDTMF", 1, func(c *Call) js.Value {
		d := dh(c)
		const pfx = "Failed to execute 'insertDTMF' on 'RTCDTMFSender': "
		tones := c.Str(0)
		duration := int(toUint32(c.NumOr(1, 100)))
		gap := int(toUint32(c.NumOr(2, 70)))
		if !d.canInsert() {
			c.DOMError("InvalidStateError", pfx+"The 'canInsertDTMF' attribute is false: this sender cannot send DTMF.")
		}
		if len(tones) > rtcDTMFMaxBuffer {
			c.DOMError("InvalidCharacterError", pfx+"The tones string is too long.")
		}
		for i := 0; i < len(tones); i++ {
			if !strings.ContainsRune("0123456789ABCDabcd#*,", rune(tones[i])) {
				c.DOMError("InvalidCharacterError", pfx+"Invalid characters in tone buffer.")
			}
		}
		d.buffer = strings.ToUpper(tones)
		d.duration = min(max(duration, rtcDTMFMinDuration), rtcDTMFMaxDuration)
		d.gap = min(max(gap, rtcDTMFMinGap), rtcDTMFMaxGap)
		if d.timer == 0 && d.buffer != "" {
			d.timer = w.addTimer(0, false, d.playout)
		}
		return js.Undefined
	})
}

// playout runs the DTMF playout task: send the next tone (or wait for a
// comma) and fire tonechange; an empty buffer ends playout with an empty
// tone.
func (d *rtcDTMFSender) playout() {
	w := d.snd.pcj.w
	d.timer = 0
	if d.snd.pcj.closed {
		return
	}
	if d.buffer == "" {
		w.fireRTCEvent(d, "tonechange", "RTCDTMFToneChangeEvent", "tone", Str(""))
		return
	}
	tone := d.buffer[0]
	d.buffer = d.buffer[1:]
	delay := d.duration + d.gap
	if tone == ',' {
		delay = rtcDTMFCommaDelay
	} else if in, ok := d.snd.s.(rtcDTMFInserter); ok {
		_ = in.InsertDTMF(tone, time.Duration(d.duration)*time.Millisecond, time.Duration(d.gap)*time.Millisecond)
	}
	d.timer = w.addTimer(float64(delay), false, d.playout)
	w.fireRTCEvent(d, "tonechange", "RTCDTMFToneChangeEvent", "tone", Str(string(tone)))
}
