package profile

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"browser/netload"
)

const (
	diskCacheMagic   = "BGCACHE1"
	maxDiskMetaBytes = 1 << 20
	// maxDiskEntryFraction: one entry may use at most 1/8 of the budget.
	maxDiskEntryFraction = 8
)

// DiskCache is an on-disk HTTP cache store (netload.CacheStore) with a
// size budget and LRU eviction. Each entry is one file named by the
// SHA-256 of its key (partition + URL), holding a JSON metadata block
// (key, partition, URL, status, headers, times, Vary values, body length
// and CRC32) followed by the body. Entries are written atomically and
// verified on read; corrupt or truncated files are dropped. The LRU order
// survives restarts through file modification times. Freshness and
// storability (Cache-Control, no-store, Vary) are decided by
// netload.Cache before anything reaches the store.
type DiskCache struct {
	dir      string
	maxBytes int64

	mu     sync.Mutex
	index  map[string]*diskEntry // key -> entry
	lru    *list.List            // front = most recently used
	size   int64
	closed bool

	// Saves are written by one background goroutine (writer), so the
	// fetch path never waits for the disk: queue holds the entries to
	// write in order, pending the latest queued one per key (Load serves
	// it from memory until it is on disk). cond signals new work and a
	// drained queue.
	pending    map[string]*pendingSave
	queue      []*pendingSave
	queueBytes int64
	writerOn   bool
	cond       *sync.Cond
}

type diskEntry struct {
	key     string
	url     string
	file    string
	size    int64
	elem    *list.Element
	touched time.Time // file modification time last set (LRU order across restarts)
}

// pendingSave is an entry waiting to be written.
type pendingSave struct {
	key, url, file string
	data           []byte
	superseded     bool // a later Save of the key replaces it
	deleted        bool // Delete/DeleteURL/Clear removed it
}

const (
	// maxSaveQueue and maxSaveQueueBytes bound the entries waiting to be
	// written; Saves beyond them are dropped (the cache is best effort).
	maxSaveQueue      = 256
	maxSaveQueueBytes = 32 << 20
	// touchInterval rate-limits the modification time updates of Load.
	touchInterval = 10 * time.Minute
)

type diskMeta struct {
	Key          string            `json:"key"`
	Partition    string            `json:"partition"`
	URL          string            `json:"url"`
	Status       int               `json:"status"`
	Header       http.Header       `json:"header"`
	RequestTime  time.Time         `json:"reqTime"`
	ResponseTime time.Time         `json:"respTime"`
	Vary         map[string]string `json:"vary,omitempty"`
	BodyLen      int64             `json:"bodyLen"`
	BodyCRC      uint32            `json:"bodyCRC"`
}

var _ netload.CacheStore = (*DiskCache)(nil)

// OpenDiskCache opens (creating) a cache directory with a byte budget,
// indexing the entries already there.
func OpenDiskCache(dir string, maxBytes int64) (*DiskCache, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultCacheBytes
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	c := &DiskCache{dir: dir, maxBytes: maxBytes, index: map[string]*diskEntry{}, lru: list.New(),
		pending: map[string]*pendingSave{}}
	c.cond = sync.NewCond(&c.mu)
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type found struct {
		e     *diskEntry
		mtime time.Time
	}
	var all []found
	for _, de := range des {
		name := de.Name()
		path := filepath.Join(dir, name)
		if strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-") {
			os.Remove(path) // left over from a crash mid-write
			continue
		}
		if len(name) != 64 || !de.Type().IsRegular() {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		m, ok := readDiskMeta(path, info.Size())
		if !ok || diskFileName(m.Key) != name {
			os.Remove(path)
			continue
		}
		all = append(all, found{&diskEntry{key: m.Key, url: m.URL, file: name, size: info.Size(), touched: info.ModTime()}, info.ModTime()})
	}
	// Oldest first, so PushFront leaves the newest at the front.
	sortFound := func(a, b found) int { return a.mtime.Compare(b.mtime) }
	slices.SortFunc(all, sortFound)
	for _, f := range all {
		f.e.elem = c.lru.PushFront(f.e)
		c.index[f.e.key] = f.e
		c.size += f.e.size
	}
	c.mu.Lock()
	c.evictLocked()
	c.mu.Unlock()
	return c, nil
}

