//go:build darwin && !ios && !nogpu

package helper

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/darwin/seatbelt"
)

// Available reports whether helpers can run: the Seatbelt API
// (sandbox_init) binds. macOS has a single sandbox mode, reported as
// ModeFull; allowNoUserns is ignored. A helper's start-up is the real
// test (an invalid profile fails there).
func Available(allowNoUserns bool) (Mode, string) {
	if err := seatbelt.Available(); err != nil {
		return 0, err.Error()
	}
	if _, err := selfExe(); err != nil {
		return 0, err.Error()
	}
	return ModeFull, ""
}

// TestOptions are test-only spawn flags.
type TestOptions struct {
	Trap       bool   // ignored on macOS
	Forbid     string // "exec", "unshare" or "ptrace": the helper tries it after LockDown and reports the outcome as a start-up failure
	Home       string // escape probes: the user's home directory
	BrowserPID int    // escape probes: the browser's PID
}

// SpawnOptions describe a helper to start.
type SpawnOptions struct {
	Role    string
	Mode    Mode         // ModeFull (the only mode on macOS)
	ShmSize int64        // page-aligned, at most MaxShm
	Arg     string       // role-specific argument
	Test    *TestOptions // nil in production
	Stderr  *os.File     // the helper's stderr (nil: the browser's)
}

// Process is a running helper.
type Process struct {
	Pid  int
	Conn *net.UnixConn // AF_UNIX SOCK_STREAM: messages carry a 4-byte little-endian length (remote.StreamConn)
	Shm  []byte        // the browser's read/write mapping (the helper may change it at any time)

	proc     *os.Process
	exited   chan struct{}
	state    *os.ProcessState
	unmapMu  sync.Mutex
	unmapped bool
}

var (
	exeOnce sync.Once
	exePath string
	exeInfo os.FileInfo
	exeErr  error
)

// selfExe is this process's executable, resolved once at the first
// spawn. Later spawns check that the file is still the same one (device
// and inode), so that a replaced binary is never started as a helper.
func selfExe() (string, error) {
	exeOnce.Do(func() {
		exePath, exeErr = os.Executable()
		if exeErr == nil {
			exeInfo, exeErr = os.Stat(exePath)
		}
		if exeErr != nil {
			exeErr = fmt.Errorf("helper: executable: %w", exeErr)
		}
	})
	if exeErr != nil {
		return "", exeErr
	}
	fi, err := os.Stat(exePath)
	if err != nil || !os.SameFile(fi, exeInfo) {
		return "", errors.New("helper: the browser executable was replaced since start-up")
	}
	return exePath, nil
}

// newShm creates the shared memory: a POSIX shared memory object
// (shm_open with a random name, O_EXCL, mode 0600, unlinked at once), sized
// with ftruncate. macOS lets a POSIX shared memory object be sized only
// once, so neither process can shrink or grow it afterwards (ftruncate
// fails with EINVAL): the helper can never make the browser's mapping
// fault, which is what file seals give on Linux. The raw system calls are
// used (no libc, no cgo): their arguments are passed in registers.
func newShm(size int64) (*os.File, error) {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	name := append([]byte("/ombrine."+hex.EncodeToString(rnd[:])), 0) // < PSHMNAMLEN (31)
	syscall.ForkLock.RLock()
	r, _, e := syscall.Syscall(syscall.SYS_SHM_OPEN, uintptr(unsafe.Pointer(&name[0])),
		syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL, 0o600)
	if e == 0 {
		syscall.CloseOnExec(int(r))
	}
	syscall.ForkLock.RUnlock()
	if e != 0 {
		return nil, fmt.Errorf("shm_open: %w", e)
	}
	syscall.Syscall(syscall.SYS_SHM_UNLINK, uintptr(unsafe.Pointer(&name[0])), 0, 0)
	runtime.KeepAlive(name)
	fd := int(r)
	if err := syscall.Ftruncate(fd, size); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("ftruncate: %w", err)
	}
	return os.NewFile(uintptr(fd), "helper-shm"), nil
}

