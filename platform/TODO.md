# platform — status and known gaps

## Backend selection
`platform.Open` (platform/open_unix.go; per-OS files for windows/darwin):
`$BROWSER_PLATFORM=x11|wayland` forces a backend; otherwise Wayland when
`$WAYLAND_DISPLAY` is set and the compositor accepts the connection, else X11
when `$DISPLAY` is set, else `ErrNoDisplay`. On X11 the size passed to Open
is device pixels, on Wayland logical pixels.

## Optional interfaces (type-assert on platform.Window)
| Interface | x11 | wayland | headless |
|---|---|---|---|
| `Clipboard` (Read/WriteClipboard) | CLIPBOARD, INCR both ways | wl_data_device | yes |
| `PrimarySelection` (Read/WritePrimary) | PRIMARY | zwp_primary_selection_v1 (if offered) | no |
| `Scaler` (ScaleFactor) + `ScaleEvent` | Xft.dpi/96, `$BROWSER_SCALE` | output scale / preferred_buffer_scale / fractional-scale-v1 | no |
| `Fullscreener` (SetFullscreen, IsFullscreen) | _NET_WM_STATE (or resize to screen without a WM) | xdg_toplevel.set_fullscreen | no |
| `Iconer` (SetIcon) | _NET_WM_ICON (default globe) | no (app_id "browser-go" instead) | no |

Coordinates, Size(), wheel pixel deltas and Present are always device
pixels; `ScaleFactor()` is device px per CSS px. See ui/TODO.md
"Requests from platform" for how the ui should use these.

## Requests from netload (preferred languages)
- Done: `platform.PreferredLanguages()` (locale_darwin.go: `[NSLocale
  preferredLanguages]` via platform/darwin; nil elsewhere, where netload
  reads LANGUAGE/LC_ALL/LC_MESSAGES/LANG or the Windows UI languages).
  cmd/browser feeds it to `netload.SetSystemLanguages` for the GUI. Not yet
  verified on a real Mac (a lab host VM): check a French macOS gets
  navigator.languages `fr-FR,fr,en-US,en`.

## Shared internals
- `platform/internal/pixconv`: RGBA → BGRX / XRGB row conversion (x11,
  wayland, windows, darwin).
- `platform/internal/shmfile`: sealed memfd creation (wayland wl_shm, x11
  MIT-SHM).
- `platform/internal/keysym`: keysym <-> Unicode, keysym names (generated
  from keysymdef.h + XF86keysym.h), DOM key values, evdev -> DOM code.
- `platform/internal/compose`: Compose file parser + sequence state machine
  (`$XCOMPOSEFILE`, `~/.XCompose`, locale file via compose.dir, fallback
  en_US.UTF-8), bounded size/depth/sequences; used by x11 and wayland.
- `platform/internal/xkb`: XKB text keymap parser/evaluator (keycodes,
  types, compat interprets for vmod mapping, symbols, modifier_map, groups,
  Lock capitalization); used by wayland.

## Running the integration tests
Tests never touch `$DISPLAY` or `$WAYLAND_DISPLAY`; they run only against an
explicitly named private test server:

    Xvfb :91 -screen 0 1280x800x24 -nolisten tcp &
    BROWSER_X11_TEST_DISPLAY=:91 go test ./platform/x11/

    weston --backend=headless --socket=wayland-browsergo-test --idle-time=0 --no-config &
    BROWSER_WAYLAND_TEST_DISPLAY=wayland-browsergo-test go test ./platform/wayland/ ./platform/
    # HiDPI: add --scale=2 to weston and BROWSER_WAYLAND_TEST_SCALE=2

Auth/TCP test (MIT-MAGIC-COOKIE-1 via a private Xauthority file):

    xauth -f /tmp/xa add :92 MIT-MAGIC-COOKIE-1 0123456789abcdef0123456789abcdef
    Xvfb :92 -auth /tmp/xa -listen tcp &
    BROWSER_X11_TEST_AUTH_DISPLAY=:92 BROWSER_X11_TEST_XAUTH=/tmp/xa go test ./platform/x11/

The Wayland package also has an in-process fake compositor (fake_test.go)
that always runs: input, keymaps over fds, compose, clipboard/primary,
scales, frame pacing and hostile-compositor tests.

Set `BROWSER_X11_QUIET=1` / `BROWSER_WAYLAND_QUIET=1` to silence logging,
`BROWSER_WAYLAND_DEBUG=1` to log every Wayland event.

## Known gaps (x11)
- Compose/dead keys come from the system Compose file, parsed once per
  process. No XIM / input method servers, so no CJK input.
