package rtc

import (
	"sync"
	"sync/atomic"
)

// BufferSize is the capacity of a pooled packet buffer: one Ethernet MTU.
// WebRTC keeps datagrams below about 1200 bytes; a socket reader drops
// datagrams that fill the whole buffer (possibly truncated).
const BufferSize = 1500

// Buffer is a pooled, reference-counted packet buffer. The holder of the
// last reference calls Release; after that the buffer must not be touched.
// Retain adds a reference when a packet is handed to two consumers.
type Buffer struct {
	data [BufferSize]byte
	n    int
	refs atomic.Int32
}

var bufferPool = sync.Pool{New: func() any { return new(Buffer) }}

// GetBuffer returns an empty buffer holding one reference.
func GetBuffer() *Buffer {
	b := bufferPool.Get().(*Buffer)
	b.n = 0
	b.refs.Store(1)
	return b
}

// Space returns the whole backing array, for reading a datagram into.
func (b *Buffer) Space() []byte { return b.data[:] }

// SetLen sets the length of the valid data (clamped to BufferSize).
func (b *Buffer) SetLen(n int) {
	if n < 0 {
		n = 0
	}
	if n > BufferSize {
		n = BufferSize
	}
	b.n = n
}

// Bytes returns the valid data.
func (b *Buffer) Bytes() []byte { return b.data[:b.n] }

// Len returns the length of the valid data.
func (b *Buffer) Len() int { return b.n }

// Retain adds a reference.
func (b *Buffer) Retain() { b.refs.Add(1) }

// Release drops a reference; the last one returns the buffer to the pool.
// Extra releases are ignored (the buffer is not recycled twice).
func (b *Buffer) Release() {
	if b == nil {
		return
	}
	for {
		r := b.refs.Load()
		if r <= 0 {
			return
		}
		if b.refs.CompareAndSwap(r, r-1) {
			if r == 1 {
				bufferPool.Put(b)
			}
			return
		}
	}
}
