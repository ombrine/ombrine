package contentblock

import (
	"sort"
	"strings"
	"sync"

	"browser/css"
)

// cosmeticSet is the compiled cosmetic part of an Engine.
type cosmeticSet struct {
	selOff []uint32 // selector i is arena[selOff[i]:selOff[i]+selLen[i]]
	selLen []uint16
	// generic rules keyed by their leading class or id: open-addressing
	// table of hash32(".name" / "#name"), CSR like netIndex
	keyKeys []uint32
	keyOff  []uint32
	keyIDs  []uint32
	generic []uint32 // other generic selectors (always injected)
	// domain-specific rules and exceptions, sorted by host hash. A
	// specVals entry is a rule index (ruleSel, ruleExc) or, with
	// specGenExc, a generic selector that does not apply on the host (a
	// generic rule's ~domain); specException marks an exception rule.
	specKeys []uint64
	specVals []uint32
	// ruleSel is each domain-specific rule's selector; ruleExc its
	// excluded domains (~domain): 0 none, else 1 + the offset in excl of
	// a count followed by the sorted host hashes
	ruleSel []uint32
	ruleExc []uint32
	excl    []uint64

	procs    sync.Map // stored procedural selector -> *Procedural (compiled on use)
	once     sync.Once
	sheet    *css.Stylesheet // the generic selectors as one sheet (lazily parsed)
	features *selFeatures    // what the generic selectors depend on
}

const (
	specException = 1 << 31
	specGenExc    = 1 << 30
	specIndex     = specGenExc - 1
)

func (cs *cosmeticSet) memBytes() int {
	return len(cs.selOff)*6 + len(cs.keyKeys)*8 + len(cs.keyIDs)*4 + len(cs.generic)*4 + len(cs.specKeys)*12 +
		len(cs.ruleSel)*8 + len(cs.excl)*8
}

// ruleExcludes returns the sorted excluded-host hashes of rule r.
func (cs *cosmeticSet) ruleExcludes(r uint32) []uint64 {
	off := cs.ruleExc[r]
	if off == 0 {
		return nil
	}
	n := cs.excl[off-1]
	return cs.excl[off : uint64(off)+n]
}

func (e *Engine) selector(id uint32) string {
	cs := &e.cos
	return e.arena[cs.selOff[id] : cs.selOff[id]+uint32(cs.selLen[id])]
}

// selectorParses reports whether our CSS parser accepts sel.
func selectorParses(sel string) bool {
	_, err := css.ParseSelector(sel)
	return err == nil
}

// selectorKey returns the class or id a generic selector starts with
// (".name" / "#name"), "" if it starts otherwise, is a selector list or
// uses escapes.
func selectorKey(sel string) string {
	if len(sel) < 2 || sel[0] != '.' && sel[0] != '#' {
		return ""
	}
	j := 1
	for j < len(sel) && isIdentChar(sel[j]) {
		j++
	}
	if j == 1 || j < len(sel) && sel[j] == '\\' {
		return ""
	}
	if c := sel[1]; c >= '0' && c <= '9' {
		return ""
	}
	if hasTopLevelComma(sel) {
		return ""
	}
	return sel[:j]
}

func isIdentChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80
}

