//go:build darwin && !ios && !nogpu

package helper

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/platform/darwin/seatbelt"
)

var (
	roleOnce  sync.Once
	roleFlags Flags
	roleOK    bool
)

// invocation checks the argument vector and the descriptor layout once:
// Marker, flags for stage 2 in ModeFull (macOS helpers have one stage),
// fd 3 an AF_UNIX SOCK_STREAM socket, fd 4 a sized POSIX shared memory
// object of the announced size.
func invocation() (Flags, bool) {
	roleOnce.Do(func() {
		if len(os.Args) < 2 || os.Args[1] != Marker {
			return
		}
		f, err := ParseFlags(os.Args[2:])
		if err != nil || f.Stage != 2 || f.Mode != ModeFull || !isStreamUnix(SockFD) || !isShmFile(ShmFD, f.Shm) {
			return
		}
		roleFlags, roleOK = f, true
	})
	return roleFlags, roleOK
}

func isStreamUnix(fd int) bool {
	t, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || t != syscall.SOCK_STREAM {
		return false
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		return false
	}
	_, ok := sa.(*syscall.SockaddrUnix)
	return ok
}

// isShmFile checks the shared memory descriptor: a POSIX shared memory
// object of the announced size that is already sized (a second ftruncate
// fails with EINVAL, so nobody can resize it). A regular file, pipe or
// socket fails the check.
func isShmFile(fd int, size int64) bool {
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Size != size {
		return false
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG, syscall.S_IFDIR, syscall.S_IFIFO, syscall.S_IFSOCK, syscall.S_IFCHR, syscall.S_IFBLK, syscall.S_IFLNK:
		return false
	}
	return syscall.Ftruncate(fd, size) == syscall.EINVAL
}

func fcntl(fd, cmd, arg int) (int, error) {
	r, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), uintptr(cmd), uintptr(arg))
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}

// IsInvocation reports whether os.Args[1] is Marker. Such a process must
// never run as the browser: call RunIfHelper. Called from the program's
// main function, it also records that the program dispatches helper
// roles (see MainDispatches).
func IsInvocation() bool {
	noteMain()
	return len(os.Args) > 1 && os.Args[1] == Marker
}

// Role returns the helper role of this process, or "" for the browser:
// os.Args[1] is Marker, the rest parses as helper flags, fd 3 is an
// AF_UNIX SOCK_STREAM socket and fd 4 a POSIX shared memory object of
// the announced size. Cheap and safe to call from init functions.
func Role() string {
	f, ok := invocation()
	if !ok {
		return ""
	}
	return f.Role
}

// RunIfHelper returns at once in the browser (os.Args[1] is not Marker).
// Otherwise it never returns: it runs the helper role (exit status 0
// when the role's Main returns) or exits with status 2 if the invocation
// is malformed, the role is not registered, or it is called from a
// package init function instead of from main (see dispatch_darwin.go).
func RunIfHelper() {
	if !IsInvocation() {
		return
	}
	f, ok := invocation()
	if ok && !fromMain() {
		fmt.Fprintln(os.Stderr, "helper: roles run from main, not from an init function")
		os.Exit(2)
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "helper: malformed helper invocation")
		os.Exit(2)
	}
	spec, ok := lookup(f.Role)
	if !ok {
		fmt.Fprintln(os.Stderr, "helper: unknown role", f.Role)
		os.Exit(2)
	}
	run(f, spec)
	os.Exit(0)
}

// mono is the clock of Flags.T0 (wall time on macOS: timing only).
func mono() int64 { return time.Now().UnixNano() }

