package engine

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/gctune"
	"browser/profile"
)

// Back/forward cache byte budget. It follows the machine, the user's
// choice and memory pressure:
//
//   - Automatic (the default): a sixteenth of physical memory, at least
//     bfBudgetMin, at most bfBudgetMax (256 MiB up to 4 GB, 512 MiB with
//     8 GB, 1 GiB with 16 GB, 1.5 GiB from 24 GB). Unknown memory keeps
//     the fixed 1 GiB; 32-bit builds keep 192 MiB.
//   - Smaller (about:settings, Performance): a quarter of that, at least
//     bfBudgetFloor, and at most bfSmallerEntries documents per page.
//   - Off: nothing is cached (bfStore), and what a page had cached is
//     evicted when the setting changes (SetBFCacheMode asks every page to
//     enforce its bounds; a page also does it at its next navigation and
//     on its re-check timer, bfArm).
//   - For bfPressureHold after the system or the memory governor last
//     reported memory pressure (Page.TrimMemory, which also empties the
//     page's cache), the budget is halved, not below bfBudgetFloor; it
//     returns to normal by itself (the budget is computed whenever it is
//     enforced). Not on phones, whose policy is its own (mobilemem.go).
//
// The budget counts measured bytes (bfMeasure walks the frozen JS heaps
// before evicting for it) of every cached document of the process, and
// bfEnforce evicts a page's oldest entries first, with no exception for
// an entry that is over the budget by itself: once measured it is
// evicted too, after the page's older entries (which go with it), and
// Back then loads the page again. Heavy news and shopping pages (Amazon,
// BBC, CNN, the Guardian, the Washington Post) hold 90-523 MB of live JS
// heap, charged with a quarter more for their code (bfJSBytes) and with
// their DOM and images: the heaviest are charged about 650 MB and more.
// The earlier budget (a tenth of memory, at least 640 MiB) was sized to
// keep one of them; the 256-512 MiB of a machine with 8 GB or less no
// longer holds them, so going back to such a page loads it again there
// (what fits alone is a JS heap of four fifths of the budget less its
// DOM and image charge: under 410 MiB in 512 MiB, under 205 MiB in
// 256 MiB). That is the price of holding less.
const (
	bfBudgetDiv = 16
	bfBudgetMin = 256 << 20
	bfBudgetMax = 1536 << 20

	bfSmallerDiv     = 4
	bfSmallerEntries = 2
	bfPressureDiv    = 2
)

// Variables for tests.
var (
	// bfBudgetFloor: the Smaller setting and memory pressure do not
	// lower a budget below this (a budget already below it stays as it
	// is)
	bfBudgetFloor int64 = 128 << 20
	// bfPressureHold: how long the budget stays halved after the last
	// memory pressure report
	bfPressureHold = 10 * time.Minute
	// bfNow is the clock of the pressure period
	bfNow = time.Now
	// bfPressureLowers: memory pressure halves the budget (false on
	// phones, scaleBudgets: they keep the policy tuned for them)
	bfPressureLowers = true
	// bfMobileBase is the budget scaleBudgets starts from on phones: the
	// rule desktops had when the phone policy was tuned (a tenth of
	// memory, 640 MiB to bfBudgetMax)
	bfMobileBase int64
)

func init() {
	total := gctune.PhysicalMemory()
	bfMobileBase = bfBudgetRule(total, bfProcBudget, 10, 640<<20)
	bfProcBudget = bfBudgetFor(total, bfProcBudget)
}

// bfBudgetFor returns the automatic process budget for total bytes of
// physical memory (def when unknown or on 32-bit builds).
func bfBudgetFor(total, def int64) int64 { return bfBudgetRule(total, def, bfBudgetDiv, bfBudgetMin) }

// bfBudgetRule is total/div within lo and bfBudgetMax (def when total
// is unknown or on 32-bit builds).
func bfBudgetRule(total, def, div, lo int64) int64 {
	if total <= 0 || pick64(0, 1) == 1 {
		return def
	}
	return min(max(total/div, lo), bfBudgetMax)
}

// bfLower returns v/div, at least bfBudgetFloor and never more than v.
func bfLower(v, div int64) int64 { return min(v, max(v/div, bfBudgetFloor)) }

// bfLimits are the bounds of a page's cache at one moment (bfEnforce).
type bfLimits struct {
	on      bool  // false: nothing is cached
	entries int   // documents per page
	bytes   int64 // cached bytes in the process
}

