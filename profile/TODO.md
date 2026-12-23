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
