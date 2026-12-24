// Package pulse is a pure-Go client of the PulseAudio native protocol
// (spoken by PulseAudio and by PipeWire's pipewire-pulse), used for audio
// output and capture on Linux and other Unix systems. It implements just
// what a playback stream needs: authentication (cookie and, on Linux,
// socket credentials), client name, one playback stream per connection
// with server-driven flow control (REQUEST), latency/timing queries for
// the A/V clock, cork/uncork, flush, drain, and loss detection (server
// exit, stream killed, device removal). Capture adds record streams
// (record.go), source/sink introspection (sources.go) and device-change
// subscriptions (subscribe.go).
//
// Everything the server sends is treated as untrusted: packet sizes are
// capped, tagstructs are bounds checked, every request has a timeout and
// socket writes have deadlines, so a broken or hostile server can only
// make the stream fail, never hang or crash the browser. No shared
// memory, no memfd: audio travels in the socket.
package pulse

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
)

// Protocol constants (pulsecore/native-common.h, pulse/def.h).
const (
	cmdError                     = 0
	cmdTimeout                   = 1
	cmdReply                     = 2
	cmdCreatePlaybackStream      = 3
	cmdDeletePlaybackStream      = 4
	cmdAuth                      = 8
	cmdSetClientName             = 9
	cmdDrainPlaybackStream       = 12
	cmdGetPlaybackLatency        = 14
	cmdGetServerInfo             = 20
	cmdCorkPlaybackStream        = 41
	cmdFlushPlaybackStream       = 42
	cmdTriggerPlaybackStream     = 43
	cmdRequest                   = 61
	cmdOverflow                  = 62
	cmdUnderflow                 = 63
	cmdPlaybackStreamKilled      = 64
	cmdSubscribeEvent            = 66
	cmdPlaybackStreamSuspended   = 76
	cmdPlaybackStreamMoved       = 78
	cmdStarted                   = 86
	cmdPlaybackStreamEvent       = 92
	cmdPlaybackBufferAttrChanged = 94

	// Our protocol version: 32 (PulseAudio 12+). We never set the SHM
	// (bit 31) or memfd (bit 30) flags, so the server sends no SHM blocks
	// and never enables the shared ring-buffer channel.
	protocolVersion   = 32
	minServerVersion  = 13
	versionMask       = 0x0000FFFF
	channelControl    = 0xFFFFFFFF
	invalidIndex      = 0xFFFFFFFF
	descriptorSize    = 20
	cookieLength      = 256
	maxControlPacket  = 256 << 10 // control packets from the server
	maxMemblockPacket = 1 << 20   // memblocks from the server (unexpected; discarded)
	sampleFloat32LE   = 5
	volumeNorm        = 0x10000
	flagShmMask       = 0xFF000000 // descriptor flags: SHM block references
)

// Timeouts (variables for tests). A server that does not answer within
// replyTimeout, or does not read our data within writeTimeout, is
// considered dead.
var (
	replyTimeout = 5 * time.Second
	writeTimeout = 5 * time.Second
	dialTimeout  = 2 * time.Second
	// maxDrainWait bounds how long Drain waits for the queued audio and
	// the server-reported sink latency (both come from the server, which
	// may claim up to an hour) before replyTimeout is added.
	maxDrainWait = 10 * time.Second
)

// Errors.
var (
	errProtocol = errors.New("pulse: protocol error")
	errClosed   = errors.New("pulse: connection closed")
	errTimeout  = errors.New("pulse: server did not reply")
)

// ServerError is an error code returned by the server (pulse/def.h
// PA_ERR_*).
type ServerError uint32

func (e ServerError) Error() string { return fmt.Sprintf("pulse: server error %d", uint32(e)) }

type reply struct {
	r   tsReader
	err error
}

// conn is one connection to the server.
type conn struct {
	nc net.Conn

	wmu  sync.Mutex // serialises packet writes
	wbuf []byte

	mu      sync.Mutex
	nextTag uint32
	pending map[uint32]chan reply
	err     error // set once when the connection dies
	done    chan struct{}

	version uint32 // negotiated protocol version

	// Timeouts, fixed when the connection is made (background goroutines
	// never read the package variables).
	replyTO, writeTO time.Duration

	// event receives server-initiated commands for the stream layer. It is
	// called from the read loop goroutine with cmd, channel and the rest
	// of the tagstruct.
	event func(cmd uint32, r *tsReader)

	// memblock receives audio the server pushes on a stream channel
	// (record streams). It is called from the read loop goroutine; p is
	// only valid during the call. Nil: memblocks are discarded.
	memblock func(channel uint32, p []byte)
}

