//go:build darwin && !ios

package darwin

// The BrowserGoView NSView subclass (drawing, mouse, keyboard and
// NSTextInputClient) and the BrowserGoWindowDelegate, implemented as Go
// callbacks. Every callback starts with `defer recoverCallback(...)`
// (or an equivalent recover) so no Go panic crosses into Objective-C.

import (
	"fmt"
	"image"
	"os"

	"browser/platform/internal/ptypes"
)

const (
	nsEventTypeKeyDown = 10
)

func viewMethods() []method {
	ev := "v@:@"
	ms := []method{
		{"isFlipped", viewYes, "B@:"},
		{"isOpaque", viewYes, "B@:"},
		{"acceptsFirstResponder", viewYes, "B@:"},
		{"acceptsFirstMouse:", viewYesArg, "B@:@"},
		{"drawRect:", viewDrawRect, "v@:" + encRect},
		{"viewDidChangeBackingProperties", viewBackingChanged, "v@:"},
		{"viewDidChangeEffectiveAppearance", viewAppearanceChanged, "v@:"}, // theme_darwin.go

		{"mouseDown:", mouseHandler("mouseDown:", ptypes.MouseDown), ev},
		{"mouseUp:", mouseHandler("mouseUp:", ptypes.MouseUp), ev},
		{"mouseDragged:", mouseHandler("mouseDragged:", ptypes.MouseMove), ev},
		{"mouseMoved:", mouseHandler("mouseMoved:", ptypes.MouseMove), ev},
		{"rightMouseDown:", mouseHandler("rightMouseDown:", ptypes.MouseDown), ev},
		{"rightMouseUp:", mouseHandler("rightMouseUp:", ptypes.MouseUp), ev},
		{"rightMouseDragged:", mouseHandler("rightMouseDragged:", ptypes.MouseMove), ev},
		{"otherMouseDown:", mouseHandler("otherMouseDown:", ptypes.MouseDown), ev},
		{"otherMouseUp:", mouseHandler("otherMouseUp:", ptypes.MouseUp), ev},
		{"otherMouseDragged:", mouseHandler("otherMouseDragged:", ptypes.MouseMove), ev},
		{"mouseEntered:", mouseHandler("mouseEntered:", ptypes.MouseEnter), ev},
		{"mouseExited:", mouseHandler("mouseExited:", ptypes.MouseLeave), ev},
		{"cursorUpdate:", viewCursorUpdate, ev},
		{"scrollWheel:", viewScrollWheel, ev},
		{"magnifyWithEvent:", viewMagnify, ev},

		{"keyDown:", viewKeyDown, ev},
		{"keyUp:", viewKeyUp, ev},
		{"flagsChanged:", viewFlagsChanged, ev},
		{"performKeyEquivalent:", viewPerformKeyEquivalent, "B@:@"},

		// NSTextInputClient
		{"insertText:replacementRange:", viewInsertTextRange, "v@:@" + encRange},
		{"insertText:", viewInsertText, "v@:@"},
		{"setMarkedText:selectedRange:replacementRange:", viewSetMarkedText, "v@:@" + encRange + encRange},
		{"unmarkText", viewUnmarkText, "v@:"},
		{"selectedRange", viewSelectedRange, encRange + "@:"},
		{"markedRange", viewMarkedRange, encRange + "@:"},
		{"hasMarkedText", viewHasMarkedText, "B@:"},
		{"attributedSubstringForProposedRange:actualRange:", viewAttributedSubstring, "@@:" + encRange + "^" + encRange},
		{"validAttributesForMarkedText", viewValidAttributes, "@@:"},
		{"firstRectForCharacterRange:actualRange:", viewFirstRect, encRect + "@:" + encRange + "^" + encRange},
		{"characterIndexForPoint:", viewCharacterIndex, "Q@:" + encPoint},
		{"doCommandBySelector:", viewDoCommand, "v@::"},
	}
	for _, a := range editActions {
		ms = append(ms, method{a.Selector, editHandler(a.Selector), ev})
	}
	ms = append(ms, menuViewMethods()...) // menu_darwin.go
	ms = append(ms, dropViewMethods()...) // drop_darwin.go
	ms = append(ms, axViewMethods()...)   // a11y_darwin.go
	return ms
}

