package css

import (
	"sort"
	"strconv"
	"strings"
)

// Rule feature sets for incremental style invalidation (after Blink's
// RuleFeatureSet and invalidation sets).
//
// For every class name, id, attribute name and element state used by a
// selector, the set records which elements may change their matched rules
// when that feature changes on an element E:
//
//   - E itself (the feature is in a subject compound);
//   - descendants of E that have one of the subject features of the
//     selectors involved (".a .b": a change of class a on E affects E's
//     descendants with class b), or all descendants when a subject
//     compound has no class, id, attribute or type;
//   - following siblings of E (sibling combinators), and descendants of
//     those siblings.
//
// Features inside :has() arguments are collected separately: a change of
// such a feature on E (or an insertion or removal of an element carrying
// it) can flip the :has() match of E's ancestors (and of preceding
// siblings for sibling-relative arguments); HasInvalidation then says what
// a flip of an anchor invalidates. Whatever the set cannot describe is
// widened conservatively (whole subtrees, all following siblings) or, for
// ::slotted() and pathological input, reported as a full invalidation.

// FeatureFilter selects elements by simple features. The zero value
// selects nothing.
type FeatureFilter struct {
	all     bool
	depth   int // with all, as a descendant filter: only descendants up to depth levels down (children: 1); 0: all of them
	classes map[string]struct{}
	ids     map[string]struct{}
	tags    map[string]struct{}
	attrs   map[string]struct{}
	// names has the bit featBit of every name of the four sets (a
	// one-hash bloom filter, MayHave)
	names [4]uint64
}

// featBit is a cheap hash of s, insensitive to ASCII case, in [0, 256):
// it reads the length and three bytes only, so that rejecting an element
// feature costs less than a map lookup (which hashes the whole string).
func featBit(s string) uint {
	n := len(s)
	if n == 0 {
		return 0
	}
	h := uint32(n)*0x9e3779b1 ^ uint32(s[0]|0x20)*0x85ebca77 ^ uint32(s[n-1]|0x20)*0xc2b2ae3d ^ uint32(s[n/2]|0x20)*0x27d4eb2f
	h ^= h >> 15
	h *= 0x2c1b3c6d
	return uint(h >> 24)
}

// MayHave reports whether name, a class, id, local name or attribute name
// in any ASCII case, may be in one of the filter's sets: false means
// HasClass, HasID, HasTag and HasAttr all answer false for it and for
// its ASCII lowercase form. (Not meaningful for All filters.)
func (f *FeatureFilter) MayHave(name string) bool {
	b := featBit(name)
	return f.names[b>>6]&(1<<(b&63)) != 0
}

// add adds k (and its ASCII lowercase form) to the set m of f.
func (f *FeatureFilter) add(m *map[string]struct{}, k string) {
	addKey(m, k)
	b := featBit(k)
	f.names[b>>6] |= 1 << (b & 63)
}

// All reports whether the filter selects every element.
func (f *FeatureFilter) All() bool { return f != nil && f.all }

// MaxDepth returns, for a filter selecting every element (All) used as a
// descendant filter, how many levels below the invalidated element it
// reaches ("x:first-child > *": 1), or 0 when it reaches the whole
// subtree.
func (f *FeatureFilter) MaxDepth() int {
	if f == nil || !f.all {
		return 0
	}
	return f.depth
}

// Empty reports whether the filter selects no element.
func (f *FeatureFilter) Empty() bool {
	return f == nil || !f.all && len(f.classes) == 0 && len(f.ids) == 0 && len(f.tags) == 0 && len(f.attrs) == 0
}

// HasClass reports whether elements with class c are selected (exact
// name; quirks-mode callers also try the ASCII lowercase form).
func (f *FeatureFilter) HasClass(c string) bool { _, ok := f.classes[c]; return ok }

// HasID reports whether elements with id are selected (see HasClass).
func (f *FeatureFilter) HasID(id string) bool { _, ok := f.ids[id]; return ok }

// HasTag reports whether elements with the ASCII lowercase local name t
// are selected.
func (f *FeatureFilter) HasTag(t string) bool { _, ok := f.tags[t]; return ok }

// HasAttr reports whether elements with the ASCII lowercase attribute
// name a are selected.
func (f *FeatureFilter) HasAttr(a string) bool { _, ok := f.attrs[a]; return ok }

// UsesClasses, UsesIDs, UsesTags and UsesAttrs report whether the filter
// has entries of that kind (lets callers skip lookups).
func (f *FeatureFilter) UsesClasses() bool { return len(f.classes) > 0 }
func (f *FeatureFilter) UsesIDs() bool     { return len(f.ids) > 0 }
func (f *FeatureFilter) UsesTags() bool    { return len(f.tags) > 0 }
func (f *FeatureFilter) UsesAttrs() bool   { return len(f.attrs) > 0 }

// Feature kinds of FeatureFilter.Each.
const (
	FeatureTag = iota
	FeatureID
	FeatureClass
	FeatureAttr
)

// Each calls fn with every entry of the filter (in the forms HasTag,
// HasID, HasClass and HasAttr look up); it does not report All.
func (f *FeatureFilter) Each(fn func(kind int, name string)) {
	for k := range f.tags {
		fn(FeatureTag, k)
	}
	for k := range f.ids {
		fn(FeatureID, k)
	}
	for k := range f.classes {
		fn(FeatureClass, k)
	}
	for k := range f.attrs {
		fn(FeatureAttr, k)
	}
}

func addKey(m *map[string]struct{}, k string) {
	if *m == nil {
		*m = map[string]struct{}{}
	}
	(*m)[k] = struct{}{}
	if l := asciiLower(k); l != k {
		(*m)[l] = struct{}{} // quirks mode lookups, case-insensitive attribute names
	}
}

// key returns a canonical text form of the filter (HasRule groups).
func (f *FeatureFilter) key() string {
	if f.all {
		if f.depth > 0 {
			return "*" + strconv.Itoa(f.depth)
		}
		return "*"
	}
	var b strings.Builder
	for _, m := range [...]struct {
		tag byte
		set map[string]struct{}
	}{{'c', f.classes}, {'i', f.ids}, {'t', f.tags}, {'a', f.attrs}} {
		keys := make([]string, 0, len(m.set))
		for k := range m.set {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteByte(m.tag)
			b.WriteString(k)
			b.WriteByte(0)
		}
	}
	return b.String()
}

