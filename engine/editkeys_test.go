package engine

import (
	"testing"

	"browser/platform"
)

// Editing key bindings (editkeys.go) and undo/redo (editundo.go). The
// macOS and Windows/Linux bindings are injected per page
// (Page.plat.keymap), whatever OS the tests run on.

const (
	mCmd   = platform.ModMeta
	mOpt   = platform.ModAlt
	mCtrl  = platform.ModCtrl
	mShift = platform.ModShift
)

func setKeymap(tp *testPage, km int) *memClip {
	cb := &memClip{}
	tp.do(func(d *Doc) { d.ds.p.plat.keymap = km; d.ds.p.cfg.Clipboard = cb })
	return cb
}

// readMemClip reads the clipboard on the page loop (after the keys sent
// before were handled).
func readMemClip(tp *testPage, cb *memClip) (s string) {
	tp.do(func(*Doc) { s = cb.s })
	return s
}

func TestEditCommandBindings(t *testing.T) {
	k := func(key string, m platform.Mods) platform.KeyEvent { return platform.KeyEvent{Key: key, Mods: m, Down: true} }
	for _, c := range []struct {
		ev   platform.KeyEvent
		mac  bool
		want editCmd
	}{
		{k("a", mCmd), true, editCmd{op: opSelectAll}},
		{k("a", mCtrl), true, editCmd{op: opParaStart}},
		{k("A", mCtrl|mShift), true, editCmd{op: opParaStart, extend: true}},
		{k("a", mCtrl), false, editCmd{op: opSelectAll}},
		{k("a", mCmd), false, editCmd{}},
		{k("c", mCmd), true, editCmd{op: opCopy}},
		{k("c", mCtrl), true, editCmd{}},
		{k("x", mCmd), true, editCmd{op: opCut}},
		{k("v", mCmd), true, editCmd{op: opPaste}},
		{k("v", mCtrl), true, editCmd{}},
		{k("z", mCmd), true, editCmd{op: opUndo}},
		{k("Z", mCmd|mShift), true, editCmd{op: opRedo}},
		{k("z", mCtrl), false, editCmd{op: opUndo}},
		{k("Z", mCtrl|mShift), false, editCmd{op: opRedo}},
		{k("y", mCtrl), false, editCmd{op: opRedo}},
		{k("y", mCmd), true, editCmd{}},
		{k("ArrowLeft", mOpt), true, editCmd{op: opWordLeft}},
		{k("ArrowRight", mOpt|mShift), true, editCmd{op: opWordRight, extend: true}},
		{k("ArrowLeft", mOpt), false, editCmd{}}, // the browser's Back
		{k("ArrowLeft", mCtrl), false, editCmd{op: opWordLeft}},
		{k("ArrowLeft", mCtrl), true, editCmd{}}, // Mission Control
		{k("ArrowLeft", mCmd), true, editCmd{op: opLineStart}},
		{k("ArrowRight", mCmd|mShift), true, editCmd{op: opLineEnd, extend: true}},
		{k("ArrowUp", mCmd), true, editCmd{op: opDocStart}},
		{k("ArrowDown", mCmd|mShift), true, editCmd{op: opDocEnd, extend: true}},
		{k("ArrowUp", mOpt), true, editCmd{op: opParaStart}},
		{k("Home", mCtrl), false, editCmd{op: opDocStart}},
		{k("Home", 0), true, editCmd{op: opLineStart}},
		{k("Backspace", mOpt), true, editCmd{op: opDelWordBack}},
		{k("Backspace", mCmd), true, editCmd{op: opDelLineStart}},
		{k("Delete", mCmd), true, editCmd{op: opDelLineEnd}},
		{k("Backspace", mCtrl), false, editCmd{op: opDelWordBack}},
		{k("Delete", mCtrl), false, editCmd{op: opDelWordFwd}},
		{k("Backspace", mShift), true, editCmd{op: opDelBack}},
		{k("e", mCtrl), true, editCmd{op: opParaEnd}},
		{k("f", mCtrl), true, editCmd{op: opCharRight}},
		{k("b", mCtrl), true, editCmd{op: opCharLeft}},
		{k("n", mCtrl), true, editCmd{op: opLineDown}},
		{k("p", mCtrl), true, editCmd{op: opLineUp}},
		{k("d", mCtrl), true, editCmd{op: opDelFwd}},
		{k("h", mCtrl), true, editCmd{op: opDelBack}},
		{k("k", mCtrl), true, editCmd{op: opDelParaEnd}},
		{k("k", mCtrl), false, editCmd{}},
		{k("Insert", mShift), false, editCmd{op: opPaste}},
		{k("Insert", mCtrl), false, editCmd{op: opCopy}},
		{k("a", mCmd|mCtrl), true, editCmd{}},
		{k("ArrowLeft", mCmd|mOpt), true, editCmd{}}, // the browser's tab switch
		{k("a", 0), true, editCmd{}},
	} {
		if got := editCommand(c.ev, c.mac); got != c.want {
			t.Errorf("editCommand(%q %v, mac=%v) = %+v, want %+v", c.ev.Key, c.ev.Mods, c.mac, got, c.want)
		}
	}
}

