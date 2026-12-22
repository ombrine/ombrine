package webapi

// WebSocket (RFC 6455 client, no extensions) over net + crypto/tls.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/js"
	"browser/netload"
)

const (
	wsConnecting = iota
	wsOpen
	wsClosing
	wsClosed
)

// WebSocket limits.
const (
	wsMaxMessage     = 64 << 20
	wsMaxQueued      = 256 << 20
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
	mu       sync.Mutex
	queue    []wsFrame
	queued   int
	wake     chan struct{}
	closing  bool // close frame queued
	conn     net.Conn
	cancel   context.CancelFunc
	shutdown bool
	// closeTimer aborts the connection if the server does not answer a
	// close frame in time; stopped when the connection goes away
	closeTimer *time.Timer
}

func (c *wsConn) enqueue(f wsFrame) bool {
	c.mu.Lock()
	if c.shutdown || c.closing || c.queued+len(f.payload) > wsMaxQueued {
		c.mu.Unlock()
		return false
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

func (c *wsConn) abort() {
	c.mu.Lock()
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
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func wsAcceptKey(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

func (w *Window) installWebSocket() {
	wc := w.DefineClass("WebSocket", "EventTarget", func(c *Call) js.Value {
		c.Need(1)
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(c.Str(0), base)
		if !ok {
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL '"+c.Str(0)+"' is invalid.")
		}
		switch rec.scheme {
		case "http":
			rec.scheme = "ws"
		case "https":
			rec.scheme = "wss"
		case "ws", "wss":
		default:
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL's scheme must be either 'http', 'https', 'ws', or 'wss'. '"+rec.scheme+"' is not allowed.")
		}
		if rec.hasFrag {
			c.DOMError("SyntaxError", "Failed to construct 'WebSocket': The URL contains a fragment identifier ('"+rec.frag+"'). Fragment identifiers are not allowed in WebSocket URLs.")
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
		ws := &webSocket{w: w, url: rec.String(), binaryType: "blob", origin: w.origin()}
		ws.SetJSObject(c.This.Object())
		c.This.Object().SetHost(ws)
		w.wsConnect(ws, rec, protocols)
		return js.Undefined
	}, 1)
	wc.Const("CONNECTING", 0).Const("OPEN", 1).Const("CLOSING", 2).Const("CLOSED", 3)
	wh := func(c *Call) *webSocket { return HostAs[*webSocket](c) }
	wc.Getter("url", func(c *Call) js.Value { return Str(wh(c).url) })
	wc.Getter("readyState", func(c *Call) js.Value { return Int(wh(c).state) })
	wc.Getter("bufferedAmount", func(c *Call) js.Value { return Num(float64(wh(c).buffered)) })
	wc.Getter("extensions", func(c *Call) js.Value { wh(c); return Str("") })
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
			// queue overflow: fail the connection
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
	if withError {
		w.FireEvent(ws, "error", false, false)
	}
	w.FireEventData(ws, "close", "CloseEvent", false, false, &EventData{WasClean: clean, CloseCode: code, Reason: reason})
}

func (w *Window) wsConnect(ws *webSocket, rec *urlRec, protocols []string) {
	ctx, cancel := context.WithTimeout(w.ctx, wsConnectTimeout)
	wc := &wsConn{wake: make(chan struct{}, 1), cancel: cancel}
	ws.conn = wc
	secure := rec.scheme == "wss"
	host := rec.host
	port := rec.port
	if port < 0 {
		port = 80
		if secure {
			port = 443
		}
	}
	hostname := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	addr := net.JoinHostPort(hostname, itoa(port))
	path := rec.pathString()
	if path == "" {
		path = "/"
	}
	if rec.hasQuery {
		path += "?" + rec.query
	}
	httpURL := rec.clone()
	if secure {
		httpURL.scheme = "https"
	} else {
		httpURL.scheme = "http"
	}
	hu, _ := url.Parse(httpURL.String())
	var jar http.CookieJar
	ua := netload.DefaultUserAgent
	if ld := w.host.Loader(); ld != nil {
		jar = ld.Jar
		if ld.UserAgent != "" {
			ua = ld.UserAgent
		}
	}
	if w.opts.UserAgent != "" {
		ua = w.opts.UserAgent
	}
	origin := ws.origin
	hostHeader := rec.hostPort()
	// SameSite: the handshake is a subresource request of this document,
	// so its cookie context is the document's site for cookies (the
	// top-level site, or the null site for opaque origins and cross-site
	// frames), as for fetch (netload cookie context)
	var cookieCtx netload.CookieContext
	if du := w.docURL(); du != nil {
		cookieCtx.SiteForCookies = w.siteForCookies(du)
	} else {
		cookieCtx.SiteForCookies = &url.URL{Scheme: "data", Opaque: "cross-site"}
	}

	fail := func(msg string) {
		w.Post("websocket", func() {
			w.consoleOut("error", "WebSocket connection to '"+ws.url+"' failed: "+msg)
			w.wsFinish(ws, false, 1006, "", true)
		})
	}
	go func() {
		defer cancel()
		// the socket lives no longer than its window: Window.Close cancels
		// w.ctx, which aborts the connection in any phase (the reader then
		// fails and the writer sees shutdown)
		stop := context.AfterFunc(w.ctx, wc.abort)
		defer stop()
		d := &net.Dialer{}
		raw, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			fail(err.Error())
			return
		}
		var conn net.Conn = raw
		if secure {
			tc := tls.Client(raw, &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12})
			if err := tc.HandshakeContext(ctx); err != nil {
				raw.Close()
				fail(err.Error())
				return
			}
			conn = tc
		}
		wc.mu.Lock()
		if wc.shutdown {
			wc.mu.Unlock()
			conn.Close()
			fail("closed before the connection was established")
			return
		}
		wc.conn = conn
		wc.mu.Unlock()
		if dl, ok := ctx.Deadline(); ok {
			conn.SetDeadline(dl)
		}
		var kb [16]byte
		rand.Read(kb[:])
		key := base64.StdEncoding.EncodeToString(kb[:])
		var b strings.Builder
		b.WriteString("GET " + path + " HTTP/1.1\r\n")
		b.WriteString("Host: " + hostHeader + "\r\n")
		b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
		b.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
		b.WriteString("Sec-WebSocket-Version: 13\r\n")
		b.WriteString("Origin: " + origin + "\r\n")
		b.WriteString("User-Agent: " + ua + "\r\n")
		if len(protocols) > 0 {
			b.WriteString("Sec-WebSocket-Protocol: " + strings.Join(protocols, ", ") + "\r\n")
		}
		if jar != nil && hu != nil {
			if cj, ok := jar.(*netload.CookieJar); ok {
				if h := cj.CookieHeader(hu, cookieCtx); h != "" {
					b.WriteString("Cookie: " + h + "\r\n")
				}
			} else if netload.SameSite(hu, cookieCtx.SiteForCookies) {
				// a jar without SameSite support: same-site requests only
				var parts []string
				for _, ck := range jar.Cookies(hu) {
					parts = append(parts, ck.Name+"="+ck.Value)
				}
				if len(parts) > 0 {
					b.WriteString("Cookie: " + strings.Join(parts, "; ") + "\r\n")
				}
			}
		}
		b.WriteString("\r\n")
		if _, err := io.WriteString(conn, b.String()); err != nil {
			conn.Close()
			fail(err.Error())
			return
		}
		br := bufio.NewReaderSize(conn, 64<<10)
		req, _ := http.NewRequest("GET", hu.String(), nil)
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			conn.Close()
			fail(err.Error())
			return
		}
		if resp.StatusCode != 101 || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
			!headerHasToken(resp.Header, "Connection", "upgrade") || resp.Header.Get("Sec-WebSocket-Accept") != wsAcceptKey(key) {
			conn.Close()
			fail("Error during WebSocket handshake: Unexpected response code: " + itoa(resp.StatusCode))
			return
		}
		proto := resp.Header.Get("Sec-WebSocket-Protocol")
		if proto != "" && !containsStr(protocols, proto) {
			conn.Close()
			fail("Error during WebSocket handshake: Sent non-empty 'Sec-WebSocket-Protocol' header but no response was received")
			return
		}
		if resp.Header.Get("Sec-WebSocket-Extensions") != "" {
			conn.Close()
			fail("Error during WebSocket handshake: unexpected extensions")
			return
		}
		if jar != nil && hu != nil {
			if cks := resp.Cookies(); len(cks) > 0 {
				if cj, ok := jar.(*netload.CookieJar); ok {
					cj.SetCookiesFromResponse(hu, cks, cookieCtx)
				} else if netload.SameSite(hu, cookieCtx.SiteForCookies) {
					jar.SetCookies(hu, cks)
				}
			}
		}
		conn.SetDeadline(time.Time{})
		w.Post("websocket", func() {
			if ws.state != wsConnecting {
				wc.abort()
				w.wsFinish(ws, false, 1006, "", false)
				return
			}
			ws.state = wsOpen
			ws.protocol = proto
			w.FireEvent(ws, "open", false, false)
		})
		go w.wsWriter(ws, wc, conn)
		w.wsReader(ws, wc, conn, br)
	}()
}

func headerHasToken(h http.Header, name, tok string) bool {
	for _, v := range h.Values(name) {
		for _, p := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), tok) {
				return true
			}
		}
	}
	return false
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (w *Window) wsWriter(ws *webSocket, wc *wsConn, conn net.Conn) {
	for {
		wc.mu.Lock()
		if wc.shutdown {
			wc.mu.Unlock()
			return
		}
		q := wc.queue
		wc.queue = nil
		wc.queued = 0
		wc.mu.Unlock()
		if len(q) == 0 {
			<-wc.wake
			continue
		}
		for _, f := range q {
			if err := writeWSFrame(conn, f.op, f.payload); err != nil {
				wc.abort()
				return
			}
			n := int64(len(f.payload))
			if f.op == 1 || f.op == 2 {
				w.Post("websocket", func() { ws.buffered -= n })
			}
		}
	}
}

