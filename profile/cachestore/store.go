package cachestore

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"browser/profile/idb/kv"
)

// Limits. Breaking one is a QuotaExceededError.
const (
	MaxCaches          = 1000      // caches per storage
	MaxNameLen         = 4096      // bytes of a cache name
	MaxEntriesPerCache = 10000     // entries per cache
	MaxEntries         = 50000     // entries per storage
	MaxURLLen          = 32 << 10  // bytes of a request URL (and other stored strings)
	MaxMethodLen       = 64        // bytes of a method
	MaxHeaders         = 1000      // headers per request or response
	MaxURLList         = 64        // URLs in a response's URL list
	MaxMetaSize        = 256 << 10 // encoded metadata of one entry
	MaxBodySize        = 128 << 20 // body of one entry
	MaxBatchEntries    = MaxEntriesPerCache
	MaxBatchBytes      = 256 << 20 // bodies and metadata of one Put
	MaxResultBytes     = 256 << 20 // bodies and metadata returned by one Match
	MaxIndexBytes      = 32 << 20  // URLs and names held in memory per storage
	MaxPendingOps      = 1 << 16   // functions queued by Run
	MaxPendingBytes    = 256 << 20 // bytes reserved by queued writes (Reserve)
	// PaddingRange is Chromium's range of the random padding added to
	// opaque responses (storage/common/quota/padding_key.cc).
	PaddingRange = 14431 * 1024

	maxID         = 1 << 62
	entryOverhead = 64 // accounted per entry and per cache besides its bytes
	storeFileName = "caches.kv"
)

// FileName is the store's file name in a bucket directory.
const FileName = storeFileName

// Error is a failed operation; Name is a DOMException name or
// "TypeError".
type Error struct{ Name, Msg string }

func (e *Error) Error() string { return e.Name + ": " + e.Msg }

func errf(name, msg string) error { return &Error{name, msg} }

var (
	errClosed  = errf("UnknownError", "The cache storage is closed.")
	errDeleted = errf("InvalidStateError", "The cache has been deleted.")
)

func quotaErr(msg string) error { return errf("QuotaExceededError", msg) }

// Options configure a Storage.
type Options struct {
	// Path is the store file ("" keeps everything in memory). Its
	// directory is created (0700) on first use.
	Path string
	// Quota returns the bytes the storage may use (<= 0: unlimited).
	// Called with no lock held, before each write.
	Quota func() int64
	// OnChange is called (no lock held) after a write or a wipe changed
	// the usage.
	OnChange func()
	// OnAccess is called (no lock held) when script uses the storage.
	OnAccess func()
	// KV configures the store (MaxValueSize is raised to fit a body).
	KV kv.Options
	// Rand is the padding's randomness (default crypto/rand).
	Rand io.Reader
}

// CacheID identifies a cache of a Storage. A deleted cache's ID stays
// usable while retained (see Delete); otherwise, and after DeleteAll,
// reads find nothing and writes fail with InvalidStateError.
type CacheID struct{ id, epoch uint64 }

// QueryOptions are the CacheQueryOptions of a lookup.
type QueryOptions struct{ IgnoreSearch, IgnoreMethod, IgnoreVary bool }

type cache struct {
	id      uint64
	name    string
	refs    int                 // script objects holding the cache (Retain/ReleaseCache)
	doomed  bool                // deleted from the storage while held: purged on the last release
	entries []*entry            // insertion order (seq ascending)
	byURL   map[string][]*entry // URL without fragment -> entries, seq ascending
}

type entry struct {
	seq  uint64
	url  string // without fragment
	size int64  // accounted bytes
}

// Storage is the Cache API backend of one bucket. See the package
// documentation.
type Storage struct {
	opts Options

	qmu     sync.Mutex
	queue   []func()
	running bool
	pending int64 // bytes reserved by queued writes
	qclosed bool

	mu         sync.Mutex
	st         *kv.Store
	loaded     bool
	closed     bool
	caches     []*cache // creation order
	byName     map[string]*cache
	byID       map[uint64]*cache
	nextID     uint64
	nextSeq    uint64
	epoch      uint64 // bumped by DeleteAll: older CacheIDs are invalid
	notify     bool   // usage changed under mu: call OnChange after unlocking
	usage      int64
	entries    int
	indexBytes int64

	padMu     sync.Mutex
	padKeySet bool
	padKey    [32]byte
}

// New returns the storage; nothing is read until first use.
func New(opts Options) *Storage {
	if opts.KV.MaxValueSize < MaxBodySize+MaxMetaSize {
		opts.KV.MaxValueSize = MaxBodySize + MaxMetaSize
	}
	if opts.KV.MaxRecordSize == 0 {
		opts.KV.MaxRecordSize = MaxBatchBytes + MaxBatchEntries*(MaxMetaSize/64) + 1<<20
	}
	return &Storage{opts: opts}
}

