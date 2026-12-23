package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/platform"
)

// Real-input interaction regressions (engine side of the oracle's
// interact cases) and hostile-page robustness of the input paths:
// contenteditable editing, drag and drop, pointer capture.

var evalSeq int

// evalJS evaluates expr in the page and returns its JSON.
func evalJS(tp *testPage, expr string) string {
	tp.t.Helper()
	evalSeq++
	tag := fmt.Sprintf("R%d:", evalSeq)
	tp.Eval(`console.log(` + strconv.Quote(tag) + `+JSON.stringify(` + expr + `))`)
	tp.idle()
	var out []string
	tp.waitFor("eval "+expr, func(*Doc) bool { out = tp.logs.get("log " + tag); return len(out) > 0 })
	return out[0]
}

func (tp *testPage) mouseAt(kind platform.MouseKind, x, y, buttons int) {
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: kind, Button: platform.ButtonLeft, Buttons: buttons})
}

// moveSync moves the pointer and waits until the move was handled (moves
// queued back to back are coalesced into one).
func (tp *testPage) moveSync(x, y, buttons int) {
	tp.mouseAt(platform.MouseMove, x, y, buttons)
	tp.do(func(*Doc) {})
}

func (tp *testPage) clickAt(x, y int) {
	tp.mouseAt(platform.MouseMove, x, y, 0)
	tp.mouseAt(platform.MouseDown, x, y, 1)
	tp.mouseAt(platform.MouseUp, x, y, 0)
}

func loadPage(t *testing.T, body string) *testPage {
	t.Helper()
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><style>html,body{margin:0}body{font:16px/20px sans-serif}</style>
<script>window.L=[];function log(s){L.push(String(s))}</script></head><body>` + body + `</body></html>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	return tp
}

func wantJS(t *testing.T, tp *testPage, expr, want string) {
	t.Helper()
	if got := evalJS(tp, expr); got != want {
		t.Errorf("%s = %s, want %s", expr, got, want)
	}
}

func TestInteractClickDisabledAndRadio(t *testing.T) {
	tp := loadPage(t, `<div id=wrap style="padding:10px"><button id=b disabled style="width:100px;height:30px">off</button></div>
<input type=radio name=g id=r1 checked style="margin:0;width:16px;height:16px"><input type=radio name=g id=r2 style="margin:0;width:16px;height:16px">
<input type=radio name=g id=r3 style="margin:0;width:16px;height:16px">
<script>wrap.addEventListener("click",function(e){log("click:"+e.target.id)});
document.addEventListener("change",function(e){log("change:"+e.target.id)});</script>`)
	tp.click("b")
	tp.click("r1") // already checked: no change
	tp.key("ArrowRight", 0)
	tp.key("ArrowLeft", 0)
	tp.key("ArrowLeft", 0) // wraps to r3
	wantJS(t, tp, "L.join()", `"change:r2,change:r1,change:r3"`)
	wantJS(t, tp, "document.activeElement.id", `"r3"`)
}

func TestInteractHoverBeforeMouseover(t *testing.T) {
	tp := loadPage(t, `<style>#box{width:100px;height:100px;background:rgb(1,2,3)}#box:hover{background:rgb(0,128,0)}</style><div id=box></div>
<script>box.addEventListener("mouseover",function(){log(getComputedStyle(box).backgroundColor)});
box.addEventListener("pointerover",function(e){log("btn:"+e.button)});</script>`)
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
	wantJS(t, tp, "L.join()", `"btn:-1,rgb(0, 128, 0)"`)
}

func TestInteractTextareaSelectionAndCommit(t *testing.T) {
	tp := loadPage(t, `<textarea id=ta style="width:200px;height:60px"></textarea>
<script>["keydown","beforeinput","input","keyup"].forEach(function(t){ta.addEventListener(t,function(e){log(t+(e.inputType?":"+e.inputType:""))})});</script>`)
	tp.click("ta")
	tp.typeText("ab")
	wantJS(t, tp, "[ta.selectionStart,ta.selectionEnd]", `[2,2]`)
	tp.Eval("L.length=0;ta.setSelectionRange(1,1)")
	tp.idle()
	// an IME-less commit: no key events
	tp.SendInput(platform.KeyEvent{Key: "xyz", Text: "xyz", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "xyz", Down: false})
	wantJS(t, tp, "[ta.value,ta.selectionStart,L.join()]", `["axyzb",4,"beforeinput:insertText,input:insertText"]`)
	// blur keeps the selection
	tp.Eval("ta.blur()")
	tp.idle()
	wantJS(t, tp, "ta.selectionStart", `4`)
}

func TestInteractSelectTypeAhead(t *testing.T) {
	tp := loadPage(t, `<select id=s><option>apple<option>banana<option>cherry<option>cranberry</select>`)
	tp.Eval("s.focus()")
	tp.idle()
	tp.typeText("c")
	wantJS(t, tp, "s.value", `"cherry"`)
	tp.typeText("r")
	wantJS(t, tp, "s.value", `"cranberry"`)
}

