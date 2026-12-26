package gctune

import (
	"os"
	"runtime/debug"

	"browser/internal/iosenv"
)

// iOS (under the Swift shell, internal/iosenv). iOS enforces strict
// per-process Jetsam limits with no swap, and host physical RAM is
// irrelevant (especially in the Simulator, which reports the Mac host's
// RAM). Start and SetMemLimit therefore derive GOMEMLIMIT, the soft/hard
// limits, and BudgetScale strictly from the memLimitBytes passed by the
// shell (os_proc_available_memory minus a margin), never from host RAM.
const (
	iosDefaultLimit = 512 << 20 // conservative fallback when memLimitBytes is unset/0
	iosMinLimit     = 128 << 20
	iosMaxLimit     = 4 << 30
)

// iosLimitPair returns (soft, hard) byte limits for an iOS app whose
// shell reported memLimitBytes (<= 0 falls back to iosDefaultLimit).
// soft is 75% of hard so background tab discarding (HeapOver(0.75))
// begins well before Jetsam and followLimit has headroom to avoid GC
// thrashing without ever exceeding hard (memLimitBytes).
func iosLimitPair(memLimitBytes int64) (soft, hard int64) {
	hard = memLimitBytes
	if hard <= 0 {
		hard = iosDefaultLimit
	}
	hard = min(max(hard, iosMinLimit), iosMaxLimit)
	soft = max(hard*3/4, 64<<20)
	return soft, hard
}

// iosBudgetScale maps the iOS available-memory budget to the same
// 1/8..1/4 cache-scaling tiers used on Android.
func iosBudgetScale(memLimitBytes int64) float64 {
	switch {
	case memLimitBytes <= 0 || memLimitBytes <= 1<<30:
		return 1.0 / 8
	case memLimitBytes <= 2<<30:
		return 1.0 / 6
	}
	return 1.0 / 4
}

// iosConfig fills the zero fields of c with mobile defaults sized from
// hard (never physicalMemory).
func iosConfig(c Config, hard int64) Config {
	c = mobileConfig(c, hard)
	if c.MaxHeadroom == 0 {
		c.MaxHeadroom = min(max(hard/8, 32<<20), 128<<20)
	}
	return c
}

// SetMemLimit updates the process memory limit on iOS when the shell
// reports a new os_proc_available_memory budget (OmbrineSetMemLimit).
// GOMEMLIMIT in the environment still takes precedence.
func SetMemLimit(memLimitBytes int64) {
	if memLimitBytes > 0 {
		iosenv.SetMemLimitBytes(memLimitBytes)
	}
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	soft, hard := iosLimitPair(memLimitBytes)
	installLimit(soft, float64(hard)/float64(soft), hard)
	if started.Load() {
		retune()
	} else {
		debug.SetMemoryLimit(soft)
	}
}