// serverAddrs returns the candidate server addresses in order, as
// (network, address) pairs.
func serverAddrs() [][2]string {
	var out [][2]string
	if s := os.Getenv("PULSE_SERVER"); s != "" {
		for _, e := range strings.Fields(s) {
			if i := strings.IndexByte(e, '}'); strings.HasPrefix(e, "{") && i > 0 {
				e = e[i+1:] // "{machine-id}unix:/path": we cannot check the id; try it
			}
			switch {
			case strings.HasPrefix(e, "unix:"):
				out = append(out, [2]string{"unix", e[5:]})
			case strings.HasPrefix(e, "/"):
				out = append(out, [2]string{"unix", e})
			case strings.HasPrefix(e, "tcp:"), strings.HasPrefix(e, "tcp4:"), strings.HasPrefix(e, "tcp6:"):
				a := e[strings.IndexByte(e, ':')+1:]
				if _, _, err := net.SplitHostPort(a); err != nil {
					a = net.JoinHostPort(strings.Trim(a, "[]"), "4713")
				}
				out = append(out, [2]string{"tcp", a})
			}
		}
		return out
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		out = append(out, [2]string{"unix", filepath.Join(d, "pulse", "native")})
	}
	if uid := os.Getuid(); uid >= 0 {
		p := fmt.Sprintf("/run/user/%d/pulse/native", uid)
		if len(out) == 0 || out[0][1] != p {
			out = append(out, [2]string{"unix", p})
		}
	}
	out = append(out, [2]string{"unix", "/var/run/pulse/native"})
	return out
}

// readCookie returns the authentication cookie, or zeros when none is
// found (PipeWire ignores it; PulseAudio then relies on credentials).
func readCookie() []byte {
	var paths []string
	if p := os.Getenv("PULSE_COOKIE"); p != "" {
		paths = append(paths, p)
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		paths = append(paths, filepath.Join(d, "pulse", "cookie"))
	}
	if h, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(h, ".config", "pulse", "cookie"), filepath.Join(h, ".pulse-cookie"))
	}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		buf := make([]byte, cookieLength)
		_, err = io.ReadFull(f, buf)
		f.Close()
		if err == nil {
			return buf
		}
	}
	return make([]byte, cookieLength)
}

// dial connects to the first reachable server and authenticates.
func dial(clientName string) (*conn, error) {
	var lastErr error
	for _, a := range serverAddrs() {
		nc, err := net.DialTimeout(a[0], a[1], dialTimeout)
		if err != nil {
			lastErr = err
			continue
		}
		c, err := newConn(nc, clientName)
		if err != nil {
			nc.Close()
			lastErr = err
			continue
		}
		return c, nil
	}
	if lastErr == nil {
		lastErr = errors.New("pulse: no server address")
	}
	return nil, lastErr
}

// newConn runs the handshake on an established connection.
func newConn(nc net.Conn, clientName string) (*conn, error) {
	c := &conn{nc: nc, pending: map[uint32]chan reply{}, done: make(chan struct{}),
		replyTO: replyTimeout, writeTO: writeTimeout}
	go c.readLoop()

	// AUTH: protocol version + cookie; on Linux the packet also carries
	// SCM_CREDENTIALS so PulseAudio can authorise us by uid.
	r, err := c.callCreds(cmdAuth, func(w *tsWriter) {
		w.u32(protocolVersion)
		w.arbitrary(readCookie())
	})
	if err != nil {
		c.close(err)
		return nil, err
	}
	sv := r.u32() & versionMask
	if r.err != nil {
		c.close(errProtocol)
		return nil, errProtocol
	}
	if sv < minServerVersion {
		err := fmt.Errorf("pulse: server protocol version %d too old", sv)
		c.close(err)
		return nil, err
	}
	c.version = min(sv, protocolVersion)

	if clientName == "" {
		clientName = brand.Name
	}
	if _, err := c.call(cmdSetClientName, func(w *tsWriter) {
		w.proplist("application.name", clientName, "application.process.binary", brand.ID,
			"application.icon_name", "web-browser")
	}); err != nil {
		c.close(err)
		return nil, err
	}
	return c, nil
}

// close shuts the connection down once; pending calls fail with err.
func (c *conn) close(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	if err == nil {
		err = errClosed
	}
	c.err = err
	pend := c.pending
	c.pending = nil
	close(c.done)
	c.mu.Unlock()
	c.nc.Close()
	for _, ch := range pend {
		ch <- reply{err: err}
	}
}

func (c *conn) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// writePacket sends one packet (descriptor + payload) with a deadline.
func (c *conn) writePacket(channel uint32, payload []byte, creds bool) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.closedErr(); err != nil {
		return err
	}
	b := c.wbuf[:0]
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))
	b = binary.BigEndian.AppendUint32(b, channel)
	b = binary.BigEndian.AppendUint32(b, 0) // offset hi
	b = binary.BigEndian.AppendUint32(b, 0) // offset lo
	b = binary.BigEndian.AppendUint32(b, 0) // flags: PA_SEEK_RELATIVE, no SHM
	b = append(b, payload...)
	c.wbuf = b
	c.nc.SetWriteDeadline(time.Now().Add(c.writeTO))
	var err error
	if creds {
		err = writeWithCreds(c.nc, b)
	} else {
		_, err = c.nc.Write(b)
	}
	if err != nil {
		c.close(fmt.Errorf("pulse: write: %w", err))
		return err
	}
	return nil
}

