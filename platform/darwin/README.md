# platform/darwin — macOS (Cocoa) backend

A `platform.Window` on AppKit, written in Go without cgo: the Objective-C
runtime, AppKit, Foundation, CoreGraphics, CoreFoundation and libdispatch are
called through [purego](https://github.com/ebitengine/purego) (the one
approved third-party dependency; nothing outside this directory imports it).
`CGO_ENABLED=0` builds work and cross-compile from Linux.

**Status:** verified at runtime on macOS 26 (Tahoe) **x86_64** in a GUI VM
(scale 1): the whole test suite passes, `macdemo` and the full browser
(`cmd/browser`) run with real (hypervisor-injected) keyboard, mouse, wheel,
dead-key and Japanese (Kotoeri) input, clipboard, fullscreen and close/⌘Q.
**Not yet run on Apple Silicon (arm64)** nor on a Retina (scale 2) display;
see "Verification status" below.

## Files

| File | Build tag | Contents |
|---|---|---|
| `keymap.go` | none | kVK_* → DOM `code`, DOM `key` from NSEvent characters, modifier flags → `Mods`, flagsChanged down/up (left/right via device bits), Edit-menu shortcut synthesis |
| `pixels.go` | none | RGBA → BGRA (opaque / premultiplied) swizzle, icon conversion, store copy, point ↔ device-pixel geometry |
| `input.go` | none | NSEvent button numbers → DOM button/buttons, wheel delta conversion and gesture phase, NSCursor selector table |
| `textstate.go` | none | NSTextInputClient marked-text state machine → KeyEvent / CompositionEvent (protocol of `ptypes/ime.go`), UTF-16 ↔ UTF-8 offsets |
| `queue.go` | none | never-blocking, coalescing, bounded event queue + forwarder goroutine |
| `logic_test.go` | none | unit tests of all of the above (run on Linux) |
| `objc_darwin.go` | darwin | lazy dlopen/dlsym bindings, typed `objc_msgSend` variants (`_stret` on amd64 for NSRect), class creation with Go IMPs, NSString conversion, autorelease pools |
| `app_darwin.go` | darwin | `RunMain`, main-thread dispatch (`dispatch_async_f`/`dispatch_sync_f` on `_dispatch_main_q`), NSApplication subclass, app delegate, main menu |
| `window_darwin.go` | darwin | `Open`, `Window` methods (Present, Size, title, cursor, clipboard, fullscreen, icon, IME rect), geometry/scale tracking |
| `view_darwin.go` | darwin | NSView subclass (drawRect:, mouse, scroll, keys, NSTextInputClient, Edit actions) and NSWindowDelegate callbacks |
| `a11y_map.go` | none | NSAccessibility bridge logic: exposed/flattened a11y nodes, parent/children across grafted trees, roles/subroles/role descriptions, AXValue, hit testing, focus, UTF-16 text ranges, event → notification mapping (tested in `a11y_map_test.go`) |
| `a11y_darwin.go` | darwin | `Window.SetAccessibility(hub, appName)`: `BrowserGoAXElement` (NSAccessibilityElement subclass) per node, content-view `accessibilityChildren`/`HitTest:`/`FocusedUIElement`, actions, notifications from hub events |
| `draw_darwin.go` | darwin | CGImage creation from the backing store, drawing into the view's CGContext |
| `main_darwin_test.go`, `headless_darwin_test.go`, `gui_darwin_test.go` | darwin | tests to run on a Mac (see below) |
| `menu.go` | none | menu bar table (App/File/Edit/View/History/Bookmarks/Window/Help), shortcut synthesis for menu items |
| `menu_darwin.go` | darwin | menu actions of the view: shortcut items deliver their KeyEvent, About/Help a `CommandEvent` |
| `filedialog.go`, `filedialog_darwin.go` | none / darwin | `FileDialoger`: NSOpenPanel / NSSavePanel sheets, filters as allowedFileTypes, replies once (cancelled when the window closes) |
| `drop.go`, `drop_darwin.go` | none / darwin | NSDraggingDestination: Finder drops as `DragEvent` (files, URLs, text) |
| `quarantine.go`, `shell_darwin.go` | none / darwin | quarantine of downloads through NSURLQuarantinePropertiesKey (LaunchServices event with the URLs) and kMDItemWhereFroms; Finder reveal / open |
| `cmd/macdemo` | none | manual test program (also runs on X11/Wayland/Windows) |

## Design

