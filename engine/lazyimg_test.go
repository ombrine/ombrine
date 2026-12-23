package engine

import (
	"runtime"
	"strings"
	"testing"
	"weak"

	"browser/dom"
)

// Started loading=lazy images that script inserts, renders and removes
// again must not stay reachable from the document (they used to be kept
// in a strong per-document set for its lifetime, external review
// 2026-12-23); never-inserted images (new Image()) neither.
func TestLazyImagesRemovedAreCollected(t *testing.T) {
	if raceSlowdown > 1 {
		t.Skip("GC reachability timing under the race detector")
	}
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0"><div id=box></div>`})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	const rounds, perRound = 8, 25
	var refs []weak.Pointer[dom.Node]
	for r := 0; r < rounds; r++ {
		// a new URL per round: once a round's loads complete, the image
		// is in the list of available images, and HTML's "update the
		// image data" uses an available image at once, before the lazy
		// loading check (deferLazyImage), so a reused URL would never be
		// deferred and started as a lazy image
		src := s.URL + "/img.png?lazy" + itoa(r)
		tp.do(func(d *Doc) {
			ds := d.ds
			box := ds.doc.GetElementByID("box")
			var imgs []*dom.Node
			for i := 0; i < perRound; i++ {
				img := ds.doc.CreateElement("img")
				img.SetAttribute("loading", "lazy")
				img.SetAttribute("width", "20")
				img.SetAttribute("height", "10")
				img.SetAttribute("src", src)
				box.AppendChild(img)
				imgs = append(imgs, img)
				// a never-inserted image with a request (tracking pixel)
				px := ds.doc.CreateElement("img")
				px.SetAttribute("src", src+"&px")
				ds.updateImage(px)
				refs = append(refs, weak.Make(img), weak.Make(px))
			}
			ds.layoutTree()
			ds.startNearLazyImages()
			for _, img := range imgs {
				if _, pending := ds.lazy.pending[img]; pending || !ds.lazyStarted(img) {
					t.Fatalf("round %d: near lazy image not started", r)
				}
				box.RemoveChild(img)
			}
			ds.layoutTree() // the new tree no longer holds the images
		})
		tp.idle() // their loads complete (imgEntry.nodes released)
	}
	tp.do(func(d *Doc) {
		// style's change log (style/changes.go) may hold removed elements
		// until its next unattributed change: start one so that only the
		// engine's own bookkeeping is measured
		d.ds.res.InvalidateStyles()
		d.ds.layoutTree()
		if n := len(d.ds.lazy.pending); n != 0 {
			t.Errorf("lazy pending set holds %d removed images", n)
		}
	})
	live := 0
	for try := 0; try < 5; try++ {
		runtime.GC()
		runtime.GC()
		live = 0
		for _, w := range refs {
			if w.Value() != nil {
				live++
			}
		}
		if live <= perRound*2 {
			break
		}
	}
	// at most the last round may still be referenced (caches of the
	// latest paint); without the fix every image stays alive
	if live > perRound*2 {
		t.Fatalf("%d of %d removed or never-inserted images still reachable after GC", live, len(refs))
	}
}

// A lazy image that started loading never defers again: removing it and
// inserting it far below the viewport neither refetches it nor waits.
func TestLazyImageReinsertedStaysStarted(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0"><div id=near></div><div style="height:9000px"></div><div id=far></div>`})
	tp := newTestPage(t, true)
	tp.load(s.URL + "/p")
	var img *dom.Node
	tp.do(func(d *Doc) {
		ds := d.ds
		img = ds.doc.CreateElement("img")
		img.SetAttribute("loading", "lazy")
		img.SetAttribute("src", s.URL+"/img.png?re")
		ds.doc.GetElementByID("near").AppendChild(img)
		ds.layoutTree()
		ds.startNearLazyImages()
		if !ds.lazyStarted(img) {
			t.Fatal("near lazy image not started")
		}
	})
	tp.idle()
	count := func() int {
		n := 0
		for _, r := range s.requests() {
			if strings.HasSuffix(r, "?re") {
				n++
			}
		}
		return n
	}
	if c := count(); c != 1 {
		t.Fatalf("lazy image fetched %d times, want 1", c)
	}
	tp.do(func(d *Doc) {
		ds := d.ds
		img.Parent.RemoveChild(img)
		ds.doc.GetElementByID("far").AppendChild(img)
		if _, pending := ds.lazy.pending[img]; pending {
			t.Error("started lazy image deferred again after reinsertion")
		}
		if u, ok := ds.imgCurrent(img); !ok || u == "" {
			t.Errorf("reinserted image lost its current request (%q, %v)", u, ok)
		}
	})
	tp.idle()
	if c := count(); c != 1 {
		t.Errorf("reinserted started lazy image fetched %d times, want 1", c)
	}
}
