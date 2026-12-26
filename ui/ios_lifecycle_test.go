package ui

import (
	"image"
	"testing"

	"browser/internal/iosenv"
	"browser/platform"
)

func TestIOSMobileHooksAndLifecycle(t *testing.T) {
	defer iosenv.SetActiveForTest(true)()
	if !mobileRestore() {
		t.Error("mobileRestore() = false on iOS")
	}
	if !singleWindowPlatform() {
		t.Error("singleWindowPlatform() = false on iOS")
	}
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/1"}, false)
	h.waitFor("p1", func() bool { return !h.b.cur().loading })
	h.on(func() {
		if !h.b.mobileViewport() {
			t.Error("mobileViewport() = false on iOS")
		}
		h.b.handleLifecycle(platform.LifecycleEvent{State: platform.LifecyclePaused})
		h.b.handleLifecycle(platform.LifecycleEvent{State: platform.LifecycleStopped})
		if !h.b.vlStopped {
			t.Error("vlStopped = false after LifecycleStopped")
		}
		h.b.handleLifecycle(platform.LifecycleEvent{State: platform.LifecycleStarted})
		if h.b.vlStopped {
			t.Error("vlStopped = true after LifecycleStarted")
		}
	})
}

// The iOS URL keyboard has no space key, so the address bar asks for the
// search layout there; the action key stays Go.
func TestIOSAddressBarKeyboard(t *testing.T) {
	for _, ios := range []bool{false, true} {
		restore := iosenv.SetActiveForTest(ios)
		win := &kbdWindow{}
		b := &Browser{textInput: win}
		if !b.addrTextInputState(image.Rect(0, 0, 1, 10)) {
			t.Fatal("no state sent")
		}
		restore()
		win.kmu.Lock()
		st := win.states[len(win.states)-1]
		win.kmu.Unlock()
		want := platform.TextInputURL
		if ios {
			want = platform.TextInputSearch
		}
		if st.Kind != want || st.Action != platform.ActionGo {
			t.Errorf("ios %v: kind %v action %v, want kind %v and Go", ios, st.Kind, st.Action, want)
		}
	}
}