* **Threading.** AppKit must run on the main thread. The package `init` locks
  the main goroutine to the main OS thread; `platform.RunMain(fn)` (called
  from `main`) runs `[NSApp run]` there and `fn` on a new goroutine, and
  returns when `fn` returns (`-[NSApplication stop:]` plus a posted
  application-defined event). All `Window` methods may be called from any
  goroutine; they marshal AppKit work to the main thread through the main
  dispatch queue (serviced by the main run loop in all common modes, so it
  keeps working during live resize and menu tracking). Without a GUI session
  (`CGSessionCopyCurrentDictionary` = NULL) `RunMain` just calls `fn` and
  `Open` returns `ErrNoGUI` (wrapped in `platform.ErrNoDisplay`).
* **Callbacks.** Objective-C calls Go through `purego.NewCallback` IMPs
  added with `class_addMethod` to classes created with
  `objc_allocateClassPair`: `BrowserGoApplication` (NSApplication; forwards
  ⌘-keyUp events, which AppKit otherwise swallows), `BrowserGoAppDelegate`,
  `BrowserGoWindowDelegate`, `BrowserGoView` (NSView + NSTextInputClient).
  Every callback recovers panics; the main thread never blocks on the
  application (events go through the queue).
* **Presenting.** `Present` copies the dirty rectangle into a Go-side RGBA
  backing store (sized to the view in device pixels) and calls
  `setNeedsDisplayInRect:` (coalesced, async). `drawRect:` converts just the
  dirty region to BGRX straight into a `CFMutableData`, wraps it in a
  `CGImage` (sRGB, `kCGImageAlphaNoneSkipFirst | kCGBitmapByteOrder32Little`)
  and draws it with copy blending and no interpolation, flipping the CTM
  because the view is flipped (y down). The store keeps the last frame, so
  AppKit can redraw without the application (no ExposeEvents are sent).
* **Retina.** `Open(title, w, h)` takes points; `Size`, mouse coordinates,
  wheel pixel deltas and `Present` are device pixels; `ScaleFactor()` is
  `backingScaleFactor`. `windowDidChangeBackingProperties:` sends
  `ScaleEvent` then `ResizeEvent`.
* **Keyboard.** `keyDown:` builds the KeyEvent from `keyCode` (→ `code`),
  `characters`/`charactersIgnoringModifiers` (→ `key`) and `modifierFlags`
  (⌘ = Meta, ⌥ = Alt, ⌃ = Ctrl), then (unless ⌘ is held) runs
  `interpretKeyEvents:`, whose `insertText:` / `setMarkedText:` /
  `doCommandBySelector:` callbacks feed the marked-text state machine: plain
  text becomes `KeyEvent.Text`; IME keys give `Key: "Process"` (or "Dead")
  plus CompositionStart/Update/End and the committed text as a KeyEvent pair.
  When Option produced text the event carries `ModAltGraph` instead of
  `ModAlt`. Modifier keys come from `flagsChanged:`. The Edit menu items
  (⌘X/C/V/A/Z, ⇧⌘Z) are delivered as their key events.
* **Menu.** App (Hide, Hide Others, Show All, Quit ⌘Q), Edit (Undo, Redo,
  Cut, Copy, Paste, Select All), View (Enter Full Screen ⌃⌘F). Quit (and
  logout/restart) sends a CloseEvent to every window and answers
  NSTerminateCancel, so AppKit never `exit()`s the process behind the
  application's back; with no window open it ends the event loop so
  `RunMain` returns. The activation policy (Dock icon, menu bar, focus) is
  only set on the first `Open`, so headless work inside `RunMain` never
  steals focus.

Optional interfaces implemented: `Clipboard` (NSPasteboard, UTF-8 string),
`Scaler`, `Fullscreener` (`toggleFullScreen:`), `Iconer` (sets the Dock /
application icon: macOS windows have no icon), `TextInput`
(`SetTextInputRect` drives `firstRectForCharacterRange:` for candidate window
placement; `SetPreeditInline` is recorded only: AppKit never draws marked text
for custom views, the application must). Not implemented: `PrimarySelection`
(no such thing on macOS).

## Building

    GOOS=darwin GOARCH=arm64 go build ./platform/...
    GOOS=darwin GOARCH=amd64 go build ./platform/...
    GOOS=darwin go vet ./platform/...
    go test ./platform/darwin/          # pure logic, any OS

