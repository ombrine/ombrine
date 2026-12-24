package tui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/download"
	"browser/netload"
	"browser/profile"
)

// featServer serves the pages of the text-mode feature tests.
func featServer(t *testing.T) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var got []string
	var pngBytes bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, color.RGBA{200, 0, 0, 255})
		}
	}
	png.Encode(&pngBytes, img)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RequestURI())
		mu.Unlock()
		if r.URL.Path == "/cat.png" {
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes.Bytes())
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<!doctype html><title>Home</title><p><a href="/one">first link</a> and <a href="/two">second link</a> and <a href="/three">third link</a></p>`)
		case "/one", "/two", "/three":
			io.WriteString(w, `<!doctype html><title>Page `+r.URL.Path[1:]+`</title><p>This is page `+r.URL.Path[1:]+`.</p>`)
		case "/wide":
			io.WriteString(w, `<!doctype html><title>Wide</title><pre>`+strings.Repeat("x", 140)+`ENDMARK</pre><p>after</p>`)
		case "/article":
			para := strings.Repeat("The quick brown fox jumps over the lazy dog, again and again, for the reader test. ", 6)
			io.WriteString(w, `<!doctype html><title>Story</title><nav><a href="/one">NAVLINK one</a> <a href="/two">NAVLINK two</a></nav>
<article><h1>The headline</h1><p>`+para+`</p><p>`+para+`</p><p>`+para+`</p><p>`+para+`</p><p>ARTICLEEND `+para+`</p></article>
<footer><a href="/three">FOOTERLINK</a></footer>`)
		case "/schemes":
			io.WriteString(w, `<!doctype html><title>Schemes</title><p><a href="file:///etc/passwd">filelink</a> <a href="about:settings">aboutlink</a> <a href="data:text/html,DATADOC">datalink</a> <a href="/one">weblink</a></p>`)
		case "/login":
			io.WriteString(w, `<!doctype html><title>Login</title><form action="/submit"><input name=user autofocus> <input type=submit value=Go></form>`)
		case "/form":
			io.WriteString(w, `<!doctype html><title>Form</title><form action="/submit"><input name=a value=alpha> <input name=b value=beta> <input type=submit value=Go></form>`)
		case "/submit":
			io.WriteString(w, `<!doctype html><title>Done</title><p>got `+htmlEscape(r.URL.RawQuery)+`</p>`)
		case "/img":
			io.WriteString(w, `<!doctype html><title>Img</title><p>before</p><p><img src="/cat.png" width=64 height=32 alt="cat"></p><p>after</p>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// replyTerm is a fake terminal that answers the image probe like the
// terminal described by answer (nil: answers nothing).
type replyTerm struct {
	*fakeTerm
	answer func(q []byte) string
}

func (r *replyTerm) Write(p []byte) (int, error) {
	n, err := r.fakeTerm.Write(p)
	if r.answer != nil {
		if a := r.answer(p); a != "" {
			r.send(a)
		}
	}
	return n, err
}

// startFeat starts the TUI with cfg (Term, Profile, Loader, Getenv filled
// in when empty).
func startFeat(t *testing.T, cfg Config, cols, rows int, gfx bool, answer func([]byte) string) *tuiRun {
	t.Helper()
	ft := newFakeTerm(cols, rows)
	ft.emu.gfx = gfx
	r := &tuiRun{t: t, ft: ft, done: make(chan error, 1)}
	cfg.Term = &replyTerm{fakeTerm: ft, answer: answer}
	if cfg.Profile == nil {
		cfg.Profile = profile.OpenInMemory()
	}
	if cfg.Loader == nil {
		cfg.Loader = netload.NewLoader()
	}
	if cfg.Getenv == nil {
		cfg.Getenv = sec3Env
	}
	if cfg.Colors == "" {
		cfg.Colors = "16"
	}
	go func() { r.done <- Run(cfg) }()
	t.Cleanup(func() {
		ft.inW.Close()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Error("TUI did not exit")
		}
	})
	return r
}

