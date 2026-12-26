package spell

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// Dict is a loaded Hunspell dictionary. It is immutable after Load and
// safe for concurrent use.
type Dict struct {
	a     *aff
	words *wordTable
	lim   Limits
	ng    *ngramIndex // suggestion index (suggest.go)

	kmOnce sync.Once
	km     *keyMap
}

// Load parses a .aff and a .dic file with DefaultLimits.
func Load(affData, dicData []byte) (*Dict, error) {
	return LoadLimits(affData, dicData, DefaultLimits)
}

// LoadLimits parses a .aff and a .dic file.
func LoadLimits(affData, dicData []byte, lim Limits) (d *Dict, err error) {
	if lim.MaxAffBytes <= 0 {
		lim = DefaultLimits
	}
	if len(affData) > lim.MaxAffBytes || len(dicData) > lim.MaxDicBytes {
		return nil, ErrTooLarge
	}
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, errPanic
		}
	}()
	enc, err := affEncoding(affData, dicData)
	if err != nil {
		return nil, err
	}
	affText, err := decodeText(affData, enc)
	if err != nil {
		return nil, err
	}
	a, err := parseAff(affText, lim)
	if err != nil {
		return nil, err
	}
	dicText, err := decodeText(dicData, enc)
	if err != nil {
		return nil, err
	}
	d = &Dict{a: a, lim: lim, words: newWordTable(0)}
	if err := d.parseDic(dicText); err != nil {
		return nil, err
	}
	d.words.build()
	d.ng = buildNgramIndex(d)
	return d, nil
}

// WordChars returns the extra characters the dictionary treats as part
// of words (WORDCHARS).
func (d *Dict) WordChars() string { return d.a.wordChars }

// Lang returns the dictionary's LANG directive ("" if none).
func (d *Dict) Lang() string { return d.a.lang }

// NumWords returns the number of dictionary entries.
func (d *Dict) NumWords() int { return len(d.words.ents) }

// in-compound positions of an affix check
const (
	cpdNot = iota
	cpdBegin
	cpdEnd
	cpdOther
)

// hit is a successful lookup: the root's flags and the affixes used.
type hit struct {
	fs   flagSet
	root string
	pfx  *affix
	sfx  *affix
}

// checkState carries the per-call work budget and flags.
type checkState struct {
	budget  int  // remaining lookups; 0 = exhausted
	initCap bool // checking a capitalized form (SPELL_INITCAP)
	origCap bool // the word had capitals (SPELL_ORIGCAP)
	forbid  bool // a forbidden form was found (SPELL_FORBIDDEN)
	depth   int  // break recursion
}

const checkBudget = 20000

func (st *checkState) spend() bool {
	if st.budget <= 0 {
		return false
	}
	st.budget--
	return true
}

// lookupRoot iterates over the homonyms of w.
func (d *Dict) lookupRoot(st *checkState, w string, fn func(fs flagSet) bool) bool {
	if !st.spend() {
		return false
	}
	return d.words.lookup(w, fn)
}

// Check reports whether word is correctly spelled.
func (d *Dict) Check(word string) bool {
	st := &checkState{budget: checkBudget}
	return d.spell(st, word)
}

func (d *Dict) spell(st *checkState, word string) bool {
	if st.depth > 8 {
		return false
	}
	a := d.a
	word = strings.TrimSpace(word)
	if len(word) == 0 {
		return true
	}
	if len(word) > maxWordBytes {
		return false
	}
	word = a.iconv.conv(word)
	if len(word) > maxWordBytes {
		return false
	}
	// trailing dots: abbreviations
	abbv := 0
	for strings.HasSuffix(word, ".") {
		word = word[:len(word)-1]
		abbv++
	}
	if word == "" {
		return true
	}
	if isNumber(word) {
		return true
	}
	ct := capType(word, a.turkic)
	ok := false
	switch ct {
	case capHuh, capHuhInit, capNone:
		if ct != capNone {
			st.origCap = true
		}
		ok = d.checkWord(st, word)
		if !ok && abbv > 0 {
			ok = d.checkWord(st, word+".")
		}
		if !ok && ct == capHuhInit && !st.forbid {
			w := initSmall(word, a.turkic)
			if fs, found := d.checkWordFS(st, w); found && !fs.has(a.keepCase) {
				ok = true
			}
		}
	case capAll:
		st.origCap = true
		ok = d.checkWord(st, word)
		if ok {
			break
		}
		if abbv > 0 && d.checkWord(st, word+".") {
			ok = true
			break
		}
		if st.forbid {
			break
		}
		if i := strings.IndexByte(word, '\''); i >= 0 && i < len(word)-1 {
			low := lowerString(word, a.turkic)
			j := strings.IndexByte(low, '\'')
			if j >= 0 && j < len(low)-1 {
				w := low[:j+1] + capitalize(low[j+1:], a.turkic)
				if d.checkWord(st, w) {
					ok = true
					break
				}
				if d.checkWord(st, initCap(w, a.turkic)) {
					ok = true
					break
				}
			}
		}
		if a.checkSharps && strings.Contains(word, "SS") {
			low := lowerString(word, a.turkic)
			if d.spellSharps(st, low, 0, 0) || d.spellSharps(st, capitalize(low, a.turkic), 0, 0) ||
				(abbv > 0 && (d.spellSharps(st, low+".", 0, 0) || d.spellSharps(st, capitalize(low, a.turkic)+".", 0, 0))) {
				ok = true
				break
			}
		}
		ok = d.checkInitCap(st, word, ct, abbv)
	case capInit:
		st.origCap = true
		ok = d.checkInitCap(st, word, ct, abbv)
	}
	if ok {
		return true
	}
	if st.forbid || len(a.breaks) == 0 {
		return false
	}
	return d.checkBreaks(st, word)
}

