package text

import (
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
	"weak"
)

// Shaped-run cache.
//
// Layout shapes the same strings again and again: every relayout of a
// page shapes its text anew, intrinsic sizing (flex, grid, tables) shapes
// it before the line breaker does, and pages repeat short strings (prices,
// labels, menu entries) many times. Shape results for MatchedFace faces
// are kept in a cache bounded in bytes. The key holds what determines the
// result: the font database and its generation (bumped whenever faces are
// added, loaded, fail or leave their block period), the matched style and
// the IDs of the faces of the fallback chain, the size, the options and
// the text. Results are copied in and out (callers modify the glyphs they
// get).
//
// Matches of a document database (NewDocumentDB) use a cache attached to
// that database (FontDB.Attached), not a process-wide one: cached glyphs
// hold their faces, and a document's web faces own its decoded font files,
// which a global cache kept alive after the document was destroyed (and
// after its font budget was returned); a shared cache was also a timing
// oracle telling a page whether a text run had just been laid out by any
// other document, of any origin or private session. The key's generation
// is the document database's, so that a web family loading later in the
// fallback chain is seen. All caches together are bounded by
// shapeCacheProcBudget: a document that reaches it evicts the oldest
// generation of the biggest other cache.

const (
	// shapeCacheBudget bounds the bytes of one cache generation; two
	// are kept (the older one is dropped when the newer one is full).
	shapeCacheBudget = 8 << 20
	// shapeCacheMaxText is the longest text cached.
	shapeCacheMaxText = 2 << 10
	// shapeCacheFaces is the longest fallback chain cached.
	shapeCacheFaces = 6
)

// shapeCacheProcBudget bounds the bytes of all shape caches (a variable
// for tests).
var shapeCacheProcBudget int64 = 48 << 20

type shapeKey struct {
	db                 *FontDB
	gen                uint64
	weight, stretch    int
	style              Style
	nfaces             int
	faces              [shapeCacheFaces]uint64
	size, letter, word float64
	noKern, noLig, rtl bool
	lang               string
	text               string
}

type shapeCache struct {
	mu                 sync.Mutex
	cur, old           map[shapeKey]Glyphs
	curBytes, oldBytes int

	reg  sync.Once
	acct *atomic.Int64 // curBytes+oldBytes, mirrored for the process total
}

// shapes is the cache of matches of root databases.
var shapes shapeCache

type shapeCacheID struct{}

// shapeCaches is the process-wide accounting of the shape caches. Lock
// order: shapeCaches.mu before a cache's mu.
var shapeCaches struct {
	mu    sync.Mutex
	all   []weak.Pointer[shapeCache]
	bytes atomic.Int64
}

// shapeCacheFor returns the cache of matches of mf.
func shapeCacheFor(mf *MatchedFace) *shapeCache {
	if mf.doc == nil {
		return &shapes
	}
	return mf.doc.Attached(shapeCacheID{}, func() any { return new(shapeCache) }).(*shapeCache)
}

// register adds c to the process accounting (once, before c.mu is
// taken); the bytes of a cache collected with its database are returned
// by a cleanup.
func (c *shapeCache) register() {
	c.reg.Do(func() {
		a := new(atomic.Int64)
		runtime.AddCleanup(c, func(a *atomic.Int64) { shapeCaches.bytes.Add(-a.Swap(0)) }, a)
		shapeCaches.mu.Lock()
		if n := len(shapeCaches.all); n >= 64 && n&(n-1) == 0 {
			live := shapeCaches.all[:0]
			for _, w := range shapeCaches.all {
				if w.Value() != nil {
					live = append(live, w)
				}
			}
			clear(shapeCaches.all[len(live):])
			shapeCaches.all = live
		}
		shapeCaches.all = append(shapeCaches.all, weak.Make(c))
		c.acct = a
		shapeCaches.mu.Unlock()
	})
}

// account adds n to c's bytes in the process total (c.mu held).
func (c *shapeCache) account(n int) {
	if c.acct != nil {
		c.acct.Add(int64(n))
		shapeCaches.bytes.Add(int64(n))
	}
}

// dropOldest drops c's older generation, or its newer one when there is
// no older one (c.mu held).
func (c *shapeCache) dropOldest() {
	if c.old != nil {
		c.account(-c.oldBytes)
		c.old, c.oldBytes = nil, 0
		return
	}
	c.account(-c.curBytes)
	c.cur, c.curBytes = nil, 0
}

