//go:build unix

package xdgportal

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
	"browser/platform/internal/ptypes"
)

// fdAuth is the fake bus's SASL side with NEGOTIATE_UNIX_FD (answered
// with agree, or an error when agree is false).
func fdAuth(agree bool) func(r *bufio.Reader, w io.Writer) error {
	return func(r *bufio.Reader, w io.Writer) error {
		if nul, err := r.ReadByte(); err != nil || nul != 0 {
			return fmt.Errorf("no NUL")
		}
		if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, "AUTH EXTERNAL ") {
			return fmt.Errorf("bad auth %q %v", line, err)
		}
		io.WriteString(w, "OK 0123456789abcdef0123456789abcdef\r\n")
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		if line == "NEGOTIATE_UNIX_FD\r\n" {
			if agree {
				io.WriteString(w, "AGREE_UNIX_FD\r\n")
			} else {
				io.WriteString(w, "ERROR\r\n")
			}
			if line, err = r.ReadString('\n'); err != nil {
				return err
			}
		}
		if line != "BEGIN\r\n" {
			return fmt.Errorf("expected BEGIN, got %q", line)
		}
		return nil
	}
}

func portalConn(t *testing.T, bus *dbustest.Bus) *PortalConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialPortalAddr(ctx, bus.Addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// fakeScreenCast serves the ScreenCast portal on bus.
type fakeScreenCast struct {
	mu        sync.Mutex
	version   uint32
	startCode uint32 // Response code of Start
	noStart   bool   // never answer Start
	selected  map[string]dbus.Variant
	parent    string
	closed    []dbus.ObjectPath
}

func token(m *dbus.Message, i int) string {
	opts := variantMap(m.Body[i])
	s, _ := variantString(opts["handle_token"])
	return s
}

func respond(p *dbustest.Peer, call *dbus.Message, tok string, code uint32, results map[string]dbus.Variant) {
	h := dbus.ObjectPath(requestPath + senderPath(p.Name) + "/" + tok)
	p.Reply(call, "o", h)
	if results == nil {
		results = map[string]dbus.Variant{}
	}
	p.Signal("", h, requestIf, "Response", "ua{sv}", code, results)
}

func (f *fakeScreenCast) install(bus *dbustest.Bus) {
	bus.SetAuth(fdAuth(true))
	bus.Handle("org.freedesktop.DBus.Properties", "Get", func(p *dbustest.Peer, m *dbus.Message) {
		name, _ := m.Body[1].(string)
		switch name {
		case "version":
			p.Reply(m, "v", dbus.MakeVariant(f.version))
		case "AvailableSourceTypes":
			p.Reply(m, "v", dbus.MakeVariant(uint32(3)))
		case "AvailableCursorModes":
			p.Reply(m, "v", dbus.MakeVariant(uint32(3)))
		case "IsCameraPresent":
			p.Reply(m, "v", dbus.MakeVariant(true))
		default:
			p.ReplyError(m, "org.freedesktop.DBus.Error.UnknownProperty", name)
		}
	})
	bus.Handle(screenCastIf, "CreateSession", func(p *dbustest.Peer, m *dbus.Message) {
		opts := variantMap(m.Body[0])
		st, _ := variantString(opts["session_handle_token"])
		respond(p, m, token(m, 0), 0, map[string]dbus.Variant{
			"session_handle": dbus.MakeVariant("/org/freedesktop/portal/desktop/session/1_5/" + st),
		})
	})
	bus.Handle(screenCastIf, "SelectSources", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		f.selected = variantMap(m.Body[1])
		f.mu.Unlock()
		respond(p, m, token(m, 1), 0, nil)
	})
	bus.Handle(screenCastIf, "Start", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		f.parent, _ = m.Body[1].(string)
		code, silent := f.startCode, f.noStart
		f.mu.Unlock()
		if silent {
			p.Reply(m, "o", dbus.ObjectPath(requestPath+senderPath(p.Name)+"/"+token(m, 2)))
			return
		}
		streams := dbus.Variant{Sig: "a(ua{sv})", Value: []dbus.Struct{
			{uint32(57), map[string]dbus.Variant{
				"size":        {Sig: "(ii)", Value: dbus.Struct{int32(1920), int32(1080)}},
				"position":    {Sig: "(ii)", Value: dbus.Struct{int32(10), int32(-20)}},
				"source_type": dbus.MakeVariant(uint32(SourceMonitor)),
			}},
		}}
		respond(p, m, token(m, 2), code, map[string]dbus.Variant{"streams": streams})
	})
	closeH := func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		f.closed = append(f.closed, m.Path)
		f.mu.Unlock()
		p.Reply(m, "")
	}
	bus.Handle(sessionIf, "Close", closeH)
	bus.Handle(requestIf, "Close", closeH)
}