Test binaries for a Mac:

    GOOS=darwin GOARCH=arm64 go test -c -o darwin_arm64.test ./platform/darwin/
    GOOS=darwin GOARCH=amd64 go test -c -o darwin_amd64.test ./platform/darwin/
    GOOS=darwin GOARCH=amd64 go build -o macdemo ./platform/darwin/cmd/macdemo

(Go ad-hoc signs darwin/arm64 binaries itself, so they run on Apple Silicon
without codesign; files copied with scp carry no quarantine attribute.)

## Tests on a Mac: which host runs what

| Tests | Needs | Host |
|---|---|---|
| `logic_test.go` (all `Test*` without prefix below) | nothing | anywhere, incl. Linux |
| `TestHeadless*` (`headless_darwin_test.go`): library loading, class/protocol lookup, NSString conversion, **objc_msgSend struct ABI** (NSRect/NSRange/NSPoint/NSSize args and returns, calling into Cocoa via NSValue and being called back via Go IMPs with exactly the shapes of `setMarkedText:selectedRange:replacementRange:`, `firstRectForCharacterRange:actualRange:`, `characterIndexForPoint:`), panic recovery in callbacks, **CGImage / CGDataProvider / CGBitmapContext rendering and readback** including the flipped-view and 2x drawing path | macOS, no WindowServer | Apple Silicon over SSH (arm64), and also the Intel VM (amd64) |
| `TestGUI*` (`gui_darwin_test.go`): window open/size/scale, Present + readback through `drawRect:` (`cacheDisplayInRect:toBitmapImageRep:`), resize, clipboard round trip, title/cursors/icon, synthesized key and mouse NSEvents, NSTextInputClient calls through objc_msgSend, close button → CloseEvent, fullscreen (skipped with `-test.short`) | a logged-in GUI session | the macOS Intel VM, from Terminal.app inside the session or over SSH while the same user is logged in at the console |

Without a GUI session the `TestGUI*` tests skip (`TestMain` only starts the
Cocoa loop when `CGSessionCopyCurrentDictionary` returns a session, and each
GUI test also skips if the main thread does not answer within 10 s). Set
`BROWSER_DARWIN_NO_GUI=1` to force headless mode even in a GUI session.

On the Apple Silicon host (SSH, no GUI):

    BROWSER_DARWIN_NO_GUI=1 ./darwin_arm64.test -test.v
    # expect: all TestHeadless* and logic tests PASS, TestGUI* SKIP

On the Intel GUI VM (Terminal.app in the logged-in desktop session):

    ./darwin_amd64.test -test.v            # everything
    ./darwin_amd64.test -test.v -test.short   # without the fullscreen test

Over SSH the GUI tests run too **when the same user is logged in at the
console** (verified on macOS 26: `CGSessionCopyCurrentDictionary` returns
the console session, windows appear on that desktop). Before login, or for
another user, they skip cleanly. macOS has no `timeout(1)`; use
`perl -e 'alarm 300; exec @ARGV' ./darwin_amd64.test -test.v -test.timeout 240s`.
The first run may trigger no permission prompts: input is synthesized
in-process with `-[NSWindow sendEvent:]`, which needs no Accessibility
permission.

## Manual test steps (Intel GUI VM or any Mac)

Run `./macdemo` from Terminal.app and check:

1. A 640×400-point window titled "macdemo ✓" appears, focused, with a
   gradient; a "macdemo" item (Hide/Quit) and Edit/View menus are in the menu
   bar; the app shows in the Dock.
2. Retina: the gradient is sharp; `s` prints 2 on Retina, 1 otherwise.
   Drag the window between a Retina and a non-Retina display: a ScaleEvent
   and ResizeEvent are printed and the picture stays sharp.
3. Move/drag the mouse: MouseEvents with device-pixel coordinates
   (top-left origin); dragging with the left button paints white squares
   exactly under the pointer. Right/middle buttons report Button 2/1.
   Entering/leaving the window prints MouseEnter/MouseLeave.
4. Scroll with a trackpad (smooth, fractional DeltaPixel values; momentum
   continues after lifting fingers; natural scrolling respected: scrolling
   content up gives positive DY) and with a wheel mouse (~40 pt per line).
5. Keys: letters give `Key:"a" Code:"KeyA" Text:"a"`; Shift gives "A";
   arrows/F-keys/Enter/Backspace/Escape give their names with empty Text;
   ⌘L gives `Key:"l" Mods:Meta Text:""`; holding ⌘ then releasing L prints
   the key-up; Shift/Control/Option/Command (left and right) print down and
   up with ShiftLeft/ShiftRight etc.; Caps Lock prints down when it turns on
   and up when it turns off; Option+A gives "å" with Mods AltGraph;
   Ctrl+Tab arrives as a key event.
