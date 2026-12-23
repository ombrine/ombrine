//go:build linux

package perfbench

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Measurements are only comparable on a quiet host. Every perfbench run
// on a host takes an exclusive lock (other perfbench builds included), and
// before each browser run it waits while the 1-minute load average is
// above Config.MaxLoad.

// lockPath is shared by every user and build of perfbench on the host.
// It is a fixed /tmp path, not os.TempDir(): runs started with a private
// TMPDIR (the lab scripts set one) must still see each other's lock.
func lockPath() string { return filepath.Join("/tmp", "perfbench-run.lock") }

// acquireHostLock blocks until no other perfbench run holds the host
// lock; the returned function releases it.
func (c *Config) acquireHostLock() (func(), error) {
	f, err := os.OpenFile(lockPath(), os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		return nil, err
	}
	waited := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK {
			f.Close()
			return nil, err
		}
		if !waited {
			b := make([]byte, 200)
			n, _ := f.ReadAt(b, 0)
			c.logf("waiting for another perfbench run on this host (%s: %s)", lockPath(), strings.TrimSpace(string(b[:n])))
			waited = true
		}
		time.Sleep(5 * time.Second)
	}
	f.Truncate(0)
	f.WriteAt([]byte(fmt.Sprintf("pid %d since %s %s\n", os.Getpid(), time.Now().Format(time.RFC3339), c.RunDir)), 0)
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// loadAvg1 is the 1-minute load average (-1 if unknown).
func loadAvg1() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return -1
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return -1
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return -1
	}
	return v
}

// defaultMaxLoad leaves room for the run itself (a browser and the
// harness use one to three cores) on top of light background activity.
func defaultMaxLoad() float64 { return 2 + float64(runtime.NumCPU())/4 }

// waitQuietHost waits (up to 15 minutes) until the load average is at
// most c.MaxLoad and returns the load at the start of the run.
func (c *Config) waitQuietHost() float64 {
	lim := c.MaxLoad
	if lim == 0 {
		lim = defaultMaxLoad()
	}
	l := loadAvg1()
	if lim < 0 || l < 0 || l <= lim {
		return l
	}
	c.logf("host load %.1f > %.1f: waiting for it to drop", l, lim)
	dl := time.Now().Add(15 * time.Minute)
	for time.Now().Before(dl) {
		time.Sleep(15 * time.Second)
		if l = loadAvg1(); l <= lim {
			return l
		}
	}
	c.logf("host load still %.1f after 15 min: measuring anyway (marked in the results)", l)
	return l
}
