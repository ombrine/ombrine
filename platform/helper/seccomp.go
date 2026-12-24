package helper

import (
	"errors"
	"fmt"
)

// Insn is one classic BPF instruction (struct sock_filter).
type Insn struct {
	Code   uint16
	Jt, Jf uint8
	K      uint32
}

// Classic BPF opcodes used by the filter.
const (
	bpfLdAbsW = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJeqK   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfJgeK   = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	bpfAndK   = 0x54 // BPF_ALU | BPF_AND | BPF_K
	bpfRetK   = 0x06 // BPF_RET | BPF_K
)

// Seccomp return actions.
const (
	RetKillProcess = 0x80000000
	RetTrap        = 0x00030000
	RetErrno       = 0x00050000
	RetAllow       = 0x7fff0000
)

// Offsets in struct seccomp_data (little-endian: the low word of an
// argument comes first).
const (
	offNr    = 0
	offArch  = 4
	offArg0  = 16
	offArg0H = 20
)

// Errno values used by the filter (identical on every Linux arch we support).
const (
	errEPERM  = 1
	errEACCES = 13
	errENOSYS = 38
)

// Clone flags.
const (
	cloneVM        = 0x00000100
	cloneSighand   = 0x00000800
	clonePidfd     = 0x00001000
	clonePtrace    = 0x00002000
	cloneVfork     = 0x00004000
	cloneParent    = 0x00008000
	cloneThread    = 0x00010000
	cloneNewNS     = 0x00020000
	cloneUntraced  = 0x00800000
	cloneNewCgroup = 0x02000000
	cloneNewUTS    = 0x04000000
	cloneNewIPC    = 0x08000000
	cloneNewUser   = 0x10000000
	cloneNewPID    = 0x20000000
	cloneNewNet    = 0x40000000

	cloneRequired = cloneVM | cloneSighand | cloneThread
	cloneDenied   = clonePidfd | clonePtrace | cloneVfork | cloneParent | cloneNewNS | cloneUntraced |
		cloneNewCgroup | cloneNewUTS | cloneNewIPC | cloneNewUser | cloneNewPID | cloneNewNet
)

// Arch is a seccomp architecture.
type Arch struct {
	Name  string // GOARCH
	Audit uint32 // AUDIT_ARCH_*
	X32   bool   // reject syscall numbers with the x32 bit (amd64)
	nums  map[string]uint32
}

var (
	archAMD64 = &Arch{Name: "amd64", Audit: 0xC000003E, X32: true, nums: sysAMD64}
	archARM64 = &Arch{Name: "arm64", Audit: 0xC00000B7, nums: sysARM64}
)

// ArchFor returns the seccomp description of goarch, or nil when the
// filter does not support it (helpers are then unavailable).
func ArchFor(goarch string) *Arch {
	switch goarch {
	case "amd64":
		return archAMD64
	case "arm64":
		return archARM64
	}
	return nil
}

// Nr returns the number of syscall name on a, if a has it.
func (a *Arch) Nr(name string) (uint32, bool) {
	n, ok := a.nums[name]
	return n, ok
}

// SeccompOptions tune the filter.
type SeccompOptions struct {
	// Trap makes unknown syscalls raise SIGSYS instead of failing with
	// EPERM (allowlist discovery and tests only).
	Trap bool
	// PID is the helper's own process ID: kill and tgkill are allowed only
	// towards it (the Go runtime signals its own threads); 0 denies both.
	PID int
	// Extra are syscall names allowed besides the base allowlist (a
	// role's needs). Names in the kill or EACCES lists and the specially
	// handled calls are rejected, and so are names missing from the
	// syscall tables in sysnum.go (extend its generator's list).
	Extra []string
}

