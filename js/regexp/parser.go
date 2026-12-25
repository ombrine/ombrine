package regexp

import (
	"sort"
	"strings"
)

// maxNesting bounds group/class nesting depth (and thus recursion in the
// parser, analyzer and compiler).
const maxNesting = 500

// maxQuant is used to saturate huge quantifier bounds.
const maxQuant = 1<<31 - 1

type parseError struct{ msg string }

// maxCaptures bounds the number of capturing groups, and maxSameName the
// number of groups that may share one name (in different alternatives).
// Both keep the parser's bookkeeping, and every match result, bounded.
const (
	maxCaptures = 1<<16 - 1
	maxSameName = 1024
)

// pathNode records that parsing is inside alternative alt of disjunction
// disj; parent is the enclosing step. The steps from the root to a group
// say which alternatives must be taken to reach it. The list is shared and
// immutable: a group keeps a pointer, not a copy of its path (a copy per
// group made a 2 MB pattern of groups nested 250 deep allocate gigabytes).
type pathNode struct {
	disj, alt, depth int
	parent           *pathNode
}

type classVal struct {
	set  charSet
	strs map[string][]rune // multi-char (or empty) strings, keyed by strKey
}

func strKey(s []rune) string {
	b := make([]byte, 0, len(s)*3)
	for _, c := range s {
		b = append(b, byte(c>>16), byte(c>>8), byte(c))
	}
	return string(b)
}

type parser struct {
	src       []uint16
	pos       int
	u, v      bool // u: either unicode mode; v: unicodeSets
	n         bool // NamedCaptureGroups grammar parameter
	ic, ml    bool
	dotAll    bool
	ncap      int
	totalCaps int
	names     []string          // names[i] for group i (index 0 unused)
	byName    map[string][]int  // group indices per name
	paths     map[int]*pathNode // path of each named group
	path      *pathNode         // current position; tracked only if the pattern has named groups
	trackPath bool
	disjCount int
	namedRefs []*node
	depth     int
	strWork   int // class-string work so far (chargeStrs)
}

// maxClassStrings bounds the work one pattern may spend on the strings of
// v-mode classes (properties of strings such as \p{RGI_Emoji}, \q{...},
// set operations on them): every string materialized, copied or turned
// into a node costs its length plus one. Repeating \p{RGI_Emoji} (about
// 3,700 strings) in a pattern otherwise allocated megabytes per
// occurrence before the program-size check could stop it.
const maxClassStrings = 1 << 17

func (p *parser) chargeStrs(n int) {
	p.strWork += n
	if p.strWork > maxClassStrings {
		p.fail("Regular expression too large")
	}
}

func (p *parser) fail(msg string) { panic(&parseError{msg}) }

func (p *parser) eof() bool { return p.pos >= len(p.src) }

// cur returns the current code unit, or -1 at end.
func (p *parser) cur() rune {
	if p.pos >= len(p.src) {
		return -1
	}
	return rune(p.src[p.pos])
}

func (p *parser) at(k int) rune {
	if p.pos+k >= len(p.src) || p.pos+k < 0 {
		return -1
	}
	return rune(p.src[p.pos+k])
}

func (p *parser) lookingAt(s string) bool {
	if p.pos+len(s) > len(p.src) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if rune(p.src[p.pos+i]) != rune(s[i]) {
			return false
		}
	}
	return true
}

// nextChar consumes one pattern character: a code point in unicode mode,
// a code unit otherwise.
func (p *parser) nextChar() rune {
	c := rune(p.src[p.pos])
	p.pos++
	if p.u && isHigh(c) && p.pos < len(p.src) && isLow(rune(p.src[p.pos])) {
		c = combine(c, rune(p.src[p.pos]))
		p.pos++
	}
	return c
}

func (p *parser) enter() {
	p.depth++
	if p.depth > maxNesting {
		p.fail("Regular expression too large")
	}
}

func (p *parser) leave() { p.depth-- }

// prescan counts capturing groups and detects group names.
func prescan(src []uint16, v bool) (caps int, named bool) {
	inClass := 0
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '[':
			if v {
				inClass++
			} else {
				inClass = 1
			}
		case ']':
			if inClass > 0 {
				inClass--
			}
		case '(':
			if inClass > 0 {
				continue
			}
			if i+1 < len(src) && src[i+1] == '?' {
				if i+3 < len(src) && src[i+2] == '<' && src[i+3] != '=' && src[i+3] != '!' {
					caps++
					named = true
				}
			} else {
				caps++
			}
		}
	}
	return
}

type parseResult struct {
	root  *node
	ncap  int
	names []string
}

