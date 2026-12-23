//go:build windows

package mf

import "unsafe"

// guidArg passes a GUID by value: on x64 Windows, 16-byte structs are
// passed by reference to a caller-owned copy. g must stay alive across the
// call (callers pass package-level GUIDs; the callee does not write it).
func guidArg(g *guid) []uintptr {
	return []uintptr{uintptr(unsafe.Pointer(g))}
}
