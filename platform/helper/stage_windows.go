//go:build windows && !nogpu

package helper

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	roleOnce    sync.Once
	roleFlags   Flags
	roleHandles [3]syscall.Handle // pipe from the browser, pipe to the browser, section
	roleOK      bool
)

// parseHandles parses envHandles: three distinct non-zero decimal handle
// values.
func parseHandles(s string) ([3]syscall.Handle, bool) {
	var h [3]syscall.Handle
	parts := strings.Split(s, ",")
	if len(parts) != 3 {
		return h, false
	}
	for i, p := range parts {
		if len(p) == 0 || len(p) > 10 || strings.Trim(p, "0123456789") != "" || p[0] == '0' {
			return h, false
		}
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil || n == 0 {
			return h, false
		}
		h[i] = syscall.Handle(n)
	}
	if h[0] == h[1] || h[0] == h[2] || h[1] == h[2] {
		return h, false
	}
	return h, true
}

// invocation checks the argument vector and the inherited handles once.
func invocation() (Flags, bool) {
	roleOnce.Do(func() {
		if len(os.Args) < 2 || os.Args[1] != Marker {
			return
		}
		f, err := ParseFlags(os.Args[2:])
		if err != nil || f.Stage != 1 {
			return
		}
		h, ok := parseHandles(os.Getenv(envHandles))
		if !ok {
			return
		}
		for _, x := range h[:2] {
			if t, err := syscall.GetFileType(x); err != nil || t != fileTypePipe {
				return
			}
		}
		if n, ok := sectionSize(h[2]); !ok || n != f.Shm {
			return
		}
		roleFlags, roleHandles, roleOK = f, h, true
	})
	return roleFlags, roleOK
}

// IsInvocation reports whether os.Args[1] is Marker. Such a process must
// never run as the browser: call RunIfHelper.
func IsInvocation() bool { return len(os.Args) > 1 && os.Args[1] == Marker }

// Role returns the helper role of this process, or "" for the browser:
// os.Args[1] is Marker, the rest parses as helper flags, and
// BROWSER_HELPER_HANDLES names two pipe handles and a pagefile-backed
// section of the announced size. Cheap and safe to call from init
// functions.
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
	runtime.LockOSThread() // COM apartments and GL contexts are per thread
	run(f, spec)
	os.Exit(0)
}

// jobWait bounds the wait for the browser's job assignment (it assigns
// the job before it resumes the suspended helper, so the first check
// normally succeeds).
const jobWait = 2 * time.Second

// run checks the sandbox the browser built, maps the shared memory and
// runs the role. The helper starts confined: the token and job are set
// by the browser before the helper's first instruction; LockDown adds
// process mitigations once the codecs are initialised.
func run(f Flags, spec RoleSpec) {
	procSetErrorMode.Call(semFailCriticalErrors | semNoGPFaultErrorBox | semNoOpenFileErrorBox)
	// DLLs (and their dependencies) load from System32 only: never from
	// the executable's directory, which an AppContainer cannot read, or
	// the current directory.
	procSetDefaultDllDirectories.Call(0x800 /* LOAD_LIBRARY_SEARCH_SYSTEM32 */)
	s := &Stage2{Flags: f, timing: map[string]int64{}}
	s.Conn = &pipeConn{r: os.NewFile(uintptr(roleHandles[0]), "browser-down"), w: os.NewFile(uintptr(roleHandles[1]), "browser-up")}
	s.Mark("s2_start")
	status, err := checkSandbox(f)
	s.sandbox = status
	if err != nil {
		s.Fail(err)
	}
	s.Mark("policy")
	if _, err := spec.Policy(&f); err != nil {
		s.Fail(fmt.Errorf("policy: %w", err))
	}
	shm, err := mapSection(roleHandles[2], f.Shm)
	if err != nil {
		s.Fail(fmt.Errorf("map shared memory: %w", err))
	}
	syscall.CloseHandle(roleHandles[2])
	s.Shm = shm
	spec.Main(s)
}

