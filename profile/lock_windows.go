//go:build windows

package profile

import (
	"os"
	"syscall"
	"unsafe"
)

// The profile lock on Windows: LockFileEx on dir/lock (kernel32 through
// the syscall package, no cgo), exclusive and failing at once, the
// counterpart of flock(2): Windows releases the lock when the handle is
// closed or the process ends, however it ends.

var (
	modkernel32    = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = modkernel32.NewProc("LockFileEx") // closing the handle unlocks
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
	errorLockViolation      = syscall.Errno(33)  // ERROR_LOCK_VIOLATION
	errorIOPending          = syscall.Errno(997) // ERROR_IO_PENDING
)

// lockDir takes an exclusive, non-blocking lock on dir/lock (its first
// byte; the file stays empty). ErrLocked if another handle holds it.
func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir+`\lock`, os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return nil, err
	}
	var ol syscall.Overlapped // offset 0
	r, _, e := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r == 0 {
		f.Close()
		if e == errorLockViolation || e == errorIOPending {
			return nil, ErrLocked
		}
		return nil, e
	}
	return f, nil
}

// lockSurvivesRename is false: an open file keeps its directory from
// being renamed on Windows (migrateLegacy closes the lock first).
const lockSurvivesRename = false

func openFileNoFollow(path string) (*os.File, error) { return os.Open(path) }
