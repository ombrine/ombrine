//go:build !linux && !windows

package download

// moveNoReplace moves tmp to target, never replacing a file at target.
// Without an atomic no-replace rename reachable from pure Go here
// (macOS's renamex_np(RENAME_EXCL) needs libc), it is an exclusive create
// plus copy.
func moveNoReplace(tmp, target string) error { return copyNoReplace(tmp, target) }