// flush drops everything c holds.
func (c *shapeCache) flush() {
	c.mu.Lock()
	c.account(-(c.curBytes + c.oldBytes))
	c.cur, c.old, c.curBytes, c.oldBytes = nil, nil, 0, 0
	c.mu.Unlock()
}

// trimShapeCaches drops generations of the other caches, the biggest
// first, until n more bytes fit in shapeCacheProcBudget.
func trimShapeCaches(self *shapeCache, n int) {
	shapeCaches.mu.Lock()
	defer shapeCaches.mu.Unlock()
	for shapeCaches.bytes.Load()+int64(n) > shapeCacheProcBudget {
		var big *shapeCache
		var most int64
		for _, w := range shapeCaches.all {
			if o := w.Value(); o != nil && o != self && o.acct.Load() > most {
				big, most = o, o.acct.Load()
			}
		}
		if big == nil {
			return
		}
		big.mu.Lock()
		big.dropOldest()
		big.mu.Unlock()
	}
}

// FlushShapeCache drops the cached shaping results of all databases
// (memory pressure, benchmarks of cold layout).
func FlushShapeCache() {
	shapes.flush()
	shapeCaches.mu.Lock()
	var all []*shapeCache
	for _, w := range shapeCaches.all {
		if c := w.Value(); c != nil {
			all = append(all, c)
		}
	}
	shapeCaches.mu.Unlock()
	for _, c := range all {
		c.flush()
	}
}

// shapeCacheKey returns the cache key of a Shape call, ok=false when the
// call is not cached.
func shapeCacheKey(mf *MatchedFace, size float64, s string, opts ShapeOptions) (shapeKey, bool) {
	if len(s) > shapeCacheMaxText || len(opts.Features) > 0 || len(opts.Variations) > 0 ||
		len(mf.list) > shapeCacheFaces || mf.db == nil {
		return shapeKey{}, false
	}
	// a document match's key names the root database (the cache is the
	// document's: a key naming it would make the document database
	// reference itself) and the document's generation
	gen := mf.db.Generation()
	if mf.doc != nil {
		gen = mf.doc.Generation()
	}
	k := shapeKey{db: mf.db, gen: gen, weight: mf.weight, stretch: mf.stretch, style: mf.style,
		nfaces: len(mf.list), size: size, letter: opts.LetterSpacing, word: opts.WordSpacing,
		noKern: opts.NoKerning, noLig: opts.NoLigatures, rtl: opts.RTL, lang: opts.Language, text: s}
	for i, f := range mf.list {
		if f == nil {
			return shapeKey{}, false
		}
		k.faces[i] = f.ID()
	}
	if mf.primary == nil || mf.primary.ID() != k.faces[0] {
		return shapeKey{}, false
	}
	return k, true
}

// get returns a copy of the cached result for k.
func (c *shapeCache) get(k shapeKey) (Glyphs, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g, ok := c.cur[k]
	if !ok {
		if g, ok = c.old[k]; ok {
			c.putLocked(k, g)
		}
	}
	if !ok {
		return nil, false
	}
	out := make(Glyphs, len(g))
	copy(out, g)
	return out, true
}

// put stores a copy of g for k.
func (c *shapeCache) put(k shapeKey, g Glyphs) {
	cp := make(Glyphs, len(g))
	copy(cp, g)
	c.register()
	if n := shapeEntryBytes(k, cp); shapeCaches.bytes.Load()+int64(n) > shapeCacheProcBudget {
		trimShapeCaches(c, n)
	}
	c.mu.Lock()
	for shapeCaches.bytes.Load()+int64(shapeEntryBytes(k, cp)) > shapeCacheProcBudget && (c.cur != nil || c.old != nil) {
		c.dropOldest()
	}
	c.putLocked(k, cp)
	c.mu.Unlock()
}

func shapeEntryBytes(k shapeKey, g Glyphs) int {
	return len(k.text) + len(k.lang) + len(g)*int(unsafe.Sizeof(Glyph{})) + int(unsafe.Sizeof(k)) + 64
}

func (c *shapeCache) putLocked(k shapeKey, g Glyphs) {
	n := shapeEntryBytes(k, g)
	if c.cur == nil || c.curBytes+n > shapeCacheBudget {
		c.account(-c.oldBytes)
		c.old, c.oldBytes = c.cur, c.curBytes
		c.cur, c.curBytes = make(map[shapeKey]Glyphs, 256), 0
	}
	c.cur[k] = g
	c.curBytes += n
	c.account(n)
}
