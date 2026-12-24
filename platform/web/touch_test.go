package web

import (
	"image"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

func TestTouchTap(t *testing.T) {
	r := newTouchRecognizer(2.0) // HiDPI DPR=2
	if evs := r.Down(1, 50, 80, 0, 100*time.Millisecond); len(evs) != 0 {
		t.Fatalf("Down emitted %v, want none", evs)
	}
	delay, ok := r.NextTick(100 * time.Millisecond)
	if !ok || delay != longPressDelay {
		t.Fatalf("NextTick = (%v, %v), want (%v, true)", delay, ok, longPressDelay)
	}
	evs, tapped := r.Up(1, 50, 80, 0, 180*time.Millisecond)
	if !tapped {
		t.Fatal("expected tapped=true")
	}
	if len(evs) != 3 {
		t.Fatalf("got %d events, want 3: %v", len(evs), evs)
	}
	want := []ptypes.MouseEvent{
		{X: 100, Y: 160, Kind: ptypes.MouseMove},
		{X: 100, Y: 160, Button: ptypes.ButtonLeft, Buttons: ptypes.ButtonsLeft, Kind: ptypes.MouseDown},
		{X: 100, Y: 160, Button: ptypes.ButtonLeft, Buttons: 0, Kind: ptypes.MouseUp},
	}
	for i, w := range want {
		got, ok := evs[i].(ptypes.MouseEvent)
		if !ok || got != w {
			t.Errorf("event[%d] = %#v, want %#v", i, evs[i], w)
		}
	}
	if _, ok := r.NextTick(180 * time.Millisecond); ok {
		t.Error("NextTick should be false after tap")
	}
}

func TestTouchTapWithinSlop(t *testing.T) {
	r := newTouchRecognizer(1.0)
	r.Down(7, 100, 100, 0, 0)
	// Move 6 CSS px right, 7 CSS px down: hypot ≈ 9.22 <= 10 CSS px slop.
	if evs := r.Move(7, 106, 107, 0, 40*time.Millisecond); len(evs) != 0 {
		t.Fatalf("move within slop emitted %v", evs)
	}
	evs, tapped := r.Up(7, 106, 107, 0, 90*time.Millisecond)
	if !tapped || len(evs) != 3 {
		t.Fatalf("expected tap within slop, got tapped=%v evs=%v", tapped, evs)
	}
	m := evs[1].(ptypes.MouseEvent)
	if m.X != 106 || m.Y != 107 || m.Kind != ptypes.MouseDown || m.Button != ptypes.ButtonLeft {
		t.Fatalf("unexpected tap down: %#v", m)
	}
}

func TestTouchDragNaturalScrollNoClick(t *testing.T) {
	r := newTouchRecognizer(2.0)
	r.Down(1, 200, 300, 0, 0)
	// Drag finger UP by 30 CSS px (natural scroll: page scrolls DOWN, DY > 0)
	// and LEFT by 20 CSS px (page scrolls RIGHT, DX > 0).
	evs := r.Move(1, 180, 270, 0, 50*time.Millisecond)
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1 wheel event: %v", len(evs), evs)
	}
	w, ok := evs[0].(ptypes.WheelEvent)
	if !ok {
		t.Fatalf("got %T, want WheelEvent", evs[0])
	}
	if w.DeltaMode != ptypes.DeltaPixel {
		t.Errorf("DeltaMode = %d, want DeltaPixel", w.DeltaMode)
	}
	// 20 CSS * 2 = 40 dev px; 30 CSS * 2 = 60 dev px.
	if w.DX != 40 || w.DY != 60 {
		t.Errorf("delta = (%v, %v), want (40, 60)", w.DX, w.DY)
	}
	if w.X != 360 || w.Y != 540 {
		t.Errorf("pos = (%d, %d), want (360, 540)", w.X, w.Y)
	}
	// Long press must be cancelled once dragging starts.
	if _, ok := r.NextTick(50 * time.Millisecond); ok {
		t.Error("timer should be inactive during drag")
	}
	if evs := r.Tick(600 * time.Millisecond); len(evs) != 0 {
		t.Fatalf("Tick during drag emitted %v", evs)
	}
	// Slow pause before lifting: no fling, and NO click.
	evs, tapped := r.Up(1, 180, 270, 0, 500*time.Millisecond)
	if tapped || len(evs) != 0 {
		t.Fatalf("Up after drag returned tapped=%v evs=%v, want false/nil", tapped, evs)
	}
	if _, ok := r.NextTick(500 * time.Millisecond); ok {
		t.Error("paused release should not start fling")
	}
}

