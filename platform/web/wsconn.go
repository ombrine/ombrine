//go:build js && wasm

package web

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall/js"
	"time"
)

// Proxy is a WebSocket-to-TCP relay (cmd/wsproxy): DialContext opens a
// WebSocket to URL asking it for host:port; the bytes of the TCP stream
// travel as binary messages. TLS, HTTP and everything above run in the
// wasm module, so the relay sees only ciphertext for https.
type Proxy struct {
	// URL is the relay's WebSocket endpoint (ws:// or wss://, path
	// included, e.g. "ws://localhost:8090/dial").
	URL string
	// Token authenticates to the relay (sent as a subprotocol, not in
	// the URL).
	Token string
}

// maxQueued bounds the bytes received and not yet read on one connection
// (the relay is trusted to pace itself; beyond this the connection
// fails rather than grow without bound).
const maxQueued = 64 << 20

// maxBuffered is how many bytes may wait in the WebSocket's send buffer
// before Write waits.
const maxBuffered = 1 << 20

// ProxyFromPage reads the relay settings of the hosting page:
// globalThis.browserGo = {proxy: "ws://...", token: "..."}. ok is false
// when no relay is configured.
func ProxyFromPage() (p *Proxy, ok bool) {
	cfg := js.Global().Get("browserGo")
	if !cfg.Truthy() {
		return nil, false
	}
	u := cfg.Get("proxy")
	if u.Type() != js.TypeString || u.String() == "" {
		return nil, false
	}
	p = &Proxy{URL: u.String()}
	if t := cfg.Get("token"); t.Type() == js.TypeString {
		p.Token = t.String()
	}
	return p, true
}

// DialContext connects to addr ("host:port", tcp only) through the relay.
func (p *Proxy) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("web: only tcp is relayed")}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("web: bad port")}
	}
	u, err := validateRelayURL(p.URL, pageProtocol(), host)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: wsAddr(addr), Err: err}
	}
	q := u.Query()
	q.Set("host", host)
	q.Set("port", port)
	u.RawQuery = q.Encode()
	c := &wsConn{host: host, remote: wsAddr(addr), local: wsAddr("wasm"), wake: make(chan struct{}, 1), opened: make(chan struct{})}
	ws, err := openWebSocket(u.String(), p.Token, host)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: c.remote, Err: err}
	}
	ws.Set("binaryType", "arraybuffer")
	c.ws = ws
	c.handlers()
	select {
	case <-c.opened:
	case <-ctx.Done():
		c.Close()
		return nil, &net.OpError{Op: "dial", Net: network, Addr: c.remote, Err: ctx.Err()}
	}
	c.mu.Lock()
	err = c.err
	c.mu.Unlock()
	if err != nil {
		c.Close()
		return nil, &net.OpError{Op: "dial", Net: network, Addr: c.remote, Err: err}
	}
	return c, nil
}

type wsAddr string

func pageProtocol() string {
	loc := js.Global().Get("location")
	if !loc.Truthy() {
		return ""
	}
	p := loc.Get("protocol")
	if p.Type() != js.TypeString {
		return ""
	}
	return p.String()
}

// openWebSocket calls new WebSocket(...) and turns any JS exception (such as
// SecurityError or SyntaxError) into a RelayError so the module does not exit.
func openWebSocket(rawURL, token, host string) (ws js.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			msg := "WebSocket failed to open"
			if e, ok := r.(error); ok && e.Error() != "" {
				msg = e.Error()
			}
			err = &RelayError{Code: 0, Reason: "relay: " + cleanReason(msg), Host: host}
		}
	}()
	if token != "" {
		return js.Global().Get("WebSocket").New(rawURL, "bgo."+token), nil
	}
	return js.Global().Get("WebSocket").New(rawURL), nil
}

func (a wsAddr) Network() string { return "ws-relay" }
func (a wsAddr) String() string  { return string(a) }

// wsConn is a net.Conn over a browser WebSocket.
type wsConn struct {
	ws            js.Value
	host          string
	remote, local net.Addr
	funcs         []js.Func

	mu       sync.Mutex
	queue    [][]byte
	queued   int
	eof      bool  // the relay closed the stream
	err      error // a failure (relay status, overflow)
	closed   bool
	isOpen   bool          // the relay reported "ok" (relaystatus.go)
	opened   chan struct{} // closed when open or failed
	wake     chan struct{} // data or state change
	rdl, wdl time.Time
}

