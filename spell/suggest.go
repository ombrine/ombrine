package spell

import (
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Suggestions.
//
// Candidates come from Hunspell's methods: case fixes, REP and MAP
// tables, KEY neighbours, swapped, missing, extra, moved and wrong
// characters (TRY), doubled syllables, splitting into two words and,
// when those find little, n-gram similarity over the dictionary roots
// expanded with their affixes. They are then ranked by a weighted
// Damerau-Levenshtein distance (keyboard neighbours, case and accent
// changes and doubled letters are cheap), with REP/MAP/case candidates
// first and n-gram similarity breaking ties.

const (
	maxSugCandidates = 400
	sugTimeBudget    = 40 * time.Millisecond
	maxNgramRoots    = 200
	maxNgramGuesses  = 200
	maxTryRunes      = 256 // distinct TRY characters used by the edit methods
)

type ngramIndex struct {
	order    []uint32 // entry indices sorted by rune length
	lenStart []int    // order[lenStart[n]:lenStart[n+1]] have n runes
	sigs     []uint64 // bigram signature per order position
}

func bigramSig(s []byte) uint64 {
	var sig uint64
	var prev rune = -1
	for len(s) > 0 {
		r, n := utf8.DecodeRune(s)
		s = s[n:]
		r = unicode.ToLower(r)
		if prev >= 0 {
			sig |= 1 << ((uint32(prev)*31 + uint32(r)) % 64)
		}
		prev = r
	}
	return sig
}

func buildNgramIndex(d *Dict) *ngramIndex {
	a := d.a
	t := d.words
	const maxLen = 64
	counts := make([]int, maxLen+2)
	lens := make([]uint8, len(t.ents))
	keep := make([]bool, len(t.ents))
	for i := range t.ents {
		e := &t.ents[i]
		fs := t.sets[e.fs]
		if fs.has(a.noSuggest) || fs.has(a.forbidden) || fs.has(a.onlyUpcase) || fs.has(a.onlyInCompound) {
			continue
		}
		n := utf8.RuneCount(t.wordBytes(e))
		if n > maxLen {
			continue
		}
		lens[i] = uint8(n)
		keep[i] = true
		counts[n]++
	}
	ix := &ngramIndex{lenStart: make([]int, maxLen+2)}
	total := 0
	for n := 0; n <= maxLen; n++ {
		ix.lenStart[n] = total
		total += counts[n]
	}
	ix.lenStart[maxLen+1] = total
	ix.order = make([]uint32, total)
	ix.sigs = make([]uint64, total)
	pos := append([]int(nil), ix.lenStart...)
	for i := range t.ents {
		if !keep[i] {
			continue
		}
		p := pos[lens[i]]
		pos[lens[i]]++
		ix.order[p] = uint32(i)
		ix.sigs[p] = bigramSig(t.wordBytes(&t.ents[i]))
	}
	return ix
}

// candidate is one suggestion with its ranking data.
type candidate struct {
	word  string
	bonus float64 // REP/MAP/case candidates rank first
	seq   int     // generation order
	ngram bool
	score float64
}

type suggester struct {
	d        *Dict
	word     string // the (case-normalized) word suggestions are made for
	cands    []candidate
	seen     map[string]bool
	deadline time.Time
	cpd      bool // accept compounds
	st       checkState
	over     bool // the time box ran out: no more candidates are checked
}

func (s *suggester) timeUp() bool {
	if !s.over && time.Now().After(s.deadline) {
		s.over = true
	}
	return s.over
}

// ok checks a candidate (no forbidden or NOSUGGEST words; compounds only
// in the compound pass).
func (s *suggester) ok(w string) bool {
	if w == "" || len(w) > maxWordBytes || s.timeUp() {
		return false
	}
	d := s.d
	a := d.a
	st := &checkState{budget: 2000}
	w = removeChars(w, a.ignore)
	good := false
	forbidden := false
	first := true
	d.lookupRoot(st, w, func(fs flagSet) bool {
		if first {
			first = false
			if fs.has(a.forbidden) {
				forbidden = true
				return true
			}
		}
		if fs.has(a.needAffix) || fs.has(a.onlyInCompound) || fs.has(a.noSuggest) || fs.has(a.onlyUpcase) {
			return false
		}
		good = true
		return true
	})
	if forbidden {
		return false
	}
	if good {
		return true
	}
	if h, ok := d.affixCheck(st, w, 0, cpdNot, a.noSuggest); ok {
		return !h.fs.has(a.forbidden) && !h.fs.has(a.onlyInCompound) && !h.fs.has(a.onlyUpcase)
	}
	if s.cpd && a.compounding() {
		if _, ok := d.compoundCheck(st, w, 0, 0, true); ok {
			return true
		}
		if len(a.cpdRules) > 0 && d.ruleCheck(st, w) {
			return true
		}
	}
	return false
}

func (s *suggester) add(w string, bonus float64) bool {
	if w == s.word || s.seen[w] || len(s.cands) >= maxSugCandidates {
		return false
	}
	if !s.ok(w) {
		return false
	}
	s.seen[w] = true
	s.cands = append(s.cands, candidate{word: w, bonus: bonus, seq: len(s.cands)})
	return true
}

// addPair adds "a b" when both words are correct.
func (s *suggester) addPair(w1, w2 string, bonus float64) bool {
	if w1 == "" || w2 == "" {
		return false
	}
	w := w1 + " " + w2
	if s.seen[w] || len(s.cands) >= maxSugCandidates {
		return false
	}
	if !s.ok(w1) || !s.ok(w2) {
		return false
	}
	s.seen[w] = true
	s.cands = append(s.cands, candidate{word: w, bonus: bonus, seq: len(s.cands)})
	return true
}

// Suggest returns up to max corrections for word, best first.
func (d *Dict) Suggest(word string, max int) (out []string) {
	if max <= 0 {
		return nil
	}
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	return d.suggest(word, max, 0)
}

func (d *Dict) suggest(word string, max, depth int) []string {
	a := d.a
	word = strings.TrimSpace(word)
	if word == "" || len(word) > maxWordBytes {
		return nil
	}
	word = a.iconv.conv(word)
	if len(word) > maxWordBytes {
		return nil
	}
	dots := ""
	for strings.HasSuffix(word, ".") {
		word = word[:len(word)-1]
		dots += "."
	}
	if word == "" {
		return nil
	}
	ct := capType(word, a.turkic)
	deadline := time.Now().Add(sugTimeBudget)
	var all []candidate
	seen := map[string]bool{word: true}
	addFinal := func(c candidate) {
		if seen[c.word] {
			return
		}
		seen[c.word] = true
		c.seq = len(all)
		all = append(all, c)
	}
	// restore the original capitalization on a candidate
	recase := func(c string) string {
		cc := capType(c, a.turkic)
		switch ct {
		case capInit, capHuhInit:
			if cc == capNone {
				return initCap(c, a.turkic)
			}
		case capAll:
			if cc == capNone || cc == capInit {
				return d.upper(c)
			}
		}
		return c
	}
	// case-only fixes of the word itself: "fOO" -> "foo", "BAr" -> "Bar"
	for _, v := range []string{lowerString(word, a.turkic), capitalize(word, a.turkic), initSmall(word, a.turkic)} {
		if v != word && d.Check(v) {
			if r := recase(v); r == v || d.Check(r) {
				v = r
			}
			addFinal(candidate{word: v, bonus: 2})
		}
	}
	// all caps only when the dictionary has the word so ("nasa" -> "NASA")
	if up := d.upper(word); up != word && d.words.exists(up) && d.Check(up) {
		addFinal(candidate{word: up, bonus: 2})
	}
	run := func(w string) {
		s := &suggester{d: d, word: w, seen: map[string]bool{}, deadline: deadline}
		s.generate()
		for _, c := range s.cands {
			c.word = recase(c.word)
			addFinal(c)
		}
	}
	run(word)
	if ct != capNone {
		run(lowerString(word, a.turkic))
	}
	if ct == capAll {
		run(capitalize(word, a.turkic))
	}
	// words with dashes: correct the misspelled part ("fo-bar" -> "foo-bar")
	if depth == 0 && strings.Contains(word, "-") {
		parts := strings.Split(word, "-")
		if len(parts) <= 8 {
			bad := -1
			for i, p := range parts {
				if p != "" && !d.Check(p) {
					if bad >= 0 {
						bad = -2
						break
					}
					bad = i
				}
			}
			if bad >= 0 {
				for _, sg := range d.suggest(parts[bad], 3, depth+1) {
					q := append([]string(nil), parts...)
					q[bad] = sg
					addFinal(candidate{word: strings.Join(q, "-"), bonus: 0.5})
				}
			}
		}
	}
	// rank
	ref := []rune(lowerString(word, a.turkic))
	km := d.keyMap()
	for i := range all {
		c := &all[i]
		cr := []rune(lowerString(c.word, a.turkic))
		dist := weightedDistance(ref, cr, km)
		sim := float64(ngramScore(3, ref, cr)) / float64(max3(len(ref), len(cr), 1))
		c.score = dist - c.bonus - 0.25*sim
		// typos rarely hit the first letter; case changes beyond the
		// original's pattern (proper names for a lowercase word) cost
		if len(cr) > 1 && len(ref) > 1 && cr[0] != ref[0] && !(cr[0] == ref[1] && cr[1] == ref[0]) {
			c.score += 0.3
		}
		if capType(c.word, a.turkic) != ct && recase(lowerString(c.word, a.turkic)) != c.word {
			c.score += 0.3
		}
	}
	// n-gram candidates must be reasonably close
	limit := 2.0 + float64(len(ref))/4
	filtered := all[:0]
	for _, c := range all {
		if c.ngram && c.score > limit {
			continue
		}
		filtered = append(filtered, c)
	}
	all = filtered
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score < all[j].score
		}
		return all[i].seq < all[j].seq
	})
	var out []string
	for _, c := range all {
		// the final checks are lookups too: a grace period, then stop
		if time.Now().After(deadline.Add(sugTimeBudget)) {
			break
		}
		w := c.word
		// affix-only entries ("-fahrrad") are no corrections
		if (strings.HasPrefix(w, "-") && !strings.HasPrefix(word, "-")) || (strings.HasSuffix(w, "-") && !strings.HasSuffix(word, "-")) {
			continue
		}
		// the final form must spell (KEEPCASE, FORCEUCASE, recasing)
		good := true
		for _, p := range strings.Fields(w) {
			if !d.Check(p) {
				good = false
				break
			}
		}
		if !good && !d.Check(w) {
			continue
		}
		if len(a.oconv.from) > 0 {
			w = a.oconv.conv(w)
		}
		if dots != "" && a.sugsWithDots {
			w += dots
		}
		// two candidates can render alike after OCONV or the dots
		if slices.Contains(out, w) {
			continue
		}
		out = append(out, w)
		if len(out) >= max {
			break
		}
	}
	return out
}

