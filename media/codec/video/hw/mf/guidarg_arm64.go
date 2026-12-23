//go:build windows

package mf

import "unsafe"

// guidArg passes a GUID by value: a 16-byte composite goes in two
// general registers on arm64.
func guidArg(g *guid) []uintptr {
	w := (*[2]uint64)(unsafe.Pointer(g))
	return []uintptr{uintptr(w[0]), uintptr(w[1])}
}
