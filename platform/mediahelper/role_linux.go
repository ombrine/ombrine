//go:build linux && !android && (amd64 || arm64) && !nogpu

package mediahelper

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"browser/media/codec/video/hw/remote"
	"browser/platform/helper"
)

// backends are the in-process backends the helper serves on Linux
// (role_linux_vaapi.go: VA-API unless -tags novaapi).
var backends = linuxBackends()

func linuxBackends() []string {
	if vaapiBuilt {
		return []string{"vaapi", "v4l2m2m"}
	}
	return []string{"v4l2m2m"}
}

// readyTimeout bounds the helper's start-up (sandbox, libva and driver
// initialisation, the capability probe).
const readyTimeout = 15 * time.Second

func init() {
	helper.Register(Role, helper.RoleSpec{Policy: policy, Main: serve})
	if helper.IsInvocation() {
		return // a helper process: Dispatch serves the media role; no proxies, no probing
	}
	if optOut() {
		mu.Lock()
		mode = "in-process (BROWSER_MEDIA_HELPER=0, unsafe)"
		mu.Unlock()
		logf("mediahelper: BROWSER_MEDIA_HELPER=0: hardware video codecs run inside the browser process (unsafe)")
		return
	}
	install(backends, launch)
}

// Dispatch runs the media helper role when this process is one, and never
// returns then; otherwise it returns at once. media/codec/video/hw/all
// calls it from its init, after every package (backends included) has
// registered; test binaries call it from TestMain.
func Dispatch() {
	if helper.Role() == Role {
		helper.RunIfHelper()
	}
}

// args is the role argument: "fake" (tests: serve the fake backend the
// test binary registered, no device) or "".
func parseArg(s string, test bool) (fake bool, err error) {
	switch {
	case s == "":
		return false, nil
	case s == "fake" && test:
		return true, nil
	}
	return false, fmt.Errorf("media helper: bad argument %q", s)
}

// policy runs in the helper's first stage, on the host's view of the
// system: it picks the device nodes, sysfs directories and files the
// sandbox exposes.
func policy(f *helper.Flags) (*helper.Policy, error) {
	fake, err := parseArg(f.Arg, f.Test)
	if err != nil {
		return nil, err
	}
	if fake {
		return &helper.Policy{Env: driverEnv()}, nil
	}
	d := detect("", vaapiBuilt, func() []string { return videoNodes("", queryCodec) })
	if d.empty() {
		return nil, errors.New("no VA-API render node or V4L2 codec device")
	}
	p := &helper.Policy{DevNodes: d.devNodes(), SysDirs: d.SysDirs, Env: driverEnv()}
	if vaapiBuilt {
		p.ReadOnly = readOnly("")
	}
	if len(d.Render) > 0 {
		p.ListDirs = append(p.ListDirs, "/dev/dri") // libva/libdrm enumerate render nodes
	}
	if len(d.Video) > 0 {
		p.ListDirs = append(p.ListDirs, "/dev") // v4l2m2m lists /dev/video*
	}
	return p, nil
}

// videoNodes lists the /dev/video* nodes that are memory-to-memory codecs:
// isCodec (queryCodec on the real system) must confirm each one. USB nodes
// are cameras and are skipped without being opened (opening a UVC camera
// costs hundreds of milliseconds); a non-USB node (a SoC camera or capture
// block, a codec) is admitted only when isCodec says it is a codec, so
// the helper's sandbox never exposes a capture device.
func videoNodes(root string, isCodec func(node string) bool) []string {
	ents, err := os.ReadDir(filepath.Join(root, "/dev"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, "video") || strings.Trim(n[5:], "0123456789") != "" || len(n) == 5 {
			continue
		}
		real, err := filepath.EvalSymlinks(filepath.Join(root, "/sys/class/video4linux", n, "device"))
		if err != nil || strings.Contains(real, "/usb") {
			continue
		}
		if isCodec == nil || !isCodec(filepath.Join(root, "/dev", n)) {
			continue
		}
		out = append(out, "/dev/"+n)
	}
	return out
}

// V4L2 (linux/videodev2.h).
const (
	v4l2CapVideoM2MMplane = 0x00004000
	v4l2CapVideoM2M       = 0x00008000
	v4l2CapDeviceCaps     = 0x80000000
	// VIDIOC_QUERYCAP: _IOR('V', 0, struct v4l2_capability), 104 bytes
	// (amd64 and arm64 share the encoding).
	vidiocQueryCap = 0x80685600
)

// v4l2Capability is struct v4l2_capability.
type v4l2Capability struct {
	Driver       [16]byte
	Card         [32]byte
	BusInfo      [32]byte
	Version      uint32
	Capabilities uint32
	DeviceCaps   uint32
	Reserved     [3]uint32
}

// isM2M reports whether QUERYCAP's answer describes a memory-to-memory
// node: the node's own device_caps when the driver reports them
// (V4L2_CAP_DEVICE_CAPS), else the device's capabilities.
func isM2M(c v4l2Capability) bool {
	caps := c.Capabilities
	if caps&v4l2CapDeviceCaps != 0 {
		caps = c.DeviceCaps
	}
	return caps&(v4l2CapVideoM2M|v4l2CapVideoM2MMplane) != 0
}

// queryCodec asks a video node for its capabilities (VIDIOC_QUERYCAP) and
// reports whether it is a memory-to-memory codec. The descriptor is closed
// before it returns (and is close-on-exec), so nothing of a rejected node
// survives into the sandbox.
func queryCodec(node string) bool {
	fd, err := syscall.Open(node, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFCHR {
		return false
	}
	var c v4l2Capability
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), vidiocQueryCap, uintptr(unsafe.Pointer(&c))); e != 0 {
		return false
	}
	return isM2M(c)
}

