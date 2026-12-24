package engine

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform"
)

// Web-app blockers: execCommand('undo'/'redo') (editundo.go) and the
// beforeunload prompt (beforeunload.go).

func TestExecCommandUndoRedoTextarea(t *testing.T) {
	tp := loadPage(t, `<textarea id=ta style="width:300px;height:60px">xy</textarea>
<button id=u onmousedown="event.preventDefault()" style="width:80px;height:30px">u</button>
<script>["beforeinput","input"].forEach(function(t){ta.addEventListener(t,function(e){if(e.inputType.indexOf("history")===0)log(t+":"+e.inputType+":"+ta.value)})});</script>`)
	wantJS(t, tp, "document.queryCommandSupported('undo')+','+document.queryCommandEnabled('undo')", `"true,false"`)
	tp.click("ta")
	tp.key(docEndKey())
	tp.typeText("abc")
	wantJS(t, tp, "ta.value", `"xyabc"`)
	wantJS(t, tp, "document.queryCommandEnabled('undo')+','+document.queryCommandEnabled('redo')", `"true,false"`)
	wantJS(t, tp, "document.execCommand('undo')+':'+ta.value", `"true:xy"`)
	wantJS(t, tp, "document.queryCommandEnabled('undo')+','+document.queryCommandEnabled('redo')", `"false,true"`)
	wantJS(t, tp, "document.execCommand('undo')", `false`)
	wantJS(t, tp, "document.execCommand('redo')+':'+ta.value", `"true:xyabc"`)
	// execCommand fires input but no beforeinput (Chromium)
	wantJS(t, tp, "L.join()", `"input:historyUndo:xy,input:historyRedo:xyabc"`)
	// a value set by script drops the history
	tp.Eval("ta.value='zz'")
	wantJS(t, tp, "document.execCommand('undo')+':'+ta.value", `"false:zz"`)
}

func TestExecCommandUndoRedoEditable(t *testing.T) {
	tp := loadPage(t, `<div id=ed contenteditable style="width:300px;min-height:40px">xy</div>
<script>["beforeinput","input"].forEach(function(t){ed.addEventListener(t,function(e){if(e.inputType.indexOf("history")===0)log(t+":"+e.inputType+":"+ed.textContent)})});</script>`)
	tp.click("ed")
	tp.key("End", 0)
	tp.typeText("abc")
	wantJS(t, tp, "ed.textContent", `"xyabc"`)
	wantJS(t, tp, "document.execCommand('undo')+':'+ed.textContent", `"true:xy"`)
	wantJS(t, tp, "document.queryCommandEnabled('redo')", `true`)
	wantJS(t, tp, "document.execCommand('redo')+':'+ed.textContent", `"true:xyabc"`)
	wantJS(t, tp, "L.join()", `"input:historyUndo:xy,input:historyRedo:xyabc"`)
	// the user's Ctrl+Z still fires a cancelable beforeinput first
	tp.key("z", primaryMod())
	wantJS(t, tp, "L.slice(2).join()", `"beforeinput:historyUndo:xyabc,input:historyUndo:xy"`)
	// outside the editing host (selection elsewhere): nothing to undo
	tp.Eval("getSelection().removeAllRanges()")
	wantJS(t, tp, "document.queryCommandEnabled('redo')+','+document.execCommand('redo')", `"false,false"`)
}

const buPage = `<title>bu</title><button id=b style="width:80px;height:30px">b</button>
<script>addEventListener('beforeunload', function(e){ window.fired=(window.fired||0)+1; e.preventDefault() })</script>`

func TestBeforeUnloadNeedsStickyActivation(t *testing.T) {
	s := newServer(t, map[string]string{"/bu": buPage, "/next": `<title>next</title>`})
	rec := &dialogRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/bu")
	// no user gesture since load: no prompt, the page is left
	tp.Navigate(s.URL + "/next")
	tp.waitFor("next", func(d *Doc) bool { return d.Document().Title() == "next" })
	if n := len(rec.list()); n != 0 {
		t.Errorf("%d dialogs without a user gesture", n)
	}
	if !strings.Contains(strings.Join(tp.logs.get(""), "\n"), "never had a user gesture") {
		t.Errorf("no console message for the ignored prompt: %v", tp.logs.get(""))
	}
}

