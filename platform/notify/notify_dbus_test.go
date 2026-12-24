//go:build !windows && !darwin

package notify

import (
	"context"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

func TestFDOShowClickClose(t *testing.T) {
	bus := dbustest.New(t)
	var peer *dbustest.Peer
	got := make(chan *dbus.Message, 4)
	bus.Handle(fdoIface, "GetCapabilities", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "as", []string{"body", "body-markup", "actions"})
	})
	bus.Handle(fdoIface, "Notify", func(p *dbustest.Peer, m *dbus.Message) {
		peer = p
		got <- m
		p.Reply(m, "u", uint32(42))
	})
	bus.Handle(fdoIface, "CloseNotification", func(p *dbustest.Peer, m *dbus.Message) {
		got <- m
		p.Reply(m, "")
	})
	b := &fdoBackend{dial: func(ctx context.Context) (*dbus.Conn, error) { return dbus.Dial(ctx, bus.Addr, nil) }}
	evs := make(chan Event, 4)
	ctx := context.Background()
	closeFn, err := b.Show(ctx, Notification{Title: "Hi <b>", Body: "a & b", Source: "example.com", Silent: true},
		func(e Event) { evs <- e })
	if err != nil {
		t.Fatal(err)
	}
	m := <-got
	if m.Signature != "susssasa{sv}i" || len(m.Body) != 8 {
		t.Fatalf("Notify call %q %v", m.Signature, m.Body)
	}
	if s, _ := m.Body[3].(string); s != "Hi <b>" {
		t.Errorf("summary %q (plain text, not escaped)", s)
	}
	if s, _ := m.Body[4].(string); s != "example.com\na &amp; b" {
		t.Errorf("body %q (markup server: escaped)", s)
	}
	// a click, a signal for another id, then the close
	peer.Signal("", fdoPath, fdoIface, "ActionInvoked", "us", uint32(7), "default")
	peer.Signal("", fdoPath, fdoIface, "ActionInvoked", "us", uint32(42), "default")
	if e := waitEv(t, evs); e != Clicked {
		t.Fatalf("event %v, want Clicked", e)
	}
	peer.Signal("", fdoPath, fdoIface, "NotificationClosed", "uu", uint32(42), uint32(2))
	if e := waitEv(t, evs); e != Closed {
		t.Fatalf("event %v, want Closed", e)
	}
	// hostile signal shapes are ignored
	peer.Signal("", fdoPath, fdoIface, "ActionInvoked", "s", "x")
	peer.Signal("", fdoPath, fdoIface, "NotificationClosed", "uu", uint32(42), uint32(1)) // already gone
	select {
	case e := <-evs:
		t.Fatalf("unexpected event %v", e)
	case <-time.After(100 * time.Millisecond):
	}

	// close() of a second notification calls CloseNotification once
	closeFn()
	closeFn2, err := b.Show(ctx, Notification{Title: "x", Persistent: true}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	m = <-got
	if to, _ := m.Body[7].(int32); to != 0 {
		t.Errorf("persistent timeout %d, want 0", to)
	}
	closeFn2()
	closeFn2()
	select {
	case m := <-got:
		if m.Member != "CloseNotification" {
			t.Fatalf("got %s", m.Member)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no CloseNotification")
	}
}

func TestFDONoMarkup(t *testing.T) {
	_, _, body, hints, timeout := fdoArgs(Notification{Body: "a & b"}, false)
	if body != "a & b" || timeout != -1 {
		t.Fatalf("body %q timeout %d", body, timeout)
	}
	if _, ok := hints["suppress-sound"]; ok {
		t.Fatal("suppress-sound without Silent")
	}
}

func waitEv(t *testing.T, ch chan Event) Event {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
		return 0
	}
}
