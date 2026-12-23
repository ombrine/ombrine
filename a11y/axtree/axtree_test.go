package axtree

import (
	"fmt"
	"strings"
	"testing"

	"browser/a11y"
	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/layout"
	"browser/resource"
	"browser/style"
)

type testPage struct {
	doc *dom.Document
	res *style.Resolver
	lt  *layout.Tree
	d   *Doc
	gen uint64
}

func load(t testing.TB, src string) *testPage {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(src), html.ParseOptions{URL: "http://example.test/"})
	if err != nil {
		t.Fatal(err)
	}
	p := &testPage{doc: doc, res: style.NewResolver(doc)}
	p.res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
	p.relayout()
	return p
}

func (p *testPage) relayout() {
	p.lt = layout.Layout(p.doc, p.res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})
	p.gen++
	p.d = &Doc{Doc: p.doc, Res: p.res, Layout: p.lt, LayoutGen: p.gen}
}

func (p *testPage) env() *Env {
	return &Env{Top: p.d, Focus: p.doc.Focused(), Scale: 1, ViewW: 800, ViewH: 600, PageFocused: true}
}

// dump renders the tree as indented "role "name"" lines.
func dump(t *Tree) string {
	var sb strings.Builder
	t.Walk(func(n *a11y.Node, dn *dom.Node, depth int) bool {
		fmt.Fprintf(&sb, "%s%s %q\n", strings.Repeat("  ", depth), n.Role, n.Name)
		return true
	})
	return sb.String()
}

func build(t testing.TB, src string) (*Tree, *testPage, *a11y.Update) {
	p := load(t, src)
	tr := New(Options{})
	u := tr.Update(p.env())
	return tr, p, u
}

func TestBasicRolesAndNames(t *testing.T) {
	tr, _, u := build(t, `<!DOCTYPE html><html lang=en><title>T</title><body>
<nav aria-label="Main"><a href="/a">Home</a> <a href="/b">About <b>us</b></a></nav>
<main><h1>Title</h1><p>Some <em>text</em> and <span>span</span><br>after</p>
<label for=i1>Name</label><input id=i1 value="Bob"> <label>Wrapped <input type=checkbox checked></label>
<button>Btn <img alt="ico" src=x.png></button><ul><li>one</li></ul>
<div aria-hidden=true>hidden</div><div style="display:none">dn</div>
<table><caption>Cap</caption><tr><th>H</th></tr><tr><td>c</td></tr></table>
</main></body></html>`)
	if !u.Reset {
		t.Fatal("first update should reset")
	}
	got := dump(tr)
	want := []string{
		`RootWebArea "T"`,
		`  navigation "Main"`,
		`    link "Home"`,
		`      StaticText "Home"`,
		`    link "About us"`,
		`      StaticText "About "`,
		`      StaticText "us"`,
		`  main ""`,
		`    heading "Title"`,
		`    paragraph ""`,
		`      StaticText "Some "`,
		`      emphasis ""`,
		`      StaticText " and "`,
		`      StaticText "span"`,
		`      LineBreak "\n"`,
		`      StaticText "after"`,
		`    LabelText ""`,
		`    textbox "Name"`,
		`    checkbox "Wrapped"`,
		`    button "Btn ico"`,
		`      image "ico"`,
		`    list ""`,
		`      listitem ""`,
		`        ListMarker "• "`,
		`    table "Cap"`,
		`      caption ""`,
		`      row ""`,
		`        columnheader "H"`,
		`        cell "c"`,
	}
	for _, w := range want {
		if !strings.Contains(got, w+"\n") {
			t.Errorf("missing %s", w)
		}
	}
	for _, bad := range []string{`"hidden"`, `"dn"`, `StaticText "Wrapped"`} {
		if strings.Contains(got, bad) {
			t.Errorf("unexpected %s", bad)
		}
	}
	if t.Failed() {
		t.Log("\n" + got)
	}
}

