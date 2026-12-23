//go:build unix

package pipewire

import "syscall"

func closeFd(fd int) {
	if fd >= 0 {
		syscall.Close(fd)
	}
}