// checkInitCap is Hunspell's INITCAP/ALLCAP tail: try the capitalized
// and the lowercase form; KEEPCASE words must match their case exactly.
func (d *Dict) checkInitCap(st *checkState, word string, ct, abbv int) bool {
	a := d.a
	scw := word
	if ct == capAll {
		scw = capitalize(word, a.turkic)
	}
	if ct == capInit {
		st.initCap = true
	}
	fs, found := d.checkWordFS(st, scw)
	st.initCap = false
	if st.forbid {
		return false
	}
	if found && fs.has(a.keepCase) && ct == capAll {
		found = false
	}
	if found {
		return true
	}
	if strings.HasPrefix(word, "İ") && !a.turkic {
		return false // dotted capital I outside Turkic languages
	}
	low := lowerString(word, a.turkic)
	fs, found = d.checkWordFS(st, low)
	if abbv > 0 && !found {
		fs, found = d.checkWordFS(st, low+".")
		if !found {
			if ct == capInit {
				st.initCap = true
			}
			fs, found = d.checkWordFS(st, scw+".")
			st.initCap = false
			if found && fs.has(a.keepCase) && ct == capAll {
				return false
			}
			return found
		}
	}
	if found && fs.has(a.keepCase) && (ct == capAll || !(a.checkSharps && strings.Contains(low, "ß"))) {
		return false
	}
	return found
}

// spellSharps tries the ß/ss variants of a CHECKSHARPS word.
func (d *Dict) spellSharps(st *checkState, w string, pos, n int) bool {
	if n >= 5 {
		return false
	}
	i := strings.Index(w[pos:], "ss")
	if i >= 0 {
		i += pos
		v := w[:i] + "ß" + w[i+2:]
		if d.spellSharps(st, v, i+len("ß"), n+1) {
			return true
		}
		return d.spellSharps(st, w, i+2, n+1)
	}
	if n > 0 {
		return d.checkWord(st, w)
	}
	return false
}

func (d *Dict) checkBreaks(st *checkState, word string) bool {
	a := d.a
	nbr := 0
	for _, b := range a.breaks {
		nbr += strings.Count(word, strings.Trim(b, "^$"))
	}
	if nbr >= 10 {
		return false
	}
	sub := func(w string) bool {
		s2 := &checkState{budget: st.budget, depth: st.depth + 1}
		ok := d.spell(s2, w)
		st.budget = s2.budget
		return ok
	}
	for _, b := range a.breaks {
		pl := len(b)
		if pl == 1 || pl > len(word) {
			continue
		}
		if b[0] == '^' && strings.HasPrefix(word, b[1:]) && sub(word[pl-1:]) {
			return true
		}
		if b[pl-1] == '$' && strings.HasSuffix(word, b[:pl-1]) && sub(word[:len(word)-pl+1]) {
			return true
		}
	}
	for _, b := range a.breaks {
		if strings.HasPrefix(b, "^") || strings.HasSuffix(b, "$") {
			continue
		}
		pl := len(b)
		found := strings.Index(word, b)
		if found > 0 && found < len(word)-pl {
			if f2 := strings.Index(word[found+1:], b); f2 >= 0 {
				f2 += found + 1
				if f2 > 0 && f2 < len(word)-pl {
					found = f2
				}
			}
			if sub(word[found+pl:]) && sub(word[:found]) {
				return true
			}
		}
		found = strings.Index(word, b)
		if found > 0 && found < len(word)-pl {
			if sub(word[found+pl:]) && sub(word[:found]) {
				return true
			}
		}
	}
	return false
}

