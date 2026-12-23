//go:build windows || plan9 || js || wasip1

package download

// oNoFollow: O_EXCL creation already refuses existing names (and
// symlinks); reopened partial files are checked with Lstat first.
const oNoFollow = 0
