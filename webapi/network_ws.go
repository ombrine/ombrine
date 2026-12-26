package webapi

// WebSocket (RFC 6455 client, RFC 7692 permessage-deflate) over
// connections dialed by netload (Loader.DialWebSocket: network policy,
// proxy, handshake).

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"browser/internal/csp"
	"browser/js"
	"browser/netload"
)

const (
	wsConnecting = iota
	wsOpen
	wsClosing
	wsClosed
)

// WebSocket limits (see also netbudget.go: connection counts and the
// page's byte budget, which undelivered messages and queued sends are
// charged to).
const (
	wsMaxMessage     = 64 << 20  // incoming message (close 1009 beyond)
	wsMaxQueued      = 128 << 20 // bufferedAmount not yet written: the socket fails beyond
	wsMaxPending     = 16 << 20  // undelivered incoming bytes: reading pauses beyond
	wsMaxPendingMsgs = 256       // undelivered incoming messages: reading pauses beyond
	wsReadChunk      = 64 << 10  // payload read granularity (buffers grow with received data)
	wsWriteChunk     = 32 << 10  // masking buffer of an outgoing frame
	wsBudgetWait     = 30 * time.Second
	wsConnectTimeout = 30 * time.Second
	wsCloseTimeout   = 5 * time.Second
)

type webSocket struct {
	Target
	w          *Window
	url        string
	origin     string
	state      int
	protocol   string
	extensions string
	binaryType string
	buffered   int64
	closed     bool // close event fired
	conn       *wsConn
}

// wsFrame is an outgoing frame.
type wsFrame struct {
	op      byte
	payload []byte
}

// wsConn is the goroutine side of a WebSocket. Only its own methods and
// goroutines touch it, apart from enqueue/abort (mutex-protected).
type wsConn struct {
	mu     sync.Mutex
	queue  []wsFrame
	queued int // payload bytes of queued data and close frames not yet written
	// wmu serializes frame writes: the writer goroutine sends data frames,
	// the reader answers close frames and protocol errors
	wmu       sync.Mutex
	closeSent bool // a close frame was written (wmu): nothing may follow it
	wake      chan struct{}
	closing   bool // close frame queued
	conn      net.Conn
	cancel    context.CancelFunc
	shutdown  bool
	stopped   chan struct{} // closed by abort
	// closeTimer aborts the connection if the server does not answer a
	// close frame in time; stopped when the connection goes away
	closeTimer *time.Timer

	nb       *netBudget // the page's budget (captured on the event loop)
	sendHeld int64      // bytes of queued sends charged to nb
	// incoming messages posted to the event loop but not yet delivered
	pendBytes int64
	pendMsgs  int
	drained   chan struct{} // closed and replaced on each delivery
}

// wsSendLimit is wsMaxQueued (tests lower it).
var wsSendLimit = func() *atomic.Int64 { var v atomic.Int64; v.Store(wsMaxQueued); return &v }()

func newWSConn(nb *netBudget, cancel context.CancelFunc) *wsConn {
	return &wsConn{wake: make(chan struct{}, 1), cancel: cancel, stopped: make(chan struct{}),
		nb: nb, drained: make(chan struct{})}
}

func (c *wsConn) enqueue(f wsFrame) bool {
	c.mu.Lock()
	if c.shutdown || c.closing || int64(c.queued+len(f.payload)) > wsSendLimit.Load() {
		c.mu.Unlock()
		return false
	}
	if n := int64(len(f.payload)); f.op != 8 && n > 0 {
		// queued sends are page memory too
		if !c.nb.tryCharge(n) {
			c.mu.Unlock()
			return false
		}
		c.sendHeld += n
	}
	if f.op == 8 {
		c.closing = true
	}
	c.queue = append(c.queue, f)
	c.queued += len(f.payload)
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}

// releaseSend returns up to n charged send bytes to the budget.
func (c *wsConn) releaseSend(n int64) {
	c.mu.Lock()
	n = min(n, c.sendHeld)
	c.sendHeld -= n
	c.mu.Unlock()
	c.nb.uncharge(n)
}

