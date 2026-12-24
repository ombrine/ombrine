package engine

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// Tests of the platform integration: IME, Fullscreen API, PRIMARY
// selection, favicons, caret reporting.

type platRecorder struct {
	mu      sync.Mutex
	fs      []bool
	carets  []image.Rectangle
	caretOK []bool
	icons   []image.Image
}

func (r *platRecorder) config(c *Config) {
	c.OnFullscreen = func(on bool, _ string) { r.mu.Lock(); r.fs = append(r.fs, on); r.mu.Unlock() }
	c.OnCaretRect = func(rect image.Rectangle, ok bool) {
		r.mu.Lock()
		r.carets = append(r.carets, rect)
		r.caretOK = append(r.caretOK, ok)
		r.mu.Unlock()
	}
	c.OnFavicon = func(img image.Image) { r.mu.Lock(); r.icons = append(r.icons, img); r.mu.Unlock() }
}

func (r *platRecorder) fsCalls() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]bool(nil), r.fs...)
}

func (r *platRecorder) lastCaret() (image.Rectangle, bool, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.carets) == 0 {
		return image.Rectangle{}, false, 0
	}
	return r.carets[len(r.carets)-1], r.caretOK[len(r.caretOK)-1], len(r.carets)
}

func (r *platRecorder) iconList() []image.Image {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]image.Image(nil), r.icons...)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func hasLog(tp *testPage, s string) bool {
	for _, l := range tp.logs.get("log ") {
		if l == s {
			return true
		}
	}
	return false
}

