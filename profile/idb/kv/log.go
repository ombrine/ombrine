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
	"sort"
	"strings"
	"time"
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
	err = s.load()
	if errors.Is(err, errForeign) {
		// not a log of ours (or a newer format): moved aside, never
		// overwritten, and the store starts empty
		f.Close()
		if !SetAside(path, "unknown header", false) {
			return nil, err
		}
		if f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, filePerm); err != nil {
			return nil, err
		}
		s = &Store{opts: opts.withDefaults(), path: path, f: f}
		err = s.load()
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	removeStaleTemps(path)
	return s, nil
}

// errForeign: the file has data but not this format's header.
var errForeign = errors.New("kv: not a store file (unknown header)")

// Logf reports a store file set aside (SetAside); the default writes
// to standard error.
var Logf = func(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "kv: "+format+"\n", args...)
}

// maxAside is how many set-aside copies of one file are kept.
const maxAside = 3

// SetAside preserves a file that cannot be used as it is: it is copied
// (copy true: the caller keeps using path) or renamed to
// path.corrupt-<UTC time>; the newest maxAside copies are kept. It
// reports whether the file was preserved; if not, the caller must not
// overwrite or truncate it.
func SetAside(path, why string, copy bool) bool {
	dst := path + ".corrupt-" + time.Now().UTC().Format("20060102T150405.000000000")
	var err error
	if copy {
		err = copyFile(path, dst)
	} else {
		err = os.Rename(path, dst)
	}
	if err != nil {
		Logf("%s: %s, and it could not be set aside (%v): left as it is", path, why, err)
		return false
	}
	Logf("%s: %s; a copy was kept as %s", path, why, filepath.Base(dst))
	dir, base := filepath.Split(path)
	if ents, err := os.ReadDir(filepath.Clean(dir)); err == nil {
		var copies []string
		for i, e := range ents {
			if i >= 100000 {
				break
			}
			if strings.HasPrefix(e.Name(), base+".corrupt-") && e.Type().IsRegular() {
				copies = append(copies, e.Name())
			}
		}
		sort.Strings(copies)
		for len(copies) > maxAside {
			os.Remove(filepath.Join(dir, copies[0]))
			copies = copies[1:]
		}
	}
	return true
}

// copyFile copies src to dst (created; synced, then renamed into place).
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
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
	if size >= headerLen && string(hdr[:]) != fileMagic {
		return errForeign // Open sets the file aside
	}
	if size < headerLen {
		// new, or a crash before the header was written: start over
		if err := s.f.Truncate(0); err != nil {
			return err
		}
		if _, err := s.f.WriteAt([]byte(fileMagic), 0); err != nil {
			return err
		}
		s.size = headerLen
		return s.syncFile()
	}
	end, corrupt, err := s.replay(size)
	if err != nil {
		return err
	}
	if end < size && corrupt && !SetAside(s.path, fmt.Sprintf("damaged record at offset %d", end), true) {
		// the damaged part cannot be preserved: do not cut it off
		return fmt.Errorf("kv: %s: damaged record at offset %d", s.path, end)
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
	s.committedLive = s.live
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
// of the last valid record. corrupt reports that replay stopped at a
// complete record that is damaged (bad CRC, impossible length, malformed
// operations) rather than at the torn tail an interrupted append leaves
// (a zero placeholder header, or the file ending inside a record). Only
// real I/O errors are returned.
func (s *Store) replay(size int64) (end int64, corrupt bool, err error) {
	pos := headerLen
	br := bufio.NewReaderSize(io.NewSectionReader(s.f, pos, size-pos), 256<<10)
	var buf []byte
	var hdr [8]byte
	for size-pos >= 8 {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if isTrunc(err) {
				break
			}
			return 0, false, err
		}
		n := int64(binary.LittleEndian.Uint32(hdr[0:4]))
		sum := binary.LittleEndian.Uint32(hdr[4:8])
		start := pos + 8
		if n == 0 || n > size-start {
			break
		}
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
				return 0, false, err
			}
			if crc32.Checksum(buf, crcTable) != sum {
				corrupt = true
				break
			}
			if ok = walkOps(&sliceSrc{b: buf}, start, n, nil); ok {
				ok = walkOps(&sliceSrc{b: buf}, start, n, s.applyReplayOp)
			}
		} else {
			h := crc32.New(crcTable)
			if _, err := io.CopyBuffer(h, io.NewSectionReader(s.f, start, n), make([]byte, 256<<10)); err != nil {
				if isTrunc(err) {
					break
				}
				return 0, false, err
			}
			if h.Sum32() != sum {
				corrupt = true
				break
			}
			if ok = walkOps(bufio.NewReaderSize(io.NewSectionReader(s.f, start, n), 256<<10), start, n, nil); ok {
				ok = walkOps(bufio.NewReaderSize(io.NewSectionReader(s.f, start, n), 256<<10), start, n, s.applyReplayOp)
			}
			br.Reset(io.NewSectionReader(s.f, start+n, size-start-n))
		}
		if !ok {
			corrupt = true
			break
		}
		pos = start + n
	}
	return pos, corrupt, nil
}

func (s *Store) applyReplayOp(o *replayOp) {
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
			return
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

var emptyKey = []byte{}

// walkOps streams an n-byte payload starting at file offset base without
// buffering all operations in memory. When fn is nil it only validates syntax
// and lengths (zero allocations); when fn is non-nil it invokes fn per op.
func walkOps(r opSource, base, n int64, fn func(*replayOp)) bool {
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
	discardN := func(l uint64) bool {
		for l > 0 {
			step := int(min(l, 1<<20))
			if _, err := r.Discard(step); err != nil {
				return false
			}
			pos += int64(step)
			l -= uint64(step)
		}
		return true
	}
	var scratch1, scratch2 []byte
	readField := func(max uint64, dst *[]byte, own bool) ([]byte, bool) {
		l, ok := readUvarint()
		if !ok || l > max || l > uint64(n-pos) {
			return nil, false
		}
		if l == 0 {
			if own {
				return emptyKey, true
			}
			return nil, true
		}
		if fn == nil {
			return nil, discardN(l)
		}
		var b []byte
		if own {
			b = make([]byte, l)
		} else {
			if uint64(cap(*dst)) < l {
				*dst = make([]byte, l)
			}
			b = (*dst)[:l]
		}
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, false
		}
		pos += int64(l)
		return b, true
	}
	if t, ok := readByte(); !ok || t != recBatch {
		return false
	}
	var o replayOp
	for pos < n {
		kind, _ := readByte()
		o = replayOp{kind: kind}
		var ok bool
		switch kind {
		case opPut:
			if o.key, ok = readField(MaxKeySize, &scratch1, true); !ok {
				return false
			}
			l, ok := readUvarint()
			if !ok || l > uint64(n-pos) {
				return false
			}
			o.voff, o.vlen = base+pos, uint32(l)
			if !discardN(l) {
				return false
			}
		case opDelete, opDelRangeOpen:
			max := uint64(MaxKeySize)
			if kind == opDelRangeOpen {
				max = maxBoundLen
			}
			if o.key, ok = readField(max, &scratch1, false); !ok {
				return false
			}
		case opDelRange:
			if o.key, ok = readField(maxBoundLen, &scratch1, false); !ok {
				return false
			}
			if o.hi, ok = readField(maxBoundLen, &scratch2, false); !ok {
				return false
			}
		default:
			return false
		}
		if fn != nil {
			fn(&o)
		}
	}
	return true
}