// delivered records that an incoming message of n bytes reached script
// (event loop), letting a paused reader continue.
func (c *wsConn) delivered(n int64) {
	c.mu.Lock()
	c.pendBytes -= n
	c.pendMsgs--
	close(c.drained)
	c.drained = make(chan struct{})
	c.mu.Unlock()
}

// waitDrained blocks while too many incoming messages are undelivered
// (backpressure: the socket is not read, so TCP flow control slows the
// server down). It returns false once the connection is aborted.
func (c *wsConn) waitDrained() bool {
	for {
		c.mu.Lock()
		if c.shutdown {
			c.mu.Unlock()
			return false
		}
		if c.pendBytes <= wsMaxPending && c.pendMsgs < wsMaxPendingMsgs {
			c.mu.Unlock()
			return true
		}
		ch := c.drained
		c.mu.Unlock()
		select {
		case <-ch:
		case <-c.stopped:
			return false
		}
	}
}

func (c *wsConn) abort() {
	c.mu.Lock()
	if !c.shutdown {
		close(c.stopped)
	}
	c.shutdown = true
	conn := c.conn
	if c.closeTimer != nil {
		c.closeTimer.Stop()
		c.closeTimer = nil
	}
	c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	if conn != nil {
		conn.Close()
	}
	c.releaseSend(math.MaxInt64)
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (w *Window) installWebSocket() {
	wc := w.DefineClass("WebSocket", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(c.Str(0), base)
		if !ok {
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL '"+c.Str(0)+"' is invalid.")
		}
		switch rec.Scheme {
		case "http":
			rec.Scheme = "ws"
		case "https":
			rec.Scheme = "wss"
		case "ws", "wss":
		default:
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL's scheme must be either 'http', 'https', 'ws', or 'wss'. '"+rec.Scheme+"' is not allowed.")
		}
		if rec.HasFragment {
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL contains a fragment identifier ('"+rec.Fragment+"'). Fragment identifiers are not allowed in WebSocket URLs.")
		}
		var protocols []string
		if c.Has(1) {
			pv := c.Arg(1)
			if pv.IsObject() {
				for _, p := range c.Sequence(pv) {
					protocols = append(protocols, w.toStr(p))
				}
			} else {
				protocols = []string{w.toStr(pv)}
			}
		}
		seen := map[string]bool{}
		for _, p := range protocols {
			if !isToken(p) || seen[strings.ToLower(p)] {
				c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The subprotocol '"+p+"' is invalid.")
			}
			seen[strings.ToLower(p)] = true
		}
		// CSP upgrade-insecure-requests: ws: becomes wss: before the
		// Mixed Content check, and the url attribute shows it (Chromium)
		if rec.Scheme == "ws" && w.CSPList().UpgradeInsecureRequests() {
			if r2, ok := parseURL("wss"+strings.TrimPrefix(rec.String(), "ws"), nil); ok {
				rec = r2
			}
		}
		// Mixed Content and HSTS (the host's WebSocketURLHost hook, or
		// webapi's own check): ws: from an https context throws, as in
		// Chrome; HSTS hosts are connected to over wss:
		target, err := w.wsTargetURL(rec)
		if err != nil {
			c.DOMError("SecurityError", "Failed to construct 'WebSocket': An insecure WebSocket connection may not be initiated from a page loaded over HTTPS.")
		}
		ws := &webSocket{w: w, url: rec.String(), binaryType: "blob", origin: w.origin()}
		ws.SetJSObject(c.This.Object())
		c.This.Object().SetHost(ws)
		if cu, err := netload.ParseURL(rec.String()); err == nil && !w.cspAllowsRequest(csp.ConnectSrc, cu) {
			// blocked by connect-src: no exception; readyState is CLOSED
			// at once and only an error event follows (no close event),
			// as in Chromium
			ws.state, ws.closed = wsClosed, true
			w.Post("networking", func() { w.FireEvent(ws, "error", false, false) })
			return js.Undefined
		}
		w.bf.sockets++ // until wsFinish (back/forward cache blocker)
		w.wsConnect(ws, target, protocols)
		return js.Undefined
	}, 1)
	wc.Const("CONNECTING", 0).Const("OPEN", 1).Const("CLOSING", 2).Const("CLOSED", 3)
	wh := func(c *Call) *webSocket { return HostAs[*webSocket](c) }
	wc.Getter("url", func(c *Call) js.Value { return Str(wh(c).url) })
	wc.Getter("readyState", func(c *Call) js.Value { return Int(wh(c).state) })
	wc.Getter("bufferedAmount", func(c *Call) js.Value { return Num(float64(wh(c).buffered)) })
	wc.Getter("extensions", func(c *Call) js.Value { return Str(wh(c).extensions) })
	wc.Getter("protocol", func(c *Call) js.Value { return Str(wh(c).protocol) })
	wc.Prop("binaryType", func(c *Call) js.Value { return Str(wh(c).binaryType) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "blob" || s == "arraybuffer" {
			wh(c).binaryType = s
		}
	})
	wc.Handlers("open", "message", "error", "close")
	wc.Method("send", 1, func(c *Call) js.Value {
		ws := wh(c)
		c.Need(1)
		if ws.state == wsConnecting {
			c.DOMError("InvalidStateError", "Failed to execute 'send' on 'WebSocket': Still in CONNECTING state.")
		}
		v := c.Arg(0)
		var f wsFrame
		if b, ok := blobOf(v); ok {
			f = wsFrame{op: 2, payload: b.data}
		} else if b, ok, err := w.BytesOf(v); ok {
			c.Check(err)
			f = wsFrame{op: 2, payload: b}
		} else {
			f = wsFrame{op: 1, payload: []byte(c.Str(0))}
		}
		ws.buffered += int64(len(f.payload))
		if ws.state != wsOpen {
			return js.Undefined
		}
		if !ws.conn.enqueue(f) {
			// bufferedAmount over its limit (or the page's network
			// budget): fail the connection; later sends only count
			ws.state = wsClosing
			w.consoleOut("error", "WebSocket connection to '"+ws.url+"' failed: send queue overflow (bufferedAmount "+itoa(int(ws.buffered))+")")
			ws.conn.abort()
		}
		return js.Undefined
	})
	wc.Method("close", 0, func(c *Call) js.Value {
		ws := wh(c)
		code := -1
		if c.Has(0) {
			code = int(c.Num(0))
			if code != 1000 && (code < 3000 || code > 4999) {
				c.DOMError("InvalidAccessError", "Failed to execute 'close' on 'WebSocket': The close code must be either 1000, or between 3000 and 4999.")
			}
		}
		reason := c.StrOr(1, "")
		if len(reason) > 123 {
			c.DOMError("SyntaxError", "Failed to execute 'close' on 'WebSocket': The close reason must not be greater than 123 UTF-8 bytes.")
		}
		switch ws.state {
		case wsClosing, wsClosed:
			return js.Undefined
		case wsConnecting:
			ws.state = wsClosing
			ws.conn.abort()
			return js.Undefined
		}
		ws.state = wsClosing
		var payload []byte
		if code >= 0 {
			payload = make([]byte, 2, 2+len(reason))
			binary.BigEndian.PutUint16(payload, uint16(code))
			payload = append(payload, reason...)
		}
		ws.conn.enqueue(wsFrame{op: 8, payload: payload})
		conn := ws.conn
		conn.mu.Lock()
		if !conn.shutdown && conn.closeTimer == nil {
			conn.closeTimer = time.AfterFunc(wsCloseTimeout, conn.abort)
		}
		conn.mu.Unlock()
		return js.Undefined
	})
}