// isNumber accepts numbers with single separators ("1,234.5", "1-2").
func isNumber(s string) bool {
	seen := false
	prevSep := true
	for i, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 0x660 && r <= 0x669, r >= 0x6F0 && r <= 0x6F9:
			seen = true
			prevSep = false
		case r == ',' || r == '.' || r == '-':
			if prevSep || i == 0 {
				return false
			}
			prevSep = true
		default:
			return false
		}
	}
	return seen && !prevSep
}

func (d *Dict) checkWord(st *checkState, w string) bool {
	_, ok := d.checkWordFS(st, w)
	return ok
}

// checkWordFS is Hunspell's checkword: dictionary lookup, then affixes,
// then compounds. It returns the flags of the root found.
func (d *Dict) checkWordFS(st *checkState, w string) (flagSet, bool) {
	a := d.a
	w = removeChars(w, a.ignore)
	if w == "" {
		return nil, false
	}
	first := true
	var found flagSet
	ok := false
	forbidden := false
	d.lookupRoot(st, w, func(fs flagSet) bool {
		if first {
			first = false
			if fs.has(a.forbidden) {
				forbidden = true
				return true
			}
		}
		if fs.has(a.needAffix) || fs.has(a.onlyInCompound) || (st.initCap && fs.has(a.onlyUpcase)) {
			return false
		}
		found, ok = fs, true
		return true
	})
	if forbidden {
		st.forbid = true
		return nil, false
	}
	if ok {
		return found, true
	}
	var avoid flag
	if st.initCap {
		avoid = a.onlyUpcase
	}
	if h, hok := d.affixCheck(st, w, 0, cpdNot, avoid); hok {
		if h.fs.has(a.onlyInCompound) || (st.initCap && h.fs.has(a.onlyUpcase)) {
			hok = false
		}
		if hok {
			if h.fs.has(a.forbidden) {
				st.forbid = true
				return nil, false
			}
			return h.fs, true
		}
	}
	if a.compounding() {
		if h, cok := d.compoundCheck(st, w, 0, 0, true); cok {
			return h.fs, true
		}
		if h, cok := d.compoundCheck(st, w, 0, 0, false); cok {
			// three or more parts: not when a simple typo fix exists
			if r, _ := utf8.DecodeRuneInString(w); (r >= '0' && r <= '9') || !d.hasSimpleSuggestion(w) {
				return h.fs, true
			}
		}
		if len(a.cpdRules) > 0 {
			if d.ruleCheck(st, w) {
				return nil, true
			}
		}
	}
	return nil, false
}

// ---- affix stripping ----

func (d *Dict) affixCheck(st *checkState, w string, need flag, inCpd int, avoid flag) (hit, bool) {
	if h, ok := d.prefixCheck(st, w, inCpd, need, avoid); ok {
		return h, true
	}
	if h, ok := d.suffixCheck(st, w, false, nil, 0, need, inCpd, avoid); ok {
		return h, true
	}
	if d.a.hasCont {
		if h, ok := d.suffixCheckTwoSfx(st, w, false, nil, need); ok {
			return h, true
		}
		if h, ok := d.prefixCheckTwoSfx(st, w, cpdNot, need); ok {
			return h, true
		}
	}
	return hit{}, false
}

func (d *Dict) prefixCheck(st *checkState, w string, inCpd int, need, avoid flag) (hit, bool) {
	a := d.a
	for _, l := range a.pfxLens {
		if l > len(w) {
			break
		}
		for _, e := range a.pfxByApp[w[:l]] {
			if inCpd == cpdNot && e.cont.has(a.onlyInCompound) {
				continue
			}
			if inCpd == cpdEnd && !e.cont.has(a.compoundPermit) {
				continue
			}
			h, ok := d.pfxCheckWord(st, e, w, inCpd, need, avoid)
			if ok {
				return h, true
			}
		}
	}
	return hit{}, false
}

