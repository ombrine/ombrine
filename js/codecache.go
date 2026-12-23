package js

import (
	"container/list"
	"hash/maphash"
	"sync"
	"unsafe"

	"browser/js/syntax"
)

// In-memory code cache. Compiling a large bundle costs tens of
// milliseconds; pages of one site load the same bundles again and again
// (each navigation gets a fresh Runtime). The cache keeps, per partition
// and script text, a pristine copy of the compiled code (a "master" that
// never runs) and gives each Runtime its own clone: the mutable parts of
// compiled code (inline caches, template objects, compiled regexp sites,
// lazy stubs that are compiled in place, cached strings) are per clone,
// the immutable parts (bytecode, names, scope layouts, line tables, the
// retained scopes of lazy functions) are shared.
//
// Entries are partitioned by an embedder-provided key (the top-level
// site, plus a private-browsing marker), like Chrome's code cache, so a
// page cannot learn from compile timing whether another site loaded a
// script. A Runtime without a partition does not use the cache.

// SetCodeCachePartition enables the code cache for the classic scripts
// this runtime compiles (RunScript, RunScriptTagged, Compile), shared with
// the runtimes that use the same partition key. The embedder should use
// the top-level site (scheme://registrable-domain), with a marker for
// private browsing. An empty key disables the cache (the default).
func (rt *Runtime) SetCodeCachePartition(key string) { rt.codeCachePart = key }

// SetCodeCacheLimit sets the approximate memory budget of the process-wide
// code cache in bytes (default 128 MiB; 0 disables and empties it).
func SetCodeCacheLimit(bytes int64) {
	codeCache.mu.Lock()
	codeCache.limit = bytes
	codeCache.evictLocked()
	codeCache.mu.Unlock()
}

// ClearCodeCache drops every cached script (e.g. on memory pressure or
// when the user clears browsing data).
func ClearCodeCache() {
	codeCache.mu.Lock()
	codeCache.m = nil
	codeCache.lru.Init()
	codeCache.bytes = 0
	codeCache.mu.Unlock()
}

// codeCacheMin: shorter scripts compile faster than a lookup is worth.
const codeCacheMin = 2048

type ccKey struct {
	part string
	hash uint64
	n    int
}

type ccEntry struct {
	key    ccKey
	text   string
	master *FuncCode
	size   int64
	elem   *list.Element
}

type codeCacheT struct {
	mu    sync.Mutex
	seed  maphash.Seed
	m     map[ccKey]*ccEntry
	lru   list.List // front: most recently used
	bytes int64
	limit int64
	// hits and misses count lookups (tests)
	hits, misses int
}

var codeCache = &codeCacheT{seed: maphash.MakeSeed(), limit: 128 << 20}

func (cc *codeCacheT) evictLocked() {
	for cc.bytes > cc.limit {
		el := cc.lru.Back()
		if el == nil {
			break
		}
		cc.removeLocked(el.Value.(*ccEntry))
	}
}

func (cc *codeCacheT) removeLocked(e *ccEntry) {
	delete(cc.m, e.key)
	cc.lru.Remove(e.elem)
	cc.bytes -= e.size
	// the stubs of running clones still point to e (lazyShare.entry):
	// drop what it holds so that they do not keep it alive
	e.master, e.text = nil, ""
}

// codeCacheGrow charges n more bytes to e (code that a runtime compiled
// lazily and published for the other clones), if e is still cached.
func codeCacheGrow(e *ccEntry, n int64) {
	codeCache.mu.Lock()
	defer codeCache.mu.Unlock()
	if codeCache.m[e.key] != e {
		return
	}
	e.size += n
	codeCache.bytes += n
	if e.size > codeCache.limit/4 {
		codeCache.removeLocked(e)
		return
	}
	codeCache.evictLocked()
}

func (rt *Runtime) codeCacheKey(src string) (ccKey, bool) {
	if rt.codeCachePart == "" || len(src) < codeCacheMin {
		return ccKey{}, false
	}
	return ccKey{part: rt.codeCachePart, hash: hashSource(src), n: len(src)}, true
}

func hashSource(src string) uint64 { return maphash.String(codeCache.seed, src) }

