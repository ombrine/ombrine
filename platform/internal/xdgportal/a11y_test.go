package xdgportal

import (
	"context"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

func watchA11y(t *testing.T, c *dbus.Conn) *A11yWatcher {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w, err := WatchA11y(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return w
}

func TestA11yAppearanceKeys(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle(settingsIf, "ReadOne", func(p *dbustest.Peer, m *dbus.Message) {
		switch {
		case m.Body[0] == appearance && m.Body[1] == contrastKey:
			p.Reply(m, "v", dbus.MakeVariant(uint32(1)))
		case m.Body[0] == appearance && m.Body[1] == reducedMotionKey:
			p.Reply(m, "v", dbus.MakeVariant(uint32(1)))
		case m.Body[0] == gnomeIfaceNS:
			p.Reply(m, "v", dbus.MakeVariant(true)) // ignored: appearance key wins
		default:
			p.ReplyError(m, "org.freedesktop.portal.Error.NotFound", "no")
		}
	})
	c, _ := connect(t, bus)
	s := watchA11y(t, c).Settings()
	if !s.HighContrast || !s.HaveContrast || !s.ReducedMotion || !s.HaveReducedMotion {
		t.Fatalf("settings %+v", s)
	}
}

func TestA11yGnomeFallbackAndRead(t *testing.T) {
	bus := dbustest.New(t)
	// old portal: only Read, values wrapped twice
	bus.Handle(settingsIf, "Read", func(p *dbustest.Peer, m *dbus.Message) {
		switch {
		case m.Body[0] == gnomeA11yNS && m.Body[1] == gnomeHCKey:
			p.Reply(m, "v", dbus.Variant{Sig: "v", Value: dbus.MakeVariant(true)})
		case m.Body[0] == gnomeIfaceNS && m.Body[1] == gnomeAnimKey:
			p.Reply(m, "v", dbus.Variant{Sig: "v", Value: dbus.MakeVariant(false)})
		default:
			p.ReplyError(m, "org.freedesktop.portal.Error.NotFound", "no")
		}
	})
	c, _ := connect(t, bus)
	s := watchA11y(t, c).Settings()
	if !s.HighContrast || !s.ReducedMotion {
		t.Fatalf("settings %+v", s)
	}
}

func TestA11yNoPortalAndHostileValues(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle(settingsIf, "ReadOne", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "v", dbus.MakeVariant("not a number")) // wrong types are ignored
	})
	c, _ := connect(t, bus)
	if s := watchA11y(t, c).Settings(); s.HaveContrast || s.HaveReducedMotion {
		t.Fatalf("settings %+v", s)
	}
}

func TestA11ySignal(t *testing.T) {
	bus := dbustest.New(t)
	c, peer := connect(t, bus)
	w := watchA11y(t, c)
	got := make(chan A11ySettings, 4)
	w.SetHandler(func(s A11ySettings) { got <- s })
	// junk first: wrong signature, unknown key, wrong type
	peer.Signal(portalDest, portalPath, settingsIf, "SettingChanged", "ss", appearance, contrastKey)
	peer.Signal(portalDest, portalPath, settingsIf, "SettingChanged", "ssv", appearance, "other", dbus.MakeVariant(uint32(1)))
	peer.Signal(portalDest, portalPath, settingsIf, "SettingChanged", "ssv", appearance, contrastKey, dbus.MakeVariant(true))
	peer.Signal(portalDest, portalPath, settingsIf, "SettingChanged", "ssv", appearance, contrastKey, dbus.MakeVariant(uint32(1)))
	peer.Signal(portalDest, portalPath, settingsIf, "SettingChanged", "ssv", appearance, reducedMotionKey, dbus.MakeVariant(uint32(1)))
	select {
	case s := <-got:
		if !s.HighContrast || !s.ReducedMotion {
			t.Fatalf("settings %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no change notification")
	}
}
