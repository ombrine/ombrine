package webapi

// Cross-agent messaging: MessageChannel/MessagePort, BroadcastChannel and
// the delivery machinery the Worker interface builds on (worker.go).
//
// Agents are a page's windows and its workers. Each agent runs its JS on
// its own goroutine (windows on the page's event loop, every worker on a
// goroutine of its own) and owns its js.Runtime; JS values never cross
// agents. A message is serialized with the structured clone algorithm
// into Go data (clone.go) on the sender's goroutine and deserialized into
// the receiver's realm by a task of the receiver's event loop (the
// "posted message" task source, Window.Post).
//
// A MessagePort is a JS wrapper (*messagePort, one per realm and
// transfer) around a portCore. Two portCores are entangled; posting on a
// port queues the message on its peer core, and the peer's owner gets
// one task per message once the peer's port message queue is enabled
// (start(), or setting onmessage). While a port is being transferred
// (serialized, not yet deserialized) its core has no owner: messages wait
// in its queue and move with it. The implicit ports of a dedicated worker
// are portCores too, whose targets are the Worker object and the worker's
// global scope.
//
// Lifetime (HTML "Ports and garbage collection"): nothing roots a port
// for being owned. Its JS object and core are kept alive by script
// references, by the entangled peer (peer.peer, then target: a listening
// port lives while its peer is reachable), by the delivery tasks queued
// for its messages, and while in transit by the message carrying it. A
// port that no task, peer or script can reach is collected with its
// queue; the owner only keeps a weak index (msgState.ports) to close its
// live ports when it closes.
//
// Locking: msgMu guards every portCore field and the BroadcastChannel
// registry. It is held only for bookkeeping, never while JS runs.
// Window.Post may be called with msgMu held (host task queues take their
// own lock and never call back into messaging).

import (
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"golang.org/x/net/publicsuffix"

	"browser/dom"
	"browser/internal/origin"
	"browser/js"
)

var msgMu sync.Mutex

// Bounds: messages queued on one port, BroadcastChannels per agent.
const (
	maxPortQueue        = 1 << 16
	maxBroadcastPerSide = 10000
)

// msgState is a window's (or worker's) messaging state. It is created by
// installMessaging before the window is shared with other goroutines.
type msgState struct {
	dead atomic.Bool     // the window is closed: messages to it are dropped
	bcs  []*bcChannel    // open BroadcastChannels (msgMu)
	wmu  sync.Mutex      // guards workers
	wks  []*workerHandle // live dedicated workers created by this agent
	grp  *workerGroup    // the page's worker budget (worker.go)
	// ports owned by this agent (msgMu): closed with it, so that their
	// entangled peers in other agents stop referencing it. Weak: owning
	// a port does not keep it alive (see Lifetime above).
	ports      map[weak.Pointer[portCore]]struct{}
	portsSwept int // len(ports) after the last sweep of collected entries
}

// addPortLocked records pc as owned, sweeping the entries of collected
// ports once the index has doubled since the last sweep (amortized O(1)).
// msgMu held.
func (ms *msgState) addPortLocked(pc *portCore) {
	if ms.ports == nil {
		ms.ports = map[weak.Pointer[portCore]]struct{}{}
	}
	if len(ms.ports) >= 2*max(ms.portsSwept, 32) {
		for wp := range ms.ports {
			if wp.Value() == nil {
				delete(ms.ports, wp)
			}
		}
		ms.portsSwept = len(ms.ports)
	}
	ms.ports[weak.Make(pc)] = struct{}{}
}

// removePortLocked forgets pc. msgMu held.
func (ms *msgState) removePortLocked(pc *portCore) {
	if ms != nil && ms.ports != nil {
		delete(ms.ports, weak.Make(pc))
	}
}

// msgDead reports whether messages to w must be dropped (goroutine-safe).
func (w *Window) msgDead() bool { return w.msg == nil || w.msg.dead.Load() }

// ---------------------------------------------------------------------------
// Port cores

// portCore is the agent-independent half of a message port.
type portCore struct {
	peer      *portCore
	owner     *Window         // nil while in transit
	target    dom.EventTarget // receives the message events in owner's realm
	gen       uint64          // bumped on every change of owner
	enabled   bool            // port message queue enabled
	closed    bool
	queue     []*message
	scheduled int  // delivery tasks posted to owner for gen
	retry     bool // a retry of refused delivery tasks is pending (scheduleLocked)
	backoff   time.Duration
}

func entangle(a, b *portCore) { a.peer, b.peer = b, a }

