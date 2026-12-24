package webapi

import "time"

// SetThrottleActivityForTest replaces the host's ThrottleActivity for w
// (timerthrottle.go).
func (w *Window) SetThrottleActivityForTest(fn func() (time.Time, bool)) {
	w.timers.thr.activity = fn
}

// SetThrottleCostClockForTest sets the clock that measures the run time
// of throttled timer callbacks (the CPU budget).
func (w *Window) SetThrottleCostClockForTest(fn func() time.Time) {
	w.timers.thr.costNow = fn
}

// ThrottleBudgetForTest reports the page's CPU budget.
func (w *Window) ThrottleBudgetForTest() time.Duration {
	return w.throttleTop().timers.thr.budget
}
