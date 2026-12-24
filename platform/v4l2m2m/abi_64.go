//go:build linux && !android && (amd64 || arm64 || riscv64 || loong64)

package v4l2m2m

// struct v4l2_event on LP64: the union (8-aligned, it holds an __s64)
// starts at offset 8; the size (136) is a multiple of 8 already.
const (
	evPad  = 4
	evTail = 0
)
