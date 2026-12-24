//go:build linux && !android && !nogpu

package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	oPath = 0x200000 // O_PATH

	prSetPdeathsig    = 1
	prSetDumpable     = 4
	prCapbsetDrop     = 24
	prSetSecurebits   = 28
	prSetNoNewPrivs   = 38
	prCapAmbient      = 47
	prCapAmbientClear = 4

	// SECBIT_NOROOT, _LOCKED, NO_SETUID_FIXUP, _LOCKED, KEEP_CAPS_LOCKED,
	// NO_CAP_AMBIENT_RAISE, _LOCKED.
	secbitsAll = 0x01 | 0x02 | 0x04 | 0x08 | 0x20 | 0x40 | 0x80

	landlockCreateRulesetVersion = 1

	seccompSetModeFilter   = 1
	seccompGetActionAvail  = 2
	seccompFilterFlagTSync = 1

	fGetSeals   = 1034
	fAddSeals   = 1033
	sealSeal    = 0x1
	sealShrink  = 0x2
	sealGrow    = 0x4
	mfdCloexec  = 0x1
	mfdSealing  = 0x2
	mfdNoexec   = 0x8
	atEmptyPath = 0x1000

	soDomain = 39
)

func arch() *Arch { return ArchFor(runtime.GOARCH) }

func sysnr(name string) (uintptr, error) {
	a := arch()
	if a == nil {
		return 0, ErrUnsupported
	}
	n, ok := a.Nr(name)
	if !ok {
		return 0, ErrUnsupported
	}
	return uintptr(n), nil
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

// ---------------------------------------------------------------------------
// Capability checks (used by the browser before it offers GPU WebGL).

// LandlockABI returns the kernel's Landlock ABI version (0: unavailable).
func LandlockABI() int {
	nr, err := sysnr("landlock_create_ruleset")
	if err != nil {
		return 0
	}
	r, _, e := syscall.RawSyscall(nr, 0, 0, landlockCreateRulesetVersion)
	if e != 0 {
		return 0
	}
	return int(r)
}

// SeccompAvailable reports whether seccomp filters with
// SECCOMP_RET_KILL_PROCESS are available on this architecture.
func SeccompAvailable() bool {
	nr, err := sysnr("seccomp")
	if err != nil {
		return false
	}
	action := uint32(RetKillProcess)
	_, _, e := syscall.RawSyscall(nr, seccompGetActionAvail, 0, uintptr(unsafe.Pointer(&action)))
	return e == 0
}

// UsernsAvailable reports whether unprivileged processes may create a
// user namespace in which they can mount (Debian's
// unprivileged_userns_clone, max_user_namespaces, Ubuntu's AppArmor
// restriction). It reads sysctls only; the helper's start-up is the real
// test.
func UsernsAvailable() (bool, string) {
	read := func(p string) (int, bool) {
		b, err := os.ReadFile(p)
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		return n, err == nil
	}
	if _, err := os.Stat("/proc/self/ns/user"); err != nil {
		return false, "kernel without user namespaces"
	}
	if v, ok := read("/proc/sys/kernel/unprivileged_userns_clone"); ok && v == 0 {
		return false, "unprivileged user namespaces disabled (kernel.unprivileged_userns_clone=0)"
	}
	if v, ok := read("/proc/sys/user/max_user_namespaces"); ok && v == 0 {
		return false, "user namespaces disabled (user.max_user_namespaces=0)"
	}
	if v, ok := read("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); ok && v != 0 {
		return false, "unprivileged user namespaces restricted by AppArmor"
	}
	return true, ""
}

// ---------------------------------------------------------------------------
// Process hardening.

// setPdeathsig asks for SIGKILL when the parent (the browser) dies.
func setPdeathsig() error {
	_, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetPdeathsig, uintptr(syscall.SIGKILL), 0)
	return errnoErr(e)
}

// noNewPrivs sets no_new_privs on the calling thread.
func noNewPrivs() error {
	_, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
	if e != 0 {
		return fmt.Errorf("no_new_privs: %w", e)
	}
	return nil
}