// InMemory reports whether the storage keeps everything in memory.
func (s *Storage) InMemory() bool { return s.opts.Path == "" }

// --- queue ---

// Run queues fn on the storage's goroutine; queued functions run one at a
// time in order. It reports false (fn not queued) when the storage is
// closed or too many functions are waiting.
func (s *Storage) Run(fn func()) bool {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if s.qclosed || len(s.queue) >= MaxPendingOps {
		return false
	}
	s.queue = append(s.queue, fn)
	if !s.running {
		s.running = true
		go s.drain()
	}
	return true
}

func (s *Storage) drain() {
	for {
		s.qmu.Lock()
		if len(s.queue) == 0 {
			s.queue = nil
			s.running = false
			s.qmu.Unlock()
			return
		}
		fn := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.qmu.Unlock()
		runSafe(fn)
	}
}

func runSafe(fn func()) {
	defer func() { _ = recover() }() // a failing callback must not stop the queue
	fn()
}

// Reserve reserves n bytes of the queue's budget for a write about to be
// queued; false when they do not fit (QuotaExceededError). Release
// returns them.
func (s *Storage) Reserve(n int64) bool {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	if n < 0 || n > MaxPendingBytes-s.pending {
		return false
	}
	s.pending += n
	return true
}

// Release returns bytes taken by Reserve.
func (s *Storage) Release(n int64) {
	s.qmu.Lock()
	s.pending -= n
	if s.pending < 0 {
		s.pending = 0
	}
	s.qmu.Unlock()
}

// --- loading ---

func (s *Storage) quota() int64 {
	if s.opts.Quota == nil {
		return 0
	}
	return s.opts.Quota()
}

func (s *Storage) changed() {
	if s.opts.OnChange != nil {
		s.opts.OnChange()
	}
}

func (s *Storage) access() {
	if s.opts.OnAccess != nil {
		s.opts.OnAccess()
	}
}

// ensure indexes the store (mu held). A store file that does not exist
// is not created: the storage is empty until a cache is created
// (openStore).
func (s *Storage) ensure() error {
	if s.closed {
		return errClosed
	}
	if s.loaded {
		return nil
	}
	if s.opts.Path != "" {
		if _, err := os.Lstat(s.opts.Path); os.IsNotExist(err) {
			s.loaded = true
			s.resetIndex()
			return nil
		}
	}
	return s.openStore()
}

// openStore opens (creating it if needed) and indexes the store (mu
// held).
func (s *Storage) openStore() error {
	var st *kv.Store
	if s.opts.Path == "" {
		st = kv.OpenMemory(s.opts.KV)
	} else {
		if err := os.MkdirAll(filepath.Dir(s.opts.Path), 0o700); err != nil {
			return errf("UnknownError", "The cache storage could not be opened.")
		}
		var err error
		st, err = kv.Open(s.opts.Path, s.opts.KV)
		if err != nil {
			return errf("UnknownError", "The cache storage could not be opened.")
		}
	}
	s.st = st
	s.loaded = true
	s.resetIndex()
	s.load()
	return nil
}

func (s *Storage) resetIndex() {
	s.caches = nil
	s.byName = map[string]*cache{}
	s.byID = map[uint64]*cache{}
	s.nextID, s.nextSeq = 1, 1
	s.usage, s.entries, s.indexBytes = 0, 0, 0
}

func cacheSize(name string) int64 { return int64(len(name)) + 9 + entryOverhead }

func entrySize(metaLen int, bodyLen, padding int64) int64 {
	return int64(metaLen) + bodyLen + padding + 2*17 + entryOverhead
}

