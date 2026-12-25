//go:build linux || darwin

package profile

import (
	"math/bits"
	"syscall"
)

// diskSpace reports the size of the file system holding path and the
// bytes available to unprivileged users on it.
func diskSpace(path string) (total, free int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false
	}
	if st.Bsize <= 0 {
		return 0, 0, false
	}
	bs := uint64(st.Bsize)
	thi, t := bits.Mul64(uint64(st.Blocks), bs)
	fhi, f := bits.Mul64(uint64(st.Bavail), bs)
	if thi != 0 || fhi != 0 || t == 0 || t > 1<<62 || f > t {
		return 0, 0, false
	}
	return int64(t), int64(f), true
}
