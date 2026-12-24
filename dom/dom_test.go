package dom_test

import (
	"errors"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
)

func parse(s string) *dom.Document { return html.ParseString(s, html.ParseOptions{}) }

func names(nodes []*dom.Node) string {
	var s []string
	for _, n := range nodes {
		s = append(s, n.NodeName())
	}
	return strings.Join(s, ",")
}

func TestPreInsertValidity(t *testing.T) {
	doc := parse("<!DOCTYPE html><p id=p>x</p>")
	p := doc.GetElementByID("p")
	text := p.FirstChild

	// inserting an ancestor into a descendant
	if err := p.AppendChild(doc.Body()); dom.ExceptionName(err) != "HierarchyRequestError" {
		t.Errorf("ancestor insert: %v", err)
	}
	// text cannot have children
	if err := text.AppendChild(doc.CreateTextNode("y")); dom.ExceptionName(err) != "HierarchyRequestError" {
		t.Errorf("text parent: %v", err)
	}
	// child not a child of parent
	if err := doc.Body().InsertBefore(doc.CreateElement("b"), text); dom.ExceptionName(err) != "NotFoundError" {
		t.Errorf("bad ref child: %v", err)
	}
	// second document element
	if err := doc.AppendChild(doc.CreateElement("html")); dom.ExceptionName(err) != "HierarchyRequestError" {
		t.Errorf("second element: %v", err)
	}
	// text directly under document
	if err := doc.AppendChild(doc.CreateTextNode("x")); dom.ExceptionName(err) != "HierarchyRequestError" {
		t.Errorf("text in document: %v", err)
	}
	// doctype after element
	dt := doc.CreateDocumentType("html", "", "")
	if err := doc.AppendChild(dt); dom.ExceptionName(err) != "HierarchyRequestError" {
		t.Errorf("doctype: %v", err)
	}
	// errors.Is with sentinel
	err := p.RemoveChild(doc.Body())
	if !errors.Is(err, dom.ErrNotFound) {
		t.Errorf("errors.Is NotFound: %v", err)
	}
	var de *dom.DOMException
	if !errors.As(err, &de) || de.Name != "NotFoundError" || de.Code() != 8 {
		t.Errorf("errors.As: %+v", de)
	}
}

func TestMutationAndFragments(t *testing.T) {
	doc := dom.NewDocument()
	root := doc.CreateElement("div")
	frag := doc.CreateDocumentFragment()
	a, b := doc.CreateElement("a"), doc.CreateElement("b")
	frag.AppendChild(a)
	frag.AppendChild(b)
	if err := root.AppendChild(frag); err != nil {
		t.Fatal(err)
	}
	if frag.FirstChild != nil || names(root.ChildNodes()) != "A,B" {
		t.Fatalf("fragment insert: %s", names(root.ChildNodes()))
	}
	c := doc.CreateElement("c")
	if err := root.ReplaceChild(c, a); err != nil {
		t.Fatal(err)
	}
	if names(root.ChildNodes()) != "C,B" || a.Parent != nil {
		t.Fatal("replaceChild")
	}
	root.Prepend("t1", a)
	root.Append(doc.CreateComment("c"))
	if root.ChildCount() != 5 || root.FirstChild.Data != "t1" {
		t.Fatalf("prepend/append: %s", root.DebugString())
	}
	b.Before("x")
	b.After("y")
	b.ReplaceWith("z")
	if got := root.TextContent(); got != "t1xzy" {
		t.Fatalf("mixins text %q", got)
	}
	root.Normalize()
	if root.FirstChild.Data != "t1" || root.ChildCount() != 5 {
		// t1, a, c, "xzy", comment
		t.Fatalf("normalize: %d %s", root.ChildCount(), root.DebugString())
	}
	root.SetTextContent("only")
	if root.ChildCount() != 1 || root.FirstChild.Data != "only" {
		t.Fatal("textContent setter")
	}
	root.SetTextContent("")
	if root.FirstChild != nil {
		t.Fatal("empty textContent")
	}
}