func TestScreenCastFlow(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeScreenCast{version: 5}
	f.install(bus)
	c := portalConn(t, bus)
	if !c.FDPassing() {
		t.Fatal("fd passing not negotiated")
	}
	ctx := context.Background()
	_, err := StartScreenCast(ctx, c, ScreenCastOptions{ParentWindow: "x11:1a00004", Cursor: true})
	// The fake bus cannot pass fds: OpenPipeWireRemote fails after Start.
	if !errors.Is(err, ptypes.ErrNoCapture) || !strings.Contains(err.Error(), "OpenPipeWireRemote") {
		t.Fatalf("err %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.parent != "x11:1a00004" {
		t.Errorf("parent %q", f.parent)
	}
	if u, _ := unwrap(f.selected["cursor_mode"]).(uint32); u != CursorEmbedded {
		t.Errorf("cursor_mode %v", f.selected["cursor_mode"])
	}
	if u, ok := unwrap(f.selected["persist_mode"]).(uint32); !ok || u != 0 {
		t.Errorf("persist_mode %v", f.selected["persist_mode"])
	}
	if u, _ := unwrap(f.selected["types"]).(uint32); u != SourceMonitor|SourceWindow {
		t.Errorf("types %v", f.selected["types"])
	}
	if len(f.closed) != 1 || !strings.HasPrefix(string(f.closed[0]), "/org/freedesktop/portal/desktop/session/") {
		t.Errorf("session not closed: %v", f.closed)
	}
}

func TestScreenCastOldPortal(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeScreenCast{version: 1}
	f.install(bus)
	c := portalConn(t, bus)
	StartScreenCast(context.Background(), c, ScreenCastOptions{Cursor: true})
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.selected["cursor_mode"]; ok {
		t.Error("cursor_mode sent to a version 1 portal")
	}
	if _, ok := f.selected["persist_mode"]; ok {
		t.Error("persist_mode sent to a version 1 portal")
	}
}

func TestScreenCastCancelled(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeScreenCast{version: 5, startCode: 1}
	f.install(bus)
	c := portalConn(t, bus)
	_, err := StartScreenCast(context.Background(), c, ScreenCastOptions{})
	if !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("err %v", err)
	}
}

func TestScreenCastStartTimeout(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeScreenCast{version: 5, noStart: true}
	f.install(bus)
	c := portalConn(t, bus)
	_, err := StartScreenCast(context.Background(), c, ScreenCastOptions{StartTimeout: 100 * time.Millisecond})
	if !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("err %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// The request was dismissed, then the session closed.
	if len(f.closed) != 2 || !strings.HasPrefix(string(f.closed[0]), requestPath) {
		t.Fatalf("closed %v", f.closed)
	}
}

func TestScreenCastNoPortal(t *testing.T) {
	bus := dbustest.New(t)
	bus.SetAuth(fdAuth(false))
	c := portalConn(t, bus)
	if c.FDPassing() {
		t.Fatal("fd passing reported without agreement")
	}
	_, err := StartScreenCast(context.Background(), c, ScreenCastOptions{})
	if !errors.Is(err, ptypes.ErrNoCapture) {
		t.Fatalf("err %v", err)
	}
	if _, err := IsCameraPresent(context.Background(), c); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Fatalf("camera err %v", err)
	}
}

func TestCameraPortal(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeScreenCast{version: 5}
	f.install(bus)
	var granted atomic.Bool
	granted.Store(true)
	bus.Handle(cameraIf, "AccessCamera", func(p *dbustest.Peer, m *dbus.Message) {
		code := uint32(0)
		if !granted.Load() {
			code = 2
		}
		respond(p, m, token(m, 0), code, nil)
	})
	c := portalConn(t, bus)
	ctx := context.Background()
	if ok, err := IsCameraPresent(ctx, c); err != nil || !ok {
		t.Fatalf("present %v %v", ok, err)
	}
	if err := AccessCamera(ctx, c, time.Second); err != nil {
		t.Fatal(err)
	}
	granted.Store(false)
	if err := AccessCamera(ctx, c, time.Second); !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("err %v", err)
	}
	if _, err := OpenCameraPipeWireRemote(ctx, c); !errors.Is(err, ptypes.ErrNoCapture) {
		t.Fatalf("open err %v", err)
	}
}

func TestParseStreamsHostile(t *testing.T) {
	big := make([]dbus.Struct, 100)
	for i := range big {
		big[i] = dbus.Struct{uint32(i), []dbus.DictEntry{{Key: "size", Value: dbus.Variant{Sig: "(ii)", Value: dbus.Struct{int32(-1), int32(1 << 30)}}}}}
	}
	var list []any
	for _, s := range big {
		list = append(list, s)
	}
	list = append(list, "junk", dbus.Struct{"x", 1})
	got := parseStreams(dbus.Variant{Sig: "a(ua{sv})", Value: list})
	if len(got) != maxStreams || got[0].Width != 0 || got[0].Height != 0 {
		t.Fatalf("streams %+v", got[:1])
	}
}
