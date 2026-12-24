//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"syscall"
	"unsafe"
)

// queue is one V4L2 buffer queue (OUTPUT or CAPTURE) with MMAP buffers.
type queue struct {
	dev     device
	typ     uint32
	mplane  bool
	name    string
	bufs    []*mbuf
	nplanes int // memory planes per buffer
	on      bool
	mapped  int // bytes mapped
}

type mbuf struct {
	planes [][]byte
	queued bool
}

// bufArg is a v4l2_buffer with its plane array in the same allocation, so
// the planes pointer stored in b.M stays valid as long as the argument
// itself (the GC does not move heap objects).
type bufArg struct {
	b      v4l2Buffer
	planes [maxPlanes]v4l2Plane
}

func (q *queue) prep(a *bufArg, idx int) {
	*a = bufArg{}
	a.b.Index = uint32(idx)
	a.b.Type = q.typ
	a.b.Memory = memoryMMAP
	if q.mplane {
		a.b.M = uintptr(unsafe.Pointer(&a.planes[0]))
		a.b.Length = maxPlanes
	}
}

// dqbuf is a validated dequeued buffer.
type dqbuf struct {
	idx   int
	flags uint32
	ts    v4l2Timeval
	data  [maxPlanes][]byte // payload of each plane (after data_offset)
}

func (q *queue) free() int {
	for i, b := range q.bufs {
		if !b.queued {
			return i
		}
	}
	return -1
}

func (q *queue) queuedCount() int {
	n := 0
	for _, b := range q.bufs {
		if b.queued {
			n++
		}
	}
	return n
}

// alloc requests count MMAP buffers and maps them. wantPlanes > 0 is the
// plane count the current format implies (multi-planar API only).
func (q *queue) alloc(count, wantPlanes int) error {
	q.release()
	count = max(1, min(count, maxBuffers))
	rb := v4l2Requestbuffers{Count: uint32(count), Type: q.typ, Memory: memoryMMAP}
	if err := q.dev.ioctl(vidiocReqbufs, unsafe.Pointer(&rb)); err != nil {
		return ioErr("VIDIOC_REQBUFS "+q.name, err)
	}
	n := rb.Count
	if n < 1 || n > maxBuffers {
		q.reqbufs0()
		return devErrf("VIDIOC_REQBUFS %s returned %d buffers", q.name, n)
	}
	q.nplanes = 0
	for i := 0; i < int(n); i++ {
		if err := q.mapBuffer(i, wantPlanes); err != nil {
			q.release()
			return err
		}
	}
	return nil
}

func (q *queue) mapBuffer(i, wantPlanes int) error {
	var a bufArg
	q.prep(&a, i)
	if err := q.dev.ioctl(vidiocQuerybuf, unsafe.Pointer(&a)); err != nil {
		return ioErr("VIDIOC_QUERYBUF "+q.name, err)
	}
	if a.b.Index != uint32(i) || a.b.Type != q.typ || a.b.Memory != memoryMMAP {
		return devErrf("VIDIOC_QUERYBUF %s: buffer %d came back as index %d type %d memory %d", q.name, i, a.b.Index, a.b.Type, a.b.Memory)
	}
	np := 1
	if q.mplane {
		np = int(a.b.Length)
		if np < 1 || np > maxPlanes || (wantPlanes > 0 && np != wantPlanes) {
			return devErrf("VIDIOC_QUERYBUF %s: %d planes (format has %d)", q.name, a.b.Length, wantPlanes)
		}
	}
	if q.nplanes == 0 {
		q.nplanes = np
	} else if np != q.nplanes {
		return devErrf("VIDIOC_QUERYBUF %s: buffer %d has %d planes, buffer 0 has %d", q.name, i, np, q.nplanes)
	}
	mb := &mbuf{planes: make([][]byte, np)}
	q.bufs = append(q.bufs, mb)
	for p := 0; p < np; p++ {
		var length, off uint32
		if q.mplane {
			length, off = a.planes[p].Length, uint32(a.planes[p].M)
		} else {
			length, off = a.b.Length, uint32(a.b.M)
		}
		if length == 0 || length > maxPlaneLen || q.mapped+int(length) > maxQueueMap {
			return devErrf("VIDIOC_QUERYBUF %s: plane length %d (queue total %d)", q.name, length, q.mapped)
		}
		m, err := q.dev.mmap(off, int(length))
		if err != nil {
			return ioErr("mmap "+q.name, err)
		}
		if len(m) != int(length) {
			_ = q.dev.munmap(m)
			return devErrf("mmap %s: got %d bytes, want %d", q.name, len(m), length)
		}
		mb.planes[p] = m
		q.mapped += int(length)
	}
	return nil
}