// watchParent exits the helper when the browser (its parent) exits: a
// kqueue EVFILT_PROC NOTE_EXIT on the parent's PID. A parent that is
// already gone (re-parented to launchd) ends the helper at once.
func watchParent() error {
	ppid := os.Getppid()
	if ppid <= 1 {
		os.Exit(1)
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		return fmt.Errorf("kqueue: %w", err)
	}
	syscall.CloseOnExec(kq)
	ev := []syscall.Kevent_t{{Ident: uint64(ppid), Filter: syscall.EVFILT_PROC, Flags: syscall.EV_ADD | syscall.EV_ONESHOT, Fflags: syscall.NOTE_EXIT}}
	if _, err := syscall.Kevent(kq, ev, nil, nil); err != nil {
		if err == syscall.ESRCH {
			os.Exit(1)
		}
		return fmt.Errorf("kevent: %w", err)
	}
	if os.Getppid() != ppid {
		os.Exit(1)
	}
	go func() {
		out := make([]syscall.Kevent_t, 1)
		for {
			n, err := syscall.Kevent(kq, nil, out, nil)
			if err == syscall.EINTR {
				continue
			}
			if err != nil || n > 0 {
				os.Exit(1)
			}
		}
	}()
	return nil
}

// fdStream is the helper's end of the browser socket, used with plain
// blocking read and write.
type fdStream int

func (c fdStream) Read(b []byte) (int, error) {
	for {
		n, err := syscall.Read(int(c), b)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(b) > 0 {
			return 0, errEOF
		}
		return n, nil
	}
}

