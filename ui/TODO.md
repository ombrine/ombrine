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
- Window icon: always the product logo, set by each backend (decision
  2026-12-23: as Chrome and Firefox); favicons are drawn in the tabs only.
  ui never calls `platform.Iconer.SetIcon` (TestWindowIconIgnoresFavicons).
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
  about:settings#clear-data (the Clear browsing data dialog).

## Left

- Window size at `platform.Open` is not multiplied by the scale on X11 and
  Windows (device-pixel backends), so a 2x window opens small.
- [Done (suggest.go): address-bar suggestions dropdown with frecency history, bookmarks, open tabs, inline completion.]
- macOS: the engine now has the Mac text-editing bindings (engine
  editkeys.go: ⌘ accelerator, ⌥←/→ word, ⌘←/→ line, Emacs Ctrl keys), but
  [Fixed 2026-12-23: on macOS Back/Forward are now ⌘[ / ⌘], as in Chrome.]
  `Browser.shortcut` (browser.go) took Alt+←/→ as Back/Forward
  before the page sees the key, so ⌥←/→ (word movement) in page text
  fields navigates instead on macOS. Wanted (request from engine,
  platfix 2026-12-23): on darwin no Alt+arrow history keys; Back/Forward
  are ⌘[ / ⌘] (Chrome; Chrome also uses ⌘←/→ when the focus is not in a
  text field, which needs a "key consumed" answer from the page).
  [Done 2026-12-25: address bar Mac/Emacs and word-editing moves added in
  addr_edit.go (⌥←/→/⌫/⌦, ⌘←/→/↑/↓/⌫/⌦, Ctrl+A/E/B/F/H/D/K on macOS;
  Ctrl+←/→/⌫/⌦ elsewhere).]
- [Done 2026-12-23, logo] Wayland window icon: platform/wayland sets the logo through xdg-toplevel-icon-v1 where the compositor has it; elsewhere the desktop entry named by the app id gives it (`go run ./cmd/mkicons -xdg ~/.local/share`, docs/releasing.md "Icons").
- [Done (bmedit.go): bookmark star opens the bookmark editor bubble (name/folder/remove), Ctrl+D opens it too.]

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
## Security review requests (2026-12-22, from docs/security-status.md top 10)
- [Top 3] DONE (navui.go): the address bar follows engine OnURL (committed or pending browser-initiated URL), with a ticker repair for dropped posts.
- [Top 8] DONE: "<host> is now full screen. Press Esc to exit full screen" bubble for 3.5 s on every fullscreen entry; Escape always leaves fullscreen.
- Next tier DONE: tab-modal alert/confirm/prompt overlay (dialog.go) with "Prevent this page from creating additional dialogs"; console text escaped with engine.TerminalSafe. Open: IME composition is not routed to a prompt() field. [Done (dialog.go): dialogs now have Tab/Shift+Tab keyboard focus rings for input/checkbox/Cancel/OK.]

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
- [Done 2026-12-25: Ctrl+wheel over the toolbar/chrome is now ignored, matching Chromium (wheelzoom.go, TestUICtrlWheelOverChromeIgnored).]

## Requests from platform (present-perf agent, 2026-12-23)
- Present runs on the ui goroutine (render → win.Present), so its cost adds to every frame's
  input-to-pixels latency and delays the next input/frame there (not the engine goroutine). X11 now
  uses MIT-SHM (~1.5 ms per full 1280x800 frame, was 5–7 ms). [Done 2026-12-24 (framemem.go): tab.img is gone, so page frames are copied once from Page.ReadFrame into b.buf rather than twice.] Presenting page rects from the engine frame directly would need
  an offset-aware Present (image origin ≠ window origin); not worth it until scroll latency is low.
  See engine/TODO.md "Scroll presentation" for CopyArea scrolling.
- A failed MIT-SHM frame comes back as an ExposeEvent (repaint), like a server expose.


---
## Settings API (settings agent, 2026-12-23) — for theme, content blocking, bookmarks/find, downloads

Prefs live in `profile/prefs.go` (package doc there has the full summary):

- `prof.Prefs()` → `*profile.PrefStore` (never nil; in memory for private
  profiles). `Get() Prefs` (copy), `Update(func(*Prefs)) error` (sanitizes,
  saves atomically, notifies), `Reset()`.
- `Prefs` fields: Theme ("system"|"light"|"dark"), ForcedDark, DefaultZoom
  (factor, 1 = 100%, relative to the window default), ShowBookmarksBar,
  JavaScript, Images, ThirdPartyCookies ("allow"|"block"), GPC,
  ContentBlocking, BlockLists []string, SearchEngine (id in
  `profile.SearchEngines` or "custom"), CustomSearchURL (template with %s),
  HomePage, StartupMode ("home"|"restore"|"blank"), DownloadDir,
  AskWhereToSave. Missing field you need: add it to Prefs (+ sanitize/default
  in DefaultPrefs) minimally and say so.
- Per site (key = canonical registrable domain, no scheme, like Chromium's `[*.]example.com`; `profile.SiteKey(u)` /
  `profile.NormalizeSite(s)`): `Site(key)`, `SetSite(key, SiteSettings)`
  (zero value removes), `UpdateSite(key, fn)`, `RemoveSite`, `Sites()`.
  `SiteSettings{JavaScript, Images, Popups, ContentBlocking Toggle; Zoom
  float64}`, Toggle = ""(default) | "allow" | "block".
- Effective values for a document URL: `ps.For(u) Effective{Site,
  JavaScript, Images, ContentBlocking, Popups, Zoom}` (site override wins).
- Change notification: `cancel := ps.Subscribe(func(c profile.PrefsChange))`
  — called synchronously on the changing goroutine (often a page loop):
  post to the UI loop, don't block. `c.Old/c.New` Prefs; `c.Site` set when a
  site override changed; `c.Extra` when a feature section changed.
- Feature-owned data: `ps.Extra(key)` / `ps.SetExtra(key, json.RawMessage)`
  (≤ 64 KiB, kept in prefs.json, unknown keys preserved across versions).
- Search: `profile.SearchURL(prefs, query)` ("" = internal about:search).
- Session: `prof.SaveSession(profile.Session{Tabs, Active})`,
  `prof.LoadSession()` (no-op in private profiles).

