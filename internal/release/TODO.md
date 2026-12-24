# internal/release and internal/buildinfo — status and leftovers

2026-12-24 (owner decision): Ombrine has no updater. internal/update was
split: build identification and semver went to internal/buildinfo (the
browser's only release-related package), the signing formats (DSSE,
manifest, HSTS list) to internal/release, which only cmd/release-sign
imports. internal/update, ui/update.go and netload/hsts_refresh.go are
build-ignored and queued for deletion (the owner's tidy script). The
updater's prefs sections are dropped on load (profile/prefs_obsolete.go).

Leftovers:
- Releases publish only the archives, the APK, BUILDINFO.txt and an
  unsigned SHA256SUMS (owner decision 2026-12-24: no release signing key;
  docs/releasing.md). release-sign and all its formats (`sums` signatures,
  `manifest`, `hsts`) are kept on owner request but unused by releases;
  drop them if no distribution channel ever needs a signature.
- The legacy `application/vnd.browser-go.*` payload types and the
  "browser-go" product are still accepted by `Open`/`Validate`; drop them
  once nothing signed with them can exist (nothing shipped).
- release-sign cannot prompt for a passphrase (no terminal echo control in
  the stdlib); it reads -pass-file, which can be a pipe.
- The minisign format is not written (it needs BLAKE2b, which is in
  x/crypto, not allowed). Moot while releases are unsigned.
- `sums` takes exactly one key (no rotation process is documented, since
  releases use no key).
- Profiles of older versions may hold `HSTS Preload Update.json`; nothing
  reads it and nothing removes it (docs/updates.md says it can be
  deleted).
