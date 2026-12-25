package profile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Web Storage limits.
const (
	// StorageQuotaUnits is the Web Storage quota of one area: keys and
	// values together, in UTF-16 code units (5 Mi characters, as in
	// Chromium).
	StorageQuotaUnits = 5 << 20
	// MaxStorageBytes caps one area's keys and values in UTF-8 bytes, a
	// backstop for the disk (a full area of BMP characters takes at most
	// 15 MiB).
	MaxStorageBytes = 16 << 20
	// maxStorageJSONBytes caps an area's serialized JSON item bytes so
	// control-character or lone-surrogate escaping cannot amplify disk
	// usage 6x-18x or exceed readState's reload limit (2*MaxStorageBytes+1 MiB).
	maxStorageJSONBytes = 2 * MaxStorageBytes
	// MaxLocalStorageTotal caps the localStorage of all origins of a
	// persistent profile together (UTF-8 bytes of keys and values; file
	// sizes for areas not loaded). A write past it evicts the least
	// recently used areas first; see storageSet.reserve.
	MaxLocalStorageTotal = 256 << 20
	// MemoryLocalStorageTotal is that cap for in-memory (private)
	// profiles.
	MemoryLocalStorageTotal = 64 << 20
	// maxStorageSubs bounds the subscribers of one area (one per open
	// document that uses it).
	maxStorageSubs = 4096
)

// ErrQuotaExceeded is returned by Storage.Set beyond the area's quota,
// or when the profile's localStorage cap cannot be met even by evicting
// other origins.
var ErrQuotaExceeded = errors.New("QuotaExceededError: localStorage quota exceeded")

// Storage is one origin's Web Storage area: a localStorage area of a
// profile (Profile.LocalStorageFor), or a standalone in-memory area
// (NewMemoryStorage: sessionStorage, pages without a profile). Its
// method set includes webapi.Storage and webapi.StorageSwapper. Keys
// keep insertion order (Key(i); Chromium's order is that of a hash
// table, so no page can rely on an order). All methods are
// goroutine-safe; every document of the area shares one Storage.
//
// Subscribe delivers the changes made by one document to the others
// (the HTML storage event).
type Storage struct {
	origin string
	top    string      // top-level site of a third-party (partitioned) area; "" first party
	file   string      // file name in the localstorage directory
	set    *storageSet // owning profile set; nil for NewMemoryStorage
	// noSave: the area's file could not be loaded nor set aside, so
	// its in-memory state is not what is stored: it is never written
	// (nor removed) in this run
	noSave bool

	mu       sync.Mutex
	m        map[string]string
	keys     []string
	size     int // UTF-8 bytes of keys and values
	units    int // UTF-16 code units of keys and values
	jsonSize int // approximate marshaled JSON bytes of items

	used atomic.Int64 // last use (opened or written), Unix ns: eviction order

	subMu sync.Mutex
	subs  atomic.Pointer[[]*StorageSub] // copy on write
}

// NewMemoryStorage returns an empty standalone in-memory area of
// origin: the per-area quota applies, not a profile's cap.
func NewMemoryStorage(origin string) *Storage {
	return &Storage{origin: origin, m: map[string]string{}}
}

// LocalStorage returns the first-party localStorage area of a serialized
// origin (as produced by netload.Origin, e.g. "https://example.com"):
// LocalStorageFor(StorageKey{SiteOf(origin), origin}). Opaque origins
// ("null", "") get nil: such documents must not have storage (convert to
// webapi.Storage only after the nil check, or the interface is non-nil).
func (p *Profile) LocalStorage(origin string) *Storage {
	if origin == "" || origin == "null" {
		return nil
	}
	return p.LocalStorageFor(StorageKey{TopSite: SiteOf(origin), Origin: origin})
}

