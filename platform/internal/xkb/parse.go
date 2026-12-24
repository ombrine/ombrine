package xkb

import (
	"errors"
	"strings"

	"browser/platform/internal/keysym"
)

// Limits protecting against hostile keymaps.
const (
	MaxKeymapBytes = 8 << 20
	maxDepth       = 32
	maxKeycode     = 0xffff
	maxKeys        = 4096
	maxGroups      = 4
	maxLevels      = 64
	maxTypes       = 256
	maxEntries     = 64
	maxVmods       = 24 // 8 real + 24 virtual = 32 modifiers (xkbcommon's limit)
	maxInterps     = 1024
	maxAnyInterps  = 32
	maxModmapSyms  = 4096
)

var (
	errTooLarge = errors.New("xkb: keymap too large")
	errDepth    = errors.New("xkb: nesting too deep")
	errEOF      = errors.New("xkb: unexpected end of keymap")
	errNoKeys   = errors.New("xkb: keymap defines no keys")
)

// modset is a modifier expression before virtual modifiers are resolved.
type modset struct {
	real uint8
	vm   uint32 // bit i = virtual modifier i
	all  bool
}

func (m modset) empty() bool { return m.real == 0 && m.vm == 0 && !m.all }

type rawEntry struct {
	mods     modset
	level    int
	preserve modset
}

type rawType struct {
	mods    modset
	entries []rawEntry
}

type rawGroup struct {
	typ  string // explicit type name ("" = default heuristics)
	syms []uint32
	set  bool // symbols given
}

type rawKey struct {
	groups      [maxGroups]rawGroup
	defaultType string
	repeat      int8 // -1 no, 0 default, 1 yes
	vmods       modset
}

// Interpretation predicates.
const (
	predAnyOfOrNone = iota
	predAnyOf
	predNoneOf
	predAllOf
	predExactly
)

type interp struct {
	sym    uint32
	any    bool
	pred   int
	mods   modset
	vmod   int // -1 if none
	level1 bool
}

// builder accumulates the parsed sections.
type builder struct {
	keycodes  map[string]uint32
	aliases   map[string]string
	vmods     []string
	vmodIdx   map[string]int
	vmodExpl  map[int]uint8
	types     map[string]*rawType
	builtin   map[string]*rawType
	interps   []interp
	keys      map[string]*rawKey
	keyOrder  []string
	modmap    map[string]uint8
	modmapSym []struct {
		sym  uint32
		mods uint8
	}
}

func newBuilder() *builder {
	return &builder{
		keycodes: map[string]uint32{},
		aliases:  map[string]string{},
		vmodIdx:  map[string]int{},
		vmodExpl: map[int]uint8{},
		types:    map[string]*rawType{},
		builtin:  map[string]*rawType{},
		keys:     map[string]*rawKey{},
		modmap:   map[string]uint8{},
	}
}

func (b *builder) declareVmod(name string) int {
	key := strings.ToLower(name)
	if i, ok := b.vmodIdx[key]; ok {
		return i
	}
	if len(b.vmods) >= maxVmods || realModBit(name) >= 0 {
		return -1
	}
	b.vmodIdx[key] = len(b.vmods)
	b.vmods = append(b.vmods, name)
	return len(b.vmods) - 1
}

var realModNames = [8]string{"shift", "lock", "control", "mod1", "mod2", "mod3", "mod4", "mod5"}

// realModBit returns the bit index of a real modifier name, or -1.
func realModBit(name string) int {
	n := strings.ToLower(name)
	if n == "ctrl" {
		return 2
	}
	for i, r := range realModNames {
		if n == r {
			return i
		}
	}
	return -1
}

type parser struct {
	lx      *lexer
	b       *builder
	builtin bool // type definitions go to b.builtin
}

func (p *parser) next() token { return p.lx.next() }
func (p *parser) peek() token { return p.lx.peek() }

// accept consumes the punctuation c if it is next.
func (p *parser) accept(c byte) bool {
	if p.peek().is(c) {
		p.next()
		return true
	}
	return false
}

func opener(t token) bool { return t.kind == tPunct && (t.c == '{' || t.c == '[' || t.c == '(') }
func closer(t token) bool { return t.kind == tPunct && (t.c == '}' || t.c == ']' || t.c == ')') }

