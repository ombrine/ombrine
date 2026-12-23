package check

import "time"

// Sequence accumulates decoded frame counters in arrival order and
// reports loss, reordering, repeats, counter resets and freezes. The zero
// value is ready to use (FreezeThreshold 200 ms, MaxGap 1000).
type Sequence struct {
	// FreezeThreshold: a pause between two distinct counters longer than
	// this counts as a freeze (default 200 ms).
	FreezeThreshold time.Duration
	// MaxGap: a forward jump larger than this is a counter reset (sender
	// restarted, other source) rather than loss (default 1000).
	MaxGap int

	frames, valid, invalid     int
	missing, reordered, repeat int
	resets, freezes            int
	maxFreeze                  time.Duration
	last                       uint16
	have                       bool
	lastChange                 time.Duration
	first, latest              time.Duration
	haveTime                   bool
}

// SequenceReport is the summary of a Sequence.
type SequenceReport struct {
	Frames    int // Add + AddInvalid calls
	Valid     int // frames with a decoded counter
	Invalid   int // frames without a marker
	Missing   int // counters never seen (net of late arrivals)
	Reordered int // counters that arrived after a later one
	Repeated  int // same counter as the previous frame
	Resets    int // forward jumps larger than MaxGap
	Freezes   int // pauses between distinct counters > FreezeThreshold
	MaxFreeze time.Duration
	// Span is the time between the first and the latest frame; Stalled
	// the time since the last distinct counter (a freeze still running).
	Span, Stalled time.Duration
	Last          uint16
	// Loss is Missing / (Valid - Repeated + Missing), 0 without data.
	Loss float64
}

func (s *Sequence) touch(at time.Duration) {
	if !s.haveTime {
		s.first, s.haveTime = at, true
	}
	if at > s.latest {
		s.latest = at
	}
}

// AddInvalid records a frame whose marker could not be decoded.
func (s *Sequence) AddInvalid(at time.Duration) {
	s.frames++
	s.invalid++
	s.touch(at)
}

// Add records a frame carrying counter v, rendered or received at time
// at (any monotonic origin).
func (s *Sequence) Add(v uint16, at time.Duration) {
	s.frames++
	s.valid++
	s.touch(at)
	thr := s.FreezeThreshold
	if thr <= 0 {
		thr = 200 * time.Millisecond
	}
	maxGap := s.MaxGap
	if maxGap <= 0 || maxGap > 0x7fff {
		maxGap = 1000
	}
	if !s.have {
		s.last, s.have, s.lastChange = v, true, at
		return
	}
	delta := int(v - s.last) // uint16 arithmetic wraps
	switch {
	case delta == 0:
		s.repeat++
		return
	case delta > 0x8000:
		// Older than the newest counter: a late frame. If it was counted
		// as missing, take it back.
		s.reordered++
		if s.missing > 0 {
			s.missing--
		}
		return
	case delta > maxGap:
		s.resets++
	default:
		s.missing += delta - 1
	}
	if d := at - s.lastChange; d > 0 {
		if d > s.maxFreeze {
			s.maxFreeze = d
		}
		if d > thr {
			s.freezes++
		}
	}
	s.last, s.lastChange = v, at
}

// Report returns the current summary.
func (s *Sequence) Report() SequenceReport {
	r := SequenceReport{
		Frames: s.frames, Valid: s.valid, Invalid: s.invalid, Missing: s.missing,
		Reordered: s.reordered, Repeated: s.repeat, Resets: s.resets,
		Freezes: s.freezes, MaxFreeze: s.maxFreeze, Last: s.last,
		Span: s.latest - s.first,
	}
	if s.have {
		r.Stalled = s.latest - s.lastChange
	}
	if den := s.valid - s.repeat + s.missing; den > 0 {
		r.Loss = float64(s.missing) / float64(den)
	}
	return r
}