about:settings sections (engine/settings_sections.go):
`engine.RegisterSettingsSection(engine.SettingsSection{ID, Title, Order,
Render func(*engine.SettingsContext) template.HTML, Action
func(*engine.SettingsContext, url.Values) string})`. Re-registering an ID
replaces it: the built-in placeholders "content-blocking" (Order 250) and
"downloads" (Order 500) are meant to be replaced by those features. Render
with html/template; forms go to `action="about:settings" method="get"` and
must include `{{.Hidden}}` (`c.Hidden()`: hidden section + single-use token
inputs). Action runs only for token-verified submissions from an internal
page; return a message shown at the top. Built-in Orders: appearance 100,
privacy 200 (Group "Privacy and security"), clear-data 260, search 300,
startup 400, sites 600, reset 900. Optional `Group` prints a heading
above the section. A panicking Render/Action shows an error box.

Settings status (2026-12-23): done — profile/prefs.go (+ session.go),
about:settings sections (engine/settings_sections.go), per-site
JavaScript/images in the engine (engine/sitesettings.go: top-level
site decides for the whole page; JS off = no realm, noscript parsed,
`scripting: none`; images off = no img/CSS/preload image fetches),
third-party cookie blocking and GPC (netload, via profile.ConfigureLoader),
ui/settings.go (live apply: forced dark, default zoom, per-site zoom
remembered on Ctrl+/-/0 like Chromium; omnibox search engine; startup
home/restore/blank; session snapshot every 10 s and on exit, never in
private profiles), ☰ menu (ui/menu.go) and site information popup
(ui/siteinfo.go). cmd/browser: -search only overrides the setting when
given; -private starts with the regular profile's settings in memory.
Left: no per-site cookie exceptions. [Done: popups site setting is enforced
(engine/popup.go); background tabs restore discarded (sessionrestore.go);
about:settings cards auto-apply on change via data-apply="change"
(engine/internalchannel.go).]

---
## Keyboard navigation and accessibility of the chrome (focus.go, a11y.go)
Done: F6/Shift+F6/Ctrl+F6 cycle address bar -> bookmarks bar (if shown) ->
page; Alt+Shift+T focuses the toolbar; Tab/Shift+Tab walk tab strip (one
stop) -> back -> forward -> reload -> site info -> address bar -> star ->
shield -> menu -> bookmarks bar (one stop) -> page; Left/Right/
Home/End rove within the toolbar, the tab strip (tabs, new tab, tab
search) and the bookmarks bar; Enter/Space activate; Escape returns to the page; disabled and
hidden items are skipped; 2px focus ring (colFocus) on the keyboard-focused
button, dropped by a mouse press. The chrome a11y tree (window -> tab list,
toolbar, menu/site-info popup, web view grafting the tab's page tree) is
published to the window's a11y.Hub root tree while the hub is Active;
platform.StartAccessibility runs for real windows (BROWSER_NO_A11Y=1 turns
it off, BROWSER_A11Y_DEBUG=1 logs failures).

Requests:
- engine: an API to move focus into the page at its first/last focusable
  element (`Page.FocusFromChrome(dir int)`); the ui forwards a Tab /
  Shift+Tab key instead, which continues from the page's current focus.
- engine: a callback when sequential navigation leaves the page
  (`Config.OnFocusLeave(dir int)`) so Tab from the page's last focusable
  element returns to the chrome (tab strip), as in Chromium.
- engine: the page tree should emit EventFocus on its focused node (or
  the document) when the ui gives the page the keyboard (focusPage).
- platform x11/wayland: `platform.ScreenPositioner` so screen-coordinate
  queries of the chrome tree are correct (window coordinates are used).
- Not exposed yet: the JavaScript dialog overlay (dialog.go), tab context
  menus / group editor / tab search overlays, print preview, find bar.

## Print preview (print.go, printdraw.go, printfile.go)

Done: Ctrl+P (⌘P), the ☰ menu "Print…" and window.print() (engine
`Config.OnPrint`, throttled like Chromium's ScriptedPrintThrottler: three
in a row, then a doubling delay up to 32 s) open a tab-modal preview over
the page area: previewed pages on the left (engine `Page.PrintPreview`,
off the UI goroutine, 300 ms debounce, stale renders dropped by
generation, first 30 pages then 30 more when scrolled to the end, at most
500), settings on the right (Destination, Pages All/Odd/Even/Custom with
range validation, Layout, Paper size Letter/Legal/A4/A3/A5 with the
locale default, Margins Default/None/Minimum/Custom in in or mm, Scale,
Headers and footers, Background graphics), Save/Print and Cancel. Esc
cancels (closes an open menu first), Enter saves, Tab/Shift+Tab move the
focus, arrows change a focused menu, Space opens menus / toggles. The
engine print session (`BeginPrint`/`EndPrint`) spans the preview; a
navigation the user starts (userAction) or closing the tab closes it.
Save as PDF writes `PrintToPDF` to the DownloadDir pref or the platform
Downloads folder (XDG user-dirs on Linux) with a sanitized title-based
name, "name (n).pdf" on collision (exclusive create, never replaces), and
shows a notice. The sticky settings are kept in the prefs section "print"
(`PrefStore.SetExtra`; in memory for private profiles).

Hooks for other features:
- `ui.Printers func(ctx) ([]PrintDestination, error)`: printers (IPP/CUPS)
  listed under "Save as PDF"; `PrintDestination.Send` gets the PDF.
- `printSaved(b, path, size)`: set by the downloads list to show saved PDFs.

Printers and options (2026-12-23, printipp.go, printippcaps.go,
printnet.go, printdests.go, printsave.go, printwin_windows.go): Save as
PDF asks where to save (the downloads save dialog, pre-filled with a
fresh name; Esc returns to the preview). Destinations come from
`printerSources` (CUPS queues, DNS-SD driverless printers, Windows
spooler), shown as each answers, deduplicated by ID/UUID. Capability-
driven settings: the printer's paper list (carried over by size when the
destination changes), Collate (copies > 1), Two-sided + Flip edge, and
under "More settings" Pages per sheet (printer-side number-up), Quality
and Paper source; the panel tightens its rows instead of overflowing.

