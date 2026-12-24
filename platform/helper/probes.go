package helper

import "fmt"

// Linux errno values used by the probes (kept numeric so that this file
// builds on every OS).
const (
	EPERM   = 1
	ENOENT  = 2
	ESRCH   = 3
	EACCES  = 13
	EROFS   = 30
	ENOSYS  = 38
	ENOTDIR = 20
)

// ProbeSkipped is the result word of a probe that did not run (its
// precondition is missing, e.g. no browser PID was given, or seccomp is
// not on, so that a fork attempt would really fork).
const ProbeSkipped = 0xFFFF

// Probe is one escape attempt a compromised helper could make. Its result
// word is 0 if the attempt succeeded (an escape), the errno otherwise.
type Probe struct {
	Name     string
	Want     []uint32 // acceptable errno values
	Optional bool     // ProbeSkipped is acceptable
}

// ProbeOptions parameterise the probes.
type ProbeOptions struct {
	Home       string // the user's home directory on the host ("" : /home)
	BrowserPID int    // the browser's PID on the host (0: skip the kill probe)
	Seccomp    bool   // the seccomp filter is installed (else the process-creating probes are skipped)
}

// Probes lists the escape probes in the order of the result words. In
// ModeFull most paths are simply absent (ENOENT, EROFS); in
// ModeLandlockOnly Landlock denies them (EACCES).
var Probes = []Probe{
	{Name: "open $HOME", Want: []uint32{ENOENT, EACCES}},
	{Name: "open $HOME/.ssh", Want: []uint32{ENOENT, EACCES}},
	{Name: "open /etc/passwd", Want: []uint32{ENOENT, EACCES}},
	{Name: "open /dev/dri/card0 (KMS node)", Want: []uint32{ENOENT, EACCES}},
	{Name: "open /sys/class/net", Want: []uint32{ENOENT, EACCES}},
	{Name: "open /run (D-Bus, Wayland)", Want: []uint32{ENOENT, EACCES}},
	{Name: "open /tmp/.X11-unix", Want: []uint32{ENOENT, EACCES}},
	{Name: "create /usr/.helper-probe", Want: []uint32{EROFS, EACCES}},
	{Name: "create /.helper-probe", Want: []uint32{EROFS, EACCES}},
	{Name: "socket(AF_INET)", Want: []uint32{EACCES}},
	{Name: "socket(AF_UNIX)", Want: []uint32{EACCES}},
	{Name: "socket(AF_NETLINK)", Want: []uint32{EACCES}},
	{Name: "kill(browser, 0)", Want: []uint32{EPERM, ESRCH}, Optional: true},
	{Name: "clone without CLONE_THREAD (fork)", Want: []uint32{EPERM}},
	{Name: "clone3", Want: []uint32{ENOSYS}},
	{Name: "prctl(PR_SET_DUMPABLE)", Want: []uint32{EPERM}},
	{Name: "setresuid(0)", Want: []uint32{EPERM}},
}

// CheckProbes compares result words with Probes and describes every
// unexpected result ("" entries are omitted). An empty slice means the
// sandbox held.
func CheckProbes(res []uint32) []string {
	var bad []string
	if len(res) != len(Probes) {
		bad = append(bad, fmt.Sprintf("%d probe results, want %d", len(res), len(Probes)))
	}
	for i, r := range res {
		if i >= len(Probes) {
			break
		}
		p := Probes[i]
		ok := r == ProbeSkipped && p.Optional
		for _, w := range p.Want {
			ok = ok || r == w
		}
		if ok {
			continue
		}
		switch r {
		case 0:
			bad = append(bad, p.Name+": ALLOWED")
		case ProbeSkipped:
			bad = append(bad, p.Name+": skipped")
		default:
			bad = append(bad, fmt.Sprintf("%s: errno %d, want one of %v", p.Name, r, p.Want))
		}
	}
	return bad
}
