// Package helper runs sandboxed helper processes: the browser starts its
// own executable again in a helper role (GPU, media codecs) that confines
// itself and then serves the browser over a socket and shared memory.
//
// Pure Go: raw syscalls and hand-assembled BPF, no cgo, no os/exec; on
// macOS the Seatbelt call goes through platform/darwin/seatbelt (purego).
// Linux, macOS and Windows; elsewhere (and with the nogpu build tag)
// Spawn and the sandbox report ErrUnsupported and Role is always "".
//
// # Process model (Linux)
//
// The browser calls Spawn: os.StartProcess("/proc/self/exe") from one
// long-lived locked thread (the helper's parent-death signal follows the
// forking thread), a fixed argument vector (Marker, then key=value flags
// only), an empty environment, an explicit descriptor list (fd 3: an
// AF_UNIX SOCK_SEQPACKET socket, fd 4: a memfd sealed against shrinking
// and growing, so that the helper can never make the browser fault),
// Pdeathsig SIGKILL, a new session and, in ModeFull, new user, mount, PID,
// network, IPC and UTS namespaces.
//
// The helper process calls RunIfHelper first (from main, or from an init
// function: it never returns into the caller). It checks the argument
// vector and the descriptor layout (a process started with Marker but the
// wrong descriptors exits at once with status 2: it must never fall
// through into the browser), then:
//
//  1. Stage 1, uid 0 of the new user namespace, one locked thread: runs
//     the role's Policy function (on the host view: device detection),
//     builds a read-only tmpfs root holding /usr, the loader, the
//     policy's files, device nodes and sysfs directories and a fresh
//     /proc (ModeFull), applies Landlock (per-file rules; TCP denied;
//     signals and abstract unix sockets scoped), sets no_new_privs, drops
//     every capability and execs the same executable by file descriptor
//     as stage 2 with only the policy's environment. Landlock,
//     no_new_privs and capabilities are per thread: the exec from the
//     confined thread is what makes them process-wide.
//  2. Stage 2 runs the role's Main with a Stage2: Main initialises its
//     libraries and devices, calls LockDown (the seccomp filter,
//     synchronised over every thread), sends Ready and serves until the
//     socket closes.
//
// The browser reads the ready message with Process.WaitReady. It is
// ReadyMagic followed by one JSON object: the role's payload with the
// generic fields "pid", "sandbox", "timing" and "err" set by this package.
//
// # Process model (macOS)
//
// Spawn starts the executable the browser was started from (checked to be
// the same file still) with the same argument vector, an empty
// environment, working directory "/", a new session and fd 3: an AF_UNIX
// SOCK_STREAM socket (no SOCK_SEQPACKET on macOS: messages carry a 4-byte
// little-endian length, remote.StreamConn), fd 4: a POSIX shared memory
// object, unlinked at once and sized once (macOS refuses a second
// ftruncate, so the helper can never shrink it and make the browser
// fault). There is one stage: the helper watches the browser with kqueue
// (NOTE_EXIT) and exits when it goes, runs the role's Policy (only Env and
// ReadOnly apply), then Main, which loads and probes its frameworks while
// still unconfined, calls LockDown (sandbox_init with a deny-default
// Seatbelt profile: no file writes, no network, no process creation, no
// Mach services beyond the role's own, reads of /dev/null and the
// policy's ReadOnly paths only), then Ready.
//
// On macOS a role must be dispatched from main (RunIfHelper; test
// binaries: TestMain), never from an init function: system frameworks
// call back into Go from their own threads, and the Go runtime holds such
// callbacks until package initialisation is over. Spawn refuses to start a
// helper until the program's main has called IsInvocation.
//
// # Process model (Windows)
//
// Spawn starts os.Executable() with os.StartProcess, suspended and
// without a console, with a primary token derived from the browser's:
// every privilege but SeChangeNotifyPrivilege deleted (an AppContainer
// needs it to traverse to System32), every group but Everyone, Users,
// Interactive, Authenticated Users and the logon SID deny-only,
// restricting SIDs Users, Everyone and the logon SID (objects that grant
// only the user, such as the profile and HKCU, are out of reach), low
// integrity and, in ModeFull, an AppContainer (lowbox) package SID
// without capabilities (no network, loopback included; only objects
// granted to ALL APPLICATION PACKAGES). The browser assigns the process
// to a fresh job object (kill on job close, so the helper dies with the
// browser; one active process, so no children; die on unhandled
// exception; a memory ceiling; every UI restriction) and only then
// resumes it. The environment holds only SystemRoot and
// BROWSER_HELPER_HANDLES, which names the three inherited handles: the
// read end of a pipe from the browser, the write end of a pipe to it
// (messages, the ready message included, framed with a 4-byte
// little-endian length like remote.StreamConn) and a pagefile-backed
// section committed at creation (map read/write and query rights only).
// The helper checks the arguments and handles (two pipes, a section of
// the announced size; else exit status 2), then its job and token, before
// the role runs; DLLs load from System32 only. There is one stage: the
// Policy function runs only for its error. The helper has no access to
// the window station and desktop (user32 and gdi32 cannot initialise)
// unless SpawnOptions.Desktop grants it read and create-window access
// (D3D11). Stage2.LockDown turns on process mitigations (no extension
// points, image loads only from local non-low-integrity files with
// System32 first, no non-system fonts) plus the role's steps: untrusted
// integrity, no win32k system calls, no dynamic code, Microsoft-signed
// images only, strict handle checks.
package helper

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// Marker is os.Args[1] of every helper process.
const Marker = "--ombrine-helper"