func windowDelegateMethods() []method {
	ev := "v@:@"
	return []method{
		{"windowShouldClose:", delegateShouldClose, "B@:@"},
		{"windowDidResize:", delegateGeometry("windowDidResize:"), ev},
		{"windowDidChangeBackingProperties:", delegateGeometry("windowDidChangeBackingProperties:"), ev},
		{"windowDidChangeScreen:", delegateGeometry("windowDidChangeScreen:"), ev},
		{"windowDidMove:", delegateMove, ev},                                // screen_darwin.go
		{"windowShouldZoom:toFrame:", delegateShouldZoom, "B@:@" + encRect}, // placement_darwin.go
		{"windowDidMiniaturize:", delegatePlacement, ev},
		{"windowDidDeminiaturize:", delegatePlacement, ev},
		{"windowDidChangeOcclusionState:", delegateOcclusion, ev}, // hidden_darwin.go
		{"windowWillEnterFullScreen:", delegateFullscreen("will", true), ev},
		{"windowDidEnterFullScreen:", delegateFullscreen("did", true), ev},
		{"windowDidFailToEnterFullScreen:", delegateFullscreen("fail", true), ev},
		{"windowWillExitFullScreen:", delegateFullscreen("will", false), ev},
		{"windowDidExitFullScreen:", delegateFullscreen("did", false), ev},
		{"windowDidFailToExitFullScreen:", delegateFullscreen("fail", false), ev},
		{"windowDidBecomeKey:", delegateFocus(true), ev},
		{"windowDidResignKey:", delegateFocus(false), ev},
	}
}

// --- simple overrides -------------------------------------------------

func viewYes(self, cmd uintptr) bool         { return true }
func viewYesArg(self, cmd, arg uintptr) bool { return true }

func viewDrawRect(self, cmd uintptr, r nsRect) {
	defer recoverCallback("drawRect:")
	gc := msg(class("NSGraphicsContext"), "currentContext")
	if gc == 0 {
		return
	}
	ctx := msg(gc, "CGContext")
	if w := windowFor(self); w != nil {
		w.drawStore(ctx, r)
	} else if ctx != 0 {
		cgContextSetRGBFillColor(ctx, 1, 1, 1, 1)
		cgContextFillRect(ctx, r)
	}
}

func viewBackingChanged(self, cmd uintptr) {
	defer recoverCallback("viewDidChangeBackingProperties")
	if w := windowFor(self); w != nil {
		w.updateGeometry(true)
	}
}

// --- mouse ----------------------------------------------------------------

// location returns the event position in view device pixels.
func (w *Window) location(ev uintptr) (int, int) {
	loc := msgPoint(ev, "locationInWindow")
	p := sendPoint(w.view, sel("convertPoint:fromView:"), loc, uintptr(0))
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	return PointToPx(p.X, p.Y, s)
}

func eventFlags(ev uintptr) uint64 { return uint64(msg(ev, "modifierFlags")) }

func mouseHandler(name string, kind ptypes.MouseKind) func(self, cmd, ev uintptr) {
	return func(self, cmd, ev uintptr) {
		defer recoverCallback(name)
		w := windowFor(self)
		if w == nil || ev == 0 {
			return
		}
		w.mouse(ev, kind)
	}
}

func (w *Window) mouse(ev uintptr, kind ptypes.MouseKind) {
	x, y := w.location(ev)
	me := ptypes.MouseEvent{X: x, Y: y, Mods: ModsFromFlags(eventFlags(ev)), Kind: kind}
	switch kind {
	case ptypes.MouseDown, ptypes.MouseUp:
		b := DOMButton(int(msg(ev, "buttonNumber")))
		if b < 0 {
			return
		}
		me.Button = b
		if kind == ptypes.MouseDown {
			w.buttons |= DOMButtonsBit(b)
			w.commitComposition()
		} else {
			w.buttons &^= DOMButtonsBit(b)
		}
	case ptypes.MouseEnter:
		w.mouseInside = true
		w.applyCursor()
	case ptypes.MouseLeave:
		w.mouseInside = false
		w.applyCursor()
	}
	me.Buttons = w.buttons
	w.q.push(me)
}

func viewCursorUpdate(self, cmd, ev uintptr) {
	defer recoverCallback("cursorUpdate:")
	if w := windowFor(self); w != nil {
		w.mouseInside = true
		w.applyCursor()
	}
}