func (d *Dict) pfxCheckWord(st *checkState, e *affix, w string, inCpd int, need, avoid flag) (hit, bool) {
	a := d.a
	tmpl := len(w) - len(e.app)
	if tmpl < 0 || (tmpl == 0 && !a.fullStrip) {
		return hit{}, false
	}
	root := e.strip + w[len(e.app):]
	if !e.cond.matchStart(root) {
		return hit{}, false
	}
	var res hit
	ok := d.lookupRoot(st, root, func(fs flagSet) bool {
		if !fs.has(e.flag) || e.cont.has(a.needAffix) || e.cont.has(a.circumfix) || (avoid != 0 && fs.has(avoid)) {
			return false
		}
		if need != 0 && !fs.has(need) && !e.cont.has(need) {
			return false
		}
		res = hit{fs: fs, root: root, pfx: e}
		return true
	})
	if ok {
		return res, true
	}
	if e.cross {
		return d.suffixCheck(st, root, true, e, 0, need, inCpd, avoid)
	}
	return hit{}, false
}

func (d *Dict) suffixApplicable(p, s *affix, cclass flag, inCpd int) bool {
	a := d.a
	if inCpd == cpdBegin && !(a.compoundPermit != 0 && s.cont.has(a.compoundPermit)) {
		return false
	}
	if a.circumfix != 0 {
		inP := p != nil && p.cont.has(a.circumfix)
		if inP != s.cont.has(a.circumfix) {
			return false
		}
	}
	if inCpd == cpdNot && s.cont.has(a.onlyInCompound) {
		return false
	}
	if cclass == 0 && s.cont.has(a.needAffix) && !(p != nil && !p.cont.has(a.needAffix)) {
		return false
	}
	return true
}

func (d *Dict) suffixCheck(st *checkState, w string, xprod bool, ppfx *affix, cclass, need flag, inCpd int, avoid flag) (hit, bool) {
	a := d.a
	var bad flag
	if inCpd == cpdNot {
		bad = a.onlyInCompound
	}
	for _, l := range a.sfxLens {
		if l > len(w) {
			break
		}
		if l > 0 && len(w) == 0 {
			break
		}
		for _, e := range a.sfxByApp[w[len(w)-l:]] {
			if cclass != 0 && len(e.cont) == 0 {
				continue
			}
			if !d.suffixApplicable(ppfx, e, cclass, inCpd) {
				continue
			}
			if l > 0 && inCpd == cpdEnd && ppfx == nil && e.cont.has(a.onlyInCompound) {
				continue
			}
			h, ok := d.sfxCheckWord(st, e, w, xprod, ppfx, cclass, need, bad, avoid)
			if ok {
				return h, true
			}
		}
	}
	return hit{}, false
}

func (d *Dict) sfxCheckWord(st *checkState, e *affix, w string, xprod bool, ep *affix, cclass, need, bad, avoid flag) (hit, bool) {
	a := d.a
	if xprod && !e.cross {
		return hit{}, false
	}
	tmpl := len(w) - len(e.app)
	if tmpl < 0 || (tmpl == 0 && !a.fullStrip) {
		return hit{}, false
	}
	root := w[:tmpl] + e.strip
	if !e.cond.matchEnd(root) {
		return hit{}, false
	}
	var res hit
	ok := d.lookupRoot(st, root, func(fs flagSet) bool {
		inDic := fs.has(e.flag)
		inPfx := ep != nil && ep.cont.has(e.flag)
		if !inDic && !inPfx {
			return false
		}
		if xprod {
			if !(ep != nil && fs.has(ep.flag)) && !(ep != nil && e.cont.has(ep.flag)) {
				return false
			}
		}
		if cclass != 0 && !e.cont.has(cclass) {
			return false
		}
		if (bad != 0 && fs.has(bad)) || (avoid != 0 && fs.has(avoid)) {
			return false
		}
		if need != 0 && !fs.has(need) && !e.cont.has(need) {
			return false
		}
		res = hit{fs: fs, root: root, pfx: ep, sfx: e}
		return true
	})
	return res, ok
}

func (d *Dict) suffixCheckTwoSfx(st *checkState, w string, xprod bool, ppfx *affix, need flag) (hit, bool) {
	a := d.a
	for _, l := range a.sfxLens {
		if l > len(w) {
			break
		}
		for _, e := range a.sfxByApp[w[len(w)-l:]] {
			if !a.contFlag[e.flag] {
				continue
			}
			if xprod && !e.cross {
				continue
			}
			tmpl := len(w) - len(e.app)
			if tmpl < 0 || (tmpl == 0 && !a.fullStrip) {
				continue
			}
			root := w[:tmpl] + e.strip
			if !e.cond.matchEnd(root) {
				continue
			}
			var h hit
			var ok bool
			if ppfx != nil && !e.cont.has(ppfx.flag) {
				h, ok = d.suffixCheck(st, root, xprod, ppfx, e.flag, need, cpdNot, 0)
			} else {
				h, ok = d.suffixCheck(st, root, false, nil, e.flag, need, cpdNot, 0)
			}
			if ok {
				h.sfx = e
				return h, true
			}
		}
	}
	return hit{}, false
}

