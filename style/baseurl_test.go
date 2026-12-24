package style

import (
	"strings"
	"testing"

	"browser/html"
)

// url() in inline styles resolves against the document's base URL (the
// <base> element when there is one), and a <base> inserted or changed
// later re-resolves it (WPT css/cssom/base-uri.html).
func TestInlineURLBase(t *testing.T) {
	bg := func(r *Resolver, id string) string {
		return r.Style(r.Doc.GetElementByID(id)).GetPropertyValue("background-image")
	}
	doc := html.ParseString(`<!doctype html><div id=a style="background-image: url(a.png)"></div>`, html.ParseOptions{})
	doc.URL = "https://example.test/dir/page.html"
	r := NewResolver(doc)
	if got := bg(r, "a"); !strings.Contains(got, "https://example.test/dir/a.png") {
		t.Errorf("no <base>: %s", got)
	}

	doc = html.ParseString(`<!doctype html><base id=b href="/other/"><div id=a style="background-image: url(a.png)"></div>`, html.ParseOptions{})
	doc.URL = "https://example.test/dir/page.html"
	r = NewResolver(doc)
	if got := bg(r, "a"); !strings.Contains(got, "https://example.test/other/a.png") {
		t.Errorf("<base>: %s", got)
	}

	// the <base> changes after styles were computed
	doc.GetElementByID("b").SetAttribute("href", "/third/")
	if got := bg(r, "a"); !strings.Contains(got, "https://example.test/third/a.png") {
		t.Errorf("changed <base>: %s", got)
	}
	// a <base> inserted later
	doc = html.ParseString(`<!doctype html><div id=a style="background-image: url(a.png)"></div>`, html.ParseOptions{})
	doc.URL = "https://example.test/dir/page.html"
	r = NewResolver(doc)
	if got := bg(r, "a"); !strings.Contains(got, "https://example.test/dir/a.png") {
		t.Errorf("before insert: %s", got)
	}
	b := doc.CreateElement("base")
	b.SetAttribute("href", "/late/")
	doc.Head().AppendChild(b)
	if got := bg(r, "a"); !strings.Contains(got, "https://example.test/late/a.png") {
		t.Errorf("inserted <base>: %s", got)
	}
}
