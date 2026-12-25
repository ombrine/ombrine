package datachannel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"browser/rtc"
	"browser/rtc/sctp"
)

// Payload protocol identifiers (RFC 8831 8, RFC 8832 8.1).
const (
	PPIDDCEP        = 50
	PPIDString      = 51
	PPIDBinaryPart  = 52 // deprecated, refused
	PPIDBinary      = 53
	PPIDStringPart  = 54 // deprecated, refused
	PPIDStringEmpty = 56
	PPIDBinaryEmpty = 57
)

// DCEP message types and channel types (RFC 8832 5).
const (
	dcepAck  = 0x02
	dcepOpen = 0x03

	chanReliable = 0x00
	chanRexmit   = 0x01
	chanTimed    = 0x02
	chanUnorderd = 0x80

	priorityNormal = 256
)

// ErrNotOpen: Send on a channel that is not open (InvalidStateError).
var ErrNotOpen = errors.New("datachannel: channel not open")

// Init is RTCDataChannelInit plus the label.
type Init struct {
	Label, Protocol   string
	Ordered           bool
	MaxRetransmits    *uint16
	MaxPacketLifeTime *uint16 // milliseconds
	Negotiated        bool
	ID                *uint16
}

// Limits bounds a manager.
type Limits struct {
	MaxChannels int   // 1024
	MaxBuffered int64 // 16 MiB per channel
	MaxMessage  int   // 262144
}

// LimitsFrom derives the data channel limits from the shared caps.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{MaxChannels: l.MaxDataChannels, MaxBuffered: l.MaxDataChannelBuffered, MaxMessage: l.MaxMessageSize}
}

func (l Limits) withDefaults() Limits {
	d := LimitsFrom(rtc.Limits{})
	if l.MaxChannels <= 0 || l.MaxChannels > 65535 {
		l.MaxChannels = min(max(l.MaxChannels, 0), 65535)
		if l.MaxChannels == 0 {
			l.MaxChannels = d.MaxChannels
		}
	}
	if l.MaxBuffered <= 0 {
		l.MaxBuffered = d.MaxBuffered
	}
	if l.MaxMessage <= 0 {
		l.MaxMessage = d.MaxMessage
	}
	return l
}

// State is RTCDataChannelState.
type State int

// Channel states.
const (
	Connecting State = iota
	Open
	Closing
	Closed
)

func (s State) String() string { return [...]string{"connecting", "open", "closing", "closed"}[s] }

// Manager owns the channels of one association and allocates stream ids
// by DTLS role (client even, server odd). Not goroutine-safe: the
// transport loop serialises calls.
type Manager struct {
	a         *sctp.Association
	client    bool
	lim       Limits
	chans     map[uint16]*Channel
	resetting map[uint16]bool // local-parity streams being reset after peer refusal
	pending   []*Channel      // created before the association connected
	connected bool
	dead      bool
	events    []Event
}

// NewManager creates the manager of an association.
func NewManager(a *sctp.Association, dtlsClient bool, l Limits) *Manager {
	return &Manager{a: a, client: dtlsClient, lim: l.withDefaults(), chans: map[uint16]*Channel{}, resetting: map[uint16]bool{}}
}

// EventKind says which Event fields are set.
type EventKind int

// Event kinds.
const (
	EventOpen              EventKind = iota // Channel (remote-opened, or our channel acknowledged)
	EventMessage                            // Channel, Binary, Data
	EventClosing                            // Channel
	EventClosed                             // Channel
	EventBufferedAmountLow                  // Channel
)

// Event is something to report to the page.
type Event struct {
	Kind    EventKind
	Channel *Channel
	Binary  bool
	Data    []byte
}

// Channel is one data channel.
type Channel struct {
	m        *Manager
	init     Init
	id       int
	state    State
	remote   bool // opened by the peer
	acked    bool // DCEP ACK received (or not needed)
	outReset bool // our outgoing stream reset completed
	inReset  bool // the peer reset its outgoing stream
}

// Len returns the number of channels that are not closed.
func (m *Manager) Len() int { return len(m.chans) }

// Channel returns the channel on a stream id.
func (m *Manager) Channel(id uint16) *Channel { return m.chans[id] }

// TakeEvents returns the events produced outside Handle (by Open and
// Close: a negotiated channel opening on a connected association, a
// channel closed before it was connected).
func (m *Manager) TakeEvents() []Event {
	e := m.events
	m.events = nil
	return e
}

func (m *Manager) emit(k EventKind, c *Channel) {
	m.events = append(m.events, Event{Kind: k, Channel: c})
}

