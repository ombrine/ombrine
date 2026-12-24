package helper

import (
	"bufio"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// evalBPF runs a classic BPF seccomp program on seccomp_data (nr, arch,
// args). It supports the instructions BuildSeccomp emits and fails the
// test on anything else, on out-of-range jumps and on falling off the end.
func evalBPF(t *testing.T, p []Insn, nr, arch uint32, args ...uint64) uint32 {
	t.Helper()
	var data [64]byte
	binary.LittleEndian.PutUint32(data[0:], nr)
	binary.LittleEndian.PutUint32(data[4:], arch)
	for i, a := range args {
		binary.LittleEndian.PutUint64(data[16+8*i:], a)
	}
	var acc uint32
	for pc := 0; pc < len(p); pc++ {
		in := p[pc]
		switch in.Code {
		case bpfLdAbsW:
			if in.K > 60 || in.K%4 != 0 {
				t.Fatalf("pc %d: bad load offset %d", pc, in.K)
			}
			acc = binary.LittleEndian.Uint32(data[in.K:])
		case bpfAndK:
			acc &= in.K
		case bpfRetK:
			return in.K
		case bpfJeqK, bpfJgeK:
			cond := acc == in.K
			if in.Code == bpfJgeK {
				cond = acc >= in.K
			}
			if cond {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
			if pc+1 >= len(p) {
				t.Fatalf("pc %d: jump out of the program", pc)
			}
		default:
			t.Fatalf("pc %d: unexpected opcode %#x", pc, in.Code)
		}
	}
	t.Fatal("fell off the end of the program")
	return 0
}

func TestSeccompDecisions(t *testing.T) {
	const pid = 4242
	const goThread = 0x50f00     // Go runtime's clone flags
	const glibcThread = 0x3d0f00 // glibc pthread_create
	for _, a := range []*Arch{archAMD64, archARM64} {
		p, err := BuildSeccomp(a, SeccompOptions{PID: pid})
		if err != nil {
			t.Fatal(err)
		}
		pt, err := BuildSeccomp(a, SeccompOptions{PID: pid, Trap: true})
		if err != nil {
			t.Fatal(err)
		}
		n := func(name string) uint32 {
			v, ok := a.Nr(name)
			if !ok {
				t.Fatalf("%s: no %s", a.Name, name)
			}
			return v
		}
		cases := []struct {
			name string
			args []uint64
			want uint32
		}{
			{"read", nil, RetAllow},
			{"futex", nil, RetAllow},
			{"ioctl", nil, RetAllow},
			{"openat", nil, RetAllow},
			{"mmap", nil, RetAllow},
			{"exit_group", nil, RetAllow},
			{"execve", nil, RetKillProcess},
			{"execveat", nil, RetKillProcess},
			{"ptrace", nil, RetKillProcess},
			{"unshare", nil, RetKillProcess},
			{"mount", nil, RetKillProcess},
			{"bpf", nil, RetKillProcess},
			{"io_uring_setup", nil, RetKillProcess},
			{"socket", []uint64{2, 1, 0}, errno(errEACCES)},
			{"connect", nil, errno(errEACCES)},
			{"socketpair", nil, errno(errEACCES)},
			{"clone", []uint64{goThread}, RetAllow},
			{"clone", []uint64{glibcThread}, RetAllow},
			{"clone", []uint64{17}, errno(errEPERM)}, // SIGCHLD: fork
			{"clone", []uint64{goThread | cloneNewUser}, errno(errEPERM)},
			{"clone", []uint64{goThread | cloneVfork}, errno(errEPERM)},
			{"clone", []uint64{cloneThread}, errno(errEPERM)}, // no CLONE_VM
			{"clone3", nil, errno(errENOSYS)},
			{"kill", []uint64{pid, 0}, RetAllow},
			{"kill", []uint64{pid + 1, 0}, errno(errEPERM)},
			{"kill", []uint64{1<<32 | pid, 0}, errno(errEPERM)},
			{"kill", []uint64{0, 9}, errno(errEPERM)},
			{"tgkill", []uint64{pid, 7, 23}, RetAllow},
			{"tgkill", []uint64{1, 7, 23}, errno(errEPERM)},
			{"tkill", []uint64{pid, 9}, errno(errEPERM)},
			{"prctl", []uint64{15}, RetAllow}, // PR_SET_NAME
			{"prctl", []uint64{0x53564d41}, RetAllow},
			{"prctl", []uint64{4, 1}, errno(errEPERM)},  // PR_SET_DUMPABLE
			{"prctl", []uint64{22, 2}, errno(errEPERM)}, // PR_SET_SECCOMP
			{"mknodat", nil, errno(errEPERM)},
			{"setns", nil, RetKillProcess},
		}
		for _, c := range cases {
			got := evalBPF(t, p, n(c.name), a.Audit, c.args...)
			if got != c.want {
				t.Errorf("%s %s%v = %#x, want %#x", a.Name, c.name, c.args, got, c.want)
			}
		}
		if got := evalBPF(t, pt, n("mknodat"), a.Audit); got != RetTrap {
			t.Errorf("%s trap mode: unknown call = %#x, want trap", a.Name, got)
		}
		if got := evalBPF(t, pt, n("read"), a.Audit); got != RetAllow {
			t.Errorf("%s trap mode: read = %#x", a.Name, got)
		}
		if got := evalBPF(t, p, n("read"), 0x40000003); got != RetKillProcess {
			t.Errorf("%s: foreign arch = %#x, want kill", a.Name, got)
		}
		if got := evalBPF(t, p, 9999, a.Audit); got != errno(errEPERM) {
			t.Errorf("%s: unknown nr = %#x, want EPERM", a.Name, got)
		}
		// PID 0: no signals at all.
		p0, _ := BuildSeccomp(a, SeccompOptions{})
		if got := evalBPF(t, p0, n("kill"), a.Audit, 0, 0); got != errno(errEPERM) {
			t.Errorf("%s pid 0: kill = %#x", a.Name, got)
		}
	}
	if got := evalBPF(t, mustBuild(t, archAMD64), 0x40000000|0, archAMD64.Audit); got != RetKillProcess {
		t.Errorf("amd64 x32 read = %#x, want kill", got)
	}
	if ArchFor("riscv64") != nil || ArchFor("386") != nil {
		t.Error("unsupported arches must have no filter")
	}
	if _, err := BuildSeccomp(nil, SeccompOptions{}); err == nil {
		t.Error("nil arch built")
	}
}

func mustBuild(t *testing.T, a *Arch) []Insn {
	p, err := BuildSeccomp(a, SeccompOptions{PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestSeccompPolicyNames checks that every name in the policy lists is
// known on amd64 (arm64 lacks the legacy calls) and that no call is in two
// lists.
func TestSeccompPolicyNames(t *testing.T) {
	arm64Absent := map[string]bool{"open": true, "stat": true, "lstat": true, "access": true, "poll": true,
		"select": true, "pipe": true, "dup2": true, "epoll_wait": true, "epoll_create": true, "eventfd": true,
		"readlink": true, "time": true, "arch_prctl": true, "getdents": true, "fork": true, "vfork": true,
		"uselib": true, "iopl": true, "ioperm": true, "modify_ldt": true}
	where := map[string]string{}
	for list, names := range map[string][]string{"allow": seccompAllow, "kill": seccompKill, "eacces": seccompEACCES} {
		for _, s := range names {
			if w, dup := where[s]; dup {
				t.Errorf("%s in %s and %s", s, w, list)
			}
			where[s] = list
			if _, ok := archAMD64.Nr(s); !ok {
				t.Errorf("amd64 has no %s", s)
			}
			if _, ok := archARM64.Nr(s); !ok && !arm64Absent[s] {
				t.Errorf("arm64 has no %s", s)
			}
		}
	}
}

// TestSyscallTables cross-checks the tables with Go's own syscall tables
// when GOROOT's sources are available.
func TestSyscallTables(t *testing.T) {
	goroot := runtime.GOROOT()
	for _, c := range []struct {
		file  string
		tab   map[string]uint32
		alias map[string]string
	}{
		{"zsysnum_linux_amd64.go", sysAMD64, nil},
		{"zsysnum_linux_arm64.go", sysARM64, map[string]string{"fstatat": "newfstatat"}},
	} {
		f, err := os.Open(filepath.Join(goroot, "src", "syscall", c.file))
		if err != nil {
			t.Skipf("GOROOT sources unavailable: %v", err)
		}
		checked := 0
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) != 3 || fs[1] != "=" || !strings.HasPrefix(fs[0], "SYS_") {
				continue
			}
			name := strings.ToLower(fs[0][4:])
			if a, ok := c.alias[name]; ok {
				name = a
			}
			v, err := strconv.Atoi(fs[2])
			if err != nil {
				continue
			}
			if got, ok := c.tab[name]; ok {
				checked++
				if got != uint32(v) {
					t.Errorf("%s: %s = %d, Go says %d", c.file, name, got, v)
				}
			}
		}
		f.Close()
		if checked < 100 {
			t.Errorf("%s: only %d entries cross-checked", c.file, checked)
		}
	}
}

func TestLandlockEncoding(t *testing.T) {
	wantFS := map[int]uint64{0: 0, 1: 0x1fff, 2: 0x3fff, 3: 0x7fff, 4: 0x7fff, 5: 0xffff, 6: 0xffff, 7: 0xffff}
	wantLen := map[int]int{1: 8, 2: 8, 3: 8, 4: 16, 5: 16, 6: 24, 7: 24, 9: 24}
	for abi, w := range wantFS {
		if got := handledFS(abi); got != w {
			t.Errorf("handledFS(%d) = %#x, want %#x", abi, got, w)
		}
	}
	for abi, n := range wantLen {
		b := rulesetAttr(abi)
		if len(b) != n {
			t.Errorf("rulesetAttr(%d) len %d, want %d", abi, len(b), n)
		}
		if binary.LittleEndian.Uint64(b) != handledFS(min(abi, maxKnownABI)) {
			t.Errorf("rulesetAttr(%d) fs bits wrong", abi)
		}
		if n >= 16 && binary.LittleEndian.Uint64(b[8:]) != 3 {
			t.Errorf("rulesetAttr(%d): network must handle bind+connect", abi)
		}
		if n >= 24 && binary.LittleEndian.Uint64(b[16:]) != 3 {
			t.Errorf("rulesetAttr(%d): scopes must be abstract unix + signal", abi)
		}
	}
	b := pathBeneathAttr(0x8007, 9)
	if binary.LittleEndian.Uint64(b[:8]) != 0x8007 || binary.LittleEndian.Uint32(b[8:]) != 9 {
		t.Errorf("pathBeneathAttr = %x", b)
	}
	if got := ruleAccess(llReadFile|llReadDir|llIoctlDev, 4, false); got != llReadFile {
		t.Errorf("file rule at ABI 4 = %#x", got)
	}
	if got := ruleAccess(llReadFile|llReadDir|llIoctlDev, 5, true); got != llReadFile|llReadDir|llIoctlDev {
		t.Errorf("dir rule at ABI 5 = %#x", got)
	}
}

func TestLandlockRules(t *testing.T) {
	p := &Policy{DevNodes: []string{"/dev/dri/renderD128", "/dev/nvidiactl"}, ReadOnly: []string{"/etc/glvnd"}, ListDirs: []string{"/dev/dri"},
		SysDirs: []string{"/sys/devices/pci0000:00/0000:00:01.0/0000:01:00.0", "/sys/dev/char"}}
	for _, m := range []Mode{ModeFull, ModeLandlockOnly} {
		rules := landlockRules(p, m)
		got := map[string]uint64{}
		for _, r := range rules {
			got[r.Path] = r.Access
			if r.Path == "/dev/dri" && r.Access != llReadDir || r.Path == "/dev" || r.Path == "/sys" || r.Path == "/" || r.Path == "/etc" {
				t.Errorf("%v: broad rule on %s", m, r.Path)
			}
			if r.Access&(llWriteFile) != 0 && !strings.HasPrefix(r.Path, "/dev/") {
				t.Errorf("%v: write access to %s", m, r.Path)
			}
			if r.Access&llExecute != 0 && r.Path != "/usr" && !strings.HasPrefix(r.Path, "/lib") {
				t.Errorf("%v: execute on %s", m, r.Path)
			}
		}
		if got["/dev/dri/renderD128"] != llReadFile|llWriteFile|llIoctlDev {
			t.Errorf("%v: render node rule %#x", m, got["/dev/dri/renderD128"])
		}
		if got["/sys/dev/char"] != llReadFile|llReadDir || got["/etc/glvnd"] != llReadFile|llReadDir {
			t.Errorf("%v: read-only rules %#x %#x", m, got["/sys/dev/char"], got["/etc/glvnd"])
		}
		_, procAll := got["/proc"]
		if procAll != (m == ModeFull) {
			t.Errorf("%v: whole /proc rule = %v", m, procAll)
		}
	}
	if MinLandlockABI(ModeLandlockOnly) < 4 || MinLandlockABI(ModeFull) < 1 {
		t.Error("minimum ABIs")
	}
	for _, m := range []Mode{ModeFull, ModeLandlockOnly} {
		if p, ok := ParseMode(m.String()); !ok || p != m {
			t.Errorf("ParseMode(%q)", m.String())
		}
	}
	if _, ok := ParseMode("none"); ok {
		t.Error("ParseMode accepted none")
	}
}

func TestCheckProbes(t *testing.T) {
	good := make([]uint32, len(Probes))
	for i, p := range Probes {
		good[i] = p.Want[0]
	}
	if bad := CheckProbes(good); len(bad) != 0 {
		t.Errorf("good results flagged: %v", bad)
	}
	esc := append([]uint32(nil), good...)
	esc[2] = 0
	if bad := CheckProbes(esc); len(bad) != 1 || !strings.Contains(bad[0], "ALLOWED") {
		t.Errorf("escape not flagged: %v", bad)
	}
	if bad := CheckProbes(good[:3]); len(bad) == 0 {
		t.Error("short result list accepted")
	}
}