func (c *wsConn) handlers() {
	on := func(typ string, fn func(e js.Value)) {
		f := js.FuncOf(func(_ js.Value, a []js.Value) any {
			if len(a) > 0 {
				fn(a[0])
			}
			return nil
		})
		c.ws.Set("on"+typ, f)
		c.funcs = append(c.funcs, f)
	}
	// the WebSocket's open event only means the relay took the request:
	// the connection is up when its status message says so
	on("message", func(e js.Value) {
		d := e.Get("data")
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed || c.err != nil {
			return
		}
		if !c.isOpen {
			var err error
			if d.Type() != js.TypeString {
				err = closeError(0, "relay: data before the status message", c.host)
			} else if ok, serr := parseStatus(cleanReason(d.String()), c.host); ok {
				c.isOpen = true
			} else {
				err = serr
			}
			if err != nil {
				c.err = err
				c.ws.Call("close")
			}
			close(c.opened)
			c.signal()
			return
		}
		if d.Type() == js.TypeString { // the stream is binary only
			return
		}
		arr := js.Global().Get("Uint8Array").New(d)
		n := arr.Get("length").Int()
		if c.queued+n > maxQueued {
			c.err = errors.New("web: relay receive buffer overflow")
			c.ws.Call("close")
		} else if n > 0 {
			b := make([]byte, n)
			js.CopyBytesToGo(b, arr)
			c.queue = append(c.queue, b)
			c.queued += n
		}
		c.signal()
	})
	// an error event is always followed by a close event, which has
	// the code and reason
	on("close", func(e js.Value) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.isOpen {
			if c.err == nil {
				reason := ""
				if r := e.Get("reason"); r.Type() == js.TypeString {
					reason = r.String()
				}
				code := 0
				if v := e.Get("code"); v.Type() == js.TypeNumber {
					code = v.Int()
				}
				c.err = closeError(code, reason, c.host)
				close(c.opened)
			}
		} else {
			c.eof = true
		}
		c.signal()
	})
}

// signal wakes a waiting Read/Write; caller holds mu.
func (c *wsConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// wait blocks until signalled or the deadline passes; caller holds mu,
// which is released while waiting.
func (c *wsConn) wait(dl time.Time) error {
	var tc <-chan time.Time
	if !dl.IsZero() {
		d := time.Until(dl)
		if d <= 0 {
			return os.ErrDeadlineExceeded
		}
		t := time.NewTimer(d)
		defer t.Stop()
		tc = t.C
	}
	c.mu.Unlock()
	defer c.mu.Lock()
	select {
	case <-c.wake:
		return nil
	case <-tc:
		return os.ErrDeadlineExceeded
	}
}

func (c *wsConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if c.closed {
			return 0, net.ErrClosed
		}
		if len(c.queue) > 0 {
			n := 0
			for n < len(b) && len(c.queue) > 0 {
				k := copy(b[n:], c.queue[0])
				n += k
				if k == len(c.queue[0]) {
					c.queue[0] = nil
					c.queue = c.queue[1:]
				} else {
					c.queue[0] = c.queue[0][k:]
				}
			}
			c.queued -= n
			if len(c.queue) > 0 {
				c.signal()
			}
			return n, nil
		}
		if c.err != nil {
			return 0, c.err
		}
		if c.eof {
			return 0, io.EOF
		}
		if len(b) == 0 {
			return 0, nil
		}
		if err := c.wait(c.rdl); err != nil {
			return 0, err
		}
	}
}

func (c *wsConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	written := 0
	for written < len(b) {
		if c.closed {
			return written, net.ErrClosed
		}
		if c.err != nil {
			return written, c.err
		}
		if c.eof {
			return written, io.ErrClosedPipe
		}
		if !c.wdl.IsZero() && !time.Now().Before(c.wdl) {
			return written, os.ErrDeadlineExceeded
		}
		if c.ws.Get("bufferedAmount").Int() > maxBuffered {
			// no event tells when the buffer drains: poll
			c.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			c.mu.Lock()
			continue
		}
		chunk := b[written:]
		if len(chunk) > 256<<10 {
			chunk = chunk[:256<<10]
		}
		arr := js.Global().Get("Uint8Array").New(len(chunk))
		js.CopyBytesToJS(arr, chunk)
		c.ws.Call("send", arr)
		written += len(chunk)
	}
	return written, nil
}

func (c *wsConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.queue, c.queued = nil, 0
	c.signal()
	c.mu.Unlock()
	c.ws.Call("close")
	for _, n := range []string{"onmessage", "onclose"} {
		c.ws.Set(n, js.Null())
	}
	for _, f := range c.funcs {
		f.Release()
	}
	return nil
}

func (c *wsConn) LocalAddr() net.Addr  { return c.local }
func (c *wsConn) RemoteAddr() net.Addr { return c.remote }

func (c *wsConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.rdl, c.wdl = t, t
	c.signal()
	c.mu.Unlock()
	return nil
}

func (c *wsConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.rdl = t
	c.signal()
	c.mu.Unlock()
	return nil
}

func (c *wsConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.wdl = t
	c.mu.Unlock()
	return nil
}
