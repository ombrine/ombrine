package ui

import (
	"bytes"
	"image"
	"image/png"
	"net/url"
	"runtime"
	"strings"

	"browser/engine"
	"browser/internal/i18n"
	"browser/profile"
)

// Helpers of the page context menu (spellcheck.go pageMenuEntries):
// opening a link in a new (private) window, searching for the selection,
// Copy image, Save as and View page source.

// imageClipboard is implemented by windows whose clipboard takes images
// (platform/x11: image/png). "Copy image" is offered only on those.
type imageClipboard interface {
	WriteClipboardImage(png []byte) error
}

// imageClipboard returns the window's image clipboard, or nil.
func (b *Browser) imageClipboard() imageClipboard {
	if ic, ok := b.clip.(imageClipboard); ok {
		return ic
	}
	return nil
}

// maxClipboardPNG bounds the encoded image put on the clipboard (the X11
// backend serves at most 64 MiB).
const maxClipboardPNG = 48 << 20

// copyImageToClipboard copies the decoded image of context menu id of
// page to the clipboard as PNG. The bitmap is copied on the page
// goroutine and encoded on a goroutine of its own.
func copyImageToClipboard(page *engine.Page, id uint64, ic imageClipboard) {
	page.ContextImage(id, func(img *image.RGBA) {
		if img == nil {
			return
		}
		go func() {
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if enc.Encode(&buf, img) != nil || buf.Len() > maxClipboardPNG {
				return
			}
			_ = ic.WriteClipboardImage(buf.Bytes())
		}()
	})
}

// openLinkInNewWindow opens r's URL in a new window ("Open link in new
// window"), keeping the page as its initiator like "Open link in new tab".
// From a private window the new window is private too, as in Chromium.
func (b *Browser) openLinkInNewWindow(r engine.NewTabRequest) {
	if !b.privateWindow() && b.alwaysPrivate() {
		b.openLinkInPrivateWindow(r.URL) // alwaysprivate.go: new windows are private
		return
	}
	b.openLinkWindow(r, b.privateWindow())
}

// canOpenPrivateLink reports whether "Open link in private window" is
// offered for link: a regular window that can open windows, http(s) links.
func (b *Browser) canOpenPrivateLink(link string) bool {
	if b.cfg.Private || b.privateWindow() || !b.canOpenWindows() {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https")
}

// openLinkInPrivateWindow opens link in a private window. Nothing of the
// opener goes with it: the navigation has no initiator (no referrer, no
// opener's site for cookies).
func (b *Browser) openLinkInPrivateWindow(link string) {
	if !b.canOpenPrivateLink(link) {
		return
	}
	b.openLinkWindow(engine.NewTabRequest{URL: link}, true)
}

func (b *Browser) openLinkWindow(r engine.NewTabRequest, private bool) {
	var nb *Browser
	var err error
	if private {
		nb, err = b.openPrivateWindow()
	} else {
		nb, err = b.openWindow(nil, nil)
	}
	if err != nil || nb == nil {
		return
	}
	// the new window opens its blank tab before it runs queued work
	nb.postUser(func() {
		t := nb.cur()
		if t == nil {
			return
		}
		nb.addrFocus = false
		nb.setAddrOptimistic(t, displayURL(r.URL))
		t.page.NavigateFrom(r.URL, r.Initiator)
		nb.dirtyCh = true
	})
}

// searchEngineName names the search engine of the window for the
// "Search <engine> for …" entry.
func (b *Browser) searchEngineName() string {
	hostOf := func(t string) string {
		u, err := url.Parse(strings.ReplaceAll(t, "%s", "q"))
		if err != nil || u.Host == "" {
			return ""
		}
		return strings.TrimPrefix(u.Hostname(), "www.")
	}
	switch s := b.cfg.SearchURL; {
	case s == SearchInternal || s == SearchDDG:
		return "DuckDuckGo" // about:search shows DuckDuckGo's results
	case s != "":
		return hostOf(s)
	}
	if b.set.prefs == nil {
		return "DuckDuckGo"
	}
	p := b.set.prefs.Get()
	if p.SearchEngine == "custom" {
		return hostOf(p.CustomSearchURL)
	}
	for _, e := range profile.SearchEngines {
		if e.ID == p.SearchEngine && e.Template != "" {
			return e.Name
		}
	}
	return "DuckDuckGo"
}

// maxSearchLabelRunes is Chromium's limit for the selection shown in
// "Search … for “…”".
const maxSearchLabelRunes = 50

// searchSelectionLabel is the label of the search entry for selection q.
func (b *Browser) searchSelectionLabel(q string) string {
	name := b.searchEngineName()
	q = shortLabel(q, maxSearchLabelRunes)
	if name == "" {
		return i18n.T("ctxmenu.search_web", "Search the web for “{q}”", "q", q)
	}
	return i18n.T("ctxmenu.search_engine", "Search {engine} for “{q}”", "engine", name, "q", q)
}

// openSearchTab searches for q in a new foreground tab.
func (b *Browser) openSearchTab(q string) {
	if len(q) > 2048 {
		q = clipText(q, 2048)
	}
	u := b.searchFor(q)
	var t *tab
	if b.curPrivate() {
		b.withPrivateTab(func() { t = b.newTab("") })
	} else {
		t = b.newTab("")
	}
	if t == nil {
		return
	}
	b.addrFocus = false
	b.setAddrOptimistic(t, displayURL(u))
	b.userAction(t).Navigate(u)
}

// clipText cuts s to at most n bytes on a rune boundary.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s[:n])
	if len(r) > 0 && r[len(r)-1] == '\uFFFD' {
		r = r[:len(r)-1]
	}
	return string(r)
}

// canSavePage reports whether "Save as…" can save t's page.
func (b *Browser) canSavePage(t *tab) bool {
	if t == nil || b.dl.m == nil {
		return false
	}
	u, err := url.Parse(t.url)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "file")
}

// savePage saves t's page ("Save as…", Ctrl+S): the save dialog with a
// format choice (complete, single-file MHTML, HTML only, text only;
// savepage.go).
func (b *Browser) savePage(t *tab) {
	if t != nil && t.page != nil && t.page.SavePDFViewer() {
		return // the PDF viewer saves the PDF with its filled-in form (engine/pdfform.go)
	}
	if !b.canSavePage(t) {
		return
	}
	b.savePageAs(t)
}

// canViewSource reports whether "View page source" applies to URL s.
func canViewSource(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "file")
}

// viewSource opens view-source:<URL> of t in a new tab (Ctrl+U): the
// engine shows the source as escaped plain text, without scripts.
func (b *Browser) viewSource(t *tab) {
	if t == nil || !canViewSource(t.url) {
		return
	}
	u := "view-source:" + t.url
	var nt *tab
	if t.priv {
		b.withPrivateTab(func() { nt = b.newTab("") })
	} else {
		nt = b.newTab("")
	}
	if nt == nil {
		return
	}
	b.addrFocus = false
	b.setAddrOptimistic(nt, u)
	b.userAction(nt).Navigate(u)
}

// redoLabel is the Redo shortcut shown in menus.
func redoLabel() string {
	if runtime.GOOS == "darwin" {
		return accelLabel(true, "Z")
	}
	return accelLabel(false, "Y")
}
