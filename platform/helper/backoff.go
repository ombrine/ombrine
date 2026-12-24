package helper

import "time"

// Backoff counts helper losses and spaces restarts (a building block of
// the per-role supervisors): Delay is Base after the first recent loss,
// doubling per loss up to Cap, counted from the last loss; Loss reports
// when Max losses fell within Window (the role should then give up for
// the session). The zero value uses 100 ms, 2 s, 4 losses and 60 s.
// Not safe for concurrent use.
type Backoff struct {
	Now    func() time.Time // nil: time.Now
	Base   time.Duration
	Cap    time.Duration
	Max    int
	Window time.Duration

	losses []time.Time
}

func (b *Backoff) defaults() (func() time.Time, time.Duration, time.Duration, int, time.Duration) {
	now, base, cp, max, win := b.Now, b.Base, b.Cap, b.Max, b.Window
	if now == nil {
		now = time.Now
	}
	if base <= 0 {
		base = 100 * time.Millisecond
	}
	if cp <= 0 {
		cp = 2 * time.Second
	}
	if max <= 0 {
		max = 4
	}
	if win <= 0 {
		win = time.Minute
	}
	return now, base, cp, max, win
}

func (b *Backoff) trim(now time.Time, win time.Duration) {
	i := 0
	for i < len(b.losses) && b.losses[i].Before(now.Add(-win)) {
		i++
	}
	b.losses = append(b.losses[:0], b.losses[i:]...)
}

// Loss records a loss and reports whether the limit is reached.
func (b *Backoff) Loss() bool {
	nowf, _, _, max, win := b.defaults()
	t := nowf()
	b.trim(t, win)
	b.losses = append(b.losses, t)
	return len(b.losses) >= max
}

// Recent returns the number of losses within the window.
func (b *Backoff) Recent() int {
	nowf, _, _, _, win := b.defaults()
	b.trim(nowf(), win)
	return len(b.losses)
}

// Delay returns how long to wait before the next start.
func (b *Backoff) Delay() time.Duration {
	nowf, base, cp, _, win := b.defaults()
	t := nowf()
	b.trim(t, win)
	n := len(b.losses)
	if n == 0 {
		return 0
	}
	d := cp
	if n-1 < 20 && base<<(n-1) < cp {
		d = base << (n - 1)
	}
	d -= t.Sub(b.losses[n-1])
	if d < 0 {
		d = 0
	}
	return d
}