func parse(src []uint16, f Flags) (res *parseResult, err error) {
	p := &parser{src: src, u: f.Unicode || f.UnicodeSets, v: f.UnicodeSets,
		ic: f.IgnoreCase, ml: f.Multiline, dotAll: f.DotAll}
	caps, named := prescan(src, p.v)
	if caps > maxCaptures {
		return nil, &SyntaxError{Message: "Too many capturing groups"}
	}
	p.totalCaps = caps
	p.n = p.u || named
	p.names = []string{""}
	p.trackPath = named
	p.byName = map[string][]int{}
	p.paths = map[int]*pathNode{}
	defer func() {
		if r := recover(); r != nil {
			if pe, ok := r.(*parseError); ok {
				res = nil
				err = &SyntaxError{Message: pe.msg}
				return
			}
			panic(r)
		}
	}()
	root := p.parseDisjunction()
	if !p.eof() {
		if p.cur() == ')' {
			p.fail("Unmatched ')'")
		}
		p.fail("Unexpected character")
	}
	for _, r := range p.namedRefs {
		// all references to a name share one (read-only) list
		r.refs = p.byName[r.name]
		if len(r.refs) == 0 {
			p.fail("Invalid named capture referenced")
		}
	}
	return &parseResult{root: root, ncap: p.ncap, names: p.names}, nil
}

func (p *parser) parseDisjunction() *node {
	disj := p.disjCount
	p.disjCount++
	var alts []*node
	outer := p.path
	for alt := 0; ; alt++ {
		if p.trackPath {
			step := &pathNode{disj: disj, alt: alt, parent: outer}
			if outer != nil {
				step.depth = outer.depth + 1
			}
			p.path = step
		}
		alts = append(alts, p.parseAlternative())
		p.path = outer
		if p.cur() != '|' {
			break
		}
		p.pos++
	}
	if len(alts) == 1 {
		return alts[0]
	}
	return &node{kind: nAlt, kids: alts}
}

func (p *parser) parseAlternative() *node {
	var terms []*node
	for !p.eof() && p.cur() != '|' && p.cur() != ')' {
		t := p.parseTerm()
		if t.kind == nEmpty {
			continue
		}
		if t.kind == nSeq {
			terms = append(terms, t.kids...)
		} else {
			terms = append(terms, t)
		}
	}
	switch len(terms) {
	case 0:
		return &node{kind: nEmpty}
	case 1:
		return terms[0]
	}
	return &node{kind: nSeq, kids: terms}
}

// quantifierAhead reports whether a quantifier starts at the current
// position (for '{', only a syntactically valid braced quantifier).
func (p *parser) quantifierAhead() bool {
	switch p.cur() {
	case '*', '+', '?':
		return true
	case '{':
		save := p.pos
		_, _, ok := p.parseBraces()
		p.pos = save
		return ok
	}
	return false
}

// parseBraces parses {n}, {n,} or {n,m} at the current position. On
// failure the position is unspecified.
func (p *parser) parseBraces() (min, max int, ok bool) {
	p.pos++ // '{'
	digits := func() (int, bool) {
		start := p.pos
		v := 0
		for c := p.cur(); c >= '0' && c <= '9'; c = p.cur() {
			if v < maxQuant {
				v = v*10 + int(c-'0')
				if v > maxQuant {
					v = maxQuant
				}
			}
			p.pos++
		}
		return v, p.pos > start
	}
	min, ok = digits()
	if !ok {
		return
	}
	max = min
	if p.cur() == ',' {
		p.pos++
		if p.cur() == '}' {
			max = -1
		} else {
			max, ok = digits()
			if !ok {
				return
			}
		}
	}
	if p.cur() != '}' {
		return 0, 0, false
	}
	p.pos++
	return min, max, true
}

func (p *parser) parseTerm() *node {
	c := p.cur()
	switch c {
	case '^', '$':
		p.pos++
		k := aBegin
		if c == '$' {
			k = aEnd
		}
		n := &node{kind: nAssert, akind: k, ml: p.ml}
		p.noQuantifier()
		return n
	case '\\':
		if a := p.at(1); a == 'b' || a == 'B' {
			p.pos += 2
			k := aWordB
			if a == 'B' {
				k = aNotWordB
			}
			n := &node{kind: nAssert, akind: k, ic: p.ic}
			p.noQuantifier()
			return n
		}
	case '(':
		if p.lookingAt("(?=") || p.lookingAt("(?!") || p.lookingAt("(?<=") || p.lookingAt("(?<!") {
			behind := p.at(2) == '<'
			neg := (behind && p.at(3) == '!') || (!behind && p.at(2) == '!')
			if behind {
				p.pos += 4
			} else {
				p.pos += 3
			}
			capBefore := p.ncap
			p.enter()
			body := p.parseDisjunction()
			p.leave()
			if p.cur() != ')' {
				p.fail("Unterminated group")
			}
			p.pos++
			n := &node{kind: nLook, behind: behind, neg: neg, kids: []*node{body}}
			if behind || p.u {
				if p.quantifierAhead() {
					p.fail("Invalid quantifier")
				}
				return n
			}
			// Annex B: QuantifiableAssertion.
			return p.parseQuantifier(n, capBefore)
		}
	}
	capBefore := p.ncap
	atom := p.parseAtom()
	return p.parseQuantifier(atom, capBefore)
}