func TestNames(t *testing.T) {
	tr, _, _ := build(t, `<!DOCTYPE html><body>
<div role=button aria-labelledby="self2 other2" id=self2>me</div><span id=other2>other</span>
<div role=checkbox aria-checked=true aria-labelledby=o3>c</div><span id=o3>embedded <input value="val" aria-label=x> <select><option>opt1<option selected>opt2</select></span>
<button aria-label="Close dialog">X</button><button title="Only title"></button><button><span aria-hidden=true>hid</span>vis</button>
<input id=z3 placeholder="ph" title="tt"><input aria-placeholder="aph"><input type=submit><input type=image alt=imgbtn>
<a href="#" title="link title"></a><div role=group aria-labelledby="hid">grp</div><span id=hid hidden>hidden label</span>
<fieldset><legend>Leg</legend></fieldset><figure><img alt=f src=x><figcaption>Fig cap</figcaption></figure>
<h2>   Heading  <span>x</span> </h2>
</body>`)
	got := dump(tr)
	for _, w := range []string{
		`button "me other"`, `checkbox "embedded val opt2"`, `button "Close dialog"`, `button "Only title"`,
		`button "vis"`, `textbox "tt"`, `textbox "aph"`, `button "Submit"`, `button "imgbtn"`, `link "link title"`,
		`group "hidden label"`, `group "Leg"`, `figure "Fig cap"`, `heading "Heading x"`,
	} {
		if !strings.Contains(got, w+"\n") {
			t.Errorf("missing %s", w)
		}
	}
	if t.Failed() {
		t.Log("\n" + got)
	}
}

func TestStatesAndValues(t *testing.T) {
	tr, p, _ := build(t, `<!DOCTYPE html><body>
<input id=a type=checkbox checked><input id=b disabled><select id=c><option>x<option selected>y</select>
<input id=d type=range min=0 max=10 value=3><div id=e role=slider aria-valuenow=5 aria-valuemin=0 aria-valuemax=10 aria-label=s></div>
<button id=f aria-pressed=true>t</button><button id=g aria-expanded=false>m</button><h3 id=h>h</h3>
<input id=i type=password value=abc><textarea id=j required>ta</textarea></body>`)
	get := func(id string) a11y.Node {
		n, _ := tr.Node(tr.ID(p.doc.GetElementByID(id)))
		return n
	}
	if n := get("a"); !n.States.Has(a11y.StateChecked | a11y.StateCheckable | a11y.StateFocusable) {
		t.Errorf("checkbox states %v", n.States)
	}
	if n := get("b"); !n.States.Has(a11y.StateDisabled) || n.States.Has(a11y.StateFocusable) {
		t.Errorf("disabled states %v", n.States)
	}
	if n := get("c"); n.Value != "y" || n.Role != a11y.RoleComboBox {
		t.Errorf("select %v %q", n.Role, n.Value)
	}
	if n := get("d"); !n.HasRange || n.ValueNow != 3 || n.ValueMax != 10 {
		t.Errorf("range %+v", n)
	}
	if n := get("e"); !n.HasRange || n.ValueNow != 5 || n.Name != "s" {
		t.Errorf("aria slider %+v", n)
	}
	if n := get("f"); !n.States.Has(a11y.StatePressed) {
		t.Errorf("pressed %v", n.States)
	}
	if n := get("g"); !n.States.Has(a11y.StateCollapsed) {
		t.Errorf("collapsed %v", n.States)
	}
	if n := get("h"); n.Level != 3 {
		t.Errorf("level %d", n.Level)
	}
	if n := get("i"); n.Value != "•••" || !n.States.Has(a11y.StateProtected) {
		t.Errorf("password %q %v", n.Value, n.States)
	}
	if n := get("j"); !n.States.Has(a11y.StateRequired|a11y.StateMultiline|a11y.StateEditable) || n.Value != "ta" {
		t.Errorf("textarea %q %v", n.Value, n.States)
	}
}

