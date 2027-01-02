//go:build darwin && !ios

package terminal

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// macOS has no /dev/pts. Opening /dev/ptmx creates a master whose slave is
// a /dev/ttysN device; these ioctls on the master grant it to the user,
// name it and unlock it, as grantpt, posix_openpt and unlockpt do through
// the C library.
const (
	tiocPtyGrant = 0x20007454 // _IO('t', 84)
	tiocPtyUnlk  = 0x20007452 // _IO('t', 82)
	tiocPtyGName = 0x40807453 // _IOC(IOC_OUT, 't', 83, 128)
)

func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("terminal: open /dev/ptmx: %w", err)
	}
	fail := func(what string, err error) (*os.File, *os.File, error) {
		_ = master.Close()
		return nil, nil, fmt.Errorf("terminal: %s: %w", what, err)
	}
	var name [128]int8
	// Grant makes the slave the user's own: until then only root may
	// open it.
	if err := ioctl(master, tiocPtyGrant, nil); err != nil {
		return fail("grant pty", err)
	}
	if err := ioctl(master, tiocPtyGName, unsafe.Pointer(&name[0])); err != nil {
		return fail("pty name", err)
	}
	var unlock int32
	if err := ioctl(master, tiocPtyUnlk, unsafe.Pointer(&unlock)); err != nil {
		return fail("unlock pty", err)
	}
	if name[0] == 0 {
		return fail("pty name", syscall.EINVAL)
	}
	length := 0
	for length < len(name) && name[length] != 0 {
		length++
	}
	device := unsafe.String((*byte)(unsafe.Pointer(&name[0])), length)
	if !strings.HasPrefix(device, "/") {
		device = "/dev/" + device
	}
	slave, err = os.OpenFile(device, os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fail("open slave pty", err)
	}
	return master, slave, nil
}
