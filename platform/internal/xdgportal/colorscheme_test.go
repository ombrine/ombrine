package xdgportal

import (
	"context"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
	"browser/platform/internal/ptypes"
)

func connect(t *testing.T, bus *dbustest.Bus) (*dbus.Conn, *dbustest.Peer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dbus.Dial(ctx, bus.Addr, &dbus.Options{CallTimeout: time.Second})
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

func watch(t *testing.T, c *dbus.Conn) *ColorSchemeWatcher {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w, err := Watch(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

func TestReadOne(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle(settingsIf, "ReadOne", func(p *dbustest.Peer, m *dbus.Message) {
		if m.Body[0] != appearance || m.Body[1] != schemeKey || m.Destination != portalDest {
			p.ReplyError(m, "org.freedesktop.portal.Error.NotFound", "no")
			return
		}
		p.Reply(m, "v", dbus.MakeVariant(uint32(1)))
	})
	c, _ := connect(t, bus)
	w := watch(t, c)
	if w.ColorScheme() != ptypes.ColorSchemeDark {
		t.Fatalf("scheme %v", w.ColorScheme())
	}
	want := "type='signal',sender='org.freedesktop.portal.Desktop',path='/org/freedesktop/portal/desktop',interface='org.freedesktop.portal.Settings',member='SettingChanged',arg0='org.freedesktop.appearance',arg1='color-scheme'"
	if m := bus.Matches(); len(m) != 1 || m[0] != want {
		t.Fatalf("match rules %q", m)
	}
}

func TestReadFallback(t *testing.T) {
	bus := dbustest.New(t)
	// old portal: no ReadOne (UnknownMethod by default), Read wraps twice
	bus.Handle(settingsIf, "Read", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "v", dbus.Variant{Sig: "v", Value: dbus.MakeVariant(uint32(2))})
	})
	c, _ := connect(t, bus)
	if w := watch(t, c); w.ColorScheme() != ptypes.ColorSchemeLight {
		t.Fatalf("scheme %v", w.ColorScheme())
	}
}

func TestNoPortal(t *testing.T) {
	bus := dbustest.New(t)
	c, _ := connect(t, bus)
	if w := watch(t, c); w.ColorScheme() != ptypes.ColorSchemeNoPreference {
		t.Fatalf("scheme %v", w.ColorScheme())
	}
}

func TestHostileValues(t *testing.T) {
	replies := map[string]func(p *dbustest.Peer, m *dbus.Message){
		"string":       func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "v", dbus.MakeVariant("dark")) },
		"int32":        func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "v", dbus.MakeVariant(int32(1))) },
		"out of range": func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "v", dbus.MakeVariant(uint32(77))) },
		"bare u":       func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "u", uint32(1)) },
		"two values": func(p *dbustest.Peer, m *dbus.Message) {
			p.Reply(m, "vv", dbus.MakeVariant(uint32(1)), dbus.MakeVariant(uint32(1)))
		},
		"deep variant": func(p *dbustest.Peer, m *dbus.Message) {
			v := dbus.MakeVariant(uint32(1))
			for i := 0; i < 10; i++ {
				v = dbus.Variant{Sig: "v", Value: v}
			}
			p.Reply(m, "v", v)
		},
		"silent": func(p *dbustest.Peer, m *dbus.Message) {},
		"garbage": func(p *dbustest.Peer, m *dbus.Message) {
			p.WriteRaw([]byte("lots of garbage that is not a message......"))
		},
	}
	for name, h := range replies {
		t.Run(name, func(t *testing.T) {
			bus := dbustest.New(t)
			bus.Handle(settingsIf, "ReadOne", h)
			bus.Handle(settingsIf, "Read", h)
			c, _ := connect(t, bus)
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			w, err := Watch(ctx, c)
			if err != nil {
				return // e.g. the connection died: the caller falls back to light
			}
			defer w.Close()
			if w.ColorScheme() != ptypes.ColorSchemeNoPreference {
				t.Fatalf("scheme %v", w.ColorScheme())
			}
			if time.Since(start) > 4*time.Second {
				t.Fatal("too slow")
			}
		})
	}
}

func TestSettingChanged(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle(settingsIf, "ReadOne", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "v", dbus.MakeVariant(uint32(2)))
	})
	c, p := connect(t, bus)
	w := watch(t, c)
	got := make(chan ptypes.ColorScheme, 16)
	w.SetColorSchemeHandler(func(cs ptypes.ColorScheme) { got <- cs })
	sig := func(ns, key string, v any) {
		p.Signal(":1.0", portalPath, settingsIf, "SettingChanged", "ssv", ns, key, v)
	}
	// ignored: other key, wrong shape
	sig(appearance, "accent-color", dbus.MakeVariant(uint32(1)))
	p.Signal(":1.0", portalPath, settingsIf, "SettingChanged", "ss", appearance, schemeKey)
	sig(appearance, schemeKey, dbus.MakeVariant(uint32(1)))
	select {
	case cs := <-got:
		if cs != ptypes.ColorSchemeDark {
			t.Fatalf("got %v", cs)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no change reported")
	}
	// A flood of alternating values is coalesced: at most one callback
	// per coalescing period. It overflows the subscription's queue when
	// the watcher falls behind (which drops the newest signals, the
	// final one included); the watcher then reads the value again
	// (ReadOne answers light), so it still ends on the last value sent.
	start := time.Now()
	for i := 0; i < 200; i++ {
		sig(appearance, schemeKey, dbus.MakeVariant(uint32(1+i%2)))
	}
	sig(appearance, schemeKey, dbus.MakeVariant(uint32(2)))
	callbacks := 0
	deadline := time.After(30 * time.Second)
	for w.ColorScheme() != ptypes.ColorSchemeLight {
		select {
		case <-got:
			callbacks++
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("final scheme %v", w.ColorScheme())
		}
	}
	// nothing more once the last value is in (a pending period may
	// still end)
	time.Sleep(3 * coalesceFor)
	callbacks += len(got)
	if limit := 2 + int(time.Since(start)/coalesceFor); callbacks > limit {
		t.Fatalf("%d callbacks for a burst in %v (at most %d)", callbacks, time.Since(start), limit)
	}
	if w.ColorScheme() != ptypes.ColorSchemeLight {
		t.Fatalf("scheme %v after the burst", w.ColorScheme())
	}
}
