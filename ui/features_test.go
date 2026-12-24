package ui

import (
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// fancyWindow is a headless window with the optional platform
// interfaces (scale, fullscreen, PRIMARY, IME).
type fancyWindow struct {
	*headless.Window
	scale float64

	mu        sync.Mutex
	fs        bool
	primary   string
	imeRect   image.Rectangle
	inline    bool
	icon      image.Image
	fsLimit   bool // SetFullscreen resizes the window like a WM would
	normalW   int
	normalH   int
	primaryCh chan string
}

func newFancy(w, h int, scale float64) *fancyWindow {
	return &fancyWindow{Window: headless.New(w, h), scale: scale, normalW: w, normalH: h, primaryCh: make(chan string, 16)}
}

func (f *fancyWindow) ScaleFactor() float64 { return f.scale }
func (f *fancyWindow) IsFullscreen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fs
}
func (f *fancyWindow) SetFullscreen(on bool) error {
	f.mu.Lock()
	f.fs = on
	f.mu.Unlock()
	w, h := f.normalW, f.normalH
	if on {
		w, h = f.normalW+100, f.normalH+100
	}
	return f.Resize(w, h)
}
func (f *fancyWindow) ReadPrimary() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.primary, nil
}
func (f *fancyWindow) WritePrimary(s string) error {
	f.mu.Lock()
	f.primary = s
	f.mu.Unlock()
	select {
	case f.primaryCh <- s:
	default:
	}
	return nil
}
func (f *fancyWindow) SetTextInputRect(r image.Rectangle) {
	f.mu.Lock()
	f.imeRect = r
	f.mu.Unlock()
}
func (f *fancyWindow) SetPreeditInline(on bool) {
	f.mu.Lock()
	f.inline = on
	f.mu.Unlock()
}
func (f *fancyWindow) SetIcon(img image.Image) error {
	f.mu.Lock()
	f.icon = img
	f.mu.Unlock()
	return nil
}

const addrX = 6 + 3*btnW + 8