File dialogs (2026-12-23, filedialogs.go): Save as PDF, download "Save
as"/AskWhereToSave and "Save page as" use the system save dialog
(`platform.SaveFileDialog`: NSSavePanel, IFileSaveDialog, portal
FileChooser.SaveFile), falling back to the browser's own save dialog when
the platform has none; "Save page as" passes its formats as filters and
picks the format from the chosen extension. `<input type=file>`
(`engine.Config.OnChooseFiles`) uses `platform.OpenFileDialog` with
filters from accept (multiple, webkitdirectory), falling back to the save
dialog's open mode (type a path, pick files, several with multiple, a
folder); files are read with `engine.LoadChosenFiles` (MaxBlobSize,
MaxInputFiles). One file dialog per window at a time (`dl.saveQ`).
`platform.DragEvent` from the window is forwarded to the page under the
pointer (`Page.ExternalDrag`); drags over the chrome leave the page.
The platform/TODO.md request for a native save dialog is done.
Left: dropping
files on the tab strip/address bar does not open them; a drop on the
page that no one accepts does nothing (browsers open the file). [Done
(openaccept_test.go): open mode filters listings by accept.]

Left:
- "Print using system dialog" (portal Print on Linux, NSPrintPanel on
  macOS, PrintDlgEx on Windows); "Selection only" (engine/TODO.md); pages
  per sheet for Save as PDF (needs imposition in engine/gfx/pdf; today
  only printers that do number-up offer it); Fit to page / Fit to paper
  scale modes; a settings switch to turn network printer discovery off
  (`netPrinterDiscovery`; today discovery runs, LAN-only, each time the
  preview opens); job progress after "Sent to" (internal/ipp TODO).
- The preview is not exposed in the chrome a11y tree.
- Margins are not draggable in the preview (Custom uses number fields).
- [Done (engine/print_test.go, ui/print_test.go): window.print() calls Config.OnPrint.]

## Tab management (tabs_*.go, tabstrip.go, tabgroups.go, groupeditor.go, tabsearch.go, hovercard.go, tabaudio.go, discard.go, windows.go, tabsession.go; 2026-12-23)

Done: tab context menu (tabs_menu.go, via listmenu.go), pinned tabs
(icon-only, kept left, in the session), tab groups (colour, name,
collapse, editor bubble, persisted), drag to reorder / out of the strip
to a new window, middle click closes, hover cards, overflow (tabs shrink
to 40px, then the strip scrolls with the wheel; the active tab is kept in
view), tab search (button + Ctrl/Cmd+Shift+A), Ctrl+1..9,
Ctrl+Shift+PageUp/PageDown, per-tab and per-site mute (muted sites in
prefs Extra "mutedSites"), memory saver (about:settings "Performance";
prefs MemorySaver/MemorySaverMinutes/MemorySaverKeepPinned), multiple
windows (Ctrl/Cmd+N, "Move tab to new window", group to new window).
Tests: tabs_test.go. Measured: 20 heavy tabs 2462 MB live heap, 213 MB
after discarding 19 (91% freed).

Order invariants (tabs_state.go fixTabOrder): pinned tabs first, groups
contiguous, no pinned tab in a group. Callbacks of a page go through
t.post (t.x.host), because a tab can move to another window.

Left:
- [Done (engine/media_audio.go): Config.OnAudible and Page.SetAudioMuted exist and are wired.]
- A discarded tab is backed by a hidden 16x16 placeholder page
  (~250 KB-3.5 MB each, mostly the UA stylesheet), because other code
  assumes t.page != nil. A nil page would save that.
- Scroll restore after a discard uses Eval(scrollTo), so it needs
  scripting; engine NavigateRestore(url, x, y) would avoid that. Form
  state of iframes is not saved; a discard is refused for tabs with
  unsaved typed text instead.
- [Done (discard.go): memory pressure now uses exported internal/gctune.HeapOver(0.75).]
- [Done 2026-12-25: hover card shows per-tab memory usage from engine Page.MemoryWeight() (hovercard.go, TestTabsHoverCardMemory).]
- (Done, session polish: per-window sessions, see below.)
- Dropping a dragged tab into another existing window, and raising a
  window, need platform support (window position / focus); only "drag
  out to a new window" is done. Multi-window untested on macOS.
- (Done, session polish: background tabs restore discarded.)

## Content blocking (contentblock agent, 2026-12-23)
- shield.go: toolbar shield (blocked-count badge, popup with the per-site
  switch, link to about:settings#content-blocking), keyboard focus stop and
  a11y node. The real browser creates the profile's `contentblock.Service`
  (lists downloaded in the background); tests pass `Config.ContentBlock`
  or get none (no shield, address bar width unchanged).
- [Done: blocked images collapse (engine/contentblock.go cbImageBroken); "Pause everywhere" entries exist in the popup (shield_pause.go).]

## Downloads (feat-downloads, 2026-12-23)
- downloads.go: toolbar button (progress ring) once a download started,
  bubble (pause/resume/cancel/retry/keep/discard/open/show in folder,
  "download multiple files" prompts), save dialog for AskWhereToSave,
  Ctrl+J and the ☰ menu item open about:downloads. One download.Manager
  per profile, shared by its windows (dlReg); the last window closes it.
- The downloads button is in the toolbar Tab order and the chrome a11y
  tree (axDownloads, Enter/Space or the AT default action opens the
  bubble). Open: no a11y nodes for the bubble's rows. [Done
  (downloads.go dlFocusHits/dlFocusFirst, focus.go): keyboard focus
  inside the bubble.]
- Show in folder: platform/shell tries FileManager1, the portal's
  OpenDirectory, then OpenFile on the folder (old portals); when all fail
  the folder's file: listing opens in a new tab with a toast (bubble) or a
  warning on about:downloads (engine/downloadspage.go).

