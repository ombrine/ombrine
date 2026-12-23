package css

import (
	"sort"
	"strings"
	"sync"
)

// DeclarationBlock is a CSSOM CSSStyleDeclaration (element.style, or a
// rule's style). It stores longhand (and custom property) declarations in
// order; shorthands are expanded on set and reconstructed on get.
type DeclarationBlock struct {
	entries []dbEntry
	decls   []Declaration // cache for Declarations()
	valid   bool

	// OnChange, when set, is called after every mutation (e.g. to reflect
	// the block into a style attribute).
	OnChange func()
	// BaseURL resolves relative URLs when values are compiled.
	BaseURL string
	// Memo, when set, remembers the declarations behind each CssText()
	// result so that ParseDeclarationsMemo with the same memo reparses
	// that text losslessly. One memo per document (never shared across
	// documents or origins): see DeclMemo.
	Memo *DeclMemo
}

type dbEntry struct {
	name      string // longhand or custom property name
	value     string // serialized specified value ("" when pending)
	toks      []ComponentValue
	important bool
	// pending-substitution: the shorthand (and its raw value) this
	// longhand came from.
	pendingSH  string
	pendingVal []ComponentValue

	// compiled form of the entry for Declarations() (valid when cok and
	// cbase is the block's BaseURL); entries are replaced, never edited,
	// so a changed value starts without it.
	cdec  Declaration
	cbase string
	cok   bool
}

// ParseDeclarationBlock parses the contents of a style attribute.
func ParseDeclarationBlock(src string) *DeclarationBlock {
	b := &DeclarationBlock{}
	b.parse(src)
	return b
}

func (b *DeclarationBlock) parse(src string) {
	b.entries = nil
	for _, d := range parseRawDeclarations(src) {
		b.setDecl(d.Name, d.Value, d.Important, true)
	}
	b.valid = false
}

func (b *DeclarationBlock) changed() {
	b.valid = false
	if b.OnChange != nil {
		b.OnChange()
	}
}

func (b *DeclarationBlock) find(name string) int {
	for i := range b.entries {
		if b.entries[i].name == name {
			return i
		}
	}
	return -1
}

// put stores one longhand entry. When parsing, an earlier !important
// declaration is not overridden by a normal one, and replaced entries move
// to the end; otherwise (setProperty) entries are updated in place.
func (b *DeclarationBlock) put(e dbEntry, parsing bool) {
	i := b.find(e.name)
	if i >= 0 {
		if parsing {
			if b.entries[i].important && !e.important {
				return
			}
			b.entries = append(b.entries[:i], b.entries[i+1:]...)
		} else {
			b.entries[i] = e
			return
		}
	}
	b.entries = append(b.entries, e)
}

func hasTopLevelBad(v []ComponentValue) bool {
	for _, c := range v {
		switch c.Type {
		case SemicolonToken, BadStringToken, BadURLToken, RightParenToken, RightBracketToken, RightBraceToken:
			return true
		case DelimToken:
			if c.Value == "!" {
				return true
			}
		}
		if len(c.Children) > 0 && hasNestedBad(c.Children, 0) {
			return true
		}
	}
	return false
}

// hasNestedBad reports a <bad-string-token> or <bad-url-token> inside a
// block or function: <declaration-value> excludes them at any depth. (A
// nested bad-url serialized as "url(\)" re-parsed differently, so
// declaration blocks did not round-trip; lab fuzz finding.)
func hasNestedBad(v []ComponentValue, depth int) bool {
	if depth > 512 {
		return false
	}
	for _, c := range v {
		if c.Type == BadStringToken || c.Type == BadURLToken {
			return true
		}
		if len(c.Children) > 0 && hasNestedBad(c.Children, depth+1) {
			return true
		}
	}
	return false
}

