//go:build linux && !android && !nogpu

package helper

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	roleOnce  sync.Once
	roleFlags Flags
	roleOK    bool
)

// invocation checks the argument vector and the descriptor layout once.
func invocation() (Flags, bool) {
	roleOnce.Do(func() {
		if len(os.Args) < 2 || os.Args[1] != Marker {
			return
		}
		f, err := ParseFlags(os.Args[2:])
		if err != nil || !isSeqpacketUnix(SockFD) {
			return
		}
		n, ok := memfdSize(ShmFD)
		if !ok || n != f.Shm {
			return
		}
		roleFlags, roleOK = f, true
	})
	return roleFlags, roleOK
}

// IsInvocation reports whether os.Args[1] is Marker. Such a process must
// never run as the browser: call RunIfHelper.
func IsInvocation() bool { return len(os.Args) > 1 && os.Args[1] == Marker }

// Role returns the helper role of this process, or "" for the browser:
// os.Args[1] is Marker, the rest parses as helper flags, fd 3 is an
// AF_UNIX SOCK_SEQPACKET socket and fd 4 a sealed memfd of the announced
// size. Cheap and safe to call from init functions.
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
// is malformed or the role is not registered. Safe to call from an init
// function, once the role's package is initialised.
func RunIfHelper() {
	if !IsInvocation() {
		return
	}
	f, ok := invocation()
	if !ok {
		fmt.Fprintln(os.Stderr, "helper: malformed helper invocation")
		os.Exit(2)
	}
	spec, ok := lookup(f.Role)
	if !ok {
		fmt.Fprintln(os.Stderr, "helper: unknown role", f.Role)
		os.Exit(2)
	}
	runtime.LockOSThread() // Landlock and capabilities are per thread; so are GL contexts
	if f.Stage == 1 {
		stage1(f, spec)
	} else {
		stage2(f, spec)
	}
	os.Exit(0)
}

func mono() int64 {
	var ts syscall.Timespec
	syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, 1 /* CLOCK_MONOTONIC */, uintptr(unsafe.Pointer(&ts)), 0)
	return ts.Nano()
}

// sendReady writes a ready message on the socket (exit 4 if the browser
// is gone).
func sendReady(payload any, r Ready) {
	msg, err := encodeReady(payload, r)
	if err != nil {
		msg, _ = encodeReady(nil, Ready{PID: r.PID, Err: "ready message: " + err.Error()})
	}
	if _, err := syscall.Write(SockFD, msg); err != nil {
		os.Exit(4)
	}
}

const (
	envStatus = "BROWSER_HELPER_S1"
	envTiming = "BROWSER_HELPER_T1"
)

func timingEnv(t map[string]int64) string {
	var parts []string
	for _, k := range []string{"s1_start", "s1_policy", "s1_root", "s1_landlock", "s1_exec"} {
		if v, ok := t[k]; ok {
			parts = append(parts, k+"="+strconv.FormatInt(v, 10))
		}
	}
	return strings.Join(parts, ",")
}

func parseTimingEnv(s string, t map[string]int64) {
	for _, p := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(p, "=")
		if !ok || !strings.HasPrefix(k, "s1_") || len(t) > 16 {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			t[k] = n
		}
	}
}

// stage1 confines the process and execs stage 2.
func stage1(f Flags, spec RoleSpec) {
	t := map[string]int64{"s1_start": mono() - f.T0}
	fail := func(what string, err error) {
		sendReady(nil, Ready{Err: "helper stage 1: " + what + ": " + err.Error(), Timing: t})
		os.Exit(3)
	}
	setPdeathsig()
	closeExtraFDs(ShmFD + 1)
	exe, err := openSelfExe()
	if err != nil {
		fail("open executable", err)
	}
	pol, err := spec.Policy(&f)
	if err != nil {
		fail("policy", err)
	}
	if pol == nil {
		pol = &Policy{}
	}
	t["s1_policy"] = mono() - f.T0 // the role's detection (s1_root then covers only the root)
	var status []string
	if f.Mode == ModeFull {
		if err := buildRoot(pol); err != nil {
			fail("build root", err)
		}
		status = append(status, "userns", "mountns", "pidns", "netns", "ipcns", "utsns")
		t["s1_root"] = mono() - f.T0
	}
	if err := noNewPrivs(); err != nil {
		fail("no_new_privs", err)
	}
	abi, err := applyLandlock(pol, exe, f.Mode)
	if err != nil {
		fail("landlock", err)
	}
	t["s1_landlock"] = mono() - f.T0
	if err := dropCaps(f.Mode); err != nil {
		fail("drop capabilities", err)
	}
	status = append(status, "landlock"+strconv.Itoa(abi), "nnp", "nocaps")
	var env []string
	for _, e := range pol.Env {
		if k, _, ok := strings.Cut(e, "="); ok && k != "" && !strings.HasPrefix(k, "BROWSER_HELPER_") {
			env = append(env, e)
		}
	}
	env = append(env, envStatus+"="+strings.Join(status, "+"))
	if len(pol.Seccomp) > 0 {
		env = append(env, "BROWSER_HELPER_SECCOMP="+strings.Join(pol.Seccomp, ","))
	}
	t["s1_exec"] = mono() - f.T0
	env = append(env, envTiming+"="+timingEnv(t))
	f.Stage = 2
	argv := append([]string{"ombrine-" + f.Role, Marker}, f.Args()...)
	fail("exec stage 2", execveat(exe, argv, env))
}

