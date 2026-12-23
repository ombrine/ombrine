# platform/darwin — TODO

See README.md for status, the unverified list and known gaps.

## Cross-package requests
- ui/cmd: see "Requests from platform/darwin" in ui/TODO.md (cmd/browser
  must call `platform.RunMain`; ⌘ as the accelerator; ModAltGraph for
  Option-typed text; IME rect/preedit).
- platform/internal/ptypes (owner of platform/): a `Phase` field on
  `WheelEvent` (none/began/changed/ended/momentum/momentum-ended) would let
  the darwin backend deliver trackpad gesture phases (already classified by
  `ClassifyWheelPhase`); Wayland (wl_pointer.axis_stop) and Windows
  precision touchpads could fill it too.
- platform: `ErrNoDisplay`'s message names $WAYLAND_DISPLAY/$DISPLAY; on
  macOS `platform.Open` joins it with `darwin.ErrNoGUI`, so the text reads
  oddly. A neutral message ("no display available") would fit all OSes.
- platform/cmd/windemo: calls `platform.Open` from `main` without
  `platform.RunMain`, so on macOS it fails with ErrNoMainLoop; wrap its body
  in `platform.RunMain` (see platform/darwin/cmd/macdemo).
- internal/oracle (cdp.go) uses Linux-only `syscall.SysProcAttr.Pdeathsig`,
  which breaks `GOOS=darwin go build ./...`; it needs a build tag or a
  per-OS file.

## Accessibility (NSAccessibility bridge, a11y_darwin.go)
- NOT VERIFIED ON macOS: builds and vets for darwin/amd64 and darwin/arm64,
  the portable logic is unit-tested on Linux, but no AX client has talked
  to it yet (the pc3 VM host was busy with the Windows VM). To check on
  tahoe: run cmd/browser, then VoiceOver (Cmd+F5) or Accessibility
  Inspector, or a small purego client calling AXUIElementCreateApplication
  + AXUIElementCopyAttributeValue(AXChildren/AXRole/AXDescription/AXValue).
  Things to watch: that AppKit flattens the ignored content view (our top
  elements must appear as AXWindow children), AXParent of top elements
  (NSAccessibilityUnignoredAncestor(view)), AXFrame in screen coordinates
  (y flipped), and VoiceOver's behaviour with AXWebArea when the
  AXTextMarker parameterized attributes are missing
  (`BROWSER_DARWIN_AX_WEBAREA=0` exposes the document as AXGroup/AXDocument
  instead).
- ui (when wiring platform.StartAccessibility): Hub.SetActive(true) is
  called on the AppKit main thread from the first AX request; OnActive
  listeners must only post work, never block or call back into the window
  synchronously.
- Missing: AXTextMarker APIs (VoiceOver web navigation by character/word
  in documents: only text fields and static text elements have
  NSRange-based text attributes), AXUIElementsForSearchPredicate (web
  rotor), table attributes (AXRows/AXColumns/AXRowIndexRange), AXLinkedUIElements
  for labelled-by/controls, AXSelectedChildren, AXExpanded setter,
  screen-coordinate caching. The hub is never set inactive again (no
  VoiceOver-quit detection).

## Next steps
- Run the darwin tests on real hardware (README "Tests on a Mac").
- Zero-copy presenting through an IOSurface-backed CALayer. Today a
  frame is copied three times after the ui renders it (X11 MIT-SHM does
  one RGBA→XRGB pass): `Present` copies the dirty rectangle into the Go
  RGBA store, `drawRect:` swizzles it into a fresh CFData for a CGImage,
  and on macOS 26 Core Animation copies that CGImage again
  (`CA::Render::create_image_by_copying`, then the Metal texture upload).
  Measured with `sample` on the macOS 26 x86_64 VM while scrolling
  amazon.fr at 1280×648, scale 1: about 2-3 % of the process's busy
  samples (CA copy ~50, swizzle+memmove ~25, Present ~5, out of a few
  thousand); it grows with the pixel count (a 5K Retina window is ~14×).
  Cheaper first step: swizzle to BGRA in `Present` and keep a persistent
  CFData, so `drawRect:` only wraps it (needs care: CGImages are
  immutable once created, so the CFData must not change while CA still
  holds the image).
- Document context for the input method (attributedSubstring,
  replacementRange) once the engine exposes the focused field's text.

## Race/flake findings (lab)

* RESOLVED (TestEventQueueBounded now uses `newIdleQueue` and starts the
  forwarder only before `close`, and checks the length before slicing; the
  reproducer below still demonstrates the old assumption on purpose).
  **TestEventQueueBounded hangs the test binary** (seen once in
  `go test -race -count=10 -cpu 1,2,8 ./platform/darwin` on Linux: no
  failure, the binary sat idle until killed). Goroutine dump: the test
  goroutine panicked with a slice-bounds error at
  `q.items = q.items[:softQueueLimit]` (logic_test.go, "Moves beyond the
  soft limit" part) while holding `q.mu`; the deferred `q.close()` then
  blocks forever in `q.mu.Lock()` (queue.go `close`), and the forwarder
  sits in `run`'s select. Root cause: the test uses `newEventQueue(0)`,
  whose forwarder goroutine may take a batch out of `q.items` at any time
  (it is woken by the first push), so `len(q.items)` can be anything below
  hardQueueLimit, often < softQueueLimit. Suggested fix: build the queue
  with `newIdleQueue(0)` and start `go q.run()` only before the final
  `close`, and never index/slice `q.items` while holding `q.mu` without a
  length check (or unlock with defer) so a failure cannot turn into a
  deadlock. Deterministic reproducer: `platform/darwin/queue_race_test.go`
  (`BROWSER_RACE_REPRO=1 go test -run TestRaceEventQueueBoundedAssumption
  ./platform/darwin`).
