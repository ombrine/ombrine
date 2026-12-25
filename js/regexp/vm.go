package regexp

import "context"

const (
	btChoice uint8 = iota
	btRestore
	btLookPos
	btLookNeg
	btStar
	btStarLazy
)

// bt is a backtrack stack entry.
//   - btChoice:   resume at pc with pos a.
//   - btRestore:  slots[a] = b.
//   - btLook*:    lookaround marker; a = saved pos, pc = continuation (neg).
//   - btStar:     greedy single-char loop; pc = star inst, a = current
//     pos, b = minimum pos (may give back down to b).
//   - btStarLazy: lazy single-char loop; pc = star inst, a = current pos,
//     b = remaining allowed iterations (-1 = unbounded).
type bt struct {
	kind uint8
	pc   int32
	a    int32
	b    int32
}

type machine struct {
	re         *Regexp
	input      []uint16
	inputASCII string
	slots      []int
	stack      []bt
	steps      int64
	limit      int64
	maxStack   int
	interrupt  func() bool
	ctx        context.Context
	err        error
	// nextCheck is the step count at which the limits are next polled.
	// (Steps are also added in bulk by the star loops, so testing
	// steps&mask == 0 would miss almost every poll.)
	nextCheck int64
}

// poll checks the step limit, the interrupt hook and the backtrack stack
// bound; it reports false (with m.err set) when matching must stop.
func (m *machine) poll() bool {
	m.nextCheck = m.steps + checkEvery
	if !m.check() {
		return false
	}
	if len(m.stack) > m.maxStack {
		m.err = ErrBacktrackLimit
		return false
	}
	return true
}

const checkEvery = 1 << 12

func (m *machine) check() bool {
	if m.limit > 0 && m.steps > m.limit {
		m.err = ErrStepLimit
		return false
	}
	if m.interrupt != nil && m.interrupt() {
		m.err = ErrInterrupted
		return false
	}
	if m.ctx != nil && m.ctx.Err() != nil {
		m.err = ErrInterrupted
		return false
	}
	return true
}

func (m *machine) push(e bt) { m.stack = append(m.stack, e) }

func (m *machine) setSlot(i, v int) {
	if len(m.stack) > 0 {
		m.stack = append(m.stack, bt{kind: btRestore, a: int32(i), b: int32(m.slots[i])})
	}
	m.slots[i] = v
}

// readFwd reads the character at pos (code point in unicode mode).
func (m *machine) readFwd(pos int) (rune, int) {
	in := m.input
	if pos >= len(in) {
		return -1, 0
	}
	c := rune(in[pos])
	if m.re.unicode && isHigh(c) && pos+1 < len(in) && isLow(rune(in[pos+1])) {
		return combine(c, rune(in[pos+1])), 2
	}
	return c, 1
}

func (m *machine) readBack(pos int) (rune, int) {
	in := m.input
	if pos <= 0 {
		return -1, 0
	}
	c := rune(in[pos-1])
	if m.re.unicode && isLow(c) && pos >= 2 && isHigh(rune(in[pos-2])) {
		return combine(rune(in[pos-2]), c), 2
	}
	return c, 1
}

// matchOne matches a single-character instruction at pos, returning the
// new position.
func (m *machine) matchOne(in *inst, pos int) (int, bool) {
	var c rune
	var n int
	if in.back {
		c, n = m.readBack(pos)
	} else {
		c, n = m.readFwd(pos)
	}
	if n == 0 {
		return pos, false
	}
	var ok bool
	switch in.op {
	case opChar:
		ok = c == in.c
	case opCharSet:
		for _, v := range in.cs {
			if v == c {
				ok = true
				break
			}
		}
	case opClass:
		ok = in.cls.match(c)
	case opAny:
		ok = true
	case opDot:
		ok = !isLineTerm(c)
	}
	if !ok {
		return pos, false
	}
	if in.back {
		return pos - n, true
	}
	return pos + n, true
}

func (m *machine) isWord(pos int) bool {
	if pos < 0 || pos >= len(m.input) {
		return false
	}
	c := m.input[pos]
	if c < 128 {
		return wordSet.has(rune(c))
	}
	return false
}

