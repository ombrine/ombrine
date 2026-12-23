//go:build unix

package xdgportal

import (
	"bufio"
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/dbus"
)

// addUnixFDs inserts a UNIX_FDS header field into an encoded
// little-endian message.
func addUnixFDs(b []byte, n uint32) []byte {
	flen := int(binary.LittleEndian.Uint32(b[12:]))
	hdrEnd := 16 + flen
	bodyStart := (hdrEnd + 7) &^ 7
	body := b[bodyStart:]
	h := append([]byte(nil), b[:hdrEnd]...)
	for len(h)%8 != 0 {
		h = append(h, 0)
	}
	h = append(h, fieldUnixFDs, 1, 'u', 0)
	h = binary.LittleEndian.AppendUint32(h, n)
	binary.LittleEndian.PutUint32(h[12:], uint32(len(h)-16))
	for len(h)%8 != 0 {
		h = append(h, 0)
	}
	return append(h, body...)
}

// rawBus is a minimal message bus that can send fds.
type rawBus struct {
	t    *testing.T
	addr string
	ln   *net.UnixListener
}

func newRawBus(t *testing.T, serve func(c *net.UnixConn, r *bufio.Reader, m *dbus.Message, serial *uint32) bool) *rawBus {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "bus")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	b := &rawBus{t: t, addr: "unix:path=" + strings.ReplaceAll(path, ",", "%2c"), ln: ln}
	go func() {
		c, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if err := fdAuth(true)(r, c); err != nil {
			return
		}
		var serial uint32
		for {
			m, err := dbus.ReadMessage(r, 1<<20)
			if err != nil {
				return
			}
			if m.Type != dbus.TypeMethodCall {
				continue
			}
			if serve(c, r, m, &serial) {
				continue
			}
			reply := &dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: m.Serial, Sender: "org.freedesktop.DBus", Destination: ":1.5"}
			switch m.Member {
			case "Hello":
				reply.Signature, reply.Body = "s", []any{":1.5"}
			case "GetNameOwner":
				reply.Signature, reply.Body = "s", []any{":1.0"}
			case "StartServiceByName":
				reply.Signature, reply.Body = "u", []any{uint32(2)}
			}
			serial++
			out, _ := dbus.EncodeMessage(reply, serial)
			c.Write(out)
		}
	}()
	return b
}

func TestCallFDReceivesDescriptor(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "fd")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("pipewire")
	defer f.Close()
	raw := int(f.Fd())
	bus := newRawBus(t, func(c *net.UnixConn, r *bufio.Reader, m *dbus.Message, serial *uint32) bool {
		switch m.Member {
		case "OpenPipeWireRemote":
			// A signal with an fd first (must be closed, not delivered),
			// then the reply.
			*serial++
			sig, _ := dbus.EncodeMessage(&dbus.Message{Type: dbus.TypeSignal, Path: "/x", Interface: "a.b", Member: "C",
				Sender: ":1.0", Signature: "h", Body: []any{dbus.UnixFD(0)}}, *serial)
			c.WriteMsgUnix(addUnixFDs(sig, 1), syscall.UnixRights(raw), nil)
			*serial++
			rep, _ := dbus.EncodeMessage(&dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: m.Serial,
				Sender: ":1.0", Destination: ":1.5", Signature: "h", Body: []any{dbus.UnixFD(0)}}, *serial)
			c.WriteMsgUnix(addUnixFDs(rep, 1), syscall.UnixRights(raw), nil)
			return true
		}
		return false
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialPortalAddr(ctx, bus.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.FDPassing() {
		t.Fatal("no fd passing")
	}
	fd, err := c.callFD(ctx, portalDest, portalPath, screenCastIf, "OpenPipeWireRemote", "oa{sv}",
		dbus.ObjectPath("/s"), map[string]dbus.Variant{})
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	buf := make([]byte, 16)
	n, _ := syscall.Pread(fd, buf, 0)
	if string(buf[:n]) != "pipewire" {
		t.Fatalf("fd content %q", buf[:n])
	}
	c.fc.mu.Lock()
	left := len(c.fc.queue) + len(c.fc.replies)
	c.fc.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d fds or replies left over", left)
	}
}

func TestFDConnHeaderRewrite(t *testing.T) {
	m := &dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: 9, Sender: ":1.0", Signature: "h", Body: []any{dbus.UnixFD(0)}}
	b, err := dbus.EncodeMessage(m, 3)
	if err != nil {
		t.Fatal(err)
	}
	b = addUnixFDs(b, 1)
	// package dbus refuses the original...
	if _, err := dbus.ReadMessage(strings.NewReader(string(b)), 1<<20); err == nil {
		t.Fatal("dbus accepted a message with fds")
	}
	// ...and accepts it after the rewrite, with the fd assigned.
	fc := &fdConn{replies: map[uint32]fdReply{}, begun: true}
	fc.queue = []int{-1}
	fc.in = append([]byte(nil), b...)
	if err := fc.process(); err != nil {
		t.Fatal(err)
	}
	got, err := dbus.ReadMessage(strings.NewReader(string(fc.out)), 1<<20)
	if err != nil {
		t.Fatalf("rewritten message: %v", err)
	}
	if got.ReplySerial != 9 || got.Sender != ":1.0" {
		t.Fatalf("message %+v", got)
	}
	if rep, ok := fc.replies[9]; !ok || rep.sender != ":1.0" || len(rep.fds) != 1 {
		t.Fatalf("replies %+v", fc.replies)
	}
	// Hostile: more fds claimed than received; huge field lengths.
	fc2 := &fdConn{replies: map[uint32]fdReply{}, begun: true}
	b2, _ := dbus.EncodeMessage(m, 4)
	fc2.in = addUnixFDs(b2, 1000)
	fc2.process()
	if len(fc2.replies) != 0 {
		t.Fatal("reply recorded without fds")
	}
	junk := append([]byte("l\x02\x00\x01"), make([]byte, 12)...)
	binary.LittleEndian.PutUint32(junk[12:], 0xfffffff0)
	fc3 := &fdConn{replies: map[uint32]fdReply{}, begun: true, in: junk}
	if err := fc3.process(); err != nil || len(fc3.out) != len(junk) {
		t.Fatalf("junk not passed through: %v %d", err, len(fc3.out))
	}
}

// TestLiveBusFDNegotiation dials a real bus daemon (a private one: set
// BROWSER_DBUS_TEST_ADDR) and checks fd passing is negotiated and the
// connection still works for ordinary calls.
func TestLiveBusFDNegotiation(t *testing.T) {
	addr := os.Getenv("BROWSER_DBUS_TEST_ADDR")
	if addr == "" {
		t.Skip("BROWSER_DBUS_TEST_ADDR not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialPortalAddr(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.FDPassing() {
		t.Fatal("bus did not agree to fd passing")
	}
	m, err := c.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "GetId", "")
	if err != nil || len(m.Body) != 1 {
		t.Fatalf("GetId: %v", err)
	}
	if id, _ := m.Body[0].(string); len(id) != 32 {
		t.Fatalf("bus id %v", m.Body[0])
	}
	// No portal on a private bus: the flow must fail cleanly.
	if _, err := StartScreenCast(ctx, c, ScreenCastOptions{}); err == nil {
		t.Fatal("screencast on a bus without portal")
	}
}