func TestIMEComposition(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0"><input id=i value="ab" style="font-size:20px;width:300px">
<script>
var i = document.getElementById('i');
['compositionstart','compositionupdate','compositionend'].forEach(function(t){
  i.addEventListener(t, function(e){ console.log(t + ':' + e.data + ':' + (e instanceof CompositionEvent)); });
});
i.addEventListener('input', function(e){ console.log('input:' + e.inputType + ':' + e.isComposing); });
</script>`,
	})
	rec := &platRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	tp.click("i")
	tp.key("End", 0)
	waitUntil(t, "caret rect", func() bool { _, ok, _ := rec.lastCaret(); return ok })
	before, _ := tp.Snapshot(false)
	r1, _, _ := rec.lastCaret()
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "xyz", Cursor: 3})
	tp.waitFor("update", func(d *Doc) bool { return hasLog(tp, "compositionupdate:xyz:true") })
	if !hasLog(tp, "compositionstart::true") {
		t.Errorf("no compositionstart: %v", tp.logs.get("log "))
	}
	during, _ := tp.Snapshot(false)
	// the preedit enters the value at the caret (Chromium): painted
	// right of "ab", with composing input events
	diff := 0
	for y := 0; y < 40; y++ {
		for x := r1.Min.X - 2; x < r1.Min.X+60 && x < 800; x++ {
			if x < 0 {
				continue
			}
			if before.RGBAAt(x, y) != during.RGBAAt(x, y) {
				diff++
			}
		}
	}
	if diff < 20 {
		t.Errorf("preedit not painted (diff %d px)", diff)
	}
	tp.do(func(d *Doc) {
		if v := d.Document().GetElementByID("i").Value(); v != "abxyz" {
			t.Errorf("value during composition %q", v)
		}
	})
	if !hasLog(tp, "input:insertCompositionText:true") {
		t.Errorf("no input event during the composition: %v", tp.logs.get("log "))
	}
	// caret moves with the preedit cursor
	waitUntil(t, "caret moves with the preedit", func() bool {
		r2, ok, _ := rec.lastCaret()
		return ok && r2.Min.X > r1.Min.X+10
	})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "XYZ", Text: "XYZ", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "XYZ", Down: false})
	tp.waitFor("commit", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "abXYZ" })
	tp.waitFor("end", func(d *Doc) bool { return hasLog(tp, "compositionend:XYZ:true") })
	if !hasLog(tp, "input:insertCompositionText:true") {
		t.Errorf("no composing input event: %v", tp.logs.get("log "))
	}
	// a composition without a committed key ends with empty data
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "q", Cursor: 1})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.waitFor("cancel", func(d *Doc) bool { return hasLog(tp, "compositionend::true") })
	tp.waitFor("cancelled text removed", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "abXYZ" })
	if !hasLog(tp, "input:deleteCompositionText:true") {
		t.Errorf("no deleteCompositionText input event: %v", tp.logs.get("log "))
	}
	// Process keys insert nothing
	tp.SendInput(platform.KeyEvent{Key: "Process", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "Process", Down: false})
	tp.typeText("!")
	tp.waitFor("typed", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "abXYZ!" })
	// a composition interrupted by a focus change keeps its text
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "kk", Cursor: 2})
	tp.waitFor("kk", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "abXYZ!kk" })
	// blur reports no caret
	tp.SendInput(platform.MouseEvent{X: 700, Y: 500, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 700, Y: 500, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	waitUntil(t, "caret gone", func() bool { _, ok, _ := rec.lastCaret(); return !ok })
	tp.waitFor("kept on blur", func(d *Doc) bool { return hasLog(tp, "compositionend:kk:true") })
	tp.do(func(d *Doc) {
		if v := d.Document().GetElementByID("i").Value(); v != "abXYZ!kk" {
			t.Errorf("value after blur during a composition %q", v)
		}
	})
}

func TestFullscreenAPI(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0"><button id=b style="width:100px;height:30px">go</button>
<div id=d style="width:50px;height:50px;background:red"></div>
<script>
document.addEventListener('fullscreenchange', function(e){
  console.log('change:' + e.target.id + ':' + (document.fullscreenElement ? document.fullscreenElement.id : 'null') + ':' + document.fullscreen);
});
document.getElementById('b').onclick = function(){
  document.getElementById('d').requestFullscreen().then(function(){ console.log('resolved') }, function(e){ console.log('rejected:' + e.name) });
};
console.log('enabled:' + document.fullscreenEnabled);
document.getElementById('d').requestFullscreen().then(function(){ console.log('early resolved') }, function(e){ console.log('early rejected:' + e.name) });
</script>`,
	})
	rec := &platRecorder{}
	// re-entry after a user exit is rate-limited (navui.go); keep the
	// delay short for this test
	oldDelay := fsReentryDelay
	fsReentryDelay = 50 * time.Millisecond
	t.Cleanup(func() { fsReentryDelay = oldDelay })
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	tp.waitFor("early", func(d *Doc) bool { return hasLog(tp, "early rejected:TypeError") })
	if !hasLog(tp, "enabled:true") {
		t.Errorf("fullscreenEnabled: %v", tp.logs.get("log "))
	}
	tp.click("b")
	tp.waitFor("enter", func(d *Doc) bool { return hasLog(tp, "change:d:d:true") && hasLog(tp, "resolved") })
	if got := rec.fsCalls(); len(got) != 1 || !got[0] {
		t.Errorf("OnFullscreen calls %v", got)
	}
	// UA :fullscreen styles: the element covers the viewport
	tp.waitFor("layout", func(d *Doc) bool {
		bb, ok := d.Layout().BorderBox(d.Document().GetElementByID("d"))
		return ok && bb.W() == 800 && bb.H() == 600 && bb.Min.Y == 0
	})
	// the UI left window fullscreen
	tp.SetFullscreenState(false)
	tp.waitFor("exit", func(d *Doc) bool { return hasLog(tp, "change:d:null:false") })
	if got := rec.fsCalls(); len(got) != 1 {
		t.Errorf("OnFullscreen after SetFullscreenState: %v", got)
	}
	tp.waitFor("layout restored", func(d *Doc) bool {
		bb, ok := d.Layout().BorderBox(d.Document().GetElementByID("d"))
		return ok && bb.W() == 50
	})
	// enter again, leave with Escape (asks the UI to leave too)
	time.Sleep(100 * time.Millisecond) // past the re-entry delay
	tp.click("b")
	tp.waitFor("enter2", func(d *Doc) bool { return len(rec.fsCalls()) == 2 })
	tp.key("Escape", 0)
	waitUntil(t, "escape", func() bool { c := rec.fsCalls(); return len(c) == 3 && !c[2] })
	// document.exitFullscreen without fullscreen rejects
	tp.Eval(`document.exitFullscreen().then(function(){console.log('x ok')}, function(e){console.log('x rejected:' + e.name)})`)
	tp.waitFor("exit reject", func(d *Doc) bool { return hasLog(tp, "x rejected:TypeError") })
	// page-initiated exit
	time.Sleep(200 * time.Millisecond) // past the (doubled) re-entry delay
	tp.click("b")
	waitUntil(t, "enter3", func() bool { return len(rec.fsCalls()) == 4 })
	tp.Eval(`document.exitFullscreen().then(function(){console.log('exit ok')})`)
	tp.waitFor("exit3", func(d *Doc) bool { return hasLog(tp, "exit ok") })
	if c := rec.fsCalls(); len(c) != 5 || c[4] {
		t.Errorf("OnFullscreen calls %v", c)
	}
}

