package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// kbdWindow is a headless window with a soft keyboard
// (platform.TextInputStater, platform.TextInputGesturer).
type kbdWindow struct {
	*fancyWindow
	kmu      sync.Mutex
	states   []platform.TextInputState
	gestures int
}

func (k *kbdWindow) SetTextInputState(s platform.TextInputState) {
	k.kmu.Lock()
	k.states = append(k.states, s)
	k.kmu.Unlock()
}

func (k *kbdWindow) TextInputGesture() {
	k.kmu.Lock()
	k.gestures++
	k.kmu.Unlock()
}

func (k *kbdWindow) last() platform.TextInputState {
	k.kmu.Lock()
	defer k.kmu.Unlock()
	if len(k.states) == 0 {
		return platform.TextInputState{}
	}
	return k.states[len(k.states)-1]
}

func (k *kbdWindow) wait(t *testing.T, what string, cond func(platform.TextInputState) bool) platform.TextInputState {
	t.Helper()
	var s platform.TextInputState
	waitUntil(t, what, func() bool { s = k.last(); return cond(s) })
	return s
}

func TestUIPageTextInputState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<title>KBD</title><body style="margin:20px;font:20px sans-serif">
<form><input id=a value="abc" style="font-size:20px;display:block"><select><option>x</select>
<input id=b type=email style="font-size:20px;display:block"></form>
<div style="height:600px"></div><input id=low style="font-size:20px"><div style="height:600px"></div>`))
	}))
	defer srv.Close()
	win := &kbdWindow{fancyWindow: newFancy(700, 400, 1)}
	done := make(chan error, 1)
	go func() { done <- Run(Config{Window: win, Home: srv.URL + "/", Scripting: true, Quiet: true}) }()
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "KBD") })
	time.Sleep(200 * time.Millisecond)
	y := int(chromeH) + 34
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	st := win.wait(t, "field a described", func(s platform.TextInputState) bool { return s.Text == "abc" })
	if st.Kind != platform.TextInputText || st.Action != platform.ActionNext || st.Rect.Min.Y < int(chromeH) {
		t.Errorf("a: %+v", st)
	}
	win.kmu.Lock()
	g := win.gestures
	win.kmu.Unlock()
	if g != 1 {
		t.Errorf("gestures %d, want 1 (a click focused the field)", g)
	}
	win.Inject(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 0, End: 1})
	win.wait(t, "selection", func(s platform.TextInputState) bool { return s.SelStart == 0 && s.SelEnd == 1 })
	win.Inject(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 0, After: 1})
	win.wait(t, "deleted after", func(s platform.TextInputState) bool { return s.Text == "ac" })
	// Next skips the select
	win.Inject(platform.TextEditEvent{Kind: platform.TextEditFocusNext})
	st = win.wait(t, "email field", func(s platform.TextInputState) bool { return s.Kind == platform.TextInputEmail })
	if st.Action != platform.ActionGo {
		t.Errorf("b: action %v, want Go (last field)", st.Action)
	}

	// the address bar: its own description, edits by offset
	win.Inject(platform.KeyEvent{Key: "l", Mods: accelMod(), Down: true})
	win.Inject(platform.KeyEvent{Key: "l", Mods: accelMod()})
	win.Inject(platform.KeyEvent{Key: "hello wörld", Text: "hello wörld", Down: true})
	win.Inject(platform.KeyEvent{Key: "hello wörld"})
	st = win.wait(t, "address bar", func(s platform.TextInputState) bool {
		return s.Kind == platform.TextInputURL && strings.HasPrefix(s.Text, "hello wörld")
	})
	win.Inject(platform.KeyEvent{Key: "Delete", Down: true}) // drop an inline completion
	win.Inject(platform.KeyEvent{Key: "Delete"})
	win.Inject(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 5})
	win.wait(t, "address bar delete", func(s platform.TextInputState) bool {
		return s.Kind == platform.TextInputURL && s.Text == "hello " && s.SelStart == 6
	})
	win.Inject(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 0, End: 5})
	win.wait(t, "address bar region", func(s platform.TextInputState) bool { return s.CompStart == 0 && s.CompEnd == 5 })
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "help", Cursor: 4})
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionEnd})
	win.Inject(platform.KeyEvent{Key: "help", Text: "help", Down: true})
	win.Inject(platform.KeyEvent{Key: "help"})
	win.wait(t, "address bar region replaced", func(s platform.TextInputState) bool {
		return s.Kind == platform.TextInputURL && strings.HasPrefix(s.Text, "help ")
	})
	win.Inject(platform.KeyEvent{Key: "Escape", Down: true})
	win.Inject(platform.KeyEvent{Key: "Escape"})
	win.Inject(platform.KeyEvent{Key: "Escape", Down: true})
	win.Inject(platform.KeyEvent{Key: "Escape"})

	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod(), Down: true})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not quit")
	}
}
