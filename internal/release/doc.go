// Package release holds the release owner's signing formats: DSSE
// envelopes with Ed25519 signatures, the signed release manifest
// (versions, per-OS/arch/variant archive URL + SHA-256 + size) and the
// signed HSTS preload list. Only cmd/release-sign imports it.
//
// The browser has no updater (owner decision, 2026-12-24) and never
// links this package (cmd/browser's TestBrowserHasNoUpdater checks the
// import graph): people download new versions from the GitHub Releases
// page and check them by hand against SHA256SUMS and its signature
// (docs/updates.md). docs/releasing.md is the owner's guide.
//
// Signed files are DSSE envelopes (the in-toto/Sigstore "Dead Simple
// Signing Envelope": the payload is signed as opaque bytes together with
// its type, so there is no JSON canonicalization):
//
//	{"payloadType": "application/vnd.ombrine.update-manifest+json",
//	 "payload": "<base64 of the manifest JSON>",
//	 "signatures": [{"keyid": "<16 hex digits>", "sig": "<base64>"}]}
//
// Several keys may sign one file, which is how a key is rotated. Parsing
// is bounded (envelope and payload sizes, entry counts, string lengths)
// and fuzzed, since cmd/release-sign verify reads files given to it.
package release