func TestMacEditKeysTextControl(t *testing.T) {
	tp := loadPage(t, `<input id=i style="width:300px"><textarea id=ta style="width:300px;height:80px"></textarea>
<script>i.addEventListener("beforeinput",function(e){log("bi:"+e.inputType)});</script>`)
	cb := setKeymap(tp, keymapMac)
	tp.click("i")
	tp.typeText("hello big world")
	sel := "[i.value,i.selectionStart,i.selectionEnd]"
	tp.key("ArrowLeft", mOpt)
	wantJS(t, tp, sel, `["hello big world",10,10]`)
	tp.key("ArrowLeft", mOpt|mShift)
	wantJS(t, tp, sel, `["hello big world",6,10]`)
	tp.key("ArrowLeft", mCmd)
	wantJS(t, tp, sel, `["hello big world",0,0]`)
	tp.key("ArrowRight", mOpt)
	wantJS(t, tp, sel, `["hello big world",5,5]`)
	tp.key("ArrowRight", mCmd|mShift)
	wantJS(t, tp, sel, `["hello big world",5,15]`)
	tp.key("c", mCmd)
	if s := readMemClip(tp, cb); s != " big world" {
		t.Errorf("⌘C copied %q", s)
	}
	tp.key("x", mCmd)
	wantJS(t, tp, sel, `["hello",5,5]`)
	tp.key("ArrowUp", mCmd)
	tp.key("v", mCmd)
	wantJS(t, tp, sel, `[" big worldhello",10,10]`)
	// plain Ctrl shortcuts are not the accelerator on macOS: Ctrl+V
	// pastes nothing, Ctrl+A/E/F/B/D/H/K are the Emacs bindings
	tp.key("v", mCtrl)
	wantJS(t, tp, sel, `[" big worldhello",10,10]`)
	tp.key("a", mCtrl)
	wantJS(t, tp, sel, `[" big worldhello",0,0]`)
	tp.key("d", mCtrl)
	tp.key("f", mCtrl)
	tp.key("f", mCtrl)
	tp.key("f", mCtrl)
	tp.key("b", mCtrl)
	wantJS(t, tp, sel, `["big worldhello",2,2]`)
	tp.key("h", mCtrl)
	tp.key("k", mCtrl)
	wantJS(t, tp, sel, `["b",1,1]`)
	tp.key("e", mCtrl)
	tp.typeText("ox one")
	tp.key("Backspace", mOpt)
	wantJS(t, tp, sel, `["box ",4,4]`)
	tp.key("Backspace", mCmd)
	wantJS(t, tp, sel, `["",0,0]`)
	// undo/redo: ⌘Z restores the cleared line with its selection, ⇧⌘Z
	// clears it again
	tp.key("z", mCmd)
	wantJS(t, tp, sel, `["box ",4,4]`)
	tp.key("z", mCmd)
	wantJS(t, tp, sel, `["box one",7,7]`)
	tp.key("Z", mCmd|mShift)
	wantJS(t, tp, sel, `["box ",4,4]`)
	tp.key("ArrowUp", 0) // single-line field: to the start (Cocoa)
	wantJS(t, tp, sel, `["box ",0,0]`)
	tp.key("a", mCmd)
	wantJS(t, tp, sel, `["box ",0,4]`)
	wantJS(t, tp, "L.slice(-4).join()", `"bi:deleteSoftLineBackward,bi:historyUndo,bi:historyUndo,bi:historyRedo"`)

	// textarea: ⌘←/→ are line edges, ⌘↑/↓ text edges, ⌥↑/↓ paragraphs
	tp.click("ta")
	tp.typeText("one two")
	tp.key("Enter", 0)
	tp.typeText("three four")
	tsel := "[ta.selectionStart,ta.selectionEnd]"
	tp.key("ArrowLeft", mCmd)
	wantJS(t, tp, tsel, `[8,8]`)
	tp.key("ArrowRight", mCmd)
	wantJS(t, tp, tsel, `[18,18]`)
	tp.key("ArrowUp", mOpt)
	wantJS(t, tp, tsel, `[8,8]`)
	tp.key("ArrowUp", mOpt) // at a paragraph start: the previous one
	wantJS(t, tp, tsel, `[0,0]`)
	tp.key("ArrowDown", mCmd|mShift)
	wantJS(t, tp, tsel, `[0,18]`)
	tp.key("ArrowRight", 0)
	tp.key("n", mCtrl) // last line: to the end
	tp.key("p", mCtrl)
	wantJS(t, tp, tsel, `[7,7]`)
	tp.key("n", mCtrl)
	wantJS(t, tp, tsel, `[15,15]`)
	tp.key("ArrowLeft", mCmd)
	tp.key("Backspace", mCmd) // at a line start: joins the lines
	wantJS(t, tp, "[ta.value,ta.selectionStart]", `["one twothree four",7]`)
}

