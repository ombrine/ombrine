package engine

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"browser/dom"
	"browser/webapi"
)

// pngString returns a w×h opaque PNG as a string (newServer pages).
func pngString(t *testing.T, w, h int) string {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range m.Pix {
		m.Pix[i] = 0xff
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// An <img> whose source changes keeps showing its old image while the new
// request loads (Chromium's ImageLoader keeps the complete image in the
// layout object until the new one is complete), then shows the new image,
// or the broken image when the request fails. Removing the element, or a
// source that selects nothing, drops the held image; an element that showed
// nothing has nothing to hold; a second change before the first completed
// keeps holding the image that was shown.
func TestImageSourceChangeKeepsOldImage(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0">
<img id=a src="/img.png?a" alt=a><img id=b src="/img.png?b" alt=b><img id=c src="/img.png?c" alt=c>
<img id=d src="/img.png?d" alt=d><img id=e src="/img.png?e" alt=e>`,
		"/slow1.png": "delay:400ms\n" + pngString(t, 30, 15),
		"/slow2.png": "delay:400ms\n" + pngString(t, 40, 20),
		"/slow3.png": "delay:400ms\n" + pngString(t, 50, 25),
		"/slowbad":   "delay:300ms\nnot an image",
		"/slowfirst": "delay:300ms\n" + pngString(t, 60, 30),
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	el := func(d *Doc, id string) *dom.Node {
		n := d.ds.doc.GetElementByID(id)
		if n == nil {
			t.Fatalf("no #%s", id)
		}
		return n
	}
	width := func(d *Doc, id string) int {
		img, _, _ := provider{d.ds}.ElementImage(el(d, id))
		if img == nil {
			return 0
		}
		return img.Bounds().Dx()
	}
	var removed *dom.Node
	tp.do(func(d *Doc) {
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			if w := width(d, id); w != 20 {
				t.Fatalf("#%s before the change: width %d, want 20", id, w)
			}
		}
		el(d, "a").SetAttribute("src", s.URL+"/slow1.png")
		el(d, "b").SetAttribute("src", s.URL+"/slowbad")
		el(d, "c").SetAttribute("src", s.URL+"/slow2.png")
		el(d, "c").SetAttribute("src", s.URL+"/slow3.png") // before slow2 completed
		removed = el(d, "d")
		removed.SetAttribute("src", s.URL+"/slow1.png?d")
		if h := d.ds.imgHeld(removed); h == "" {
			t.Errorf("#d while connected and loading holds nothing, want its old image")
		}
		removed.Remove()
		if h := d.ds.imgHeld(removed); h != "" {
			t.Errorf("#d removed still holds %q", h)
		}
		el(d, "e").RemoveAttribute("src")
		for id, want := range map[string]int{"a": 20, "b": 20, "c": 20} {
			if w := width(d, id); w != want {
				t.Errorf("#%s while the new source loads: width %d, want %d (the old image)", id, w, want)
			}
		}
		if w := width(d, "e"); w != 0 {
			t.Errorf("#e without a source: width %d, want nothing shown", w)
		}
		if h := d.ds.imgHeld(el(d, "e")); h != "" {
			t.Errorf("#e without a source still holds %q", h)
		}
		// script sees the new request at once, as in Chromium
		r := d.ds.doc.GetElementByID("a")
		if cur, _ := d.ds.imgCurrent(r); cur != imageKey(s.URL+"/slow1.png", webapi.CORSNone) {
			t.Errorf("#a current request %q, want the new source", cur)
		}
	})
	tp.idle()
	tp.do(func(d *Doc) {
		for id, want := range map[string]int{"a": 30, "b": 0, "c": 50} {
			if w := width(d, id); w != want {
				t.Errorf("#%s after the new request completed: width %d, want %d", id, w, want)
			}
			if h := d.ds.imgHeld(el(d, id)); h != "" {
				t.Errorf("#%s still holds %q after completion", id, h)
			}
		}
		if (provider{d.ds}).ElementImageLoading(el(d, "b")) {
			t.Errorf("#b whose new request failed: loading, want broken")
		}
	})
	// an element created with a slow source shows nothing until it loads
	tp.do(func(d *Doc) {
		n := d.ds.doc.CreateElement("img")
		n.SetAttribute("id", "f")
		n.SetAttribute("src", s.URL+"/slowfirst")
		d.ds.doc.Body().AppendChild(n)
		if w := width(d, "f"); w != 0 {
			t.Errorf("#f (nothing shown before) while loading: width %d, want 0", w)
		}
		if h := d.ds.imgHeld(n); h != "" {
			t.Errorf("#f holds %q, want nothing", h)
		}
	})
	tp.idle()
	tp.do(func(d *Doc) {
		if w := width(d, "f"); w != 60 {
			t.Errorf("#f after load: width %d, want 60", w)
		}
	})
}
