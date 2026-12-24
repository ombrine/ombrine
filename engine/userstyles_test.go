package engine

import (
	"net/url"
	"testing"
)

// A site's user style applies to its open pages as soon as it is saved,
// follows class changes made by scripts, and goes away when removed.
func TestUserStyleLiveApply(t *testing.T) {
	tp, svc := cbTestPage(t, "", nil)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><div id=a>a</div><div id=b>b</div><div id=c>c</div></body>`,
	})
	u, _ := url.Parse(s.URL)
	tp.load(s.URL + "/p")
	tp.waitFor("layout", func(d *Doc) bool { return hasBox(d, "a") })
	if err := svc.SetUserStyle(u.Hostname(), "#a { display: none !important }\n.hide { display: none }"); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("style applied", func(d *Doc) bool { return !hasBox(d, "a") && hasBox(d, "b") })
	tp.do(func(d *Doc) { d.Document().GetElementByID("b").SetAttribute("class", "hide") })
	tp.waitFor("class change restyled", func(d *Doc) bool { return !hasBox(d, "b") })
	if err := svc.SetUserStyle(u.Hostname(), ""); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("style removed", func(d *Doc) bool { return hasBox(d, "a") && hasBox(d, "b") })

	// a new document of the site gets the style from the start
	svc.SetUserStyle(u.Hostname(), "#c { display: none }")
	tp.load(s.URL + "/p")
	tp.waitFor("style at load", func(d *Doc) bool { return hasBox(d, "a") && !hasBox(d, "c") })
}
