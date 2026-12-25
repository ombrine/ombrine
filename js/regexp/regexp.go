// Package regexp implements ECMAScript (ES2024, plus ES2025 duplicate
// named groups and pattern modifiers) regular expressions over UTF-16
// code units, using a backtracking VM with an explicit stack.
package regexp

import (
	"context"
	"sync/atomic"
)

// DefaultStepLimit is the step budget applied to newly compiled regexps.
// A step is roughly one VM instruction or backtrack. <= 0 means unlimited.
var DefaultStepLimit int64 = 200_000_000

// DefaultStackLimit bounds the backtrack stack (in entries of 16 bytes).
var DefaultStackLimit = 1 << 23

// MaxPatternLength is the longest pattern (in code units) Compile accepts.
const MaxPatternLength = 1 << 18

// MaxInputLength is the longest input Exec accepts.
const MaxInputLength = 1<<31 - 2

// Regexp is a compiled regular expression. It is safe for concurrent use
// by multiple goroutines, except that SetStepLimit and SetInterrupt must
// not be called concurrently with matching.
type Regexp struct {
	source    []uint16
	flags     Flags
	prog      []inst
	nslots    int
	ncap      int
	names     []string // per group index; names[0] == ""
	named     []string // distinct names in order of first appearance
	nameIdx   map[string][]int
	unicode   bool
	stepLimit int64
	stackLim  int
	interrupt func() bool
	prefix    []uint16
	prefixLPS []int32
	firstSet  *classMatcher
	anchored  bool
	// leadStar is the program's first instruction when it is a forward
	// unbounded single-character loop (see search).
	leadStar *inst
	// Precomputed ASCII fast-path metadata (used by ExecASCII*).
	pureLiteral     string
	asciiPrefix     string
	asciiImpossible bool
	asciiFilter     *asciiFilter
	asciiFirstKind  uint8
	asciiFirstB0    byte
	asciiFirstB1    byte
	// spare is a cached matcher (most uses are single-threaded, so one
	// cached machine avoids sync.Pool overhead; concurrent callers
	// allocate their own).
	spare atomic.Pointer[machine]
	aux   atomic.Pointer[any]
}

// Match is the result of a successful Exec.
type Match struct {
	// Indices[i] is [start, end) of group i in code units; group 0 is the
	// whole match. Unmatched groups are [-1, -1].
	Indices [][2]int
	// Names maps each group name to its group index. With duplicate named
	// groups (in different alternatives) it maps to the group that
	// participated, or the first such group if none did. ExecInto leaves
	// it nil; use GroupIndex.
	Names map[string]int

	re *Regexp
}

// GroupIndex returns the group index for a group name (with duplicate
// named groups, the group that participated, or the first such group),
// or -1 if the regexp has no group of that name.
func (m *Match) GroupIndex(name string) int {
	if m.Names != nil {
		if g, ok := m.Names[name]; ok {
			return g
		}
		return -1
	}
	if m.re == nil {
		return -1
	}
	return m.re.GroupIndexOf(m.Indices, name)
}

// GroupIndexOf is Match.GroupIndex for a match given by its Indices.
func (re *Regexp) GroupIndexOf(indices [][2]int, name string) int {
	gs := re.nameIdx[name]
	if len(gs) == 0 {
		return -1
	}
	for _, g := range gs {
		if g < len(indices) && indices[g][0] >= 0 {
			return g
		}
	}
	return gs[0]
}