6. Edit menu with the mouse: Copy prints a synthesized ⌘C KeyEvent pair.
   ⌘Q prints a CloseEvent and the demo exits.
7. `i` enables the fake text field; switch to a Japanese input source
   (Hiragana), type "nihon": CompositionStart, CompositionUpdate "にほん"
   (Cursor in UTF-8 bytes) appear, the candidate window sits at the left end
   of the white field (press Space to convert), Enter commits:
   CompositionEnd then a KeyEvent pair with Text "日本". Option+E then E
   (US layout) gives Key "Dead" + composition "´", then "é" committed.
   Try the emoji viewer (⌃⌘Space): the picked emoji arrives as a KeyEvent
   pair.
8. `c` cycles cursors (pointer hand, I-beam, crosshair, resize arrows,
   not-allowed, open hand, hidden for "none"; wait/progress/help/move use
   private cursors if present, else arrow/open hand).
9. `y` then paste in TextEdit shows "macdemo says héllo ✓"; copy text in
   TextEdit then `p` prints it.
10. `f` and ⌃⌘F / View → Enter Full Screen toggle native full screen; a
    ResizeEvent follows; IsFullscreen tracks it.
11. Resize the window by dragging: ResizeEvents stream; the gradient redraws;
    no flicker of garbage (uncovered areas are white).
12. The close button prints a CloseEvent and the demo exits; the process
    terminates cleanly (exit status 0).
13. `t` changes the title (Unicode).
14. `ssh` into the Mac and run `./macdemo`: it must print an error ending
    in "darwin: no GUI session (WindowServer not available)" and exit 1
    without hanging.

## Verification status

Verified on macOS 26.x x86_64 (GUI VM, scale 1, input injected at the
virtual-hardware level, so AppKit saw ordinary HID events):

* all `TestHeadless*`, `TestGUI*` and logic tests (including the amd64
  struct ABI of callbacks and `objc_msgSend_stret`), with and without a GUI
  session;
* window, Present/`drawRect:` (gradient orientation and colours correct;
  colour management shifts sRGB primaries slightly on readback, so the
  readback test compares bright/dark channels, not exact values), title,
  Dock icon, cursor;
* keys: printable text, Shift L/R, Option text (reported with AltGraph),
  ⌘ shortcuts through the Edit menu *with* their keyUp (the `sendEvent:`
  override), Ctrl+Tab, arrows, Enter, Escape;
* dead key Option+E, E → `Dead`, CompositionStart/Update("´")/End, "é";
* Kotoeri romaji input: CompositionUpdate per keystroke (Cursor in UTF-8
  bytes), Space shows the candidate window **anchored at the
  `SetTextInputRect` caret**, commit via `insertText:` → CompositionEnd +
  KeyEvent pair; losing focus commits. (Kotoeri on macOS 26 keeps a
  converted segment marked after the first Enter, exactly as in TextEdit;
  the second Enter/click commits.)
* mouse buttons 0–4 (left/right/middle/back/forward) with `buttons` bits,
  enter/leave, smooth wheel deltas (scrolling pages in the browser);
* clipboard both ways (`pbcopy` → ⌘V in the address bar, and back);
* fullscreen in and out via View → Enter Full Screen (⌃⌘F) and
  `SetFullscreen`, including requests made during the animation;
* red close button → CloseEvent; ⌘Q → CloseEvent → clean exit.
* re-checked 2026-12-23 with the full browser (macOS 26.7, x86_64, scale 1):
  https page loads, Kotoeri inline preedit with the candidate window at the
  caret, live resize by dragging the window corner (no garbage while
  dragging), `[NSLocale preferredLanguages]` (fr-FR gives
  navigator.languages `fr-FR,fr,en-US,en` and fr-FR Intl/date formats).

Fixed during that testing: fullscreen exit while the animation ran,
duplicate mouse moves (`setAcceptsMouseMovedEvents:`), dead-key keyUp
reporting the accent instead of `Dead`, missing ResizeEvent after a
fullscreen transition (the ui re-reads `IsFullscreen` on resize), and
`attributedSubstringForProposedRange:` returning nil (Kotoeri queries it
while committing; it now returns the marked text).

Still unverified:

* **arm64 (Apple Silicon)**: the struct ABI of callbacks (HFA NSRect in
  d0–d3), stack-packed arguments, and everything else at runtime. Run
  `BROWSER_DARWIN_NO_GUI=1 ./darwin_arm64.test -test.v` there first.