// Open creates a channel (DCEP OPEN unless negotiated).
func (m *Manager) Open(init Init) (*Channel, error) {
	if m.dead {
		return nil, fmt.Errorf("datachannel: transport closed: %w", rtc.ErrClosed)
	}
	if len(init.Label) > 65535 || len(init.Protocol) > 65535 {
		return nil, fmt.Errorf("datachannel: label or protocol over 65535 bytes: %w", rtc.ErrTooLarge)
	}
	if init.MaxRetransmits != nil && init.MaxPacketLifeTime != nil {
		return nil, fmt.Errorf("datachannel: maxRetransmits and maxPacketLifeTime both set: %w", rtc.ErrCorrupt)
	}
	if m.Len() >= m.lim.MaxChannels {
		return nil, fmt.Errorf("datachannel: more than %d channels: %w", m.lim.MaxChannels, rtc.ErrBudget)
	}
	c := &Channel{m: m, init: init, id: -1, acked: true}
	c.init.ID = nil
	if init.Negotiated {
		if init.ID == nil {
			return nil, fmt.Errorf("datachannel: negotiated channel without id: %w", rtc.ErrCorrupt)
		}
		id := *init.ID
		if int(id) >= m.maxID() {
			return nil, fmt.Errorf("datachannel: id %d over the limit %d: %w", id, m.maxID()-1, rtc.ErrBudget)
		}
		if m.used(id) {
			return nil, fmt.Errorf("datachannel: id %d in use: %w", id, rtc.ErrBudget)
		}
		c.setID(id)
	} else {
		id, ok := m.allocate()
		if !ok {
			return nil, fmt.Errorf("datachannel: no free stream id: %w", rtc.ErrBudget)
		}
		c.setID(id)
		c.acked = false
	}
	if m.connected {
		m.start(c)
	} else {
		m.pending = append(m.pending, c)
	}
	return c, nil
}

func (c *Channel) setID(id uint16) {
	c.id = int(id)
	v := id
	c.init.ID = &v
	c.m.chans[id] = c
}

// maxID is one past the largest usable stream id: the limit, or fewer
// streams if the association negotiated fewer.
func (m *Manager) maxID() int {
	n := m.lim.MaxChannels
	if m.connected {
		out, in := m.a.Streams()
		n = min(n, out, in)
	}
	return n
}

func (m *Manager) used(id uint16) bool { return m.chans[id] != nil || m.resetting[id] }

func (m *Manager) allocate() (uint16, bool) {
	id := 1
	if m.client {
		id = 0
	}
	for ; id < m.maxID(); id += 2 {
		if !m.used(uint16(id)) {
			return uint16(id), true
		}
	}
	return 0, false
}

// start opens a channel on the connected association.
func (m *Manager) start(c *Channel) {
	if c.state != Connecting {
		return
	}
	if c.id >= m.maxID() {
		// The association negotiated fewer streams than the id needs.
		c.finish()
		return
	}
	if !c.init.Negotiated && !c.remote {
		if err := m.a.Send(uint16(c.id), PPIDDCEP, c.openMessage(), sctp.SendOptions{MaxRetransmits: -1}); err != nil {
			c.finish()
			return
		}
	}
	c.state = Open
	m.emit(EventOpen, c)
}

func (c *Channel) openMessage() []byte {
	typ := byte(chanReliable)
	var rel uint32
	switch {
	case c.init.MaxRetransmits != nil:
		typ, rel = chanRexmit, uint32(*c.init.MaxRetransmits)
	case c.init.MaxPacketLifeTime != nil:
		typ, rel = chanTimed, uint32(*c.init.MaxPacketLifeTime)
	}
	if !c.init.Ordered {
		typ |= chanUnorderd
	}
	b := make([]byte, 12, 12+len(c.init.Label)+len(c.init.Protocol))
	b[0] = dcepOpen
	b[1] = typ
	binary.BigEndian.PutUint16(b[2:], priorityNormal)
	binary.BigEndian.PutUint32(b[4:], rel)
	binary.BigEndian.PutUint16(b[8:], uint16(len(c.init.Label)))
	binary.BigEndian.PutUint16(b[10:], uint16(len(c.init.Protocol)))
	b = append(b, c.init.Label...)
	return append(b, c.init.Protocol...)
}

