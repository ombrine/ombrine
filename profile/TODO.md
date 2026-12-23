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
