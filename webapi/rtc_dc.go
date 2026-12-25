package webapi

// WebRTC bindings: RTCDataChannel and RTCPeerConnection.createDataChannel.

import (
	"errors"
	"math"
	"strings"

	"browser/js"
	"browser/rtc"
	"browser/rtc/datachannel"
)

// rtcDataChannel is the host of RTCDataChannel objects.
type rtcDataChannel struct {
	Target
	pcj        *rtcPeerConnection
	ch         rtcChannel
	init       datachannel.Init
	readyState string
	binaryType string
	threshold  uint32
	// buffered is bufferedAmount as script sees it: send() adds the
	// message size at once, the decrease is taken from the core in a task
	// (webrtc-pc 6.2 "bufferedAmount"), and it freezes once closing.
	buffered   int
	syncQueued bool
	openFired  bool
	closeFired bool
}

var _ interface {
	OnOpen()
	OnMessage(bool, []byte)
	OnBufferedAmountLow()
	OnClosing()
	OnClose()
	OnError(error)
} = (*rtcDataChannel)(nil)

// wrapChannel returns the wrapper of ch (one per channel). init is the
// local init (nil for remotely opened channels).
func (p *rtcPeerConnection) wrapChannel(ch rtcChannel, init *datachannel.Init) *rtcDataChannel {
	if d := p.channels[ch]; d != nil {
		return d
	}
	w := p.w
	d := &rtcDataChannel{pcj: p, ch: ch, binaryType: "arraybuffer", readyState: "connecting"}
	if init != nil {
		d.init = *init
	} else if ci, ok := ch.(rtcChannelIniter); ok {
		d.init = ci.Init()
	} else {
		d.init = datachannel.Init{Label: ch.Label(), Ordered: true}
	}
	switch rs := ch.ReadyState(); rs {
	case "open", "closing", "closed":
		if init == nil {
			d.readyState = rs
		}
	}
	d.SetJSObject(w.rt.NewHostObject(w.classes["RTCDataChannel"].JS, d))
	p.channels[ch] = d
	ch.SetObserver(d)
	return d
}

// announced runs after the datachannel event of a remotely opened
// channel: a channel that is already open gets its open event now.
func (d *rtcDataChannel) announced() {
	if d.ch.ReadyState() == "open" && !d.openFired {
		d.pcj.w.Post("webrtc", func() { d.OnOpen() })
	}
}

func (d *rtcDataChannel) OnOpen() {
	if d.pcj.closed || d.openFired || d.readyState == "closing" || d.readyState == "closed" {
		return
	}
	d.openFired = true
	d.readyState = "open"
	d.pcj.w.FireEvent(d, "open", false, false)
}

func (d *rtcDataChannel) OnMessage(binary bool, data []byte) {
	if d.pcj.closed || d.readyState != "open" {
		return
	}
	w := d.pcj.w
	var v js.Value
	if !binary {
		v = Str(strings.ToValidUTF8(string(data), "\uFFFD"))
	} else if d.binaryType == "blob" {
		cp := append([]byte(nil), data...)
		if len(cp) > 0 {
			w.netBudget().chargeBuf(cp, true)
		}
		v = w.newBlob(&blobData{data: cp})
	} else {
		ab, err := w.NewArrayBuffer(data)
		if err != nil {
			return
		}
		v = ab
	}
	ed := &EventData{}
	ed.setValue("data", v)
	ed.setValue("ports", w.frozenArray(nil))
	w.FireEventData(d, "message", "MessageEvent", false, false, ed)
}

func (d *rtcDataChannel) OnBufferedAmountLow() {
	if d.pcj.closed || d.readyState == "closed" {
		return
	}
	d.syncBuffered()
	if d.buffered > int(d.threshold) {
		return
	}
	d.pcj.w.FireEvent(d, "bufferedamountlow", false, false)
}

// syncBuffered takes the decrease of the core's send queue into
// bufferedAmount (never an increase: those come from send()).
func (d *rtcDataChannel) syncBuffered() {
	d.syncQueued = false
	if d.pcj.closed || d.readyState == "closing" || d.readyState == "closed" {
		return
	}
	if real := d.ch.BufferedAmount(); real < d.buffered {
		d.buffered = max(real, 0)
	}
}

func (d *rtcDataChannel) OnClosing() {
	if d.pcj.closed || d.readyState == "closing" || d.readyState == "closed" {
		return
	}
	d.readyState = "closing"
	d.pcj.w.FireEvent(d, "closing", false, false)
}

