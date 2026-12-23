//go:build !linux && !darwin && !windows

package gctune

// cpuCounts returns 0, 0 (unknown): GOMAXPROCS is left alone.
func cpuCounts() (logical, cores int) { return 0, 0 }
