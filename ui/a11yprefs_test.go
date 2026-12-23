package ui

import (
	"context"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
)

func TestCaretBrowsingAndMediaPrefs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Caret</title><p>Hello caret</p>`))
	}))
	defer srv.Close()
	win := headless.New(800, 600)
	bch := make(chan *Browser, 1)
	done := make(chan error, 1)
	go func() {
		done <- run(Config{Window: win, Home: srv.URL + "/", Width: 800, Height: 530}, func(b *Browser) { bch <- b })
	}()
	b := <-bch
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.HasPrefix(win.Title(), "Caret") {
		time.Sleep(20 * time.Millisecond)
	}
	// the active tab's page, read on the ui goroutine
	page := func() *engine.Page {
		ch := make(chan *engine.Page, 1)
		b.postUser(func() { ch <- b.cur().page })
		return <-ch
	}
	inPage := func(fn func(d *engine.Doc)) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !page().Do(ctx, fn) {
			t.Fatal("Do failed")
		}
	}
	key := func(k string, m platform.Mods) {
		win.Inject(platform.KeyEvent{Key: k, Mods: m, Down: true})
		win.Inject(platform.KeyEvent{Key: k, Mods: m})
	}
	caret := func() string {
		s := "none"
		for i := 0; i < 100; i++ {
			inPage(func(d *engine.Doc) {
				if n, off, ok := d.CaretBrowsePos(); ok {
					s = n.Data + "@" + string(rune('0'+off))
				}
			})
			if s != "none" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		return s
	}
	// F7 asks first, as Chrome: Escape keeps caret browsing off
	dialogTitle := func() string {
		ch := make(chan string, 1)
		b.postUser(func() {
			if d := b.cur().dialog; d != nil {
				ch <- d.title
			} else {
				ch <- ""
			}
		})
		return <-ch
	}
	waitDialog := func(want string) {
		t.Helper()
		for i := 0; i < 250 && dialogTitle() != want; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if got := dialogTitle(); got != want {
			t.Fatalf("dialog %q, want %q", got, want)
		}
	}
	key("F7", 0)
	waitDialog(caretDialogTitle)
	key("Escape", 0)
	waitDialog("")
	on := true
	inPage(func(d *engine.Doc) { on = d.CaretBrowsing() })
	if on {
		t.Fatal("caret browsing on after Cancel")
	}
	key("F7", 0)
	waitDialog(caretDialogTitle)
	key("Enter", 0) // Turn on
	waitDialog("")
	if got := caret(); got != "Hello caret@0" {
		t.Fatalf("caret after F7: %s", got)
	}
	key("ArrowRight", 0)
	time.Sleep(100 * time.Millisecond)
	if got := caret(); got != "Hello caret@1" {
		t.Errorf("caret after ArrowRight: %s", got)
	}
	// a new tab starts with caret browsing on
	key("t", platform.ModCtrl)
	time.Sleep(200 * time.Millisecond)
	on = false
	inPage(func(d *engine.Doc) { on = d.CaretBrowsing() })
	if !on {
		t.Errorf("new tab without caret browsing")
	}
	// OS preference changes reach every tab
	b.post(func() { b.setMediaPrefs(engine.MediaPrefs{ReducedMotion: true, Contrast: "more"}) })
	var got engine.MediaPrefs
	for i := 0; i < 100; i++ {
		inPage(func(d *engine.Doc) { got = d.MediaPrefs() })
		if got.ReducedMotion {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !got.ReducedMotion || got.Contrast != "more" {
		t.Errorf("media prefs %+v", got)
	}
	key("q", platform.ModCtrl)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl+Q did not quit")
	}
}

func TestMediaPrefsFromPlatform(t *testing.T) {
	m := mediaPrefsFrom(platform.AccessibilityPrefs{ForcedColors: true, Contrast: "more",
		Palette: &platform.ForcedPalette{Canvas: color.RGBA{1, 2, 3, 255}}})
	if !m.ForcedColors || m.Palette == nil || m.Palette.Canvas.R != 1 || m.Contrast != "more" {
		t.Fatalf("%+v", m)
	}
}
