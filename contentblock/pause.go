package contentblock

import "time"

// Pausing: "Pause blocking everywhere" in the toolbar shield. While the
// blocker is paused no request is blocked and documents opened meanwhile
// get no cosmetic filtering, whatever the policy and the site settings
// say; the pause ends at its deadline (or on Resume) and documents
// opened after that are filtered again (open ones once reloaded). The
// pause is kept in memory only: a restart always starts with blocking
// as the settings say.

// pauseForever marks a pause without a deadline (until Resume).
const pauseForever = -1

// MaxPause bounds a timed pause.
const MaxPause = 24 * time.Hour

// Pause pauses blocking everywhere for d, or until Resume when d <= 0
// (at most MaxPause otherwise). Goroutine-safe.
func (s *Service) Pause(d time.Duration) {
	v := int64(pauseForever)
	if d > 0 {
		v = s.now().Add(min(d, MaxPause)).UnixNano()
		if v <= 0 {
			v = pauseForever
		}
	}
	s.pauseUntil.Store(v)
	s.polGen.Add(1)
	s.gen.Add(1)
}

// Resume ends a pause.
func (s *Service) Resume() {
	if s.pauseUntil.Swap(0) != 0 {
		s.polGen.Add(1)
		s.gen.Add(1)
	}
}

// Paused reports whether blocking is paused and until when (the zero
// time: until Resume).
func (s *Service) Paused() (bool, time.Time) {
	if !s.paused() {
		return false, time.Time{}
	}
	v := s.pauseUntil.Load()
	if v == pauseForever {
		return true, time.Time{}
	}
	if v == 0 {
		return false, time.Time{}
	}
	return true, time.Unix(0, v)
}

// paused reports whether a pause is in effect; the first caller after
// its deadline ends it.
func (s *Service) paused() bool {
	v := s.pauseUntil.Load()
	switch {
	case v == 0:
		return false
	case v == pauseForever:
		return true
	case s.now().UnixNano() < v:
		return true
	}
	if s.pauseUntil.CompareAndSwap(v, 0) {
		s.polGen.Add(1)
		s.gen.Add(1)
	}
	return false
}
