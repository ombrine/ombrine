//go:build linux && !android && 386

package v4l2m2m

// struct v4l2_event on i386: __s64 is 4-aligned, so the union starts at
// offset 4 and the struct is 120 bytes.
const (
	evPad  = 0
	evTail = 0
)
