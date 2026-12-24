// Package xdgportal reads desktop settings from the XDG Desktop Portal
// (org.freedesktop.portal.Settings) over D-Bus: the light/dark
// org.freedesktop.appearance color-scheme, with live updates from the
// SettingChanged signal.
package xdgportal

import (
	"context"
	"sync"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/ptypes"
)

const (
	portalDest  = "org.freedesktop.portal.Desktop"
	portalPath  = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	settingsIf  = "org.freedesktop.portal.Settings"
	appearance  = "org.freedesktop.appearance"
	schemeKey   = "color-scheme"
	coalesceFor = 100 * time.Millisecond
	rereadFor   = 2 * time.Second // bound of a re-read after lost signals
)

// ColorSchemeWatcher follows the portal's color-scheme. It implements
// ptypes.ColorSchemer.
type ColorSchemeWatcher struct {
	conn *dbus.Conn
	own  bool // conn was opened by us (Close closes it)

	mu  sync.Mutex
	cur ptypes.ColorScheme
	fn  func(ptypes.ColorScheme)

	stop chan struct{}
	once sync.Once
	done chan struct{}
}

// Watch reads the current color scheme over conn and subscribes to its
// changes. A missing portal (or setting) is not an error: the scheme is
// then ColorSchemeNoPreference and stays so unless a portal starts and
// signals a change.
func Watch(ctx context.Context, conn *dbus.Conn) (*ColorSchemeWatcher, error) {
	w := &ColorSchemeWatcher{conn: conn, stop: make(chan struct{}), done: make(chan struct{})}
	sub, err := conn.Subscribe(ctx, dbus.MatchRule{
		Sender:    portalDest,
		Path:      portalPath,
		Interface: settingsIf,
		Member:    "SettingChanged",
		Args:      map[int]string{0: appearance, 1: schemeKey},
	})
	if err != nil {
		return nil, err
	}
	w.cur = readScheme(ctx, conn)
	go w.loop(sub)
	return w, nil
}

// WatchSessionBus connects to the session bus and watches the portal
// (bounded by ctx; use a short timeout: the portal is local). Close
// closes the connection.
func WatchSessionBus(ctx context.Context) (*ColorSchemeWatcher, error) {
	conn, err := dbus.SessionBus(ctx, nil)
	if err != nil {
		return nil, err
	}
	w, err := Watch(ctx, conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	w.own = true
	return w, nil
}

// readScheme reads color-scheme with ReadOne (portal version 2), falling
// back to the deprecated Read, whose reply wraps the value in a second
// variant.
func readScheme(ctx context.Context, conn *dbus.Conn) ptypes.ColorScheme {
	cs, _ := readSchemeOK(ctx, conn)
	return cs
}

// readSchemeOK is readScheme; ok is false when the portal did not answer
// (cs is then ColorSchemeNoPreference).
func readSchemeOK(ctx context.Context, conn *dbus.Conn) (cs ptypes.ColorScheme, ok bool) {
	r, err := conn.Call(ctx, portalDest, portalPath, settingsIf, "ReadOne", "ss", appearance, schemeKey)
	if err != nil {
		r, err = conn.Call(ctx, portalDest, portalPath, settingsIf, "Read", "ss", appearance, schemeKey)
		if err != nil {
			return ptypes.ColorSchemeNoPreference, false
		}
	}
	if r.Signature != "v" || len(r.Body) != 1 {
		return ptypes.ColorSchemeNoPreference, true
	}
	return schemeFromValue(r.Body[0]), true
}

// schemeFromValue converts the setting value (a uint32, possibly wrapped
// in up to two variants) to a ColorScheme: 1 dark, 2 light, anything else
// no preference.
func schemeFromValue(v any) ptypes.ColorScheme {
	for i := 0; i < 3; i++ {
		vv, ok := v.(dbus.Variant)
		if !ok {
			break
		}
		v = vv.Value
	}
	switch v {
	case uint32(1):
		return ptypes.ColorSchemeDark
	case uint32(2):
		return ptypes.ColorSchemeLight
	}
	return ptypes.ColorSchemeNoPreference
}

func (w *ColorSchemeWatcher) loop(sub *dbus.Subscription) {
	defer close(w.done)
	defer sub.Close()
	var timer <-chan time.Time
	pending, have := ptypes.ColorSchemeNoPreference, false
	dropped := 0
	for {
		select {
		case <-w.stop:
			return
		case m, ok := <-sub.C():
			if !ok {
				return // connection closed: keep the last value
			}
			if m.Signature != "ssv" || len(m.Body) != 3 || m.Body[0] != appearance || m.Body[1] != schemeKey {
				continue
			}
			pending, have = schemeFromValue(m.Body[2]), true
			// Coalesce bursts: a flood of alternating signals must not
			// restyle every page per signal.
			if timer == nil {
				timer = time.After(coalesceFor)
			}
		case <-timer:
			timer = nil
			// A flood can overflow the subscription's queue, which drops
			// the newest signals: the last one received is then not the
			// current value. Read it again.
			if d := sub.Dropped(); d != dropped {
				dropped = d
				if cs, ok := w.reread(); ok {
					pending, have = cs, true
				}
			}
			if have {
				w.set(pending)
				have = false
			}
		}
	}
}

// reread reads the current scheme (bounded, and cut short by Close); ok
// is false if the portal did not answer or Close was called.
func (w *ColorSchemeWatcher) reread() (ptypes.ColorScheme, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), rereadFor)
	defer cancel()
	go func() {
		select {
		case <-w.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	cs, ok := readSchemeOK(ctx, w.conn)
	select {
	case <-w.stop:
		return cs, false
	default:
		return cs, ok
	}
}

func (w *ColorSchemeWatcher) set(cs ptypes.ColorScheme) {
	w.mu.Lock()
	if w.cur == cs {
		w.mu.Unlock()
		return
	}
	w.cur = cs
	fn := w.fn
	w.mu.Unlock()
	if fn != nil {
		fn(cs)
	}
}

// ColorScheme returns the current scheme.
func (w *ColorSchemeWatcher) ColorScheme() ptypes.ColorScheme {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cur
}

// SetColorSchemeHandler registers fn for changes (called on the watcher's
// goroutine).
func (w *ColorSchemeWatcher) SetColorSchemeHandler(fn func(ptypes.ColorScheme)) {
	w.mu.Lock()
	w.fn = fn
	w.mu.Unlock()
}

// Close stops watching (and closes the connection if WatchSessionBus
// opened it).
func (w *ColorSchemeWatcher) Close() error {
	w.once.Do(func() { close(w.stop) })
	<-w.done
	if w.own {
		w.conn.Close()
	}
	return nil
}
