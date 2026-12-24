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
// and script text, the compiled body of the script (its "master") and
// gives each Runtime its own instance of it: the mutable parts of
// compiled code (inline caches, template objects, compiled regexp sites,
// lazy stubs that are compiled in place, cached strings) are per
// instance (funcState, and the FuncCode headers), the immutable parts
// (funcBody: bytecode, names, scope layouts, line tables; the lazyFuncs
// and the retained scopes of lazy functions) are shared.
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
	master *funcBody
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

// codeCacheLookup returns the cached body of src, and the cache's copy
// of the text: the runtimes that run the body use that one, so that each
// does not keep its own copy of the script alive.
func codeCacheLookup(k ccKey, src string) (*funcBody, string) {
	codeCache.mu.Lock()
	defer codeCache.mu.Unlock()
	e := codeCache.m[k]
	if e == nil || e.text != src {
		codeCache.misses++
		return nil, ""
	}
	codeCache.hits++
	codeCache.lru.MoveToFront(e.elem)
	return e.master, e.text
}

// codeCacheGet returns an instance of the cached code of src for source
// (a fresh Source of src).
func codeCacheGet(k ccKey, src string, source *syntax.Source) *FuncCode {
	master, text := codeCacheLookup(k, src)
	if master == nil {
		return nil
	}
	source.Text = text
	return newInstance(master, source, &codeUnit{})
}

// codeCachePut stores the body of code, just compiled from src and not
// run yet (the caller's runtime runs code itself).
func codeCachePut(k ccKey, src string, code *FuncCode) { codeCacheStore(k, src, code, false) }

// codeCacheStore is codeCachePut; take: code will never run (see
// shareCode).
func codeCacheStore(k ccKey, src string, code *FuncCode, take bool) {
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
	shareCode(code, &lazyShare{entry: e}, take)
	e.master = code.funcBody
	if codeCache.m == nil {
		codeCache.m = map[ccKey]*ccEntry{}
	}
	codeCache.m[k] = e
	e.elem = codeCache.lru.PushFront(e)
	codeCache.bytes += e.size
	codeCache.evictLocked()
}

// bodyShare is what a body shared between runtimes keeps to make each
// runtime's state (newState).
type bodyShare struct {
	// consts are the pristine constants. Strings cache their UTF-16
	// form, so each runtime gets its own; when there are none (plain),
	// every state uses consts itself.
	consts    []Value
	plain     bool
	templates []templateLit
	regexps   []regexpLit
	kids      []kidCode // the nested functions
}

// kidCode is a nested function of a shared body: a lazy stub or compiled
// code.
type kidCode struct {
	lazy *lazyFunc
	body *funcBody
}

type templateLit struct{ cooked, raw []Value }

type regexpLit struct{ pattern, flags string }

// newInstance returns a runtime's own FuncCode for the shared body b (see
// shareCode): mutable state is fresh, immutable data is shared.
func newInstance(b *funcBody, src *syntax.Source, unit *codeUnit) *FuncCode {
	fc := &FuncCode{source: src, unit: unit}
	instantiate(fc, b, src, unit)
	return fc
}

// instantiate makes fc a runtime's header of the shared body b, with a
// state of its own. The nested functions that are lazy stubs get a
// header only; the compiled ones get their own state too.
func instantiate(fc *FuncCode, b *funcBody, src *syntax.Source, unit *codeUnit) {
	st := &funcState{stateSites: noSites}
	bs := b.share.Load()
	if bs == nil {
		// not shared (cannot happen: only shared bodies are published)
		fc.bind(&b.static, b, st, nil)
		return
	}
	consts := bs.consts
	if !bs.plain {
		consts = cloneStrings(bs.consts)
	}
	fc.bind(&b.static, b, st, consts)
	if len(bs.templates) > 0 || len(bs.regexps) > 0 {
		st.stateSites = &stateSites{}
	}
	if len(bs.templates) > 0 {
		st.templates = make([]*templateSite, len(bs.templates))
		sites := make([]templateSite, len(bs.templates))
		for i, t := range bs.templates {
			sites[i] = templateSite{cooked: cloneStrings(t.cooked), raw: cloneStrings(t.raw)}
			st.templates[i] = &sites[i]
		}
	}
	if len(bs.regexps) > 0 {
		st.regexps = make([]*regexpSite, len(bs.regexps))
		sites := make([]regexpSite, len(bs.regexps))
		for i, r := range bs.regexps {
			// compiled on first evaluation (compiled regexps carry the
			// runtime's interrupt hook)
			sites[i] = regexpSite{pattern: r.pattern, flags: r.flags}
			st.regexps[i] = &sites[i]
		}
	}
	if n := len(bs.kids); n > 0 {
		st.funcs = make([]*FuncCode, n)
		heads := make([]FuncCode, n)
		for i, k := range bs.kids {
			kid := &heads[i]
			kid.source, kid.unit = src, unit
			if lz := k.lazy; lz != nil {
				kid.bind(&lz.static, noBody, noState, nil)
				kid.lazy = lz
			} else {
				instantiate(kid, k.body, src, unit)
			}
			st.funcs[i] = kid
		}
	}
}

