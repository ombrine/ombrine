package engine

import (
	"strings"
	"testing"

	"browser/platform"
)

// Text selection with the mouse, copy, select all and getSelection().

func TestTextSelection(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body style="margin:0;font-size:20px"><p id=p style="margin:0">hello world foo</p>
<p id=q style="margin:0">second line</p><p id=n style="margin:0;user-select:none">unselectable</p><script>
var changes = 0;
document.addEventListener('selectionchange', function(){ changes++ });
</script></body>`,
	})
	cb := &memClipboard{}
	tp := newWebPage(t, func(c *Config) { c.Clipboard = cb })
	tp.load(s.URL + "/p")
	// x positions of characters of the first paragraph
	var xs []float64
	var y float64
	tp.do(func(d *Doc) {
		tn := d.Document().GetElementByID("p").FirstChild
		tl := d.ds.textLayoutOf(d.ds.layoutTree(), tn)
		if tl == nil || len(tl.frags) == 0 {
			return
		}
		for i := 0; i <= len(tl.runes); i++ {
			f := tl.frags[len(tl.frags)-1]
			for _, g := range tl.frags {
				if i >= g.start && i < g.end {
					f = g
					break
				}
			}
			xs = append(xs, tl.offsetX(f, i))
		}
		f := tl.frags[0]
		y = (f.rect.Min.Y + f.rect.Max.Y) / 2
	})
	if len(xs) != 16 {
		t.Fatalf("no text layout")
	}
	if xs[5] <= xs[0] || xs[15] <= xs[5] {
		t.Fatalf("offsets %v", xs)
	}
	at := func(i int) int { return int((xs[i] + xs[i+1]) / 2) }
	// drag from inside "hello" (after 'h') to inside "world" (before 'r')
	x0, x1 := int(xs[1])+1, int(xs[8])+1
	tp.SendInput(platform.MouseEvent{X: x0, Y: int(y), Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x0, Y: int(y), Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: (x0 + x1) / 2, Y: int(y), Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x1, Y: int(y), Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x1, Y: int(y), Kind: platform.MouseUp, Button: platform.ButtonLeft})
	var got string
	tp.waitFor("drag selection", func(d *Doc) bool { got = d.Document().Selection().String(); return got != "" })
	if got != "ello wo" {
		t.Errorf("drag selected %q", got)
	}
	// the selection is painted
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if c := img.RGBAAt(at(6), int(y)); c.R == 255 && c.G == 255 && c.B == 255 {
		t.Errorf("selected text not highlighted at %d,%d", at(6), int(y))
	}
	// Ctrl+C copies, getSelection() sees the same selection
	tp.key("c", primaryMod())
	tp.Eval(`var s = getSelection(); console.log('sel:' + s.toString() + ':' + s.type + ':' + s.anchorOffset + ':' + s.focusOffset + ':' + (changes > 0))`)
	tp.waitFor("getSelection", func(d *Doc) bool { return len(tp.logs.get("log sel:")) > 0 })
	if !tp.logs.has("log sel:ello wo:Range:1:8:true") {
		t.Errorf("getSelection: %v", tp.logs.get("log sel:"))
	}
	tp.do(func(d *Doc) {})
	if cb.s != "ello wo" {
		t.Errorf("clipboard %q", cb.s)
	}
	// double-click selects a word
	wx := at(13) // inside "foo"
	for i := 0; i < 2; i++ {
		tp.SendInput(platform.MouseEvent{X: wx, Y: int(y), Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: wx, Y: int(y), Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	tp.waitFor("word selection", func(d *Doc) bool { return d.Document().Selection().String() == "foo" })
	// script selection is visible to the engine's copy
	tp.Eval(`getSelection().selectAllChildren(document.getElementById('q'))`)
	tp.waitFor("script selection", func(d *Doc) bool { return d.Document().Selection().String() == "second line" })
	tp.key("c", primaryMod())
	tp.do(func(d *Doc) {})
	if cb.s != "second line" {
		t.Errorf("clipboard after script selection %q", cb.s)
	}
	// Ctrl+A selects the page; the copy has line breaks between blocks
	tp.key("a", primaryMod())
	tp.key("c", primaryMod())
	tp.do(func(d *Doc) {})
	if !strings.HasPrefix(cb.s, "hello world foo\nsecond line") {
		t.Errorf("select all copy %q", cb.s)
	}
	// user-select: none text cannot be selected by dragging
	nx, ny := tp.center("n")
	tp.SendInput(platform.MouseEvent{X: nx, Y: ny, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: nx + 30, Y: ny, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: nx + 30, Y: ny, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.do(func(d *Doc) {
		if s := d.Document().Selection().String(); s != "" {
			t.Errorf("selected user-select:none text %q", s)
		}
	})
}

func TestSelectstartCancel(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body style="margin:0;font-size:20px"><p id=p style="margin:0">some text here</p><script>
document.addEventListener('selectstart', function(e){ e.preventDefault() });
</script></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.SendInput(platform.MouseEvent{X: 2, Y: 10, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 80, Y: 10, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 80, Y: 10, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.do(func(d *Doc) {
		if r := d.Document().Selection().Range(); r != nil && !r.Collapsed() {
			t.Errorf("selection despite canceled selectstart: %q", d.Document().Selection().String())
		}
	})
}
