package css

import "sync"

// Rule index: the buckets of a rule set and the candidate scan of
// collectSet.
//
// Every entry goes into the buckets named by the rightmost compound of its
// selector (bucketKeys), so that an element only tries the entries of the
// buckets its own features select: its id, its classes, its local name,
// its attribute names, plus a few gated lists (:root, element states such
// as :hover or :focus-visible, :any-link) that are skipped outright when
// the element is not the root or not in that state. A rightmost
// :is()/:where() whose arguments all have such a key (UA rules like
// ":is(dir, menu, ol, ul) :is(dir, menu, ul)", amazon's
// ":is(.x .ape-placement, ...)") goes into the bucket of every argument
// instead of the universal list. Only what is left (a bare "*", ":not()",
// ...) is tried for every element.
//
// A bucket holds ruleRefs: the entry pointer with its first two ancestor
// filter hashes inline, so that the bloom rejection, which drops most of
// the candidates, reads the bucket array only and never the entry.

// ruleRef is a bucket's reference to an entry. h0, h1: the first two
// ancestor filter hashes of the entry (0: none; hashStr never returns 0),
// the others are checked from the entry once these pass.
type ruleRef struct {
	ent    *ruleEntry
	h0, h1 uint32
}

func makeRuleRef(ent *ruleEntry) ruleRef {
	r := ruleRef{ent: ent}
	if len(ent.hashes) > 0 {
		r.h0 = ent.hashes[0]
	}
	if len(ent.hashes) > 1 {
		r.h1 = ent.hashes[1]
	}
	return r
}

type stateBucket struct {
	state ElementState
	refs  []ruleRef
}

type ruleSet struct {
	byID    map[string][]ruleRef
	byClass map[string][]ruleRef
	byTag   map[string][]ruleRef
	// byAttr buckets rules whose rightmost compound has no id, class or
	// type but an attribute selector, by ASCII-lowercased attribute local
	// name (amazon: [data-a-badge-color], [data-a-selector], ...).
	byAttr map[string][]ruleRef
	// root: the rightmost compound contains :root (tried for the root
	// element only); states: it contains an element state pseudo-class
	// (:hover, :focus-visible, :link, ...; tried for elements in that
	// state), sorted by state; anyLink: it contains :any-link.
	root      []ruleRef
	states    []stateBucket
	anyLink   []ruleRef
	universal []ruleRef
	count     int // entries (an entry in several buckets counts once)
}

func newRuleSet() *ruleSet {
	return &ruleSet{byID: map[string][]ruleRef{}, byClass: map[string][]ruleRef{}, byTag: map[string][]ruleRef{}, byAttr: map[string][]ruleRef{}}
}

type bucketKind uint8

const (
	bkID bucketKind = iota
	bkClass
	bkTag
	bkAttr
	bkRoot
	bkState
	bkAnyLink
	bkUniversal
)

type bucketKey struct {
	kind  bucketKind
	state ElementState
	name  string
}

// maxIsKeys bounds the buckets a rightmost :is()/:where() is spread over
// (more arguments: universal).
const maxIsKeys = 16

// bucketKeys returns the buckets an entry with selector sel goes into
// (appended to buf): one, but for a rightmost compound keyed by an
// :is()/:where() whose arguments all have a plain key, one per argument.
// Each bucket's condition must hold for every element sel matches. The
// most selective condition is chosen: the id, :root, a rare (stored)
// state such as :hover or :focus-visible, a class, the type, an
// attribute name, another state (:link, :checked, ...), :any-link, the
// keys of an :is(), and else the universal list. Of several classes, the
// one with the fewest entries in rs so far is chosen (rs nil: the first):
// atomic CSS keys thousands of rules ".dir.atm_x" on a class every element
// has (airbnb), which would make every element try all of them.
func bucketKeys(sel *Selector, quirks bool, buf []bucketKey, rs *ruleSet) []bucketKey {
	c := &sel.compounds[0]
	var st ElementState
	root, hasState, anyLink := false, false, false
	var is *simple
	for i := range c.simples {
		s := &c.simples[i]
		if s.kind != skPseudoClass {
			continue
		}
		var x ElementState
		switch s.pc {
		case pcRoot:
			root = true
			continue
		case pcState:
			if s.elState() == StateDefined {
				continue // :defined also matches elements without the state
			}
			x = s.elState()
		case pcLink:
			x = StateLink
		case pcVisited:
			x = StateVisited
		case pcAnyLink:
			anyLink = true
			continue
		case pcIs, pcWhere:
			if is == nil {
				is = s
			}
			continue
		default:
			continue
		}
		if !hasState || rareState(x) && !rareState(st) {
			st, hasState = x, true
		}
	}
	k, plain := plainKey(c, quirks)
	if plain && k.kind == bkClass && rs != nil {
		k.name = rarestClass(c, quirks, rs, k.name)
	}
	switch {
	case plain && k.kind == bkID:
		return append(buf, k)
	case root:
		return append(buf, bucketKey{kind: bkRoot})
	case hasState && rareState(st):
		return append(buf, bucketKey{kind: bkState, state: st})
	case plain:
		return append(buf, k)
	case hasState:
		return append(buf, bucketKey{kind: bkState, state: st})
	case anyLink:
		return append(buf, bucketKey{kind: bkAnyLink})
	}
	if is != nil && len(is.sub) > 0 && len(is.sub) <= maxIsKeys {
		n := len(buf)
		ok := true
		for _, arg := range is.sub {
			if arg.PseudoElement != PseudoNone {
				continue // never matches (matchSubList)
			}
			if len(arg.compounds) == 0 {
				ok = false
				break
			}
			k, has := plainKey(&arg.compounds[0], quirks)
			if !has {
				ok = false
				break
			}
			dup := false
			for _, x := range buf[n:] {
				if x == k {
					dup = true
					break
				}
			}
			if !dup {
				buf = append(buf, k)
			}
		}
		if ok && len(buf) > n {
			return buf
		}
		buf = buf[:n]
	}
	return append(buf, bucketKey{kind: bkUniversal})
}

