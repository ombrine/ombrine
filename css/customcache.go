package css

// Sharing of computed custom-property sets between elements.
//
// Pages such as large news homepages declare a block of ~180 custom
// properties on every element (`:root, :where(:root *) { --a: ...;
// --b: var(--tok) ... }`). Recomputing that block per element cost
// O(properties) map work plus a fresh token slice per var() reference, and
// since the fresh slices never compared identical to the parent's, every
// element got its own set (no sharing down the tree): 5k elements took
// seconds. Two caches fix it (Blink shares StyleInheritedVariables the
// same way):
//
//   - a per-declaration substitution memo: a custom declaration with var()
//     references whose referenced values are identical (slice identity) to
//     those of its last substitution reuses that result slice. A child
//     re-declaring the same block under the same tokens therefore computes
//     values identical to its parent's, its edit is empty and it shares the
//     parent's *CustomProps. A substituted value equal token-wise to the
//     inherited one also reuses the inherited slice.
//   - a per-Engine cache of whole computed sets keyed by the parent's set
//     and the (sorted) rule entries that carry custom declarations: the
//     winners of the custom cascade depend only on those, so siblings and
//     descendants under a shared set skip the custom cascade entirely.
//
// Both are dropped when the rule index is rebuilt (their keys pin rule
// entries, declarations and sets) and are bounded in size.

const (
	maxCustomCacheEntries = 4096
	maxSubstMemoEntries   = 4096
	// maxCustomCacheCost bounds the map entries the cached sets hold
	// (beyond those shared with cached styles anyway).
	maxCustomCacheCost = 1 << 18
	// maxCustomKeyEntries is the most rule entries with custom
	// declarations an element may match for its set to be cached.
	maxCustomKeyEntries = 6
)

// customKey identifies the inputs of the custom-property cascade of one
// element: the parent's set (nil at the root), whether the element is the
// root (registered-property defaults differ there) and the matched rule
// entries with custom declarations, in cascade order, with their tree
// context ranks.
// customCacheOff disables the caches (tests compare against it).
var customCacheOff bool

type customKey struct {
	parent *CustomProps
	root   bool
	n      int
	ents   [maxCustomKeyEntries]matched
}

type substMemo struct {
	refs  []string           // var() names referenced (incl. fallbacks)
	in    [][]ComponentValue // their values at the last substitution
	found []bool
	out   []ComponentValue
}

type customCache struct {
	index   *indexSet // e.docSet the caches belong to
	sets    map[customKey]customCacheVal
	cost    int // map entries of the cached sets' own layers
	memo    map[*propDecl]*substMemo
	pending map[pendingKey]pendingVal

	busy     bool // computeCustom is running (scratch maps in use)
	degraded bool // the last computeCustom hit a memory budget: do not cache it

	// scratch for computeCustom
	raw   map[string]*propDecl
	state map[string]uint8
	names []string
	vals  [][]ComponentValue
	fnd   []bool
}

// customCacheCheck drops the caches when the rule index was rebuilt.
func (e *Engine) customCacheCheck() {
	if e.cc.index != e.docSet {
		e.cc.index = e.docSet
		e.cc.sets = nil
		e.cc.cost = 0
		e.cc.memo = nil
		e.cc.pending = nil
	}
}

// customCacheKey returns the cache key for an element's custom cascade,
// or false when it is not cacheable (inline or hint custom declarations,
// too many contributing rules).
func (e *Engine) customCacheKey(ents []matched, parent *ComputedStyle, inline, hints []Declaration) (customKey, bool) {
	var k customKey
	if customCacheOff {
		return k, false
	}
	for i := range inline {
		inline[i].compile()
		for j := range inline[i].compiled {
			if inline[i].compiled[j].id == 0 {
				return k, false
			}
		}
	}
	for i := range hints {
		hints[i].compile()
		for j := range hints[i].compiled {
			if hints[i].compiled[j].id == 0 {
				return k, false
			}
		}
	}
	if parent == nil {
		k.root = true
	} else {
		k.parent = parent.Custom
	}
	for _, m := range ents {
		if !m.ent.hasCustomDecls() {
			continue
		}
		if k.n == maxCustomKeyEntries || m.ent.custom == 3 {
			return k, false
		}
		k.ents[k.n] = m
		k.n++
	}
	if k.n == 0 {
		return k, false // nothing to compute: the plain path is cheap
	}
	return k, true
}

// hasCustomDecls reports whether the entry declares custom properties
// (computed once per entry).
func (ent *ruleEntry) hasCustomDecls() bool {
	if ent.custom == 0 {
		ent.custom = 1
		for i := range ent.decls {
			if ent.decls[i].id == 0 {
				if ent.decls[i].elemDep {
					ent.custom = 3 // attr() / if(): depends on the element
					break
				}
				ent.custom = 2
			}
		}
	}
	return ent.custom >= 2
}

// customCacheVal is a cached custom cascade result: the computed set and
// the names the element's declarations set (customDecls).
type customCacheVal struct {
	set  *CustomProps
	decl *customDecls
}

func (e *Engine) customCacheGet(k customKey) (customCacheVal, bool) {
	e.customCacheCheck()
	v, ok := e.cc.sets[k]
	return v, ok
}

func (e *Engine) customCachePut(k customKey, v customCacheVal) {
	e.customCacheCheck()
	cost := 1
	if c := v.set; c != nil {
		cost += len(c.own)
	}
	if e.cc.sets == nil || len(e.cc.sets) >= maxCustomCacheEntries || e.cc.cost+cost > maxCustomCacheCost {
		e.cc.sets = make(map[customKey]customCacheVal, 64)
		e.cc.cost = 0
	}
	if _, ok := e.cc.sets[k]; !ok {
		e.cc.cost += cost
	}
	e.cc.sets[k] = v
}