func (m *machine) isWordIC(pos int) bool {
	if pos < 0 || pos >= len(m.input) {
		return false
	}
	c := rune(m.input[pos])
	return wordSet.has(c) || c == 0x17F || c == 0x212A
}

// backref matches a backreference, returning the new position.
func (m *machine) backref(in *inst, pos int) (int, bool) {
	s, e := -1, -1
	for _, g := range in.refs {
		if m.slots[2*g] >= 0 && m.slots[2*g+1] >= 0 {
			s, e = m.slots[2*g], m.slots[2*g+1]
			break
		}
	}
	if s < 0 || e <= s {
		return pos, true
	}
	inp := m.input
	l := e - s
	uni := m.re.unicode
	if in.ic && uni {
		// Compare code point by code point under simple case folding.
		if !in.back {
			i, j, n := s, pos, 0
			for i < e {
				if n++; n&255 == 0 {
					m.steps += 256
					if m.steps >= m.nextCheck && !m.poll() {
						return pos, false
					}
				}
				a, na := decodeAt(inp, i, e)
				if j >= len(inp) {
					m.steps += int64(n & 255)
					return pos, false
				}
				b, nb := decodeAt(inp, j, len(inp))
				if canonicalize(a, true) != canonicalize(b, true) {
					m.steps += int64(n & 255)
					return pos, false
				}
				i += na
				j += nb
			}
			m.steps += int64(n & 255)
			return j, true
		}
		i, j, n := e, pos, 0
		for i > s {
			if n++; n&255 == 0 {
				m.steps += 256
				if m.steps >= m.nextCheck && !m.poll() {
					return pos, false
				}
			}
			a, na := decodeBefore(inp, i, s)
			if j <= 0 {
				m.steps += int64(n & 255)
				return pos, false
			}
			b, nb := decodeBefore(inp, j, 0)
			if canonicalize(a, true) != canonicalize(b, true) {
				m.steps += int64(n & 255)
				return pos, false
			}
			i -= na
			j -= nb
		}
		m.steps += int64(n & 255)
		return j, true
	}
	var start int
	if in.back {
		start = pos - l
		if start < 0 {
			return pos, false
		}
	} else {
		start = pos
		if start+l > len(inp) {
			return pos, false
		}
	}
	for k := 0; k < l; k++ {
		n := k + 1
		if n&255 == 0 {
			m.steps += 256
			if m.steps >= m.nextCheck && !m.poll() {
				return pos, false
			}
		}
		a, b := inp[s+k], inp[start+k]
		if a != b {
			if !in.ic || canonicalize(rune(a), false) != canonicalize(rune(b), false) {
				m.steps += int64(n & 255)
				return pos, false
			}
		}
	}
	m.steps += int64(l & 255)
	if uni {
		// Must not split a surrogate pair.
		if !in.back {
			end := start + l
			if end < len(inp) && isLow(rune(inp[end])) && isHigh(rune(inp[end-1])) {
				return pos, false
			}
		} else if start > 0 && isHigh(rune(inp[start-1])) && isLow(rune(inp[start])) {
			return pos, false
		}
	}
	if in.back {
		return start, true
	}
	return start + l, true
}

func decodeAt(in []uint16, i, limit int) (rune, int) {
	c := rune(in[i])
	if isHigh(c) && i+1 < limit && isLow(rune(in[i+1])) {
		return combine(c, rune(in[i+1])), 2
	}
	return c, 1
}

func decodeBefore(in []uint16, i, limit int) (rune, int) {
	c := rune(in[i-1])
	if isLow(c) && i-2 >= limit && isHigh(rune(in[i-2])) {
		return combine(rune(in[i-2]), c), 2
	}
	return c, 1
}