// post queues m on the entangled port (any goroutine). An undeliverable
// message is dropped (its ports closed); so is a message transferring
// the target port itself (the channel is lost, as in HTML).
//
// A queued message is Go memory outside every JS heap: its serialized
// size is charged to the sender's page network budget nb until it is
// delivered or dropped. A message that does not fit is dropped too;
// post then returns false.
func (pc *portCore) post(m *message, nb *netBudget) bool {
	if nb != nil && m.bytes > 0 {
		if !nb.tryCharge(m.bytes) {
			m.discard()
			return false
		}
		c := &netCharge{b: nb, n: m.bytes}
		m.charge = c
		// a message lost with an unreachable port returns its bytes too
		runtime.AddCleanup(m, func(c *netCharge) { c.release() }, c)
	}
	msgMu.Lock()
	t := pc.peer
	ok := !pc.closed && t != nil && !t.closed && len(t.queue) < maxPortQueue &&
		(t.owner == nil || !t.owner.msgDead())
	for _, p := range m.ports {
		if p == t {
			ok = false
		}
	}
	if !ok {
		msgMu.Unlock()
		m.discard()
		return true
	}
	t.queue = append(t.queue, m)
	t.scheduleLocked()
	msgMu.Unlock()
	return true
}

// scheduleLocked posts one delivery task per queued message not yet
// scheduled. msgMu held.
func (pc *portCore) scheduleLocked() {
	if pc.owner == nil || !pc.enabled || pc.closed || pc.target == nil {
		return
	}
	for pc.scheduled < len(pc.queue) {
		owner, gen := pc.owner, pc.gen
		if !owner.tryPost("posted-message", func() { pc.deliverOne(owner, gen) }) {
			// a full worker queue refused the task: count it as not
			// scheduled and retry later, or the message would be stranded
			pc.retryLocked(owner)
			return
		}
		pc.scheduled++
	}
	pc.backoff = 0
}

// retryLocked schedules the queue again after a delay (backing off up
// to 1 s) unless the owning worker was terminated. msgMu held.
func (pc *portCore) retryLocked(owner *Window) {
	if pc.retry || (owner.wk != nil && owner.wk.h.terminated.Load()) {
		return
	}
	pc.retry = true
	pc.backoff = min(max(2*pc.backoff, 10*time.Millisecond), time.Second)
	time.AfterFunc(pc.backoff, func() {
		msgMu.Lock()
		pc.retry = false
		if pc.owner == owner {
			pc.scheduleLocked()
		}
		msgMu.Unlock()
	})
}

// deliverOne is a posted-message task of owner: it fires the message
// event for the oldest queued message.
func (pc *portCore) deliverOne(owner *Window, gen uint64) {
	msgMu.Lock()
	if pc.owner != owner || pc.gen != gen {
		msgMu.Unlock()
		return // the port moved on: its new owner schedules the queue
	}
	pc.scheduled--
	if pc.closed || !pc.enabled || len(pc.queue) == 0 {
		msgMu.Unlock()
		return
	}
	m := pc.queue[0]
	pc.queue[0] = nil
	pc.queue = pc.queue[1:]
	t := pc.target
	msgMu.Unlock()
	m.release() // deserialized into the receiver's JS heap from here on
	owner.deliverMessage(t, m, "", js.Null)
}

// enable enables the port message queue (start()).
func (pc *portCore) enable() {
	msgMu.Lock()
	if !pc.enabled {
		pc.enabled = true
		pc.scheduleLocked()
	}
	msgMu.Unlock()
}

// setOwner gives the core to w (adoption after a transfer, or a worker's
// inside port; nil while in transit). The queue stays disabled until
// enable. A port adopted by an agent that is closing is closed.
func (pc *portCore) setOwner(w *Window, target dom.EventTarget) {
	if pc == nil {
		return
	}
	msgMu.Lock()
	if o := pc.owner; o != nil {
		o.msg.removePortLocked(pc)
	}
	pc.owner, pc.target = w, target
	pc.gen++
	pc.scheduled = 0
	pc.enabled = false
	dead := false
	if w != nil && w.msg != nil && !pc.closed {
		w.msg.addPortLocked(pc)
		dead = w.msg.dead.Load() // closeMessaging may have run already
	}
	msgMu.Unlock()
	if dead {
		pc.close()
	}
}

// close disentangles the port and drops its queue.
func (pc *portCore) close() { closePorts([]*portCore{pc}) }

