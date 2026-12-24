package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/platform"
)

func readerPagesServer(t *testing.T) *httptest.Server {
	para := strings.Repeat("The committee met on Tuesday to discuss the proposal, which has been debated for months, and members agreed that further study was needed before any vote. ", 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/shop" {
			w.Write([]byte(`<title>Shop</title><ul><li><a href="/p">Product</a></li></ul>`))
			return
		}
		w.Write([]byte(`<!doctype html><html lang="en"><title>Council approves new park plan | Example News</title><meta name="author" content="Jane Doe">
<style>body{font-family:sans-serif;margin:0} nav{background:#c00;color:#fff;padding:12px} aside{float:right;width:200px;background:#eee}</style>
<nav><a href="/" style="color:#fff">Home</a> · World · Sport · Subscribe now!</nav><aside class="sidebar">Most read: other stories</aside>
<article><h1>Council approves new park plan</h1><p>` + para + `</p><h2>What happens next</h2><p>` + para + `</p>
<blockquote>We are delighted, said the mayor.</blockquote><ul><li>Trees: 120</li><li>Benches: 40</li></ul><p>` + para + `</p></article>
<div class="comments">Comments (42)</div>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestReaderButton(t *testing.T) {
	srv := readerPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/shop")
	h.waitFor("shop page", func(b *Browser) bool {
		t := b.cur()
		return t != nil && !t.loading && strings.HasSuffix(t.url, "/shop")
	})
	h.onUI(func(b *Browser) {
		if b.readerShown() {
			t.Error("reader button on a non-article")
		}
	})
	h.shot("reader-0-no-article.png")
	h.onUI(func(b *Browser) { b.cur().page.Navigate(srv.URL + "/article") })
	h.waitFor("reader button", func(b *Browser) bool { return b.readerShown() })
	time.Sleep(500 * time.Millisecond) // the page's first frame
	h.onUI(func(b *Browser) {
		found := false
		for _, it := range b.toolbarItems() {
			found = found || it == "reader"
		}
		if !found {
			t.Error("reader button not in the toolbar focus order")
		}
	})
	h.shot("reader-1-button.png")
	// click the button
	var x, y int
	h.onUI(func(b *Browser) {
		r := b.readerRect()
		x, y = int((r.Min.X+r.W()/2)*b.scale), int((r.Min.Y+r.H()/2)*b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	h.waitFor("reader view", func(b *Browser) bool { t := b.cur(); return b.readerState().Active && !t.loading })
	time.Sleep(500 * time.Millisecond)
	h.shot("reader-2-active.png")
	h.onUI(func(b *Browser) { b.cur().page.SetPrefersDark(true) })
	time.Sleep(500 * time.Millisecond)
	h.shot("reader-3-dark.png")
	// the page's own toolbar: sepia, larger text
	for _, act := range []string{"theme-sepia", "larger", "larger"} {
		var px, py int
		var pg *engine.Page
		var ch int
		h.onUI(func(b *Browser) { pg, ch = b.cur().page, b.ch })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pg.Do(ctx, func(d *engine.Doc) {
			d.Document().Walk(func(n *dom.Node) bool {
				if n.IsHTMLElement("button") && n.GetAttr("data-rdr") == act {
					if bb, ok := d.Layout().BorderBox(n); ok {
						px, py = int(bb.Min.X+bb.W()/2), int(bb.Min.Y+bb.H()/2)
					}
				}
				return true
			})
		})
		cancel()
		h.win.Inject(platform.MouseEvent{X: px, Y: py + ch, Kind: platform.MouseMove})
		h.win.Inject(platform.MouseEvent{X: px, Y: py + ch, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		h.win.Inject(platform.MouseEvent{X: px, Y: py + ch, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		time.Sleep(300 * time.Millisecond)
	}
	h.shot("reader-4-sepia-larger.png")
	// F9 leaves
	h.key("F9", 0)
	h.waitFor("original page", func(b *Browser) bool { t := b.cur(); return !b.readerState().Active && b.readerShown() && !t.loading })
}