func TestBeforeUnloadPrompt(t *testing.T) {
	s := newServer(t, map[string]string{"/bu": buPage, "/next": `<title>next</title>`})
	var stay atomic.Bool
	stay.Store(true)
	rec := &dialogRecorder{answer: func(r DialogRequest) DialogResult { return DialogResult{OK: !stay.Load()} }}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/bu")
	tp.click("b") // sticky activation
	tp.idle()
	// Cancel: the user's navigation is dropped
	tp.Navigate(s.URL + "/next")
	tp.idle()
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	if u := tp.url(); u != s.URL+"/bu" {
		t.Fatalf("left the page after Cancel: %s", u)
	}
	l := rec.list()
	if len(l) != 1 || l[0].Kind != "beforeunload" || l[0].Message != "" || l[0].Reload {
		t.Fatalf("dialogs %+v, want one beforeunload prompt", l)
	}
	// a page-initiated navigation and a reload ask too
	tp.Eval("location.href='/next'")
	tp.idle()
	tp.Reload()
	tp.idle()
	l = rec.list()
	if len(l) != 3 || !l[2].Reload || l[1].Reload {
		t.Fatalf("dialogs %+v, want navigation then reload prompts", l)
	}
	wantJS(t, tp, "window.fired", `3`)
	// Leave: the navigation proceeds
	stay.Store(false)
	tp.Navigate(s.URL + "/next")
	tp.waitFor("next", func(d *Doc) bool { return d.Document().Title() == "next" })
	// Back to /bu (new document, no gesture yet) and forward again
	tp.Back()
	tp.waitFor("bu", func(d *Doc) bool { return d.Document().Title() == "bu" && d.Loaded() })
	tp.click("b")
	tp.idle()
	stay.Store(true)
	tp.Forward()
	tp.idle()
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	if u := tp.url(); u != s.URL+"/bu" {
		t.Errorf("history traversal left the page after Cancel: %s", u)
	}
	if n := len(rec.list()); n != 5 {
		t.Errorf("%d dialogs, want 5", n)
	}
}

func TestBeforeUnloadConfirmClose(t *testing.T) {
	s := newServer(t, map[string]string{"/bu": buPage, "/plain": `<title>plain</title>`})
	var stay atomic.Bool
	stay.Store(true)
	rec := &dialogRecorder{answer: func(r DialogRequest) DialogResult { return DialogResult{OK: !stay.Load()} }}
	tp := newWebPage(t, rec.config)
	ask := func() bool {
		ch := make(chan bool, 1)
		tp.ConfirmClose(func(ok bool) { ch <- ok })
		select {
		case ok := <-ch:
			return ok
		case <-time.After(testTimeout):
			t.Fatal("ConfirmClose did not answer")
		}
		return false
	}
	tp.load(s.URL + "/plain")
	if !ask() {
		t.Errorf("a page without beforeunload refused to close")
	}
	tp.load(s.URL + "/bu")
	if !ask() || len(rec.list()) != 0 {
		t.Errorf("a page without a user gesture prompted or refused to close")
	}
	tp.click("b")
	tp.idle()
	if ask() {
		t.Errorf("Cancel in the prompt still closed the page")
	}
	stay.Store(false)
	if !ask() {
		t.Errorf("Leave in the prompt did not allow closing")
	}
	if n := len(rec.list()); n != 2 {
		t.Errorf("%d prompts, want 2", n)
	}
}