// closePorts closes ports, iteratively following the ports carried by
// the messages their queues drop.
func closePorts(ps []*portCore) {
	for n := 0; len(ps) > 0 && n < 1<<20; n++ {
		pc := ps[len(ps)-1]
		ps = ps[:len(ps)-1]
		if pc == nil {
			continue
		}
		msgMu.Lock()
		var dropped []*message
		if !pc.closed {
			pc.closed = true
			if p := pc.peer; p != nil {
				p.peer = nil
				pc.peer = nil
			}
			for _, m := range pc.queue {
				ps = append(ps, m.ports...)
				m.ports = nil
			}
			dropped = pc.queue
			pc.queue = nil
			if o := pc.owner; o != nil {
				o.msg.removePortLocked(pc)
			}
		}
		msgMu.Unlock()
		for _, m := range dropped {
			m.release()
		}
	}
}

// release returns the network budget charge of a queued message.
func (m *message) release() {
	if m != nil {
		m.charge.release()
	}
}

// discard drops an undeliverable message: its transferred ports are
// closed, so their entangled peers stop queueing for them.
func (m *message) discard() {
	m.release()
	if m == nil || len(m.ports) == 0 {
		return
	}
	ps := m.ports
	m.ports = nil
	closePorts(ps)
}

// deliverMessage fires a message event (messageerror if the data cannot
// be deserialized here) at t. Runs on w's event loop.
func (w *Window) deliverMessage(t dom.EventTarget, m *message, org string, source js.Value) {
	if w.closed || t == nil {
		m.discard()
		return
	}
	data, ports, err := w.deserializeMessage(m)
	if m.deliver != nil {
		if err == nil {
			m.deliver(w, data)
		}
		return
	}
	typ := "message"
	if err != nil {
		typ, data, ports = "messageerror", js.Null, nil
	}
	d := &EventData{Origin: org, Values: map[string]js.Value{"data": data, "source": source, "ports": w.frozenArray(ports)}}
	w.FireEventData(t, typ, "MessageEvent", false, false, d)
}

// frozenArray returns a frozen JS array (FrozenArray<T>).
func (w *Window) frozenArray(vals []js.Value) js.Value {
	a := w.NewArray(vals...)
	w.rt.Call(w.helper("freeze"), js.Undefined, a)
	return a
}

// ---------------------------------------------------------------------------
// MessagePort / MessageChannel

// messagePort is a MessagePort object of one realm.
type messagePort struct {
	Target
	w    *Window
	core *portCore // nil once transferred away (detached)
}

func (w *Window) newPortObject(pc *portCore) *messagePort {
	mp := &messagePort{w: w, core: pc}
	mp.SetJSObject(w.rt.NewHostObject(w.classes["MessagePort"].JS, mp))
	return mp
}

// detach transfers the port out of this realm and returns its core (nil
// if it was already detached).
func (mp *messagePort) detach() *portCore {
	pc := mp.core
	if pc == nil {
		return nil
	}
	mp.core = nil
	pc.setOwner(nil, nil)
	return pc
}

// adoptPort makes a transferred core a MessagePort of w.
func (w *Window) adoptPort(pc *portCore) js.Value {
	mp := w.newPortObject(pc)
	pc.setOwner(w, mp)
	return mp.JSObject().Value()
}

// postOn posts m on pc for w (MessagePort, Worker and worker global
// postMessage), warning when the page's budget made it drop the message.
func (w *Window) postOn(pc *portCore, m *message) {
	if !pc.post(m, w.netBudget()) {
		w.consoleOut("warn", "postMessage: the message was dropped: too much data is waiting to be received (the page's message buffer budget is exhausted).")
	}
}

// postOptions parses the (message, transfer) / (message, options)
// arguments of MessagePort/Worker/DedicatedWorkerGlobalScope.postMessage.
func (c *Call) postOptions() []*js.Object {
	v := c.Arg(1)
	if v.IsUndefined() {
		return nil
	}
	if o := v.Object(); o != nil {
		// WebIDL (sequence<object> or StructuredSerializeOptions): an
		// iterable object is the transfer sequence
		it, err := o.GetKey(c.RT, js.SymKey(js.SymIterator))
		c.Check(err)
		if !it.IsNullish() {
			return c.transferList(v)
		}
		old := c.enterMember("StructuredSerializeOptions", "transfer")
		list := c.transferList(c.Get(o, "transfer"))
		c.member = old
		return list
	}
	if v.IsNull() {
		return nil
	}
	c.TypeError("The provided value cannot be converted to a sequence.")
	return nil
}