func TestInteractPatternInvalid(t *testing.T) {
	tp := loadPage(t, `<input id=t pattern="[0-9]+">`)
	tp.click("t")
	tp.typeText("1a")
	wantJS(t, tp, "[t.matches(':invalid'),t.matches(':valid')]", `[true,false]`)
	tp.key("Backspace", 0)
	wantJS(t, tp, "[t.matches(':invalid'),t.matches(':valid')]", `[false,true]`)
}

func TestInteractPointerCaptureRemoved(t *testing.T) {
	tp := loadPage(t, `<div id=a style="position:absolute;left:0;top:0;width:100px;height:100px"></div>
<div id=b style="position:absolute;left:200px;top:0;width:100px;height:100px"></div>
<script>a.addEventListener("pointerdown",function(e){a.setPointerCapture(e.pointerId)});
["gotpointercapture","lostpointercapture","pointermove"].forEach(function(t){document.addEventListener(t,function(e){log(t+":"+(e.target.id||e.target.nodeName))})});
a.addEventListener("gotpointercapture",function(){a.remove()});</script>`)
	tp.mouseAt(platform.MouseMove, 50, 50, 0)
	tp.mouseAt(platform.MouseDown, 50, 50, 1)
	tp.moveSync(250, 50, 1)
	tp.moveSync(260, 50, 1)
	tp.mouseAt(platform.MouseUp, 260, 50, 0)
	// capture granted, the target removed: lost at the document, events
	// go to the element under the pointer again
	wantJS(t, tp, "L.filter(function(s){return s.indexOf('pointermove:a')<0}).join()",
		`"gotpointercapture:a,lostpointercapture:#document,pointermove:b,pointermove:b"`)
}

func TestInteractDragAndDrop(t *testing.T) {
	tp := loadPage(t, `<div id=d draggable=true style="position:absolute;left:0;top:0;width:100px;height:50px">d</div>
<div id=z style="position:absolute;left:200px;top:0;width:100px;height:100px"></div>
<input id=t style="position:absolute;left:0;top:200px;width:200px;height:24px">
<script>var seen={};["dragstart","dragenter","dragleave","drop","dragend","mouseup","click"].forEach(function(t){document.addEventListener(t,function(e){log(t+":"+(e.target.id||e.target.nodeName))})});
d.addEventListener("dragstart",function(e){e.dataTransfer.setData("text","hello")});
z.addEventListener("dragover",function(e){e.preventDefault()});z.addEventListener("drop",function(e){log("data:"+e.dataTransfer.getData("text/plain"));e.preventDefault()});</script>`)
	drag := func(x0, y0, x1, y1 int) {
		tp.mouseAt(platform.MouseMove, x0, y0, 0)
		tp.mouseAt(platform.MouseDown, x0, y0, 1)
		tp.moveSync(x0+10, y0+10, 1)
		tp.moveSync(x1, y1, 1)
		tp.mouseAt(platform.MouseUp, x1, y1, 0)
	}
	drag(50, 25, 250, 50)
	wantJS(t, tp, "L.join()", `"dragstart:d,dragenter:d,dragenter:z,dragleave:d,data:hello,drop:z,dragend:d"`)
	// dropping text on an input inserts it
	tp.Eval("L.length=0")
	tp.idle()
	drag(50, 25, 50, 212)
	wantJS(t, tp, "t.value", `"hello"`)
	// a source removed in dragstart: no drag, no crash
	tp.Eval(`L.length=0;d.addEventListener("dragstart",function(){d.remove()})`)
	tp.idle()
	drag(50, 25, 250, 50)
	wantJS(t, tp, "L.indexOf('drop:z')", `-1`)
}

func TestInteractDragEscape(t *testing.T) {
	tp := loadPage(t, `<div id=d draggable=true style="width:100px;height:50px">d</div>
<script>["dragend","dragleave","mouseup"].forEach(function(t){document.addEventListener(t,function(e){log(t+(e.dataTransfer?":"+e.dataTransfer.dropEffect:""))})});</script>`)
	tp.mouseAt(platform.MouseMove, 50, 25, 0)
	tp.mouseAt(platform.MouseDown, 50, 25, 1)
	tp.moveSync(70, 40, 1)
	tp.key("Escape", 0)
	tp.mouseAt(platform.MouseUp, 70, 40, 0)
	wantJS(t, tp, "L.slice(0,2).join()", `"dragleave:none,dragend:none"`)
}

const ceBox = `<div id=ed contenteditable style="width:400px;min-height:40px;padding:4px">`