// setDecl validates and stores a declaration; it reports success.
func (b *DeclarationBlock) setDecl(name string, value []ComponentValue, important, parsing bool) bool {
	value = trimWS(value)
	if isCustomPropertyName(name) {
		if hasTopLevelBad(value) {
			return false
		}
		b.put(dbEntry{name: name, value: serializeCustomValue(value), toks: value, important: important}, parsing)
		return true
	}
	d := lookupProp(name)
	if d == nil || len(value) == 0 || hasTopLevelBad(value) {
		return false
	}
	if compileOne(d.name, value, important, b.BaseURL) == nil {
		return false
	}
	if !d.isShorthand() {
		b.put(dbEntry{name: d.name, value: specifiedLonghandString(d, value, b.BaseURL), toks: value, important: important}, parsing)
		return true
	}
	if g := parseGlobal(value); g != gNone {
		for _, id := range d.longhands {
			b.put(dbEntry{name: propTable[id].name, value: SerializeValue(value), toks: value, important: important}, parsing)
		}
		return true
	}
	if containsVar(value) {
		for _, id := range d.longhands {
			b.put(dbEntry{name: propTable[id].name, important: important, pendingSH: d.name, pendingVal: value}, parsing)
		}
		return true
	}
	toks, ok := expandTokens(d, value, b.BaseURL)
	if !ok {
		return false
	}
	for _, id := range d.longhands {
		t := trimWS(toks[id])
		b.put(dbEntry{name: propTable[id].name, value: specifiedLonghandString(propTable[id], t, b.BaseURL), toks: t, important: important}, parsing)
	}
	return true
}

func canonicalName(name string) (string, *propDef) {
	if isCustomPropertyName(name) {
		return name, nil
	}
	d := lookupProp(name)
	if d == nil {
		return "", nil
	}
	return d.name, d
}

// GetPropertyValue returns the specified value of a property ("" if not
// set or, for shorthands, not representable).
func (b *DeclarationBlock) GetPropertyValue(name string) string {
	n, d := canonicalName(name)
	if n == "" {
		return ""
	}
	if d == nil || !d.isShorthand() {
		if i := b.find(n); i >= 0 {
			e := &b.entries[i]
			if e.pendingSH != "" {
				return ""
			}
			return e.value
		}
		return ""
	}
	v, _, ok := b.shorthandValue(d, nil)
	if !ok {
		return ""
	}
	return v
}

// shorthandValue serializes shorthand d from the block's longhands; when
// skip is non-nil, longhands marked in it are treated as absent.
func (b *DeclarationBlock) shorthandValue(d *propDef, skip map[string]bool) (string, bool, bool) {
	vals := make(map[string]string, len(d.longhands))
	important := false
	pending := ""
	var pendingVal []ComponentValue
	found := false // some longhand is present (absent ignored ones count as initial)
	for _, id := range d.longhands {
		ln := propTable[id].name
		i := b.find(ln)
		if i < 0 || (skip != nil && skip[ln]) {
			if propTable[id].ignored {
				vals[ln] = propTable[id].initial
				continue
			}
			return "", false, false
		}
		e := &b.entries[i]
		if !found {
			found = true
			important = e.important
			pending = e.pendingSH
			pendingVal = e.pendingVal
		} else {
			if e.important != important {
				return "", false, false
			}
			if e.pendingSH != pending {
				return "", false, false
			}
		}
		vals[ln] = e.value
	}
	if !found {
		return "", false, false
	}
	if pending != "" {
		if pending == d.name {
			return SerializeValue(pendingVal), important, true
		}
		return "", false, false
	}
	s := serializeShorthand(d.name, vals)
	return s, important, s != ""
}

// GetPropertyPriority returns "important" or "".
func (b *DeclarationBlock) GetPropertyPriority(name string) string {
	n, d := canonicalName(name)
	if n == "" {
		return ""
	}
	if d != nil && d.isShorthand() {
		for _, id := range d.longhands {
			i := b.find(propTable[id].name)
			if i < 0 || !b.entries[i].important {
				return ""
			}
		}
		return "important"
	}
	if i := b.find(n); i >= 0 && b.entries[i].important {
		return "important"
	}
	return ""
}