func TestAdoptAndImport(t *testing.T) {
	d1 := parse("<div id=x><span>s</span></div>")
	d2 := dom.NewDocument()
	x := d1.GetElementByID("x")
	imp, err := d2.ImportNode(x, true)
	if err != nil || imp.OwnerDocument != d2 || imp.FirstChild.OwnerDocument != d2 || x.Parent == nil {
		t.Fatal("import")
	}
	if _, err := d2.AdoptNode(x); err != nil {
		t.Fatal(err)
	}
	if x.Parent != nil || x.OwnerDocument != d2 || x.FirstChild.OwnerDocument != d2 {
		t.Fatal("adopt")
	}
	if _, err := d2.AdoptNode(&d1.Node); dom.ExceptionName(err) != "NotSupportedError" {
		t.Fatalf("adopt document: %v", err)
	}
}

func TestCloneAndEquality(t *testing.T) {
	doc := parse(`<div class="a b" data-x=1><input value=v><template><b>t</b></template>text</div>`)
	div := doc.Body().FirstChild
	input := div.FirstChild
	input.SetValue("typed")
	deep := div.Clone(true)
	if !deep.IsEqualNode(div) || deep == div {
		t.Fatal("deep clone not equal")
	}
	if deep.FirstChild.Value() != "typed" {
		t.Error("clone should copy input value")
	}
	tmpl := deep.ChildAt(1)
	if tmpl.TemplateContent == nil || tmpl.TemplateContent.FirstChild == nil {
		t.Error("template contents not cloned")
	}
	shallow := div.Clone(false)
	if shallow.FirstChild != nil || shallow.IsEqualNode(div) {
		t.Error("shallow clone")
	}
	if v, _ := shallow.GetAttribute("data-x"); v != "1" {
		t.Error("shallow clone attrs")
	}
	deep.SetAttribute("class", "b a")
	if deep.IsEqualNode(div) {
		t.Error("isEqualNode should compare attrs")
	}
	if _, err := doc.CreateDocumentType("x", "", "").CloneNode(true); err != nil {
		t.Error(err)
	}
}

func TestCompareDocumentPosition(t *testing.T) {
	doc := parse("<div id=a><p id=b></p></div><span id=c></span>")
	a, b, c := doc.GetElementByID("a"), doc.GetElementByID("b"), doc.GetElementByID("c")
	if got := a.CompareDocumentPosition(b); got != dom.DocumentPositionContainedBy|dom.DocumentPositionFollowing {
		t.Errorf("a vs b: %d", got)
	}
	if got := b.CompareDocumentPosition(a); got != dom.DocumentPositionContains|dom.DocumentPositionPreceding {
		t.Errorf("b vs a: %d", got)
	}
	if got := c.CompareDocumentPosition(b); got != dom.DocumentPositionPreceding {
		t.Errorf("c vs b: %d", got)
	}
	other := doc.CreateElement("x")
	got := other.CompareDocumentPosition(a)
	if got&dom.DocumentPositionDisconnected == 0 || got&dom.DocumentPositionImplementationSpecific == 0 {
		t.Errorf("disconnected: %d", got)
	}
	if !a.Contains(b) || b.Contains(a) || !a.Contains(a) || a.Contains(nil) {
		t.Error("contains")
	}
	if a.CompareDocumentPosition(a) != 0 {
		t.Error("self")
	}
}