func TestMacEditKeysEventsAndCancel(t *testing.T) {
	// keydown carries metaKey; preventDefault on it cancels the editing
	// command; a canceled beforeinput historyUndo keeps the value
	tp := loadPage(t, `<input id=i value="abc">
<script>i.addEventListener("keydown",function(e){if(e.key==="v"||e.key==="z"){log("kd:"+e.key+":"+e.metaKey+":"+e.ctrlKey);if(window.block)e.preventDefault()}});
i.addEventListener("beforeinput",function(e){if(e.inputType==="historyUndo"&&window.noUndo)e.preventDefault()});</script>`)
	cb := setKeymap(tp, keymapMac)
	tp.do(func(*Doc) { cb.s = "XY" })
	tp.click("i")
	tp.Eval("window.block=true")
	tp.idle()
	tp.key("v", mCmd)
	wantJS(t, tp, "i.value", `"abc"`)
	tp.Eval("window.block=false")
	tp.idle()
	tp.key("v", mCmd)
	wantJS(t, tp, "i.value", `"abcXY"`)
	tp.Eval("window.noUndo=true")
	tp.idle()
	tp.key("z", mCmd)
	wantJS(t, tp, "i.value", `"abcXY"`)
	tp.Eval("window.noUndo=false")
	tp.idle()
	tp.key("z", mCmd)
	wantJS(t, tp, "i.value", `"abc"`)
	wantJS(t, tp, "L.join()", `"kd:v:true:false,kd:v:true:false,kd:z:true:false,kd:z:true:false"`)
	// a value set by script drops the history
	tp.typeText("d")
	tp.Eval(`i.value="script"`)
	tp.idle()
	tp.key("z", mCmd)
	wantJS(t, tp, "i.value", `"script"`)
}

func TestPCEditKeysUndo(t *testing.T) {
	tp := loadPage(t, `<textarea id=ta></textarea>`)
	setKeymap(tp, keymapPC)
	tp.click("ta")
	tp.typeText("one two")
	tp.key("Backspace", mCtrl)
	wantJS(t, tp, "ta.value", `"one "`)
	tp.typeText("six")
	tp.key("ArrowLeft", 0) // caret movement ends the typing step
	tp.key("ArrowRight", 0)
	tp.typeText("!")
	tp.key("z", mCtrl)
	wantJS(t, tp, "ta.value", `"one six"`)
	tp.key("z", mCtrl)
	wantJS(t, tp, "ta.value", `"one "`)
	tp.key("z", mCtrl)
	wantJS(t, tp, "[ta.value,ta.selectionStart]", `["one two",7]`)
	tp.key("y", mCtrl)
	tp.key("Z", mCtrl|mShift)
	wantJS(t, tp, "ta.value", `"one six"`)
	// ⌘ shortcuts are not editing commands outside macOS
	tp.key("a", mCmd)
	tp.key("Backspace", mCmd)
	wantJS(t, tp, "ta.value", `"one six"`)
	// Ctrl+Home, Ctrl+Delete
	tp.key("Home", mCtrl)
	tp.key("Delete", mCtrl)
	wantJS(t, tp, "ta.value", `" six"`)
	// a new edit clears the redo list
	tp.key("z", mCtrl)
	tp.typeText("x")
	tp.key("y", mCtrl)
	wantJS(t, tp, "ta.value", `"xone six"`)
	// a run of Backspace (or Delete) is one step, like typing
	tp.key("End", mCtrl)
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	tp.key("Home", mCtrl)
	tp.key("Delete", 0)
	tp.key("Delete", 0)
	wantJS(t, tp, "ta.value", `"ne s"`)
	tp.key("z", mCtrl)
	wantJS(t, tp, "[ta.value,ta.selectionStart]", `["xone s",0]`)
	tp.key("z", mCtrl)
	wantJS(t, tp, "[ta.value,ta.selectionStart]", `["xone six",8]`)
}

