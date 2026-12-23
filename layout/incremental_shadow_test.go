package layout

import (
	"testing"

	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// Removing a child of a shadow root must not let Relayout reuse the host's
// ancestors with the removed content (the style change log did not tag the
// host for child list records of its shadow root).
func TestRelayoutShadowRootChildRemoval(t *testing.T) {
	for _, which := range []string{"text", "element"} {
		t.Run(which, func(t *testing.T) {
			doc := html.ParseString(`<!doctype html><body><div id=wrap><div id=host></div></div><p>other</p>`, html.ParseOptions{})
			host := doc.GetElementByID("host")
			sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
			if err != nil {
				t.Fatal(err)
			}
			span := doc.CreateElement("span")
			span.SetTextContent("kept")
			sr.AppendChild(span)
			txt := doc.CreateTextNode(" Verified: example-bank.com ")
			sr.AppendChild(txt)

			r := style.NewResolver(doc)
			doc.AddObserver(r.NoteMutation)
			doc.AddStateObserver(r.NoteState)
			vp := Viewport{W: 800, H: 600}
			tr := Layout(doc, r, resource.Null{}, vp)
			doc.Body().LastChild.SetAttribute("title", "x") // incremental tracking from here on
			tr = Relayout(tr, doc, r, resource.Null{}, vp)
			tr = Relayout(tr, doc, r, resource.Null{}, vp)

			if which == "text" {
				txt.Remove()
			} else {
				span.Remove()
			}
			doc.Body().LastChild.SetTextContent("other, changed") // an unrelated change elsewhere
			ntr := Relayout(tr, doc, r, resource.Null{}, vp)
			oracle := Layout(doc, style.NewResolver(doc), resource.Null{}, vp)
			if d := treeDiff(ntr, oracle); d != "" {
				t.Errorf("incremental layout differs from a fresh layout:\n%s", d)
			}
			var texts func(b *Box) string
			texts = func(b *Box) string {
				if b == nil {
					return ""
				}
				s := b.text
				for _, k := range b.Kids {
					s += texts(k)
				}
				return s
			}
			wrap := doc.GetElementByID("wrap")
			if got, want := texts(ntr.boxOf[wrap]), texts(oracle.boxOf[wrap]); got != want {
				t.Errorf("text under #wrap = %q, want %q", got, want)
			}
		})
	}
}