func (f *FeatureFilter) merge(o *FeatureFilter) {
	if f.all || o.all {
		// a depth-limited "all" stays limited only when merged with
		// nothing or with another limited one
		reach := func(x *FeatureFilter) int {
			switch {
			case x.all:
				return x.depth
			case x.Empty():
				return -1
			}
			return 0
		}
		fd, od := reach(f), reach(o)
		switch {
		case fd < 0:
			f.depth = od
		case od < 0:
			f.depth = fd
		case fd == 0 || od == 0:
			f.depth = 0
		default:
			f.depth = max(fd, od)
		}
		f.all = true
	}
	if f.all {
		f.classes, f.ids, f.tags, f.attrs = nil, nil, nil, nil
		f.names = [4]uint64{}
		return
	}
	for k := range o.classes {
		f.add(&f.classes, k)
	}
	for k := range o.ids {
		f.add(&f.ids, k)
	}
	for k := range o.tags {
		f.add(&f.tags, k)
	}
	for k := range o.attrs {
		f.add(&f.attrs, k)
	}
	const maxFilterKeys = 1024
	if len(f.classes)+len(f.ids)+len(f.tags)+len(f.attrs) > maxFilterKeys {
		f.all = true
		f.depth = 0
		f.classes, f.ids, f.tags, f.attrs = nil, nil, nil, nil
		f.names = [4]uint64{}
	}
}

// SibAll as InvalidationSet.SibMax: every following sibling.
const SibAll = -1

// InvalidationSet says which elements may change their matched rules when
// a feature changes on an element E (see the comment at the top).
type InvalidationSet struct {
	Full bool // cannot be scoped: invalidate everything
	Self bool // E

	// Pseudo: a selector behind the set has a pseudo-element, so the
	// pseudo-element styles (and boxes) of the selected elements can
	// change too.
	Pseudo bool

	// Desc selects E's (shadow-including) descendants.
	Desc FeatureFilter

	// SibMax is how many following element siblings of E can be
	// affected (0 none, SibAll every one). Sib selects those siblings
	// themselves, SibDesc their descendants.
	SibMax  int
	Sib     FeatureFilter
	SibDesc FeatureFilter
}

func (s *InvalidationSet) merge(o *InvalidationSet) {
	s.Full = s.Full || o.Full
	s.Self = s.Self || o.Self
	s.Pseudo = s.Pseudo || o.Pseudo
	s.Desc.merge(&o.Desc)
	switch {
	case s.SibMax == SibAll || o.SibMax == SibAll:
		s.SibMax = SibAll
	case o.SibMax > s.SibMax:
		s.SibMax = o.SibMax
	}
	s.Sib.merge(&o.Sib)
	s.SibDesc.merge(&o.SibDesc)
}

// widen returns the set for features found in non-subject compounds of
// nested selector arguments (":is(.a .b)", ":host-context(.a)"): every
// descendant, and every following sibling with its subtree when sibling
// relations are involved.
func (s *InvalidationSet) widen(siblings bool) *InvalidationSet {
	w := &InvalidationSet{Full: s.Full, Self: s.Self || s.SibMax != 0, Pseudo: s.Pseudo, Desc: FeatureFilter{all: true}}
	if siblings || s.SibMax != 0 {
		w.SibMax = SibAll
		w.Sib.all = true
		w.SibDesc.all = true
	}
	return w
}

// RuleFeatureSet holds the invalidation sets of a group of style sheets.
type RuleFeatureSet struct {
	classes map[string]*InvalidationSet
	ids     map[string]*InvalidationSet
	attrs   map[string]*InvalidationSet // ASCII lowercase names
	states  map[ElementState]*StateInvalidation

	// :has() support
	has          InvalidationSet // what a flip of a :has() anchor invalidates
	hasArgs      FeatureFilter   // features inside :has() arguments (tags: elements whose insertion matters)
	hasStates    map[ElementState]bool
	hasAnchors   FeatureFilter // positive features of the compounds containing :has()
	usesHas      bool
	hasSibling   bool                  // some :has() argument relates the anchor to siblings
	hasAnyChild  bool                  // an argument compound has no feature: any inserted/removed element can flip anchors
	hasAdjacent  bool                  // an argument uses "+": inserting or removing any element can break or make adjacency
	hasAnyMut    bool                  // an argument uses untracked features (structural pseudo-classes, ...): any mutation can flip anchors
	hasIns       FeatureFilter         // insertions and removals that can flip anchors carry one of these (HasRule.Ins)
	hasInsStates map[ElementState]bool // ... or (insertions) an element in one of these states
	hasInsAny    bool                  // any insertion or removal can flip anchors
	hasOuter     bool                  // an argument relates elements to ones outside the anchor's subtree (HasRule.Outer)
	hasRules     []*HasRule            // the same, per :has() argument (HasRules)
	hasRuleIdx   map[string]*HasRule   // argument text -> its group
	hasRuleOver  bool                  // too many groups: HasRules reports !ok

	// structural pseudo-classes: pos[PosForward] for those counting from
	// the start (:first-child, :nth-child, :*-of-type, :only-*), whose
	// result changes for following siblings of an inserted or removed
	// element, pos[PosBackward] for those counting from the end;
	// posAll[d] is set when not only the adjacent element sibling can
	// change (:nth-*, :*-of-type); posNth[d] when that is not only
	// because of :*-of-type (which only siblings of the changed elements'
	// types can change).
	pos    [2]*StateInvalidation
	posAll [2]bool
	posNth [2]bool

	full     bool // gave up (depth/budget): every change is a full invalidation
	budget   int
	seen     map[*Stylesheet]bool
	nestMemo map[*Selector]*nestFeatures

	// anchorCtx, while the subject compound of an :is()/:where()/:not()
	// argument is collected, holds the positive features of the
	// enclosing compound (the same element): a :has() in an argument
	// compound without features of its own takes its anchors from it
	// (addArgs).
	anchorCtx *FeatureFilter
}

// NewRuleFeatureSet returns an empty feature set.
func NewRuleFeatureSet() *RuleFeatureSet {
	return &RuleFeatureSet{budget: maxFeatureWork}
}

// maxFeatureWork bounds the simple selectors one feature set visits;
// past it the set reports a full invalidation for everything.
const maxFeatureWork = 1 << 21

// Full reports whether the set gave up (every change must invalidate
// everything).
func (f *RuleFeatureSet) Full() bool { return f.full }

