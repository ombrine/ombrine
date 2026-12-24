//go:build windows || plan9 || js || wasip1

package ui

// oNoFollow: no O_NOFOLLOW here; writePrintFile checks with Lstat first
// and folder files go through an os.Root.
const oNoFollow = 0