## Browsing features (feat-browse, 2026-12-23)
- suggest.go: address bar dropdown (history Suggest index with frecency,
  bookmarks, open tabs, search row), inline completion, keys/mouse,
  Shift+Delete. bookmarkbar.go: bar (Ctrl+Shift+B, Prefs.ShowBookmarksBar),
  favicons (profile.Favicons), chevron overflow, folder menus, drag to
  reorder/into folders, context menus. bmedit.go: star bubble / edit dialog.
  navmenu.go: back/forward right-click or long-press history list.
  closedtabs.go: recently closed tabs (Ctrl+Shift+T, right-click on "+").
  findbar.go: find bar (Ctrl+F, F3/Ctrl+G, Enter/Shift+Enter, Escape) over
  engine Page.Find. listmenu.go/textfield.go: shared popup list and
  one-line text field. Hooks in browser.go are marked with the file name.
- Open: zero-suggest on focus (empty field); the find bar is not in the
  chrome a11y tree (a11y.go); the find bar searches the top document
  only (engine: no iframes yet). [Done: bookmarks bar in focus.go/a11y.go;
  2026-12-25: find bar added to F6/Shift+F6 pane cycle in focus.go
  (TestFindBarInPaneCycle).]

## Password manager (passwords.go)

- The vault of a profile is never closed at exit (keys stay in memory
  until the process ends); app shutdown could call `vault.Close`.
- [Done (profile/vault/vault.go retire/deleteKeyringItem): switching from keyring to primary password deletes the old keyring item.]
- While the vault is still opening (keyring prompt pending), a Save in
  the bubble reports "locked" instead of waiting.