// ForClass, ForID, ForAttr and ForState return the invalidation set of a
// feature, nil when no selector uses it. Attribute names are ASCII
// lowercase; in quirks mode callers also try lowercase class names/ids.
func (f *RuleFeatureSet) ForClass(c string) *InvalidationSet { return f.classes[c] }
func (f *RuleFeatureSet) ForID(id string) *InvalidationSet   { return f.ids[id] }
func (f *RuleFeatureSet) ForAttr(a string) *InvalidationSet  { return f.attrs[a] }
func (f *RuleFeatureSet) ForState(s ElementState) *StateInvalidation {
	return f.states[s]
}

// StateInvalidation holds the invalidation sets of one element state
// (:hover, :focus, ...). A state change on an element matters for a
// selector only if the element matches the rest of the compound holding
// the pseudo-class, so the sets are indexed by one feature that compound
// requires (an id, else a class, else an attribute name, else a type):
// hovering <body> does not reach the descendants of "a:hover span".
// Any holds the sets of compounds without such a feature.
type StateInvalidation struct {
	Any                          *InvalidationSet
	ByID, ByClass, ByAttr, ByTag map[string]*InvalidationSet
}

func (st *StateInvalidation) add(c *compound, set *InvalidationSet) {
	if c != nil {
		for _, kind := range [...]simpleKind{skID, skClass, skAttr, skType} {
			for i := range c.simples {
				x := &c.simples[i]
				if x.kind != kind {
					continue
				}
				switch kind {
				case skID:
					addSet(&st.ByID, x.name, set)
					if l := asciiLower(x.name); l != x.name {
						addSet(&st.ByID, l, set)
					}
				case skClass:
					addSet(&st.ByClass, x.name, set)
					if l := asciiLower(x.name); l != x.name {
						addSet(&st.ByClass, l, set)
					}
				case skAttr:
					addSet(&st.ByAttr, asciiLower(x.name), set)
					if r := x.raw(); r != "" {
						addSet(&st.ByAttr, asciiLower(r), set)
					}
				case skType:
					addSet(&st.ByTag, x.name, set)
				}
				return
			}
		}
	}
	if st.Any == nil {
		st.Any = &InvalidationSet{}
	}
	st.Any.merge(set)
}

// UsesHas reports whether any selector uses :has().
func (f *RuleFeatureSet) UsesHas() bool { return f.usesHas }

// HasInvalidation is what a flip of a :has() anchor invalidates (relative
// to the anchor).
func (f *RuleFeatureSet) HasInvalidation() *InvalidationSet { return &f.has }

// HasArgFeatures selects elements whose features occur in :has()
// arguments (their changes, insertions and removals can flip anchors).
func (f *RuleFeatureSet) HasArgFeatures() *FeatureFilter { return &f.hasArgs }

// HasArgState reports whether state s occurs in a :has() argument.
func (f *RuleFeatureSet) HasArgState(s ElementState) bool { return f.hasStates[s] }

// HasAnchors selects the elements that can be :has() anchors.
func (f *RuleFeatureSet) HasAnchors() *FeatureFilter { return &f.hasAnchors }

// HasSibling reports whether a :has() argument relates the anchor to its
// following siblings (anchors may then be preceding siblings of the
// changed element or of its ancestors).
func (f *RuleFeatureSet) HasSibling() bool { return f.hasSibling }

// HasInsertFeatures, HasInsertStates and HasInsertAny are the merged
// insertion conditions of the :has() arguments (see HasRule.Ins).
func (f *RuleFeatureSet) HasInsertFeatures() *FeatureFilter      { return &f.hasIns }
func (f *RuleFeatureSet) HasInsertStates() map[ElementState]bool { return f.hasInsStates }
func (f *RuleFeatureSet) HasInsertAny() bool                     { return f.hasInsAny || f.hasAnyMut }

// HasOuter is the merged HasRule.Outer.
func (f *RuleFeatureSet) HasOuter() bool { return f.hasOuter }

// HasAnyChild reports whether inserting or removing any element can flip
// a :has() anchor; HasAnyMutation whether any mutation (attributes, text,
// state) can.
func (f *RuleFeatureSet) HasAnyChild() bool    { return f.hasAnyChild || f.hasAnyMut || f.hasAdjacent }
func (f *RuleFeatureSet) HasAnyMutation() bool { return f.hasAnyMut }

// AddSheet adds the selectors of s (all rules, whatever their media or
// conditions; imported sheets once).
func (f *RuleFeatureSet) AddSheet(s *Stylesheet) {
	if s == nil || f.full {
		return
	}
	if f.seen == nil {
		f.seen = map[*Stylesheet]bool{}
	}
	if f.seen[s] {
		return
	}
	f.seen[s] = true
	f.addRules(s.Rules, 0)
}

func (f *RuleFeatureSet) addRules(rules []Rule, depth int) {
	if depth > maxRuleDepth+8 {
		f.full = true
		return
	}
	for _, r := range rules {
		if f.full {
			return
		}
		switch r := r.(type) {
		case *StyleRule:
			f.AddSelectors(r.Selectors)
			if len(r.Rules) > 0 {
				f.addRules(r.Rules, depth+1)
			}
		case *MediaRule:
			f.addRules(r.Rules, depth+1)
		case *SupportsRule:
			f.addRules(r.Rules, depth+1)
		case *LayerBlockRule:
			f.addRules(r.Rules, depth+1)
		case *ContainerRule:
			f.addRules(r.Rules, depth+1)
		case *StartingStyleRule:
			f.addRules(r.Rules, depth+1)
		case *ScopeRule:
			// a change of a scoping root or limit feature can move the
			// scope boundary anywhere below the element
			w := &InvalidationSet{Self: true, Pseudo: true, Desc: FeatureFilter{all: true}}
			for _, l := range []SelectorList{r.Root, r.Limit} {
				for _, s := range l {
					f.addSelectorWith(s, w, 0)
				}
			}
			f.addRules(r.Rules, depth+1)
		case *ImportRule:
			if r.Sheet != nil {
				f.AddSheet(r.Sheet)
			}
		}
	}
}

// AddSelectors adds a selector list.
func (f *RuleFeatureSet) AddSelectors(l SelectorList) {
	for _, s := range l {
		if f.full {
			return
		}
		if s != nil {
			f.addSelector(s, 0)
		}
	}
}

func (f *RuleFeatureSet) work() bool {
	if f.budget--; f.budget < 0 {
		f.full = true
	}
	return !f.full
}