func TestIncrementalUpdates(t *testing.T) {
	p := load(t, `<!DOCTYPE html><body><p id=p>Hello</p><div id=live aria-live=polite></div><input id=cb type=checkbox></body>`)
	tr := New(Options{})
	obs := p.doc.AddObserver(func(r dom.MutationRecord) { tr.NoteMutation(r) })
	_ = obs
	p.doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) { tr.NoteState(n, c) })
	tr.Update(p.env())
	pn := p.doc.GetElementByID("p")
	pn.FirstChild.SetData("Hello world")
	live := p.doc.GetElementByID("live")
	live.AppendChild(p.doc.CreateTextNode("Saved"))
	p.relayout()
	u := tr.Update(p.env())
	if u.Reset {
		t.Fatal("incremental update reset the tree")
	}
	var sawText, sawLive bool
	for _, e := range u.Events {
		if e.Kind == a11y.EventTextInserted && e.Text == " world" {
			sawText = true
		}
		if e.Kind == a11y.EventLiveRegionChanged && e.Text == "Saved" && e.Str == "polite" {
			sawLive = true
		}
	}
	if !sawText || !sawLive {
		t.Errorf("events %+v", u.Events)
	}
	if len(u.Nodes) > 10 {
		t.Errorf("incremental update sent %d nodes", len(u.Nodes))
	}
	// value change (unrecorded version)
	cb := p.doc.GetElementByID("cb")
	cb.SetChecked(true)
	tr.NoteValues()
	u = tr.Update(p.env())
	found := false
	for _, e := range u.Events {
		if e.Kind == a11y.EventStateChanged && e.State == a11y.StateChecked && e.On {
			found = true
		}
	}
	if !found {
		t.Errorf("no checked event: %+v", u.Events)
	}
	// removal
	pn.Remove()
	p.relayout()
	u = tr.Update(p.env())
	if len(u.Removed) == 0 {
		t.Errorf("no removal: %+v", u)
	}
	// mirror stays consistent
	m := a11y.NewHub().NewTree()
	m.Apply(New(Options{}).Update(p.env()))
	if m.Len() == 0 {
		t.Fatal("empty mirror")
	}
}

func TestStyleChangeExposes(t *testing.T) {
	p := load(t, `<!DOCTYPE html><style>.h{display:none}</style><body><div id=d class=h><button>Hidden btn</button></div></body>`)
	tr := New(Options{})
	p.doc.AddObserver(func(r dom.MutationRecord) { tr.NoteMutation(r); p.res.NoteMutation(r) })
	tr.Update(p.env())
	if strings.Contains(dump(tr), "Hidden btn") {
		t.Fatal("display:none exposed")
	}
	p.doc.GetElementByID("d").SetAttribute("class", "")
	p.res.Settle()
	p.relayout()
	tr.Update(p.env())
	if !strings.Contains(dump(tr), `button "Hidden btn"`) {
		t.Fatalf("shown button missing:\n%s", dump(tr))
	}
}

func TestHostileBounded(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<!DOCTYPE html><body>")
	for i := 0; i < 3000; i++ {
		sb.WriteString("<div>")
	}
	sb.WriteString("deep")
	ids := strings.Repeat("x ", 5000)
	sb.WriteString(`<span id=x aria-labelledby="x">self</span><div role=button aria-labelledby="` + ids + `">b</div>`)
	p := load(t, sb.String())
	tr := New(Options{MaxDepth: 256})
	u := tr.Update(p.env())
	if len(u.Nodes) == 0 {
		t.Fatal("no nodes")
	}
	// wide tree
	sb.Reset()
	sb.WriteString("<!DOCTYPE html><body>")
	for i := 0; i < 2000; i++ {
		sb.WriteString("<a href=#>l</a>")
	}
	p = load(t, sb.String())
	tr = New(Options{MaxNodes: 1000})
	u = tr.Update(p.env())
	if len(u.Nodes) > 1100 {
		t.Fatalf("MaxNodes not enforced: %d", len(u.Nodes))
	}
}