func TestTUITabs(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("first link")
	// no tab bar with one tab
	if sc := r.ft.emu.screen(); strings.Contains(sc, "1:Home") {
		t.Fatalf("tab bar with one tab:\n%s", sc)
	}
	r.ft.send("t")
	r.waitText("New tab URL:")
	r.ft.send(srv.URL + "/two\r")
	r.waitText("This is page two.")
	r.waitText("1:Home")
	r.waitText("2:Page two")
	r.ft.send("{")
	r.waitText("first link")
	r.waitRev("first link")
	// T: the current link in a background tab
	r.ft.send("T")
	r.waitText("opened in tab 3")
	r.waitText("3:Page one")
	if sc := r.ft.emu.screen(); !strings.Contains(sc, "first link") {
		t.Fatalf("T switched tabs:\n%s", sc)
	}
	r.ft.send("}")
	r.waitText("This is page two.")
	// Alt-t: the list; Enter switches
	r.ft.send("\x1bt")
	r.waitText("3: Page one")
	r.ft.send(keyDown + keyEnter)
	r.waitText("This is page one.")
	// W closes the current tab: back to a neighbour
	r.ft.send("W")
	r.wait("tab closed", func(sc string) bool {
		return !strings.Contains(sc, "3:Page one") && !strings.Contains(sc, "This is page one.")
	})
	r.ft.send("W")
	r.wait("tab bar gone", func(sc string) bool { return !strings.Contains(sc, "1:Home") && !strings.Contains(sc, "2:Page") })
	// the last tab asks before quitting
	r.ft.send("W")
	r.waitText("quit?")
	r.ft.send("n")
}

func TestTUIHints(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("first link")
	r.ft.send("f")
	r.waitText("Hints:")
	sc := r.ft.emu.screen()
	if !strings.Contains(sc, "airst link") || !strings.Contains(sc, "secopd link") && !strings.Contains(sc, "second link") {
		// labels a, s, d over the first cells
		if !strings.Contains(sc, "a") {
			t.Fatalf("no hint labels:\n%s", sc)
		}
	}
	r.ft.send("0") // matches no numbered hint: letters still work (review nx4 #14.4)
	r.waitText("no such hint")
	r.ft.send("s")
	r.waitText("This is page two.")
	r.ft.send(keyAltLeft)
	r.waitText("first link")
	// numbers: 3 is unique among 1..3
	r.ft.send("f3")
	r.waitText("This is page three.")
	r.ft.send(keyBackspace)
	r.waitText("first link")
	// Esc cancels
	r.ft.send("f")
	r.waitText("Hints:")
	r.ft.send(keyEsc)
	r.wait("hints gone", func(sc string) bool { return !strings.Contains(sc, "Hints:") })
}

func TestTUIHorizontalScroll(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/wide", 80, 24)
	r.waitText("xxxxxxxx")
	time.Sleep(200 * time.Millisecond)
	if sc := r.ft.emu.screen(); strings.Contains(sc, "ENDMARK") {
		t.Fatalf("wide line not cut:\n%s", sc)
	}
	r.waitText("All>") // more to the right
	r.ft.send(">>")
	r.waitText("ENDMARK")
	r.waitText("<All")
	r.ft.send("<")
	r.wait("back left", func(sc string) bool { return !strings.Contains(sc, "ENDMARK") })
	// the mouse wheel with Shift scrolls sideways
	for i := 0; i < 10; i++ {
		r.ft.send("\x1b[<69;10;10M") // Shift + wheel down
	}
	r.waitText("ENDMARK")
}

// TestTUIEnterKeepsValues: Enter in a field submits that field's own
// value (dogfood: Enter without typing wiped it, or sent the value typed
// into another field, even across origins).
func TestTUIEnterKeepsValues(t *testing.T) {
	srv, got := featServer(t)
	r := startTUI(t, srv.URL+"/form", 80, 24)
	r.waitText("alpha")
	r.waitText("text field")
	r.ft.send(keyEnter) // edit
	r.waitText("Editing")
	r.ft.send(keyEnter) // submit unchanged
	r.waitText("got a=alpha&b=beta")
	r.ft.send(keyAltLeft)
	r.waitText("alpha")
	r.waitText("text field")
	r.ft.send(keyEnter)
	r.waitText("Editing")
	r.ft.send("\x15SECRET") // Ctrl-U, then type
	r.waitText("SECRET")
	r.ft.send(keyTab)
	r.waitText("text field \"beta\"")
	r.ft.send(keyEnter)
	r.waitText("Editing")
	r.ft.send(keyEnter)
	r.waitText("got a=SECRET&b=beta")
	for _, u := range got() {
		if strings.Contains(u, "b=SECRET") || strings.Contains(u, "a=&") {
			t.Fatalf("wrong submission %q", u)
		}
	}
}

func TestTUIEscCancelsEdit(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/form", 80, 24)
	r.waitText("text field")
	r.ft.send(keyEnter + "zzz")
	r.waitText("alphazzz")
	r.ft.send(keyEsc)
	time.Sleep(300 * time.Millisecond)
	r.wait("cancelled", func(sc string) bool { return strings.Contains(sc, "alpha") && !strings.Contains(sc, "alphazzz") })
	time.Sleep(300 * time.Millisecond)
	if sc := r.ft.emu.screen(); strings.Contains(sc, "alphazzz") {
		t.Fatalf("Esc did not cancel:\n%s", sc)
	}
}