// wsFinish fires the close event (once).
func (w *Window) wsFinish(ws *webSocket, clean bool, code int, reason string, withError bool) {
	if ws.closed {
		return
	}
	ws.closed = true
	ws.state = wsClosed
	w.bf.sockets--
	if withError {
		w.FireEvent(ws, "error", false, false)
	}
	w.FireEventData(ws, "close", "CloseEvent", false, false, &EventData{WasClean: clean, CloseCode: code, Reason: reason})
}

// wsTargetURL applies the WebSocket network policy to rec and returns
// the record to connect to: the host's WebSocketURLHost hook when it has
// one (the engine: Mixed Content with a console warning, HSTS), else the
// same rules applied here with the loader's HSTS store.
func (w *Window) wsTargetURL(rec *urlRec) (*urlRec, error) {
	u, err := netload.ParseURL(rec.String())
	if err != nil {
		return nil, err
	}
	var out *url.URL
	if h, ok := w.host.(WebSocketURLHost); ok {
		out, err = h.WebSocketURL(u)
	} else {
		out, err = wsPolicy(w.host.Loader(), w.docURL(), w.topDocURL(), u)
		if err != nil {
			w.consoleOut("warn", "Mixed Content: The page at '"+wsRedact(w.docURL())+
				"' was loaded over HTTPS, but attempted to connect to the insecure WebSocket endpoint '"+
				redactForConsole(u)+"'. This request has been blocked; this endpoint must be available over WSS.")
		}
	}
	if err != nil {
		return nil, err
	}
	if out == nil || out.String() == u.String() {
		return rec, nil
	}
	r2, ok := parseURL(out.String(), nil)
	if !ok || (r2.Scheme != "ws" && r2.Scheme != "wss") {
		return nil, errors.New("invalid WebSocket URL from the host")
	}
	return r2, nil
}

