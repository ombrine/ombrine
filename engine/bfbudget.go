package engine

import "browser/internal/gctune"

// Back/forward cache byte budget scaled to the machine: a tenth of
// physical memory, at least bfBudgetMin so one heavy news or shopping
// page (Amazon, BBC, CNN, the Guardian and the Washington Post hold
// 90-523 MB of live JS heap each) can still be restored, at most
// bfBudgetMax. Unknown memory keeps the fixed 1 GiB; 32-bit builds keep
// 192 MiB. The budget counts measured bytes (bfMeasure walks the frozen
// JS heaps before evicting for it), and bfEnforce evicts the oldest
// entries first.
const (
	bfBudgetMin = 640 << 20
	bfBudgetMax = 1536 << 20
)

func init() { bfProcBudget = bfBudgetFor(gctune.PhysicalMemory(), bfProcBudget) }

// bfBudgetFor returns the process budget for total bytes of physical
// memory (def when unknown or on 32-bit builds).
func bfBudgetFor(total, def int64) int64 {
	if total <= 0 || pick64(0, 1) == 1 {
		return def
	}
	return min(max(total/10, bfBudgetMin), bfBudgetMax)
}