// uiWait bounds the tests' waits for the UI and its pages: generous,
// since waits end as soon as their condition holds and a loaded machine
// (go test ./... runs many packages at once) can stall them for seconds.
const uiWait = 30 * time.Second * raceSlowdown

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(uiWait)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// saveShot writes the window image when $UI_SHOT_DIR is set (visual checks).
func saveShot(t *testing.T, win *fancyWindow, name string) {
	dir := os.Getenv("UI_SHOT_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, win.Image())
}

func TestUIScaleFullscreenIMEAndBookmarks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Scaled</title><body style="margin:0;background:rgb(0,0,200)"><div style="width:100px;height:100px;background:rgb(200,0,0)"></div>`))
	}))
	defer srv.Close()
	win := newFancy(800, 600, 2)
	prof := profile.OpenInMemory()
	done := make(chan error, 1)
	go func() { done <- Run(Config{Window: win, Home: srv.URL + "/", Profile: prof}) }()
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Scaled") })
	ch := int(chromeH * 2) // chrome is drawn at the window's scale
	// default zoom = scale: the 100px CSS box is 200 device px tall
	waitUntil(t, "scaled page", func() bool {
		img := win.Image()
		return img.RGBAAt(150, ch+150) == (color.RGBA{200, 0, 0, 255}) && img.RGBAAt(250, ch+150) == (color.RGBA{0, 0, 200, 255})
	})
	if c := win.Image().RGBAAt(150, ch-10); c == (color.RGBA{200, 0, 0, 255}) {
		t.Errorf("chrome not drawn at 2x height")
	}
	win.mu.Lock()
	inline := win.inline
	win.mu.Unlock()
	if !inline {
		t.Errorf("SetPreeditInline(true) not called")
	}
	saveShot(t, win, "ui-scale2.png")

	key := func(k, text string, m platform.Mods) {
		win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
		win.Inject(platform.KeyEvent{Key: k, Mods: m})
	}
	// Ctrl+D bookmarks the page
	key("d", "", accelMod())
	waitUntil(t, "bookmark", func() bool { _, ok := prof.Bookmarks().Find(srv.URL + "/"); return ok })

	// IME preedit in the address bar
	key("l", "", accelMod())
	key("End", "", 0)
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionStart})
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "にほん", Cursor: len("にほん")})
	waitUntil(t, "ime rect", func() bool {
		win.mu.Lock()
		defer win.mu.Unlock()
		return win.imeRect.Min.Y > int(tabH*2) && win.imeRect.Max.Y < ch
	})
	// the preedit is drawn (underlined) in the focused address bar
	waitUntil(t, "preedit drawn", func() bool {
		img := win.Image()
		// focus ring colour around the address bar
		for x := int(addrX * 2); x < int(addrX*2)+40; x++ {
			for y := int(tabH * 2); y < ch; y++ {
				if c := img.RGBAAt(x, y); c.B > 200 && c.R < 60 {
					return true
				}
			}
		}
		return false
	})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "ui-ime-addressbar.png")
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionEnd})
	key("Escape", "", 0)

	// PRIMARY: selecting the address text (Ctrl+L selects all) publishes it
	key("l", "", accelMod())
	key("End", "", platform.ModShift) // keyboard selection change
	key("Home", "", platform.ModShift)
	select {
	case s := <-win.primaryCh:
		if !strings.HasPrefix(s, "http://127.0.0.1") {
			t.Errorf("PRIMARY = %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("address-bar selection not written to PRIMARY")
	}
	key("Escape", "", 0)

	// F11: fullscreen hides the chrome; Escape leaves it
	key("F11", "", 0)
	waitUntil(t, "fullscreen page at the top", func() bool {
		return win.Image().RGBAAt(150, 10) == (color.RGBA{200, 0, 0, 255})
	})
	saveShot(t, win, "ui-fullscreen.png")
	key("Escape", "", 0)
	waitUntil(t, "chrome back", func() bool {
		return win.Image().RGBAAt(150, 10) != (color.RGBA{200, 0, 0, 255})
	})

	// ScaleEvent: back to 1x keeps the relative zoom (100%)
	win.scale = 1
	win.Inject(platform.ScaleEvent{Scale: 1})
	waitUntil(t, "1x page", func() bool {
		img := win.Image()
		c1 := int(chromeH)
		return img.RGBAAt(50, c1+50) == (color.RGBA{200, 0, 0, 255}) && img.RGBAAt(150, c1+50) == (color.RGBA{0, 0, 200, 255})
	})
	key("q", "", accelMod())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not quit")
	}
}

func TestUIPageIME(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>IME</title><body style="margin:20px;font:20px sans-serif"><input id=t size=24 value="abc" style="font-size:20px"><pre id=log></pre>
<script>for (const t of ['compositionstart','compositionupdate','compositionend']) document.addEventListener(t, e => { document.getElementById('log').textContent += e.type + ':' + e.data + '\n'; });</script>`))
	}))
	defer srv.Close()
	win := newFancy(700, 400, 1)
	done := make(chan error, 1)
	go func() { done <- Run(Config{Window: win, Home: srv.URL + "/", Scripting: true, Quiet: true}) }()
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "IME") })
	time.Sleep(200 * time.Millisecond)
	// click into the input (20px margin, below the chrome)
	y := int(chromeH) + 34
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	win.Inject(platform.KeyEvent{Key: "End", Down: true})
	win.Inject(platform.KeyEvent{Key: "End"})
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionStart})
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "かんじ", Cursor: len("かんじ")})
	// the IME is told where the caret is (window device px, below the chrome)
	waitUntil(t, "page caret rect", func() bool {
		win.mu.Lock()
		defer win.mu.Unlock()
		return win.imeRect.Min.Y > int(chromeH) && win.imeRect.Min.X > 20
	})
	time.Sleep(300 * time.Millisecond)
	saveShot(t, win, "ui-ime-page.png")
	win.Inject(platform.CompositionEvent{Kind: platform.CompositionEnd})
	win.Inject(platform.KeyEvent{Key: "漢字", Text: "漢字", Down: true})
	win.Inject(platform.KeyEvent{Key: "漢字"})
	time.Sleep(300 * time.Millisecond)
	saveShot(t, win, "ui-ime-page-committed.png")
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