// Compile parses and compiles a pattern given as UTF-16 code units.
func Compile(pattern []uint16, flags Flags) (*Regexp, error) {
	if flags.Unicode && flags.UnicodeSets {
		return nil, &SyntaxError{Message: "Invalid regular expression flags", Pattern: ToString(pattern), Flags: flags.String()}
	}
	if len(pattern) > MaxPatternLength {
		// Parsing is linear but not interruptible; refuse absurd patterns
		// (the source is not echoed back, it would only bloat the error).
		return nil, &SyntaxError{Message: "Regular expression too large", Flags: flags.String()}
	}
	res, err := parse(pattern, flags)
	if err != nil {
		if se, ok := err.(*SyntaxError); ok {
			se.Pattern = ToString(pattern)
			se.Flags = flags.String()
		}
		return nil, err
	}
	uni := flags.Unicode || flags.UnicodeSets
	c := &compiler{unicode: uni, nslots: 2 * (res.ncap + 1)}
	c.comp(res.root, false)
	c.emit(inst{op: opMatch})
	if n := len(c.prog); cap(c.prog)-n > n/8 {
		// the program is kept as long as the script's code: give back
		// what append over-allocated (before linkFollow, which makes
		// instructions point to each other)
		c.prog = append(make([]inst, 0, n), c.prog...)
	}
	c.linkFollow()
	if c.tooBig {
		return nil, &SyntaxError{Message: "Regular expression too large", Pattern: ToString(pattern), Flags: flags.String()}
	}
	re := &Regexp{
		source:    append([]uint16(nil), pattern...),
		flags:     flags,
		prog:      c.prog,
		nslots:    c.nslots,
		ncap:      res.ncap,
		names:     res.names,
		unicode:   uni,
		stepLimit: DefaultStepLimit,
		stackLim:  DefaultStackLimit,
		nameIdx:   map[string][]int{},
	}
	for i, nm := range res.names {
		if i == 0 || nm == "" {
			continue
		}
		if _, ok := re.nameIdx[nm]; !ok {
			re.named = append(re.named, nm)
		}
		re.nameIdx[nm] = append(re.nameIdx[nm], i)
	}
	re.anchored = anchoredStart(res.root)
	re.leadStar = leadingStar(re.prog)
	re.prefix = c.literalPrefix(res.root)
	if len(re.prefix) > 0 {
		re.prefixLPS = buildLPS(re.prefix)
	} else {
		if set, nullable, ok := c.first(res.root, 0); ok && !nullable && len(set) > 0 {
			re.firstSet = newClassMatcher(set, false)
		}
	}
	re.initASCII(c, res.root)
	return re, nil
}

// leadingStar returns the forward unbounded single-character loop every
// match attempt starts with, or nil. The loop may be wrapped in a capturing
// group as long as no backreference reads that group (the only thing that
// would make the rest of the match depend on where the attempt started).
func leadingStar(prog []inst) *inst {
	in := &prog[0]
	if in.op == opSave && len(prog) > 2 && prog[2].op == opSave && prog[2].r == in.r+1 && in.r%2 == 0 {
		g := in.r / 2
		for i := range prog {
			if prog[i].op == opBackref {
				for _, r := range prog[i].refs {
					if r == g {
						return nil
					}
				}
			}
		}
		in = &prog[1]
	}
	if in.op == opStar && !in.back && in.max < 0 {
		return in
	}
	return nil
}

// MustCompile is a convenience for tests: pattern and flags as Go strings.
// It panics on error.
func MustCompile(pattern, flags string) *Regexp {
	f, err := ParseFlags(flags)
	if err != nil {
		panic(err)
	}
	re, err := Compile(FromString(pattern), f)
	if err != nil {
		panic(err)
	}
	return re
}

// Flags returns the flags the regexp was compiled with.
func (re *Regexp) Flags() Flags { return re.flags }

// Source returns the pattern source.
func (re *Regexp) Source() []uint16 { return re.source }

// GroupCount returns the number of capturing groups (excluding group 0).
func (re *Regexp) GroupCount() int { return re.ncap }

// GroupNames returns a slice of length GroupCount()+1 where element i is
// the name of group i ("" for unnamed groups and for group 0).
func (re *Regexp) GroupNames() []string { return append([]string(nil), re.names...) }

// NamedGroups returns the distinct group names in order of first
// appearance (the property order of the match's groups object).
func (re *Regexp) NamedGroups() []string { return append([]string(nil), re.named...) }

// NamedGroupsShared is NamedGroups without the copy: the caller must not
// modify the result.
func (re *Regexp) NamedGroupsShared() []string { return re.named }

// Aux returns the value stored by SetAux (nil if none).
func (re *Regexp) Aux() any {
	if p := re.aux.Load(); p != nil {
		return *p
	}
	return nil
}

// SetAux stores an arbitrary value with the regexp (the JS engine caches
// the shape of its match groups object there).
func (re *Regexp) SetAux(v any) { re.aux.Store(&v) }

// SetStepLimit sets the per-Exec step budget; n <= 0 disables it.
func (re *Regexp) SetStepLimit(n int64) { re.stepLimit = n }

// SetStackLimit sets the backtrack stack bound in entries; n <= 0 resets
// to DefaultStackLimit.
func (re *Regexp) SetStackLimit(n int) {
	if n <= 0 {
		n = DefaultStackLimit
	}
	re.stackLim = n
}

