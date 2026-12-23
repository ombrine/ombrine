//go:build linux

package x11

import (
	"syscall"

	"browser/platform/internal/shmfile"
)

const haveMemfd = true

// shmCreateFD returns a sealed memfd of size bytes and its shared
// read-write mapping.
func shmCreateFD(size int) (fd int, data []byte, err error) {
	fd, err = shmfile.Create(size, true)
	if err != nil {
		return -1, nil, err
	}
	data, err = syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		syscall.Close(fd)
		return -1, nil, err
	}
	return fd, data, nil
}

func shmUnmap(data []byte) { syscall.Munmap(data) }

func shmCloseFD(fd int) { syscall.Close(fd) }

func unixRights(fd int) []byte { return syscall.UnixRights(fd) }
