//go:build linux

package gctune

import (
	"bytes"
	"os"
	"syscall"
)

const prSetTHPDisable = 41 // PR_SET_THP_DISABLE

// thpAlways reports whether the system uses transparent huge pages for
// all memory (not only where a program asks for them).
func thpAlways() bool {
	b, err := os.ReadFile("/sys/kernel/mm/transparent_hugepage/enabled")
	return err == nil && bytes.Contains(b, []byte("[always]"))
}

// prctlTHPDisable sets (off) or clears the "THP disable" flag of the
// process's address space; false when the kernel refuses.
func prctlTHPDisable(off bool) bool {
	var v uintptr
	if off {
		v = 1
	}
	_, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetTHPDisable, v, 0, 0, 0, 0)
	return e == 0
}
