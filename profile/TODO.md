# profile — TODO

## Requests from platform (macOS/Windows VM test, 2026-12-23)
- DONE (platfix, 2026-12-23): native profile locations via
  internal/appdirs. Profile: XDG data on Linux/BSD (unchanged),
  `~/Library/Application Support/browser-go/profile` on macOS,
  `%LOCALAPPDATA%\browser-go\User Data` on Windows. The default
  profile's disk cache moved out of the profile to `DefaultCacheDir`
  (`$XDG_CACHE_HOME/browser-go/cache`, `~/Library/Caches/browser-go/cache`,
  `%LOCALAPPDATA%\browser-go\Cache`); `Options.CacheDir` overrides, a
  custom `Dir` keeps `Dir/cache`. migrate.go moves an old
  `~/.local/share` profile on macOS/Windows once (rename under the old
  profile's lock, else copy + rename, else keep using the old directory)
  and the old in-profile cache. `ReadPrefs("")` reads the old location
  until it is migrated. netload's protected roots follow (appdirs).
- DONE (rebrand, 2026-12-23): the product is now Ombrine. The folders are
  `ombrine` on Linux/BSD and `Ombrine` on macOS/Windows; `Open` migrates
  the default profile from the most recent old location holding one
  (`appdirs.LegacyProfileDirs`: the same OS folder named `browser-go`,
  then on macOS/Windows `~/.local/share/browser-go/profile`) with the
  same rename/copy/keep rules, and then the old `browser-go` cache folder
  (migrate_rename_test.go). Backups (profile/backup) are written with
  format "ombrine-profile"; "browser-go-profile" is still imported.
- Open: contentblock.NewForProfile (private windows) reads
  `profile.DefaultDir()` directly, so a private window opened before the
  first regular launch after the upgrade does not see the old profile's
  filter lists.

## Request from LEAD-PC (WebRTC, 2026-12-23)
- WebRTC prefs (design decisions D3/D4/D5) live in a feature-owned extra section, no profile change
  needed: `rtc.PrefsKey` ("webrtc") read with `PrefStore.Extra`, decoded by `rtc.ParsePrefs`,
  written with `rtc.Prefs.Marshal` + `SetExtra`. Defaults: `Enabled` false (WebRTC off until the M2
  gate and a security review), secure contexts only, no direct UDP with a proxy, IP handling
  "default". PERM-UI may promote these to typed `Prefs` fields with the settings UI; if so, keep
  reading the extra section once for migration. Camera/microphone `SiteSettings` and the device-id
  salt are PERM-UI's requests (design e.5).
- PERM-UI (2026-12-23): no profile change needed. Camera/microphone decisions, embargo records and
  the device-id salt live in the feature-owned extra section "mediaPermissions" (engine/permissions.go,
  bounded below the 64 KiB extra limit; keyed by serialized origin, not site, as Chromium does), and
  the WebRTC prefs stay in "webrtc".

## Containers (fs-containers, 2026-12-23; containers.go)
- Done: `Profile.Containers()` (Personal/Work/Shopping/Banking + custom, at most 32; site
  assignments, at most 2000; containers.json, fuzzed decoder `FuzzDecodeContainers`); a container
  profile (`ContainerSet.Open`) has its own cookie jar, HSTS, memory (16 MiB) and disk (64 MiB,
  `<cache dir>/../container-cache/<id>`) HTTP cache, NetworkState, localStorage, IndexedDB buckets
  and `PermissionPrefs` (containers/<id>/prefs.json, extras only); History/Bookmarks/Prefs/
  Favicons/DownloadHistory are the root's. `Namespace()` ("" on-disk, unique per in-memory and
  container profile) keys process-wide registries (webapi BroadcastChannel and Web Locks, the JS
  code cache partition). `Clear` / `Remove` (deletes the directories). Memory: ~2 KB heap per
  opened empty container with its loader (`TestContainerMemory`); each then grows like a profile
  (its memory cache is capped at 16 MiB).
- Open: the storage quota (`MaxBucketQuota`, global min(10 GiB, 33% free)) is per container
  profile, so N containers may use N times the global cap; share one budget across a root and its
  containers if that matters.
- Open: HSTS is per container (a container does not learn the root's dynamic HSTS hosts; the
  preload list applies everywhere). Isolation over convenience, as Firefox.
- Open: session restore keeps a tab's container (`SessionTab.Container`), but the recently
  closed tabs written to the session file (`ClosedTab`) do not carry it yet (in-run reopen does).

## Finding (fs-jstiers, 2026-12-23)
- `prefs_js_test.go` never runs: the `_js` filename suffix is a GOOS=js
  build constraint (`go list -f '{{.IgnoredGoFiles}}' ./profile` lists
  it). Rename it (e.g. `prefs_jsdefault_test.go`); jstier_test.go covers
  the trust tiers meanwhile.

## Privacy defaults (fs-privacy, 2026-12-23)
- The strict first-run posture should set `Prefs.HTTPSOnly = true` (DefaultPrefs keeps it off so
  agents, tools and tests are not upgraded); owner of the postures: fs-firstrun.
- Clear on exit has no keep-list of sites (Firefox's "Manage exceptions"); a SiteSettings toggle
  would fit. The HTTP cache is cleared whole, not per site (SiteData shows no cache size).
- Storage Access decisions live in the permission prefs' "storageAccess" section (cached per
  PrefStore in privacy.go); revisit if the permission store gets a common typed API.

- vault passkeys (vault/passkey.go): older builds drop the "passkeys"
  payload member when they rewrite the vault (unknown JSON field).
  Passkeys are not part of CSV export (private keys) — a CXF export is in
  webauthn/TODO.md.
- vault: HTTP authentication logins are saved per origin like form
  logins (engine/httpauth.go); Chromium keys them by origin + realm
  (signon realm "https://host/realm") so that two realms of one server
  keep separate logins. A Realm field (and matching it in the dialog
  fill) would do it.
- profile/backup (.bgprofile export/import, about:settings "Back up and
  restore"): not included are cookies, site storage (localStorage,
  IndexedDB), the HTTP cache, favicons, the session, download history and
  a container's own data (only container definitions and site
  assignments). Settings are applied whole in both modes (the download
  folder is kept); a per-setting merge would need a diff preview. The
  import path is typed: an open-file dialog from the UI (a Settings
  Action cannot open one) would be nicer. No scheduled automatic backups.
- navigator.storage.estimate(): a persistent profile's quota still drops
  by other sites' usage once the buckets near the global quota (10 GiB or
  a third of the free space), and on disks under 20 GiB it reveals the
  disk size (total/10). Report a coarse, usage-independent value.
- StorageKey has no cross-site ancestor bit (Chrome's ancestor chain
  bit): an A>B>A frame (same-site with the top, under a cross-site frame)
  must not share the top site's first-party storage, so the engine gives
  such documents page-memory localStorage/IndexedDB (engine/isolation.go,
  storagekey.go). Add the bit to StorageKey (bucket id, localStorage key)
  so these partitions can persist like Chrome's.
- DiskCache: netload.CacheStoreHolder: DONE (2026-12-24, Holds in
  diskcache.go; a dropped or failed save also drops the key's older
  version on disk; TestDiskCacheHolds).
- Windows (VM run, 2026-12-24): DONE. kv compaction closes the
  snapshot and the old log before the rename and reopens (compact.go);
  the history journal is closed for its rewrite (renameNeedsClose);
  bucket lastUsed is strictly increasing (storageManager.nowLocked: the
  coarse Windows clock tied buckets and the eviction order fell to the
  id hash); POSIX-mode checks skip on Windows. The whole profile/...
  suite passes there (3 runs).
