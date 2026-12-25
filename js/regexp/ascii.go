package regexp

import (
	"context"
	"math/bits"
	"strings"
)

const (
	asciiFirstMask uint8 = iota
	asciiFirst1
	asciiFirst2
	asciiFirst2Fold
)

const (
	asciiFilterMaxBranches = 32
	asciiFilterMaxLen      = 32
	asciiPollStride        = 1 << 16
)

type asciiBranch struct {
	steps [][4]uint64
}

// asciiFilter is a 2-byte Wu-Manber / Horspool shift filter built from the
// leading fixed-width ASCII character steps of every top-level branch.
// When pureMatch is true (no captures, assertions, or variable tails),
// branches covers the entire pattern and matches can be verified inline
// without invoking the VM.
type asciiFilter struct {
	minLen    int
	pureMatch bool
	shift     [1024]uint8
	branches  []asciiBranch
}

func (re *Regexp) initASCII(c *compiler, root *node) {
	if re.ncap == 0 {
		if lit, ok := c.pureASCIILiteral(root); ok {
			re.pureLiteral = lit
			re.asciiPrefix = lit
			return
		}
	}
	if len(re.prefix) > 0 {
		b := make([]byte, len(re.prefix))
		for i, u := range re.prefix {
			if u >= 128 {
				re.asciiImpossible = true
				return
			}
			b[i] = byte(u)
		}
		re.asciiPrefix = string(b)
	}
	if re.firstSet != nil {
		m0, m1 := re.firstSet.asciiMask[0], re.firstSet.asciiMask[1]
		cnt := bits.OnesCount64(m0) + bits.OnesCount64(m1)
		switch cnt {
		case 0:
			re.asciiImpossible = true
			return
		case 1:
			re.asciiFirstKind = asciiFirst1
			if m0 != 0 {
				re.asciiFirstB0 = byte(bits.TrailingZeros64(m0))
			} else {
				re.asciiFirstB0 = byte(64 + bits.TrailingZeros64(m1))
			}
		case 2:
			var b0, b1 byte
			if bits.OnesCount64(m0) == 2 {
				b0 = byte(bits.TrailingZeros64(m0))
				b1 = byte(bits.TrailingZeros64(m0 & (m0 - 1)))
			} else if bits.OnesCount64(m1) == 2 {
				b0 = byte(64 + bits.TrailingZeros64(m1))
				b1 = byte(64 + bits.TrailingZeros64(m1&(m1-1)))
			} else {
				b0 = byte(bits.TrailingZeros64(m0))
				b1 = byte(64 + bits.TrailingZeros64(m1))
			}
			re.asciiFirstB0, re.asciiFirstB1 = b0, b1
			if (b0^b1) == 0x20 && (b0&0x20) == 0 {
				re.asciiFirstKind = asciiFirst2Fold
			} else {
				re.asciiFirstKind = asciiFirst2
			}
		}
	}
	if !re.anchored && len(re.asciiPrefix) < 2 {
		f, impossible := buildASCIIFilter(c, root, re.ncap)
		if impossible {
			re.asciiImpossible = true
			return
		}
		re.asciiFilter = f
	}
}

func asciiStepMask(c *compiler, n *node) ([4]uint64, bool) {
	var mask [4]uint64
	si := c.singleInst(n, false)
	if si == nil {
		return mask, false
	}
	switch si.op {
	case opChar:
		if si.c >= 0 && si.c < 128 {
			mask[si.c>>6] |= 1 << (uint(si.c) & 63)
		}
	case opCharSet:
		if si.asciiFold != 0 {
			lo := si.asciiFold
			hi := lo - 0x20
			mask[lo>>6] |= 1 << (lo & 63)
			mask[hi>>6] |= 1 << (hi & 63)
		}
	case opClass:
		mask = si.cls.asciiMask
	case opAny:
		mask[0] = ^uint64(0)
		mask[1] = ^uint64(0)
	case opDot:
		mask[0] = ^uint64(0) &^ ((uint64(1) << '\n') | (uint64(1) << '\r'))
		mask[1] = ^uint64(0)
	default:
		return mask, false
	}
	return mask, true
}

func fold5Mask(s [4]uint64) uint32 {
	return uint32(s[0] | (s[0] >> 32) | s[1] | (s[1] >> 32))
}

