//go:build windows

package netload

import (
	"syscall"
	"unsafe"
)

var (
	kernel32                        = syscall.NewLazyDLL("kernel32.dll")
	procGetUserPreferredUILanguages = kernel32.NewProc("GetUserPreferredUILanguages")
	procGetUserDefaultLocaleName    = kernel32.NewProc("GetUserDefaultLocaleName")
)

// osLanguages returns the user's preferred UI languages (what Chromium's UI
// locale follows: GetUserPreferredUILanguages, e.g. ["fr-FR", "en-US"]),
// else the user default locale name; LANG and friends (set by MSYS/Cygwin
// shells) take precedence when present.
func osLanguages() []string {
	if l := envLanguages(); len(l) > 0 {
		return l
	}
	if l := uiLanguages(); len(l) > 0 {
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

// uiLanguages calls GetUserPreferredUILanguages(MUI_LANGUAGE_NAME), which
// fills a double-NUL-terminated list of language names. A list longer than
// the fixed buffer fails the call; the caller then falls back.
func uiLanguages() []string {
	if procGetUserPreferredUILanguages.Find() != nil {
		return nil
	}
	const muiLanguageName = 0x8
	var buf [1024]uint16
	var num uint32
	size := uint32(len(buf))
	ok, _, _ := procGetUserPreferredUILanguages.Call(muiLanguageName, uintptr(unsafe.Pointer(&num)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size == 0 || size > uint32(len(buf)) {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < int(size) && len(out) < 4*maxLanguages; i++ {
		if buf[i] != 0 {
			continue
		}
		if i == start {
			break // the terminating empty string
		}
		out = append(out, syscall.UTF16ToString(buf[start:i]))
		start = i + 1
	}
	return out
}