func viewScrollWheel(self, cmd, ev uintptr) {
	defer recoverCallback("scrollWheel:")
	w := windowFor(self)
	if w == nil || ev == 0 {
		return
	}
	dx := msgF64(ev, "scrollingDeltaX")
	dy := msgF64(ev, "scrollingDeltaY")
	precise := msgBool(ev, "hasPreciseScrollingDeltas")
	// The gesture phase is not part of platform.WheelEvent yet; it is
	// classified here so that a future field can carry it.
	_ = ClassifyWheelPhase(uint64(msg(ev, "phase")), uint64(msg(ev, "momentumPhase")))
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	ddx, ddy := WheelDeltas(dx, dy, precise, s)
	if ddx == 0 && ddy == 0 {
		return
	}
	x, y := w.location(ev)
	w.q.push(ptypes.WheelEvent{X: x, Y: y, DX: ddx, DY: ddy, DeltaMode: ptypes.DeltaPixel,
		Mods: ModsFromFlags(eventFlags(ev))})
}

// viewMagnify delivers a trackpad pinch step as Ctrl+wheel (as browsers
// do): the page may cancel it to zoom its own content, otherwise the
// browser zooms.
func viewMagnify(self, cmd, ev uintptr) {
	defer recoverCallback("magnifyWithEvent:")
	w := windowFor(self)
	if w == nil || ev == 0 {
		return
	}
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	dy := MagnifyDelta(msgF64(ev, "magnification"), s)
	if dy == 0 {
		return
	}
	x, y := w.location(ev)
	w.q.push(ptypes.WheelEvent{X: x, Y: y, DY: dy, DeltaMode: ptypes.DeltaPixel,
		Mods: ModsFromFlags(eventFlags(ev)) | ptypes.ModCtrl})
}

// --- keyboard -------------------------------------------------------------

// keyEvent builds the KeyEvent (no Text) for a keyDown/keyUp NSEvent.
func keyEvent(ev uintptr, down bool) ptypes.KeyEvent {
	kc := uint16(msg(ev, "keyCode"))
	chars := goString(msg(ev, "characters"))
	charsIM := goString(msg(ev, "charactersIgnoringModifiers"))
	repeat := down && msgBool(ev, "isARepeat")
	return KeyEventFor(kc, chars, charsIM, eventFlags(ev), down, repeat)
}

// keyDown handles a key press. Unless it is a Command shortcut (or comes
// from a menu key equivalent) it goes through interpretKeyEvents:, which
// calls back insertText:/setMarkedText:/doCommandBySelector: and so
// drives the input method.
func (w *Window) keyDown(self, ev uintptr, shortcut bool) {
	k := keyEvent(ev, true)
	// Remember dead keys: on release AppKit reports the accent itself in
	// characters, but DOM wants "Dead" for both events.
	kc := uint16(k.Keycode)
	if k.Key == "Dead" {
		w.deadKeys[kc] = true
	} else {
		delete(w.deadKeys, kc)
	}
	if shortcut || (k.Mods.Meta() && !w.ime.HasMarked()) {
		w.q.push(k)
		return
	}
	w.ime.BeginKey()
	func() {
		defer func() {
			if r := recover(); r != nil {
				w.ime.inKey = false
				panic(r)
			}
		}()
		arr := msg(class("NSArray"), "arrayWithObject:", ev)
		msg(self, "interpretKeyEvents:", arr)
	}()
	for _, e := range w.ime.EndKey(k) {
		w.q.push(e)
	}
}

func viewKeyDown(self, cmd, ev uintptr) {
	defer recoverCallback("keyDown:")
	if w := windowFor(self); w != nil && ev != 0 {
		w.keyDown(self, ev, false)
	}
}

func viewKeyUp(self, cmd, ev uintptr) {
	defer recoverCallback("keyUp:")
	if w := windowFor(self); w != nil && ev != 0 {
		k := keyEvent(ev, false)
		if kc := uint16(k.Keycode); w.deadKeys[kc] {
			k.Key = "Dead"
			delete(w.deadKeys, kc)
		}
		w.q.push(k)
	}
}

func viewFlagsChanged(self, cmd, ev uintptr) {
	defer recoverCallback("flagsChanged:")
	w := windowFor(self)
	if w == nil || ev == 0 {
		return
	}
	if k, ok := ModifierKeyEvent(uint16(msg(ev, "keyCode")), eventFlags(ev)); ok {
		w.q.push(k)
	}
}

