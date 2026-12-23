package v4l2

import (
	"errors"
	"sync"
	"syscall"
	"time"

	"browser/platform/internal/ptypes"
)

// device is the kernel side of one opened video node: the real one
// (device_linux.go) issues ioctl/mmap/ppoll system calls, tests use a
// scripted fake. All methods but wake and close are called from one
// goroutine at a time.
type device interface {
	// ioctl issues request req with arg as the in/out structure.
	ioctl(req uintptr, arg []byte) error
	mmap(offset int64, length int) ([]byte, error)
	munmap(b []byte) error
	// wait blocks until a buffer can be dequeued (or the device reports
	// an error, which DQBUF then returns), the timeout passes, or wake
	// is called.
	wait(timeout time.Duration) (waitResult, error)
	// wake makes a blocked or the next wait return waitWoken. It may be
	// called from any goroutine, also after close (no-op then).
	wake()
	// monotonic reads CLOCK_MONOTONIC (the clock of buffer timestamps).
	monotonic() time.Duration
	close() error
}

type waitResult int

const (
	waitReady waitResult = iota
	waitTimeout
	waitWoken
)

// node is a candidate video device node.
type node struct {
	id    string // "v4l2:" + stable path (by-id symlink or /dev/videoN)
	path  string // /dev/videoN, what is opened
	group string // physical device (USB device sysfs path), "" = unknown
}

// env is the operating-system side: the node list and how to open one,
// plus the tunables tests shorten.
type env struct {
	l           *layout
	nodes       func() ([]node, error)
	open        func(path string) (device, error)
	now         func() time.Time
	pollTimeout time.Duration // a poll without a frame this long is a stall
	maxRestarts int           // consecutive stall restarts before ErrDeviceLost
	watchSrc    func(stop <-chan struct{}, trigger func())
	coalesce    time.Duration
	after       func(time.Duration, func()) // time.AfterFunc

	hub watchHub

	liveMu sync.Mutex
	live   map[string]*stream // node path -> last stream opened on it
}

// Defaults of the real backend.
const (
	defaultPollTimeout = time.Second
	defaultMaxRestarts = 3
	defaultCoalesce    = 500 * time.Millisecond // udev creates by-id links after the kernel event
	pollInterval       = 2 * time.Second        // /dev polling when netlink is unavailable
	numBuffers         = 4
	maxBuffers         = 32       // a driver may raise the count; more is refused
	maxBufferLen       = 64 << 20 // bytes of one mmap buffer
	// releaseWait bounds how long Open waits for a closed stream of the
	// same node to unmap its buffers (Close is asynchronous; the driver
	// refuses S_FMT/REQBUFS with EBUSY while another file owns buffers).
	releaseWait = 3 * time.Second
)

// Devices lists the V4L2 video capture devices.
func Devices() ([]ptypes.DeviceInfo, error) {
	e := sysEnv()
	if e == nil {
		return nil, ptypes.ErrNoCapture
	}
	return e.devices()
}

// Open opens camera id ("" = the first one) in the format closest to
// want. Frames flow after Start.
func Open(id string, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	e := sysEnv()
	if e == nil {
		return nil, ptypes.ErrNoCapture
	}
	return e.openCapture(id, want)
}

// Watch calls fn (on a timer goroutine, coalesced) when video devices
// appear or disappear, until cancel is called.
func Watch(fn func()) (cancel func()) {
	e := sysEnv()
	if e == nil || fn == nil {
		return func() {}
	}
	return e.watch(fn)
}

// errnoOf returns the errno inside err, 0 if none.
func errnoOf(err error) syscall.Errno {
	var en syscall.Errno
	if errors.As(err, &en) {
		return en
	}
	return 0
}

// mapOpenErr maps an open(2) or setup ioctl failure to a capture error.
func mapOpenErr(err error) error {
	switch errnoOf(err) {
	case syscall.EACCES, syscall.EPERM:
		return ptypes.ErrCaptureDenied
	case syscall.EBUSY:
		return ptypes.ErrDeviceBusy
	case syscall.ENOENT, syscall.ENODEV, syscall.ENXIO:
		return ptypes.ErrDeviceNotFound
	}
	if errors.Is(err, ptypes.ErrCaptureFormat) || errors.Is(err, ptypes.ErrDeviceNotFound) ||
		errors.Is(err, ptypes.ErrDeviceLost) {
		return err
	}
	return ptypes.ErrCaptureFormat
}

// mapStreamErr maps a failure while streaming.
func mapStreamErr(err error) error {
	switch errnoOf(err) {
	case syscall.EBUSY:
		return ptypes.ErrDeviceBusy
	case syscall.EACCES, syscall.EPERM:
		return ptypes.ErrCaptureDenied
	}
	return ptypes.ErrDeviceLost
}
