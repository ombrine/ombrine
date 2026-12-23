package vp9

import (
	"fmt"
	"sync"
	"sync/atomic"

	"browser/media/codec/video"
)

// The scheduler runs the jobs of a frame on the calling goroutine plus
// nworkers-1 persistent workers. Jobs:
//
//	P(t,r): entropy-parse superblock row r of tile column t
//	R(t,r): reconstruct it (needs P(t,r) and R(t,r-1), superblock by superblock)
//	L(r):   loop-filter superblock row r over the whole width (needs R(*,r)
//	        and R(*,r+1) up to the next superblock column, and L(r-1))
//
// A job is claimed only when every job it may wait for is already
// claimed (running or finished), so a claimed job never waits on an
// unclaimed one and the pipeline cannot deadlock with any number of
// goroutines. P(t,r) additionally needs R(t,r-ringLen) finished, which
// bounds the parsed-but-unreconstructed data per tile column.
type scheduler struct {
	nworkers int

	mu      sync.Mutex
	cond    *sync.Cond
	fs      *frameState
	quit    bool
	running int
	wg      sync.WaitGroup

	nextP, doneP []int // per tile column
	nextR, doneR []int
	finR         []bool // [t*sbRows+r]
	finL         []bool
	nextL, doneL int

	scratch []*workerScratch
}

func newScheduler(n int) *scheduler {
	if n < 1 {
		n = 1
	}
	s := &scheduler{nworkers: n}
	s.cond = sync.NewCond(&s.mu)
	s.scratch = make([]*workerScratch, n)
	for i := range s.scratch {
		s.scratch[i] = new(workerScratch)
	}
	for i := 1; i < n; i++ {
		s.wg.Add(1)
		go s.worker(i)
	}
	return s
}

// stop terminates the workers; the scheduler must be idle.
func (s *scheduler) stop() {
	s.mu.Lock()
	s.quit = true
	s.cond.Broadcast()
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *scheduler) worker(id int) {
	defer s.wg.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.quit {
		if s.fs == nil || !s.runOne(id) {
			s.cond.Wait()
		}
	}
}

type jobKind int

const (
	jobNone jobKind = iota
	jobParse
	jobRecon
	jobLF
)

// claim picks the next runnable job (called with s.mu held).
func (s *scheduler) claim() (jobKind, int, int) {
	fs := s.fs
	if fs.abort.Load() {
		return jobNone, 0, 0
	}
	// Loop filter first: it is the tail of the pipeline.
	if r := s.nextL; r < fs.sbRows {
		need := min(r+1, fs.sbRows-1)
		ok := true
		for t := 0; t < fs.tileCols; t++ {
			if s.nextR[t] <= need {
				ok = false
				break
			}
		}
		if ok {
			s.nextL++
			return jobLF, 0, r
		}
	}
	for t := 0; t < fs.tileCols; t++ {
		if r := s.nextR[t]; r < s.nextP[t] {
			s.nextR[t]++
			return jobRecon, t, r
		}
	}
	for t := 0; t < fs.tileCols; t++ {
		r := s.nextP[t]
		if r < fs.sbRows && s.doneP[t] == r && s.doneR[t] > r-fs.ringLen {
			s.nextP[t]++
			return jobParse, t, r
		}
	}
	return jobNone, 0, 0
}

// runOne claims and runs one job (s.mu held on entry and exit).
func (s *scheduler) runOne(id int) bool {
	k, t, r := s.claim()
	if k == jobNone {
		return false
	}
	fs := s.fs
	s.running++
	s.mu.Unlock()
	err := s.runJob(fs, id, k, t, r)
	s.mu.Lock()
	s.running--
	if err != nil {
		if err != errAbort {
			fs.fail(err)
		}
	}
	switch k {
	case jobParse:
		s.doneP[t]++
	case jobRecon:
		s.finR[t*fs.sbRows+r] = true
		for s.doneR[t] < fs.sbRows && s.finR[t*fs.sbRows+s.doneR[t]] {
			s.doneR[t]++
		}
	case jobLF:
		s.finL[r] = true
		for s.doneL < fs.sbRows && s.finL[s.doneL] {
			s.doneL++
		}
	}
	s.cond.Broadcast()
	return true
}

func (s *scheduler) runJob(fs *frameState, id int, k jobKind, t, r int) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = video.Corruptf("vp9: internal error: %v", p)
		}
	}()
	if fs.abort.Load() {
		return errAbort
	}
	switch k {
	case jobParse:
		return fs.tiles[t].parseRow(r)
	case jobRecon:
		if fs.h.bitDepth > 8 {
			reconRow[uint16](fs, s.scratch[id], fs.tiles[t], r)
		} else {
			reconRow[uint8](fs, s.scratch[id], fs.tiles[t], r)
		}
	case jobLF:
		if fs.h.bitDepth > 8 {
			lfRow[uint16](fs, r)
		} else {
			lfRow[uint8](fs, r)
		}
	}
	if fs.abort.Load() {
		return errAbort
	}
	return nil
}