func TestContentEditableEditing(t *testing.T) {
	tp := loadPage(t, ceBox+`<div id=a>ab</div><div id=b>cd</div></div>`)
	tp.click("b")
	tp.key("End", 0)
	tp.typeText("e")
	tp.key("Home", 0)
	tp.key("Backspace", 0) // merges b into a
	wantJS(t, tp, "ed.innerHTML", `"<div id=\"a\">abcde</div>"`)
	tp.key("Enter", 0)
	tp.typeText("x")
	wantJS(t, tp, "ed.innerHTML", `"<div id=\"a\">ab</div><div>xcde</div>"`)
	tp.key("Enter", platform.ModShift)
	wantJS(t, tp, "ed.innerHTML", `"<div id=\"a\">ab</div><div>x<br>cde</div>"`)
	tp.key("Backspace", 0)
	tp.key("ArrowLeft", platform.ModShift)
	tp.typeText("Q")
	wantJS(t, tp, "ed.textContent", `"abQcde"`)
	tp.key("Delete", 0)
	tp.key("ArrowRight", 0)
	tp.key("Delete", 0)
	wantJS(t, tp, "ed.textContent", `"abQd"`)
	// select all and paste plain text with a line break
	cb := &memClip{s: "one\ntwo"}
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = cb })
	tp.key("a", platform.ModCtrl)
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "[ed.textContent,ed.getElementsByTagName('br').length>0]", `["onetwo",true]`)
}

type memClip struct{ s string }

func (m *memClip) ReadClipboard() (string, error) { return m.s, nil }
func (m *memClip) WriteClipboard(s string) error  { m.s = s; return nil }

func TestContentEditableHostile(t *testing.T) {
	// listeners that tear the host out, move the caret outside it, or
	// mutate the tree must not crash editing or edit outside the host
	tp := loadPage(t, ceBox+`ab</div><p id=out>outside</p>
<div id=nest contenteditable><span contenteditable=false>ro<b id=inner contenteditable>in</b></span>tail</div>
<script>var E=ed,n=0;ed.addEventListener("beforeinput",function(e){n++;
 if(n===2){getSelection().collapse(document.getElementById("out").firstChild,1)}
 if(n===3){ed.remove()}});
ed.addEventListener("input",function(){if(n===1)ed.appendChild(document.createElement("hr"))});</script>`)
	tp.click("ed")
	tp.key("End", 0)
	tp.typeText("x") // n=1: edits, input listener appends <hr>
	tp.typeText("y") // n=2: caret moved outside: no edit
	tp.typeText("z") // n=3: host removed: no edit
	tp.typeText("w") // host gone: nothing
	wantJS(t, tp, "[out.textContent,E.textContent,E.isConnected]", `["outside","abx",false]`)
	// nested editing host inside a non-editable island
	tp.click("inner")
	tp.key("End", 0)
	tp.typeText("Z")
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	wantJS(t, tp, "nest.textContent", `"rotail"`)
}

func TestContentEditableDeepAndWide(t *testing.T) {
	// deep inline nesting and a host with many children stay bounded
	deep := strings.Repeat("<span>", 2000) + "x" + strings.Repeat("</span>", 2000)
	tp := loadPage(t, ceBox+deep+`</div><div id=w contenteditable>`+strings.Repeat("a<b>b</b>", 3000)+`</div>`)
	tp.Eval(`var t=ed.getElementsByTagName("span")[1999].firstChild;ed.focus();getSelection().collapse(t,1)`)
	tp.idle()
	tp.key("Enter", 0)
	tp.typeText("q")
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	tp.key("Backspace", 0)
	wantJS(t, tp, "ed.isConnected", `true`)
	tp.Eval(`w.focus();getSelection().collapse(w,1)`)
	tp.idle()
	tp.key("Enter", 0)
	tp.typeText("r")
	wantJS(t, tp, "w.textContent.indexOf('r')", `1`)
}

