//go:build !linux

package x11

const haveMemfd = false

func shmCreateFD(size int) (int, []byte, error) { return -1, nil, errNoShm }

func shmUnmap([]byte) {}

func shmCloseFD(int) {}

func unixRights(int) []byte { return nil }
