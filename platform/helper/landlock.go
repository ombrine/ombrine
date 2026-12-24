package helper

import (
	"encoding/binary"
	"path/filepath"
)

// Landlock access rights (include/uapi/linux/landlock.h).
const (
	llExecute    = 1 << 0
	llWriteFile  = 1 << 1
	llReadFile   = 1 << 2
	llReadDir    = 1 << 3
	llRemoveDir  = 1 << 4
	llRemoveFile = 1 << 5
	llMakeChar   = 1 << 6
	llMakeDir    = 1 << 7
	llMakeReg    = 1 << 8
	llMakeSock   = 1 << 9
	llMakeFifo   = 1 << 10
	llMakeBlock  = 1 << 11
	llMakeSym    = 1 << 12
	llRefer      = 1 << 13 // ABI 2
	llTruncate   = 1 << 14 // ABI 3
	llIoctlDev   = 1 << 15 // ABI 5

	llNetBindTCP    = 1 << 0 // ABI 4
	llNetConnectTCP = 1 << 1

	llScopeAbstractUnix = 1 << 0 // ABI 6
	llScopeSignal       = 1 << 1

	// Rights that apply to files (not only directories).
	llFileRights = llExecute | llWriteFile | llReadFile | llTruncate | llIoctlDev

	llRuleTypePathBeneath = 1
)

// maxKnownABI is the newest Landlock ABI whose rights this file knows.
const maxKnownABI = 6

// handledFS returns the filesystem rights handled (denied unless a rule
// grants them) at a Landlock ABI: every right the ABI knows.
func handledFS(abi int) uint64 {
	if abi < 1 {
		return 0
	}
	fs := uint64(llMakeSym<<1 - 1) // ABI 1: bits 0..12
	if abi >= 2 {
		fs |= llRefer
	}
	if abi >= 3 {
		fs |= llTruncate
	}
	if abi >= 5 {
		fs |= llIoctlDev
	}
	return fs
}

// rulesetAttr encodes struct landlock_ruleset_attr for abi: the handled
// filesystem rights, then (ABI 4) the handled network rights with no rule
// ever granting them (no TCP bind or connect at all), then (ABI 6) the
// scopes (abstract unix sockets and signals limited to the domain). The
// returned length is the struct size the ABI understands.
func rulesetAttr(abi int) []byte {
	if abi > maxKnownABI {
		abi = maxKnownABI
	}
	b := make([]byte, 0, 24)
	b = binary.LittleEndian.AppendUint64(b, handledFS(abi))
	if abi >= 4 {
		b = binary.LittleEndian.AppendUint64(b, llNetBindTCP|llNetConnectTCP)
	}
	if abi >= 6 {
		b = binary.LittleEndian.AppendUint64(b, llScopeAbstractUnix|llScopeSignal)
	}
	return b
}

// pathBeneathAttr encodes the packed struct landlock_path_beneath_attr
// (u64 allowed_access, s32 parent_fd: 12 bytes).
func pathBeneathAttr(access uint64, fd int32) [12]byte {
	var b [12]byte
	binary.LittleEndian.PutUint64(b[0:], access)
	binary.LittleEndian.PutUint32(b[8:], uint32(fd))
	return b
}

// ruleAccess restricts access to what abi handles and, for a
// non-directory, to the rights that apply to files (the kernel rejects
// directory rights on a file rule with EINVAL).
func ruleAccess(access uint64, abi int, dir bool) uint64 {
	access &= handledFS(abi)
	if !dir {
		access &= llFileRights
	}
	return access
}

// landlockRule grants Access beneath Path.
type landlockRule struct {
	Path   string
	Access uint64
}

// landlockRules lists the filesystem rules: read and execute on /usr and
// the library directories outside it (non-merged-/usr systems), read on
// the loader cache, /dev/null, /dev/zero and /dev/urandom, and on /proc:
// everything in ModeFull (a fresh procfs of the helper's own PID
// namespace), only the helper's own entry and a few global files in
// ModeLandlockOnly; then the policy's device nodes (read, write, ioctl:
// one rule per node, never a directory such as /dev/dri, which would
// include the primary KMS node), read-only files, listable directories
// and sysfs directories.
// The helper's own executable is added separately, by descriptor.
func landlockRules(p *Policy, m Mode) []landlockRule {
	const ro = llReadFile | llReadDir
	r := []landlockRule{
		{"/usr", ro | llExecute},
		{"/lib", ro | llExecute},
		{"/lib64", ro | llExecute},
		{"/lib32", ro | llExecute},
		{"/etc/ld.so.cache", llReadFile},
		{"/dev/null", llReadFile | llWriteFile | llTruncate},
		{"/dev/zero", llReadFile},
		{"/dev/urandom", llReadFile},
	}
	if m == ModeFull {
		r = append(r, landlockRule{"/proc", ro})
	} else {
		r = append(r,
			landlockRule{"/proc/self", ro},
			landlockRule{"/proc/stat", llReadFile},
			landlockRule{"/proc/cpuinfo", llReadFile},
			landlockRule{"/proc/meminfo", llReadFile},
			landlockRule{"/sys/kernel/mm/transparent_hugepage", ro})
	}
	if p != nil {
		for _, n := range p.DevNodes {
			r = append(r, landlockRule{filepath.Clean(n), llReadFile | llWriteFile | llIoctlDev})
		}
		for _, f := range p.ReadOnly {
			r = append(r, landlockRule{filepath.Clean(f), ro})
		}
		for _, d := range p.ListDirs {
			r = append(r, landlockRule{filepath.Clean(d), llReadDir})
		}
		for _, s := range p.SysDirs {
			r = append(r, landlockRule{filepath.Clean(s), ro})
		}
	}
	return r
}