func diskFileName(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// readDiskMeta reads and validates an entry's header against the file
// size (without reading the body).
func readDiskMeta(path string, fileSize int64) (*diskMeta, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	m, _, ok := parseDiskHeader(f, fileSize)
	return m, ok
}

// parseDiskHeader reads an entry's magic and metadata from r.
func parseDiskHeader(r io.Reader, fileSize int64) (*diskMeta, int64, bool) {
	var hdr [len(diskCacheMagic) + 4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil || string(hdr[:len(diskCacheMagic)]) != diskCacheMagic {
		return nil, 0, false
	}
	mlen := int64(binary.LittleEndian.Uint32(hdr[len(diskCacheMagic):]))
	if mlen <= 0 || mlen > maxDiskMetaBytes || int64(len(hdr))+mlen > fileSize {
		return nil, 0, false
	}
	mb := make([]byte, mlen)
	if _, err := io.ReadFull(r, mb); err != nil {
		return nil, 0, false
	}
	var m diskMeta
	if json.Unmarshal(mb, &m) != nil || m.Key == "" || m.BodyLen < 0 {
		return nil, 0, false
	}
	off := int64(len(hdr)) + mlen
	if off+m.BodyLen != fileSize {
		return nil, 0, false // truncated or padded
	}
	return &m, off, true
}

// Load returns the entry for key, verifying it on disk.
func (c *DiskCache) Load(key string) (*netload.CachedResponse, bool) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, false
	}
	if p := c.pending[key]; p != nil {
		// not written yet: served from the queued bytes
		data := p.data
		c.mu.Unlock()
		return readDiskEntryFrom(bytes.NewReader(data), int64(len(data)), key)
	}
	e := c.index[key]
	if e == nil {
		c.mu.Unlock()
		return nil, false
	}
	c.lru.MoveToFront(e.elem)
	path := filepath.Join(c.dir, e.file)
	now := time.Now()
	touch := now.Sub(e.touched) > touchInterval
	if touch {
		e.touched = now
	}
	c.mu.Unlock()

	r, ok := readDiskEntry(path, key)
	if !ok {
		c.mu.Lock()
		if cur := c.index[key]; cur == e {
			c.removeLocked(e)
		}
		c.mu.Unlock()
		return nil, false
	}
	if touch {
		os.Chtimes(path, now, now) // LRU position across restarts (best effort, rate-limited)
	}
	return r, true
}

func readDiskEntry(path, key string) (*netload.CachedResponse, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false
	}
	return readDiskEntryFrom(f, info.Size(), key)
}

// readDiskEntryFrom decodes and verifies an entry of size bytes from f.
func readDiskEntryFrom(f io.Reader, size int64, key string) (*netload.CachedResponse, bool) {
	m, _, ok := parseDiskHeader(f, size)
	if !ok || m.Key != key {
		return nil, false
	}
	body := make([]byte, m.BodyLen)
	if _, err := io.ReadFull(f, body); err != nil || crc32.ChecksumIEEE(body) != m.BodyCRC {
		return nil, false
	}
	return &netload.CachedResponse{Key: m.Key, Partition: m.Partition, URL: m.URL, Status: m.Status,
		Header: m.Header, Body: body, RequestTime: m.RequestTime, ResponseTime: m.ResponseTime, Vary: m.Vary}, true
}

// Save stores r (replacing any entry with the same key). Entries larger
// than 1/8 of the budget are not stored.
func (c *DiskCache) Save(r *netload.CachedResponse) {
	if r == nil || r.Key == "" {
		return
	}
	m := diskMeta{Key: r.Key, Partition: r.Partition, URL: r.URL, Status: r.Status, Header: r.Header,
		RequestTime: r.RequestTime, ResponseTime: r.ResponseTime, Vary: r.Vary,
		BodyLen: int64(len(r.Body)), BodyCRC: crc32.ChecksumIEEE(r.Body)}
	mb, err := json.Marshal(m)
	if err != nil || len(mb) > maxDiskMetaBytes {
		return
	}
	total := int64(len(diskCacheMagic)+4+len(mb)) + int64(len(r.Body))
	name := diskFileName(r.Key)
	if total > c.maxBytes/maxDiskEntryFraction {
		c.Delete(r.Key)
		return
	}
	var buf bytes.Buffer
	buf.Grow(int(total))
	buf.WriteString(diskCacheMagic)
	var l [4]byte
	binary.LittleEndian.PutUint32(l[:], uint32(len(mb)))
	buf.Write(l[:])
	buf.Write(mb)
	buf.Write(r.Body)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.queue) >= maxSaveQueue || c.queueBytes+total > maxSaveQueueBytes {
		// dropped: the disk is behind. Holds now says no, so the memory
		// cache keeps this entry whole; an older version on disk must not
		// stand in for it
		if !c.closed {
			if old := c.pending[r.Key]; old != nil {
				old.deleted = true
				delete(c.pending, r.Key)
			}
			if e := c.index[r.Key]; e != nil {
				c.removeLocked(e)
			}
		}
		return
	}
	if old := c.pending[r.Key]; old != nil {
		old.superseded = true
	}
	p := &pendingSave{key: r.Key, url: r.URL, file: name, data: buf.Bytes()}
	c.pending[r.Key] = p
	c.queue = append(c.queue, p)
	c.queueBytes += total
	if !c.writerOn {
		c.writerOn = true
		go c.writer()
	}
	c.cond.Broadcast()
}

