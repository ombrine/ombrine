package engine

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
)

// Tests of the automation API (agentapi*.go).

func agentSnap(t *testing.T, tp *testPage, o AgentSnapshotOptions) AgentSnapshot {
	t.Helper()
	var s AgentSnapshot
	tp.do(func(d *Doc) { s = d.AgentSnapshot(o) })
	return s
}

func agentByID(tp *testPage, id string) *dom.Node {
	var n *dom.Node
	tp.do(func(d *Doc) { n = d.Document().GetElementByID(id) })
	return n
}

func agentEval(t *testing.T, tp *testPage, src string, el *dom.Node) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	return tp.AgentEval(ctx, src, el, 0)
}

func wantLine(t *testing.T, text, re string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)` + re).FindString(text)
	if m == "" {
		t.Errorf("snapshot lacks %q:\n%s", re, text)
	}
	return m
}

func TestAgentSnapshotFormat(t *testing.T) {
	tp := loadPage(t, `<title>Snap</title><h1>Example Domain</h1>
<p>This domain is for <b>use</b> in examples. <a href="/more">More information...</a></p>
<label for=q>Search</label><input id=q value="hello">
<input type=checkbox id=c checked aria-label="Remember me">
<button disabled>Sign in</button>
<select id=s aria-label="Country"><option>France</option><option selected>Spain</option></select>
<div aria-hidden=true>secret</div><div style="display:none">gone</div>
<div><div><span>deep</span></div></div>
<iframe style="width:200px;height:80px" srcdoc="<title>Inner</title><p>inside</p>"></iframe>`)
	tp.waitFor("frame", func(d *Doc) bool { return strings.Contains(d.AgentSnapshot(AgentSnapshotOptions{}).Text, "inside") })
	s := agentSnap(t, tp, AgentSnapshotOptions{})
	txt := s.Text
	t.Logf("snapshot:\n%s", txt)
	wantLine(t, txt, `^- document "Snap" \[ref=e\d+\]:$`)
	wantLine(t, txt, `^  - heading "Example Domain" \[level=1\] \[ref=e\d+\]$`)
	wantLine(t, txt, `^  - paragraph \[ref=e\d+\]:$`)
	wantLine(t, txt, `^    - text: This domain is for use in examples\.$`)
	wantLine(t, txt, `^    - link "More information\.\.\." \[ref=e\d+\]$`) // URLs only on request
	wantLine(t, agentSnap(t, tp, AgentSnapshotOptions{URLs: true}).Text, `^    - link "More information\.\.\." \[ref=e\d+\] \[url=http://127\.0\.0\.1:\d+/more\]$`)
	wantLine(t, txt, `^  - textbox "Search" \[ref=e\d+\]: hello$`)
	wantLine(t, txt, `^  - checkbox "Remember me" \[checked\] \[ref=e\d+\]$`)
	wantLine(t, txt, `^  - button "Sign in" \[disabled\] \[ref=e\d+\]$`)
	wantLine(t, txt, `^  - combobox "Country" \[expanded=false\] \[ref=e\d+\]:\n    - option "France" \[ref=e\d+\]\n    - option "Spain" \[selected\] \[ref=e\d+\]$`)
	wantLine(t, txt, `^  - text: deep$`)
	wantLine(t, txt, `^  - iframe \[ref=e\d+\]:\n    - document "Inner" \[ref=e\d+\]:\n      - paragraph \[ref=e\d+\]:\n        - text: inside$`)
	for _, bad := range []string{"secret", "gone", "generic", "LabelText"} {
		if strings.Contains(txt, bad) {
			t.Errorf("snapshot contains %q:\n%s", bad, txt)
		}
	}
	if s.Truncated || s.Nodes != strings.Count(txt, "\n") {
		t.Errorf("nodes %d truncated %v for %d lines", s.Nodes, s.Truncated, strings.Count(txt, "\n"))
	}
	// All keeps the generic containers
	if all := agentSnap(t, tp, AgentSnapshotOptions{All: true}).Text; !strings.Contains(all, "generic") && !strings.Contains(all, "label") {
		t.Errorf("All snapshot without generic nodes:\n%s", all)
	}

	// truncation
	tr := agentSnap(t, tp, AgentSnapshotOptions{MaxNodes: 3})
	if !tr.Truncated || tr.Nodes < 3 || tr.Omitted == 0 {
		t.Fatalf("truncated %+v", tr)
	}
	wantLine(t, tr.Text, `- \.\.\. \(\d+ more nodes; raise max_nodes`)
	if tr.Nodes != 3 {
		t.Errorf("max_nodes 3 gave %d nodes", tr.Nodes)
	}

	// subtree by root
	sel := agentByID(tp, "s")
	sub := agentSnap(t, tp, AgentSnapshotOptions{Root: sel})
	if !strings.HasPrefix(sub.Text, `- combobox "Country"`) || strings.Contains(sub.Text, "heading") {
		t.Errorf("subtree snapshot:\n%s", sub.Text)
	}
}