// parseOpen decodes DATA_CHANNEL_OPEN into an Init (negotiated false).
func parseOpen(b []byte) (Init, error) {
	var in Init
	if len(b) < 12 || b[0] != dcepOpen {
		return in, fmt.Errorf("datachannel: short DATA_CHANNEL_OPEN: %w", rtc.ErrCorrupt)
	}
	typ := b[1]
	rel := binary.BigEndian.Uint32(b[4:])
	ll := int(binary.BigEndian.Uint16(b[8:]))
	pl := int(binary.BigEndian.Uint16(b[10:]))
	if 12+ll+pl > len(b) {
		return in, fmt.Errorf("datachannel: DATA_CHANNEL_OPEN label/protocol overrun: %w", rtc.ErrCorrupt)
	}
	in.Label = string(b[12 : 12+ll])
	in.Protocol = string(b[12+ll : 12+ll+pl])
	in.Ordered = typ&chanUnorderd == 0
	v := uint16(min(rel, 65535))
	switch typ &^ chanUnorderd {
	case chanReliable:
	case chanRexmit:
		in.MaxRetransmits = &v
	case chanTimed:
		in.MaxPacketLifeTime = &v
	default:
		return in, fmt.Errorf("datachannel: channel type %#x: %w", typ, rtc.ErrCorrupt)
	}
	return in, nil
}

// Handle consumes an association event and returns channel events.
func (m *Manager) Handle(ev sctp.Event) []Event {
	switch ev.Kind {
	case sctp.EventConnected:
		m.connected = true
		p := m.pending
		m.pending = nil
		for _, c := range p {
			m.start(c)
		}
	case sctp.EventMessage:
		m.onMessage(ev)
	case sctp.EventStreamsReset:
		for _, id := range ev.Streams {
			c := m.chans[id]
			if c == nil {
				continue
			}
			c.inReset = true
			switch c.state {
			case Connecting, Open:
				c.state = Closing
				m.emit(EventClosing, c)
				c.resetOutgoing()
			case Closing:
				if c.outReset {
					c.finish()
				}
			}
		}
	case sctp.EventOutgoingStreamsReset:
		for _, id := range ev.Streams {
			delete(m.resetting, id)
			if c := m.chans[id]; c != nil && c.state == Closing {
				c.outReset = true
				if c.inReset {
					c.finish()
				}
			}
		}
	case sctp.EventStreamError:
		if c := m.chans[ev.Stream]; c != nil {
			wasOpen := c.state == Open || c.state == Connecting
			c.Close()
			if wasOpen && c.state == Closing {
				m.emit(EventClosing, c)
			}
		}
	case sctp.EventBufferedAmountLow:
		if c := m.chans[ev.Stream]; c != nil && c.state != Closed {
			m.emit(EventBufferedAmountLow, c)
		}
	case sctp.EventClosed:
		m.dead = true
		m.connected = false
		all := m.pending
		for _, c := range m.chans {
			all = append(all, c)
		}
		m.pending = nil
		for _, c := range all {
			c.finish()
		}
	}
	return m.TakeEvents()
}

func (m *Manager) onMessage(ev sctp.Event) {
	c := m.chans[ev.Stream]
	switch ev.PPID {
	case PPIDDCEP:
		if len(ev.Data) == 0 {
			return
		}
		switch ev.Data[0] {
		case dcepOpen:
			m.onOpen(ev.Stream, ev.Data)
		case dcepAck:
			if c != nil {
				c.acked = true
			}
		}
	case PPIDString, PPIDBinary, PPIDStringEmpty, PPIDBinaryEmpty:
		if c == nil || c.state != Open && c.state != Closing {
			return
		}
		c.acked = true // any message implies the ACK (RFC 8832 6)
		d := ev.Data
		if ev.PPID == PPIDStringEmpty || ev.PPID == PPIDBinaryEmpty {
			d = []byte{}
		}
		m.events = append(m.events, Event{Kind: EventMessage, Channel: c,
			Binary: ev.PPID == PPIDBinary || ev.PPID == PPIDBinaryEmpty, Data: d})
	}
}

func (m *Manager) onOpen(id uint16, b []byte) {
	if m.chans[id] != nil {
		return // id in use (a negotiated channel, or a duplicate OPEN)
	}
	// The peer allocates ids of the other parity (RFC 8832 6).
	if (id%2 == 0) == m.client || int(id) >= m.maxID() {
		m.refuse(id)
		return
	}
	in, err := parseOpen(b)
	if err != nil || m.Len() >= m.lim.MaxChannels {
		m.refuse(id)
		return
	}
	c := &Channel{m: m, init: in, remote: true, acked: true, id: -1}
	c.setID(id)
	if err := m.a.Send(id, PPIDDCEP, []byte{dcepAck}, sctp.SendOptions{MaxRetransmits: -1}); err != nil {
		delete(m.chans, id)
		return
	}
	c.state = Open
	m.emit(EventOpen, c)
}

