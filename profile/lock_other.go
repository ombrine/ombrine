//go:build !(linux || darwin || freebsd || openbsd || netbsd || dragonfly || windows)

package profile

import "os"

// lockDir opens dir/lock without locking: there is no flock(2) on this
// platform, so two instances are not prevented from sharing a profile.
func lockDir(dir string) (*os.File, error) {
	return os.OpenFile(dir+"/lock", os.O_RDWR|os.O_CREATE, filePerm)
}

// lockSurvivesRename is false: an open file keeps its directory from
// being renamed on Windows (migrateLegacy closes the lock first).
const lockSurvivesRename = false

func openFileNoFollow(path string) (*os.File, error) { return os.Open(path) }