func TestAgentSnapshotStrings(t *testing.T) {
	long := strings.Repeat("x", 300)
	tp := loadPage(t, `<button id=b>a&#x202E;b&#x0007;"q"\</button><p>`+long+`</p>
<input id=pw type=password value=secret aria-label=Password><input placeholder="Find it" id=f>`)
	txt := agentSnap(t, tp, AgentSnapshotOptions{MaxText: 20}).Text
	wantLine(t, txt, `- button "ab\\"q\\"\\\\" \[ref=e\d+\]$`)
	wantLine(t, txt, `- text: x{20}…$`)
	wantLine(t, txt, `- textbox "Find it" \[ref=e\d+\]$`)
	if strings.Contains(txt, "secret") {
		t.Errorf("password value in snapshot:\n%s", txt)
	}
	var e AgentElement
	pw := agentByID(tp, "pw")
	tp.do(func(d *Doc) { e = d.AgentElement(pw) })
	if strings.Contains(e.Value, "secret") || e.Value == "" {
		t.Errorf("password element value %q", e.Value)
	}
}

func TestAgentSnapshotViewport(t *testing.T) {
	tp := loadPage(t, `<h1>Top</h1><div style="height:3000px"></div><h2 id=far>Far away</h2>`)
	txt := agentSnap(t, tp, AgentSnapshotOptions{ViewportOnly: true}).Text
	if !strings.Contains(txt, "Top") || strings.Contains(txt, "Far away") {
		t.Errorf("viewport snapshot:\n%s", txt)
	}
	far := agentByID(tp, "far")
	var e AgentElement
	tp.do(func(d *Doc) { e = d.AgentScrollIntoView(far) })
	if !e.InViewport || !e.Visible || e.Rect.Min.Y < 0 || e.Rect.Max.Y > 600 {
		t.Fatalf("after scroll into view: %+v", e)
	}
	txt = agentSnap(t, tp, AgentSnapshotOptions{ViewportOnly: true}).Text
	if strings.Contains(txt, "Top") || !strings.Contains(txt, "Far away") {
		t.Errorf("viewport snapshot after scrolling:\n%s", txt)
	}
	// hit test at the element's center
	var hit *dom.Node
	tp.do(func(d *Doc) { hit = d.AgentHitTest((e.Rect.Min.X+e.Rect.Max.X)/2, (e.Rect.Min.Y+e.Rect.Max.Y)/2) })
	if hit != far {
		t.Errorf("hit test: %v", hit)
	}
}