func TestTouchFlingDecayAndStopOnNewTouch(t *testing.T) {
	r := newTouchRecognizer(1.0)
	r.Down(1, 100, 400, 0, 0)
	// Fast upward swipe: 120 CSS px in 60 ms = -2000 CSS px/s.
	r.Move(1, 100, 340, 0, 30*time.Millisecond)
	r.Move(1, 100, 280, 0, 60*time.Millisecond)
	evs, tapped := r.Up(1, 100, 280, 0, 60*time.Millisecond)
	if tapped || len(evs) != 0 {
		t.Fatalf("Up after swipe returned tapped=%v evs=%v", tapped, evs)
	}

	// Simulate ticks and verify decelerating positive DY (scroll down) that
	// eventually terminates.
	now := 60 * time.Millisecond
	var deltas []float64
	for step := 0; step < 500; step++ {
		d, ok := r.NextTick(now)
		if !ok {
			break
		}
		now += d
		if d == 0 {
			now += flingFrame
		}
		for _, ev := range r.Tick(now) {
			w, ok := ev.(ptypes.WheelEvent)
			if !ok {
				t.Fatalf("fling emitted non-wheel event %#v", ev)
			}
			if w.DY <= 0 {
				t.Fatalf("expected positive DY for upward swipe, got %v", w.DY)
			}
			deltas = append(deltas, w.DY)
		}
	}
	if len(deltas) < 10 {
		t.Fatalf("expected at least 10 fling steps, got %d", len(deltas))
	}
	if _, ok := r.NextTick(now); ok {
		t.Fatal("fling did not terminate within 500 steps")
	}
	if deltas[len(deltas)-1] >= deltas[0] {
		t.Errorf("fling did not decelerate: first=%v last=%v", deltas[0], deltas[len(deltas)-1])
	}

	// Start another fling and verify a new touch stops it immediately.
	r.Down(2, 100, 400, 0, 0)
	r.Move(2, 100, 300, 0, 40*time.Millisecond)
	r.Up(2, 100, 300, 0, 50*time.Millisecond)
	if _, ok := r.NextTick(50 * time.Millisecond); !ok {
		t.Fatal("expected fling to start")
	}
	// One tick produces momentum.
	if evs := r.Tick(66 * time.Millisecond); len(evs) == 0 {
		t.Fatal("expected wheel event on first fling tick")
	}
	// New finger down stops the fling and starts a fresh pending touch.
	r.Down(3, 50, 50, 0, 70*time.Millisecond)
	if r.phase != touchPending {
		t.Fatalf("phase = %v, want touchPending", r.phase)
	}
	// NextTick should now be the long-press delay, NOT 16ms fling frame.
	if d, ok := r.NextTick(70 * time.Millisecond); !ok || d != longPressDelay {
		t.Fatalf("NextTick after interrupting fling = (%v, %v), want (%v, true)", d, ok, longPressDelay)
	}
}

func TestTouchLongPress(t *testing.T) {
	r := newTouchRecognizer(1.5)
	r.Down(1, 40, 60, ptypes.ModShift, 10*time.Millisecond)
	// Slight jitter within slop does not cancel long press.
	r.Move(1, 43, 62, ptypes.ModShift, 200*time.Millisecond)
	// Before 500 ms: nothing fires.
	if evs := r.Tick(509 * time.Millisecond); len(evs) != 0 {
		t.Fatalf("long press fired early: %v", evs)
	}
	// At 500 ms: right click at original press point (40*1.5=60, 60*1.5=90).
	evs := r.Tick(510 * time.Millisecond)
	if len(evs) != 3 {
		t.Fatalf("got %d events, want 3: %v", len(evs), evs)
	}
	want := []ptypes.MouseEvent{
		{X: 60, Y: 90, Kind: ptypes.MouseMove, Mods: ptypes.ModShift},
		{X: 60, Y: 90, Button: ptypes.ButtonRight, Buttons: ptypes.ButtonsRight, Kind: ptypes.MouseDown, Mods: ptypes.ModShift},
		{X: 60, Y: 90, Button: ptypes.ButtonRight, Buttons: 0, Kind: ptypes.MouseUp, Mods: ptypes.ModShift},
	}
	for i, w := range want {
		if got := evs[i].(ptypes.MouseEvent); got != w {
			t.Errorf("event[%d] = %#v, want %#v", i, got, w)
		}
	}
	// Subsequent drag and release after long press emit nothing (no scroll, no tap).
	if evs := r.Move(1, 200, 200, 0, 600*time.Millisecond); len(evs) != 0 {
		t.Fatalf("Move after long press emitted %v", evs)
	}
	if evs, tapped := r.Up(1, 200, 200, 0, 700*time.Millisecond); tapped || len(evs) != 0 {
		t.Fatalf("Up after long press returned tapped=%v evs=%v", tapped, evs)
	}
}

