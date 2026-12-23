//go:build !windows && !darwin

package platform

import (
	"context"
	"sync"
	"time"

	"browser/platform/internal/xdgportal"
)

// Linux/BSD: the XDG Desktop Portal's appearance "contrast" and
// "reduced-motion" settings (GNOME gsettings high-contrast and
// enable-animations as fallback), one session-bus connection per process
// opened on first use. Desktops have no forced colors mode: high
// contrast reports prefers-contrast: more only (as Chromium on Linux).

var a11yPortal struct {
	once sync.Once
	w    *xdgportal.A11yWatcher

	mu   sync.Mutex
	subs map[int]func()
	seq  int
}

func a11yWatcher() *xdgportal.A11yWatcher {
	a11yPortal.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		w, err := xdgportal.WatchA11ySessionBus(ctx)
		if err != nil {
			return
		}
		a11yPortal.w = w
		w.SetHandler(func(xdgportal.A11ySettings) {
			a11yPortal.mu.Lock()
			fns := make([]func(), 0, len(a11yPortal.subs))
			for _, f := range a11yPortal.subs {
				fns = append(fns, f)
			}
			a11yPortal.mu.Unlock()
			for _, f := range fns {
				f()
			}
		})
	})
	return a11yPortal.w
}

func osAccessibilityPrefs() (AccessibilityPrefs, bool) {
	w := a11yWatcher()
	if w == nil {
		return AccessibilityPrefs{}, false
	}
	s := w.Settings()
	p := AccessibilityPrefs{ReducedMotion: s.ReducedMotion, HighContrast: s.HighContrast}
	if s.HighContrast {
		p.Contrast = "more"
	}
	return p, s.HaveContrast || s.HaveReducedMotion
}

func osWatchAccessibility(check func()) func() {
	if a11yWatcher() == nil {
		return func() {}
	}
	a11yPortal.mu.Lock()
	if a11yPortal.subs == nil {
		a11yPortal.subs = map[int]func(){}
	}
	a11yPortal.seq++
	k := a11yPortal.seq
	a11yPortal.subs[k] = check
	a11yPortal.mu.Unlock()
	return func() {
		a11yPortal.mu.Lock()
		delete(a11yPortal.subs, k)
		a11yPortal.mu.Unlock()
	}
}
