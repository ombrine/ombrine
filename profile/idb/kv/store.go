package kv

import (
	"bytes"
	"errors"
	"math"
	"os"
	"sync"
)

// MaxKeySize is the largest key accepted (1 MiB). Longer keys make Txn.Put
// fail with ErrKeyTooLarge; Delete and DeleteRange ignore such keys (they
// cannot exist), and replay treats them as corruption.
const MaxKeySize = 1 << 20

// Default limits.
const (
	DefaultMaxValueSize    = 128 << 20
	DefaultMaxRecordSize   = 512 << 20
	DefaultCompactMinBytes = 4 << 20
)

// maxRecordLimit is the format's hard cap on a record (u32 length field).
const maxRecordLimit = 1<<32 - 1 - 8

// entryOverhead is added per entry to LiveBytes.
const entryOverhead = 16

var (
	ErrValueTooLarge = errors.New("kv: value too large")
	ErrTxnTooLarge   = errors.New("kv: transaction too large")
	ErrClosed        = errors.New("kv: store or transaction closed")
	ErrKeyTooLarge   = errors.New("kv: key too large")
	// ErrTxnOpen is returned by Compact while a transaction is open.
	ErrTxnOpen = errors.New("kv: transaction open")
)

// Options configure a Store. Zero values take defaults.
type Options struct {
	MaxValueSize    int   // largest value accepted by Txn.Put (default 128 MiB); larger -> ErrValueTooLarge
	MaxRecordSize   int   // largest log record payload = one committed transaction (default 512 MiB, capped just under 4 GiB); larger commit -> ErrTxnTooLarge (txn rolled back)
	CompactMinBytes int64 // compaction is considered only when the log is larger than this (default 4 MiB)
	NoSync          bool  // never fsync (tests)
}

func (o Options) withDefaults() Options {
	if o.MaxValueSize <= 0 {
		o.MaxValueSize = DefaultMaxValueSize
	}
	if o.MaxRecordSize <= 0 {
		o.MaxRecordSize = DefaultMaxRecordSize
	}
	if int64(o.MaxRecordSize) > maxRecordLimit || o.MaxRecordSize > math.MaxInt-16 {
		o.MaxRecordSize = int(min(maxRecordLimit, math.MaxInt-16))
	}
	if int64(o.MaxValueSize) > maxRecordLimit || o.MaxValueSize > math.MaxInt-16 {
		o.MaxValueSize = int(min(maxRecordLimit, math.MaxInt-16))
	}
	if o.CompactMinBytes <= 0 {
		o.CompactMinBytes = DefaultCompactMinBytes
	}
	return o
}

// Store is an ordered key-value store. All methods are safe for concurrent
// use.
type Store struct {
	mu   sync.Mutex
	opts Options
	path string
	f    *os.File // nil for memory stores
	size int64    // log size (valid prefix)

	t             tree
	live          int64
	committedLive int64
	seq           uint64 // last put sequence number (for inline entries)
	openTxns      int
	closed        bool
	dirty         bool  // unsynced writes appended since the last fsync
	broken        error // set when the log could not be restored after a failed write
	// compactAt delays the next automatic compaction after a failure.
	compactAt int64
}

// OpenMemory returns a store that keeps everything in memory.
func OpenMemory(opts Options) *Store {
	return &Store{opts: opts.withDefaults()}
}

// Path returns the log file path ("" for memory stores).
func (s *Store) Path() string { return s.path }

// Close syncs (unless NoSync) and closes the log. Open transactions are
// abandoned: their changes are never written. Later calls return ErrClosed
// or zero values.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.closed = true
	var err error
	if s.f != nil {
		if s.dirty && !s.opts.NoSync {
			err = s.f.Sync()
			if err == nil {
				s.dirty = false
			}
		}
		if cerr := s.f.Close(); err == nil {
			err = cerr
		}
		s.f = nil
	}
	s.t = tree{}
	return err
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append(make([]byte, 0, len(b)), b...)
}

func entrySize(e *entry) int64 {
	return int64(len(e.key)) + int64(e.n) + entryOverhead
}

// readValue returns a copy of e's value. Caller holds s.mu.
func (s *Store) readValue(e *entry) ([]byte, error) {
	if e.inline {
		return append(make([]byte, 0, len(e.val)), e.val...), nil
	}
	buf := make([]byte, e.n)
	if e.n == 0 {
		return buf, nil
	}
	if s.f == nil {
		return nil, ErrClosed
	}
	if _, err := s.f.ReadAt(buf, e.off); err != nil {
		return nil, err
	}
	return buf, nil
}

