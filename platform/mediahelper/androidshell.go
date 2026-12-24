//go:build linux

package mediahelper

// Android: the media helper is the shell's MediaService
// (android/shell/src/org/ombrine/browser/MediaService.java), an Android
// service in its own process (":media") that runs MediaCodec. The browser
// cannot start it itself (no JNI, no exec of other programs): it asks the
// shell (REQUEST MEDIA_HELPER, android/PROTOCOL.md) through
// internal/androidenv, and gets back its end of a stream socket connected
// to the service and the shared memory region. The service speaks the
// media helper protocol (media/codec/video/hw/remote) with
// remote.StreamConn framing, so the browser side is the ordinary
// remote.Client: per-call deadlines, restart with backoff, disabling
// after repeated crashes, and the "mediacodec" proxy backend.
//
// This file builds for every Linux target because the x86_64 APK carries
// a GOOS=linux binary (android/amd64 needs cgo); it does something only
// under the Android shell (androidenv.Active).

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"browser/internal/androidenv"
	"browser/media/codec/video/hw/remote"
)

// AndroidBackend is the name of the MediaCodec backend the service
// reports and the proxy registers.
const AndroidBackend = "mediacodec"

// androidOptions size the shared memory for a phone: 3 channels of
// 16 MiB (one 4K 8-bit frame fits in a channel) and no frame arena: the
// service copies each output image into the request's channel and the
// browser copies it out (Java cannot place frames in an arena the
// browser aliases).
var androidOptions = remote.Options{Channels: 3, ChannelSize: 16 << 20, ArenaSize: -1}

// androidStartWait bounds how long a launch waits for the shell
// connection (a probe can start before platform.Open returns).
const androidStartWait = 40 * time.Second

func init() {
	if !androidenv.Active() {
		return
	}
	if optOut() {
		mu.Lock()
		mode = "off (BROWSER_MEDIA_HELPER=0; Android has no in-process codecs)"
		mu.Unlock()
		return
	}
	o := androidOptions
	o.Launch = launchAndroid
	installWith([]string{AndroidBackend}, o, "helper (Android media service)")
}

// androidTest makes the service obey crash/hang test ops (set by tests).
var androidTest = false

// startMedia is androidenv.StartMedia (tests replace it).
var startMedia = androidenv.StartMedia

// stopMedia is androidenv.StopMedia (tests replace it).
var stopMedia = androidenv.StopMedia

// launchAndroid asks the shell for a media service and maps the region.
func launchAndroid(shmSize int) (remote.Process, error) {
	sock, shm, err := startMedia(shmSize, androidTest, androidStartWait)
	if err != nil {
		if errors.Is(err, androidenv.ErrMediaUnavailable) || errors.Is(err, androidenv.ErrNoShell) {
			return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
		}
		return nil, err
	}
	mem, err := mapShm(shm, shmSize)
	shm.Close()
	if err != nil {
		sock.Close()
		stopMedia()
		return nil, err
	}
	nc, err := net.FileConn(sock)
	sock.Close()
	if err != nil {
		syscall.Munmap(mem)
		stopMedia()
		return nil, err
	}
	p := &androidProcess{nc: nc, shm: mem, done: make(chan struct{})}
	p.conn = &watchConn{Conn: remote.StreamConn(nc), dead: p.exited}
	return p, nil
}

// ashmemGetSize is ASHMEM_GET_SIZE, _IO(0x77, 4).
const ashmemGetSize = 0x7704

// mapShm checks that the region holds at least size bytes and maps it
// read-write, shared.
func mapShm(f *os.File, size int) ([]byte, error) {
	fd := int(f.Fd())
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, err
	}
	var have int64
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG: // memfd
		have = st.Size
	case syscall.S_IFCHR: // ashmem
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ashmemGetSize, 0)
		if e != 0 {
			return nil, fmt.Errorf("mediahelper: media shared memory: %w", e)
		}
		have = int64(r)
	default:
		return nil, errors.New("mediahelper: media shared memory is not a memfd or ashmem")
	}
	if size <= 0 || have < int64(size) {
		return nil, fmt.Errorf("mediahelper: media shared memory holds %d bytes, want %d", have, size)
	}
	return syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
}

// androidProcess is the service as remote.Client sees it. The service
// exits when its socket closes; Kill closes it and tells the shell to
// unbind, which also ends a service that stopped reading.
type androidProcess struct {
	nc   net.Conn
	conn remote.Conn
	shm  []byte

	once     sync.Once
	done     chan struct{}
	relOnce  sync.Once
	stopOnce sync.Once
}

func (p *androidProcess) Conn() remote.Conn     { return p.conn }
func (p *androidProcess) Shm() []byte           { return p.shm }
func (p *androidProcess) Done() <-chan struct{} { return p.done }

func (p *androidProcess) exited() {
	p.once.Do(func() {
		p.nc.Close()
		close(p.done)
	})
}

func (p *androidProcess) Kill() {
	p.exited()
	p.stopOnce.Do(stopMedia)
}

// Release unmaps the shared memory (remote.Client calls it once no frame
// can still read it).
func (p *androidProcess) Release() {
	p.relOnce.Do(func() { syscall.Munmap(p.shm) })
}

// watchConn reports the service gone when a read fails (EOF: the service
// process died, or its socket was closed).
type watchConn struct {
	remote.Conn
	dead func()
}

func (w *watchConn) Recv(buf []byte) (int, error) {
	n, err := w.Conn.Recv(buf)
	if err != nil {
		w.dead()
	}
	return n, err
}

func (w *watchConn) SetWriteDeadline(t time.Time) error {
	if wd, ok := w.Conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return wd.SetWriteDeadline(t)
	}
	return nil
}
