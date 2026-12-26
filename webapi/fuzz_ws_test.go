package webapi_test

import (
	"bufio"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/netload"
	"browser/webapi/webapitest"
)

// FuzzWebSocket runs a WebSocket against a raw TCP server that answers
// the opening handshake with extra (fuzzed) response header lines and
// then sends fuzzed bytes as the frame stream, optionally holding the
// connection open. The client must fail or close cleanly: no panic, no
// hang, and Window.Close must still work.
func FuzzWebSocket(f *testing.F) {
	f.Add("", []byte("\x81\x05hello\x82\x03\x01\x02\x03\x89\x00\x88\x02\x03\xe8"), uint8(0))
	f.Add("Sec-WebSocket-Protocol: chat\r\n", []byte("\x01\x02he\x80\x02lo\x8a\x01x"), uint8(1))
	f.Add("Sec-WebSocket-Extensions: permessage-deflate\r\n", []byte("\xc1\x05hello"), uint8(2))
	f.Add("Sec-WebSocket-Extensions: permessage-deflate; server_no_context_takeover\r\n", []byte("\xc1\x01\x00\x88\x02\x03\xe8"), uint8(2))
	f.Add("Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=9; client_max_window_bits=9\r\n", []byte("\x41\x01\x00\x89\x02hi\x80\x00"), uint8(3))
	f.Add("Sec-WebSocket-Extensions: permessage-deflate; server_max_window_bits=08\r\n", []byte("\x81\x02hi"), uint8(0))
	f.Add("X: y\r\n", []byte("\x81\x7e\x00\x80"+strings.Repeat("a", 128)), uint8(3))
	f.Add("", []byte("\x82\x7f\x7f\xff\xff\xff\xff\xff\xff\xff"), uint8(4))
	f.Add("", []byte("\x81\x02\xff\xfe\x88\x01\x00"), uint8(5))
	f.Add("Upgrade: h2c\r\n", []byte("\x09\x00\x81\x00"), uint8(6))
	f.Fuzz(func(t *testing.T, extraHeaders string, frames []byte, mode uint8) {
		if len(extraHeaders) > 4096 || len(frames) > 1<<16 {
			return
		}
		fuzzcheck.Run(t, func() { runWSFuzz(t, extraHeaders, frames, mode) }, extraHeaders, frames, mode)
	})
}

func runWSFuzz(t *testing.T, extraHeaders string, frames []byte, mode uint8) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		var b strings.Builder
		b.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
		if mode&0x41 != 0x41 {
			b.WriteString("Sec-WebSocket-Accept: " + netload.WebSocketAccept(req.Header.Get("Sec-WebSocket-Key")) + "\r\n")
		}
		b.WriteString(extraHeaders)
		b.WriteString("\r\n")
		c.Write([]byte(b.String()))
		// split the frame stream into a few writes so frames straddle reads
		for len(frames) > 0 {
			n := min(len(frames), 1+int(mode>>4)*97)
			if _, err := c.Write(frames[:n]); err != nil {
				return
			}
			frames = frames[n:]
		}
		if mode&2 != 0 {
			// hold the connection: the client decides when it ends
			buf := make([]byte, 4096)
			for {
				if _, err := c.Read(buf); err != nil {
					return
				}
			}
		}
	}()
	base := "http://" + ln.Addr().String() + "/"
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: base, Loader: netload.NewLoader()})
	defer e.W.Close()
	bt := "blob"
	if mode&4 != 0 {
		bt = "arraybuffer"
	}
	e.Run(`var done = false, n = 0; var ws = new WebSocket("ws://` + ln.Addr().String() + `/s", ` + map[bool]string{true: `["chat", "x"]`, false: `[]`}[mode&8 != 0] + `);
ws.binaryType = "` + bt + `";
ws.onopen = function () { ws.send("hi"); ws.send(new Uint8Array(300)); };
ws.onmessage = function (ev) { n++; if (n === 3) ws.close(4000, "enough"); if (typeof ev.data === "object" && ev.data.size !== undefined) ev.data.arrayBuffer(); };
ws.onclose = function (ev) { done = String(ev.code) + ev.reason; };
ws.onerror = function () {};`)
	wait := 2 * time.Second
	if mode&2 != 0 {
		wait = 300 * time.Millisecond // held open: then Window.Close tears it down
	}
	e.WaitJS(wait, "done !== false")
	if testing.Verbose() {
		v, _ := e.W.Eval("String(done) + ' n=' + n")
		t.Logf("result: %v", v.Export())
	}
}