// memoLookup returns the memoized substitution of d if its references
// still resolve (in m) to the values it was computed from.
func (e *Engine) memoLookup(d *propDecl, m customLookup) ([]ComponentValue, *substMemo, bool) {
	e.customCacheCheck()
	mo := e.cc.memo[d]
	if mo == nil || customCacheOff {
		return nil, nil, false
	}
	for i, ref := range mo.refs {
		v, ok := m.get(ref)
		if ok != mo.found[i] || ok && !sameCV(v, mo.in[i]) {
			return nil, mo, false
		}
	}
	return mo.out, mo, true
}

// memoStore records the substitution out of d, computed with m.
func (e *Engine) memoStore(d *propDecl, mo *substMemo, m customLookup, out []ComponentValue) {
	if customCacheOff {
		return
	}
	if mo == nil {
		mo = &substMemo{refs: varRefs(d.pending, nil, 0)}
		if len(mo.refs) > 256 {
			return // not worth checking on every lookup
		}
		mo.in = make([][]ComponentValue, len(mo.refs))
		mo.found = make([]bool, len(mo.refs))
		if e.cc.memo == nil || len(e.cc.memo) >= maxSubstMemoEntries {
			e.cc.memo = make(map[*propDecl]*substMemo, 64)
		}
		e.cc.memo[d] = mo
	}
	for i, ref := range mo.refs {
		mo.in[i], mo.found[i] = m.get(ref)
	}
	mo.out = out
}

// tokensEqual reports whether a and b are the same component values.
func tokensEqual(a, b []ComponentValue, depth int) bool {
	if len(a) != len(b) || depth > maxCVDepth {
		return false
	}
	for i := range a {
		if a[i].Token != b[i].Token || !tokensEqual(a[i].Children, b[i].Children, depth+1) {
			return false
		}
	}
	return true
}

// Substituted values of declarations with var() references, per custom
// property set: every longhand of a shorthand such as `font: var(--x)`
// used to substitute and expand the shorthand again, for every element.
// Sets are immutable, so (declaration value, set) determines the result.

const maxPendingEntries = 4096

type pendingKey struct {
	toks      *ComponentValue // decl.pending (identity)
	n         int
	custom    *CustomProps
	shorthand PropID
	prop      PropID // longhand parsed (0 for shorthands: vals holds them all)
	base      string
}

type pendingVal struct {
	g    globalKW
	val  any
	vals map[PropID]any
}

func pendingKeyOf(d *propDef, decl *propDecl, custom *CustomProps) pendingKey {
	k := pendingKey{toks: &decl.pending[0], n: len(decl.pending), custom: custom, shorthand: decl.shorthand, base: decl.base}
	if decl.shorthand == 0 {
		k.prop = d.id
	}
	return k
}

// pendingGet returns the cached global keyword and value of decl for d.
func (e *Engine) pendingGet(d *propDef, decl *propDecl, custom *CustomProps) (globalKW, any, bool) {
	e.customCacheCheck()
	if len(decl.pending) == 0 || e.cc.pending == nil || customCacheOff || decl.elemDep {
		return 0, nil, false
	}
	pv, ok := e.cc.pending[pendingKeyOf(d, decl, custom)]
	if !ok {
		return 0, nil, false
	}
	if pv.vals != nil {
		return pv.g, pv.vals[decl.id], true // decl.id may be a logical longhand mapped onto d
	}
	return pv.g, pv.val, true
}

// pendingSubst substitutes var() in decl and parses the result for d
// (unset when invalid at computed-value time), caching the outcome.
func (e *Engine) pendingSubst(d *propDef, decl *propDecl, cs, parent *ComputedStyle, cx *computeCtx, budget *int) (globalKW, any) {
	custom := cs.Custom
	g := decl.global
	var val any
	var vals map[PropID]any
	var toks []ComponentValue
	var ok bool
	if decl.elemDep {
		toks, ok = newSubstCtx(e, custom, budget, cx, cx.el, parent.Custom).subst(decl.pending, 0)
	} else {
		toks, ok = substituteVars(decl.pending, custom, budget, e.registered)
	}
	if ok && taintedURL(toks, 0) {
		ok = false // attr() security: attribute data must not reach a URL
	}
	mathDep := false // math depending on the element (calc.go): resolve, never cache
	if ok {
		toks = trimWS(toks)
		if mathDep = needsComputeMath(toks); mathDep {
			toks = resolveComputeMath(toks, computeMathLC(d, cx))
		}
		if decl.shorthand != 0 {
			sd := propTable[decl.shorthand]
			if g2 := parseGlobal(toks); g2 != gNone {
				g = g2
			} else if v, ok2 := expandShorthand(sd, toks, decl.base); ok2 {
				vals = v
				val = vals[decl.id] // decl.id may be a logical longhand mapped onto d
			} else {
				ok = false
			}
		} else if g2 := parseGlobal(toks); g2 != gNone {
			g = g2
		} else {
			val, ok = d.parseValue(toks, decl.base)
		}
	}
	if !ok {
		g, val, vals = gUnset, nil, nil
	}
	if len(decl.pending) > 0 && !customCacheOff && !decl.elemDep && !mathDep && (ok || *budget >= 0) { // never cache a budget failure
		if e.cc.pending == nil || len(e.cc.pending) >= maxPendingEntries {
			e.cc.pending = make(map[pendingKey]pendingVal, 64)
		}
		pv := pendingVal{g: g, val: val, vals: vals}
		if decl.shorthand != 0 && vals == nil {
			pv.vals = map[PropID]any{} // global or invalid: same for every longhand
			pv.val = nil
		}
		e.cc.pending[pendingKeyOf(d, decl, custom)] = pv
	}
	return g, val
}