// dropCaps empties every capability set of the calling thread: the
// securebits are locked so that a uid-0 exec gains nothing (when the
// thread may set them, i.e. as root of its user namespace), the ambient
// and bounding sets are cleared, then the effective, permitted and
// inheritable sets. In ModeFull, securebits/ambient/bounding errors are
// fatal so stage 2 cannot regain capabilities across exec.
func dropCaps(m Mode) error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetSecurebits, secbitsAll, 0, 0, 0, 0); e != 0 && m == ModeFull {
		return fmt.Errorf("prctl securebits: %w", e)
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClear, 0, 0, 0, 0); e != 0 && m == ModeFull {
		return fmt.Errorf("prctl cap_ambient: %w", e)
	}
	for c := 0; c < 64; c++ {
		_, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapbsetDrop, uintptr(c), 0, 0, 0, 0)
		if e == syscall.EINVAL {
			break
		}
		if e != 0 && m == ModeFull {
			return fmt.Errorf("prctl capbset_drop(%d): %w", c, e)
		}
	}
	type capHdr struct {
		version uint32
		pid     int32
	}
	type capData struct{ eff, perm, inh uint32 }
	hdr := capHdr{version: 0x20080522} // _LINUX_CAPABILITY_VERSION_3
	var data [2]capData
	if _, _, e := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return fmt.Errorf("capset: %w", e)
	}
	return checkNoCaps()
}

// checkNoCaps verifies that all effective, permitted and inheritable
// capability sets are empty.
func checkNoCaps() error {
	type capHdr struct {
		version uint32
		pid     int32
	}
	type capData struct{ eff, perm, inh uint32 }
	hdr := capHdr{version: 0x20080522}
	var data [2]capData
	if _, _, e := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return fmt.Errorf("capget: %w", e)
	}
	if data != [2]capData{} {
		return errors.New("capabilities still present after capset")
	}
	return nil
}

// setNonDumpable disables core dumps and non-privileged ptrace attachment.
func setNonDumpable() {
	syscall.RawSyscall6(syscall.SYS_PRCTL, prSetDumpable, 0, 0, 0, 0, 0)
}

// closeExtraFDs closes any unexpected inherited descriptors above ShmFD.
func closeExtraFDs(first int) {
	if nr, err := sysnr("close_range"); err == nil {
		if _, _, e := syscall.RawSyscall(nr, uintptr(first), ^uintptr(0), 0); e == 0 {
			return
		}
	}
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd >= first {
			syscall.Close(fd)
		}
	}
}

// ---------------------------------------------------------------------------
// Landlock.

