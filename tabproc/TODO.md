# tabproc TODO

- An out-of-memory stop ends a tab process (the tab shows its crashed
  state, not the engine's out-of-memory page): the browser cannot
  check a tab's claim that it let its memory go. The tab process
  budget (ui/tabbudget.go) measures tab processes from the OS
  (host.Tab.ProcessMemory): /proc on Linux and Android,
  K32GetProcessMemoryInfo on Windows, and proc_pidinfo on macOS.
  The memory governor still uses the tab's weight report, its own word.
- Memory Saver: a page with form edits, media or custom history state
  is not discarded in a tab process (its state would need a bounded
  transport); the browser's Do sees only the discard snapshot.

- document.cookie goes to the browser (broker/cookie.go): one round
  trip per read, uncached, cut at 96 KiB of cookies (one process
  returns them all). A cache in the tab would need the browser to
  invalidate it on every jar change (responses, other tabs). The
  Storage Access API's unpartitioned cookies (engine/storageaccess.go)
  are not carried. localStorage, storage events, BroadcastChannel and
  Web Locks, IndexedDB and the Cache API go through the browser
  (host/storage.go, host/bucket.go). Service workers still live in
  the tab process. sessionStorage is
  browser-owned and retained across crash and Memory Saver process
  replacement (host/sessionstorage.go); file and opaque-top documents
  still use the engine's memory path.
- `broker/navdownload.go` copies the engine's download decision
  (engine/downloads.go `mustDownload`, `canRender`, `bookType`,
  `isComic`). Engine: export it from a small shared package so the two
  cannot drift (a type the engine downloads but the broker commits
  gives a tab that origin's authority).
- History steps get a 15 s browser-class grant limited to URLs the tab
  committed; a per-entry record (as the engine's session history) would
  be tighter.
- Input coalescing, if added in tabproc, must sum MouseEvent.DX/DY
  (locked pointer moves).
- Windows: frames.release is a no-op (Linux frees hidden tabs' frame
  pages with MADV_REMOVE). Decommitting a view of a pagefile-backed
  section needs a kernel32 call (unsafe, in the security-unsafe list).
- Windows frame memory: a section is committed whole when made, so
  DefaultShm is two 4K frames there (64 MiB per tab, charged even if
  unused; a larger viewport fails to resize). Better: SEC_RESERVE in
  platform/helper, with the browser committing each layout's slots in
  its own view before the tab draws (never the tab alone: an
  uncommitted page read by the browser would fault).

## Before the default flips (2027-01-01)

- Done 2027-01-01: amazon.fr in tab mode is on par with one process on
  every step (docs/tab-isolation.md); the hover gap was the benchmark
  (no web storage in its tab, a cookie banner over the targets), and
  perfbench now reads the tab's page-loop thread CPU (KBenchLoop).

## Capture

- Frames go over the connection in 64 KiB credit steps: fine for a
  camera, heavy for 1080p screens. Use a shared-memory ring like the
  tab's own frames.
- Device IDs a page sees (engine's per-origin hashing) use the tab's
  in-memory salt: they change when the tab process restarts. The
  browser could hand stable per-origin handles instead.
- Windows: tab processes scan only the system fonts, not the user's
  (`%LOCALAPPDATA%\Microsoft\Windows\Fonts`): the AppContainer cannot
  read them. (Linux, Android and macOS tabs get the font directories
  from the sandbox, user fonts and expanded MobileAsset globs included.)
- Touch input: taps, pans, flings, raw touch events with their answers,
  pinch and double-tap zoom, long press and the touch selection are
  forwarded (host/touch.go, host/menu.go). Fast-pan eligibility is reported
  with the page feature state after compositor frames.
- Developer tools support read-only DOM inspection via F12 and the
  context menu. Editing, matched CSS rules and the other panels still
  need cross-process support.
- Input methods: compositions and soft keyboard edits reach the tab;
  its caret and field reports are clipped to its viewport and paced
  (host/textinput.go). Touch sheets for <select>, date, time and color
  are shown at most once per user input (host/sheet.go); a sheet still
  shown when its process crashed is closed only by the user (its answer
  is dropped).
- Audio output plays in the browser (host/audio.go, issue #33), which
  also shows the speaker icon and applies the tab mute (internal/audible).
  The browser's own autoplay gate is coarser than the engine's block
  modes (host/autoplay.go: any input since the origin changed). Not yet:
  samples in shared memory instead of 64 KiB messages.
- Apps and games (docs/widgets.md) have dedicated processes, broker
  policy, Web Storage and offline IndexedDB. Replace the 16 MiB
  IndexedDB snapshot with shared browser-side transactions so a
  concurrent writer can continue without reopening the app. Cache
  API, online WebSockets and private app processes remain open.
- Parity with one process (2026-12-31 audit; done: HTTPS-Only, typed
  network errors and interstitials, session restore and saved
  back/forward history, display and accessibility preferences, request
  bodies over 64 KiB, file inputs, IME and soft keyboards, touch form
  sheets, WebSockets, localStorage, storage events, BroadcastChannel
  and Web Locks, beforeunload, hung-script and OOM stop, Memory Saver
  discard, blob:, data: and POST downloads, allow selection and caret
  browsing, content blocking (counts, request log, cosmetic filters,
  scriptlets, picker) and JavaScript tiers, password fill and save,
  passkeys, HTTP auth, Android tests at the reduced level). Still
  missing in tab processes: the agent and the assistant (refused with
  an explanation: agent needs bounded commands to the tab's document),
  service workers through the browser,
  WebTransport. GPU and hardware video now have in-tab paths;
  the remaining parity work is listed below. Credentials: save
  offers need a top-level form submission the broker carried (POST,
  now also GET; script and single-page logins offer nothing; a
  login the server rejected with an error status offers nothing; one
  the server rejects with the form again at status 200 is not
  recognised, as the engine's afFailedSignIn does, and still offers);
  passkeys in frames fail closed (needs browser frame-policy records);
  conditional mediation opens the account panel instead of merging
  rows into the field's dropdown, and lacks the signal methods;
  password generation and address autofill now go through the
  browser picker, as saved-password fill does; a generated password
  the user accepts is presaved by the browser. Still unlike one
  process: a change-password form without a user name field cannot
  match the login by the current password (it never crosses the
  protocol), and an address fill returns every field of the chosen
  address, not only the fields the form asked for. The
  error page record (broker/failure.go) holds only the newest
  top-level navigation.
- An iframe's sandbox attribute reaches the broker as one bit: a frame
  with sandbox="allow-scripts allow-popups allow-downloads" gets its
  popups refused, downloads blocked and modals auto-dismissed, which
  work in one process (the engine's opaqueClient gives the broker no
  tokens; CSP sandbox headers do). The tab would have to report the
  attribute's tokens, intersected with the opener's broker policy as
  popupsandbox.go does for CSP.
- Favicons now reach the browser through the whole pipeline in a tab
  process, each under its own document's URL (TestTabFavicon). An icon
  still in flight when its document is replaced is dropped twice, and
  only the second gate can be tested: the engine refuses to publish an
  icon once its document was replaced, and the browser's broker record
  drops one that was already on the wire. The engine and the broker
  commit the replacement within one relay of each other, so a
  well-behaved tab can only produce the second case inside a
  sub-millisecond wire race that no test can arrange; the host's gate
  for such a message is covered by
  TestFaviconIsBoundToTheCommittedDocument's forged payloads.
- Accessibility now transports bounded incremental engine updates, actions,
  and text geometry queries (TextQuerier.CharRects/OffsetAt). Strings are
  cut to the transport's bound before an update is sent. An update the
  transport still cannot carry (a publication of more than 4,096 nodes,
  where the Mirror allows 400,000) now ends only the tab's accessibility:
  the browser drops that subscription's tree and the page keeps running.
  A bounded engine-side projection would keep large pages accessible.
- CSP connect-src (fetch, WebSocket) is applied in the tab only; the
  broker could keep each document's policy and check it too.
- Fetches of an opaque https document go to netload with about:blank
  as initiator and top level, so mixed content does not block their
  http subresources in the browser (the tab's engine does).
  WebSockets pass the committed URLs (broker/websocket.go); fetches
  need a field for the mixed content context.
- WebSocket deflate: the work a frame costs is counted per frame, not
  per inflated byte (webapi, also in one process): a server can make
  the browser inflate up to 4 MiB a frame, 1024 frames a second.
- A view-source page records no visited URL: Back to it loads its
  source with the tab's own authority (no SameSite=Strict cookies).
- Tab-mode UI coverage, measured 2027-01-02
  (BROWSER_TAB_PROCESS=1 go test ./ui/: 582 pass, 65 tab-mode
  skips; 11 more skip for environment gates - screenshots, soak,
  profiling, dictionaries - in any mode). Three groups:
  1. the behaviour is missing in tab mode (a product gap): the
     agent and the assistant cannot drive tab-process tabs (8
     tests); a tab process's user agent is fixed at its start, so
     a UA-identity change never reaches its reload
     (TestSiteInfoUAIdentity); PRIMARY selection from the
     search box is not written (TestSearchBoxSelectionFlow); the
     touch scroll indicator overlay is not shown
     (TestTouchScrollIndicator); a top-level file: navigation is
     refused (TestShowInFolderFallback); single-page logins offer
     no password bubble (TestUIPasswordBubbleDoesNotStealKeys).
  2. the behaviour works but the test reads in-process state
     (51 tests skip on "no in-process engine page"): they call
     engine.Page directly - Eval, WaitIdle, in-process memory
     figures, discard internals, PDF zoom, the reader button,
     passkey dialogs, theme and spelling settings, touch sheets,
     translate, the inspector and its dock, the memory governor.
     Each needs a rewrite that drives the browser the way a user
     does, or a protocol surface to ask the tab.
  3. not meant to exist in tab mode: back/forward cache across a
     discard (TestDiscardDropsBFCache) - a discarded process keeps
     nothing by design - and the engine's frame trim under memory
     pressure (a tab process's frames live in shared slots the
     browser owns); TestMemoryPressureDiscards asserts the frame
     trim in one process and the discard itself in both.
  No longer gaps: queued pointer-lock grants (all pointer-lock
  tests pass in tab mode) and remotePage retention after a run
  ends (TestRunEndReleasesProfileRegistries passes in tab mode).
- A top-level file: navigation is refused in a tab process (the
  sandbox cannot open files; the broker's navigation tokens are
  http/https only), so "Show in folder"'s folder listing and file:
  downloads opened in a tab do not work there yet. The browser would
  have to fetch the file itself and hand the tab bounded bytes.

## Page features

- Reader extraction, PDF zoom, responsive preview, layout-pending and fast-pan
  state run in the tab; desktop-site is browser-owned and replayed on restart.
  Screen geometry is a browser-to-tab snapshot. Reader typography choices remain
  process-local (there is no profile in a tab).
- PDF saves retain at most 64 MiB of the browser-fetched current document, one
  buffer operation at a time. Saving uses that original immutable response;
  child-generated PDF form updates are deliberately not accepted as site bytes.
  Embedded PDF saving and local data/blob PDF saving retain their existing paths.
- Spelling checks/suggestions query a browser-owned checker in bounded chunks;
  dictionary files and personal dictionary mutation never cross the protocol.
- External drops issue one expiring handle for the OS-provided paths, redeemable
  once after an accepted drop. Text is sent in bounded pieces up to the engine's
  1 MiB limit; URI metadata must fit the 96 KiB feature-message limit. Pre-drop
  items carry only extension-derived MIME placeholders, never filesystem paths.

## GPU and media

- Browser-owned immutable capability selection and a precommit broker gate
  protect top-level policy transitions. Permissions replace the process;
  single-process mode retains the GPU/media helpers.
- Per-document GPU/decode/encode decisions now query browser records with a
  bounded document-ID-only request; the child cache is bounded and invalidated
  on permission refresh. Reload existing contexts after a frame-only policy
  change. Transport GPU hints and hardware-video prompts through bounded
  browser-authorized records. Preserve full navigation/history/form/POST state
  across policy swaps (same-document reload history is retained).
- The current native GPU backend is GLES on Linux. Windows/macOS policy rules
  and native video reuse are present; D3D/Metal WebGL renderers are not present
  in the original helper code and still need implementations.
- Local GPU staging is capped at eight 128 MiB contexts; share the upload and
  download arenas across contexts to match the helper's context budget without
  multiplying staging memory. Native driver allocations also need accounting.
- The spare (host/spare.go) is strict only; processes are never shared
  (owner decision 2027-01-01: the cap discards, ui/tabbudget.go). A
  hardware spare would need an exact capability match.
  A spare is not restarted after a failed start (deliberate: the next
  tab's own start reports why), and one that exited before it was taken
  is only noticed by its watcher: a tab adopting it in between waits
  for its own start timeout. A single delayed retry and a liveness
  check at adoption would close both.
- The wire protocol has no version negotiation: a field added to a
  message (FormSubmit, the favicon's document ID) makes a browser and
  a tab process of different builds refuse each other's messages, which
  fails closed. A version in Init would turn that into a clear error
  if mixed builds ever run together.
- Frames in a GPU or media tab process: a frame runs in its parent's
  process, so a frame from a site without the same permission is
  refused there (host AcceptHardwareFrame), where one process would
  show it. Out-of-process frames would let it load in a strict process.

- Browser storage transport uses tighter bounds than in-process storage:
  eight bucket documents per tab, 256 backend handles per document, 32 MiB
  staged writes per tab, 2 MiB envelopes, 1 MiB structured clones with 10000
  nodes, and 512 KiB cache query results. Large legitimate operations can
  fail earlier. File/opaque-top storage, worker lifecycle reconnection and
  transport saturation parity need further coverage before shipping.

## Blob URLs and translation

- Browser-owned blob URLs use broker document storage identities, bounded chunk
  transfers and creator-document/process lifetime. Downloads capture original
  browser bytes before revocation. Top-level blob navigation keeps the engine's
  existing raster-viewer restriction.
- Translation reuses the UI's provider, consent and extraction flow. Browser
  document epochs guard the child operations; results are split into bounded
  messages. Mutation notifications retain the engine debounce and are browser-epoch checked.
- SelectedText, cancelable zoom wheels and context element references cross the
  browser-initiated bounded misc protocol. Selection replies are cut to the
  requested limit and dropped after a document changes.

## WebRTC

- Browser ICE relay implemented in host/rtc.go and tab/rtc.go. Real sandboxed
  tests cover two peers, capture tracks and data channels, plus handle,
  document, metadata destination, unselected-send and resource refusals.
- TURN/proxy and mDNS use the existing ICE implementation but still need
  dedicated cross-process interoperability tests. Live conferencing sites
  have not been tested under the relay.
- Polling and synchronous packet IPC add latency and allocation cost; use a
  bounded shared packet ring if measurements require it. Very large stats
  pages can fail the conservative JSON reservation limit.

## RTC review follow-ups

- Owner decision (2026-12-31): resolve TURN locally and proxy only checked IPs; matches Chrome/Firefox when local DNS works, stricter than Chrome (which falls back to the hostname) when local DNS fails.
- remoteICE.Close ignores a host refusal/timeout. Document revocation or tab
  exit eventually frees the agent; consider bounded acknowledgement/retry
  without opening an unbounded control path.
