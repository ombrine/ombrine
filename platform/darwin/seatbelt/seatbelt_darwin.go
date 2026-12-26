//go:build darwin && !ios

package seatbelt

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const libSystem = "/usr/lib/libSystem.B.dylib"

var (
	sandboxInit       func(profile *byte, flags uint64, errorbuf *uintptr) int32
	sandboxFreeError  func(errorbuf uintptr)
	sandboxCheck      func(pid int32, operation uintptr, filter int32) int32
	bootstrapLookUp   func(bp uint32, name *byte, sp *uint32) int32
	machPortDealloc   func(task, name uint32) int32
	bootstrapPortAddr uintptr // &bootstrap_port
	machTaskSelfAddr  uintptr // &mach_task_self_

	loadOnce sync.Once
	loadErr  error

	initMu   sync.Mutex
	initDone bool
)

// ErrUnavailable reports that the sandbox API could not be bound.
var ErrUnavailable = errors.New("seatbelt: sandbox_init unavailable")

func load() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrUnavailable, r)
		}
	}()
	h, err := purego.Dlopen(libSystem, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("%w: dlopen: %v", ErrUnavailable, err)
	}
	sym := func(name string) uintptr {
		if p, err := purego.Dlsym(h, name); err == nil && p != 0 {
			return p
		}
		if p, err := purego.Dlsym(purego.RTLD_DEFAULT, name); err == nil {
			return p
		}
		return 0
	}
	need := func(fptr any, name string) error {
		p := sym(name)
		if p == 0 {
			return fmt.Errorf("%w: missing symbol %s", ErrUnavailable, name)
		}
		purego.RegisterFunc(fptr, p)
		return nil
	}
	if err := need(&sandboxInit, "sandbox_init"); err != nil {
		return err
	}
	if err := need(&sandboxFreeError, "sandbox_free_error"); err != nil {
		return err
	}
	// Optional: state reporting and the escape probes.
	if p := sym("sandbox_check"); p != 0 {
		purego.RegisterFunc(&sandboxCheck, p)
	}
	bootstrapPortAddr, machTaskSelfAddr = sym("bootstrap_port"), sym("mach_task_self_")
	if p := sym("bootstrap_look_up"); p != 0 && bootstrapPortAddr != 0 {
		purego.RegisterFunc(&bootstrapLookUp, p)
	}
	if p := sym("mach_port_deallocate"); p != 0 && machTaskSelfAddr != 0 {
		purego.RegisterFunc(&machPortDealloc, p)
	}
	return nil
}

// Available binds the sandbox API once and reports whether Init can work.
func Available() error {
	loadOnce.Do(func() { loadErr = load() })
	return loadErr
}

// maxErr bounds the error text read back from sandbox_init.
const maxErr = 2048

// cString reads a NUL-terminated C string of at most max bytes.
func cString(p uintptr, max int) string {
	if p == 0 {
		return ""
	}
	var b []byte
	for i := 0; i < max; i++ {
		c := *(*byte)(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&p)), i))
		if c == 0 {
			break
		}
		b = append(b, c)
	}
	return string(b)
}

// Init applies profile (SBPL source) to the whole process with
// sandbox_init(profile, 0, &err). The sandbox cannot be lifted or
// replaced afterwards: a second call fails. A profile that does not
// compile is reported with the compiler's message.
func Init(profile string) error {
	if err := Available(); err != nil {
		return err
	}
	initMu.Lock()
	defer initMu.Unlock()
	if initDone {
		return errors.New("seatbelt: sandbox already applied")
	}
	src := append([]byte(profile), 0)
	var ebuf uintptr
	rc := sandboxInit(&src[0], 0, &ebuf)
	if rc != 0 {
		msg := cString(ebuf, maxErr)
		if ebuf != 0 {
			sandboxFreeError(ebuf)
		}
		if msg == "" {
			msg = fmt.Sprintf("status %d", rc)
		}
		return fmt.Errorf("seatbelt: sandbox_init: %s", msg)
	}
	initDone = true
	return nil
}

// Sandboxed reports whether this process runs under a sandbox profile
// (sandbox_check(getpid(), NULL, SANDBOX_FILTER_NONE)); false if the
// check is unavailable.
func Sandboxed() bool {
	if Available() != nil || sandboxCheck == nil {
		return false
	}
	return sandboxCheck(int32(os.Getpid()), 0, 0) != 0
}

// LookUp asks launchd for the Mach service name (bootstrap_look_up) and
// returns the kern_return_t: 0 means the service port was handed out (and
// is released again at once), BOOTSTRAP_NOT_PRIVILEGED (1100) or
// BOOTSTRAP_UNKNOWN_SERVICE (1102) a refusal. -1: unavailable here. Used
// by the sandbox escape probes.
func LookUp(name string) int32 {
	if Available() != nil || bootstrapLookUp == nil || len(name) == 0 || len(name) > 127 {
		return -1
	}
	bp := *(*uint32)(*(*unsafe.Pointer)(unsafe.Pointer(&bootstrapPortAddr)))
	n := append([]byte(name), 0)
	var port uint32
	kr := bootstrapLookUp(bp, &n[0], &port)
	if kr == 0 && port != 0 && machPortDealloc != nil {
		task := *(*uint32)(*(*unsafe.Pointer)(unsafe.Pointer(&machTaskSelfAddr)))
		machPortDealloc(task, port)
	}
	return kr
}