// Get returns a copy of key's value.
func (s *Store) Get(key []byte) (val []byte, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false, ErrClosed
	}
	e := s.t.get(key)
	if e == nil {
		return nil, false, nil
	}
	v, err := s.readValue(e)
	if err != nil {
		return nil, false, err
	}
	return v, true, nil
}

// Has reports whether key exists.
func (s *Store) Has(key []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.t.get(key) != nil
}

// Ceil returns the smallest key >= k (> k if !inclusive). k == nil means
// "before everything": the first key is returned regardless of inclusive.
func (s *Store) Ceil(k []byte, inclusive bool) (key []byte, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	if k == nil {
		inclusive = true
	}
	s.t.ascend(k, inclusive, func(e *entry) bool {
		key, ok = cloneBytes(e.key), true
		return false
	})
	return key, ok
}

// Floor returns the largest key <= k (< k if !inclusive). k == nil means
// "after everything": the last key is returned regardless of inclusive.
func (s *Store) Floor(k []byte, inclusive bool) (key []byte, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	if k == nil {
		inclusive = true
	}
	s.t.descend(k, inclusive, func(e *entry) bool {
		key, ok = cloneBytes(e.key), true
		return false
	})
	return key, ok
}

// iterBatch is how many keys Ascend/Descend collect per lock acquisition.
const iterBatch = 256

// Ascend calls fn with the keys in [lo, hi) in ascending order (lo nil =
// from the first key, hi nil = unbounded) until fn returns false. fn runs
// without the store lock held and may call any method; see the package
// documentation for the semantics of concurrent changes. Keys passed to fn
// are copies.
func (s *Store) Ascend(lo, hi []byte, fn func(key []byte) bool) {
	cur, incl := lo, true
	batch := make([][]byte, 0, iterBatch)
	for {
		batch = batch[:0]
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.t.ascend(cur, incl, func(e *entry) bool {
			if hi != nil && bytes.Compare(e.key, hi) >= 0 {
				return false
			}
			batch = append(batch, cloneBytes(e.key))
			return len(batch) < iterBatch
		})
		s.mu.Unlock()
		for _, k := range batch {
			if !fn(k) {
				return
			}
		}
		if len(batch) < iterBatch {
			return
		}
		cur, incl = batch[len(batch)-1], false
	}
}

// Descend calls fn with the keys in [lo, hi) in descending order (lo nil =
// down to the first key, hi nil = from the last key) until fn returns false.
// Same rules as Ascend.
func (s *Store) Descend(lo, hi []byte, fn func(key []byte) bool) {
	cur, incl := hi, false
	if hi == nil {
		incl = true
	}
	batch := make([][]byte, 0, iterBatch)
	for {
		batch = batch[:0]
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.t.descend(cur, incl, func(e *entry) bool {
			if lo != nil && bytes.Compare(e.key, lo) < 0 {
				return false
			}
			batch = append(batch, cloneBytes(e.key))
			return len(batch) < iterBatch
		})
		s.mu.Unlock()
		for _, k := range batch {
			if !fn(k) {
				return
			}
		}
		if len(batch) < iterBatch {
			return
		}
		cur, incl = batch[len(batch)-1], false
	}
}

// Count returns the number of keys in [lo, hi) (lo nil = from the first
// key, hi nil = unbounded) in O(log n).
func (s *Store) Count(lo, hi []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	end := s.t.len()
	if hi != nil {
		end = s.t.rank(hi)
	}
	start := 0
	if lo != nil {
		start = s.t.rank(lo)
	}
	if end < start {
		return 0
	}
	return end - start
}

// Len returns the number of keys.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.t.len()
}

// LiveBytes returns the sum over all live entries (committed or not) of
// len(key)+len(value)+16.
func (s *Store) LiveBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.live
}

// CommittedLiveBytes returns the live bytes of committed transactions only
// (uncommitted puts and deletes are excluded so concurrent uncommitted
// deletions cannot bypass storage quotas).
func (s *Store) CommittedLiveBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.committedLive
}

// CompactMinBytes returns the configured minimum log size for compaction.
func (s *Store) CompactMinBytes() int64 { return s.opts.CompactMinBytes }

// OpenTxns returns the number of currently open write transactions.
func (s *Store) OpenTxns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.openTxns
}

// FileSize returns the current log size (0 for memory stores).
func (s *Store) FileSize() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.f == nil {
		return 0
	}
	return s.size
}
