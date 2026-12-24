//go:build linux

package oracle

import (
	"testing"

	"browser/dom"
)

// A frame's document is a separate tree whose document node has no
// parent: its nodes must not get main-document paths (they collided with
// /1/1/0... of the main document before).
func TestDomPathRejectsFrameDocument(t *testing.T) {
	build := func() (*dom.Document, *dom.Node) {
		d := dom.NewDocument()
		html := d.CreateElement("html")
		body := d.CreateElement("body")
		nav := d.CreateElement("nav")
		d.AppendChild(html)
		html.AppendChild(d.CreateElement("head"))
		html.AppendChild(body)
		body.AppendChild(d.CreateTextNode("\n  "))
		body.AppendChild(nav)
		return d, nav
	}
	top, nav := build()
	frame, fnav := build()
	if p, ok := domPath(nav, &top.Node); !ok || p != "/0/1/0" {
		t.Fatalf("main document node: got %q %v, want /0/1/0", p, ok)
	}
	if p, ok := domPath(fnav, &top.Node); ok {
		t.Fatalf("frame document node got path %q", p)
	}
	if _, ok := domPath(&frame.Node, &top.Node); ok {
		t.Fatal("frame document node itself got a path")
	}
	if p, ok := domPath(&top.Node, &top.Node); !ok || p != "" {
		t.Fatalf("top document: got %q %v", p, ok)
	}
}