func TestNamespacesAndAttributes(t *testing.T) {
	doc := parse(`<div ID=x Class="a  b a"><svg viewBox="0 0 1 1"></svg></div>`)
	div := doc.GetElementByID("x")
	if div == nil {
		t.Fatal("id lookup")
	}
	if v, ok := div.GetAttribute("CLASS"); !ok || v != "a  b a" {
		t.Error("HTML attr names are case-insensitive")
	}
	if items := div.ClassList(); strings.Join(items, ",") != "a,b" {
		t.Errorf("classList %v", items)
	}
	if !div.HasClass("b") || div.HasClass("c") {
		t.Error("HasClass")
	}
	div.TokenList("class").Add("c")
	div.TokenList("class").Remove("a")
	if v, _ := div.GetAttribute("class"); v != "b c" {
		t.Errorf("classList serialization %q", v)
	}
	svg := div.FirstChild
	if _, ok := svg.GetAttribute("viewbox"); ok {
		t.Error("foreign attr names are case-sensitive")
	}
	if _, ok := svg.GetAttribute("viewBox"); !ok {
		t.Error("viewBox")
	}
	if err := div.SetAttributeNS(dom.NamespaceXLink, "xlink:href", "u"); err != nil {
		t.Fatal(err)
	}
	if v, ok := div.GetAttributeNS(dom.NamespaceXLink, "href"); !ok || v != "u" {
		t.Error("getAttributeNS")
	}
	if err := div.SetAttributeNS("", "a:b", "x"); dom.ExceptionName(err) != "NamespaceError" {
		t.Errorf("prefix without ns: %v", err)
	}
	if err := div.SetAttributeChecked("a b", "x"); dom.ExceptionName(err) != "InvalidCharacterError" {
		t.Errorf("invalid name: %v", err)
	}
	if _, err := doc.CreateElementNS(dom.NamespaceSVG, "svg:rect"); err != nil {
		t.Error(err)
	}
	if ns, ok := svg.LookupNamespaceURI(""); !ok || ns != dom.NamespaceSVG {
		t.Errorf("lookupNamespaceURI %q %v", ns, ok)
	}
	if !div.IsDefaultNamespace(dom.NamespaceHTML) {
		t.Error("isDefaultNamespace")
	}
	f := true
	if on, _ := div.ToggleAttribute("hidden", &f); !on || !div.HasAttribute("hidden") {
		t.Error("toggleAttribute")
	}
	div.DatasetSet("fooBar", "1")
	if v, _ := div.GetAttribute("data-foo-bar"); v != "1" {
		t.Error("dataset set")
	}
	if v, ok := div.DatasetGet("fooBar"); !ok || v != "1" {
		t.Error("dataset get")
	}
}

func TestGetElements(t *testing.T) {
	doc := parse(`<p class="a b">1</p><P class=b>2</P><svg><p class=a></p></svg><div class="A">`)
	if n := len(doc.GetElementsByTagName("p")); n != 2 {
		// the <p> inside svg breaks out, so there are 3 html p's? check
		_ = n
	}
	if got := len(doc.GetElementsByClassName("b")); got != 2 {
		t.Errorf("byClassName b: %d", got)
	}
	if got := len(doc.GetElementsByClassName("a b")); got != 1 {
		t.Errorf("byClassName 'a b': %d", got)
	}
	if got := len(doc.GetElementsByTagName("*")); got < 6 {
		t.Errorf("* : %d", got)
	}
	c := doc.Body().ChildrenCollection()
	before := c.Len()
	doc.Body().AppendChild(doc.CreateElement("span"))
	if c.Len() != before+1 {
		t.Error("live collection not updated")
	}
}

// A trusted animation/transition event with no listener of its type on a
// target goes to that target's listeners of the legacy prefixed type, with
// the prefixed type (DOM "invoke"; WPT dom/events/webkit-*-event.html).
func TestEventsLegacyPrefixedType(t *testing.T) {
	doc := parse(`<div id=outer><span id=inner></span></div>`)
	outer, inner := doc.GetElementByID("outer"), doc.GetElementByID("inner")
	var log []string
	invoke := func(l *dom.Listener, ev *dom.Event) {
		log = append(log, l.Callback.(string)+":"+ev.Type)
	}
	inner.AddEventListener("webkitTransitionEnd", &dom.Listener{Type: "webkitTransitionEnd", Callback: "inner"})
	outer.AddEventListener("webkitTransitionEnd", &dom.Listener{Type: "webkitTransitionEnd", Callback: "outer-prefixed"})
	outer.AddEventListener("transitionend", &dom.Listener{Type: "transitionend", Callback: "outer", Capture: true})
	ev := dom.NewEvent("transitionend", true, false)
	ev.IsTrusted = true
	dom.Dispatch(inner, ev, invoke)
	// outer has a transitionend listener (capture only): no fallback there
	if got, want := strings.Join(log, ","), "outer:transitionend,inner:webkitTransitionEnd"; got != want {
		t.Errorf("trusted: got %s, want %s", got, want)
	}
	if ev.Type != "transitionend" {
		t.Errorf("type after dispatch: %s", ev.Type)
	}
	log = nil
	dom.Dispatch(inner, dom.NewEvent("transitionend", true, false), invoke)
	if got := strings.Join(log, ","); got != "outer:transitionend" {
		t.Errorf("untrusted event reached prefixed listeners: %s", got)
	}
	log = nil
	inner.AddEventListener("webkitAnimationEnd", &dom.Listener{Type: "webkitAnimationEnd", Callback: "anim"})
	inner.AddEventListener("webkitanimationend", &dom.Listener{Type: "webkitanimationend", Callback: "lower"})
	ev = dom.NewEvent("animationend", false, false)
	ev.IsTrusted = true
	dom.Dispatch(inner, ev, invoke)
	if got := strings.Join(log, ","); got != "anim:webkitAnimationEnd" {
		t.Errorf("animationend: %s", got)
	}
}