// load rebuilds the index from the store, deleting what is corrupt,
// orphaned or beyond the limits (mu held).
func (s *Storage) load() {
	st := s.st
	var del [][]byte
	var delRanges [][2][]byte
	writeHeader := false
	hv, ok, err := st.Get([]byte{keyHeader})
	var padKey [32]byte
	var hasKey bool
	if err == nil && ok {
		s.nextID, s.nextSeq, padKey, hasKey, err = decodeHeaderWithKey(hv)
	}
	if err != nil || !ok {
		// no header (new store) or a corrupt one: start empty
		s.nextID, s.nextSeq = 1, 1
		if st.Len() > 0 {
			delRanges = append(delRanges, [2][]byte{nil, nil})
		}
		writeHeader = true
	} else {
		if hasKey {
			s.padMu.Lock()
			s.padKey = padKey
			s.padKeySet = true
			s.padMu.Unlock()
		} else {
			// Legacy v1 header without a persisted padding key: upgrade on load.
			writeHeader = true
		}
		st.Ascend([]byte{keyCache}, []byte{keyMeta}, func(k []byte) bool {
			if len(k) != 9 {
				del = append(del, k)
				return true
			}
			id := binary.BigEndian.Uint64(k[1:])
			v, ok, err := st.Get(k)
			var name string
			if err == nil && ok {
				name, err = decodeCacheRec(v)
			}
			if err != nil || !ok || id == 0 || id >= s.nextID || s.byName[name] != nil ||
				len(s.caches) >= MaxCaches || s.indexBytes+int64(len(name)) > MaxIndexBytes {
				del = append(del, k)
				if id != 0 {
					lo, hi := entryRange(keyMeta, id)
					delRanges = append(delRanges, [2][]byte{lo, hi})
					lo, hi = entryRange(keyBody, id)
					delRanges = append(delRanges, [2][]byte{lo, hi})
				}
				return true
			}
			c := &cache{id: id, name: name, byURL: map[string][]*entry{}}
			s.caches = append(s.caches, c)
			s.byName[name] = c
			s.byID[id] = c
			s.usage += cacheSize(name)
			s.indexBytes += int64(len(name))
			return true
		})
		type ek struct{ id, seq uint64 }
		withBody := map[ek]bool{}
		st.Ascend([]byte{keyMeta}, []byte{keyBody}, func(k []byte) bool {
			id, seq, ok := parseEntryKey(k)
			c := s.byID[id]
			if !ok || c == nil || seq == 0 || seq >= s.nextSeq {
				del = append(del, k)
				if ok {
					del = append(del, entryKey(keyBody, id, seq))
				}
				return true
			}
			v, found, err := st.Get(k)
			var m *meta
			if err == nil && found {
				m, err = decodeMeta(v)
			}
			url := ""
			if m != nil {
				url = stripFragment(m.Request.URL)
			}
			if err != nil || !found || len(c.entries) >= MaxEntriesPerCache || s.entries >= MaxEntries ||
				s.indexBytes+int64(len(url)) > MaxIndexBytes || (m.bodyLen > 0 && !st.Has(entryKey(keyBody, id, seq))) {
				del = append(del, k, entryKey(keyBody, id, seq))
				return true
			}
			if m.bodyLen > 0 {
				withBody[ek{id, seq}] = true
			}
			e := &entry{seq: seq, url: url, size: entrySize(len(v), m.bodyLen, m.padding)}
			c.entries = append(c.entries, e)
			c.byURL[url] = append(c.byURL[url], e)
			s.entries++
			s.usage += e.size
			s.indexBytes += int64(len(url))
			return true
		})
		st.Ascend([]byte{keyBody}, []byte{keyBody + 1}, func(k []byte) bool {
			id, seq, ok := parseEntryKey(k)
			if !ok || !withBody[ek{id, seq}] {
				del = append(del, k)
			}
			return true
		})
		if _, ok := st.Ceil([]byte{keyBody + 1}, true); ok {
			delRanges = append(delRanges, [2][]byte{{keyBody + 1}, nil})
		}
	}
	if len(del) == 0 && len(delRanges) == 0 && !writeHeader {
		return
	}
	tx := st.Begin()
	for _, r := range delRanges {
		tx.DeleteRange(r[0], r[1])
	}
	for _, k := range del {
		tx.Delete(k)
	}
	tx.Put([]byte{keyHeader}, s.headerBytes(s.nextID, s.nextSeq))
	_ = tx.Commit(false) // on failure the garbage stays; the index ignores it
}

// --- matching ---

func stripFragment(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

func stripSearch(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i]
	}
	return u
}

// headerValue is the combined value of name in h (Fetch "get").
func headerValue(h []Header, name string) (string, bool) {
	var b strings.Builder
	found := false
	for _, kv := range h {
		if strings.EqualFold(kv.Name, name) {
			if found {
				b.WriteString(", ")
				b.WriteString(kv.Value)
			} else {
				b.WriteString(kv.Value)
				found = true
			}
		}
	}
	return b.String(), found
}

// headerMap indexes headers by lowercase name (combining duplicates with ", ").
func headerMap(h []Header) map[string]string {
	m := make(map[string]string, len(h))
	var builders map[string]*strings.Builder
	for _, kv := range h {
		k := strings.ToLower(kv.Name)
		if prev, ok := m[k]; ok {
			if builders == nil {
				builders = map[string]*strings.Builder{}
			}
			b := builders[k]
			if b == nil {
				b = &strings.Builder{}
				b.WriteString(prev)
				builders[k] = b
			}
			b.WriteString(", ")
			b.WriteString(kv.Value)
			continue
		}
		m[k] = kv.Value
	}
	for k, b := range builders {
		m[k] = b.String()
	}
	return m
}

