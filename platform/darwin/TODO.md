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

## Next steps
- Run the darwin tests on real hardware (README "Tests on a Mac").
- Zero-copy presenting through an IOSurface-backed CALayer.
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
