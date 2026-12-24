package ui

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// The profile-in-use bar (profilelocked.go): "Try again" that fails says
// so; one that succeeds ends the run with ErrReopenProfile; "Continue in
// a temporary session" hides the bar.
func TestProfileInUseBar(t *testing.T) {
	var ok atomic.Bool
	var calls atomic.Int32
	h := startTabs(t, Config{Profile: profile.OpenPrivate(profile.Prefs{}, nil), Private: true,
		ProfileInUse: "/somewhere/prof", RetryProfile: func() bool { calls.Add(1); return ok.Load() }}, false)
	shown := false
	h.on(func() { shown = h.b.sbar != nil && h.b.sbar.kind == sessionBarProfileInUse })
	if !shown {
		t.Fatal("the profile-in-use bar is not shown")
	}
	var items []string
	h.on(func() { items = h.b.infobarItems() })
	if len(items) < 3 || items[0] != "sessbarbtn" || items[1] != "sessbarbtn2" || items[2] != "sessbarclose" {
		t.Errorf("focus items %q", items)
	}
	h.on(func() { h.b.sessionBarAction("sessbarbtn") })
	h.waitFor("failed retry", func() bool { return h.b.sbar != nil && h.b.sbar.failed && !h.b.sbar.busy })
	if calls.Load() != 1 {
		t.Errorf("RetryProfile called %d times", calls.Load())
	}
	ok.Store(true)
	h.on(func() { h.b.sessionBarAction("sessbarbtn") })
	select {
	case err := <-h.done:
		h.done <- nil // for the harness's own stop
		if !errors.Is(err, ErrReopenProfile) {
			t.Fatalf("Run returned %v, want ErrReopenProfile", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a successful retry did not end the run")
	}
}

func TestProfileInUseContinue(t *testing.T) {
	h := startTabs(t, Config{Profile: profile.OpenPrivate(profile.Prefs{}, nil), Private: true,
		ProfileInUse: "/somewhere/prof", RetryProfile: func() bool { return false }}, false)
	h.on(func() { h.b.sessionBarAction("sessbarbtn2") })
	hidden := false
	h.on(func() { hidden = h.b.sbar == nil })
	if !hidden {
		t.Fatal("Continue in a temporary session did not hide the bar")
	}
	// no bar without a locked profile
	h2 := startTabs(t, Config{Profile: profile.OpenInMemory()}, false)
	h2.on(func() { hidden = h2.b.sbar == nil })
	if !hidden {
		t.Error("bar shown without ProfileInUse")
	}
}