// wsRedact is redactForConsole for a URL that may be nil.
func wsRedact(u *url.URL) string {
	if u == nil {
		return ""
	}
	return redactForConsole(u)
}

// wsPolicy is the WebSocket Mixed Content and HSTS policy for a context
// whose URL is initiator inside the top-level document topLevel: a ws:
// URL fails with netload.ErrMixedContent from an https context
// (loopback excepted); ws: URLs of HSTS hosts become wss:. Goroutine-safe
// (workers call it through their host).
func wsPolicy(ld *netload.Loader, initiator, topLevel *url.URL, u *url.URL) (*url.URL, error) {
	if ld == nil || !ld.AllowMixedContent {
		req := netload.Request{URL: u, Dest: netload.DestEmpty, Initiator: initiator, TopLevel: topLevel}
		if netload.MixedContentPolicy(&req, u) == netload.MixedContentBlock {
			return nil, fmt.Errorf("%w: %s", netload.ErrMixedContent, u.Redacted())
		}
	}
	if ld != nil && ld.HSTS != nil {
		if up, ok := ld.HSTS.Upgrade(u); ok {
			return up, nil
		}
	}
	return u, nil
}

func (w *Window) wsConnect(ws *webSocket, rec *urlRec, protocols []string) {
	ctx, cancel := context.WithTimeout(w.ctx, wsConnectTimeout)
	nb := w.netBudget()
	wc := newWSConn(nb, cancel)
	ws.conn = wc
	if !w.freezeGate() { // a worker of a page in the back/forward cache, terminated meanwhile
		cancel()
		wc.abort()
		return
	}
	ld := w.host.Loader()
	if ld == nil {
		ld = &netload.Loader{} // usable zero value: no cookies, no HSTS
	}
	ua := ld.UserAgent
	if w.opts.UserAgent != "" {
		ua = w.opts.UserAgent
	}
	target, err := netload.ParseURL(rec.String())
	hostHeader := rec.HostPort()
	// SameSite: the handshake is a subresource request of this document,
	// so its cookie context is the document's site for cookies (the
	// top-level site, or the null site for opaque origins and cross-site
	// frames), as for fetch (netload cookie context)
	var site *url.URL
	if du := w.docURL(); du != nil {
		site = w.siteForCookies(du)
	} else {
		site = &url.URL{Scheme: "data", Opaque: "cross-site"}
	}
	wr := netload.WebSocketRequest{URL: target, Initiator: w.docURL(), TopLevel: w.topDocURL(), InitiatorAddressSpace: w.addrSpace(),
		Origin: ws.origin, Protocols: protocols, SiteForCookies: site, UserAgent: ua}

	fail := func(msg string) {
		w.Post("websocket", func() {
			w.consoleOut("error", "WebSocket connection to '"+ws.url+"' failed: "+msg)
			w.wsFinish(ws, false, 1006, "", true)
		})
	}
	if err != nil {
		cancel()
		wc.abort()
		fail(err.Error())
		return
	}
	hostKey := netHostKey(&url.URL{Scheme: rec.Scheme, Host: hostHeader})
	if !nb.wsAcquire(hostKey) {
		cancel()
		wc.abort()
		fail(fmt.Sprintf("%s (at most %d WebSockets per page, %d per host)", errWSLimit, wsMaxPerPage, wsMaxPerHost))
		return
	}
	go func() {
		defer nb.wsRelease(hostKey)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				wc.abort()
				fail(fmt.Sprintf("internal error: %v", r))
			}
		}()
		// the socket lives no longer than its window: Window.Close cancels
		// w.ctx, which aborts the connection in any phase (the reader then
		// fails and the writer sees shutdown)
		stop := context.AfterFunc(w.ctx, wc.abort)
		defer stop()
		// netload dials with the page's network policy: Mixed Content,
		// HSTS, bad ports, local network access on the connected IP, the
		// proxy, and a bounded handshake (netload/websocket.go)
		wsc, err := ld.DialWebSocket(ctx, wr)
		if err != nil {
			fail(strings.TrimPrefix(err.Error(), "netload: "))
			return
		}
		conn := wsc.Conn
		wc.mu.Lock()
		if wc.shutdown {
			wc.mu.Unlock()
			conn.Close()
			fail("closed before the connection was established")
			return
		}
		wc.conn = conn
		wc.mu.Unlock()
		proto := wsc.Protocol
		exts := wsc.Extensions
		defl := wsc.Deflate
		w.Post("websocket", func() {
			if ws.state != wsConnecting {
				wc.abort()
				w.wsFinish(ws, false, 1006, "", false)
				return
			}
			ws.state = wsOpen
			ws.protocol = proto
			ws.extensions = exts
			w.FireEvent(ws, "open", false, false)
		})
		go func() {
			defer func() {
				if r := recover(); r != nil {
					wc.abort()
				}
			}()
			w.wsWriter(ws, wc, conn, defl)
		}()
		w.wsReader(ws, wc, conn, wsc.Reader, defl)
	}()
}

