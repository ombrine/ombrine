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
  about:settings#clear-data (the Clear browsing data dialog).

## Left

- Window size at `platform.Open` is not multiplied by the scale on X11 and
  Windows (device-pixel backends), so a 2x window opens small.
- No address-bar suggestions dropdown (`prof.History().Search(text, 8)` and
  bookmarks are available).
- macOS: the engine now has the Mac text-editing bindings (engine
  editkeys.go: ⌘ accelerator, ⌥←/→ word, ⌘←/→ line, Emacs Ctrl keys), but
  [Fixed 2026-12-23: on macOS Back/Forward are now ⌘[ / ⌘], as in Chrome.]
  `Browser.shortcut` (browser.go) took Alt+←/→ as Back/Forward
  before the page sees the key, so ⌥←/→ (word movement) in page text
  fields navigates instead on macOS. Wanted (request from engine,
  platfix 2026-12-23): on darwin no Alt+arrow history keys; Back/Forward
  are ⌘[ / ⌘] (Chrome; Chrome also uses ⌘←/→ when the focus is not in a
  text field, which needs a "key consumed" answer from the page). The
  address bar (`addrKey`) also lacks the Mac/Emacs moves.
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
Left: popups site setting is stored/editable but nothing enforces it
yet (engine popup blocker); no per-site cookie exceptions; restored
tabs all load at once (no lazy background restore); about:settings has
no live controls (no scripts on internal pages: each card has Save).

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

Left:
- AskWhereToSave is ignored (no save-as file chooser yet): the file goes
  to the downloads folder.
- The preview is not exposed in the chrome a11y tree.
- Margins are not draggable in the preview (Custom uses number fields).
- Requests: engine/webapi: window.print() must call `Config.OnPrint`
  (webapi/globals.go has a stub).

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
- Audio: needs engine Config.OnAudible func(bool) and Page.SetAudioMuted
  (engine/TODO.md); tabaudio.go hooks them by reflection / interface
  assertion, so the speaker icon and mute work as soon as they exist.
- A discarded tab is backed by a hidden 16x16 placeholder page
  (~250 KB-3.5 MB each, mostly the UA stylesheet), because other code
  assumes t.page != nil. A nil page would save that.
- Scroll restore after a discard uses Eval(scrollTo), so it needs
  scripting; engine NavigateRestore(url, x, y) would avoid that. Form
  state of iframes is not saved; a discard is refused for tabs with
  unsaved typed text instead.
- Memory pressure is computed here from runtime/metrics against
  debug.SetMemoryLimit (a copy of the engine's unexported bfcache rule);
  use an exported engine signal when there is one.
- Hover card memory estimate: needs engine Page.MemoryEstimate.
- Windows share one session: on quit all windows' tabs are saved and
  restored into one window (groups re-indexed). Per-window sessions need
  profile.Session to hold several windows.
- Dropping a dragged tab into another existing window, and raising a
  window, need platform support (window position / focus); only "drag
  out to a new window" is done. Multi-window untested on macOS.
- Restored sessions load every tab; restore-as-discarded for background
  tabs would make startup cheaper.

## Content blocking (contentblock agent, 2026-12-23)
- shield.go: toolbar shield (blocked-count badge, popup with the per-site
  switch, link to about:settings#content-blocking), keyboard focus stop and
  a11y node. The real browser creates the profile's `contentblock.Service`
  (lists downloaded in the background); tests pass `Config.ContentBlock`
  or get none (no shield, address bar width unchanged).
- Open: blocked images keep their broken-image placeholder (uBO collapses
  them); a "pause on all sites" entry in the popup.

## Downloads (feat-downloads, 2026-12-23)
- downloads.go: toolbar button (progress ring) once a download started,
  bubble (pause/resume/cancel/retry/keep/discard/open/show in folder,
  "download multiple files" prompts), save dialog for AskWhereToSave,
  Ctrl+J and the ☰ menu item open about:downloads. One download.Manager
  per profile, shared by its windows (dlReg); the last window closes it.
- The downloads button is in the toolbar Tab order and the chrome a11y
  tree (axDownloads, Enter/Space or the AT default action opens the
  bubble). Open: the bubble's rows are still mouse + Escape only (no
  keyboard focus inside it, no a11y nodes for its rows).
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
- Open: zero-suggest on focus (empty field); the bookmarks bar and find bar
  are not in the chrome keyboard focus order / a11y tree (focus.go,
  a11y.go); recently closed tabs are per window and not saved in the
  session; "Reopen closed tab" is not in the tab context menu
  (tabs_menu.go could call b.reopenClosedTab); the find bar searches the
  top document only (engine: no iframes yet).

## Password manager (passwords.go)

- The vault of a profile is never closed at exit (keys stay in memory
  until the process ends); app shutdown could call `vault.Close`.
- Switching the vault from the keyring to a primary password leaves the
  old keyring item behind (`keyring.Deleter` exists; nothing calls it).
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
- Open: "Save as…" saves the page by fetching
  its URL again (HTML only, no "complete page"). "Copy image" needs an
  image clipboard (`WriteClipboardImage(png)`): only platform/x11 has it
  (see platform/TODO.md); other backends hide the entry. No "Copy link
  text", "Copy link to highlight", "Paste as plain text" or Undo in the
  address bar.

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
- siteinfo.go owner: add Camera and Microphone rows (Ask/Allow/Block) to the site-info popup
  for http(s) pages, from `b.sitePermissionRows()` and applied with `b.setSitePermission(kind, v)`
  (permission.go; revoking while the device is in use stops the tab's capture). Show "In use"
  when `Live`.
- hover card (hovercard.go): optionally a "Using your camera" line from `b.tabCapture(t)`.

### Left
- The capture icon shares the right end of the address bar with the key and zoom indicators;
  the address text is not clipped short of it (same as the key icon).
- The picker has no scroll bar: more sources than fit are reached with the arrow keys.
- Thumbnails of "This tab" are the frame the engine took at request time (no live preview).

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

- Accessibility: the panel and its toolbar button are not yet in the
  chrome accessibility tree (a11y.go) or the Tab focus order
  (focus.go toolbarItems); the chat should be a log region with the
  input as a text field and the confirmation as an alertdialog.
- The input is single-line (textField); Shift+Enter does nothing yet.
- Fixed width (380 px, at most 45% of the window); no drag to resize.
- The chat lives with the window and is not saved; the model picker
  choice is per window.
- Italic Markdown is drawn upright (no oblique chrome face).
