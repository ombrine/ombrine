//go:build !linux || android || nogpu

package client

import "browser/platform/gpu/proto"

// Available reports false: the GPU helper exists on Linux only.
func Available() (bool, string) { return false, "GPU helper not supported in this build" }

// Open fails with ErrUnavailable.
func Open(o OpenOptions) (proto.Conn, error) {
	return nil, &reasonError{ErrUnavailable, "not supported in this build"}
}

// Shutdown does nothing.
func Shutdown() {}

// SetAllowNoUserns does nothing.
func SetAllowNoUserns(allow bool) {}
