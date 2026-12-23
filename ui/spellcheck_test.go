package ui

import (
	"image"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
	"browser/spell"
)

const spellTestAff = `SET UTF-8
TRY esianrtolcdugmphbyfvkwzESIANRTOLCDUGMPHBYFVKWZ'
SFX S Y 1
SFX S 0 s .
`

const spellTestDic = `8
hello
world
the
cat/S
quick
brown
fox
type
`

// useTestSpell makes new spell managers use a small English dictionary
// (as a system dictionary) and no downloads.
func useTestSpell(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "en_US.aff"), []byte(spellTestAff), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "en_US.dic"), []byte(spellTestDic), 0o644); err != nil {
		t.Fatal(err)
	}
	oldNew, oldLangs := newSpellManager, spellOSLanguages
	newSpellManager = func(prof *profile.Profile, _ bool) *spell.Manager {
		return spell.NewManager(spell.ManagerConfig{ExtraDirs: []string{dir}})
	}
	spellOSLanguages = func() []string { return []string{"en-US", "en"} }
	t.Cleanup(func() { newSpellManager, spellOSLanguages = oldNew, oldLangs })
}

func rightClick(win *fancyWindow, x, y int) {
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
}

// menuLabels returns the open list menu's labels ("" if none).
func menuLabels(t *testing.T, b *Browser) []string {
	var out []string
	onUI(t, b, func() {
		if m := b.fx.menu; m != nil {
			for _, e := range m.entries {
				if e.sep {
					out = append(out, "-")
				} else {
					out = append(out, e.label)
				}
			}
		}
	})
	return out
}

// clickMenuEntry clicks the open menu's row with label.
func clickMenuEntry(t *testing.T, b *Browser, win *fancyWindow, label string) {
	t.Helper()
	var x, y int
	found := false
	onUI(t, b, func() {
		m := b.fx.menu
		if m == nil {
			return
		}
		for i, r := range m.rows() {
			if m.entries[i].label == label {
				x, y = int((r.Min.X+20)*b.scale), int((r.Min.Y+r.H()/2)*b.scale)
				found = true
			}
		}
	})
	if !found {
		t.Fatalf("no menu entry %q in %v", label, menuLabels(t, b))
	}
	click(win, x, y)
}

func redCount(img *image.RGBA, r image.Rectangle) int {
	n := 0
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.R > 180 && c.G < 120 && c.B < 120 {
				n++
			}
		}
	}
	return n
}

