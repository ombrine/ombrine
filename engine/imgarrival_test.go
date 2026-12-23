package engine

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/layout"
)

// TestImageArrivalIncremental: images arriving one by one lay out
// incrementally (the previous tree is reused, the <img> boxes whose image
// changed are rebuilt), and every resulting tree paints like a layout
// from scratch; frames match full paints.
func TestImageArrivalIncremental(t *testing.T) {
	sizes := map[string][2]int{}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>body{margin:0;font:14px sans-serif}.f{display:flex;flex-wrap:wrap;gap:4px}
.c{border:1px solid #ccc;padding:3px}.bg{width:50px;height:20px;background:url(/i/bg.png)}ul.m{list-style-image:url(/i/m.png)}</style>
<div class=f>`)
	var paths []string
	for i := 0; i < 14; i++ {
		p := fmt.Sprintf("/i/%d.png", i)
		paths = append(paths, p)
		sizes[p] = [2]int{10 + i*3, 8 + (i%4)*5}
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, `<div class=c><img src=%s> caption %d</div>`, p, i) // intrinsic size
		case 1:
			fmt.Fprintf(&b, `<div class=c><img src=%s width=30 height=20> fixed %d</div>`, p, i) // size from attributes
		case 2:
			fmt.Fprintf(&b, `<div class=c><img src=%s style="width:40px"> ratio %d</div>`, p, i)
		default:
			fmt.Fprintf(&b, `<div class=c><span>inline <img src=%s alt="alt text %d"> text</span></div>`, p, i)
		}
	}
	b.WriteString(`</div><div class=bg></div><ul class=m><li>marker</li></ul><p>after</p>`)
	for _, p := range []string{"/i/bg.png", "/i/m.png"} {
		paths = append(paths, p)
		sizes[p] = [2]int{12, 12}
	}
	release := map[string]chan struct{}{}
	for _, p := range paths {
		release[p] = make(chan struct{})
	}
	var mu sync.Mutex
	requested := map[string]bool{} // (at most a few requests per host are in flight)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ch, ok := release[r.URL.Path]
		mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(b.String()))
			return
		}
		mu.Lock()
		requested[r.URL.Path] = true
		mu.Unlock()
		<-ch
		sz := sizes[r.URL.Path]
		img := image.NewRGBA(image.Rect(0, 0, sz[0], sz[1]))
		for i := range img.Pix {
			img.Pix[i] = byte(i * 7)
		}
		img.Set(0, 0, color.RGBA{255, 0, 0, 255})
		var buf bytes.Buffer
		png.Encode(&buf, img)
		w.Header().Set("Content-Type", "image/png")
		w.Write(buf.Bytes())
	}))
	t.Cleanup(s.Close)
	defer func() {
		for _, ch := range release {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}()
	tp := newTestPage(t, false)
	tp.Navigate(s.URL + "/")
	tp.waitFor("parsed", func(d *Doc) bool { return d.ds.parseDone && len(d.ds.images) >= len(paths)-1 })
	carried := 0
	order := []int{3, 0, 15, 1, 7, 14, 2, 5, 4, 6, 9, 8, 10, 11, 12, 13}
	done := map[int]bool{}
	for len(done) < len(order) {
		k := -1
		for k < 0 {
			mu.Lock()
			for _, o := range order {
				if !done[o] && requested[paths[o]] {
					k = o
					break
				}
			}
			mu.Unlock()
			if k < 0 {
				time.Sleep(5 * time.Millisecond)
			}
		}
		done[k] = true
		p := paths[k]
		close(release[p])
		tp.waitFor(p, func(d *Doc) bool {
			e := d.ds.images[s.URL+p]
			return e != nil && e.state != imgLoading
		})
		tp.do(func(d *Doc) {
			ds := d.ds
			tileStep(t, d, "after "+p, false)
			tree := ds.layoutTree()
			c, _, _ := tree.ReuseStats()
			carried += c
			fresh := layout.Relayout(nil, ds.doc, ds.res, provider{ds}, ds.viewport())
			a := image.NewRGBA(p0(ds))
			f := image.NewRGBA(p0(ds))
			ds.paintInto(a, tree, ds.scrollX, ds.scrollY, false)
			ds.paintInto(f, fresh, ds.scrollX, ds.scrollY, false)
			if n, at := pixelDiff(a, f); n > 0 {
				t.Errorf("after %s: incremental layout differs from a fresh one in %d pixels, first at %v", p, n, at)
			}
			w1, h1 := tree.DocumentSize()
			w2, h2 := fresh.DocumentSize()
			if w1 != w2 || h1 != h2 {
				t.Errorf("after %s: document size %vx%v, fresh %vx%v", p, w1, h1, w2, h2)
			}
		})
	}
	if carried == 0 {
		t.Error("image arrivals never reused the previous tree")
	}
}

func p0(ds *docState) image.Rectangle { return image.Rect(0, 0, ds.p.devW, ds.p.devH) }