func TestMacEditKeysContentEditable(t *testing.T) {
	tp := loadPage(t, ceBox+`<div id=a>hello big world</div><div id=b>second line</div></div>
<script>ed.addEventListener("beforeinput",function(e){log("bi:"+e.inputType)});</script>`)
	cb := setKeymap(tp, keymapMac)
	tp.click("a")
	tp.key("ArrowRight", mCmd)
	tp.key("ArrowLeft", mOpt)
	tp.typeText("X")
	wantJS(t, tp, "a.textContent", `"hello big Xworld"`)
	tp.key("ArrowLeft", mCmd)
	tp.key("ArrowRight", mOpt|mShift)
	tp.key("x", mCmd)
	if s := readMemClip(tp, cb); s != "hello" {
		t.Errorf("⌘X copied %q", s)
	}
	wantJS(t, tp, "a.textContent", `" big Xworld"`)
	tp.key("z", mCmd)
	wantJS(t, tp, "[a.textContent,getSelection().toString()]", `["hello big Xworld","hello"]`)
	tp.key("z", mCmd) // the typing step
	wantJS(t, tp, "a.textContent", `"hello big world"`)
	tp.key("Z", mCmd|mShift)
	tp.key("Z", mCmd|mShift)
	wantJS(t, tp, "a.textContent", `" big Xworld"`)
	tp.key("ArrowDown", mCmd) // end of the host
	tp.key("Backspace", mCmd)
	wantJS(t, tp, "[a.textContent,b.textContent]", `[" big Xworld",""]`)
	tp.key("k", mCtrl) // at the block end: nothing to the right in this block
	tp.key("ArrowUp", mCmd)
	tp.key("k", mCtrl)
	wantJS(t, tp, "a.textContent", `""`)
	tp.key("a", mCmd)
	wantJS(t, tp, "[getSelection().anchorNode===ed,getSelection().focusNode===ed,getSelection().focusOffset===ed.childNodes.length]", `[true,true,true]`)
	wantJS(t, tp, "L.indexOf('bi:historyUndo')>=0&&L.indexOf('bi:historyRedo')>=0&&L.indexOf('bi:deleteSoftLineBackward')>=0", `true`)
}

func TestContentEditableUndoHostile(t *testing.T) {
	// script mutations inside the host drop the history (a snapshot would
	// revert them); listeners that remove the host or mutate the tree
	// during undo must not crash or edit outside the host
	tp := loadPage(t, ceBox+`ab</div><p id=out>out</p>
<script>var n=0,E=ed;ed.addEventListener("input",function(e){if(e.inputType==="historyUndo"){n++;if(n===2)ed.remove()}});</script>`)
	setKeymap(tp, keymapPC)
	tp.click("ed")
	tp.key("End", mCtrl)
	tp.typeText("cd")
	tp.key("Enter", 0)
	tp.typeText("e")
	tp.Eval(`ed.appendChild(document.createTextNode("S"))`)
	tp.idle()
	tp.key("z", mCtrl) // history dropped: nothing
	wantJS(t, tp, "ed.textContent", `"abcdeS"`)
	tp.typeText("f")
	tp.key("z", mCtrl)
	wantJS(t, tp, "ed.textContent", `"abcdeS"`)
	tp.key("y", mCtrl)
	wantJS(t, tp, "ed.textContent", `"abcdefS"`)
	tp.key("z", mCtrl) // n=2: the input listener removes the host
	tp.key("z", mCtrl)
	tp.key("y", mCtrl)
	wantJS(t, tp, "[out.textContent,E.isConnected]", `["out",false]`)
}