// skipUntil consumes tokens until one of the stop bytes appears at nesting
// level zero. A ';' stop is consumed, the others are left in place. An
// unmatched closer at level zero always stops (unconsumed).
func (p *parser) skipUntil(stops string) error {
	depth := 0
	for {
		t := p.peek()
		switch {
		case t.kind == tEOF:
			return errEOF
		case depth == 0 && t.kind == tPunct && strings.IndexByte(stops, t.c) >= 0:
			if t.c == ';' {
				p.next()
			}
			return nil
		case opener(t):
			depth++
			if depth > maxDepth {
				return errDepth
			}
		case closer(t):
			if depth == 0 {
				return nil
			}
			depth--
		}
		p.next()
	}
}

// skipStmt skips to the end of the current statement.
func (p *parser) skipStmt() error { return p.skipUntil(";") }

// skipItem skips to the next ',' (left in place) or closer.
func (p *parser) skipItem() error { return p.skipUntil(",") }

var sectionKinds = map[string]string{
	"xkb_keycodes":          "keycodes",
	"xkb_types":             "types",
	"xkb_compatibility":     "compat",
	"xkb_compat":            "compat",
	"xkb_compatibility_map": "compat",
	"xkb_compat_map":        "compat",
	"xkb_symbols":           "symbols",
	"xkb_geometry":          "geometry",
}

var flagWords = map[string]bool{
	"default": true, "partial": true, "hidden": true, "alphanumeric_keys": true,
	"modifier_keys": true, "keypad_keys": true, "function_keys": true,
	"alternate_group": true,
}

// parseBlock parses a sequence of sections (the top level or the body of
// xkb_keymap) until EOF or, inside a block, the closing brace.
func (p *parser) parseBlock(depth int, inner bool) error {
	if depth > maxDepth {
		return errDepth
	}
	for {
		t := p.next()
		switch t.kind {
		case tEOF:
			if inner {
				return errEOF
			}
			return nil
		case tPunct:
			if t.c == '}' && inner {
				p.accept(';')
				return nil
			}
			if t.c == ';' {
				continue
			}
			if opener(t) {
				// Stray block: skip it balanced.
				if err := p.skipBalancedRest(); err != nil {
					return err
				}
				continue
			}
			continue
		case tIdent:
			lw := strings.ToLower(t.s)
			if flagWords[lw] {
				continue
			}
			if lw == "xkb_keymap" || lw == "xkb_semantics" || lw == "xkb_layout" {
				if p.peek().kind == tString {
					p.next()
				}
				if !p.accept('{') {
					if err := p.skipStmt(); err != nil {
						return err
					}
					continue
				}
				if err := p.parseBlock(depth+1, true); err != nil {
					return err
				}
				continue
			}
			if kind, ok := sectionKinds[lw]; ok {
				if err := p.parseSection(kind); err != nil {
					return err
				}
				continue
			}
			if err := p.skipStmt(); err != nil {
				return err
			}
		default:
			if err := p.skipStmt(); err != nil {
				return err
			}
		}
	}
}

// skipBalancedRest skips the rest of a block whose opener was consumed.
func (p *parser) skipBalancedRest() error {
	depth := 1
	for depth > 0 {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case opener(t):
			depth++
			if depth > maxDepth {
				return errDepth
			}
		case closer(t):
			depth--
		}
	}
	return nil
}

func (p *parser) parseSection(kind string) error {
	if p.peek().kind == tString {
		p.next()
	}
	if !p.accept('{') {
		return p.skipStmt()
	}
	if kind == "geometry" {
		if err := p.skipBalancedRest(); err != nil {
			return err
		}
		p.accept(';')
		return nil
	}
	for {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is('}'):
			p.accept(';')
			return nil
		case t.is(';'):
			continue
		case t.kind == tKeyname && kind == "keycodes":
			if err := p.parseKeycode(t.s); err != nil {
				return err
			}
		case t.kind == tIdent:
			if err := p.parseStmt(kind, t); err != nil {
				return err
			}
		case opener(t):
			if err := p.skipBalancedRest(); err != nil {
				return err
			}
		case closer(t):
			// Unbalanced closer inside a section: ignore.
		default:
			if err := p.skipStmt(); err != nil {
				return err
			}
		}
	}
}

func (p *parser) parseStmt(kind string, t token) error {
	var lw string
	for {
		lw = strings.ToLower(t.s)
		switch lw {
		case "include", "augment", "override", "replace", "alternate":
			// Merge-mode prefix or include "file" (no ';' needed).
			// Consume consecutive merge-mode keywords iteratively to avoid
			// unbounded recursion on hostile keymaps.
			nt := p.peek()
			if nt.kind == tString {
				p.next()
				return nil
			}
			if nt.kind == tIdent {
				p.next()
				t = nt
				continue
			}
			return p.skipStmt()
		case "virtual_modifiers":
			return p.parseVmodDecl()
		}
		break
	}
	switch kind {
	case "keycodes":
		if lw == "alias" {
			return p.parseAlias()
		}
	case "types":
		if lw == "type" {
			return p.parseType()
		}
	case "compat":
		if lw == "interpret" {
			return p.parseInterp()
		}
	case "symbols":
		switch lw {
		case "key":
			return p.parseKey()
		case "modifier_map", "modmap", "mod_map":
			return p.parseModmap()
		}
	}
	return p.skipStmt()
}