// run attempts a match starting exactly at start. It returns the end
// position, or -1.
func (m *machine) run(start int) int {
	prog := m.re.prog
	for i := range m.slots {
		m.slots[i] = -1
	}
	m.stack = m.stack[:0]
	pc, pos := 0, start
	inp := m.input
	n := len(inp)
	for {
		m.steps++
		if m.steps >= m.nextCheck && !m.poll() {
			return -1
		}
		in := &prog[pc]
		ok := true
		switch in.op {
		case opMatch:
			return pos
		case opChar:
			if !in.back && in.c < 0x10000 && !(m.re.unicode && in.c >= 0xD800 && in.c <= 0xDFFF) {
				if pos < n && rune(inp[pos]) == in.c {
					pos++
					pc++
				} else {
					ok = false
				}
				break
			}
			fallthrough
		case opClass:
			if !in.back && !m.re.unicode {
				if pos < n && in.cls.match(rune(inp[pos])) {
					pos++
					pc++
				} else {
					ok = false
				}
				break
			}
			var np int
			if np, ok = m.matchOne(in, pos); ok {
				pos = np
				pc++
			}
		case opCharSet, opAny, opDot:
			var np int
			if np, ok = m.matchOne(in, pos); ok {
				pos = np
				pc++
			}
		case opStr:
			l := len(in.str)
			st := pos
			if in.back {
				st = pos - l
			}
			if st < 0 || st+l > n {
				ok = false
				break
			}
			for k, u := range in.str {
				cnt := k + 1
				if cnt&255 == 0 {
					m.steps += 256
					if m.steps >= m.nextCheck && !m.poll() {
						return -1
					}
				}
				if inp[st+k] != u {
					m.steps += int64(cnt & 255)
					ok = false
					break
				}
			}
			if ok {
				m.steps += int64(l & 255)
				if in.back {
					pos = st
				} else {
					pos = st + l
				}
				pc++
			}
		case opSplit:
			if g := in.guard; g != nil && (pos >= n || !g.match(rune(inp[pos]))) {
				// branch x cannot match here
				pc = in.y
				break
			}
			m.push(bt{kind: btChoice, pc: int32(in.y), a: int32(pos)})
			pc = in.x
		case opJmp:
			pc = in.x
		case opSave:
			m.setSlot(in.r, pos)
			pc++
		case opClear:
			for i := in.lo; i < in.hi; i++ {
				if m.slots[i] != -1 {
					m.setSlot(i, -1)
				}
			}
			if d := in.hi - in.lo; d > 16 {
				m.steps += int64(d / 4)
			}
			pc++
		case opAssert:
			switch in.akind {
			case aBegin:
				ok = pos == 0 || (in.ml && isLineTerm(rune(inp[pos-1])))
			case aEnd:
				ok = pos == n || (in.ml && isLineTerm(rune(inp[pos])))
			default:
				var a, b bool
				if in.ic && m.re.unicode {
					a, b = m.isWordIC(pos-1), m.isWordIC(pos)
				} else {
					a, b = m.isWord(pos-1), m.isWord(pos)
				}
				ok = (a != b) == (in.akind == aWordB)
			}
			if ok {
				pc++
			}
		case opBackref:
			var np int
			if np, ok = m.backref(in, pos); ok {
				pos = np
				pc++
			} else if m.err != nil {
				return -1
			}
		case opRepInit:
			m.setSlot(in.r, 0)
			pc++
		case opRepStart:
			cnt := m.slots[in.r]
			switch {
			case in.max >= 0 && cnt >= in.max:
				pc = in.x
			case cnt < in.min:
				pc++
			case in.greedy:
				m.push(bt{kind: btChoice, pc: int32(in.x), a: int32(pos)})
				pc++
			default:
				m.push(bt{kind: btChoice, pc: int32(pc + 1), a: int32(pos)})
				pc = in.x
			}
		case opRepEnter:
			m.setSlot(in.r+1, pos)
			for i := in.lo; i < in.hi; i++ {
				if m.slots[i] != -1 {
					m.setSlot(i, -1)
				}
			}
			if d := in.hi - in.lo; d > 16 {
				m.steps += int64(d / 4)
			}
			pc++
		case opRepEnd:
			cnt := m.slots[in.r]
			if cnt >= in.min && pos == m.slots[in.r+1] {
				ok = false
				break
			}
			if cnt < maxQuant {
				m.setSlot(in.r, cnt+1)
			}
			pc = in.x
		case opStar:
			sub := in.sub
			p := pos
			cnt := 0
			for cnt < in.min {
				np, good := m.matchOne(sub, p)
				if !good {
					break
				}
				p = np
				cnt++
				m.steps++
				if m.steps >= m.nextCheck && !m.poll() {
					return -1
				}
			}
			if cnt < in.min {
				ok = false
				break
			}
			if in.greedy {
				minPos := p
				for in.max < 0 || cnt < in.max {
					np, good := m.matchOne(sub, p)
					if !good {
						break
					}
					p = np
					cnt++
					m.steps++
					if m.steps >= m.nextCheck && !m.poll() {
						return -1
					}
				}
				if p != minPos {
					m.push(bt{kind: btStar, pc: int32(pc), a: int32(p), b: int32(minPos)})
				}
			} else {
				rem := -1
				if in.max >= 0 {
					rem = in.max - cnt
				}
				if rem != 0 {
					m.push(bt{kind: btStarLazy, pc: int32(pc), a: int32(p), b: int32(rem)})
				}
			}
			pos = p
			pc++
		case opLookStart:
			if len(m.stack) > 0 {
				m.stack = append(m.stack, bt{kind: btRestore, a: int32(in.r), b: int32(m.slots[in.r])})
			}
			k := btLookPos
			if in.neg {
				k = btLookNeg
			}
			m.push(bt{kind: k, pc: int32(in.x), a: int32(pos)})
			m.slots[in.r] = len(m.stack) - 1
			pc++
		case opLookEnd:
			idx := m.slots[in.r]
			if !in.neg {
				pos = int(m.stack[idx].a)
				j := idx
				for i := idx + 1; i < len(m.stack); i++ {
					if m.stack[i].kind == btRestore {
						m.stack[j] = m.stack[i]
						j++
					}
				}
				m.stack = m.stack[:j]
				pc++
			} else {
				for len(m.stack) > idx {
					e := m.stack[len(m.stack)-1]
					m.stack = m.stack[:len(m.stack)-1]
					if e.kind == btRestore {
						m.slots[e.a] = int(e.b)
					}
				}
				ok = false
			}
		case opFail:
			ok = false
		}
		if ok {
			continue
		}
		// Backtrack.
		resumed := false
		for len(m.stack) > 0 && !resumed {
			m.steps++
			top := len(m.stack) - 1
			e := &m.stack[top]
			switch e.kind {
			case btChoice:
				pc, pos = int(e.pc), int(e.a)
				m.stack = m.stack[:top]
				resumed = true
			case btRestore:
				m.slots[e.a] = int(e.b)
				m.stack = m.stack[:top]
			case btLookPos:
				m.stack = m.stack[:top]
			case btLookNeg:
				pc, pos = int(e.pc), int(e.a)
				m.stack = m.stack[:top]
				resumed = true
			case btStar:
				star := &prog[e.pc]
				p := int(e.a)
				lim := int(e.b)
				for {
					if star.back {
						if m.re.unicode && p+2 <= lim && isHigh(rune(inp[p])) && isLow(rune(inp[p+1])) {
							p += 2
						} else {
							p++
						}
					} else {
						if m.re.unicode && p-2 >= lim && isLow(rune(inp[p-1])) && isHigh(rune(inp[p-2])) {
							p -= 2
						} else {
							p--
						}
					}
					if p == lim {
						break
					}
					if star.follow != nil {
						if _, good := m.matchOne(star.follow, p); good {
							break
						}
					} else if fs := star.followSet; fs == nil || fs.match(rune(inp[p])) {
						break
					}
					m.steps++
					if m.steps >= m.nextCheck && !m.poll() {
						return -1
					}
				}
				pc = int(e.pc) + 1
				pos = p
				if p == int(e.b) {
					m.stack = m.stack[:top]
				} else {
					e.a = int32(p)
				}
				resumed = true
			case btStarLazy:
				star := &prog[e.pc]
				np, good := m.matchOne(star.sub, int(e.a))
				if !good {
					m.stack = m.stack[:top]
					continue
				}
				pc = int(e.pc) + 1
				pos = np
				if e.b > 0 {
					e.b--
				}
				if e.b == 0 {
					m.stack = m.stack[:top]
				} else {
					e.a = int32(np)
				}
				resumed = true
			}
		}
		if !resumed {
			return -1
		}
	}
}

