package engine

import (
	"strings"
	"sync"
	"testing"

	"browser/dom"
	"browser/platform"
)

const readerPara = "The committee met on Tuesday to discuss the proposal, which has been debated for months, and members agreed that further study was needed before any vote could be held on the matter. "

func readerArticle() string {
	return `<!DOCTYPE html><html lang="en"><head><title>Council approves new park plan | Example News</title>
<meta name="author" content="Jane Doe"></head><body>
<nav><a href="/">Home</a> <a href="/world">World</a></nav>
<article><h1>Council approves new park plan</h1>
<p>` + strings.Repeat(readerPara, 3) + `</p>
<p id="second">` + strings.Repeat(readerPara, 2) + ` <a href="/related">related</a></p>
<figure><img src="/img.png" alt="pic"><figcaption>A caption.</figcaption></figure>
<p>` + strings.Repeat(readerPara, 3) + `</p>
<script>document.title = "scripted"</script>
</article>
<aside class="sidebar"><a href="/x">Most read</a></aside>
</body></html>`
}

// readerButton returns the device-pixel center of the reader toolbar
// button with action act.
func (tp *testPage) readerButton(act string) (int, int) {
	tp.t.Helper()
	var x, y int
	found := false
	tp.do(func(d *Doc) {
		var btn *dom.Node
		d.Document().Walk(func(n *dom.Node) bool {
			if btn == nil && n.IsHTMLElement("button") && n.GetAttr("data-rdr") == act {
				btn = n
			}
			return btn == nil
		})
		if btn == nil {
			return
		}
		bb, ok := d.Layout().BorderBox(btn)
		if !ok {
			return
		}
		sx, sy := d.Scroll()
		x, y = int(bb.Min.X+bb.W()/2-sx), int(bb.Min.Y+bb.H()/2-sy)
		found = true
	})
	if !found {
		tp.t.Fatalf("no reader button %q", act)
	}
	return x, y
}

func TestReaderView(t *testing.T) {
	s := newServer(t, map[string]string{
		"/article": readerArticle(),
		"/shop":    `<title>Shop</title><ul>` + strings.Repeat(`<li><a href="/p">Product</a></li>`, 30) + `</ul>`,
	})
	var mu sync.Mutex
	var states []ReaderState
	tp := newTestPage(t, false, func(c *Config) {
		c.OnReader = func(st ReaderState) { mu.Lock(); states = append(states, st); mu.Unlock() }
	})
	tp.load(s.URL + "/shop")
	if st := tp.ReaderState(); st.Available || st.Active {
		t.Fatalf("shop page: %+v", st)
	}
	tp.ToggleReader() // no article: nothing happens
	tp.idle()
	if strings.HasSuffix(tp.url(), "/article") || tp.ReaderState().Active {
		t.Fatal("reader view of a non-article")
	}

	tp.load(s.URL + "/article")
	tp.waitFor("article detected", func(d *Doc) bool { return tp.ReaderState().Available })
	var histBefore int
	tp.do(func(d *Doc) { histBefore, _ = d.HistoryLen() })

	tp.ToggleReader()
	tp.waitFor("reader view", func(d *Doc) bool {
		return tp.ReaderState().Active && d.Loaded() && d.Document().DocumentElement().HasClass("rd")
	})
	tp.idle()
	tp.do(func(d *Doc) {
		if d.URL() != s.URL+"/article" {
			t.Errorf("reader URL %q", d.URL())
		}
		if n, _ := d.HistoryLen(); n != histBefore+1 {
			t.Errorf("history %d entries, want %d", n, histBefore+1)
		}
		if _, ok := d.ds.win.(nullWindow); !ok || d.ds.scripting {
			t.Error("reader document has a script window")
		}
		doc := d.Document()
		html := doc.DocumentElement()
		if html.GetAttr("lang") != "en" {
			t.Errorf("lang %q", html.GetAttr("lang"))
		}
		if doc.Title() != "Council approves new park plan" {
			t.Errorf("title %q", doc.Title())
		}
		txt := doc.Body().TextContent()
		for _, want := range []string{"committee met", "A caption.", "Jane Doe", "min read"} {
			if !strings.Contains(txt, want) {
				t.Errorf("reader page lacks %q", want)
			}
		}
		for _, bad := range []string{"Most read", "World"} {
			if strings.Contains(txt, bad) {
				t.Errorf("reader page keeps %q", bad)
			}
		}
		var scripts int
		doc.Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("script") {
				scripts++
			}
			if n.IsHTMLElement("a") && n.GetAttr("href") != "" && !strings.HasPrefix(n.GetAttr("href"), "http") && !strings.HasPrefix(n.GetAttr("href"), "#") {
				t.Errorf("relative link %q", n.GetAttr("href"))
			}
			return true
		})
		if scripts != 0 {
			t.Errorf("%d scripts in the reader page", scripts)
		}
		a, err := d.ReaderArticle()
		if err != nil || a.Title != "Council approves new park plan" {
			t.Errorf("ReaderArticle: %v %+v", err, a)
		}
	})

	// toolbar: larger text, sepia; the settings stick to the page
	x, y := tp.readerButton("larger")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("larger text", func(d *Doc) bool { return d.Document().DocumentElement().HasClass("fs-4") })
	x, y = tp.readerButton("theme-sepia")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("sepia", func(d *Doc) bool { return d.Document().DocumentElement().HasClass("t-sepia") })
	if o := tp.readerOptionsSnapshot(); o.Size != 4 || o.Theme != "sepia" {
		t.Errorf("options %+v", o)
	}

	// leave: back to the original page
	tp.ToggleReader()
	tp.waitFor("original page", func(d *Doc) bool {
		return !tp.ReaderState().Active && d.Loaded() && d.Document().GetElementByID("second") != nil
	})
	if st := tp.ReaderState(); !st.Available {
		t.Errorf("after leaving: %+v", st)
	}
	// Forward to the reader entry: extracted again from the response
	tp.Forward()
	tp.waitFor("reader view again", func(d *Doc) bool {
		return tp.ReaderState().Active && d.Loaded() && d.Document().DocumentElement().HasClass("t-sepia")
	})
	// Reload keeps the reader view
	tp.Reload()
	tp.idle()
	tp.waitFor("reader view after reload", func(d *Doc) bool {
		return tp.ReaderState().Active && d.Loaded() && d.Document().DocumentElement().HasClass("rd")
	})
	// the close button leaves
	x, y = tp.readerButton("close")
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.waitFor("closed", func(d *Doc) bool {
		return !tp.ReaderState().Active && d.Loaded() && d.Document().GetElementByID("second") != nil
	})
	mu.Lock()
	defer mu.Unlock()
	if len(states) == 0 {
		t.Error("OnReader never called")
	}
}