func (d *Dict) prefixCheckTwoSfx(st *checkState, w string, inCpd int, need flag) (hit, bool) {
	a := d.a
	for _, l := range a.pfxLens {
		if l > len(w) {
			break
		}
		for _, e := range a.pfxByApp[w[:l]] {
			tmpl := len(w) - len(e.app)
			if tmpl < 0 || (tmpl == 0 && !a.fullStrip) {
				continue
			}
			root := e.strip + w[len(e.app):]
			if !e.cond.matchStart(root) {
				continue
			}
			if e.cross && inCpd != cpdBegin {
				if h, ok := d.suffixCheckTwoSfx(st, root, true, e, need); ok {
					h.pfx = e
					return h, true
				}
			}
		}
	}
	return hit{}, false
}

// ---- compounding ----

// runeOffsets returns the byte offset of every rune boundary of s.
func runeCount(s string) int { return utf8.RuneCountInString(s) }

func (d *Dict) compoundCheck(st *checkState, word string, wordnum, wnum int, twoOnly bool) (hit, bool) {
	a := d.a
	if a.compoundFlag == 0 && a.compoundBegin == 0 && a.compoundMiddle == 0 {
		return hit{}, false
	}
	if wnum+1 >= 100 || st.budget <= 0 {
		return hit{}, false
	}
	n := runeCount(word)
	cmin := a.compoundMin
	if n < 2*cmin {
		return hit{}, false
	}
	// byte offsets of rune boundaries
	offs := make([]int, 0, n+1)
	for i := range word {
		offs = append(offs, i)
	}
	offs = append(offs, len(word))
	for ri := cmin; ri <= n-cmin+1; ri++ {
		if st.budget <= 0 {
			return hit{}, false
		}
		i := offs[ri]
		if ri <= n-cmin {
			if h, ok := d.compoundSplit(st, word, i, wordnum, wnum, twoOnly); ok {
				return h, true
			}
		}
		if a.simplTriple && i >= 2 && word[i-1] == word[i-2] {
			// "Schiffahrt": the second part is "fahrt"
			if h, ok := d.compoundSplitAt(st, word, i, i-1, wordnum, wnum, twoOnly); ok {
				return h, true
			}
		}
	}
	if a.hasCpdRepl {
		for ri := 1; ri < n; ri++ {
			if st.budget <= 0 {
				return hit{}, false
			}
			i := offs[ri]
			for idx := range a.cpdPatterns {
				p := &a.cpdPatterns[idx]
				if p.repl == "" || !strings.HasPrefix(word[i:], p.repl) {
					continue
				}
				part := word[:i] + p.end
				rest := p.begin + word[i+len(p.repl):]
				if len(part)+len(rest) > maxWordBytes || len(rest) >= len(word) {
					continue
				}
				if runeCount(part) < cmin || runeCount(rest) < cmin {
					continue
				}
				if h, ok := d.compoundSplitParts(st, word, part, rest, i, i, p, wordnum, wnum, twoOnly); ok {
					return h, true
				}
			}
		}
	}
	return hit{}, false
}

func (d *Dict) compoundSplit(st *checkState, word string, i, wordnum, wnum int, twoOnly bool) (hit, bool) {
	return d.compoundSplitAt(st, word, i, i, wordnum, wnum, twoOnly)
}

// compoundSplitAt checks word[:i] as a compound part and word[j:] as the
// rest (j < i for simplified triple letters).
func (d *Dict) compoundSplitAt(st *checkState, word string, i, j, wordnum, wnum int, twoOnly bool) (hit, bool) {
	return d.compoundSplitParts(st, word, word[:i], word[j:], i, j, nil, wordnum, wnum, twoOnly)
}

