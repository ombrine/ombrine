//go:build linux || ios

package android

import (
	"errors"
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
// BUFFERS carries per-buffer (addr, size) pairs with nfds=0, and old
// generations are unmapped only once the shell acknowledges a frame from
// a newer generation.
type frameBufferPool interface {
	alloc(c *conn, bw, bh, stride int, gen uint32) error
	pixelBuf(bi int) []byte
	onAck(gen uint32)
	close()
}

// Bounds on unacknowledged retired generations in mmapPool so rapid
// unacknowledged resizes cannot exhaust address space or RAM.
const (
	maxRetiredGens  = 8
	maxRetiredBytes = 256 << 20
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
	if p.cur != nil {
		if len(p.retired) >= maxRetiredGens || p.retiredBytes+p.curBytes > maxRetiredBytes {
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
	if p.cur != nil {
		p.retired = append(p.retired, retiredGen{gen: p.curGen, bufs: p.cur, bytes: p.curBytes})
		p.retiredBytes += p.curBytes
	}
	p.cur = bufs
	p.curGen = gen
	p.curBytes = totalSize

	e := new(enc).i32(bw).i32(bh).i32(stride).u32(gen).u32(numBuffers).i32(totalSize)
	for _, b := range bufs {
		addr := uint64(uintptr(unsafe.Pointer(&b[0])))
		e.u64(addr).u64(uint64(len(b)))
	}
	if !c.send(gBuffers, e.b) {
		return errClosed
	}
	return nil
}

func (p *mmapPool) pixelBuf(bi int) []byte {
	if bi < 0 || bi >= len(p.cur) {
		return nil
	}
	return p.cur[bi]
}

// onAck unmaps all retired generations strictly older than ackGen: once
// the shell has acknowledged a frame from ackGen, it no longer reads any
// earlier buffer set.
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

func (p *mmapPool) close() {
	for _, rg := range p.retired {
		for _, b := range rg.bufs {
			_ = syscall.Munmap(b)
		}
	}
	p.retired = nil
	p.retiredBytes = 0
	for _, b := range p.cur {
		_ = syscall.Munmap(b)
	}
	p.cur = nil
	p.curGen = 0
	p.curBytes = 0
}