// Stage2 is the confined helper's handle, passed to the role's Main.
type Stage2 struct {
	Sock  int    // the socket to the browser (SockFD)
	Shm   []byte // the shared memory, mapped read/write
	Flags Flags

	timing  map[string]int64
	sandbox string
	extra   []string
	locked  bool
}

// Mark records a start-up phase in the ready message's timing.
func (s *Stage2) Mark(phase string) {
	if len(s.timing) < 64 {
		s.timing[phase] = mono() - s.Flags.T0
	}
}

// LockDown installs the seccomp filter on every thread: the base
// allowlist plus the policy's and extra's syscalls. Call it after the
// role's libraries and devices are initialised (their threads exist) and
// before serving the browser.
func (s *Stage2) LockDown(extra ...string) error {
	if s.locked {
		return nil
	}
	o := SeccompOptions{Trap: s.Flags.Test && s.Flags.Trap, PID: os.Getpid(),
		Extra: append(append([]string(nil), s.extra...), extra...)}
	if err := installSeccomp(o); err != nil {
		return err
	}
	s.locked = true
	s.sandbox += "+seccomp"
	s.Mark("seccomp")
	if s.Flags.Test && s.Flags.Forbid != "" {
		err := forbiddenCall(s.Flags.Forbid)
		s.Fail(fmt.Errorf("forbidden call %s survived: %v", s.Flags.Forbid, err))
	}
	return nil
}

// Ready sends the ready message: payload's JSON object (or nothing) with
// this package's generic fields. Refused before LockDown.
func (s *Stage2) Ready(payload any) error {
	if !s.locked {
		return errors.New("helper: Ready before LockDown")
	}
	s.Mark("ready")
	msg, err := encodeReady(payload, Ready{PID: os.Getpid(), Sandbox: s.sandbox, Timing: s.timing})
	if err != nil {
		return err
	}
	_, err = syscall.Write(s.Sock, msg)
	return err
}

// Fail reports a start-up failure to the browser and exits (status 5).
func (s *Stage2) Fail(err error) {
	sendReady(nil, Ready{PID: os.Getpid(), Sandbox: s.sandbox, Timing: s.timing,
		Err: "helper " + s.Flags.Role + ": " + err.Error()})
	os.Exit(5)
}

// Probes runs the sandbox escape probes (test mode only; nil otherwise).
func (s *Stage2) Probes() []uint32 {
	if !s.Flags.Test {
		return nil
	}
	return RunProbes(ProbeOptions{Home: s.Flags.Home, BrowserPID: s.Flags.BrowserPID, Seccomp: s.locked})
}

// stage2 maps the shared memory and runs the role.
func stage2(f Flags, spec RoleSpec) {
	s := &Stage2{Sock: SockFD, Flags: f, timing: map[string]int64{}}
	parseTimingEnv(os.Getenv(envTiming), s.timing)
	s.Mark("s2_start")
	s.sandbox = os.Getenv(envStatus)
	if len(s.sandbox) > 256 {
		s.sandbox = s.sandbox[:256]
	}
	if x := os.Getenv("BROWSER_HELPER_SECCOMP"); x != "" {
		s.extra = strings.Split(x, ",")
	}
	setPdeathsig()
	setNonDumpable()
	if f.Mode == ModeFull {
		if err := checkNoCaps(); err != nil {
			s.Fail(err)
		}
	}
	shm, err := syscall.Mmap(ShmFD, 0, int(f.Shm), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		s.Fail(fmt.Errorf("map shared memory: %w", err))
	}
	s.Shm = shm
	spec.Main(s)
}
