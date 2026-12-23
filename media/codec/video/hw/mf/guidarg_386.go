//go:build windows

package mf

import "unsafe"

// guidArg passes a GUID by value: four dwords on the 386 stack.
func guidArg(g *guid) []uintptr {
	w := (*[4]uint32)(unsafe.Pointer(g))
	return []uintptr{uintptr(w[0]), uintptr(w[1]), uintptr(w[2]), uintptr(w[3])}
}