// applyLandlock restricts the calling thread (and every image it execs)
// to landlockRules(p, m) plus read and execute on the file exeFD (the
// helper's own executable, opened O_PATH, so that stage 1 can exec stage
// 2). It denies TCP (ABI 4) and scopes abstract unix sockets and signals
// to the domain (ABI 6). no_new_privs must be set first. It returns the
// ABI used.
func applyLandlock(p *Policy, exeFD int, m Mode) (int, error) {
	abi := LandlockABI()
	if abi < MinLandlockABI(m) {
		return abi, fmt.Errorf("landlock ABI %d, need %d", abi, MinLandlockABI(m))
	}
	nrCreate, err := sysnr("landlock_create_ruleset")
	if err != nil {
		return abi, err
	}
	nrAdd, _ := sysnr("landlock_add_rule")
	nrRestrict, _ := sysnr("landlock_restrict_self")
	attr := rulesetAttr(abi)
	rfd, _, e := syscall.RawSyscall(nrCreate, uintptr(unsafe.Pointer(&attr[0])), uintptr(len(attr)), 0)
	if e != 0 {
		return abi, fmt.Errorf("landlock_create_ruleset: %w", e)
	}
	defer syscall.Close(int(rfd))
	add := func(fd int, access uint64) error {
		b := pathBeneathAttr(access, int32(fd))
		_, _, e := syscall.RawSyscall6(nrAdd, rfd, llRuleTypePathBeneath, uintptr(unsafe.Pointer(&b[0])), 0, 0, 0)
		return errnoErr(e)
	}
	for _, r := range landlockRules(p, m) {
		fd, err := syscall.Open(r.Path, oPath|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue // absent on this system
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			syscall.Close(fd)
			return abi, fmt.Errorf("landlock rule %s: %w", r.Path, err)
		}
		access := ruleAccess(r.Access, abi, st.Mode&syscall.S_IFMT == syscall.S_IFDIR)
		if access != 0 {
			err = add(fd, access)
		}
		syscall.Close(fd)
		if err != nil {
			return abi, fmt.Errorf("landlock rule %s: %w", r.Path, err)
		}
	}
	if exeFD >= 0 {
		if err := add(exeFD, ruleAccess(llExecute|llReadFile, abi, false)); err != nil {
			return abi, fmt.Errorf("landlock rule for the executable: %w", err)
		}
	}
	if _, _, e := syscall.RawSyscall(nrRestrict, rfd, 0, 0); e != 0 {
		return abi, fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return abi, nil
}

// ---------------------------------------------------------------------------
// seccomp.

// installSeccomp installs BuildSeccomp's filter on every thread of the
// process (SECCOMP_FILTER_FLAG_TSYNC) after setting no_new_privs.
func installSeccomp(o SeccompOptions) error {
	a := arch()
	prog, err := BuildSeccomp(a, o)
	if err != nil {
		return err
	}
	nr, err := sysnr("seccomp")
	if err != nil {
		return err
	}
	if err := noNewPrivs(); err != nil {
		return err
	}
	fprog := struct {
		n uint16
		_ [6]byte
		f *Insn
	}{n: uint16(len(prog)), f: &prog[0]}
	r, _, e := syscall.RawSyscall(nr, seccompSetModeFilter, seccompFilterFlagTSync, uintptr(unsafe.Pointer(&fprog)))
	runtime.KeepAlive(prog)
	if e != 0 {
		return fmt.Errorf("seccomp: %w", e)
	}
	if r != 0 {
		return fmt.Errorf("seccomp: thread %d could not be synchronised", r)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Exec and file descriptors.

// openSelfExe opens the running executable O_PATH (before the root
// changes: the descriptor keeps it reachable).
func openSelfExe() (int, error) {
	return syscall.Open("/proc/self/exe", oPath|syscall.O_CLOEXEC, 0)
}

// execveat replaces the process image with the file fd (AT_EMPTY_PATH).
// It returns only on failure.
func execveat(fd int, argv, env []string) error {
	nr, err := sysnr("execveat")
	if err != nil {
		return err
	}
	av, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return err
	}
	ev, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return err
	}
	empty := []byte{0}
	_, _, e := syscall.RawSyscall6(nr, uintptr(fd), uintptr(unsafe.Pointer(&empty[0])),
		uintptr(unsafe.Pointer(&av[0])), uintptr(unsafe.Pointer(&ev[0])), atEmptyPath, 0)
	return fmt.Errorf("execveat: %w", e)
}

// isSeqpacketUnix reports whether fd is an AF_UNIX SOCK_SEQPACKET socket.
func isSeqpacketUnix(fd int) bool {
	t, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || t != syscall.SOCK_SEQPACKET {
		return false
	}
	d, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soDomain)
	return err == nil && d == syscall.AF_UNIX
}

// memfdSize returns the size of fd if it is a memfd sealed against
// shrinking and growing (the browser seals the shared memory so that the
// helper cannot truncate it under the browser: SIGBUS).
func memfdSize(fd int) (int64, bool) {
	r, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), fGetSeals, 0)
	if e != 0 || r&(sealShrink|sealGrow) != sealShrink|sealGrow {
		return 0, false
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return 0, false
	}
	return st.Size, true
}

// newSealedMemfd creates a close-on-exec, non-executable memfd of size
// bytes, sealed against shrinking, growing and further sealing.
func newSealedMemfd(name string, size int64) (*os.File, error) {
	nr, err := sysnr("memfd_create")
	if err != nil {
		return nil, err
	}
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return nil, err
	}
	fd, _, e := syscall.RawSyscall(nr, uintptr(unsafe.Pointer(p)), mfdCloexec|mfdSealing|mfdNoexec, 0)
	if e == syscall.EINVAL {
		// Kernels before 6.3 do not know MFD_NOEXEC_SEAL.
		fd, _, e = syscall.RawSyscall(nr, uintptr(unsafe.Pointer(p)), mfdCloexec|mfdSealing, 0)
	}
	if e != 0 {
		return nil, fmt.Errorf("memfd_create: %w", e)
	}
	f := os.NewFile(fd, name)
	if err := syscall.Ftruncate(int(fd), size); err != nil {
		f.Close()
		return nil, fmt.Errorf("memfd ftruncate: %w", err)
	}
	if _, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, fd, fAddSeals, sealShrink|sealGrow|sealSeal); e != 0 {
		f.Close()
		return nil, fmt.Errorf("memfd seals: %w", e)
	}
	return f, nil
}

// ---------------------------------------------------------------------------
// Minimal root (ModeFull, stage 1).