func (w *Window) installMessaging() {
	w.msg = &msgState{}

	mpc := w.DefineClass("MessagePort", "EventTarget", nil, 0)
	ph := func(c *Call) *messagePort { return HostAs[*messagePort](c) }
	mpc.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		mp := ph(c)
		transfer := c.postOptions()
		for i, t := range transfer {
			if t == mp.JSObject() {
				c.DOMError("DataCloneError", "Port at index "+itoa(i)+" contains the source port.")
			}
		}
		m, err := w.serializeMessage(c.Arg(0), transfer)
		c.Check(err)
		if mp.core == nil {
			m.discard()
			return js.Undefined
		}
		w.postOn(mp.core, m)
		return js.Undefined
	})
	mpc.Method("start", 0, func(c *Call) js.Value {
		if mp := ph(c); mp.core != nil {
			mp.core.enable()
		}
		return js.Undefined
	})
	mpc.Method("close", 0, func(c *Call) js.Value {
		if mp := ph(c); mp.core != nil {
			mp.core.close()
		}
		return js.Undefined
	})
	// setting onmessage enables the port message queue, as start() does
	mpc.Prop("onmessage", func(c *Call) js.Value {
		return w.EventHandler(ph(c), "message")
	}, func(c *Call, v js.Value) {
		mp := ph(c)
		w.SetEventHandler(mp, "message", v)
		if mp.core != nil {
			mp.core.enable()
		}
	})
	mpc.Handlers("messageerror")

	type channel struct{ port1, port2 *js.Object }
	mc := w.DefineClass("MessageChannel", "", func(c *Call) js.Value {
		a, b := &portCore{}, &portCore{}
		entangle(a, b)
		p1, p2 := w.newPortObject(a), w.newPortObject(b)
		a.setOwner(w, p1)
		b.setOwner(w, p2)
		c.This.Object().SetHost(&channel{p1.JSObject(), p2.JSObject()})
		return js.Undefined
	}, 0)
	mc.Getter("port1", func(c *Call) js.Value { return HostAs[*channel](c).port1.Value() })
	mc.Getter("port2", func(c *Call) js.Value { return HostAs[*channel](c).port2.Value() })

	w.installBroadcastChannel()
	w.installWorker() // worker.go
}

// closeMessaging runs when the window closes: messages to it are dropped
// from now on, its BroadcastChannels and message ports close and its
// workers are terminated.
func (w *Window) closeMessaging() {
	ms := w.msg
	if ms == nil {
		return
	}
	ms.dead.Store(true)
	msgMu.Lock()
	for _, ch := range ms.bcs {
		ch.unregisterLocked()
	}
	ms.bcs = nil
	ports := make([]*portCore, 0, len(ms.ports))
	for wp := range ms.ports {
		if pc := wp.Value(); pc != nil {
			ports = append(ports, pc)
		}
	}
	ms.ports = nil
	msgMu.Unlock()
	closePorts(ports)
	w.terminateWorkers()
}

// ---------------------------------------------------------------------------
// BroadcastChannel

// bcKey identifies a BroadcastChannel partition + name without string
// delimiters so NUL bytes in a channel name can never collide across
// storage partitions.
type bcKey struct {
	ns     string
	origin string
	part   string
	name   string
}

// bcChannel is a BroadcastChannel object. Channels are keyed by the
// storage key of their agent (origin + top-level site) and their name.
type bcChannel struct {
	Target
	w      *Window
	name   string
	key    bcKey
	closed bool // msgMu
	// pending counts the delivery tasks posted to this channel and not
	// yet run (msgMu): at most maxPortQueue, like a port's queue.
	pending int
}

// bcTaskBytes is the Go memory charged per queued BroadcastChannel
// delivery besides the shared message data.
const bcTaskBytes = 256

// bcPost is one BroadcastChannel message on its way to its destinations:
// the sender's page budget is charged for the data and the delivery
// tasks until the last task ran or was dropped with its window.
type bcPost struct {
	left   atomic.Int32
	charge *netCharge
}

func (p *bcPost) done() {
	if p.left.Add(-1) == 0 {
		p.charge.release()
	}
}

var bcRegistry = map[bcKey][]*bcChannel{} // msgMu

func (ch *bcChannel) unregisterLocked() {
	if ch.closed {
		return
	}
	ch.closed = true
	list := bcRegistry[ch.key]
	for i, x := range list {
		if x == ch {
			list = withoutAt(list, i)
			break
		}
	}
	if len(list) == 0 {
		delete(bcRegistry, ch.key)
	} else {
		bcRegistry[ch.key] = list
	}
}

// storageKey is the agent's storage key: its origin and the site of its
// top-level document (storage partitioning). BroadcastChannel messages
// only reach channels of the same key.
func (w *Window) storageKey() string {
	part := w.storagePartition() // crosssite.go
	return w.opts.StorageNamespace + "\x00" + w.effOrigin().Key() + "\x00" + part
}

