package tui

import (
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
	"browser/profile"
)

// A new on-disk profile gets the one-line first-run hint on the status
// line, once (engine/firstrun.go); text mode never opens the welcome
// page.
func TestFirstRunTextHint(t *testing.T) {
	dir := t.TempDir()
	hint := engine.FirstRunTextHint[:40]
	for run := 0; run < 2; run++ {
		prof, err := profile.Open(profile.Options{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		ft := newFakeTerm(120, 30)
		done := make(chan error, 1)
		go func() {
			done <- Run(Config{Home: "about:blank", Term: ft, Profile: prof, Loader: netload.NewLoader(), Colors: "16", Getenv: sec3Env})
		}()
		r := &tuiRun{t: t, ft: ft, done: done}
		if run == 0 {
			r.waitText(hint)
		} else {
			time.Sleep(500 * time.Millisecond)
			if s := ft.emu.screen(); strings.Contains(s, hint) {
				t.Errorf("hint shown again on the second run:\n%s", s)
			}
		}
		if s := ft.emu.screen(); strings.Contains(s, "Choose a starting point") {
			t.Errorf("text mode opened the welcome page")
		}
		ft.inW.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("TUI did not exit")
		}
		// the mark is written off the UI goroutine: wait for it
		deadline := time.Now().Add(5 * time.Second)
		for engine.FirstRunTextHintDue(prof) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		prof.Close()
	}
}