// SetInterrupt installs a hook polled periodically during matching; when
// it returns true the match is aborted with ErrInterrupted.
func (re *Regexp) SetInterrupt(f func() bool) { re.interrupt = f }

// Exec runs the regexp on input starting at code unit index start. It
// returns nil if there is no match (or if a limit was exceeded; use
// ExecErr to distinguish). If the regexp is sticky, the match must begin
// exactly at start; otherwise later positions are tried.
func (re *Regexp) Exec(input []uint16, start int) *Match {
	m, _ := re.execNew(nil, input, start)
	return m
}

// ExecErr is like Exec but reports ErrStepLimit, ErrBacktrackLimit,
// ErrInterrupted or ErrInputTooLong.
func (re *Regexp) ExecErr(input []uint16, start int) (*Match, error) {
	return re.execNew(nil, input, start)
}

// ExecContext is like ExecErr but also aborts with ErrInterrupted when ctx
// is done.
func (re *Regexp) ExecContext(ctx context.Context, input []uint16, start int) (*Match, error) {
	return re.execNew(ctx, input, start)
}

// ExecInto is like ExecErr but stores the result in dst (reusing its
// Indices storage) instead of allocating a Match; it reports whether the
// regexp matched. dst.Names is left nil (use GroupIndex). dst is not
// modified when there is no match.
func (re *Regexp) ExecInto(dst *Match, input []uint16, start int) (bool, error) {
	return re.exec(nil, input, start, dst)
}

func (re *Regexp) execNew(ctx context.Context, input []uint16, start int) (*Match, error) {
	m := &Match{}
	ok, err := re.exec(ctx, input, start, m)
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

// MatchString reports whether the regexp matches the Go string s
// (convenience for tests and non-JS callers).
func (re *Regexp) MatchString(s string) bool {
	return re.Exec(FromString(s), 0) != nil
}

func (re *Regexp) getMachine() *machine {
	if m := re.spare.Swap(nil); m != nil {
		return m
	}
	return &machine{re: re, slots: make([]int, re.nslots)}
}

func (re *Regexp) putMachine(m *machine) {
	m.input = nil
	m.inputASCII = ""
	m.ctx = nil
	if cap(m.stack) > 1<<16 {
		m.stack = nil
	}
	re.spare.Store(m)
}

func (re *Regexp) exec(ctx context.Context, input []uint16, start int, dst *Match) (bool, error) {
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
	if re.unicode && start > 0 && start < n && isLow(rune(input[start])) && isHigh(rune(input[start-1])) {
		start--
	}
	m := re.getMachine()
	ok, err := re.search(m, ctx, input, start, dst)
	re.putMachine(m)
	return ok, err
}

func (re *Regexp) search(m *machine, ctx context.Context, input []uint16, start int, dst *Match) (bool, error) {
	n := len(input)
	m.input = input
	m.steps = 0
	m.nextCheck = checkEvery
	m.limit = re.stepLimit
	m.maxStack = re.stackLim
	m.interrupt = re.interrupt
	m.ctx = ctx
	m.err = nil
	if ctx != nil && ctx.Err() != nil {
		return false, ErrInterrupted
	}
	sticky := re.flags.Sticky
	for pos := start; pos <= n; {
		if !sticky {
			if re.anchored {
				// ^ (not multiline) only matches at 0: check the
				// first-character filters there instead of scanning
				if pos != 0 {
					break
				}
				if len(re.prefix) > 0 {
					if len(re.prefix) > n || indexFrom(input[:len(re.prefix)], re.prefix, 0) != 0 {
						break
					}
				} else if re.firstSet != nil && (n == 0 || !re.firstSet.match(rune(input[0]))) {
					break
				}
			} else if len(re.prefix) > 0 {
				pos = m.indexFrom(input, re.prefix, re.prefixLPS, pos)
				if m.err != nil {
					return false, m.err
				}
				if pos < 0 {
					break
				}
			} else if re.firstSet != nil {
				startPos := pos
				for pos < n && !re.firstSet.match(rune(input[pos])) {
					pos++
					if (pos-startPos)&4095 == 0 {
						m.steps += 4096
						if m.steps >= m.nextCheck && !m.poll() {
							return false, m.err
						}
					}
				}
				if pos >= n {
					break
				}
				if re.unicode && pos > 0 && isLow(rune(input[pos])) && isHigh(rune(input[pos-1])) {
					pos++
					continue
				}
			}
		}
		end := m.run(pos)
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
			// The match attempt at pos began with a loop over the run
			// [pos, e) of characters it accepts and tried every end in
			// it; the state after the loop is the same whatever the
			// start, so the attempts at pos+1..e would only retry a
			// subset of those ends: skip them (keeps \S+@\S+ and .*x
			// linear instead of quadratic).
			e := pos
			for e < n {
				np, ok := m.matchOne(ls.sub, e)
				if !ok {
					break
				}
				e = np
			}
			m.steps += int64(e - pos)
			pos = e
		}
		if re.unicode && pos+1 < n && isHigh(rune(input[pos])) && isLow(rune(input[pos+1])) {
			pos += 2
		} else {
			pos++
		}
		m.steps++
		if m.steps >= m.nextCheck && !m.poll() {
			return false, m.err
		}
	}
	return false, nil
}

