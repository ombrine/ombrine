package srtp

// table is a bounded map from SSRC to per-stream state with
// least-recently-used eviction. Lookups and touches do not allocate; an
// insertion allocates the entry (once per new SSRC, and only after the
// packet that introduced it authenticated).
type table[T any] struct {
	m          map[uint32]*entry[T]
	head, tail *entry[T] // head = most recently used
	max        int
	noEvict    bool      // refuse new entries when full (prevents TX nonce reuse)
	last       *entry[T] // one-entry cache for the common single-stream case
}

type entry[T any] struct {
	ssrc       uint32
	prev, next *entry[T]
	v          T
}

func (t *table[T]) init(max int) {
	t.m = make(map[uint32]*entry[T])
	t.max = max
}

func (t *table[T]) len() int { return len(t.m) }

// get returns the state of ssrc (nil if absent) and marks it used.
func (t *table[T]) get(ssrc uint32) *T {
	if e := t.last; e != nil && e.ssrc == ssrc {
		return &e.v
	}
	e := t.m[ssrc]
	if e == nil {
		return nil
	}
	t.touch(e)
	t.last = e
	return &e.v
}

func (t *table[T]) touch(e *entry[T]) {
	if t.head == e {
		return
	}
	t.unlink(e)
	t.pushFront(e)
}

func (t *table[T]) unlink(e *entry[T]) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		t.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		t.tail = e.prev
	}
	e.prev, e.next = nil, nil
}

func (t *table[T]) pushFront(e *entry[T]) {
	e.next = t.head
	e.prev = nil
	if t.head != nil {
		t.head.prev = e
	}
	t.head = e
	if t.tail == nil {
		t.tail = e
	}
}

// add inserts ssrc (which must be absent) and returns its zero state and
// whether an older entry was evicted to make room. When noEvict is set and
// the table is full, it returns (nil, false).
func (t *table[T]) add(ssrc uint32) (v *T, evicted bool) {
	if len(t.m) >= t.max {
		if t.noEvict {
			return nil, false
		}
		victim := t.tail
		if victim == nil {
			return nil, false
		}
		t.unlink(victim)
		delete(t.m, victim.ssrc)
		if t.last == victim {
			t.last = nil
		}
		evicted = true
	}
	e := &entry[T]{ssrc: ssrc}
	t.m[ssrc] = e
	t.pushFront(e)
	t.last = e
	return &e.v, evicted
}

// remove drops ssrc if present.
func (t *table[T]) remove(ssrc uint32) {
	e := t.m[ssrc]
	if e == nil {
		return
	}
	t.unlink(e)
	delete(t.m, ssrc)
	if t.last == e {
		t.last = nil
	}
}

// window is a sliding replay window over 64-bit packet indexes (RFC 3711
// section 3.3.2): bit i of bits is set when index top-i was accepted.
type window struct {
	top  uint64
	bits []uint64
	size uint64 // window width in packets (len(bits)*64 >= size)
	init bool
}

func newWindow(size int) window {
	return window{bits: make([]uint64, (size+63)/64), size: uint64(size)}
}

// check reports whether idx may be accepted (not seen, not too old). It
// does not modify the window.
func (w *window) check(idx uint64) bool {
	if !w.init || idx > w.top {
		return true
	}
	d := w.top - idx
	if d >= w.size {
		return false
	}
	return w.bits[d/64]&(1<<(d%64)) == 0
}

// accept records idx (after check and authentication succeeded).
func (w *window) accept(idx uint64) {
	if !w.init {
		w.init = true
		w.top = idx
		clear(w.bits)
		w.bits[0] = 1
		return
	}
	if idx > w.top {
		w.shift(idx - w.top)
		w.top = idx
		w.bits[0] |= 1
		return
	}
	d := w.top - idx
	if d < w.size {
		w.bits[d/64] |= 1 << (d % 64)
	}
}

// shift moves the window forward by n packets.
func (w *window) shift(n uint64) {
	nw := uint64(len(w.bits))
	if n >= nw*64 {
		clear(w.bits)
		return
	}
	words, bits := n/64, n%64
	if words > 0 {
		for i := nw - 1; i >= words; i-- {
			w.bits[i] = w.bits[i-words]
		}
		for i := uint64(0); i < words; i++ {
			w.bits[i] = 0
		}
	}
	if bits > 0 {
		for i := nw - 1; i > 0; i-- {
			w.bits[i] = w.bits[i]<<bits | w.bits[i-1]>>(64-bits)
		}
		w.bits[0] <<= bits
	}
}