func (w *Window) wsWriter(ws *webSocket, wc *wsConn, conn net.Conn, defl netload.WebSocketDeflate) {
	var def *wsDeflater
	if defl.Enabled {
		def = newWSDeflater(defl)
	}
	for {
		wc.mu.Lock()
		if wc.shutdown {
			wc.mu.Unlock()
			return
		}
		q := wc.queue
		wc.queue = nil
		wc.mu.Unlock()
		if len(q) == 0 {
			<-wc.wake
			continue
		}
		for _, f := range q {
			wire := f.payload
			rsv1 := false
			if def != nil && (f.op == 1 || f.op == 2) {
				comp, err := def.compress(wire)
				if err != nil {
					wc.abort()
					return
				}
				wire, rsv1 = comp, true
			}
			err := wc.writeFrame(conn, f.op, rsv1, wire)
			if rsv1 {
				// Release oversized compression scratch as soon as the
				// frame is written so idle sockets never pin large sends.
				def.trimScratch()
			}
			if err != nil {
				wc.abort()
				return
			}
			n := int64(len(f.payload))
			if f.op != 10 { // pongs are not counted (enqueuePong)
				// the bytes leave the send queue only once written, so
				// that enqueue keeps bounding them while a write blocks
				wc.mu.Lock()
				wc.queued -= len(f.payload)
				wc.mu.Unlock()
			}
			if f.op == 1 || f.op == 2 {
				wc.releaseSend(n)
				w.Post("websocket", func() { ws.buffered -= n })
			}
		}
	}
}

var errWSCloseSent = errors.New("websocket: close frame already sent")

// writeFrame writes one frame (writer and reader goroutines). Nothing is
// written after a close frame (RFC 6455 5.5.1).
func (c *wsConn) writeFrame(conn net.Conn, op byte, rsv1 bool, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closeSent {
		return errWSCloseSent
	}
	if op == 8 {
		c.closeSent = true
	}
	return writeWSFrame(conn, op, rsv1, payload)
}