// codeCacheGet returns a clone of the cached code of src for source.
func codeCacheGet(k ccKey, src string, source *syntax.Source) *FuncCode {
	codeCache.mu.Lock()
	e := codeCache.m[k]
	if e == nil || e.text != src {
		codeCache.misses++
		codeCache.mu.Unlock()
		return nil
	}
	codeCache.hits++
	codeCache.lru.MoveToFront(e.elem)
	master := e.master
	codeCache.mu.Unlock()
	return cloneCode(master, source, &codeUnit{})
}

// codeCachePut stores a pristine copy of code, just compiled from src and
// not run yet.
func codeCachePut(k ccKey, src string, code *FuncCode) {
	codeCache.mu.Lock()
	defer codeCache.mu.Unlock()
	if codeCache.limit <= 0 {
		return
	}
	if e := codeCache.m[k]; e != nil {
		// a different text with the same hash, or a concurrent compile
		codeCache.removeLocked(e)
	}
	e := &ccEntry{key: k, text: src}
	// code is fresh (nothing ran it yet): its retained scopes are not
	// shared, so they can be walked without the share's lock
	e.size = int64(len(src)) + 512 + codeSize(code, nil)
	if e.size > codeCache.limit/4 {
		return
	}
	markShared(code, &lazyShare{entry: e})
	e.master = cloneCode(code, &syntax.Source{Name: code.source.Name, Text: src}, &codeUnit{})
	if codeCache.m == nil {
		codeCache.m = map[ccKey]*ccEntry{}
	}
	codeCache.m[k] = e
	e.elem = codeCache.lru.PushFront(e)
	codeCache.bytes += e.size
	codeCache.evictLocked()
}

// cloneCode copies compiled code for another runtime (or as a cache
// master): mutable state is fresh, immutable data is shared.
func cloneCode(c *FuncCode, src *syntax.Source, unit *codeUnit) *FuncCode {
	n := *c
	n.source, n.unit = src, unit
	n.nameVal, n.srcString, n.module = Value{}, nil, nil
	n.ics, n.gics = nil, nil
	if len(c.consts) > 0 {
		n.consts = make([]Value, len(c.consts))
		for i, v := range c.consts {
			if v.kind == KindString {
				// strings cache their UTF-16 form: not shared between
				// runtimes
				s := v.str()
				v = Value{kind: KindString, ref: newFlatStringKnown(s.flat(), s.n, s.ascii)}
			}
			n.consts[i] = v
		}
	}
	if len(c.templates) > 0 {
		n.templates = make([]*templateSite, len(c.templates))
		for i, t := range c.templates {
			n.templates[i] = &templateSite{cooked: cloneStrings(t.cooked), raw: cloneStrings(t.raw)}
		}
	}
	if len(c.regexps) > 0 {
		n.regexps = make([]*regexpSite, len(c.regexps))
		for i, r := range c.regexps {
			// compiled again on first evaluation (compiled regexps carry
			// the runtime's interrupt hook)
			n.regexps[i] = &regexpSite{pattern: r.pattern, flags: r.flags}
		}
	}
	if len(c.funcs) > 0 {
		n.funcs = make([]*FuncCode, len(c.funcs))
		for i, f := range c.funcs {
			n.funcs[i] = cloneCode(f, src, unit)
		}
	}
	return &n
}

func cloneStrings(vs []Value) []Value {
	if vs == nil {
		return nil
	}
	out := make([]Value, len(vs))
	for i, v := range vs {
		if v.kind == KindString {
			s := v.str()
			v = Value{kind: KindString, ref: newFlatStringKnown(s.flat(), s.n, s.ascii)}
		}
		out[i] = v
	}
	return out
}

// Approximate retained sizes, for the cache's memory accounting.
var (
	sizeFuncCode    = int64(unsafe.Sizeof(FuncCode{}))
	sizeLazyFunc    = int64(unsafe.Sizeof(lazyFunc{}))
	sizeScope       = int64(unsafe.Sizeof(scope{}))
	sizeFuncScope   = int64(unsafe.Sizeof(funcScope{}))
	sizeBinding     = int64(unsafe.Sizeof(binding{}))
	sizeScopeDesc   = int64(unsafe.Sizeof(scopeDesc{}))
	sizeSkipFunc    = int64(unsafe.Sizeof(syntax.SkipFunc{}))
	sizeSkipData    = int64(unsafe.Sizeof(skipData{}))
	sizeTemplate    = int64(unsafe.Sizeof(templateSite{}))
	sizeRegexpSite  = int64(unsafe.Sizeof(regexpSite{}))
	sizeGlobalDecls = int64(unsafe.Sizeof(globalDecls{}))
)

