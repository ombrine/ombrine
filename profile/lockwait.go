package profile

import (
	"errors"
	"os"
	"time"
)

// lockDirWait is lockDir, trying again for up to wait while another
// process holds the lock (Options.LockWait): the flock is released when
// its holder closes the profile or dies, so a browser that is shutting
// down, or that the system just killed, gives it up within moments.
func lockDirWait(dir string, wait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := lockDir(dir)
		left := time.Until(deadline)
		if !errors.Is(err, ErrLocked) || left <= 0 {
			return f, err
		}
		time.Sleep(min(100*time.Millisecond, left))
	}
}