func (p *parser) noQuantifier() {
	if p.quantifierAhead() {
		p.fail("Nothing to repeat")
	}
}

func (p *parser) parseQuantifier(atom *node, capBefore int) *node {
	var min, max int
	switch p.cur() {
	case '*':
		p.pos++
		min, max = 0, -1
	case '+':
		p.pos++
		min, max = 1, -1
	case '?':
		p.pos++
		min, max = 0, 1
	case '{':
		save := p.pos
		var ok bool
		min, max, ok = p.parseBraces()
		if !ok {
			if p.u {
				p.fail("Incomplete quantifier")
			}
			p.pos = save
			return atom
		}
		if max >= 0 && min > max {
			p.fail("numbers out of order in {} quantifier")
		}
	default:
		return atom
	}
	greedy := true
	if p.cur() == '?' {
		p.pos++
		greedy = false
	}
	return &node{kind: nRepeat, min: min, max: max, greedy: greedy, kids: []*node{atom},
		capLo: capBefore + 1, capHi: p.ncap + 1}
}

func (p *parser) charNode(c rune) *node { return &node{kind: nChar, c: c, ic: p.ic} }

func (p *parser) parseAtom() *node {
	c := p.cur()
	switch c {
	case '.':
		p.pos++
		return &node{kind: nDot, dotAll: p.dotAll}
	case '(':
		return p.parseGroup()
	case '[':
		if p.v {
			val, _ := p.parseNestedClassV()
			return p.classNodeFromVal(val)
		}
		return p.parseClass()
	case '*', '+', '?':
		p.fail("Nothing to repeat")
	case '{':
		if p.quantifierAhead() {
			p.fail("Nothing to repeat")
		}
		if p.u {
			p.fail("Lone quantifier brackets")
		}
		p.pos++
		return p.charNode('{')
	case '}', ']':
		if p.u {
			p.fail("Lone quantifier brackets")
		}
		p.pos++
		return p.charNode(c)
	case '\\':
		return p.parseAtomEscape()
	}
	return p.charNode(p.nextChar())
}

func (p *parser) parseGroup() *node {
	p.pos++ // '('
	saveIC, saveML, saveDA := p.ic, p.ml, p.dotAll
	idx := 0
	name := ""
	if p.cur() == '?' {
		switch p.at(1) {
		case ':':
			p.pos += 2
		case '<':
			p.pos += 2
			name = p.parseGroupName()
			p.ncap++
			idx = p.ncap
			same := p.byName[name]
			if len(same) >= maxSameName {
				p.fail("Duplicate capture group name")
			}
			for _, i := range same {
				if mightBothParticipate(p.paths[i], p.path) {
					p.fail("Duplicate capture group name")
				}
			}
			p.byName[name] = append(same, idx)
			p.paths[idx] = p.path
		default:
			p.pos++
			p.parseModifiers()
		}
	} else {
		p.ncap++
		idx = p.ncap
	}
	if idx > 0 {
		p.names = append(p.names, name)
	}
	p.enter()
	body := p.parseDisjunction()
	p.leave()
	p.ic, p.ml, p.dotAll = saveIC, saveML, saveDA
	if p.cur() != ')' {
		p.fail("Unterminated group")
	}
	p.pos++
	if idx == 0 {
		return body
	}
	return &node{kind: nGroup, idx: idx, name: name, kids: []*node{body}}
}

// parseModifiers parses (?ims-ims: after the '?'.
func (p *parser) parseModifiers() {
	seen := map[rune]bool{}
	read := func() string {
		var s []rune
		for {
			c := p.cur()
			if c != 'i' && c != 'm' && c != 's' {
				break
			}
			if seen[c] {
				p.fail("Repeated flag in modifiers")
			}
			seen[c] = true
			s = append(s, c)
			p.pos++
		}
		return string(s)
	}
	add := read()
	remove := ""
	dash := false
	if p.cur() == '-' {
		dash = true
		p.pos++
		remove = read()
	}
	if p.cur() != ':' {
		p.fail("Invalid group")
	}
	if dash && add == "" && remove == "" {
		p.fail("Invalid group")
	}
	p.pos++
	for _, c := range add {
		p.setMod(c, true)
	}
	for _, c := range remove {
		p.setMod(c, false)
	}
}