// upper uppercases w (ß -> SS with CHECKSHARPS).
func (d *Dict) upper(w string) string {
	u := upperString(w, d.a.turkic)
	if d.a.checkSharps {
		u = strings.ReplaceAll(u, "ß", "SS")
	}
	return u
}

func max3(a, b, c int) int { return max(a, max(b, c)) }

// generate runs the candidate methods on s.word.
func (s *suggester) generate() {
	d := s.d
	a := d.a
	w := s.word
	rs := []rune(w)
	if len(rs) == 0 || len(rs) > 100 {
		return
	}
	// case: "nasa" -> "NASA", "paris" -> "Paris"
	if up := upperString(w, a.turkic); d.words.exists(up) {
		s.add(up, 1)
	}
	s.add(capitalize(w, a.turkic), 1)
	s.rep(w)
	s.mapRelated(rs)
	n0 := len(s.cands)
	for pass := 0; pass < 2; pass++ {
		if pass == 1 {
			if len(s.cands) > n0 || !a.compounding() || a.maxCpdSugs == 0 {
				break
			}
			s.cpd = true
		}
		s.swapChar(rs)
		s.longSwapChar(rs)
		s.badCharKey(rs)
		s.extraChar(rs)
		s.forgotChar(rs)
		s.moveChar(rs)
		s.badChar(rs)
		s.doubleTwoChars(rs)
		if s.timeUp() {
			return
		}
	}
	s.cpd = false
	if !a.noSplitSugs {
		s.twoWords(rs)
	}
	// n-gram suggestions when the edit methods found few good ones
	single := 0
	for _, c := range s.cands {
		if !strings.Contains(c.word, " ") {
			single++
		}
	}
	if a.maxNgramSugs > 0 && single < 4 && !s.timeUp() {
		s.ngram(rs)
	}
}