// matchOneASCII matches a single-character instruction at pos against
// m.inputASCII (all bytes < 0x80), returning the new position.
func (m *machine) matchOneASCII(in *inst, pos int) (int, bool) {
	inp := m.inputASCII
	var b byte
	if in.back {
		if pos <= 0 {
			return pos, false
		}
		b = inp[pos-1]
	} else {
		if pos >= len(inp) {
			return pos, false
		}
		b = inp[pos]
	}
	var ok bool
	switch in.op {
	case opChar:
		ok = rune(b) == in.c
	case opCharSet:
		ok = (b | 0x20) == in.asciiFold
	case opClass:
		ok = in.cls.asciiMask[b>>6]&(1<<(b&63)) != 0
	case opAny:
		ok = true
	case opDot:
		ok = !isLineTermASCII(b)
	}
	if !ok {
		return pos, false
	}
	if in.back {
		return pos - 1, true
	}
	return pos + 1, true
}

// skipStarASCII advances from start up to lim while forward single-character
// instruction sub matches m.inputASCII[p], updating m.steps and polling limits.
func (m *machine) skipStarASCII(sub *inst, start, lim int) int {
	inp := m.inputASCII
	p := start
	switch sub.op {
	case opClass:
		mask := &sub.cls.asciiMask
		for p < lim {
			chunk := lim
			if chunk-p > checkEvery {
				chunk = p + checkEvery
			}
			sp := p
			for p < chunk && mask[inp[p]>>6]&(1<<(inp[p]&63)) != 0 {
				p++
			}
			m.steps += int64(p - sp)
			if m.steps >= m.nextCheck && !m.poll() {
				return p
			}
			if p < chunk {
				break
			}
		}
	case opChar:
		if sub.c >= 128 {
			return p
		}
		ch := byte(sub.c)
		for p < lim {
			chunk := lim
			if chunk-p > checkEvery {
				chunk = p + checkEvery
			}
			sp := p
			for p < chunk && inp[p] == ch {
				p++
			}
			m.steps += int64(p - sp)
			if m.steps >= m.nextCheck && !m.poll() {
				return p
			}
			if p < chunk {
				break
			}
		}
	case opCharSet:
		fold := sub.asciiFold
		if fold == 0 {
			return p
		}
		for p < lim {
			chunk := lim
			if chunk-p > checkEvery {
				chunk = p + checkEvery
			}
			sp := p
			for p < chunk && (inp[p]|0x20) == fold {
				p++
			}
			m.steps += int64(p - sp)
			if m.steps >= m.nextCheck && !m.poll() {
				return p
			}
			if p < chunk {
				break
			}
		}
	case opAny:
		p = lim
		m.steps += int64(p - start)
		if m.steps >= m.nextCheck && !m.poll() {
			return p
		}
	case opDot:
		for p < lim {
			chunk := lim
			if chunk-p > checkEvery {
				chunk = p + checkEvery
			}
			sp := p
			for p < chunk && inp[p] != '\n' && inp[p] != '\r' {
				p++
			}
			m.steps += int64(p - sp)
			if m.steps >= m.nextCheck && !m.poll() {
				return p
			}
			if p < chunk {
				break
			}
		}
	}
	return p
}