// rarestClass returns the class of compound c whose bucket in rs is the
// shortest (first: the first such class).
func rarestClass(c *compound, quirks bool, rs *ruleSet, first string) string {
	best, n := first, len(rs.byClass[first])
	for _, s := range c.simples {
		if s.kind != skClass || n == 0 {
			continue
		}
		name := s.name
		if quirks {
			name = asciiLower(name)
		}
		if l := len(rs.byClass[name]); l < n {
			best, n = name, l
		}
	}
	return best
}

// lookupKeys returns the buckets that may hold the entries of selector
// sel: those of bucketKeys, but every class of a class-keyed compound
// (which one an entry went into depended on the buckets then). alt
// reports that case: an entry is in one of the keys only.
func lookupKeys(sel *Selector, quirks bool, buf []bucketKey) (keys []bucketKey, alt bool) {
	keys = bucketKeys(sel, quirks, buf, nil)
	if len(keys) != 1 || keys[0].kind != bkClass {
		return keys, false
	}
	keys = keys[:0]
	for _, s := range sel.compounds[0].simples {
		if s.kind != skClass {
			continue
		}
		k := bucketKey{kind: bkClass, name: s.name}
		if quirks {
			k.name = asciiLower(k.name)
		}
		dup := false
		for _, x := range keys {
			dup = dup || x == k
		}
		if !dup {
			keys = append(keys, k)
		}
	}
	return keys, true
}

// rareState reports whether few elements are in state s at a time (the
// states stored on elements: pointer, focus, target, visited), unlike
// :link, :enabled or :read-only that hold for whole classes of elements.
func rareState(s ElementState) bool {
	switch s {
	case StateHover, StateActive, StateFocus, StateFocusVisible, StateFocusWithin, StateTarget, StateVisited:
		return true
	}
	return false
}

// plainKey returns the id, class, type or attribute bucket of compound c
// (the last id, else the first class, else the type, else the first
// attribute name).
func plainKey(c *compound, quirks bool) (bucketKey, bool) {
	var id, class, tag, attr string
	for _, s := range c.simples {
		switch s.kind {
		case skID:
			id = s.name
		case skClass:
			if class == "" {
				class = s.name
			}
		case skType:
			tag = s.name
		case skAttr:
			if attr == "" && s.name != "" {
				attr = asciiLower(s.name)
			}
		}
	}
	switch {
	case id != "":
		if quirks {
			id = asciiLower(id)
		}
		return bucketKey{kind: bkID, name: id}, true
	case class != "":
		if quirks {
			class = asciiLower(class)
		}
		return bucketKey{kind: bkClass, name: class}, true
	case tag != "":
		return bucketKey{kind: bkTag, name: tag}, true
	case attr != "":
		return bucketKey{kind: bkAttr, name: attr}, true
	}
	return bucketKey{}, false
}

// bucket returns the list of key k.
func (rs *ruleSet) bucket(k bucketKey) []ruleRef {
	switch k.kind {
	case bkID:
		return rs.byID[k.name]
	case bkClass:
		return rs.byClass[k.name]
	case bkTag:
		return rs.byTag[k.name]
	case bkAttr:
		return rs.byAttr[k.name]
	case bkRoot:
		return rs.root
	case bkState:
		for _, b := range rs.states {
			if b.state == k.state {
				return b.refs
			}
		}
		return nil
	case bkAnyLink:
		return rs.anyLink
	}
	return rs.universal
}