// Descriptor layout of a helper process (Linux, macOS; Windows names its
// inherited handles in BROWSER_HELPER_HANDLES, see the package doc).
const (
	SockFD = 3 // AF_UNIX socket to the browser: SOCK_SEQPACKET (Linux), SOCK_STREAM with length framing (macOS)
	ShmFD  = 4 // shared memory that cannot be resized: sealed memfd (Linux), POSIX shm sized once (macOS)
)

// Hostname is the fixed UTS hostname inside the helper's namespace.
const Hostname = "localhost"

// MaxShm bounds the shared memory of one helper.
const MaxShm = 1 << 30

// ErrUnsupported is returned where helpers cannot run (not Linux, macOS
// or Windows, an architecture without a seccomp table, the nogpu build
// tag); on Windows also when the helper token or job cannot be built.
var ErrUnsupported = errors.New("helper: not supported on this system")

// Mode selects how much of the sandbox is applied.
type Mode int

const (
	// ModeFull: namespaces with a minimal root, plus Landlock,
	// no_new_privs, no capabilities and seccomp. The default. On macOS
	// the only mode: the Seatbelt profile. On Windows: the AppContainer
	// token and the job (see the package doc).
	ModeFull Mode = iota
	// ModeLandlockOnly: no namespaces (unprivileged user namespaces
	// unavailable); Landlock with per-file rules, no_new_privs, no
	// capabilities and seccomp. Host PIDs and the listed /proc and /sys
	// files stay readable. Only used when a setting allows it. On
	// Windows: the reduced mode, the restricted low-integrity token and
	// the job without AppContainer (the network stays reachable).
	ModeLandlockOnly
)

func (m Mode) String() string {
	switch m {
	case ModeFull:
		return "full"
	case ModeLandlockOnly:
		return "landlock"
	}
	return "invalid"
}

// ParseMode is the inverse of Mode.String.
func ParseMode(s string) (Mode, bool) {
	switch s {
	case "full":
		return ModeFull, true
	case "landlock":
		return ModeLandlockOnly, true
	}
	return 0, false
}

// MinLandlockABI is the Landlock ABI each mode needs: ModeLandlockOnly
// needs ABI 4 so that Landlock denies TCP too (seccomp denies socket
// creation only from LockDown on).
func MinLandlockABI(m Mode) int {
	if m == ModeLandlockOnly {
		return 4
	}
	return 1
}

// Flags is the parsed argument vector after Marker.
type Flags struct {
	Role  string // registered role name
	Stage int    // 1 or 2
	Mode  Mode
	Shm   int64  // size of the shared memfd
	T0    int64  // CLOCK_MONOTONIC ns at spawn (timing only)
	Arg   string // role-specific argument (validated by the role)

	// Test-only flags, accepted only with Test.
	Test       bool
	Trap       bool   // seccomp traps (SIGSYS) instead of EPERM (Linux)
	Forbid     string // LockDown then makes this forbidden call (exec, unshare, ptrace): the helper must die (Linux)
	Home       string // escape probes: the user's home directory (an absolute slash path; Windows: "/C:/...")
	BrowserPID int    // escape probes: the browser's PID
}

