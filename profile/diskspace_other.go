//go:build !(linux || darwin || windows)

package profile

// diskSpace is not implemented on this platform: the quota code uses
// its fixed fallback (see fallbackDiskTotal).
func diskSpace(path string) (total, free int64, ok bool) { return 0, 0, false }