## Light/dark/private chrome theme (theme.go, 2026-12-23)
- Every chrome colour is a token of `Theme` (theme.go); painting reads
  the `col*` slots, which `Browser.render` loads with the window's theme
  under `themeMu`. Do not paint chrome outside render and do not write
  colour literals in ui (theme_test.go fails on rgb(/SolidRGBA(/color.RGBA{
  literals outside theme.go); add a token with light, dark and private
  values instead. TestThemeContrast checks the WCAG AA pairs.
- Theme = Prefs.Theme ("system"/"light"/"dark", about:settings
  Appearance) against `platform.SystemColorScheme(win)`; private windows
  (`Config.Private`, cmd/browser -private) use the violet private theme.
  Pages get prefers-color-scheme through engine `Config.PrefersDark` /
  `Page.SetPrefersDark`.
- [Done 2026-12-23 (featfix-omni): "New private window" (Ctrl+Shift+N,
  ⇧⌘N, app menu), see the private windows section below.]

Fix (2026-12-23, settings agent): with the suggestion dropdown open,
Enter on the default "what you typed" row for a single word searched
directly and skipped the DNS check for ambiguous input
(TestAddressBarAmbiguousLookup, TestNeonUIAmbiguousLookupNotDropped).
`acceptSuggestion` now sends that row (suggestItem.typed) through
navigateInput; the explicit "search" row still searches.

## Context menus, address bar menu, F7 prompt (featfix, 2026-12-23)
- Page context menu (spellcheck.go pageMenuEntries, ctxmenu.go) follows
  Chromium's sets: selection (Copy, Search <engine> for "…", Print), link
  (new tab, new window, private window, Save link as, Copy link address),
  image (new tab, Save image as, Copy image, Copy image address), page
  (Back/Forward/Reload, Save as (Ctrl+S), Print, View page source
  (Ctrl+U)), fields (spelling, Undo/Redo, edit commands).
- Address bar menu (omniboxmenu.go): Cut, Copy, Paste, Paste and go /
  Paste and search, Delete, Select all; right click, Menu key, Shift+F10.
- F7 asks "Turn on caret browsing?" with "Don't ask again" (prefs section
  "caretBrowsing"); turning it off never asks.
- "Save link as…", "Save image as…" and "Save as…" always open the save
  dialog (download.Request.SaveAs); the default folder is never bare $HOME
  (xdg-user-dirs pointing at $HOME means ~/Downloads, created on demand);
  image names take the extension of the real or sniffed type.
- Open: "Copy image" needs an
  image clipboard (`WriteClipboardImage(png)`): only platform/x11 has it
  (see platform/TODO.md); other backends hide the entry. No "Copy link
  text", "Copy link to highlight" or "Paste as plain text". [Done: "Save
  as…" supports Webpage complete/MHTML/HTML (savepage.go); 2026-12-25:
  Undo/Redo added to the address bar and its context menu (addr_edit.go,
  omniboxmenu.go, TestAddressBarEditingAndUndo).]

## Omnibox redirects, private windows, session history, new tab page (featfix-omni, 2026-12-23)
- Inline completion after a redirect: the engine records a visit with its
  redirect source (`History.AddRedirected`), a typed mark of the source
  counts for the destination (wikipedia.org -> www.wikipedia.org).
  `buildSuggestions` makes the best inline-completable candidate the
  default even below a better non-inline match (Chromium's HistoryURL
  provider) and, while the input is within the host, completes the host
  root (`hostRootMatch`) instead of a page under it.
- Private windows (windows.go, private.go): `app.priv` is the shared
  `profile.OpenPrivate` profile and loader of the private windows of a
  regular run (created by the first, closed with everything in it by the
  last; a later private window starts empty). A tab moved out of a
  private window stays private; Ctrl+N from a private window opens a
  regular window. "Private" chip right of the shield, "(Private)" in the
  window title. A -private run is private as a whole. Not done: the
  private profile has its own (empty, in-memory) bookmarks; Chromium
  shows and edits the regular bookmarks in incognito.
- Session history (tabsession.go): `sessWatch` caches each page's
  `SessionHistory` (tab.x.sess) on every URL/back-forward change; the
  session file keeps up to profile.MaxSessionHistory entries per tab;
  restore, discarded-tab reload and Ctrl+Shift+T use
  `engine.Page.RestoreHistory` (a traversal: no history visit).
- New tab page (newtab.go, engine/newtabpage.go): tabs the user opens
  load about:newtab (empty address bar, focus stays there); tabs opened
  for something else do not. Open: windows opened to show a link
  (ctxmenu.go openLinkWindow) first load the new tab page, so it ends up
  in their back list; they should open without it.

## Camera, microphone and screen capture UI (PERM-UI, videoconferencing seat 14, 2026-12-23)

Files: permission.go (prompt bubble, wiring, site-info helpers), screenpicker.go (getDisplayMedia
picker), capturebar.go (tab badge, address-bar capture icon and menu, sharing bar). Engine side:
engine/permissions.go, engine/capture.go (Config.OnPermissionRequest / OnCaptureState,
Page.CaptureState / StopCapture / StopDisplayCapture).

### PERM-UI hooks (one-line call-outs in shared files)
- browser.go `Browser` struct: `perm permUI` field.
- browser.go `newPage`: `b.permConfigure(t, &cfg)` after `b.pwConfigure`.
- browser.go `loop` ticker: `b.permTick()` after `b.downloadsTick()`.
- browser.go `paintChrome`: `b.paintCaptureIcon(p)` after `b.paintKeyIcon(p)`.
- browse.go `browseKey`: `if b.permKey(e) { return true }` before the password bubble.
- browse.go `browseMouse`: `if b.permMouse(e) { return true }` before `b.pwMouse`.
- browse.go `overlayRects`: `rs = append(rs, b.permRects()...)`.
- browse.go `paintBrowse`: `b.paintPerm(p)` after `b.paintPwBubble(p)`.
- tabstrip.go `paintTab`: `b.paintTabCaptureBadge(p, t, ix, iy)` after the tab icon.

### Requests
- DONE: Camera and Microphone rows in the site-info popup (permission.go sitePermItems).
- hover card (hovercard.go): optionally a "Using your camera" line from `b.tabCapture(t)`.

### Left
- The capture icon shares the right end of the address bar with the key and zoom indicators;
  the address text is not clipped short of it (same as the key icon).
- The picker has no scroll bar: more sources than fit are reached with the arrow keys.
- Thumbnails of "This tab" are the frame the engine took at request time (no live preview).
- Screen picker audio: the checkbox is offered only for "This tab" (screenpicker.go audioShown).
  System audio for screens/windows would need a Pulse/PipeWire monitor source (Linux), WASAPI
  loopback (Windows) or ScreenCaptureKit audio (macOS) in platform plus an engine source; then
  show "Share system audio" again for those kinds.
- Site info (siteinfo.go → permission.go sitePermItems): camera/microphone rows while the site has
  a decision or uses the device; switch = allow/block, "Reset permissions" = ask again.
- Blocked icon (capturebar.go, from engine CaptureState.CameraBlocked/MicrophoneBlocked): a crossed
  camera or microphone in the address bar after a block; its menu has only "Allow" (stores allow for
  the origin; the page must ask again). Chromium's radio choice ("Continue blocking") and "Manage"
  link are not drawn.

## AI agent control, attached mode (agent_*.go, MCP sub-agent C, 2026-12-23)

Done: about:settings section `agent-control` (agent_prefs.go: enable,
port, token + Regenerate, `claude mcp add` line, upload folder, sessions
with Disconnect, last 50 audit entries; prefs extra "agentControl"),
HTTP server lifecycle on 127.0.0.1 (agent_ctl.go), approval and
elevation prompts, the agent bar, fullscreen pill, tab marker and their
a11y nodes (agent_ui.go), agent.Host over the regular windows' tabs
(agent_host.go), headed stdio mode (`Config.AgentStdio`).

Hooks (one line each): browser.go (Config.AgentStdio, Browser.ag,
initAgent/closeAgent/agentRunDone in run, agentConfigure/
agentPageCreated in newEnginePage, agentTabClosed in closeTab,
agentMouse/agentKey first in handleMouse/handleKey, agentPreRender and
paintAgentOverlay in render, paintAgentBar in paintChrome), browse.go
(chromeUIH adds the bar), tabstrip.go (paintAgentTabMark), theme.go
(the fixed colAgent* colours), a11y.go (agentAXNodes in buildChrome),
focus.go (agent* names in activateChrome).

Left:
- The bar's buttons are in the a11y tree and pressable by assistive
  technologies, but not in the chrome's keyboard focus cycle (F6/Tab).
- Pages created while agent control is off get no recorder tracer
  (frame/long-task timings start with pages created after enabling);
  console/network/dialogs work for every tab.
- The prompt is shown in the window the user used last only.
- mcp: stdio sessions keep the label given at creation ("stdio
  client"); the bar would show the client's name if ServeStdio set it
  from the first clientInfo.

## AI assistant panel (assistant_*.go)

Done (2026-12-23, panel polish): multi-line input with IME preedit
(assistant_input.go), drag-to-resize width saved in the assistant
settings, italic faces, quick-action chips and the context menu entry
(assistant_actions.go; hook in spellcheck.go), saved chats with list and
delete, copy buttons, usage/cost line, Retry after errors
(assistant_extras.go), accessibility tree, live announcements, F6 pane
and in-panel Tab order (assistant_a11y.go; hooks in a11y.go buildChrome,
a11ySync, publishChrome, chromeAction, focus.go paneCycle, features.go
handleComposition/updateTextInputRect).

Done (2026-12-23, real-model beta fixes): data-flow gate
(assistant/flow.go), full-URL and form-field confirmation card with a
scrolling body, scrolling model picker with keyboard, per-chat mode
button (Ask / Normal / YOLO) with the YOLO dialog, badges and the red
agent bar (assistant_mode.go; hunks in agent_ui.go agentBarText and
paintAgentBar), Stop stops the loads the run started, failed turns
replaced instead of repeated, the page content sent once per chat,
extra headers for custom providers, chat-model filter on Refresh
models, keyboard focus on Deny when a confirmation appears.

Left:
- YOLO in the agent bar: the bar is red only while the panel's message
  runs; an external MCP agent acting at the same time shares the bar.
- The data-flow gate does not follow data the model rewrites (a
  paraphrased or encoded tab title in a URL passes the word-triple
  check); typing page content of one site into another site is not
  gated (only the tab list and browsing data are).
- Stop stops the loads of tabs the run navigated; a navigation the page
  itself started after an assistant click keeps loading.
- The resize edge is mouse-only (no keyboard resize, no splitter node in
  the accessibility tree).
- Translate page shows the translation in the panel; a reader-style
  translated view would need an engine API that opens a reader entry
  from given (sanitized) Markdown.
- Explain selection reads the selection of the keyboard-focused
  document (engine Page.SelectedText); a selection inside a closed
  shadow tree or a PDF is not seen.
- Copy buttons copy the answer's Markdown source, not rich text.
- Saved chats are plain JSON in the profile (mode 0600), not encrypted
  with the key store's key; the model picker choice is still per window.
- Screen readers get chat rows as articles with the raw Markdown text
  (markers like ** are read as they are).
- The agent bar still pushes the page down 28 px each time the
  assistant starts acting (agent_ui.go agentBarUIH reflows the page);
  an overlay or a stable reservation is agent_ui.go's call. The count
  no longer includes the assistant's hidden helper calls
  (assistant.BrowserOptions.OnHelperAudit, agentApp.onHelperAudit).
- about:settings is responsive down to 600 px (settings_layout.go): with
  the panel open in a narrow window the page area is ~420 px and the
  settings page scrolls sideways (fs-settings).

## No updater (owner decision, 2026-12-24)

- The release updater is gone: update.go and update_test.go are
  build-ignored and queued for deletion. Nothing in the ui contacts a
  release server; ui/norelease_test.go checks startup and idle. People
  update by hand from the GitHub Releases page that about:version links
  to (docs/updates.md). Do not add update notices or badges.

## Containers (fs-containers, 2026-12-23; containers.go)
- Done: container tabs (tab.ctr, own profile and loader per container), stripe at the top of the
  tab, container name in the toolbar slot of the Private label, "Open link in container ▸",
  "New container tab ▸" (new-tab button menu), "Reopen in container ▸" and "Always open <site>
  in ▸" (tab menu); opener's container kept for page-opened tabs, "Open link in new tab",
  Duplicate and reopen-closed; assigned sites redirect typed navigations and page-opened tabs;
  session restore keeps the container; removing a container closes its tabs.
- Open: an in-tab link click (or redirect) to a site assigned to another container stays in the
  tab: the engine has no top-level navigation hook for the UI to veto and reopen (engine/TODO.md).
- Open: "Save link as…" from a container tab downloads with the window loader (root cookies);
  the download manager takes one loader per window.
- Open: no container entry in the ☰ menu (its popItems have no submenus); the new-tab button's
  right-click menu and the tab menu have them. No keyboard shortcut.

## Requests from engine (about:settings groups, 2026-12-23)

- Settings sections registered in ui use old group names; engine places them by ID for now
  (engine/settings_groups.go `settingsSectionGroups`). When convenient set `Group:` to the constants:
  assistant → `engine.SettingsGroupAssistant`, agent-control → `engine.SettingsGroupAutomation`,
  performance and spellcheck → `engine.SettingsGroupAdvanced`. Rows should follow the markup conventions in
  engine/TODO.md "about:settings: adding a section" (search and screen-reader labels rely on them).
- ui/siteinfo.go: the pop-ups choice is now enforced (engine/popups.go): Allow = pop-ups without a user
  gesture, Block = window.open refused even with a gesture (user-activated target=_blank links still open).
  The popup's wording could say so; a "Pop-up blocked" address-bar indicator would need an engine
  callback (not done).
- beforeunload (beforeunload.go, fs-webapp): closing one tab (close button, middle click, Ctrl+W, tab menu
  Close) and the window manager's close button ask the page first. Not yet: "Close other tabs"/closing a group
  (closeTabsWhere), the tab-search close button and Ctrl+Q/Exit (app.quitAll across windows) still close
  without beforeunload.
- Clipboard-read prompt (permission_clipboard.go, fs-webapp): drawn by the permission bubble. The remembered
  Allow/Block (engine.ClipboardReadDecision / SetClipboardReadDecision) is not shown or revocable in the site
  info panel or about:settings yet.

## Toolbar layout and customisation (toolbar_layout.go, toolbar_custom.go, fs-toolbar 2026-12-23)

Done: one layout function for every toolbar button (uniform 30x30 targets in 32 px slots, device-pixel
snapped), responsive overflow into the ☰ menu (theme, assistant, shield, star, downloads; address bar keeps
40% of the window), right-click "Show in toolbar" popup and about:settings → Appearance → Toolbar (prefs
extra "toolbar"), assistant button in the Tab order and a11y tree, KeyShortcuts on back/forward/reload/menu,
delayed tooltips with shortcuts, round focus rings for every icon button.

Left:
- The JS/pin/theme tooltips still show at once (jsbutton.go, owner design); the others after 450 ms.
- Overflowed downloads have no progress indicator (the ☰ menu's Downloads row has no ring).
- The Private label never shrinks; a glyph-only form would save ~50 px in narrow private windows.
- No drag-and-drop reordering of buttons (show/hide only).
- jsHintText mentions the pin even when the user hid it.
- Unused after the move: shieldSpace (still used by a test), jsSpace, downloadsButtonW, assistButtonW,
  privateLabelSpace, starW, jsBtnW, shieldW, menuBtnW: candidates for removal by their owners.

- **Password prompts drawn inside the page area can be imitated by the
  page.** The passkey prompt is now a chrome panel hanging from the
  address bar over the toolbar edge, with the origin in an address-bar
  pill and the page dimmed and frozen (passkey.go `pkLayout`,
  `paintPKPanel`, browse.go overlay; `TestPasskeyDialogAnchored`). The
  HTTP sign-in dialog (authdialog.go) got the same treatment
  (`TestAuthDialogAnchored`). It is still missing for:
  - JavaScript prompt() (dialog.go): it has a text field and sits in the
    page area; it never handles browser secrets, but a page can fake a
    "browser" prompt with it. Lower priority.
  Done 2026-12-23: the save/setup bubble now hangs from the key icon over
  the toolbar edge with an arrow (`TestPasswordBubbleOverToolbar`), and
  unlocking, showing, exporting passwords and changing the primary
  password from about:passwords ask for the primary password only in the
  passkey chrome panel (engine/vaultprompt.go, kind PasskeyPrimary;
  `TestVaultUnlockPromptAnchored`).
  - The "Saved passwords are locked" bubble (pwBubbleLocked) still sends
    the user to about:passwords; it could open the unlock panel directly
    (engine would need a Page method to start the prompt from the UI).
- Passkey prompt (passkey.go): while the primary password is checked
  (PBKDF2, under a second) the dialog is gone; a "Checking…" state would be
  nicer. Long account lists scroll with the arrow keys only (no wheel).

## Console (inspect.go)

- The console is a tab next to the inspected one; a docked panel would
  need a second engine page in the window (split view). Tab-to-window
  drag already lets the user put it beside the page.
- Messages logged before the console was first opened for a tab are not
  kept (the recorder attaches on first open); a small always-on ring of
  errors per tab would cover "the error already happened".

## Session polish (sessionrestore.go, sessionbar.go, tabsession.go, closedtabs.go, discard.go; 2026-12-23)

Done: the session file holds every window (tabs, groups, pinned tabs,
size, screen position when known), each window's recently closed tabs,
the recently closed windows and a "running" mark (profile/sessionstate.go).
Restore reopens each window (merged into one when windows cannot be
opened, as in tests with Config.Window); only each window's active tab
loads, the others start discarded (title + stored favicon, shown like
loaded tabs) and load with their back/forward list on first activation.
No toast when a discarded tab comes back. A file still marked running
means an unclean exit: restore mode brings the windows back with a new
tab page in front and the infobar ("Show last tab"); other modes show the
infobar offering "Restore tabs". Recently closed tabs/windows survive a
restart; Ctrl+Shift+T reopens whichever was closed last; "Recently
closed" in the ☰ menu lists both. A restore never resends a POST
(RestoreHistory keeps no bodies; POST entries other than the current one
are dropped, the current one loads with a GET) and form-result tabs are
not discarded. Discarding closes the page, which evicts its bfcache
entries (Back then refetches). Measured (TestSessionRestoreCost, 30 tabs
of 1500 flex rows each): before, active tab painted 360-590 ms, all
loading done 4.1-4.9 s, RSS 3.1 GB, heap 2.6 GB, 60 requests; after,
56-62 ms, 0.42-0.46 s, RSS 215 MB, heap 139 MB, 2 requests.

Left:
- Window position is saved but not applied: platform.Open has no
  position argument (platform/TODO.md). Maximized/fullscreen state is
  not saved (no platform query).
- The first window's size is restored only when cmd/browser was not
  given -w/-h (Config.RestoreGeometry).
- Each restored background tab still has a 16x16 placeholder engine page
  (~3 MB each: most of the 139 MB above); a nil page would save that.
- The infobar's button and close are not in the chrome Tab order
  (focus.go); they are in the a11y tree with default actions.
- A closed window keeps no closed-tab list of its own, and pinned state
  and group of a recently closed tab are not restored.

## Vertical tabs (vtabs*.go) — leftovers (2026-12-23)

- The 30 px top row stays (sidebar button, window title, tab search) while
  the side list is on: reclaiming it needs `tabH` to become a per-window
  value, and the toolbar geometry reads the constant in about 15 files.
- `maxTabs` is 32 per window, so "100 tabs" was measured with fake tabs
  painted directly (TestVTabsDarkAndPaintTime: 1.5 to 2 ms per sidebar frame
  at 240x530 on a lab Zen3). Raising `maxTabs` is a separate decision
  (memory per tab).
- Group headers cannot be dragged to reorder whole groups (tabs can be
  dragged into, out of and between groups, into the pinned grid and out to
  a new window).
- No hover cards in the side list; no accessibility node for the top row's
  sidebar button (the context menu and about:settings have the same
  actions).
- JavaScript dialogs and print preview are laid out over the whole
  content area, so their scrim can cover the sidebar until it repaints
  (Chrome dims only the page).
- HTTP authentication: clearing browsing data (cookies / all site data)
  should also call Loader.ClearAuth() on the window loaders (sign-ins
  live for the session otherwise); the sign-in dialog (authdialog.go) is
  not exposed in the accessibility tree yet (nor are JS dialogs).

## Saving pages (savepage.go; fs-save 2026-12-23)
- "Save page as" keeps the chosen format for the session only (not in prefs); no keyboard access
  to the format row of the save dialog (Tab order of the dialog is field-only).
- "Save as PDF…" (menus, no preview) uses the remembered print options; printer paper names fall
  back to the locale's paper. The print preview's own Save-as-PDF path (print.go/printsave.go,
  fs-print) does not set the mark of the web yet: call markSavedFromWeb(path, url) there.

## "This page needs JavaScript" bar (ui/jsinfobar.go) — leftovers

- The bar is reachable with the mouse and through the accessibility tree
  (its buttons activate via chromeActivate "jsbar*"), but not yet in the
  chrome's Tab/F6 keyboard focus order (focus.go focus items).
- It overlays the top 40 px of the page instead of pushing it down (a
  per-tab bar resizing the page on every tab switch was not worth it for
  a page that is empty anyway); revisit if it is ever shown more widely.
- Coupling with the JavaScript tiers (jstier.go) is only jsInfobarAllow:
  "Allow for this site" saves profile.JSAllowed, "Just this time" is
  jsSetTier(JSAllowed). A "First-party only" button could be added there.

## Reader view (reader.go) — follow-ups
- No about:settings section for reader defaults (theme, size, width,
  font live in Profile.Extra("reader"), edited from the reader page's
  own toolbar).
- The address-bar button has no menu (e.g. "always for this site").

## Logo palette and the chrome accent (proposal for the owner, 2026-12-23, logo)
The logo "Rising tide" (internal/brand/assets/README.md) has the palette
Ink #102B40, Tide #248D91, Sea glass #85E6D0, Copper #FFB577, Vellum
#FFF7E6. It is applied only to brand surfaces so far: the welcome page's
links, buttons, tags and focus rings (engine/welcomepage.go) and the
lockup on about:welcome and about:version (engine/brandlogo.go). The
chrome (theme.go) still uses Chrome blue. Proposed mapping, not applied:

| Token | Light now | Light proposed | Dark proposed | Note |
|---|---|---|---|---|
| Focus (primary buttons, checked boxes) | #1A73E8 | Ink #102B40 | Sea glass #85E6D0 | contrast with OnAccent 13.7:1 / 9.9:1 |
| OnAccent | #FFFFFF | Vellum #FFF7E6 | Ink #102B40 | |
| FocusRing | #1A73E8 a110 | Tide #248D91 a110 | Sea glass a110 | Tide is 3.97:1 on white: fine for rings (3:1), not for text |
| Sel / SelRow | #1A73E8 a70 / a30 | Tide a70 / a30 | Sea glass a60 / a30 | |
| Link | #1A73E8 | Deep tide #1F7A7E | Sea glass #85E6D0 | #1F7A7E (Tide darkened) gives 5.1:1 on white; Tide itself fails 4.5:1 |
| Progress (loading bar, spinner) | blue | Tide #248D91 | Sea glass #85E6D0 | |
| Private theme accent | violet | unchanged | unchanged | must stay distinct from the regular theme |
| Shield, Warn, Error, Secure | as now | unchanged | unchanged | status colours keep their meaning; Copper is close to Warn, so it stays a logo-only colour |

If adopted, the welcome page's toolbar illustrations (.acc/.accs/.onacc in
engine/welcomepage.go, which draw the chrome's own buttons) must follow the
new Focus colour, and theme_test.go's contrast checks re-run.

Decided 2026-12-23 (coordinator): the window and taskbar icon is always
the logo on every platform, never a site's favicon; updateWindowIcon was
removed and favicons stay in the tabs.

## Always open private windows (alwaysprivate.go): leftovers

- Done 2026-12-24: macOS File › New Regular Window
  (platform.CommandNewRegularWindow, an optional item that
  platform.MenuCommandShower shows; watchAppMenu keeps it in step with
  the setting, and handleCommand opens the regular window).
- Done 2026-12-24: about:settings in a private window is the regular
  profile's (Firefox-style; profile.LinkRegular, engine/settings_private.go).
  Chrome controls that change a global setting from a private window
  (theme, Force dark / Ctrl+Shift+D, bookmarks bar, side tabs, toolbar,
  spelling, print options, cookie-banner lists, caret browsing) write the
  regular profile through b.mainPrefs() too (done 2026-12-24).
- about:help in the window (owner idea, 2026-12-24): the engine page
  (engine/abouthelp.go) shows a key table when Config.HelpKeys is set;
  text mode passes its own. ui has no shortcut table to generate it from:
  with one (keys, action, menu), the window could pass it and about:help
  would become the window's keyboard-shortcuts page. Until then it points
  to docs/shortcuts.md.
- Android memory (android-fixes, 2026-12-24; ui/mempressure.go handles
  platform.MemoryPressureEvent). [Done 2026-12-24, framemem: tab.img is
  gone; painting reads the engine's presented frame (Page.ReadFrame,
  ui/framemem.go) and hidden tabs keep no frame.] Still: the
  assistant panel's as.img is not freed when the panel closes; the back
  buffer Browser.buf is copied into the Android memfd on every Present
  (a "back buffer provider" platform interface would let ui render into
  the shared buffer directly: ~10 MB and one copy per frame less).

## Phone layout (phone_layout.go, tabswitcher.go; android-phoneui, 2026-12-24)
`b.phoneLayout()` (touch window: androidenv or platform.TouchEventer, and
the screen's smallest side < 600 dp) gives one 56 dp toolbar (address
bar, JS button, tab count, ⋮), a full-screen tab switcher, popups as
bottom sheets with 48 dp rows, 48 dp list-menu rows, full-width 52 dp
suggestions, and no address-bar focus at start-up. Desktop and tablet
layouts are unchanged (TestDesktopLayoutUnchanged). Leftovers:
- Android: private tabs need per-tab private profiles or a window
  multiplexer (single window); after M1. Until then "New private tab"
  and the new-window items are hidden (`singleWindowPlatform`).
- Bottom toolbar placement (a setting): needs the page origin at y = 0
  with the chrome below the page (b.ch is the page's top everywhere).
- [Done 2026-12-24] Desktop site row: the hooks `phoneDesktopSite` /
  `phoneSetDesktopSite` are set by ui/mobileviewport.go (android-viewport).
- Not touch-sized yet: the find bar, the site icon (24 dp wide), the
  zoom row of popups (not in the phone menu), the downloads bubble and
  the bookmark editor (anchored on ⋮).
- a11y.go and focus.go still describe the desktop toolbar (tabH/toolH
  bounds, back/forward/reload items) in the phone layout.
- [Done 2026-12-24, framemem] Thumbnails come from tab.snap, a 512 px
  wide snapshot of the top of the page made when the tab is hidden
  (ui/framemem.go snapTab).
- Translation bar (translate_bar.go): the language menu lists languages
  by English name only; native names ("Deutsch") would help.
- (android-lead, Pixel test) List menus on phones still show the desktop
  keyboard-shortcut hints (Alt+←, Ctrl+R, Ctrl+Shift+I): hide accelerator
  labels in the phone layout.
- (profile safety, 2026-12-24) Graceful quit on signals: DONE.
  ui.QuitAll (external.go) closes every window as Ctrl+Q does;
  cmd/browser quitOnSignal calls it, then closes the profile (10 s
  bound as the fallback). ui.OpenExternal takes URLs handed over by a
  second launch on the same profile (cmd/browser/instance.go).
- (profile safety, 2026-12-24; Android dogfood RE5572 Critical 2) The
  "profile in use" bar: DONE (profilelocked.go, session bar kind
  sessionBarProfileInUse; Config.ProfileInUse/RetryProfile,
  ErrReopenProfile; cmd/browser runs again on the profile).
- DONE (winstate, 2026-12-24): platform.WindowStateEvent{Hidden};
  ui/winstate.go setWindowHidden hides the current tab
  (Page.SetVisible) while the window is minimized/occluded, and
  switchTab/tab switcher/lifecycle keep it hidden meanwhile.
- (timer throttling, 2026-12-24) A minimised window should count as
  hidden, as in Chromium: call Page.SetVisible(false) for the window's
  active tab when it is minimised (iconified) and SetVisible(true) when
  it is restored, so its timers get background throttling
  (webapi/timerthrottle.go). Needs a platform event for the minimised
  state (platform has none yet: X11 _NET_WM_STATE_HIDDEN / WM_STATE
  Iconic, Wayland xdg_toplevel has no minimised state, Windows
  WM_SIZE SIZE_MINIMIZED, macOS windowDidMiniaturize). Occlusion
  tracking (Chromium on Windows and macOS: a window fully covered by
  others is hidden) is optional.
