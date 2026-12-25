package pc

import (
	"sync"

	"browser/rtc"
	"browser/rtc/datachannel"
)

// DataChannelObserver receives data channel events (posted to the page
// loop).
type DataChannelObserver interface {
	OnOpen()
	OnMessage(binary bool, data []byte)
	OnBufferedAmountLow()
	OnClosing()
	OnClose()
	OnError(err error)
}

// DataChannel is RTCDataChannel's Go side. The protocol object
// (datachannel.Channel) is touched only on the transport loop; this
// object's fields are guarded by mu.
type DataChannel struct {
	pc    *PeerConnection
	init  datachannel.Init
	local bool

	ch *datachannel.Channel // transport loop only

	mu            sync.Mutex
	id            int
	state         string // connecting, open, closing, closed
	everOpened    bool
	budgetCharged bool // charged ResDataChannels on pc.budget
	bufCharged    int  // charged ResBufferedBytes on pc.budget
	observer      DataChannelObserver
	buffered      int // bufferedAmount: in flight to the loop plus queued in SCTP
	inFlight      int // bytes sent but not yet handed to SCTP (queued on the loop)
	lowThreshold  int
	pending       []func(DataChannelObserver) // events before an observer is set

	msgsSent, bytesSent, msgsRecv, bytesRecv uint64 // stats
}

func newDataChannel(p *PeerConnection, init datachannel.Init, local bool) *DataChannel {
	d := &DataChannel{pc: p, init: init, local: local, id: -1, state: "connecting"}
	if init.ID != nil {
		d.id = int(*init.ID)
	}
	return d
}

// Label returns the label.
func (d *DataChannel) Label() string { return d.init.Label }

// Protocol returns the subprotocol.
func (d *DataChannel) Protocol() string { return d.init.Protocol }

// Init returns the creation parameters.
func (d *DataChannel) Init() datachannel.Init { return d.init }

// ID returns the stream id (-1 before it is assigned).
func (d *DataChannel) ID() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.id
}

// ReadyState returns connecting, open, closing or closed.
func (d *DataChannel) ReadyState() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state
}

// Send queues a message; rtc.ErrBudget over the bufferedAmount cap
// (OperationError in the binding), InvalidStateError unless open.
func (d *DataChannel) Send(binary bool, data []byte) error {
	// Lock order is p.mu before d.mu (collectStats); maxMessage takes
	// p.mu, so it runs before d.mu is held.
	p := d.pc
	maxMsg := p.maxMessage()
	d.mu.Lock()
	if d.state != "open" {
		d.mu.Unlock()
		return errState("Failed to execute 'send' on 'RTCDataChannel': RTCDataChannel.readyState is not 'open'")
	}
	if len(data) > maxMsg {
		d.mu.Unlock()
		return &Error{Name: "TypeError", Message: "Failed to execute 'send' on 'RTCDataChannel': message too large", Err: rtc.ErrTooLarge}
	}
	if int64(d.buffered+len(data)) > p.limits.MaxDataChannelBuffered {
		d.mu.Unlock()
		return &Error{Name: "OperationError", Message: "Failed to execute 'send' on 'RTCDataChannel': send queue is full", Err: rtc.ErrBudget}
	}
	if len(data) > 0 && !p.budget.Charge(rtc.ResBufferedBytes, int64(len(data))) {
		d.mu.Unlock()
		return &Error{Name: "OperationError", Message: "Failed to execute 'send' on 'RTCDataChannel': send queue is full", Err: rtc.ErrBudget}
	}
	d.bufCharged += len(data)
	d.buffered += len(data)
	d.inFlight += len(data)
	d.msgsSent++
	d.bytesSent += uint64(len(data))
	d.mu.Unlock()
	buf := append([]byte(nil), data...)
	n := len(buf)
	if !p.loop.do(func() {
		if tc := p.tc; tc != nil {
			tc.sendData(d, binary, buf)
		} else {
			d.handedOff(n)
			d.sent(n)
		}
	}) {
		// The loop is closed or its queue full: the message is not
		// queued (no event: posting to the page from its own thread
		// could block).
		d.mu.Lock()
		d.buffered = max(d.buffered-n, 0)
		d.inFlight = max(d.inFlight-n, 0)
		rel := min(n, d.bufCharged)
		d.bufCharged -= rel
		d.msgsSent--
		d.bytesSent -= uint64(n)
		d.mu.Unlock()
		if rel > 0 {
			p.budget.Release(rtc.ResBufferedBytes, int64(rel))
		}
		return &Error{Name: "OperationError", Message: "Failed to execute 'send' on 'RTCDataChannel': send queue is full", Err: rtc.ErrBudget}
	}
	return nil
}

