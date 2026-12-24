package engine

import (
	"testing"
)

// ElementImageLoading (layout.ElementImageLoadingProvider): an <img>
// whose request is in flight or whose lazy load is deferred is loading
// (layout gives it no room and hides its alt text, as Chromium does);
// loaded, failed and source-less images are not.
func TestElementImageLoading(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0">
<img id=ok src="/img.png" alt=ok><img id=bad src="/nope.png" alt=bad><img id=nosrc alt=none>
<div style="height:30000px"></div><img id=lazy loading=lazy src="/img.png?lazy" alt=lazy>`,
		"/slow.png": "delay:300ms\nnot an image",
	})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	loading := func(d *Doc, id string) bool {
		n := d.ds.doc.GetElementByID(id)
		if n == nil {
			t.Fatalf("no #%s", id)
		}
		provider{d.ds}.ElementImage(n)
		return provider{d.ds}.ElementImageLoading(n)
	}
	tp.do(func(d *Doc) {
		d.ds.layoutTree()
		for id, want := range map[string]bool{"ok": false, "bad": false, "nosrc": false, "lazy": true} {
			if got := loading(d, id); got != want {
				t.Errorf("#%s loading = %v, want %v", id, got, want)
			}
		}
		d.ds.doc.GetElementByID("bad").SetAttribute("src", s.URL+"/slow.png")
		if !loading(d, "bad") {
			t.Errorf("img with an in-flight request: loading = false, want true")
		}
	})
	tp.idle()
	tp.do(func(d *Doc) {
		if loading(d, "bad") {
			t.Errorf("img whose request failed: loading = true, want false")
		}
	})
}
