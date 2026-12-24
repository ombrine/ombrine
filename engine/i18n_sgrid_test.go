package engine

import (
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/profile"
)

// The Site settings grid of about:settings (.sgrid: a header row, then a
// row per site with a select per setting) in every UI language and the
// pseudo-locale, at the default window width and at phone width: no
// header or cell is wider than its grid cell, no select leaves its cell,
// the rows stay in the window, and at the default width the headers are
// on one line (the columns size to the labels; narrower windows stack
// the grid, each select under its own label). With I18N_SHOT_DIR set,
// the section is saved per language (i18n-sgrid-<lang>-<width>.png).
func TestI18nSiteSettingsGrid(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	for _, l := range append(append([]i18n.Lang(nil), i18n.Languages...), i18n.Pseudo) {
		i18n.SetLanguage(l)
		for _, w := range []int{1280, 400} {
			prof := profile.OpenInMemory()
			prof.Prefs().SetSite("example.com", profile.SiteSettings{JavaScript: profile.ToggleAllow, Images: profile.ToggleBlock})
			prof.Prefs().SetSite("a-much-longer-site-name.example.org", profile.SiteSettings{Popups: profile.ToggleAllow})
			tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Width, c.Height = w, 800 })
			tp.load("about:settings")
			var out []string
			var top float64
			tp.do(func(d *Doc) {
				out, top = sgridOverflow(d, float64(w))
			})
			where := fmt.Sprintf("%s/%d", l, w)
			if top < 0 {
				t.Fatalf("%s: no site settings grid", where)
			}
			for _, o := range out {
				if l == i18n.Pseudo {
					t.Logf("%s: %s", where, o)
				} else {
					t.Errorf("%s: %s", where, o)
				}
			}
			if dir := os.Getenv("I18N_SHOT_DIR"); dir != "" {
				if img, err := tp.Snapshot(true); err == nil {
					// the section: from the grid's top, in device px
					s := float64(img.Rect.Dx()) / float64(w)
					r := image.Rect(0, int(math.Max(0, top-60)*s), img.Rect.Dx(), int((top+380)*s)).Intersect(img.Rect)
					if f, err := os.Create(filepath.Join(dir, "i18n-sgrid-"+string(l)+"-"+itoa(w)+".png")); err == nil {
						png.Encode(f, img.SubImage(r))
						f.Close()
					}
				}
			}
		}
	}
}

