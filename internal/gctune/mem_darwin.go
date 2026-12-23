package gctune

import (
	"encoding/binary"
	"syscall"
)

// physicalMemory returns the machine's memory in bytes (0 if unknown).
func physicalMemory() int64 {
	s, err := syscall.Sysctl("hw.memsize")
	if err != nil {
		return 0
	}
	// Sysctl returns the raw value with a trailing NUL dropped
	b := make([]byte, 8)
	copy(b, s)
	return int64(binary.LittleEndian.Uint64(b))
}
