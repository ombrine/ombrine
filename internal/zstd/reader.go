package zstd

import (
	"encoding/binary"
	"fmt"
	"io"
)

// Incremental decoding.
//
// Reader decodes frames block by block as the input arrives: a block (at
// most 128 KiB of output) is returned as soon as its input is in, so a
// document the server flushed in pieces parses while the rest is still
// on the way. Only the current frame's window (capped by MaxWindow) plus
// the block being returned is kept, whatever the output size; the total
// output is capped (MaxOutput).

// errStreamTruncated is returned when the input ends inside a frame. It
// matches both ErrTruncated and io.ErrUnexpectedEOF.
var errStreamTruncated = fmt.Errorf("%w (%w)", ErrTruncated, io.ErrUnexpectedEOF)

// compactMin is the output past the window that is kept before the
// history buffer is compacted.
const compactMin = 256 << 10

// Reader states.
const (
	rsFrame = iota // next frame (magic number) or the end
	rsBlock        // next block of the current frame
	rsDone
)

// Reader is an io.Reader that decompresses a stream of zstd frames read
// from an underlying reader. It is not safe for concurrent use.
type Reader struct {
	d         decoder
	r         io.Reader
	st        int
	err       error
	delivered int  // index in d.out of the first byte not yet returned
	frames    bool // a frame (or skippable frame) was seen
	buf       []byte
}

// NewReader returns a Reader decoding r with the given limits
// (Options.MaxOutput caps the total output, Options.MaxWindow the window
// a frame may declare).
func NewReader(r io.Reader, o Options) *Reader {
	z := &Reader{r: r}
	z.d.maxOut = int64(max(o.MaxOutput, 0))
	z.d.maxWindow = o.MaxWindow
	if z.d.maxWindow <= 0 {
		z.d.maxWindow = DefaultMaxWindow
	}
	return z
}

// SetLimit changes the output cap (a navigation response that turned
// into a download, netload.Stream.ContinueAsDownload); it never lowers
// the cap below what was already produced.
func (z *Reader) SetLimit(maxOutput int64) { z.d.maxOut = max(maxOutput, z.d.total(), 0) }

// Read implements io.Reader. Input cut short inside a frame fails with
// an error matching both ErrTruncated and io.ErrUnexpectedEOF, after the
// blocks decoded before the cut were returned.
func (z *Reader) Read(p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	defer func() {
		if r := recover(); r != nil {
			z.err = fmt.Errorf("%w (internal: %v)", ErrFormat, r)
			z.st = rsDone
			n, err = 0, z.err
		}
	}()
	for z.delivered == len(z.d.out) && z.st != rsDone {
		z.step()
	}
	if z.delivered < len(z.d.out) {
		n = copy(p, z.d.out[z.delivered:])
		z.delivered += n
		return n, nil
	}
	if z.err != nil {
		return 0, z.err
	}
	return 0, io.EOF
}

func (z *Reader) fail(err error) {
	z.err = err
	z.st = rsDone
}

// readFull reads exactly n input bytes (into a reused buffer).
func (z *Reader) readFull(n int) ([]byte, error) {
	if cap(z.buf) < n {
		z.buf = make([]byte, n, max(n, 4096))
	}
	b := z.buf[:n]
	k, err := io.ReadFull(z.r, b)
	if err != nil {
		if k < n && (err == io.EOF || err == io.ErrUnexpectedEOF) {
			return b[:k], errStreamTruncated
		}
		return b[:k], err
	}
	return b, nil
}

// compact drops returned output that is no longer needed as history.
func (z *Reader) compact(keep int) {
	d := &z.d
	drop := min(z.delivered, len(d.out)-keep)
	if drop <= 0 || drop < max(keep/4, compactMin) && keep > 0 {
		return
	}
	n := copy(d.out, d.out[drop:])
	d.out = d.out[:n]
	d.base += int64(drop)
	z.delivered -= drop
}

func (z *Reader) step() {
	d := &z.d
	switch z.st {
	case rsFrame:
		z.compact(0)
		var magic [4]byte
		k, err := io.ReadFull(z.r, magic[:])
		switch {
		case k == 0 && err == io.EOF && z.frames:
			z.st = rsDone
			return
		case err == io.EOF || err == io.ErrUnexpectedEOF:
			z.fail(errStreamTruncated)
			return
		case err != nil:
			z.fail(err)
			return
		}
		z.frames = true
		m := binary.LittleEndian.Uint32(magic[:])
		if m&skippableMask == skippableMagic {
			b, err := z.readFull(4)
			if err != nil {
				z.fail(err)
				return
			}
			size := int64(binary.LittleEndian.Uint32(b))
			if k, err := io.CopyN(io.Discard, z.r, size); k < size {
				if err == nil || err == io.EOF {
					err = errStreamTruncated
				}
				z.fail(err)
			}
			return
		}
		if m != frameMagic {
			z.fail(errCorrupt("bad frame magic"))
			return
		}
		b, err := z.readFull(1)
		if err != nil {
			z.fail(err)
			return
		}
		hs := frameHeaderSize(b[0])
		h := make([]byte, hs)
		h[0] = b[0]
		if hs > 1 {
			rest, err := z.readFull(hs - 1)
			if err != nil {
				z.fail(err)
				return
			}
			copy(h[1:], rest)
		}
		if err := d.startFrame(h, false); err != nil {
			z.fail(err)
			return
		}
		z.st = rsBlock

	case rsBlock:
		// history: the frame's window (offsets never reach further back)
		z.compact(min(d.window, int(d.total()-d.frameStart)))
		b, err := z.readFull(3)
		if err != nil {
			z.fail(err)
			return
		}
		last, btype, bsize, err := d.parseBlockHeader(b)
		if err != nil {
			z.fail(err)
			return
		}
		payload, err := z.readFull(blockPayloadSize(btype, bsize))
		if err != nil {
			z.fail(err)
			return
		}
		if need := len(d.out) + maxBlockSize; need > cap(d.out) {
			// grow by doubling (append's 1.25x steps would allocate ~5x
			// the window over a long stream); the history stays below
			// window + window/4 + compactMin, so this is bounded too
			hist := d.window + max(d.window/4, compactMin) + 2*maxBlockSize
			n := make([]byte, len(d.out), max(min(max(2*cap(d.out), 64<<10), hist), need))
			copy(n, d.out)
			d.out = n
		}
		if err := d.block(btype, bsize, payload); err != nil {
			z.fail(err)
			return
		}
		if !last {
			return
		}
		var sum []byte
		if d.hasChecksum {
			if sum, err = z.readFull(4); err != nil {
				z.fail(err)
				return
			}
		}
		if err := d.endFrame(sum); err != nil {
			z.fail(err)
			return
		}
		z.st = rsFrame
	}
}