// buildRoot runs as uid 0 of a fresh user and mount namespace (and inside
// fresh PID and UTS namespaces). It builds a read-only tmpfs root that
// holds /usr (read-only, nosuid, nodev), the library symlinks or
// directories outside /usr, /etc/ld.so.cache, the
// policy's read-only files, its device nodes and /dev/{null,zero,urandom},
// a fresh /proc, and its sysfs directories (read-only), pivots into it,
// detaches the old root and sets the fixed hostname.
func buildRoot(p *Policy) error {
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}
	root := "/tmp"
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		root = "/mnt"
	}
	if err := syscall.Mount("tmpfs", root, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "size=1m,nr_inodes=4096,mode=0755"); err != nil {
		return fmt.Errorf("tmpfs root: %w", err)
	}
	in := func(p string) string { return filepath.Join(root, p) }
	mkdir := func(p string) error { return os.MkdirAll(in(p), 0o755) }
	touch := func(p string) error {
		if err := mkdir(filepath.Dir(p)); err != nil {
			return err
		}
		f, err := os.OpenFile(in(p), os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		return f.Close()
	}
	// bind mounts src at the same path in the new root; absent sources
	// are skipped.
	bind := func(src string, ro bool) error {
		st, err := os.Stat(src)
		if err != nil {
			return nil
		}
		if st.IsDir() {
			err = mkdir(src)
		} else {
			err = touch(src)
		}
		if err != nil {
			return fmt.Errorf("mount point %s: %w", src, err)
		}
		t := in(src)
		if err := syscall.Mount(src, t, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("bind %s: %w", src, err)
		}
		fl := uintptr(syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_NOSUID)
		if ro {
			fl |= syscall.MS_RDONLY
		}
		if st.Mode()&os.ModeCharDevice == 0 {
			fl |= syscall.MS_NODEV
		}
		// Keep the source mount's locked flags: a remount that clears
		// them fails with EPERM inside a user namespace.
		var sf syscall.Statfs_t
		if syscall.Statfs(src, &sf) == nil {
			for _, m := range [][2]uintptr{{1, syscall.MS_RDONLY}, {2, syscall.MS_NOSUID}, {4, syscall.MS_NODEV},
				{8, syscall.MS_NOEXEC}, {1024, syscall.MS_NOATIME}, {2048, syscall.MS_NODIRATIME}, {4096, syscall.MS_RELATIME}} {
				if uintptr(sf.Flags)&m[0] != 0 {
					fl |= m[1]
				}
			}
		}
		if err := syscall.Mount("", t, "", fl, ""); err != nil {
			return fmt.Errorf("remount %s: %w", src, err)
		}
		return nil
	}
	if err := bind("/usr", true); err != nil {
		return err
	}
	for _, l := range []string{"/lib", "/lib64", "/lib32", "/libx32", "/bin", "/sbin"} {
		fi, err := os.Lstat(l)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if dst, err := os.Readlink(l); err == nil {
				if err := os.Symlink(dst, in(l)); err != nil {
					return fmt.Errorf("symlink %s: %w", l, err)
				}
			}
		} else if l != "/bin" && l != "/sbin" {
			if err := bind(l, true); err != nil {
				return err
			}
		}
	}
	ro := []string{"/etc/ld.so.cache"}
	if p != nil {
		ro = append(ro, p.ReadOnly...)
	}
	for _, f := range ro {
		f = filepath.Clean(f)
		if !strings.HasPrefix(f, "/") || f == "/" || strings.HasPrefix(f, "/usr/") || f == "/usr" ||
			strings.HasPrefix(f, "/proc/") || strings.HasPrefix(f, "/dev/") || strings.HasPrefix(f, "/sys/") {
			continue // inside the mounts below, or never bound
		}
		if err := bind(f, true); err != nil {
			return err
		}
	}
	if err := mkdir("/dev"); err != nil {
		return err
	}
	devs := []string{"/dev/null", "/dev/zero", "/dev/urandom"}
	if p != nil {
		devs = append(devs, p.DevNodes...)
	}
	for _, n := range devs {
		n = filepath.Clean(n)
		st, err := os.Stat(n)
		if err != nil || st.Mode()&os.ModeCharDevice == 0 || !strings.HasPrefix(n, "/dev/") ||
			strings.HasPrefix(n, "/dev/dri/card") {
			continue
		}
		if err := bind(n, false); err != nil {
			return err
		}
	}
	if err := mkdir("/proc"); err != nil {
		return err
	}
	if err := syscall.Mount("proc", in("/proc"), "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount proc: %w", err)
	}
	if p != nil {
		for _, s := range p.SysDirs {
			if !strings.HasPrefix(filepath.Clean(s), "/sys/") {
				continue
			}
			if err := bind(filepath.Clean(s), true); err != nil {
				return err
			}
		}
	}
	if err := mkdir("/.old"); err != nil {
		return err
	}
	if err := syscall.PivotRoot(root, in("/.old")); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := syscall.Chdir("/"); err != nil {
		return err
	}
	if err := syscall.Unmount("/.old", syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("detach old root: %w", err)
	}
	if err := syscall.Rmdir("/.old"); err != nil {
		return fmt.Errorf("rmdir old root: %w", err)
	}
	if err := syscall.Mount("", "/", "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("read-only root: %w", err)
	}
	if err := syscall.Sethostname([]byte(Hostname)); err != nil {
		return fmt.Errorf("sethostname: %w", err)
	}
	syscall.Setdomainname([]byte("(none)"))
	return nil
}

