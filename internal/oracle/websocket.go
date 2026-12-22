//go:build linux

package oracle

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// wsConn is a minimal RFC 6455 client connection: text frames, no
// extensions, client-to-server masking, ping/pong and fragmentation. It is
// only ever pointed at Chromium's local DevTools endpoint.
type wsConn struct {
	c  net.Conn
	r  *bufio.Reader
	wm sync.Mutex
}

// maxWSMessage bounds one reassembled message (screenshots are the largest).
const maxWSMessage = 64 << 20

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func wsAccept(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// dialWS opens a WebSocket to a ws:// URL on the loopback interface.
func dialWS(raw string, timeout time.Duration) (*wsConn, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "ws" {
		return nil, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("websocket: refusing non-loopback host %q", host)
	}
	c, err := net.DialTimeout("tcp", u.Host, timeout)
	if err != nil {
		return nil, err
	}
	var kb [16]byte
	if _, err := rand.Read(kb[:]); err != nil {
		c.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(kb[:])
	path := u.RequestURI()
	req := "GET " + path + " HTTP/1.1\r\nHost: " + u.Host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	c.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(c, req); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(c, 1<<16)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("websocket handshake: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols ||
		!strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
		resp.Header.Get("Sec-WebSocket-Accept") != wsAccept(key) {
		c.Close()
		return nil, fmt.Errorf("websocket handshake: bad response %s", resp.Status)
	}
	c.SetDeadline(time.Time{})
	return &wsConn{c: c, r: br}, nil
}

// writeFrame sends one masked frame.
func (w *wsConn) writeFrame(opcode byte, payload []byte) error {
	w.wm.Lock()
	defer w.wm.Unlock()
	return writeFrameTo(w.c, opcode, payload, true)
}

func writeFrameTo(dst io.Writer, opcode byte, payload []byte, mask bool) error {
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|opcode)
	mbit := byte(0)
	if mask {
		mbit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, mbit|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, mbit|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, mbit|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	buf := payload
	if mask {
		var mk [4]byte
		if _, err := rand.Read(mk[:]); err != nil {
			return err
		}
		hdr = append(hdr, mk[:]...)
		buf = make([]byte, n)
		for i, b := range payload {
			buf[i] = b ^ mk[i&3]
		}
	}
	if _, err := dst.Write(append(hdr, buf...)); err != nil {
		return err
	}
	return nil
}

// WriteText sends a text message.
func (w *wsConn) WriteText(b []byte) error { return w.writeFrame(0x1, b) }

// ReadMessage returns the next complete text/binary message, answering
// pings on the way. Only one goroutine may read.
func (w *wsConn) ReadMessage() ([]byte, error) {
	return readMessage(w.r, func(op byte, p []byte) error { return w.writeFrame(op, p) })
}

var errWSClosed = errors.New("websocket closed by peer")

func readMessage(r io.Reader, reply func(op byte, p []byte) error) ([]byte, error) {
	var msg []byte
	started := false
	for {
		var h [2]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return nil, err
		}
		fin := h[0]&0x80 != 0
		op := h[0] & 0x0F
		if h[0]&0x70 != 0 {
			return nil, errors.New("websocket: reserved bits set")
		}
		masked := h[1]&0x80 != 0
		n := uint64(h[1] & 0x7F)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxWSMessage || uint64(len(msg))+n > maxWSMessage {
			return nil, errors.New("websocket: message too large")
		}
		var mk [4]byte
		if masked {
			if _, err := io.ReadFull(r, mk[:]); err != nil {
				return nil, err
			}
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(r, p); err != nil {
			return nil, err
		}
		if masked {
			for i := range p {
				p[i] ^= mk[i&3]
			}
		}
		switch op {
		case 0x8: // close
			if reply != nil {
				reply(0x8, nil)
			}
			return nil, errWSClosed
		case 0x9: // ping
			if reply != nil {
				if err := reply(0xA, p); err != nil {
					return nil, err
				}
			}
			continue
		case 0xA: // pong
			continue
		case 0x0:
			if !started {
				return nil, errors.New("websocket: continuation without start")
			}
		case 0x1, 0x2:
			if started {
				return nil, errors.New("websocket: new message inside fragmented message")
			}
			started = true
		default:
			return nil, fmt.Errorf("websocket: unexpected opcode %d", op)
		}
		msg = append(msg, p...)
		if fin {
			return msg, nil
		}
	}
}

// Close sends a close frame and closes the socket.
func (w *wsConn) Close() error {
	w.writeFrame(0x8, []byte{0x03, 0xE8})
	return w.c.Close()
}
