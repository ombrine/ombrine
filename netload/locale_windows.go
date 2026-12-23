//go:build windows

package netload

import (
	"syscall"
	"unsafe"
)

var procGetUserDefaultLocaleName = syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultLocaleName")

// osLanguages returns the user default locale name ("fr-FR"); LANG and
// friends (set by MSYS/Cygwin shells) take precedence when present.
func osLanguages() []string {
	if l := envLanguages(); len(l) > 0 {
		return l
	}
	if procGetUserDefaultLocaleName.Find() != nil {
		return nil
	}
	var buf [85]uint16 // LOCALE_NAME_MAX_LENGTH
	n, _, _ := procGetUserDefaultLocaleName.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || n > uintptr(len(buf)) {
		return nil
	}
	return []string{syscall.UTF16ToString(buf[:n])}
}