// refuse closes a stream the peer opened in a way we do not accept (RFC
// 8832: reset the stream).
func (m *Manager) refuse(id uint16) {
	if int(id) < m.maxID() {
		m.resetting[id] = true
		if err := m.a.ResetStreams(id); err != nil {
			delete(m.resetting, id)
		}
	}
}

// Send queues a message (string when !binary).
func (c *Channel) Send(binary bool, data []byte) error {
	m := c.m
	if c.state != Open {
		return ErrNotOpen
	}
	if len(data) > m.a.MaxMessageSize() {
		return fmt.Errorf("datachannel: message of %d bytes over the peer's limit %d: %w", len(data), m.a.MaxMessageSize(), rtc.ErrTooLarge)
	}
	if int64(c.BufferedAmount())+int64(len(data)) > m.lim.MaxBuffered {
		return fmt.Errorf("datachannel: bufferedAmount over %d: %w", m.lim.MaxBuffered, rtc.ErrBudget)
	}
	ppid := uint32(PPIDString)
	if binary {
		ppid = PPIDBinary
	}
	if len(data) == 0 {
		ppid = PPIDStringEmpty
		if binary {
			ppid = PPIDBinaryEmpty
		}
		data = []byte{0}
	}
	o := sctp.SendOptions{Unordered: !c.init.Ordered && c.acked, MaxRetransmits: -1}
	if c.init.MaxRetransmits != nil {
		o.MaxRetransmits = int(*c.init.MaxRetransmits)
	}
	if c.init.MaxPacketLifeTime != nil {
		o.Lifetime = time.Duration(*c.init.MaxPacketLifeTime) * time.Millisecond
		if o.Lifetime == 0 {
			o.MaxRetransmits = 0 // a zero lifetime: send once
		}
	}
	err := m.a.Send(uint16(c.id), ppid, data, o)
	if errors.Is(err, sctp.ErrWouldBlock) {
		return fmt.Errorf("datachannel: send buffer full: %w", rtc.ErrBudget)
	}
	return err
}

// Close starts the closing procedure (stream reset).
func (c *Channel) Close() {
	switch c.state {
	case Closing, Closed:
		return
	}
	if !c.m.connected {
		c.finish()
		return
	}
	c.state = Closing
	c.resetOutgoing()
}

func (c *Channel) resetOutgoing() {
	if err := c.m.a.ResetStreams(uint16(c.id)); err != nil {
		c.finish()
	}
}

// finish closes the channel and frees its id.
func (c *Channel) finish() {
	if c.state == Closed {
		return
	}
	c.state = Closed
	m := c.m
	if c.id >= 0 && m.chans[uint16(c.id)] == c {
		delete(m.chans, uint16(c.id))
	}
	for i, p := range m.pending {
		if p == c {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	m.emit(EventClosed, c)
}

// BufferedAmount returns the queued bytes.
func (c *Channel) BufferedAmount() int {
	if c.id < 0 || c.state == Closed {
		return 0
	}
	return c.m.a.BufferedAmount(uint16(c.id))
}

// SetBufferedAmountLowThreshold sets when EventBufferedAmountLow fires.
func (c *Channel) SetBufferedAmountLowThreshold(n int) {
	if c.id >= 0 {
		c.m.a.SetBufferedAmountLowThreshold(uint16(c.id), n)
	}
}

// ID returns the stream id (-1 while not assigned).
func (c *Channel) ID() int { return c.id }

// Label returns the label.
func (c *Channel) Label() string { return c.init.Label }

// Protocol returns the subprotocol.
func (c *Channel) Protocol() string { return c.init.Protocol }

// Ordered reports whether delivery is ordered.
func (c *Channel) Ordered() bool { return c.init.Ordered }

// MaxRetransmits returns the retransmission limit (nil: none).
func (c *Channel) MaxRetransmits() *uint16 { return c.init.MaxRetransmits }

// MaxPacketLifeTime returns the lifetime limit in ms (nil: none).
func (c *Channel) MaxPacketLifeTime() *uint16 { return c.init.MaxPacketLifeTime }

// Negotiated reports whether the channel was negotiated by the
// application.
func (c *Channel) Negotiated() bool { return c.init.Negotiated }

// State returns the channel state.
func (c *Channel) State() State { return c.state }
