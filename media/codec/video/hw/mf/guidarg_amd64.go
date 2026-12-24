//go:build windows

package mf

import "unsafe"

// guidArg passes a GUID by value: on x64 Windows, 16-byte structs are
// passed by reference to a caller-owned copy. The address is returned as
// an integer, so the caller must pin g for the whole call (the callee does
// not write it).
func guidArg(g *guid) []uintptr {
	return []uintptr{uintptr(unsafe.Pointer(g))}
}
