# ui — TODO

## Status of the platform / netload requests (2026-12-22)

Done (ui/browser.go, ui/features.go, ui/omnibox.go, cmd/browser):
- HiDPI: `platform.Scaler` sets the UI scale and the default page zoom
  (`Config.DPR <= 0`; `-dpr` overrides it); chrome is drawn through a
  scale transform, `b.ch` is the chrome height in device px; zoom steps
  are relative to the default zoom; `ScaleEvent` rescales every tab.
- Fullscreen: F11 (⌃⌘F on macOS), page Fullscreen API (`OnFullscreen` →
  `Fullscreener.SetFullscreen`), Escape leaves fullscreen; the state is
  read back after each ResizeEvent (plus a delayed re-check) and the
  chrome is hidden while fullscreen. Windows without `Fullscreener` get
  an in-window fullscreen.
- PRIMARY: address-bar selections are written (goroutine); middle-click
  pastes into the address bar (read off the UI loop). Page selections and
  middle-click paste into fields are done by the engine (`Config.Primary`).
- Window icon: the active tab's favicon (`OnFavicon`) via `platform.Iconer`;
  favicons are also drawn in the tabs.
- IME: `SetPreeditInline(true)`; `SetTextInputRect` follows the address-bar
  caret or the page caret (`OnCaretRect`); the address bar draws the
  preedit itself, page compositions go to the engine.
- macOS: GUI runs in `platform.RunMain`, ⌘ is the accelerator for browser
  shortcuts (Ctrl+Tab stays Ctrl).
- `Process`/`Dead`/`Compose` keys insert nothing in the address bar.
- Paths: `ClassifyInput` recognises local paths (incl. Windows drive, UNC,
  `.\`, `..\`) before the scheme and search rules and converts them with
  `netload.FilePathToURL`; the existing-file branch and `engine.FixupURL`
  use it too.
- Profile: `Config.Profile` (`-profile DIR`, `-private`, ErrLocked →
  in-memory fallback), Ctrl+D / star toggles a bookmark, Ctrl+H
  about:history, Ctrl+Shift+O about:bookmarks, Ctrl+Shift+Delete
  about:settings (clear browsing data).

## Left

- Window size at `platform.Open` is not multiplied by the scale on X11 and
  Windows (device-pixel backends), so a 2x window opens small.
- No address-bar suggestions dropdown (`prof.History().Search(text, 8)` and
  bookmarks are available).
- macOS: the engine's text-editing shortcuts (engine/edit.go, input.go)
  still use Ctrl; ⌘ / Option word and line movement are not mapped.
- Wayland has no icon request (packaging: `browser-go.desktop` with Icon=).
- The bookmark star has no editor (title/folder); Ctrl+D toggles.

## Race/flake findings (lab)

Status: fixed. `closeTab` and Run's final close go through `closePage`
(tracked in `Browser.closing`); Run waits for all closed pages' loops to
exit (bounded by `pageCloseWait`, 5 s) before returning.

`go test -race ./ui` is clean (also 10x with -cpu 1,2,8), and the headless
stress test (`TestStressUIHeadless` in engine/stress_test.go: 4-12 GUI
instances driven with random tab/navigation/zoom/resize/mouse/key input,
then Ctrl+Q or the window closed under the UI) found no race, deadlock or
panic in ui. Only finding: `closeTab` uses `go t.page.Close()`, so when
the last tab is closed `Run` returns before that page has shut down (its
loop goroutine is still running for a moment). Close the remaining
page(s) synchronously before returning from Run. The goroutines leaked
after Run in that test are the WebSocket leak filed in webapi/TODO.md.


---
## Security review requests (2026-12-22, from SECURITY_STATUS.md top 10)
- [Top 3] DONE (navui.go): the address bar follows engine OnURL (committed or pending browser-initiated URL), with a ticker repair for dropped posts.
- [Top 8] DONE: "<host> is now full screen. Press Esc to exit full screen" bubble for 3.5 s on every fullscreen entry; Escape always leaves fullscreen.
- Next tier DONE: tab-modal alert/confirm/prompt overlay (dialog.go) with "Prevent this page from creating additional dialogs"; console text escaped with engine.TerminalSafe. Open: IME composition is not routed to a prompt() field; dialogs have no keyboard focus ring for OK/Cancel (Enter/Escape only).

---
## Independent review (Neon) findings (2026-12-23)
Regression tests in `ui/neon_review_test.go` (each failed before its fix);
engine side in engine/TODO.md.
- 2 Fullscreen notice: FIXED. `pageFullscreen` names the origin passed by
  `engine.Config.OnFullscreen`, never `t.url`. `TestNeonUIFullscreenNoticeNamesDocument`.
- 4 Address bar via UI queue saturation: FIXED. The ambiguous-input DNS
  result goes through `postUser` (never dropped); text shown ahead of the
  engine (`setAddrOptimistic`: Enter, internal pages, page-opened tabs) is
  replaced by the engine's URL by the ticker once the engine reported a
  URL after it, even if that post was dropped; OnHistory state is repaired
  like OnURL. `TestNeonUIAmbiguousLookupNotDropped`,
  `TestNeonUIOptimisticAddressRepaired`.
- 6 UI freeze on huge URLs/titles/status: FIXED. Address-bar text from
  the engine is clipped to 4096 runes (Enter on the unedited clipped text
  navigates to the full URL), titles to 1024, status to 2048, tab titles
  from URLs to 1024, and `painter.text` never shapes more than 8192 runes.
  `TestNeonUIHugeURLAndTitle`.
- Other findings (1, 3, 5, 7-12, S1) are engine-only.

## Ctrl+wheel goes to the page first (dogfix ctrl-wheel-not-delivered, 2026-12-23)
Done: `wheelzoom.go` sends Ctrl/accel+wheel to the page (`engine.Page.SendZoomWheel`) and zooms only
when the page did not cancel it, or did not answer within `wheelZoomTimeout` (300 ms; the late answer is
ignored). Small deltas (pinch, high-resolution wheels) accumulate to one step per 20 chrome px.
`TestUICtrlWheelGoesToPage`. Left:
- Browser zoom stays discrete (the zoom steps), not continuous with the pinch scale as in Chromium.
- Unlike Chromium we always wait for the page's answer (up to the timeout), even when it has no
  non-passive wheel listener; an engine query "any blocking wheel listener under the pointer" would let
  the UI zoom at once on such pages.
- Ctrl+wheel over the toolbar still zooms (Chromium ignores it there).

## Requests from platform (present-perf agent, 2026-12-23)
- Present runs on the ui goroutine (render → win.Present), so its cost adds to every frame's
  input-to-pixels latency and delays the next input/frame there (not the engine goroutine). X11 now
  uses MIT-SHM (~1.5 ms per full 1280x800 frame, was 5–7 ms). Each page frame is still copied twice
  before Present: OnFrame copies the dirty rect into t.img (engine goroutine, under t.mu), and
  paintPage/paintPageRect copies it into b.buf. Presenting page rects from t.img directly would need
  an offset-aware Present (image origin ≠ window origin); not worth it until scroll latency is low.
  See engine/TODO.md "Scroll presentation" for CopyArea scrolling.
- A failed MIT-SHM frame comes back as an ExposeEvent (repaint), like a server expose.