// sgridOverflow checks the Site settings grid of about:settings in d (a
// window w px wide): it returns what does not fit, and the grid's top
// (-1 when there is no grid).
func sgridOverflow(d *Doc, w float64) ([]string, float64) {
	lt := d.Layout()
	doc := d.Document()
	var head *dom.Node
	var rows []*dom.Node
	for _, n := range doc.GetElementsByClassName("sgrid") {
		switch {
		case n.HasClass("shead"):
			if p := n.Parent; p != nil && strings.Contains(sectionOf(n), "sites") {
				head = n
			}
		case n.IsHTMLElement("form") && strings.HasPrefix(attr(n, "id"), "site-") && attr(n, "id") != "site-add":
			rows = append(rows, n)
		}
	}
	if len(rows) == 0 || lt == nil || head == nil {
		return nil, -1
	}
	var out []string
	top := math.Inf(1)
	var cols []geom.Rect // the shown header labels, for the alignment of the cells
	// the header labels (hidden in the stacked layout): inside their
	// cells, and on one line in a wide window. The rows may be boxes
	// or (display: contents) only their cells.
	if w < 760 { // the stacked layout: the header row is hidden
		for c := head.FirstChild; c != nil; c = c.NextSibling {
			if b, ok := lt.BorderBox(c); ok && c.Type == dom.ElementNode && b.W() > 0 && b.H() > 0 {
				out = append(out, fmt.Sprintf("header %q shown in the stacked layout", strings.TrimSpace(c.TextContent())))
			}
		}
	}
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if !c.IsHTMLElement("span") {
			continue
		}
		label := strings.TrimSpace(c.TextContent())
		cb, ok := lt.BorderBox(c)
		if label == "" || !ok || cb.W() == 0 {
			continue
		}
		top = math.Min(top, cb.Min.Y)
		cols = append(cols, cb)
		lines, tr := textLines(lt, c)
		if tr.Max.X > cb.Max.X+0.5 || tr.Min.X < cb.Min.X-0.5 {
			out = append(out, fmt.Sprintf("header %q (%.0f-%.0f) overflows its cell (%.0f-%.0f)", label, tr.Min.X, tr.Max.X, cb.Min.X, cb.Max.X))
		}
		if w >= 1000 && lines > 1 {
			out = append(out, fmt.Sprintf("header %q takes %d lines in a %.0f px cell", label, lines, cb.W()))
		}
	}
	for _, r := range rows {
		col := 0
		for c := r.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != dom.ElementNode || attr(c, "type") == "hidden" {
				continue
			}
			cb, ok := lt.BorderBox(c)
			if !ok || cb.W() == 0 {
				continue
			}
			top = math.Min(top, cb.Min.Y)
			if cb.Max.X > w+0.5 || cb.Min.X < -0.5 {
				out = append(out, fmt.Sprintf("cell <%s> %.0f-%.0f leaves the window", c.Data, cb.Min.X, cb.Max.X))
			}
			if c.IsHTMLElement("label") && len(cols) > 0 {
				if col < len(cols) && math.Abs(cb.Min.X-cols[col].Min.X) > 1 {
					out = append(out, fmt.Sprintf("cell %d of %s starts at %.0f, its header at %.0f", col, attr(r, "id"), cb.Min.X, cols[col].Min.X))
				}
				col++
			}
			if c.HasClass("sname") || c.IsHTMLElement("button") {
				if _, tr := textLines(lt, c); tr.Max.X > cb.Max.X+0.5 {
					out = append(out, fmt.Sprintf("%q overflows its cell", strings.TrimSpace(c.TextContent())))
				}
			}
			// the label of a cell (shown in the stacked layout) and its
			// select stay in the cell
			for k := c.FirstChild; k != nil; k = k.NextSibling {
				if k.Type != dom.ElementNode {
					continue
				}
				kb, ok := lt.BorderBox(k)
				if !ok || kb.W() <= 1 {
					continue // the visually hidden label
				}
				if kb.Max.X > cb.Max.X+0.5 || kb.Min.X < cb.Min.X-0.5 {
					out = append(out, fmt.Sprintf("<%s> %q %.0f-%.0f leaves its cell %.0f-%.0f", k.Data, strings.TrimSpace(k.TextContent()), kb.Min.X, kb.Max.X, cb.Min.X, cb.Max.X))
				}
				if k.HasClass("cl") {
					if _, tr := textLines(lt, k); tr.Max.X > kb.Max.X+0.5 {
						out = append(out, fmt.Sprintf("label %q overflows its cell", strings.TrimSpace(k.TextContent())))
					}
				}
			}
		}
	}
	if math.IsInf(top, 1) {
		return append(out, "no box in the grid"), 0
	}
	return out, top
}

// textLines returns the number of lines of n's text and the union of its
// fragments.
func textLines(lt interface {
	ClientRects(*dom.Node) []geom.Rect
}, n *dom.Node) (int, geom.Rect) {
	var u geom.Rect
	tops := map[int]bool{}
	first := true
	n.Walk(func(k *dom.Node) bool {
		if k.Type != dom.TextNode {
			return true
		}
		for _, r := range lt.ClientRects(k) {
			if r.W() == 0 {
				continue
			}
			tops[int(math.Round(r.Min.Y))] = true
			if first {
				u, first = r, false
			} else {
				u = u.Union(r)
			}
		}
		return true
	})
	return len(tops), u
}

// sectionOf returns the id of the settings section holding n.
func sectionOf(n *dom.Node) string {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("section") {
			return attr(p, "id")
		}
	}
	return ""
}