// TestTUIAutofocusKeepsCommands: on a page that autofocuses a field,
// letters are still commands (dogfood: H, g, Q were typed into it).
func TestTUIAutofocusKeepsCommands(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/login", 80, 24)
	r.waitText("text field")
	r.ft.send("g")
	r.waitText("URL:")
	r.ft.send(keyEsc)
	r.wait("prompt closed", func(sc string) bool { return !strings.Contains(sc, "URL:") })
	r.ft.send("q")
	r.waitText("quit?")
	r.ft.send("n")
	time.Sleep(200 * time.Millisecond)
	if sc := r.ft.emu.screen(); strings.Contains(sc, "gq") || strings.Contains(sc, "Editing") {
		t.Fatalf("keys went into the field:\n%s", sc)
	}
	// Ctrl-C cancels editing, Ctrl-Q asks to quit while editing
	r.ft.send("ixy")
	r.waitText("xy")
	r.ft.send("\x03")
	r.wait("cancelled", func(sc string) bool { return !strings.Contains(sc, "xy") })
	r.ft.send("i\x11")
	r.waitText("quit?")
	r.ft.send("n")
}

func TestTUIReader(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/article", 100, 40)
	r.waitText("NAVLINK one")
	r.ft.send("v")
	r.wait("reader view", func(sc string) bool {
		return strings.Contains(sc, "The headline") && !strings.Contains(sc, "NAVLINK") && strings.Contains(sc, "Reader")
	})
	r.ft.send("v")
	r.waitText("NAVLINK one")
	// -text -reader starts in it
	r2 := startFeat(t, Config{Home: srv.URL + "/article", Reader: true, Scripting: true}, 100, 40, false, nil)
	r2.wait("started in reader view", func(sc string) bool {
		return strings.Contains(sc, "The headline") && !strings.Contains(sc, "NAVLINK")
	})
}

// TestTUINewTabPolicy: T (and F, middle click) open a page's link as a
// navigation from that page: a web page cannot open file:, about: pages
// or data: documents in a new tab (review nx4 #2); http links still open.
func TestTUINewTabPolicy(t *testing.T) {
	srv, _ := featServer(t)
	r := startTUI(t, srv.URL+"/schemes", 100, 24)
	r.waitText("weblink")
	for i, name := range []string{"filelink", "aboutlink", "datalink"} {
		if i > 0 {
			r.ft.send(keyRight)
		}
		r.waitRev(name)
		r.ft.send("T")
		r.waitText("cannot open in a new tab")
		time.Sleep(300 * time.Millisecond)
		if sc := r.ft.emu.screen(); strings.Contains(sc, "2:") {
			t.Fatalf("%s opened a tab:\n%s", name, sc)
		}
	}
	r.ft.send(keyRight)
	r.waitRev("weblink")
	r.ft.send("T")
	r.waitText("opened in tab 2")
	r.waitText("2:Page one")
	if !openableInTab("file:///x", "file:///home/a.html") || openableInTab("about:settings", "https://a.example/") ||
		openableInTab("javascript:alert(1)", "about:blank") || !openableInTab("HTTPS://a.example/", "https://b.example/") {
		t.Fatal("openableInTab")
	}
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string {
		if k == "LANG" {
			return "en_US.UTF-8"
		}
		return m[k]
	}
}

// kittyAnswer answers the probe like kitty: graphics OK, cell size, DA1.
func kittyAnswer(q []byte) string {
	if bytes.Contains(q, []byte("\x1b[c")) {
		return "\x1b_Gi=31;OK\x1b\\\x1b[6;16;8t\x1b[?62;22c"
	}
	return ""
}

func TestTUIImagesKitty(t *testing.T) {
	srv, _ := featServer(t)
	r := startFeat(t, Config{Home: srv.URL + "/img", Images: true, Getenv: envOf(map[string]string{"TERM": "xterm-256color"})},
		80, 24, true, kittyAnswer)
	r.waitText("before")
	r.waitText("after")
	deadline := time.Now().Add(10 * time.Second)
	for len(r.ft.emu.shownImages()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no kitty image placed; screen:\n%s", r.ft.emu.screen())
		}
		time.Sleep(20 * time.Millisecond)
	}
	im := r.ft.emu.shownImages()[0]
	if im.proto != "kitty" || !strings.Contains(im.body, "c=8,r=2") || im.y < 1 {
		t.Fatalf("placement %+v", im)
	}
	if sc := r.ft.emu.screen(); strings.Contains(sc, "[cat]") {
		t.Fatalf("alt text over the image:\n%s", sc)
	}
	// i: images off, the [alt] box comes back and the placement goes
	r.ft.send("I")
	r.waitText("images off")
	r.waitText("[cat]")
	r.wait("placement removed", func(string) bool { return len(r.ft.emu.shownImages()) == 0 })
	r.ft.send("I")
	r.waitText("images on (kitty)")
	r.wait("placed again", func(string) bool { return len(r.ft.emu.shownImages()) > 0 })
	// a dialog box over the page hides the image
	r.ft.send("=")
	r.waitText("Page information")
	r.wait("hidden under the box", func(string) bool { return len(r.ft.emu.shownImages()) == 0 })
	r.ft.send(keyEsc)
	r.wait("shown again", func(string) bool { return len(r.ft.emu.shownImages()) > 0 })
}