func (d *rtcDataChannel) OnClose() {
	if d.pcj.closed || d.closeFired {
		return
	}
	d.readyState = "closed"
	d.closeFired = true
	d.pcj.w.FireEvent(d, "close", false, false)
}

func (d *rtcDataChannel) OnError(err error) {
	if d.pcj.closed || err == nil {
		return
	}
	w := d.pcj.w
	detail := "data-channel-failure"
	var det rtcErrorDetailer
	if errors.As(err, &det) {
		if x, _ := det.RTCErrorDetail(); rtcErrorDetails[x] {
			detail = x
		}
	}
	cause := -1
	var sc rtcSCTPCauser
	if errors.As(err, &sc) {
		cause = sc.SCTPCauseCode()
		if detail == "data-channel-failure" {
			detail = "sctp-failure"
		}
	}
	e := w.newRTCErrorCause(detail, rtcErrMessage(err), 0, cause)
	w.fireRTCEvent(d, "error", "RTCErrorEvent", "error", e)
}

func (w *Window) installRTCDataChannel() {
	cl := w.DefineClass("RTCDataChannel", "EventTarget", nil, 0)
	dh := func(c *Call) *rtcDataChannel { return HostAs[*rtcDataChannel](c) }
	cl.Getter("label", func(c *Call) js.Value { return Str(dh(c).init.Label) })
	cl.Getter("ordered", func(c *Call) js.Value { return Bool(dh(c).init.Ordered) })
	cl.Getter("maxPacketLifeTime", func(c *Call) js.Value {
		if p := dh(c).init.MaxPacketLifeTime; p != nil {
			return Int(int(*p))
		}
		return js.Null
	})
	cl.Getter("maxRetransmits", func(c *Call) js.Value {
		if p := dh(c).init.MaxRetransmits; p != nil {
			return Int(int(*p))
		}
		return js.Null
	})
	cl.Getter("protocol", func(c *Call) js.Value { return Str(dh(c).init.Protocol) })
	cl.Getter("negotiated", func(c *Call) js.Value { return Bool(dh(c).init.Negotiated) })
	cl.Getter("reliable", func(c *Call) js.Value {
		d := dh(c)
		return Bool(d.init.MaxRetransmits == nil && d.init.MaxPacketLifeTime == nil)
	})
	cl.Getter("id", func(c *Call) js.Value {
		d := dh(c)
		if d.init.ID != nil {
			return Int(int(*d.init.ID))
		}
		if id := d.ch.ID(); id >= 0 && id <= 65534 {
			return Int(id)
		}
		return js.Null
	})
	cl.Getter("readyState", func(c *Call) js.Value { return Str(dh(c).readyState) })
	cl.Getter("bufferedAmount", func(c *Call) js.Value { return Int(dh(c).buffered) })
	cl.Prop("bufferedAmountLowThreshold", func(c *Call) js.Value { return Num(float64(dh(c).threshold)) }, func(c *Call, v js.Value) {
		d := dh(c)
		d.threshold = toUint32(w.toNum(v))
		d.ch.SetBufferedAmountLowThreshold(int(d.threshold))
	})
	cl.Prop("binaryType", func(c *Call) js.Value { return Str(dh(c).binaryType) }, func(c *Call, v js.Value) {
		d := dh(c)
		if s := w.toStr(v); s == "blob" || s == "arraybuffer" {
			d.binaryType = s
		}
	})
	cl.Handlers("open", "bufferedamountlow", "error", "closing", "close", "message")
	cl.Method("close", 0, func(c *Call) js.Value {
		d := dh(c)
		if d.readyState == "closing" || d.readyState == "closed" {
			return js.Undefined
		}
		d.readyState = "closing"
		d.ch.Close()
		return js.Undefined
	})
	cl.Method("send", 1, func(c *Call) js.Value {
		d := dh(c)
		const pfx = "Failed to execute 'send' on 'RTCDataChannel': "
		v := c.Arg(0)
		var data []byte
		binary := true
		if b, ok := blobOf(v); ok {
			data = b.data
		} else if b, ok, err := w.BytesOf(v); ok {
			c.Check(err)
			data = b
		} else {
			data = []byte(c.Str(0))
			binary = false
		}
		if d.readyState != "open" {
			c.DOMError("InvalidStateError", pfx+"RTCDataChannel.readyState is not 'open'")
		}
		max := w.rtcState().env.Limits.MaxMessageSize
		if m := d.pcj.snap.SCTPMaxMessage; m > 0 && (max <= 0 || m < max) {
			max = m
		}
		if max > 0 && len(data) > max {
			c.TypeError(pfx + "Data size exceeds the maximum message size of the peer.")
		}
		if lim := w.rtcState().env.Limits.MaxDataChannelBuffered; lim > 0 && int64(d.buffered)+int64(len(data)) > lim {
			c.DOMError("OperationError", pfx+"RTCDataChannel send queue is full")
		}
		if err := d.ch.Send(binary, data); err == nil {
			d.buffered += len(data)
			if !d.syncQueued {
				d.syncQueued = true
				w.Post("webrtc", d.syncBuffered)
			}
		} else {
			if errors.Is(err, rtc.ErrBudget) {
				c.DOMError("OperationError", pfx+"RTCDataChannel send queue is full")
			}
			if errors.Is(err, rtc.ErrClosed) {
				c.DOMError("InvalidStateError", pfx+"RTCDataChannel.readyState is not 'open'")
			}
			c.DOMError(rtcErrName(err, "OperationError"), pfx+rtcErrMessage(err))
		}
		return js.Undefined
	})
}