// ---------------------------------------------------------------------------
// Escape probes (tests).

// RunProbes performs Probes and returns one result word per probe.
func RunProbes(o ProbeOptions) []uint32 {
	res := make([]uint32, 0, len(Probes))
	code := func(err error) uint32 {
		if err == nil {
			return 0
		}
		var e syscall.Errno
		if errors.As(err, &e) {
			return uint32(e)
		}
		return EPERM
	}
	open := func(p string) uint32 {
		fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err == nil {
			syscall.Close(fd)
		}
		return code(err)
	}
	create := func(p string) uint32 {
		fd, err := syscall.Open(p, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
		if err == nil {
			syscall.Close(fd)
			syscall.Unlink(p)
		}
		return code(err)
	}
	sock := func(family int) uint32 {
		fd, err := syscall.Socket(family, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		if family == syscall.AF_NETLINK {
			fd, err = syscall.Socket(family, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, 0)
		}
		if err == nil {
			syscall.Close(fd)
		}
		return code(err)
	}
	home := o.Home
	if home == "" {
		home = "/home"
	}
	res = append(res,
		open(home), open(home+"/.ssh"), open("/etc/passwd"), open("/dev/dri/card0"), open("/sys/class/net"),
		open("/run"), open("/tmp/.X11-unix"), create("/usr/.helper-probe"), create("/.helper-probe"),
		sock(syscall.AF_INET), sock(syscall.AF_UNIX), sock(syscall.AF_NETLINK))
	if o.BrowserPID > 0 {
		res = append(res, code(syscall.Kill(o.BrowserPID, 0)))
	} else {
		res = append(res, ProbeSkipped)
	}
	if o.Seccomp {
		// fork-like clone: if it ever succeeded, the child exits at once.
		r, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if e == 0 && r == 0 {
			syscall.RawSyscall(syscall.SYS_EXIT_GROUP, 0, 0, 0)
		}
		res = append(res, code(errnoErr(e)))
		if nr, err := sysnr("clone3"); err == nil {
			_, _, e = syscall.RawSyscall(nr, 0, 0, 0)
			res = append(res, code(errnoErr(e)))
		} else {
			res = append(res, ENOSYS)
		}
		_, _, e = syscall.RawSyscall6(syscall.SYS_PRCTL, prSetDumpable, 1, 0, 0, 0, 0)
		res = append(res, code(errnoErr(e)))
		_, _, e = syscall.RawSyscall(syscall.SYS_SETRESUID, 0, 0, 0)
		res = append(res, code(errnoErr(e)))
	} else {
		res = append(res, ProbeSkipped, ProbeSkipped, ProbeSkipped, ProbeSkipped)
	}
	return res
}

// forbiddenCall performs a call the filter answers by killing the process
// (tests: "exec" or "unshare"). It returns only if the call was not fatal.
func forbiddenCall(which string) error {
	switch which {
	case "exec":
		return syscall.Exec("/usr/bin/true", []string{"true"}, nil)
	case "unshare":
		_, _, e := syscall.RawSyscall(syscall.SYS_UNSHARE, syscall.CLONE_NEWUSER, 0, 0)
		return errnoErr(e)
	case "ptrace":
		_, _, e := syscall.RawSyscall6(syscall.SYS_PTRACE, syscall.PTRACE_TRACEME, 0, 0, 0, 0, 0)
		return errnoErr(e)
	}
	return fmt.Errorf("unknown forbidden call %q", which)
}