// readerOptionsSnapshot reads the page's reader settings on its loop.
func (tp *testPage) readerOptionsSnapshot() (o struct {
	Size  int
	Theme string
}) {
	tp.do(func(d *Doc) {
		ro := d.ds.p.readerOptions()
		o.Size, o.Theme = ro.Size, ro.Theme
	})
	return
}

// Script-dispatched clicks never reach the reader toolbar, and a page
// whose response is not an article falls back to the normal page on a
// reader traversal.
func TestReaderUntrustedClick(t *testing.T) {
	s := newServer(t, map[string]string{"/article": readerArticle()})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/article")
	tp.waitFor("article detected", func(d *Doc) bool { return tp.ReaderState().Available })
	tp.ToggleReader()
	tp.waitFor("reader view", func(d *Doc) bool { return tp.ReaderState().Active && d.Loaded() })
	tp.do(func(d *Doc) {
		var btn *dom.Node
		d.Document().Walk(func(n *dom.Node) bool {
			if btn == nil && n.IsHTMLElement("button") && n.GetAttr("data-rdr") == "larger" {
				btn = n
			}
			return btn == nil
		})
		ev := dom.NewEvent("click", true, true)
		d.ds.activation(btn, ev) // not trusted
		if d.Document().DocumentElement().HasClass("fs-4") {
			t.Error("untrusted click changed the reader settings")
		}
	})
}

func TestReaderEngineComputedFixedAndBlockified(t *testing.T) {
	body := strings.Repeat("<p>The committee met on Tuesday to review the budget for the coming year and voted to expand the transit line across the river with two new stations.</p>", 4)
	page := `<!doctype html><html><head><title>Computed style reader hooks test</title><style>
.x-ov { position: fixed; bottom: 0; left: 0; right: 0; }
.x-stack { display: flex; flex-direction: column; }
</style></head><body><main><article>
<div class="x-stack"><span>alpha</span><span>beta</span></div>` + body + `
<div class="x-ov"><p>Subscribe to our weekly newsletter overlay notice.</p></div>
</article></main></body></html>`
	s := newServer(t, map[string]string{"/p": page})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	var txt string
	var err error
	tp.do(func(d *Doc) {
		a, e := d.ReaderArticle()
		if e != nil {
			err = e
			return
		}
		txt = a.Text(0)
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(txt, "weekly newsletter overlay") {
		t.Errorf("computed position:fixed overlay kept:\n%s", txt)
	}
	if !strings.Contains(txt, "alpha beta") || strings.Contains(txt, "alphabeta") {
		t.Errorf("flex-blockified inline spans glued together:\n%s", txt)
	}
}