// bfLimitsFor returns the bounds for setting m, automatic budget auto
// and entry bound entries, lowered when pressure.
func bfLimitsFor(m BFCacheMode, auto int64, entries int, pressure bool) bfLimits {
	if m == BFCacheOff {
		return bfLimits{}
	}
	l := bfLimits{on: true, entries: entries, bytes: auto}
	if m == BFCacheSmaller {
		l.entries = min(entries, bfSmallerEntries)
		l.bytes = bfLower(auto, bfSmallerDiv)
	}
	if pressure {
		l.bytes = bfLower(l.bytes, bfPressureDiv)
	}
	return l
}

// bfLimits returns the bounds of p's cache now (loop goroutine).
func (p *Page) bfLimits() bfLimits {
	return bfLimitsFor(BFCacheModeOf(p.gpuGlobalPrefs()), bfProcBudget, bfMaxEntries, bfPressured())
}

// bfPressureAt is when memory pressure was last reported (nil: never).
var bfPressureAt atomic.Pointer[time.Time]

// bfNotePressure records a memory pressure report (TrimMemory): the
// budget is halved for bfPressureHold from now. Safe from any goroutine.
func bfNotePressure() {
	now := bfNow()
	bfPressureAt.Store(&now)
}

// bfPressured reports whether the budget is lowered for a recent memory
// pressure report.
func bfPressured() bool {
	at := bfPressureAt.Load()
	if at == nil || !bfPressureLowers {
		return false
	}
	d := bfNow().Sub(*at)
	return d >= 0 && d < bfPressureHold
}

// ---------------------------------------------------------------------------
// The user's setting

// BFCacheMode is the back/forward cache setting (about:settings,
// Performance: settings_bfcache.go).
type BFCacheMode string

const (
	BFCacheAuto    BFCacheMode = "auto"    // the budget follows the machine (the default)
	BFCacheSmaller BFCacheMode = "smaller" // a quarter of it, two documents per page
	BFCacheOff     BFCacheMode = "off"     // nothing is cached
)

// bfModeKey is the Profile.Prefs extra section of the setting (private
// windows follow the regular profile's, like other settings:
// profile/privatelink.go).
const bfModeKey = "bfCache"

func validBFCacheMode(m BFCacheMode) bool {
	return m == BFCacheAuto || m == BFCacheSmaller || m == BFCacheOff
}

// bfMem holds the setting of pages without a profile (process lifetime).
var bfMem struct {
	mu   sync.Mutex
	mode BFCacheMode
}

type bfModeData struct {
	Mode BFCacheMode `json:"mode,omitempty"`
}

// BFCacheModeOf returns the stored setting of ps (BFCacheAuto unless the
// user chose another). ps nil: the in-memory setting of pages without a
// profile.
func BFCacheModeOf(ps *profile.PrefStore) BFCacheMode {
	var m BFCacheMode
	if ps == nil {
		bfMem.mu.Lock()
		m = bfMem.mode
		bfMem.mu.Unlock()
	} else if raw := ps.Extra(bfModeKey); len(raw) > 0 {
		var d bfModeData
		if json.Unmarshal(raw, &d) == nil {
			m = d.Mode
		}
	}
	if !validBFCacheMode(m) {
		return BFCacheAuto
	}
	return m
}

// SetBFCacheMode stores the setting. A change applies to the open pages
// at once: each enforces its new bounds on its own loop (Off empties its
// cache, Smaller evicts its oldest documents over the bounds).
func SetBFCacheMode(ps *profile.PrefStore, m BFCacheMode) error {
	if !validBFCacheMode(m) {
		return errors.New("engine: invalid back/forward cache mode")
	}
	if BFCacheModeOf(ps) == m {
		return nil
	}
	if ps == nil {
		bfMem.mu.Lock()
		bfMem.mode = m
		bfMem.mu.Unlock()
	} else {
		var raw json.RawMessage
		if m != BFCacheAuto {
			raw, _ = json.Marshal(bfModeData{Mode: m})
		}
		if err := ps.SetExtra(bfModeKey, raw); err != nil {
			return err
		}
	}
	bfEnforceAll()
	return nil
}

// bfEnforceAll asks every open page to apply its cache bounds again, on
// its own loop. Safe from any goroutine.
func bfEnforceAll() {
	livePages.mu.Lock() // livecount.go
	pages := make([]*Page, 0, len(livePages.m))
	for wp := range livePages.m {
		if p := wp.Value(); p != nil {
			pages = append(pages, p)
		}
	}
	livePages.mu.Unlock()
	for _, p := range pages {
		p.post("bfcache", p.bfEnforce)
	}
}
