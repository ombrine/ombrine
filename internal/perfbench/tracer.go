//go:build linux

package perfbench

import (
	"context"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// loopTracer implements engine.Tracer: it locks the page's event-loop
// goroutine to its thread (so the thread's CPU time is the main-thread
// CPU) and sums exclusive wall time per span on that thread.
type loopTracer struct {
	tid atomic.Int32

	mu    sync.Mutex
	stack []spanFrame
	excl  map[string]time.Duration

	// labels: while the loop runs a task, its goroutine carries the pprof
	// label task=<outermost span> (instrumented runs; goroutines started
	// by the task inherit it), so profile samples can be attributed to
	// the task that caused them (layout forced by script vs rendering).
	labels  bool
	labelCx map[string]context.Context
}

type spanFrame struct {
	name  string
	start time.Time
	child time.Duration
}

func newLoopTracer() *loopTracer { return &loopTracer{excl: map[string]time.Duration{}} }

// taskName folds span names with variable suffixes.
func taskName(span string) string {
	if strings.HasPrefix(span, "dispatch ") || strings.HasPrefix(span, "contenteditable ") {
		return span[:strings.IndexByte(span, ' ')]
	}
	return span
}

// setTask sets (name != "") or clears the loop goroutine's task label;
// called on the loop goroutine with t.mu held.
func (t *loopTracer) setTask(name string) {
	if !t.labels {
		return
	}
	if name == "" {
		pprof.SetGoroutineLabels(context.Background())
		return
	}
	cx, ok := t.labelCx[name]
	if !ok {
		if t.labelCx == nil {
			t.labelCx = map[string]context.Context{}
		}
		if len(t.labelCx) >= 100 {
			name = "other"
		}
		cx = pprof.WithLabels(context.Background(), pprof.Labels("task", name))
		t.labelCx[name] = cx
	}
	pprof.SetGoroutineLabels(cx)
}

func (t *loopTracer) LoopStart() {
	runtime.LockOSThread()
	t.tid.Store(int32(syscall.Gettid()))
}

func (t *loopTracer) onLoop() bool {
	id := t.tid.Load()
	return id != 0 && int32(syscall.Gettid()) == id
}

func (t *loopTracer) Begin(span string) {
	if span == "event loop" || !t.onLoop() {
		return
	}
	t.mu.Lock()
	t.stack = append(t.stack, spanFrame{name: span, start: time.Now()})
	if len(t.stack) == 1 {
		t.setTask(taskName(span))
	}
	t.mu.Unlock()
}

func (t *loopTracer) End(span string) {
	if span == "event loop" || !t.onLoop() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.stack)
	if n == 0 {
		return
	}
	fr := t.stack[n-1]
	t.stack = t.stack[:n-1]
	if n == 1 {
		t.setTask("")
	}
	d := time.Since(fr.start)
	name := taskName(fr.name)
	if _, ok := t.excl[name]; !ok && len(t.excl) >= 100 {
		name = "other"
	}
	t.excl[name] += d - fr.child
	if n > 1 {
		t.stack[n-2].child += d
	}
}

// mainCPU is the loop thread's CPU time (0 before LoopStart).
func (t *loopTracer) mainCPU() time.Duration {
	id := t.tid.Load()
	if id == 0 {
		return 0
	}
	c, _ := threadCPU(syscall.Getpid(), int(id))
	return c
}

func (t *loopTracer) spans() map[string]float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]float64{}
	for k, v := range t.excl {
		if v >= time.Millisecond {
			out[k] = ms(v)
		}
	}
	return out
}
