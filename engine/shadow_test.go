package engine

import (
	"testing"

	"browser/dom"
)

func shadowFind(root *dom.Node, id string) *dom.Node {
	var found *dom.Node
	root.WalkShadowIncluding(func(n *dom.Node) bool {
		if found != nil {
			return false
		}
		if n.Type == dom.ElementNode && n.ID() == id {
			found = n
			return false
		}
		return true
	})
	return found
}

// <link rel=stylesheet> inside shadow roots (declarative and attached
// later) is loaded by the engine's sheet loader and applies to its scope.
func TestShadowRootLinkStylesheet(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body><div id=host><template shadowrootmode=open><link rel=stylesheet href="/in.css"><p id=inner>inner</p></template></div>
<p id=outer>outer</p></body>`,
		"/in.css":  "p { width: 111px; display:block }",
		"/dyn.css": "span { width: 77px; display:block }",
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.waitFor("declarative shadow root link stylesheet", func(d *Doc) bool {
		doc := d.Document()
		in := shadowFind(&doc.Node, "inner")
		out := doc.GetElementByID("outer")
		if in == nil || out == nil {
			return false
		}
		bi, ok1 := d.Layout().BorderBox(in)
		bo, ok2 := d.Layout().BorderBox(out)
		return ok1 && ok2 && bi.W() == 111 && bo.W() != 111
	})
	// a link appended to a shadow root attached by script
	tp.do(func(d *Doc) {
		doc := d.Document()
		host := doc.CreateElement("div")
		doc.Body().AppendChild(host)
		sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
		if err != nil {
			t.Fatal(err)
		}
		link := doc.CreateElement("link")
		link.SetAttribute("rel", "stylesheet")
		link.SetAttribute("href", "/dyn.css")
		sr.AppendChild(link)
		sp := doc.CreateElement("span")
		sp.SetAttribute("id", "dynspan")
		sp.SetTextContent("x")
		sr.AppendChild(sp)
	})
	// a host whose shadow tree (with a link) was built while disconnected
	tp.do(func(d *Doc) {
		doc := d.Document()
		host := doc.CreateElement("div")
		sr, _ := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
		link := doc.CreateElement("link")
		link.SetAttribute("rel", "stylesheet")
		link.SetAttribute("href", "/dyn.css")
		sr.AppendChild(link)
		sp := doc.CreateElement("span")
		sp.SetAttribute("id", "latespan")
		sp.SetTextContent("y")
		sr.AppendChild(sp)
		doc.Body().AppendChild(host)
	})
	tp.waitFor("late-connected shadow root link stylesheet", func(d *Doc) bool {
		n := shadowFind(&d.Document().Node, "latespan")
		if n == nil {
			return false
		}
		b, ok := d.Layout().BorderBox(n)
		return ok && b.W() == 77
	})
	tp.waitFor("script shadow root link stylesheet", func(d *Doc) bool {
		n := shadowFind(&d.Document().Node, "dynspan")
		if n == nil {
			return false
		}
		b, ok := d.Layout().BorderBox(n)
		return ok && b.W() == 77
	})
}

// Click focus uses the flat tree (delegatesFocus hosts focus their
// delegate) and Tab walks shadow trees in flat-tree order.
func TestShadowFocus(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body><input id=a>
<div id=host style="padding:20px;background:#eee"><template shadowrootmode=open shadowrootdelegatesfocus><span id=label>label</span> <input id=sin></template></div>
<input id=b></body>`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	focusedID := func() string {
		id := ""
		tp.do(func(d *Doc) {
			if f := d.Document().Focused(); f != nil {
				id = f.ID()
			}
		})
		return id
	}
	// clicking the host (outside the inner input) focuses its delegate
	tp.click("host")
	if got := focusedID(); got != "sin" {
		t.Fatalf("click on delegatesFocus host focused %q, want sin", got)
	}
	// Tab order: a, sin (inside the shadow tree, host skipped), b
	tp.click("a")
	if got := focusedID(); got != "a" {
		t.Fatalf("focused %q, want a", got)
	}
	var order []string
	for i := 0; i < 2; i++ {
		tp.key("Tab", 0)
		order = append(order, focusedID())
	}
	if order[0] != "sin" || order[1] != "b" {
		t.Fatalf("tab order %v, want [sin b]", order)
	}
}