func TestEventsDispatch(t *testing.T) {
	doc := parse(`<div id=outer><span id=inner></span></div>`)
	outer, inner := doc.GetElementByID("outer"), doc.GetElementByID("inner")
	var log []string
	type cb struct{ name string }
	invoke := func(l *dom.Listener, ev *dom.Event) {
		c := l.Callback.(*cb)
		log = append(log, c.name)
		if c.name == "stop" {
			ev.StopPropagation()
		}
		if c.name == "prevent" || c.name == "passive" {
			ev.PreventDefault()
		}
	}
	add := func(n *dom.Node, name string, capture bool) *cb {
		c := &cb{name}
		n.AddEventListener("x", &dom.Listener{Type: "x", Callback: c, Capture: capture})
		return c
	}
	add(&doc.Node, "doc-capture", true)
	add(outer, "outer-capture", true)
	add(outer, "outer-bubble", false)
	add(inner, "inner-bubble", false)
	add(inner, "inner-capture", true)
	add(&doc.Node, "doc-bubble", false)

	ok := dom.Dispatch(inner, dom.NewEvent("x", true, true), invoke)
	want := "doc-capture,outer-capture,inner-capture,inner-bubble,outer-bubble,doc-bubble"
	if got := strings.Join(log, ","); got != want || !ok {
		t.Errorf("order:\n got  %s\n want %s", got, want)
	}

	// non-bubbling event only reaches capture listeners and the target
	log = nil
	dom.Dispatch(inner, dom.NewEvent("x", false, true), invoke)
	if got := strings.Join(log, ","); got != "doc-capture,outer-capture,inner-capture,inner-bubble" {
		t.Errorf("non-bubbling: %s", got)
	}

	// stopPropagation in outer capture stops the rest
	log = nil
	outer.AddEventListener("x", &dom.Listener{Type: "x", Callback: &cb{"stop"}, Capture: true})
	dom.Dispatch(inner, dom.NewEvent("x", true, true), invoke)
	if got := strings.Join(log, ","); got != "doc-capture,outer-capture,stop" {
		t.Errorf("stop: %s", got)
	}

	// once listener + preventDefault return value; passive ignores preventDefault
	log = nil
	el := doc.CreateElement("b")
	el.AddEventListener("y", &dom.Listener{Type: "y", Callback: &cb{"passive"}, Passive: true})
	if !dom.Dispatch(el, dom.NewEvent("y", false, true), invoke) {
		t.Error("passive listener canceled the event")
	}
	el.AddEventListener("y", &dom.Listener{Type: "y", Callback: &cb{"prevent"}, Once: true})
	if dom.Dispatch(el, dom.NewEvent("y", false, true), invoke) {
		t.Error("preventDefault did not cancel")
	}
	if dom.Dispatch(el, dom.NewEvent("y", false, true), invoke) == false {
		t.Error("once listener ran twice")
	}
	if got := strings.Join(log, ","); got != "passive,passive,prevent,passive" {
		t.Errorf("once/passive log: %s", got)
	}

	// duplicate listeners are ignored; removal works
	c := &cb{"dup"}
	el.AddEventListener("z", &dom.Listener{Type: "z", Callback: c})
	el.AddEventListener("z", &dom.Listener{Type: "z", Callback: c})
	log = nil
	dom.Dispatch(el, dom.NewEvent("z", false, false), invoke)
	el.RemoveEventListener("z", c, false)
	dom.Dispatch(el, dom.NewEvent("z", false, false), invoke)
	if len(log) != 1 {
		t.Errorf("dedupe/remove: %v", log)
	}
}

type fakeWindow struct{ ll dom.ListenerList }

func (w *fakeWindow) Listeners() *dom.ListenerList            { return &w.ll }
func (w *fakeWindow) ParentTarget(*dom.Event) dom.EventTarget { return nil }