// compoundSplitParts checks part as a compound part and rest as the
// remaining compound. When replPat is non-nil, the split comes from a
// 3-field CHECKCOMPOUNDPATTERN replacement at byte offset i.
func (d *Dict) compoundSplitParts(st *checkState, word, part, rest string, i, j int, replPat *cpdPattern, wordnum, wnum int, twoOnly bool) (hit, bool) {
	a := d.a
	var first hit
	found := false
	stop := false
	firstEntry := true
	d.lookupRoot(st, part, func(fs flagSet) bool {
		if firstEntry {
			firstEntry = false
			if fs.has(a.compoundForbid) {
				stop = true
				return true
			}
		}
		if fs.has(a.needAffix) {
			return false
		}
		if (a.compoundFlag != 0 && fs.has(a.compoundFlag)) ||
			(a.compoundBegin != 0 && wordnum == 0 && fs.has(a.compoundBegin)) ||
			(a.compoundMiddle != 0 && wordnum > 0 && fs.has(a.compoundMiddle)) {
			first, found = hit{fs: fs, root: part}, true
			return true
		}
		return false
	})
	if stop {
		return hit{}, false
	}
	checkedPrefix := false
	if found {
		if first.fs.has(a.forbidden) || first.fs.has(a.onlyUpcase) {
			return hit{}, false
		}
	} else {
		var h hit
		ok := false
		if a.compoundFlag != 0 {
			h, ok = d.prefixCheck(st, part, cpdBegin, a.compoundFlag, 0)
			if !ok {
				h, ok = d.suffixCheck(st, part, false, nil, 0, a.compoundFlag, cpdBegin, 0)
				if !ok && a.moreSuffixes {
					h, ok = d.suffixCheckTwoSfx(st, part, false, nil, a.compoundFlag)
				}
				if ok && h.sfx != nil && (h.sfx.cont.has(a.compoundForbid) || h.sfx.cont.has(a.compoundEnd)) {
					ok = false
				}
			}
		}
		if !ok && wordnum == 0 && a.compoundBegin != 0 {
			h, ok = d.suffixCheck(st, part, false, nil, 0, a.compoundBegin, cpdBegin, 0)
			if !ok && a.moreSuffixes {
				h, ok = d.suffixCheckTwoSfx(st, part, false, nil, a.compoundBegin)
			}
			if !ok {
				h, ok = d.prefixCheck(st, part, cpdBegin, a.compoundBegin, 0)
			}
		}
		if !ok && wordnum > 0 && a.compoundMiddle != 0 {
			h, ok = d.suffixCheck(st, part, false, nil, 0, a.compoundMiddle, cpdBegin, 0)
			if !ok && a.moreSuffixes {
				h, ok = d.suffixCheckTwoSfx(st, part, false, nil, a.compoundMiddle)
			}
			if !ok {
				h, ok = d.prefixCheck(st, part, cpdBegin, a.compoundMiddle, 0)
			}
		}
		if !ok {
			return hit{}, false
		}
		first, found, checkedPrefix = h, true, true
		if affixHas(h, a.compoundForbid) {
			return hit{}, false
		}
		if first.fs.has(a.forbidden) || first.fs.has(a.onlyUpcase) {
			return hit{}, false
		}
	}
	if replPat != nil {
		if replPat.endF != 0 && !joinHas(first, replPat.endF) {
			return hit{}, false
		}
		if replPat.endZero && !(first.root != "" && strings.HasSuffix(part, first.root)) {
			return hit{}, false
		}
	}
	if first.fs.has(a.compoundRoot) {
		wordnum++
	}
	okFirst := checkedPrefix || first.fs.has(a.compoundFlag) ||
		(wordnum == 0 && first.fs.has(a.compoundBegin)) ||
		(wordnum > 0 && first.fs.has(a.compoundMiddle))
	if !okFirst {
		return hit{}, false
	}
	if replPat == nil {
		if a.checkTriple && i < len(word) && word[i-1] == word[i] && ((i > 1 && word[i-1] == word[i-2]) || (i+1 < len(word) && word[i-1] == word[i+1])) && i == j {
			return hit{}, false
		}
		if a.checkCase && i < len(word) && cpdCaseBad(word, i, a.turkic) {
			return hit{}, false
		}
	}
	if rest == "" {
		return hit{}, false
	}
	patOK := func(h2 hit) bool {
		if replPat != nil {
			return replPat.beginF == 0 || joinHas(h2, replPat.beginF)
		}
		return !d.cpdPatBad(word, i, first, h2)
	}
	maxOK := func(wn int) bool { return a.compoundWordMax == -1 || wn+1 < a.compoundWordMax }
	// the rest as a single dictionary word
	var second hit
	sfound := false
	bad := false
	d.lookupRoot(st, rest, func(fs flagSet) bool {
		if fs.has(a.needAffix) {
			return false
		}
		if (a.compoundFlag != 0 && fs.has(a.compoundFlag)) || (a.compoundEnd != 0 && fs.has(a.compoundEnd)) {
			second, sfound = hit{fs: fs, root: rest}, true
			return true
		}
		return false
	})
	if sfound && a.forceUCase != 0 && second.fs.has(a.forceUCase) && !st.origCap {
		sfound = false
	}
	if sfound && (second.fs.has(a.forbidden) || second.fs.has(a.onlyUpcase)) {
		return hit{}, false
	}
	if sfound && maxOK(wordnum) && patOK(second) && !(a.checkDup && second.root == first.root) {
		if (a.checkRep && d.cpdRepBad(st, word)) || bad || d.cpdWordPairBad(st, word) {
			return hit{}, false
		}
		return first, true
	}
	// the rest with affixes
	var h2 hit
	ok2 := false
	if a.compoundFlag != 0 {
		h2, ok2 = d.affixCheck(st, rest, a.compoundFlag, cpdEnd, 0)
	}
	if !ok2 && a.compoundEnd != 0 {
		h2, ok2 = d.affixCheck(st, rest, a.compoundEnd, cpdEnd, 0)
	}
	if ok2 && !patOK(h2) {
		ok2 = false
	}
	if ok2 && affixHas(h2, a.compoundForbid) {
		ok2 = false
	}
	if ok2 && a.forceUCase != 0 && h2.fs.has(a.forceUCase) && !st.origCap {
		ok2 = false
	}
	if ok2 && (h2.fs.has(a.forbidden) || h2.fs.has(a.onlyUpcase)) {
		return hit{}, false
	}
	wn2 := wordnum
	if ok2 && h2.fs.has(a.compoundRoot) {
		wn2++
	}
	if ok2 && maxOK(wn2) && !(a.checkDup && h2.root == first.root) {
		if (a.checkRep && d.cpdRepBad(st, word)) || d.cpdWordPairBad(st, word) {
			return hit{}, false
		}
		return first, true
	}
	// three or more parts
	if !twoOnly && wordnum+2 < 100 && wnum+1 < 100 {
		if h3, ok3 := d.compoundCheck(st, rest, wordnum+1, wnum+1, false); ok3 {
			if !patOK(h3) {
				return hit{}, false
			}
			if (a.checkRep && d.cpdRepBad(st, word)) || d.cpdWordPairBad(st, word) {
				return hit{}, false
			}
			if replPat == nil && h3.root != "" && strings.HasPrefix(rest, h3.root) {
				// the first two parts alone must not be a REP fault or a word pair
				two := word[:j+len(h3.root)]
				if (a.checkRep && d.cpdRepBad(st, two)) || d.cpdWordPairBad(st, two) {
					return hit{}, false
				}
			}
			return first, true
		}
	}
	return hit{}, false
}