// LocalStorageFor returns the localStorage area of an origin in a
// storage partition (nil if key is not valid). First-party areas keep
// the file of the unpartitioned layout (named by the origin alone), so
// data stored before partitioning stays the origin's first-party data;
// third-party areas are named by top-level site and origin and record
// the top-level site in the file.
func (p *Profile) LocalStorageFor(key StorageKey) *Storage {
	if key.Origin == "" || key.Origin == "null" || !key.Valid() {
		return nil
	}
	top := key.TopSite
	if key.FirstParty() {
		top = ""
	}
	return p.storage.get(top, key.Origin)
}

// Origin returns the origin this area belongs to.
func (s *Storage) Origin() string { return s.origin }

// TopSite returns the top-level site of a third-party area ("" for a
// first-party area).
func (s *Storage) TopSite() string { return s.top }

func (s *Storage) bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(s.size)
}

func (s *Storage) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys)
}

func (s *Storage) Key(i int) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.keys) {
		return "", false
	}
	return s.keys[i], true
}

func (s *Storage) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok
}

func (s *Storage) Set(key, value string) error {
	_, _, err := s.Swap(key, value)
	return err
}

// Swap sets key to value and returns the previous value (had false: the
// key was new). Setting the value a key already has changes nothing.
// It enforces the area's quota (StorageQuotaUnits, MaxStorageBytes) and
// the profile's localStorage cap: a write that grows a profile area past
// the cap first evicts the least recently used areas of other origins
// that no open document uses; if that is not enough, nothing changes
// and the error is ErrQuotaExceeded.
func (s *Storage) Swap(key, value string) (old string, had bool, err error) {
	if len(key) > MaxStorageBytes || len(value) > MaxStorageBytes {
		return "", false, ErrQuotaExceeded
	}
	s.mu.Lock()
	old, had = s.m[key]
	if had && old == value {
		s.mu.Unlock()
		return old, true, nil
	}
	ns, nu, nj := s.sizesAfterLocked(key, value, old, had)
	if ns > MaxStorageBytes || nu > StorageQuotaUnits || nj > maxStorageJSONBytes {
		s.mu.Unlock()
		return old, had, ErrQuotaExceeded
	}
	if s.set != nil && ns > s.size {
		s.mu.Unlock()
		return s.swapGrow(key, value)
	}
	s.applyLocked(key, value, had, ns, nu, nj)
	s.mu.Unlock()
	s.changed()
	return old, had, nil
}

// swapGrow is Swap for a write that grows a profile area: growing
// writes are serialized per profile, so the cap check, the eviction it
// may need and the write are one step.
func (s *Storage) swapGrow(key, value string) (old string, had bool, err error) {
	ss := s.set
	ss.growMu.Lock()
	defer ss.growMu.Unlock()
	s.mu.Lock()
	old, had = s.m[key] // the area may have changed meanwhile
	if had && old == value {
		s.mu.Unlock()
		return old, true, nil
	}
	ns, nu, nj := s.sizesAfterLocked(key, value, old, had)
	if ns > MaxStorageBytes || nu > StorageQuotaUnits || nj > maxStorageJSONBytes {
		s.mu.Unlock()
		return old, had, ErrQuotaExceeded
	}
	if d := ns - s.size; d > 0 && !ss.reserve(s, int64(d)) {
		s.mu.Unlock()
		return old, had, ErrQuotaExceeded
	}
	s.applyLocked(key, value, had, ns, nu, nj)
	s.mu.Unlock()
	s.changed()
	return old, had, nil
}

// sizesAfterLocked returns the area's byte size, code unit count, and
// serialized JSON size after setting key (holding old if had) to value.
func (s *Storage) sizesAfterLocked(key, value, old string, had bool) (size, units, jsize int) {
	size = s.size + len(key) + len(value)
	units = s.units + units16(key) + units16(value)
	jsize = s.jsonSize + jsonItemSize(key, value)
	if had {
		size -= len(key) + len(old)
		units -= units16(key) + units16(old)
		jsize -= jsonItemSize(key, old)
	}
	return size, units, jsize
}

func (s *Storage) applyLocked(key, value string, had bool, size, units, jsize int) {
	delta := size - s.size
	s.size, s.units, s.jsonSize = size, units, jsize
	s.m[key] = value
	if !had {
		s.keys = append(s.keys, key)
	}
	s.touch()
	if s.set != nil && delta != 0 {
		s.set.account(int64(delta))
	}
}

