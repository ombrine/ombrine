package regexp

type opcode uint8

const (
	opMatch     opcode = iota
	opChar             // c
	opCharSet          // cs: small set of case variants
	opClass            // cls
	opAny              // any character (dotAll)
	opDot              // any but line terminators
	opStr              // str (case-sensitive literal code units)
	opSplit            // try x, on failure y
	opJmp              // goto x
	opSave             // slots[r] = pos
	opClear            // slots[lo:hi] = -1
	opAssert           // akind, ml, ic
	opBackref          // refs, ic
	opRepInit          // slots[r] = 0
	opRepStart         // r, min, max, greedy, x = exit
	opRepEnter         // slots[r+1] = pos; clear slots[lo:hi]
	opRepEnd           // r, min, x = RepStart
	opStar             // sub, min, max, greedy (single-character loop)
	opLookStart        // r, neg, x = continuation
	opLookEnd          // r, neg
	opFail
)

type inst struct {
	op        opcode
	back      bool
	ic        bool
	ml        bool
	neg       bool
	greedy    bool
	akind     assertKind
	asciiFold byte // opCharSet: lowercase ASCII letter ('a'..'z'), or 0 if no ASCII variant
	c         rune
	cs        []rune
	cls       *classMatcher
	str       []uint16
	asciiStr  string // opStr: ASCII bytes when every unit in str is < 128
	sub       *inst
	follow    *inst         // opStar: single-char instruction that must match next (optional)
	guard     *classMatcher // opSplit: first code units of branch x (forward, not nullable); others skip x
	x, y      int
	r         int
	min       int
	max       int
	lo, hi    int
	refs      []int

	// followSet (opStar, forward): first code units of the rest of the
	// sequence after the loop (optional; used when follow is nil)
	followSet *classMatcher
}

// maxProgram bounds the compiled program size.
const maxProgram = 1 << 21

type compiler struct {
	prog    []inst
	nslots  int
	unicode bool
	tooBig  bool
	// firstSteps counts first() node visits for alternation guards
	// (bounded so nested alternations cannot make compilation quadratic)
	firstSteps int
}

const maxGuardSteps = 1 << 16

func (c *compiler) emit(i inst) int {
	if len(c.prog) >= maxProgram {
		c.tooBig = true
		return len(c.prog) - 1
	}
	c.prog = append(c.prog, i)
	return len(c.prog) - 1
}

func (c *compiler) pc() int { return len(c.prog) }

func (c *compiler) newReg(n int) int {
	r := c.nslots
	c.nslots += n
	return r
}

// singleInst returns the instruction for a node that matches exactly one
// character, or nil.
func (c *compiler) singleInst(n *node, back bool) *inst {
	switch n.kind {
	case nChar:
		if n.ic {
			vs := caseVariants(n.c, c.unicode)
			if len(vs) > 1 {
				var fold byte
				for _, v := range vs {
					if (v >= 'a' && v <= 'z') || (v >= 'A' && v <= 'Z') {
						fold = byte(v | 0x20)
						break
					}
				}
				return &inst{op: opCharSet, cs: vs, asciiFold: fold, back: back}
			}
		}
		return &inst{op: opChar, c: n.c, back: back}
	case nClass:
		if len(n.strs) > 0 {
			return nil
		}
		set := n.set
		if n.ic {
			set = caseClosure(set, c.unicode)
		}
		if ch, ok := set.singleChar(); ok && !n.neg {
			return &inst{op: opChar, c: ch, back: back}
		}
		return &inst{op: opClass, cls: newClassMatcher(set, n.neg), back: back}
	case nDot:
		if n.dotAll {
			return &inst{op: opAny, back: back}
		}
		return &inst{op: opDot, back: back}
	}
	return nil
}

// literalUnit reports whether n is a case-sensitive literal that can be
// merged into an opStr run.
func (c *compiler) literalUnits(n *node) ([]uint16, bool) {
	if n.kind != nChar {
		return nil, false
	}
	if n.ic && len(caseVariants(n.c, c.unicode)) > 1 {
		return nil, false
	}
	if c.unicode && n.c >= 0xD800 && n.c <= 0xDFFF {
		return nil, false
	}
	return appendUTF16(nil, n.c), true
}