// SetProperty implements CSSStyleDeclaration.setProperty. An empty value
// removes the property; invalid values and priorities are ignored.
func (b *DeclarationBlock) SetProperty(name, value, priority string) {
	if value == "" {
		b.RemoveProperty(name)
		return
	}
	imp := false
	switch strings.ToLower(priority) {
	case "":
	case "important":
		imp = true
	default:
		return
	}
	if !isCustomPropertyName(name) {
		name = asciiLower(name)
	}
	if b.setDecl(name, ParseComponentValues(value), imp, false) {
		b.changed()
	}
}

// RemoveProperty removes a property (all longhands of a shorthand) and
// returns its previous value.
func (b *DeclarationBlock) RemoveProperty(name string) string {
	n, d := canonicalName(name)
	if n == "" {
		return ""
	}
	old := b.GetPropertyValue(name)
	removed := false
	del := func(ln string) {
		if i := b.find(ln); i >= 0 {
			b.entries = append(b.entries[:i], b.entries[i+1:]...)
			removed = true
		}
	}
	if d != nil && d.isShorthand() {
		for _, id := range d.longhands {
			del(propTable[id].name)
		}
	} else {
		del(n)
	}
	if removed {
		b.changed()
	}
	return old
}

// Length returns the number of longhand declarations.
func (b *DeclarationBlock) Length() int { return len(b.entries) }

// Item returns the i-th longhand property name ("" if out of range).
func (b *DeclarationBlock) Item(i int) string {
	if i < 0 || i >= len(b.entries) {
		return ""
	}
	return b.entries[i].name
}

// SetCssText replaces the whole block.
func (b *DeclarationBlock) SetCssText(s string) {
	b.parse(s)
	b.changed()
}

var (
	serializationShorthands   []*propDef
	serializationOnce         sync.Once
	serializationShorthandsOf map[string][]*propDef // read-only after serializationOnce
)

func shorthandsFor(longhand string) []*propDef {
	serializationOnce.Do(func() {
		var l []*propDef
		for _, d := range propTable[1:] {
			if !d.isShorthand() || d.name == "all" || strings.HasPrefix(d.name, "page-break-") ||
				strings.HasSuffix(d.name, "-block") || strings.HasSuffix(d.name, "-inline") ||
				strings.Contains(d.name, "-block-") || strings.Contains(d.name, "-inline-") ||
				d.name == "contain-intrinsic-size" || d.name == "marker" {
				continue
			}
			l = append(l, d)
		}
		sort.SliceStable(l, func(i, j int) bool { return len(l[i].longhands) > len(l[j].longhands) })
		serializationShorthands = l
		// longhand name -> shorthands containing it, in the order above
		m := make(map[string][]*propDef)
		for _, d := range l {
			for _, id := range d.longhands {
				name := propTable[id].name
				if k := len(m[name]); k > 0 && m[name][k-1] == d {
					continue
				}
				m[name] = append(m[name], d)
			}
		}
		serializationShorthandsOf = m
	})
	return serializationShorthandsOf[longhand]
}

// CssText serializes the block (CSSOM "serialize a CSS declaration block").
func (b *DeclarationBlock) CssText() string {
	ensureInit()
	var parts []string
	done := map[string]bool{}
	for _, e := range b.entries {
		if done[e.name] {
			continue
		}
		if !isCustomPropertyName(e.name) {
			used := false
			for _, sh := range shorthandsFor(e.name) {
				v, imp, ok := b.shorthandValue(sh, done)
				if !ok {
					continue
				}
				s := sh.name + ": " + v
				if imp {
					s += " !important"
				}
				parts = append(parts, s+";")
				for _, id := range sh.longhands {
					done[propTable[id].name] = true
				}
				used = true
				break
			}
			if used {
				continue
			}
			if e.pendingSH != "" {
				continue // cannot be serialized on its own
			}
		}
		name := e.name
		if isCustomPropertyName(name) {
			// "--\1" must not serialize its control character raw (lab
			// fuzz finding); plain names come out unchanged.
			name = SerializeIdent(name)
		}
		s := name + ": " + e.value
		if e.important {
			s += " !important"
		}
		parts = append(parts, s+";")
		done[e.name] = true
	}
	text := strings.Join(parts, " ")
	if b.Memo != nil {
		b.Memo.remember(text, b.Declarations(), b.BaseURL)
	}
	return text
}

