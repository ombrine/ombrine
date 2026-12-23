//go:build !windows && !plan9 && !js && !wasip1

package download

import "syscall"

// oNoFollow makes opening a partial file fail if it is a symlink.
const oNoFollow = syscall.O_NOFOLLOW
