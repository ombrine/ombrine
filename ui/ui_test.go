package ui

import (
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
)

func TestInputToURL(t *testing.T) {
	cases := map[string]string{
		"example.com":         "https://example.com",
		"http://x.org/a":      "http://x.org/a",
		"localhost:8080/x":    "http://localhost:8080/x",
		"golang tutorial":     "https://s.example/?q=golang+tutorial",
		"about:blank":         "about:blank",
		"/tmp/some file.html": "file:///tmp/some%20file.html",
		"data:text/html,hi":   "data:text/html,hi",
		"singleword":          "https://s.example/?q=singleword",
	}
	for in, want := range cases {
		if got := InputToURL(in, "https://s.example/?q="); got != want {
			t.Errorf("InputToURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBrowserHeadlessWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/two" {
			w.Write([]byte(`<title>Second</title><body style="background:rgb(0,200,0)">two`))
			return
		}
		w.Write([]byte(`<title>First page</title><body style="background:rgb(200,0,0)">one`))
	}))
	defer srv.Close()
	win := headless.New(800, 600)
	done := make(chan error, 1)
	go func() { done <- Run(Config{Window: win, Home: srv.URL + "/one", Width: 800, Height: 530}) }()
	waitTitle := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if strings.HasPrefix(win.Title(), want) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("title %q, want %q", win.Title(), want)
	}
	waitTitle("First page")
	// page pixels below the chrome
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && win.Image().RGBAAt(400, 300) != (color.RGBA{200, 0, 0, 255}) {
		time.Sleep(20 * time.Millisecond)
	}
	if c := win.Image().RGBAAt(400, 300); c != (color.RGBA{200, 0, 0, 255}) {
		t.Errorf("page pixel %v", c)
	}
	if c := win.Image().RGBAAt(400, 5); c == (color.RGBA{200, 0, 0, 255}) {
		t.Errorf("chrome not drawn")
	}
	key := func(k, text string, m platform.Mods) {
		win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
		win.Inject(platform.KeyEvent{Key: k, Mods: m})
	}
	key("l", "l", accelMod())
	for _, r := range srv.URL + "/two" {
		key(string(r), string(r), 0)
	}
	key("Enter", "", 0)
	waitTitle("Second")
	if accelMod() == platform.ModMeta {
		key("[", "[", platform.ModMeta) // Back: ⌘[ on macOS
	} else {
		key("ArrowLeft", "", platform.ModAlt)
	}
	waitTitle("First page")
	key("t", "t", accelMod())
	waitTitle("New Tab")
	// Ctrl+Shift+D: forced dark reading mode (the new tab page gets a
	// dark canvas), and back; sampled in the page margin, left of the new
	// tab page's centred content
	waitPixel := func(ok func(c color.RGBA) bool, what string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !ok(win.Image().RGBAAt(10, 300)) {
			time.Sleep(20 * time.Millisecond)
		}
		if c := win.Image().RGBAAt(10, 300); !ok(c) {
			t.Errorf("%s: page pixel %v", what, c)
		}
	}
	waitPixel(func(c color.RGBA) bool { return c == color.RGBA{255, 255, 255, 255} }, "blank tab")
	key("D", "", accelMod()|platform.ModShift)
	waitPixel(func(c color.RGBA) bool { return c.R < 60 && c.G < 60 && c.B < 60 }, "forced dark")
	key("D", "", accelMod()|platform.ModShift)
	waitPixel(func(c color.RGBA) bool { return c == color.RGBA{255, 255, 255, 255} }, "dark mode off")
	key("w", "w", accelMod())
	waitTitle("First page")
	key("q", "q", accelMod())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl+Q did not quit")
	}
}