// backrefASCII matches a backreference on m.inputASCII (all bytes < 0x80),
// charging work to m.steps / m.poll() just like backref does on UTF-16.
func (m *machine) backrefASCII(in *inst, pos int) (int, bool) {
	s, e := -1, -1
	for _, g := range in.refs {
		if m.slots[2*g] >= 0 && m.slots[2*g+1] >= 0 {
			s, e = m.slots[2*g], m.slots[2*g+1]
			break
		}
	}
	if s < 0 || e <= s {
		return pos, true
	}
	inp := m.inputASCII
	l := e - s
	var start int
	if in.back {
		start = pos - l
		if start < 0 {
			return pos, false
		}
	} else {
		start = pos
		if l > len(inp)-start {
			return pos, false
		}
	}
	if !in.ic {
		if l <= 256 {
			m.steps += int64(l)
			if inp[s:e] != inp[start:start+l] {
				return pos, false
			}
		} else {
			for k := 0; k < l; {
				chunk := 256
				if l-k < chunk {
					chunk = l - k
				}
				m.steps += int64(chunk)
				if m.steps >= m.nextCheck && !m.poll() {
					return pos, false
				}
				if inp[s+k:s+k+chunk] != inp[start+k:start+k+chunk] {
					return pos, false
				}
				k += chunk
			}
		}
	} else {
		// On ASCII bytes (< 0x80), both legacy and unicode canonicalization
		// equate only 'A'..'Z' with 'a'..'z' (non-ASCII folds like U+017F
		// and U+212A cannot appear in ASCII input).
		for k := 0; k < l; k++ {
			n := k + 1
			if n&255 == 0 {
				m.steps += 256
				if m.steps >= m.nextCheck && !m.poll() {
					return pos, false
				}
			}
			a, b := inp[s+k], inp[start+k]
			if a != b {
				la := a | 0x20
				if la != b|0x20 || la < 'a' || la > 'z' {
					m.steps += int64(n & 255)
					return pos, false
				}
			}
		}
		m.steps += int64(l & 255)
	}
	if in.back {
		return start, true
	}
	return start + l, true
}

