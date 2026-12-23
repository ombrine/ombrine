package text

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// TestShapeCacheReleasesDocumentFonts: with font-family: Go, <web font>
// and a character only the web font has, the cached glyph's face is the
// document's web face, which owns the font file. The process-wide shape
// cache used to keep it (and the document database) alive after the
// document was gone; document matches now use a cache attached to the
// document database.
func TestShapeCacheReleasesDocumentFonts(t *testing.T) {
	const icon = "\uE88A" // in wficons.ttf, not in Go
	root := testRoot()
	font := webTestFont(t, "wficons.ttf")
	var collected atomic.Int32
	const docs = 4
	for i := 0; i < docs; i++ {
		db := root.NewDocumentDB()
		if _, err := db.AddWebFont("Icons", append([]byte(nil), font...), WebFontDescriptor{}); err != nil {
			t.Fatal(err)
		}
		mf := db.Match([]string{"Go", "Icons"}, 400, StyleNormal, 100)
		if _, ok := shapeCacheKey(mf.(*MatchedFace), 16, icon, ShapeOptions{}); !ok {
			t.Fatal("run not cacheable")
		}
		for j := 0; j < 2; j++ {
			gs := Shape(mf, 16, icon, ShapeOptions{})
			if len(gs) == 0 || baseFace(gs[0].Face).Family() == "Go" {
				t.Fatalf("not shaped with the web face: %+v", gs)
			}
			if j == 0 {
				// the web face (it owns the font data)
				sf, ok := baseFace(gs[0].Face).(*sfntFace)
				if !ok {
					t.Fatalf("web face is a %T", baseFace(gs[0].Face))
				}
				runtime.AddCleanup(sf, func(*atomic.Int32) { collected.Add(1) }, &collected)
			}
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for collected.Load() < docs && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := collected.Load(); n < docs {
		t.Fatalf("%d of %d web faces of dropped documents collected", n, docs)
	}
}

// TestShapeCachePerDocument: documents do not share shape results (a hit
// is a timing signal of what another document laid out), and a result
// does not outlive the load of a web family later in the fallback list.
func TestShapeCachePerDocument(t *testing.T) {
	root := testRoot()
	a, b := root.NewDocumentDB(), root.NewDocumentDB()
	ma := a.Match([]string{"Go"}, 400, StyleNormal, 100).(*MatchedFace)
	mb := b.Match([]string{"Go"}, 400, StyleNormal, 100).(*MatchedFace)
	Shape(ma, 16, "a secret run of text", ShapeOptions{})
	kb, ok := shapeCacheKey(mb, 16, "a secret run of text", ShapeOptions{})
	if !ok {
		t.Fatal("run not cacheable")
	}
	if shapeCacheFor(ma) == shapeCacheFor(mb) {
		t.Fatal("two documents share a shape cache")
	}
	if _, hit := shapeCacheFor(mb).get(kb); hit {
		t.Fatal("document b hits the result document a shaped")
	}

	const icon = "\uE88A"
	wf, err := a.AddPendingWebFont("Icons", WebFontDescriptor{}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	mf := a.Match([]string{"Go", "Icons"}, 400, StyleNormal, 100)
	Shape(mf, 20, icon, ShapeOptions{})
	if err := wf.SetData(webTestFont(t, "wficons.ttf")); err != nil {
		t.Fatal(err)
	}
	after := Shape(mf, 20, icon, ShapeOptions{})
	if len(after) == 0 || baseFace(after[0].Face).Family() == "Go" {
		t.Fatalf("after the web font loaded: %+v (stale cached result)", after)
	}
}

// TestShapeCacheProcessBudget: the caches of all documents together stay
// within shapeCacheProcBudget.
func TestShapeCacheProcessBudget(t *testing.T) {
	old := shapeCacheProcBudget
	defer func() { shapeCacheProcBudget = old }()
	FlushShapeCache()
	base := shapeCaches.bytes.Load()
	shapeCacheProcBudget = base + 64<<10
	root := testRoot()
	var keep []*FontDB
	text := []byte("run 0000 of some text")
	for d := 0; d < 8; d++ {
		db := root.NewDocumentDB()
		keep = append(keep, db)
		mf := db.Match([]string{"Go"}, 400, StyleNormal, 100)
		for i := 0; i < 300; i++ {
			text[4], text[5], text[6], text[7] = byte('0'+d), byte('0'+i/100), byte('0'+i/10%10), byte('0'+i%10)
			Shape(mf, 16, string(text), ShapeOptions{})
			if got := shapeCaches.bytes.Load(); got > shapeCacheProcBudget {
				t.Fatalf("doc %d run %d: shape caches hold %d bytes, budget %d", d, i, got, shapeCacheProcBudget)
			}
		}
	}
	runtime.KeepAlive(keep)
}
