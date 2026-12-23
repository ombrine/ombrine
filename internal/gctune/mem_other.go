//go:build !linux && !darwin && !windows

package gctune

// physicalMemory returns 0 (unknown): no memory limit is set.
func physicalMemory() int64 { return 0 }