// subjectFilter returns the positive features of a compound (type, id,
// classes, attribute names); all when it has none.
func subjectFilter(c *compound) FeatureFilter {
	var ff FeatureFilter
	for i := range c.simples {
		x := &c.simples[i]
		switch x.kind {
		case skType:
			ff.add(&ff.tags, x.name)
		case skID:
			ff.add(&ff.ids, x.name)
		case skClass:
			ff.add(&ff.classes, x.name)
		case skAttr:
			ff.add(&ff.attrs, x.name)
		}
	}
	if len(ff.tags) == 0 && len(ff.ids) == 0 && len(ff.classes) == 0 && len(ff.attrs) == 0 {
		ff.all = true
	}
	return ff
}

// positionSet returns the invalidation set for features of compound i of
// s, given the subject filter subj.
func positionSet(s *Selector, i int, subj *FeatureFilter) *InvalidationSet {
	set := positionSet1(s, i, subj)
	set.Pseudo = s.PseudoElement != PseudoNone
	return set
}

func positionSet1(s *Selector, i int, subj *FeatureFilter) *InvalidationSet {
	if i == 0 {
		return &InvalidationSet{Self: true}
	}
	// combinators between the subject and compound i: compounds[k].comb
	// joins compound k to compound k+1
	descAny := false
	for k := 0; k < i; k++ {
		if c := s.compounds[k].comb; c == CombDescendant || c == CombChild {
			descAny = true
		}
	}
	right := s.compounds[i-1].comb
	if descAny && (right == CombDescendant || right == CombChild) {
		d := *subj
		if d.all {
			// featureless subject: with child combinators only, it is
			// exactly i levels below compound i ("x:first-child > *")
			d.depth = i
			for k := 0; k < i; k++ {
				if s.compounds[k].comb != CombChild {
					d.depth = 0
					break
				}
			}
		}
		return &InvalidationSet{Desc: d}
	}
	// a run of sibling combinators right of compound i
	hops, all := 0, false
	for k := i - 1; k >= 0; k-- {
		c := s.compounds[k].comb
		if c == CombDescendant || c == CombChild {
			break
		}
		hops++
		if c == CombSubsequentSibling {
			all = true
		}
	}
	set := &InvalidationSet{SibMax: hops}
	if all {
		set.SibMax = SibAll
	}
	if descAny {
		// the subject is a descendant of a following sibling
		set.Sib = FeatureFilter{}
		set.SibDesc = *subj
	} else {
		set.Sib = *subj
	}
	return set
}

// shared read-only sets (addSet copies them)
var (
	selfSet       = InvalidationSet{Self: true}
	selfPseudoSet = InvalidationSet{Self: true, Pseudo: true}
)

func (f *RuleFeatureSet) addSelector(s *Selector, depth int) {
	if len(s.compounds) == 0 {
		return
	}
	if s.slotted() != nil {
		// the slotted elements are not descendants of the slot: a
		// change around the slot is not scoped
		for i := range s.compounds {
			f.addCompound(&s.compounds[i], &InvalidationSet{Full: true}, depth)
		}
		for _, sl := range s.slotted() {
			if sl != nil && len(sl.compounds) > 0 {
				f.addCompound(&sl.compounds[0], &InvalidationSet{Self: true, Pseudo: s.PseudoElement != PseudoNone}, depth+1)
			}
		}
		return
	}
	if s.parts() != nil {
		// the compounds describe the host; the part is in its shadow tree
		w := &InvalidationSet{Self: true, Pseudo: true, Desc: FeatureFilter{all: true}}
		for i := range s.compounds {
			f.addCompound(&s.compounds[i], w, depth)
		}
		self := &InvalidationSet{Self: true, Pseudo: s.PseudoElement != PseudoNone}
		for i := range s.partSimples() {
			f.addSimple(&s.partSimples()[i], self, nil, depth+1)
		}
		f.addAttr("part", self)
		f.addAttr("exportparts", w)
		return
	}
	if len(s.compounds) == 1 {
		// the common case: only the element itself
		set := &selfSet
		if s.PseudoElement != PseudoNone {
			set = &selfPseudoSet
		}
		f.addCompound(&s.compounds[0], set, depth)
		return
	}
	subj := subjectFilter(&s.compounds[0])
	for i := range s.compounds {
		if !f.work() {
			return
		}
		f.addCompound(&s.compounds[i], positionSet(s, i, &subj), depth)
	}
}

// addSelectorWith adds every feature of s with the given set (no
// position analysis): used for nested arguments' non-subject parts.
func (f *RuleFeatureSet) addSelectorWith(s *Selector, set *InvalidationSet, depth int) {
	if s == nil {
		return
	}
	for i := range s.compounds {
		if !f.work() {
			return
		}
		f.addCompound(&s.compounds[i], set, depth)
	}
	for _, sl := range s.slotted() {
		f.addSelectorWith(sl, set, depth+1)
	}
	for i := range s.partSimples() {
		f.addSimple(&s.partSimples()[i], set, nil, depth+1)
	}
}

func hasSiblingComb(s *Selector) bool {
	for i := 0; i+1 < len(s.compounds); i++ {
		if c := s.compounds[i].comb; c == CombNextSibling || c == CombSubsequentSibling {
			return true
		}
	}
	return false
}

func (f *RuleFeatureSet) addCompound(c *compound, set *InvalidationSet, depth int) {
	for i := range c.simples {
		f.addSimple(&c.simples[i], set, c, depth)
	}
}

func addSet[K comparable](m *map[K]*InvalidationSet, k K, set *InvalidationSet) {
	if *m == nil {
		*m = map[K]*InvalidationSet{}
	}
	cur := (*m)[k]
	if cur == nil {
		cur = &InvalidationSet{}
		(*m)[k] = cur
	}
	cur.merge(set)
}

func (f *RuleFeatureSet) addClass(c string, set *InvalidationSet) {
	addSet(&f.classes, c, set)
	if l := asciiLower(c); l != c {
		addSet(&f.classes, l, set)
	}
}

func (f *RuleFeatureSet) addID(id string, set *InvalidationSet) {
	addSet(&f.ids, id, set)
	if l := asciiLower(id); l != id {
		addSet(&f.ids, l, set)
	}
}

func (f *RuleFeatureSet) addAttr(a string, set *InvalidationSet) {
	addSet(&f.attrs, asciiLower(a), set)
}

