//go:build linux

package netload

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"browser/internal/androidenv"
)

// oPath is Linux's O_PATH: the same value on every architecture Go
// supports (package syscall leaves it out on 386 and amd64).
const oPath = 0x200000

// maxOPathDepth bounds the components openResolvedOPath walks.
const maxOPathDepth = 4096

// useOPathWalk reports whether openResolved walks with O_PATH. Android's
// app sandbox (SELinux untrusted_app) may search "/" and /data but not
// open them for reading, which os.OpenRoot does ("open /: permission
// denied" for every file: URL); an O_PATH open needs only search
// permission on the way. The x86_64 Android build is GOOS=linux, hence
// androidenv.Active. Desktop Linux keeps the os.Root walk.
func useOPathWalk() bool { return androidenv.Active() || runtime.GOOS == "android" }

// openResolvedOPath is openResolved with O_PATH directory handles: each
// directory is opened with O_PATH|O_NOFOLLOW relative to the previous
// one and must be a directory by fstat of the descriptor itself (so it
// cannot be swapped between the test and the use), and the file is
// opened with O_NOFOLLOW. A symlink anywhere on the way fails with
// ErrProtectedPath, as in the os.Root walk.
func openResolvedOPath(real string, flag int) (*os.File, error) {
	if !filepath.IsAbs(real) {
		return nil, ErrProtectedPath
	}
	parts := splitPath(real)
	if len(parts) > maxOPathDepth {
		return nil, ErrProtectedPath
	}
	if len(parts) == 0 {
		fd, err := openatRetry(_AT_FDCWD, "/", flag|syscall.O_CLOEXEC)
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: real, Err: err}
		}
		return os.NewFile(uintptr(fd), real), nil
	}
	dir, err := openatRetry(_AT_FDCWD, "/", oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: "/", Err: err}
	}
	defer func() {
		if dir >= 0 {
			syscall.Close(dir)
		}
	}()
	for _, c := range parts[:len(parts)-1] {
		fd, err := openatRetry(dir, c, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC)
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: real, Err: err}
		}
		syscall.Close(dir)
		dir = fd
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return nil, &os.PathError{Op: "stat", Path: real, Err: err}
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			return nil, ErrProtectedPath // a symlink (resolved paths have none) or not a directory
		}
	}
	fd, err := openatRetry(dir, parts[len(parts)-1], flag|syscall.O_NOFOLLOW|syscall.O_CLOEXEC)
	if err == syscall.ELOOP {
		return nil, ErrProtectedPath // the file became a symlink
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: real, Err: err}
	}
	return os.NewFile(uintptr(fd), real), nil
}

const _AT_FDCWD = -0x64

func openatRetry(dir int, name string, flag int) (int, error) {
	for i := 0; ; i++ {
		fd, err := syscall.Openat(dir, name, flag, 0)
		if err != syscall.EINTR || i >= 100 {
			return fd, err
		}
	}
}