func TestTouchPinchAndExtraFingers(t *testing.T) {
	r := newTouchRecognizer(2.0)
	r.Down(1, 100, 100, 0, 0)
	r.Down(2, 200, 100, 0, 10*time.Millisecond) // initial dist = 100 CSS px

	// Long press timer must be disabled during pinch.
	if _, ok := r.NextTick(10 * time.Millisecond); ok {
		t.Error("NextTick should be false during pinch")
	}

	// Third finger must be ignored completely.
	r.Down(3, 300, 300, 0, 15*time.Millisecond)
	if evs := r.Move(3, 400, 400, 0, 20*time.Millisecond); len(evs) != 0 {
		t.Fatalf("3rd finger move emitted %v", evs)
	}
	if r.Cancel(3) {
		t.Error("Cancel on untracked 3rd finger should return false")
	}
	if evs, tapped := r.Up(3, 400, 400, 0, 25*time.Millisecond); tapped || len(evs) != 0 {
		t.Fatalf("3rd finger up returned tapped=%v evs=%v", tapped, evs)
	}

	// Spread finger 2 to x=300 (dist = 200 CSS px = 2x): zoom in -> Ctrl+Wheel with DY < 0.
	evs := r.Move(2, 300, 100, 0, 30*time.Millisecond)
	if len(evs) != 1 {
		t.Fatalf("pinch spread emitted %v, want 1 event", evs)
	}
	w := evs[0].(ptypes.WheelEvent)
	if w.Mods&ptypes.ModCtrl == 0 {
		t.Errorf("pinch wheel missing ModCtrl: %v", w.Mods)
	}
	if w.DY >= 0 {
		t.Errorf("spread should emit negative DY (zoom in), got %v", w.DY)
	}
	// Midpoint: ((100+300)/2 * 2, 100 * 2) = (400, 200).
	if w.X != 400 || w.Y != 200 {
		t.Errorf("midpoint = (%d, %d), want (400, 200)", w.X, w.Y)
	}

	// Pinch back in to x=150 (dist = 50 CSS px): zoom out -> Ctrl+Wheel with DY > 0.
	evs = r.Move(2, 150, 100, 0, 50*time.Millisecond)
	if len(evs) != 1 {
		t.Fatalf("pinch in emitted %v, want 1 event", evs)
	}
	if w := evs[0].(ptypes.WheelEvent); w.Mods&ptypes.ModCtrl == 0 || w.DY <= 0 {
		t.Errorf("pinch in want Ctrl+positive DY, got %#v", w)
	}

	// Lift finger 1, then move and lift finger 2: stays consumed, no scroll jump, no tap.
	if evs, tapped := r.Up(1, 100, 100, 0, 70*time.Millisecond); tapped || len(evs) != 0 {
		t.Fatalf("Up(1) during pinch returned tapped=%v evs=%v", tapped, evs)
	}
	if evs := r.Move(2, 250, 250, 0, 80*time.Millisecond); len(evs) != 0 {
		t.Fatalf("Move(2) after pinch emitted %v", evs)
	}
	if evs, tapped := r.Up(2, 250, 250, 0, 90*time.Millisecond); tapped || len(evs) != 0 {
		t.Fatalf("Up(2) after pinch returned tapped=%v evs=%v", tapped, evs)
	}
	if r.phase != touchIdle {
		t.Fatalf("phase = %v, want touchIdle", r.phase)
	}
}

func TestTouchCancel(t *testing.T) {
	r := newTouchRecognizer(1.0)

	// Cancel during pending tap -> no click, no long press.
	r.Down(1, 50, 50, 0, 0)
	if !r.Cancel(1) {
		t.Fatal("Cancel(1) returned false")
	}
	if _, ok := r.NextTick(0); ok {
		t.Error("timer still active after Cancel")
	}
	if evs := r.Tick(600 * time.Millisecond); len(evs) != 0 {
		t.Fatalf("Tick after Cancel emitted %v", evs)
	}
	if evs, tapped := r.Up(1, 50, 50, 0, 100*time.Millisecond); tapped || len(evs) != 0 {
		t.Fatalf("Up after Cancel emitted tapped=%v evs=%v", tapped, evs)
	}

	// Cancel during drag -> no fling, clean reset.
	r.Down(2, 50, 200, 0, 0)
	r.Move(2, 50, 100, 0, 30*time.Millisecond)
	if !r.Cancel(2) {
		t.Fatal("Cancel(2) returned false")
	}
	if r.phase != touchIdle || r.count != 0 {
		t.Fatalf("after drag Cancel: phase=%v count=%d", r.phase, r.count)
	}

	// Cancel during pinch -> resets both fingers cleanly.
	r.Down(3, 10, 10, 0, 0)
	r.Down(4, 90, 10, 0, 5*time.Millisecond)
	if !r.Cancel(4) {
		t.Fatal("Cancel(4) returned false")
	}
	if r.phase != touchIdle || r.count != 0 {
		t.Fatalf("after pinch Cancel: phase=%v count=%d", r.phase, r.count)
	}
}