func (f *RuleFeatureSet) addState(s ElementState, set *InvalidationSet, c *compound) {
	if f.states == nil {
		f.states = map[ElementState]*StateInvalidation{}
	}
	st := f.states[s]
	if st == nil {
		st = &StateInvalidation{}
		f.states[s] = st
	}
	st.add(c, set)
}

// Positional directions for ForPosition.
const (
	PosForward  = 0 // depends on preceding siblings
	PosBackward = 1 // depends on following siblings
)

// ForPosition returns the invalidation sets of the structural
// pseudo-classes of direction dir (PosForward, PosBackward), nil when no
// selector uses them, and whether siblings other than the adjacent
// element can change (otherwise only the nearest element sibling of a
// change can gain or lose :first-child/:last-child/:only-child).
func (f *RuleFeatureSet) ForPosition(dir int) (*StateInvalidation, bool) {
	return f.pos[dir], f.posAll[dir]
}

// PosOfTypeOnly reports whether the siblings other than the adjacent
// element that can change in direction dir (ForPosition) are only those
// of the types of the inserted or removed elements: every selector that
// makes them change is a :*-of-type one.
func (f *RuleFeatureSet) PosOfTypeOnly(dir int) bool {
	return f.posAll[dir] && !f.posNth[dir]
}

func (f *RuleFeatureSet) addPos(dir int, all bool, set *InvalidationSet, c *compound) {
	f.addPosKind(dir, all, all, set, c)
}

// addPosKind is addPos; nth is false for :*-of-type (PosOfTypeOnly).
func (f *RuleFeatureSet) addPosKind(dir int, all, nth bool, set *InvalidationSet, c *compound) {
	if f.pos[dir] == nil {
		f.pos[dir] = &StateInvalidation{}
	}
	f.pos[dir].add(c, set)
	f.posAll[dir] = f.posAll[dir] || all
	f.posNth[dir] = f.posNth[dir] || nth
}

func (f *RuleFeatureSet) addSimple(x *simple, set *InvalidationSet, c *compound, depth int) {
	if depth > maxSelectorDepth+4 {
		f.full = true
		return
	}
	if !f.work() {
		return
	}
	switch x.kind {
	case skID:
		f.addID(x.name, set)
	case skClass:
		f.addClass(x.name, set)
	case skAttr:
		f.addAttr(x.name, set)
		if r := x.raw(); r != "" {
			f.addAttr(r, set)
		}
	case skNesting:
		f.addNesting(x.sub, set, depth)
	case skPseudoClass:
		switch x.pc {
		case pcState:
			f.addState(x.elState(), set, c)
		case pcLink, pcVisited, pcAnyLink:
			f.addState(StateLink, set, c)
			f.addState(StateVisited, set, c)
		case pcLang, pcDir:
			// depend on lang/dir attributes of ancestors (and text for
			// dir=auto, which the caller scopes as a subtree change)
			w := set.widen(false)
			f.addAttr("lang", w)
			f.addAttr("dir", w)
		case pcFirstChild:
			f.addPos(PosForward, false, set, c)
		case pcLastChild:
			f.addPos(PosBackward, false, set, c)
		case pcOnlyChild:
			f.addPos(PosForward, false, set, c)
			f.addPos(PosBackward, false, set, c)
		case pcFirstOfType, pcNthOfType:
			f.addPosKind(PosForward, true, false, set, c)
		case pcLastOfType, pcNthLastOfType:
			f.addPosKind(PosBackward, true, false, set, c)
		case pcOnlyOfType:
			f.addPosKind(PosForward, true, false, set, c)
			f.addPosKind(PosBackward, true, false, set, c)
		case pcNot, pcIs, pcWhere:
			f.addArgs(x.sub, set, c, depth)
		case pcNthChild, pcNthLastChild:
			if x.pc == pcNthChild {
				f.addPos(PosForward, true, set, c)
			} else {
				f.addPos(PosBackward, true, set, c)
			}
			// "of S" is matched against the siblings too: not the
			// element of c alone
			f.addArgs(x.sub, set, nil, depth)
		case pcHostFn, pcHostContext:
			// the argument is matched against the host (or its
			// ancestors): the host's shadow tree is its subtree
			w := set.widen(false)
			w.Self = true
			saved := f.anchorCtx
			f.anchorCtx = nil
			for _, s := range x.sub {
				f.addSelectorWith(s, w, depth+1)
			}
			f.anchorCtx = saved
		case pcHas:
			f.addHas(x.sub, set, c, depth)
		}
	}
}

// addArgs adds the selectors of a functional pseudo-class argument at the
// position of set: their subject compounds share it, other compounds get
// argSet. c is the compound holding the pseudo-class when the argument's
// subject is matched against the same element (:is(), :where(), :not()),
// nil otherwise (:nth-child(An+B of S) also matches the siblings).
func (f *RuleFeatureSet) addArgs(l SelectorList, set *InvalidationSet, c *compound, depth int) {
	saved := f.anchorCtx
	var ctx *FeatureFilter
	if c != nil {
		ctx = saved
		if af := subjectFilter(c); !af.all {
			ctx = &af
		}
	}
	for _, s := range l {
		if s == nil || len(s.compounds) == 0 {
			continue
		}
		f.anchorCtx = ctx
		f.addCompound(&s.compounds[0], set, depth+1)
		f.anchorCtx = nil // other compounds match other elements
		if len(s.compounds) > 1 {
			subj := subjectFilter(&s.compounds[0])
			if subj.all && ctx != nil {
				subj = *ctx
			}
			for i := 1; i < len(s.compounds); i++ {
				f.addCompound(&s.compounds[i], argSet(s, i, set, &subj), depth+1)
			}
		}
	}
	f.anchorCtx = saved
}