// handedOff: n bytes left the loop queue (into SCTP, or dropped).
func (d *DataChannel) handedOff(n int) {
	d.mu.Lock()
	d.inFlight = max(d.inFlight-n, 0)
	d.mu.Unlock()
}

func (p *PeerConnection) maxMessage() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.remoteMaxMsg
	if m == 0 || m > p.limits.MaxMessageSize {
		m = p.limits.MaxMessageSize
	}
	return m
}

// BufferedAmount returns the queued bytes.
func (d *DataChannel) BufferedAmount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.buffered
}

// SetBufferedAmountLowThreshold sets the low-water mark.
func (d *DataChannel) SetBufferedAmountLowThreshold(n int) {
	d.mu.Lock()
	d.lowThreshold = n
	d.mu.Unlock()
}

// SetObserver installs the event observer; events that happened before
// are delivered now.
func (d *DataChannel) SetObserver(o DataChannelObserver) {
	d.mu.Lock()
	d.observer = o
	pend := d.pending
	d.pending = nil
	d.mu.Unlock()
	if o != nil && len(pend) > 0 {
		d.pc.env.post(func() {
			for _, ev := range pend {
				ev(o)
			}
		})
	}
}

// fire posts an event to the observer (queued while none is set).
func (d *DataChannel) fire(ev func(DataChannelObserver)) {
	d.pc.env.post(func() {
		d.mu.Lock()
		o := d.observer
		if o == nil {
			if len(d.pending) < 1024 {
				d.pending = append(d.pending, ev)
			}
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
		ev(o)
	})
}

// Close closes the channel.
func (d *DataChannel) Close() {
	d.mu.Lock()
	if d.state == "closing" || d.state == "closed" {
		d.mu.Unlock()
		return
	}
	d.state = "closing"
	d.mu.Unlock()
	p := d.pc
	if !p.loop.do(func() {
		if tc := p.tc; tc != nil && d.ch != nil {
			d.ch.Close()
			tc.takeDataEvents()
			tc.kick()
			return
		}
		d.setClosed()
	}) {
		d.setClosed()
	}
}

// closeLocal ends the channel without protocol traffic (pc close).
func (d *DataChannel) closeLocal() {
	d.mu.Lock()
	if d.state == "closed" {
		d.mu.Unlock()
		return
	}
	d.state = "closed"
	relCh := d.budgetCharged
	d.budgetCharged = false
	relBuf := d.bufCharged
	d.bufCharged = 0
	d.mu.Unlock()
	if relBuf > 0 {
		d.pc.budget.Release(rtc.ResBufferedBytes, int64(relBuf))
	}
	if relCh {
		d.pc.budget.Release(rtc.ResDataChannels, 1)
	}
}

func (d *DataChannel) setOpen(id int) {
	d.mu.Lock()
	if d.state != "connecting" {
		d.mu.Unlock()
		return
	}
	d.state, d.id, d.everOpened = "open", id, true
	d.mu.Unlock()
	d.fire(func(o DataChannelObserver) { o.OnOpen() })
}

func (d *DataChannel) setClosed() {
	d.mu.Lock()
	if d.state == "closed" {
		d.mu.Unlock()
		return
	}
	d.state = "closed"
	wasOpened := d.everOpened
	relCh := d.budgetCharged
	d.budgetCharged = false
	relBuf := d.bufCharged
	d.bufCharged = 0
	d.mu.Unlock()
	if relBuf > 0 {
		d.pc.budget.Release(rtc.ResBufferedBytes, int64(relBuf))
	}
	if relCh {
		d.pc.budget.Release(rtc.ResDataChannels, 1)
	}
	d.pc.onDataChannelClosed(d, wasOpened)
	d.fire(func(o DataChannelObserver) { o.OnClose() })
}

// sent lowers bufferedAmount and fires bufferedamountlow on the crossing.
func (d *DataChannel) sent(n int) {
	d.mu.Lock()
	before := d.buffered
	d.buffered -= n
	if d.buffered < 0 {
		d.buffered = 0
	}
	rel := min(n, d.bufCharged)
	d.bufCharged -= rel
	cross := before > d.lowThreshold && d.buffered <= d.lowThreshold
	d.mu.Unlock()
	if rel > 0 {
		d.pc.budget.Release(rtc.ResBufferedBytes, int64(rel))
	}
	if cross {
		d.fire(func(o DataChannelObserver) { o.OnBufferedAmountLow() })
	}
}