func hasTopLevelComma(s string) bool {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"', '\'':
			quote = c
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case ',':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// buildCosmetic compiles the cosmetic rules into e.cos.
func (b *Builder) buildCosmetic(e *Engine, intern func(string) uint32) {
	cs := &e.cos
	selIDs := map[string]uint32{}
	var selText []string
	selID := func(s string) uint32 {
		if id, ok := selIDs[s]; ok {
			return id
		}
		id := uint32(len(cs.selOff))
		cs.selOff = append(cs.selOff, intern(s))
		cs.selLen = append(cs.selLen, uint16(len(s)))
		selIDs[s] = id
		selText = append(selText, s)
		return id
	}
	// generic exceptions (#@#sel with no domain) cancel the generic rule
	genericOff := map[string]bool{}
	for i := range b.cos {
		c := &b.cos[i]
		if c.exception && len(c.include) == 0 && len(c.exclude) == 0 {
			genericOff[c.selector] = true
		}
	}
	type spec struct {
		host uint64
		val  uint32
	}
	var specs []spec
	type keyed struct {
		key uint32
		id  uint32
	}
	var keys []keyed
	// addRule records a domain-specific rule (or exception) with its own
	// ~domain exclusions: they never affect other rules
	exclMap := map[string]uint32{}
	addRule := func(sel uint32, exclude []string) uint32 {
		r := uint32(len(cs.ruleSel))
		cs.ruleSel = append(cs.ruleSel, sel)
		off := uint32(0)
		if len(exclude) > 0 {
			hs := make([]uint64, len(exclude))
			for i, d := range exclude {
				hs[i] = hash64(d)
				e.hasEntities = e.hasEntities || strings.HasSuffix(d, ".*")
			}
			sortU64(hs)
			var k strings.Builder
			for _, h := range hs {
				writeU64(&k, h)
			}
			var ok bool
			if off, ok = exclMap[k.String()]; !ok {
				cs.excl = append(cs.excl, uint64(len(hs)))
				off = uint32(len(cs.excl))
				cs.excl = append(cs.excl, hs...)
				exclMap[k.String()] = off
			}
		}
		cs.ruleExc = append(cs.ruleExc, off)
		return r
	}
	// generic rules with ~domain exclusions: a selector is left out on a
	// host only if every generic rule with it excludes that host
	type genInfo struct {
		open bool            // some generic rule has no exclusion
		excl map[string]bool // hosts every rule so far excludes
	}
	gen := map[uint32]*genInfo{}
	var genOrder []uint32
	for i := range b.cos {
		c := &b.cos[i]
		e.stats.Cosmetic++
		switch {
		case c.exception:
			if len(c.include) == 0 {
				continue // generic exception (done above) or "~a.com#@#": meaningless
			}
			id := selID(c.selector)
			r := addRule(id, c.exclude)
			for _, d := range c.include {
				specs = append(specs, spec{hash64(d), r | specException})
				e.hasEntities = e.hasEntities || strings.HasSuffix(d, ".*")
			}
		case len(c.include) == 0:
			// generic, possibly with ~domain exclusions
			if genericOff[c.selector] || isProcedural(c.selector) {
				continue
			}
			id := selID(c.selector)
			g := gen[id]
			if g == nil {
				g = &genInfo{}
				gen[id] = g
				genOrder = append(genOrder, id)
				if len(c.exclude) == 0 {
					g.open = true
				} else {
					g.excl = map[string]bool{}
					for _, d := range c.exclude {
						g.excl[d] = true
						e.hasEntities = e.hasEntities || strings.HasSuffix(d, ".*")
					}
				}
			} else if !g.open {
				if len(c.exclude) == 0 {
					g.open, g.excl = true, nil
				} else {
					keep := map[string]bool{}
					for _, d := range c.exclude {
						if g.excl[d] {
							keep[d] = true
						}
					}
					g.excl = keep
				}
			}
		default:
			id := selID(c.selector)
			r := addRule(id, c.exclude)
			for _, d := range c.include {
				specs = append(specs, spec{hash64(d), r})
				e.hasEntities = e.hasEntities || strings.HasSuffix(d, ".*")
			}
		}
	}
	for _, id := range genOrder {
		g := gen[id]
		if !g.open {
			hosts := make([]string, 0, len(g.excl))
			for d := range g.excl {
				hosts = append(hosts, d)
			}
			sort.Strings(hosts)
			for _, d := range hosts {
				specs = append(specs, spec{hash64(d), id | specGenExc})
			}
		}
		sel := selText[id]
		if k := selectorKey(sel); k != "" {
			keys = append(keys, keyed{hash32(k), id})
			e.stats.GenericKeyed++
		} else if k := attrKey(sel); k != "" {
			keys = append(keys, keyed{hash32(k), id})
			e.stats.GenericAttrKeyed++
		} else if len(cs.generic) >= maxGenericOther || !genericSafe(sel) {
			// injected into every document and matched against every
			// element: bounded, and never a universal subject or :has()
			e.stats.Ignored++
		} else {
			cs.generic = append(cs.generic, id)
			e.stats.GenericOther++
		}
	}
	sort.Slice(specs, func(i, j int) bool {
		if specs[i].host != specs[j].host {
			return specs[i].host < specs[j].host
		}
		return specs[i].val < specs[j].val
	})
	cs.specKeys = make([]uint64, len(specs))
	cs.specVals = make([]uint32, len(specs))
	for i, s := range specs {
		cs.specKeys[i], cs.specVals[i] = s.host, s.val
	}
	e.stats.Specific = len(specs)
	// keyed table
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].key != keys[j].key {
			return keys[i].key < keys[j].key
		}
		return keys[i].id < keys[j].id
	})
	distinct := 0
	for i := range keys {
		if i == 0 || keys[i].key != keys[i-1].key {
			distinct++
		}
	}
	capacity := 16
	for capacity < distinct*2 {
		capacity <<= 1
	}
	mask := uint32(capacity - 1)
	cs.keyKeys = make([]uint32, capacity)
	slotOf := func(k uint32, insert bool) uint32 {
		s := k & mask
		for cs.keyKeys[s] != 0 && cs.keyKeys[s] != k {
			s = (s + 1) & mask
		}
		if insert {
			cs.keyKeys[s] = k
		}
		return s
	}
	for i := range keys {
		slotOf(keys[i].key, true)
	}
	counts := make([]uint32, capacity)
	for i := range keys {
		counts[slotOf(keys[i].key, false)]++
	}
	cs.keyOff = make([]uint32, capacity+1)
	for s := 0; s < capacity; s++ {
		cs.keyOff[s+1] = cs.keyOff[s] + counts[s]
	}
	cs.keyIDs = make([]uint32, len(keys))
	fill := append([]uint32(nil), cs.keyOff[:capacity]...)
	for i := range keys {
		s := slotOf(keys[i].key, false)
		cs.keyIDs[fill[s]] = keys[i].id
		fill[s]++
	}
}