* **Retina** (scale 2): device-pixel sizing, `viewDidChangeBackingProperties`
  and moving a window between screens of different scale (the 2x drawing
  path is covered headlessly by `TestHeadlessDrawStoreFlipped`).
* Trackpad gesture phases/momentum (the VM only injects wheel notches),
  press-and-hold accent menu, other input methods (Chinese, Korean).

Set `BROWSER_DARWIN_DEBUG_IME=1` to trace every NSTextInputClient call on
stderr.

Original risk list (kept for the arm64 bring-up; items 1 (amd64), 3–7 and
10 are verified on amd64):

1. **purego struct ABI in callbacks** (covered by `TestHeadlessStructABI`):
   `drawRect:(NSRect)` (a 32-byte struct: HFA in d0–d3 on arm64, passed on
   the stack on amd64), the NSRect *return* of
   `firstRectForCharacterRange:actualRange:` (hidden result pointer on
   amd64), and `setMarkedText:selectedRange:replacementRange:` on amd64
   (the second NSRange does not fit in the remaining register and must be
   read from the stack). Calls *into* Cocoa returning NSRect use
   `objc_msgSend_stret` on amd64 (`TestHeadlessCocoaStructs`).
   Known purego v0.11.3 bug (found by reading and reproduced on
   linux/amd64): when *Go calls C* with (id, NSRange, NSRange) on amd64,
   the second NSRange is split between r9 and the stack instead of going
   entirely on the stack. Production never makes such a call (AppKit calls
   us, and the callback side is correct); the tests work around it with a
   filler argument (`markedArgs`).
2. **Stack-packed arguments on arm64**: purego only packs stack arguments
   per Apple's arm64 rules for typed signatures, not for `...any`. The only
   msgSend with stack arguments in the backend is
   `otherEventWithType:...data1:data2:` (data2 is 8 bytes, so unaffected);
   `CGImageCreate` uses a typed signature. The test's
   `keyEventWithType:...isARepeat:keyCode:` uses a typed registration.
3. `objc_getProtocol("NSTextInputClient")` + `class_addProtocol` at runtime
   is what makes `-[NSView inputContext]` non-nil (checked by
   `TestHeadlessLoad` and `TestGUITextInputClient`).
4. `_dispatch_main_q` resolved with dlsym on the libSystem handle (as
   `dispatch_get_main_queue()` expands to `&_dispatch_main_q`).
5. `CGSessionCopyCurrentDictionary` returning NULL over SSH (used for GUI
   detection).
6. `activateIgnoringOtherApps:` (deprecated in macOS 14, used when present,
   else `activate`) bringing an unbundled, Terminal-launched binary to the
   front with keyboard focus on macOS 26; `setActivationPolicy:` Regular.
7. ⌘-keyUp forwarding via the `sendEvent:` override, Ctrl+Tab via
   `performKeyEquivalent:`, and the Edit-menu actions reaching the view
   through the responder chain (menu items enabled by auto-validation).
8. Private NSCursor class methods (`_waitCursor`, `_moveCursor`,
   `_helpCursor`, `_windowResizeNorthEastSouthWestCursor`,
   `_windowResizeNorthWestSouthEastCursor`): guarded by
   `respondsToSelector:`, with public fallbacks.
9. Layer-backed views (default on recent macOS): `drawRect:` with partial
   dirty rects, `isOpaque`, and the flipped-CTM image drawing (the flip is
   covered headlessly by `TestHeadlessDrawStoreFlipped`).
10. The dead-key / IME event order produced by real input methods
    (`interpretKeyEvents:` calling `setMarkedText:` then `insertText:`), and
    `discardMarkedText` on a mouse click while composing.
11. `-[NSImage initWithCGImage:size:]` with NSZeroSize and
    `setApplicationIconImage:` for `SetIcon`.