var errFlags = errors.New("helper: bad helper arguments")

// maxArgs and maxArgLen bound the argument vector.
const (
	maxArgs   = 16
	maxArgLen = 512
)

func validRole(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for _, c := range s {
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// validArg accepts the role argument's restricted alphabet.
func validArg(s string) bool {
	if len(s) > 256 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("=,._:/-", c)) {
			return false
		}
	}
	return true
}

// ParseFlags parses the arguments after Marker: known key=value pairs,
// each at most once; role, stage, mode and shm are required.
func ParseFlags(args []string) (Flags, error) {
	var f Flags
	if len(args) > maxArgs {
		return f, errFlags
	}
	seen := map[string]bool{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || seen[k] || len(a) > maxArgLen {
			return f, errFlags
		}
		seen[k] = true
		bad := false
		switch k {
		case "role":
			f.Role, bad = v, !validRole(v)
		case "stage":
			f.Stage = map[string]int{"1": 1, "2": 2}[v]
			bad = f.Stage == 0
		case "mode":
			f.Mode, ok = ParseMode(v)
			bad = !ok
		case "shm":
			n, err := strconv.ParseInt(v, 10, 64)
			f.Shm, bad = n, err != nil || n <= 0 || n > MaxShm || n%4096 != 0
		case "t0":
			n, err := strconv.ParseInt(v, 10, 64)
			f.T0, bad = n, err != nil
		case "arg":
			f.Arg, bad = v, !validArg(v)
		case "test", "trap":
			bad = v != "1"
			if k == "test" {
				f.Test = true
			} else {
				f.Trap = true
			}
		case "forbid":
			f.Forbid, bad = v, v != "exec" && v != "unshare" && v != "ptrace"
		case "home":
			f.Home, bad = v, !strings.HasPrefix(v, "/")
		case "bpid":
			n, err := strconv.Atoi(v)
			f.BrowserPID, bad = n, err != nil || n <= 0
		default:
			bad = true
		}
		if bad {
			return Flags{}, errFlags
		}
	}
	if !seen["role"] || !seen["stage"] || !seen["mode"] || !seen["shm"] {
		return Flags{}, errFlags
	}
	if !f.Test && (f.Trap || f.Forbid != "" || f.Home != "" || f.BrowserPID != 0) {
		return Flags{}, errFlags
	}
	return f, nil
}

// Args renders f as the argument vector after Marker.
func (f Flags) Args() []string {
	a := []string{"role=" + f.Role, "stage=" + strconv.Itoa(f.Stage), "mode=" + f.Mode.String(),
		"shm=" + strconv.FormatInt(f.Shm, 10)}
	if f.T0 != 0 {
		a = append(a, "t0="+strconv.FormatInt(f.T0, 10))
	}
	if f.Arg != "" {
		a = append(a, "arg="+f.Arg)
	}
	if f.Test {
		a = append(a, "test=1")
		if f.Trap {
			a = append(a, "trap=1")
		}
		if f.Forbid != "" {
			a = append(a, "forbid="+f.Forbid)
		}
		if f.Home != "" {
			a = append(a, "home="+f.Home)
		}
		if f.BrowserPID != 0 {
			a = append(a, "bpid="+strconv.Itoa(f.BrowserPID))
		}
	}
	return a
}

// Policy is what a role's helper may reach. Paths are absolute host paths.
// Always available besides: /usr and the loader's library directories
// (read, execute), /etc/ld.so.cache, /dev/{null,zero,urandom}, and /proc
// (all of a fresh procfs in ModeFull; the helper's own entry and a few
// global files in ModeLandlockOnly).
//
// macOS: the list above does not apply (only /dev/null is always
// available); Env and ReadOnly (Seatbelt file-read rules, one per path)
// apply, DevNodes, ListDirs, SysDirs and Seccomp are ignored. The Seatbelt
// profile is deny-default; a role adds its own rules (Mach services)
// through Stage2.LockDown.
//
// Windows: every field is ignored (the token and job are fixed); only the
// Policy function's error is used.
type Policy struct {
	DevNodes []string // character devices, read/write/ioctl, one Landlock rule each (never /dev/dri/card*)
	ReadOnly []string // extra files or directories, read-only (e.g. /etc/glvnd)
	ListDirs []string // directories that may be listed, not entered (e.g. /dev/dri for libdrm's enumeration)
	SysDirs  []string // sysfs directories, read-only
	Env      []string // the whole stage-2 environment besides this package's own variables (KEY=VALUE)
	Seccomp  []string // syscall names allowed in addition to the base allowlist
}