// rtcEnforceUShort reads an [EnforceRange] unsigned short member.
func (w *Window) rtcEnforceUShort(c *Call, o *js.Object, pfx, dict, key string) *uint16 {
	v := c.Get(o, key)
	if v.IsUndefined() {
		return nil
	}
	f := w.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError(pfx+"Failed to read the '%s' property from '%s': Value is not a finite number.", key, dict)
	}
	f = math.Trunc(f)
	if f < 0 || f > 65535 {
		c.TypeError(pfx+"Failed to read the '%s' property from '%s': Value is outside the 'unsigned short' value range.", key, dict)
	}
	n := uint16(f)
	return &n
}

func (p *rtcPeerConnection) createDataChannel(c *Call) js.Value {
	w := p.w
	pfx := rtcExecPrefix("createDataChannel")
	const dict = "RTCDataChannelInit"
	init := datachannel.Init{Label: c.Str(0), Ordered: true}
	if v := c.Arg(1); !v.IsNullish() {
		o := v.Object()
		if o == nil {
			c.TypeError(pfx+"The provided value is not of type '%s'.", dict)
		}
		init.ID = w.rtcEnforceUShort(c, o, pfx, dict, "id")
		init.MaxPacketLifeTime = w.rtcEnforceUShort(c, o, pfx, dict, "maxPacketLifeTime")
		init.MaxRetransmits = w.rtcEnforceUShort(c, o, pfx, dict, "maxRetransmits")
		if x := c.Get(o, "negotiated"); !x.IsUndefined() {
			init.Negotiated = c.RT.ToBoolean(x)
		}
		if x := c.Get(o, "ordered"); !x.IsUndefined() {
			init.Ordered = c.RT.ToBoolean(x)
		}
		w.rtcEnum(c, o, pfx, dict, "priority", "RTCPriorityType", rtcPriorities, "low")
		if x := c.Get(o, "protocol"); !x.IsUndefined() {
			init.Protocol = w.toStr(x)
		}
	}
	if p.closed {
		c.DOMError("InvalidStateError", pfx+rtcClosedMsg)
	}
	if len(init.Label) > 65535 {
		c.TypeError("%s", pfx+"RTCDataChannel label too long")
	}
	if len(init.Protocol) > 65535 {
		c.TypeError("%s", pfx+"RTCDataChannel protocol too long")
	}
	if !init.Negotiated {
		init.ID = nil // an id is only meaningful for negotiated channels
	} else if init.ID == nil {
		c.TypeError("%s", pfx+"RTCDataChannel must have id set if negotiated is true")
	}
	if init.MaxPacketLifeTime != nil && init.MaxRetransmits != nil {
		c.TypeError("%s", pfx+"RTCDataChannel cannot have both max retransmits and max lifetime")
	}
	if init.ID != nil && *init.ID == 65535 {
		c.TypeError("%s", pfx+"RTCDataChannel cannot have id > 65534")
	}
	open := 0
	for _, d := range p.channels {
		if d.readyState != "closed" {
			open++
		}
	}
	if max := w.rtcState().env.Limits.MaxDataChannels; max > 0 && open >= max {
		c.DOMError("OperationError", pfx+"RTCDataChannel creation failed: too many channels.")
	}
	ch, err := p.peer.CreateDataChannel(init)
	if err != nil {
		c.DOMError(rtcErrName(err, "OperationError"), pfx+"RTCDataChannel creation failed: "+rtcErrMessage(err))
	}
	d := p.wrapChannel(ch, &init)
	p.sctpTransport()
	return d.JSObject().Value()
}
