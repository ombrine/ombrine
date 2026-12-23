package rtc

import "time"

// Clock is the time source of the stack. Now is monotonic (it carries Go's
// monotonic reading for the system clock). Tests inject the virtual clock
// of internal/rtctest/vnet. Sans-I/O packages do not hold a Clock: they get
// `now` as an argument from their driver.
type Clock interface{ Now() time.Time }

// SystemClock is the real clock.
var SystemClock Clock = systemClock{}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Scheduler runs callbacks after a delay. The real one uses time.AfterFunc
// (fn runs on its own goroutine); vnet.Clock.Scheduler runs fn on the
// goroutine that advances the virtual clock.
type Scheduler interface {
	AfterFunc(d time.Duration, fn func()) (stop func() bool)
}

// SystemScheduler uses time.AfterFunc.
var SystemScheduler Scheduler = systemScheduler{}

type systemScheduler struct{}

func (systemScheduler) AfterFunc(d time.Duration, fn func()) func() bool {
	return time.AfterFunc(d, fn).Stop
}
