package vp8

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// Multi-threaded frame decoding.
//
// A frame is split into row jobs, claimed in this order by up to
// Options.Threads goroutines (the caller included):
//
//	M(0) P(0) R(0) M(1) P(1) R(1) ...
//
//	M(r) parses the modes of row r from the first partition (after M(r-1)).
//	P(r) decodes the tokens of row r into a ring of coefficient rows: macro-
//	     block c needs M(r), P(r-1) past c (above token contexts), P(r-n)
//	     finished (rows r and r-n share token partition r mod n) and R(r-ring)
//	     finished (ring slot reuse).
//	R(r) reconstructs row r: macroblock c needs P(r) past c and R(r-1) past
//	     c+1 (above-right pixels); behind itself it loop-filters row r-1
//	     (macroblock c-1 after reconstructing c, needing L(r-2) past c), so
//	     intra prediction always reads unfiltered pixels as in libvpx.
//
// Every job waits only on jobs claimed before it, so the earliest
// unfinished job can always run: no deadlock. Progress is published per
// macroblock with atomics; waiters sleep on a condition variable.

type scheduler struct {
	workers int
	scratch []*predScratch
	ring    [][]mbCoeffs
}

func newScheduler(n int) *scheduler {
	s := &scheduler{workers: n}
	for i := 0; i < n; i++ {
		s.scratch = append(s.scratch, &predScratch{})
	}
	return s
}

// frameSync holds the per-frame progress counters.
type frameSync struct {
	mu    sync.Mutex
	cond  *sync.Cond
	nwait atomic.Int32
	abort atomic.Bool

	modes, toks, recon, lf []atomic.Int32
}

// wait blocks until *p >= need; it returns false when the frame aborted.
func (s *frameSync) wait(p *atomic.Int32, need int32) bool {
	if p.Load() >= need {
		return true
	}
	s.mu.Lock()
	s.nwait.Add(1)
	for p.Load() < need && !s.abort.Load() {
		s.cond.Wait()
	}
	s.nwait.Add(-1)
	s.mu.Unlock()
	return !s.abort.Load()
}

func (s *frameSync) publish(p *atomic.Int32, v int32) {
	p.Store(v)
	if s.nwait.Load() > 0 {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	}
}

func (s *frameSync) fail() {
	s.abort.Store(true)
	s.mu.Lock()
	s.cond.Broadcast()
	s.mu.Unlock()
}

// run decodes fs with the worker pool. A panic in a worker is re-raised
// on the calling goroutine (where video.Guard recovers it).
func (s *scheduler) run(fs *frameState) {
	rows, cols := fs.mbRows, fs.mbCols
	ringLen := min(max(2*s.workers, 2), 16)
	if ringLen > rows {
		ringLen = rows
	}
	if len(s.ring) < ringLen || (len(s.ring) > 0 && len(s.ring[0]) != cols) {
		s.ring = make([][]mbCoeffs, ringLen)
		for i := range s.ring {
			s.ring[i] = make([]mbCoeffs, cols)
		}
	}
	ringLen = len(s.ring)
	if ringLen > rows {
		ringLen = rows
	}
	sy := &frameSync{
		modes: make([]atomic.Int32, rows),
		toks:  make([]atomic.Int32, rows),
		recon: make([]atomic.Int32, rows),
		lf:    make([]atomic.Int32, rows),
	}
	sy.cond = sync.NewCond(&sy.mu)
	var next atomic.Int32
	njobs := int32(3 * rows)
	var wg sync.WaitGroup
	var panicMu sync.Mutex
	var panicVal any
	work := func(scr *predScratch) {
		defer func() {
			if r := recover(); r != nil {
				panicMu.Lock()
				if panicVal == nil {
					panicVal = r
				}
				panicMu.Unlock()
				sy.fail()
			}
		}()
		for {
			j := next.Add(1) - 1
			if j >= njobs || sy.abort.Load() {
				return
			}
			r := int(j / 3)
			switch j % 3 {
			case 0:
				if r > 0 && !sy.wait(&sy.modes[r-1], int32(cols)) {
					return
				}
				fs.parseModes(r)
				sy.publish(&sy.modes[r], int32(cols))
			case 1:
				if !s.tokensRow(fs, sy, r, ringLen) {
					return
				}
			case 2:
				if !s.reconRow(fs, sy, scr, r, ringLen) {
					return
				}
			}
		}
	}
	n := s.workers
	if n > int(njobs) {
		n = int(njobs)
	}
	wg.Add(n - 1)
	for i := 1; i < n; i++ {
		go func(scr *predScratch) {
			defer wg.Done()
			work(scr)
		}(s.scratch[i])
	}
	work(s.scratch[0])
	wg.Wait()
	if panicVal != nil {
		// Leave the ring clean for the next frame.
		for i := range s.ring {
			for c := range s.ring[i] {
				s.ring[i][c] = mbCoeffs{}
			}
		}
		panic(fmt.Sprintf("vp8 worker: %v", panicVal))
	}
}

func (s *scheduler) tokensRow(fs *frameState, sy *frameSync, r, ringLen int) bool {
	cols := fs.mbCols
	np := fs.h.numPartitions
	if !sy.wait(&sy.modes[r], int32(cols)) {
		return false
	}
	if r >= np && !sy.wait(&sy.toks[r-np], int32(cols)) {
		return false
	}
	if r >= ringLen && !sy.wait(&sy.recon[r-ringLen], int32(cols)) {
		return false
	}
	br := &fs.parts[r&(np-1)]
	row := s.ring[r%ringLen]
	var left [9]uint8
	for c := 0; c < cols; c++ {
		if r > 0 && !sy.wait(&sy.toks[r-1], int32(c+1)) {
			return false
		}
		fs.tokensMB(br, r, c, &left, &row[c])
		sy.publish(&sy.toks[r], int32(c+1))
	}
	return true
}

func (s *scheduler) reconRow(fs *frameState, sy *frameSync, scr *predScratch, r, ringLen int) bool {
	cols := fs.mbCols
	row := s.ring[r%ringLen]
	for c := 0; c < cols; c++ {
		if !sy.wait(&sy.toks[r], int32(c+1)) {
			return false
		}
		if r > 0 && !sy.wait(&sy.recon[r-1], int32(min(c+2, cols))) {
			return false
		}
		fs.reconMB(scr, r, c, &row[c])
		sy.publish(&sy.recon[r], int32(c+1))
		if fs.filter && r > 0 && c > 0 {
			if r > 1 && !sy.wait(&sy.lf[r-2], int32(min(c+1, cols))) {
				return false
			}
			fs.filterMB(r-1, c-1)
			sy.publish(&sy.lf[r-1], int32(c))
		}
	}
	if !fs.filter {
		return true
	}
	if r > 0 {
		if r > 1 && !sy.wait(&sy.lf[r-2], int32(cols)) {
			return false
		}
		fs.filterMB(r-1, cols-1)
		sy.publish(&sy.lf[r-1], int32(cols))
	}
	if r == fs.mbRows-1 {
		for c := 0; c < cols; c++ {
			fs.filterMB(r, c)
		}
		sy.publish(&sy.lf[r], int32(cols))
	}
	return true
}