// DeclMemo maps the cssText of recently serialized declaration blocks to
// their declarations, so that ParseDeclarationsMemo of that text (an
// element's style attribute written from element.style) yields the values
// as set, not their serialization: serialization is lossy for some values
// (colors in rgb() keep 8 bits, numbers 6 decimals), and browsers compute
// style from the parsed values.
//
// A memo belongs to one document: the writer (DeclarationBlock.Memo) and
// the reader (the document's style resolver) must share it, and nothing
// else may. A process-wide memo would let one origin's style writes change
// how another origin's identical style text parses. The stored
// declarations are compiled without a base URL, exactly as
// ParseDeclarations compiles them, so a hit never carries the writer's
// base URL either. Bounded; safe for concurrent use.
type DeclMemo struct {
	mu sync.Mutex
	m  map[string][]Declaration
}

// NewDeclMemo returns an empty memo.
func NewDeclMemo() *DeclMemo { return &DeclMemo{} }

const maxSerializedDecls = 256

func (m *DeclMemo) remember(text string, ds []Declaration, base string) {
	if m == nil || text == "" || len(text) > 1<<16 {
		return
	}
	cp := make([]Declaration, 0, len(ds))
	for i := range ds {
		d := ds[i]
		if base != "" {
			// compiled against the block's base URL: recompile base-free
			// so the memo answers exactly what ParseDeclarations would
			d = Declaration{Name: d.Name, Value: d.Value, Important: d.Important}
		}
		d.compile()
		if d.valid > 0 {
			cp = append(cp, d)
		}
	}
	m.mu.Lock()
	if m.m == nil || len(m.m) >= maxSerializedDecls {
		m.m = make(map[string][]Declaration)
	}
	m.m[text] = cp
	m.mu.Unlock()
}

func (m *DeclMemo) lookup(text string) ([]Declaration, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	ds, ok := m.m[text]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return append([]Declaration(nil), ds...), true
}

// Declarations returns the block as declarations for Engine.Compute.
func (b *DeclarationBlock) Declarations() []Declaration {
	if b.valid {
		return b.decls
	}
	b.decls = b.decls[:0]
	var seenPending map[string]bool
	for i := range b.entries {
		e := &b.entries[i]
		if e.pendingSH != "" {
			if seenPending == nil {
				seenPending = map[string]bool{}
			}
			key := e.pendingSH
			if e.important {
				key += "!"
			}
			if seenPending[key] {
				continue
			}
			seenPending[key] = true
			b.decls = append(b.decls, Declaration{Name: e.pendingSH, Value: e.pendingVal, Important: e.important})
			continue
		}
		b.decls = append(b.decls, b.compiledEntry(i))
	}
	for i := range b.decls {
		b.decls[i].compileBase(b.BaseURL) // pending-substitution entries
	}
	b.valid = true
	return b.decls
}

// compiledEntry returns entry i as a compiled Declaration, compiling it at
// most once per value and base URL.
func (b *DeclarationBlock) compiledEntry(i int) Declaration {
	e := &b.entries[i]
	if !e.cok || e.cbase != b.BaseURL {
		e.cdec = Declaration{Name: e.name, Value: e.toks, Important: e.important}
		e.cdec.compileBase(b.BaseURL)
		e.cbase, e.cok = b.BaseURL, true
	}
	return e.cdec
}
