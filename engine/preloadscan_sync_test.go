package engine

import (
	"net/url"
	"reflect"
	"testing"

	"browser/netload"
	"browser/webapi"
)

// The preload scanner follows the tree builder through foreign content
// exactly or stops: markup where its namespace simulation used to fall
// out of step with the parser made it request URLs the document only
// holds as text (HTML quoted in a <textarea>, a string in a script) and
// apply a <meta name=referrer> that is text.
func TestPreloadScanStaysInStep(t *testing.T) {
	img := func(p string) string { return "image https://a.test" + p }
	cases := []struct {
		name   string
		markup string
		want   []string
	}{
		{"end tag leaves svg", `<div><svg></div><textarea><img src=/d1.png></textarea>`, nil},
		{"end tag leaves svg, script", `<div><svg></div><script>var s = "<img src=/d2.png>"</script>`, nil},
		{"svg in math is mathml", `<math><svg><title><link rel=stylesheet href=/d3.css><script src=/d3.js></script>`, nil},
		{"cdata at an integration point", `<svg><foreignObject><![CDATA[ > <img src=/d4.png> ]]>`, nil},
		{"mglyph in mi", `<math><mi><mglyph><script src=/d5.js></script>`, nil},
		{"frameset", `<frameset><img src=/d6.png>`, nil},
		{"base in a table", `<table><tr><td><base href=/b1/></td></tr><base href=/b2/></table><img src=x.png>`, nil},
		{"control character in a tag name", "<text\x01area><img src=/r7.png></textarea>", []string{img("/r7.png")}},
		{"nested foreign elements", `<svg><g><path d=M0></path></g></svg><img src=/r8.png>`, []string{img("/r8.png")}},
		{"svg title text", `<svg><title>icon</title><desc>d</desc></svg><img src=/r9.png>`, []string{img("/r9.png")}},
		{"annotation-xml svg", `<math><annotation-xml><svg><desc></desc></svg></annotation-xml></math><img src=/r10.png>`, []string{img("/r10.png")}},
		{"void element at an integration point", `<svg><foreignObject><img src=/r11.png></foreignObject></svg><img src=/r12.png>`,
			[]string{img("/r11.png"), img("/r12.png")}},
	}
	tp := newTestPage(t, true)
	tp.load("about:blank")
	for _, c := range cases {
		for _, pieces := range []int{1, 5} {
			got := scanForTest(t, tp, c.markup, pieces)
			if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
				t.Errorf("%s (%d pieces):\n%q\ngot  %q\nwant %q", c.name, pieces, c.markup, got, c.want)
			}
		}
	}
}

// A referrer policy from a <meta> the scanner saw never makes a preload
// send more than the default policy: such a resource is left to its
// consumer (the R8 case: a text <meta content=unsafe-url> used to send the
// full page URL cross-origin).
func TestPreloadScanMetaReferrerNeverWeaker(t *testing.T) {
	tp := newTestPage(t, true)
	tp.load("about:blank")
	var got []string
	tp.do(func(d *Doc) {
		old := d.ds.url
		d.ds.url, _ = url.Parse("https://a.test/dir/page.html?secret")
		defer func() { d.ds.url = old }()
		base, _ := url.Parse("https://a.test/dir/page.html")
		sc := &preloadScanner{base: base}
		sc.start = func(u *url.URL, _ netload.Destination, _ webapi.CORSSetting, _ int, ref string) bool {
			got = append(got, u.String()+" ref="+ref)
			return true
		}
		d.ds.scanPreloads(sc, `<meta name=referrer content=unsafe-url><img src=https://b.test/x.png><img src=/same.png>`+
			`<img src=https://b.test/own.png referrerpolicy=unsafe-url>`, 0, true)
	})
	want := []string{"https://a.test/same.png ref=unsafe-url", "https://b.test/own.png ref=unsafe-url"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