// Spawn starts a helper. It returns once the process exists; call
// WaitReady next. Safe for concurrent use.
func Spawn(o SpawnOptions) (*Process, error) {
	if !validRole(o.Role) || !validArg(o.Arg) || o.ShmSize <= 0 || o.ShmSize > MaxShm || o.ShmSize%4096 != 0 || o.Mode != ModeFull {
		return nil, errors.New("helper: bad spawn options")
	}
	exe, err := selfExe()
	if err != nil {
		return nil, err
	}
	if !MainDispatches(mainWait) {
		return nil, errors.New("helper: this program does not dispatch helper roles from main")
	}
	// No SOCK_CLOEXEC on macOS: hold ForkLock so that no concurrent
	// fork inherits the pair before close-on-exec is set.
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("helper: socketpair: %w", err)
	}
	// A helper that dies must not kill the browser with SIGPIPE.
	syscall.SetsockoptInt(fds[0], syscall.SOL_SOCKET, syscall.SO_NOSIGPIPE, 1)
	parentF := os.NewFile(uintptr(fds[0]), "helper-sock")
	childF := os.NewFile(uintptr(fds[1]), "helper-sock-child")
	defer childF.Close()
	nc, err := net.FileConn(parentF)
	parentF.Close()
	if err != nil {
		return nil, fmt.Errorf("helper: %w", err)
	}
	conn := nc.(*net.UnixConn)
	memf, err := newShm(o.ShmSize)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("helper: shared memory: %w", err)
	}
	defer memf.Close()
	shm, err := syscall.Mmap(int(memf.Fd()), 0, int(o.ShmSize), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("helper: mmap: %w", err)
	}
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		conn.Close()
		syscall.Munmap(shm)
		return nil, err
	}
	defer devnull.Close()
	stderr := o.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	// One stage on macOS: the helper initialises its frameworks and then
	// applies the Seatbelt profile itself (LockDown).
	f := Flags{Role: o.Role, Stage: 2, Mode: ModeFull, Shm: o.ShmSize, T0: mono(), Arg: o.Arg}
	if t := o.Test; t != nil {
		f.Test, f.Forbid, f.Home, f.BrowserPID = true, t.Forbid, t.Home, t.BrowserPID
	}
	argv := append([]string{"ombrine-" + o.Role, Marker}, f.Args()...)
	p, err := os.StartProcess(exe, argv, &os.ProcAttr{
		Dir:   "/",
		Env:   []string{}, // nothing inherited; the role's Policy.Env is applied in the helper
		Files: []*os.File{devnull, devnull, stderr, childF, memf},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		conn.Close()
		syscall.Munmap(shm)
		return nil, fmt.Errorf("helper: start: %w", err)
	}
	hp := &Process{Pid: p.Pid, Conn: conn, Shm: shm, proc: p, exited: make(chan struct{})}
	go func() {
		st, _ := p.Wait()
		hp.state = st
		close(hp.exited)
	}()
	return hp, nil
}

// mainWait bounds how long a spawn made during package initialisation
// (the codec probe starts from an init function) waits for the program's
// main function to check for helper invocations.
const mainWait = 5 * time.Second

// ErrStartup wraps a start-up failure reported by the helper itself
// (deterministic: retrying will not help).
var ErrStartup = errors.New("helper: start-up failed")

// WaitReady reads the ready message (at most timeout) and decodes the
// role's payload into payload (if not nil). A failure the helper reports
// wraps ErrStartup; a helper that dies or stays silent gives another
// error (see ExitState).
func (p *Process) WaitReady(timeout time.Duration, payload any) (Ready, error) {
	p.Conn.SetReadDeadline(time.Now().Add(timeout))
	msg, err := readFramed(p.Conn)
	p.Conn.SetReadDeadline(time.Time{})
	if err != nil {
		select {
		case <-p.exited:
		case <-time.After(time.Second):
		}
		return Ready{}, fmt.Errorf("helper did not become ready: %v (%s)", err, exitString(p.ExitState()))
	}
	r, err := decodeReady(msg, payload)
	if err != nil {
		return r, err
	}
	if r.Err != "" {
		e := r.Err
		if len(e) > 300 {
			e = e[:300]
		}
		return r, fmt.Errorf("%w: %s", ErrStartup, e)
	}
	return r, nil
}

// readFramed reads one length-prefixed message (4-byte little-endian
// length, at most MaxReady bytes).
func readFramed(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[:])
	if n < 4 || n > MaxReady {
		return nil, errors.New("helper: malformed ready message")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func exitString(st *os.ProcessState) string {
	if st == nil {
		return "still running"
	}
	return st.String()
}

// Kill sends SIGKILL (reaped in the background).
func (p *Process) Kill() { p.proc.Signal(syscall.SIGKILL) }

// Done is closed once the helper has exited and been reaped.
func (p *Process) Done() <-chan struct{} { return p.exited }

// ExitState is the helper's exit status once Done is closed (nil before).
func (p *Process) ExitState() *os.ProcessState {
	select {
	case <-p.exited:
		return p.state
	default:
		return nil
	}
}

// Unmap releases the browser's mapping of the shared memory. The caller
// guarantees that no view of Shm is used any more.
func (p *Process) Unmap() {
	p.unmapMu.Lock()
	defer p.unmapMu.Unlock()
	if !p.unmapped {
		p.unmapped = true
		syscall.Munmap(p.Shm)
	}
}