// viewPerformKeyEquivalent claims Control+Tab, which AppKit would
// otherwise use for key-view navigation instead of sending keyDown:.
// Command shortcuts are left to the menu (and reach keyDown: when no
// menu item matches).
func viewPerformKeyEquivalent(self, cmd, ev uintptr) (handled bool) {
	defer recoverCallback("performKeyEquivalent:")
	w := windowFor(self)
	if w == nil || ev == 0 || msg(ev, "type") != nsEventTypeKeyDown {
		return false
	}
	f := eventFlags(ev)
	if f&flagControl != 0 && f&flagCommand == 0 && uint16(msg(ev, "keyCode")) == kvkTab {
		w.keyDown(self, ev, false)
		return true
	}
	return false
}

// editHandler implements the Edit-menu actions (copy:, paste:, ...):
// when triggered by its key equivalent the original key press is
// delivered; when picked with the mouse an equivalent ⌘-key pair is
// synthesized. The application implements the actual editing.
func editHandler(selector string) func(self, cmd, sender uintptr) {
	return func(self, cmd, sender uintptr) {
		defer recoverCallback(selector)
		w := windowFor(self)
		if w == nil {
			return
		}
		if cur := msg(app.nsApp, "currentEvent"); cur != 0 && msg(cur, "type") == nsEventTypeKeyDown {
			w.keyDown(self, cur, true)
			return
		}
		if down, up, ok := SyntheticShortcut(selector); ok {
			w.q.push(down)
			w.q.push(up)
		}
	}
}

// --- NSTextInputClient ------------------------------------------------------

// flushIME delivers composition events produced outside a key press.
func (w *Window) flushIME() {
	for _, e := range w.ime.Take() {
		w.q.push(e)
	}
}

// commitComposition accepts any marked text (e.g. on a mouse click) and
// tells the input method to drop its state.
func (w *Window) commitComposition() {
	if !w.ime.HasMarked() {
		return
	}
	w.ime.Unmark()
	if ic := msg(w.view, "inputContext"); ic != 0 {
		msg(ic, "discardMarkedText")
	}
	w.flushIME()
}

func viewInsertTextRange(self, cmd, str uintptr, repl nsRange) {
	defer recoverCallback("insertText:replacementRange:")
	imeTrace("insertText:%q replacementRange:%v", goString(str), repl)
	if w := windowFor(self); w != nil {
		w.ime.Insert(goString(str))
		w.flushIME()
	}
}

func viewInsertText(self, cmd, str uintptr) {
	defer recoverCallback("insertText:")
	imeTrace("insertText:%q", goString(str))
	if w := windowFor(self); w != nil {
		w.ime.Insert(goString(str))
		w.flushIME()
	}
}

func viewSetMarkedText(self, cmd, str uintptr, selRange, repl nsRange) {
	defer recoverCallback("setMarkedText:selectedRange:replacementRange:")
	imeTrace("setMarkedText:%q selectedRange:%v replacementRange:%v", goString(str), selRange, repl)
	if w := windowFor(self); w != nil {
		w.ime.SetMarked(goString(str), selRange.Loc, selRange.Len)
		w.flushIME()
	}
}

func viewUnmarkText(self, cmd uintptr) {
	defer recoverCallback("unmarkText")
	imeTrace("unmarkText")
	if w := windowFor(self); w != nil {
		w.ime.Unmark()
		w.flushIME()
	}
}

func viewSelectedRange(self, cmd uintptr) (r nsRange) {
	defer recoverCallback("selectedRange")
	imeTrace("selectedRange")
	if w := windowFor(self); w != nil {
		r.Loc, r.Len = w.ime.SelectedRange()
	}
	return r
}

func viewMarkedRange(self, cmd uintptr) (r nsRange) {
	r = nsRange{nsNotFound, 0}
	defer recoverCallback("markedRange")
	imeTrace("markedRange")
	if w := windowFor(self); w != nil {
		r.Loc, r.Len = w.ime.MarkedRange()
	}
	return r
}

func viewHasMarkedText(self, cmd uintptr) (b bool) {
	defer recoverCallback("hasMarkedText")
	imeTrace("hasMarkedText")
	if w := windowFor(self); w != nil {
		b = w.ime.HasMarked()
	}
	return b
}

