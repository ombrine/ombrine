package v4l2

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/internal/androidenv"
)

var (
	sysOnce sync.Once
	sysE    *env
)

// sysEnv returns the real backend (nil on an architecture without a
// known V4L2 ABI).
func sysEnv() *env {
	sysOnce.Do(func() {
		l := layoutFor(runtime.GOARCH)
		if l == nil {
			return
		}
		sysE = &env{l: l, nodes: listNodes, open: openReal, now: time.Now, pollTimeout: defaultPollTimeout,
			maxRestarts: defaultMaxRestarts, watchSrc: realWatchSource, coalesce: defaultCoalesce,
			after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
	})
	return sysE
}

// realDevice is an open /dev/videoN plus a wake pipe for poll.
type realDevice struct {
	fd     int
	pr, pw int // wake pipe (non-blocking)

	mu     sync.Mutex
	closed bool
}

func openReal(path string) (device, error) {
	var fd int
	var err error
	for i := 0; i < 8; i++ {
		fd, err = syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &realDevice{fd: fd, pr: p[0], pw: p[1]}, nil
}

func (d *realDevice) ioctl(req uintptr, arg []byte) error {
	if len(arg) == 0 {
		return syscall.EINVAL
	}
	for i := 0; ; i++ {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(d.fd), req, uintptr(unsafe.Pointer(&arg[0])))
		if e == syscall.EINTR && i < 8 {
			continue
		}
		if e != 0 {
			return e
		}
		return nil
	}
}

func (d *realDevice) mmap(offset int64, length int) ([]byte, error) {
	return syscall.Mmap(d.fd, offset, length, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
}

func (d *realDevice) munmap(b []byte) error { return syscall.Munmap(b) }

// pollfd is struct pollfd: int fd @0, short events @4, short revents @6.
type pollfd struct {
	fd             int32
	events, revent int16
}

const (
	pollIn   = 0x1
	pollErr  = 0x8
	pollHup  = 0x10
	pollNval = 0x20
)

func (d *realDevice) wait(timeout time.Duration) (waitResult, error) {
	fds := [2]pollfd{{fd: int32(d.fd), events: pollIn}, {fd: int32(d.pr), events: pollIn}}
	ts := syscall.NsecToTimespec(int64(timeout))
	n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&fds[0])), 2,
		uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if e != 0 {
		return waitTimeout, e
	}
	if n == 0 {
		return waitTimeout, nil
	}
	if fds[1].revent != 0 {
		var b [16]byte
		for i := 0; i < 64; i++ {
			if k, err := syscall.Read(d.pr, b[:]); k <= 0 || err != nil {
				break
			}
		}
		return waitWoken, nil
	}
	if fds[0].revent&pollNval != 0 {
		return waitTimeout, syscall.ENODEV
	}
	// POLLIN, or POLLERR/POLLHUP: DQBUF reports the error.
	return waitReady, nil
}

func (d *realDevice) wake() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		syscall.Write(d.pw, []byte{1})
	}
}

func (d *realDevice) monotonic() time.Duration {
	var ts syscall.Timespec
	const clockMonotonic = 1
	syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockMonotonic, uintptr(unsafe.Pointer(&ts)), 0)
	return time.Duration(ts.Nano())
}

func (d *realDevice) close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	syscall.Close(d.pr)
	syscall.Close(d.pw)
	return syscall.Close(d.fd)
}

// videoIndex returns N of "videoN", -1 if name is not such a name.
func videoIndex(name string) int {
	s, ok := strings.CutPrefix(name, "video")
	if !ok || len(s) == 0 || len(s) > 4 {
		return -1
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || strconv.Itoa(n) != s {
		return -1
	}
	return n
}

// readNames lists at most limit entry names of dir.
func readNames(dir string, limit int) []string {
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(limit)
	return names
}

// videoNodes returns the /dev/videoN names, sorted by N.
func videoNodes() []string {
	if androidenv.Active() {
		// the x86_64 Android build is GOOS=linux: the app sandbox may not
		// list /dev (each try is an SELinux denial in the log); cameras
		// there would come through the Android shell
		return nil
	}
	var out []string
	for _, n := range readNames("/dev", 8192) {
		if videoIndex(n) >= 0 {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return videoIndex(out[i]) < videoIndex(out[j]) })
	if len(out) > maxNodes {
		out = out[:maxNodes]
	}
	return out
}

func listNodes() ([]node, error) {
	byID := map[string]string{} // videoN -> /dev/v4l/by-id/...
	links := readNames("/dev/v4l/by-id", 256)
	sort.Strings(links)
	for _, ln := range links {
		t, err := os.Readlink("/dev/v4l/by-id/" + ln)
		if err != nil {
			continue
		}
		base := filepath.Base(t)
		if videoIndex(base) >= 0 && byID[base] == "" {
			byID[base] = "/dev/v4l/by-id/" + ln
		}
	}
	var out []node
	for _, v := range videoNodes() {
		path := "/dev/" + v
		id := path
		if s := byID[v]; s != "" {
			id = s
		}
		out = append(out, node{id: "v4l2:" + id, path: path, group: sysfsGroup(v)})
	}
	return out, nil
}

// sysfsGroup returns the sysfs path of the physical device of node
// videoN without the "/sys" prefix ("/devices/pci0000:00/.../usb1/1-2"):
// for USB cameras the USB device, not the interface, so that the
// camera's nodes and its microphone (PulseAudio's sysfs.path property
// is under the same USB device) share it.
func sysfsGroup(v string) string {
	p, err := filepath.EvalSymlinks("/sys/class/video4linux/" + v + "/device")
	if err != nil {
		return ""
	}
	p = strings.TrimPrefix(p, "/sys")
	if strings.Contains(p, "/usb") && strings.Contains(filepath.Base(p), ":") {
		p = filepath.Dir(p) // drop the interface ("1-2:1.0")
	}
	return p
}

// realWatchSource listens to kernel uevents, or polls /dev.
func realWatchSource(stop <-chan struct{}, trigger func()) {
	fd, err := netlinkSocket()
	if err != nil {
		pollSource(videoNodes, pollInterval, stop, trigger)
		return
	}
	defer syscall.Close(fd)
	buf := make([]byte, maxUevent)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EINTR {
				continue // receive timeout: check stop
			}
			if err == syscall.ENOBUFS {
				trigger() // events were lost: rescan
				continue
			}
			// Socket broken: rescan and poll from now on.
			trigger()
			pollSource(videoNodes, pollInterval, stop, trigger)
			return
		}
		if sa, ok := from.(*syscall.SockaddrNetlink); !ok || sa.Pid != 0 {
			continue // only the kernel speaks on this group
		}
		if n <= 0 || n > len(buf) {
			continue
		}
		if u, ok := parseUevent(buf[:n]); ok && u.relevant() {
			trigger()
		}
	}
}

func netlinkSocket() (int, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC,
		syscall.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return -1, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	tv := syscall.NsecToTimeval(int64(time.Second))
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}