func TestAgentRefs(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<h1 id=h>Head</h1><button id=b>Go</button>`,
		"/b": `<h1>Other</h1>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	first := agentSnap(t, tp, AgentSnapshotOptions{}).Text
	ref := strings.TrimSuffix(strings.TrimPrefix(regexp.MustCompile(`\[ref=e\d+\]`).FindString(wantLine(t, first, `heading "Head".*`)), "[ref="), "]")
	second := agentSnap(t, tp, AgentSnapshotOptions{}).Text
	if first != second {
		t.Errorf("refs not stable:\n%s\n---\n%s", first, second)
	}
	h := agentByID(tp, "h")
	var got *dom.Node
	var err error
	var direct string
	tp.do(func(d *Doc) { got, err = d.AgentResolve(ref); direct = d.AgentRef(h) })
	if err != nil || got != h || direct != ref {
		t.Fatalf("resolve %s: %v %v (AgentRef %s)", ref, got, err, direct)
	}
	tp.do(func(d *Doc) { _, err = d.AgentResolve("e999999") })
	if err == nil || !strings.Contains(err.Error(), "unknown ref e999999: no snapshot or query") {
		t.Errorf("unknown ref error: %v", err)
	}
	tp.do(func(d *Doc) { _, err = d.AgentResolve("x1") })
	if err == nil || !strings.Contains(err.Error(), "invalid ref") {
		t.Errorf("invalid ref error: %v", err)
	}
	// stale: removed from the document
	evalJS(tp, `(document.getElementById("h").remove(), 1)`)
	tp.do(func(d *Doc) { _, err = d.AgentResolve(ref) })
	if err == nil || !strings.Contains(err.Error(), "was removed from the page") {
		t.Errorf("stale ref error: %v", err)
	}
	// a new document: old refs no longer resolve
	bref := strings.TrimSuffix(strings.TrimPrefix(regexp.MustCompile(`\[ref=e\d+\]`).FindString(wantLine(t, first, `button "Go".*`)), "[ref="), "]")
	tp.load(s.URL + "/b")
	tp.do(func(d *Doc) { _, err = d.AgentResolve(bref) })
	if err == nil || !strings.Contains(err.Error(), "is stale: it belongs to an earlier page") {
		t.Errorf("ref after navigation: %v", err)
	}
	other := agentSnap(t, tp, AgentSnapshotOptions{}).Text
	if strings.Contains(other, "[ref="+bref+"]") {
		t.Errorf("ref reused after navigation:\n%s", other)
	}
}