func writeWSFrame(conn net.Conn, op byte, payload []byte) error {
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|op)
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
	buf := make([]byte, len(hdr)+n)
	copy(buf, hdr)
	for i, c := range payload {
		buf[len(hdr)+i] = c ^ mask[i&3]
	}
	conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := conn.Write(buf)
	return err
}

var errWSProtocol = errors.New("websocket protocol error")

func (w *Window) wsReader(ws *webSocket, wc *wsConn, conn net.Conn, br *bufio.Reader) {
	defer wc.abort()
	var msg []byte
	msgOp := byte(0)
	closeConn := func(clean bool, code int, reason string, withError bool) {
		wc.abort()
		w.Post("websocket", func() { w.wsFinish(ws, clean, code, reason, withError) })
	}
	failProto := func(code int) {
		payload := make([]byte, 2)
		binary.BigEndian.PutUint16(payload, uint16(code))
		writeWSFrame(conn, 8, payload)
		closeConn(false, 1006, "", true)
	}
	for {
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			closeConn(false, 1006, "", false)
			return
		}
		fin := h[0]&0x80 != 0
		if h[0]&0x70 != 0 {
			failProto(1002)
			return
		}
		op := h[0] & 0x0f
		if h[1]&0x80 != 0 { // server frames must not be masked
			failProto(1002)
			return
		}
		n := uint64(h[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				closeConn(false, 1006, "", false)
				return
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				closeConn(false, 1006, "", false)
				return
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if op >= 8 && (n > 125 || !fin) {
			failProto(1002)
			return
		}
		if n > wsMaxMessage || uint64(len(msg))+n > wsMaxMessage {
			failProto(1009)
			return
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(br, payload); err != nil {
			closeConn(false, 1006, "", false)
			return
		}
		switch op {
		case 0, 1, 2:
			if op == 0 && msgOp == 0 || op != 0 && msgOp != 0 {
				failProto(1002)
				return
			}
			if op != 0 {
				msgOp = op
			}
			msg = append(msg, payload...)
			if !fin {
				continue
			}
			data, typ := msg, msgOp
			msg, msgOp = nil, 0
			if typ == 1 && !utf8.Valid(data) {
				failProto(1007)
				return
			}
			w.Post("websocket", func() {
				if ws.state != wsOpen {
					return
				}
				var v js.Value
				if typ == 1 {
					v = Str(string(data))
				} else if ws.binaryType == "arraybuffer" {
					// data is this message's own buffer: no copy
					v = w.rt.NewArrayBuffer(data).Value()
				} else {
					v = w.newBlob(&blobData{data: data})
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
				writeWSFrame(conn, 8, echo)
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

func (c *wsConn) enqueuePong(p []byte) {
	c.mu.Lock()
	if c.shutdown {
		c.mu.Unlock()
		return
	}
	c.queue = append(c.queue, wsFrame{op: 10, payload: p})
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func wsOrigin(u string) string {
	if rec, ok := parseURL(u, nil); ok {
		return rec.origin()
	}
	return ""
}