// VaryNames returns the unique field names of the Vary header of h (lowercase);
// star reports a "*" member. Always scans the entire header for "*" so dummy
// tokens cannot hide a wildcard.
func VaryNames(h []Header) (names []string, star bool) {
	v, ok := headerValue(h, "vary")
	if !ok {
		return nil, false
	}
	var seen map[string]bool
	for len(v) > 0 {
		var f string
		if i := strings.IndexByte(v, ','); i >= 0 {
			f, v = v[:i], v[i+1:]
		} else {
			f, v = v, ""
		}
		f = strings.ToLower(strings.Trim(f, " \t"))
		if f == "" {
			continue
		}
		if f == "*" {
			star = true
			continue
		}
		if seen == nil {
			seen = map[string]bool{}
		}
		if seen[f] {
			continue
		}
		if len(names) >= MaxHeaders {
			// Overflow is non-matchable (treated as Vary: *).
			return names, true
		}
		seen[f] = true
		names = append(names, f)
	}
	return names, star
}

// varyMatches implements step 4-5 of "request matches cached item".
func varyMatches(query, stored, respHeader []Header) bool {
	names, star := VaryNames(respHeader)
	if star {
		return false
	}
	if len(names) == 0 {
		return true
	}
	if len(names) == 1 {
		a, aok := headerValue(query, names[0])
		b, bok := headerValue(stored, names[0])
		return aok == bok && a == b
	}
	qm := headerMap(query)
	sm := headerMap(stored)
	for _, n := range names {
		a, aok := qm[n]
		b, bok := sm[n]
		if aok != bok || a != b {
			return false
		}
	}
	return true
}

type hit struct {
	e    *entry
	meta *meta
}