// TestContentEditableRandom runs random key sequences over random
// editable structures (blocks, inline elements, line breaks, nested
// non-editable islands with editing hosts inside, whitespace runs) and
// checks that editing never panics, keeps the caret inside the host and
// never touches content outside it.
func TestContentEditableRandom(t *testing.T) {
	rnd := uint64(12345)
	next := func(n int) int {
		rnd ^= rnd << 13
		rnd ^= rnd >> 7
		rnd ^= rnd << 17
		return int(rnd % uint64(n))
	}
	var gen func(depth int) string
	gen = func(depth int) string {
		var b strings.Builder
		for i, n := 0, 1+next(4); i < n; i++ {
			switch k := next(10); {
			case k < 3 || depth > 3:
				b.WriteString([]string{"ab", " c d ", "\n  ", "é😀x", "", "  "}[next(6)])
			case k == 3:
				b.WriteString("<br>")
			case k == 4:
				b.WriteString(`<span contenteditable=false>ro<b contenteditable>in</b></span>`)
			case k == 5:
				b.WriteString("<img style='width:5px;height:5px'>")
			case k == 6:
				b.WriteString("<x-y>q</x-y>")
			default:
				tag := []string{"div", "p", "span", "b", "li", "h1"}[next(6)]
				b.WriteString("<" + tag + ">" + gen(depth+1) + "</" + tag + ">")
			}
		}
		return b.String()
	}
	keys := []struct {
		k    string
		mods platform.Mods
	}{{"Backspace", 0}, {"Delete", 0}, {"Enter", 0}, {"Enter", platform.ModShift}, {"ArrowLeft", 0}, {"ArrowRight", 0},
		{"ArrowUp", 0}, {"ArrowDown", 0}, {"Home", 0}, {"End", 0}, {"ArrowLeft", platform.ModShift},
		{"ArrowRight", platform.ModShift | platform.ModCtrl}, {"Backspace", platform.ModCtrl}, {"Delete", platform.ModCtrl},
		{"Home", platform.ModCtrl}, {"a", platform.ModCtrl}}
	for round := 0; round < ceRandRounds; round++ {
		// a custom element mutating itself when moved, and an observer
		// tearing nodes out between keystrokes
		tp := loadPage(t, `<p id=out>outside</p>`+ceBox+gen(0)+`</div><p id=out2>after</p>
<script>var seed=7;function rnd(){seed=(seed*1103515245+12345)%2147483648;return seed/2147483648}
customElements.define("x-y",class extends HTMLElement{connectedCallback(){if(this.childNodes.length<3)this.appendChild(document.createElement("i"))}
disconnectedCallback(){if(this.parentNode)this.parentNode.removeChild(this)}});
new MutationObserver(function(){if(rnd()<0.2&&ed.firstChild)ed.firstChild.remove();else if(rnd()<0.2)ed.appendChild(document.createTextNode("m"))}).observe(ed,{subtree:true,childList:true,characterData:true});</script>`)
		tp.click("ed")
		for i := 0; i < 60; i++ {
			if next(3) == 0 {
				tp.typeText(string(rune('a' + next(26))))
				continue
			}
			k := keys[next(len(keys))]
			tp.key(k.k, k.mods)
		}
		if testing.Verbose() {
			t.Logf("round %d: %s", round, evalJS(tp, "ed.innerHTML.slice(0,300)"))
		}
		wantJS(t, tp, "[out.textContent,out2.textContent,ed.isConnected]", `["outside","after",true]`)
		wantJS(t, tp, "(function(){var s=getSelection();return !s.rangeCount||ed.contains(s.focusNode)})()", `true`)
		tp.do(func(d *Doc) {
			if n := d.PanicCount(); n != 0 {
				t.Fatalf("round %d: %d panics", round, n)
			}
		})
	}
}

var ceRandRounds = 6

func TestInteractFrameGeometryAndClick(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body style="margin:0"><iframe id=f src="/c" style="position:absolute;left:20px;top:20px;width:300px;height:200px;border:2px solid;transform:scale(2);transform-origin:0 0"></iframe></body>`,
		"/c": `<body style="margin:0"><button id=b style="position:absolute;left:10px;top:10px;width:50px;height:20px" onclick="parent.console.log('frame-click:'+event.clientX+','+event.clientY)">b</button></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("frame", func(d *Doc) bool { c := childDoc(d); return c != nil && c.doc.GetElementByID("b") != nil })
	// geometry of a frame's node asked by the parent's script comes from
	// the frame's layout
	wantJS(t, tp, "(function(){var r=f.contentDocument.getElementById('b').getBoundingClientRect();return [r.left,r.top,r.width]})()", `[10,10,50]`)
	// a click on the scaled frame maps through the transform: button
	// centre (35,20) in the frame is at 20+2*(2+35), 20+2*(2+20)
	tp.clickAt(94, 64)
	tp.waitFor("frame click", func(*Doc) bool { return tp.logs.has("log frame-click:35,20") })
	wantJS(t, tp, "document.activeElement.id", `"f"`)
}

// BenchmarkInvalidPatternRestyle restyles 500 inputs whose :invalid state
// depends on a pattern (the validity hook runs the pattern per match).
func BenchmarkInvalidPatternRestyle(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<style>input:invalid{background:red}.x input{color:blue}</style>`+strings.Repeat(`<input pattern="[0-9]+" value="12a">`, 500))
	}))
	defer srv.Close()
	p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: true, ScriptTimeLimit: 5 * time.Second})
	defer p.Close()
	p.Navigate(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p.WaitIdle(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p.Do(ctx, func(d *Doc) {
			body := d.Document().Body()
			if body.HasAttribute("class") {
				body.RemoveAttribute("class")
			} else {
				body.SetAttribute("class", "x")
			}
			d.Layout()
		})
	}
}
