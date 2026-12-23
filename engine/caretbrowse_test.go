package engine

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"browser/css"
	"browser/platform"
)

// caretState returns the caret-browsing position as "text@offset" (the
// text node's data) or "none".
func caretState(tp *testPage) string {
	s := "none"
	tp.do(func(d *Doc) {
		if n, off, ok := d.CaretBrowsePos(); ok {
			s = n.Data + "@" + itoa(off)
		}
	})
	return s
}

func enableCaret(tp *testPage) {
	tp.SetCaretBrowsing(true)
	tp.do(func(*Doc) {})
}

func TestCaretBrowsingKeys(t *testing.T) {
	tp := loadPage(t, `<p id=a>Hello world</p><p id=b>Second line</p><p style="display:none">hidden</p><p id=c>end</p>`)
	if got := caretState(tp); got != "none" {
		t.Fatalf("caret before F7: %s", got)
	}
	enableCaret(tp)
	if got := caretState(tp); got != "Hello world@0" {
		t.Fatalf("initial caret %s", got)
	}
	tp.key("ArrowRight", 0)
	tp.key("ArrowRight", 0)
	if got := caretState(tp); got != "Hello world@2" {
		t.Fatalf("after 2x right: %s", got)
	}
	tp.key("ArrowRight", platform.ModCtrl)
	if got := caretState(tp); got != "Hello world@5" {
		t.Fatalf("after ctrl+right: %s", got)
	}
	tp.key("End", 0)
	if got := caretState(tp); got != "Hello world@11" {
		t.Fatalf("after End: %s", got)
	}
	tp.key("ArrowDown", 0)
	if got := caretState(tp); got[:len("Second line@")] != "Second line@" {
		t.Fatalf("after down: %s", got)
	}
	// Down skips the hidden paragraph
	tp.key("ArrowDown", 0)
	if got := caretState(tp); got[:4] != "end@" {
		t.Fatalf("after second down: %s", got)
	}
	// at the last line Down stays
	tp.key("ArrowDown", 0)
	if got := caretState(tp); got[:4] != "end@" {
		t.Fatalf("down at the end moved to %s", got)
	}
	tp.key("Home", platform.ModCtrl)
	if got := caretState(tp); got != "Hello world@0" {
		t.Fatalf("after ctrl+home: %s", got)
	}
	tp.key("End", platform.ModCtrl)
	if got := caretState(tp); got != "end@3" {
		t.Fatalf("after ctrl+end: %s", got)
	}
	// Shift extends the document selection
	tp.key("ArrowLeft", platform.ModShift)
	tp.key("ArrowLeft", platform.ModShift)
	wantJS(t, tp, "String(getSelection())", `"nd"`)
	// off: keys scroll again, no caret
	tp.SetCaretBrowsing(false)
	if got := caretState(tp); got != "none" {
		t.Fatalf("caret after F7 off: %s", got)
	}
}

func TestCaretBrowsingLinkFocusAndTab(t *testing.T) {
	tp := loadPage(t, `<p>ab <a id=l href="#x">link</a> cd</p><p>after <a id=l2 href="#y">next</a> tail <button id=btn>go</button></p>
<script>addEventListener("hashchange",function(){log("hash:"+location.hash)})</script>`)
	enableCaret(tp)
	tp.key("ArrowRight", 0)
	tp.key("ArrowRight", 0)
	tp.key("ArrowRight", 0)
	tp.key("ArrowRight", 0) // inside "link"
	wantJS(t, tp, "document.activeElement.id", `"l"`)
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, "location.hash", `"#x"`)
	// leaving the link blurs it
	tp.key("End", 0)
	wantJS(t, tp, "document.activeElement.tagName", `"BODY"`)
	// Tab from the caret goes to the next focusable element after it
	tp.key("Tab", 0)
	wantJS(t, tp, "document.activeElement.id", `"l2"`)
	if got := caretState(tp); got != "next@0" {
		t.Fatalf("caret after Tab: %s", got)
	}
	// Tab again: the button; the caret goes before it
	tp.key("Tab", 0)
	wantJS(t, tp, "document.activeElement.id", `"btn"`)
	if got := caretState(tp); got != " tail @6" {
		t.Fatalf("caret after second Tab: %q", got)
	}
}

func TestCaretBrowsingTextFieldKeepsKeys(t *testing.T) {
	tp := loadPage(t, `<p>text</p><input id=i value="abc">`)
	enableCaret(tp)
	tp.click("i")
	tp.key("Home", 0)
	tp.key("ArrowRight", 0)
	wantJS(t, tp, "[i.selectionStart,document.activeElement.id]", `[1,"i"]`)
}

func TestCaretBrowsingClickPlacesCaret(t *testing.T) {
	tp := loadPage(t, `<p id=a style="font:16px monospace;margin:0">abcdefghij</p>`)
	enableCaret(tp)
	// click near the middle of the text
	tp.clickAt(48, 10)
	got := caretState(tp)
	if got == "none" || got == "abcdefghij@0" {
		t.Fatalf("click caret: %s", got)
	}
}