func (s *Storage) Remove(key string) { s.Take(key) }

// Take removes key and returns the value it had (ok false: no such
// key, nothing changed).
func (s *Storage) Take(key string) (old string, ok bool) {
	s.mu.Lock()
	old, ok = s.m[key]
	if ok {
		d := len(key) + len(old)
		s.size -= d
		s.units -= units16(key) + units16(old)
		s.jsonSize -= jsonItemSize(key, old)
		delete(s.m, key)
		for i, k := range s.keys {
			if k == key {
				copy(s.keys[i:], s.keys[i+1:])
				s.keys[len(s.keys)-1] = ""
				s.keys = s.keys[:len(s.keys)-1]
				break
			}
		}
		s.touch()
		if s.set != nil {
			s.set.account(-int64(d))
		}
	}
	s.mu.Unlock()
	if ok {
		s.changed()
	}
	return old, ok
}

func (s *Storage) Clear() { s.ClearAll() }

// ClearAll empties the area and reports whether it held anything.
func (s *Storage) ClearAll() bool {
	s.mu.Lock()
	had := len(s.keys) > 0
	s.clearLocked()
	if had {
		s.touch()
	}
	s.mu.Unlock()
	if had {
		s.changed()
	}
	return had
}

func (s *Storage) clearLocked() {
	if s.set != nil && s.size != 0 {
		s.set.account(-int64(s.size))
	}
	s.m = map[string]string{}
	s.keys = nil
	s.size, s.units, s.jsonSize = 0, 0, 0
}

// evict empties the area for the profile's cap unless an open document
// uses it (a subscriber).
func (s *Storage) evict() {
	if s.inUse() {
		return
	}
	s.mu.Lock()
	had := len(s.keys) > 0
	s.clearLocked()
	s.mu.Unlock()
	if had {
		s.changed() // saved as a removal
	}
}

// touch records a use of the area (eviction order).
func (s *Storage) touch() { s.used.Store(time.Now().UnixNano()) }

func (s *Storage) changed() {
	if ss := s.set; ss != nil && ss.dir != "" && !s.noSave {
		ss.markDirty(s)
	}
}

// units16 returns the length of s in UTF-16 code units. Script strings
// reach Go as WTF-8 (a lone surrogate is a 3-byte sequence, one unit);
// 4-byte sequences are surrogate pairs.
func units16(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if b := s[i]; b&0xC0 != 0x80 {
			n++
			if b >= 0xF0 {
				n++
			}
		}
	}
	return n
}

// jsonItemSize returns an upper bound on the bytes encoding/json (with
// SetEscapeHTML(false)) writes for one {"k":"...","v":"..."}, item.
func jsonItemSize(k, v string) int {
	return jsonStringSize(k) + jsonStringSize(v) + 16
}

func jsonStringSize(s string) int {
	n := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b < 0x20:
				n += 6 // \u00xx
			case b == '"' || b == '\\':
				n += 2
			default:
				n++
			}
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			n += 6 // encoding/json replaces each invalid UTF-8 byte with \ufffd
		} else if r == '\u2028' || r == '\u2029' {
			n += 6
		} else {
			n += w
		}
		i += w
	}
	return n
}

// --- the storage event ---

// StorageChange is one change of a Storage area, as the HTML storage
// event reports it: setItem (Key, NewValue, OldValue unless OldNull),
// removeItem (Key, OldValue, NewNull) or clear (all three null).
type StorageChange struct {
	Key, OldValue, NewValue   string
	KeyNull, OldNull, NewNull bool
	URL                       string // the changing document's URL
}

// StorageSub is a subscription to a Storage area: one per document
// using it. Publish reports a change the document made to the other
// subscribers.
type StorageSub struct {
	s  *Storage
	fn func(StorageChange)
}

