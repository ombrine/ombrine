package gctune

import (
	"os"
	"path/filepath"
	"strings"
)

// cpuCounts returns the number of logical CPUs and of distinct physical
// cores in the machine's CPU topology (sysfs), 0, 0 if unknown.
func cpuCounts() (logical, cores int) {
	dirs, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*")
	if len(dirs) > 4096 {
		return 0, 0
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		b, err := os.ReadFile(d + "/topology/thread_siblings_list")
		if err != nil {
			continue // offline CPU
		}
		pkg, _ := os.ReadFile(d + "/topology/physical_package_id")
		logical++
		seen[strings.TrimSpace(string(pkg))+"/"+strings.TrimSpace(string(b))] = true
	}
	return logical, len(seen)
}
