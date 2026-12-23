package gctune

import (
	"encoding/binary"
	"syscall"
)

// cpuCounts returns the number of logical CPUs and of physical cores
// (sysctl hw.logicalcpu / hw.physicalcpu), 0, 0 if unknown.
func cpuCounts() (logical, cores int) {
	get := func(name string) int {
		s, err := syscall.Sysctl(name)
		if err != nil {
			return 0
		}
		b := make([]byte, 4) // Sysctl drops a trailing NUL byte
		copy(b, s)
		return int(binary.LittleEndian.Uint32(b))
	}
	return get("hw.logicalcpu"), get("hw.physicalcpu")
}