func (c *compiler) comp(n *node, back bool) {
	if c.tooBig {
		return
	}
	switch n.kind {
	case nEmpty:
	case nChar, nDot:
		c.emit(*c.singleInst(n, back))
	case nClass:
		if len(n.strs) == 0 {
			c.emit(*c.singleInst(n, back))
			return
		}
		// v-mode class with strings: longest strings first, then single
		// characters, then the empty string.
		var alts []*node
		hasEmpty := false
		for _, s := range n.strs {
			if len(s) == 0 {
				hasEmpty = true
				continue
			}
			seq := &node{kind: nSeq}
			for _, ch := range s {
				seq.kids = append(seq.kids, &node{kind: nChar, c: ch, ic: n.ic})
			}
			alts = append(alts, seq)
		}
		if !n.set.isEmpty() {
			alts = append(alts, &node{kind: nClass, set: n.set, ic: n.ic})
		}
		if hasEmpty {
			alts = append(alts, &node{kind: nEmpty})
		}
		if len(alts) == 0 {
			c.emit(inst{op: opFail})
			return
		}
		c.comp(&node{kind: nAlt, kids: alts}, back)
	case nSeq:
		c.compSeq(n.kids, back)
	case nAlt:
		var jumps []int
		for i, k := range n.kids {
			if i < len(n.kids)-1 {
				split := c.emit(inst{op: opSplit})
				if !back && c.firstSteps < maxGuardSteps {
					if set, null, ok := c.first(k, 0); ok && !null {
						c.prog[split].guard = newClassMatcher(set, false)
					}
				}
				c.prog[split].x = c.pc()
				c.comp(k, back)
				jumps = append(jumps, c.emit(inst{op: opJmp}))
				c.prog[split].y = c.pc()
			} else {
				c.comp(k, back)
			}
		}
		for _, j := range jumps {
			c.prog[j].x = c.pc()
		}
	case nGroup:
		s, e := 2*n.idx, 2*n.idx+1
		if back {
			s, e = e, s
		}
		c.emit(inst{op: opSave, r: s})
		c.comp(n.kids[0], back)
		c.emit(inst{op: opSave, r: e})
	case nLook:
		r := c.newReg(1)
		start := c.emit(inst{op: opLookStart, r: r, neg: n.neg})
		c.comp(n.kids[0], n.behind)
		c.emit(inst{op: opLookEnd, r: r, neg: n.neg})
		c.prog[start].x = c.pc()
	case nAssert:
		c.emit(inst{op: opAssert, akind: n.akind, ml: n.ml, ic: n.ic})
	case nBackref:
		c.emit(inst{op: opBackref, refs: n.refs, ic: n.ic, back: back})
	case nRepeat:
		c.compRepeat(n, back)
	}
}

func (c *compiler) compSeq(kids []*node, back bool) {
	// Group consecutive literals into runs.
	type item struct {
		n   *node
		str []uint16
		k   int // index in kids of the item's (last) node
	}
	var items []item
	for i, k := range kids {
		if u, ok := c.literalUnits(k); ok {
			if l := len(items); l > 0 && items[l-1].n == nil {
				items[l-1].str = append(items[l-1].str, u...)
				items[l-1].k = i
				continue
			}
			items = append(items, item{str: append([]uint16(nil), u...), k: i})
			continue
		}
		items = append(items, item{n: k, k: i})
	}
	emitItem := func(it item) {
		if it.n != nil {
			pc := c.pc()
			c.comp(it.n, back)
			star := it.n
			if star.kind == nGroup {
				// (x*): the loop comes after the group's opening save
				star = star.kids[0]
				pc++
			}
			if !back && star.kind == nRepeat && pc < len(c.prog) && c.prog[pc].op == opStar {
				c.setFollowSet(pc, kids[it.k+1:])
			}
			return
		}
		if len(it.str) == 1 {
			c.emit(inst{op: opChar, c: rune(it.str[0]), back: back})
			return
		}
		if len(it.str) == 2 && c.unicode && isHigh(rune(it.str[0])) {
			c.emit(inst{op: opChar, c: combine(rune(it.str[0]), rune(it.str[1])), back: back})
			return
		}
		var asciiStr string
		allASCII := true
		for _, u := range it.str {
			if u >= 128 {
				allASCII = false
				break
			}
		}
		if allASCII {
			b := make([]byte, len(it.str))
			for i, u := range it.str {
				b[i] = byte(u)
			}
			asciiStr = string(b)
		}
		c.emit(inst{op: opStr, str: it.str, asciiStr: asciiStr, back: back})
	}
	if back {
		for i := len(items) - 1; i >= 0; i-- {
			emitItem(items[i])
		}
	} else {
		for _, it := range items {
			emitItem(it)
		}
	}
}