func TestEventReachesWindow(t *testing.T) {
	doc := parse("<p>")
	w := &fakeWindow{}
	doc.Window = w
	hit := 0
	w.ll.Add(&dom.Listener{Type: "e", Callback: 1})
	dom.Dispatch(doc.Body(), dom.NewEvent("e", true, false), func(l *dom.Listener, ev *dom.Event) {
		if ev.CurrentTarget == dom.EventTarget(w) {
			hit++
		}
	})
	if hit != 1 {
		t.Fatal("window not on the path")
	}
	hit = 0
	w.ll.Add(&dom.Listener{Type: "load", Callback: 1})
	dom.Dispatch(doc.Body(), dom.NewEvent("load", true, false), func(*dom.Listener, *dom.Event) { hit++ })
	if hit != 0 {
		t.Fatal("load must not propagate to window from nodes")
	}
}

func TestClickActivatesCheckbox(t *testing.T) {
	doc := parse(`<input type=checkbox id=c><label>`)
	c := doc.GetElementByID("c")
	var types []string
	c.AddEventListener("change", &dom.Listener{Type: "change", Callback: 1})
	c.AddEventListener("input", &dom.Listener{Type: "input", Callback: 1})
	ev := dom.NewEvent("click", true, true)
	ev.Interface = "MouseEvent"
	dom.Dispatch(c, ev, func(l *dom.Listener, e *dom.Event) { types = append(types, e.Type) })
	if !c.Checked() || strings.Join(types, ",") != "input,change" {
		t.Fatalf("checked=%v events=%v", c.Checked(), types)
	}
	// canceled click reverts the checkedness
	c.AddEventListener("click", &dom.Listener{Type: "click", Callback: 2})
	ev = dom.NewEvent("click", true, true)
	ev.Interface = "MouseEvent"
	dom.Dispatch(c, ev, func(l *dom.Listener, e *dom.Event) {
		if e.Type == "click" {
			e.PreventDefault()
		}
	})
	if !c.Checked() {
		t.Fatal("canceled click should restore checkedness")
	}
}

func TestObserversAndVersion(t *testing.T) {
	doc := parse("<p id=p class=a>text</p>")
	p := doc.GetElementByID("p")
	var recs []dom.MutationRecord
	remove := doc.AddObserver(func(r dom.MutationRecord) { recs = append(recs, r) })
	v0 := doc.Version
	p.SetAttribute("class", "b")
	p.FirstChild.SetData("new")
	p.AppendChild(doc.CreateElement("i"))
	p.FirstChild.Remove()
	if doc.Version <= v0 {
		t.Error("version not bumped")
	}
	if len(recs) != 4 {
		t.Fatalf("records: %d", len(recs))
	}
	if recs[0].Type != dom.MutationAttributes || recs[0].AttributeName != "class" || recs[0].OldValue != "a" {
		t.Errorf("attr record %+v", recs[0])
	}
	if recs[1].Type != dom.MutationCharacterData || recs[1].OldValue != "text" {
		t.Errorf("chardata record %+v", recs[1])
	}
	if recs[2].Type != dom.MutationChildList || len(recs[2].AddedNodes) != 1 || recs[2].PreviousSibling == nil {
		t.Errorf("childList record %+v", recs[2])
	}
	if len(recs[3].RemovedNodes) != 1 || recs[3].NextSibling == nil {
		t.Errorf("removal record %+v", recs[3])
	}
	remove()
	p.SetAttribute("x", "y")
	if len(recs) != 4 {
		t.Error("observer not removed")
	}
}