func TestTouchBoundsAndHostileInput(t *testing.T) {
	r := newTouchRecognizer(math.NaN())
	if r.scale != 1 {
		t.Fatalf("NaN scale = %v, want 1", r.scale)
	}
	r.SetScale(-5)
	if r.scale != 1 {
		t.Fatalf("negative scale = %v, want 1", r.scale)
	}
	// NaN/Inf coords are ignored safely.
	r.Down(1, math.NaN(), 10, 0, 0)
	r.Down(1, 10, math.Inf(1), 0, 0)
	if r.count != 0 {
		t.Fatalf("invalid Down recorded finger: count=%d", r.count)
	}

	// 1000 rapid moves stay strictly bounded in the fixed sample ring buffer
	// and cap extreme wheel deltas.
	r.Down(1, 0, 0, 0, 0)
	for i := 1; i <= 1000; i++ {
		evs := r.Move(1, 0, float64(-i*500), 0, time.Duration(i)*time.Millisecond)
		for _, ev := range evs {
			w := ev.(ptypes.WheelEvent)
			if !finite(w.DX) || !finite(w.DY) || math.Abs(w.DY) > maxWheelDelta {
				t.Fatalf("unbounded wheel delta: %#v", w)
			}
		}
	}
	if r.sampleLen != maxVelSamples {
		t.Fatalf("sampleLen = %d, want %d", r.sampleLen, maxVelSamples)
	}
	r.Up(1, 0, -500000, 0, 1001*time.Millisecond)
	if speed := math.Hypot(r.flingVX, r.flingVY); speed > flingMaxCSS+1e-6 {
		t.Fatalf("fling speed %v exceeded cap %v", speed, flingMaxCSS)
	}

	// Huge finite coordinates are clamped cleanly instead of overflowing int.
	r.Reset()
	r.Down(2, 1e20, -1e20, 0, 0)
	evs, tapped := r.Up(2, 1e20, -1e20, 0, 50*time.Millisecond)
	if !tapped || len(evs) != 3 {
		t.Fatalf("extreme tap returned tapped=%v evs=%v", tapped, evs)
	}
	m := evs[1].(ptypes.MouseEvent)
	if m.X != 1e6 || m.Y != -1e6 {
		t.Fatalf("extreme coords = (%d, %d), want (1000000, -1000000)", m.X, m.Y)
	}
}