func TestMediaPrefsQueries(t *testing.T) {
	tp := loadPage(t, `<div id=d>x</div><style>
@media (prefers-reduced-motion: reduce){#d{width:11px}}
@media (prefers-contrast: more){#d{height:12px}}
@media (forced-colors: active){#d{margin-left:13px}}
@media (prefers-reduced-transparency: reduce){#d{padding-left:14px}}</style>`)
	q := `[matchMedia('(prefers-reduced-motion: reduce)').matches,matchMedia('(prefers-contrast: more)').matches,matchMedia('(forced-colors: active)').matches,matchMedia('(prefers-reduced-transparency: reduce)').matches]`
	wantJS(t, tp, q, `[false,false,false,false]`)
	tp.Eval(`var changes=0;matchMedia('(prefers-reduced-motion: reduce)').addEventListener('change',function(){changes++})`)
	tp.SetMediaPrefs(MediaPrefs{ReducedMotion: true, Contrast: "more", ForcedColors: true, ReducedTransparency: true})
	tp.idle()
	wantJS(t, tp, q, `[true,true,true,true]`)
	wantJS(t, tp, "[getComputedStyle(d).width,getComputedStyle(d).height,getComputedStyle(d).marginLeft,getComputedStyle(d).paddingLeft]", `["11px","12px","13px","14px"]`)
	wantJS(t, tp, "changes", `1`)
	// forced colors without an explicit contrast preference: custom
	tp.SetMediaPrefs(MediaPrefs{ForcedColors: true})
	tp.idle()
	wantJS(t, tp, "[matchMedia('(prefers-contrast: custom)').matches,matchMedia('(prefers-contrast)').matches]", `[true,true]`)
}

func TestForcedColorsComputedStyle(t *testing.T) {
	tp := loadPage(t, `<div id=d style="color:rgb(10,20,30);background:linear-gradient(red,blue) rgba(200,0,0,0.5);border:2px solid red;box-shadow:2px 2px red">
<span id=s>in</span><a id=l href="#">link</a><button id=b style="background:pink;color:green">b</button>
<div id=n style="forced-color-adjust:none;color:rgb(1,2,3);background:rgb(4,5,6)">keep</div><mark id=m>mk</mark></div>`)
	pal := css.DefaultForcedPalette
	tp.SetMediaPrefs(MediaPrefs{ForcedColors: true})
	tp.idle()
	cs := func(id, prop string) string { return evalJS(tp, "getComputedStyle("+id+")."+prop) }
	q := func(c css.Color) string { return `"` + c.String() + `"` }
	if got := cs("d", "color"); got != q(pal.CanvasText) {
		t.Errorf("div color %s", got)
	}
	half := pal.Canvas
	half.A = 128
	if got := cs("d", "backgroundColor"); got != q(half) {
		t.Errorf("div background %s, want %s", got, q(half))
	}
	if got := cs("d", "backgroundImage"); got != `"none"` {
		t.Errorf("gradient kept: %s", got)
	}
	if got := cs("d", "boxShadow"); got != `"none"` {
		t.Errorf("shadow kept: %s", got)
	}
	if got := cs("d", "borderTopColor"); got != q(pal.CanvasText) {
		t.Errorf("border %s", got)
	}
	if got := cs("s", "color"); got != q(pal.CanvasText) {
		t.Errorf("span color %s", got)
	}
	if got := cs("l", "color"); got != q(pal.LinkText) {
		t.Errorf("link color %s", got)
	}
	if got := cs("b", "color"); got != q(pal.ButtonText) {
		t.Errorf("button color %s", got)
	}
	if got := cs("b", "backgroundColor"); got != q(pal.ButtonFace) {
		t.Errorf("button bg %s", got)
	}
	if got := cs("m", "backgroundColor"); got != q(pal.Mark) {
		t.Errorf("mark bg %s", got)
	}
	if got := cs("n", "color"); got != `"rgb(1, 2, 3)"` {
		t.Errorf("forced-color-adjust:none color %s", got)
	}
	if got := cs("n", "backgroundColor"); got != `"rgb(4, 5, 6)"` {
		t.Errorf("forced-color-adjust:none bg %s", got)
	}
	// the canvas follows the palette
	if got := cs("document.documentElement", "backgroundColor"); got != q(pal.Canvas) {
		t.Errorf("root bg %s", got)
	}
	tp.SetMediaPrefs(MediaPrefs{})
	tp.idle()
	if got := cs("d", "color"); got != `"rgb(10, 20, 30)"` {
		t.Errorf("color after forced colors off: %s", got)
	}
}

// TestA11yScreenshots writes caret-browsing and forced-colors screenshots
// to $BROWSER_A11Y_SHOTS (skipped without it), for looking at.
func TestA11yScreenshots(t *testing.T) {
	dir := os.Getenv("BROWSER_A11Y_SHOTS")
	if dir == "" {
		t.Skip("BROWSER_A11Y_SHOTS not set")
	}
	page := `<h1 style="color:#c00;background:linear-gradient(#fee,#fcc)">Forced colors test</h1>
<p style="color:#666;background:#ffd;padding:8px;box-shadow:3px 3px 6px #888">Some text with a <a href="#a">link</a> and <mark>marked</mark> words.</p>
<p><button style="background:#36c;color:white;border:0;padding:6px 12px;border-radius:4px">Styled button</button>
<input value="text field" style="background:#eef;border:1px solid #99c"> <button disabled>Disabled</button></p>
<div style="forced-color-adjust:none;background:#0a0;color:white;padding:6px">forced-color-adjust: none keeps its colors</div>
<svg width=60 height=30><rect width=60 height=30 fill="#f80"/></svg>`
	save := func(name string, img image.Image) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}
	tp := loadPage(t, `<div style="padding:10px">`+page+`</div>`)
	enableCaret(tp)
	tp.key("ArrowDown", 0)
	tp.key("ArrowRight", platform.ModCtrl)
	tp.key("ArrowRight", platform.ModCtrl)
	tp.do(func(*Doc) {})
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	save("caret.png", img)
	tp.SetCaretBrowsing(false)
	tp.SetMediaPrefs(MediaPrefs{ForcedColors: true})
	tp.idle()
	img, err = tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	save("forced.png", img)
}