// setBucket stores l as the list of key k.
func (rs *ruleSet) setBucket(k bucketKey, l []ruleRef) {
	var m map[string][]ruleRef
	switch k.kind {
	case bkID:
		m = rs.byID
	case bkClass:
		m = rs.byClass
	case bkTag:
		m = rs.byTag
	case bkAttr:
		m = rs.byAttr
	case bkRoot:
		rs.root = l
		return
	case bkState:
		for i := range rs.states {
			if rs.states[i].state == k.state {
				if len(l) == 0 {
					rs.states = append(rs.states[:i:i], rs.states[i+1:]...)
				} else {
					rs.states[i].refs = l
				}
				return
			}
		}
		if len(l) == 0 {
			return
		}
		i := 0
		for i < len(rs.states) && rs.states[i].state < k.state {
			i++
		}
		rs.states = append(rs.states[:i:i], append([]stateBucket{{k.state, l}}, rs.states[i:]...)...)
		return
	case bkAnyLink:
		rs.anyLink = l
		return
	default:
		rs.universal = l
		return
	}
	if len(l) == 0 {
		delete(m, k.name)
	} else {
		m[k.name] = l
	}
}

// addToRuleSet buckets ent by the rightmost compound of its selector.
func addToRuleSet(rs *ruleSet, ent *ruleEntry, quirks bool) {
	rs.count++
	var buf [4]bucketKey
	keys := bucketKeys(ent.sel, quirks, buf[:0], rs)
	ent.multi = len(keys) > 1
	ref := makeRuleRef(ent)
	for _, k := range keys {
		switch k.kind {
		case bkID:
			rs.byID[k.name] = append(rs.byID[k.name], ref)
		case bkClass:
			rs.byClass[k.name] = append(rs.byClass[k.name], ref)
		case bkTag:
			rs.byTag[k.name] = append(rs.byTag[k.name], ref)
		case bkAttr:
			rs.byAttr[k.name] = append(rs.byAttr[k.name], ref)
		case bkUniversal:
			rs.universal = append(rs.universal, ref)
		default:
			rs.setBucket(k, append(rs.bucket(k), ref))
		}
	}
}

// eachEntry calls fn once for every entry of rs.
func (rs *ruleSet) eachEntry(fn func(*ruleEntry)) {
	seen := map[*ruleEntry]bool{}
	visit := func(l []ruleRef) {
		for _, r := range l {
			if r.ent.multi {
				if seen[r.ent] {
					continue
				}
				seen[r.ent] = true
			}
			fn(r.ent)
		}
	}
	for _, l := range rs.byID {
		visit(l)
	}
	for _, l := range rs.byClass {
		visit(l)
	}
	for _, l := range rs.byTag {
		visit(l)
	}
	for _, l := range rs.byAttr {
		visit(l)
	}
	visit(rs.root)
	for _, b := range rs.states {
		visit(b.refs)
	}
	visit(rs.anyLink)
	visit(rs.universal)
}

// collector scans buckets for collectSet (on its stack). The match
// context is passed to scan, not kept here: escape analysis would then
// move every context to the heap.
type collector struct {
	e      *Engine
	el     Element
	rank   int
	epoch  uint64
	filter *bloomFilter
	out    []matched
	done   bool // interrupted, or the element's matching budget is spent

	// lists already scanned by scanOnce (the same bucket can be named
	// twice: duplicate classes)
	lists [16]*ruleRef
	nl    int
	more  map[*ruleRef]bool
}