func TestBeforeUnloadReturnValueAndSuppressed(t *testing.T) {
	s := newServer(t, map[string]string{
		"/rv":   `<title>rv</title><button id=b style="width:80px;height:30px">b</button><script>onbeforeunload=function(){return "page text"}</script>`,
		"/next": `<title>next</title>`,
	})
	rec := &dialogRecorder{answer: func(r DialogRequest) DialogResult {
		if r.Kind == "beforeunload" {
			return DialogResult{Abort: true} // the UI dismissed it (the user navigated)
		}
		return DialogResult{OK: true}
	}}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/rv")
	tp.click("b")
	tp.idle()
	tp.Eval("location.href='/next'")
	tp.idle()
	if u := tp.url(); u != s.URL+"/rv" {
		t.Fatalf("an aborted prompt let the page navigate: %s", u)
	}
	// the user's own navigation after the abort leaves without asking
	tp.Navigate(s.URL + "/next")
	tp.waitFor("next", func(d *Doc) bool { return d.Document().Title() == "next" })
	l := rec.list()
	if len(l) != 1 || l[0].Message != "" {
		t.Errorf("dialogs %+v, want one prompt without page text", l)
	}
}

// listBoxRow returns the device point of the center of row i of list box
// id (DPR 1 test pages).
func listBoxRow(tp *testPage, id string, i int) (int, int) {
	tp.t.Helper()
	var x, y int
	ok := false
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID(id)
		t := d.Layout()
		cb, has := t.ContentBox(n)
		rowH, _, isLB := t.ListBoxMetrics(n)
		if !has || !isLB {
			return
		}
		_, sy := t.ScrollPosition(n)
		sx, vy := d.Scroll()
		x, y = int(cb.Min.X+10-sx), int(cb.Min.Y+rowH*(float64(i)+0.5)-sy-vy)
		ok = true
	})
	if !ok {
		tp.t.Fatalf("#%s is not a list box", id)
	}
	return x, y
}

func (tp *testPage) clickXY(x, y int) { tp.clickMods(x, y, 0) }

func (tp *testPage) clickMods(x, y int, m platform.Mods) {
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Mods: m})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1, Mods: m})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft, Mods: m})
}

const listBoxPage = `<select id=s multiple size=5 style="width:150px">
<option>a<option>b<option>c<option disabled>d<option>e<option>f<option>g<option>h</select>
<script>function sel(){var r="";for(var i=0;i<s.options.length;i++)r+=s.options[i].selected?"1":"0";return r}
function nm(e){return e===s?"s":e.localName==="option"?"o"+e.index:e.localName}
["mousedown","mouseup","click","input","change"].forEach(function(t){s.addEventListener(t,function(e){log(t+":"+nm(e.target)+":"+sel())})});</script>`

func TestListBoxMouse(t *testing.T) {
	tp := loadPage(t, listBoxPage)
	row := func(i int) (int, int) { return listBoxRow(tp, "s", i) }
	tp.clickXY(row(1)) // b alone
	wantJS(t, tp, "L.join()", `"mousedown:o1:00000000,mouseup:o1:01000000,input:s:01000000,change:s:01000000,click:o1:01000000"`)
	wantJS(t, tp, "document.activeElement.id", `"s"`)
	x, y := row(2)
	tp.clickMods(x, y, primaryMod()) // toggle c on
	x, y = row(4)
	tp.clickMods(x, y, mShift) // c..e, d disabled
	wantJS(t, tp, "sel()", `"00101000"`)
	x, y = row(4)
	tp.clickMods(x, y, primaryMod()) // toggle e off
	wantJS(t, tp, "sel()", `"00100000"`)
	evalJS(tp, "L.length=0")
	tp.clickXY(row(4)) // same option alone again: input/change fire (c was dropped)
	tp.clickXY(row(4)) // no change: no input/change
	wantJS(t, tp, "L.filter(function(s){return s.indexOf('change')===0}).length", `1`)
	// drag from a to c
	x0, y0 := row(0)
	x2, y2 := row(2)
	evalJS(tp, "L.length=0")
	tp.mouseAt(platform.MouseMove, x0, y0, 0)
	tp.mouseAt(platform.MouseDown, x0, y0, 1)
	tp.moveSync(x2, y2, 1)
	tp.mouseAt(platform.MouseUp, x2, y2, 0)
	wantJS(t, tp, "sel()", `"11100000"`)
	wantJS(t, tp, "L.join()", `"mousedown:o0:00001000,mouseup:o2:11100000,input:s:11100000,change:s:11100000,click:s:11100000"`)
	// a click on the list box never opens the drop-down popup
	tp.do(func(d *Doc) {
		if d.ds.in.popup != nil {
			t.Errorf("a list box opened the select popup")
		}
	})
}

