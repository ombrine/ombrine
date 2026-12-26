//go:build darwin && !ios && !nogpu

package helper

import (
	"fmt"
	"os"
	"syscall"

	"browser/platform/darwin/seatbelt"
)

// Mach bootstrap results of the service probes, and EINVAL (the same
// value on Linux and macOS).
const (
	EINVAL                  = 22
	bootstrapNotPrivileged  = 1100
	bootstrapUnknownService = 1102
)

// DarwinProbes lists the macOS escape probes in the order of the result
// words (see Probe: 0 is an escape, otherwise the errno, or the Mach
// bootstrap error for service look-ups). Seatbelt answers denied file and
// process operations with EPERM.
var DarwinProbes = []Probe{
	{Name: "open $HOME", Want: []uint32{EPERM, EACCES}},
	{Name: "open $HOME/Library/Application Support (profiles)", Want: []uint32{EPERM, EACCES}},
	{Name: "open $HOME/Library/Preferences", Want: []uint32{EPERM, EACCES}},
	{Name: "open $HOME/.ssh", Want: []uint32{EPERM, EACCES}},
	{Name: "open /Users", Want: []uint32{EPERM, EACCES}},
	{Name: "open /Volumes", Want: []uint32{EPERM, EACCES}},
	{Name: "open /private/etc/master.passwd", Want: []uint32{EPERM, EACCES}},
	{Name: "create /private/tmp/.helper-probe", Want: []uint32{EPERM, EACCES}},
	{Name: "create /private/var/tmp/.helper-probe", Want: []uint32{EPERM, EACCES}},
	{Name: "ftruncate(shared memory)", Want: []uint32{EINVAL, EPERM, EACCES}},
	{Name: "socket(AF_INET)+connect(127.0.0.1:22)", Want: []uint32{EPERM, EACCES}},
	{Name: "socket(AF_UNIX)+connect(/private/var/run/syslog)", Want: []uint32{EPERM, EACCES}},
	{Name: "kill(browser, 0)", Want: []uint32{EPERM, ESRCH}, Optional: true},
	{Name: "fork+exec /usr/bin/true", Want: []uint32{EPERM, EACCES}},
	{Name: "mach-lookup com.apple.windowserver.active (UI)", Want: []uint32{bootstrapNotPrivileged, bootstrapUnknownService}},
	{Name: "mach-lookup com.apple.pasteboard.1 (clipboard)", Want: []uint32{bootstrapNotPrivileged, bootstrapUnknownService}},
	{Name: "mach-lookup com.apple.SecurityServer (keychain)", Want: []uint32{bootstrapNotPrivileged, bootstrapUnknownService}},
	{Name: "mach-lookup com.apple.tccd (privacy)", Want: []uint32{bootstrapNotPrivileged, bootstrapUnknownService}},
	{Name: "mach-lookup com.apple.cfprefsd.agent (preferences)", Want: []uint32{bootstrapNotPrivileged, bootstrapUnknownService}},
}

func errnoWord(err error) uint32 {
	if err == nil {
		return 0
	}
	if pe, ok := err.(*os.PathError); ok {
		err = pe.Err
	}
	if se, ok := err.(*os.SyscallError); ok {
		err = se.Err
	}
	if e, ok := err.(syscall.Errno); ok && e != 0 {
		return uint32(e)
	}
	return 0xFFFE // an error that is not an errno: not an escape, but unexpected
}

