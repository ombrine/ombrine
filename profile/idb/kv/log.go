package kv

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	fileMagic = "BGIDBKV1"
	headerLen = int64(len(fileMagic))
	filePerm  = 0o600
	// smallRecord: records up to this size are read into memory in one go
	// on replay; larger ones are streamed.
	smallRecord = 1 << 20
	// maxBoundLen is the longest key-like field accepted on replay
	// (DeleteRange bounds may be one byte longer than MaxKeySize).
	maxBoundLen = MaxKeySize + 1
	// writeChunk is the record writer's buffer size.
	writeChunk = 256 << 10
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

func errorsJoin(msg string, errs ...error) error {
	return fmt.Errorf("%s: %w", msg, errors.Join(errs...))
}

// recWriter writes one record at off: a placeholder header, the payload
// (buffered, CRC computed on the fly), then the real header.
type recWriter struct {
	f     *os.File
	start int64 // record start
	pos   int64 // file offset of the next payload byte
	buf   []byte
	flush int64 // file offset of buf[0]
	crc   uint32
	err   error
	one   [1]byte
}

func newRecWriter(f *os.File, off int64) *recWriter {
	return &recWriter{f: f, start: off, buf: make([]byte, 0, writeChunk)}
}

func (w *recWriter) begin() {
	w.flush = w.start
	w.buf = append(w.buf[:0], 0, 0, 0, 0, 0, 0, 0, 0)
	w.pos = w.start + 8
	w.crc = 0
}

func (w *recWriter) flushBuf() {
	if w.err == nil && len(w.buf) > 0 {
		_, w.err = w.f.WriteAt(w.buf, w.flush)
	}
	w.flush += int64(len(w.buf))
	w.buf = w.buf[:0]
}

func (w *recWriter) write(p []byte) {
	w.crc = crc32.Update(w.crc, crcTable, p)
	w.pos += int64(len(p))
	if len(w.buf)+len(p) > cap(w.buf) {
		w.flushBuf()
		if len(p) >= cap(w.buf) {
			if w.err == nil {
				_, w.err = w.f.WriteAt(p, w.flush)
			}
			w.flush += int64(len(p))
			return
		}
	}
	w.buf = append(w.buf, p...)
}

func (w *recWriter) writeByte(b byte) {
	w.one[0] = b
	w.write(w.one[:])
}

// end writes the header and returns the record's end offset.
func (w *recWriter) end() (int64, error) {
	w.flushBuf()
	if w.err != nil {
		return 0, w.err
	}
	n := w.pos - w.start - 8
	if n <= 0 || n > maxRecordLimit {
		return 0, ErrTxnTooLarge
	}
	var h [8]byte
	binary.LittleEndian.PutUint32(h[0:4], uint32(n))
	binary.LittleEndian.PutUint32(h[4:8], w.crc)
	if _, err := w.f.WriteAt(h[:], w.start); err != nil {
		return 0, err
	}
	return w.pos, nil
}

// Open opens (creating if missing, mode 0600) the log at path and replays
// it. The parent directory must exist.
func Open(path string, opts Options) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return nil, err
	}
	_ = f.Chmod(filePerm) // best effort tighten (no-op on some systems)
	s := &Store{opts: opts.withDefaults(), path: path, f: f}
	if err := s.load(); err != nil {
		f.Close()
		return nil, err
	}
	removeStaleTemps(path)
	return s, nil
}

func tempPrefix(path string) string { return "." + filepath.Base(path) + ".compact-" }