// checkSandbox verifies that the helper runs inside the job the browser
// made (kill on close, one process, UI restrictions) and with the token
// of its mode (at most low integrity, no privileges but one; ModeFull an
// AppContainer token, the reduced mode a restricted one) and describes
// it.
func checkSandbox(f Flags) (string, error) {
	want := wantJob()
	deadline := time.Now().Add(jobWait)
	var lim jobLimits
	var ui uint32
	for {
		var in bool
		lim, ui, in = ownJob()
		if in && lim.flags&want.flags == want.flags && lim.activeProcess == 1 {
			break
		}
		if time.Now().After(deadline) {
			return "", errors.New("not inside the helper job")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ui&jobUILimitAll != jobUILimitAll && !f.Test {
		return "", fmt.Errorf("job UI restrictions %#x", ui)
	}
	st, err := querySelfToken()
	if err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	if st.integrity > ilLow {
		return "", fmt.Errorf("integrity level %#x above low", st.integrity)
	}
	if st.privileges > 1 {
		return "", fmt.Errorf("%d privileges", st.privileges)
	}
	if !f.Test {
		if f.Mode == ModeFull && !st.appContainer {
			return "", errors.New("not an AppContainer token")
		}
		if !st.restricted {
			return "", errors.New("not a restricted token")
		}
	}
	return describe(st, ui), nil
}

func describe(st selfToken, ui uint32) string {
	var d []string
	switch st.privileges {
	case 0:
		d = append(d, "noprivs")
	case 1:
		d = append(d, "changenotifyonly")
	default:
		d = append(d, "privs"+strconv.Itoa(st.privileges))
	}
	if st.restricted {
		d = append(d, "restricted")
	}
	switch {
	case st.integrity == 0:
		d = append(d, "untrustedil")
	case st.integrity <= ilLow:
		d = append(d, "lowil")
	}
	if st.appContainer {
		d = append(d, "appcontainer")
	}
	d = append(d, "job")
	if ui&jobUILimitAll == jobUILimitAll {
		d = append(d, "uilimits")
	} else if ui != 0 {
		d = append(d, fmt.Sprintf("uilimits%#x", ui))
	}
	return strings.Join(d, "+")
}

// Stage2 is the confined helper's handle, passed to the role's Main.
type Stage2 struct {
	// Conn is the stream to the browser (two anonymous pipes); messages
	// are framed with a 4-byte little-endian length (remote.StreamConn).
	Conn  io.ReadWriteCloser
	Shm   []byte // the shared memory, mapped read/write
	Flags Flags

	timing  map[string]int64
	sandbox string
	locked  bool
	wmu     sync.Mutex
}

// Mark records a start-up phase in the ready message's timing.
func (s *Stage2) Mark(phase string) {
	if len(s.timing) < 64 {
		s.timing[phase] = mono() - s.Flags.T0
	}
}

// Lock-down steps a role may add (LockDown's extra arguments).
const (
	LockUntrusted    = "untrusted"    // drop the token to untrusted integrity
	LockNoDynCode    = "nodyncode"    // no dynamic code (no executable memory created at run time)
	LockSignedOnly   = "signedonly"   // only Microsoft-signed (or WHQL) images may load
	LockWin32k       = "win32k"       // no win32k system calls (no USER/GDI, no D3D)
	LockStrictHandle = "stricthandle" // invalid handle use raises an exception
)

// LockDown hardens the running helper once its codecs are initialised:
// extension points (AppInit DLLs, hooks)
// are disabled, images load only from local, non-low-integrity files
// with System32 first, non-system fonts are refused, plus the extra steps
// named (Lock* constants). It fails if a step fails, except a step
// named with a "?" suffix (LockWin32k+"?"): that one is best effort, and
// a failure only shows in the sandbox description ("-win32k").
func (s *Stage2) LockDown(extra ...string) error {
	if s.locked {
		return nil
	}
	steps := []struct {
		name string
		fn   func() error
	}{
		{"noextpoints", func() error { return mitigate(mitigationExtensionPoint, 1) }},
		{"imageload", func() error { return mitigate(mitigationImageLoad, 1|2|4) }},
		{"nofonts", func() error { return mitigate(mitigationFontDisable, 1) }},
	}
	type step struct {
		name     string
		optional bool
		fn       func() error
	}
	var list []step
	for _, st := range steps {
		list = append(list, step{name: st.name, fn: st.fn})
	}
	for _, x := range extra {
		name, optional := strings.CutSuffix(x, "?")
		var fn func() error
		switch name {
		case LockUntrusted:
			fn = lowerIntegrity
		case LockNoDynCode:
			fn = func() error { return mitigate(mitigationDynamicCode, 1) }
		case LockSignedOnly:
			fn = func() error { return mitigate(mitigationSignature, 1) }
		case LockWin32k:
			fn = func() error { return mitigate(mitigationSyscallDisable, 1) }
		case LockStrictHandle:
			fn = func() error { return mitigate(mitigationStrictHandle, 1|2) }
		default:
			return fmt.Errorf("helper: unknown lock-down step %q", x)
		}
		list = append(list, step{name, optional, fn})
	}
	var desc []string
	for _, st := range list {
		if err := st.fn(); err != nil {
			if !st.optional {
				return fmt.Errorf("%s: %w", st.name, err)
			}
			desc = append(desc, "-"+st.name)
			continue
		}
		desc = append(desc, st.name)
	}
	if t, err := querySelfToken(); err == nil {
		if t.integrity == 0 {
			s.sandbox = strings.Replace(s.sandbox, "lowil", "untrustedil", 1)
		}
	}
	for _, d := range desc {
		s.sandbox += "+" + d
	}
	s.locked = true
	s.Mark("lockdown")
	return nil
}

// write sends one framed message.
func (s *Stage2) write(msg []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	b := binary.LittleEndian.AppendUint32(make([]byte, 0, 4+len(msg)), uint32(len(msg)))
	_, err := s.Conn.Write(append(b, msg...))
	return err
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
	return s.write(msg)
}

// Fail reports a start-up failure to the browser and exits (status 5).
func (s *Stage2) Fail(err error) {
	msg, e := encodeReady(nil, Ready{PID: os.Getpid(), Sandbox: s.sandbox, Timing: s.timing,
		Err: "helper " + s.Flags.Role + ": " + err.Error()})
	if e == nil {
		s.write(msg)
	}
	os.Exit(5)
}

// Probes runs the sandbox escape probes (test mode only; nil otherwise):
// WinProbes, checked with CheckWinProbes.
func (s *Stage2) Probes() []uint32 {
	if !s.Flags.Test {
		return nil
	}
	return RunProbes(ProbeOptions{Home: winPath(s.Flags.Home), BrowserPID: s.Flags.BrowserPID, Seccomp: s.locked})
}

// winPath undoes Spawn's "/C:/..." encoding of a Windows path.
func winPath(p string) string {
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		return strings.ReplaceAll(p[1:], "/", `\`)
	}
	return p
}