- Keymap updates follow XKB new-keyboard and map-change events when XKB is
  on (core MappingNotify otherwise). The core keymap is still read with
  GetKeyboardMapping; no full XKB interpretation. KeyEvent.Code assumes
  evdev keycodes (Xorg, Xvfb, Xwayland).
- No XInput2: no smooth/high-resolution scrolling, no touch, no tablet
  pressure. Wheel = 48px per notch (DeltaPixel).
- HiDPI: `ScaleFactor()` = Xft.dpi/96 from RESOURCE_MANAGER (clamped 0.5–8,
  `$BROWSER_SCALE` overrides); live changes emit `ScaleEvent`. RANDR
  per-monitor DPI is not used.
- Presentation (shm.go): MIT-SHM on local (unix socket) servers: a sealed
  memfd via ShmAttachFd (MIT-SHM 1.2), else SysV shmget/shmat (amd64, arm64,
  arm, loong64, mips64x, riscv64), else PutImage (TCP/remote, extension
  missing, attach refused, any X error or fault). Two segments alternate;
  each ShmPutImage is sent checked (GetInputFocus fence) and confirmed
  before its segment is rewritten. Pixels are converted straight into the
  segment (platform/internal/pixconv, two pixels per 64-bit word). A failed
  ShmPutImage turns shm off and reports the rect as an ExposeEvent.
  `BROWSER_X11_NOSHM=1` forces PutImage. Full-window Present at 1280x800:
  5–7 ms with the old PutImage path, ~1.5 ms with shm (2560x1600: 20–25 ms
  → ~5 ms); measure with TestX11PresentTiming (BROWSER_X11_TIMING=1).
- No CopyArea scrolling yet: a scrolled frame re-sends the whole viewport
  (see engine/TODO.md "Scroll presentation" for what it would need).
- Clipboard: CLIPBOARD and PRIMARY with UTF8_STRING/STRING/TEXT/TARGETS and
  INCR both ways. Reads capped at 4 MiB for a single property and 64 MiB
  over INCR; served text up to 64 MiB; at most 8 concurrent INCR sends, idle
  ones dropped after 10 s. No drag and drop (XDND). A stale SelectionClear
  arriving after we re-take a selection still clears ownership.
- Cursors come from the core "cursor" font only (no Xcursor themes / ARGB
  cursors).
- Window icon: default globe in `_NET_WM_ICON` (16/32/48); no WM_HINTS icon
  pixmap. Fullscreen via the WM (or resize-to-screen without one); no
  maximize/minimize or move/resize API.
- Single top-level window per connection.
- Visuals: TrueColor/DirectColor 15/16/24/32-bit only (no PseudoColor).

## Known gaps (wayland)
- Linux only (memfd/SCM_RIGHTS); `WAYLAND_SOCKET` (inherited fd) unsupported.
- No input method (zwp_text_input_v3); if added, reuse ptypes/ime.go's
  CompositionEvent/TextInput. Compose works via the Compose file.
- Key repeat is client-side (repeat_info); wl_keyboard v10 compositor-side
  repeat is not bound (seat is bound at v8).
- No client-side decorations: with xdg-decoration we request server-side;
  without it (weston, GNOME) the window has no title bar/borders.
- No touch, tablet, pointer constraints, relative pointer, drag and drop or
  xdg-activation; no window icon protocol (xdg-toplevel-icon).
- Drawn fallback cursors are simple black/white shapes (no cursor theme
  loading); cursor-shape-v1 is used when offered.
- shm only (no dmabuf); one wl_shm_pool per buffer, at most 3 buffers.
  Present defers the commit while a frame callback is outstanding (pacing);
  if the compositor never answers frame callbacks, commits resume after 1s.
- After `xdg_toplevel.configure` with a new size, the compositor waits for
  the ui to Present a frame of the new size.
- XKB: no actions (the compositor tracks modifier state), no Ctrl
  transformation, groups always wrap; `include` is not resolved (compiled
  keymaps never contain it).

## Notes for other packages
- KeyEvent.Text is the inserted text (empty when Ctrl/Alt/Meta held, and for
  dead/compose keys mid-sequence: Key "Dead"/"Compose"); there is no
  separate text-input event. Engine should insert Text on keydown.
- Present treats image coordinates as window coordinates and ignores alpha.
- ExposeEvent: the backend keeps no copy of the window contents; repaint
  (or re-Present the back buffer) for the given rect.

## Windows backend (platform/windows)
Pure Go over `syscall` (user32/gdi32/imm32/kernel32/shcore); no
golang.org/x/sys. Implementation files are `//go:build windows`; the
portable parts (key tables, event queue, icon/scale helpers) are unit-tested
on every OS.