// argSet returns the invalidation set for compound i > 0 of a
// functional pseudo-class argument s whose subject compound has the set
// set and the positive features subj (or those of the enclosing
// compound, the same element). When compound i relates to the subject
// through a descendant or child combinator (".a .b" in ":is(.a .b)"),
// the elements a feature change on E can affect are E's descendants
// matching subj (when the subject itself is affected, set.Self) and
// set's descendants of those, which are E's descendants too. Through a
// sibling combinator they are E's following siblings matching subj (or
// their descendants) and the descendants of those siblings. Sets with
// siblings of their own are widened.
func argSet(s *Selector, i int, set *InvalidationSet, subj *FeatureFilter) *InvalidationSet {
	if set.Full || set.SibMax != 0 {
		return set.widen(hasSiblingComb(s))
	}
	p := positionSet1(s, i, subj)
	if p.Self {
		return set.widen(hasSiblingComb(s))
	}
	if p.SibMax != 0 {
		// a sibling relation (".peer:active ~ *" in Tailwind's
		// ":is(:where(.peer):active ~ *)"): the subject is a following
		// sibling of E (or a descendant of one) matching subj, and set's
		// descendants are below it. Widening here made every :hover and
		// :active change on the ancestor chain drop the whole document.
		w := &InvalidationSet{Pseudo: set.Pseudo, SibMax: p.SibMax}
		if set.Self {
			w.Sib.merge(&p.Sib)
			w.SibDesc.merge(&p.SibDesc)
		}
		if !set.Desc.Empty() {
			w.SibDesc.merge(&set.Desc)
			if !p.SibDesc.Empty() {
				w.SibDesc.merge(&FeatureFilter{all: true}) // descendants of descendants
			}
		}
		return w
	}
	w := &InvalidationSet{Self: set.Self, Pseudo: set.Pseudo}
	if set.Self {
		w.Desc.merge(subj)
	}
	w.Desc.merge(&set.Desc)
	return w
}

// nestFeatures summarizes a nesting selector's parent list (memoized: the
// lists form a DAG whose expansion can be exponential).
type nestFeatures struct {
	set     RuleFeatureSet // features as if every compound were a subject
	complex bool           // the list has combinators or :has()
}

func (f *RuleFeatureSet) addNesting(l SelectorList, set *InvalidationSet, depth int) {
	if len(l) == 0 || l[0] == nil {
		return
	}
	nf := f.nest(l, depth)
	if nf == nil {
		return
	}
	use := set
	if nf.complex {
		use = set.widen(true)
	}
	for k := range nf.set.classes {
		if !f.work() {
			return
		}
		f.addClass(k, use)
	}
	for k := range nf.set.ids {
		if !f.work() {
			return
		}
		f.addID(k, use)
	}
	for k := range nf.set.attrs {
		if !f.work() {
			return
		}
		f.addAttr(k, use)
	}
	for k := range nf.set.states {
		if !f.work() {
			return
		}
		f.addState(k, use, nil)
	}
	for d, st := range nf.set.pos {
		if st != nil {
			if !f.work() {
				return
			}
			f.addPosKind(d, nf.set.posAll[d], nf.set.posNth[d], use, nil)
		}
	}
	if nf.set.usesHas {
		// the parent list's :has() features with their own positions
		f.mergeHas(&nf.set, use)
	}
	if nf.set.full {
		f.full = true
	}
}

func (f *RuleFeatureSet) nest(l SelectorList, depth int) *nestFeatures {
	if f.nestMemo == nil {
		f.nestMemo = map[*Selector]*nestFeatures{}
	}
	if nf, ok := f.nestMemo[l[0]]; ok {
		return nf
	}
	nf := &nestFeatures{}
	f.nestMemo[l[0]] = nf // breaks cycles (none expected)
	nf.set.budget = f.budget
	nf.set.nestMemo = f.nestMemo
	self := &InvalidationSet{Self: true}
	for _, s := range l {
		if s == nil {
			continue
		}
		if len(s.compounds) > 1 || s.IsShadowPseudo() {
			nf.complex = true
		}
		nf.set.addSelectorWith(s, self, depth+1)
	}
	if nf.set.usesHas {
		nf.complex = true
	}
	// charge the work to the outer budget
	used := f.budget - nf.set.budget
	if used > 0 {
		f.budget -= used
		if f.budget < 0 {
			f.full = true
		}
	}
	return nf
}

func (f *RuleFeatureSet) mergeHas(o *RuleFeatureSet, set *InvalidationSet) {
	if o.hasRuleOver || o.full {
		f.hasRuleOver = true
	}
	for _, h := range o.hasRules {
		f.addHasRule(h.key, h, set)
	}
	f.usesHas = true
	f.has.merge(set)
	f.hasArgs.merge(&o.hasArgs)
	f.hasAnchors.merge(&o.hasAnchors)
	f.hasIns.merge(&o.hasIns)
	for k := range o.hasInsStates {
		f.addInsState(k)
	}
	f.hasInsAny = f.hasInsAny || o.hasInsAny
	f.hasOuter = f.hasOuter || o.hasOuter
	for k := range o.hasStates {
		if f.hasStates == nil {
			f.hasStates = map[ElementState]bool{}
		}
		f.hasStates[k] = true
	}
	f.hasSibling = f.hasSibling || o.hasSibling
	f.hasAnyChild = f.hasAnyChild || o.hasAnyChild
	f.hasAdjacent = f.hasAdjacent || o.hasAdjacent
	f.hasAnyMut = f.hasAnyMut || o.hasAnyMut
}

// HasRule is one group of the :has() pseudo-classes of the sheets: those
// with the same argument. It holds the argument's features and flags,
// the elements that can be anchors and what a flip of one of them
// invalidates (relative to the anchor). A consumer that knows which
// features a change touched applies only the groups whose argument
// mentions them (plus those whose argument any mutation can flip):
// with the merged sets (HasInvalidation, HasAnchors), a class change
// under any :has() anchor applied the union of every :has() of the
// sheets, often a whole-subtree restyle.
type HasRule struct {
	Args     FeatureFilter         // features of the argument
	States   map[ElementState]bool // element states in the argument
	Anchors  FeatureFilter         // elements that can be anchors
	Set      InvalidationSet       // what a flip of an anchor invalidates
	Sibling  bool                  // the argument relates the anchor to its following siblings
	AnyChild bool                  // inserting or removing any element can flip the match
	AnyMut   bool                  // any mutation (attributes, text, state) can flip the match

	// Ins, InsStates and InsAny say which insertions and removals of
	// subtrees can flip the match: those of a subtree with an element
	// selected by Ins or, for insertions, an element in one of
	// InsStates (a removal clears focus and hover before it is
	// reported: any removal then); any with InsAny (AnyMut included).
	Ins       FeatureFilter
	InsStates map[ElementState]bool
	InsAny    bool
	// Outer: the argument has sub-selectors with combinators
	// (":has(.d:not(.c .d))"), whose other elements can lie outside the
	// anchor's subtree: a feature change on an element can flip anchors
	// at and below it, not only above.
	Outer bool
	// Sels identifies the :has() pseudo-classes of the group by the
	// first selector of their argument lists (as Engine.OnHas reports
	// them).
	Sels []*Selector
	key  string
}

