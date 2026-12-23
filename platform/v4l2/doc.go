// Package v4l2 captures cameras through Video4Linux2 with raw ioctls
// (package syscall) and mmap streaming, Linux only; elsewhere Devices
// and Open return ptypes.ErrNoCapture.
//
// Everything but the system-call layer (device_linux.go) is portable and
// tested on every OS: the per-architecture struct layouts and ioctl
// numbers (layout.go), enumeration (enum.go), the streaming loop with
// stall restarts and device-loss handling (stream.go) and the frame path
// (frame.go; MJPEG is decoded to I420 by platform/internal/mjpeg) run
// against a scripted fake device in tests.
//
// Device ids are "v4l2:" followed by the node's stable
// /dev/v4l/by-id/ symlink when udev made one, else "/dev/videoN".
// GroupID is the sysfs path of the physical (USB) device without the
// "/sys" prefix, so a camera's microphone can be matched to it.
package v4l2
