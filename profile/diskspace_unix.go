//go:build linux || darwin

package profile

import "syscall"

// diskSpace reports the size of the file system holding path and the
// bytes available to unprivileged users on it.
func diskSpace(path string) (total, free int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false
	}
	bs := uint64(st.Bsize)
	t, f := uint64(st.Blocks)*bs, uint64(st.Bavail)*bs
	if bs == 0 || t == 0 || t > 1<<62 || f > t {
		return 0, 0, false
	}
	return int64(t), int64(f), true
}