// query returns the entries of c matching req (nil: all), in order, with
// their metadata and, if bodies, their bodies; at most limit (0: all).
// mu held.
func (s *Storage) query(c *cache, req *Request, opts QueryOptions, limit int, bodies bool, budget *int64) ([]hit, error) {
	var cands []*entry
	switch {
	case req == nil:
		cands = c.entries
	case !opts.IgnoreMethod && req.Method != "GET":
		return nil, nil
	case opts.IgnoreSearch:
		q := stripSearch(stripFragment(req.URL))
		for _, e := range c.entries {
			if stripSearch(e.url) == q {
				cands = append(cands, e)
			}
		}
	default:
		cands = c.byURL[stripFragment(req.URL)]
	}
	var out []hit
	for _, e := range cands {
		v, ok, err := s.st.Get(entryKey(keyMeta, c.id, e.seq))
		if err != nil || !ok {
			continue
		}
		m, err := decodeMeta(v)
		if err != nil {
			continue
		}
		if req != nil && !opts.IgnoreVary && !varyMatches(req.Header, m.Request.Header, m.Response.Header) {
			continue
		}
		*budget += int64(len(v))
		if bodies && m.bodyLen > 0 {
			*budget += m.bodyLen
			if *budget > MaxResultBytes {
				return nil, quotaErr("The result is too large.")
			}
			b, ok, err := s.st.Get(entryKey(keyBody, c.id, e.seq))
			if err != nil || !ok || int64(len(b)) != m.bodyLen {
				continue // damaged on disk: not served
			}
			m.Response.Body = b
		}
		if *budget > MaxResultBytes {
			return nil, quotaErr("The result is too large.")
		}
		out = append(out, hit{e, m})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// --- CacheStorage operations ---

// Open returns the cache named name, creating it if needed.
func (s *Storage) Open(name string) (CacheID, error) {
	if len(name) > MaxNameLen {
		return CacheID{}, quotaErr("The cache name is too long.")
	}
	s.access()
	q := s.quota()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return CacheID{}, err
	}
	if c := s.byName[name]; c != nil {
		return CacheID{c.id, s.epoch}, nil
	}
	if s.st == nil {
		if err := s.openStore(); err != nil {
			return CacheID{}, err
		}
	}
	if len(s.byID) >= MaxCaches || s.nextID >= maxID || s.indexBytes+int64(len(name)) > MaxIndexBytes {
		return CacheID{}, quotaErr("Too many caches.")
	}
	size := cacheSize(name)
	if q > 0 && s.usage+size > q {
		return CacheID{}, quotaErr("The storage quota was exceeded.")
	}
	id := s.nextID
	tx := s.st.Begin()
	if err := tx.Put(cacheKey(id), encodeCacheRec(name)); err != nil {
		tx.Rollback()
		return CacheID{}, quotaErr("The cache name is too long.")
	}
	tx.Put([]byte{keyHeader}, s.headerBytes(id+1, s.nextSeq))
	if err := tx.Commit(false); err != nil {
		return CacheID{}, errf("UnknownError", "The cache could not be created.")
	}
	s.nextID = id + 1
	c := &cache{id: id, name: name, byURL: map[string][]*entry{}}
	s.caches = append(s.caches, c)
	s.byName[name] = c
	s.byID[id] = c
	s.usage += size
	s.indexBytes += int64(len(name))
	s.notify = true
	return CacheID{id, s.epoch}, nil
}

// unlockNotify releases mu and reports a usage change if one happened.
func (s *Storage) unlockNotify() {
	n := s.notify
	s.notify = false
	s.mu.Unlock()
	if n {
		s.changed()
	}
}

// Has reports whether a cache named name exists.
func (s *Storage) Has(name string) (bool, error) {
	s.access()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(); err != nil {
		return false, err
	}
	return s.byName[name] != nil, nil
}

// Names returns the cache names in creation order.
func (s *Storage) Names() ([]string, error) {
	s.access()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	out := make([]string, len(s.caches))
	for i, c := range s.caches {
		out[i] = c.name
	}
	return out, nil
}

// Delete deletes the cache named name and reports whether it existed.
// As in Chromium, a cache that script still holds (Retain) keeps working
// through its CacheID until the last ReleaseCache; it is no longer
// listed, and its entries are dropped at the next load if the process
// ends first.
func (s *Storage) Delete(name string) (bool, error) {
	s.access()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return false, err
	}
	c := s.byName[name]
	if c == nil {
		return false, nil
	}
	tx := s.st.Begin()
	tx.Delete(cacheKey(c.id))
	if c.refs <= 0 {
		lo, hi := entryRange(keyMeta, c.id)
		tx.DeleteRange(lo, hi)
		lo, hi = entryRange(keyBody, c.id)
		tx.DeleteRange(lo, hi)
	}
	if err := tx.Commit(false); err != nil {
		return false, errf("UnknownError", "The cache could not be deleted.")
	}
	for i, x := range s.caches {
		if x == c {
			s.caches = append(s.caches[:i:i], s.caches[i+1:]...)
			break
		}
	}
	delete(s.byName, name)
	s.usage -= cacheSize(name)
	s.indexBytes -= int64(len(name))
	if c.refs > 0 {
		c.doomed = true
	} else {
		s.dropCache(c)
	}
	s.notify = true
	return true, nil
}

// dropCache removes a cache whose records are gone from the index (mu
// held).
func (s *Storage) dropCache(c *cache) {
	delete(s.byID, c.id)
	for _, e := range c.entries {
		s.usage -= e.size
		s.indexBytes -= int64(len(e.url))
	}
	s.entries -= len(c.entries)
	c.entries, c.byURL = nil, map[string][]*entry{}
}

// Retain records that script holds the cache (a Cache object).
func (s *Storage) Retain(id CacheID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.cacheOf(id); c != nil {
		c.refs++
	}
}

// ReleaseCache undoes Retain; the last release of a deleted cache
// deletes its entries.
func (s *Storage) ReleaseCache(id CacheID) {
	s.mu.Lock()
	defer s.unlockNotify()
	c := s.cacheOf(id)
	if c == nil {
		return
	}
	if c.refs--; c.refs > 0 || !c.doomed {
		return
	}
	if s.st != nil {
		tx := s.st.Begin()
		lo, hi := entryRange(keyMeta, c.id)
		tx.DeleteRange(lo, hi)
		lo, hi = entryRange(keyBody, c.id)
		tx.DeleteRange(lo, hi)
		_ = tx.Commit(false) // on failure the next load drops the orphans
	}
	s.dropCache(c)
	s.notify = true
}

// MatchAny is CacheStorage.match: the first match in the cache named
// cacheName (if hasName) or in every cache in creation order; nil if
// none.
func (s *Storage) MatchAny(cacheName string, hasName bool, req *Request, opts QueryOptions) (*Entry, error) {
	s.access()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	list := s.caches
	if hasName {
		c := s.byName[cacheName]
		if c == nil {
			return nil, nil
		}
		list = []*cache{c}
	}
	var budget int64
	for _, c := range list {
		hs, err := s.query(c, req, opts, 1, true, &budget)
		if err != nil {
			return nil, err
		}
		if len(hs) > 0 {
			return &hs[0].meta.Entry, nil
		}
	}
	return nil, nil
}