func TestAgentForms(t *testing.T) {
	tp := loadPage(t, `<input id=t value=old><textarea id=ta></textarea><input id=ro readonly value=x><input id=dis disabled>
<div id=ce contenteditable>edit me</div>
<select id=s><option value=a>Alpha</option><option value=b>Beta</option></select>
<select id=m multiple><option value=1>One</option><option value=2>Two</option><option value=3>Three</option></select>
<input type=checkbox id=c><input type=radio name=r id=r1 checked><input type=radio name=r id=r2>
<input type=file id=f multiple>
<script>for (const ev of ["input","change"]) document.addEventListener(ev, e => log(ev+":"+e.target.id+":"+e.isTrusted+":"+(e.target.value||"")))</script>`)
	set := func(id, v string) error {
		var err error
		n := agentByID(tp, id)
		tp.do(func(d *Doc) { err = d.AgentSetValue(n, v) })
		return err
	}
	if err := set("t", "new value"); err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "L.join()", `"input:t:true:new value,change:t:true:new value"`)
	wantJS(t, tp, "document.activeElement.id", `"t"`)
	evalJS(tp, "(L.length=0)")
	if err := set("ta", "line1\nline2"); err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "ta.value", `"line1\nline2"`)
	if err := set("ro", "y"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("readonly: %v", err)
	}
	if err := set("dis", "y"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled: %v", err)
	}
	if err := set("s", "y"); err == nil {
		t.Error("set value of a select")
	}
	if err := set("ce", "replaced"); err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "ce.textContent", `"replaced"`)

	// select
	var vals []string
	var err error
	s, m := agentByID(tp, "s"), agentByID(tp, "m")
	evalJS(tp, "(L.length=0)")
	tp.do(func(d *Doc) { vals, err = d.AgentSelectOptions(s, []string{"Beta"}) })
	if err != nil || strings.Join(vals, ",") != "b" {
		t.Fatalf("select by label: %v %v", vals, err)
	}
	wantJS(t, tp, "L.join()", `"input:s:true:b,change:s:true:b"`)
	tp.do(func(d *Doc) { vals, err = d.AgentSelectOptions(m, []string{"1", "Three"}) })
	if err != nil || strings.Join(vals, ",") != "1,3" {
		t.Fatalf("multiple select: %v %v", vals, err)
	}
	tp.do(func(d *Doc) { _, err = d.AgentSelectOptions(s, []string{"a", "b"}) })
	if err == nil {
		t.Error("several values for a single select")
	}
	tp.do(func(d *Doc) { _, err = d.AgentSelectOptions(s, []string{"zzz"}) })
	if err == nil || !strings.Contains(err.Error(), "no option") {
		t.Errorf("missing option: %v", err)
	}

	// checkbox / radio
	c, r1, r2 := agentByID(tp, "c"), agentByID(tp, "r1"), agentByID(tp, "r2")
	tp.do(func(d *Doc) { err = d.AgentSetChecked(c, true) })
	if err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "c.checked", "true")
	tp.do(func(d *Doc) { err = d.AgentSetChecked(c, true) }) // no change
	wantJS(t, tp, "c.checked", "true")
	tp.do(func(d *Doc) { err = d.AgentSetChecked(r1, false) })
	if err == nil {
		t.Error("unchecked a radio button")
	}
	tp.do(func(d *Doc) { err = d.AgentSetChecked(r2, true) })
	wantJS(t, tp, "[r1.checked, r2.checked]", "[false,true]")

	// files
	f := agentByID(tp, "f")
	evalJS(tp, "(L.length=0)")
	tp.do(func(d *Doc) {
		err = d.AgentSetFiles(f, []AgentFile{{Name: "/tmp/a.txt", Type: "text/plain", Data: []byte("hello")}, {Name: "b.bin", Data: []byte{1, 2}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "[f.files.length, f.files[0].name, f.files[0].type, f.files[0].size, f.files.item(1).name, f.value]",
		`[2,"a.txt","text/plain",5,"b.bin","C:\\fakepath\\a.txt"]`)
	wantJS(t, tp, "L.join()", `"input:f:true:C:\\fakepath\\a.txt,change:f:true:C:\\fakepath\\a.txt"`)
	wantJS(t, tp, "'' + (await_text = null)", `"null"`)
	tp.Eval(`f.files[0].text().then(t => window.await_text = t)`)
	for i := 0; evalJS(tp, "window.await_text") != `"hello"`; i++ {
		if i > 200 {
			t.Fatal("file text not read")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// focus
	var ok bool
	ta := agentByID(tp, "ta")
	tp.do(func(d *Doc) { ok = d.AgentFocus(ta) })
	if !ok {
		t.Error("AgentFocus failed")
	}
	wantJS(t, tp, "document.activeElement.id", `"ta"`)
}

func TestAgentEval(t *testing.T) {
	tp := loadPage(t, `<div id=d class=x>text</div>`)
	cases := []struct{ src, want string }{
		{"1+2", "3"},
		{"'a' + 'b'", `"ab"`},
		{"({a: 1, b: [1, 'x', null, undefined], c: undefined})", `{"a":1,"b":[1,"x",null,null]}`},
		{"undefined", "undefined"},
		{"NaN", "NaN"},
		{"document.getElementById('d')", "[object HTMLDivElement]"},
		{"(() => { const o = {a: 1}; o.self = o; return o })()", `{"a":1,"self":"[Circular]"}`},
		{"let x = 2; x * 3", "6"},
		{"() => 7", "7"},
		{"async () => 8", "8"},
		{"new Promise(r => setTimeout(() => r({v: 42}), 10))", `{"v":42}`},
		{"({get bad() { throw new Error('nope') }, ok: 1})", `{"bad":"[error: Error: nope]","ok":1}`},
		{"[function f() {}]", `["[function]"]`},
		{"new Date(0)", "1970-01-01T00:00:00.000Z"},
	}
	for _, c := range cases {
		got, err := agentEval(t, tp, c.src, nil)
		if err != nil || got != c.want {
			t.Errorf("eval %s = %q, %v; want %q", c.src, got, err, c.want)
		}
	}
	d := agentByID(tp, "d")
	if got, err := agentEval(t, tp, "(el) => el.className + ':' + el.textContent", d); err != nil || got != `"x:text"` {
		t.Errorf("eval with element: %q %v", got, err)
	}
	if _, err := agentEval(t, tp, "1", d); err == nil {
		t.Error("non-function with element")
	}
	// errors
	_, err := agentEval(t, tp, "(() => { throw new Error('bad thing') })()", nil)
	if err == nil || !strings.HasPrefix(err.Error(), "Error: bad thing") || !strings.Contains(err.Error(), "\n") {
		t.Errorf("exception: %v", err)
	}
	_, err = agentEval(t, tp, "Promise.reject(new TypeError('rejected!'))", nil)
	if err == nil || !strings.Contains(err.Error(), "TypeError: rejected!") {
		t.Errorf("rejection: %v", err)
	}
	_, err = agentEval(t, tp, "new Promise((_, rej) => setTimeout(() => rej('later'), 5))", nil)
	if err == nil || !strings.Contains(err.Error(), "later") {
		t.Errorf("late rejection: %v", err)
	}
	_, err = agentEval(t, tp, "1 +* 2", nil)
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Errorf("syntax error: %v", err)
	}
	// huge output is cut
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	got, err := tp.AgentEval(ctx, "'x'.repeat(100000)", nil, 1000)
	cancel()
	if err != nil || len(got) > 1000 || !strings.HasSuffix(got, "(truncated)") {
		t.Errorf("truncation: %d bytes %v", len(got), err)
	}
	// a promise that never settles: ctx bounds the wait
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	_, err = tp.AgentEval(ctx, "new Promise(() => {})", nil, 0)
	cancel()
	if err == nil {
		t.Error("pending promise returned")
	}
	// a runaway script is interrupted by ctx; the page keeps working
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	start := time.Now()
	_, err = tp.AgentEval(ctx, "(() => { for (;;) {} })()", nil, 0)
	cancel()
	if err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("runaway script: %v after %v", err, time.Since(start))
	}
	if got, err := agentEval(t, tp, "40 + 2", nil); err != nil || got != "42" {
		t.Errorf("after interrupt: %q %v", got, err)
	}
}

func TestAgentEvalScriptingDisabled(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<p>no js</p>`})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	_, err := agentEval(t, tp, "1", nil)
	if err == nil || !strings.Contains(err.Error(), "JavaScript is disabled") {
		t.Errorf("eval without scripting: %v", err)
	}
	var info AgentInfo
	tp.do(func(d *Doc) { info = d.AgentInfo() })
	if info.Scripting || info.Internal || info.URL != s.URL+"/p" || info.ViewW != 800 || info.Zoom != 1 {
		t.Errorf("info %+v", info)
	}
}

func TestAgentStyleQueryText(t *testing.T) {
	tp := loadPage(t, `<div id=s style="width:100px;height:50px;padding:5px;margin:10px;border:2px solid red;color:rgb(1,2,3);position:absolute;left:0;top:0">styled</div>
<div style="height:100px"></div>
<p class=q id=p1>Hello <b>world</b></p><div style="display:none" class=q>hidden</div>
<table><tr><td>a</td><td>b</td></tr><tr><td>c</td><td>d</td></tr></table>
<iframe id=fr style="width:200px;height:80px" srcdoc="<p class=q id=inner>framed</p>"></iframe>
<p class=q id=p2>after<br>break</p>`)
	tp.waitFor("frame", func(d *Doc) bool { q, _ := d.AgentQuery(".q", 10); return len(q) == 4 })
	s := agentByID(tp, "s")
	var vals map[string]string
	var box AgentBox
	tp.do(func(d *Doc) { vals, box = d.AgentStyle(s, nil) })
	if vals["width"] != "100px" || vals["height"] != "50px" || vals["color"] != "rgb(1, 2, 3)" || vals["position"] != "absolute" {
		t.Errorf("style %v", vals)
	}
	if box.Border.W() != 114 || box.Content.W() != 100 || box.Margin.W() != 134 || box.Border.Min.X != 10 {
		t.Errorf("box %+v", box)
	}
	tp.do(func(d *Doc) { vals, _ = d.AgentStyle(s, []string{"display", "z-index"}) })
	if len(vals) != 2 || vals["display"] != "block" {
		t.Errorf("selected props %v", vals)
	}

	var q []*dom.Node
	var err error
	tp.do(func(d *Doc) { q, err = d.AgentQuery(".q", 10) })
	var ids []string
	for _, n := range q {
		ids = append(ids, n.GetAttr("id"))
	}
	if err != nil || strings.Join(ids, ",") != "p1,,inner,p2" {
		t.Errorf("query: %v %v", ids, err)
	}
	tp.do(func(d *Doc) { q, err = d.AgentQuery(".q", 2) })
	if len(q) != 2 {
		t.Errorf("query max: %d", len(q))
	}
	tp.do(func(d *Doc) { _, err = d.AgentQuery("p[", 10) })
	if err == nil || !strings.Contains(err.Error(), "invalid selector") {
		t.Errorf("bad selector: %v", err)
	}

	var txt string
	tp.do(func(d *Doc) { txt = d.AgentText(nil, 0) })
	want := "styled\n\nHello world\n\na\tb\nc\td\n\nframed\n\nafter\nbreak"
	if txt != want {
		t.Errorf("text %q, want %q", txt, want)
	}
	tp.do(func(d *Doc) { txt = d.AgentText(nil, 10) })
	if len(txt) > 10 || !strings.HasSuffix(txt, "…") {
		t.Errorf("cut text %q", txt)
	}
	p1 := agentByID(tp, "p1")
	tp.do(func(d *Doc) { txt = d.AgentOuterHTML(p1, 0) })
	if txt != `<p class="q" id="p1">Hello <b>world</b></p>` {
		t.Errorf("outer html %q", txt)
	}

	var e AgentElement
	tp.do(func(d *Doc) { e = d.AgentElement(p1) })
	if e.Role != "paragraph" || e.Tag != "p" || !e.Visible || !e.InViewport || !e.Enabled || e.Editable || !strings.HasPrefix(e.Ref, "e") {
		t.Errorf("element %+v", e)
	}
}

func TestAgentStorage(t *testing.T) {
	tp := loadPage(t, `<p>storage</p>`)
	v := "1"
	var err error
	tp.do(func(d *Doc) { err = d.AgentSetStorage(false, "k", &v) })
	if err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "localStorage.getItem('k')", `"1"`)
	evalJS(tp, "(localStorage.setItem('j', 'x'), sessionStorage.setItem('s', 'y'), 1)")
	var items [][2]string
	tp.do(func(d *Doc) { items, err = d.AgentStorage(false) })
	if err != nil || len(items) != 2 || items[0] != [2]string{"k", "1"} || items[1] != [2]string{"j", "x"} { // insertion order
		t.Errorf("local items %v %v", items, err)
	}
	tp.do(func(d *Doc) { items, err = d.AgentStorage(true) })
	if err != nil || len(items) != 1 || items[0][1] != "y" {
		t.Errorf("session items %v %v", items, err)
	}
	tp.do(func(d *Doc) { err = d.AgentSetStorage(false, "k", nil) })
	wantJS(t, tp, "localStorage.length", "1")
	tp.do(func(d *Doc) { err = d.AgentSetStorage(false, "", nil) })
	wantJS(t, tp, "localStorage.length", "0")

	// opaque origin
	tp.load("data:text/html,<p>data</p>")
	tp.do(func(d *Doc) { _, err = d.AgentStorage(false) })
	if err == nil || !strings.Contains(err.Error(), "opaque") {
		t.Errorf("data: storage: %v", err)
	}
	// internal page
	tp.load("about:agent-test-nonexistent")
	var info AgentInfo
	tp.do(func(d *Doc) { info = d.AgentInfo(); _, err = d.AgentStorage(false) })
	if !info.Internal || err == nil {
		t.Errorf("internal page: %+v %v", info, err)
	}
	if _, err := agentEval(t, tp, "1", nil); err == nil {
		t.Error("eval on an internal page")
	}
}

// agentRec records observer callbacks.
type agentRec struct {
	mu      sync.Mutex
	console []string
	navs    []string
	dialogs []string
	answer  DialogResult
}

func (r *agentRec) AgentConsole(level, msg string) {
	r.mu.Lock()
	r.console = append(r.console, level+" "+msg)
	r.mu.Unlock()
}

func (r *agentRec) AgentNavigated(url string, same bool) {
	r.mu.Lock()
	if same {
		url = "same " + url
	}
	r.navs = append(r.navs, url)
	r.mu.Unlock()
}

func (r *agentRec) AgentDialog(req DialogRequest) (DialogResult, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dialogs = append(r.dialogs, req.Kind+":"+req.Message)
	return r.answer, true
}

func (r *agentRec) snapshot() (console, navs, dialogs []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.console...), append([]string(nil), r.navs...), append([]string(nil), r.dialogs...)
}

func TestAgentObserver(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<p>a</p><script>console.log("hello from a")</script>`,
		"/b": `<p>b</p>`,
	})
	tp := newWebPage(t)
	rec := &agentRec{answer: DialogResult{OK: true, Value: "typed"}}
	tp.SetAgentObserver(rec)
	tp.load(s.URL + "/a")
	tp.Eval(`setTimeout(() => { throw new Error("uncaught one") }, 0)`)
	tp.Eval(`console.log("c=" + confirm("sure?") + " p=" + prompt("name?", "def"))`)
	tp.Eval(`location.hash = "frag"`)
	tp.idle()
	tp.waitFor("console", func(*Doc) bool {
		c, _, _ := rec.snapshot()
		return strings.Contains(strings.Join(c, "\n"), "Uncaught") && strings.Contains(strings.Join(c, "\n"), "c=true")
	})
	console, navs, dialogs := rec.snapshot()
	cj := strings.Join(console, "\n")
	for _, want := range []string{"log hello from a", "log c=true p=typed", "error Uncaught Error: uncaught one"} {
		if !strings.Contains(cj, want) {
			t.Errorf("console lacks %q:\n%s", want, cj)
		}
	}
	if strings.Join(dialogs, ",") != "confirm:sure?,prompt:name?" {
		t.Errorf("dialogs %v", dialogs)
	}
	nj := strings.Join(navs, ",")
	if !strings.Contains(nj, s.URL+"/a") || !strings.HasSuffix(nj, "same "+s.URL+"/a#frag") {
		t.Errorf("navigations %v", navs)
	}
	tp.load(s.URL + "/b")
	_, navs, _ = rec.snapshot()
	if navs[len(navs)-1] != s.URL+"/b" {
		t.Errorf("navigations %v", navs)
	}
	// detached: nothing more arrives
	tp.SetAgentObserver(nil)
	tp.Eval(`console.log("after detach")`)
	tp.idle()
	console, _, _ = rec.snapshot()
	if strings.Contains(strings.Join(console, "\n"), "after detach") {
		t.Error("console delivered after detaching")
	}
	// without an observer and a UI handler, confirm stays false
	tp.Eval(`console.log("c2=" + confirm("again?"))`)
	tp.waitFor("confirm", func(*Doc) bool { return tp.logs.has("log c2=false") })
}

func TestAgentPageFromContext(t *testing.T) {
	tp := loadPage(t, `<iframe srcdoc="<p>x</p>"></iframe>`)
	var top, frame *Page
	tp.waitFor("frame", func(d *Doc) bool { return len(d.ds.p.allDocs()) == 2 })
	tp.do(func(d *Doc) {
		docs := d.ds.p.allDocs()
		top = PageFromContext(docs[0].ctx)
		frame = PageFromContext(docs[1].ctx)
	})
	if top != tp.Page || frame != tp.Page {
		t.Errorf("PageFromContext: %p %p, want %p", top, frame, tp.Page)
	}
	if PageFromContext(context.Background()) != nil || PageFromContext(nil) != nil { //nolint:staticcheck
		t.Error("PageFromContext of an untagged context")
	}
}

func TestAgentSnapshotHuge(t *testing.T) {
	var b strings.Builder
	b.WriteString("<ul>")
	// (3000: axtree's posInSet is quadratic in the number of siblings,
	// engine/TODO.md)
	for i := 0; i < 3000; i++ {
		b.WriteString("<li><a href=#x>link</a> item</li>")
	}
	b.WriteString("</ul>")
	b.WriteString(strings.Repeat("<div><span>", 3000) + "deep" + strings.Repeat("</span></div>", 3000))
	tp := loadPage(t, b.String())
	start := time.Now()
	s := agentSnap(t, tp, AgentSnapshotOptions{})
	if !s.Truncated || s.Nodes > 4000 || len(s.Text) > AgentSnapDefaultChars {
		t.Errorf("huge snapshot: %d nodes, truncated %v, %d bytes", s.Nodes, s.Truncated, len(s.Text))
	}
	wantLine(t, s.Text, `- \.\.\. \(\d{4,} more nodes`)
	if s := agentSnap(t, tp, AgentSnapshotOptions{MaxChars: 1 << 20}); !s.Truncated || s.Nodes != 4000 {
		t.Errorf("huge snapshot with a large budget: %d nodes, truncated %v", s.Nodes, s.Truncated)
	}
	var txt string
	tp.do(func(d *Doc) { txt = d.AgentText(nil, 1000) })
	if len(txt) > 1000 {
		t.Errorf("text %d bytes", len(txt))
	}
	t.Logf("huge snapshot + text: %v", time.Since(start))
}
