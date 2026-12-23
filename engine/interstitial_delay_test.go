package engine

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/platform"
)

// waitInputDelay waits until the current (interstitial) document has
// been shown for longer than interstitialInputDelay, as a user would
// before clicking its button.
func waitInputDelay(t *testing.T, tp *testPage) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var shown time.Time
		tp.do(func(d *Doc) { shown = d.ds.shownAt })
		if !shown.IsZero() && time.Since(shown) > interstitialInputDelay+20*time.Millisecond {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("interstitial never shown")
}

// The block page ignores a click that comes right after it appears: the
// second click of a double click on the page that navigated to a
// blocked URL does not land on "Proceed anyway"; a later click does
// (fable-sec2 IP-1).
func TestBlockPageDoubleClickIgnored(t *testing.T) {
	tp, _ := cbTestPage(t, "||127.0.0.1^$document\n", nil)
	pages := map[string]string{"/malware": `<!doctype html><title>MALWARE</title><body><p id=real>blocked site content</p>`}
	s := newServer(t, pages)
	blocked := s.URL
	allowed := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	pages["/lure"] = `<!doctype html><title>lure</title><body style="margin:0"><div id=l style="position:fixed;inset:0">Double-click to play</div>
<script>document.getElementById("l").addEventListener("mousedown", function(){ location.href = "` + blocked + `/malware" })</script>`
	hits := func() int {
		n := 0
		for _, r := range s.requests() {
			if strings.Contains(r, "/malware") {
				n++
			}
		}
		return n
	}
	// where "Proceed anyway" is: fixed layout, an attacker knows it
	tp.load(blocked + "/malware")
	var x, y int
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if cl, _ := e.GetAttribute("class"); e.Type == dom.ElementNode && cl == "btn" {
				if bb, ok := d.Layout().BorderBox(e); ok {
					x, y = int(bb.Min.X+bb.W()/2), int(bb.Min.Y+bb.H()/2)
				}
			}
			return true
		})
	})
	if x == 0 || hits() != 0 {
		t.Fatalf("no block page (hits %d): %q", hits(), docText(tp))
	}
	click := func() {
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	title := func() string {
		var ti string
		tp.do(func(d *Doc) { ti = d.Document().Title() })
		return ti
	}
	for _, gap := range []time.Duration{40 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond} {
		tp.load(allowed + "/lure")
		click() // first click: reaches the lure, which navigates to the blocked URL
		deadline := time.Now().Add(3 * time.Second)
		for title() != "Page blocked" && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(gap)
		click() // second click on "Proceed anyway"
		time.Sleep(300 * time.Millisecond)
		tp.idle()
		if ti := title(); ti != "Page blocked" || hits() != 0 {
			t.Fatalf("gap %v: double click went through the block page: title %q, blocked host requested %d times", gap, ti, hits())
		}
	}
	// a deliberate click after the delay proceeds (the token survived)
	waitInputDelay(t, tp)
	click()
	deadline := time.Now().Add(3 * time.Second)
	for title() != "MALWARE" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if title() != "MALWARE" || hits() != 1 {
		t.Fatalf("click after the delay: title %q, hits %d", title(), hits())
	}
}