func affixHas(h hit, f flag) bool {
	if f == 0 {
		return false
	}
	return (h.pfx != nil && h.pfx.cont.has(f)) || (h.sfx != nil && h.sfx.cont.has(f))
}

// cpdCaseBad: CHECKCOMPOUNDCASE forbids an uppercase letter at a compound
// boundary.
func cpdCaseBad(word string, i int, turkic bool) bool {
	a, _ := utf8.DecodeLastRuneInString(word[:i])
	b, _ := utf8.DecodeRuneInString(word[i:])
	isUp := func(r rune) bool { return toUpper(r, turkic) == r && toLower(r, turkic) != r }
	return (isUp(a) || isUp(b)) && a != '-' && b != '-'
}

// cpdPatBad applies CHECKCOMPOUNDPATTERN at boundary i.
func (d *Dict) cpdPatBad(word string, i int, h1, h2 hit) bool {
	for _, p := range d.a.cpdPatterns {
		if !strings.HasPrefix(word[i:], p.begin) {
			continue
		}
		if p.endF != 0 && !joinHas(h1, p.endF) {
			continue
		}
		if p.beginF != 0 && h2.fs != nil && !joinHas(h2, p.beginF) {
			continue
		}
		switch {
		case p.endZero:
			if h1.root != "" && strings.HasSuffix(word[:i], h1.root) {
				return true
			}
		case p.end == "" || strings.HasSuffix(word[:i], p.end):
			return true
		}
	}
	return false
}

func joinHas(h hit, f flag) bool {
	return h.fs.has(f) || affixHas(h, f)
}