// --- Cache operations ---

// cacheOf returns the live cache of id (mu held, store loaded).
func (s *Storage) cacheOf(id CacheID) *cache {
	if id.epoch != s.epoch {
		return nil
	}
	return s.byID[id.id]
}

// Match returns the entries of cache id matching req (nil: all) in
// insertion order, at most limit (0: all), with bodies if asked.
func (s *Storage) Match(id CacheID, req *Request, opts QueryOptions, limit int, bodies bool) ([]Entry, error) {
	s.access()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	c := s.cacheOf(id)
	if c == nil {
		return nil, nil
	}
	var budget int64
	hs, err := s.query(c, req, opts, limit, bodies, &budget)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(hs))
	for i, h := range hs {
		out[i] = h.meta.Entry
	}
	return out, nil
}

// DeleteEntries deletes the entries of cache id matching req and reports
// whether there were any. Streams candidate metadata one entry at a time so
// deletions never fail on MaxResultBytes or retain all metadata in memory.
func (s *Storage) DeleteEntries(id CacheID, req *Request, opts QueryOptions) (bool, error) {
	s.access()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return false, err
	}
	c := s.cacheOf(id)
	if c == nil || req == nil {
		return false, nil
	}
	if !opts.IgnoreMethod && req.Method != "GET" {
		return false, nil
	}
	var cands []*entry
	if opts.IgnoreSearch {
		q := stripSearch(stripFragment(req.URL))
		for _, e := range c.entries {
			if stripSearch(e.url) == q {
				cands = append(cands, e)
			}
		}
	} else {
		cands = c.byURL[stripFragment(req.URL)]
	}
	var matched []*entry
	for _, e := range cands {
		if opts.IgnoreVary {
			matched = append(matched, e)
			continue
		}
		v, ok, err := s.st.Get(entryKey(keyMeta, c.id, e.seq))
		if err != nil || !ok {
			continue
		}
		m, err := decodeMeta(v)
		if err != nil {
			continue
		}
		if varyMatches(req.Header, m.Request.Header, m.Response.Header) {
			matched = append(matched, e)
		}
	}
	if len(matched) == 0 {
		return false, nil
	}
	gone := make(map[*entry]bool, len(matched))
	tx := s.st.Begin()
	for _, e := range matched {
		gone[e] = true
		tx.Delete(entryKey(keyMeta, c.id, e.seq))
		tx.Delete(entryKey(keyBody, c.id, e.seq))
	}
	if err := tx.Commit(false); err != nil {
		return false, errf("UnknownError", "The entries could not be deleted.")
	}
	s.removeEntries(c, gone)
	s.notify = true
	return true, nil
}

// removeEntries drops entries from c's index and the accounting (mu
// held).
func (s *Storage) removeEntries(c *cache, gone map[*entry]bool) {
	if len(gone) == 0 {
		return
	}
	kept := c.entries[:0]
	for _, e := range c.entries {
		if gone[e] {
			s.usage -= e.size
			s.indexBytes -= int64(len(e.url))
			s.entries--
			continue
		}
		kept = append(kept, e)
	}
	for i := len(kept); i < len(c.entries); i++ {
		c.entries[i] = nil
	}
	c.entries = kept
	for e := range gone {
		l := c.byURL[e.url]
		out := l[:0]
		for _, x := range l {
			if !gone[x] {
				out = append(out, x)
			}
		}
		if len(out) == 0 {
			delete(c.byURL, e.url)
		} else {
			c.byURL[e.url] = out
		}
	}
}

