//go:build linux && !android && arm

package v4l2m2m

// struct v4l2_event on arm EABI: __s64 is 8-aligned, so the union starts
// at offset 8 and the struct is padded from 124 to 128 bytes (Go aligns
// 64-bit values to 4 on arm, so both pads are explicit).
const (
	evPad  = 4
	evTail = 4
)
