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
| `WriteClipboardImage(png []byte)` (ui "Copy image") | CLIPBOARD as image/png (TARGETS + image/png, INCR) | wl_data_source (image/png) | no |
| `PrimarySelection` (Read/WritePrimary) | PRIMARY | zwp_primary_selection_v1 (if offered) | no |
| `Scaler` (ScaleFactor) + `ScaleEvent` | Xft.dpi/96, `$BROWSER_SCALE` | output scale / preferred_buffer_scale / fractional-scale-v1 | no |
| `Fullscreener` (SetFullscreen, IsFullscreen) | _NET_WM_STATE (or resize to screen without a WM) | xdg_toplevel.set_fullscreen | no |
| `Iconer` (SetIcon) | _NET_WM_ICON (default globe) | xdg-toplevel-icon-v1 (plus app_id "org.ombrine.Ombrine") | no |
| `ColorSchemer` (ColorScheme, SetColorSchemeHandler) | no: use `platform.SystemColorScheme(win)` (XDG portal over D-Bus) | same | yes (`SetColorScheme` triggers it in tests) |
| `TitleBarThemer` (SetTitleBarDark) | `_GTK_THEME_VARIANT` dark/light | no (client-side decorations follow the compositor) | records it (`TitleBarDark`) |

Windows: `ColorSchemer` reads HKCU\...\Personalize\AppsUseLightTheme and
follows WM_SETTINGCHANGE "ImmersiveColorSet"; `TitleBarThemer` sets
DWMWA_USE_IMMERSIVE_DARK_MODE (20, falling back to 19). macOS:
`ColorSchemer` reads NSApp.effectiveAppearance (Aqua/DarkAqua), refreshed
by AppleInterfaceThemeChangedNotification and
-viewDidChangeEffectiveAppearance; `TitleBarThemer` sets the NSWindow's
appearance. `platform.SystemColorScheme(win)` returns the window when it
implements ColorSchemer, else the portal watcher (Linux/BSD, 1 s timeout,
no preference without a portal); `$BROWSER_COLOR_SCHEME=light|dark`
overrides everything (tests, screenshots). Neither Windows nor macOS
backend has been run on a real machine yet (cross-compiled and vetted
only).

Coordinates, Size(), wheel pixel deltas and Present are always device
pixels; `ScaleFactor()` is device px per CSS px. See ui/TODO.md
"Requests from platform" for how the ui should use these.

## Requests from ui (session restore, 2026-12-23)
- Done (stale-done, verified 2026-12-25): `OpenWith` (`OpenOptions{X, Y,
  HasPos, Maximized}`) and `Placer` (`Placement()`) in
  `platform/placement.go` are implemented across X11, Wayland, Windows
  and macOS (and wired in `ui/winstate.go`). Still open: `Open(w, h)`
  units still differ by backend (X11/Windows device px, Wayland/macOS
  logical px).

## Requests from netload (preferred languages)
- Done: `platform.PreferredLanguages()` (locale_darwin.go: `[NSLocale
  preferredLanguages]` via platform/darwin; nil elsewhere, where netload
  reads LANGUAGE/LC_ALL/LC_MESSAGES/LANG or the Windows UI languages).
  cmd/browser feeds it to `netload.SetSystemLanguages` for the GUI.
  Verified on macOS 26 (2026-12-23): AppleLanguages (fr-FR, en-US) gives
  navigator.languages `fr-FR,fr,en-US,en`. On Windows 11 the list follows
  the display language (GetUserPreferredUILanguages), as Chromium does: a
  user language list fr-FR,en-US plus fr-FR regional format, without the
  French language pack, still gives `en-US,en`.

## Shared internals
- `platform/internal/pixconv`: RGBA → BGRX / XRGB row conversion (x11,
  wayland, windows, darwin).
- `platform/internal/shmfile`: sealed memfd creation (wayland wl_shm, x11
  MIT-SHM).
- `platform/internal/keysym`: keysym <-> Unicode, keysym names (generated
  from keysymdef.h + XF86keysym.h), DOM key values, evdev -> DOM code.
  names_table.go and ucs_table.go have no generator in the tree. Source:
  xorgproto's include/X11/keysymdef.h and XF86keysym.h (Open Group / DEC
  notices, see THIRD_PARTY_NOTICES.md; /usr/include/X11 on Debian). Checked
  against Debian 13's headers (2026-12-24), these rules reproduce the data
  exactly: nameTable is every `#define XK_<name>` / `XF86XK_<name>` (XF86
  names keep an XF86 prefix; `_EVDEVK(n)` is 0x10081000+n), sorted by name;
  canonicalNames is, per value, the first name defined unless it is marked
  "deprecated alias" (guillemotleft, masculine, dead_small_schwa, ...);
  keysymUCS maps each keysym outside 0x01000100-0x0110FFFF to the first
  `U+XXXX` of its comment (`/* U+...`, `/*<U+...>*/` or `/*(U+...)*/`). A
  `//go:build ignore` gen_tables.go doing this is a small follow-up.
- `platform/internal/compose`: Compose file parser + sequence state machine
  (`$XCOMPOSEFILE`, `~/.XCompose`, locale file via compose.dir, fallback
  en_US.UTF-8), bounded size/depth/sequences; used by x11 and wayland.
- `platform/internal/xcursor`: Xcursor file parser (bounded, fuzzed;
  libXcursor's nominal size choice), theme search path ($XCURSOR_PATH or
  ~/.local/share/icons, ~/.icons, $XDG_DATA_DIRS/icons, /usr/share/pixmaps),
  Inherits= chains (depth ≤ 10, cycle-safe, then "default"), CSS keyword →
  theme names with legacy aliases, settings priority; used by x11 and
  wayland.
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
- XInput2 (xinput2.go) only for smooth/high-resolution scrolling, and only
  with `$BROWSER_USE_XINPUT2=1`; no touch, no tablet pressure. Wheel = 48px
  per notch (DeltaPixel).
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
  ones dropped after 10 s. Drops via XDND (xdnd.go); no drag source.
  Done (2026-12-25): stale SelectionClear events (sequence <
  SetSelectionOwner's sequence) no longer clear ownership.
- Cursors are themed ARGB cursors like libXcursor's (xcursor.go,
  platform/internal/xcursor): theme from $XCURSOR_THEME, the Xcursor.theme
  resource, else "default"; size from $XCURSOR_SIZE, Xcursor.size,
  Xft.dpi×16/72, else 24 (device px); uploaded as RENDER ARGB32 pictures
  (RenderCreateCursor; RenderCreateAnimCursor for animated ones with RENDER
  ≥ 0.8). A RESOURCE_MANAGER change of theme/size recreates them. Without
  RENDER/ARGB32/depth-32 pixmaps, or a shape missing from the theme chain,
  the core "cursor" font glyphs are used. `BROWSER_XCURSOR=0` forces the
  glyphs (the font lacks copy/alias/zoom/context-menu: arrow).