// viewAttributedSubstring exposes the marked text (the only "document"
// text the backend knows) to the input method; Kotoeri queries it while
// converting and committing.
func viewAttributedSubstring(self, cmd uintptr, r nsRange, actual *nsRange) (out uintptr) {
	defer recoverCallback("attributedSubstringForProposedRange:actualRange:")
	imeTrace("attributedSubstringForProposedRange:%v", r)
	w := windowFor(self)
	if w == nil {
		return 0
	}
	sub, loc, n, ok := w.ime.Substring(r.Loc, r.Len)
	if !ok {
		return 0
	}
	if actual != nil {
		*actual = nsRange{loc, n}
	}
	as := msg(msg(class("NSAttributedString"), "alloc"), "initWithString:", nsString(sub))
	if as == 0 {
		return 0
	}
	return msg(as, "autorelease")
}

func viewValidAttributes(self, cmd uintptr) (arr uintptr) {
	defer recoverCallback("validAttributesForMarkedText")
	imeTrace("validAttributesForMarkedText")
	return msg(class("NSArray"), "array")
}

// viewFirstRect returns the caret rectangle in screen coordinates, so
// that the input method can place its candidate window.
func viewFirstRect(self, cmd uintptr, r nsRange, actual *nsRange) (out nsRect) {
	defer recoverCallback("firstRectForCharacterRange:actualRange:")
	imeTrace("firstRectForCharacterRange:actualRange:")
	if actual != nil {
		*actual = r
	}
	w := windowFor(self)
	if w == nil || w.view == 0 || w.nswin == 0 {
		return out
	}
	w.mu.Lock()
	tr, s := w.textRect, w.scale
	w.mu.Unlock()
	if tr.Dx() <= 0 {
		tr.Max.X = tr.Min.X + 1
	}
	if tr.Dy() <= 0 {
		tr.Max.Y = tr.Min.Y + 1
	}
	p := PxToPoints(tr, s)
	wr := sendRect(w.view, sel("convertRect:toView:"), nsRect{p.X, p.Y, p.W, p.H}, uintptr(0))
	return sendRect(w.nswin, sel("convertRectToScreen:"), wr)
}

func viewCharacterIndex(self, cmd uintptr, p nsPoint) uint64 { return nsNotFound }

// viewDoCommandBySelector swallows editing commands (insertNewline:,
// deleteBackward:, moveLeft:, cancelOperation:, ...): the application
// acts on the KeyEvent instead. Not implementing it would make AppKit
// beep for every such key.
func viewDoCommand(self, cmd, selector uintptr) {
	if imeDebug {
		imeTrace("doCommandBySelector:%s", selName(selector))
	}
}

// --- window delegate --------------------------------------------------------

func delegateShouldClose(self, cmd, sender uintptr) bool {
	defer recoverCallback("windowShouldClose:")
	if w := windowFor(self); w != nil {
		w.q.push(ptypes.CloseEvent{})
	}
	return false // the application decides (it calls Close)
}

func delegateGeometry(name string) func(self, cmd, note uintptr) {
	return func(self, cmd, note uintptr) {
		defer recoverCallback(name)
		if w := windowFor(self); w != nil {
			w.updateGeometry(true)
			w.mu.Lock()
			full := image.Rect(0, 0, w.pxW, w.pxH)
			w.mu.Unlock()
			if w.view != 0 {
				p := PxToPoints(full, w.ScaleFactor())
				msg(w.view, "setNeedsDisplayInRect:", nsRect{p.X, p.Y, p.W, p.H})
			}
		}
	}
}

func delegateFullscreen(phase string, entering bool) func(self, cmd, note uintptr) {
	geometry := delegateGeometry("full screen")
	return func(self, cmd, note uintptr) {
		defer recoverCallback("window*FullScreen:")
		if w := windowFor(self); w != nil {
			w.fullscreenEvent(phase, entering)
			if phase == "did" {
				geometry(self, cmd, note)
			}
		}
	}
}

func delegateFocus(focused bool) func(self, cmd, note uintptr) {
	return func(self, cmd, note uintptr) {
		defer recoverCallback("windowDidBecomeKey/ResignKey")
		if w := windowFor(self); w != nil {
			if !focused {
				w.commitComposition()
			}
			w.q.push(ptypes.FocusEvent{Focused: focused})
		}
	}
}

// imeDebug enables a trace of NSTextInputClient calls on stderr
// ($BROWSER_DARWIN_DEBUG_IME=1), for diagnosing input methods.
var imeDebug = os.Getenv("BROWSER_DARWIN_DEBUG_IME") != ""

func imeTrace(format string, args ...any) {
	if imeDebug {
		fmt.Fprintf(os.Stderr, "darwin ime: "+format+"\n", args...)
	}
}
