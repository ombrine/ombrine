package ui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
)

// Permission prompt, screen picker and capture indicators (PERM-UI).

type decisionRec struct {
	mu sync.Mutex
	d  []engine.PermissionDecision
}

func (r *decisionRec) decide(d engine.PermissionDecision) {
	r.mu.Lock()
	r.d = append(r.d, d)
	r.mu.Unlock()
}

func (r *decisionRec) get() []engine.PermissionDecision {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]engine.PermissionDecision(nil), r.d...)
}

func camMicRequest(cancel chan struct{}) engine.PermissionRequest {
	return engine.PermissionRequest{
		ID: 1, Origin: "https://xn--bcher-kva.example", TopOrigin: "https://xn--bcher-kva.example",
		Camera: true, Microphone: true, CanRemember: true,
		Cameras:     []engine.DeviceChoice{{Token: "c0", Label: "USB cam"}, {Token: "c1", Label: "Built-in \u202ecam", Default: true}},
		Microphones: []engine.DeviceChoice{{Token: "m0", Label: "Mic", Default: true}},
		Cancel:      cancel,
	}
}

func (h *bh) permBubble() *permBubble {
	var bb *permBubble
	h.call(func() { h.b.permSync(); bb = h.b.perm.bubble })
	return bb
}

func (h *bh) agePerm() {
	h.call(func() {
		if bb := h.b.perm.bubble; bb != nil {
			bb.shown = bb.shown.Add(-permInputDelay)
		}
		if pk := h.b.perm.picker; pk != nil {
			pk.shown = pk.shown.Add(-permInputDelay)
		}
	})
}

// clickChrome clicks at chrome point pt.
func (h *bh) clickChrome(pt geom.Point) {
	var s float64
	h.call(func() { s = h.b.scale })
	h.clickAt(int(pt.X*s), int(pt.Y*s))
}

func centre(r geom.Rect) geom.Point { return geom.Pt(r.Min.X+r.W()/2, r.Min.Y+r.H()/2) }

