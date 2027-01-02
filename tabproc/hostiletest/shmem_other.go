//go:build !linux

package hostiletest

import "errors"

// mapOwnShmem: the accounting of a tab's own shared memory is checked
// on Linux (where the frame reservation once hid it); elsewhere the
// hostile /shmem case reports this error.
func mapOwnShmem(size int) ([]byte, error) { return nil, errors.New("not on this system") }