// MemSize returns the approximate heap footprint of the compiled program.
func (re *Regexp) MemSize() int {
	sz := 256 + len(re.prog)*208 + len(re.prefix)*2 + len(re.prefixLPS)*4 + len(re.asciiPrefix)
	if re.asciiFilter != nil {
		sz += 1088 + len(re.asciiFilter.branches)*32
	}
	return sz
}

// buildLPS computes the KMP failure table for literal prefix searches.
func buildLPS(lit []uint16) []int32 {
	if len(lit) <= 16 {
		return nil
	}
	lps := make([]int32, len(lit))
	j := 0
	for i := 1; i < len(lit); i++ {
		for j > 0 && lit[i] != lit[j] {
			j = int(lps[j-1])
		}
		if lit[i] == lit[j] {
			j++
			lps[i] = int32(j)
		}
	}
	return lps
}

// indexFrom finds the first occurrence of lit in s at or after from (linear
// KMP when lps is provided) while accounting work to m.steps / m.poll().
func (m *machine) indexFrom(s, lit []uint16, lps []int32, from int) int {
	if len(lps) > 0 {
		i, j, iter := from, 0, 0
		for i < len(s) {
			iter++
			if iter&4095 == 0 {
				m.steps += 4096
				if m.steps >= m.nextCheck && !m.poll() {
					return -1
				}
			}
			if s[i] == lit[j] {
				i++
				j++
				if j == len(lit) {
					return i - j
				}
			} else if j > 0 {
				j = int(lps[j-1])
			} else {
				i++
			}
		}
		return -1
	}
	first := lit[0]
	last := len(s) - len(lit)
outer:
	for i := from; i <= last; i++ {
		if (i-from)&4095 == 4095 {
			m.steps += 4096
			if m.steps >= m.nextCheck && !m.poll() {
				return -1
			}
		}
		if s[i] != first {
			continue
		}
		for k := 1; k < len(lit); k++ {
			if s[i+k] != lit[k] {
				continue outer
			}
		}
		return i
	}
	return -1
}

// indexFrom finds the first occurrence of lit in s at or after from (short/anchored).
func indexFrom(s, lit []uint16, from int) int {
	first := lit[0]
	last := len(s) - len(lit)
outer:
	for i := from; i <= last; i++ {
		if s[i] != first {
			continue
		}
		for k := 1; k < len(lit); k++ {
			if s[i+k] != lit[k] {
				continue outer
			}
		}
		return i
	}
	return -1
}

func (re *Regexp) fillMatch0(dst *Match, start, end int) {
	idx := dst.Indices[:0]
	if cap(idx) < 1 {
		idx = make([][2]int, 0, 1)
	}
	idx = append(idx, [2]int{start, end})
	dst.Indices = idx
	dst.Names = nil
	dst.re = re
}

func (re *Regexp) fillMatch(dst *Match, m *machine, start, end int) {
	idx := dst.Indices[:0]
	if cap(idx) < re.ncap+1 {
		idx = make([][2]int, 0, re.ncap+1)
	}
	idx = append(idx, [2]int{start, end})
	for g := 1; g <= re.ncap; g++ {
		s, e := m.slots[2*g], m.slots[2*g+1]
		if s >= 0 && e >= 0 {
			idx = append(idx, [2]int{s, e})
		} else {
			idx = append(idx, [2]int{-1, -1})
		}
	}
	dst.Indices = idx
	dst.Names = nil
	dst.re = re
}