// call sends a command and waits for its reply.
func (c *conn) call(cmd uint32, body func(*tsWriter)) (*tsReader, error) {
	return c.callTimeout(cmd, body, c.replyTO, false)
}

func (c *conn) callCreds(cmd uint32, body func(*tsWriter)) (*tsReader, error) {
	return c.callTimeout(cmd, body, c.replyTO, true)
}

func (c *conn) callTimeout(cmd uint32, body func(*tsWriter), timeout time.Duration, creds bool) (*tsReader, error) {
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	tag := c.nextTag
	c.nextTag++
	c.pending[tag] = ch
	c.mu.Unlock()

	var w tsWriter
	w.u32(cmd)
	w.u32(tag)
	if body != nil {
		body(&w)
	}
	if err := c.writePacket(channelControl, w.b, creds); err != nil {
		c.forget(tag)
		return nil, err
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case rp := <-ch:
		if rp.err != nil {
			return nil, rp.err
		}
		return &rp.r, nil
	case <-t.C:
		c.forget(tag)
		c.close(errTimeout)
		return nil, errTimeout
	}
}

// send sends a command without waiting for the reply (the reply, if any,
// is dropped by the read loop).
func (c *conn) send(cmd uint32, body func(*tsWriter)) error {
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	tag := c.nextTag
	c.nextTag++
	c.mu.Unlock()
	var w tsWriter
	w.u32(cmd)
	w.u32(tag)
	if body != nil {
		body(&w)
	}
	return c.writePacket(channelControl, w.b, false)
}

func (c *conn) forget(tag uint32) {
	c.mu.Lock()
	if c.pending != nil {
		delete(c.pending, tag)
	}
	c.mu.Unlock()
}

// readLoop reads packets until the connection fails.
func (c *conn) readLoop() {
	var hdr [descriptorSize]byte
	buf := make([]byte, 4096)
	var mbuf []byte // memblock payloads (record streams)
	for {
		if _, err := io.ReadFull(c.nc, hdr[:]); err != nil {
			c.close(fmt.Errorf("pulse: server connection lost: %w", err))
			return
		}
		n := binary.BigEndian.Uint32(hdr[0:])
		channel := binary.BigEndian.Uint32(hdr[4:])
		if channel != channelControl {
			// Memblock data from the server: only record streams get
			// those. Without a record stream (or for SHM references,
			// which we never enabled) discard them, bounded.
			if n > maxMemblockPacket {
				c.close(fmt.Errorf("%w: memblock of %d bytes", errProtocol, n))
				return
			}
			c.mu.Lock()
			mb := c.memblock
			c.mu.Unlock()
			if mb == nil || binary.BigEndian.Uint32(hdr[16:])&flagShmMask != 0 {
				if _, err := io.CopyN(io.Discard, c.nc, int64(n)); err != nil {
					c.close(fmt.Errorf("pulse: server connection lost: %w", err))
					return
				}
				continue
			}
			if int(n) > cap(mbuf) {
				mbuf = make([]byte, n)
			}
			p := mbuf[:n]
			if _, err := io.ReadFull(c.nc, p); err != nil {
				c.close(fmt.Errorf("pulse: server connection lost: %w", err))
				return
			}
			mb(channel, p)
			continue
		}
		if n > maxControlPacket {
			c.close(fmt.Errorf("%w: control packet of %d bytes", errProtocol, n))
			return
		}
		if int(n) > cap(buf) {
			buf = make([]byte, n)
		}
		p := buf[:n]
		if _, err := io.ReadFull(c.nc, p); err != nil {
			c.close(fmt.Errorf("pulse: server connection lost: %w", err))
			return
		}
		if err := c.dispatch(p); err != nil {
			c.close(err)
			return
		}
	}
}

// dispatch handles one control packet. The payload buffer is reused by
// the read loop, so replies get a copy.
func (c *conn) dispatch(p []byte) error {
	r := tsReader{b: p}
	cmd := r.u32()
	tag := r.u32()
	if r.err != nil {
		return fmt.Errorf("%w: bad packet header", errProtocol)
	}
	switch cmd {
	case cmdReply, cmdError:
		c.mu.Lock()
		ch := c.pending[tag]
		if ch != nil {
			delete(c.pending, tag)
		}
		c.mu.Unlock()
		if ch == nil {
			return nil // reply to a send() or a timed-out call
		}
		if cmd == cmdError {
			code := r.u32()
			if r.err != nil {
				ch <- reply{err: errProtocol}
			} else {
				ch <- reply{err: ServerError(code)}
			}
			return nil
		}
		ch <- reply{r: tsReader{b: append([]byte(nil), r.b...)}}
		return nil
	}
	c.mu.Lock()
	ev := c.event
	c.mu.Unlock()
	if ev != nil {
		ev(cmd, &r)
	}
	return nil
}

func (c *conn) setEvent(f func(cmd uint32, r *tsReader)) {
	c.mu.Lock()
	c.event = f
	c.mu.Unlock()
}

func (c *conn) setMemblock(f func(channel uint32, p []byte)) {
	c.mu.Lock()
	c.memblock = f
	c.mu.Unlock()
}