// cpdRepBad: CHECKCOMPOUNDREP forbids compounds that are a REP variant of
// a dictionary word.
func (d *Dict) cpdRepBad(st *checkState, word string) bool {
	for _, r := range d.a.reps {
		if r.start || r.end {
			continue
		}
		for k, n := 0, 0; n < 20; n++ {
			idx := strings.Index(word[k:], r.from)
			if idx < 0 {
				break
			}
			idx += k
			cand := word[:idx] + r.to + word[idx+len(r.from):]
			if d.simpleCheck(st, cand) {
				return true
			}
			k = idx + 1
		}
	}
	return false
}

// cpdWordPairBad forbids compounds listed in the dictionary as a word
// pair ("forbidden root").
func (d *Dict) cpdWordPairBad(st *checkState, word string) bool {
	if len(word) <= 2 {
		return false
	}
	for i := range word {
		if i == 0 {
			continue
		}
		if d.simpleCheck(st, word[:i]+" "+word[i:]) {
			return true
		}
	}
	return false
}

// simpleCheck is a lookup with affixes but without compounding.
func (d *Dict) simpleCheck(st *checkState, w string) bool {
	a := d.a
	ok := false
	if d.lookupRoot(st, w, func(fs flagSet) bool {
		if fs.has(a.forbidden) || fs.has(a.needAffix) || fs.has(a.onlyInCompound) {
			return false
		}
		ok = true
		return true
	}) {
		return ok
	}
	h, hok := d.affixCheck(st, w, 0, cpdNot, 0)
	return hok && !h.fs.has(a.forbidden) && !h.fs.has(a.onlyInCompound)
}

// ruleCheck applies COMPOUNDRULE: word must split into dictionary words
// whose flags match one of the rules.
func (d *Dict) ruleCheck(st *checkState, word string) bool {
	var parts []flagSet
	return d.ruleSplit(st, word, &parts)
}

func (d *Dict) ruleSplit(st *checkState, rest string, parts *[]flagSet) bool {
	a := d.a
	if len(*parts) >= 20 || st.budget <= 0 {
		return false
	}
	cmin := a.compoundMin
	n := 0
	for i := range rest {
		if i == 0 {
			continue
		}
		n++
		_ = n
		if runeCount(rest[:i]) < cmin {
			continue
		}
		part := rest[:i]
		matched := false
		d.lookupRoot(st, part, func(fs flagSet) bool {
			if fs.has(a.needAffix) || !d.hasRuleFlag(fs) {
				return false
			}
			*parts = append(*parts, fs)
			if d.ruleSplit(st, rest[i:], parts) {
				matched = true
				return true
			}
			*parts = (*parts)[:len(*parts)-1]
			return false
		})
		if matched {
			return true
		}
	}
	// rest as the last part
	if runeCount(rest) < cmin || len(*parts) == 0 {
		return false
	}
	done := false
	try := func(fs flagSet) bool {
		*parts = append(*parts, fs)
		for _, r := range a.cpdRules {
			if matchRule(r, *parts) {
				done = true
				break
			}
		}
		*parts = (*parts)[:len(*parts)-1]
		return done
	}
	d.lookupRoot(st, rest, func(fs flagSet) bool {
		if fs.has(a.needAffix) {
			return false
		}
		return try(fs)
	})
	if !done {
		if h, ok := d.affixCheck(st, rest, 0, cpdEnd, 0); ok {
			try(h.fs)
		}
	}
	return done
}

func (d *Dict) hasRuleFlag(fs flagSet) bool {
	for _, f := range fs {
		if d.a.ruleFlags[f] {
			return true
		}
	}
	return false
}

// matchRule matches a sequence of flag sets against a rule with * and ?.
func matchRule(r []ruleItem, parts []flagSet) bool {
	var rec func(ri, pi int) bool
	steps := 0
	rec = func(ri, pi int) bool {
		steps++
		if steps > 10000 {
			return false
		}
		if ri == len(r) {
			return pi == len(parts)
		}
		it := r[ri]
		switch it.quant {
		case '*':
			if rec(ri+1, pi) {
				return true
			}
			for k := pi; k < len(parts) && parts[k].has(it.f); k++ {
				if rec(ri+1, k+1) {
					return true
				}
			}
			return false
		case '?':
			if rec(ri+1, pi) {
				return true
			}
			return pi < len(parts) && parts[pi].has(it.f) && rec(ri+1, pi+1)
		}
		return pi < len(parts) && parts[pi].has(it.f) && rec(ri+1, pi+1)
	}
	return rec(0, 0)
}
