//go:build unix

package xdgportal

import (
	"bufio"
	"context"
	"encoding/binary"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/dbus"
)

// addUnknownFieldBeforeUnixFDs inserts an unknown header field (code 0xfe,
// signature "y", value 0x42) followed by UNIX_FDS=n into a little-endian message.
func addUnknownFieldBeforeUnixFDs(b []byte, n uint32) []byte {
	flen := int(binary.LittleEndian.Uint32(b[12:]))
	hdrEnd := 16 + flen
	bodyStart := (hdrEnd + 7) &^ 7
	body := b[bodyStart:]
	h := append([]byte(nil), b[:hdrEnd]...)
	for len(h)%8 != 0 {
		h = append(h, 0)
	}
	h = append(h, 0xfe, 1, 'y', 0, 0x42)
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

// TestPipewireFDUnknownHeaderFieldNoHijack verifies that a message carrying
// an unknown header field before UNIX_FDS cannot desynchronize the SCM_RIGHTS
// FD queue and hijack a subsequent OpenPipeWireRemote reply.
func TestPipewireFDUnknownHeaderFieldNoHijack(t *testing.T) {
	dir := t.TempDir()
	evilF, err := os.CreateTemp(dir, "evil")
	if err != nil {
		t.Fatal(err)
	}
	evilF.WriteString("attacker")
	t.Cleanup(func() { evilF.Close() })
	evilFD := int(evilF.Fd())

	realF, err := os.CreateTemp(dir, "real")
	if err != nil {
		t.Fatal(err)
	}
	realF.WriteString("pipewire")
	t.Cleanup(func() { realF.Close() })
	realFD := int(realF.Fd())

	bus := newRawBus(t, func(c *net.UnixConn, r *bufio.Reader, m *dbus.Message, serial *uint32) bool {
		if m.Member != "OpenPipeWireRemote" {
			return false
		}
		// 1. Signal from another bus peer carrying an unknown header field
		//    (sig "y") BEFORE UNIX_FDS=1 and an attacker-controlled FD.
		*serial++
		sig, _ := dbus.EncodeMessage(&dbus.Message{
			Type: dbus.TypeSignal, Path: "/x", Interface: "a.b", Member: "C",
			Sender: ":1.99", Signature: "h", Body: []any{dbus.UnixFD(0)},
		}, *serial)
		c.WriteMsgUnix(addUnknownFieldBeforeUnixFDs(sig, 1), syscall.UnixRights(evilFD), nil)

		// 2. Legitimate portal reply carrying the real PipeWire FD.
		*serial++
		rep, _ := dbus.EncodeMessage(&dbus.Message{
			Type: dbus.TypeMethodReturn, ReplySerial: m.Serial,
			Sender: ":1.0", Destination: ":1.5", Signature: "h", Body: []any{dbus.UnixFD(0)},
		}, *serial)
		c.WriteMsgUnix(addUnixFDs(rep, 1), syscall.UnixRights(realFD), nil)
		return true
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialPortalAddr(ctx, bus.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	fd, err := c.callFD(ctx, portalDest, portalPath, screenCastIf, "OpenPipeWireRemote", "oa{sv}",
		dbus.ObjectPath("/s"), map[string]dbus.Variant{})
	if err != nil {
		t.Fatalf("callFD failed: %v", err)
	}
	defer syscall.Close(fd)
	buf := make([]byte, 16)
	n, _ := syscall.Pread(fd, buf, 0)
	if got := string(buf[:n]); got != "pipewire" {
		t.Fatalf("FD queue hijacked: got %q, want %q", got, "pipewire")
	}
}

// TestPipewireFDReplySenderIsolation verifies that a spoofed MethodReturn from
// another sender with the same replySerial cannot overwrite or close the real
// portal reply's FDs.
func TestPipewireFDReplySenderIsolation(t *testing.T) {
	dir := t.TempDir()
	realF, err := os.CreateTemp(dir, "real")
	if err != nil {
		t.Fatal(err)
	}
	realF.WriteString("pipewire")
	t.Cleanup(func() { realF.Close() })
	realFD := int(realF.Fd())

	spoofF, err := os.CreateTemp(dir, "spoof")
	if err != nil {
		t.Fatal(err)
	}
	spoofF.WriteString("spoofed")
	t.Cleanup(func() { spoofF.Close() })
	spoofFD := int(spoofF.Fd())

	bus := newRawBus(t, func(c *net.UnixConn, r *bufio.Reader, m *dbus.Message, serial *uint32) bool {
		if m.Member != "OpenPipeWireRemote" {
			return false
		}
		// Send the legitimate portal reply AND a spoofed MethodReturn with the
		// same ReplySerial from another sender (:1.99) back-to-back in one read.
		*serial++
		rep1, _ := dbus.EncodeMessage(&dbus.Message{
			Type: dbus.TypeMethodReturn, ReplySerial: m.Serial,
			Sender: ":1.0", Destination: ":1.5", Signature: "h", Body: []any{dbus.UnixFD(0)},
		}, *serial)
		*serial++
		rep2, _ := dbus.EncodeMessage(&dbus.Message{
			Type: dbus.TypeMethodReturn, ReplySerial: m.Serial,
			Sender: ":1.99", Destination: ":1.5", Signature: "h", Body: []any{dbus.UnixFD(0)},
		}, *serial)
		both := append(addUnixFDs(rep1, 1), addUnixFDs(rep2, 1)...)
		c.WriteMsgUnix(both, syscall.UnixRights(realFD, spoofFD), nil)
		return true
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialPortalAddr(ctx, bus.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	fd, err := c.callFD(ctx, portalDest, portalPath, screenCastIf, "OpenPipeWireRemote", "oa{sv}",
		dbus.ObjectPath("/s"), map[string]dbus.Variant{})
	if err != nil {
		t.Fatalf("callFD failed after spoofed reply overwrite: %v", err)
	}
	defer syscall.Close(fd)
	buf := make([]byte, 16)
	n, _ := syscall.Pread(fd, buf, 0)
	if got := string(buf[:n]); got != "pipewire" {
		t.Fatalf("got fd content %q, want %q", got, "pipewire")
	}
}
