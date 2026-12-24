//go:build linux && !android && !nogpu

package helper

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// Available reports the sandbox mode helpers can run in on this system,
// or why none: the architecture has a seccomp table, seccomp filters and
// Landlock are available, and unprivileged user namespaces work (or, with
// allowNoUserns, Landlock is recent enough for ModeLandlockOnly). Static
// checks only (sysctls); a helper's start-up is the real test.
func Available(allowNoUserns bool) (Mode, string) {
	st := static()
	if st.why != "" {
		return 0, st.why
	}
	if st.userns {
		return ModeFull, ""
	}
	if !allowNoUserns {
		return 0, st.usernsWhy
	}
	if st.abi < MinLandlockABI(ModeLandlockOnly) {
		return 0, fmt.Sprintf("%s, and Landlock ABI %d is too old for the reduced sandbox", st.usernsWhy, st.abi)
	}
	return ModeLandlockOnly, ""
}

type staticInfo struct {
	why       string
	userns    bool
	usernsWhy string
	abi       int
}

var (
	staticOnce sync.Once
	staticVal  staticInfo
)

func static() staticInfo {
	staticOnce.Do(func() {
		st := &staticVal
		switch {
		case ArchFor(runtime.GOARCH) == nil:
			st.why = "no seccomp filter for " + runtime.GOARCH
		case !SeccompAvailable():
			st.why = "seccomp filters unavailable"
		default:
			st.abi = LandlockABI()
			if st.abi < 1 {
				st.why = "Landlock unavailable"
				break
			}
			st.userns, st.usernsWhy = UsernsAvailable()
		}
	})
	return staticVal
}

// LandlockABIVersion returns the kernel's Landlock ABI (0: none).
func LandlockABIVersion() int { return static().abi }

// TestOptions are test-only spawn flags.
type TestOptions struct {
	Trap       bool   // seccomp traps instead of EPERM
	Forbid     string // "exec", "unshare" or "ptrace": the helper must die by SIGSYS in LockDown
	Home       string // escape probes: the user's home directory
	BrowserPID int    // escape probes: the browser's PID
}

// SpawnOptions describe a helper to start.
type SpawnOptions struct {
	Role    string
	Mode    Mode
	ShmSize int64        // page-aligned, at most MaxShm
	Arg     string       // role-specific argument
	Test    *TestOptions // nil in production
	Stderr  *os.File     // the helper's stderr (nil: the browser's)
}

// Process is a running helper.
type Process struct {
	Pid  int
	Conn *net.UnixConn // SOCK_SEQPACKET: one Read or Write per message
	Shm  []byte        // the browser's read/write mapping (the helper may change it at any time)

	proc     *os.Process
	exited   chan struct{}
	state    *os.ProcessState
	unmapMu  sync.Mutex
	unmapped bool
}

// spawnReq runs os.StartProcess on the spawner thread.
type spawnReq struct {
	argv []string
	attr *os.ProcAttr
	res  chan spawnRes
}

type spawnRes struct {
	p   *os.Process
	err error
}

var (
	spawnOnce sync.Once
	spawnCh   chan spawnReq
)

// startProcess starts the helper from one long-lived locked OS thread:
// the parent-death signal fires when the thread that forked the helper
// exits, so that must never be a thread the Go runtime may retire.
func startProcess(argv []string, attr *os.ProcAttr) (*os.Process, error) {
	spawnOnce.Do(func() {
		spawnCh = make(chan spawnReq)
		go func() {
			runtime.LockOSThread() // never unlocked: this thread lives as long as the browser
			for r := range spawnCh {
				p, err := os.StartProcess("/proc/self/exe", r.argv, r.attr)
				r.res <- spawnRes{p, err}
			}
		}()
	})
	res := make(chan spawnRes, 1)
	spawnCh <- spawnReq{argv, attr, res}
	r := <-res
	return r.p, r.err
}

// Spawn starts a helper. It returns once the process exists; call
// WaitReady next. Safe for concurrent use.
func Spawn(o SpawnOptions) (*Process, error) {
	if !validRole(o.Role) || !validArg(o.Arg) || o.ShmSize <= 0 || o.ShmSize > MaxShm || o.ShmSize%4096 != 0 {
		return nil, errors.New("helper: bad spawn options")
	}
	if ArchFor(runtime.GOARCH) == nil {
		return nil, ErrUnsupported
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("helper: socketpair: %w", err)
	}
	parentF := os.NewFile(uintptr(fds[0]), "helper-sock")
	childF := os.NewFile(uintptr(fds[1]), "helper-sock-child")
	defer childF.Close()
	nc, err := net.FileConn(parentF)
	parentF.Close()
	if err != nil {
		return nil, fmt.Errorf("helper: %w", err)
	}
	conn := nc.(*net.UnixConn)
	memf, err := newSealedMemfd("ombrine-"+o.Role, o.ShmSize)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("helper: %w", err)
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
	f := Flags{Role: o.Role, Stage: 1, Mode: o.Mode, Shm: o.ShmSize, T0: mono(), Arg: o.Arg}
	if t := o.Test; t != nil {
		f.Test, f.Trap, f.Forbid, f.Home, f.BrowserPID = true, t.Trap, t.Forbid, t.Home, t.BrowserPID
	}
	sys := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setsid: true}
	if o.Mode == ModeFull {
		sys.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID |
			syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS
		sys.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
		sys.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
		sys.GidMappingsEnableSetgroups = false
	}
	argv := append([]string{"ombrine-" + o.Role, Marker}, f.Args()...)
	p, err := startProcess(argv, &os.ProcAttr{
		Dir:   "/",
		Env:   []string{}, // nothing inherited: stage 1 builds the role's environment itself
		Files: []*os.File{devnull, devnull, stderr, childF, memf},
		Sys:   sys,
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

// ErrStartup wraps a start-up failure reported by the helper itself
// (deterministic: retrying will not help).
var ErrStartup = errors.New("helper: start-up failed")

// WaitReady reads the ready message (at most timeout) and decodes the
// role's payload into payload (if not nil). A failure the helper reports
// wraps ErrStartup; a helper that dies or stays silent gives another
// error (see ExitState).
func (p *Process) WaitReady(timeout time.Duration, payload any) (Ready, error) {
	buf := make([]byte, MaxReady+1)
	p.Conn.SetReadDeadline(time.Now().Add(timeout))
	n, err := p.Conn.Read(buf)
	p.Conn.SetReadDeadline(time.Time{})
	if err != nil {
		select {
		case <-p.exited:
		case <-time.After(time.Second):
		}
		return Ready{}, fmt.Errorf("helper did not become ready: %v (%s)", err, exitString(p.ExitState()))
	}
	r, err := decodeReady(buf[:n], payload)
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
