//go:build linux || ios

package android

import (
	"errors"
	"sync"
	"syscall"
	"unsafe"
)

// frameBufferPool manages the backing memory for Window's double-buffered
// frames and announces new generations via BUFFERS.
//
// On Android (memfdPool, memfd.go), frames live in a memfd sent over the
// socket via SCM_RIGHTS; the shell holds its own mapping, so Go unmaps
// the previous generation immediately on resize.
//
// On iOS (mmapPool, below), the Go engine and Swift shell share one
// address space. Frames are allocated outside the Go heap via anonymous
// MAP_PRIVATE syscall.Mmap so the Go GC never moves or frees them.
// BUFFERS carries per-buffer (addr, size) pairs with nfds=0. Old
// generations are unmapped only once the shell acknowledges a frame from
// a newer generation during a live connection; on disconnect, remaining
// mappings are left in place (bounded across reconnects) so in-flight
// Swift readers or retained CoreAnimation layers never fault.
type frameBufferPool interface {
	alloc(c *conn, bw, bh, stride int, gen uint32) error
	pixelBuf(bi int) []byte
	onAck(gen uint32)
	close()
}

// Bounds on unacknowledged retired generations and generations retained
// across disconnects in mmapPool so rapid unacknowledged resizes or
// reconnect loops cannot exhaust address space or RAM.
const (
	maxRetiredGens  = 8
	maxRetiredBytes = 256 << 20
)

var (
	retainedMu    sync.Mutex
	retainedGens  int
	retainedBytes int
	retainedBufs  [][]byte // kept mapped after disconnect; never unmapped in production
)

type retiredGen struct {
	gen   uint32
	bufs  [][]byte
	bytes int
}

// mmapPool allocates frame buffers outside the Go heap with anonymous
// syscall.Mmap (MAP_ANON | MAP_PRIVATE) for in-process iOS sharing.
type mmapPool struct {
	cur          [][]byte
	curGen       uint32
	curBytes     int
	retired      []retiredGen
	retiredBytes int
}

func newMmapPool() *mmapPool { return &mmapPool{} }

func (p *mmapPool) alloc(c *conn, bw, bh, stride int, gen uint32) error {
	bufSize := bh * stride
	totalSize := numBuffers * bufSize
	if bufSize <= 0 || totalSize <= 0 {
		return errors.New("android: invalid frame buffer size")
	}
	retainedMu.Lock()
	rGens, rBytes := retainedGens, retainedBytes
	retainedMu.Unlock()
	if rGens >= maxRetiredGens || (rBytes > 0 && rBytes+totalSize > maxRetiredBytes) {
		return errors.New("android: too many retained frame buffer generations")
	}
	if p.cur != nil {
		if rGens+len(p.retired) >= maxRetiredGens || rBytes+p.retiredBytes+p.curBytes > maxRetiredBytes {
			return errors.New("android: too many unacknowledged frame buffer generations")
		}
	}
	bufs := make([][]byte, numBuffers)
	for i := range bufs {
		mem, err := syscall.Mmap(-1, 0, bufSize, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
		if err != nil {
			for j := 0; j < i; j++ {
				_ = syscall.Munmap(bufs[j])
			}
			return err
		}
		bufs[i] = mem
	}

	e := new(enc).i32(bw).i32(bh).i32(stride).u32(gen).u32(numBuffers).i32(totalSize)
	for _, b := range bufs {
		addr := uint64(uintptr(unsafe.Pointer(&b[0])))
		e.u64(addr).u64(uint64(len(b)))
	}
	if !c.send(gBuffers, e.b) {
		// BUFFERS was never delivered over the closed socket, so the shell
		// cannot hold any reference to these newly mapped buffers.
		for _, b := range bufs {
			_ = syscall.Munmap(b)
		}
		return errClosed
	}

	if p.cur != nil {
		p.retired = append(p.retired, retiredGen{gen: p.curGen, bufs: p.cur, bytes: p.curBytes})
		p.retiredBytes += p.curBytes
	}
	p.cur = bufs
	p.curGen = gen
	p.curBytes = totalSize
	return nil
}

func (p *mmapPool) pixelBuf(bi int) []byte {
	if bi < 0 || bi >= len(p.cur) {
		return nil
	}
	return p.cur[bi]
}

// onAck unmaps all retired generations strictly older than ackGen: once
// the shell has acknowledged a frame from ackGen during a live
// connection, it no longer reads any earlier buffer set.
func (p *mmapPool) onAck(ackGen uint32) {
	if len(p.retired) == 0 {
		return
	}
	kept := p.retired[:0]
	for _, rg := range p.retired {
		if rg.gen < ackGen {
			for _, b := range rg.bufs {
				_ = syscall.Munmap(b)
			}
			p.retiredBytes -= rg.bytes
			continue
		}
		kept = append(kept, rg)
	}
	if len(kept) == 0 {
		p.retired = nil
		p.retiredBytes = 0
	} else {
		p.retired = kept
	}
}

// close detaches the pool on disconnect without unmapping its buffers.
// On iOS, Go and Swift share one address space; Swift (CoreAnimation,
// an in-progress snapshot copy, or a queued FRAME) may still read a
// previously announced buffer when the socket closes. Remaining
// mappings stay in place for the lifetime of the process (bounded
// across reconnects by maxRetiredGens / maxRetiredBytes) and are
// reclaimed by the OS on exit.
func (p *mmapPool) close() {
	if len(p.retired) == 0 && p.cur == nil {
		return
	}
	retainedMu.Lock()
	for _, rg := range p.retired {
		retainedBufs = append(retainedBufs, rg.bufs...)
		retainedGens++
		retainedBytes += rg.bytes
	}
	if p.cur != nil {
		retainedBufs = append(retainedBufs, p.cur...)
		retainedGens++
		retainedBytes += p.curBytes
	}
	retainedMu.Unlock()
	p.retired = nil
	p.retiredBytes = 0
	p.cur = nil
	p.curGen = 0
	p.curBytes = 0
}