func TestWebIMECompositionAndInput(t *testing.T) {
	var im webIME

	// Composition sequence matches ptypes.CompositionEvent protocol.
	if evs := im.CompositionStart(); len(evs) != 1 || evs[0].(ptypes.CompositionEvent).Kind != ptypes.CompositionStart {
		t.Fatalf("CompositionStart = %#v", evs)
	}
	if evs := im.CompositionUpdate("ni"); len(evs) != 1 {
		t.Fatalf("CompositionUpdate = %#v", evs)
	} else if c := evs[0].(ptypes.CompositionEvent); c.Kind != ptypes.CompositionUpdate || c.Text != "ni" || c.Cursor != 2 {
		t.Fatalf("CompositionUpdate = %#v", c)
	}
	// Input events during composition are ignored (no double commit).
	if evs := im.TextInput("insertCompositionText", "ni", true); len(evs) != 0 {
		t.Fatalf("input during composition emitted %#v", evs)
	}
	evs := im.CompositionEnd("你")
	if len(evs) != 3 {
		t.Fatalf("CompositionEnd = %#v, want 3 events", evs)
	}
	if c := evs[0].(ptypes.CompositionEvent); c.Kind != ptypes.CompositionEnd || c.Text != "" {
		t.Fatalf("evs[0] = %#v", c)
	}
	if k := evs[1].(ptypes.KeyEvent); !k.Down || k.Key != "你" || k.Text != "你" {
		t.Fatalf("evs[1] = %#v", k)
	}
	if k := evs[2].(ptypes.KeyEvent); k.Down || k.Key != "你" {
		t.Fatalf("evs[2] = %#v", k)
	}
	// Trailing insertFromComposition after compositionend is ignored.
	if evs := im.TextInput("insertFromComposition", "你", false); len(evs) != 0 {
		t.Fatalf("insertFromComposition emitted %#v", evs)
	}

	// Plain text with newline splits into text + Enter key pairs.
	evs = im.TextInput("insertText", "hi\r\nthere", false)
	if len(evs) != 6 {
		t.Fatalf("TextInput multiline = %#v, want 6 events", evs)
	}
	if k := evs[0].(ptypes.KeyEvent); k.Text != "hi" || !k.Down {
		t.Errorf("evs[0] = %#v", k)
	}
	if k := evs[2].(ptypes.KeyEvent); k.Key != "Enter" || k.Text != "" || !k.Down {
		t.Errorf("evs[2] = %#v", k)
	}
	if k := evs[4].(ptypes.KeyEvent); k.Text != "there" || !k.Down {
		t.Errorf("evs[4] = %#v", k)
	}

	// KeyDown + BeforeInput deduplication for Backspace.
	evs, prev := im.KeyDown("Backspace", "Backspace", 0, false, false)
	if !prev || len(evs) != 1 || evs[0].(ptypes.KeyEvent).Key != "Backspace" {
		t.Fatalf("KeyDown(Backspace) = (%#v, %v)", evs, prev)
	}
	// Matching beforeinput right after handled keydown must NOT double-delete.
	if evs, prev := im.BeforeInput("deleteContentBackward", false); !prev || len(evs) != 0 {
		t.Fatalf("duplicate BeforeInput = (%#v, %v), want (nil, true)", evs, prev)
	}
	im.KeyUp("Backspace", "Backspace", 0, false)

	// Virtual keyboard Backspace arriving as Unidentified keydown + beforeinput.
	if evs, prev := im.KeyDown("Unidentified", "", 0, false, false); prev || len(evs) != 0 {
		t.Fatalf("Unidentified KeyDown = (%#v, %v)", evs, prev)
	}
	if evs, prev := im.BeforeInput("deleteContentBackward", false); !prev || len(evs) != 2 || evs[0].(ptypes.KeyEvent).Key != "Backspace" {
		t.Fatalf("fallback BeforeInput = (%#v, %v)", evs, prev)
	}

	// Printable key on textarea is left to input event (no double char);
	// Ctrl+V is left to paste event; shortcuts are handled on keydown.
	if evs, prev := im.KeyDown("a", "KeyA", 0, false, false); prev || len(evs) != 0 {
		t.Fatalf("printable KeyDown = (%#v, %v), want (nil, false)", evs, prev)
	}
	if evs, prev := im.KeyDown("v", "KeyV", ptypes.ModCtrl, false, false); prev || len(evs) != 0 {
		t.Fatalf("Ctrl+V KeyDown = (%#v, %v), want (nil, false)", evs, prev)
	}
	if evs, prev := im.KeyDown("c", "KeyC", ptypes.ModCtrl, false, false); !prev || len(evs) != 1 {
		t.Fatalf("Ctrl+C KeyDown = (%#v, %v), want 1 event + prevent", evs, prev)
	}

	// Oversized multi-byte text is bounded cleanly on a valid UTF-8 boundary.
	big := strings.Repeat("é", maxIMEText)
	got := cleanIMEText(big)
	if len(got) > maxIMEText || !utf8.ValidString(got) {
		t.Fatalf("cleanIMEText len=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestTextInputHelpers(t *testing.T) {
	if got := inputModeFor(ptypes.TextInputURL); got != "url" {
		t.Errorf("inputModeFor(URL) = %q", got)
	}
	if got := inputModeFor(ptypes.TextInputNumber); got != "numeric" {
		t.Errorf("inputModeFor(Number) = %q", got)
	}
	if got := enterKeyHintFor(ptypes.ActionGo); got != "go" {
		t.Errorf("enterKeyHintFor(Go) = %q", got)
	}
	l, top := clampCaretCSS(image.Rect(400, 120, 402, 160), 2.0, 300, 200)
	if l != 200 || top != 60 {
		t.Errorf("clampCaretCSS = (%v, %v), want (200, 60)", l, top)
	}
	l, top = clampCaretCSS(image.Rect(9999, -50, 10000, -10), 1.0, 300, 200)
	if l != 298 || top != 0 {
		t.Errorf("clamped = (%v, %v), want (298, 0)", l, top)
	}
}
