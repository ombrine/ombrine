// Package seatbelt confines the calling process with the macOS sandbox
// (Seatbelt), through purego and without cgo, for the browser's helper
// processes (platform/helper calls Init from Stage2.LockDown). It lives
// under platform/darwin because purego is allowed only there.
//
// The API is sandbox_init(3) with a custom profile string (SBPL, the
// Scheme-like Sandbox Profile Language) and sandbox_free_error. Apple
// marked sandbox_init deprecated in OS X 10.8 (in favour of App Sandbox
// entitlements, which need a signed app bundle), but it is still present
// on macOS 26, and Chromium and WebKit still use it (or its sibling
// sandbox_init_with_parameters) to confine their own renderer, GPU and
// utility processes. The profile language is private and undocumented;
// the system's own profiles under /System/Library/Sandbox/Profiles and
// Chromium's (sandbox/policy/mac/*.sb) are the references. A profile that
// fails to compile, or a missing symbol, is an error: callers must fail
// closed.
//
// Owner: the media helper (platform/mediahelper); nothing else in
// platform/darwin is used.
package seatbelt