// Subscribe registers fn for the changes other subscribers publish. fn
// runs on the publishing goroutine and must not block or call back into
// the area (queue a task). An area has at most maxStorageSubs
// subscribers; past that the subscription can publish but receives
// nothing. While an area has subscribers, the profile's cap never evicts
// it.
func (s *Storage) Subscribe(fn func(StorageChange)) *StorageSub {
	sub := &StorageSub{s: s, fn: fn}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	cur := s.loadSubs()
	if len(cur) >= maxStorageSubs {
		return sub
	}
	next := make([]*StorageSub, len(cur), len(cur)+1)
	copy(next, cur)
	next = append(next, sub)
	s.subs.Store(&next)
	return sub
}

func (s *Storage) loadSubs() []*StorageSub {
	if p := s.subs.Load(); p != nil {
		return *p
	}
	return nil
}

// inUse reports whether an open document subscribes to the area.
func (s *Storage) inUse() bool { return len(s.loadSubs()) > 0 }

// Publish delivers c to every other subscriber of the area (never back
// to sub), on the calling goroutine.
func (sub *StorageSub) Publish(c StorageChange) {
	for _, o := range sub.s.loadSubs() {
		if o != sub {
			o.fn(c)
		}
	}
}

// Cancel ends the subscription (idempotent).
func (sub *StorageSub) Cancel() {
	s := sub.s
	s.subMu.Lock()
	defer s.subMu.Unlock()
	cur := s.loadSubs()
	for i, o := range cur {
		if o == sub {
			next := make([]*StorageSub, 0, len(cur)-1)
			next = append(next, cur[:i]...)
			next = append(next, cur[i+1:]...)
			s.subs.Store(&next)
			return
		}
	}
}

// storedItem is one key/value pair on disk.
type storedItem struct {
	K string `json:"k"`
	V string `json:"v"`
}

type storageFile struct {
	Version int          `json:"version"`
	Origin  string       `json:"origin"`
	Top     string       `json:"top,omitempty"` // third-party areas: the top-level site
	Items   []storedItem `json:"items"`
}

func (s *Storage) snapshot() storageFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := storageFile{Version: formatVersion, Origin: s.origin, Top: s.top, Items: make([]storedItem, 0, len(s.keys))}
	for _, k := range s.keys {
		f.Items = append(f.Items, storedItem{k, s.m[k]})
	}
	return f
}

// storageSet holds the open localStorage areas of a profile, saves the
// dirty ones (debounced) and keeps the profile's localStorage within its
// cap (limit): total counts the loaded areas' sizes and, once a growing
// write needed it (scanLocked), the sizes of the area files not loaded.
//
// Lock order: growMu, then an area's mu, then ss.mu; ss.mu is never held
// while an area's mu is taken, except in get for an area not yet shared.
type storageSet struct {
	dir   string // "" in memory
	saver *saver
	limit int64 // the profile's cap (tests lower it)

	growMu sync.Mutex // serializes growing writes (cap check, eviction, write)

	mu      sync.Mutex
	areas   map[string]*Storage
	dirty   map[*Storage]bool
	total   int64               // bytes of the loaded areas and of disk
	scanned bool                // disk is filled
	disk    map[string]diskArea // area files not loaded, by file name
}

// diskArea is an area file not loaded.
type diskArea struct {
	origin string
	size   int64
	used   time.Time // modification time: last write, or last load (get touches it)
}

func newStorageSet(dir string, delay time.Duration) *storageSet {
	ss := &storageSet{dir: dir, areas: map[string]*Storage{}, dirty: map[*Storage]bool{}, limit: MaxLocalStorageTotal}
	if dir != "" {
		ss.saver = newSaver(delay, ss.save)
	} else {
		ss.limit = MemoryLocalStorageTotal
	}
	return ss
}

// storageFileName maps a first-party origin to a file name (origins
// contain ':' and '/', and may be long).
func storageFileName(origin string) string {
	h := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(h[:16]) + ".json"
}

// partitionedStorageFileName names the file of origin's area in the
// partition of top-level site top.
func partitionedStorageFileName(top, origin string) string {
	h := sha256.Sum256([]byte(top + "\x00" + origin))
	return hex.EncodeToString(h[:16]) + ".json"
}