// Key returns a text that identifies the group (its argument and
// anchors), stable across rebuilds of the feature sets.
func (h *HasRule) Key() string { return h.key }

// maxHasRules bounds the :has() groups of one feature set; past it
// HasRules reports !ok and consumers use the merged sets.
const maxHasRules = 1024

// HasRules returns the :has() groups of the sheets. ok is false when the
// set could not keep them (too many groups, or a full invalidation set):
// use the merged HasInvalidation, HasAnchors and HasArgFeatures then.
func (f *RuleFeatureSet) HasRules() (rules []*HasRule, ok bool) {
	if f.full || f.hasRuleOver {
		return nil, false
	}
	return f.hasRules, true
}

// addHasRule merges h (with invalidation set set instead of its own when
// set is not nil) into the group of key. The group's filters are always
// its own copies: groups are merged into later.
func (f *RuleFeatureSet) addHasRule(key string, h *HasRule, set *InvalidationSet) {
	if f.hasRuleOver {
		return
	}
	if set == nil {
		set = &h.Set
	}
	g := f.hasRuleIdx[key]
	if g == nil {
		if len(f.hasRules) >= maxHasRules {
			f.hasRuleOver = true
			f.hasRules, f.hasRuleIdx = nil, nil
			return
		}
		g = &HasRule{key: key, Sibling: h.Sibling, AnyChild: h.AnyChild, AnyMut: h.AnyMut, InsAny: h.InsAny || h.AnyMut, Outer: h.Outer}
		g.Args.merge(&h.Args)
		g.Ins.merge(&h.Ins)
		for k := range h.InsStates {
			if g.InsStates == nil {
				g.InsStates = map[ElementState]bool{}
			}
			g.InsStates[k] = true
		}
		for k := range h.States {
			if g.States == nil {
				g.States = map[ElementState]bool{}
			}
			g.States[k] = true
		}
		if f.hasRuleIdx == nil {
			f.hasRuleIdx = map[string]*HasRule{}
		}
		f.hasRuleIdx[key] = g
		f.hasRules = append(f.hasRules, g)
	}
	g.Anchors.merge(&h.Anchors)
	g.Set.merge(set)
	if len(g.Sels) < maxHasSels {
		g.Sels = append(g.Sels, h.Sels...)
	}
}

// maxHasSels bounds HasRule.Sels (past it Engine.OnHas consumers do not
// find later occurrences: they must treat unknown ones as any group).
const maxHasSels = 1 << 12

// addHas records a :has() argument list found in compound c, whose
// features have the invalidation set set: into the merged :has() fields
// and into the group of the argument (HasRules).
func (f *RuleFeatureSet) addHas(args SelectorList, set *InvalidationSet, c *compound, depth int) {
	f.addHasMerged(args, set, c, depth)
	if f.full || f.hasRuleOver {
		return
	}
	// the same features collected alone, for the argument's group
	g := RuleFeatureSet{budget: f.budget, anchorCtx: f.anchorCtx}
	g.addHasMerged(args, set, c, depth)
	f.budget = g.budget
	if g.full {
		f.hasRuleOver = true
		return
	}
	// one group per argument and anchor filter: merging the anchors of
	// ".card:has(.x) :has(.x)" (all elements) with the set of its .card
	// compound (every descendant) made each ancestor of an inserted .x
	// drop its whole subtree, up to the root
	key := args.String()
	if len(key) > 4096 {
		f.hasRuleOver = true // keys would be costly; such sheets are rare
		return
	}
	key += "\x00" + g.hasAnchors.key()
	f.addHasRule(key, &HasRule{Args: g.hasArgs, States: g.hasStates, Anchors: g.hasAnchors, Set: g.has,
		Sibling: g.hasSibling, AnyChild: g.hasAnyChild || g.hasAdjacent || g.hasAnyMut, AnyMut: g.hasAnyMut,
		Ins: g.hasIns, InsStates: g.hasInsStates, InsAny: g.hasInsAny || g.hasAnyMut, Outer: g.hasOuter,
		Sels: args[:min(len(args), 1):min(len(args), 1)]}, nil)
}

func (f *RuleFeatureSet) addHasMerged(args SelectorList, set *InvalidationSet, c *compound, depth int) {
	f.usesHas = true
	f.has.merge(set)
	if c != nil {
		af := subjectFilter(c)
		if af.all && f.anchorCtx != nil {
			// a compound of an :is()/:not() argument without features:
			// the anchor is the element of the enclosing compound
			af = *f.anchorCtx
		}
		f.hasAnchors.merge(&af)
	} else {
		f.hasAnchors.all = true
	}
	for _, s := range args {
		if s == nil {
			continue
		}
		if len(s.compounds) >= 2 {
			if a := s.compounds[len(s.compounds)-2].comb; a == CombNextSibling || a == CombSubsequentSibling {
				f.hasSibling = true
			}
		}
		// this argument's features alone (insertion conditions below)
		merged := f.hasArgs
		f.hasArgs = FeatureFilter{}
		featureless, adjacent := false, false
		for i := range s.compounds {
			cc := &s.compounds[i]
			if i+1 < len(s.compounds) && cc.comb == CombNextSibling {
				f.hasAdjacent = true
				adjacent = true
			}
			positive := false
			for j := range cc.simples {
				if f.hasArgSimple(&cc.simples[j], depth+1) {
					positive = true
				}
			}
			anchor := len(cc.simples) == 1 && cc.simples[0].kind == skHasAnchor
			if !positive && !anchor {
				f.hasAnyChild = true
				featureless = true
			}
		}
		own := f.hasArgs
		f.hasArgs = merged
		f.hasArgs.merge(&own)
		f.addHasIns(s, &own, featureless || adjacent, depth)
	}
}