// RoleSpec describes a helper role.
type RoleSpec struct {
	// Policy runs in stage 1, before any confinement, on the host's view
	// of the system (device detection). An error aborts the start-up and
	// is reported to the browser.
	Policy func(f *Flags) (*Policy, error)
	// Main runs in stage 2. It must call LockDown before serving, then
	// Ready. Returning exits the process with status 0.
	Main func(s *Stage2)
}

var (
	regMu    sync.Mutex
	registry = map[string]RoleSpec{}
)

// Register adds a role (from an init function). It panics on an invalid
// or duplicate name: a programming error.
func Register(role string, r RoleSpec) {
	if !validRole(role) || r.Policy == nil || r.Main == nil {
		panic("helper: bad role registration " + strconv.Quote(role))
	}
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := registry[role]; dup {
		panic("helper: duplicate role " + role)
	}
	registry[role] = r
}

func lookup(role string) (RoleSpec, bool) {
	regMu.Lock()
	defer regMu.Unlock()
	r, ok := registry[role]
	return r, ok
}

// ---------------------------------------------------------------------------
// Ready message.

// ReadyMagic starts the ready message ("REDY").
const ReadyMagic = 0x52454459

// MaxReady bounds the ready message.
const MaxReady = 64 << 10

// Ready holds the generic fields of the ready message.
type Ready struct {
	PID     int              `json:"pid"`
	Sandbox string           `json:"sandbox"` // e.g. "userns+mountns+...+landlock6+nnp+nocaps+seccomp"
	Timing  map[string]int64 `json:"timing"`  // ns since the spawn
	Err     string           `json:"err,omitempty"`
}

// encodeReady merges r into payload's JSON object (payload may be nil);
// a payload "timing" object is merged with r.Timing.
func encodeReady(payload any, r Ready) ([]byte, error) {
	obj := map[string]json.RawMessage{}
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &obj); err != nil {
			return nil, fmt.Errorf("helper: ready payload is not a JSON object: %w", err)
		}
		var pt map[string]int64
		if t, ok := obj["timing"]; ok && json.Unmarshal(t, &pt) == nil {
			for k, v := range pt {
				if _, dup := r.Timing[k]; !dup {
					if r.Timing == nil {
						r.Timing = map[string]int64{}
					}
					r.Timing[k] = v
				}
			}
		}
	}
	set := func(k string, v any) {
		b, _ := json.Marshal(v)
		obj[k] = b
	}
	set("pid", r.PID)
	set("sandbox", r.Sandbox)
	set("timing", r.Timing)
	if r.Err != "" {
		set("err", r.Err)
	} else {
		delete(obj, "err")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	msg := binary.LittleEndian.AppendUint32(make([]byte, 0, 4+len(b)), ReadyMagic)
	msg = append(msg, b...)
	if len(msg) > MaxReady {
		return nil, errors.New("helper: ready message too large")
	}
	return msg, nil
}

// decodeReady parses a ready message into the generic fields and payload
// (if not nil).
func decodeReady(msg []byte, payload any) (Ready, error) {
	var r Ready
	if len(msg) < 4 || len(msg) > MaxReady || binary.LittleEndian.Uint32(msg) != ReadyMagic {
		return r, errors.New("helper: malformed ready message")
	}
	if err := json.Unmarshal(msg[4:], &r); err != nil {
		return r, fmt.Errorf("helper: malformed ready message: %w", err)
	}
	if payload != nil && r.Err == "" {
		if err := json.Unmarshal(msg[4:], payload); err != nil {
			return r, fmt.Errorf("helper: malformed ready payload: %w", err)
		}
	}
	return r, nil
}
