package webapi

// WebRTC bindings: RTCError, RTCErrorEvent and the RTC event interfaces
// (RTCPeerConnectionIceEvent, RTCPeerConnectionIceErrorEvent,
// RTCTrackEvent, RTCDataChannelEvent, RTCDTMFToneChangeEvent) plus the
// legacy MediaStreamEvent Chromium still fires as addstream/removestream.

import (
	"errors"
	"fmt"
	"math"

	"browser/dom"
	"browser/js"
)

// rtcErrorHost is the host of RTCError objects: a DOMException named
// OperationError with the RTCError members.
type rtcErrorHost struct {
	dom.DOMException
	detail     string
	sdpLine    *int
	sctpCause  *int
	recvAlert  *int
	sentAlert  *int
	httpStatus *int
}

var rtcErrorDetails = map[string]bool{
	"data-channel-failure": true, "dtls-failure": true, "fingerprint-failure": true,
	"sctp-failure": true, "sdp-syntax-error": true,
	"hardware-encoder-not-available": true, "hardware-encoder-error": true,
}

// newRTCError creates an RTCError value.
func (w *Window) newRTCError(detail, msg string, sdpLine int) js.Value {
	return w.newRTCErrorCause(detail, msg, sdpLine, -1)
}

// newRTCErrorCause is newRTCError with an SCTP cause code (< 0: none).
func (w *Window) newRTCErrorCause(detail, msg string, sdpLine, sctpCause int) js.Value {
	e := &rtcErrorHost{DOMException: dom.DOMException{Name: "OperationError", Message: msg}, detail: detail}
	if sdpLine > 0 {
		n := sdpLine
		e.sdpLine = &n
	}
	if sctpCause >= 0 && sctpCause <= 0xffff {
		n := sctpCause
		e.sctpCause = &n
	}
	return w.rt.NewHostObject(w.classes["RTCError"].JS, e).Value()
}