// mapCost approximates a Go map of n entries of kv bytes each.
func mapCost(n int, kv int64) int64 {
	if n == 0 {
		return 0
	}
	return 48 + int64(n)*(kv+1)*3/2
}

// codeSize approximates the memory that compiled code retains: its
// FuncCode tree, the lazyFuncs of its stubs and the scopes they keep.
// Scopes from stop up are not counted (they are charged already).
func codeSize(code *FuncCode, stop *scope) int64 {
	cs := codeSizer{seen: map[*scope]bool{}, skips: map[*syntax.SkipFunc]bool{}, stop: stop}
	cs.code(code)
	return cs.n
}

type codeSizer struct {
	n     int64
	seen  map[*scope]bool
	skips map[*syntax.SkipFunc]bool
	stop  *scope
}

func (cs *codeSizer) code(c *FuncCode) {
	cs.n += sizeFuncCode + 4*int64(cap(c.code)) + sizeValue*int64(len(c.consts)) + sizeKey*int64(len(c.names)) +
		8*int64(len(c.funcs)) + 16*int64(len(c.paramNames)) + 8*int64(len(c.lines)) + 24*int64(len(c.callNames)) +
		4*int64(len(c.argMap))
	for _, v := range c.consts {
		if v.kind == KindString {
			cs.n += sizeString + int64(len(v.str().s))
		}
	}
	for _, d := range c.descs {
		cs.n += 8 + sizeScopeDesc + 16*int64(len(d.names)) + int64(len(d.tdz)+len(d.consts)+len(d.strictC)+len(d.lex))
	}
	for _, t := range c.templates {
		cs.n += 8 + sizeTemplate + sizeValue*int64(len(t.cooked)+len(t.raw))
		for _, v := range t.cooked {
			if v.kind == KindString {
				cs.n += sizeString + int64(len(v.str().s))
			}
		}
		for _, v := range t.raw {
			if v.kind == KindString {
				cs.n += sizeString + int64(len(v.str().s))
			}
		}
	}
	for _, r := range c.regexps {
		cs.n += 8 + sizeRegexpSite + int64(len(r.pattern)+len(r.flags))
	}
	for _, t := range c.switches {
		cs.n += 64 + 40*int64(len(t.cases)) + mapCost(len(t.nums), 12) + mapCost(len(t.strs), 20)
		for i := range t.cases {
			if t.cases[i].key != nil {
				cs.n += 32
			}
		}
		for k := range t.strs {
			cs.n += int64(len(k))
		}
	}
	for _, g := range c.globals {
		cs.n += 8 + sizeGlobalDecls + 16*int64(len(g.vars)+len(g.funcs)+len(g.lets)+len(g.consts))
	}
	if lz := c.lazy; lz != nil {
		cs.n += sizeLazyFunc + mapCost(len(lz.skip), 16)
		for _, sf := range lz.skip {
			cs.skip(sf)
		}
		for s := lz.outer; s != nil && s != cs.stop && !cs.seen[s]; s = s.parent {
			cs.seen[s] = true
			cs.scope(s)
		}
	}
	for _, f := range c.funcs {
		cs.code(f)
	}
}

func (cs *codeSizer) skip(sf *syntax.SkipFunc) {
	if sf == nil || cs.skips[sf] {
		return
	}
	cs.skips[sf] = true
	cs.n += sizeSkipFunc
	if sd, _ := sf.Data.(*skipData); sd != nil {
		cs.n += sizeSkipData + 24*int64(len(sd.free)) + mapCost(len(sd.frontier), 16)
		for _, f := range sd.frontier {
			cs.skip(f)
		}
	}
}

func (cs *codeSizer) scope(s *scope) {
	cs.n += sizeScope + mapCost(len(s.names), 24) + int64(len(s.order))*(8+sizeBinding)
	if fs := s.fs; fs != nil && fs.top == s {
		cs.n += sizeFuncScope
	}
}