// The policy. Order matters for speed only: the filter is a linear chain
// and the hottest calls come first.
var (
	// seccompAllow: what the Go runtime, glibc, glvnd and the drivers
	// (NVIDIA 595, Mesa radeonsi) use after initialisation. ioctl is the
	// drivers' kernel interface and cannot be narrowed generically;
	// openat stays because the drivers reopen device nodes and read
	// /proc and /sys files at run time (paths are confined by the mount
	// namespace and Landlock); mprotect and memfd_create stay because
	// the NVIDIA driver maps JIT code from an executable memfd.
	seccompAllow = []string{
		"futex", "read", "write", "ioctl", "recvmsg", "sendmsg", "recvfrom", "sendto",
		"clock_gettime", "epoll_pwait", "epoll_pwait2", "epoll_wait", "nanosleep", "clock_nanosleep", "sched_yield",
		"mmap", "munmap", "madvise", "mprotect", "mremap", "brk",
		"rt_sigreturn", "rt_sigprocmask", "rt_sigaction", "sigaltstack", "rt_sigtimedwait",
		"getpid", "gettid", "getppid", "getuid", "geteuid", "getgid", "getegid", "getresuid", "getresgid",
		"openat", "open", "close", "close_range", "newfstatat", "fstat", "stat", "lstat", "statx", "fstatfs", "statfs",
		"lseek", "fcntl", "dup", "dup2", "dup3", "getdents64", "getdents", "readlinkat", "readlink",
		"faccessat", "faccessat2", "access", "getcwd",
		"readv", "writev", "pread64", "pwrite64", "ppoll", "poll", "pselect6", "select",
		"epoll_ctl", "epoll_create1", "epoll_create", "eventfd2", "eventfd", "pipe2", "pipe",
		"clock_getres", "gettimeofday", "time",
		"sched_getaffinity", "sched_getparam", "sched_getscheduler", "getpriority",
		"set_robust_list", "set_tid_address", "rseq", "arch_prctl", "restart_syscall",
		"exit", "exit_group", "getrandom", "memfd_create", "ftruncate", "fallocate", "fadvise64",
		"msync", "mincore", "membarrier", "fsync", "fdatasync", "futex_waitv",
		"getrlimit", "getrusage", "uname", "sysinfo",
	}
	// seccompKill: calls whose use means compromise: the process dies.
	seccompKill = []string{
		"execve", "execveat", "fork", "vfork", "ptrace", "process_vm_readv", "process_vm_writev",
		"mount", "umount2", "pivot_root", "chroot", "unshare", "setns", "open_tree", "move_mount",
		"fsopen", "fsconfig", "fsmount", "fspick", "mount_setattr",
		"bpf", "perf_event_open", "userfaultfd", "io_uring_setup", "io_uring_enter", "io_uring_register",
		"keyctl", "add_key", "request_key", "pidfd_getfd", "pidfd_open", "pidfd_send_signal",
		"process_madvise", "process_mrelease", "kcmp", "name_to_handle_at", "open_by_handle_at",
		"landlock_create_ruleset", "landlock_add_rule", "landlock_restrict_self", "seccomp",
		"kexec_load", "kexec_file_load", "reboot", "init_module", "finit_module", "delete_module",
		"swapon", "swapoff", "acct", "quotactl", "quotactl_fd", "settimeofday", "clock_settime",
		"adjtimex", "clock_adjtime", "sethostname", "setdomainname", "syslog", "uselib", "iopl", "ioperm",
		"modify_ldt", "lookup_dcookie", "vhangup",
	}
	// seccompEACCES: no new sockets or connections after initialisation
	// (X11, D-Bus, Wayland, network); EACCES so callers fail cleanly.
	seccompEACCES = []string{"socket", "socketpair", "connect", "bind", "listen", "accept", "accept4"}
	// prctlAllowed: PR_GET_PDEATHSIG, PR_GET_DUMPABLE,
	// PR_SET_NAME, PR_GET_NAME, PR_GET_SECCOMP, PR_CAPBSET_READ,
	// PR_SET_TIMERSLACK, PR_GET_TIMERSLACK, PR_GET_NO_NEW_PRIVS, PR_SET_VMA.
	// PR_SET_PDEATHSIG is excluded: it is set before LockDown and must not
	// be cleared by a compromised helper.
	prctlAllowed = []uint32{2, 3, 15, 16, 21, 23, 29, 30, 39, 0x53564d41}
)

func stmt(code uint16, k uint32) Insn              { return Insn{Code: code, K: k} }
func jmp(code uint16, k uint32, jt, jf uint8) Insn { return Insn{Code: code, Jt: jt, Jf: jf, K: k} }
func ret(k uint32) Insn                            { return stmt(bpfRetK, k) }
func errno(e uint32) uint32                        { return RetErrno | e&0xFFFF }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// maxInsns is BPF_MAXINSNS.
const maxInsns = 4096