// launch starts a helper (browser side). Machines without a codec device
// never start one; without the sandbox, hardware codecs stay off.
func launch(shmSize int) (remote.Process, error) {
	if !hasCodecNodes() {
		return nil, fmt.Errorf("%w: no codec device", remote.ErrNoHelper)
	}
	m, why := helper.Available(allowNoUserns())
	if why != "" {
		return nil, fmt.Errorf("%w: sandbox unavailable: %s", remote.ErrNoHelper, why)
	}
	return spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(shmSize)})
}

func spawn(o helper.SpawnOptions) (*process, error) {
	p, err := helper.Spawn(o)
	if err != nil {
		return nil, err
	}
	var ready readyPayload
	r, err := p.WaitReady(readyTimeout, &ready)
	if err != nil {
		p.Kill()
		p.Conn.Close()
		<-p.Done()
		p.Unmap()
		if errors.Is(err, helper.ErrStartup) {
			// Deterministic (no device, driver refused to load): don't
			// retry for this session.
			return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
		}
		return nil, err
	}
	return &process{p: p, ready: r, payload: ready}, nil
}

// allowNoUserns mirrors the browser-wide setting for the reduced sandbox
// (Landlock + seccomp without namespaces); off by default.
func allowNoUserns() bool { return os.Getenv("BROWSER_HELPER_NO_USERNS") == "1" }

// hasCodecNodes is a cheap check for a render node or a /dev/video* node
// (V4L2 M2M classification happens in the helper's first stage).
func hasCodecNodes() bool {
	if m, _ := filepath.Glob("/dev/dri/renderD*"); vaapiBuilt && len(m) > 0 {
		return true
	}
	ents, err := os.ReadDir("/dev")
	if err != nil {
		return false
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "video") {
			return true
		}
	}
	return false
}

// readyPayload is the role's part of the ready message.
type readyPayload struct {
	Backends []string `json:"backends,omitempty"`
	Probes   []uint32 `json:"probes,omitempty"` // test mode: escape probe results
}

// serve is the helper's second stage, inside the sandbox: initialise the
// codecs (libva, the VA driver, V4L2 devices) while loading them is still
// possible, lock down with seccomp, then answer the browser.
func serve(s *helper.Stage2) {
	fake, err := parseArg(s.Flags.Arg, s.Flags.Test)
	if err != nil {
		s.Fail(err)
	}
	var caps []remote.BackendCaps
	if fake {
		caps = testCaps()
	} else {
		caps = remote.LocalCaps(10 * time.Second)
	}
	s.Mark("probe")
	if err := s.LockDown(); err != nil {
		s.Fail(fmt.Errorf("seccomp: %w", err))
	}
	var rp readyPayload
	for _, b := range caps {
		rp.Backends = append(rp.Backends, b.Name)
	}
	if s.Flags.Test {
		rp.Probes = s.Probes()
	}
	if err := s.Ready(&rp); err != nil {
		s.Fail(err)
	}
	syscall.SetNonblock(s.Sock, false)
	remote.Serve(fdConn(s.Sock), s.Shm, remote.ServeOptions{
		AllowTest: s.Flags.Test,
		Crash:     func() { os.Exit(3) },
		Probe:     func() []remote.BackendCaps { return caps },
		ZeroCopy:  true,
	})
}

// fdConn is the helper's end of the SOCK_SEQPACKET socket, used with
// plain read/write (the seccomp filter has no getsockopt, which the net
// package's FileConn needs).
type fdConn int

func (c fdConn) Send(msg []byte) error {
	for {
		_, err := syscall.Write(int(c), msg)
		if err != syscall.EINTR {
			return err
		}
	}
}

func (c fdConn) Recv(buf []byte) (int, error) {
	for {
		n, err := syscall.Read(int(c), buf)
		if err == syscall.EINTR {
			continue
		}
		if err == nil && n == 0 {
			return 0, remote.ErrClosed
		}
		return n, err
	}
}

func (c fdConn) Close() error { return syscall.Close(int(c)) }

// testCaps is what a fake=1 helper reports (test binaries register the
// fake backend under this name).
var testCaps = func() []remote.BackendCaps { return remote.LocalCaps(time.Second) }

// unixConn is a remote.Conn over a SOCK_SEQPACKET socket: one Read or
// Write per message.
type unixConn struct{ c *net.UnixConn }

func (u unixConn) Send(msg []byte) error {
	_, err := u.c.Write(msg)
	return err
}

func (u unixConn) Recv(buf []byte) (int, error) {
	n, err := u.c.Read(buf)
	if err == nil && n == 0 {
		return 0, remote.ErrClosed
	}
	return n, err
}

func (u unixConn) Close() error { return u.c.Close() }

func (u unixConn) SetWriteDeadline(t time.Time) error { return u.c.SetWriteDeadline(t) }

// process adapts a helper.Process to remote.Process.
type process struct {
	p       *helper.Process
	ready   helper.Ready
	payload readyPayload
}

func (p *process) Conn() remote.Conn     { return unixConn{p.p.Conn} }
func (p *process) Shm() []byte           { return p.p.Shm }
func (p *process) Kill()                 { p.p.Kill(); p.p.Conn.Close() }
func (p *process) Done() <-chan struct{} { return p.p.Done() }

// Release unmaps the shared memory (the client calls it once no frame can
// still read it).
func (p *process) Release() { p.p.Unmap() }