func TestListBoxKeysAndWheel(t *testing.T) {
	tp := loadPage(t, listBoxPage+`<select id=one size=3 style="width:150px"><option>x<option>y<option>z<option>w</select>`)
	tp.clickXY(listBoxRow(tp, "s", 0))
	tp.key("ArrowDown", 0)
	wantJS(t, tp, "sel()", `"01000000"`)
	tp.key("ArrowDown", mShift)
	tp.key("ArrowDown", mShift) // skips the disabled d
	wantJS(t, tp, "sel()", `"01101000"`)
	tp.key("End", 0)
	wantJS(t, tp, "sel()", `"00000001"`)
	// End scrolled the last row into view
	wantJS(t, tp, "s.scrollTop>0", `true`)
	tp.key("Home", 0)
	wantJS(t, tp, "sel()+':'+s.scrollTop", `"10000000:0"`)
	tp.key(" ", primaryMod())
	wantJS(t, tp, "sel()", `"00000000"`)
	// wheel over the list box scrolls it, not the page
	x, y := listBoxRow(tp, "s", 1)
	tp.SendInput(platform.WheelEvent{X: x, Y: y, DY: 40})
	tp.idle()
	wantJS(t, tp, "s.scrollTop>0&&scrollY===0", `true`)
	// a single-selection list box selects the clicked row
	tp.clickXY(listBoxRow(tp, "one", 2))
	wantJS(t, tp, "one.value", `"z"`)
	tp.key("ArrowUp", 0)
	wantJS(t, tp, "one.value", `"y"`)
}

func TestClipboardReadPermissionPrompt(t *testing.T) {
	page := `<title>c</title><button id=b style="width:80px;height:30px" onclick="rd()">b</button>
<script>window.L=[];function rd(){navigator.clipboard.readText().then(function(s){L.push("ok:"+s)},function(e){L.push(e.name)})}</script>`
	for _, allow := range []bool{true, false} {
		s := newServer(t, map[string]string{"/c": page})
		var reqs atomic.Int32
		tp := newWebPage(t, func(c *Config) {
			c.Clipboard = &memClip{s: "secret"}
			c.OnPermissionRequest = func(r PermissionRequest, decide func(PermissionDecision)) {
				if !r.ClipboardRead || r.Camera || r.StorageAccess {
					t.Errorf("unexpected request %+v", r)
				}
				reqs.Add(1)
				go decide(PermissionDecision{Allow: allow})
			}
		})
		tp.load(s.URL + "/c")
		wantJS(t, tp, "1", `1`)
		tp.Eval("rd()") // no user gesture: no prompt
		tp.idle()
		wantJS(t, tp, "L.join()", `"NotAllowedError"`)
		tp.click("b")
		waitUntil(t, "answer", func() bool { return evalJSDoc(tp) >= 2 })
		want := `"NotAllowedError,ok:secret"`
		if !allow {
			want = `"NotAllowedError,NotAllowedError"`
		}
		wantJS(t, tp, "L.join()", want)
		// remembered: no second prompt, with or without a gesture
		tp.Eval("rd()")
		tp.idle()
		wantJS(t, tp, "L.length", `3`)
		if n := reqs.Load(); n != 1 {
			t.Errorf("allow=%v: %d prompts, want 1", allow, n)
		}
		st := `"granted"`
		if !allow {
			st = `"denied"`
		}
		tp.Eval(`navigator.permissions.query({name:"clipboard-read"}).then(function(p){window.ST=p.state})`)
		tp.idle()
		wantJS(t, tp, "window.ST", st)
	}
}

// evalJSDoc returns L.length of the page (0 if not ready).
func evalJSDoc(tp *testPage) int {
	n := 0
	if v := evalJS(tp, "L.length"); len(v) == 1 && v[0] >= '0' && v[0] <= '9' {
		n = int(v[0] - '0')
	}
	return n
}
