//go:build linux

package wayland

import (
	"fmt"
	"image"
	"syscall"

	"browser/platform/internal/pixconv"
	"browser/platform/internal/shmfile"
)

// createAnonFile returns an anonymous, close-on-exec file of the given
// size (a memfd sealed against shrinking when the kernel allows).
func createAnonFile(size int) (int, error) {
	fd, err := shmfile.Create(size, false)
	if err != nil {
		return -1, fmt.Errorf("wayland: %w", err)
	}
	return fd, nil
}

// Limits on buffer sizes (a hostile configure must not make us allocate
// unbounded memory).
const (
	maxBufferDim    = 16384
	maxBufferPixels = 64 << 20
)

// shmBuffer is one wl_buffer backed by its own wl_shm_pool and mapping.
type shmBuffer struct {
	obj    *object
	data   []byte
	w, h   int
	stride int
	busy   bool            // attached and committed, not yet released
	stale  bool            // wrong size: destroy on release
	damage image.Rectangle // region not yet updated from the back buffer
}

// newShmBuffer allocates a w×h buffer (shmFormatXRGB8888 or shmFormatARGB8888). onRelease runs on the
// reader goroutine when the compositor releases it.
func newShmBuffer(c *conn, shm *object, w, h int, format uint32, onRelease func(*shmBuffer)) (*shmBuffer, error) {
	if w <= 0 || h <= 0 || w > maxBufferDim || h > maxBufferDim || w*h > maxBufferPixels {
		return nil, fmt.Errorf("wayland: bad buffer size %dx%d", w, h)
	}
	stride := w * 4
	size := stride * h
	fd, err := createAnonFile(size)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	data, err := syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("wayland: mmap: %w", err)
	}
	b := &shmBuffer{data: data, w: w, h: h, stride: stride, damage: image.Rect(0, 0, w, h)}
	pool, err := c.newObject(ifShmPool, 1, nil)
	if err != nil {
		syscall.Munmap(data)
		return nil, err
	}
	if err := c.send(newMsg(shm.id, opShmCreatePool).u32(pool.id).fd(fd).i32(int32(size))); err != nil {
		syscall.Munmap(data)
		return nil, err
	}
	b.obj, err = c.newObject(ifBuffer, 1, func(op uint16, args []arg) {
		if op == 0 && onRelease != nil {
			onRelease(b)
		}
	})
	if err != nil {
		syscall.Munmap(data)
		return nil, err
	}
	c.request(pool, opPoolCreateBuffer, func(m *msg) {
		m.u32(b.obj.id).i32(0).i32(int32(w)).i32(int32(h)).i32(int32(stride)).u32(format)
	})
	// The pool's memory lives on in the buffer; we need no more buffers
	// from it.
	c.request(pool, opPoolDestroy, nil)
	c.destroyed(pool)
	return b, nil
}

// destroy destroys the wl_buffer and unmaps the memory.
func (b *shmBuffer) destroy(c *conn) {
	if b.obj != nil {
		c.request(b.obj, opBufferDestroy, nil)
		c.destroyed(b.obj)
		b.obj = nil
	}
	if b.data != nil {
		syscall.Munmap(b.data)
		b.data = nil
	}
}

// copyFrom converts the r part of img (window coordinates) to XRGB8888.
// Pixels of r outside img are filled with white.
func (b *shmBuffer) copyFrom(img *image.RGBA, r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, b.w, b.h))
	if r.Empty() || b.data == nil {
		return
	}
	src := r
	if img != nil {
		src = r.Intersect(img.Rect)
	} else {
		src = image.Rectangle{}
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := b.data[y*b.stride : y*b.stride+b.w*4]
		x := r.Min.X
		if y >= src.Min.Y && y < src.Max.Y && !src.Empty() {
			for ; x < src.Min.X; x++ {
				putWhite(row, x)
			}
			si := img.PixOffset(src.Min.X, y)
			s := img.Pix[si : si+src.Dx()*4]
			pixconv.RGBAToBGRX(row[src.Min.X*4:src.Max.X*4], s)
			x = src.Max.X
		}
		for ; x < r.Max.X; x++ {
			putWhite(row, x)
		}
	}
}

func putWhite(row []byte, x int) {
	row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = 0xff, 0xff, 0xff, 0xff
}