- `ptypes.Cursor` has one kind per CSS cursor keyword (35; the first 15
  values are the original ones, the rest appended); `Cursor.String()` is the
  keyword and `CursorFromCSS` its inverse. Tables per backend: x11 theme
  names (xcursor.Names) + glyphs, wayland cursor-shape-v1 enum + drawn
  fallback (`drawnAs`), windows closest stock IDC_* (no stock copy, alias,
  zoom, context-menu: IDC_ARROW; grabbing: IDC_SIZEALL), darwin NSCursor
  selectors (private ones only behind respondsToSelector: with a public
  fallback last), web the CSS keyword itself.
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
- Client-side decorations (stale-done, verified 2026-12-25): with
  xdg-decoration we request server-side; without it (weston, GNOME)
  `WindowFramer` (`csd.go`) drives client-side window controls.
- No touch, tablet, pointer constraints, relative pointer, drag source
  (drops are handled, dnd.go) or xdg-activation. Window icons via
  xdg-toplevel-icon-v1 are done (`icon.go`, stale-done verified 2026-12-25).
- Cursors: cursor-shape-v1 when offered (the compositor draws its theme at
  the right size). Otherwise the Xcursor theme ($XCURSOR_THEME, else
  "default") at $XCURSOR_SIZE (else 24) × buffer scale, first frame only (no
  animation), on our own surface with set_buffer_scale; drawn black/white
  shapes when the theme lacks a shape. Only the environment is read: a
  follow-up could ask the settings portal for GNOME's
  org.gnome.desktop.interface cursor-theme/cursor-size.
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
  Windows synthesizes as mouse/wheel messages. Drops from other apps are
  received (see "Windows file dialogs and drops" below); no drags out (IDropSource).
- No PRIMARY selection (does not exist on Windows); no programmatic
  move/resize API; no min-size (WM_GETMINMAXINFO) policy.
- Cursors are stock IDC_* cursors (CursorGrab uses IDC_HAND; kinds without a
  stock cursor use the closest: see "Known gaps (x11)" for the table).
- Screen capture: monitors use Windows.Graphics.Capture, then DXGI
  duplication, then GDI, with a blank-frame probe (capture_blank.go) that
  hands over when a path shows only black while GDI sees the desktop.
  Windows are still captured with PrintWindow only (no WGC CreateForWindow
  yet: it would need the yellow border policy and resize handling). The
  WGC border can only be switched off where Windows allows it for
  unpackaged apps (IGraphicsCaptureSession3; no RequestAccessAsync).