func (p *parser) setMod(c rune, on bool) {
	switch c {
	case 'i':
		p.ic = on
	case 'm':
		p.ml = on
	case 's':
		p.dotAll = on
	}
}

// mightBothParticipate reports whether two groups, given the paths to
// them, can both take part in one match: they cannot only if, at the first
// step where the paths differ, they are in different alternatives of the
// same disjunction.
func mightBothParticipate(a, b *pathNode) bool {
	for a != nil && b != nil && a.depth > b.depth {
		a = a.parent
	}
	for a != nil && b != nil && b.depth > a.depth {
		b = b.parent
	}
	var da, db *pathNode // the differing steps closest to the root
	for a != b && a != nil && b != nil {
		da, db = a, b
		a, b = a.parent, b.parent
	}
	if da == nil {
		return true // one path is a prefix of the other: nested groups
	}
	return da.disj != db.disj
}

// parseGroupName parses RegExpIdentifierName '>' (after '<').
func (p *parser) parseGroupName() string {
	var b strings.Builder
	first := true
	for {
		if p.eof() {
			p.fail("Invalid capture group name")
		}
		c := rune(p.src[p.pos])
		if c == '>' {
			p.pos++
			break
		}
		if c == '\\' {
			p.pos++
			if p.cur() != 'u' {
				p.fail("Invalid capture group name")
			}
			p.pos++
			var ok bool
			c, ok = p.parseUnicodeEscapeBody(true)
			if !ok {
				p.fail("Invalid Unicode escape")
			}
		} else {
			p.pos++
			if isHigh(c) && p.pos < len(p.src) && isLow(rune(p.src[p.pos])) {
				c = combine(c, rune(p.src[p.pos]))
				p.pos++
			}
		}
		if first {
			if !(c == '$' || c == '_' || binarySet("ID_Start").has(c)) {
				p.fail("Invalid capture group name")
			}
		} else if !(c == '$' || c == 0x200C || c == 0x200D || binarySet("ID_Continue").has(c)) {
			p.fail("Invalid capture group name")
		}
		first = false
		b.WriteRune(c)
	}
	if first {
		p.fail("Invalid capture group name")
	}
	return b.String()
}

func hexVal(c rune) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (p *parser) hex4(at int) (rune, bool) {
	if at+4 > len(p.src) {
		return 0, false
	}
	v := rune(0)
	for i := 0; i < 4; i++ {
		h := hexVal(rune(p.src[at+i]))
		if h < 0 {
			return 0, false
		}
		v = v<<4 | rune(h)
	}
	return v, true
}

// parseUnicodeEscapeBody parses after "\u". With unicode=true, accepts
// \u{...} and combines \uLead\uTrail. Returns ok=false (position
// restored) if malformed.
func (p *parser) parseUnicodeEscapeBody(unicode bool) (rune, bool) {
	start := p.pos
	if unicode && p.cur() == '{' {
		p.pos++
		v := rune(0)
		n := 0
		for {
			h := hexVal(p.cur())
			if h < 0 {
				break
			}
			v = v<<4 | rune(h)
			if v > maxCodePoint {
				p.pos = start
				return 0, false
			}
			n++
			p.pos++
		}
		if n == 0 || p.cur() != '}' {
			p.pos = start
			return 0, false
		}
		p.pos++
		return v, true
	}
	v, ok := p.hex4(p.pos)
	if !ok {
		return 0, false
	}
	p.pos += 4
	if unicode && isHigh(v) && p.lookingAt("\\u") {
		if lo, ok := p.hex4(p.pos + 2); ok && isLow(lo) {
			p.pos += 6
			return combine(v, lo), true
		}
	}
	return v, true
}

func isSyntaxChar(c rune) bool {
	return c >= 0 && c < 128 && strings.ContainsRune("^$\\.*+?()[]{}|", c)
}