func (c *collector) scan(refs []ruleRef, ctx *MatchContext) {
	if c.done {
		return
	}
	for i := range refs {
		r := &refs[i]
		if r.h0 != 0 {
			if c.filter == nil {
				c.filter = c.e.ancestorFilter(c.el)
			}
			if !c.filter.has(r.h0) || r.h1 != 0 && !c.filter.has(r.h1) {
				continue
			}
		}
		ent := r.ent
		if ent.multi {
			if ent.seen == c.epoch {
				continue
			}
			ent.seen = c.epoch
		}
		if len(ent.hashes) > 2 {
			ok := true
			for _, h := range ent.hashes[2:] {
				if !c.filter.has(h) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		if !c.e.entryMatches(ent, c.el, ctx) {
			if ctx.stopped || ctx.total > maxElementSteps {
				c.done = true
				return
			}
			continue
		}
		ent.fetchDecls()
		c.out = append(c.out, matched{ent: ent, ctx: c.rank})
	}
}

// scanOnce is scan for a bucket that may already have been scanned for
// this element.
func (c *collector) scanOnce(refs []ruleRef, ctx *MatchContext) {
	if len(refs) == 0 {
		return
	}
	p := &refs[0]
	n := min(c.nl, len(c.lists))
	for _, q := range c.lists[:n] {
		if q == p {
			return
		}
	}
	if c.nl >= len(c.lists) {
		if c.more[p] {
			return
		}
		if c.more == nil {
			c.more = map[*ruleRef]bool{}
		}
		c.more[p] = true
	} else {
		c.lists[c.nl] = p
	}
	c.nl++
	c.scan(refs, ctx)
}

// attrBuckets returns the attribute buckets of rs that el's attribute
// names select, each once (attribute names that lowercase alike name the
// same bucket). The result is scratch of the Engine, valid until the next
// call.
func (e *Engine) attrBuckets(rs *ruleSet, an AttrNamesElement) [][]ruleRef {
	e.attrRS = rs
	e.attrLists = e.attrLists[:0]
	if e.attrFn == nil {
		e.attrFn = func(name string) {
			l, ok := e.attrRS.byAttr[name]
			if !ok && hasUpperASCII(name) {
				l = e.attrRS.byAttr[asciiLower(name)]
			}
			if len(l) == 0 || len(e.attrLists) >= maxAttrBuckets {
				return
			}
			for _, x := range e.attrLists {
				if &x[0] == &l[0] {
					return
				}
			}
			e.attrLists = append(e.attrLists, l)
		}
	}
	an.EachAttrName(e.attrFn)
	e.attrRS = nil
	return e.attrLists
}

// maxAttrBuckets bounds the attribute buckets one element selects (the
// distinct attribute names of the rule set's attribute selectors it has).
const maxAttrBuckets = 1 << 12

// collectSet returns the entries of rs matching el (appended to out with
// context rank ctxRank).
func (e *Engine) collectSet(rs *ruleSet, el Element, ctx *MatchContext, ctxRank int, out []matched) []matched {
	if rs == nil || rs.count == 0 {
		return out
	}
	e.epoch++
	c := collector{e: e, el: el, rank: ctxRank, epoch: e.epoch, out: out}
	if len(rs.byID) > 0 {
		if id := el.ID(); id != "" {
			if e.quirks {
				id = asciiLower(id)
			}
			c.scan(rs.byID[id], ctx)
		}
	}
	if len(rs.byClass) > 0 {
		// a ClassListElement lists each class once; otherwise (and when
		// quirks mode lowercases them) classes can repeat
		_, unique := el.(ClassListElement)
		unique = unique && !e.quirks
		for i, cl := range elementClasses(el) {
			if i >= 1000 {
				break
			}
			if e.quirks {
				cl = asciiLower(cl)
			}
			if unique {
				c.scan(rs.byClass[cl], ctx)
			} else {
				c.scanOnce(rs.byClass[cl], ctx)
			}
		}
	}
	if len(rs.byTag) > 0 {
		tag := el.LocalName()
		if !isHTML(el) {
			tag = asciiLower(tag)
		}
		c.scan(rs.byTag[tag], ctx)
	}
	if len(rs.byAttr) > 0 {
		if an, ok := el.(AttrNamesElement); ok {
			for _, l := range e.attrBuckets(rs, an) {
				c.scan(l, ctx)
			}
		} else {
			for _, l := range rs.byAttr {
				c.scan(l, ctx)
			}
		}
	}
	if len(rs.root) > 0 && el.IsRoot() {
		c.scan(rs.root, ctx)
	}
	for _, b := range rs.states {
		if el.State(b.state) {
			c.scan(b.refs, ctx)
		}
	}
	if len(rs.anyLink) > 0 && (el.State(StateLink) || el.State(StateVisited)) {
		c.scan(rs.anyLink, ctx)
	}
	c.scan(rs.universal, ctx)
	return c.out
}

// PseudoContentRules reports whether any rule matches pseudo-element p of
// el (matched) and whether one of the matched rules declares content
// (content). A ::before or ::after pseudo-element without such a
// declaration computes content none (normal, its initial value, is not
// inherited) and generates no box: its style need not be computed to
// know that.
func (e *Engine) PseudoContentRules(el Element, p PseudoElement) (matched, content bool) {
	e.ensureIndex()
	if isNilElement(el) {
		return false, false
	}
	ents := e.collect(el, p)
	defer e.putMatched(ents)
	id := contentPropID()
	for _, m := range ents {
		for i := range m.ent.decls {
			if m.ent.decls[i].id == id {
				return true, true
			}
		}
	}
	return len(ents) > 0, false
}

var contentPropID = sync.OnceValue(func() PropID { return PropertyID("content") })
