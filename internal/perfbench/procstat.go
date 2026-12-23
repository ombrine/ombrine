//go:build linux

package perfbench

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const clkTck = 100 // USER_HZ on Linux

// procCPU returns utime+stime of a process (all threads).
func procCPU(pid int) (time.Duration, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	// comm may contain spaces: fields start after the last ')'
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	// f[0] is state (field 3); utime is field 14, stime 15
	if len(f) < 13 {
		return 0, false
	}
	ut, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return time.Duration(ut+st) * time.Second / clkTck, true
}

// threadCPU returns the on-CPU time of one thread from schedstat
// (nanosecond resolution).
func threadCPU(pid, tid int) (time.Duration, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/task/" + strconv.Itoa(tid) + "/schedstat")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) < 1 {
		return 0, false
	}
	ns, err := strconv.ParseInt(f[0], 10, 64)
	return time.Duration(ns), err == nil
}

// statusKB reads a "Name:   123 kB" line of /proc/pid/status (or of
// smaps_rollup when file is "smaps_rollup").
func statusKB(pid int, file, name string) int64 {
	p := "/proc/self/" + file
	if pid > 0 {
		p = "/proc/" + strconv.Itoa(pid) + "/" + file
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, name+":"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				v, _ := strconv.ParseInt(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}

// selfCPU is the process CPU time of this process (getrusage).
func selfCPU() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// chromeProc is one process of a Chromium instance.
type chromeProc struct {
	pid  int
	kind string // browser, renderer, gpu, network, utility, other
}

// chromeProcs lists the processes whose command line names profile.
func chromeProcs(profile string) []chromeProc {
	ents, _ := os.ReadDir("/proc")
	var out []chromeProc
	needle := "--user-data-dir=" + profile
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !bytes.Contains(b, []byte(needle)) {
			continue
		}
		s := string(b)
		kind := "browser"
		switch {
		case strings.Contains(s, "--type=renderer") && strings.Contains(s, "--top-chrome-webui"):
			kind = "webui"
		case strings.Contains(s, "--type=renderer"):
			kind = "renderer"
		case strings.Contains(s, "--type=gpu-process"):
			kind = "gpu"
		case strings.Contains(s, "network.mojom.NetworkService"):
			kind = "network"
		case strings.Contains(s, "--type=utility"):
			kind = "utility"
		case strings.Contains(s, "--type=zygote"):
			kind = "zygote"
		case strings.Contains(s, "--type="):
			kind = "other"
		}
		out = append(out, chromeProc{pid, kind})
	}
	return out
}

// procSampler follows the CPU and memory of a Chromium instance while a
// page runs: processes appear and exit, so it samples periodically and
// keeps the last value seen per process.
type procSampler struct {
	profile string

	mu       sync.Mutex
	base     map[int]time.Duration // CPU at start (processes alive then)
	last     map[int]time.Duration
	kind     map[int]string
	peakPSS  int64 // max over samples of the PSS sum (kB)
	peakRend int64 // max VmHWM of a renderer (kB)
	stop     chan struct{}
	done     chan struct{}
}

func newProcSampler(profile string) *procSampler {
	ps := &procSampler{profile: profile, base: map[int]time.Duration{}, last: map[int]time.Duration{}, kind: map[int]string{},
		stop: make(chan struct{}), done: make(chan struct{})}
	for _, p := range chromeProcs(profile) {
		if c, ok := procCPU(p.pid); ok {
			ps.base[p.pid] = c
			ps.last[p.pid] = c
			ps.kind[p.pid] = p.kind
		}
	}
	go ps.loop()
	return ps
}

func (ps *procSampler) loop() {
	defer close(ps.done)
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		ps.sample()
		select {
		case <-ps.stop:
			ps.sample()
			return
		case <-t.C:
		}
	}
}

func (ps *procSampler) sample() {
	procs := chromeProcs(ps.profile)
	var pss int64
	for _, p := range procs {
		if p.kind == "webui" {
			continue
		}
		if c, ok := procCPU(p.pid); ok {
			ps.mu.Lock()
			ps.last[p.pid] = c
			ps.kind[p.pid] = p.kind
			ps.mu.Unlock()
		}
		pss += statusKB(p.pid, "smaps_rollup", "Pss")
		if p.kind == "renderer" {
			if hwm := statusKB(p.pid, "status", "VmHWM"); hwm > 0 {
				ps.mu.Lock()
				ps.peakRend = max(ps.peakRend, hwm)
				ps.mu.Unlock()
			}
		}
	}
	ps.mu.Lock()
	ps.peakPSS = max(ps.peakPSS, pss)
	ps.mu.Unlock()
}

// cpu returns the CPU used since the sampler started, in total and by
// process kind.
func (ps *procSampler) cpu() (time.Duration, map[string]time.Duration) {
	ps.sample()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var total time.Duration
	by := map[string]time.Duration{}
	for pid, c := range ps.last {
		d := c - ps.base[pid]
		if d < 0 {
			d = 0
		}
		if ps.kind[pid] != "webui" { // Chrome's own UI, not the page
			total += d
		}
		by[ps.kind[pid]] += d
	}
	return total, by
}

func (ps *procSampler) close() {
	select {
	case <-ps.stop:
	default:
		close(ps.stop)
	}
	<-ps.done
}

func (ps *procSampler) peaks() (pssKB, rendererKB int64) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.peakPSS, ps.peakRend
}