// runFrame decodes the tiles of fs; it returns the number of bytes of
// the frame consumed (header included).
func (s *scheduler) runFrame(fs *frameState) (int, error) {
	s.mu.Lock()
	defer func() {
		s.fs = nil
		s.mu.Unlock()
	}()
	nt := fs.tileCols
	s.nextP = resizeInts(s.nextP, nt)
	s.doneP = resizeInts(s.doneP, nt)
	s.nextR = resizeInts(s.nextR, nt)
	s.doneR = resizeInts(s.doneR, nt)
	s.finR = resizeBools(s.finR, nt*fs.sbRows)
	s.finL = resizeBools(s.finL, fs.sbRows)
	s.nextL, s.doneL = 0, 0
	// Parse may run ringLen superblock rows ahead of reconstruction. The
	// coefficient buffers of a row can reach ~100 KB per superblock for
	// hostile streams, so wide frames get a shorter ring (at most ~512
	// buffered superblocks beyond the minimum of 3 rows).
	fs.ringLen = min(fs.sbRows, max(3, min(2*s.nworkers, 512/fs.sbCols)))
	for _, t := range fs.tiles[:nt] {
		// Keep the row buffers (and their capacity) across frames.
		if cap(t.ring) < fs.ringLen {
			t.ring = append(t.ring[:cap(t.ring)], make([]sbRowData, fs.ringLen-cap(t.ring))...)
		}
		t.ring = t.ring[:fs.ringLen]
	}
	s.fs = fs
	s.cond.Broadcast()
	for {
		// Done when every job has finished and returned (a job publishes
		// its last progress before it returns to the scheduler).
		if s.doneL == fs.sbRows && s.running == 0 {
			break
		}
		if fs.abort.Load() && s.running == 0 {
			break
		}
		if !s.runOne(0) {
			if s.running == 0 && !fs.abort.Load() {
				// Nothing runnable and nothing running: cannot happen
				// unless the dependency rules are broken.
				fs.fail(fmt.Errorf("vp9: scheduler stalled"))
				continue
			}
			s.cond.Wait()
		}
	}
	if fs.err != nil {
		return 0, fs.err
	}
	return fs.endPos, nil
}

func resizeInts(s []int, n int) []int {
	if cap(s) < n {
		return make([]int, n)
	}
	s = s[:n]
	for i := range s {
		s[i] = 0
	}
	return s
}

func resizeBools(s []bool, n int) []bool {
	if cap(s) < n {
		return make([]bool, n)
	}
	s = s[:n]
	for i := range s {
		s[i] = false
	}
	return s
}

// ---- superblock progress ----

func (fs *frameState) publish(p *atomic.Int32, v int32) {
	p.Store(v)
	if fs.waiters.Load() > 0 {
		fs.progMu.Lock()
		fs.progCond.Broadcast()
		fs.progMu.Unlock()
	}
}

// waitProg waits until *p >= v; false when the frame was aborted.
func (fs *frameState) waitProg(p *atomic.Int32, v int32) bool {
	if p.Load() >= v {
		return true
	}
	fs.progMu.Lock()
	fs.waiters.Add(1)
	for p.Load() < v && !fs.abort.Load() {
		fs.progCond.Wait()
	}
	fs.waiters.Add(-1)
	fs.progMu.Unlock()
	return p.Load() >= v
}

// wakeAll wakes the progress waiters (after an abort).
func (fs *frameState) wakeAll() {
	fs.progMu.Lock()
	fs.progCond.Broadcast()
	fs.progMu.Unlock()
}

// lfRow loop-filters superblock row r.
func lfRow[P pixel](fs *frameState, r int) {
	if fs.d.lf.level == 0 || fs.d.noLF {
		fs.publish(&fs.lfProg[r], int32(fs.sbCols))
		return
	}
	pl := planes[P](fs.buf)
	miRow := r * 8
	for c := 0; c < fs.sbCols; c++ {
		cc := min(c+1, fs.sbCols-1)
		if !fs.waitRecon(r, cc) {
			return
		}
		if r+1 < fs.sbRows && !fs.waitRecon(r+1, cc) {
			return
		}
		if r > 0 && !fs.waitProg(&fs.lfProg[r-1], int32(min(c+2, fs.sbCols))) {
			return
		}
		loopFilterSB(fs, pl, miRow, c*8)
		fs.publish(&fs.lfProg[r], int32(c+1))
	}
}

// waitRecon waits until superblock row r is reconstructed up to column
// sb (inclusive) in every tile column.
func (fs *frameState) waitRecon(r, sb int) bool {
	for t := 0; t < fs.tileCols; t++ {
		s0 := fs.colStart[t] >> 3
		s1 := (fs.colStart[t+1] + 7) >> 3
		if s0 > sb {
			break
		}
		if s1 <= s0 {
			continue
		}
		need := int32(min(sb, s1-1) - s0 + 1)
		if !fs.waitProg(&fs.reconProg[t*fs.sbRows+r], need) {
			return false
		}
	}
	return true
}
