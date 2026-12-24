//go:build linux

package android

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"browser/internal/androidenv"
)

// The media service (REQUEST MEDIA_HELPER, android/PROTOCOL.md): the
// shell starts MediaService, which runs MediaCodec in its own process,
// and answers with the browser's end of a stream socket connected to it
// and the shared memory region both map. platform/mediahelper speaks the
// media helper protocol (media/codec/video/hw/remote) over them; this
// file only asks the shell and checks the fds.

const (
	// maxMediaShm bounds the shared memory the browser may ask for.
	maxMediaShm = 1 << 30
	// mediaTimeout bounds the start: binding the service, creating the
	// region, the Binder exchange. The shell answers within 10 s
	// (MediaLink's deadline across its bind attempts); a later reply is
	// dropped with its fds.
	mediaTimeout = 15 * time.Second
	// ashmemGetSize is ASHMEM_GET_SIZE, _IO(0x77, 4).
	ashmemGetSize = 0x7704
)

// Request kinds of the media service (gRequest; see wire.go for the others).
const (
	reqMedia     = 9  // items: shm size, "test" or "" → 2 fds: stream socket to the media service, shared memory
	reqMediaStop = 10 // no items: drop the media service (sent with req 0; the reply is dropped)
)

// soDomain is SO_DOMAIN (the same number on every Linux architecture).
const soDomain = 0x27

type mediaStarter struct{ c *conn }

func (m mediaStarter) StartMedia(size int, test bool) (sock, shm *os.File, err error) {
	if size <= 0 || size > maxMediaShm {
		return nil, nil, errors.New("android: bad media shared memory size")
	}
	flags := ""
	if test {
		flags = "test"
	}
	r, fds, err := m.c.request(reqMedia, 0, []string{strconv.Itoa(size), flags}, mediaTimeout)
	if err != nil {
		closeFDs(fds)
		return nil, nil, err
	}
	if r.status == replyNotFound {
		closeFDs(fds)
		why := "not available"
		if len(r.items) > 0 && r.items[0] != "" {
			why = clipUTF8(r.items[0], 200)
		}
		return nil, nil, fmt.Errorf("%w: %s", androidenv.ErrMediaUnavailable, why)
	}
	if err := replyErr(r); err != nil {
		closeFDs(fds)
		return nil, nil, err
	}
	if len(fds) != 2 {
		closeFDs(fds)
		return nil, nil, errProto
	}
	sock, err = streamSocketFD(fds[0], "media-sock")
	if err != nil {
		syscall.Close(fds[1])
		return nil, nil, err
	}
	shm, err = shmFD(fds[1], "media-shm", size)
	if err != nil {
		sock.Close()
		return nil, nil, err
	}
	return sock, shm, nil
}

// StopMedia sends MEDIA_STOP with request id 0, which no request waits
// for: the shell's reply is dropped. It is sent in order with a later
// MEDIA_HELPER request, which the shell handles after it.
func (m mediaStarter) StopMedia() {
	m.c.send(gRequest, new(enc).u32(0).u32(reqMediaStop).u32(0).u32(0).b)
}

// streamSocketFD accepts only a Unix stream socket; it returns an
// *os.File owning fd, or closes fd and fails.
func streamSocketFD(fd int, name string) (*os.File, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	typ, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	dom, err2 := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soDomain)
	if st.Mode&syscall.S_IFMT != syscall.S_IFSOCK || err != nil || err2 != nil || typ != syscall.SOCK_STREAM || dom != syscall.AF_UNIX {
		syscall.Close(fd)
		return nil, errors.New("android: the shell sent a media socket that is not a Unix stream socket")
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), name), nil
}

// shmFD accepts a memfd (a regular file) or an ashmem region (a
// character device that answers ASHMEM_GET_SIZE; Java's SharedMemory
// before memfd-backed ashmem) of at least size bytes, so nothing else
// (/dev/zero, a short file) is ever mapped. platform/mediahelper checks the
// size again before mapping (mapShm).
func shmFD(fd int, name string, size int) (*os.File, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	var got int64
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		got = st.Size
	case syscall.S_IFCHR:
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ashmemGetSize, 0)
		if e != 0 {
			syscall.Close(fd)
			return nil, errors.New("android: the shell sent a media character device that is not ashmem")
		}
		got = int64(r)
	default:
		syscall.Close(fd)
		return nil, errors.New("android: the shell sent media shared memory that is not a memfd or ashmem")
	}
	if got < int64(size) {
		syscall.Close(fd)
		return nil, fmt.Errorf("android: the media shared memory has %d bytes, %d requested", got, size)
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), name), nil
}