func extractBranchSteps(c *compiler, n *node) (steps [][4]uint64, exact bool, impossible bool) {
	exact = true
	var walk func(n *node, depth int) bool
	walk = func(n *node, depth int) bool {
		if depth > 32 {
			exact = false
			return false
		}
		switch n.kind {
		case nEmpty:
			return true
		case nAssert, nLook:
			// Zero-width assertions do not advance pos, so later steps still
			// align at the same byte offset, but this branch needs the VM.
			exact = false
			return true
		case nGroup:
			exact = false
			return walk(n.kids[0], depth+1)
		case nSeq:
			for _, k := range n.kids {
				if !walk(k, depth+1) {
					exact = false
					return false
				}
			}
			return true
		case nRepeat:
			if n.max == 0 {
				return true
			}
			if n.min == 0 {
				exact = false
				return false
			}
			mask, ok := asciiStepMask(c, n.kids[0])
			if !ok {
				exact = false
				return false
			}
			if mask[0] == 0 && mask[1] == 0 {
				impossible = true
				return false
			}
			count := n.min
			fixed := n.max == n.min
			if !fixed {
				exact = false
			}
			if len(steps)+count > asciiFilterMaxLen {
				count = asciiFilterMaxLen - len(steps)
				exact = false
				fixed = false
			}
			for i := 0; i < count; i++ {
				steps = append(steps, mask)
			}
			return fixed
		default:
			mask, ok := asciiStepMask(c, n)
			if !ok {
				exact = false
				return false
			}
			if mask[0] == 0 && mask[1] == 0 {
				impossible = true
				return false
			}
			if len(steps) >= asciiFilterMaxLen {
				exact = false
				return false
			}
			steps = append(steps, mask)
			return true
		}
	}
	walk(n, 0)
	return steps, exact, impossible
}

func buildASCIIFilter(c *compiler, root *node, ncap int) (*asciiFilter, bool) {
	var altNodes []*node
	hasGroups := ncap > 0
	var collectAlts func(n *node, depth int) bool
	collectAlts = func(n *node, depth int) bool {
		if depth > 32 {
			return false
		}
		switch n.kind {
		case nAlt:
			for _, k := range n.kids {
				if !collectAlts(k, depth+1) {
					return false
				}
			}
			return true
		case nGroup:
			hasGroups = true
			return collectAlts(n.kids[0], depth+1)
		case nSeq:
			var sole *node
			for _, k := range n.kids {
				if k.kind == nEmpty {
					continue
				}
				if sole != nil {
					if len(altNodes) >= asciiFilterMaxBranches {
						return false
					}
					altNodes = append(altNodes, n)
					return true
				}
				sole = k
			}
			if sole == nil {
				if len(altNodes) >= asciiFilterMaxBranches {
					return false
				}
				altNodes = append(altNodes, n)
				return true
			}
			return collectAlts(sole, depth+1)
		default:
			if len(altNodes) >= asciiFilterMaxBranches {
				return false
			}
			altNodes = append(altNodes, n)
			return true
		}
	}
	if !collectAlts(root, 0) || len(altNodes) == 0 {
		return nil, false
	}

	branches := make([]asciiBranch, 0, len(altNodes))
	allExact := !hasGroups
	minLen := asciiFilterMaxLen + 1
	for _, bn := range altNodes {
		steps, exact, imp := extractBranchSteps(c, bn)
		if imp {
			continue
		}
		if len(steps) < 2 {
			return nil, false
		}
		if len(steps) < minLen {
			minLen = len(steps)
		}
		if !exact {
			allExact = false
		}
		branches = append(branches, asciiBranch{steps: steps})
	}
	if len(branches) == 0 {
		return nil, true
	}

	f := &asciiFilter{
		minLen:    minLen,
		pureMatch: allExact,
	}
	defShift := uint8(minLen - 1)
	for i := range f.shift {
		f.shift[i] = defShift
	}
	for i := range branches {
		steps := branches[i].steps
		for j := 0; j <= minLen-2; j++ {
			dist := uint8((minLen - 2) - j)
			m0 := fold5Mask(steps[j])
			m1 := fold5Mask(steps[j+1])
			for w0 := m0; w0 != 0; w0 &= w0 - 1 {
				base := bits.TrailingZeros32(w0) << 5
				for w1 := m1; w1 != 0; w1 &= w1 - 1 {
					idx := base | bits.TrailingZeros32(w1)
					if dist < f.shift[idx] {
						f.shift[idx] = dist
					}
				}
			}
		}
	}
	zeros := 0
	for _, s := range f.shift {
		if s == 0 {
			zeros++
		}
	}
	if zeros > 256 || (!f.pureMatch && minLen == 2 && zeros > 128) {
		return nil, false
	}
	if f.pureMatch {
		f.branches = branches
	}
	return f, false
}