// addHasIns records what an inserted or removed subtree must contain for
// argument s (with features own, see hasArgSimple) to flip an anchor
// (HasRule.Ins). When every combinator after the anchor's is a
// descendant or child combinator, and the anchor's is not "+", every
// chain from an anchor to a subject runs down to the subject: an
// insertion or removal that makes or breaks one carries the subject
// along, so only the subject compound's features matter (".a .b": the
// inserted subtree has a .b; a lone <div> inserted under ".a" cannot
// flip "div.a .b" anchors). Otherwise ("~" between compounds: inserting
// an .a before an existing .b flips ":has(.a ~ .b)") any compound's
// element may be the inserted one: all of own, or anything when a
// compound has no feature or "+" adjacency is involved (any inserted
// element can come between). Sub-selectors with combinators (":not(.a ~
// .b)", ":is(.a .b)") can relate the subject to elements outside the
// subtree: they take the second path.
func (f *RuleFeatureSet) addHasIns(s *Selector, own *FeatureFilter, featureless bool, depth int) {
	n := len(s.compounds)
	subjectOnly := n >= 2 && s.compounds[n-2].comb != CombNextSibling
	for i := 0; subjectOnly && i < n-2; i++ {
		if c := s.compounds[i].comb; c != CombDescendant && c != CombChild {
			subjectOnly = false
		}
	}
	for i := 0; i < n; i++ {
		if complexSimples(s.compounds[i].simples, depth+1) {
			subjectOnly = false
			f.hasOuter = true
		}
	}
	if !subjectOnly {
		if featureless || n < 2 {
			f.hasInsAny = true
			return
		}
		f.hasIns.merge(own)
		return
	}
	var ff FeatureFilter
	if subjectIns(&s.compounds[0], &ff, depth+1) {
		f.hasIns.merge(&ff)
		return
	}
	found := false
	for i := range s.compounds[0].simples {
		x := &s.compounds[0].simples[i]
		if x.kind != skPseudoClass {
			continue
		}
		switch x.pc {
		case pcState:
			f.addInsState(x.elState())
			found = true
		case pcLink, pcVisited, pcAnyLink:
			f.addInsState(StateLink)
			f.addInsState(StateVisited)
			found = true
		}
	}
	if !found {
		f.hasInsAny = true
	}
}

func (f *RuleFeatureSet) addInsState(s ElementState) {
	if f.hasInsStates == nil {
		f.hasInsStates = map[ElementState]bool{}
	}
	f.hasInsStates[s] = true
}

// complexSimples reports whether a simple of the list has sub-selectors
// that can relate its element to other elements (combinators, nested
// :has(), nesting, :host-context()).
func complexSimples(simples []simple, depth int) bool {
	if depth > maxSelectorDepth+4 {
		return true
	}
	for i := range simples {
		x := &simples[i]
		switch x.kind {
		case skNesting:
			return true
		case skPseudoClass:
			switch x.pc {
			case pcHas, pcHostFn, pcHostContext, pcHost, pcScope:
				return true
			}
			for _, sub := range x.sub {
				if sub == nil {
					continue
				}
				if len(sub.compounds) != 1 || complexSimples(sub.compounds[0].simples, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

// subjectIns adds to ff features one of which every element matching
// compound c has (types, ids, classes, attribute names, and those of
// :is()/:where() when each branch has some); it reports whether it
// found any.
func subjectIns(c *compound, ff *FeatureFilter, depth int) bool {
	if depth > maxSelectorDepth+4 {
		return false
	}
	found := false
	for i := range c.simples {
		x := &c.simples[i]
		switch x.kind {
		case skType:
			ff.add(&ff.tags, x.name)
			found = true
		case skID:
			ff.add(&ff.ids, x.name)
			found = true
		case skClass:
			ff.add(&ff.classes, x.name)
			found = true
		case skAttr:
			ff.add(&ff.attrs, asciiLower(x.name))
			if r := x.raw(); r != "" {
				ff.add(&ff.attrs, asciiLower(r))
			}
			found = true
		case skPseudoClass:
			if x.pc != pcIs && x.pc != pcWhere || len(x.sub) == 0 {
				continue
			}
			var bf FeatureFilter
			ok := true
			for _, b := range x.sub {
				if b == nil {
					continue // an invalid branch of a forgiving list matches nothing
				}
				if len(b.compounds) != 1 || !subjectIns(&b.compounds[0], &bf, depth+1) {
					ok = false
					break
				}
			}
			if ok && !bf.Empty() {
				ff.merge(&bf)
				found = true
			}
		}
	}
	return found
}

// hasArgSimple collects one simple selector of a :has() argument; it
// reports whether the simple is a positive feature (type, id, class,
// attribute) that selects the elements whose insertion matters.
func (f *RuleFeatureSet) hasArgSimple(x *simple, depth int) bool {
	if depth > maxSelectorDepth+4 {
		f.full = true
		return false
	}
	if !f.work() {
		return false
	}
	switch x.kind {
	case skType:
		f.hasArgs.add(&f.hasArgs.tags, x.name)
		return true
	case skID:
		f.hasArgs.add(&f.hasArgs.ids, x.name)
		return true
	case skClass:
		f.hasArgs.add(&f.hasArgs.classes, x.name)
		return true
	case skAttr:
		f.hasArgs.add(&f.hasArgs.attrs, asciiLower(x.name))
		if r := x.raw(); r != "" {
			f.hasArgs.add(&f.hasArgs.attrs, asciiLower(r))
		}
		return true
	case skUniversal, skHasAnchor:
		return false
	case skPseudoClass:
		switch x.pc {
		case pcState:
			if f.hasStates == nil {
				f.hasStates = map[ElementState]bool{}
			}
			f.hasStates[x.elState()] = true
			return false
		case pcLink, pcVisited, pcAnyLink:
			if f.hasStates == nil {
				f.hasStates = map[ElementState]bool{}
			}
			f.hasStates[StateLink] = true
			f.hasStates[StateVisited] = true
			return false
		case pcIs, pcWhere:
			// positive when every branch is
			all := len(x.sub) > 0
			for _, s := range x.sub {
				if s == nil {
					continue
				}
				branch := false
				for i := range s.compounds {
					for j := range s.compounds[i].simples {
						if f.hasArgSimple(&s.compounds[i].simples[j], depth+1) && i == 0 {
							branch = true
						}
					}
				}
				if !branch {
					all = false
				}
			}
			return all
		case pcNot:
			for _, s := range x.sub {
				if s == nil {
					continue
				}
				for i := range s.compounds {
					for j := range s.compounds[i].simples {
						f.hasArgSimple(&s.compounds[i].simples[j], depth+1)
					}
				}
			}
			return false
		}
		// structural, :empty, :lang, :dir, nesting, ...: untracked
		f.hasAnyMut = true
		return false
	}
	f.hasAnyMut = true
	return false
}
