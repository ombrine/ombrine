package download

import (
	"os"
	"syscall"
)

// moveNoReplace renames tmp to target atomically unless target exists:
// MoveFileW without MOVEFILE_REPLACE_EXISTING fails with
// ERROR_ALREADY_EXISTS (matching os.ErrExist) instead of replacing it.
func moveNoReplace(tmp, target string) error {
	from, err := syscall.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := syscall.MoveFile(from, to); err != nil {
		return &os.LinkError{Op: "movefile", Old: tmp, New: target, Err: err}
	}
	return nil
}
