package flac

import (
	"errors"
	"io"

	"browser/media"
)

// window caches one contiguous range of the source so frame scanning does
// not issue a ReadAt per byte.
type window struct {
	src media.Source
	off int64
	buf []byte
}

// get returns up to n bytes at off. err is nil when all n bytes were
// returned, otherwise media.ErrNeedMore (bytes not received yet) or io.EOF
// (end of a complete source). The slice is valid until the next get.
func (w *window) get(off int64, n int) ([]byte, error) {
	if off < 0 || n < 0 {
		return nil, media.ErrInvalid
	}
	if off >= w.off && off+int64(n) <= w.off+int64(len(w.buf)) {
		s := w.buf[off-w.off:]
		return s[:n], nil
	}
	size := max(n, 64<<10)
	if cap(w.buf) < size {
		w.buf = make([]byte, size)
	}
	b := w.buf[:size]
	k, err := w.src.ReadAt(b, off)
	if k < 0 || k > size {
		k = 0
	}
	w.off, w.buf = off, b[:k]
	if k >= n {
		return w.buf[:n], nil
	}
	if err == nil {
		err = io.EOF
	}
	if errors.Is(err, media.ErrNeedMore) {
		return w.buf, media.ErrNeedMore
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return w.buf, io.EOF
	}
	return w.buf, err
}