// writer writes the queued saves in order (one goroutine per cache,
// running while there is work or until close), then records them in the
// index. A cache entry needs no fsync: a crash loses at most recent
// entries, and the atomic rename never exposes a partial file (a torn
// file fails verification and is dropped).
func (c *DiskCache) writer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if len(c.queue) == 0 {
			c.writerOn = false
			c.cond.Broadcast() // drained
			return
		}
		p := c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		c.queueBytes -= int64(len(p.data))
		if p.superseded || p.deleted {
			continue
		}
		path := filepath.Join(c.dir, p.file)
		c.mu.Unlock()
		err := writeFileAtomicOpt(path, p.data, false)
		c.mu.Lock()
		if c.pending[p.key] == p {
			delete(c.pending, p.key)
		}
		if p.superseded {
			if c.pending[p.key] == nil {
				// The superseding save was cleared/deleted (or dropped on
				// closeFast) before writing: remove the stale file we just wrote.
				os.Remove(path)
				if old := c.index[p.key]; old != nil {
					c.removeLocked(old)
				}
			}
			continue
		}
		if err != nil {
			// not written: an older version of the key on disk is stale
			if old := c.index[p.key]; old != nil && c.pending[p.key] == nil {
				c.removeLocked(old)
			}
			continue
		}
		if p.deleted {
			os.Remove(path)
			continue
		}
		if old := c.index[p.key]; old != nil {
			c.lru.Remove(old.elem)
			delete(c.index, p.key)
			c.size -= old.size
		}
		size := int64(len(p.data))
		e := &diskEntry{key: p.key, url: p.url, file: p.file, size: size, touched: time.Now()}
		e.elem = c.lru.PushFront(e)
		c.index[p.key] = e
		c.size += size
		if !c.closed {
			c.evictLocked() // skip cache trimming at exit (OpenDiskCache evicts on startup)
		}
	}
}

// Holds reports, without I/O, whether the cache has an entry for key
// now, written or queued (netload.CacheStoreHolder): a Save it dropped
// (queue full, entry too large, closed) is not held, and the memory
// cache then keeps that entry whole. A queued save whose write fails
// later becomes a miss.
func (c *DiskCache) Holds(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	return c.pending[key] != nil || c.index[key] != nil
}

var _ netload.CacheStoreHolder = (*DiskCache)(nil)

// flush waits until the queued saves are written.
func (c *DiskCache) flush() {
	c.mu.Lock()
	for c.writerOn {
		c.cond.Wait()
	}
	c.mu.Unlock()
}

// cancelPendingLocked drops the queued saves matching f.
func (c *DiskCache) cancelPendingLocked(f func(*pendingSave) bool) {
	for k, p := range c.pending {
		if f(p) {
			p.deleted = true
			delete(c.pending, k)
		}
	}
}

func (c *DiskCache) evictLocked() {
	for c.size > c.maxBytes && c.lru.Len() > 0 {
		c.removeLocked(c.lru.Back().Value.(*diskEntry))
	}
}

func (c *DiskCache) removeLocked(e *diskEntry) {
	c.lru.Remove(e.elem)
	delete(c.index, e.key)
	c.size -= e.size
	os.Remove(filepath.Join(c.dir, e.file))
}

// Delete removes the entry for key.
func (c *DiskCache) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.pending[key]; p != nil {
		p.deleted = true
		delete(c.pending, key)
	}
	if e := c.index[key]; e != nil && !c.closed {
		c.removeLocked(e)
	}
}

// DeleteURL removes the entries for url in every partition.
func (c *DiskCache) DeleteURL(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.cancelPendingLocked(func(p *pendingSave) bool { return p.url == url })
	for _, e := range c.index {
		if e.url == url {
			c.removeLocked(e)
		}
	}
}

// Clear removes every entry.
func (c *DiskCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.cancelPendingLocked(func(*pendingSave) bool { return true })
	for _, e := range c.index {
		c.removeLocked(e)
	}
}

// Len returns the number of entries; Size their total bytes on disk.
func (c *DiskCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.index)
}

// Size returns the bytes used by entry files.
func (c *DiskCache) Size() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// close stops accepting changes after writing the queued saves (bounded
// by the queue limits).
func (c *DiskCache) close() {
	c.mu.Lock()
	c.closed = true
	for c.writerOn {
		c.cond.Wait()
	}
	c.mu.Unlock()
}

// closeFast stops accepting changes and drops not-yet-started queued writes
// (HTTP cache entries are best-effort and OpenDiskCache cleans up and trims
// on next start), waiting only for an already in-flight file write to finish.
func (c *DiskCache) closeFast() {
	c.mu.Lock()
	c.closed = true
	c.queue = nil
	c.queueBytes = 0
	c.pending = map[string]*pendingSave{}
	for c.writerOn {
		c.cond.Wait()
	}
	c.mu.Unlock()
}