func (f *asciiFilter) matchAt(input string, pos int) int {
	n := len(input)
	for i := range f.branches {
		steps := f.branches[i].steps
		if len(steps) > n-pos {
			continue
		}
		matched := true
		for j := range steps {
			b := input[pos+j]
			if steps[j][b>>6]&(1<<(b&63)) == 0 {
				matched = false
				break
			}
		}
		if matched {
			return pos + len(steps)
		}
	}
	return -1
}

// ExecASCII runs the regexp on an ASCII string (all bytes < 0x80) starting
// at byte index start. It returns nil if there is no match (or if a limit was
// exceeded; use ExecASCIIErr to distinguish).
func (re *Regexp) ExecASCII(input string, start int) *Match {
	m, _ := re.execASCIINew(nil, input, start)
	return m
}

// ExecASCIIErr is like ExecASCII but reports ErrStepLimit, ErrBacktrackLimit,
// ErrInterrupted or ErrInputTooLong.
func (re *Regexp) ExecASCIIErr(input string, start int) (*Match, error) {
	return re.execASCIINew(nil, input, start)
}

// ExecASCIIContext is like ExecASCIIErr but also aborts with ErrInterrupted
// when ctx is done.
func (re *Regexp) ExecASCIIContext(ctx context.Context, input string, start int) (*Match, error) {
	return re.execASCIINew(ctx, input, start)
}

// ExecASCIIInto is like ExecASCIIErr but stores the result in dst (reusing
// its Indices storage) instead of allocating a Match. input must contain only
// ASCII bytes (< 0x80).
func (re *Regexp) ExecASCIIInto(dst *Match, input string, start int) (bool, error) {
	return re.execASCII(nil, input, start, dst)
}

func (re *Regexp) execASCIINew(ctx context.Context, input string, start int) (*Match, error) {
	m := &Match{}
	ok, err := re.execASCII(ctx, input, start, m)
	if !ok || err != nil {
		return nil, err
	}
	if len(re.named) > 0 {
		names := make(map[string]int, len(re.named))
		for _, nm := range re.named {
			names[nm] = m.GroupIndex(nm)
		}
		m.Names = names
	}
	return m, nil
}

func (re *Regexp) execASCII(ctx context.Context, input string, start int, dst *Match) (bool, error) {
	n := len(input)
	if n > MaxInputLength {
		return false, ErrInputTooLong
	}
	if start < 0 {
		start = 0
	}
	if start > n {
		return false, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ErrInterrupted
	}
	if re.asciiImpossible {
		return false, nil
	}
	if re.pureLiteral != "" {
		return re.execASCIIPureLiteral(ctx, input, start, dst)
	}
	if f := re.asciiFilter; f != nil && f.pureMatch && len(re.asciiPrefix) < 2 {
		return re.execASCIIPureFilter(ctx, f, input, start, dst)
	}
	m := re.getMachine()
	ok, err := re.searchASCII(m, ctx, input, start, dst)
	re.putMachine(m)
	return ok, err
}

func indexASCIIChunked(input, lit string, start int, steps *int64, limit int64, interrupt func() bool, ctx context.Context) (int, error) {
	l := len(lit)
	n := len(input)
	if l > n-start {
		return -1, nil
	}
	if limit > 0 && *steps > limit {
		return -1, ErrStepLimit
	}
	needChunk := (interrupt != nil || ctx != nil) && n-start > 1<<20
	if !needChunk && limit > 0 && int64(n-start) > limit-*steps {
		needChunk = true
	}
	if needChunk {
		chunk := 1 << 20
		if limit > 0 && limit < int64(chunk) {
			chunk = max(int(limit), 4096)
		}
		for pos := start; l <= n-pos; {
			if interrupt != nil && interrupt() {
				return -1, ErrInterrupted
			}
			if ctx != nil && ctx.Err() != nil {
				return -1, ErrInterrupted
			}
			end := pos + chunk + l - 1
			if end > n {
				end = n
			}
			var i int
			if l == 1 {
				i = strings.IndexByte(input[pos:end], lit[0])
			} else {
				i = strings.Index(input[pos:end], lit)
			}
			if i >= 0 {
				*steps += int64(i)
				if limit > 0 && *steps > limit {
					return -1, ErrStepLimit
				}
				return pos + i, nil
			}
			step := end - pos
			if end < n {
				step = chunk
			}
			*steps += int64(step)
			if limit > 0 && *steps > limit {
				return -1, ErrStepLimit
			}
			if end == n {
				break
			}
			pos += chunk
		}
		return -1, nil
	}
	var i int
	if l == 1 {
		i = strings.IndexByte(input[start:], lit[0])
	} else {
		i = strings.Index(input[start:], lit)
	}
	if i < 0 {
		*steps += int64(n - start)
		return -1, nil
	}
	*steps += int64(i)
	return start + i, nil
}

