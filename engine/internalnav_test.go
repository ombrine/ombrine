package engine

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/profile"
)

// TestInternalPagesNav: the browser's own pages share one header nav
// (Help, History, Bookmarks, Downloads, Settings) with an aria-label;
// exactly the current page's item is marked aria-current="page", and
// its h1 (one per page) is visually hidden rather than shown as the
// same word beside the nav. A page not in the nav (about:version) marks
// none and shows its h1.
func TestInternalPagesNav(t *testing.T) {
	want := []string{"about:help", "about:history", "about:bookmarks", "about:downloads", "about:settings"}
	for _, page := range append(want, "about:version") {
		tp := newTestPage(t, false)
		tp.load(page)
		tp.do(func(d *Doc) {
			doc := d.Document()
			h1s := doc.GetElementsByTagName("h1")
			if len(h1s) != 1 {
				t.Errorf("%s: %d h1, want 1", page, len(h1s))
			}
			navs, _ := doc.QuerySelectorAll("header nav")
			if len(navs) != 1 {
				t.Fatalf("%s: %d header navs, want 1", page, len(navs))
			}
			nav := navs[0]
			if strings.TrimSpace(nav.GetAttr("aria-label")) == "" {
				t.Errorf("%s: nav without aria-label", page)
			}
			var hrefs, cur []string
			nav.Descendants(func(n *dom.Node) bool {
				if n.Type == dom.ElementNode && n.LocalName == "a" {
					hrefs = append(hrefs, n.GetAttr("href"))
					if n.GetAttr("aria-current") == "page" {
						cur = append(cur, n.GetAttr("href"))
					}
				}
				return true
			})
			if strings.Join(hrefs, " ") != strings.Join(want, " ") {
				t.Errorf("%s: nav links %v, want %v", page, hrefs, want)
			}
			hidden := len(h1s) == 1 && strings.Contains(" "+h1s[0].GetAttr("class")+" ", " vh ")
			if page == "about:version" {
				if len(cur) != 0 || hidden {
					t.Errorf("%s: current %v, h1 hidden %v; want none, shown", page, cur, hidden)
				}
				return
			}
			if len(cur) != 1 || cur[0] != page {
				t.Errorf("%s: aria-current on %v, want only %s", page, cur, page)
			}
			if !hidden {
				t.Errorf("%s: h1 shown beside the nav's current item", page)
			}
		})
	}
}

// TestHistoryClearDataButton: about:history offers Clear browsing data
// (the dialog Ctrl+Shift+Delete opens) in its header beside the search
// field, not at the bottom of the page: in the graphical browser a
// button with the shortcut as a hint, in text mode a plain link. A
// window without a profile has no history to clear and no button.
func TestHistoryClearDataButton(t *testing.T) {
	for _, text := range []bool{false, true} {
		tp := newTestPage(t, false, func(c *Config) { c.Profile = profile.OpenInMemory(); c.TextMode = text })
		tp.load("about:history")
		tp.do(func(d *Doc) {
			btns, _ := d.Document().QuerySelectorAll(`header a[href="about:settings#clear-data"]`)
			if len(btns) != 1 {
				t.Fatalf("text %v: %d Clear browsing data links in the header, want 1", text, len(btns))
			}
			title, btn := btns[0].GetAttr("title"), btns[0].GetAttr("class") == "btn"
			if text != (title == "") || text == btn || !text && !strings.Contains(title, "Delete") {
				t.Errorf("text %v: shortcut hint %q, button style %v", text, title, btn)
			}
			if all, _ := d.Document().QuerySelectorAll(`a[href="about:settings#clear-data"]`); len(all) != 1 {
				t.Errorf("text %v: %d links to the dialog, want 1", text, len(all))
			}
		})
	}
	tp := newTestPage(t, false)
	tp.load("about:history")
	tp.do(func(d *Doc) {
		if n, _ := d.Document().QuerySelector(`a[href="about:settings#clear-data"]`); n != nil {
			t.Error("Clear browsing data offered without a profile")
		}
	})
}