// removeStaleTemps removes temporary files left by an interrupted
// compaction (best effort).
func removeStaleTemps(path string) {
	dir := filepath.Dir(path)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := tempPrefix(path)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) && e.Type().IsRegular() {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (s *Store) syncFile() error {
	if s.opts.NoSync {
		return nil
	}
	return s.f.Sync()
}

// load validates the header and replays the log.
func (s *Store) load() error {
	fi, err := s.f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()
	var hdr [headerLen]byte
	if size >= headerLen {
		if _, err := s.f.ReadAt(hdr[:], 0); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	if size < headerLen || string(hdr[:]) != fileMagic {
		// Missing or foreign header: start over.
		if err := s.f.Truncate(0); err != nil {
			return err
		}
		if _, err := s.f.WriteAt([]byte(fileMagic), 0); err != nil {
			return err
		}
		s.size = headerLen
		return s.syncFile()
	}
	end, err := s.replay(size)
	if err != nil {
		return err
	}
	if end < size {
		if err := s.f.Truncate(end); err != nil {
			return err
		}
		if err := s.syncFile(); err != nil {
			return err
		}
	}
	s.size = end
	return nil
}

// replayOp is a parsed log operation.
type replayOp struct {
	kind byte
	key  []byte
	hi   []byte
	voff int64
	vlen uint32
}

// isTrunc reports whether a read error means "the file ended".
func isTrunc(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// replay applies the valid records of a size-byte log and returns the end
// of the last valid record. Only real I/O errors are returned.
func (s *Store) replay(size int64) (int64, error) {
	pos := headerLen
	br := bufio.NewReaderSize(io.NewSectionReader(s.f, pos, size-pos), 256<<10)
	var buf []byte
	var hdr [8]byte
	for size-pos >= 8 {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if isTrunc(err) {
				break
			}
			return 0, err
		}
		n := int64(binary.LittleEndian.Uint32(hdr[0:4]))
		sum := binary.LittleEndian.Uint32(hdr[4:8])
		start := pos + 8
		if n == 0 || n > size-start {
			break
		}
		var ops []replayOp
		var ok bool
		if n <= smallRecord {
			if int64(cap(buf)) < n {
				buf = make([]byte, n)
			}
			buf = buf[:n]
			if _, err := io.ReadFull(br, buf); err != nil {
				if isTrunc(err) {
					break
				}
				return 0, err
			}
			if crc32.Checksum(buf, crcTable) != sum {
				break
			}
			ops, ok = parseOps(&sliceSrc{b: buf}, start, n)
		} else {
			h := crc32.New(crcTable)
			if _, err := io.CopyBuffer(h, io.NewSectionReader(s.f, start, n), make([]byte, 256<<10)); err != nil {
				if isTrunc(err) {
					break
				}
				return 0, err
			}
			if h.Sum32() != sum {
				break
			}
			ops, ok = parseOps(bufio.NewReaderSize(io.NewSectionReader(s.f, start, n), 256<<10), start, n)
			br.Reset(io.NewSectionReader(s.f, start+n, size-start-n))
		}
		if !ok {
			break
		}
		s.applyReplay(ops)
		pos = start + n
	}
	return pos, nil
}

func (s *Store) applyReplay(ops []replayOp) {
	for i := range ops {
		o := &ops[i]
		switch o.kind {
		case opPut:
			e := entry{key: o.key, off: o.voff, n: o.vlen}
			old, had := s.t.set(e)
			s.live += entrySize(&e)
			if had {
				s.live -= entrySize(&old)
			}
		case opDelete:
			if old, had := s.t.delete(o.key); had {
				s.live -= entrySize(&old)
			}
		case opDelRange, opDelRangeOpen:
			hi := o.hi
			if o.kind == opDelRangeOpen {
				hi = nil
			} else if bytes.Compare(o.key, hi) >= 0 {
				continue
			}
			var keys [][]byte
			s.t.ascend(o.key, true, func(e *entry) bool {
				if hi != nil && bytes.Compare(e.key, hi) >= 0 {
					return false
				}
				keys = append(keys, e.key)
				return true
			})
			for _, k := range keys {
				if old, had := s.t.delete(k); had {
					s.live -= entrySize(&old)
				}
			}
		}
	}
}

// opSource is what parseOps reads from.
type opSource interface {
	io.ByteReader
	io.Reader
	Discard(n int) (int, error)
}

type sliceSrc struct {
	b []byte
	i int
}

func (r *sliceSrc) ReadByte() (byte, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	c := r.b[r.i]
	r.i++
	return c, nil
}

func (r *sliceSrc) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

func (r *sliceSrc) Discard(n int) (int, error) {
	if n > len(r.b)-r.i {
		n = len(r.b) - r.i
		r.i = len(r.b)
		return n, io.EOF
	}
	r.i += n
	return n, nil
}

// parseOps parses an n-byte payload starting at file offset base. It
// validates every length against the remaining payload before allocating.
func parseOps(r opSource, base, n int64) ([]replayOp, bool) {
	var pos int64
	readByte := func() (byte, bool) {
		if pos >= n {
			return 0, false
		}
		c, err := r.ReadByte()
		if err != nil {
			return 0, false
		}
		pos++
		return c, true
	}
	readUvarint := func() (uint64, bool) {
		var x uint64
		for shift := uint(0); shift < 64; shift += 7 {
			c, ok := readByte()
			if !ok {
				return 0, false
			}
			if shift == 63 && c > 1 {
				return 0, false
			}
			x |= uint64(c&0x7f) << shift
			if c < 0x80 {
				return x, true
			}
		}
		return 0, false
	}
	readField := func(max uint64) ([]byte, bool) {
		l, ok := readUvarint()
		if !ok || l > max || l > uint64(n-pos) {
			return nil, false
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, false
		}
		pos += int64(l)
		return b, true
	}
	if t, ok := readByte(); !ok || t != recBatch {
		return nil, false
	}
	var ops []replayOp
	for pos < n {
		kind, _ := readByte()
		o := replayOp{kind: kind}
		var ok bool
		switch kind {
		case opPut:
			if o.key, ok = readField(MaxKeySize); !ok {
				return nil, false
			}
			l, ok := readUvarint()
			if !ok || l > uint64(n-pos) {
				return nil, false
			}
			o.voff, o.vlen = base+pos, uint32(l)
			if _, err := r.Discard(int(l)); err != nil {
				return nil, false
			}
			pos += int64(l)
		case opDelete, opDelRangeOpen:
			max := uint64(MaxKeySize)
			if kind == opDelRangeOpen {
				max = maxBoundLen
			}
			if o.key, ok = readField(max); !ok {
				return nil, false
			}
		case opDelRange:
			if o.key, ok = readField(maxBoundLen); !ok {
				return nil, false
			}
			if o.hi, ok = readField(maxBoundLen); !ok {
				return nil, false
			}
		default:
			return nil, false
		}
		ops = append(ops, o)
	}
	return ops, true
}
