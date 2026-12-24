package contentblock

import (
	"context"
	"net/url"
	"runtime"
	"testing"
	"time"
	"weak"

	"browser/netload"
)

// What the service keeps of a closed tab: a listener is removed by its
// cancel, and a closed Page (still found by PageByID for the request
// log) references nothing of its document. Both used to keep the engine
// page of every closed tab alive: the listener until the next engine
// change, the Page's callbacks until 64 newer pages were made.
func TestClosedPageHoldsNoCallbacks(t *testing.T) {
	s := New(Options{Rules: "||ads.test^\n"})
	// (a pointer and more than 16 bytes: the allocator packs smaller
	// pointer-free objects together, and a weak pointer to one of them
	// stays set for as long as its neighbours live)
	type doc struct {
		self             *doc
		blocked, scripts int
		pad              [40]byte
	}
	d := &doc{}
	d.self = d
	wd := weak.Make(d)

	calls := 0
	cancel := s.OnEngineChange(func() bool { calls++; return true })
	cancel2 := s.OnEngineChange(func() bool { _ = d; return true })
	if n := s.Listeners(); n != 2 {
		t.Fatalf("listeners = %d, want 2", n)
	}
	cancel2()
	cancel2() // idempotent
	if n := s.Listeners(); n != 1 {
		t.Fatalf("listeners after cancel = %d, want 1", n)
	}
	if err := s.SetUserStyle("https://www.example.com/", "body{color:red}"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("the remaining listener was called %d times, want 1", calls)
	}
	cancel()
	if n := s.Listeners(); n != 0 {
		t.Fatalf("listeners after both cancels = %d, want 0", n)
	}

	top, _ := url.Parse("https://site.test/")
	ad, _ := url.Parse("https://ads.test/x.png")
	pg := s.NewPage(top, func() { d.blocked++ })
	pg.LimitScripts(func(u *url.URL) bool { return u.Host == "site.test" }, func(*url.URL) { d.scripts++ })
	req := &netload.Request{URL: ad, Dest: netload.DestImage, Initiator: top, TopLevel: top}
	ctx := WithPage(context.Background(), pg)
	if !s.Block(ctx, req, ad, netload.BlockFetch) || d.blocked != 1 {
		t.Fatalf("open page: blocked callback ran %d times, want 1", d.blocked)
	}
	third, _ := url.Parse("https://cdn.test/lib.js")
	if !pg.scriptRefused(third, third.String(), true) || d.scripts != 1 {
		t.Fatalf("open page: script limit callback ran %d times, want 1", d.scripts)
	}

	pg.Close()
	pg.Close() // idempotent
	if s.PageByID(pg.ID()) != pg {
		t.Error("the closed page's request log is no longer found")
	}
	if entries, total := pg.Log(); total == 0 || len(entries) == 0 {
		t.Error("the closed page lost its request log")
	}
	// still blocking and still refusing scripts, without the callbacks
	if !s.Block(ctx, req, ad, netload.BlockFetch) || d.blocked != 1 {
		t.Errorf("closed page: block callback ran (%d calls), or the request was let through", d.blocked)
	}
	if !pg.scriptRefused(third, third.String(), false) || d.scripts != 1 {
		t.Errorf("closed page: script callback ran (%d calls), or the script was let through", d.scripts)
	}
	own, _ := url.Parse("https://site.test/app.js")
	if pg.scriptRefused(own, own.String(), false) {
		t.Error("closed page: a first-party script was refused")
	}

	// nothing the service holds references the document any more
	d = nil
	deadline := time.Now().Add(10 * time.Second)
	for wd.Value() != nil && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if wd.Value() != nil {
		t.Error("the service still references the closed page's document through a callback")
	}
	runtime.KeepAlive(s)
	runtime.KeepAlive(pg)
}