// genericSafe reports whether an always-injected generic selector is
// cheap enough: no :has(), and the subject compound of every selector
// of the list names a type, class, id or attribute (`:not(.a):nth-child(9)`
// alone would be tried on every element).
func genericSafe(sel string) bool {
	if strings.Contains(strings.ToLower(sel), ":has(") {
		return false
	}
	depth := 0
	var quote byte
	start := 0 // start of the current compound
	check := func(comp string) bool {
		comp = strings.TrimSpace(comp)
		if comp == "" {
			return false
		}
		c := comp[0]
		if isIdentChar(c) && c != '-' || c == '.' || c == '#' || c == '[' {
			return true
		}
		// "*.x", ":not(x)[a]": a class, id or attribute outside parentheses
		d := 0
		for i := 0; i < len(comp); i++ {
			switch comp[i] {
			case '(':
				d++
			case ')':
				d--
			case '.', '#', '[':
				if d == 0 {
					return true
				}
			}
		}
		return false
	}
	for i := 0; i < len(sel); i++ {
		ch := sel[i]
		if quote != 0 {
			if ch == '\\' {
				i++
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\\':
			i++
		case '"', '\'':
			quote = ch
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case ' ', '>', '+', '~', '\t':
			if depth == 0 {
				start = i + 1
			}
		case ',':
			if depth == 0 {
				if !check(sel[start:i]) {
					return false
				}
				start = i + 1
			}
		}
	}
	return check(sel[start:])
}

// keyed returns the selectors keyed by prefix+k (".class", "#id",
// "h:host", "a:name"; hash32 collisions included).
func (e *Engine) keyed(prefix, k string) []uint32 {
	cs := &e.cos
	if len(cs.keyKeys) == 0 {
		return nil
	}
	h := hash32of2(prefix, k)
	mask := uint32(len(cs.keyKeys) - 1)
	for s := h & mask; ; s = (s + 1) & mask {
		switch cs.keyKeys[s] {
		case 0:
			return nil
		case h:
			return cs.keyIDs[cs.keyOff[s]:cs.keyOff[s+1]]
		}
	}
}

const hideDecl = "{display:none!important}\n"

// genericSheet returns the always-injected generic selectors as one
// shared user-origin sheet, and what they depend on.
func (e *Engine) genericSheet() (*css.Stylesheet, *selFeatures) {
	cs := &e.cos
	cs.once.Do(func() {
		var b strings.Builder
		f := newSelFeatures()
		for _, id := range cs.generic {
			s := e.selector(id)
			b.WriteString(s)
			b.WriteString(hideDecl)
			f.add(s)
		}
		cs.sheet = css.ParseStylesheet(b.String(), "", css.OriginUser)
		cs.features = f
	})
	return cs.sheet, cs.features
}

// ---------------------------------------------------------------------------
// Per-document cosmetic filtering

// Cosmetic builds the hiding style sheets of one document. It is used by
// one goroutine (the page's event loop).
type Cosmetic struct {
	e        *Engine
	generic  bool            // generic rules apply
	except   map[uint32]bool // selectors excepted on this host
	genExc   map[uint32]bool // generic selectors a ~domain leaves out here
	specific []uint32        // domain-specific selectors of this host
	active   map[uint32]bool // keyed selectors injected so far
	keyed    []uint32        // in activation order
	pending  bool            // keyed selectors activated since the last Sheets
	// shared: the engine's generic sheet applies unchanged (no
	// exception on this host touches a generic selector)
	shared    bool
	ownSheet  *css.Stylesheet // generic selectors minus exceptions (when !shared)
	docSheet  *css.Stylesheet // specific + keyed, rebuilt by Sheets
	docDirty  bool
	features  *selFeatures // of specific + keyed selectors
	gfeatures *selFeatures // of the generic sheet in use
	// procedural rules (procedural.go): procs are evaluated by the
	// engine against the document; styles are `sel:style(...)` rules,
	// written into docSheet with their own declarations
	procs  []*Procedural
	styles []*Procedural
}

// genOff reports whether generic selector id is excepted or left out on
// this host.
func (c *Cosmetic) genOff(id uint32) bool { return c.except[id] || c.genExc[id] }

// maxDocSelectors bounds the keyed selectors one document may activate.
const maxDocSelectors = 20000

// Cosmetic returns the cosmetic filter state for a document on host, or
// nil when nothing applies (ElemHide/Document page flags, no rules).
func (e *Engine) Cosmetic(host string, pf PageFlags) *Cosmetic {
	if e == nil || pf.Document || pf.ElemHide {
		return nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	c := &Cosmetic{e: e, generic: !pf.GenericHide, active: map[uint32]bool{}, docDirty: true}
	cs := &e.cos
	var spec []uint32
	// the host's suffixes, most specific first, then its entity forms:
	// a rule's ~domain wins over its included domain when it is at least
	// as specific
	var keys [maxSuffixes + maxEntityLevels]uint64
	var sfx [maxSuffixes]string
	nk := hostSuffixes(host, sfx[:])
	for i := 0; i < nk; i++ {
		keys[i] = hash64(sfx[i])
	}
	if e.hasEntities {
		nk += entityHashes(host, keys[nk:])
	}
	excluded := func(r uint32, upto int) bool {
		ex := cs.ruleExcludes(r)
		if len(ex) == 0 {
			return false
		}
		for j := 0; j <= upto; j++ {
			if containsSorted(ex, keys[j]) {
				return true
			}
		}
		return false
	}
	for ki, h := range keys[:nk] {
		i := sort.Search(len(cs.specKeys), func(m int) bool { return cs.specKeys[m] >= h })
		for ; i < len(cs.specKeys) && cs.specKeys[i] == h; i++ {
			v := cs.specVals[i]
			idx := v & specIndex
			switch {
			case v&specGenExc != 0:
				if c.genExc == nil {
					c.genExc = map[uint32]bool{}
				}
				c.genExc[idx] = true
			case excluded(idx, ki):
			case v&specException != 0:
				if c.except == nil {
					c.except = map[uint32]bool{}
				}
				c.except[cs.ruleSel[idx]] = true
			case !pf.SpecificHide:
				spec = append(spec, cs.ruleSel[idx])
			}
		}
	}
	seen := map[uint32]bool{}
	for _, id := range spec {
		if !c.except[id] && !seen[id] {
			seen[id] = true
			if sel := e.selector(id); isProcedural(sel) {
				c.addProcedural(sel)
				continue
			}
			if len(c.specific) >= maxDocSelectors {
				continue
			}
			c.specific = append(c.specific, id)
		}
	}
	c.shared = true
	if c.generic && len(c.except)+len(c.genExc) > 0 {
		for _, id := range cs.generic {
			if c.genOff(id) {
				c.shared = false
				break
			}
		}
	}
	if len(c.specific) == 0 && len(c.procs) == 0 && len(c.styles) == 0 && !c.generic {
		return nil
	}
	c.features = newSelFeatures()
	for _, id := range c.specific {
		c.features.add(e.selector(id))
	}
	for _, p := range c.styles {
		c.features.add(p.plain) // a :style() sheet depends on what its selector does
	}
	return c
}

// NoteElement looks up an element's classes and id among the keyed
// generic selectors. It reports whether new selectors were activated:
// the caller must restyle the element (after Sheets) if it already had
// a computed style.
func (c *Cosmetic) NoteElement(classAttr, id string) bool {
	if c == nil || !c.generic || len(c.e.cos.keyKeys) == 0 {
		return false
	}
	found := false
	if id != "" && len(id) < 256 {
		found = c.activate("#", id)
	}
	if len(id) >= 3 && c.activate("i:", id[:3]) { // [id^="abc..."]
		found = true
	}
	if len(classAttr) >= 3 && c.activate("c:", classAttr[:3]) { // [class^="abc..."]
		found = true
	}
	for classAttr != "" {
		// split on ASCII whitespace
		i := 0
		for i < len(classAttr) && isSpace(classAttr[i]) {
			i++
		}
		classAttr = classAttr[i:]
		j := 0
		for j < len(classAttr) && !isSpace(classAttr[j]) {
			j++
		}
		if j > 0 && j < 256 {
			if c.activate(".", classAttr[:j]) {
				found = true
			}
		}
		classAttr = classAttr[j:]
	}
	return found
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// NoteAttr looks up an element attribute among the generic selectors
// keyed by an attribute (attrKey): a rare attribute's presence, or the
// host of an href. Same contract as NoteElement.
func (c *Cosmetic) NoteAttr(name, value string) bool {
	if c == nil || !c.generic || len(c.e.cos.keyKeys) == 0 || len(name) > 64 {
		return false
	}
	if name == "href" {
		if h := hrefHost(value); h != "" {
			return c.activate("h:", h)
		}
		return false
	}
	if commonAttrs[name] {
		return false
	}
	return c.activate("a:", name)
}

func (c *Cosmetic) activate(prefix, k string) bool {
	ids := c.e.keyed(prefix, k)
	if len(ids) == 0 {
		return false
	}
	key := prefix + k
	found := false
	for _, id := range ids {
		if len(c.keyed) >= maxDocSelectors {
			break // the rest of the bucket cannot be activated either
		}
		if c.active[id] || c.genOff(id) {
			continue
		}
		if sel := c.e.selector(id); !strings.HasPrefix(sel, key) && attrKey(sel) != key {
			continue // hash collision
		}
		c.active[id] = true
		c.keyed = append(c.keyed, id)
		c.features.add(c.e.selector(id))
		found = true
	}
	if found {
		c.pending, c.docDirty = true, true
	}
	return found
}

// Pending reports keyed selectors activated since the last Sheets call.
func (c *Cosmetic) Pending() bool { return c != nil && c.pending }

// Sheets returns the user-origin hiding sheets for the document: the
// generic sheet (shared between documents when possible) and the
// document's own sheet of specific and activated keyed selectors.
func (c *Cosmetic) Sheets() []*css.Stylesheet {
	if c == nil {
		return nil
	}
	c.pending = false
	var out []*css.Stylesheet
	if c.generic && len(c.e.cos.generic) > 0 {
		if c.shared {
			s, f := c.e.genericSheet()
			out = append(out, s)
			c.gfeatures = f
		} else {
			if c.ownSheet == nil {
				var b strings.Builder
				f := newSelFeatures()
				for _, id := range c.e.cos.generic {
					if c.genOff(id) {
						continue
					}
					s := c.e.selector(id)
					b.WriteString(s)
					b.WriteString(hideDecl)
					f.add(s)
				}
				c.ownSheet = css.ParseStylesheet(b.String(), "", css.OriginUser)
				c.gfeatures = f
			}
			out = append(out, c.ownSheet)
		}
	}
	if c.docDirty {
		c.docDirty = false
		var b strings.Builder
		for _, id := range c.specific {
			b.WriteString(c.e.selector(id))
			b.WriteString(hideDecl)
		}
		for _, p := range c.styles {
			b.WriteString(p.styleRule())
		}
		for _, id := range c.keyed {
			b.WriteString(c.e.selector(id))
			b.WriteString(hideDecl)
		}
		c.docSheet = nil
		if b.Len() > 0 {
			c.docSheet = css.ParseStylesheet(b.String(), "", css.OriginUser)
		}
	}
	if c.docSheet != nil {
		out = append(out, c.docSheet)
	}
	return out
}

// Selectors returns the selectors currently injected (tests, diagnostics).
func (c *Cosmetic) Selectors() []string {
	if c == nil {
		return nil
	}
	var out []string
	if c.generic {
		for _, id := range c.e.cos.generic {
			if !c.genOff(id) {
				out = append(out, c.e.selector(id))
			}
		}
	}
	for _, id := range c.specific {
		out = append(out, c.e.selector(id))
	}
	for _, id := range c.keyed {
		out = append(out, c.e.selector(id))
	}
	return out
}

// AttrMatters reports whether changing attribute name from old to new on
// an element can change whether an injected selector matches it or its
// descendants (the caller then restyles the element's subtree: the
// document's own style invalidation does not know our user sheets).
// hadOld/hasNew tell attribute presence.
func (c *Cosmetic) AttrMatters(name, old, new string, hadOld, hasNew bool) bool {
	if c == nil {
		return false
	}
	return c.features.matters(name, old, new, hadOld, hasNew) ||
		c.gfeatures != nil && c.gfeatures.matters(name, old, new, hadOld, hasNew)
}

// ---------------------------------------------------------------------------
// Selector features (for attribute-change invalidation)

type attrCond struct {
	op    byte // 0 presence, '=', '~', '|', '^', '$', '*'
	value string
	fold  bool // [a=b i]
}

type selFeatures struct {
	classes  map[string]bool
	ids      map[string]bool
	attrs    map[string][]attrCond
	anyClass bool // a selector we could not analyse depends on classes
	anyID    bool
	anyAttr  bool // ... on some attribute
	sib      bool // a selector has a sibling combinator (+, ~)
	has      bool // a selector has :has()
}

func newSelFeatures() *selFeatures {
	return &selFeatures{classes: map[string]bool{}, ids: map[string]bool{}, attrs: map[string][]attrCond{}}
}

const maxCondsPerAttr = 4096

// add records the classes, ids and attribute conditions of sel.
func (f *selFeatures) add(sel string) {
	if strings.Contains(strings.ToLower(sel), ":has(") {
		f.has = true
	}
	if !f.sib && strings.ContainsAny(sel, "+~") && hasSiblingCombinator(sel) {
		f.sib = true
	}
	if strings.IndexByte(sel, '\\') >= 0 {
		f.anyClass, f.anyID, f.anyAttr = true, true, true
		return
	}
	for i := 0; i < len(sel); i++ {
		switch c := sel[i]; c {
		case '.', '#':
			j := i + 1
			for j < len(sel) && isIdentChar(sel[j]) {
				j++
			}
			if j > i+1 {
				if c == '.' {
					f.classes[sel[i+1:j]] = true
				} else {
					f.ids[sel[i+1:j]] = true
				}
			}
			i = j - 1
		case '[':
			end := strings.IndexByte(sel[i:], ']')
			if end < 0 {
				f.anyAttr = true
				return
			}
			f.addAttr(sel[i+1 : i+end])
			i += end
		case '"', '\'':
			end := strings.IndexByte(sel[i+1:], c)
			if end < 0 {
				return
			}
			i += end + 1
		}
	}
}

func (f *selFeatures) addAttr(s string) {
	s = strings.TrimSpace(s)
	j := 0
	for j < len(s) && (isIdentChar(s[j]) || s[j] == '|' && j+1 < len(s) && s[j+1] != '=') {
		j++
	}
	name := strings.ToLower(s[:j])
	if k := strings.LastIndexByte(name, '|'); k >= 0 {
		name = name[k+1:]
	}
	if name == "" {
		f.anyAttr = true
		return
	}
	rest := strings.TrimSpace(s[j:])
	cond := attrCond{}
	if rest != "" {
		op := rest[0]
		switch {
		case op == '=':
			rest = rest[1:]
		case len(rest) > 1 && rest[1] == '=' && strings.IndexByte("~|^$*", op) >= 0:
			rest = rest[2:]
		default:
			f.anyAttr = true
			return
		}
		cond.op = op
		rest = strings.TrimSpace(rest)
		if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
			q := rest[0]
			if k := strings.IndexByte(rest[1:], q); k >= 0 {
				cond.value = rest[1 : 1+k]
				rest = strings.TrimSpace(rest[k+2:])
			}
		} else {
			k := 0
			for k < len(rest) && !isSpace(rest[k]) {
				k++
			}
			cond.value, rest = rest[:k], strings.TrimSpace(rest[k:])
		}
		cond.fold = rest == "i" || rest == "I"
	}
	if len(f.attrs[name]) >= maxCondsPerAttr {
		f.anyAttr = true
		return
	}
	f.attrs[name] = append(f.attrs[name], cond)
}

func (f *selFeatures) matters(name, old, new string, hadOld, hasNew bool) bool {
	if f == nil {
		return false
	}
	if f.anyAttr {
		return true
	}
	name = strings.ToLower(name)
	switch name {
	case "class":
		if f.anyClass || tokensDiffer(old, new, f.classes) {
			return true
		}
	case "id":
		if f.anyID || old != new && (f.ids[old] || f.ids[new]) {
			return true
		}
	}
	for _, c := range f.attrs[name] {
		if c.eval(old, hadOld) != c.eval(new, hasNew) {
			return true
		}
	}
	return false
}

// hasSiblingCombinator reports a '+' or '~' combinator outside
// brackets, parentheses and strings.
func hasSiblingCombinator(sel string) bool {
	depth := 0
	var quote byte
	for i := 0; i < len(sel); i++ {
		c := sel[i]
		if quote != 0 {
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"', '\'':
			quote = c
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case '+', '~':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// Relational reports whether injected selectors look beyond an element's
// subtree: through sibling combinators, or with :has() at its ancestors.
// The engine then restyles those too when a change matters (AttrMatters,
// ElementMatters).
func (c *Cosmetic) Relational() (siblings, has bool) {
	if c == nil {
		return false, false
	}
	for _, f := range []*selFeatures{c.features, c.gfeatures} {
		if f != nil {
			siblings, has = siblings || f.sib, has || f.has
		}
	}
	return siblings, has
}

// ElementMatters reports whether an element with these classes and id
// can match a class or id condition of an injected selector (an inserted
// element's ancestors may then match a :has() rule).
func (c *Cosmetic) ElementMatters(classAttr, id string) bool {
	if c == nil {
		return false
	}
	for _, f := range []*selFeatures{c.features, c.gfeatures} {
		if f == nil {
			continue
		}
		if f.anyClass && classAttr != "" || f.anyID && id != "" || id != "" && f.ids[id] {
			return true
		}
		if classAttr != "" && len(f.classes) > 0 {
			for _, cl := range strings.Fields(classAttr) {
				if f.classes[cl] {
					return true
				}
			}
		}
	}
	return false
}

// tokensDiffer reports whether a class in set was added or removed.
// Linear in the two lists (a set of the other side's classes, not a scan
// of it per class: an element with thousands of classes must not make a
// class change quadratic).
func tokensDiffer(old, new string, set map[string]bool) bool {
	if old == new || len(set) == 0 {
		return false
	}
	oldF, newF := strings.Fields(old), strings.Fields(new)
	if len(oldF)+len(newF) <= 16 {
		has := func(list []string, tok string) bool {
			for _, t := range list {
				if t == tok {
					return true
				}
			}
			return false
		}
		for _, t := range newF {
			if set[t] && !has(oldF, t) {
				return true
			}
		}
		for _, t := range oldF {
			if set[t] && !has(newF, t) {
				return true
			}
		}
		return false
	}
	inOld := make(map[string]struct{}, len(oldF))
	for _, t := range oldF {
		inOld[t] = struct{}{}
	}
	inNew := make(map[string]struct{}, len(newF))
	for _, t := range newF {
		inNew[t] = struct{}{}
		if _, ok := inOld[t]; !ok && set[t] {
			return true
		}
	}
	for _, t := range oldF {
		if _, ok := inNew[t]; !ok && set[t] {
			return true
		}
	}
	return false
}

func (c attrCond) eval(v string, present bool) bool {
	if !present {
		return false
	}
	val := c.value
	if c.fold {
		v, val = strings.ToLower(v), strings.ToLower(val)
	}
	switch c.op {
	case 0:
		return true
	case '=':
		return v == val
	case '~':
		for _, t := range strings.Fields(v) {
			if t == val {
				return true
			}
		}
		return false
	case '|':
		return v == val || strings.HasPrefix(v, val+"-")
	case '^':
		return val != "" && strings.HasPrefix(v, val)
	case '$':
		return val != "" && strings.HasSuffix(v, val)
	case '*':
		return val != "" && strings.Contains(v, val)
	}
	return true
}

// commonAttrs are attributes found on most pages: selectors are never
// keyed by their mere presence.
var commonAttrs = map[string]bool{"class": true, "id": true, "style": true, "href": true, "src": true, "title": true,
	"alt": true, "type": true, "name": true, "role": true, "rel": true, "target": true, "width": true, "height": true,
	"lang": true, "dir": true, "content": true, "value": true, "for": true, "action": true, "method": true,
	"srcset": true, "sizes": true, "loading": true, "tabindex": true, "hidden": true, "aria-label": true,
	"aria-hidden": true, "border": true, "align": true, "frameborder": true, "scrolling": true, "allow": true}

// attrKey returns the activation key of a generic selector that has no
// leading class or id but an attribute condition outside any
// parentheses (a necessary condition for the selector to match): "h:"
// plus the host of an [href^="http(s)://host/..."] (or [href=...])
// prefix, else "i:" or "c:" plus the first 3 bytes of an [id^=...] or
// [class^=...] prefix (or exact value), else "a:" plus the name of a
// rare attribute ([data-ad-slot], [data-ad^=...]). "" if none: the
// selector stays in the shared sheet.
func attrKey(sel string) string {
	if len(sel) > MaxSelectorLen || hasTopLevelComma(sel) {
		return ""
	}
	best := ""
	depth := 0
	for i := 0; i < len(sel); i++ {
		switch sel[i] {
		case '\\', '"', '\'':
			return "" // escapes or strings outside attribute conditions: keep it simple
		case '(':
			depth++
		case ')':
			depth--
		case '[':
			end, name, op, val, flags, ok := scanAttrCond(sel, i)
			if !ok {
				return ""
			}
			if depth == 0 && flags == "" {
				switch {
				case name == "href" && (op == "^=" || op == "="):
					if h, ok := prefixHost(val, op == "="); ok {
						return "h:" + h // the most selective key
					}
				case (name == "id" || name == "class") && (op == "^=" || op == "=") && len(val) >= 3:
					// the first bytes of the attribute value
					if best == "" || best[0] == 'a' {
						best = name[:1] + ":" + val[:3]
					}
				case !commonAttrs[name] && best == "":
					best = "a:" + name
				}
			}
			i = end
		}
	}
	return best
}

// scanAttrCond parses the attribute condition starting at sel[i] ('['):
// it returns the index of its ']', the lower-case name, the operator
// ("" for presence), the unquoted value and the flags.
func scanAttrCond(sel string, i int) (end int, name, op, val, flags string, ok bool) {
	j := i + 1
	for j < len(sel) && isSpace(sel[j]) {
		j++
	}
	k := j
	for k < len(sel) && (isIdentChar(sel[k]) || sel[k] == ':') {
		k++
	}
	if k == j || k-j > 64 {
		return 0, "", "", "", "", false
	}
	name = toLowerASCII(sel[j:k])
	for k < len(sel) && isSpace(sel[k]) {
		k++
	}
	if k < len(sel) && sel[k] == ']' {
		return k, name, "", "", "", true
	}
	if k+1 < len(sel) && sel[k] == '=' {
		op, k = "=", k+1
	} else if k+2 <= len(sel) && sel[k+1] == '=' && strings.IndexByte("^$*~|", sel[k]) >= 0 {
		op, k = sel[k:k+2], k+2
	} else {
		return 0, "", "", "", "", false
	}
	for k < len(sel) && isSpace(sel[k]) {
		k++
	}
	if k >= len(sel) {
		return 0, "", "", "", "", false
	}
	if q := sel[k]; q == '"' || q == '\'' {
		e := strings.IndexByte(sel[k+1:], q)
		if e < 0 {
			return 0, "", "", "", "", false
		}
		val = sel[k+1 : k+1+e]
		if strings.IndexByte(val, '\\') >= 0 {
			return 0, "", "", "", "", false
		}
		k += e + 2
	} else {
		v := k
		for k < len(sel) && isIdentChar(sel[k]) {
			k++
		}
		val = sel[v:k]
	}
	for k < len(sel) && isSpace(sel[k]) {
		k++
	}
	f := k
	for k < len(sel) && isIdentChar(sel[k]) {
		k++
	}
	flags = sel[f:k]
	for k < len(sel) && isSpace(sel[k]) {
		k++
	}
	if k >= len(sel) || sel[k] != ']' {
		return 0, "", "", "", "", false
	}
	return k, name, op, val, flags, true
}

// prefixHost returns the host of an http(s) URL prefix when the prefix
// contains all of it (followed by '/', '?', '#' or ':', or exact).
func prefixHost(v string, exact bool) (string, bool) {
	switch {
	case strings.HasPrefix(v, "https://"):
		v = v[8:]
	case strings.HasPrefix(v, "http://"):
		v = v[7:]
	default:
		return "", false
	}
	i := 0
	for i < len(v) && strings.IndexByte("/?#:", v[i]) < 0 {
		i++
	}
	if i == 0 || i > 253 || i == len(v) && !exact {
		return "", false
	}
	return v[:i], true
}

// hrefHost returns the host of an element's absolute http(s) href,
// exactly as written (attribute matching is case-sensitive).
func hrefHost(v string) string {
	if len(v) > 2048 {
		v = v[:2048]
	}
	h, _ := prefixHost(v, true)
	return h
}