func (s *suggester) rep(w string) {
	for i, r := range s.d.a.reps {
		if s.over || i&255 == 255 && s.timeUp() {
			return
		}
		for k, n := 0, 0; k <= len(w) && n < 20; n++ {
			idx := strings.Index(w[k:], r.from)
			if idx < 0 {
				break
			}
			idx += k
			k = idx + 1
			if r.start && idx != 0 {
				break
			}
			if r.end && idx+len(r.from) != len(w) {
				continue
			}
			cand := w[:idx] + r.to + w[idx+len(r.from):]
			if !s.add(cand, 0.6) && strings.Contains(cand, " ") {
				// "alot" -> "a lot": each word must be correct
				parts := strings.Fields(cand)
				good := len(parts) > 0
				for _, p := range parts {
					if !s.ok(p) {
						good = false
						break
					}
				}
				if good && !s.seen[cand] {
					s.seen[cand] = true
					s.cands = append(s.cands, candidate{word: cand, bonus: 0.6, seq: len(s.cands)})
				}
			}
		}
	}
}

// mapRelated tries the MAP equivalence classes (accents etc.).
func (s *suggester) mapRelated(rs []rune) {
	maps := s.d.a.maps
	if len(maps) == 0 {
		return
	}
	w := string(rs)
	budget := 2000
	var rec func(prefix string, rest string, changed bool)
	rec = func(prefix, rest string, changed bool) {
		if budget <= 0 || len(s.cands) >= maxSugCandidates {
			return
		}
		budget--
		if rest == "" {
			if changed {
				s.add(prefix, 0.6)
			}
			return
		}
		matched := false
		for _, m := range maps {
			if s.over {
				return
			}
			for _, from := range m {
				if from == "" || !strings.HasPrefix(rest, from) {
					continue
				}
				matched = true
				for _, to := range m {
					if to == from {
						continue
					}
					rec(prefix+to, rest[len(from):], true)
				}
			}
		}
		_ = matched
		_, n := utf8.DecodeRuneInString(rest)
		rec(prefix+rest[:n], rest[n:], changed)
	}
	rec("", w, false)
}