func TestSpellContextMenuFlow(t *testing.T) {
	useTestSpell(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>spell</title><body style="margin:0;font:16px sans-serif">
<textarea id=t style="position:absolute;left:20px;top:20px;width:400px;height:60px;font:16px/20px sans-serif;padding:2px;border:1px solid #888" oninput="document.title='v:'+this.value"></textarea>
<p style="position:absolute;top:200px;left:20px">plain text</p>`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "spell") })
	var sm *spell.Manager
	onUI(t, b, func() { sm = b.spell.m })
	if sm == nil {
		t.Fatal("no spell manager")
	}
	waitUntil(t, "dictionary ready", func() bool { return sm.Checker() != nil })

	var ch int
	onUI(t, b, func() { ch = b.ch })
	click(win, 100, ch+40)
	for _, r := range "helo the wrld " {
		k := string(r)
		win.Inject(platform.KeyEvent{Key: k, Text: k, Down: true})
		win.Inject(platform.KeyEvent{Key: k})
	}
	waitUntil(t, "typed", func() bool { return strings.HasPrefix(win.Title(), "v:helo the wrld ") })
	field := image.Rect(20, ch+20, 430, ch+90)
	waitUntil(t, "red squiggles", func() bool { return redCount(win.Image(), field) > 20 })
	saveShot(t, win, "spell-underline.png")

	// right click on "helo": suggestions first
	rightClick(win, 35, ch+33)
	waitUntil(t, "context menu", func() bool { return len(menuLabels(t, b)) > 0 })
	labels := menuLabels(t, b)
	if labels[0] != "hello" || !hasLabel(labels, "Add to dictionary") || !hasLabel(labels, "Cut") || !hasLabel(labels, "Paste") || !hasLabel(labels, "Select all") {
		t.Fatalf("menu = %v", labels)
	}
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "spell-menu.png")
	clickMenuEntry(t, b, win, "hello")
	waitUntil(t, "replaced", func() bool { return strings.HasPrefix(win.Title(), "v:hello the wrld ") })

	// "Add to dictionary" on wrld: the marker goes away
	var wx int
	onUI(t, b, func() {
		// "hello the " is 10 characters; measure roughly: 16px sans ≈ 8px/char
		wx = 23 + 10*8 + 10
	})
	rightClick(win, wx, ch+33)
	waitUntil(t, "context menu 2", func() bool { return len(menuLabels(t, b)) > 0 })
	labels = menuLabels(t, b)
	if !hasLabel(labels, "Add to dictionary") {
		t.Fatalf("menu on wrld = %v", labels)
	}
	clickMenuEntry(t, b, win, "Add to dictionary")
	waitUntil(t, "word added", func() bool { return sm.HasWord("wrld") })
	waitUntil(t, "no squiggles", func() bool { return redCount(win.Image(), field) == 0 })

	// page context menu
	rightClick(win, 40, ch+210)
	waitUntil(t, "page menu", func() bool { return len(menuLabels(t, b)) > 0 })
	labels = menuLabels(t, b)
	if labels[0] != "Back" || !hasLabel(labels, "Reload") || hasLabel(labels, "Cut") {
		t.Fatalf("page menu = %v", labels)
	}
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "page-menu.png")
	pressKey(win, "Escape", 0)
	waitUntil(t, "menu closed", func() bool { return len(menuLabels(t, b)) == 0 })

	// the settings section turns checking off
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs(), Token: "x"}
	html := string(renderSpellSettings(c))
	for _, want := range []string{"English (United States)", "wrld", "Add a language", "LicenseRef-SCOWL"} {
		if !strings.Contains(html, want) {
			t.Errorf("settings section lacks %q", want)
		}
	}
	if msg := spellSettingsAction(c, url.Values{"op": {"toggle"}}); msg != "Saved." {
		t.Errorf("toggle: %q", msg)
	}
	waitUntil(t, "disabled", func() bool { return !sm.Enabled() })
	if on, _ := readSpellPrefs(prof.Prefs()); on {
		t.Error("prefs still on")
	}
	spellSettingsAction(c, url.Values{"op": {"remove-word"}, "word": {"wrld"}})
	if sm.HasWord("wrld") {
		t.Error("word not removed")
	}
	if msg := spellSettingsAction(c, url.Values{"op": {"add-word"}, "word": {"two words"}}); !strings.HasPrefix(msg, "Not a valid") {
		t.Errorf("invalid word accepted: %q", msg)
	}
	if msg := spellSettingsAction(c, url.Values{"op": {"add-lang"}, "lang": {"xx-bogus"}}); msg != "Unknown language." {
		t.Errorf("bogus language: %q", msg)
	}
	spellSettingsAction(c, url.Values{"op": {"add-lang"}, "lang": {"fr-FR"}})
	if _, langs := readSpellPrefs(prof.Prefs()); strings.Join(langs, ",") != "en-US,fr-FR" {
		t.Errorf("langs = %v", langs)
	}
	quitUI(t, win, done)
}

func hasLabel(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

// TestSpellRealDictionaries runs with downloaded catalog dictionaries
// (SPELL_DICT_DIR/<lang dir>/<id>.aff, as the spell tests use) and saves
// screenshots with UI_SHOT_DIR.
func TestSpellRealDictionaries(t *testing.T) {
	root := os.Getenv("SPELL_DICT_DIR")
	if root == "" {
		t.Skip("SPELL_DICT_DIR not set")
	}
	oldNew, oldLangs := newSpellManager, spellOSLanguages
	newSpellManager = func(prof *profile.Profile, _ bool) *spell.Manager {
		return spell.NewManager(spell.ManagerConfig{ExtraDirs: []string{filepath.Join(root, "en"), filepath.Join(root, "fr_FR", "dictionaries")}})
	}
	spellOSLanguages = func() []string { return []string{"en-US", "fr-FR"} }
	defer func() { newSpellManager, spellOSLanguages = oldNew, oldLangs }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>spell real</title><body style="margin:20px;font:16px sans-serif">
<p>Textarea:</p><textarea id=t style="width:500px;height:70px;font:16px/22px sans-serif"></textarea>
<p>Contenteditable (lang=fr):</p><div contenteditable lang=fr style="border:1px solid #888;padding:6px;width:500px">Je voudrais apeller mon ami demain matin.</div>
<p>Input with spellcheck=false:</p><input spellcheck=false value="Thsi is not chekced" style="width:300px">`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	if err := writeSpellPrefs(prof.Prefs(), true, []string{"en-US", "fr"}); err != nil {
		t.Fatal(err)
	}
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "spell real") })
	var sm *spell.Manager
	onUI(t, b, func() { sm = b.spell.m })
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ready := 0
		for _, s := range sm.Status() {
			if s.State == spell.LangReady {
				ready++
			}
		}
		if ready == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("status: %+v", sm.Status())
	var ch int
	onUI(t, b, func() { ch = b.ch })
	// focus the contenteditable first (its markers stay after blur)
	click(win, 300, ch+190)
	time.Sleep(300 * time.Millisecond)
	click(win, 200, ch+80)
	for _, r := range "Teh quick brwon fox jumsp over the lazy dgo. Recieve the pakage tomorow. " {
		k := string(r)
		win.Inject(platform.KeyEvent{Key: k, Text: k, Down: true})
		win.Inject(platform.KeyEvent{Key: k})
	}
	time.Sleep(1500 * time.Millisecond)
	saveShot(t, win, "real-underlines.png")
	rightClick(win, 35, ch+68)
	waitUntil(t, "context menu", func() bool { return len(menuLabels(t, b)) > 0 })
	t.Logf("menu on Teh: %v", menuLabels(t, b))
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "real-menu.png")
	pressKey(win, "Escape", 0)
	onUI(t, b, func() { b.openSettings("about:settings#spellcheck") })
	waitUntil(t, "settings", func() bool { return strings.HasPrefix(win.Title(), "Settings") })
	time.Sleep(1000 * time.Millisecond)
	saveShot(t, win, "settings-spellcheck.png")
	quitUI(t, win, done)
}