// runASCII attempts a match starting exactly at start on m.inputASCII
// (all bytes < 0x80). It returns the end position, or -1.
func (m *machine) runASCII(start int) int {
	prog := m.re.prog
	for i := range m.slots {
		m.slots[i] = -1
	}
	m.stack = m.stack[:0]
	pc, pos := 0, start
	inp := m.inputASCII
	n := len(inp)
	for {
		m.steps++
		if m.steps >= m.nextCheck && !m.poll() {
			return -1
		}
		in := &prog[pc]
		ok := true
		switch in.op {
		case opMatch:
			return pos
		case opChar:
			if !in.back {
				if pos < n && rune(inp[pos]) == in.c {
					pos++
					pc++
				} else {
					ok = false
				}
			} else {
				if pos > 0 && rune(inp[pos-1]) == in.c {
					pos--
					pc++
				} else {
					ok = false
				}
			}
		case opCharSet:
			if !in.back {
				if pos < n && (inp[pos]|0x20) == in.asciiFold {
					pos++
					pc++
				} else {
					ok = false
				}
			} else {
				if pos > 0 && (inp[pos-1]|0x20) == in.asciiFold {
					pos--
					pc++
				} else {
					ok = false
				}
			}
		case opClass:
			if !in.back {
				if pos < n && in.cls.matchASCII(inp[pos]) {
					pos++
					pc++
				} else {
					ok = false
				}
			} else {
				if pos > 0 && in.cls.matchASCII(inp[pos-1]) {
					pos--
					pc++
				} else {
					ok = false
				}
			}
		case opAny:
			if !in.back {
				if pos < n {
					pos++
					pc++
				} else {
					ok = false
				}
			} else {
				if pos > 0 {
					pos--
					pc++
				} else {
					ok = false
				}
			}
		case opDot:
			if !in.back {
				if pos < n && !isLineTermASCII(inp[pos]) {
					pos++
					pc++
				} else {
					ok = false
				}
			} else {
				if pos > 0 && !isLineTermASCII(inp[pos-1]) {
					pos--
					pc++
				} else {
					ok = false
				}
			}
		case opStr:
			if in.asciiStr == "" {
				ok = false
				break
			}
			l := len(in.asciiStr)
			st := pos
			if in.back {
				st = pos - l
			}
			if st < 0 || l > n-st {
				ok = false
				break
			}
			if l <= 256 {
				m.steps += int64(l)
				if inp[st:st+l] != in.asciiStr {
					ok = false
					break
				}
			} else {
				for k := 0; k < l; {
					chunk := 256
					if l-k < chunk {
						chunk = l - k
					}
					m.steps += int64(chunk)
					if m.steps >= m.nextCheck && !m.poll() {
						return -1
					}
					if inp[st+k:st+k+chunk] != in.asciiStr[k:k+chunk] {
						ok = false
						break
					}
					k += chunk
				}
				if !ok {
					break
				}
			}
			if in.back {
				pos = st
			} else {
				pos = st + l
			}
			pc++
		case opSplit:
			if g := in.guard; g != nil && (pos >= n || !g.matchASCII(inp[pos])) {
				pc = in.y
				break
			}
			m.push(bt{kind: btChoice, pc: int32(in.y), a: int32(pos)})
			pc = in.x
		case opJmp:
			pc = in.x
		case opSave:
			m.setSlot(in.r, pos)
			pc++
		case opClear:
			for i := in.lo; i < in.hi; i++ {
				if m.slots[i] != -1 {
					m.setSlot(i, -1)
				}
			}
			if d := in.hi - in.lo; d > 16 {
				m.steps += int64(d / 4)
			}
			pc++
		case opAssert:
			switch in.akind {
			case aBegin:
				ok = pos == 0 || (in.ml && isLineTermASCII(inp[pos-1]))
			case aEnd:
				ok = pos == n || (in.ml && isLineTermASCII(inp[pos]))
			default:
				a := pos > 0 && isWordASCII(inp[pos-1])
				b := pos < n && isWordASCII(inp[pos])
				ok = (a != b) == (in.akind == aWordB)
			}
			if ok {
				pc++
			}
		case opBackref:
			var np int
			if np, ok = m.backrefASCII(in, pos); ok {
				pos = np
				pc++
			} else if m.err != nil {
				return -1
			}
		case opRepInit:
			m.setSlot(in.r, 0)
			pc++
		case opRepStart:
			cnt := m.slots[in.r]
			switch {
			case in.max >= 0 && cnt >= in.max:
				pc = in.x
			case cnt < in.min:
				pc++
			case in.greedy:
				m.push(bt{kind: btChoice, pc: int32(in.x), a: int32(pos)})
				pc++
			default:
				m.push(bt{kind: btChoice, pc: int32(pc + 1), a: int32(pos)})
				pc = in.x
			}
		case opRepEnter:
			m.setSlot(in.r+1, pos)
			for i := in.lo; i < in.hi; i++ {
				if m.slots[i] != -1 {
					m.setSlot(i, -1)
				}
			}
			if d := in.hi - in.lo; d > 16 {
				m.steps += int64(d / 4)
			}
			pc++
		case opRepEnd:
			cnt := m.slots[in.r]
			if cnt >= in.min && pos == m.slots[in.r+1] {
				ok = false
				break
			}
			if cnt < maxQuant {
				m.setSlot(in.r, cnt+1)
			}
			pc = in.x
		case opStar:
			sub := in.sub
			if !in.back {
				if in.min > n-pos {
					ok = false
					break
				}
				minEnd := pos + in.min
				var lim int
				if in.greedy {
					if in.max < 0 || in.max > n-pos {
						lim = n
					} else {
						lim = pos + in.max
					}
				} else {
					lim = minEnd
				}
				p := m.skipStarASCII(sub, pos, lim)
				if m.err != nil {
					return -1
				}
				if p < minEnd {
					ok = false
					break
				}
				if in.greedy {
					if p != minEnd {
						m.push(bt{kind: btStar, pc: int32(pc), a: int32(p), b: int32(minEnd)})
					}
				} else {
					rem := -1
					if in.max >= 0 {
						rem = in.max - (p - pos)
					}
					if rem != 0 {
						m.push(bt{kind: btStarLazy, pc: int32(pc), a: int32(p), b: int32(rem)})
					}
				}
				pos = p
				pc++
				break
			}
			p := pos
			cnt := 0
			for cnt < in.min {
				np, good := m.matchOneASCII(sub, p)
				if !good {
					break
				}
				p = np
				cnt++
				m.steps++
				if m.steps >= m.nextCheck && !m.poll() {
					return -1
				}
			}
			if cnt < in.min {
				ok = false
				break
			}
			if in.greedy {
				minPos := p
				for in.max < 0 || cnt < in.max {
					np, good := m.matchOneASCII(sub, p)
					if !good {
						break
					}
					p = np
					cnt++
					m.steps++
					if m.steps >= m.nextCheck && !m.poll() {
						return -1
					}
				}
				if p != minPos {
					m.push(bt{kind: btStar, pc: int32(pc), a: int32(p), b: int32(minPos)})
				}
			} else {
				rem := -1
				if in.max >= 0 {
					rem = in.max - cnt
				}
				if rem != 0 {
					m.push(bt{kind: btStarLazy, pc: int32(pc), a: int32(p), b: int32(rem)})
				}
			}
			pos = p
			pc++
		case opLookStart:
			if len(m.stack) > 0 {
				m.stack = append(m.stack, bt{kind: btRestore, a: int32(in.r), b: int32(m.slots[in.r])})
			}
			k := btLookPos
			if in.neg {
				k = btLookNeg
			}
			m.push(bt{kind: k, pc: int32(in.x), a: int32(pos)})
			m.slots[in.r] = len(m.stack) - 1
			pc++
		case opLookEnd:
			idx := m.slots[in.r]
			if !in.neg {
				pos = int(m.stack[idx].a)
				j := idx
				for i := idx + 1; i < len(m.stack); i++ {
					if m.stack[i].kind == btRestore {
						m.stack[j] = m.stack[i]
						j++
					}
				}
				m.stack = m.stack[:j]
				pc++
			} else {
				for len(m.stack) > idx {
					e := m.stack[len(m.stack)-1]
					m.stack = m.stack[:len(m.stack)-1]
					if e.kind == btRestore {
						m.slots[e.a] = int(e.b)
					}
				}
				ok = false
			}
		case opFail:
			ok = false
		}
		if ok {
			continue
		}
		// Backtrack.
		resumed := false
		for len(m.stack) > 0 && !resumed {
			m.steps++
			top := len(m.stack) - 1
			e := &m.stack[top]
			switch e.kind {
			case btChoice:
				pc, pos = int(e.pc), int(e.a)
				m.stack = m.stack[:top]
				resumed = true
			case btRestore:
				m.slots[e.a] = int(e.b)
				m.stack = m.stack[:top]
			case btLookPos:
				m.stack = m.stack[:top]
			case btLookNeg:
				pc, pos = int(e.pc), int(e.a)
				m.stack = m.stack[:top]
				resumed = true
			case btStar:
				star := &prog[e.pc]
				p := int(e.a)
				lim := int(e.b)
				if star.back {
					if star.follow == nil {
						p++
					} else {
						for {
							p++
							if p == lim {
								break
							}
							if _, good := m.matchOneASCII(star.follow, p); good {
								break
							}
							m.steps++
							if m.steps >= m.nextCheck && !m.poll() {
								return -1
							}
						}
					}
				} else if f := star.follow; f != nil {
					switch f.op {
					case opChar:
						if f.c >= 128 {
							m.steps += int64(p - lim)
							p = lim
							if m.steps >= m.nextCheck && !m.poll() {
								return -1
							}
						} else {
							ch := byte(f.c)
							for {
								p--
								if p == lim || inp[p] == ch {
									break
								}
								m.steps++
								if m.steps >= m.nextCheck && !m.poll() {
									return -1
								}
							}
						}
					case opCharSet:
						fold := f.asciiFold
						if fold == 0 {
							m.steps += int64(p - lim)
							p = lim
							if m.steps >= m.nextCheck && !m.poll() {
								return -1
							}
						} else {
							for {
								p--
								if p == lim || (inp[p]|0x20) == fold {
									break
								}
								m.steps++
								if m.steps >= m.nextCheck && !m.poll() {
									return -1
								}
							}
						}
					case opClass:
						mask := &f.cls.asciiMask
						for {
							p--
							if p == lim || mask[inp[p]>>6]&(1<<(inp[p]&63)) != 0 {
								break
							}
							m.steps++
							if m.steps >= m.nextCheck && !m.poll() {
								return -1
							}
						}
					default:
						for {
							p--
							if p == lim {
								break
							}
							if _, good := m.matchOneASCII(f, p); good {
								break
							}
							m.steps++
							if m.steps >= m.nextCheck && !m.poll() {
								return -1
							}
						}
					}
				} else if fs := star.followSet; fs != nil {
					mask := &fs.asciiMask
					for {
						p--
						if p == lim || mask[inp[p]>>6]&(1<<(inp[p]&63)) != 0 {
							break
						}
						m.steps++
						if m.steps >= m.nextCheck && !m.poll() {
							return -1
						}
					}
				} else {
					p--
				}
				pc = int(e.pc) + 1
				pos = p
				if p == lim {
					m.stack = m.stack[:top]
				} else {
					e.a = int32(p)
				}
				resumed = true
			case btStarLazy:
				star := &prog[e.pc]
				np, good := m.matchOneASCII(star.sub, int(e.a))
				if !good {
					m.stack = m.stack[:top]
					continue
				}
				pc = int(e.pc) + 1
				pos = np
				if e.b > 0 {
					e.b--
				}
				if e.b == 0 {
					m.stack = m.stack[:top]
				} else {
					e.a = int32(np)
				}
				resumed = true
			}
		}
		if !resumed {
			return -1
		}
	}
}
