package webcodecs

import "sync"

// Worker runs jobs in order, one at a time, on a goroutine that exists
// only while jobs are queued: an idle codec holds no goroutine, so a
// codec object script dropped can be garbage collected even though its
// jobs' closures reference it.
type Worker struct {
	mu      sync.Mutex
	jobs    []func()
	running bool
	closed  bool
}

// MaxWorkerJobs bounds the queued jobs of one worker (the bindings bound
// their control queues well below it).
const MaxWorkerJobs = 1 << 14

// Do queues fn; false when the worker is closed or full.
func (w *Worker) Do(fn func()) bool {
	w.mu.Lock()
	if w.closed || len(w.jobs) >= MaxWorkerJobs {
		w.mu.Unlock()
		return false
	}
	w.jobs = append(w.jobs, fn)
	start := !w.running
	w.running = true
	w.mu.Unlock()
	if start {
		go w.run()
	}
	return true
}

func (w *Worker) run() {
	for {
		w.mu.Lock()
		if len(w.jobs) == 0 {
			w.running = false
			w.jobs = nil
			w.mu.Unlock()
			return
		}
		fn := w.jobs[0]
		w.jobs[0] = nil
		w.jobs = w.jobs[1:]
		w.mu.Unlock()
		fn()
	}
}

// Close drops queued jobs that have not started and refuses new ones;
// last (when non-nil) still runs after the current job, on the worker,
// to release codec resources.
func (w *Worker) Close(last func()) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.jobs = w.jobs[:0]
	if last != nil {
		w.jobs = append(w.jobs, last)
	}
	start := !w.running && last != nil
	w.running = w.running || start
	w.mu.Unlock()
	if start {
		go w.run()
	}
}