// siteKey serializes the schemeful site of an origin (opaque origins are
// their own site).
func siteKey(o origin.Origin) string {
	if o.IsOpaque() {
		return "opaque:" + o.Key()
	}
	h := strings.ToLower(o.Host())
	if net.ParseIP(strings.Trim(h, "[]")) == nil {
		if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
			h = d
		}
	}
	return o.Scheme() + "://" + h
}

func (w *Window) installBroadcastChannel() {
	bc := w.DefineClass("BroadcastChannel", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		if len(name) > workerMaxName {
			c.DOMError("QuotaExceededError", "Failed to construct 'BroadcastChannel': channel name is too long.")
		}
		ch := &bcChannel{
			w:    w,
			name: name,
			key:  bcKey{ns: w.opts.StorageNamespace, origin: w.effOrigin().Key(), part: w.storagePartition(), name: name},
		}
		ch.SetJSObject(c.This.Object())
		c.This.Object().SetHost(ch)
		msgMu.Lock()
		if len(w.msg.bcs) < maxBroadcastPerSide && !w.msgDead() {
			w.msg.bcs = append(w.msg.bcs, ch)
			bcRegistry[ch.key] = append(bcRegistry[ch.key], ch)
		} else {
			ch.closed = true // over budget: inert
		}
		msgMu.Unlock()
		return js.Undefined
	}, 1)
	bh := func(c *Call) *bcChannel { return HostAs[*bcChannel](c) }
	bc.Getter("name", func(c *Call) js.Value { return Str(bh(c).name) })
	bc.Method("postMessage", 1, func(c *Call) js.Value {
		c.Need(1)
		ch := bh(c)
		msgMu.Lock()
		closed := ch.closed
		msgMu.Unlock()
		if closed {
			c.DOMError("InvalidStateError", "Failed to execute 'postMessage' on 'BroadcastChannel': Channel is closed")
		}
		m, err := w.serializeMessage(c.Arg(0), nil)
		c.Check(err)
		org := w.origin()
		msgMu.Lock()
		var dests []*bcChannel
		for _, x := range bcRegistry[ch.key] {
			if x != ch && !x.closed && !x.w.msgDead() {
				dests = append(dests, x)
			}
		}
		msgMu.Unlock()
		if len(dests) == 0 {
			return js.Undefined
		}
		// the queued data is Go memory outside every JS heap (a busy or
		// never-returning receiver, e.g. a worker in a loop): charge it
		// to the sender's page budget until delivered, as ports do
		bp := &bcPost{}
		if n := m.bytes + int64(len(dests))*bcTaskBytes; n > 0 {
			nb := w.netBudget()
			if !nb.tryCharge(n) {
				w.consoleOut("warn", "BroadcastChannel.postMessage: the message was dropped: too much data is waiting to be received (the page's message buffer budget is exhausted).")
				return js.Undefined
			}
			bp.charge = &netCharge{b: nb, n: n}
			// tasks dropped with a closed window return the bytes too
			runtime.AddCleanup(bp, func(c *netCharge) { c.release() }, bp.charge)
		}
		bp.left.Store(int32(len(dests)))
		for _, x := range dests {
			x := x
			if x.w.frozenNow() {
				// a message to a page in the back/forward cache evicts
				// it (Chromium); it is never delivered
				x.w.bfEvict("broadcastchannel-message")
				bp.done()
				continue
			}
			msgMu.Lock()
			full := x.pending >= maxPortQueue
			if !full {
				x.pending++
			}
			msgMu.Unlock()
			if full {
				bp.done() // the receiver is not keeping up: dropped
				continue
			}
			if !x.w.tryPost("posted-message", func() {
				msgMu.Lock()
				x.pending--
				closed := x.closed
				msgMu.Unlock()
				bp.done() // deserialized into the receiver's JS heap from here on
				if !closed {
					x.w.deliverMessage(x, &message{data: m.data}, org, js.Null)
				}
			}) {
				msgMu.Lock()
				x.pending--
				msgMu.Unlock()
				bp.done()
			}
		}
		return js.Undefined
	})
	bc.Method("close", 0, func(c *Call) js.Value {
		ch := bh(c)
		msgMu.Lock()
		ch.unregisterLocked()
		bcs := w.msg.bcs
		for i, x := range bcs {
			if x == ch {
				w.msg.bcs = withoutAt(bcs, i)
				break
			}
		}
		msgMu.Unlock()
		return js.Undefined
	})
	bc.Handlers("message", "messageerror")
}
