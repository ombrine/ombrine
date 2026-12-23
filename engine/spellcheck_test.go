package engine

import (
	"context"
	"image"
	"strings"
	"sync"
	"testing"
	"unicode"

	"browser/platform"
)

// fakeSpell marks the words of bad (lowercase) and suggests fixes.
type fakeSpell struct {
	mu    sync.Mutex
	bad   map[string]string // word -> suggestion
	gen   uint64
	langs []string
	calls int
	texts []string
}

func newFakeSpell() *fakeSpell {
	return &fakeSpell{bad: map[string]string{"teh": "the", "wrold": "world", "speling": "spelling"}, gen: 1}
}

func (f *fakeSpell) Misspelled(text, lang string) [][2]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.langs = append(f.langs, lang)
	f.texts = append(f.texts, text)
	var out [][2]int
	start := -1
	flush := func(end int) {
		if start >= 0 {
			if _, ok := f.bad[strings.ToLower(text[start:end])]; ok {
				out = append(out, [2]int{start, end})
			}
		}
		start = -1
	}
	for i, r := range text {
		if unicode.IsLetter(r) {
			if start < 0 {
				start = i
			}
		} else {
			flush(i)
		}
	}
	flush(len(text))
	return out
}

func (f *fakeSpell) Suggest(word, lang string, max int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.bad[strings.ToLower(word)]; ok {
		return []string{s, s + "s"}
	}
	return nil
}

func (f *fakeSpell) Generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

func (f *fakeSpell) setBad(w, s string) {
	f.mu.Lock()
	if s == "" {
		delete(f.bad, w)
	} else {
		f.bad[w] = s
	}
	f.gen++
	f.mu.Unlock()
}

func (f *fakeSpell) lastLang() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.langs) == 0 {
		return "<none>"
	}
	return f.langs[len(f.langs)-1]
}

type ctxRecorder struct {
	mu sync.Mutex
	m  []ContextMenu
}

func (c *ctxRecorder) add(m ContextMenu) { c.mu.Lock(); c.m = append(c.m, m); c.mu.Unlock() }
func (c *ctxRecorder) last() (ContextMenu, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) == 0 {
		return ContextMenu{}, false
	}
	return c.m[len(c.m)-1], true
}

