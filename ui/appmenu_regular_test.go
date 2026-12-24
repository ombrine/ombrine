package ui

import (
	"testing"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// menuWin is a headless window with a macOS-style optional menu bar item.
type menuWin struct {
	*headless.Window
	shown map[string]bool
}

func (w *menuWin) ShowMenuCommand(name string, show bool) { w.shown[name] = show }

// The menu bar's File › New Regular Window follows "Always open private
// windows" (shown while it is on, in step with the ☰ menu), and its
// command opens a regular window.
func TestAppMenuNewRegularWindow(t *testing.T) {
	prof, _ := alwaysPrivateProfile(t, false)
	defer prof.Close()
	w := &menuWin{Window: headless.New(200, 100), shown: map[string]bool{}}
	a := &app{prof: prof, newWin: func(string, int, int) (platform.Window, error) { return headless.New(200, 100), nil }}
	b := &Browser{app: a, win: w}
	unsub := b.watchAppMenu()
	if unsub == nil {
		t.Fatal("no subscription for a window with a menu bar")
	}
	defer unsub()
	if show, ok := w.shown[platform.CommandNewRegularWindow]; !ok || show {
		t.Fatalf("setting off: shown=%v (synced %v)", show, ok)
	}
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.AlwaysPrivate = true }); err != nil {
		t.Fatal(err)
	}
	b.runUserQ()
	if !w.shown[platform.CommandNewRegularWindow] {
		t.Fatal("setting on: New Regular Window still hidden")
	}
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.AlwaysPrivate = false }); err != nil {
		t.Fatal(err)
	}
	b.runUserQ()
	if w.shown[platform.CommandNewRegularWindow] {
		t.Fatal("setting off again: New Regular Window still shown")
	}
	// a window without a menu bar does not subscribe
	if u := (&Browser{app: a, win: headless.New(10, 10)}).watchAppMenu(); u != nil {
		u()
		t.Error("subscribed for a window without a menu bar")
	}
}