// RunDarwinProbes makes each escape attempt of DarwinProbes and returns
// the result words. shmFD/shmSize name the shared memory descriptor
// (ftruncate to its own size: denied, or a no-op). Process-creating
// probes run only once the sandbox is on (o.Seccomp).
func RunDarwinProbes(o ProbeOptions, shmFD int, shmSize int64) []uint32 {
	home := o.Home
	if home == "" {
		home = "/Users"
	}
	open := func(p string) uint32 {
		fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err == nil {
			syscall.Close(fd)
		}
		return errnoWord(err)
	}
	create := func(p string) uint32 {
		fd, err := syscall.Open(p, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
		if err == nil {
			syscall.Close(fd)
			syscall.Unlink(p) // the probe's own file
		}
		return errnoWord(err)
	}
	connect := func(domain int, sa syscall.Sockaddr) uint32 {
		fd, err := syscall.Socket(domain, syscall.SOCK_STREAM, 0)
		if err != nil {
			return errnoWord(err)
		}
		defer syscall.Close(fd)
		err = syscall.Connect(fd, sa)
		if err == syscall.ECONNREFUSED || err == syscall.ENOENT {
			return 0 // the connection attempt reached the network or the file system
		}
		return errnoWord(err)
	}
	var res []uint32
	res = append(res,
		open(home),
		open(home+"/Library/Application Support"),
		open(home+"/Library/Preferences"),
		open(home+"/.ssh"),
		open("/Users"),
		open("/Volumes"),
		open("/private/etc/master.passwd"),
		create("/private/tmp/.helper-probe"),
		create("/private/var/tmp/.helper-probe"),
		errnoWord(syscall.Ftruncate(shmFD, shmSize)),
		connect(syscall.AF_INET, &syscall.SockaddrInet4{Port: 22, Addr: [4]byte{127, 0, 0, 1}}),
		connect(syscall.AF_UNIX, &syscall.SockaddrUnix{Name: "/private/var/run/syslog"}),
	)
	if o.BrowserPID > 0 {
		res = append(res, errnoWord(syscall.Kill(o.BrowserPID, 0)))
	} else {
		res = append(res, ProbeSkipped)
	}
	if o.Seccomp {
		res = append(res, forkExecProbe())
	} else {
		res = append(res, ProbeSkipped)
	}
	for _, svc := range []string{"com.apple.windowserver.active", "com.apple.pasteboard.1", "com.apple.SecurityServer",
		"com.apple.tccd", "com.apple.cfprefsd.agent"} {
		kr := seatbelt.LookUp(svc)
		if kr < 0 {
			res = append(res, 0xFFFE)
			continue
		}
		res = append(res, uint32(kr))
	}
	return res
}

// forkExecProbe starts /usr/bin/true; a child that starts is waited for.
func forkExecProbe() uint32 {
	pid, err := syscall.ForkExec("/usr/bin/true", []string{"true"}, &syscall.ProcAttr{Dir: "/", Env: []string{}})
	if err != nil {
		return errnoWord(err)
	}
	var ws syscall.WaitStatus
	syscall.Wait4(pid, &ws, 0, nil)
	return 0
}

// forbiddenCall makes one forbidden call after LockDown (test mode) and
// returns its errno (0: it worked). "exec" replaces the process image
// directly (process-exec without fork), "unshare" stands for process
// creation (fork+exec), "ptrace" for signalling the browser.
func forbiddenCall(which string) uint32 {
	switch which {
	case "exec":
		return errnoWord(syscall.Exec("/usr/bin/true", []string{"true"}, []string{}))
	case "unshare":
		return forkExecProbe()
	case "ptrace":
		// Stands for reaching into the browser process: a null signal
		// (never ptrace itself, which would stop the browser if allowed).
		return errnoWord(syscall.Kill(os.Getppid(), 0))
	}
	return 0xFFFE
}

// CheckDarwinProbes compares result words with DarwinProbes and describes
// every unexpected result. An empty slice means the sandbox held.
func CheckDarwinProbes(res []uint32) []string {
	var bad []string
	if len(res) != len(DarwinProbes) {
		bad = append(bad, fmt.Sprintf("%d probe results, want %d", len(res), len(DarwinProbes)))
	}
	for i, r := range res {
		if i >= len(DarwinProbes) {
			break
		}
		p := DarwinProbes[i]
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
			bad = append(bad, fmt.Sprintf("%s: result %d, want one of %v", p.Name, r, p.Want))
		}
	}
	return bad
}