func isAsciiLetter(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// parseLegacyOctal parses LegacyOctalEscapeSequence starting at the
// current digit.
func (p *parser) parseLegacyOctal() rune {
	d0 := p.cur() - '0'
	p.pos++
	v := d0
	maxDigits := 1
	if d0 <= 3 {
		maxDigits = 2
	}
	for i := 0; i < maxDigits; i++ {
		c := p.cur()
		if c < '0' || c > '7' {
			break
		}
		v = v*8 + (c - '0')
		p.pos++
	}
	return v
}

// parseCharacterEscape parses a CharacterEscape after '\' (the current
// position is the escape letter). It handles shared cases for atoms and
// classes; returns ok=false if the escape is not a CharacterEscape.
func (p *parser) parseCharacterEscape(inClass bool) rune {
	c := p.cur()
	switch c {
	case 'f':
		p.pos++
		return '\f'
	case 'n':
		p.pos++
		return '\n'
	case 'r':
		p.pos++
		return '\r'
	case 't':
		p.pos++
		return '\t'
	case 'v':
		p.pos++
		return '\v'
	case 'c':
		if l := p.at(1); isAsciiLetter(l) {
			p.pos += 2
			return l % 32
		}
		if p.u {
			p.fail("Invalid unicode escape")
		}
		if inClass {
			if l := p.at(1); (l >= '0' && l <= '9') || l == '_' {
				p.pos += 2
				return l % 32
			}
		}
		// Annex B: the backslash is a literal; 'c' is parsed next.
		return '\\'
	case '0':
		if d := p.at(1); d < '0' || d > '9' {
			p.pos++
			return 0
		}
		if p.u {
			if inClass {
				p.fail("Invalid class escape")
			}
			p.fail("Invalid decimal escape")
		}
		return p.parseLegacyOctal()
	case 'x':
		if h1, h2 := hexVal(p.at(1)), hexVal(p.at(2)); h1 >= 0 && h2 >= 0 {
			p.pos += 3
			return rune(h1<<4 | h2)
		}
		if p.u {
			p.fail("Invalid escape")
		}
		p.pos++
		return 'x'
	case 'u':
		p.pos++
		if v, ok := p.parseUnicodeEscapeBody(p.u); ok {
			return v
		}
		if p.u {
			p.fail("Invalid Unicode escape")
		}
		return 'u'
	}
	if p.u {
		if isSyntaxChar(c) || c == '/' || (inClass && c == '-') {
			p.pos++
			return c
		}
		if inClass {
			p.fail("Invalid class escape")
		}
		p.fail("Invalid escape")
	}
	if c == 'k' && p.n {
		p.fail("Invalid escape")
	}
	if c >= '1' && c <= '7' {
		return p.parseLegacyOctal()
	}
	return p.nextChar()
}

func (p *parser) parseAtomEscape() *node {
	p.pos++ // '\'
	if p.eof() {
		p.fail("\\ at end of pattern")
	}
	c := p.cur()
	switch {
	case c >= '1' && c <= '9':
		save := p.pos
		v := 0
		for d := p.cur(); d >= '0' && d <= '9'; d = p.cur() {
			if v < maxQuant {
				v = v*10 + int(d-'0')
			}
			p.pos++
		}
		if v <= p.totalCaps {
			return &node{kind: nBackref, refs: []int{v}, ic: p.ic}
		}
		if p.u {
			p.fail("Invalid escape")
		}
		p.pos = save
		if c >= '8' {
			p.pos++
			return p.charNode(c)
		}
		return p.charNode(p.parseLegacyOctal())
	case c == 'k':
		if p.n {
			p.pos++
			if p.cur() != '<' {
				p.fail("Invalid named reference")
			}
			p.pos++
			name := p.parseGroupName()
			n := &node{kind: nBackref, name: name, ic: p.ic}
			p.namedRefs = append(p.namedRefs, n)
			return n
		}
		p.pos++
		return p.charNode('k')
	case c == 'd' || c == 'D' || c == 's' || c == 'S' || c == 'w' || c == 'W':
		p.pos++
		return &node{kind: nClass, set: p.classEscapeSet(c), ic: p.ic}
	case (c == 'p' || c == 'P') && p.u:
		p.pos++
		set, strs := p.parsePropertyEscape(c == 'P', false)
		if strs != nil {
			return p.classNodeFromVal(strsToVal(set, strs))
		}
		return &node{kind: nClass, set: set, ic: p.ic}
	}
	return p.charNode(p.parseCharacterEscape(false))
}

func strsToVal(set charSet, strs [][]rune) classVal {
	v := classVal{set: set, strs: map[string][]rune{}}
	var singles []rng
	for _, s := range strs {
		if len(s) == 1 {
			singles = append(singles, rng{s[0], s[0]})
		} else {
			v.strs[strKey(s)] = s
		}
	}
	if len(singles) > 0 {
		v.set = union(v.set, normalize(singles))
	}
	return v
}

// classEscapeSet returns the set for \d \D \s \S \w \W in the current
// mode. In v-mode with ignoreCase the result is in folded form.
func (p *parser) classEscapeSet(c rune) charSet {
	var s charSet
	neg := false
	switch c {
	case 'd', 'D':
		s, neg = digitSet, c == 'D'
	case 's', 'S':
		s, neg = spaceSet, c == 'S'
	case 'w', 'W':
		s, neg = wordSet, c == 'W'
		if p.u && p.ic {
			s = wordSetUI
		}
	}
	if p.v && p.ic {
		s = simpleFoldSet(s)
	}
	if neg {
		return p.complementSet(s)
	}
	return s
}

func (p *parser) maxChar() rune {
	if p.u {
		return maxCodePoint
	}
	return 0xFFFF
}

// complementSet implements CharacterComplement.
func (p *parser) complementSet(s charSet) charSet {
	if p.v && p.ic {
		return subtract(foldedUniverse(), s)
	}
	return complement(s, p.maxChar())
}

// parsePropertyEscape parses {...} after \p or \P.
func (p *parser) parsePropertyEscape(negated, inClass bool) (charSet, [][]rune) {
	if p.cur() != '{' {
		p.fail("Invalid property name")
	}
	p.pos++
	start := p.pos
	for !p.eof() && p.cur() != '}' {
		c := p.cur()
		if !(isAsciiLetter(c) || (c >= '0' && c <= '9') || c == '_' || c == '=') {
			p.fail("Invalid property name")
		}
		p.pos++
	}
	if p.eof() {
		p.fail("Invalid property name")
	}
	body := make([]byte, 0, p.pos-start)
	for _, u := range p.src[start:p.pos] {
		body = append(body, byte(u))
	}
	p.pos++
	set, strs, isStr, ok := lookupProperty(string(body), p.v)
	if !ok || (isStr && negated) {
		if inClass {
			p.fail("Invalid property name in character class")
		}
		p.fail("Invalid property name")
	}
	if isStr {
		w := 0
		for _, s := range strs {
			w += len(s) + 1
		}
		p.chargeStrs(w)
		if p.ic {
			// stringProperty returns a shared package-global slice; copy before folding.
			folded := make([][]rune, len(strs))
			for i, s := range strs {
				folded[i] = foldString(s)
			}
			strs = folded
		}
		return nil, strs
	}
	if p.v && p.ic {
		key := "vi:" + string(body)
		if negated {
			key = "vi!:" + string(body)
		}
		return cached(key, func() charSet {
			s := simpleFoldSet(set)
			if negated {
				s = p.complementSet(s)
			}
			return s
		}), nil
	}
	if negated {
		set = cached("neg:"+strconvMode(p.u)+string(body), func() charSet { return p.complementSet(set) })
	}
	return set, nil
}

func strconvMode(u bool) string {
	if u {
		return "u:"
	}
	return "l:"
}

func foldString(s []rune) []rune {
	out := make([]rune, len(s))
	for i, c := range s {
		out[i] = canonicalize(c, true)
	}
	return out
}

// ---- Non-v character classes ----

func (p *parser) parseClass() *node {
	p.pos++ // '['
	neg := false
	if p.cur() == '^' {
		neg = true
		p.pos++
	}
	var r []rng
	nextNorm := 4096
	for {
		if p.eof() {
			p.fail("Unterminated character class")
		}
		if p.cur() == ']' {
			p.pos++
			break
		}
		a, aset, aIsSet := p.parseClassAtom()
		if p.cur() == '-' && p.at(1) != ']' && p.at(1) != -1 {
			p.pos++
			b, bset, bIsSet := p.parseClassAtom()
			if aIsSet || bIsSet {
				if p.u {
					p.fail("Invalid character class")
				}
				r = appendAtom(r, a, aset, aIsSet)
				r = append(r, rng{'-', '-'})
				r = appendAtom(r, b, bset, bIsSet)
				if len(r) > nextNorm {
					r = normalize(r)
					nextNorm = max(len(r)*2, 4096)
				}
				continue
			}
			if a > b {
				p.fail("Range out of order in character class")
			}
			r = append(r, rng{a, b})
			if len(r) > nextNorm {
				r = normalize(r)
				nextNorm = max(len(r)*2, 4096)
			}
			continue
		}
		r = appendAtom(r, a, aset, aIsSet)
		if len(r) > nextNorm {
			r = normalize(r)
			nextNorm = max(len(r)*2, 4096)
		}
	}
	return &node{kind: nClass, set: normalize(r), neg: neg, ic: p.ic}
}

func appendAtom(r []rng, c rune, set charSet, isSet bool) []rng {
	if isSet {
		return append(r, set...)
	}
	return append(r, rng{c, c})
}

func (p *parser) parseClassAtom() (rune, charSet, bool) {
	if p.cur() != '\\' {
		return p.nextChar(), nil, false
	}
	p.pos++
	if p.eof() {
		p.fail("\\ at end of pattern")
	}
	c := p.cur()
	switch c {
	case 'b':
		p.pos++
		return 8, nil, false
	case '-':
		p.pos++
		return '-', nil, false
	case 'd', 'D', 's', 'S', 'w', 'W':
		p.pos++
		return 0, p.classEscapeSet(c), true
	case 'p', 'P':
		if p.u {
			p.pos++
			set, _ := p.parsePropertyEscape(c == 'P', true)
			return 0, set, true
		}
	case 'k':
		if p.u {
			p.fail("Invalid class escape")
		}
	}
	if c >= '1' && c <= '9' {
		if p.u {
			p.fail("Invalid class escape")
		}
		if c >= '8' {
			p.pos++
			return c, nil, false
		}
		return p.parseLegacyOctal(), nil, false
	}
	return p.parseCharacterEscape(true), nil, false
}

// ---- v-mode character classes (ClassSetExpression) ----

func (p *parser) classNodeFromVal(v classVal) *node {
	p.chargeStrs(len(v.strs))
	n := &node{kind: nClass, set: v.set, ic: p.ic}
	for _, s := range v.strs {
		n.strs = append(n.strs, s)
	}
	sort.Slice(n.strs, func(i, j int) bool {
		a, b := n.strs[i], n.strs[j]
		if len(a) != len(b) {
			return len(a) > len(b)
		}
		for k := range a {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return false
	})
	return n
}

func (p *parser) foldChar(c rune) rune {
	if p.ic {
		return canonicalize(c, true)
	}
	return c
}

func (p *parser) foldSet(s charSet) charSet {
	if p.ic {
		return simpleFoldSet(s)
	}
	return s
}

// parseNestedClassV parses '[' ... ']' in v-mode, returning the
// (complemented if negated) value and whether it may contain strings.
func (p *parser) parseNestedClassV() (classVal, bool) {
	p.pos++ // '['
	p.enter()
	defer p.leave()
	neg := false
	if p.cur() == '^' {
		neg = true
		p.pos++
	}
	val, mayStr := p.parseClassSetExpression()
	if p.cur() != ']' {
		p.fail("Unterminated character class")
	}
	p.pos++
	if neg {
		if mayStr {
			p.fail("Negated character class may contain strings")
		}
		return classVal{set: p.complementSet(val.set)}, false
	}
	return val, mayStr
}

const operandChar, operandSet = 0, 1

func (p *parser) parseClassSetExpression() (classVal, bool) {
	if p.cur() == ']' {
		return classVal{}, false
	}
	if p.eof() {
		p.fail("Unterminated character class")
	}
	first, mayStr, kind, ch := p.parseClassSetOperand()
	if kind == operandChar && p.cur() == '-' && p.at(1) != '-' {
		first = p.finishRange(ch)
	} else if p.lookingAt("&&") {
		acc := first
		accMay := mayStr
		for p.lookingAt("&&") {
			p.pos += 2
			if p.cur() == '&' {
				p.fail("Invalid character in character class")
			}
			op, m, _, _ := p.parseClassSetOperand()
			p.chargeStrs(len(acc.strs) + len(op.strs))
			acc = classVal{set: intersect(acc.set, op.set), strs: intersectStrs(acc.strs, op.strs)}
			accMay = accMay && m
		}
		if p.cur() != ']' {
			p.fail("Invalid set operation in character class")
		}
		return acc, accMay
	} else if p.lookingAt("--") {
		acc := first
		for p.lookingAt("--") {
			p.pos += 2
			op, _, _, _ := p.parseClassSetOperand()
			p.chargeStrs(len(acc.strs) + len(op.strs))
			acc = classVal{set: subtract(acc.set, op.set), strs: subtractStrs(acc.strs, op.strs)}
		}
		if p.cur() != ']' {
			p.fail("Invalid set operation in character class")
		}
		return acc, mayStr
	}
	// ClassUnion: accumulate raw ranges and normalize geometrically/at end to avoid O(N^2 log N).
	raw := append([]rng(nil), first.set...)
	nextNorm := max(len(raw)*2, 4096)
	strs := first.strs
	if strs != nil {
		cp := make(map[string][]rune, len(strs))
		for k, v := range strs {
			cp[k] = v
		}
		strs = cp
	}
	for {
		if p.eof() {
			p.fail("Unterminated character class")
		}
		if p.cur() == ']' {
			return classVal{set: normalize(raw), strs: strs}, mayStr
		}
		if p.lookingAt("&&") || p.lookingAt("--") {
			p.fail("Invalid set operation in character class")
		}
		op, m, kind, ch := p.parseClassSetOperand()
		if kind == operandChar && p.cur() == '-' && p.at(1) != '-' {
			op = p.finishRange(ch)
		}
		mayStr = mayStr || m
		raw = append(raw, op.set...)
		if len(raw) > nextNorm {
			raw = normalize(raw)
			nextNorm = max(len(raw)*2, 4096)
		}
		if len(op.strs) > 0 {
			p.chargeStrs(len(strs) + len(op.strs))
			if strs == nil {
				strs = make(map[string][]rune, len(op.strs))
			}
			for k, v := range op.strs {
				strs[k] = v
			}
		}
	}
}

func (p *parser) finishRange(lo rune) classVal {
	p.pos++ // '-'
	_, _, kind, hi := p.parseClassSetOperand()
	if kind != operandChar {
		p.fail("Invalid character class")
	}
	if lo > hi {
		p.fail("Range out of order in character class")
	}
	return classVal{set: p.foldSet(rangeSet(lo, hi))}
}

func unionStrs(a, b map[string][]rune) map[string][]rune {
	if len(b) == 0 {
		return a
	}
	out := map[string][]rune{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func intersectStrs(a, b map[string][]rune) map[string][]rune {
	out := map[string][]rune{}
	for k, v := range a {
		if _, ok := b[k]; ok {
			out[k] = v
		}
	}
	return out
}

func subtractStrs(a, b map[string][]rune) map[string][]rune {
	out := map[string][]rune{}
	for k, v := range a {
		if _, ok := b[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func isClassSetSyntaxChar(c rune) bool {
	return c >= 0 && c < 128 && strings.ContainsRune("()[]{}/-\\|", c)
}

func isClassSetReservedPunct(c rune) bool {
	return c >= 0 && c < 128 && strings.ContainsRune("&-!#%,:;<=>@`~", c)
}

func (p *parser) reservedDouble() bool {
	c := p.cur()
	return c >= 0 && c < 128 && strings.ContainsRune("&!#$%*+,.:;<=>?@^`~", c) && p.at(1) == c
}

// parseClassSetOperand returns the operand value, whether it may contain
// strings, its kind, and the character for single-character operands.
func (p *parser) parseClassSetOperand() (classVal, bool, int, rune) {
	if p.eof() {
		p.fail("Unterminated character class")
	}
	c := p.cur()
	if c == '[' {
		v, m := p.parseNestedClassV()
		return v, m, operandSet, 0
	}
	if c == '\\' {
		switch e := p.at(1); e {
		case 'q':
			if p.at(2) != '{' {
				p.fail("Invalid escape")
			}
			p.pos += 3
			return p.parseClassStringDisjunction()
		case 'd', 'D', 's', 'S', 'w', 'W':
			p.pos += 2
			return classVal{set: p.classEscapeSet(e)}, false, operandSet, 0
		case 'p', 'P':
			p.pos += 2
			set, strs := p.parsePropertyEscape(e == 'P', true)
			if strs != nil {
				return strsToVal(nil, strs), true, operandSet, 0
			}
			return classVal{set: set}, false, operandSet, 0
		}
	}
	ch := p.parseClassSetCharacter()
	f := p.foldChar(ch)
	return classVal{set: singleSet(f)}, false, operandChar, ch
}

func (p *parser) parseClassSetCharacter() rune {
	if p.eof() {
		p.fail("Unterminated character class")
	}
	c := p.cur()
	if c == '\\' {
		p.pos++
		if p.eof() {
			p.fail("\\ at end of pattern")
		}
		e := p.cur()
		if e == 'b' {
			p.pos++
			return 8
		}
		if isClassSetReservedPunct(e) {
			p.pos++
			return e
		}
		if e >= '1' && e <= '9' {
			p.fail("Invalid class escape")
		}
		return p.parseCharacterEscape(true)
	}
	if p.reservedDouble() {
		p.fail("Invalid set operation in character class")
	}
	if isClassSetSyntaxChar(c) {
		p.fail("Invalid character in character class")
	}
	return p.nextChar()
}

func (p *parser) parseClassStringDisjunction() (classVal, bool, int, rune) {
	v := classVal{strs: map[string][]rune{}}
	var cur []rune
	var singles []rng
	may := false
	flush := func() {
		if len(cur) == 1 {
			singles = append(singles, rng{cur[0], cur[0]})
		} else {
			may = true
			v.strs[strKey(cur)] = cur
		}
		cur = nil
	}
	for {
		if p.eof() {
			p.fail("Unterminated character class")
		}
		c := p.cur()
		if c == '}' {
			p.pos++
			flush()
			break
		}
		if c == '|' {
			p.pos++
			flush()
			continue
		}
		cur = append(cur, p.foldChar(p.parseClassSetCharacter()))
	}
	v.set = normalize(singles)
	return v, may, operandSet, 0
}