func (s *suggester) swapChar(rs []rune) {
	c := append([]rune(nil), rs...)
	for i := 0; i+1 < len(c); i++ {
		c[i], c[i+1] = c[i+1], c[i]
		s.add(string(c), 0)
		c[i], c[i+1] = c[i+1], c[i]
	}
	// two swaps for 4 and 5 letter words ("ahev" -> "have")
	if len(c) == 4 || len(c) == 5 {
		c[0], c[1] = c[1], c[0]
		c[len(c)-1], c[len(c)-2] = c[len(c)-2], c[len(c)-1]
		s.add(string(c), 0)
		c[0], c[1] = c[1], c[0]
		c[len(c)-1], c[len(c)-2] = c[len(c)-2], c[len(c)-1]
		if len(c) == 5 {
			c[0], c[1] = c[1], c[0]
			c[2], c[3] = c[3], c[2]
			s.add(string(c), 0)
			c[0], c[1] = c[1], c[0]
			c[2], c[3] = c[3], c[2]
		}
	}
}

func (s *suggester) longSwapChar(rs []rune) {
	c := append([]rune(nil), rs...)
	for i := 0; i < len(c); i++ {
		for j := i + 2; j < len(c) && j-i <= 4; j++ {
			c[i], c[j] = c[j], c[i]
			s.add(string(c), 0.8)
			c[i], c[j] = c[j], c[i]
		}
	}
}

