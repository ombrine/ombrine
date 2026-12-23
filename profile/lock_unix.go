//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package profile

import (
	"errors"
	"os"
	"syscall"
)

// lockDir takes an exclusive, non-blocking flock on dir/lock. The lock
// is released when the returned file is closed (or the process exits).
func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(dir+"/lock", os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return f, nil
}

// lockSurvivesRename reports that a held lock follows its directory when
// that is renamed (the flock belongs to the open file, not the path).
const lockSurvivesRename = true