func (re *Regexp) execASCIIPureLiteral(ctx context.Context, input string, start int, dst *Match) (bool, error) {
	lit := re.pureLiteral
	l := len(lit)
	n := len(input)
	if l > n-start {
		return false, nil
	}
	if re.flags.Sticky {
		if input[start:start+l] == lit {
			re.fillMatch0(dst, start, start+l)
			return true, nil
		}
		return false, nil
	}
	var steps int64
	pos, err := indexASCIIChunked(input, lit, start, &steps, re.stepLimit, re.interrupt, ctx)
	if err != nil {
		return false, err
	}
	if pos < 0 {
		return false, nil
	}
	re.fillMatch0(dst, pos, pos+l)
	return true, nil
}

func (re *Regexp) execASCIIPureFilter(ctx context.Context, f *asciiFilter, input string, start int, dst *Match) (bool, error) {
	n := len(input)
	minL := f.minLen
	if minL > n || start > n-minL {
		return false, nil
	}
	lim := n - minL
	if re.flags.Sticky {
		if end := f.matchAt(input, start); end >= 0 {
			re.fillMatch0(dst, start, end)
			return true, nil
		}
		return false, nil
	}
	shift := &f.shift
	pos := start
	stride := asciiPollStride
	limit := re.stepLimit
	if limit > 0 && limit < int64(stride) {
		stride = max(int(limit), 4096)
	}
	lastPoll := pos
	nextPoll := pos + stride
	var steps int64
	interrupt := re.interrupt
	for pos <= lim {
		if pos >= nextPoll {
			steps += int64(pos - lastPoll)
			lastPoll = pos
			if limit > 0 && steps > limit {
				return false, ErrStepLimit
			}
			if interrupt != nil && interrupt() {
				return false, ErrInterrupted
			}
			if ctx != nil && ctx.Err() != nil {
				return false, ErrInterrupted
			}
			nextPoll = pos + stride
		}
		d := int(shift[((uint(input[pos+minL-2])&0x1f)<<5)|(uint(input[pos+minL-1])&0x1f)])
		if d != 0 {
			pos += d
			continue
		}
		if end := f.matchAt(input, pos); end >= 0 {
			re.fillMatch0(dst, pos, end)
			return true, nil
		}
		pos++
	}
	return false, nil
}