func (s *suggester) badCharKey(rs []rune) {
	d := s.d
	km := d.keyMap()
	c := append([]rune(nil), rs...)
	for i, r := range rs {
		u := toUpper(r, d.a.turkic)
		if u != r {
			c[i] = u
			s.add(string(c), 0)
		}
		for _, nb := range km.rowNeighbors(r) {
			c[i] = nb
			s.add(string(c), 0)
		}
		c[i] = r
	}
}

func (s *suggester) extraChar(rs []rune) {
	if len(rs) < 2 {
		return
	}
	for i := range rs {
		s.add(string(rs[:i])+string(rs[i+1:]), 0)
	}
}

func (s *suggester) tryChars() []rune {
	t := s.d.a.try
	if t == "" {
		t = "esianrtolcdugmphbyfvkwz"
	}
	// TRY can be a whole 64 KiB line: each rune costs a lookup per
	// position, so keep the first maxTryRunes distinct ones
	var out []rune
	for _, r := range t {
		if !slices.Contains(out, r) {
			out = append(out, r)
			if len(out) >= maxTryRunes {
				break
			}
		}
	}
	return out
}

func (s *suggester) forgotChar(rs []rune) {
	try := s.tryChars()
	for i := 0; i <= len(rs); i++ {
		pre, post := string(rs[:i]), string(rs[i:])
		for _, t := range try {
			if s.over {
				return
			}
			s.add(pre+string(t)+post, 0)
		}
		if s.timeUp() {
			return
		}
	}
}

func (s *suggester) moveChar(rs []rune) {
	if len(rs) < 3 {
		return
	}
	for i := range rs {
		for j := i + 2; j < len(rs) && j-i <= 10; j++ {
			// move rs[i] after rs[j]
			c := make([]rune, 0, len(rs))
			c = append(c, rs[:i]...)
			c = append(c, rs[i+1:j+1]...)
			c = append(c, rs[i])
			c = append(c, rs[j+1:]...)
			s.add(string(c), 0.9)
			// move rs[j] before rs[i]
			c = c[:0]
			c = append(c, rs[:i]...)
			c = append(c, rs[j])
			c = append(c, rs[i:j]...)
			c = append(c, rs[j+1:]...)
			s.add(string(c), 0.9)
		}
	}
}

func (s *suggester) badChar(rs []rune) {
	try := s.tryChars()
	c := append([]rune(nil), rs...)
	for i, r := range rs {
		for _, t := range try {
			if s.over {
				return
			}
			if t == r {
				continue
			}
			c[i] = t
			s.add(string(c), 0)
		}
		c[i] = r
		if s.timeUp() {
			return
		}
	}
}

// doubleTwoChars: "vacacation" -> "vacation".
func (s *suggester) doubleTwoChars(rs []rune) {
	for i := 0; i+4 <= len(rs); i++ {
		if rs[i] == rs[i+2] && rs[i+1] == rs[i+3] {
			s.add(string(rs[:i+2])+string(rs[i+4:]), 0)
		}
	}
}

