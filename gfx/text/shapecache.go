package text

import (
	"sync"
	"unsafe"
)

// Shaped-run cache.
//
// Layout shapes the same strings again and again: every relayout of a
// page shapes its text anew, intrinsic sizing (flex, grid, tables) shapes
// it before the line breaker does, and pages repeat short strings (prices,
// labels, menu entries) many times. Shape results for MatchedFace faces
// are kept in a process-wide cache bounded in bytes. The key holds what
// determines the result: the font database and its generation (bumped
// whenever faces are added, loaded, fail or leave their block period),
// the matched style and the IDs of the faces of the fallback chain, the
// size, the options and the text. Results are copied in and out (callers
// modify the glyphs they get).

const (
	// shapeCacheBudget bounds the bytes of one cache generation; two
	// are kept (the older one is dropped when the newer one is full).
	shapeCacheBudget = 8 << 20
	// shapeCacheMaxText is the longest text cached.
	shapeCacheMaxText = 2 << 10
	// shapeCacheFaces is the longest fallback chain cached.
	shapeCacheFaces = 6
)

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
	mu       sync.Mutex
	cur, old map[shapeKey]Glyphs
	curBytes int
}

var shapes shapeCache

// FlushShapeCache drops the cached shaping results (memory pressure,
// benchmarks of cold layout).
func FlushShapeCache() {
	shapes.mu.Lock()
	shapes.cur, shapes.old, shapes.curBytes = nil, nil, 0
	shapes.mu.Unlock()
}

// shapeCacheKey returns the cache key of a Shape call, ok=false when the
// call is not cached.
func shapeCacheKey(mf *MatchedFace, size float64, s string, opts ShapeOptions) (shapeKey, bool) {
	if len(s) > shapeCacheMaxText || len(opts.Features) > 0 || len(opts.Variations) > 0 ||
		len(mf.list) > shapeCacheFaces || mf.db == nil {
		return shapeKey{}, false
	}
	k := shapeKey{db: mf.db, gen: mf.db.Generation(), weight: mf.weight, stretch: mf.stretch, style: mf.style,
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
	c.mu.Lock()
	c.putLocked(k, cp)
	c.mu.Unlock()
}

func (c *shapeCache) putLocked(k shapeKey, g Glyphs) {
	n := len(k.text) + len(k.lang) + len(g)*int(unsafe.Sizeof(Glyph{})) + int(unsafe.Sizeof(k)) + 64
	if c.cur == nil || c.curBytes+n > shapeCacheBudget {
		c.old, c.cur, c.curBytes = c.cur, make(map[shapeKey]Glyphs, 256), 0
	}
	c.cur[k] = g
	c.curBytes += n
}