// get returns the area of origin in top's partition (top "": first
// party).
func (ss *storageSet) get(top, origin string) *Storage {
	id := origin
	if top != "" {
		id = top + "\x00" + origin
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if s := ss.areas[id]; s != nil {
		s.touch()
		return s
	}
	now := time.Now()
	s := &Storage{origin: origin, top: top, m: map[string]string{}, set: ss}
	s.used.Store(now.UnixNano())
	if top == "" {
		s.file = storageFileName(origin)
	} else {
		s.file = partitionedStorageFileName(top, origin)
	}
	if ss.dir != "" {
		held, save := ss.load(s)
		s.noSave = !save
		if held && save {
			// the file's time is the area's last use for eviction
			// after a restart
			os.Chtimes(filepath.Join(ss.dir, s.file), now, now)
		}
	}
	ss.total += int64(s.size)
	if d, ok := ss.disk[s.file]; ok {
		ss.total -= d.size
		delete(ss.disk, s.file)
	}
	ss.areas[id] = s
	return s
}

// load fills s from its file and reports whether it held items, and
// whether the area may be saved over the file: a file that cannot be
// loaded (corrupt, foreign, another format version, too large) or loads
// only in part (items past the quota) is set aside first (keepAside),
// and an unreadable file, or one that could not be set aside, is never
// written in this run (save false).
func (ss *storageSet) load(s *Storage) (held, save bool) {
	path := filepath.Join(ss.dir, s.file)
	b, save := readState(path, 2*MaxStorageBytes+1<<20)
	if b == nil {
		return false, save
	}
	var f storageFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion || f.Origin != s.origin || f.Top != s.top {
		if !keepAside(path, b, "corrupt, foreign or unknown format") {
			return false, false
		}
		os.Remove(path) // kept aside: not set aside again at every start
		return false, true
	}
	dropped := 0
	for _, it := range f.Items {
		u := units16(it.K) + units16(it.V)
		js := jsonItemSize(it.K, it.V)
		if _, dup := s.m[it.K]; dup || s.size+len(it.K)+len(it.V) > MaxStorageBytes || s.units+u > StorageQuotaUnits || s.jsonSize+js > maxStorageJSONBytes {
			dropped++
			continue
		}
		s.m[it.K] = it.V
		s.keys = append(s.keys, it.K)
		s.size += len(it.K) + len(it.V)
		s.units += u
		s.jsonSize += js
	}
	if dropped > 0 {
		// the next save would lose them: keep the whole file
		save = keepAside(path, b, fmt.Sprintf("%d items over the quota or duplicated", dropped))
	}
	return len(s.keys) > 0, save
}

// account adds delta to the profile's localStorage total (an area's mu
// may be held).
func (ss *storageSet) account(delta int64) {
	ss.mu.Lock()
	ss.total += delta
	ss.mu.Unlock()
}

// scanLocked learns the sizes of the area files not loaded (once).
func (ss *storageSet) scanLocked() {
	if ss.scanned {
		return
	}
	ss.scanned = true
	ss.disk = map[string]diskArea{}
	if ss.dir == "" {
		return
	}
	loaded := make(map[string]bool, len(ss.areas))
	for _, s := range ss.areas {
		loaded[s.file] = true
	}
	ss.eachFile(func(name, _, origin string, size int64, mod time.Time) {
		if !loaded[name] {
			ss.disk[name] = diskArea{origin: origin, size: size, used: mod}
			ss.total += size
		}
	})
}

// fits reports whether delta more bytes fit the profile's cap.
func (ss *storageSet) fits(delta int64) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.total+delta <= ss.limit
}

