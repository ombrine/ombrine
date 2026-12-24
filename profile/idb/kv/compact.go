package kv

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
)

// compactRecord is the target payload size of a snapshot record.
const compactRecord = 4 << 20

// maybeCompact compacts the log when it is worth it. Caller holds s.mu.
func (s *Store) maybeCompact() {
	if s.f == nil || s.openTxns > 0 || s.broken != nil {
		return
	}
	limit := max(s.opts.CompactMinBytes, 2*s.live, s.compactAt)
	if s.size <= limit {
		return
	}
	if err := s.compact(); err != nil {
		s.compactAt = s.size + s.opts.CompactMinBytes
	}
}

// Compact rewrites the log as a snapshot of the live data. It is a no-op
// for memory stores and fails with ErrTxnOpen while a transaction is open.
func (s *Store) Compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.f == nil {
		return nil
	}
	if s.openTxns > 0 {
		return ErrTxnOpen
	}
	if s.broken != nil {
		return s.broken
	}
	return s.compact()
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync() // best effort: persist the rename
		d.Close()
	}
}

// compact writes the snapshot. Caller holds s.mu; no transaction is open.
func (s *Store) compact() (err error) {
	dir := filepath.Dir(s.path)
	var rnd [8]byte
	rand.Read(rnd[:])
	tmp := filepath.Join(dir, tempPrefix(s.path)+hex.EncodeToString(rnd[:]))
	nf, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			nf.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := nf.WriteAt([]byte(fileMagic), 0); err != nil {
		return err
	}
	offs := make([]int64, 0, s.t.len())
	pos := headerLen
	var w *recWriter
	var recLen int64
	var tmpv [binary.MaxVarintLen64]byte
	var scratch []byte
	var werr error
	s.t.ascend(nil, true, func(e *entry) bool {
		if w == nil {
			w = newRecWriter(nf, pos)
			w.begin()
			w.writeByte(recBatch)
			recLen = 1
		}
		w.writeByte(opPut)
		w.write(binary.AppendUvarint(tmpv[:0], uint64(len(e.key))))
		w.write(e.key)
		w.write(binary.AppendUvarint(tmpv[:0], uint64(e.n)))
		offs = append(offs, w.pos)
		if e.inline {
			w.write(e.val)
		} else {
			// Stream the value from the old log.
			if scratch == nil {
				scratch = make([]byte, writeChunk)
			}
			for done := int64(0); done < int64(e.n); {
				c := min(int64(len(scratch)), int64(e.n)-done)
				if _, werr = s.f.ReadAt(scratch[:c], e.off+done); werr != nil {
					return false
				}
				w.write(scratch[:c])
				done += c
			}
		}
		recLen += 1 + bytesLen(e.key) + uvarintLen(uint64(e.n)) + int64(e.n)
		if recLen >= compactRecord {
			if pos, werr = w.end(); werr != nil {
				return false
			}
			w = nil
		}
		return true
	})
	if werr != nil {
		return werr
	}
	if w != nil {
		if pos, err = w.end(); err != nil {
			return err
		}
	}
	if !s.opts.NoSync {
		if err := nf.Sync(); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, s.path); err != nil {
		// Windows refuses to rename a file that is open, on either side:
		// close the snapshot and the old log, retry, then reopen whatever
		// is at path. A crash in between leaves the old log or the
		// complete snapshot there (the rename is atomic; MoveFileEx with
		// MOVEFILE_REPLACE_EXISTING), plus at most a stray temporary file.
		nf.Close()
		s.f.Close()
		s.f = nil
		rerr := os.Rename(tmp, s.path)
		f, oerr := os.OpenFile(s.path, os.O_RDWR, filePerm)
		if oerr != nil {
			keep = rerr == nil
			s.broken = errorsJoin("kv: cannot reopen log", err, oerr)
			s.closed = true
			return s.broken
		}
		if rerr != nil {
			s.f = f // the old log, unchanged; the deferred cleanup removes tmp
			return rerr
		}
		nf = f
	}
	keep = true
	syncDir(dir)
	if s.f != nil {
		s.f.Close()
	}
	s.f = nf
	s.dirty = false
	s.size = pos
	i := 0
	s.t.ascend(nil, true, func(e *entry) bool {
		e.off = offs[i]
		e.inline = false
		e.val = nil
		i++
		return true
	})
	s.compactAt = 0
	return nil
}
