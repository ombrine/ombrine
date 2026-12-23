package gctune

import (
	"math/bits"
	"syscall"
	"unsafe"
)

// systemLogicalProcessorInformation is SYSTEM_LOGICAL_PROCESSOR_INFORMATION.
type systemLogicalProcessorInformation struct {
	processorMask uintptr
	relationship  uint32
	_             [16]byte // union (cache descriptor / reserved)
}

// cpuCounts returns the number of logical CPUs and of physical cores
// (GetLogicalProcessorInformation), 0, 0 if unknown.
func cpuCounts() (logical, cores int) {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetLogicalProcessorInformation")
	if proc.Find() != nil {
		return 0, 0
	}
	var n uint32
	proc.Call(0, uintptr(unsafe.Pointer(&n)))
	sz := uint32(unsafe.Sizeof(systemLogicalProcessorInformation{}))
	if n == 0 || n > 1<<20 {
		return 0, 0
	}
	buf := make([]systemLogicalProcessorInformation, n/sz+1)
	n = uint32(len(buf)) * sz
	if r, _, _ := proc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return 0, 0
	}
	for _, e := range buf[:n/sz] {
		if e.relationship == 0 { // RelationProcessorCore
			cores++
			logical += bits.OnesCount64(uint64(e.processorMask))
		}
	}
	return logical, cores
}