func (p *parser) parseKeycode(name string) error {
	if !p.accept('=') {
		return p.skipStmt()
	}
	t := p.next()
	if t.kind == tNum {
		if v, ok := parseNum(t.s); ok && v <= maxKeycode {
			if _, dup := p.b.keycodes[name]; dup || len(p.b.keycodes) < maxKeys {
				p.b.keycodes[name] = uint32(v)
			}
		}
	}
	return p.skipStmt()
}

func (p *parser) parseAlias() error {
	a := p.next()
	if a.kind != tKeyname || !p.accept('=') {
		return p.skipStmt()
	}
	r := p.next()
	if r.kind == tKeyname && len(p.b.aliases) < maxKeys {
		p.b.aliases[a.s] = r.s
	}
	return p.skipStmt()
}

func (p *parser) parseVmodDecl() error {
	for {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is(';'):
			return nil
		case t.is('}'):
			// Missing ';': put nothing back; the section loop has lost
			// its closer, so report a syntax error.
			return errors.New("xkb: bad virtual_modifiers statement")
		case t.kind == tIdent:
			idx := p.b.declareVmod(t.s)
			if p.accept('=') {
				ms := p.parseModExpr()
				if idx >= 0 {
					p.b.vmodExpl[idx] = ms.real
				}
			}
		case t.is(','):
		default:
			return p.skipStmt()
		}
	}
}

// parseModExpr parses NAME ('+' NAME)* where names are real or virtual
// modifiers, "none" or "all"; numbers are real-modifier masks.
func (p *parser) parseModExpr() modset {
	var ms modset
	for i := 0; i < 64; i++ {
		t := p.peek()
		switch t.kind {
		case tIdent:
			p.next()
			n := strings.ToLower(t.s)
			switch {
			case n == "none":
			case n == "all" || n == "any":
				ms.all = true
			case realModBit(n) >= 0:
				ms.real |= 1 << realModBit(n)
			default:
				if idx, ok := p.b.vmodIdx[n]; ok {
					ms.vm |= 1 << idx
				}
			}
		case tNum:
			p.next()
			if v, ok := parseNum(t.s); ok {
				ms.real |= uint8(v)
			}
		default:
			return ms
		}
		if !p.accept('+') && !p.accept('|') {
			return ms
		}
	}
	return ms
}

func parseLevel(t token) int {
	s := t.s
	if t.kind == tIdent {
		ls := strings.ToLower(s)
		if !strings.HasPrefix(ls, "level") {
			return -1
		}
		s = s[5:]
	} else if t.kind != tNum {
		return -1
	}
	v, ok := parseNum(s)
	if !ok || v < 1 || v > maxLevels {
		return -1
	}
	return int(v) - 1
}

func (p *parser) parseType() error {
	nt := p.next()
	if nt.kind != tString || !p.accept('{') {
		return p.skipStmt()
	}
	rt := &rawType{}
	for {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is('}'):
			p.accept(';')
			m := p.b.types
			if p.builtin {
				m = p.b.builtin
			}
			if _, dup := m[nt.s]; dup || len(m) < maxTypes {
				m[nt.s] = rt
			}
			return nil
		case t.kind == tIdent:
			switch strings.ToLower(t.s) {
			case "modifiers":
				if p.accept('=') {
					rt.mods = p.parseModExpr()
				}
			case "map":
				if p.accept('[') {
					ms := p.parseModExpr()
					if p.accept(']') && p.accept('=') {
						if lv := parseLevel(p.next()); lv >= 0 {
							setEntry(rt, ms, func(e *rawEntry) { e.level = lv })
						}
					}
				}
			case "preserve":
				if p.accept('[') {
					ms := p.parseModExpr()
					if p.accept(']') && p.accept('=') {
						pr := p.parseModExpr()
						setEntry(rt, ms, func(e *rawEntry) { e.preserve = pr })
					}
				}
			}
			if err := p.skipStmt(); err != nil {
				return err
			}
		case opener(t):
			if err := p.skipBalancedRest(); err != nil {
				return err
			}
		case t.is(';'):
		default:
			if err := p.skipStmt(); err != nil {
				return err
			}
		}
	}
}