func (re *Regexp) searchASCII(m *machine, ctx context.Context, input string, start int, dst *Match) (bool, error) {
	n := len(input)
	m.inputASCII = input
	m.steps = 0
	m.nextCheck = checkEvery
	m.limit = re.stepLimit
	m.maxStack = re.stackLim
	m.interrupt = re.interrupt
	m.ctx = ctx
	m.err = nil
	sticky := re.flags.Sticky
	for pos := start; pos <= n; {
		if !sticky {
			if re.anchored {
				if pos != 0 {
					break
				}
				if len(re.asciiPrefix) > 0 {
					if len(re.asciiPrefix) > n || input[:len(re.asciiPrefix)] != re.asciiPrefix {
						break
					}
				} else if re.firstSet != nil && (n == 0 || !re.firstSet.matchASCII(input[0])) {
					break
				}
			} else if len(re.asciiPrefix) > 0 {
				var err error
				pos, err = indexASCIIChunked(input, re.asciiPrefix, pos, &m.steps, m.limit, m.interrupt, ctx)
				if err != nil {
					return false, err
				}
				if pos < 0 {
					break
				}
			} else if f := re.asciiFilter; f != nil {
				minL := f.minLen
				if minL > n || pos > n-minL {
					break
				}
				lim := n - minL
				shift := &f.shift
				p := pos
				stride := asciiPollStride
				if m.limit > 0 && m.limit < int64(stride) {
					stride = max(int(m.limit), 4096)
				}
				lastPoll := p
				nextPoll := p + stride
				for p <= lim {
					if p >= nextPoll {
						m.steps += int64(p - lastPoll)
						lastPoll = p
						if m.steps >= m.nextCheck && !m.poll() {
							return false, m.err
						}
						nextPoll = p + stride
					}
					d := int(shift[((uint(input[p+minL-2])&0x1f)<<5)|(uint(input[p+minL-1])&0x1f)])
					if d == 0 {
						break
					}
					p += d
				}
				m.steps += int64(p - lastPoll)
				if m.steps >= m.nextCheck && !m.poll() {
					return false, m.err
				}
				if p > lim {
					break
				}
				pos = p
			} else if re.firstSet != nil {
				startPos := pos
				switch re.asciiFirstKind {
				case asciiFirst1:
					b0 := re.asciiFirstB0
					needChunk := (m.interrupt != nil || ctx != nil) && n-pos > 1<<20
					if !needChunk && m.limit > 0 && int64(n-pos) > m.limit-m.steps {
						needChunk = true
					}
					if needChunk {
						chunk := 1 << 20
						if m.limit > 0 && m.limit < int64(chunk) {
							chunk = max(int(m.limit), 4096)
						}
						found := -1
						for p := pos; p < n; {
							if m.steps >= m.nextCheck && !m.poll() {
								return false, m.err
							}
							if m.interrupt != nil && m.interrupt() {
								return false, ErrInterrupted
							}
							if ctx != nil && ctx.Err() != nil {
								return false, ErrInterrupted
							}
							end := p + chunk
							if end > n {
								end = n
							}
							if i := strings.IndexByte(input[p:end], b0); i >= 0 {
								m.steps += int64(i)
								if m.steps >= m.nextCheck && !m.poll() {
									return false, m.err
								}
								found = p + i
								break
							}
							m.steps += int64(end - p)
							if m.steps >= m.nextCheck && !m.poll() {
								return false, m.err
							}
							p = end
						}
						if found < 0 {
							pos = n
						} else {
							pos = found
						}
					} else if i := strings.IndexByte(input[pos:], b0); i < 0 {
						m.steps += int64(n - pos)
						pos = n
					} else {
						m.steps += int64(i)
						pos += i
					}
				case asciiFirst2Fold:
					b := re.asciiFirstB1
					stride := asciiPollStride
					if m.limit > 0 && m.limit < int64(stride) {
						stride = max(int(m.limit), 4096)
					}
					for pos < n {
						chunk := n
						if chunk-pos > stride {
							chunk = pos + stride
						}
						sp := pos
						for pos < chunk && (input[pos]|0x20) != b {
							pos++
						}
						m.steps += int64(pos - sp)
						if pos < chunk {
							break
						}
						if m.steps >= m.nextCheck && !m.poll() {
							return false, m.err
						}
						if pos < n {
							if m.interrupt != nil && m.interrupt() {
								return false, ErrInterrupted
							}
							if ctx != nil && ctx.Err() != nil {
								return false, ErrInterrupted
							}
						}
					}
				case asciiFirst2:
					b0, b1 := re.asciiFirstB0, re.asciiFirstB1
					stride := asciiPollStride
					if m.limit > 0 && m.limit < int64(stride) {
						stride = max(int(m.limit), 4096)
					}
					for pos < n {
						chunk := n
						if chunk-pos > stride {
							chunk = pos + stride
						}
						sp := pos
						for pos < chunk && input[pos] != b0 && input[pos] != b1 {
							pos++
						}
						m.steps += int64(pos - sp)
						if pos < chunk {
							break
						}
						if m.steps >= m.nextCheck && !m.poll() {
							return false, m.err
						}
						if pos < n {
							if m.interrupt != nil && m.interrupt() {
								return false, ErrInterrupted
							}
							if ctx != nil && ctx.Err() != nil {
								return false, ErrInterrupted
							}
						}
					}
				default:
					mask := &re.firstSet.asciiMask
					stride := asciiPollStride
					if m.limit > 0 && m.limit < int64(stride) {
						stride = max(int(m.limit), 4096)
					}
					for pos < n {
						chunk := n
						if chunk-pos > stride {
							chunk = pos + stride
						}
						sp := pos
						for pos < chunk && mask[input[pos]>>6]&(1<<(input[pos]&63)) == 0 {
							pos++
						}
						m.steps += int64(pos - sp)
						if pos < chunk {
							break
						}
						if m.steps >= m.nextCheck && !m.poll() {
							return false, m.err
						}
						if pos < n {
							if m.interrupt != nil && m.interrupt() {
								return false, ErrInterrupted
							}
							if ctx != nil && ctx.Err() != nil {
								return false, ErrInterrupted
							}
						}
					}
				}
				if pos > startPos && m.steps >= m.nextCheck && !m.poll() {
					return false, m.err
				}
				if pos >= n {
					break
				}
			}
		}
		end := m.runASCII(pos)
		if m.err != nil {
			return false, m.err
		}
		if end >= 0 {
			re.fillMatch(dst, m, pos, end)
			return true, nil
		}
		if sticky {
			break
		}
		if ls := re.leadStar; ls != nil {
			e := m.skipStarASCII(ls.sub, pos, n)
			if m.err != nil {
				return false, m.err
			}
			pos = e
		}
		pos++
		m.steps++
		if m.steps >= m.nextCheck && !m.poll() {
			return false, m.err
		}
	}
	return false, nil
}