// reserve makes room for delta more bytes in w (growMu and w.mu held):
// if the profile's localStorage would exceed its cap, the areas of other
// origins are evicted, least recently used first, skipping areas an open
// document uses (as storage buckets with open connections are skipped).
// It reports whether delta fits.
func (ss *storageSet) reserve(w *Storage, delta int64) bool {
	ss.mu.Lock()
	ss.scanLocked()
	if ss.total+delta <= ss.limit {
		ss.mu.Unlock()
		return true
	}
	type cand struct {
		name string
		s    *Storage // nil: a file not loaded
		used time.Time
	}
	var cands []cand
	var reclaim int64 // what evicting every candidate frees
	for name, d := range ss.disk {
		if d.origin != w.origin {
			cands = append(cands, cand{name: name, used: d.used})
			reclaim += d.size
		}
	}
	total := ss.total
	areas := make([]*Storage, 0, len(ss.areas))
	for _, s := range ss.areas {
		if s != w && s.origin != w.origin {
			areas = append(areas, s)
		}
	}
	ss.mu.Unlock()
	for _, s := range areas {
		if s.inUse() {
			continue
		}
		s.mu.Lock()
		size := s.size
		s.mu.Unlock()
		if size > 0 {
			cands = append(cands, cand{name: s.file, s: s, used: time.Unix(0, s.used.Load())})
			reclaim += int64(size)
		}
	}
	if total-reclaim+delta > ss.limit {
		return false // even evicting everything else would not make room
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if !a.used.Equal(b.used) {
			return a.used.Before(b.used)
		}
		return a.name < b.name
	})
	for _, c := range cands {
		if ss.fits(delta) {
			return true
		}
		if c.s != nil {
			c.s.evict()
		} else {
			ss.evictFile(c.name)
		}
	}
	return ss.fits(delta)
}