func (s *suggester) twoWords(rs []rune) {
	if len(rs) < 3 {
		return
	}
	for i := 1; i < len(rs); i++ {
		w1, w2 := string(rs[:i]), string(rs[i:])
		if len([]rune(w1)) == 1 && !s.ok(w1) {
			continue
		}
		if s.add(w1+" "+w2, 1.5) || s.add(w1+"-"+w2, 1.5) {
			continue
		}
		pen := -0.7
		if len([]rune(w1)) == 1 || len([]rune(w2)) == 1 {
			pen = -1
		}
		s.addPair(w1, w2, pen)
	}
}

// ---- n-gram suggestions ----

type scored struct {
	w     string
	score int
}

func (s *suggester) ngram(rs []rune) {
	d := s.d
	ix := d.ng
	if ix == nil || len(ix.order) == 0 {
		return
	}
	low := []rune(lowerString(string(rs), d.a.turkic))
	n := len(low)
	sig := bigramSig([]byte(string(low)))
	need := bits.OnesCount64(sig) / 3
	// roots: length band around the word
	lo, hi := max(1, n-4), min(len(ix.lenStart)-2, n+3)
	var roots []scored
	worst := -1 << 30
	tmp := make([]rune, 0, 64)
	checked := 0
	for l := lo; l <= hi; l++ {
		for p := ix.lenStart[l]; p < ix.lenStart[l+1]; p++ {
			if bits.OnesCount64(sig&ix.sigs[p]) < need {
				continue
			}
			checked++
			if checked&1023 == 0 && s.timeUp() {
				l = hi + 1
				break
			}
			e := &d.words.ents[ix.order[p]]
			wb := d.words.wordBytes(e)
			tmp = tmp[:0]
			for len(wb) > 0 {
				r, sz := utf8.DecodeRune(wb)
				wb = wb[sz:]
				tmp = append(tmp, unicode.ToLower(r))
			}
			sc := ngramScore(3, low, tmp) + ngramScore(3, tmp, low) - 2*max(0, absInt(len(tmp)-n)-1) + leftCommon(low, tmp)
			if len(roots) >= maxNgramRoots && sc <= worst {
				continue
			}
			roots = append(roots, scored{w: string(d.words.wordBytes(e)), score: sc})
			if len(roots) > 2*maxNgramRoots {
				sort.Slice(roots, func(i, j int) bool { return roots[i].score > roots[j].score })
				roots = roots[:maxNgramRoots]
				worst = roots[len(roots)-1].score
			}
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].score > roots[j].score })
	if len(roots) > maxNgramRoots {
		roots = roots[:maxNgramRoots]
	}
	// expand roots with their affixes and score the forms
	var guesses []scored
	gseen := map[string]bool{}
	for _, r := range roots {
		if s.timeUp() {
			break
		}
		for _, f := range d.expand(r.w, 60) {
			if gseen[f] {
				continue
			}
			gseen[f] = true
			fl := []rune(lowerString(f, d.a.turkic))
			if absInt(len(fl)-n) > 3 {
				continue
			}
			sc := ngramScore(n, low, fl) + ngramScore(n, fl, low) - 2*max(0, absInt(len(fl)-n)-1) + leftCommon(low, fl)
			guesses = append(guesses, scored{w: f, score: sc})
		}
	}
	sort.SliceStable(guesses, func(i, j int) bool { return guesses[i].score > guesses[j].score })
	if len(guesses) > maxNgramGuesses {
		guesses = guesses[:maxNgramGuesses]
	}
	// the best few by n-gram score, reranked by edit distance
	if len(guesses) > maxNgramGuesses {
		guesses = guesses[:maxNgramGuesses]
	}
	km := d.keyMap()
	type dg struct {
		w    string
		dist float64
		seq  int
	}
	var ranked []dg
	for i, g := range guesses {
		if s.seen[g.w] || g.w == s.word {
			continue
		}
		ranked = append(ranked, dg{g.w, weightedDistance(low, []rune(lowerString(g.w, d.a.turkic)), km), i})
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].dist < ranked[j].dist })
	added := 0
	for _, g := range ranked {
		if added >= d.a.maxNgramSugs {
			break
		}
		if s.seen[g.w] || !s.ok(g.w) {
			continue
		}
		s.seen[g.w] = true
		s.cands = append(s.cands, candidate{word: g.w, seq: len(s.cands), ngram: true})
		added++
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// expand returns root and the forms its affix flags generate (at most
// limit).
func (d *Dict) expand(root string, limit int) []string {
	a := d.a
	out := []string{root}
	var fs flagSet
	d.words.lookup(root, func(f flagSet) bool {
		if f.has(a.needAffix) || f.has(a.forbidden) || f.has(a.noSuggest) || f.has(a.onlyUpcase) {
			if f.has(a.needAffix) {
				fs = f
				out = out[:0]
				return true
			}
			return false
		}
		fs = f
		return true
	})
	if len(fs) == 0 {
		return out
	}
	var sfxForms []string
	for _, e := range a.sfxs {
		if len(out) >= limit {
			break
		}
		if !fs.has(e.flag) || e.cont.has(a.needAffix) || e.cont.has(a.onlyInCompound) || e.cont.has(a.circumfix) {
			continue
		}
		if !strings.HasSuffix(root, e.strip) {
			continue
		}
		if !e.cond.matchEnd(root) {
			continue
		}
		f := root[:len(root)-len(e.strip)] + e.app
		if f == "" {
			continue
		}
		out = append(out, f)
		if e.cross {
			sfxForms = append(sfxForms, f)
		}
	}
	for _, e := range a.pfxs {
		if len(out) >= limit {
			break
		}
		if !fs.has(e.flag) || e.cont.has(a.needAffix) || e.cont.has(a.onlyInCompound) || e.cont.has(a.circumfix) {
			continue
		}
		if !strings.HasPrefix(root, e.strip) || !e.cond.matchStart(root) {
			continue
		}
		f := e.app + root[len(e.strip):]
		out = append(out, f)
		if e.cross {
			for _, sf := range sfxForms {
				if len(out) >= limit {
					break
				}
				if strings.HasPrefix(sf, e.strip) {
					out = append(out, e.app+sf[len(e.strip):])
				}
			}
		}
	}
	return out
}

// ngramScore counts the substrings of a of length 1..n found in b.
func ngramScore(n int, a, b []rune) int {
	if len(b) == 0 {
		return 0
	}
	total := 0
	for j := 1; j <= n; j++ {
		ns := 0
		for i := 0; i+j <= len(a); i++ {
			if containsRunes(b, a[i:i+j]) {
				ns++
			}
		}
		total += ns
		if ns < 2 {
			break
		}
	}
	return total
}

func containsRunes(h, nd []rune) bool {
outer:
	for i := 0; i+len(nd) <= len(h); i++ {
		for k := range nd {
			if h[i+k] != nd[k] {
				continue outer
			}
		}
		return true
	}
	return false
}

func leftCommon(a, b []rune) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// ---- ranking ----

type keyMap struct {
	pos  map[rune][2]int // row, column
	rows [][]rune
}

func (d *Dict) keyMap() *keyMap {
	d.kmOnce.Do(func() {
		keys := d.a.keys
		if len(keys) == 0 {
			keys = []string{"qwertyuiop", "asdfghjkl", "zxcvbnm"}
		}
		km := &keyMap{pos: map[rune][2]int{}}
		for ri, row := range keys {
			rs := []rune(row)
			km.rows = append(km.rows, rs)
			for ci, r := range rs {
				if _, ok := km.pos[r]; !ok {
					km.pos[r] = [2]int{ri, ci}
				}
			}
		}
		d.km = km
	})
	return d.km
}

// rowNeighbors returns the keys left and right of r in every KEY row
// containing it (Hunspell's badcharkey).
func (k *keyMap) rowNeighbors(r rune) []rune {
	var out []rune
	for _, row := range k.rows {
		for i, c := range row {
			if c != r {
				continue
			}
			if i > 0 {
				out = append(out, row[i-1])
			}
			if i+1 < len(row) {
				out = append(out, row[i+1])
			}
		}
	}
	return out
}

// adjacent reports whether two keys neighbour each other (same row or
// diagonal on a staggered keyboard).
func (k *keyMap) adjacent(a, b rune) bool {
	pa, ok1 := k.pos[a]
	pb, ok2 := k.pos[b]
	if !ok1 || !ok2 {
		return false
	}
	switch pa[0] - pb[0] {
	case 0:
		return absInt(pa[1]-pb[1]) == 1
	case 1: // a is one row below b
		return pa[1] == pb[1] || pa[1] == pb[1]-1
	case -1:
		return pb[1] == pa[1] || pb[1] == pa[1]-1
	}
	return false
}

// baseLetter strips diacritics ("é" -> "e").
func baseLetter(r rune) rune {
	if r < 0x80 {
		return r
	}
	s := norm.NFD.String(string(r))
	b, _ := utf8.DecodeRuneInString(s)
	return b
}

func subCost(x, y rune, km *keyMap) float64 {
	switch {
	case x == y:
		return 0
	case unicode.ToLower(x) == unicode.ToLower(y):
		return 0.1
	case baseLetter(x) == baseLetter(y):
		return 0.3
	case km.adjacent(x, y):
		return 0.7
	case isVowel(x) && isVowel(y):
		return 0.8
	}
	return 1
}

func isVowel(r rune) bool {
	switch baseLetter(unicode.ToLower(r)) {
	case 'a', 'e', 'i', 'o', 'u', 'y':
		return true
	}
	return false
}

// weightedDistance is an optimal-string-alignment distance with cheap
// keyboard, case, accent and doubled-letter edits.
func weightedDistance(a, b []rune, km *keyMap) float64 {
	if len(a) > 64 || len(b) > 64 {
		return float64(absInt(len(a)-len(b))) + 3
	}
	n, m := len(a), len(b)
	var buf [3][65]float64
	prev2, prev, cur := buf[0][:m+1], buf[1][:m+1], buf[2][:m+1]
	prev[0] = 0
	for j := 1; j <= m; j++ {
		prev[j] = prev[j-1] + 1
	}
	indel := func(s []rune, i int) float64 {
		// inserting/deleting a letter next to the same letter is cheap
		if (i > 0 && s[i] == s[i-1]) || (i+1 < len(s) && s[i] == s[i+1]) {
			return 0.5
		}
		return 1
	}
	// a letter the user left out: vowels are dropped most often
	omit := func(s []rune, i int) float64 {
		c := indel(s, i)
		if c == 1 && isVowel(s[i]) {
			return 0.7
		}
		return c
	}
	for i := 1; i <= n; i++ {
		cur[0] = prev[0] + indel(a, i-1)
		for j := 1; j <= m; j++ {
			v := prev[j-1] + subCost(a[i-1], b[j-1], km)
			if x := prev[j] + indel(a, i-1); x < v {
				v = x
			}
			if x := cur[j-1] + omit(b, j-1); x < v {
				v = x
			}
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				if x := prev2[j-2] + 0.5; x < v {
					v = x
				}
			}
			cur[j] = v
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[m]
}

// hasSimpleSuggestion reports whether one character edit of w (swap,
// extra, missing or wrong character, REP) is a dictionary word: Hunspell
// rejects compounds of three or more words that are a typo of one.
func (d *Dict) hasSimpleSuggestion(w string) bool {
	s := &suggester{d: d, word: w, seen: map[string]bool{}, deadline: time.Now().Add(10 * time.Millisecond)}
	rs := []rune(w)
	if len(rs) > 100 {
		return false
	}
	s.rep(w)
	s.swapChar(rs)
	s.extraChar(rs)
	s.forgotChar(rs)
	s.badChar(rs)
	for _, c := range s.cands {
		if !strings.Contains(c.word, " ") {
			return true
		}
	}
	return false
}
