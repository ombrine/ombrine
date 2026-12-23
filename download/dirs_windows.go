//go:build windows

package download

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	modShell32               = syscall.NewLazyDLL("shell32.dll")
	modOle32                 = syscall.NewLazyDLL("ole32.dll")
	procSHGetKnownFolderPath = modShell32.NewProc("SHGetKnownFolderPath")
	procCoTaskMemFree        = modOle32.NewProc("CoTaskMemFree")
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// folderIDDownloads is FOLDERID_Downloads
// {374DE290-123F-4565-9164-39C4925E467B}.
var folderIDDownloads = winGUID{0x374DE290, 0x123F, 0x4565,
	[8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}}

// DefaultDir returns the OS Downloads folder (absolute; it may not exist
// yet): SHGetKnownFolderPath(FOLDERID_Downloads), else
// %USERPROFILE%\Downloads; "" if nothing is known.
func DefaultDir() string {
	if d := knownFolderDownloads(); d != "" && filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	if p := os.Getenv("USERPROFILE"); p != "" && filepath.IsAbs(p) {
		return filepath.Join(filepath.Clean(p), "Downloads")
	}
	return ""
}

func knownFolderDownloads() string {
	if procSHGetKnownFolderPath.Find() != nil || procCoTaskMemFree.Find() != nil {
		return ""
	}
	var p *uint16
	hr, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&folderIDDownloads)), 0, 0,
		uintptr(unsafe.Pointer(&p)))
	if p == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(p)))
	if hr != 0 {
		return ""
	}
	return utf16PtrToString(p, 32768)
}

// utf16PtrToString converts a NUL-terminated UTF-16 string of at most max
// code units.
func utf16PtrToString(p *uint16, max int) string {
	n := 0
	for ptr := unsafe.Pointer(p); n < max && *(*uint16)(ptr) != 0; n++ {
		ptr = unsafe.Add(ptr, 2)
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}