func (c *compiler) compRepeat(n *node, back bool) {
	body := n.kids[0]
	if n.max == 0 {
		return
	}
	if n.min == 1 && n.max == 1 {
		c.comp(body, back)
		return
	}
	if si := c.singleInst(body, back); si != nil {
		c.emit(inst{op: opStar, sub: si, min: n.min, max: n.max, greedy: n.greedy, back: back})
		return
	}
	lo, hi := 2*n.capLo, 2*n.capHi
	hasCaps := hi > lo
	clear := func() {
		if hasCaps {
			c.emit(inst{op: opClear, lo: lo, hi: hi})
		}
	}
	if body.minLen() > 0 {
		switch {
		case n.min == 0 && n.max == -1:
			l := c.emit(inst{op: opSplit})
			bodyStart := c.pc()
			clear()
			c.comp(body, back)
			c.emit(inst{op: opJmp, x: l})
			c.setSplit(l, bodyStart, c.pc(), n.greedy)
			return
		case n.min == 0 && n.max == 1:
			l := c.emit(inst{op: opSplit})
			bodyStart := c.pc()
			clear()
			c.comp(body, back)
			c.setSplit(l, bodyStart, c.pc(), n.greedy)
			return
		case n.min == 1 && n.max == -1:
			l := c.pc()
			clear()
			c.comp(body, back)
			s := c.emit(inst{op: opSplit})
			c.setSplit(s, l, c.pc(), n.greedy)
			return
		}
	}
	r := c.newReg(2)
	c.emit(inst{op: opRepInit, r: r})
	start := c.emit(inst{op: opRepStart, r: r, min: n.min, max: n.max, greedy: n.greedy})
	c.emit(inst{op: opRepEnter, r: r, lo: lo, hi: hi})
	c.comp(body, back)
	c.emit(inst{op: opRepEnd, r: r, min: n.min, x: start})
	c.prog[start].x = c.pc()
}

// linkFollow records, for greedy single-character loops, the immediately
// following single-character instruction so backtracking can skip
// positions where it cannot match.
func (c *compiler) linkFollow() {
	for i := range c.prog {
		in := &c.prog[i]
		if in.op != opStar || !in.greedy || i+1 >= len(c.prog) {
			continue
		}
		next := &c.prog[i+1]
		switch next.op {
		case opChar, opCharSet, opClass:
			if next.back == in.back {
				in.follow = next
			}
		}
	}
}

// setFollowSet records, for a forward greedy single-character loop at pc,
// the code units that can start the rest of its sequence (when that rest
// cannot match empty), so backtracking can skip give-back positions where
// the rest cannot match. The single-instruction follow of linkFollow is
// the special case where the rest starts with one character.
func (c *compiler) setFollowSet(pc int, rest []*node) {
	in := &c.prog[pc]
	if !in.greedy || len(rest) == 0 || c.firstSteps >= maxGuardSteps {
		return
	}
	if set, null, ok := c.first(&node{kind: nSeq, kids: rest}, 0); ok && !null {
		in.followSet = newClassMatcher(set, false)
	}
}

// setSplit configures a split at pc: greedy prefers body.
func (c *compiler) setSplit(pc, body, exit int, greedy bool) {
	if greedy {
		c.prog[pc].x, c.prog[pc].y = body, exit
	} else {
		c.prog[pc].x, c.prog[pc].y = exit, body
	}
}

// ---- Scan acceleration analysis ----

