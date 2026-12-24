package webapi

import "time"

// SetWorkletCallBudgets sets the AudioWorklet process() budgets for a
// test and returns the function restoring them.
func SetWorkletCallBudgets(realtime, offline time.Duration) func() {
	r, o := workletCallBudget.Load(), workletCallBudgetOffline.Load()
	workletCallBudget.Store(int64(realtime))
	workletCallBudgetOffline.Store(int64(offline))
	return func() { workletCallBudget.Store(r); workletCallBudgetOffline.Store(o) }
}

// SetWorkletSlowSeconds sets how far behind real time a processor may
// fall and returns the function restoring it.
func SetWorkletSlowSeconds(s float64) func() {
	old := workletSlowBehind.Load()
	workletSlowBehind.Store(int64(s * float64(time.Second)))
	return func() { workletSlowBehind.Store(old) }
}