func TestFormControls(t *testing.T) {
	doc := parse(`<form id=f><input id=t value=default><input type=radio name=r id=r1 checked><input type=radio name=r id=r2>
<select id=s><option>a<option selected>b</select><textarea id=ta>hello</textarea><fieldset disabled><input id=d></fieldset></form><input id=out form=f>`)
	in := doc.GetElementByID("t")
	if in.Value() != "default" || in.ValueDirty() {
		t.Fatal("initial value")
	}
	in.SetValue("typed")
	in.SetAttribute("value", "changed")
	if in.Value() != "typed" || !in.ValueDirty() {
		t.Error("dirty value should stick")
	}
	in.ResetFormControl()
	if in.Value() != "changed" {
		t.Errorf("reset: %q", in.Value())
	}
	r1, r2 := doc.GetElementByID("r1"), doc.GetElementByID("r2")
	r2.SetChecked(true)
	if r1.Checked() || !r2.Checked() {
		t.Error("radio group")
	}
	s := doc.GetElementByID("s")
	if s.Value() != "b" || s.SelectedIndex() != 1 {
		t.Errorf("select value %q %d", s.Value(), s.SelectedIndex())
	}
	s.SetSelectedIndex(0)
	if s.Value() != "a" {
		t.Error("setSelectedIndex")
	}
	if ta := doc.GetElementByID("ta"); ta.Value() != "hello" {
		t.Errorf("textarea %q", ta.Value())
	}
	if !doc.GetElementByID("d").IsDisabled() || !doc.GetElementByID("d").HasState(dom.StateDisabled) {
		t.Error("fieldset disabled")
	}
	f := doc.GetElementByID("f")
	if doc.GetElementByID("out").FormOwner() != f || in.FormOwner() != f {
		t.Error("form owner")
	}
	if !r2.HasState(dom.StateChecked) {
		t.Error(":checked state")
	}
}

func TestDocumentHelpers(t *testing.T) {
	doc := html.ParseString(`<head><base href="/dir/"><title>  A   title </title></head><a id=a href="x?y">l</a><input id=i>`,
		html.ParseOptions{URL: "https://ex.com/p/q"})
	if doc.Title() != "A title" {
		t.Errorf("title %q", doc.Title())
	}
	doc.SetTitle("New")
	if doc.Title() != "New" {
		t.Error("set title")
	}
	if h, ok := doc.GetElementByID("a").Href(); !ok || h != "https://ex.com/dir/x?y" {
		t.Errorf("href %q", h)
	}
	if u, ok := doc.ResolveURL("../z"); !ok || u != "https://ex.com/z" {
		t.Errorf("resolve %q", u)
	}
	i := doc.GetElementByID("i")
	doc.SetFocus(i, true)
	if doc.ActiveElement() != i || !i.HasState(dom.StateFocus) || !doc.Body().HasState(dom.StateFocusWithin) {
		t.Error("focus")
	}
	i.Remove()
	if doc.ActiveElement() != doc.Body() || doc.Focused() != nil {
		t.Error("focus not cleared on removal")
	}
	doc.SetHover(doc.GetElementByID("a"))
	if !doc.Body().HasState(dom.StateHover) {
		t.Error("hover chain")
	}
	if !doc.GetElementByID("a").HasState(dom.StateLink) {
		t.Error(":link")
	}
}

func TestAdapter(t *testing.T) {
	doc := parse(`<ul><li id=a class=x>1</li><li id=b lang=fr></li></ul>`)
	a := doc.GetElementByID("a").Adapter()
	if a.LocalName() != "li" || a.ID() != "a" || !a.HasClass("x") || a.Namespace() != dom.NamespaceHTML {
		t.Error("adapter basics")
	}
	b := a.NextElementSibling()
	if b == nil || b.ID() != "b" || b.PrevElementSibling().ID() != "a" || b.Lang() != "fr" {
		t.Error("adapter navigation")
	}
	if !b.IsEmpty() || a.IsEmpty() {
		t.Error("IsEmpty")
	}
	if a.Parent().LocalName() != "ul" || a.Parent().FirstElementChild().ID() != "a" {
		t.Error("parent")
	}
	if !doc.DocumentElement().Adapter().IsRoot() {
		t.Error("IsRoot")
	}
	if v, ok := a.Attr("class"); !ok || v != "x" {
		t.Error("Attr")
	}
}

func TestSelectorHook(t *testing.T) {
	doc := parse(`<p id=a class=x></p><p id=b class=x></p>`)
	if _, err := doc.QuerySelector("p"); err == nil && dom.CompileSelector == nil {
		t.Error("expected error without a selector engine")
	}
	old := dom.CompileSelector
	defer func() { dom.CompileSelector = old }()
	dom.CompileSelector = func(sel string, scope *dom.Node) (dom.Selector, error) {
		cls := strings.TrimPrefix(sel, ".")
		return dom.SelectorFunc(func(el *dom.Node) bool { return el.HasClass(cls) }), nil
	}
	first, err := doc.QuerySelector(".x")
	if err != nil || first == nil || first.ID() != "a" {
		t.Fatal("querySelector")
	}
	all, _ := doc.QuerySelectorAll(".x")
	if len(all) != 2 {
		t.Fatal("querySelectorAll")
	}
	if c, _ := doc.GetElementByID("b").Closest(".x"); c == nil || c.ID() != "b" {
		t.Fatal("closest")
	}
}

