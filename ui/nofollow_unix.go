//go:build !windows && !plan9 && !js && !wasip1

package ui

import "syscall"

// oNoFollow makes opening a file to save fail if it is a symlink.
const oNoFollow = syscall.O_NOFOLLOW