func TestTUIImagesSixel(t *testing.T) {
	srv, _ := featServer(t)
	answer := func(q []byte) string {
		if bytes.Contains(q, []byte("\x1b[16t")) {
			return "\x1b[6;16;8t"
		}
		return ""
	}
	r := startFeat(t, Config{Home: srv.URL + "/img", Images: true, ImageProto: "sixel"}, 80, 24, true, answer)
	r.waitText("after")
	r.wait("sixel image", func(string) bool { return len(r.ft.emu.shownImages()) > 0 })
	im := r.ft.emu.shownImages()[0]
	if im.proto != "sixel" || !strings.Contains(im.body, "\"1;1;64;30") { // 8 cells x 8 px, 2 rows x 16 px cut to bands
		t.Fatalf("sixel %+v", im.body[:min(40, len(im.body))])
	}
}

func TestTUIImagesITerm2(t *testing.T) {
	srv, _ := featServer(t)
	r := startFeat(t, Config{Home: srv.URL + "/img", Images: true, ImageProto: "iterm2"}, 80, 24, true, nil)
	r.waitText("after")
	r.wait("iterm2 image", func(string) bool { return len(r.ft.emu.shownImages()) > 0 })
	im := r.ft.emu.shownImages()[0]
	if im.proto != "iterm2" || !strings.Contains(im.body, "width=8;height=2") {
		t.Fatalf("iterm2 %q", im.body[:min(80, len(im.body))])
	}
}

// TestTUIImagesUnsupported: a terminal that answers nothing (or must not
// be asked) gets [alt] boxes, no graphics, and no leftovers of the
// queries on the screen.
func TestTUIImagesUnsupported(t *testing.T) {
	srv, _ := featServer(t)
	for _, env := range []map[string]string{{"TERM": "xterm"}, {"TERM": "linux"}, {"TERM": "xterm-256color", "TMUX": "/tmp/t"}} {
		t.Run(env["TERM"]+env["TMUX"], func(t *testing.T) {
			r := startFeat(t, Config{Home: srv.URL + "/img", Images: true, Getenv: envOf(env)}, 80, 24, false, nil)
			sc := r.waitText("[cat]")
			r.waitText("after")
			time.Sleep(300 * time.Millisecond)
			sc = r.ft.emu.screen()
			for _, junk := range []string{"Gi=31", "AAAA", "+q544E", "[>0q"} {
				if strings.Contains(sc, junk) {
					t.Fatalf("query left on the screen (%q):\n%s", junk, sc)
				}
			}
			raw := r.ft.emu.rawBytes()
			for _, g := range []string{"\x1b_Ga=", "\x1b]1337;", "q\"1;1;"} {
				if bytes.Contains(raw, []byte(g)) {
					t.Fatalf("graphics %q sent to a terminal without them", g)
				}
			}
			if env["TERM"] != "xterm" && bytes.Contains(raw, []byte("\x1b_G")) {
				t.Fatal("probe sent to a terminal that must not be asked")
			}
			r.ft.send("I")
			r.waitText("no inline images")
		})
	}
}

func TestHintLabels(t *testing.T) {
	l := hintLabels(3, hintAlphabet)
	if strings.Join(l, ",") != "a,s,d" {
		t.Fatal(l)
	}
	l = hintLabels(20, hintAlphabet)
	seen := map[string]bool{}
	for _, s := range l {
		if len(s) != 2 || seen[s] {
			t.Fatalf("labels %v", l)
		}
		seen[s] = true
	}
	if n := len(hintLabels(maxHints, hintAlphabet)[0]); n > 4 {
		t.Fatalf("labels of %d letters", n)
	}
}

func TestProgressLine(t *testing.T) {
	if s := progressLine(nil); s != "" {
		t.Fatal(s)
	}
	list := []download.Item{
		{Name: "done.zip", State: download.StateComplete},
		{Name: "big.iso", State: download.StateInProgress, Received: 50 << 20, Total: 200 << 20, Speed: 2 << 20},
		{Name: "other", State: download.StateInProgress, Received: 3000, Total: -1},
	}
	if s := progressLine(list); s != "↓ big.iso 25% 2.0 MB/s +1" {
		t.Fatalf("%q", s)
	}
}