// writeWSFrame writes a masked client frame. The payload is masked in
// chunks of wsWriteChunk, so a big message is not copied whole.
func writeWSFrame(conn net.Conn, op byte, rsv1 bool, payload []byte) error {
	hdr := make([]byte, 0, 14)
	b0 := byte(0x80) | op
	if rsv1 {
		b0 |= 0x40
	}
	hdr = append(hdr, b0)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 1<<16:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	var mask [4]byte
	rand.Read(mask[:])
	hdr = append(hdr, mask[:]...)
	conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	buf := make([]byte, 0, len(hdr)+min(n, wsWriteChunk))
	buf = append(buf, hdr...)
	for off := 0; ; {
		k := min(n-off, wsWriteChunk)
		for i, c := range payload[off : off+k] {
			buf = append(buf, c^mask[(off+i)&3])
		}
		if _, err := conn.Write(buf); err != nil {
			return err
		}
		off += k
		if off >= n {
			return nil
		}
		buf = buf[:0]
	}
}

var errWSProtocol = errors.New("websocket protocol error")

func (w *Window) wsReader(ws *webSocket, wc *wsConn, conn net.Conn, br *bufio.Reader, defl netload.WebSocketDeflate) {
	defer wc.abort()
	var msg []byte
	var msgCharged int64 // bytes of msg charged to the page budget
	defer func() { wc.nb.uncharge(msgCharged) }()
	msgOp := byte(0)
	msgCompressed := false
	emptyFrames := 0
	var inf *wsInflater
	if defl.Enabled {
		inf = newWSInflater(defl)
	}
	closeConn := func(clean bool, code int, reason string, withError bool) {
		wc.abort()
		w.Post("websocket", func() { w.wsFinish(ws, clean, code, reason, withError) })
	}
	failProto := func(code int) {
		payload := make([]byte, 2)
		binary.BigEndian.PutUint16(payload, uint16(code))
		wc.writeFrame(conn, 8, false, payload)
		closeConn(false, 1006, "", true)
	}
	for {
		// backpressure: stop reading while script has not taken the
		// messages already received
		if !wc.waitDrained() {
			closeConn(false, 1006, "", false)
			return
		}
		fin, rsv1, op, n, protoErr, ioErr := readWSFrameHeader(br, defl.Enabled, wsMaxMessage)
		if ioErr != nil {
			closeConn(false, 1006, "", false)
			return
		}
		if protoErr != 0 {
			failProto(protoErr)
			return
		}
		if op < 8 && uint64(len(msg))+n > wsMaxMessage {
			failProto(1009)
			return
		}
		var payload []byte
		if op >= 8 {
			payload = make([]byte, n) // at most 125 bytes
			if _, err := io.ReadFull(br, payload); err != nil {
				closeConn(false, 1006, "", false)
				return
			}
		} else {
			if op == 0 && msgOp == 0 || op != 0 && msgOp != 0 {
				failProto(1002)
				return
			}
			if op == 0 && !fin && n == 0 {
				emptyFrames++
				if emptyFrames > wsMaxEmptyFrames {
					failProto(1002)
					return
				}
			}
			// read the data in chunks: the buffer grows with the bytes that
			// arrive (not with the length the server announces), and each
			// chunk is charged to the page's budget first
			for left := int64(n); left > 0; {
				k := min(left, wsReadChunk)
				if !wc.nb.waitCharge(k, wsBudgetWait, wc.stopped) {
					wc.mu.Lock()
					aborted := wc.shutdown
					wc.mu.Unlock()
					if aborted {
						closeConn(false, 1006, "", false)
					} else {
						failProto(1009) // the page's network memory is exhausted
					}
					return
				}
				msgCharged += k
				off := len(msg)
				msg = slices.Grow(msg, int(k))[:off+int(k)]
				if _, err := io.ReadFull(br, msg[off:]); err != nil {
					closeConn(false, 1006, "", false)
					return
				}
				left -= k
			}
		}
		switch op {
		case 0, 1, 2:
			if op != 0 {
				msgOp = op
				msgCompressed = rsv1
			}
			if !fin {
				continue
			}
			data, typ, compressed := msg, msgOp, msgCompressed
			msg, msgOp, msgCompressed, emptyFrames = nil, 0, false, 0
			if compressed {
				compCharged := msgCharged
				out, _, err := inf.inflate(data, func(k int64) bool {
					select {
					case <-wc.stopped:
						return false
					default:
					}
					if !wc.nb.waitCharge(k, wsBudgetWait, wc.stopped) {
						return false
					}
					msgCharged += k
					return true
				})
				// Release the compressed buffer charge as soon as inflation ends.
				data = nil
				wc.nb.uncharge(compCharged)
				msgCharged -= compCharged
				if err != nil {
					switch {
					case errors.Is(err, errWSDeflateTooLarge), errors.Is(err, errWSDeflateBomb):
						failProto(1009)
					case errors.Is(err, errWSDeflateBudget):
						wc.mu.Lock()
						aborted := wc.shutdown
						wc.mu.Unlock()
						if aborted {
							closeConn(false, 1006, "", false)
						} else {
							failProto(1009)
						}
					default:
						failProto(1007)
					}
					return
				}
				data = out
			}
			if typ == 1 && !utf8.Valid(data) {
				failProto(1007)
				return
			}
			// the charge follows the message's bytes: released when
			// script has received it, or when the bytes are garbage (a
			// task dropped because the window closed)
			wc.nb.uncharge(msgCharged)
			msgCharged = 0
			charge, _ := wc.nb.chargeBuf(data, true)
			size := int64(len(data))
			wc.mu.Lock()
			wc.pendBytes += size
			wc.pendMsgs++
			wc.mu.Unlock()
			w.Post("websocket", func() {
				defer wc.delivered(size)
				keep := false // a Blob holds the bytes: they stay charged
				defer func() {
					if !keep {
						charge.release()
					}
				}()
				if ws.state != wsOpen {
					return
				}
				var v js.Value
				if typ == 1 {
					v = Str(string(data))
				} else if ws.binaryType == "arraybuffer" {
					// data is this message's own buffer: no copy (the JS
					// heap accounts for it from now on)
					v = w.rt.NewArrayBuffer(data).Value()
				} else {
					// the Blob keeps data outside the JS heap: the charge
					// lasts until the bytes are garbage (chargeBuf's
					// cleanup), as for fetch().then(r => r.blob())
					v = w.newBlob(&blobData{data: data})
					keep = true
				}
				w.FireEventData(ws, "message", "MessageEvent", false, false, &EventData{Origin: wsOrigin(ws.url), Values: map[string]js.Value{"data": v, "source": js.Null, "ports": w.NewArray()}})
			})
		case 8:
			code, reason := 1005, ""
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload))
				reason = netload.DecodeUTF8(payload[2:])
			} else if len(payload) == 1 {
				failProto(1002)
				return
			}
			// echo the close frame unless we initiated
			wc.mu.Lock()
			initiated := wc.closing
			wc.mu.Unlock()
			if !initiated {
				echo := []byte(nil)
				if len(payload) >= 2 {
					echo = payload[:2]
				}
				wc.writeFrame(conn, 8, false, echo)
			}
			closeConn(true, code, reason, false)
			return
		case 9:
			wc.enqueuePong(payload)
		case 10:
		default:
			failProto(1002)
			return
		}
	}
}

// enqueuePong answers a ping. A pong still queued is replaced (RFC 6455
// 5.5.3 allows answering only the most recent ping), so a ping flood
// cannot grow the queue.
func (c *wsConn) enqueuePong(p []byte) {
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	replaced := false
	for i := range c.queue {
		if c.queue[i].op == 10 {
			c.queue[i].payload = p
			replaced = true
			break
		}
	}
	if !replaced {
		c.queue = append(c.queue, wsFrame{op: 10, payload: p})
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func wsOrigin(u string) string {
	if rec, ok := parseURL(u, nil); ok {
		return rec.Origin()
	}
	return ""
}