// cloneStrings copies vs with fresh strings (strings cache their UTF-16
// form: they are not shared between runtimes).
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
	sizeFuncBody    = int64(unsafe.Sizeof(funcBody{}))
	sizeBodyShare   = int64(unsafe.Sizeof(bodyShare{}))
	sizeLazyFunc    = int64(unsafe.Sizeof(lazyFunc{}))
	sizeScope       = int64(unsafe.Sizeof(scope{}))
	sizeFuncScope   = int64(unsafe.Sizeof(funcScope{}))
	sizeBinding     = int64(unsafe.Sizeof(binding{}))
	sizeScopeDesc   = int64(unsafe.Sizeof(scopeDesc{}))
	sizeSkipFunc    = int64(unsafe.Sizeof(syntax.SkipFunc{}))
	sizeSkipData    = int64(unsafe.Sizeof(skipData{}))
	sizeGlobalDecls = int64(unsafe.Sizeof(globalDecls{}))
)

// mapCost approximates a Go map of n entries of kv bytes each.
func mapCost(n int, kv int64) int64 {
	if n == 0 {
		return 0
	}
	return 48 + int64(n)*(kv+1)*3/2
}

// codeSize approximates the memory that fresh compiled code will retain
// in the cache once it is shared: its bodies, the lazyFuncs of its stubs
// and the scopes they keep. Scopes from stop up are not counted (they
// are charged already).
func codeSize(code *FuncCode, stop *scope) int64 {
	cs := newCodeSizer(stop)
	cs.code(code)
	return cs.n
}

// bodySize is codeSize for a shared body. The bodies published later
// for its lazy functions are not counted (codeCacheGrow charges them).
func bodySize(b *funcBody, stop *scope) int64 {
	cs := newCodeSizer(stop)
	cs.shared(b)
	return cs.n
}

type codeSizer struct {
	n     int64
	seen  map[*scope]bool
	skips map[*syntax.SkipFunc]bool
	stop  *scope
}

func newCodeSizer(stop *scope) *codeSizer {
	return &codeSizer{seen: map[*scope]bool{}, skips: map[*syntax.SkipFunc]bool{}, stop: stop}
}

// code counts fresh code by its (only) instance.
func (cs *codeSizer) code(c *FuncCode) {
	if lz := c.lazy; lz != nil {
		cs.lazy(lz)
		return
	}
	cs.body(c.funcBody)
	cs.pristine(c.consts, len(c.funcs))
	for _, t := range c.templates {
		cs.template(t.cooked, t.raw)
	}
	for _, r := range c.regexps {
		cs.n += 32 + int64(len(r.pattern)+len(r.flags))
	}
	for _, f := range c.funcs {
		cs.code(f)
	}
}

// shared counts a shared body.
func (cs *codeSizer) shared(b *funcBody) {
	cs.body(b)
	bs := b.share.Load()
	if bs == nil {
		return
	}
	cs.pristine(bs.consts, len(bs.kids))
	for _, t := range bs.templates {
		cs.template(t.cooked, t.raw)
	}
	for _, r := range bs.regexps {
		cs.n += 32 + int64(len(r.pattern)+len(r.flags))
	}
	for _, k := range bs.kids {
		if k.lazy != nil {
			cs.lazy(k.lazy)
		} else {
			cs.shared(k.body)
		}
	}
}

func (cs *codeSizer) pristine(consts []Value, kids int) {
	cs.n += sizeBodyShare + sizeValue*int64(len(consts)) + 16*int64(kids)
	for _, v := range consts {
		if v.kind == KindString {
			cs.n += sizeString + int64(len(v.str().s))
		}
	}
}

func (cs *codeSizer) template(cooked, raw []Value) {
	cs.n += 48 + sizeValue*int64(len(cooked)+len(raw))
	for _, v := range cooked {
		if v.kind == KindString {
			cs.n += sizeString + int64(len(v.str().s))
		}
	}
	for _, v := range raw {
		if v.kind == KindString {
			cs.n += sizeString + int64(len(v.str().s))
		}
	}
}

func (cs *codeSizer) body(c *funcBody) {
	cs.n += sizeFuncBody + 4*int64(cap(c.code)) + sizeKey*int64(len(c.names)) +
		16*int64(len(c.paramNames)) + 8*int64(len(c.lines)) + 24*int64(len(c.callNames)) +
		4*int64(len(c.argMap))
	for _, d := range c.descs {
		cs.n += 8 + sizeScopeDesc + 16*int64(len(d.names)) + int64(len(d.tdz)+len(d.consts)+len(d.strictC)+len(d.lex))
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
}

func (cs *codeSizer) lazy(lz *lazyFunc) {
	cs.n += sizeLazyFunc
	cs.skipList(lz.skip)
	for s := lz.outer; s != nil && s != cs.stop && !cs.seen[s]; s = s.parent {
		cs.seen[s] = true
		cs.scope(s)
	}
}

func (cs *codeSizer) skipList(l *skipList) {
	if l == nil {
		return
	}
	cs.n += 24 + 8*int64(len(l.fns))
	for _, sf := range l.fns {
		cs.skip(sf)
	}
}

func (cs *codeSizer) skip(sf *syntax.SkipFunc) {
	if sf == nil || cs.skips[sf] {
		return
	}
	cs.skips[sf] = true
	cs.n += sizeSkipFunc
	if sd, _ := sf.Data.(*skipData); sd != nil {
		cs.n += sizeSkipData + 24*int64(len(sd.free))
		cs.skipList(sd.frontier)
	}
}

func (cs *codeSizer) scope(s *scope) {
	cs.n += sizeScope + mapCost(len(s.byName), 24) + int64(len(s.order))*(8+sizeBinding)
	if fs := s.fs; fs != nil && fs.top == s {
		cs.n += sizeFuncScope
	}
}