- No DPI-aware non-client metrics for the initial window before it is
  created on its final monitor (the frame is re-adjusted right after
  creation using the window's actual DPI).
- Application resources (.syso): exe icon is done (`cmd/mkicons` writes
  `cmd/browser/rsrc_windows_*.syso`, stale-done verified 2026-12-25);
  DPI awareness is set at runtime with SetProcessDpiAwarenessContext; no
  embedded manifest or version info yet.
- IME verification: the IMM32 path (WM_IME_* handling, result/preedit
  strings, KeyEvent commit) was verified on Windows 11 and wine by driving
  the input context with ImmSetCompositionStringW. Typing through the
  Microsoft Japanese IME end to end is NOT yet verified: in the test VM
  the IME (installed without its language features, no network) did not
  compose in a stock EDIT control either. The window thread initializes a
  COM STA (CoInitializeEx), which TSF-based IMEs need for IMM32 apps.

### UI Automation provider (uia_*.go, 2026-12-23)
`(*windows.Window).SetAccessibility(hub, appName)` (reached through
`platform.StartAccessibility`) answers WM_GETOBJECT(UiaRootObjectId) with a
fragment root for the a11y hub's root tree; every node gets a provider
object (heap memory, vtables of syscall callbacks, refcounted, every `this`
validated against a registry). Navigation follows grafted trees
(Node.ChildTree / Hub.Host). Properties: name, control type, localized
type, help/full description, ids, focus/enabled/offscreen/password,
required/valid, aria role/properties, levels, set position, landmarks,
live setting, labeled-by/controller-for/described-by/flows-to. Patterns:
Invoke, Value, RangeValue, Toggle, ExpandCollapse, SelectionItem,
Selection, ScrollItem. Events (queued, raised on the window thread):
focus, property changes (name, value, toggle, expand, selected, enabled),
structure changed (children invalidated), selection, live region, alert,
menu open/close. The hub becomes Active on the first root request.
Doubles (ElementProviderFromPoint, RangeValue.SetValue) reach Go through
small generated thunks on amd64/arm64 (stack words on 386).
Verified: unit tests (portable), vtable-level tests, and a real
CUIAutomation client walking the tree, hit-testing and receiving focus
events, on Windows 11 (interactive session) and wine 10.
Gaps: no Text/TextRange pattern (Narrator's scan mode reads names and
values only, no caret/text navigation inside documents), no Grid/Table
patterns, no MSAA/IAccessible fallback, AutomationId is "tree.node" (the
model has no DOM id), Narrator/NVDA not tried by hand.

## Requests from engine: OS drag and drop

The engine implements HTML drag and drop inside a page (engine/dnd.go).
Dragging out of or into the window needs backend support (XDND on X11,
wl_data_device on Wayland, OLE IDropTarget/IDropSource on Windows,
NSDraggingDestination/NSDraggingSource on macOS): an event for an external
drag entering/moving over/leaving/dropping on the window (with the offered
MIME types and, on drop, text/uri-list/plain data), and a call to start an
OS drag with plain text/URL data when a page drag leaves the window.
Drops INTO the window: done on every backend (2026-12-23): `platform.DragEvent`
(ptypes/files.go) → ui/filedialogs.go → `engine.Page.ExternalDrag` (DataTransfer
files at drop, file inputs take dropped files). Still open: starting an OS drag
when a page drag leaves the window, and the drop effect following the page.

## Trackpad pinch as Ctrl+wheel (dogfix ctrl-wheel-not-delivered, 2026-12-23)
The UI asks the page before zooming on Ctrl+wheel, and pinch must arrive the same way (as in browsers).
Done: macOS `magnifyWithEvent:` -> WheelEvent with ModCtrl, DY = -100*ln(1+magnification) device px
(`darwin.MagnifyDelta`, Chrome's mapping); Windows WM_MOUSEWHEEL with MK_CONTROL sets ModCtrl even when
the Ctrl key state does not show it (precision touchpad pinch). Gaps: Wayland has no
zwp_pointer_gestures_v1 pinch support, X11 no XInput 2.4 gesture events (only real Ctrl+wheel zooms
there); Windows WM_GESTURE/pointer-input pinch (non-precision touchpads, touch screens) is not handled;
macOS smart zoom (two-finger double tap) is not mapped. Nothing checked on real hardware yet.

## Shared D-Bus client: platform/internal/dbus (2026-12-23)
Pure-Go D-Bus client and object server for platform code (color scheme via
the XDG portal, AT-SPI on the accessibility bus, Secret Service). Importable
from `browser/platform/...` only. Unix socket transport, SASL EXTERNAL,
little-endian sending (big-endian received too), no fd passing. Tested
against a fake bus (`platform/internal/dbus/dbustest`, also usable by your
tests) including hostile peers, fuzzed (`FuzzReadMessage`, `FuzzUnmarshal`),
and against a real dbus-daemon + xdg-desktop-portal
(`BROWSER_DBUS_REAL=1 go test ./platform/internal/dbus -run Real -v`).

API (see the package comment for the Go <-> wire type mapping):
```go
c, err := dbus.SessionBus(ctx, nil)                 // $DBUS_SESSION_BUS_ADDRESS, else $XDG_RUNTIME_DIR/bus
c, err := dbus.Dial(ctx, "unix:path=/x", &dbus.Options{...}) // any address, e.g. the a11y bus from org.a11y.Bus.GetAddress
c.UniqueName(); c.Close(); <-c.Done(); c.Err()
r, err := c.Call(ctx, dest, path, iface, member, "ss", a, b) // r.Body []any, r.Signature; error reply -> *dbus.Error{Name, Body}
v, err := c.GetProperty(ctx, dest, path, iface, prop)        // dbus.Variant{Sig, Value}
sub, err := c.Subscribe(ctx, dbus.MatchRule{Sender, Path, PathNamespace, Interface, Member, Args: map[int]string{0: "x"}})
for m := range sub.C() { ... }; sub.Close()                   // AddMatch/RemoveMatch; 64-deep buffer, drops counted
c.Export(path, iface, func(m *dbus.Message) (dbus.Signature, []any, error) {...}) // iface "" = any
c.ExportSubtree(prefix, handler)                             // every path under prefix (AT-SPI object trees)
c.Emit(path, iface, member, sig, args...)                    // signals
c.RequestName(ctx, name, flags)
```
Values: basic Go types (byte, bool, int16, uint16, int32, uint32, int64,
uint64, float64, string, dbus.ObjectPath, dbus.Signature), dbus.Variant
(dbus.MakeVariant infers the signature), dbus.Struct, []dbus.DictEntry;
decoded arrays are []any (ay is []byte), dicts []dbus.DictEntry. Encoding
also takes typed slices and map[string]Variant/any/string/uint32.

Limits: received messages <= 4 MiB (Options.MaxMessageSize; larger closes the
connection), nesting depth 64 (32 arrays/32 structs), <= 262144 decoded
values per message, strings/paths/signatures/names validated, malformed but
well-framed messages are skipped. Timeouts: handshake+Hello 5 s
(Options.AuthTimeout), calls 10 s unless ctx has a deadline
(Options.CallTimeout), writes 5 s (then the connection closes). Incoming
method calls run one at a time on a dispatch goroutine (128 queued, then
LimitsExceeded errors); handler panics become Failed errors; Peer.Ping is
built in; Introspect and Properties are up to the handler. Client-side
signal filtering compares Sender only for unique names (the bus filters
well-known senders).
Not done: tcp/nonce-tcp transports, fd passing, ANONYMOUS auth.

## Accessibility display preferences (a11yprefs*.go, 2026-12-23)
`platform.AccessibilityPreferences()` / `WatchAccessibilityPreferences(fn)`
report reduced motion, reduced transparency, contrast and forced colors
(with the OS palette when there is one); the ui feeds them to
engine.MediaPrefs. Sources: Linux/BSD the XDG portal appearance
`contrast` / `reduced-motion` keys with GNOME `high-contrast` /
`enable-animations` as fallback (platform/internal/xdgportal/a11y.go, next
to the color-scheme watcher, own session-bus connection opened on first
use, SettingChanged coalesced); Windows SPI_GETHIGHCONTRAST (on: forced
colors + GetSysColor palette), SPI_GETCLIENTAREAANIMATION, Personalize
EnableTransparency, polled every 3 s; macOS NSWorkspace
accessibilityDisplayShould* (platform/darwin/a11yprefs_darwin.go), polled
every 3 s. Env overrides: BROWSER_REDUCED_MOTION, BROWSER_REDUCED_TRANSPARENCY,
BROWSER_CONTRAST, BROWSER_FORCED_COLORS.
Gaps: no WM_SETTINGCHANGE / NSWorkspace notification hooks (polling);
not checked on real Windows/macOS yet; Linux reports no forced colors
(as Chromium).

## Audio output (audio agent, 2026-12-23)
`platform.OpenAudio(AudioConfig{SampleRate, Channels, ChannelMask, Name,
TargetLatency})` returns an `AudioStream` (ptypes/audio.go): interleaved
float32 `Write` with backpressure, `Writable`, `Position` (frames played,
monotonic, extrapolated between server timing updates) for the A/V clock,
`Latency`, `Pause`/`Resume` (cork), `Flush`, `Drain`, `Close`, `Done`/`Err`
(server or device loss -> ErrAudioLost). `OpenAudioOrSilent` falls back to
`headless.NewAudioStream` (real-time silent clock) on ErrNoAudio.
- Linux/BSD: `platform/pulse`, PulseAudio native protocol over
  $PULSE_SERVER / $XDG_RUNTIME_DIR/pulse/native (PipeWire's pipewire-pulse
  too): cookie + SCM_CREDENTIALS auth, protocol v32 without SHM/memfd, one
  playback stream per connection, REQUEST flow control, GET_PLAYBACK_LATENCY
  polling (100 ms) for the clock, cork/flush/drain, stream-killed and
  disconnect handling; all server input bounded (packet caps, request
  timeouts, write deadlines). Verified against PulseAudio 17 and PipeWire
  (clock within 0.3% of nominal); fake-server tests include hostile servers;
  FuzzServerBytes (10M execs, clean).
- Windows: WASAPI shared mode (platform/windows/audio_windows.go); macOS:
  AudioQueue via purego (platform/darwin/audio_darwin.go): see those files.
- headless: `NewAudioStream` (silent, real time) and `NewManualAudioStream`
  (tests: Advance drives the clock, Recorded returns the samples).
Gaps: no device enumeration/selection (default sink only; PulseAudio moves
streams on default-sink changes by itself); no volume control through the
server (the pipeline scales samples).

## Keyring (platform/keyring, password manager)

- platform/darwin/keychain_darwin.go (Security.framework generic
  passwords through purego) serves platform/keyring; it is untested on a
  real Mac (built with GOOS=darwin only). A Keychain prompt on first
  access is expected for unsigned builds.
- Secret Service is tested against a fake bus and gnome-keyring
  (dbus-run-session, `BROWSER_KEYRING_REAL=1`); KWallet's and KeePassXC's
  Secret Service implementations are untested.
- DPAPI (dpapi_windows.go) is built with GOOS=windows only.

## AT-SPI2 bridge (platform/atspi, feat-a11y, 2026-12-23)
`platform.StartAccessibility(win, hub, opts)` on Linux/BSD runs `atspi.Start`:
accessibility bus from `$AT_SPI_BUS_ADDRESS` or org.a11y.Bus.GetAddress,
Socket.Embed with the registry, objects under /org/a11y/atspi/accessible
(`root` = application, `<tree>_<node>`, hyperlinks at `<tree>_<node>_h`
since libatspi caches proxies by path). Interfaces: Accessible, Application,
Component, Action, Text (lines from layout geometry through the
TextQuerier, cached per tree generation), EditableText, Value, Selection,
Hyperlink, Hypertext, Document, Collection (Orca's structural navigation
needs it). Text leaves are folded into their parent's hypertext as in
Chromium; web-content objects carry `toolkit:Chromium` so Orca uses its
Chromium web script. Events: focus (a WebView focus is redirected into the
page; background pages' focus is dropped), state, children, text
inserted/deleted, caret, selection, name/description/value/role,
announcements for live regions, busy + LoadComplete, active descendant,
window activate. `NO_AT_BRIDGE=1` disables. Checked with Orca 48 on a
headless Xvfb session (browse mode, headings/links navigation, line
reading, forms, live region) and a fake-bus test client.
Gaps: no Table/TableCell interfaces (Orca table navigation reads cells as
lines), no text attributes (font, spelling), the Cache interface answers
empty, selection across text leaves is clipped to the first leaf, the hub
is never set inactive when the screen reader quits, Wayland windows
have no ScreenPositioner (Wayland has no global window coordinates).
Done for X11 (2026-12-25): `*x11.Window` implements `ScreenPositioner`
via TranslateCoordinates.

## Image clipboard (featfix, 2026-12-23)
- Done (2026-12-25): `WriteClipboardImage(png []byte) error` is now
  implemented on all desktop backends: X11 (CLIPBOARD `image/png`, INCR),
  Wayland (`wl_data_source` offering `image/png`, fake-compositor tested),
  Windows (registered `"PNG"` + decoded `CF_DIB` via `imagecodec`), and
  macOS (`NSPasteboardTypePNG` / `"public.png"`). Windows and macOS need
  manual GUI verification on real OSes.

## Capture (videoconferencing seat CAPTURE, 2026-12-23)
API: `platform/internal/ptypes/capture.go` (types, errors, limits,
`BestVideoFormat`, `Watchers`, `CaptureClock`), re-exported and dispatched
by `platform/capture.go`: `Devices`, `WatchDevices`, `OpenCamera`,
`OpenAudioInput`, `ScreenCapture`, `RequestOSCapturePermission`, plus
`SetCaptureBackend` / `UseFakeCapture` to install synthetic devices.
Native backends: `capture_unix.go` (V4L2 `platform/v4l2`, PulseAudio record
in `platform/pulse`, X11 `platform/x11/capture*.go`, Wayland via the
ScreenCast portal + `platform/pipewire`), `capture_windows.go`
(`platform/windows/capture_*_windows.go`, `devices_windows.go`),
`capture_darwin.go` (`platform/darwin/capture_*_darwin.go`, `tcc_darwin.go`).
Status per backend is kept in the subsections below.

### Synthetic devices (platform/headless/capture.go)
- `fake-camera-0` (I420 bars + bouncing box, any size 16..4096 at 1..120
  fps, or a looped 4:2:0 .y4m), `fake-mic-0` (440 Hz tone, 1 kHz burst for
  the first 50 ms of every second, or a looped/resampled .wav),
  `fake-screen-0` / `fake-window-0` (BGRA scrolling text), `fake-speaker-0`
  (audio output, enumeration only). Labels are Chromium's fake-device labels.
- Frame counter + capture time (Unix ms) as a block code in the top-left
  corner: `headless.DrawMarker` / `ReadMarker` / `ReadMarkerBGRA` (cell =
  width/40, survives scaling and lossy coding). Use them in interop checks.
- Exact timing under `headless.ManualClock` (`WaitSleepers` to sync);
  `CaptureSet.Unplug/Plug/Deny` simulate hot-plug and OS revocation.
- Request for the cmd/browser owner: map Chromium's switches
  `--use-fake-device-for-media-stream`, `--use-file-for-fake-video-capture=`
  and `--use-file-for-fake-audio-capture=` to
  `platform.UseFakeCapture(headless.CaptureOptions{VideoFile, AudioFile})`
  before the first page loads (the engine owner does the same for headless
  test pages that opt in).

### V4L2 cameras (platform/v4l2, platform/internal/mjpeg)
- `v4l2.Devices()`, `v4l2.Open(id, want)`, `v4l2.Watch(fn)`: raw ioctls +
  mmap streaming (4 buffers), ppoll with a wake pipe so Close is immediate,
  stall restart (STREAMOFF/ON) after a 1 s poll timeout, at most 3 in a row,
  then ErrDeviceLost; ENODEV/EIO -> ErrDeviceLost. Single-planar capture
  only: YUYV, UYVY, NV12, NV21, YU12, YV12 (delivered as I420) as-is, MJPEG
  decoded to I420 by `platform/internal/mjpeg` (Annex K tables injected when
  the camera omits DHT; baseline only, <= 4 scans, SOF size must equal the
  negotiated size, <= 4096x2304).
- Ids: `v4l2:/dev/v4l/by-id/...` when udev made the link, else
  `v4l2:/dev/videoN`; Open also accepts `v4l2:/dev/videoN` for a by-id node.
  GroupID: sysfs path of the USB device without "/sys"
  (`/devices/pci0000:00/.../usb3/3-1`, interface component dropped), falling
  back to `v4l2-bus:<bus_info>`. The PulseAudio source backend should derive
  the same string from a source's `sysfs.path` property (strip from the
  "/sound/" component and the trailing USB interface `x-y:1.N`) so a
  webcam's microphone groups with its camera.
- Gaps: multi-planar-only devices (MIPI/libcamera) are skipped (they need the
  PipeWire camera portal); no V4L2 controls (exposure, zoom); stepwise /
  continuous sizes are offered as a fixed list of common sizes; MJPEG decode
  goes RGB-free through stdlib image/jpeg (one allocation per frame):
  switching to imagecodec needs a decode-into-YCbCr entry point (see the
  design's imagecodec request); a libc built with 64-bit time_t would use a
  different v4l2_buffer layout on 386/arm, this package always uses the
  32-bit time_t ABI (accepted by every kernel).
- Fixed: Close is asynchronous, so an immediate reopen of the same node (a
  page switching resolution) hit EBUSY from S_FMT/REQBUFS while the closed
  stream still owned the driver's buffers. Open now waits (at most 3 s)
  for a closed stream of the same node to finish releasing; a stream still
  in use is not waited for (ErrDeviceBusy at once).
- Real hardware so far (a Logitech C920 on a lab host), query ioctls only:
  video0 usable (YUYV 98 modes up to 2304x1536, 1280x720 at <= 10 fps;
  MJPEG 119 modes up to 1920x1080 at 30 fps; H264 skipped), video1 is the
  metadata node and is skipped; struct layouts match the driver. Streaming
  tests are written and gated (stream_linux_test.go: formats/fps/jitter/
  noDHT counts, format switching with fd/mmap/goroutine leak checks, a
  blocked consumer and a simulated stalled device, both Close paths, and an
  optional <= 4 PNG dump): `V4L2_STREAM_TEST=1 V4L2_STREAM_DEVICE=/dev/v4l/by-id/<cam>-video-index0
  go test -race -run 'TestReal(StreamFormats|FormatSwitch|Stalls|ClosePaths)' -v ./platform/v4l2`.
  Not run yet: streaming that camera waits for the user's recorded approval.
- getUserMedia path on Linux (read, not run): capture_unix.go -> v4l2 is
  wired; webapi/mediadevices.go -> engine/capture.go -> tabcapture.go
  builtinSources.Camera -> platform.OpenCamera works behind the "webrtc"
  pref (`browser -webrtc`). Without UI, `-mcp -webrtc -profile DIR` with a
  stored "mediaPermissions" allow for the test origin should pass the
  permission check. Missing: `--use-fake-ui-for-media-stream` /
  `--use-fake-device-for-media-stream` flags (cmd/browser owner, per
  engine/TODO.md); `drawImage(video)` / `createImageBitmap(video)` from
  live frames (webapi canvas owner: canvas_image.go returns no source for
  <video>), so a page cannot read camera pixels back yet; capturesrc.Sources
  not registered with engine.SetCaptureSources (PERM-UI / WEB-MEDIA).

### PulseAudio record / sources / subscribe (platform/pulse, Capture/recording)
- `pulse.OpenRecord(cfg) (*RecordStream, error)`, `pulse.Devices()`,
  `pulse.Watch(fn) (cancel, error)` in record.go, sources.go, subscribe.go.
  Record stream: CREATE_RECORD_STREAM float32le at the requested
  rate/channels (server resamples; an s16le reply is converted, anything
  else is ErrCaptureFormat), 10 ms fragsize + ADJUST_LATENCY, memblocks into
  a 1 s ring (oldest frames dropped, misaligned packets carried), Read with
  io.ReadFull semantics, GET_RECORD_LATENCY every 100 ms (latency + server
  liveness), killed/moved/suspended events, disconnect -> ErrDeviceLost.
  Voice sets media.role=phone + filter.want=echo-cancel; Processing reports
  EchoCancelled only when the source's driver is module-echo-cancel.
- Privacy: a microphone stream never records a monitor source (default
  source being a monitor -> ErrDeviceNotFound at open, ErrDeviceLost if
  moved onto one later), a loopback stream never a real input; a named
  source that disappears ends the stream instead of continuing on the
  source the server rescued it to (a user move while it exists is kept).
- GroupID: the ALSA card's sysfs.path cut to the device path (same string
  as the V4L2 backend), else "pulse:bus:<device.bus_path>", else
  "pulse:card:<index>". PipeWire null devices report none.
- Measured on a private PipeWire 1.4.2 (null sink/sources): 10.67 ms packets
  (one quantum), click on the sink -> Read returned it median 5.9 ms (max
  8.2 ms); default-source change followed in 11 ms; watcher notified 105 ms
  after (100 ms coalescing); server kill seen in < 1 ms, watcher reconnect
  ~250 ms after restart. Private PulseAudio 17: 10.0 ms packets, monitor
  clock 47999.8 Hz, echo-cancel source detected.
- Changes to shared files (playback behaviour unchanged, its tests green):
  conn.go gained a memblock hook (`setMemblock`; nil keeps discarding,
  SHM-flagged blocks are always discarded) read into its own bounded
  buffer, and per-connection reply/write timeouts captured in newConn
  (background goroutines no longer read the package variables).
- Gaps: Watch fails when no server is reachable at the first call (it does
  not wait for a server started later); loopback binds to the monitor of
  the sink that was default at open (it does not follow default-sink
  changes); PipeWire's echo-cancel module is not detected (no reliable
  marker in pipewire-pulse's source info); module-null-source delivers ~1.5x
  real time on PulseAudio 17 (parec too), so virtual-source clock numbers
  there are meaningless.

### X11 screen and window capture (platform/x11/capture*.go)
- `x11.NewScreenCapturer(win ptypes.Window) (ptypes.ScreenCapturer, error)`:
  own connections (a control one for Sources/Thumbnail, closed after 5 s
  idle, and one per Open), never the window's. No display -> ErrNoCapture.
  Sources: RandR 1.5 monitors (`x11:monitor:<n>`, titles from the monitor
  name atom; the root window as "Screen" without RandR 1.5), then
  `_NET_CLIENT_LIST` windows (`x11:window:0x<xid>`; fallback: viewable root
  children with WM_STATE, or with a name when no WM runs), titles
  _NET_WM_NAME / WM_NAME, without the given window and without every
  window of this process (_NET_WM_PID + WM_CLIENT_MACHINE), at most
  MaxDisplaySources. `Open("")` is the primary monitor.
- Frames: PixBGRA, opaque. Monitors: ShmGetImage of the root region
  (sealed memfd + ShmAttachFd, else SysV), else GetImage in <= 8 MB row
  chunks. Windows: XComposite redirect (automatic) + NameWindowPixmap,
  renamed after ConfigureNotify/MapNotify, so covered windows are captured;
  without Composite GetImage of the on-screen part. Cursor: XFixes
  GetCursorImage blended in. Depth 24/32 TrueColor in either byte order
  (others ErrCaptureFormat). Window destroyed, server gone, or a broken
  reply -> ErrDeviceLost; a RandR change follows the monitor (gone ->
  ErrDeviceLost).
- Measured under Xvfb (Zen3 lab host, 1920x1080x24): 1280x720 0.6 ms/frame
  with SHM, 1.9 ms with GetImage; 1920x1080 2.0 ms SHM, 4.4 ms GetImage.
- Request for the x11 owner — Done (2026-12-25): `*x11.Window` now keeps
  the display name it was opened with and exposes `DisplayName() string`,
  which `capture.go` uses first (socket peer reconstruction kept as
  fallback).
- Gaps: no XDamage (every tick grabs a frame, unchanged or not); one
  segment per capture (the grab and the conversion are serial); windows of
  a non-EWMH reparenting WM are only found through WM_STATE on root
  children; Xinerama-only servers (no RandR 1.5) offer the whole root.

### Wayland screen capture and camera portal (platform/pipewire, xdgportal)
- `platform/pipewire`: pure-Go PipeWire native-protocol consumer (Linux;
  other systems return ErrNoCapture). `Consume(fd, nodeID, want)` takes
  ownership of a connected PipeWire socket fd, creates a client-node
  input stream, negotiates video/raw (BGRx BGRA RGBx RGBA NV12 I420 YUY2
  UYVY xRGB xBGR RGB, no modifiers: DmaBuf is refused, MemFd/MemPtr only),
  maps buffers read-only (unsealed memfds are copied before delivery,
  SIGBUS turns into ErrDeviceLost), honours chunk offset/stride/size and
  SPA_META_VideoCrop, and processes graph cycles through the activation
  records (layout of PipeWire 1.x in `activation.go`; a size mismatch is
  ErrNoCapture). Node removed / daemon gone -> ErrDeviceLost.
  `ConsumeWith(fd, node, want, Options)`, `ListVideoSources(fd)`.
  Without a session manager it links itself (link-factory) after
  `Options.LinkFallback` (2 s).
- `pipewire.NewPortalScreenCapturer(parentWindow)` is the Wayland
  `ptypes.ScreenCapturer`: SystemPicker true, no Sources, `Open("", fps,
  cursor)` runs the ScreenCast portal (dialog, up to 5 min) and consumes
  the first stream; the portal session closes when the capture ends.
  Request for the seat owner: stale-done (verified 2026-12-25) for
  dispatching in `platform/capture_unix.go` (including `"x11:<xid>"`
  under XWayland); `waylandScreenCapture` in `platform/capture_unix.go`
  still passes `""` and can now call `PortalParenter.PortalParent()`
  (file currently reserved).
- `platform/internal/xdgportal`: `DialPortal` / `PortalConn` (session bus
  with NEGOTIATE_UNIX_FD), `StartScreenCast`, `ScreenCastSession`,
  `IsCameraPresent`, `AccessCamera`, `OpenCameraPipeWireRemote`. Cancel ->
  ErrCaptureDenied, no portal -> ErrNoCapture; every wait has a timeout.
- Request for the dbus owner (platform/internal/dbus): native fd passing
  (NEGOTIATE_UNIX_FD in auth, a `Fds []int` on Message, UNIX_FDS header
  field). `xdgportal/pipewirefd.go` currently wraps the connection's
  net.Conn, renames the UNIX_FDS field so the decoder accepts the message
  and keeps reply fds by reply serial; it can go once dbus does this.
- Request for the wayland owner — Done (2026-12-25): `*wayland.Window`
  binds `zxdg_exporter_v2` (`foreign.go`), exposes `ExportHandle()
  (string, error)` and implements `PortalParenter` (`"wayland:<handle>"`).
- Camera portal (`xdgportal/camera.go`): out of scope (project stops at
  M4); only the three thin calls exist (`IsCameraPresent`, `AccessCamera`,
  `OpenCameraPipeWireRemote`), unit-tested against a fake bus, not wired
  anywhere. A later consumer would pass the fd to `ListVideoSources` /
  `Consume`.
- Verified: against a private PipeWire 1.4.2 daemon with a videotestsrc
  node (UYVY and RGB 320x240 at 25 fps, first frame ~0.5 s after connect,
  which is the link fallback; 30 frames at 25.0 fps), the recorded exchange
  replays in `TestReplayRecordedSession`; fd negotiation against a real
  dbus-daemon. NOT verified: a real portal on a Wayland desktop, a
  compositor's stream (BGRx with VideoCrop, MemFd buffers), cursor modes.
- Manual live test of the portal flow (Wayland desktop with
  xdg-desktop-portal and its GNOME or KDE backend, PipeWire running; not
  on a machine whose desktop is in use by someone else):
  1. `go test -c -o /tmp/pw.test ./platform/pipewire/` on that machine.
  2. In a terminal of the Wayland session: `BROWSER_PORTAL_SCREENCAST=1
     /tmp/pw.test -test.run TestLivePortal -test.v`.
  3. The portal dialog appears: pick a monitor, then confirm. Expect
     "negotiated WxH@F BGRA" (or RGBA/NV12), 30 frames (move the mouse if
     the screen is still), a PNG of the first frame written to the path in
     the log (`BROWSER_PORTAL_PNG_DIR=<dir>` keeps it), and PASS.
  4. Run again and press Cancel in the dialog: expect ErrCaptureDenied.
  5. Run again with `BROWSER_PORTAL_HOLD=60`, pick a window, and close
     that window while capturing: expect "capture ended: ... device lost"
     within about a second, and PASS.
  6. Repeat 2-3 with `BROWSER_PORTAL_CURSOR=1` and check the cursor is
     drawn into the PNG.
  Private daemons for automated runs: the config used for the recorded
  exchange is a PipeWire config with modules protocol-native,
  spa-node-factory, client-node, link-factory and access (socket
  unrestricted, no session manager), a support.node.driver node and a
  `videotestsrc` spa-node-factory object (node.name test-video,
  media.class Video/Source, node.driver true); run `pipewire -c <conf>`
  with its own XDG_RUNTIME_DIR and set BROWSER_PIPEWIRE_TEST_SOCKET to
  `<dir>/pipewire-0` for `TestLiveDaemon`. For a private dbus-daemon use a
  config without `<servicedir>` (the stock session config activates the
  real portal services).
- Gaps: one stream per session (the portal's `multiple` is false); no
  persist_mode/restore tokens (dialog every time); a compositor that only
  offers DmaBuf buffers fails negotiation (ErrNoCapture; GNOME, KDE and
  wlroots also offer MemFd when the consumer advertises no modifier);
  cursor metadata mode (SPA_META_Cursor) is not used (embedded only); no
  damage-driven frame skipping; the activation record is checked by size
  and the v1 fields are written only when the server reports
  server_version >= 1, tested against PipeWire 1.4 only.

### macOS (platform/darwin: capture_*_darwin.go, tcc_darwin.go)
- `platform/capture_darwin.go` returns `darwin.Capture()`; everything
  OS-specific (purego) is in platform/darwin; status, verification and
  gaps in platform/darwin/TODO.md "Capture".
- Microphone: AudioQueue input (float32 at the requested rate/channels,
  `kAudioQueueProperty_CurrentDevice` for "coreaudio:<UID>"), bounded ring.
  Devices: CoreAudio (inputs, outputs, defaults, listeners). Cameras:
  AVFoundation ("avf:<uniqueID>"), NV12 from AVCaptureVideoDataOutput.
  Screens: ScreenCaptureKit with our own picker (SystemPicker false),
  BGRA, thumbnails via SCScreenshotManager. TCC via AVCaptureDevice /
  CGRequestScreenCaptureAccess.
- Request for the cmd/browser / packaging owner (design decision D8):
  real camera/microphone use needs a signed .app bundle whose Info.plist
  has `NSCameraUsageDescription` and `NSMicrophoneUsageDescription` (macOS
  kills a bundle that prompts without them; the backend refuses with
  ErrCaptureDenied instead), optionally `NSCameraUseContinuityCameraDeviceType`
  (Continuity Camera). Screen recording needs no key, but the grant takes
  effect only after the app restarts: the UI should say so when
  ScreenCapturer.Sources returns ErrCaptureDenied.
- Request for the engine/UI owner: call `RequestOSCapturePermission` off the
  page loop; it can block up to two minutes while the system prompt waits
  for the user.
- API notes for the seat owner: there is no DeviceKind for screens, so the
  screen-recording prompt is raised by `ScreenCapturer.Sources`/`Open`
  (CGRequestScreenCaptureAccess shows it once per app and returns at once).
- VoiceProcessingIO (`AudioCaptureConfig.Voice`): the microphone opens
  through the VPIO AudioUnit; `Processing()` reports EchoCancelled,
  NoiseSuppressed and GainControlled as read back from the unit (bypass 0,
  AGC on). The stream implements `VoiceOutputter`: call playback must be
  opened with `OpenVoiceOutput` (any rate/channels; converted to the unit's
  mono at the capture rate), because VPIO cancels only what it renders
  itself; audio through `OpenAudio` is not cancelled. Up to 64 voice
  outputs per capture, mixed in the render callback; they end with
  ErrAudioLost with the capture. If the unit cannot be
  set up, the AudioQueue path is used (reason logged once, no flags, no
  `VoiceOutputter`). Details, VM results and gaps in platform/darwin/TODO.md
  "VoiceProcessingIO". Known cost: purego's callback dispatch allocates
  about 3 small objects per real-time callback (our code allocates none).

### Windows (platform/windows: capture_*_windows.go, devices_windows.go, capture_portable.go)
- `windows.Capture() *CaptureBackend` (the native backend, wired in
  `capture_windows.go`). Pure syscall + hand-built COM vtables; portable
  parts (GUIDs, vtable slots checked against the SDK method order, struct
  layouts for amd64/386, WAVEFORMATEX codec + PCM converter, MF type
  decoding, frame-buffer layout, capture ring, ids, window filter, pointer
  compositing, thumbnails) are tested on every OS; fuzz targets
  `FuzzWASAPIFormat`, `FuzzMFSampleLayout`, `FuzzPointerShape`.
- Audio (WASAPI): ids `wasapi:<endpoint id>` for inputs and outputs,
  friendly names, container id as GroupID (none for built-in devices),
  engine format when the endpoint exposes it. Shared, event-driven stream
  on its own locked COM thread; float32 at the requested rate via
  AUTOCONVERTPCM, else the mix format converted by our code; Voice = default
  communications device + Communications category, Processing from
  IAudioEffectsManager only (all false when it is unavailable); Loopback =
  render endpoint, silence filled while nothing plays; a loopback request
  naming a capture endpoint (or the reverse) is ErrDeviceNotFound.
  AUDCLNT_E_DEVICE_INVALIDATED -> ErrDeviceLost, E_ACCESSDENIED ->
  ErrCaptureDenied. A `""` stream stays on the device it opened (it does not
  follow default-device changes).
- Cameras (Media Foundation): ids `mf:<symbolic link>`, `""` = first camera
  (also marked Default); Formats are left empty in Devices (listing needs
  activating the device). Source reader with converters disabled, native
  NV12/YUY2/UYVY/I420/RGB32/MJPG types only, MJPG decoded by
  `platform/internal/mjpeg` and delivered as I420 (undecodable frames are
  dropped). Async ReadSample (hand-built IMFSourceReaderCallback in a fixed
  pool of 64 refcounted objects): no frame for 10 s (first) / 5 s -> ErrDeviceLost.
- Screens: monitors `win:monitor:<k>` (\\.\DISPLAYk, title "Screen k"),
  windows `win:window:<hwnd>`; DXGI desktop duplication (DuplicateOutput1,
  else DuplicateOutput; other adapters probed; ACCESS_LOST re-creates; no
  frame within 3 s -> GDI) with BitBlt fallback; windows via
  PrintWindow(PW_RENDERFULLCONTENT); a closed window -> ErrDeviceLost. Window
  frames follow resizes (RawFrame.Format changes, Format() does not).
- Notifications: IMMNotificationClient (audio), CM_Register_Notification on
  KSCATEGORY_VIDEO_CAMERA/KSCATEGORY_VIDEO (cameras), 2 s poll fallback,
  150 ms coalescing. RequestOSCapturePermission reads the ConsentStore
  (HKLM/HKCU webcam|microphone Value, HKCU ...\NonPackaged Value).
- Tested on a Windows 11 24H2 VM (GPU-PV + indirect display, no microphone,
  no camera; amd64 and 386 test binaries): enumeration, zero cameras,
  loopback of our own WASAPI tone (both the autoconvert and the mix-format
  paths), consent Deny -> ErrCaptureDenied, audio service restart while
  streaming -> ErrDeviceLost + watcher notified, device re-enabled ->
  watcher notified, GDI monitor capture (29.9 fps at 1080p for 60 s with a
  loopback stream alongside), window capture + close -> ErrDeviceLost.
- Not tested on real hardware: cameras (MF capture, MJPEG, Lock2D paths,
  device removal), microphones (capture endpoint, Voice/communications,
  effects query, privacy denial at open), desktop duplication frames (that
  VM's duplication loses access on every frame, so the GDI fallback was what
  ran), pointer compositing, monitor rotation (the RawFrame.Rotation mapping
  follows the DXGI docs, unverified), multi-monitor, arm64.
- Gaps: monitors use Windows.Graphics.Capture (`capture_wgc*.go`,
  stale-done verified 2026-12-25), but windows still use PrintWindow only
  (occluded/minimised windows capture as whatever PrintWindow draws;
  minimised windows are skipped); cameras have no
  GroupID or Facing; a `""` audio stream does not follow default changes;
  DPI: capture threads switch to per-monitor awareness themselves, but
  Sources' window bounds are physical pixels too (the picker must not mix
  them with logical coordinates).

## WheelEvent: precise deltas (engine request, 2026-12-23)
- Done on the platform side (2026-12-25): added `Precise bool` and
  `Phase WheelPhase` to `ptypes.WheelEvent` / `platform.WheelEvent`,
  populated by Wayland (`axis_source` finger/continuous + `axis_stop`),
  macOS (`hasPreciseScrollingDeltas` + `ClassifyWheelPhase`), and Windows
  (fractional `WHEEL_DELTA` in `input_windows.go`); X11 core buttons 4–7
  leave `Precise: false`; XI2 scroll valuators (`$BROWSER_USE_XINPUT2=1`)
  set it for movement other than whole notches, without a `Phase`. Event
  queue coalescing preserves distinct `Precise`/`Phase`. `engine/input.go`
  can switch from its `<40px` heuristic to `ev.Precise`.

## From RX (rtc/audiodevice), 2026-12-23
- Low-latency output for calls — Done (2026-12-25): WASAPI (`audio_plan.go`)
  and AudioQueue (`clipboard.go` `audioQueueBufferPlan`) now size endpoint
  buffers and rings down to ~20 ms total when `TargetLatency` is 20 ms
  (previously clamped to 50 ms on both OSes) and keep `Latency()` current.
  Needs hardware check on real Windows/macOS.
- Echo reference for other browser audio: while a call is active, the media-element and Web Audio
  output should also be handed to `audiodevice.Engine.AddRenderReference(pcm, rate, channels)`
  (a tap where those streams are written; any rate and channel count, 10-20 ms chunks).

- Native save-file dialog (requested by printing, ui/printsave.go, and usable by downloads'
  AskWhereToSave): Windows IFileSaveDialog (COM) or GetSaveFileNameW (comdlg32) with the window as
  owner, macOS NSSavePanel (purego, platform/darwin), Linux xdg-desktop-portal FileChooser.SaveFile
  (D-Bus, platform/shell). Shape: an optional Window interface
  `SaveFileDialog(suggestedDir, name string, filters []Filter, reply func(path string, ok bool))`,
  non-blocking; ui falls back to its own dialog when the window does not implement it. The
  Windows 11 dogfood report asked for it (Save as PDF went straight to Downloads).
  Linux/BSD: done, see "Linux file dialogs and drops" below. Done on every OS (2026-12-23): the
  contract is `platform.OpenFileDialog` / `platform.SaveFileDialog` (platform/filedialog.go) over the
  optional `FileDialoger` window interface (ptypes/files.go); macOS: see "macOS file dialogs, drops,
  menu bar" below.

## macOS file dialogs, drops, menu bar (2026-12-23)
- `*darwin.Window` implements `FileDialoger` (filedialog_darwin.go): NSOpenPanel / NSSavePanel as
  sheets on the window (app-modal runModal if a block cannot be made). Filters become
  allowedFileTypes (the union of the "*.ext" patterns; NSOpenPanel has no type choice, so a "*"
  pattern means any file). Open files, several files or one folder (webkitdirectory); at most
  MaxDragFiles paths. A window closing with a sheet open replies "cancelled".
- Drops from Finder: the view is an NSDraggingDestination for file URLs, URLs and text
  (drop_darwin.go): Enter/Over (HasFiles), Drop with Files, URIs (non-file URLs) and Text; the
  view always answers copy. Gaps: no drags out of the window, no file promises (Photos, Mail
  attachments), the drop effect does not follow the page.
- Menu bar (menu.go table, app_darwin.go buildMenu): App (About, Settings ⌘,, Hide, Hide Others,
  Show All, Quit, with internal/product's name), File, Edit, View, History, Bookmarks, Window
  (setWindowsMenu:), Help (setHelpMenu:). Items with a browser shortcut deliver that KeyEvent
  (synthesized when picked with the mouse); About/Help send `platform.CommandEvent`. Automatic
  window tabbing is off (no "Show Tab Bar").
- Screen share (2026-12-23, coordinator decision): a whole-display share includes the browser's
  own windows on every OS, as in Chromium (presenting something in the browser is the usual case).
  macOS used to exclude them (SCContentFilter initWithDisplay:excludingWindows:); it now passes an
  empty list. X11 and Windows already included them in monitor captures; all three still leave our
  windows out of the window list (the picker offers the tab instead). Verified on macOS 26.
- VoiceOver: buttons, check boxes, radio buttons, tabs, images, sliders and collapsed pop-ups are
  exposed without their text content (axLeaf), keeping interactive children such as a tab's Close
  button, so VoiceOver no longer says "button, group" / "pop up button, group".

## Windows file dialogs and drops (2026-12-23)
- `*windows.Window` implements `FileDialoger` (filedialog_windows.go): IFileOpenDialog /
  IFileSaveDialog over raw COM vtables, each on its own goroutine locked to an OS thread with an
  STA (Show blocks), owned by the window's HWND (which the dialog disables, so it is modal).
  FOS_FORCEFILESYSTEM|FOS_NOCHANGEDIR always; multi-select, pick-folder, overwrite prompt;
  filters -> COMDLG_FILTERSPEC (patterns, or MIME types expanded via built-in wildcards and
  `mime.ExtensionsByType`) plus "All files (*.*)"; the save dialog's default extension comes from
  the first filter (or the suggested name). One dialog per window (a second request replies
  cancelled), at most 8 at once. Verified under wine (open cancel, save IDOK -> `dir\report.pdf`).
- Drops (drop_windows.go): OLE IDropTarget registered on the window thread (OleInitialize on the
  existing STA) -> `DragEvent` Enter/Over/Leave/Drop; files from CF_HDROP (decoded by our own
  bounded DROPFILES parser, files known from Enter), text from CF_UNICODETEXT and URLs from
  "UniformResourceLocatorW" at Drop (javascript:/vbscript: dropped). DROPEFFECT_COPY (else link,
  else move) when something usable is offered. Resting-pointer DragOver repeats are not sent, and
  pending DragOver events coalesce in the queue. Fallback when OLE or a target slot (256) is not
  available: DragAcceptFiles + WM_DROPFILES, synthesising Enter, Over, Drop at the drop point.
- Gaps: the drop effect does not follow the page (always copy while files/text are offered: no
  "not allowed" cursor over non-drop zones); no drag images (IDropTargetHelper); virtual files
  (CFSTR_FILEDESCRIPTOR/FILECONTENTS, e.g. Outlook attachments or zip contents) are ignored; drags
  out of the window (IDropSource/DoDragDrop) are not implemented; no SetClientGuid (the dialogs
  share their last-folder memory with other apps); not yet tried on real Windows 11 (wine only).

## Linux file dialogs and drops (2026-12-23)
- `platform.OpenFileDialog`/`SaveFileDialog` on Linux/BSD (filedialog_unix.go) use the XDG desktop
  portal FileChooser (platform/internal/xdgportal/filechooser.go) on a fresh session-bus
  connection per dialog (dial bounded at 2 s, calls at 5 s, the wait for the user unbounded but
  ended by the connection): OpenFile (multiple, directory from portal v3, filters a(sa(us)) with
  case-insensitive globs plus MIME types, "All files" appended, current_filter, current_folder
  from v4, modal) and SaveFile (current_name, current_folder). Response 1 = cancelled (no paths,
  nil error); no bus/portal/interface, response 2, malformed answers = ErrNoFileDialog, so ui shows
  its own dialog. Chosen URIs go through platform/internal/urilist (file: only, localhost or
  this host, at most MaxDragFiles). Both `*x11.Window` ("x11:<xid>") and
  `*wayland.Window` ("wayland:<handle>" via `zxdg_exporter_v2`, done
  2026-12-25) implement `PortalParenter`.
  Not yet run against a real portal (fake-bus tests only).
- Drops from other clients: X11 XDND v5 (platform/x11/xdnd.go: XdndAware, Enter with
  XdndTypeList, Position -> TranslateCoordinates + XdndStatus accepting XdndActionCopy, Leave,
  Drop -> ConvertSelection(XdndSelection) to text/uri-list or text through the clipboard
  reader (INCR included), at most 1 MiB used, XdndFinished) and Wayland wl_data_device
  (platform/wayland/dnd.go: accept + set_actions(copy), receive through a pipe on drop, 1 MiB and
  selectionTimeout bounds, finish once an action was negotiated, leave-after-drop handled) emit
  `ptypes.DragEvent`. HasFiles is set when text/uri-list is offered without a browser link type
  (text/x-moz-url, _NETSCAPE_URL); Files/URIs/Text are filled at Drop. DragOver is coalesced in
  the Wayland event queue. Server-created Wayland objects (wl_data_offer) now take the version of
  the object announcing them (they were version 1, which hid finish/set_actions).
- Gaps: no OS drag source (dragging out of the window), no per-position accept feedback from the
  page (we always offer copy when files/text are offered), modifiers are not reported during
  XDND (XdndPosition carries none), XDND direct-save (XDS) and Motif DnD are not supported, not
  tried with a real file manager yet.

## platform/web (js/wasm backend)
- One window only: `Open` for a second window (Ctrl+N, tab drag-out) fails
  with ErrOneWindow; a real fix needs a multi-canvas page or in-canvas
  window management.
- No IME/composition (`isComposing` key events are dropped), no drag and
  drop, no fullscreen (`Fullscreener` via requestFullscreen), no
  PrimarySelection, no a11y bridge, no audio output (AudioWorklet), no file
  dialogs (`<input type=file>` could use showOpenFilePicker).
- Clipboard: read only from paste events (Ctrl+V lets the page's paste event
  through); context-menu "Paste" uses the last pasted/copied text.
- DONE (winstate, 2026-12-24): ptypes.WindowStateEvent{Hidden}: X11
  _NET_WM_STATE_HIDDEN, Wayland xdg_toplevel "suspended" (v6),
  Windows WM_SIZE SIZE_MINIMIZED, macOS isMiniaturized + occlusionState
  (platform/darwin/hidden_darwin.go).
- DONE (stale-done, verified 2026-12-25; covered by `WindowStateEvent{Hidden}`
  directly above). (timer throttling, 2026-12-24) Report a window's minimised state to
  the ui (e.g. a WindowStateEvent{Minimized bool}): X11
  _NET_WM_STATE_HIDDEN / WM_STATE IconicState, Windows WM_SIZE
  SIZE_MINIMIZED, macOS windowDidMiniaturize/Deminiaturize. The ui then
  hides the active tab's page (Page.SetVisible(false)) so its timers are
  throttled like a background tab's (ui/TODO.md).
