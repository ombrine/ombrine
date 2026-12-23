package engine

import (
	"context"
	"testing"
	"time"

	"browser/platform"
)

func TestTaskQueueRingFIFO(t *testing.T) {
	var q taskQueue
	// interleaved control and doc tasks keep their posting order (no flood:
	// fewer than docFloodLen doc tasks)
	for i := 0; i < 3000; i++ {
		gen := uint64(0)
		if i%3 != 0 {
			gen = 7
		}
		if !q.push(task{source: "networking", gen: gen, fn: nil}) {
			t.Fatal("dropped")
		}
	}
	var last uint64
	for i := 0; i < 3000; i++ {
		tk, ok := q.pop()
		if !ok || tk.seq <= last {
			t.Fatalf("pop %d: ok=%v seq=%d last=%d", i, ok, tk.seq, last)
		}
		last = tk.seq
	}
	if _, ok := q.pop(); ok || q.len() != 0 || len(q.perSource) != 0 {
		t.Fatalf("queue not empty: %d %v", q.len(), q.perSource)
	}
}

func TestTaskQueueFloodPolicy(t *testing.T) {
	var q taskQueue
	for i := 0; i < maxDocTasksPerSource; i++ {
		if !q.push(task{source: "networking", gen: 3}) {
			t.Fatalf("dropped doc task %d below the cap", i)
		}
	}
	if q.push(task{source: "networking", gen: 3}) {
		t.Fatal("doc task over the per-source cap accepted")
	}
	// another source still has room; input and control are never dropped
	if !q.push(task{source: "dom-manipulation", gen: 3}) {
		t.Fatal("other source dropped")
	}
	if !q.push(task{source: "rendering", gen: 0}) || !q.push(task{source: "user-interaction", gen: 0}) {
		t.Fatal("control/input task dropped")
	}
	// input first, then (flood) control ahead of the doc lane
	if tk, _ := q.pop(); tk.source != "user-interaction" {
		t.Fatalf("first pop %q", tk.source)
	}
	if tk, _ := q.pop(); tk.source != "rendering" || tk.gen != 0 {
		t.Fatalf("second pop %q gen %d", tk.source, tk.gen)
	}
	// O(1) pops: draining the flood is fast
	start := time.Now()
	n := 0
	for {
		if _, ok := q.pop(); !ok {
			break
		}
		n++
	}
	if n != maxDocTasksPerSource+1 {
		t.Fatalf("drained %d", n)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("draining %d tasks took %v", n, d)
	}
	if cap(q.doc.buf) > 1024 {
		t.Errorf("ring not shrunk after drain: cap %d", cap(q.doc.buf))
	}
}

// TestTaskFloodKeepsInputAndSnapshots: a page flooding its task queue
// cannot make the page drop or starve user input and snapshots.
func TestTaskFloodKeepsInputAndSnapshots(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:blank")
	release := make(chan struct{})
	started := make(chan struct{})
	tp.Page.post("dom-manipulation", func() { close(started); <-release })
	<-started
	var gen uint64
	// the loop is blocked in a task of the current document
	if ds := tp.Page.taskDoc.Load(); ds != nil {
		gen = ds.gen
	}
	if gen == 0 {
		gen = 1 << 40 // no document: tasks are stale and skipped, which is fine
	}
	for i := 0; i < maxDocTasksPerSource+10; i++ {
		tp.Page.postGen("networking", gen, func() {})
	}
	tp.SendInput(platform.KeyEvent{Key: "a", Down: true})
	queued := tp.Page.queueLen()
	close(release)
	if queued < maxDocTasksPerSource+1 {
		t.Fatalf("queued %d", queued)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := tp.Snapshot(false); err != nil {
		t.Fatalf("snapshot during flood: %v", err)
	}
	if !tp.Do(ctx, func(*Doc) {}) {
		t.Fatal("Do during flood failed")
	}
}