Design: one locked OS thread per window runs the message loop; the window
procedure never blocks (events go into a coalescing queue, bounded at 16384,
drained into Events by a goroutine); calls that need the window thread are
queued and woken with PostMessage(WM_APP+1). Present converts the dirty
rect to BGRA in a persistent DIB section, then InvalidateRect+UpdateWindow
repaints it via BitBlt in WM_PAINT (synchronous, returns after the paint).
Expose repaints come from the DIB; ExposeEvent is only sent for areas never
presented (e.g. after enlarging). Panics in the window procedure or queued
calls are recovered (counted) and the loop continues.

Optional interfaces: Clipboard (CF_UNICODETEXT, CRLF<->LF, process-wide
mutex), Scaler (GetDpiForWindow/96, WM_DPICHANGED → ScaleEvent + suggested
rect; $BROWSER_SCALE overrides), Fullscreener (borderless monitor-sized
window, placement restored), Iconer (CreateIconIndirect; default generated
globe icon), TextInput (IMM32; see ptypes/ime.go for the CompositionEvent
protocol).

Running the integration tests under wine (private Xvfb, never :0):

    Xvfb :87 -screen 0 1280x800x24 -nolisten tcp &
    GOOS=windows go test -c -o win.test.exe ./platform/windows
    DISPLAY=:87 WINEPREFIX=/path/to/prefix wine win.test.exe -test.v

On real Windows run win.test.exe from an interactive session (SendInput
tests skip when the window cannot be brought to the foreground).

### Known gaps (windows)
- No TSF (Text Services Framework) integration: IMEs are used through IMM32
  (TSF's IMM32 compatibility layer on modern Windows); no reconversion
  (WM_IME_REQUEST/IMR_RECONVERTSTRING), no IME_COMPOSITIONSTRING clause /
  attribute info (CompositionEvent has no clause styling), and no
  SelLen/target-clause reporting.
- Dead keys rely on TranslateMessage; a dead key followed by a
  non-combining key yields Key "´x" (both characters) on that key-down.
- Key values for Ctrl+Shift+digit/punctuation shortcuts come from
  MapVirtualKey (unshifted character), e.g. Ctrl+Shift+1 → Key "1".
- No WM_POINTER (pen/touch) or precision-touchpad gestures beyond what
  Windows synthesizes as mouse/wheel messages; no drag and drop (OLE).
- No PRIMARY selection (does not exist on Windows); no programmatic
  move/resize API; no min-size (WM_GETMINMAXINFO) policy.
- Cursors are stock IDC_* cursors (CursorGrab uses IDC_HAND).
- No DPI-aware non-client metrics for the initial window before it is
  created on its final monitor (the frame is re-adjusted right after
  creation using the window's actual DPI).
- No application manifest/resources (.syso): DPI awareness is set at
  runtime with SetProcessDpiAwarenessContext; the executable has no embedded
  icon (the window icon is set at runtime) and no version info.
- IME verification: the IMM32 path (WM_IME_* handling, result/preedit
  strings, KeyEvent commit) was verified on Windows 11 and wine by driving
  the input context with ImmSetCompositionStringW. Typing through the
  Microsoft Japanese IME end to end is NOT yet verified: in the test VM
  the IME (installed without its language features, no network) did not
  compose in a stock EDIT control either. The window thread initializes a
  COM STA (CoInitializeEx), which TSF-based IMEs need for IMM32 apps.

## Requests from engine: OS drag and drop

The engine implements HTML drag and drop inside a page (engine/dnd.go).
Dragging out of or into the window needs backend support (XDND on X11,
wl_data_device on Wayland, OLE IDropTarget/IDropSource on Windows,
NSDraggingDestination/NSDraggingSource on macOS): an event for an external
drag entering/moving over/leaving/dropping on the window (with the offered
MIME types and, on drop, text/uri-list/plain data), and a call to start an
OS drag with plain text/URL data when a page drag leaves the window.

## Trackpad pinch as Ctrl+wheel (dogfix ctrl-wheel-not-delivered, 2026-12-23)
The UI asks the page before zooming on Ctrl+wheel, and pinch must arrive the same way (as in browsers).
Done: macOS `magnifyWithEvent:` -> WheelEvent with ModCtrl, DY = -100*ln(1+magnification) device px
(`darwin.MagnifyDelta`, Chrome's mapping); Windows WM_MOUSEWHEEL with MK_CONTROL sets ModCtrl even when
the Ctrl key state does not show it (precision touchpad pinch). Gaps: Wayland has no
zwp_pointer_gestures_v1 pinch support, X11 no XInput 2.4 gesture events (only real Ctrl+wheel zooms
there); Windows WM_GESTURE/pointer-input pinch (non-precision touchpads, touch screens) is not handled;
macOS smart zoom (two-finger double tap) is not mapped. Nothing checked on real hardware yet.