func TestPermOriginText(t *testing.T) {
	cases := map[string]string{
		"https://xn--bcher-kva.example": "xn--bcher-kva.example",
		"http://a.test:8080":            "http://a.test:8080",
		"https://a.test":                "a.test",
		"https://b\u202ead.test":        "b%E2%80%AEad.test",
	}
	for in, want := range cases {
		if got := permOriginText(in); got != want {
			t.Errorf("permOriginText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := safeLabel("Cam\u202e era\x00\n", 80); got != "Cam era" {
		t.Errorf("safeLabel = %q", got)
	}
	if got := safeLabel(strings.Repeat("x", 100), 10); got != strings.Repeat("x", 10)+"…" {
		t.Errorf("safeLabel clip = %q", got)
	}
}

func TestPermBubbleDecide(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var rec decisionRec
	h.call(func() { h.b.permGotRequest(h.b.cur(), camMicRequest(nil), rec.decide) })
	bb := h.permBubble()
	if bb == nil {
		t.Fatal("no bubble")
	}
	// the line shows the punycode host, cut on the left only when too long
	h.call(func() {
		if got := permOriginLine(h.b.painter(nil), bb.pp.req.TopOrigin, 1000, " wants to"); got != "xn--bcher-kva.example wants to" {
			t.Errorf("origin line %q", got)
		}
		if got := permOriginLine(h.b.painter(nil), "https://accounts.example.com.evil.test", 120, ""); !strings.HasSuffix(got, "evil.test") || !strings.HasPrefix(got, "…") {
			t.Errorf("long origin line %q", got)
		}
	})
	var once geom.Rect
	h.call(func() { _, once, _ = bb.buttonRects() })
	// within the input delay: ignored (the delay is held open for the
	// click, which a loaded machine could otherwise deliver after it)
	delay := permInputDelay
	h.call(func() { permInputDelay = time.Hour })
	h.clickChrome(centre(once))
	h.call(func() { permInputDelay = delay })
	if d := rec.get(); len(d) != 0 {
		t.Fatalf("early click decided: %+v", d)
	}
	// keys while the bubble is not focused go to the page
	h.agePerm()
	h.key("Enter", "", 0)
	h.key(" ", " ", 0)
	if d := rec.get(); len(d) != 0 || h.permBubble() == nil {
		t.Fatalf("unfocused keys decided: %+v", d)
	}
	h.clickChrome(centre(once))
	d := rec.get()
	if len(d) != 1 || !d[0].Allow || d[0].Remember || d[0].Camera != "c1" || d[0].Microphone != "m0" {
		t.Fatalf("decision %+v", d)
	}
	if h.permBubble() != nil {
		t.Fatal("bubble still shown")
	}
}

func TestPermBubbleKeys(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var rec decisionRec
	r := camMicRequest(nil)
	r.Origin = "https://frame.test"
	h.call(func() { h.b.permGotRequest(h.b.cur(), r, rec.decide) })
	bb := h.permBubble()
	if bb == nil {
		t.Fatal("no bubble")
	}
	var plain permBubble
	h.call(func() {
		plain = permBubble{pp: &permPending{req: camMicRequest(nil)}, rect: bb.rect}
		if bb.rowsTop() != plain.rowsTop()+20 {
			t.Errorf("embedded-origin line missing: %v vs %v", bb.rowsTop(), plain.rowsTop())
		}
	})
	h.agePerm()
	// focus by clicking an empty part of the bubble, then Enter presses
	// the default (Block), never Allow
	h.clickChrome(geom.Pt(bb.rect.Min.X+20, bb.rect.Min.Y+12))
	h.key("Enter", "", 0)
	d := rec.get()
	if len(d) != 1 || d[0].Allow || d[0].Dismissed || !d[0].Remember {
		t.Fatalf("Enter decision %+v", d)
	}
	// Escape dismisses
	var rec2 decisionRec
	h.call(func() { h.b.permGotRequest(h.b.cur(), camMicRequest(nil), rec2.decide) })
	bb = h.permBubble()
	h.agePerm()
	h.clickChrome(geom.Pt(bb.rect.Min.X+20, bb.rect.Min.Y+12))
	h.key("Escape", "", 0)
	if d := rec2.get(); len(d) != 1 || !d[0].Dismissed || d[0].Allow {
		t.Fatalf("Escape decision %+v", d)
	}
}

func TestPermBackgroundTabAndCancel(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var first *tab
	h.call(func() { first = h.b.cur(); h.b.newTab("about:blank") })
	var rec decisionRec
	h.call(func() { h.b.permGotRequest(first, camMicRequest(nil), rec.decide) })
	if h.permBubble() != nil {
		t.Fatal("prompt of a background tab shown")
	}
	h.call(func() { h.b.switchTab(h.b.tabIndex(first)) })
	if bb := h.permBubble(); bb == nil || bb.tab != first {
		t.Fatal("prompt not shown when its tab was selected")
	}
	// withdrawn by the engine
	cancel := make(chan struct{})
	var rec2 decisionRec
	h.call(func() {
		h.b.perm.bubble.pp.finish(engine.PermissionDecision{})
		h.b.perm.bubble = nil
		h.b.permGotRequest(first, camMicRequest(cancel), rec2.decide)
	})
	if h.permBubble() == nil {
		t.Fatal("second prompt not shown")
	}
	close(cancel)
	h.call(func() { h.b.permTick() })
	if h.permBubble() != nil {
		t.Fatal("cancelled prompt still shown")
	}
	if d := rec2.get(); len(d) != 0 {
		t.Fatalf("cancelled prompt decided %+v", d)
	}
}

func TestScreenPicker(t *testing.T) {
	h := startBrowse(t, Config{Home: "about:blank"})
	var rec decisionRec
	req := engine.PermissionRequest{ID: 2, Origin: "https://meet.test", TopOrigin: "https://meet.test", Display: true, DisplayAudio: true,
		Displays: []engine.DisplayChoice{{Token: "tab", Kind: "browser", Title: "Meeting"}, {Token: "scr", Kind: "monitor", Title: "Screen 1"}}}
	h.call(func() { h.b.permGotRequest(h.b.cur(), req, rec.decide) })
	var pk *screenPicker
	h.call(func() { h.b.permSync(); pk = h.b.perm.picker })
	if pk == nil || len(pk.choices) != 2 || pk.choices[0].kind != "browser" {
		t.Fatalf("picker %+v", pk)
	}
	h.agePerm()
	var share, audio, tile1 geom.Rect
	h.call(func() {
		_, share = pk.buttons()
		audio = pk.audioRect()
		tile1, _ = pk.tileRect(1)
	})
	h.clickChrome(centre(share)) // nothing selected: disabled
	h.key("Enter", "", 0)        // Enter never shares
	if d := rec.get(); len(d) != 0 {
		t.Fatalf("shared without a choice %+v", d)
	}
	h.clickChrome(centre(tile1))
	h.clickChrome(geom.Pt(audio.Min.X+8, audio.Min.Y+12))
	h.key("Enter", "", 0)
	if d := rec.get(); len(d) != 0 {
		t.Fatalf("Enter shared %+v", d)
	}
	h.clickChrome(centre(share))
	d := rec.get()
	// a screen has no system audio capture: no checkbox, no audio
	if len(d) != 1 || !d[0].Allow || d[0].DisplaySource != "scr" || d[0].ShareAudio {
		t.Fatalf("decision %+v", d)
	}
	// the tab offers its audio
	var rec3 decisionRec
	h.call(func() { h.b.permGotRequest(h.b.cur(), req, rec3.decide) })
	h.call(func() { h.b.permSync(); pk = h.b.perm.picker })
	h.agePerm()
	var tile0 geom.Rect
	shown := []bool{}
	h.call(func() { tile0, _ = pk.tileRect(0); shown = append(shown, pk.audioShown()) })
	h.clickChrome(centre(tile0))
	h.call(func() { shown = append(shown, pk.audioShown()) })
	h.clickChrome(geom.Pt(audio.Min.X+8, audio.Min.Y+12))
	h.clickChrome(centre(share))
	if d := rec3.get(); len(d) != 1 || d[0].DisplaySource != "tab" || !d[0].ShareAudio || shown[0] || !shown[1] {
		t.Fatalf("tab audio %+v, checkbox shown %v", d, shown)
	}
	// Escape dismisses
	var rec2 decisionRec
	h.call(func() { h.b.permGotRequest(h.b.cur(), req, rec2.decide) })
	h.call(func() { h.b.permSync() })
	h.agePerm()
	h.key("Escape", "", 0)
	if d := rec2.get(); len(d) != 1 || !d[0].Dismissed {
		t.Fatalf("Escape %+v", d)
	}
}

func TestCaptureIndicators(t *testing.T) {
	var mu sync.Mutex
	state := engine.CaptureState{}
	var stops []bool
	oldState, oldStop := captureStateOf, stopCapture
	captureStateOf = func(*tab) engine.CaptureState { mu.Lock(); defer mu.Unlock(); return state }
	stopCapture = func(_ *tab, display bool) { mu.Lock(); stops = append(stops, display); mu.Unlock() }
	t.Cleanup(func() { captureStateOf, stopCapture = oldState, oldStop })
	set := func(s engine.CaptureState) { mu.Lock(); state = s; mu.Unlock() }

	h := startBrowse(t, Config{Home: "about:blank"})
	set(engine.CaptureState{Camera: true, Origin: "https://meet.test"})
	// a stale notification is re-read from the page
	h.call(func() { h.b.permGotState(h.b.cur(), engine.CaptureState{}) })
	var shown bool
	var icon geom.Rect
	h.call(func() { shown, icon = h.b.captureIconShown(), h.b.captureIconRect() })
	if !shown {
		t.Fatal("capture icon not shown")
	}
	h.clickChrome(centre(icon))
	var stop geom.Rect
	h.call(func() {
		if h.b.perm.capMenu == nil {
			t.Fatal("no capture menu")
		}
		h.b.captureRects()
		stop = h.b.perm.capMenu.stopRect()
	})
	h.clickChrome(centre(stop))
	mu.Lock()
	got := append([]bool(nil), stops...)
	mu.Unlock()
	if len(got) != 1 || got[0] {
		t.Fatalf("stop calls %v", got)
	}
	// still shown until the engine reports the device closed
	h.call(func() { shown = h.b.captureIconShown() })
	if !shown {
		t.Fatal("indicator gone before the device closed")
	}
	set(engine.CaptureState{})
	h.call(func() { h.b.permGotState(h.b.cur(), engine.CaptureState{}); shown = h.b.captureIconShown() })
	if shown {
		t.Fatal("indicator still shown")
	}
	// screen sharing: the bar's Stop sharing stops display capture only
	set(engine.CaptureState{Screen: true, Surface: "browser", Origin: "https://meet.test"})
	var bar geom.Rect
	var ok bool
	h.call(func() { h.b.permGotState(h.b.cur(), state); bar, ok = h.b.shareBarRect() })
	if !ok {
		t.Fatal("no sharing bar")
	}
	var stopBtn geom.Rect
	h.call(func() { stopBtn, _ = h.b.shareBarButtons(bar, false) })
	h.clickChrome(centre(stopBtn))
	mu.Lock()
	got = append([]bool(nil), stops...)
	mu.Unlock()
	if len(got) != 2 || !got[1] {
		t.Fatalf("stop calls %v", got)
	}
}

func TestCaptureNoticeText(t *testing.T) {
	for _, c := range []struct {
		n    engine.CaptureNotice
		want string
	}{
		{engine.CaptureNotice{NoCamera: true}, "No camera found"},
		{engine.CaptureNotice{NoMicrophone: true}, "No microphone found"},
		{engine.CaptureNotice{NoCamera: true, NoMicrophone: true}, "No camera or microphone found"},
	} {
		if got := captureNoticeText(c.n); !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: %q", c.n, got)
		}
	}
}

// TestCaptureBlockedIcon: after a block the address bar shows the
// blocked icon; its menu's Allow lifts the block (Chromium's
// crossed-camera icon).
func TestCaptureBlockedIcon(t *testing.T) {
	var mu sync.Mutex
	state := engine.CaptureState{}
	var stops int
	oldState, oldStop := captureStateOf, stopCapture
	captureStateOf = func(*tab) engine.CaptureState { mu.Lock(); defer mu.Unlock(); return state }
	stopCapture = func(*tab, bool) { mu.Lock(); stops++; mu.Unlock() }
	t.Cleanup(func() { captureStateOf, stopCapture = oldState, oldStop })
	const origin = "https://blocked-icon.test"
	h := startBrowse(t, Config{Home: "about:blank"})
	var shown bool
	h.call(func() { shown = h.b.captureIconShown() })
	if shown {
		t.Fatal("icon shown without capture or block")
	}
	mu.Lock()
	state = engine.CaptureState{CameraBlocked: true, BlockedOrigin: origin}
	mu.Unlock()
	var icon geom.Rect
	h.call(func() {
		h.b.permGotState(h.b.cur(), state)
		shown, icon = h.b.captureIconShown(), h.b.captureIconRect()
	})
	if !shown {
		t.Fatal("blocked icon not shown")
	}
	if l := capMenuLines(state); len(l) == 0 || !strings.Contains(l[0], "Camera blocked") {
		t.Fatalf("menu lines %q", l)
	}
	h.clickChrome(centre(icon))
	var btn geom.Rect
	h.call(func() {
		if h.b.perm.capMenu == nil {
			t.Fatal("no menu")
		}
		h.b.captureRects()
		btn = h.b.perm.capMenu.stopRect()
	})
	h.clickChrome(centre(btn))
	var got string
	h.call(func() { got = string(engine.MediaPermission(h.b.permPrefs(nil), origin, engine.PermissionCamera)) })
	if got != "allow" {
		t.Fatalf("stored camera decision %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if stops != 0 {
		t.Fatal("Allow stopped a capture")
	}
}