// BuildSeccomp assembles the helper's filter for a:
//
//   - a foreign architecture (and, on amd64, the x32 ABI): kill;
//   - clone: only threads (CLONE_VM|CLONE_SIGHAND|CLONE_THREAD, no
//     namespace, ptrace, vfork, parent or pidfd flags), else EPERM;
//   - clone3: ENOSYS, so glibc falls back to clone (its flags live in
//     memory, which seccomp cannot inspect);
//   - kill and tgkill: only to the helper itself (o.PID), else EPERM;
//     tkill: EPERM;
//   - prctl: a few harmless options, else EPERM;
//   - new sockets and connections: EACCES;
//   - the kill list: the process is killed (SIGSYS);
//   - the allowlist: allowed;
//   - anything else: EPERM (or SIGSYS with o.Trap).
func BuildSeccomp(a *Arch, o SeccompOptions) ([]Insn, error) {
	if a == nil {
		return nil, ErrUnsupported
	}
	nr := func(name string) (uint32, bool) { return a.Nr(name) }
	p := []Insn{
		stmt(bpfLdAbsW, offArch),
		jmp(bpfJeqK, a.Audit, 1, 0),
		ret(RetKillProcess),
		stmt(bpfLdAbsW, offNr),
	}
	if a.X32 {
		p = append(p, jmp(bpfJgeK, 0x40000000, 0, 1), ret(RetKillProcess))
	}
	// rule appends "if nr == n { block }"; block must end in returns.
	rule := func(name string, block ...Insn) error {
		n, ok := nr(name)
		if !ok {
			return nil
		}
		if len(block) > 255 {
			return errors.New("helper: seccomp block too long")
		}
		p = append(p, jmp(bpfJeqK, n, 0, uint8(len(block))))
		p = append(p, block...)
		return nil
	}
	seen := map[string]bool{}
	var err error
	add := func(name string, block ...Insn) {
		if seen[name] || err != nil {
			return
		}
		seen[name] = true
		err = rule(name, block...)
	}

	add("clone",
		stmt(bpfLdAbsW, offArg0),
		stmt(bpfAndK, cloneRequired),
		jmp(bpfJeqK, cloneRequired, 1, 0),
		ret(errno(errEPERM)),
		stmt(bpfLdAbsW, offArg0),
		stmt(bpfAndK, cloneDenied),
		jmp(bpfJeqK, 0, 0, 1),
		ret(RetAllow),
		ret(errno(errEPERM)))
	add("clone3", ret(errno(errENOSYS)))
	self := func() []Insn {
		if o.PID <= 0 {
			return []Insn{ret(errno(errEPERM))}
		}
		return []Insn{
			stmt(bpfLdAbsW, offArg0),
			jmp(bpfJeqK, uint32(o.PID), 0, 3),
			stmt(bpfLdAbsW, offArg0H),
			jmp(bpfJeqK, 0, 0, 1),
			ret(RetAllow),
			ret(errno(errEPERM)),
		}
	}
	add("kill", self()...)
	add("tgkill", self()...)
	add("tkill", ret(errno(errEPERM)))
	// prlimit64 and sched_setaffinity take a pid in arg0 (0 means self).
	// Restrict them to self so a compromised helper in ModeLandlockOnly
	// cannot alter limits or affinity of the browser or other processes.
	selfOrZero := func() []Insn {
		if o.PID <= 0 {
			return []Insn{
				stmt(bpfLdAbsW, offArg0),
				jmp(bpfJeqK, 0, 0, 3),
				stmt(bpfLdAbsW, offArg0H),
				jmp(bpfJeqK, 0, 0, 1),
				ret(RetAllow),
				ret(errno(errEPERM)),
			}
		}
		return []Insn{
			stmt(bpfLdAbsW, offArg0H),
			jmp(bpfJeqK, 0, 0, 4),
			stmt(bpfLdAbsW, offArg0),
			jmp(bpfJeqK, 0, 1, 0),
			jmp(bpfJeqK, uint32(o.PID), 0, 1),
			ret(RetAllow),
			ret(errno(errEPERM)),
		}
	}
	add("prlimit64", selfOrZero()...)
	add("sched_setaffinity", selfOrZero()...)
	pr := []Insn{stmt(bpfLdAbsW, offArg0)}
	for _, opt := range prctlAllowed {
		pr = append(pr, jmp(bpfJeqK, opt, 0, 1), ret(RetAllow))
	}
	pr = append(pr, ret(errno(errEPERM)))
	add("prctl", pr...)
	for _, s := range seccompEACCES {
		add(s, ret(errno(errEACCES)))
	}
	for _, s := range seccompKill {
		add(s, ret(RetKillProcess))
	}
	for _, s := range seccompAllow {
		add(s, ret(RetAllow))
	}
	for _, s := range o.Extra {
		if seen[s] {
			if !contains(seccompAllow, s) {
				return nil, fmt.Errorf("helper: seccomp extra %q is denied by the base policy", s)
			}
			continue
		}
		_, ok1 := archAMD64.nums[s]
		_, ok2 := archARM64.nums[s]
		if !ok1 && !ok2 {
			return nil, fmt.Errorf("helper: unknown syscall %q", s)
		}
		add(s, ret(RetAllow))
	}
	if err != nil {
		return nil, err
	}
	if o.Trap {
		p = append(p, ret(RetTrap))
	} else {
		p = append(p, ret(errno(errEPERM)))
	}
	if len(p) > maxInsns {
		return nil, fmt.Errorf("helper: seccomp program too long (%d)", len(p))
	}
	return p, nil
}