// evictFile removes the file of an area not loaded.
func (ss *storageSet) evictFile(name string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	d, ok := ss.disk[name]
	if !ok {
		return // loaded or removed meanwhile
	}
	if err := os.Remove(filepath.Join(ss.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	ss.total -= d.size
	delete(ss.disk, name)
}

func (ss *storageSet) markDirty(s *Storage) {
	ss.mu.Lock()
	ss.dirty[s] = true
	ss.mu.Unlock()
	ss.saver.mark()
}

func (ss *storageSet) save() error {
	ss.mu.Lock()
	dirty := ss.dirty
	ss.dirty = map[*Storage]bool{}
	ss.mu.Unlock()
	if len(dirty) == 0 {
		return nil
	}
	items := make([]*Storage, 0, len(dirty))
	for s := range dirty {
		if !s.noSave { // never loaded: what is on disk stays (load)
			items = append(items, s)
		}
	}
	if len(items) == 0 {
		return nil
	}
	saveOne := func(s *Storage, dirSync bool) error {
		path := filepath.Join(ss.dir, s.file)
		snap := s.snapshot()
		if len(snap.Items) == 0 {
			// an empty area leaves no trace on disk
			if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(snap); err != nil {
			return err
		}
		b := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
		if dirSync {
			return writeFileAtomic(path, b)
		}
		return writeFileAtomicNoDirSync(path, b)
	}
	var errs []error
	var failed []*Storage
	if len(items) == 1 {
		if err := saveOne(items[0], true); err != nil {
			errs = append(errs, err)
			failed = append(failed, items[0])
		}
	} else {
		// Flush dirty origins concurrently (each temp file is still fsynced
		// before its atomic rename), then fsync the directory once at the end.
		workers := min(len(items), 8)
		ch := make(chan *Storage, len(items))
		for _, s := range items {
			ch <- s
		}
		close(ch)
		var mu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for s := range ch {
					if err := saveOne(s, false); err != nil {
						mu.Lock()
						errs = append(errs, err)
						failed = append(failed, s)
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
		syncDir(ss.dir)
	}
	if len(failed) > 0 {
		// still dirty: the saver retries on its next flush or close
		ss.mu.Lock()
		for _, s := range failed {
			ss.dirty[s] = true
		}
		ss.mu.Unlock()
	}
	return errors.Join(errs...)
}

// maxStorageFiles bounds the localStorage directory entries looked at by
// each and clearMatching.
const maxStorageFiles = 100000

// each calls fn for every non-empty area, loaded or on disk, with its
// size (loaded areas: key + value bytes; on disk: file size).
func (ss *storageSet) each(fn func(top, origin string, size int64)) {
	ss.mu.Lock()
	type area struct {
		top, origin string
		s           *Storage
	}
	loaded := make(map[string]area, len(ss.areas))
	for _, s := range ss.areas {
		loaded[s.file] = area{s.top, s.origin, s}
	}
	ss.mu.Unlock()
	for _, a := range loaded {
		if n := a.s.bytes(); n > 0 {
			fn(a.top, a.origin, n)
		}
	}
	ss.eachFile(func(name, top, origin string, size int64, _ time.Time) {
		if _, ok := loaded[name]; !ok {
			fn(top, origin, size)
		}
	})
}

// eachFile calls fn for every well-formed area file in the directory.
func (ss *storageSet) eachFile(fn func(name, top, origin string, size int64, mod time.Time)) {
	if ss.dir == "" {
		return
	}
	ents, err := os.ReadDir(ss.dir)
	if err != nil {
		return
	}
	for i, e := range ents {
		if i >= maxStorageFiles {
			break
		}
		name := e.Name()
		if !e.Type().IsRegular() || len(name) != 37 || !strings.HasSuffix(name, ".json") {
			continue
		}
		top, origin, size, mod, ok := readStorageHeader(filepath.Join(ss.dir, name))
		if !ok {
			continue
		}
		want := storageFileName(origin)
		if top != "" {
			want = partitionedStorageFileName(top, origin)
		}
		if want == name {
			fn(name, top, origin, size, mod)
		}
	}
}

// readStorageHeader reads the origin and top-level site of an area file
// without decoding its items (json.Marshal writes them first).
func readStorageHeader(path string) (top, origin string, size int64, mod time.Time, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", 0, time.Time{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", "", 0, time.Time{}, false
	}
	dec := json.NewDecoder(io.LimitReader(f, 64<<10))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", "", 0, time.Time{}, false
	}
	version := 0
	for i := 0; i < 8 && dec.More(); i++ {
		t, err := dec.Token()
		if err != nil {
			return "", "", 0, time.Time{}, false
		}
		k, _ := t.(string)
		if k == "items" {
			break
		}
		var v any
		if dec.Decode(&v) != nil {
			return "", "", 0, time.Time{}, false
		}
		switch k {
		case "version":
			if n, ok := v.(float64); ok {
				version = int(n)
			}
		case "origin":
			origin, _ = v.(string)
		case "top":
			top, _ = v.(string)
		}
	}
	if version != formatVersion || origin == "" {
		return "", "", 0, time.Time{}, false
	}
	return top, origin, st.Size(), st.ModTime(), true
}

// clearMatching empties the loaded areas that match and removes the
// matching files of areas not loaded.
func (ss *storageSet) clearMatching(match func(top, origin string) bool) {
	ss.mu.Lock()
	var clear []*Storage
	loaded := make(map[string]bool, len(ss.areas))
	for _, s := range ss.areas {
		loaded[s.file] = true
		top := s.top
		if top == "" {
			top = SiteOf(s.origin)
		}
		if match(top, s.origin) {
			clear = append(clear, s)
			if s.noSave {
				// never written, but clearing removes what is stored
				os.Remove(filepath.Join(ss.dir, s.file))
			}
		}
	}
	// under the lock: an area must not be loaded from a file being removed
	ss.eachFile(func(name, top, origin string, _ int64, _ time.Time) {
		if top == "" {
			top = SiteOf(origin)
		}
		if !loaded[name] && match(top, origin) {
			os.Remove(filepath.Join(ss.dir, name))
			if d, ok := ss.disk[name]; ok {
				ss.total -= d.size
				delete(ss.disk, name)
			}
		}
	})
	ss.mu.Unlock()
	for _, s := range clear {
		s.Clear() // saved as a removal
	}
}

func (ss *storageSet) flush() error { return ss.saver.flush() }

// close flushes; later changes stay in memory only.
func (ss *storageSet) close() error { return ss.saver.close() }