func (q *queue) reqbufs0() {
	rb := v4l2Requestbuffers{Count: 0, Type: q.typ, Memory: memoryMMAP}
	_ = q.dev.ioctl(vidiocReqbufs, unsafe.Pointer(&rb))
}

// release unmaps every buffer and frees them in the driver. The queue
// must be stopped.
func (q *queue) release() {
	if q.bufs == nil {
		return
	}
	for _, b := range q.bufs {
		for _, p := range b.planes {
			if p != nil {
				_ = q.dev.munmap(p)
			}
		}
	}
	q.bufs = nil
	q.mapped = 0
	q.nplanes = 0
	q.reqbufs0()
}

// qbuf queues buffer idx with the given payload sizes per plane.
func (q *queue) qbuf(idx int, used []int, ts v4l2Timeval, flags uint32) error {
	if idx < 0 || idx >= len(q.bufs) || q.bufs[idx].queued {
		return devErrf("qbuf %s: buffer %d not available", q.name, idx)
	}
	mb := q.bufs[idx]
	var a bufArg
	q.prep(&a, idx)
	a.b.Flags = flags
	a.b.Field = fieldNone
	a.b.Timestamp = ts
	if q.mplane {
		a.b.Length = uint32(q.nplanes)
		for p := 0; p < q.nplanes; p++ {
			a.planes[p].Length = uint32(len(mb.planes[p]))
			if p < len(used) {
				a.planes[p].Bytesused = uint32(used[p])
			}
		}
	} else {
		a.b.Length = uint32(len(mb.planes[0]))
		if len(used) > 0 {
			a.b.Bytesused = uint32(used[0])
		}
	}
	if err := q.dev.ioctl(vidiocQbuf, unsafe.Pointer(&a)); err != nil {
		return ioErr("VIDIOC_QBUF "+q.name, err)
	}
	mb.queued = true
	return nil
}

// dqbuf dequeues one buffer without blocking: errAgain when none is ready,
// errPipe after the LAST buffer.
func (q *queue) dqbuf() (dqbuf, error) {
	var a bufArg
	q.prep(&a, 0)
	if err := q.dev.ioctl(vidiocDqbuf, unsafe.Pointer(&a)); err != nil {
		switch err {
		case syscall.EAGAIN:
			return dqbuf{}, errAgain
		case syscall.EPIPE:
			return dqbuf{}, errPipe
		}
		return dqbuf{}, ioErr("VIDIOC_DQBUF "+q.name, err)
	}
	idx := int(a.b.Index)
	if a.b.Index >= uint32(len(q.bufs)) || a.b.Type != q.typ {
		return dqbuf{}, devErrf("VIDIOC_DQBUF %s: index %d type %d", q.name, a.b.Index, a.b.Type)
	}
	mb := q.bufs[idx]
	if !mb.queued {
		return dqbuf{}, devErrf("VIDIOC_DQBUF %s: buffer %d was not queued", q.name, idx)
	}
	mb.queued = false
	r := dqbuf{idx: idx, flags: a.b.Flags, ts: a.b.Timestamp}
	if q.mplane {
		if int(a.b.Length) != q.nplanes {
			return r, devErrf("VIDIOC_DQBUF %s: %d planes, want %d", q.name, a.b.Length, q.nplanes)
		}
		for p := 0; p < q.nplanes; p++ {
			used, off := a.planes[p].Bytesused, a.planes[p].DataOffset
			if uint64(used) > uint64(len(mb.planes[p])) || off > used {
				return r, devErrf("VIDIOC_DQBUF %s: plane %d bytesused %d data_offset %d length %d", q.name, p, used, off, len(mb.planes[p]))
			}
			r.data[p] = mb.planes[p][off:used:used]
		}
	} else {
		used := a.b.Bytesused
		if uint64(used) > uint64(len(mb.planes[0])) {
			return r, devErrf("VIDIOC_DQBUF %s: bytesused %d length %d", q.name, used, len(mb.planes[0]))
		}
		r.data[0] = mb.planes[0][:used:used]
	}
	return r, nil
}

func (q *queue) streamOn() error {
	if err := streamOn(q.dev, q.typ); err != nil {
		return err
	}
	q.on = true
	return nil
}

// streamOff stops the queue; the driver returns every buffer.
func (q *queue) streamOff() error {
	err := streamOff(q.dev, q.typ)
	q.on = false
	for _, b := range q.bufs {
		b.queued = false
	}
	return err
}
