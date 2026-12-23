package dbus_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

func dial(t *testing.T, bus *dbustest.Bus, opts *dbus.Options) (*dbus.Conn, *dbustest.Peer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dbus.Dial(ctx, bus.Addr, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	p, err := bus.WaitPeer(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c, p
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestCallAndError(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle("org.example.Calc", "Add", func(p *dbustest.Peer, m *dbus.Message) {
		a, _ := m.Body[0].(int32)
		b, _ := m.Body[1].(int32)
		p.Reply(m, "i", a+b)
	})
	bus.Handle("org.example.Calc", "Fail", func(p *dbustest.Peer, m *dbus.Message) {
		p.ReplyError(m, "org.example.Error.Nope", "nope")
	})
	c, p := dial(t, bus, nil)
	if c.UniqueName() != p.Name {
		t.Fatalf("unique name %q, want %q", c.UniqueName(), p.Name)
	}
	r, err := c.Call(ctx(t), "org.example", "/calc", "org.example.Calc", "Add", "ii", int32(2), int32(40))
	if err != nil || len(r.Body) != 1 || r.Body[0] != int32(42) {
		t.Fatalf("Add: %v %v", r, err)
	}
	_, err = c.Call(ctx(t), "org.example", "/calc", "org.example.Calc", "Fail", "")
	var de *dbus.Error
	if !errors.As(err, &de) || de.Name != "org.example.Error.Nope" || de.Error() != "org.example.Error.Nope: nope" {
		t.Fatalf("Fail: %v", err)
	}
}

func TestCallTimeout(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle("org.example.X", "Never", func(p *dbustest.Peer, m *dbus.Message) {})
	c, _ := dial(t, bus, &dbus.Options{CallTimeout: 200 * time.Millisecond})
	start := time.Now()
	_, err := c.Call(context.Background(), "org.example", "/", "org.example.X", "Never", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not applied")
	}
}

func TestSubscribe(t *testing.T) {
	bus := dbustest.New(t)
	c, p := dial(t, bus, nil)
	rule := dbus.MatchRule{Interface: "org.freedesktop.portal.Settings", Member: "SettingChanged", Args: map[int]string{0: "org.freedesktop.appearance"}}
	sub, err := c.Subscribe(ctx(t), rule)
	if err != nil {
		t.Fatal(err)
	}
	if m := bus.Matches(); len(m) != 1 || m[0] != rule.String() {
		t.Fatalf("matches %q", m)
	}
	p.Signal("", "/org/freedesktop/portal/desktop", "org.freedesktop.portal.Settings", "SettingChanged", "ssv", "org.other", "x", dbus.MakeVariant(uint32(1)))
	p.Signal("", "/org/freedesktop/portal/desktop", "org.freedesktop.portal.Settings", "SettingChanged", "ssv", "org.freedesktop.appearance", "color-scheme", dbus.MakeVariant(uint32(1)))
	select {
	case m := <-sub.C():
		if m.Body[0] != "org.freedesktop.appearance" {
			t.Fatalf("non-matching signal delivered: %v", m.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no signal")
	}
	sub.Close()
	if _, ok := <-sub.C(); ok {
		t.Fatal("channel not closed")
	}
	// closing the connection closes the remaining subscriptions
	sub2, _ := c.Subscribe(ctx(t), dbus.MatchRule{Member: "X"})
	c.Close()
	select {
	case _, ok := <-sub2.C():
		if ok {
			t.Fatal("unexpected signal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subscription not closed with the connection")
	}
}

func TestSignalFlood(t *testing.T) {
	bus := dbustest.New(t)
	c, p := dial(t, bus, nil)
	sub, _ := c.Subscribe(ctx(t), dbus.MatchRule{Member: "Tick"})
	for i := 0; i < 500; i++ {
		p.Signal("", "/", "org.example.X", "Tick", "")
	}
	// the connection still works and the backlog is bounded
	if _, err := c.Call(ctx(t), "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", "type='signal'"); err != nil {
		t.Fatal(err)
	}
	if n := len(sub.C()); n > 64 {
		t.Fatalf("backlog %d", n)
	}
	if sub.Dropped() == 0 {
		t.Fatal("no drops counted")
	}
}

func TestExport(t *testing.T) {
	bus := dbustest.New(t)
	c, p := dial(t, bus, nil)
	c.Export("/org/a11y/atspi/accessible/root", "org.a11y.atspi.Accessible", func(m *dbus.Message) (dbus.Signature, []any, error) {
		if m.Member == "GetRole" {
			return "u", []any{uint32(75)}, nil
		}
		if m.Member == "Boom" {
			panic("boom")
		}
		return "", nil, dbus.NewError(dbus.ErrNameUnknownMethod, m.Member)
	})
	c.ExportSubtree("/org/a11y/atspi/accessible", func(m *dbus.Message) (dbus.Signature, []any, error) {
		return "o", []any{m.Path}, nil
	})
	r, err := p.Call("/org/a11y/atspi/accessible/root", "org.a11y.atspi.Accessible", "GetRole", "")
	if err != nil || r.Type != dbus.TypeMethodReturn || r.Body[0] != uint32(75) {
		t.Fatalf("GetRole: %v %v", r, err)
	}
	r, _ = p.Call("/org/a11y/atspi/accessible/root", "org.a11y.atspi.Accessible", "Boom", "")
	if r == nil || r.Type != dbus.TypeError || r.ErrorName != dbus.ErrNameFailed {
		t.Fatalf("panic not turned into an error: %+v", r)
	}
	r, _ = p.Call("/org/a11y/atspi/accessible/17", "org.a11y.atspi.Accessible", "GetRole", "")
	if r == nil || r.Body[0] != dbus.ObjectPath("/org/a11y/atspi/accessible/17") {
		t.Fatalf("subtree: %+v", r)
	}
	r, _ = p.Call("/nowhere", "org.x.Y", "Z", "")
	if r == nil || r.Type != dbus.TypeError || r.ErrorName != dbus.ErrNameUnknownObject {
		t.Fatalf("unknown object: %+v", r)
	}
	r, _ = p.Call("/x", "org.freedesktop.DBus.Peer", "Ping", "")
	if r == nil || r.Type != dbus.TypeMethodReturn {
		t.Fatalf("Ping: %+v", r)
	}
	// emitted signals reach the bus side (smoke: no error)
	if err := c.Emit("/org/a11y/atspi/accessible/root", "org.a11y.atspi.Event.Object", "StateChanged", "siiva{sv}",
		"focused", int32(1), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}); err != nil {
		t.Fatal(err)
	}
}

// hostile peers ----------------------------------------------------------

func rawMessage(serial, replySerial uint32, sig string, body []byte, fieldsLen uint32) []byte {
	// Build a method return by hand so the header can lie.
	le := binary.LittleEndian
	var fields []byte
	pad8 := func() {
		for len(fields)%8 != 0 {
			fields = append(fields, 0)
		}
	}
	fields = append(fields, 5, 1, 'u', 0)
	fields = le.AppendUint32(fields, replySerial)
	if sig != "" {
		pad8()
		fields = append(fields, 8, 1, 'g', 0, byte(len(sig)))
		fields = append(fields, sig...)
		fields = append(fields, 0)
	}
	if fieldsLen == 0 {
		fieldsLen = uint32(len(fields))
	}
	h := []byte{'l', byte(dbus.TypeMethodReturn), 0, 1}
	h = le.AppendUint32(h, uint32(len(body)))
	h = le.AppendUint32(h, serial)
	h = le.AppendUint32(h, fieldsLen)
	h = append(h, fields...)
	for len(h)%8 != 0 {
		h = append(h, 0)
	}
	return append(h, body...)
}

func TestHostileReplies(t *testing.T) {
	type hostile = dbustest.Handler
	le := binary.LittleEndian
	cases := map[string]struct {
		h       hostile
		wantErr bool // the call fails (rather than succeeding after a valid reply)
		dead    bool // the connection is expected to be closed afterwards
	}{
		"oversized length": {h: func(p *dbustest.Peer, m *dbus.Message) {
			b := rawMessage(p.NextSerial(), m.Serial, "", nil, 0)
			le.PutUint32(b[4:], 1<<30) // body length 1 GiB
			p.WriteRaw(b[:16])
		}, wantErr: true, dead: true},
		"bad endianness": {h: func(p *dbustest.Peer, m *dbus.Message) {
			p.WriteRaw([]byte("XXXXXXXXXXXXXXXX"))
		}, wantErr: true, dead: true},
		"invalid body then valid reply": {h: func(p *dbustest.Peer, m *dbus.Message) {
			// a string whose length points past the body: skipped
			p.WriteRaw(rawMessage(p.NextSerial(), m.Serial, "s", le.AppendUint32(nil, 100), 0))
			p.Reply(m, "s", "ok")
		}},
		"deep variant nesting then valid reply": {h: func(p *dbustest.Peer, m *dbus.Message) {
			var body []byte
			for i := 0; i < 100; i++ {
				body = append(body, 1, 'v', 0)
			}
			body = append(body, 1, 'y', 0, 1)
			p.WriteRaw(rawMessage(p.NextSerial(), m.Serial, "v", body, 0))
			p.Reply(m, "s", "ok")
		}},
		"wrong header field type then valid reply": {h: func(p *dbustest.Peer, m *dbus.Message) {
			b := rawMessage(p.NextSerial(), m.Serial, "", nil, 0)
			b[16+2] = 's' // REPLY_SERIAL claims to be a string
			p.WriteRaw(b)
			p.Reply(m, "s", "ok")
		}},
		"truncated then close": {h: func(p *dbustest.Peer, m *dbus.Message) {
			b := rawMessage(p.NextSerial(), m.Serial, "s", append(le.AppendUint32(nil, 2), 'o', 'k', 0), 0)
			p.WriteRaw(b[:len(b)-2])
			p.Close()
		}, wantErr: true, dead: true},
		"reply with wrong serial is ignored": {h: func(p *dbustest.Peer, m *dbus.Message) {
			p.Send(&dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: m.Serial + 1000, Signature: "s", Body: []any{"stray"}})
			p.Reply(m, "s", "ok")
		}},
		"file descriptors claimed then valid reply": {h: func(p *dbustest.Peer, m *dbus.Message) {
			b := rawMessage(p.NextSerial(), m.Serial, "", nil, 0)
			// replace REPLY_SERIAL field code with UNIX_FDS (both 'u'): the
			// message then lacks a reply serial and claims fds: invalid.
			b[16] = 9
			p.WriteRaw(b)
			p.Reply(m, "s", "ok")
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			bus := dbustest.New(t)
			bus.Handle("org.example.H", "Do", tc.h)
			c, _ := dial(t, bus, &dbus.Options{CallTimeout: 2 * time.Second})
			r, err := c.Call(ctx(t), "org.example", "/", "org.example.H", "Do", "")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("call succeeded: %+v", r)
				}
			} else if err != nil || len(r.Body) != 1 || r.Body[0] != "ok" {
				t.Fatalf("call: %+v, %v", r, err)
			}
			if tc.dead {
				select {
				case <-c.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("connection not closed")
				}
			} else if _, err := c.Call(ctx(t), "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", "type='signal'"); err != nil {
				t.Fatalf("connection unusable afterwards: %v", err)
			}
		})
	}
}

func TestHostileAuth(t *testing.T) {
	cases := map[string]func(r *bufio.Reader, w io.Writer) error{
		"rejected": func(r *bufio.Reader, w io.Writer) error {
			r.ReadString('\n')
			io.WriteString(w, "REJECTED EXTERNAL\r\n")
			return errors.New("x")
		},
		"endless line": func(r *bufio.Reader, w io.Writer) error {
			r.ReadString('\n')
			io.WriteString(w, "OK "+strings.Repeat("a", 5000))
			return errors.New("x")
		},
		"binary garbage": func(r *bufio.Reader, w io.Writer) error {
			r.ReadString('\n')
			w.Write([]byte{0xff, 0, 1, 2, '\r', '\n'})
			return errors.New("x")
		},
		"silent": func(r *bufio.Reader, w io.Writer) error {
			time.Sleep(3 * time.Second)
			return errors.New("x")
		},
		"data loop": func(r *bufio.Reader, w io.Writer) error {
			r.ReadString('\n')
			for i := 0; i < 10; i++ {
				io.WriteString(w, "DATA\r\n")
				if _, err := r.ReadString('\n'); err != nil {
					break
				}
			}
			return errors.New("x")
		},
		"no Hello reply": func(r *bufio.Reader, w io.Writer) error {
			r.ReadString('\n')
			io.WriteString(w, "OK 00\r\n")
			r.ReadString('\n')
			io.Copy(io.Discard, r) // swallow Hello
			return errors.New("x")
		},
	}
	for name, auth := range cases {
		t.Run(name, func(t *testing.T) {
			bus := dbustest.New(t)
			bus.SetAuth(auth)
			start := time.Now()
			c, err := dbus.Dial(context.Background(), bus.Addr, &dbus.Options{AuthTimeout: time.Second})
			if err == nil {
				c.Close()
				t.Fatal("handshake succeeded")
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("handshake took %v", d)
			}
		})
	}
}

func TestBadHelloName(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle("org.freedesktop.DBus", "Hello", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "s", "org.not.unique")
	})
	if c, err := dbus.Dial(context.Background(), bus.Addr, nil); err == nil {
		c.Close()
		t.Fatal("accepted a non-unique Hello name")
	}
}

func TestAddress(t *testing.T) {
	if _, err := dbus.Dial(context.Background(), "disabled:", nil); err == nil {
		t.Fatal("disabled: dialled")
	}
	if _, err := dbus.Dial(context.Background(), "unix:path=/nonexistent%2fbus", nil); err == nil {
		t.Fatal("bogus path dialled")
	}
	if _, err := dbus.Dial(context.Background(), "unix:path=%zz", nil); err == nil {
		t.Fatal("bad escape accepted")
	}
}