func TestFullscreenDisabledWithoutUI(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<script>console.log('enabled:' + document.fullscreenEnabled)</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("log", func(d *Doc) bool { return hasLog(tp, "enabled:false") })
}

type fakePrimary struct {
	mu      sync.Mutex
	written []string
	read    string
}

func (f *fakePrimary) ReadPrimary() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.read, nil
}

func (f *fakePrimary) WritePrimary(s string) error {
	f.mu.Lock()
	f.written = append(f.written, s)
	f.mu.Unlock()
	return nil
}

func (f *fakePrimary) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.written) == 0 {
		return ""
	}
	return f.written[len(f.written)-1]
}

func TestPrimarySelection(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0;font-size:20px"><p id=p style="margin:0">hello world</p>
<input id=i value="xy" style="font-size:20px"><textarea id=ta></textarea>`,
	})
	ps := &fakePrimary{read: "PASTE\nD"}
	tp := newTestPage(t, false, func(c *Config) { c.Primary = ps })
	tp.load(s.URL + "/p")
	// double click on "hello"
	tp.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseMove})
	for i := 0; i < 2; i++ {
		tp.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	waitUntil(t, "primary write", func() bool { return ps.last() == "hello" })
	// a plain click (collapsed selection) does not clear it
	tp.click("ta")
	tp.idle()
	if ps.last() != "hello" {
		t.Errorf("primary changed to %q", ps.last())
	}
	// selection inside a text field (Ctrl+A)
	tp.click("i")
	tp.key("a", primaryMod())
	waitUntil(t, "field selection", func() bool { return ps.last() == "xy" })
	// middle click into the textarea pastes PRIMARY at the pointer
	x, y := tp.center("ta")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonMiddle, Buttons: 4})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonMiddle})
	tp.waitFor("paste", func(d *Doc) bool { return d.Document().GetElementByID("ta").Value() == "PASTE\nD" })
	tp.do(func(d *Doc) {
		if d.Document().Focused() != d.Document().GetElementByID("ta") {
			t.Errorf("textarea not focused")
		}
	})
	// into an <input>: newlines are stripped
	x, y = tp.center("i")
	tp.SendInput(platform.MouseEvent{X: x + 40, Y: y, Kind: platform.MouseDown, Button: platform.ButtonMiddle, Buttons: 4})
	tp.SendInput(platform.MouseEvent{X: x + 40, Y: y, Kind: platform.MouseUp, Button: platform.ButtonMiddle})
	tp.waitFor("paste input", func(d *Doc) bool { return d.Document().GetElementByID("i").Value() == "xyPASTED" })
}

func pngDataURL(t *testing.T, w, h int) (string, []byte) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{0, 0, 255, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes()), b.Bytes()
}

func TestFavicon(t *testing.T) {
	big, _ := pngDataURL(t, 100, 100)
	_, small := pngDataURL(t, 16, 16)
	s := newServer(t, map[string]string{
		"/a":           `<!DOCTYPE html><head><link rel="apple-touch-icon" href="/nope.png"><link rel="shortcut icon" href="` + big + `"></head><body>a`,
		"/b":           `<!DOCTYPE html><body>b`,
		"/favicon.ico": string(small),
	})
	rec := &platRecorder{}
	tp := newTestPage(t, false, rec.config)
	tp.load(s.URL + "/a")
	waitUntil(t, "icon a", func() bool { return len(rec.iconList()) == 1 })
	if b := rec.iconList()[0].Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Errorf("icon a size %v", b)
	}
	tp.load(s.URL + "/b")
	waitUntil(t, "icon b", func() bool { return len(rec.iconList()) == 3 })
	icons := rec.iconList()
	if icons[1] != nil {
		t.Errorf("no reset on navigation")
	}
	if icons[2] == nil || icons[2].Bounds().Dx() != 16 {
		t.Errorf("favicon.ico: %v", icons[2])
	}
	if strings.Contains(strings.Join(s.requests(), ","), "nope.png") {
		t.Errorf("touch icon fetched although an icon link exists")
	}
}
