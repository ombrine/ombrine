package download

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// sysRenameat2 is the renameat2 system call number per architecture
// (the syscall package lacks it on several); 0 means unknown.
var sysRenameat2 = map[string]uintptr{
	"amd64": 316, "386": 353, "arm": 382, "arm64": 276, "riscv64": 276,
	"loong64": 276, "s390x": 347, "ppc64": 357, "ppc64le": 357,
	"mips64": 5311, "mips64le": 5311, "mips": 4351, "mipsle": 4351,
}[runtime.GOARCH]

const (
	atFDCWD         = -100
	renameNoReplace = 1 // RENAME_NOREPLACE
)

// moveNoReplace renames tmp to target atomically unless target exists
// (renameat2 with RENAME_NOREPLACE: an error matching os.ErrExist). Where
// the kernel or file system lacks the flag it falls back to
// copyNoReplace; it never replaces target.
func moveNoReplace(tmp, target string) error {
	if sysRenameat2 != 0 {
		err := renameat2(tmp, target)
		if err == nil || !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.EOPNOTSUPP) {
			return err
		}
	}
	return copyNoReplace(tmp, target)
}

func renameat2(oldpath, newpath string) error {
	o, err := syscall.BytePtrFromString(oldpath)
	if err != nil {
		return err
	}
	n, err := syscall.BytePtrFromString(newpath)
	if err != nil {
		return err
	}
	fd := atFDCWD
	_, _, e := syscall.Syscall6(sysRenameat2, uintptr(fd), uintptr(unsafe.Pointer(o)), uintptr(fd), uintptr(unsafe.Pointer(n)), renameNoReplace, 0)
	if e != 0 {
		return &os.LinkError{Op: "renameat2", Old: oldpath, New: newpath, Err: e}
	}
	return nil
}
