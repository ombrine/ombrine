package text

import (
	"sync/atomic"
	"testing"

	"golang.org/x/image/font/gofont/gomono"
)

func TestMatchLoadedSkipsUnloadedAndBlockPeriod(t *testing.T) {
	root := NewFontDB()
	root.SetSystemFontDirs(nil)
	doc := root.NewDocumentDB()

	var need atomic.Int32
	wf, err := doc.AddPendingWebFont("PendingFace", WebFontDescriptor{
		Block: true,
	}, func() { need.Add(1) })
	if err != nil {
		t.Fatal(err)
	}

	// Unloaded: MatchLoaded must not request load and must not return invisible glyphs.
	f := doc.MatchLoaded([]string{"PendingFace", "Go"}, 400, StyleNormal, 100)
	gs := Shape(f, 16, "Hello", ShapeOptions{})
	if need.Load() != 0 {
		t.Errorf("MatchLoaded requested load %d times, want 0", need.Load())
	}
	if len(gs) == 0 {
		t.Fatal("no glyphs shaped")
	}
	for i, g := range gs {
		if IsInvisible(g.Face) {
			t.Errorf("glyph %d is invisible for unloaded face", i)
		}
	}

	// Loading in block period: MatchLoaded still returns visible fallback.
	wf.MarkLoading()
	f2 := doc.MatchLoaded([]string{"PendingFace", "Go"}, 400, StyleNormal, 100)
	gs2 := Shape(f2, 16, "Hello", ShapeOptions{})
	for i, g := range gs2 {
		if IsInvisible(g.Face) {
			t.Errorf("glyph %d is invisible during block period", i)
		}
	}

	// Once loaded, MatchLoaded uses the web face.
	if err := wf.SetData(gomono.TTF); err != nil {
		t.Fatal(err)
	}
	f3 := doc.MatchLoaded([]string{"PendingFace", "Go"}, 400, StyleNormal, 100)
	gs3 := Shape(f3, 16, "Hello", ShapeOptions{})
	if len(gs3) == 0 || baseFace(gs3[0].Face).Family() != "PendingFace" {
		t.Errorf("loaded web font not used: got family %q", baseFace(gs3[0].Face).Family())
	}
}