// Put stores entries in cache id as one atomic batch. Each replaces the
// entries of the same URL (fragment removed); with rejectDuplicates two
// entries of one URL in the batch are an InvalidStateError (addAll),
// otherwise the last wins. Bodies are taken from Response.Body.
func (s *Storage) Put(id CacheID, entries []Entry, rejectDuplicates bool) error {
	if len(entries) == 0 {
		return nil
	}
	if len(entries) > MaxBatchEntries {
		return quotaErr("Too many entries in one operation.")
	}
	type item struct {
		url  string
		meta []byte
		body []byte
		size int64
	}
	items := make([]item, 0, len(entries))
	index := map[string]int{}
	var batch int64
	for i := range entries {
		e := &entries[i]
		r, p := &e.Request, &e.Response
		if r.Method != "GET" {
			return errf("TypeError", "Request method '"+r.Method+"' is unsupported")
		}
		if p.Status == 206 {
			return errf("TypeError", "Partial response (status code 206) is unsupported")
		}
		if _, star := VaryNames(p.Header); star {
			return errf("TypeError", "Vary header contains *")
		}
		url := stripFragment(r.URL)
		if url == "" || len(url) > MaxURLLen {
			return quotaErr("The request URL is too long.")
		}
		if len(r.Header) > MaxHeaders || len(p.Header) > MaxHeaders || len(p.URLList) > MaxURLList {
			return quotaErr("Too many headers.")
		}
		if err := validateMetaBounds(r, p, url); err != nil {
			return err
		}
		if len(p.Body) > MaxBodySize {
			return quotaErr("The response body is too large.")
		}
		m := &meta{Entry: Entry{Request: *r, Response: *p}, bodyLen: int64(len(p.Body))}
		m.Request.URL = url
		m.Response.Body = nil
		if p.NullBody {
			m.bodyLen = 0
		}
		if p.Type == "opaque" || p.Type == "opaqueredirect" {
			m.padding = s.paddingFor(url, p, m.bodyLen)
		}
		mb := encodeMeta(m)
		if len(mb) > MaxMetaSize {
			return quotaErr("The request or response metadata is too large.")
		}
		batch += int64(len(mb)) + m.bodyLen
		if batch > MaxBatchBytes {
			return quotaErr("The operation stores too many bytes at once.")
		}
		it := item{url: url, meta: mb, size: entrySize(len(mb), m.bodyLen, m.padding)}
		if m.bodyLen > 0 {
			it.body = p.Body
		}
		if j, dup := index[url]; dup {
			if rejectDuplicates {
				return errf("InvalidStateError", "duplicate requests ("+url+")")
			}
			items[j] = it
			continue
		}
		index[url] = len(items)
		items = append(items, it)
	}
	s.access()
	q := s.quota()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return err
	}
	c := s.cacheOf(id)
	if c == nil {
		return errDeleted
	}
	gone := map[*entry]bool{}
	var delta, freedIndex int64
	for _, it := range items {
		for _, e := range c.byURL[it.url] {
			if !gone[e] {
				gone[e] = true
				delta -= e.size
				freedIndex += int64(len(e.url))
			}
		}
		delta += it.size
	}
	if len(c.entries)-len(gone)+len(items) > MaxEntriesPerCache || s.entries-len(gone)+len(items) > MaxEntries {
		return quotaErr("Too many entries in the cache.")
	}
	var addIndex int64
	for _, it := range items {
		addIndex += int64(len(it.url))
	}
	if s.indexBytes-freedIndex+addIndex > MaxIndexBytes {
		return quotaErr("The cache keys are too large.")
	}
	if delta > 0 && q > 0 && s.usage+delta > q {
		return quotaErr("The storage quota was exceeded.")
	}
	if s.nextSeq+uint64(len(items)) >= maxID {
		return quotaErr("The cache storage is full.")
	}
	tx := s.st.Begin()
	for e := range gone {
		tx.Delete(entryKey(keyMeta, c.id, e.seq))
		tx.Delete(entryKey(keyBody, c.id, e.seq))
	}
	seq := s.nextSeq
	added := make([]*entry, len(items))
	for i, it := range items {
		err := tx.Put(entryKey(keyMeta, c.id, seq), it.meta)
		if err == nil && len(it.body) > 0 {
			err = tx.Put(entryKey(keyBody, c.id, seq), it.body)
		}
		if err != nil {
			tx.Rollback()
			return quotaErr("The response is too large.")
		}
		added[i] = &entry{seq: seq, url: it.url, size: it.size}
		seq++
	}
	tx.Put([]byte{keyHeader}, s.headerBytes(s.nextID, seq))
	if err := tx.Commit(false); err != nil {
		if errors.Is(err, kv.ErrTxnTooLarge) || errors.Is(err, kv.ErrValueTooLarge) {
			return quotaErr("The operation stores too many bytes at once.")
		}
		return errf("UnknownError", "The entries could not be stored.")
	}
	s.nextSeq = seq
	s.removeEntries(c, gone)
	for _, e := range added {
		c.entries = append(c.entries, e)
		c.byURL[e.url] = append(c.byURL[e.url], e)
		s.usage += e.size
		s.indexBytes += int64(len(e.url))
		s.entries++
	}
	s.notify = true
	return nil
}

