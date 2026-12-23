package xdgportal

import (
	"context"
	"sync"
	"time"

	"browser/platform/internal/dbus"
)

// Accessibility display settings from the portal:
//
//   - org.freedesktop.appearance "contrast" (uint32: 0 no preference,
//     1 higher contrast) and "reduced-motion" (uint32: 0 no preference,
//     1 reduced motion; xdg-desktop-portal 1.20);
//   - the GNOME portal backend also exposes gsettings namespaces:
//     org.gnome.desktop.a11y.interface "high-contrast" (bool) and
//     org.gnome.desktop.interface "enable-animations" (bool), used when
//     the appearance keys are missing.

const (
	contrastKey      = "contrast"
	reducedMotionKey = "reduced-motion"
	gnomeA11yNS      = "org.gnome.desktop.a11y.interface"
	gnomeHCKey       = "high-contrast"
	gnomeIfaceNS     = "org.gnome.desktop.interface"
	gnomeAnimKey     = "enable-animations"
)

// A11ySettings are the accessibility settings read from the portal. The
// Have fields say whether the setting exists.
type A11ySettings struct {
	HighContrast, HaveContrast       bool
	ReducedMotion, HaveReducedMotion bool
}

type a11yRaw struct {
	contrast, motion        uint32
	haveContrast, haveMot   bool
	gnomeHC, haveGnomeHC    bool
	gnomeAnim, haveGnomeAnm bool
}

func (r a11yRaw) settings() A11ySettings {
	var s A11ySettings
	switch {
	case r.haveContrast:
		s.HighContrast, s.HaveContrast = r.contrast == 1, true
	case r.haveGnomeHC:
		s.HighContrast, s.HaveContrast = r.gnomeHC, true
	}
	switch {
	case r.haveMot:
		s.ReducedMotion, s.HaveReducedMotion = r.motion == 1, true
	case r.haveGnomeAnm:
		s.ReducedMotion, s.HaveReducedMotion = !r.gnomeAnim, true
	}
	return s
}

// unwrap strips up to three variant layers (Read wraps the value twice).
func unwrap(v any) any {
	for i := 0; i < 3; i++ {
		vv, ok := v.(dbus.Variant)
		if !ok {
			break
		}
		v = vv.Value
	}
	return v
}

// apply records one setting value; false if ns/key is not one we follow
// or the value has the wrong type.
func (r *a11yRaw) apply(ns, key string, v any) bool {
	v = unwrap(v)
	switch {
	case ns == appearance && key == contrastKey:
		u, ok := v.(uint32)
		if ok {
			r.contrast, r.haveContrast = u, true
		}
		return ok
	case ns == appearance && key == reducedMotionKey:
		u, ok := v.(uint32)
		if ok {
			r.motion, r.haveMot = u, true
		}
		return ok
	case ns == gnomeA11yNS && key == gnomeHCKey:
		b, ok := v.(bool)
		if ok {
			r.gnomeHC, r.haveGnomeHC = b, true
		}
		return ok
	case ns == gnomeIfaceNS && key == gnomeAnimKey:
		b, ok := v.(bool)
		if ok {
			r.gnomeAnim, r.haveGnomeAnm = b, true
		}
		return ok
	}
	return false
}

// readSetting reads one setting with ReadOne, falling back to Read.
func readSetting(ctx context.Context, conn *dbus.Conn, ns, key string) (any, bool) {
	r, err := conn.Call(ctx, portalDest, portalPath, settingsIf, "ReadOne", "ss", ns, key)
	if err != nil {
		r, err = conn.Call(ctx, portalDest, portalPath, settingsIf, "Read", "ss", ns, key)
		if err != nil {
			return nil, false
		}
	}
	if r.Signature != "v" || len(r.Body) != 1 {
		return nil, false
	}
	return r.Body[0], true
}

func readA11y(ctx context.Context, conn *dbus.Conn) a11yRaw {
	var raw a11yRaw
	for _, k := range [][2]string{
		{appearance, contrastKey}, {appearance, reducedMotionKey},
		{gnomeA11yNS, gnomeHCKey}, {gnomeIfaceNS, gnomeAnimKey},
	} {
		if v, ok := readSetting(ctx, conn, k[0], k[1]); ok {
			raw.apply(k[0], k[1], v)
		}
	}
	return raw
}

// A11yWatcher follows the portal's accessibility settings.
type A11yWatcher struct {
	conn *dbus.Conn
	own  bool

	mu  sync.Mutex
	raw a11yRaw
	fn  func(A11ySettings)

	stop chan struct{}
	once sync.Once
	done chan struct{}
}

// WatchA11y reads the current settings over conn and subscribes to their
// changes. A missing portal or setting is not an error (the Have fields
// stay false).
func WatchA11y(ctx context.Context, conn *dbus.Conn) (*A11yWatcher, error) {
	w := &A11yWatcher{conn: conn, stop: make(chan struct{}), done: make(chan struct{})}
	sub, err := conn.Subscribe(ctx, dbus.MatchRule{
		Sender:    portalDest,
		Path:      portalPath,
		Interface: settingsIf,
		Member:    "SettingChanged",
	})
	if err != nil {
		return nil, err
	}
	w.raw = readA11y(ctx, conn)
	go w.loop(sub)
	return w, nil
}

// WatchA11ySessionBus connects to the session bus and watches the portal
// (bounded by ctx). Close closes the connection.
func WatchA11ySessionBus(ctx context.Context) (*A11yWatcher, error) {
	conn, err := dbus.SessionBus(ctx, nil)
	if err != nil {
		return nil, err
	}
	w, err := WatchA11y(ctx, conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	w.own = true
	return w, nil
}

func (w *A11yWatcher) loop(sub *dbus.Subscription) {
	defer close(w.done)
	defer sub.Close()
	var timer <-chan time.Time
	for {
		select {
		case <-w.stop:
			return
		case m, ok := <-sub.C():
			if !ok {
				return
			}
			if m.Signature != "ssv" || len(m.Body) != 3 {
				continue
			}
			ns, _ := m.Body[0].(string)
			key, _ := m.Body[1].(string)
			w.mu.Lock()
			changed := w.raw.apply(ns, key, m.Body[2])
			w.mu.Unlock()
			// coalesce bursts (one notification per 100 ms at most)
			if changed && timer == nil {
				timer = time.After(coalesceFor)
			}
		case <-timer:
			timer = nil
			w.mu.Lock()
			s, fn := w.raw.settings(), w.fn
			w.mu.Unlock()
			if fn != nil {
				fn(s)
			}
		}
	}
}

// Settings returns the current settings.
func (w *A11yWatcher) Settings() A11ySettings {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.raw.settings()
}

// SetHandler registers fn for changes (called on the watcher's
// goroutine; it may be called when nothing visible changed).
func (w *A11yWatcher) SetHandler(fn func(A11ySettings)) {
	w.mu.Lock()
	w.fn = fn
	w.mu.Unlock()
}

// Close stops watching (and closes the connection if
// WatchA11ySessionBus opened it).
func (w *A11yWatcher) Close() error {
	w.once.Do(func() { close(w.stop) })
	<-w.done
	if w.own {
		w.conn.Close()
	}
	return nil
}
