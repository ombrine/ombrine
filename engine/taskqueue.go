package engine

import (
	"fmt"
	"os"
)

// The page task queue (Page.postGen / Page.pop).
//
// Tasks are kept in three lanes, each a ring buffer with O(1) push/pop:
//
//   - input: "user-interaction" tasks (mouse, wheel, keys, IME). Run first,
//     never dropped.
//   - control: page-level tasks (gen 0): navigation, Do/Eval, snapshots and
//     screenshots, resize, visibility, navigation responses. Never dropped.
//   - doc: tasks posted by documents (gen != 0): networking completions,
//     DOM manipulation, timers' companions, script-posted work. Capped per
//     task source; a task over its cap is dropped and logged.
//
// control and doc tasks run in posting order (sequence numbers), except
// while a flood of document tasks is queued (more than docFloodLen): then
// control tasks go first so a runaway page cannot starve browser control
// (Snapshot used to time out with "page closed" behind 100000 tasks).

const (
	// maxDocTasksPerSource caps the queued document tasks of one task
	// source; maxDocTasks caps them all together.
	maxDocTasksPerSource = 50000
	maxDocTasks          = 150000
	// docFloodLen is the doc-lane length past which control tasks are
	// no longer ordered behind document tasks.
	docFloodLen = 2048
)

type task struct {
	source string
	gen    uint64 // document generation; 0 = page-level task
	fn     func()
	seq    uint64 // posting order (control vs doc lane)
}

// taskRing is a FIFO ring buffer of tasks.
type taskRing struct {
	buf  []task
	head int
	n    int
}

func (r *taskRing) len() int { return r.n }

func (r *taskRing) push(t task) {
	if r.n == len(r.buf) {
		r.resize(max(16, 2*len(r.buf)))
	}
	r.buf[(r.head+r.n)%len(r.buf)] = t
	r.n++
}

// pushFront queues t ahead of every task of r.
func (r *taskRing) pushFront(t task) {
	if r.n == len(r.buf) {
		r.resize(max(16, 2*len(r.buf)))
	}
	r.head = (r.head - 1 + len(r.buf)) % len(r.buf)
	r.buf[r.head] = t
	r.n++
}

// peek returns the oldest task; r must not be empty.
func (r *taskRing) peek() *task { return &r.buf[r.head] }

func (r *taskRing) pop() task {
	t := r.buf[r.head]
	r.buf[r.head] = task{}
	r.head = (r.head + 1) % len(r.buf)
	r.n--
	if r.n == 0 {
		r.head = 0
	}
	// give the memory of a drained flood back
	if len(r.buf) > 1024 && r.n < len(r.buf)/8 {
		r.resize(len(r.buf) / 4)
	}
	return t
}

func (r *taskRing) resize(size int) {
	nb := make([]task, size)
	for i := 0; i < r.n; i++ {
		nb[i] = r.buf[(r.head+i)%len(r.buf)]
	}
	r.buf, r.head = nb, 0
}

// taskQueue is the page's task queue; guarded by Page.mu.
type taskQueue struct {
	input, control, doc taskRing
	seq                 uint64
	perSource           map[string]int // queued doc-lane tasks by source
	dropped             uint64
	frozen              bool // Page.Abandon: document tasks are discarded
}

func (q *taskQueue) len() int { return q.input.len() + q.control.len() + q.doc.len() }

// push queues t; it reports false when t was dropped (doc-lane cap).
func (q *taskQueue) push(t task) bool {
	q.seq++
	t.seq = q.seq
	switch {
	case t.source == "user-interaction":
		q.input.push(t)
	case t.gen == 0:
		q.control.push(t)
	case q.frozen:
		return false
	default:
		if q.perSource == nil {
			q.perSource = map[string]int{}
		}
		if q.perSource[t.source] >= maxDocTasksPerSource || q.doc.len() >= maxDocTasks {
			q.dropped++
			if q.dropped&(q.dropped-1) == 0 { // log the 1st, 2nd, 4th, ... drop
				fmt.Fprintf(os.Stderr, "engine: task queue flooded (%d %q tasks queued, %d document tasks); dropped %d document task(s)\n",
					q.perSource[t.source], t.source, q.doc.len(), q.dropped)
			}
			return false
		}
		q.perSource[t.source]++
		q.doc.push(t)
	}
	return true
}

// pushUrgent queues the page-level task t ahead of every queued control
// and document task (input tasks still run first): sequence 0 is older
// than any document task (Page.postUrgent).
func (q *taskQueue) pushUrgent(t task) {
	t.gen, t.seq = 0, 0
	q.control.pushFront(t)
}

func (q *taskQueue) pop() (task, bool) {
	if q.input.len() > 0 {
		return q.input.pop(), true
	}
	c, d := q.control.len() > 0, q.doc.len() > 0
	if c && (!d || q.doc.len() > docFloodLen || q.control.peek().seq < q.doc.peek().seq) {
		return q.control.pop(), true
	}
	if d {
		t := q.doc.pop()
		if n := q.perSource[t.source] - 1; n > 0 {
			q.perSource[t.source] = n
		} else {
			delete(q.perSource, t.source)
		}
		return t, true
	}
	return task{}, false
}

func (q *taskQueue) reset() { *q = taskQueue{} }

// freeze discards the queued document tasks and refuses later ones.
func (q *taskQueue) freeze() {
	q.frozen = true
	q.doc = taskRing{}
	q.perSource = nil
}