// setEntry updates the map entry for ms, creating it (level 0) if new.
func setEntry(rt *rawType, ms modset, f func(*rawEntry)) {
	for i := range rt.entries {
		if rt.entries[i].mods == ms {
			f(&rt.entries[i])
			return
		}
	}
	if len(rt.entries) >= maxEntries {
		return
	}
	rt.entries = append(rt.entries, rawEntry{mods: ms})
	f(&rt.entries[len(rt.entries)-1])
}

// symFromToken resolves a keysym token: a name, a single digit (the digit
// keysym) or a numeric keysym value.
func symFromToken(t token) (uint32, bool) {
	switch t.kind {
	case tIdent:
		switch strings.ToLower(t.s) {
		case "nosymbol", "none":
			return 0, true
		}
		ks, ok := keysym.FromName(t.s)
		return ks, ok
	case tNum:
		if len(t.s) == 1 {
			return uint32(t.s[0]), true
		}
		v, ok := parseNum(t.s)
		if !ok || v > 0x1fffffff {
			return 0, false
		}
		return uint32(v), true
	}
	return 0, false
}

var predNames = map[string]int{
	"anyofornone": predAnyOfOrNone, "anyof": predAnyOf, "noneof": predNoneOf,
	"allof": predAllOf, "exactly": predExactly,
}

func (p *parser) parseInterp() error {
	if p.peek().is('.') {
		return p.skipStmt() // interpret.field = value;
	}
	in := interp{vmod: -1, pred: predAnyOfOrNone, mods: modset{all: true}}
	st := p.next()
	if st.kind == tIdent && strings.ToLower(st.s) == "any" {
		in.any = true
	} else if ks, ok := symFromToken(st); ok {
		in.sym = ks
	} else {
		return p.skipStmt()
	}
	if p.accept('+') {
		t := p.peek()
		if pr, ok := predNames[strings.ToLower(t.s)]; ok && t.kind == tIdent {
			p.next()
			in.pred = pr
			if p.accept('(') {
				in.mods = p.parseModExpr()
				p.accept(')')
			}
		} else {
			in.pred = predExactly
			in.mods = p.parseModExpr()
		}
	}
	if !p.accept('{') {
		return p.skipStmt()
	}
	for {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is('}'):
			p.accept(';')
			if len(p.b.interps) < maxInterps {
				p.b.interps = append(p.b.interps, in)
			}
			return nil
		case t.kind == tIdent:
			switch strings.ToLower(t.s) {
			case "virtualmodifier", "virtualmod":
				if p.accept('=') {
					if v := p.next(); v.kind == tIdent {
						if idx, ok := p.b.vmodIdx[strings.ToLower(v.s)]; ok {
							in.vmod = idx
						}
					}
				}
			case "usemodmapmods", "usemodmap":
				if p.accept('=') {
					if v := p.next(); v.kind == tIdent {
						lv := strings.ToLower(v.s)
						in.level1 = lv == "level1" || lv == "levelone"
					}
				}
			}
			if err := p.skipStmt(); err != nil {
				return err
			}
		case opener(t):
			if err := p.skipBalancedRest(); err != nil {
				return err
			}
		case t.is(';'):
		default:
			if err := p.skipStmt(); err != nil {
				return err
			}
		}
	}
}

// parseGroupIndex parses "[GroupN]" / "[N]" after a field name; it
// returns -1 if absent or invalid.
func (p *parser) parseGroupIndex() (int, bool) {
	if !p.accept('[') {
		return -1, false
	}
	t := p.next()
	idx := -1
	s := t.s
	if t.kind == tIdent && strings.HasPrefix(strings.ToLower(s), "group") {
		s = s[5:]
	}
	if t.kind == tIdent || t.kind == tNum {
		if v, ok := parseNum(s); ok && v >= 1 && v <= 8 {
			idx = int(v) - 1
		}
	}
	if !p.accept(']') {
		return -1, true
	}
	return idx, true
}

