package gctune

import (
	"time"

	"browser/internal/androidenv"
	"browser/internal/iosenv"
)

// Android (under the Java shell, internal/androidenv). Phones have no
// swap, and the low memory killer ends a large process long before the
// desktop limit (70% of physical memory) would make the collector work
// harder. Start then uses mobileLimit as the soft memory limit (unless
// GOMEMLIMIT is set) and smaller headroom defaults, and BudgetScale
// tells the caches sized for desktops (engine tiles, decoded images,
// back/forward cache) how much to shrink.

// mobileMemory returns the device's memory in bytes under the Android
// shell (the shell's figure, else /proc/meminfo), 0 elsewhere.
func mobileMemory() int64 {
	if !androidenv.Active() {
		return 0
	}
	if mb := androidenv.TotalRAMMB(); mb > 0 {
		return int64(mb) << 20
	}
	return physicalMemory()
}

// mobileLimit is the soft memory limit for a device with total bytes of
// memory (0: unknown), memClass the per-app memory class in MB
// (ActivityManager.getMemoryClass, 0: unknown) and lowRAM
// ActivityManager.isLowRamDevice: a quarter of the memory (a sixth on
// low-RAM devices), at least twice the memory class and 256 MB, at most
// 3 GB. The Go heap's share of the process stays below it with room for
// the binary, stacks and the shared frame buffers.
func mobileLimit(total int64, memClass int, lowRAM bool) int64 {
	if total <= 0 {
		total = 2 << 30 // unknown: assume a small phone
	}
	l := total / 4
	if lowRAM {
		l = total / 6
	}
	l = max(l, int64(memClass)<<21, 256<<20)
	return min(l, 3<<30, total/2)
}

// mobileConfig fills the zero fields of c with the Android defaults:
// less headroom and slack than on desktops.
func mobileConfig(c Config, total int64) Config {
	if c.Floor <= 0 {
		c.Floor = 16 << 20
	}
	if c.IdleSlack <= 0 {
		c.IdleSlack = 16 << 20
	}
	if c.IdleAfter == 0 {
		c.IdleAfter = 5 * time.Second
	}
	if c.BoostMax <= 0 {
		c.BoostMax = min(max(total/32, 32<<20), 256<<20)
	}
	if c.QuietAlloc <= 0 {
		c.QuietAlloc = 8 << 20
	}
	return c
}

// BudgetScale is the factor (0 < f <= 1) by which memory budgets sized
// for desktops (per-page tile caches, decoded images, the back/forward
// cache) should shrink on this device: 1 except under the Android or
// iOS shell, where it follows the device's memory tier: 1/8 on low-RAM
// devices and up to 3 GB (or <= 1 GB iOS budget), 1/6 up to 6 GB (or
// <= 2 GB iOS budget), 1/4 above.
func BudgetScale() float64 {
	if iosenv.Active() {
		return iosBudgetScale(iosenv.MemLimitBytes())
	}
	total := mobileMemory()
	if total <= 0 {
		return 1
	}
	return budgetScale(total, androidenv.LowRAM())
}

func budgetScale(total int64, lowRAM bool) float64 {
	switch {
	case lowRAM || total <= 3<<30+512<<20: // "3 GB" phones report a bit less
		return 1.0 / 8
	case total <= 6<<30+512<<20:
		return 1.0 / 6
	}
	return 1.0 / 4
}

// The hard limit on phones (limit.go): mobileHardRatio times the soft
// limit, at most mobileHardPct percent of the memory. On a 4 GB phone
// that is 1 GB soft (the memory saver discards background tabs from
// 750 MB of live heap, the governor stops them from 850 MB) and 1.6 GB
// hard; 1.5 and 2.4 GB with 6 GB, 2 and 3.2 GB with 8 GB. The system
// and its services hold 1.5 to 2 GB whatever the device, and the low
// memory killer ends the foreground app when little else is left to
// kill, so about 40% of the memory is where a browser must stop the
// page that grows rather than wait.
const (
	mobileHardRatio = 1.6
	mobileHardPct   = 45
)

// desktopHardFraction is the hard limit on desktops as a fraction of
// physical memory.
const desktopHardFraction = 0.9

// ReleaseMemory drops the recycled work buffers and returns the free
// heap memory to the OS (the system reported memory pressure). The
// collection this takes runs at most once per releaseEvery: reports
// that arrive sooner are answered by one run when that time is up.
func ReleaseMemory() {
	if isShuttingDown() {
		return
	}
	releaseLimited(time.Now(), release, func(d time.Duration, f func()) { time.AfterFunc(d, f) })
}