Selector and signature checklist (all public API unless noted). All of
these were exercised on macOS 26 x86_64 except
`windowDidChangeScreen:` and `viewDidChangeBackingProperties` (need a
second screen / a Retina display), `characterIndexForPoint:` (never called
by Kotoeri in testing), and `hideOtherApplications:`/`unhideAllApplications:`
(menu items not clicked). Whether each private NSCursor method exists was
not checked individually (they are guarded by `respondsToSelector:`):
`initWithContentRect:styleMask:backing:defer:`, `setReleasedWhenClosed:`,
`initWithFrame:`, `initWithRect:options:owner:userInfo:`,
`addTrackingArea:`/`removeTrackingArea:`, `setContentView:`, `setDelegate:`,
`setCollectionBehavior:`, `setTitle:`,
`center`, `makeFirstResponder:`, `makeKeyAndOrderFront:`, `orderOut:`,
`close`, `backingScaleFactor`, `bounds`, `styleMask`,
`setNeedsDisplayInRect:`, `toggleFullScreen:`, `convertPoint:fromView:`,
`convertRect:toView:`, `convertRectToScreen:`, `inputContext`,
`invalidateCharacterCoordinates`, `discardMarkedText`, `interpretKeyEvents:`,
`keyCode`, `characters`, `charactersIgnoringModifiers`, `isARepeat`,
`modifierFlags`, `type`, `locationInWindow`, `buttonNumber`,
`scrollingDeltaX`/`Y`, `hasPreciseScrollingDeltas`, `phase`,
`momentumPhase`, `currentContext`/`CGContext` (NSGraphicsContext, 10.10+),
`generalPasteboard`, `stringForType:`, `clearContents`, `setString:forType:`,
`sharedApplication`, `setActivationPolicy:`, `setMainMenu:`, `run`, `stop:`,
`postEvent:atStart:`,
`otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:`,
`keyWindow`, `currentEvent`, `sendEvent:`, `terminate:`, `hide:`,
`hideOtherApplications:`, `unhideAllApplications:`, `initWithTitle:`,
`addItem:`, `addItemWithTitle:action:keyEquivalent:`, `setSubmenu:`,
`separatorItem`, `setKeyEquivalentModifierMask:`,
`applicationShouldTerminate:` (NSTerminateCancel = 0, NSTerminateNow = 1),
`applicationDidFinishLaunching:`,
`applicationShouldTerminateAfterLastWindowClosed:`, `windowShouldClose:`,
`windowDidResize:`, `windowDidChangeBackingProperties:`,
`windowDidChangeScreen:`, `windowDidEnter/ExitFullScreen:`,
`windowDidBecomeKey:`/`windowDidResignKey:`,
`viewDidChangeBackingProperties`, `acceptsFirstMouse:`, the NSTextInputClient
methods (`insertText:replacementRange:`,
`setMarkedText:selectedRange:replacementRange:`, `unmarkText`,
`selectedRange`, `markedRange`, `hasMarkedText`,
`attributedSubstringForProposedRange:actualRange:`,
`validAttributesForMarkedText`, `firstRectForCharacterRange:actualRange:`,
`characterIndexForPoint:`, `doCommandBySelector:`),
`initWithCGImage:size:`, `setApplicationIconImage:`; C:
`CGImageCreate`, `CGDataProviderCreateWithCFData`,
`CGColorSpaceCreateWithName(kCGColorSpaceSRGB)`, `CGContextDrawImage`,
`CGContextSetInterpolationQuality` (None = 1), `CGContextSetBlendMode`
(Copy = 17), `CGBitmapContextCreate`, `CFDataCreateMutable`,
`CFDataSetLength`, `CFDataGetMutableBytePtr`, `dispatch_async_f`,
`dispatch_sync_f`, `pthread_main_np`, `CGSessionCopyCurrentDictionary`.

## Known gaps

* `platform.WheelEvent` has no gesture-phase field; phases are classified
  (`ClassifyWheelPhase`) but not delivered (momentum vs. finger scrolling
  is indistinguishable for the application).
* The input method sees no document context beyond the marked text
  (`attributedSubstringForProposedRange:` returns only marked text and
  ranges are relative to it), so reconversion and
  the press-and-hold accent menu's replacement of the previous character
  (`replacementRange`) are not supported.
* `SetPreeditInline(false)` has no effect: macOS has no system-drawn preedit
  for custom views.
* Logout/restart/shutdown is cancelled by the app (it answers
  NSTerminateCancel and closes its windows); the user has to retry once the
  browser has quit. NSTerminateLater would avoid that but runs the loop in a
  modal mode; not attempted without a Mac to test on.
* No drag and drop, Services, dark-mode change notification, window
  restoration, tabbing, or programmatic window size/position API.
* Present converts the dirty region on the CPU on every `drawRect:`
  (no IOSurface/CALayer zero-copy path); full-window presents of a 5K
  window cost a 60 MB memcpy+swizzle.
* No ExposeEvent is ever sent (the backend redraws from its own copy).
