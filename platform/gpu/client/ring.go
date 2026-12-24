package client

// Shared-memory allocators. Pure bookkeeping (no I/O), unit-tested on
// every OS.

// ringAlign aligns upload allocations (cache lines; any GL alignment).
const ringAlign = 64

func alignUp(n uint32) uint32 { return (n + ringAlign - 1) &^ (ringAlign - 1) }

// ringEntry is one upload allocation, freed in FIFO order.
type ringEntry struct {
	end   uint32 // ring head after the allocation
	span  uint32 // bytes consumed, including a skipped tail on wrap-around
	owner uint32 // context id
	seq   uint64 // socket message that carries the commands using it; 0: not sent yet
}

// ring is the upload ring: the browser allocates at head, the helper
// consumes messages in order, and an allocation is free once the reply to
// an OpReply sent in a message at or after its own has arrived (the helper
// processes messages in order).
type ring struct {
	size, head, tail, used uint32
	q                      []ringEntry
	qi                     int // index of the oldest live entry in q
}

func newRing(size uint32) ring { return ring{size: size} }

// alloc reserves n bytes (rounded up to ringAlign) for owner, contiguous.
func (r *ring) alloc(n, owner uint32) (uint32, bool) {
	if n == 0 || n > r.size {
		return 0, false
	}
	n = alignUp(n)
	if n > r.size {
		return 0, false
	}
	if r.used == 0 {
		r.head, r.tail = 0, 0
	}
	var off, span uint32
	switch {
	case r.used == r.size:
		return 0, false
	case r.head >= r.tail: // free: [head, size) and [0, tail)
		if r.size-r.head >= n {
			off, span = r.head, n
		} else if r.tail >= n {
			off, span = 0, r.size-r.head+n
		} else {
			return 0, false
		}
	default: // free: [head, tail)
		if r.tail-r.head < n {
			return 0, false
		}
		off, span = r.head, n
	}
	r.head = off + n
	if r.head == r.size {
		r.head = 0
	}
	r.used += span
	if r.qi > 0 && r.qi == len(r.q) {
		r.q, r.qi = r.q[:0], 0
	}
	r.q = append(r.q, ringEntry{end: r.head, span: span, owner: owner})
	return off, true
}

// markSent assigns message seq to owner's unsent allocations.
func (r *ring) markSent(owner uint32, seq uint64) {
	for i := r.qi; i < len(r.q); i++ {
		if r.q[i].owner == owner && r.q[i].seq == 0 {
			r.q[i].seq = seq
		}
	}
}

// complete frees the allocations carried by messages up to seq, in order;
// it stops at the first unsent one. It reports whether space was freed.
func (r *ring) complete(seq uint64) bool {
	freed := false
	for r.qi < len(r.q) {
		e := r.q[r.qi]
		if e.seq == 0 || e.seq > seq {
			break
		}
		r.tail = e.end
		r.used -= e.span
		r.qi++
		freed = true
	}
	if r.qi == len(r.q) {
		r.q, r.qi = r.q[:0], 0
	}
	return freed
}

// front returns the oldest live allocation.
func (r *ring) front() (ringEntry, bool) {
	if r.qi >= len(r.q) {
		return ringEntry{}, false
	}
	return r.q[r.qi], true
}

// abandon gives owner's unsent allocations (a closed context) seq, so
// that they are freed with the messages already sent.
func (r *ring) abandon(owner uint32, seq uint64) {
	if seq == 0 {
		seq = 1
	}
	r.markSent(owner, seq)
}

// dlInterval is one download allocation (offsets relative to the area).
type dlInterval struct{ off, n, owner uint32 }

// maxDownloads bounds live download allocations.
const maxDownloads = 4096

// dlAlloc is a first-fit allocator over the download area.
type dlAlloc struct {
	size uint32
	iv   []dlInterval // sorted by off
}

func (d *dlAlloc) alloc(n, owner uint32) (uint32, bool) {
	if n == 0 || n > d.size || len(d.iv) >= maxDownloads {
		return 0, false
	}
	n = alignUp(n)
	if n > d.size {
		return 0, false
	}
	at := uint32(0)
	for i, v := range d.iv {
		if v.off-at >= n {
			d.iv = append(d.iv, dlInterval{})
			copy(d.iv[i+1:], d.iv[i:])
			d.iv[i] = dlInterval{at, n, owner}
			return at, true
		}
		at = v.off + v.n
	}
	if d.size-at < n {
		return 0, false
	}
	d.iv = append(d.iv, dlInterval{at, n, owner})
	return at, true
}

// free releases the allocation at off.
func (d *dlAlloc) free(off uint32) {
	for i, v := range d.iv {
		if v.off == off {
			d.iv = append(d.iv[:i], d.iv[i+1:]...)
			return
		}
	}
}

// freeOwner releases every allocation of owner.
func (d *dlAlloc) freeOwner(owner uint32) {
	j := 0
	for _, v := range d.iv {
		if v.owner != owner {
			d.iv[j] = v
			j++
		}
	}
	d.iv = d.iv[:j]
}