func (w *Window) installRTCErrors() {
	re := w.DefineClass("RTCError", "DOMException", func(c *Call) js.Value {
		const pfx = "Failed to construct 'RTCError': "
		c.Need(1)
		dict := c.Arg(0).Object()
		if dict == nil && !c.Arg(0).IsNullish() {
			c.TypeError(pfx + "The provided value is not of type 'RTCErrorInit'.")
		}
		e := &rtcErrorHost{DOMException: dom.DOMException{Name: "OperationError", Message: c.StrOr(1, "")}}
		opt := func(key, typ string) *int {
			v := c.Get(dict, key)
			if v.IsUndefined() {
				return nil
			}
			f := w.toNum(v)
			lim := 4294967295.0
			if typ == "octet" {
				lim = 255
			}
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError(pfx+"Failed to read the '%s' property from 'RTCErrorInit': Value is not of type '%s'.", key, typ)
			}
			f = math.Trunc(f)
			if f < 0 || f > lim {
				c.TypeError(pfx+"Failed to read the '%s' property from 'RTCErrorInit': Value is outside the '%s' value range.", key, typ)
			}
			n := int(f)
			return &n
		}
		// dictionary members in lexicographic order (WebIDL)
		dv := c.Get(dict, "errorDetail")
		if dv.IsUndefined() {
			c.TypeError(pfx + "Failed to read the 'errorDetail' property from 'RTCErrorInit': Required member is undefined.")
		}
		e.detail = w.toStr(dv)
		if !rtcErrorDetails[e.detail] {
			c.TypeError(pfx+"Failed to read the 'errorDetail' property from 'RTCErrorInit': The provided value '%s' is not a valid enum value of type RTCErrorDetailType.", e.detail)
		}
		e.httpStatus = opt("httpRequestStatusCode", "long")
		e.recvAlert = opt("receivedAlert", "unsigned long")
		e.sctpCause = opt("sctpCauseCode", "long")
		e.sdpLine = opt("sdpLineNumber", "long")
		e.sentAlert = opt("sentAlert", "unsigned long")
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	eh := func(c *Call) *rtcErrorHost { return HostAs[*rtcErrorHost](c) }
	optInt := func(p *int) js.Value {
		if p == nil {
			return js.Null
		}
		return Int(*p)
	}
	re.Getter("errorDetail", func(c *Call) js.Value { return Str(eh(c).detail) })
	re.Getter("sdpLineNumber", func(c *Call) js.Value { return optInt(eh(c).sdpLine) })
	re.Getter("sctpCauseCode", func(c *Call) js.Value { return optInt(eh(c).sctpCause) })
	re.Getter("receivedAlert", func(c *Call) js.Value { return optInt(eh(c).recvAlert) })
	re.Getter("sentAlert", func(c *Call) js.Value { return optInt(eh(c).sentAlert) })
	re.Getter("httpRequestStatusCode", func(c *Call) js.Value { return optInt(eh(c).httpStatus) })
	// The DOMException accessors recognise only their own host types:
	// RTCError answers them itself.
	re.Getter("name", func(c *Call) js.Value { return Str(eh(c).Name) })
	re.Getter("message", func(c *Call) js.Value { return Str(eh(c).Message) })
	re.Getter("code", func(c *Call) js.Value { return Int(eh(c).Code()) })

	w.defineRTCEvent("RTCErrorEvent", 2, []string{"error"}, func(c *Call, d *EventData, dict *js.Object) {
		v := c.Get(dict, "error")
		if v.IsUndefined() {
			c.TypeError("Failed to construct 'RTCErrorEvent': Failed to read the 'error' property from 'RTCErrorEventInit': Required member is undefined.")
		}
		if o := v.Object(); o == nil || !w.isClass(o, "RTCError") {
			c.TypeError("Failed to construct 'RTCErrorEvent': Failed to read the 'error' property from 'RTCErrorEventInit': Failed to convert value to 'RTCError'.")
		}
		d.setValue("error", v)
	})
}

// defineRTCEvent defines an Event subclass whose members live in
// EventData.Values (null when absent). init reads the init dictionary
// (nil when not given) after the Event members.
func (w *Window) defineRTCEvent(name string, ctorLen int, members []string, init func(c *Call, d *EventData, dict *js.Object)) *Class {
	cl := w.DefineClass(name, "Event", func(c *Call) js.Value {
		c.Need(ctorLen)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = name
		e.TimeStamp = w.nowMS()
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct '%s': The provided value is not of type '%sInit'.", name, name)
		}
		w.initEventDict(c, e, dict)
		if dict == nil {
			dict = w.rt.NewObject() // members take their defaults
		}
		if init != nil {
			init(c, d, dict)
		}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, ctorLen)
	for _, m := range members {
		m := m
		cl.Getter(m, func(c *Call) js.Value {
			e := HostAs[*dom.Event](c)
			d := eventData(e)
			if d == nil {
				return js.Null
			}
			v := d.value(m)
			if v.IsUndefined() {
				return js.Null
			}
			if d.wrapperW != nil && d.wrapperW != w {
				v = w.importValue(d.wrapperW, v)
			}
			return v
		})
	}
	return cl
}

func (w *Window) installRTCEvents() {
	w.defineRTCEvent("RTCPeerConnectionIceEvent", 1, []string{"candidate"}, func(c *Call, d *EventData, dict *js.Object) {
		v := c.Get(dict, "candidate")
		if !v.IsNullish() {
			if o := v.Object(); o == nil || !w.isClass(o, "RTCIceCandidate") {
				c.TypeError("Failed to construct 'RTCPeerConnectionIceEvent': Failed to read the 'candidate' property from 'RTCPeerConnectionIceEventInit': Failed to convert value to 'RTCIceCandidate'.")
			}
			d.setValue("candidate", v)
		}
		// url is a deprecated member of the init dictionary only
	})
	w.defineRTCEvent("RTCPeerConnectionIceErrorEvent", 2, []string{"address", "port", "url", "errorCode", "errorText", "hostCandidate"}, func(c *Call, d *EventData, dict *js.Object) {
		const pfx = "Failed to construct 'RTCPeerConnectionIceErrorEvent': "
		if v := c.Get(dict, "address"); !v.IsNullish() {
			d.setValue("address", Str(w.toStr(v)))
			d.setValue("hostCandidate", Str(w.toStr(v)))
		}
		ec := c.Get(dict, "errorCode")
		if ec.IsUndefined() {
			c.TypeError(pfx + "Failed to read the 'errorCode' property from 'RTCPeerConnectionIceErrorEventInit': Required member is undefined.")
		}
		code := w.toNum(ec)
		if math.IsNaN(code) || math.IsInf(code, 0) || code < 0 || code > 65535 {
			c.TypeError(pfx + "Failed to read the 'errorCode' property from 'RTCPeerConnectionIceErrorEventInit': Value is outside the 'unsigned short' value range.")
		}
		d.setValue("errorCode", Int(int(code)))
		d.setValue("errorText", Str(w.toStr(c.Get(dict, "errorText"))))
		if v := c.Get(dict, "errorText"); v.IsUndefined() {
			d.setValue("errorText", Str(""))
		}
		if v := c.Get(dict, "port"); !v.IsNullish() {
			d.setValue("port", Int(int(toUint32(w.toNum(v))&0xffff)))
		}
		if v := c.Get(dict, "url"); !v.IsUndefined() {
			d.setValue("url", Str(w.toStr(v)))
		} else {
			d.setValue("url", Str(""))
		}
	})
	w.defineRTCEvent("RTCTrackEvent", 2, []string{"receiver", "track", "streams", "transceiver"}, func(c *Call, d *EventData, dict *js.Object) {
		const pfx = "Failed to construct 'RTCTrackEvent': Failed to read the '%s' property from 'RTCTrackEventInit': "
		need := func(key, class string) js.Value {
			v := c.Get(dict, key)
			if v.IsUndefined() {
				c.TypeError(pfx+"Required member is undefined.", key)
			}
			if o := v.Object(); o == nil || !w.rtcIsClass(o, class) {
				c.TypeError(pfx+"Failed to convert value to '%s'.", key, class)
			}
			return v
		}
		// lexicographic: receiver, streams, track, transceiver
		d.setValue("receiver", need("receiver", "RTCRtpReceiver"))
		var streams []js.Value
		if v := c.Get(dict, "streams"); !v.IsUndefined() {
			for _, s := range c.Sequence(v) {
				if _, ok := w.rtcStreamOf(s); !ok {
					c.TypeError(pfx+"Failed to convert value to 'MediaStream'.", "streams")
				}
				streams = append(streams, s)
			}
		}
		d.setValue("streams", w.frozenArray(streams))
		tv := c.Get(dict, "track")
		if tv.IsUndefined() {
			c.TypeError(pfx+"Required member is undefined.", "track")
		}
		if _, ok := w.rtcTrackOf(tv); !ok {
			c.TypeError(pfx+"Failed to convert value to 'MediaStreamTrack'.", "track")
		}
		d.setValue("track", tv)
		d.setValue("transceiver", need("transceiver", "RTCRtpTransceiver"))
	})
	w.defineRTCEvent("RTCDataChannelEvent", 2, []string{"channel"}, func(c *Call, d *EventData, dict *js.Object) {
		v := c.Get(dict, "channel")
		if v.IsUndefined() {
			c.TypeError("Failed to construct 'RTCDataChannelEvent': Failed to read the 'channel' property from 'RTCDataChannelEventInit': Required member is undefined.")
		}
		if o := v.Object(); o == nil || !w.isClass(o, "RTCDataChannel") {
			c.TypeError("Failed to construct 'RTCDataChannelEvent': Failed to read the 'channel' property from 'RTCDataChannelEventInit': Failed to convert value to 'RTCDataChannel'.")
		}
		d.setValue("channel", v)
	})
	w.defineRTCEvent("RTCDTMFToneChangeEvent", 1, []string{"tone"}, func(c *Call, d *EventData, dict *js.Object) {
		if v := c.Get(dict, "tone"); !v.IsUndefined() {
			d.setValue("tone", Str(w.toStr(v)))
		} else {
			d.setValue("tone", Str(""))
		}
	})
	// legacy addstream/removestream (not exposed as a global)
	ms := w.defineRTCEvent("MediaStreamEvent", 1, []string{"stream"}, nil)
	_ = ms
	w.global.Delete(w.rt, "MediaStreamEvent")
}

// rtcIsClass is isClass for the RTC host classes (the brand of objects
// created by this window).
func (w *Window) rtcIsClass(o *js.Object, name string) bool {
	return w.isClass(o, name)
}

// fireRTCEvent dispatches a trusted RTC event with the given members.
func (w *Window) fireRTCEvent(t dom.EventTarget, typ, iface string, kv ...any) {
	d := &EventData{}
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		d.setValue(k, w.ToJS(kv[i+1]))
	}
	w.FireEventData(t, typ, iface, false, false, d)
}

// rtcRejectErr converts a core error into the JS rejection value of
// operation op on iface, with Chromium's message shape.
func (w *Window) rtcErrValue(iface, op, defName string, err error) js.Value {
	name := rtcErrName(err, defName)
	msg := fmt.Sprintf("Failed to execute '%s' on '%s': %s", op, iface, rtcErrMessage(err))
	var det rtcErrorDetailer
	if errors.As(err, &det) {
		// Chromium rejects description errors with plain DOMExceptions
		// (RTCError only for data channel and transport failures)
		if detail, line := det.RTCErrorDetail(); detail != "" && detail != "sdp-syntax-error" {
			return w.newRTCError(detail, msg, line)
		}
	}
	switch name {
	case "TypeError":
		return w.ErrorValue(&jsErr{kind: js.TypeError, msg: msg})
	case "RangeError":
		return w.ErrorValue(&jsErr{kind: js.RangeError, msg: msg})
	}
	return w.newDOMException(name, msg)
}