// firstInfo computes the set of code units that can start a match.
// ok=false means unknown (any unit possible).
func (c *compiler) first(n *node, depth int) (set charSet, nullable bool, ok bool) {
	if depth > maxNesting*2 {
		return nil, true, false
	}
	c.firstSteps++
	switch n.kind {
	case nEmpty, nAssert, nLook:
		return nil, true, true
	case nChar:
		var s []rng
		vs := []rune{n.c}
		if n.ic {
			vs = caseVariants(n.c, c.unicode)
		}
		for _, v := range vs {
			u := appendUTF16(nil, v)
			s = append(s, rng{rune(u[0]), rune(u[0])})
		}
		return normalize(s), false, true
	case nClass:
		if n.neg {
			return nil, false, false
		}
		set := n.set
		if n.ic {
			set = caseClosure(set, c.unicode)
		}
		units := append([]rng(nil), unitsOf(set)...)
		nextNorm := max(len(units)*2, 4096)
		nullable := false
		for _, s := range n.strs {
			if len(s) == 0 {
				nullable = true
				continue
			}
			vs := []rune{s[0]}
			if n.ic {
				vs = caseVariants(s[0], c.unicode)
			}
			for _, v := range vs {
				u := appendUTF16(nil, v)
				units = append(units, rng{rune(u[0]), rune(u[0])})
			}
			if len(units) > nextNorm {
				units = normalize(units)
				nextNorm = max(len(units)*2, 4096)
			}
		}
		return normalize(units), nullable, true
	case nDot:
		return nil, false, false
	case nSeq:
		var acc []rng
		nextNorm := 4096
		for _, k := range n.kids {
			s, null, ok := c.first(k, depth+1)
			if !ok {
				return nil, false, false
			}
			acc = append(acc, s...)
			if len(acc) > nextNorm {
				acc = normalize(acc)
				nextNorm = max(len(acc)*2, 4096)
			}
			if !null {
				return normalize(acc), false, true
			}
		}
		return normalize(acc), true, true
	case nAlt:
		var acc []rng
		nextNorm := 4096
		nullable := false
		for _, k := range n.kids {
			s, null, ok := c.first(k, depth+1)
			if !ok {
				return nil, false, false
			}
			acc = append(acc, s...)
			if len(acc) > nextNorm {
				acc = normalize(acc)
				nextNorm = max(len(acc)*2, 4096)
			}
			nullable = nullable || null
		}
		return normalize(acc), nullable, true
	case nGroup:
		return c.first(n.kids[0], depth+1)
	case nRepeat:
		if n.max == 0 {
			return nil, true, true
		}
		s, null, ok := c.first(n.kids[0], depth+1)
		return s, null || n.min == 0, ok
	}
	return nil, false, false
}

// unitsOf maps a code point set to the set of first UTF-16 code units.
func unitsOf(s charSet) charSet {
	var out []rng
	for _, x := range s {
		if x.lo <= 0xFFFF {
			hi := x.hi
			if hi > 0xFFFF {
				hi = 0xFFFF
			}
			out = append(out, rng{x.lo, hi})
		}
		if x.hi >= 0x10000 {
			lo := x.lo
			if lo < 0x10000 {
				lo = 0x10000
			}
			out = append(out, rng{0xD800 + (lo-0x10000)>>10, 0xD800 + (x.hi-0x10000)>>10})
		}
	}
	return normalize(out)
}

// literalPrefix returns a case-sensitive literal prefix of the pattern.
func (c *compiler) literalPrefix(n *node) []uint16 {
	var out []uint16
	var walk func(n *node) bool // returns true if fully literal (may continue)
	walk = func(n *node) bool {
		switch n.kind {
		case nChar:
			u, ok := c.literalUnits(n)
			if !ok {
				return false
			}
			out = append(out, u...)
			return true
		case nSeq:
			for _, k := range n.kids {
				if !walk(k) {
					return false
				}
			}
			return true
		case nGroup:
			return walk(n.kids[0])
		}
		return false
	}
	walk(n)
	return out
}

// pureASCIILiteral returns the exact ASCII string matched by n if n (with no
// capturing groups) matches only that non-empty literal ASCII byte sequence.
func (c *compiler) pureASCIILiteral(n *node) (string, bool) {
	var buf []byte
	var walk func(n *node, depth int) bool
	walk = func(n *node, depth int) bool {
		if depth > maxNesting {
			return false
		}
		switch n.kind {
		case nEmpty:
			return true
		case nChar:
			if n.c < 0 || n.c >= 128 {
				return false
			}
			if n.ic && len(caseVariants(n.c, c.unicode)) > 1 {
				return false
			}
			buf = append(buf, byte(n.c))
			return true
		case nSeq:
			for _, k := range n.kids {
				if !walk(k, depth+1) {
					return false
				}
			}
			return true
		}
		return false
	}
	if !walk(n, 0) || len(buf) == 0 {
		return "", false
	}
	return string(buf), true
}

// anchoredStart reports whether every match must begin at position 0.
func anchoredStart(n *node) bool {
	switch n.kind {
	case nAssert:
		return n.akind == aBegin && !n.ml
	case nSeq:
		for _, k := range n.kids {
			if anchoredStart(k) {
				return true
			}
			if k.kind != nAssert && k.kind != nLook {
				return false
			}
		}
		return false
	case nAlt:
		for _, k := range n.kids {
			if !anchoredStart(k) {
				return false
			}
		}
		return len(n.kids) > 0
	case nGroup:
		return anchoredStart(n.kids[0])
	}
	return false
}