func spellPage(t *testing.T, body string) (*testPage, *fakeSpell, *ctxRecorder) {
	t.Helper()
	fs := newFakeSpell()
	cr := &ctxRecorder{}
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><style>html,body{margin:0}body{font:16px/20px sans-serif}
textarea,input,div{font:16px/20px sans-serif}</style></head><body>` + body + `</body></html>`})
	tp := newTestPage(t, false, func(c *Config) {
		c.Spell = fs
		c.OnContextMenu = cr.add
		c.Clipboard = &memClip{}
	})
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	return tp, fs, cr
}

// spellRanges returns the markers of the element with id (loop goroutine).
func spellRanges(d *Doc, id string) ([][2]int, bool) {
	n := d.Document().GetElementByID(id)
	if n == nil {
		return nil, false
	}
	f := d.ds.spell.fields[n]
	if f == nil {
		return nil, false
	}
	return f.ranges, !f.pending
}

func waitRanges(tp *testPage, id string, want string) {
	tp.t.Helper()
	tp.waitFor(id+" markers "+want, func(d *Doc) bool {
		r, done := spellRanges(d, id)
		return done && fmtRanges(r) == want
	})
}

func fmtRanges(r [][2]int) string {
	var b strings.Builder
	for _, x := range r {
		b.WriteString("[")
		b.WriteString(itoa(x[0]))
		b.WriteString(",")
		b.WriteString(itoa(x[1]))
		b.WriteString("]")
	}
	return b.String()
}

// redPixels counts strongly red pixels in r of img.
func redPixels(img *image.RGBA, r image.Rectangle) int {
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

func (tp *testPage) boxOf(id string) image.Rectangle {
	tp.t.Helper()
	var r image.Rectangle
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID(id)
		bb, ok := d.Layout().BorderBox(n)
		if ok {
			sx, sy := d.Scroll()
			r = image.Rect(int(bb.Min.X-sx), int(bb.Min.Y-sy), int(bb.Max.X-sx), int(bb.Max.Y-sy))
		}
	})
	return r
}

func TestSpellTextareaMarkers(t *testing.T) {
	tp, fs, _ := spellPage(t, `<textarea id=t lang=fr-CA cols=40 rows=3></textarea>`)
	tp.click("t")
	tp.typeText("teh cat ")
	waitRanges(tp, "t", "[0,3]")
	if l := fs.lastLang(); l != "fr-CA" {
		t.Errorf("lang = %q, want fr-CA", l)
	}
	img, err := tp.Screenshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := redPixels(img, tp.boxOf("t")); n < 5 {
		t.Errorf("no red squiggle painted (%d red pixels)", n)
	}
	// the word being typed is not marked until the caret leaves it
	tp.typeText("wrold")
	waitRanges(tp, "t", "[0,3][8,13]")
	tp.do(func(d *Doc) {
		f := d.ds.spell.fields[d.Document().GetElementByID("t")]
		if v := d.ds.spellVisible(f, true, 13); len(v) != 1 {
			t.Errorf("visible while typing = %v, want only teh", v)
		}
	})
	// incremental: editing the second paragraph keeps the first marker
	tp.key("Enter", 0)
	tp.typeText("speling ok")
	waitRanges(tp, "t", "[0,3][8,13][14,21]")
	// a dictionary change rechecks
	fs.setBad("teh", "")
	tp.do(func(d *Doc) { d.ds.p.dirty = true })
	waitRanges(tp, "t", "[8,13][14,21]")
	// fixing a word removes its marker
	for range 10 {
		tp.key("Backspace", 0)
	}
	waitRanges(tp, "t", "[8,13]")
}

func TestSpellAttributes(t *testing.T) {
	tp, _, _ := spellPage(t, `<div spellcheck=false><input id=a value="teh"></div>
<input id=b type=email value="teh@x.org"><input id=c type=password>
<div spellcheck=false><input id=d spellcheck=true></div>
<textarea id=e spellcheck=""></textarea>`)
	for _, id := range []string{"a", "b", "c"} {
		tp.click(id)
		tp.typeText("teh ")
		tp.idle()
		tp.do(func(d *Doc) {
			if _, ok := spellRanges(d, id); ok {
				t.Errorf("#%s: checked despite spellcheck=false / type", id)
			}
		})
	}
	tp.click("d")
	tp.typeText("teh ")
	waitRanges(tp, "d", "[0,3]")
	tp.click("e")
	tp.typeText("teh ")
	waitRanges(tp, "e", "[0,3]")
	// d keeps its marker after losing focus
	tp.do(func(d *Doc) {
		if r, _ := spellRanges(d, "d"); fmtRanges(r) != "[0,3]" {
			t.Errorf("blurred field markers = %v", r)
		}
	})
}

func TestSpellContentEditable(t *testing.T) {
	tp, fs, _ := spellPage(t, `<div id=ce contenteditable lang=de style="width:300px;min-height:40px"><p>Hello teh</p><p>wrold <b spellcheck=false>speling</b></p></div>`)
	tp.click("ce")
	waitRanges(tp, "ce", "[6,9][10,15]")
	if l := fs.lastLang(); l != "de" {
		t.Errorf("lang = %q", l)
	}
	img, err := tp.Screenshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := redPixels(img, tp.boxOf("ce")); n < 5 {
		t.Errorf("no red squiggle in contenteditable (%d red pixels)", n)
	}
}

func TestSpellContextMenuReplace(t *testing.T) {
	tp, _, cr := spellPage(t, `<textarea id=t cols=40 rows=3></textarea>`)
	tp.click("t")
	tp.typeText("teh cat ")
	waitRanges(tp, "t", "[0,3]")
	r := tp.boxOf("t")
	x, y := r.Min.X+8, r.Min.Y+10 // over "teh"
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	var m ContextMenu
	tp.waitFor("context menu", func(*Doc) bool { var ok bool; m, ok = cr.last(); return ok })
	if !m.Editable || m.Misspelled != "teh" || len(m.Suggestions) == 0 || m.Suggestions[0] != "the" || !m.CanPaste {
		t.Fatalf("menu = %+v", m)
	}
	tp.ContextCommand(m.ID, CmdReplace, "the")
	tp.waitFor("replaced", func(d *Doc) bool { return d.Document().GetElementByID("t").Value() == "the cat " })
	waitRanges(tp, "t", "")
	// stale IDs do nothing
	tp.ContextCommand(m.ID, CmdReplace, "XX")
	tp.idle()
	tp.do(func(d *Doc) {
		if v := d.Document().GetElementByID("t").Value(); v != "the cat " {
			t.Errorf("stale command applied: %q", v)
		}
	})
}

func TestSpellContextMenuPage(t *testing.T) {
	tp, _, cr := spellPage(t, `<a id=l href="/target">a link</a><p id=p>plain</p>`)
	x, y := tp.center("l")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	var m ContextMenu
	tp.waitFor("context menu", func(*Doc) bool { var ok bool; m, ok = cr.last(); return ok })
	if !strings.HasSuffix(m.LinkURL, "/target") || m.Editable || m.LinkText != "a link" {
		t.Errorf("menu = %+v", m)
	}
}

func TestSpellContextMenuCanceled(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!doctype html><body style="margin:0"><p id=p style="height:50px">x</p>
<script>document.addEventListener("contextmenu", e => e.preventDefault())</script>`})
	cr := &ctxRecorder{}
	tp := newWebPage(t, func(c *Config) { c.OnContextMenu = cr.add })
	tp.load(s.URL + "/p")
	x, y := tp.center("p")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: 2})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	tp.idle()
	if _, ok := cr.last(); ok {
		t.Error("menu shown although the page canceled contextmenu")
	}
}

func TestSpellHugeField(t *testing.T) {
	tp, _, _ := spellPage(t, `<textarea id=t></textarea>`)
	tp.click("t")
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID("t")
		_ = n.SetValue(strings.Repeat("teh ", 400000)) // 1.6 MB
		d.ds.p.dirty = true
	})
	tp.typeText("x")
	tp.waitFor("checked", func(d *Doc) bool {
		r, done := spellRanges(d, "t")
		return done && len(r) > 0
	})
	tp.do(func(d *Doc) {
		r, _ := spellRanges(d, "t")
		if len(r) > 4096 {
			t.Errorf("%d markers, want <= 4096", len(r))
		}
	})
}
