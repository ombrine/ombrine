package ui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// errWindow wraps a headless.Window to simulate a fatal backend
// disconnect (such as a Wayland protocol error): Close returns closeErr.
type errWindow struct {
	*headless.Window
	mu       sync.Mutex
	closeErr error
}

func (w *errWindow) Close() error {
	_ = w.Window.Close()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closeErr
}

// TestUncleanWindowClosePreservesSession checks that when the window
// backend disconnects with a fatal error (e.g. a Wayland protocol
// error), Run returns that error and leaves the saved session marked
// Running=true with the open tabs intact so the next launch offers to
// restore them.
func TestUncleanWindowClosePreservesSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>Search Results</title><input id="q" value="cats">`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()

	fatal := errors.New("wayland: protocol error on object 1, code 0: invalid object 35")
	ew := &errWindow{Window: headless.New(640, 480), closeErr: fatal}
	done := make(chan error, 1)
	go func() {
		done <- Run(Config{
			Width: 640, Height: 480, DPR: 1, Scripting: false, Quiet: true,
			Home: srv.URL, Profile: prof, Window: ew,
		})
	}()

	// Wait until the page has loaded and been rendered once, then
	// simulate an abrupt backend disconnect by closing the window.
	waitUntil(t, "page loaded", func() bool {
		return strings.HasPrefix(ew.Title(), "Search Results")
	})
	_ = ew.Window.Close()

	select {
	case runErr := <-done:
		if !errors.Is(runErr, fatal) {
			t.Fatalf("Run error = %v, want %v", runErr, fatal)
		}
	case <-time.After(uiWait):
		t.Fatal("timeout waiting for Run to exit after disconnect")
	}

	st := prof.LoadSessionState()
	if !st.Running {
		t.Fatalf("session Running = false after fatal backend error, want true (for crash recovery)")
	}
	if len(st.Windows) == 0 || len(st.Windows[0].Tabs) == 0 || st.Windows[0].Tabs[0].URL != srv.URL+"/" {
		t.Fatalf("saved session lost open tab: %+v", st.Windows)
	}
}

// serialPrimary verifies that ui's WritePrimary calls never overlap
// concurrently and always converge on the final selection text.
type serialPrimary struct {
	mu      sync.Mutex
	inCall  atomic.Int32
	overlap atomic.Bool
	last    string
	calls   int
}

func (s *serialPrimary) ReadPrimary() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, nil
}

func (s *serialPrimary) WritePrimary(text string) error {
	if s.inCall.Add(1) > 1 {
		s.overlap.Store(true)
	}
	time.Sleep(time.Millisecond)
	s.mu.Lock()
	s.last = text
	s.calls++
	s.mu.Unlock()
	s.inCall.Add(-1)
	return nil
}

func TestUIPrimaryWriterSerializesAndCoalesces(t *testing.T) {
	sp := &serialPrimary{}
	b := &Browser{primary: sp}
	const n = 40
	for i := 0; i < n; i++ {
		b.writePrimary(fmt.Sprintf("sel-%d", i))
	}
	waitUntil(t, "final primary text", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.last == fmt.Sprintf("sel-%d", n-1)
	})
	if sp.overlap.Load() {
		t.Fatal("WritePrimary calls overlapped concurrently")
	}
	// Verify the worker goroutine exited cleanly.
	waitUntil(t, "worker idle", func() bool {
		b.primW.mu.Lock()
		defer b.primW.mu.Unlock()
		return !b.primW.running
	})
}

// TestSearchBoxSelectionFlow loads a search results page and repeatedly
// selects the text in its search input with the mouse (modeling the
// reported YouTube search-box flow).
func TestSearchBoxSelectionFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		q := r.URL.Query().Get("search_query")
		fmt.Fprintf(w, `<!doctype html><html><head><title>Search</title></head><body style="margin:0">
			<form action="/results" method="get">
				<input id="search" name="search_query" value=%q style="position:absolute;left:20px;top:20px;width:300px;height:30px;font-size:16px">
			</form>
		</body></html>`, q)
	}))
	defer srv.Close()

	win := newFancy(600, 400, 1)
	prof := profile.OpenInMemory()

	done := make(chan error, 1)
	go func() {
		done <- Run(Config{
			Width: 600, Height: 400, DPR: 1, Scripting: false, Quiet: true,
			Home: srv.URL + "/results?search_query=golang+wayland", Profile: prof, Window: win,
		})
	}()
	t.Cleanup(func() {
		_ = win.Inject(platform.CloseEvent{})
		select {
		case <-done:
		case <-time.After(uiWait):
		}
	})

	waitUntil(t, "search page rendered", func() bool { return strings.HasPrefix(win.Title(), "Search") })
	time.Sleep(150 * time.Millisecond)

	// Select text in the search box several times with mouse drags
	// (chrome height is 70px at scale 1, input is at page y=20..50 -> window y=105).
	y := int(chromeH) + 35
	for round := 0; round < 5; round++ {
		x0 := 24 + round*4
		x1 := 240 - round*8
		_ = win.Inject(platform.MouseEvent{X: x0, Y: y, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown})
		for x := x0 + 10; x <= x1; x += 20 {
			_ = win.Inject(platform.MouseEvent{X: x, Y: y, Buttons: platform.ButtonsLeft, Kind: platform.MouseMove})
		}
		_ = win.Inject(platform.MouseEvent{X: x1, Y: y, Button: platform.ButtonLeft, Buttons: 0, Kind: platform.MouseUp})
		time.Sleep(30 * time.Millisecond)
	}

	waitUntil(t, "PRIMARY written from search box", func() bool {
		got, _ := win.ReadPrimary()
		return len(got) > 0
	})
	got, _ := win.ReadPrimary()
	if got == "" {
		t.Fatal("expected non-empty PRIMARY selection from search box")
	}
}

// TestSecondaryAndPrivateWindowUncleanClose verifies two multi-window disconnect
// invariants:
//  1. A fatal backend error in a secondary regular window propagates out of Run
//     (and keeps session Running=true for crash recovery) even when the first
//     window closes cleanly.
//  2. A fatal backend error in a private secondary window does NOT taint the
//     regular profile's session Running flag when the regular window closes cleanly.
func TestSecondaryAndPrivateWindowUncleanClose(t *testing.T) {
	t.Run("secondary_regular_propagates_error", func(t *testing.T) {
		dir := t.TempDir()
		prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer prof.Close()

		fatal := errors.New("wayland: secondary protocol error")
		w1 := headless.New(640, 480)
		w2 := &errWindow{Window: headless.New(640, 480), closeErr: fatal}
		var b0 *Browser
		ready := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- run(Config{
				Width: 640, Height: 480, DPR: 1, Scripting: false, Quiet: true,
				Home: "about:blank", Profile: prof, Window: w1,
				Dev: &DevHooks{NewWindow: func(title string, w, h int) (platform.Window, error) { return w2, nil }},
			}, func(b *Browser) {
				b0 = b
				close(ready)
			})
		}()
		<-ready
		var nb *Browser
		onUI(t, b0, func() {
			var err error
			nb, err = b0.openWindow(nil, nil)
			if err != nil {
				t.Errorf("openWindow: %v", err)
			}
		})
		if nb == nil {
			t.Fatal("secondary window did not open")
		}
		// Secondary window disconnects with fatal error; first window closes cleanly.
		_ = w2.Window.Close()
		waitUntil(t, "secondary exited", func() bool {
			b0.app.mu.Lock()
			defer b0.app.mu.Unlock()
			return len(b0.app.wins) == 1
		})
		_ = w1.Inject(platform.CloseEvent{})
		select {
		case runErr := <-done:
			if !errors.Is(runErr, fatal) {
				t.Fatalf("Run error = %v, want %v", runErr, fatal)
			}
		case <-time.After(uiWait):
			t.Fatal("timeout waiting for Run to exit")
		}
		if st := prof.LoadSessionState(); !st.Running {
			t.Fatal("regular session Running = false after secondary fatal error, want true")
		}
	})

	t.Run("private_window_error_does_not_taint_regular_session", func(t *testing.T) {
		dir := t.TempDir()
		prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer prof.Close()

		fatal := errors.New("wayland: private protocol error")
		w1 := headless.New(640, 480)
		wPriv := &errWindow{Window: headless.New(640, 480), closeErr: fatal}
		var b0 *Browser
		ready := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- run(Config{
				Width: 640, Height: 480, DPR: 1, Scripting: false, Quiet: true,
				Home: "about:blank", Profile: prof, Window: w1,
				Dev: &DevHooks{NewWindow: func(title string, w, h int) (platform.Window, error) { return wPriv, nil }},
			}, func(b *Browser) {
				b0 = b
				close(ready)
			})
		}()
		<-ready
		var pb *Browser
		onUI(t, b0, func() {
			var err error
			pb, err = b0.openPrivateWindow()
			if err != nil {
				t.Errorf("openPrivateWindow: %v", err)
			}
		})
		if pb == nil {
			t.Fatal("private window did not open")
		}
		_ = wPriv.Window.Close()
		waitUntil(t, "private exited", func() bool {
			b0.app.mu.Lock()
			defer b0.app.mu.Unlock()
			return len(b0.app.wins) == 1
		})
		_ = w1.Inject(platform.CloseEvent{})
		select {
		case runErr := <-done:
			if !errors.Is(runErr, fatal) {
				t.Fatalf("Run error = %v, want %v", runErr, fatal)
			}
		case <-time.After(uiWait):
			t.Fatal("timeout waiting for Run to exit")
		}
		if st := prof.LoadSessionState(); st.Running {
			t.Fatal("regular session Running = true after private window fatal error, want false")
		}
	})
}