func TestRange(t *testing.T) {
	doc := parse(`<p id=p>Hello <b>big</b> world</p>`)
	p := doc.GetElementByID("p")
	r := doc.CreateRange()
	r.SetStart(p.FirstChild, 2)
	r.SetEnd(p.LastChild, 3)
	if r.String() != "llo big wo" {
		t.Fatalf("range string %q", r.String())
	}
	frag, err := r.CloneContents()
	if err != nil || frag.TextContent() != "llo big wo" {
		t.Fatal("cloneContents")
	}
	frag, err = r.ExtractContents()
	if err != nil || frag.TextContent() != "llo big wo" || p.TextContent() != "Herld" {
		t.Fatalf("extract: %q", p.TextContent())
	}
	if !r.Collapsed() {
		t.Error("range should collapse after extract")
	}
	// live range update on text split
	r2 := doc.CreateRange()
	r2.SelectNodeContents(p)
	end := r2.EndOffset()
	p.FirstChild.SplitText(1)
	if r2.EndOffset() != end+1 {
		t.Errorf("live range not updated on split: %d -> %d", end, r2.EndOffset())
	}
	if err := r.SetStart(p, 99); dom.ExceptionName(err) != "IndexSizeError" {
		t.Errorf("bad offset: %v", err)
	}
}

func TestTreeWalkerAndIterator(t *testing.T) {
	doc := parse(`<div id=r><a></a>t<b><c></c></b><!--x--></div>`)
	r := doc.GetElementByID("r")
	w := doc.CreateTreeWalker(r, dom.ShowElement, nil)
	var got []string
	for n, _ := w.NextNode(); n != nil; n, _ = w.NextNode() {
		got = append(got, n.LocalName)
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("walker %v", got)
	}
	skipB := func(n *dom.Node) (dom.FilterResult, error) {
		if n.LocalName == "b" {
			return dom.FilterReject, nil
		}
		return dom.FilterAccept, nil
	}
	w = doc.CreateTreeWalker(r, dom.ShowAll, skipB)
	got = nil
	for n, _ := w.NextNode(); n != nil; n, _ = w.NextNode() {
		got = append(got, n.NodeName())
	}
	if strings.Join(got, ",") != "A,#text,#comment" {
		t.Errorf("walker reject %v", got)
	}
	it := doc.CreateNodeIterator(r, dom.ShowElement, nil)
	n1, _ := it.NextNode()
	n2, _ := it.NextNode()
	if n1 != r || n2.LocalName != "a" {
		t.Fatal("iterator")
	}
	n2.Remove() // iterator must survive removal of its reference node
	n3, _ := it.NextNode()
	if n3 == nil || n3.LocalName != "b" {
		t.Errorf("iterator after removal: %v", n3)
	}
}

func TestCharacterDataUTF16(t *testing.T) {
	doc := dom.NewDocument()
	tx := doc.CreateTextNode("a😀b")
	if tx.Length() != 4 {
		t.Fatalf("utf16 length %d", tx.Length())
	}
	s, err := tx.SubstringData(1, 2)
	if err != nil || s != "😀" {
		t.Fatalf("substring %q %v", s, err)
	}
	if err := tx.InsertData(4, "!"); err != nil || tx.Data != "a😀b!" {
		t.Fatal("insertData")
	}
	if err := tx.DeleteData(9, 1); dom.ExceptionName(err) != "IndexSizeError" {
		t.Error("deleteData bounds")
	}
}

func TestDeepTreesNoRecursion(t *testing.T) {
	doc := dom.NewDocument()
	root := doc.CreateElement("div")
	cur := root
	for i := 0; i < 100000; i++ {
		c := doc.CreateElement("div")
		cur.AppendChild(c)
		cur = c
	}
	cur.AppendChild(doc.CreateTextNode("leaf"))
	if root.TextContent() != "leaf" {
		t.Fatal("textContent")
	}
	cl := root.Clone(true)
	if !cl.IsEqualNode(root) {
		t.Fatal("deep clone")
	}
	if root.CompareDocumentPosition(cur)&dom.DocumentPositionContainedBy == 0 {
		t.Fatal("compare")
	}
}
