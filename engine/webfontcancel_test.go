package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A web font decode stops when its document's context is cancelled (the
// document closed or navigated away): the WOFF conversion polls the
// context, so the worker and its fontDecodeSem slot are released promptly
// and the decoded size reserved up front is returned (G1 of the
// 2026-12-24 fuzz-gap static review).
func TestWebFontDecodeCancelledWithDocument(t *testing.T) {
	woff := bigWOFF(fontFile(t, "wficons.ttf"), 24<<20, 0)
	ctx, cancel := context.WithCancel(context.Background())
	ds := &docState{p: &Page{}, ctx: ctx}

	// Sanity: with a live context the same data decodes.
	raw, err := decodeFontBudgeted(ds, woff, false)
	if err != nil {
		t.Fatalf("live document: %v", err)
	}
	ds.releaseFontBytes(int64(len(raw)))

	cancel()
	start := time.Now()
	raw, err = decodeFontBudgeted(ds, woff, false)
	if !errors.Is(err, context.Canceled) || raw != nil {
		t.Fatalf("closed document: raw %d bytes, err = %v; want context.Canceled", len(raw), err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("cancelled decode took %v", d)
	}
	if n := ds.mem.font.bytes; n != 0 {
		t.Errorf("document still holds %d font bytes", n)
	}
	if n := ds.p.mem.fontBytes.Load(); n != 0 {
		t.Errorf("page still holds %d font bytes", n)
	}
}
