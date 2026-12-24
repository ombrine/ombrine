package svg

import (
	"image"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/css"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

// The cross-render style cache of a resolver goes when the resolver is
// collected, not when four later documents have painted SVG: it kept the
// computed styles (and through them the ancestors' styles) of the last
// documents of a browsing session after every tab was closed.
func TestSharedStylesGoWithTheirResolver(t *testing.T) {
	render := func() *style.Resolver {
		doc, err := html.Parse(strings.NewReader(`<!DOCTYPE html><style>.a{fill:rgb(0,0,255)}</style><body>
			<svg id=s width=20 height=10><rect class=a width=10 height=10 /><circle r=3 /></svg>`), html.ParseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		rs := style.NewResolver(doc)
		rs.SetMedia(css.MediaEnv{Width: 1024, Height: 768, DPR: 1})
		img := image.NewRGBA(image.Rect(0, 0, 20, 10))
		Render(gfx.NewCanvas(img), doc.GetElementByID("s"), rs, nil, geom.RectXYWH(0, 0, 20, 10))
		return rs
	}
	held := func() (n, styles int) {
		c := &sharedStyleCache
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, e := range c.ents {
			if e.ss != nil {
				n++
				e.ss.mu.Lock()
				styles += len(e.ss.m)
				e.ss.mu.Unlock()
			}
		}
		return
	}
	alive := []*style.Resolver{render(), render()}
	if n, styles := held(); n < 2 || styles == 0 {
		t.Fatalf("%d entries with %d styles after two renders, want 2 with styles: the test checks nothing", n, styles)
	}
	runtime.KeepAlive(alive)
	alive = nil
	deadline := time.Now().Add(10 * time.Second)
	for {
		runtime.GC()
		time.Sleep(10 * time.Millisecond) // cleanups run on their own goroutine
		n, styles := held()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d cache entries with %d styles are still held after their documents and resolvers were collected", n, styles)
		}
	}
}