// parseSymList parses "[ sym, {sym, sym}, ... ]" (the '[' is next).
func (p *parser) parseSymList() ([]uint32, error) {
	if !p.accept('[') {
		return nil, p.skipItem()
	}
	var syms []uint32
	for {
		if pt := p.peek(); closer(pt) && !pt.is(']') {
			return syms, nil // malformed: leave the closer to the caller
		}
		t := p.next()
		switch {
		case t.kind == tEOF:
			return nil, errEOF
		case t.is(']'):
			return syms, nil
		case t.is(','):
		case t.is('{'):
			// Multiple keysyms per level: keep the first.
			var first uint32
			got := false
			for {
				if pt := p.peek(); closer(pt) && !pt.is('}') {
					return syms, nil
				}
				u := p.next()
				if u.kind == tEOF {
					return nil, errEOF
				}
				if u.is('}') {
					break
				}
				if opener(u) {
					if err := p.skipBalancedRest(); err != nil {
						return nil, err
					}
					continue
				}
				if ks, ok := symFromToken(u); ok && !got {
					first, got = ks, true
				}
			}
			if len(syms) < maxLevels {
				syms = append(syms, first)
			}
		case t.kind == tIdent || t.kind == tNum:
			ks, _ := symFromToken(t)
			if len(syms) < maxLevels {
				syms = append(syms, ks)
			}
		case opener(t):
			if err := p.skipBalancedRest(); err != nil {
				return nil, err
			}
		}
	}
}

func parseBool(s string) int8 {
	switch strings.ToLower(s) {
	case "yes", "true", "on":
		return 1
	case "no", "false", "off":
		return -1
	}
	return 0
}

func (p *parser) parseKey() error {
	nt := p.next()
	if nt.kind != tKeyname || !p.accept('{') {
		return p.skipStmt()
	}
	k, exists := p.b.keys[nt.s]
	if !exists {
		k = &rawKey{}
	}
	implicit := 0
	for {
		t := p.peek()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is('}'):
			p.next()
			p.accept(';')
			if !exists && len(p.b.keys) < maxKeys {
				p.b.keys[nt.s] = k
				p.b.keyOrder = append(p.b.keyOrder, nt.s)
			}
			return nil
		case t.is(','):
			p.next()
			continue
		case t.is('['):
			syms, err := p.parseSymList()
			if err != nil {
				return err
			}
			if implicit < maxGroups {
				k.groups[implicit].syms = syms
				k.groups[implicit].set = true
			}
			implicit++
			continue
		case t.kind == tIdent:
			p.next()
			switch strings.ToLower(t.s) {
			case "type":
				g, _ := p.parseGroupIndex()
				if p.accept('=') {
					if v := p.peek(); v.kind == tString {
						p.next()
						if g < 0 {
							k.defaultType = v.s
						} else if g < maxGroups {
							k.groups[g].typ = v.s
						}
					}
				}
			case "symbols":
				g, _ := p.parseGroupIndex()
				if p.accept('=') && p.peek().is('[') {
					syms, err := p.parseSymList()
					if err != nil {
						return err
					}
					if g < 0 {
						g = implicit
						implicit++
					}
					if g < maxGroups {
						k.groups[g].syms = syms
						k.groups[g].set = true
					}
				}
			case "repeat", "repeats":
				if p.accept('=') {
					if v := p.peek(); v.kind == tIdent {
						p.next()
						k.repeat = parseBool(v.s)
					}
				}
			case "virtualmods", "vmods":
				if p.accept('=') {
					k.vmods = p.parseModExpr()
				}
			}
		default:
			p.next()
			if opener(t) {
				if err := p.skipBalancedRest(); err != nil {
					return err
				}
				continue
			}
		}
		// Skip whatever remains of the item (actions = [...], etc.).
		if err := p.skipItem(); err != nil {
			return err
		}
		if nt := p.peek(); closer(nt) && !nt.is('}') {
			p.next() // stray ']' or ')'
		}
	}
}

func (p *parser) parseModmap() error {
	mt := p.next()
	bit := -1
	if mt.kind == tIdent {
		bit = realModBit(mt.s)
	}
	if !p.accept('{') {
		return p.skipStmt()
	}
	for {
		t := p.next()
		switch {
		case t.kind == tEOF:
			return errEOF
		case t.is('}'):
			p.accept(';')
			return nil
		case t.kind == tKeyname:
			if bit >= 0 && (len(p.b.modmap) < maxKeys || p.b.modmap[t.s] != 0) {
				p.b.modmap[t.s] |= 1 << bit
			}
		case t.kind == tIdent || t.kind == tNum:
			if ks, ok := symFromToken(t); ok && ks != 0 && bit >= 0 && len(p.b.modmapSym) < maxModmapSyms {
				p.b.modmapSym = append(p.b.modmapSym, struct {
					sym  uint32
					mods uint8
				}{ks, 1 << bit})
			}
		case opener(t):
			if err := p.skipBalancedRest(); err != nil {
				return err
			}
		}
	}
}