// validateMetaBounds checks decodeMeta's per-field bounds and an upper bound
// on total metadata bytes before encodeMeta allocates, preventing both
// pre-quota memory spikes and entries that decodeMeta would later reject.
func validateMetaBounds(r *Request, p *Response, url string) error {
	if len(r.Method) > MaxMethodLen || len(p.Type) > 32 || p.Status < 0 || p.Status > 999 || len(p.StatusText) > MaxURLLen {
		return quotaErr("The request or response metadata is invalid or too large.")
	}
	total := len(url) + len(r.Method) + len(p.Type) + len(p.StatusText)
	for _, s := range []string{r.Mode, r.Credentials, r.Cache, r.Redirect, r.Referrer, r.ReferrerPolicy, r.Integrity} {
		if len(s) > MaxURLLen {
			return quotaErr("The request or response metadata is too large.")
		}
		total += len(s)
	}
	for _, u := range p.URLList {
		if len(u) > MaxURLLen {
			return quotaErr("The request or response metadata is too large.")
		}
		total += len(u)
		if total > MaxMetaSize {
			return quotaErr("The request or response metadata is too large.")
		}
	}
	for _, hs := range [][]Header{r.Header, p.Header} {
		for _, h := range hs {
			if len(h.Name) > MaxMetaSize || len(h.Value) > MaxMetaSize {
				return quotaErr("The request or response metadata is too large.")
			}
			total += len(h.Name) + len(h.Value) + 2
			if total > MaxMetaSize {
				return quotaErr("The request or response metadata is too large.")
			}
		}
	}
	return nil
}

func (s *Storage) initPadKey() ([32]byte, bool) {
	s.padMu.Lock()
	defer s.padMu.Unlock()
	if !s.padKeySet {
		r := s.opts.Rand
		if r == nil {
			r = rand.Reader
		}
		if _, err := io.ReadFull(r, s.padKey[:]); err != nil {
			return [32]byte{}, false
		}
		s.padKeySet = true
	}
	return s.padKey, true
}

func (s *Storage) headerBytes(nextID, nextSeq uint64) []byte {
	if key, ok := s.initPadKey(); ok {
		return encodeHeaderWithKey(nextID, nextSeq, key)
	}
	return encodeHeader(nextID, nextSeq)
}

// paddingFor returns deterministic per-bucket HMAC padding in [0, PaddingRange]
// for an opaque response, so storing or cloning the same response repeatedly
// (within or across restarts) yields the exact same padding.
func (s *Storage) paddingFor(url string, p *Response, bodyLen int64) int64 {
	key, ok := s.initPadKey()
	if !ok {
		return PaddingRange / 2
	}

	mac := hmac.New(sha256.New, key[:])
	var tmp [8]byte
	writeStr := func(v string) {
		binary.LittleEndian.PutUint64(tmp[:], uint64(len(v)))
		mac.Write(tmp[:])
		mac.Write([]byte(v))
	}
	writeStr(url)
	writeStr(p.Type)
	binary.LittleEndian.PutUint64(tmp[:], uint64(p.Status))
	mac.Write(tmp[:])
	binary.LittleEndian.PutUint64(tmp[:], uint64(bodyLen))
	mac.Write(tmp[:])
	binary.LittleEndian.PutUint64(tmp[:], uint64(len(p.URLList)))
	mac.Write(tmp[:])
	for _, u := range p.URLList {
		writeStr(u)
	}
	sum := mac.Sum(nil)
	return int64(binary.LittleEndian.Uint64(sum[:8]) % (PaddingRange + 1))
}

// --- accounting and lifetime ---

// Usage returns the bytes the storage accounts (metadata, bodies,
// padding and a fixed overhead per entry and cache). It opens the store
// if needed.
func (s *Storage) Usage() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ensure() != nil {
		return 0
	}
	return s.usage
}

// LoadedUsage returns the usage if the store is open (ok false
// otherwise); it never touches the disk.
func (s *Storage) LoadedUsage() (usage int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, s.loaded
}

// DeleteAll deletes every cache and the store file (clearing site data,
// eviction). The storage stays usable; existing CacheIDs become invalid.
func (s *Storage) DeleteAll() {
	s.mu.Lock()
	if s.st != nil {
		s.st.Close()
		s.st = nil
	}
	if s.opts.Path != "" {
		os.Remove(s.opts.Path)
	}
	s.loaded = false
	s.resetIndex()
	s.epoch++ // CacheIDs handed out before the wipe never come back
	s.padMu.Lock()
	s.padKeySet = false
	s.padKey = [32]byte{}
	s.padMu.Unlock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		s.changed()
	}
}

// Close closes the store (profile shutdown); a memory store drops its
// data. Later operations fail.
func (s *Storage) Close() error {
	s.qmu.Lock()
	s.qclosed = true
	s.qmu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	if s.st != nil {
		err = s.st.Close()
		s.st = nil
	}
	s.resetIndex()
	s.padMu.Lock()
	s.padKeySet = false
	s.padKey = [32]byte{}
	s.padMu.Unlock()
	return err
}