func (c fdStream) Write(b []byte) (int, error) {
	done := 0
	for done < len(b) {
		n, err := syscall.Write(int(c), b[done:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return done, err
		}
		done += n
	}
	return done, nil
}

func (c fdStream) Close() error { return syscall.Close(int(c)) }

var errEOF = errors.New("helper: connection closed")

// Stage2 is the helper's handle, passed to the role's Main.
type Stage2 struct {
	// Conn is the stream socket to the browser (SockFD). Messages carry a
	// 4-byte little-endian length prefix (remote.StreamConn); Ready
	// writes the first one.
	Conn  io.ReadWriteCloser
	Shm   []byte // the shared memory, mapped read/write
	Flags Flags

	policy  *Policy
	timing  map[string]int64
	sandbox string
	locked  bool
}

// Mark records a start-up phase in the ready message's timing.
func (s *Stage2) Mark(phase string) {
	if len(s.timing) < 64 {
		s.timing[phase] = mono() - s.Flags.T0
	}
}

// BaseProfile is the Seatbelt profile every helper role starts from. It
// denies everything except a few read-only sysctls (CPU count, page size,
// OS version, hypervisor presence) and /dev/null. Everything a role needs
// from the file system (frameworks, dyld cache, codec bundles) must be
// loaded before LockDown; descriptors and Mach ports obtained before stay
// usable. Denied, among the rest: network access of any kind, every file
// read and write (home, profile, /Users, /Volumes, /tmp, /private/etc,
// the system folders), process creation (fork, exec), signals to other
// processes, IOKit, and every Mach service the role does not name
// (window server, pasteboard, keychain, TCC, preferences, directory
// services). Roles add their own rules with LockDown's arguments.
const BaseProfile = `(version 1)
(deny default)
(allow sysctl-read
  (sysctl-name "hw.ncpu")
  (sysctl-name "hw.activecpu")
  (sysctl-name "hw.logicalcpu")
  (sysctl-name "hw.physicalcpu")
  (sysctl-name "hw.pagesize")
  (sysctl-name "kern.osproductversion")
  (sysctl-name "kern.osrelease")
  (sysctl-name "kern.osversion")
  (sysctl-name "kern.hv_vmm_present"))
(allow file-read* file-write-data (literal "/dev/null"))
`

// LockDown applies the Seatbelt profile to the whole process:
// BaseProfile, read-only access to the policy's ReadOnly paths, and the
// SBPL rules in extra (the role's Mach services and the like). Call it after the role's frameworks are initialised and
// probed, and before serving the browser. The sandbox cannot be lifted.
func (s *Stage2) LockDown(extra ...string) error {
	if s.locked {
		return nil
	}
	prof := Profile(s.policy, extra...)
	if err := seatbelt.Init(prof); err != nil {
		return err
	}
	s.locked = true
	s.sandbox = "seatbelt"
	if seatbelt.Sandboxed() {
		s.sandbox += "+checked"
	}
	s.Mark("seatbelt")
	if s.Flags.Test && s.Flags.Forbid != "" {
		errno := forbiddenCall(s.Flags.Forbid)
		if errno == 0 {
			s.Fail(fmt.Errorf("forbidden call %s ALLOWED", s.Flags.Forbid))
		}
		s.Fail(fmt.Errorf("forbidden call %s denied (errno %d)", s.Flags.Forbid, errno))
	}
	return nil
}

// Profile renders the Seatbelt profile LockDown applies.
func Profile(pol *Policy, extra ...string) string {
	var b strings.Builder
	b.WriteString(BaseProfile)
	if pol != nil && len(pol.ReadOnly) > 0 {
		b.WriteString("(allow file-read*")
		for _, p := range pol.ReadOnly {
			if strings.HasPrefix(p, "/") && !strings.ContainsAny(p, "\"\\\n") {
				b.WriteString(" (subpath \"" + p + "\")")
			}
		}
		b.WriteString(")\n")
	}
	for _, r := range extra {
		b.WriteString(r)
		b.WriteString("\n")
	}
	return b.String()
}

// Ready sends the ready message: payload's JSON object (or nothing) with
// this package's generic fields, length-prefixed. Refused before
// LockDown.
func (s *Stage2) Ready(payload any) error {
	if !s.locked {
		return errors.New("helper: Ready before LockDown")
	}
	s.Mark("ready")
	msg, err := encodeReady(payload, Ready{PID: os.Getpid(), Sandbox: s.sandbox, Timing: s.timing})
	if err != nil {
		return err
	}
	_, err = s.Conn.Write(frame(msg))
	return err
}

func frame(msg []byte) []byte {
	return append(binary.LittleEndian.AppendUint32(make([]byte, 0, 4+len(msg)), uint32(len(msg))), msg...)
}

// Fail reports a start-up failure to the browser and exits (status 5).
func (s *Stage2) Fail(err error) {
	msg, e := encodeReady(nil, Ready{PID: os.Getpid(), Sandbox: s.sandbox, Timing: s.timing,
		Err: "helper " + s.Flags.Role + ": " + err.Error()})
	if e == nil {
		s.Conn.Write(frame(msg))
	}
	os.Exit(5)
}

// Probes runs the sandbox escape probes (test mode only; nil otherwise).
// Compare the result with CheckDarwinProbes.
func (s *Stage2) Probes() []uint32 {
	if !s.Flags.Test {
		return nil
	}
	return RunDarwinProbes(ProbeOptions{Home: s.Flags.Home, BrowserPID: s.Flags.BrowserPID, Seccomp: s.locked}, ShmFD, s.Flags.Shm)
}

// run maps the shared memory, applies the role's policy and runs the role.
func run(f Flags, spec RoleSpec) {
	s := &Stage2{Conn: fdStream(SockFD), Flags: f, timing: map[string]int64{}}
	s.Mark("s2_start")
	if err := watchParent(); err != nil {
		s.Fail(err)
	}
	pol, err := spec.Policy(&f)
	if err != nil {
		s.Fail(fmt.Errorf("policy: %w", err))
	}
	if pol == nil {
		pol = &Policy{}
	}
	s.policy = pol
	for _, e := range pol.Env {
		if k, v, ok := strings.Cut(e, "="); ok && k != "" && !strings.HasPrefix(k, "BROWSER_HELPER_") {
			os.Setenv(k, v)
		}
	}
	shm, err := syscall.Mmap(ShmFD, 0, int(f.Shm), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		s.Fail(fmt.Errorf("map shared memory: %w", err))
	}
	s.Shm = shm
	spec.Main(s)
}

// OpenFiles lists this process's open descriptors with their paths where
// the kernel knows one (F_GETPATH), for test reports: everything a role
// opened before LockDown stays usable afterwards.
func OpenFiles() []string {
	var out []string
	buf := make([]byte, 1024) // MAXPATHLEN
	for fd := 0; fd < 256; fd++ {
		if _, err := fcntl(fd, syscall.F_GETFD, 0); err != nil {
			continue
		}
		desc := fmt.Sprint(fd)
		if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); e == 0 {
			n := 0
			for n < len(buf) && buf[n] != 0 {
				n++
			}
			desc += "=" + string(buf[:n])
		} else if t, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE); err == nil {
			desc += fmt.Sprintf("=socket(type %d)", t)
		}
		out = append(out, desc)
	}
	return out
}
