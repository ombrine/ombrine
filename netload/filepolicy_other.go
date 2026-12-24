//go:build !linux

package netload

import "os"

// useOPathWalk: only Linux (Android) walks with O_PATH (filepolicy_linux.go).
func useOPathWalk() bool { return false }

func openResolvedOPath(real string, flag int) (*os.File, error) { return nil, ErrProtectedPath }
