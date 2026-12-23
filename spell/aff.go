package spell

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
)

// Limits bound what a dictionary may make the parser allocate.
type Limits struct {
	MaxAffBytes   int // .aff file size
	MaxDicBytes   int // .dic file size
	MaxWords      int // dictionary entries (including hidden forms)
	MaxAffixes    int // PFX/SFX entries
	MaxTableLines int // entries of each of REP, MAP, ICONV, OCONV, BREAK, AF, COMPOUNDRULE, ...
}

// DefaultLimits fit every LibreOffice dictionary with a wide margin.
var DefaultLimits = Limits{
	MaxAffBytes:   16 << 20,
	MaxDicBytes:   64 << 20,
	MaxWords:      6 << 20,
	MaxAffixes:    1 << 20,
	MaxTableLines: 1 << 16,
}

const (
	maxLineLen   = 1 << 16
	maxCondItems = 256
	maxFlags     = 65000 // distinct flags
	maxWordBytes = 360   // longer words are rejected (Hunspell MAXWORDLEN is 100 chars)
)

var (
	ErrTooLarge = errors.New("spell: dictionary exceeds limits")
	ErrEncoding = errors.New("spell: unsupported dictionary encoding")
)

type flag = uint16

// flagSet is a sorted set of flags.
type flagSet []flag

func (s flagSet) has(f flag) bool {
	if f == 0 {
		return false
	}
	if len(s) < 8 {
		for _, x := range s {
			if x == f {
				return true
			}
		}
		return false
	}
	lo, hi := 0, len(s)
	for lo < hi {
		m := (lo + hi) / 2
		switch {
		case s[m] == f:
			return true
		case s[m] < f:
			lo = m + 1
		default:
			hi = m
		}
	}
	return false
}

func sortFlags(s []flag) flagSet {
	// insertion sort for the usual small sets (some dictionaries, e.g.
	// Turkish, give words thousands of flags)
	if len(s) > 24 {
		slices.Sort(s)
	} else {
		for i := 1; i < len(s); i++ {
			for j := i; j > 0 && s[j] < s[j-1]; j-- {
				s[j], s[j-1] = s[j-1], s[j]
			}
		}
	}
	out := s[:0]
	for i, f := range s {
		if f == 0 || (i > 0 && f == s[i-1]) {
			continue
		}
		out = append(out, f)
	}
	return flagSet(out)
}

// flag modes
const (
	flagShort = iota
	flagLong
	flagNum
	flagUTF8
)

// condItem is one character position of an affix condition.
type condItem struct {
	any   bool
	neg   bool
	chars string // set members (or the single literal)
}

func (c condItem) match(r rune) bool {
	if c.any {
		return true
	}
	in := strings.ContainsRune(c.chars, r)
	return in != c.neg
}

type condition []condItem

func parseCondition(s string) condition {
	if s == "" || s == "." {
		return nil
	}
	var out condition
	for i := 0; i < len(s) && len(out) < maxCondItems; {
		switch s[i] {
		case '.':
			out = append(out, condItem{any: true})
			i++
		case '[':
			j := strings.IndexByte(s[i:], ']')
			if j < 0 {
				// unterminated: treat the rest as a set
				j = len(s) - i
			}
			body := s[i+1 : i+j]
			it := condItem{}
			if strings.HasPrefix(body, "^") {
				it.neg = true
				body = body[1:]
			}
			it.chars = body
			out = append(out, it)
			i += j + 1
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			out = append(out, condItem{chars: string(r)})
			i += n
		}
	}
	// all-"any" conditions are no conditions
	for _, it := range out {
		if !it.any {
			return out
		}
	}
	return nil
}

// matchStart reports whether the condition matches the beginning of s.
func (c condition) matchStart(s string) bool {
	for _, it := range c {
		r, n := utf8.DecodeRuneInString(s)
		if n == 0 || !it.match(r) {
			return false
		}
		s = s[n:]
	}
	return true
}

// matchEnd reports whether the condition matches the end of s.
func (c condition) matchEnd(s string) bool {
	for i := len(c) - 1; i >= 0; i-- {
		r, n := utf8.DecodeLastRuneInString(s)
		if n == 0 || !c[i].match(r) {
			return false
		}
		s = s[:len(s)-n]
	}
	return true
}

// affix is one PFX or SFX rule.
type affix struct {
	flag  flag
	pfx   bool
	cross bool
	strip string
	app   string
	cont  flagSet
	cond  condition
}

type repEntry struct {
	from, to   string
	start, end bool // ^ / $ anchors
}

type cpdPattern struct {
	end, begin   string // end chars of the first part, begin chars of the second
	endF, beginF flag   // optional flag conditions
	endZero      bool   // "0": the first part is an unaffixed stem
	repl         string // replacement (simplified patterns are not supported: such entries are skipped)
}

type ruleItem struct {
	f     flag
	quant byte // 0, '*' or '?'
}

// convTable is an ICONV/OCONV table: longest match wins at each position.
type convTable struct {
	from []string
	to   []string
	max  int
}

func (t *convTable) add(from, to string) {
	from = strings.ReplaceAll(from, "_", " ")
	to = strings.ReplaceAll(to, "_", " ")
	if from == "" {
		return
	}
	t.from = append(t.from, from)
	t.to = append(t.to, to)
	if len(from) > t.max {
		t.max = len(from)
	}
}

func (t *convTable) conv(s string) string {
	if len(t.from) == 0 {
		return s
	}
	var b strings.Builder
	changed := false
	for i := 0; i < len(s); {
		best := -1
		for k, f := range t.from {
			if len(f) > len(s)-i || (best >= 0 && len(f) <= len(t.from[best])) {
				continue
			}
			if s[i:i+len(f)] == f {
				best = k
			}
		}
		if best < 0 {
			_, n := utf8.DecodeRuneInString(s[i:])
			b.WriteString(s[i : i+n])
			i += n
			continue
		}
		changed = true
		b.WriteString(t.to[best])
		i += len(t.from[best])
		if b.Len() > 4*len(s)+64 {
			return s // runaway growth
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

// aff holds the parsed .aff file.
type aff struct {
	flagMode  int
	flagIDs   map[string]flag
	numIDs    []flag    // FLAG num: number -> flag (lazily allocated)
	byteIDs   [256]flag // one-character flags below U+0100
	nflags    int
	afAliases []flagSet

	pfxByApp map[string][]*affix
	sfxByApp map[string][]*affix
	pfxLens  []int // distinct append lengths (bytes), ascending
	sfxLens  []int
	pfxs     []*affix
	sfxs     []*affix
	contFlag map[flag]bool // flags used in some continuation class
	hasCont  bool
	declared map[flag]byte // 'P' or 'S' per declared affix flag

	try       string
	keys      []string
	reps      []repEntry
	maps      [][]string
	iconv     convTable
	oconv     convTable
	wordChars string
	ignore    string
	breaks    []string
	lang      string
	turkic    bool

	keepCase, forbidden, noSuggest, needAffix, onlyInCompound flag
	circumfix, forceUCase, warn, subStandard                  flag
	compoundFlag, compoundBegin, compoundMiddle, compoundEnd  flag
	compoundRoot, compoundPermit, compoundForbid              flag
	onlyUpcase                                                flag // internal: hidden capitalized forms

	compoundMin     int
	compoundWordMax int
	checkDup        bool
	checkRep        bool
	checkTriple     bool
	simplTriple     bool
	checkCase       bool
	moreSuffixes    bool
	cpdPatterns     []cpdPattern
	cpdRules        [][]ruleItem
	ruleFlags       map[flag]bool
	fullStrip       bool
	checkSharps     bool
	forbidWarn      bool
	complexPrefixes bool

	maxNgramSugs int
	maxCpdSugs   int
	noSplitSugs  bool
	onlyMaxDiff  bool
	maxDiff      int
	sugsWithDots bool

	lim Limits
}

func (a *aff) compounding() bool {
	return a.compoundFlag != 0 || a.compoundBegin != 0 || a.compoundEnd != 0 || len(a.cpdRules) > 0
}

// internFlag returns the id of a flag token (0 if the table is full).
func (a *aff) internFlag(tok string) flag {
	if tok == "" {
		return 0
	}
	if id, ok := a.flagIDs[tok]; ok {
		return id
	}
	if a.nflags >= maxFlags {
		return 0
	}
	a.nflags++
	id := flag(a.nflags)
	a.flagIDs[tok] = id
	return id
}

// numFlag interns numeric flag n (1..65535) through a direct table.
func (a *aff) numFlag(n int) flag {
	if a.numIDs == nil {
		a.numIDs = make([]flag, 65536)
	}
	if id := a.numIDs[n]; id != 0 {
		return id
	}
	id := a.internFlag("#" + strconv.Itoa(n))
	a.numIDs[n] = id
	return id
}

// runeFlag interns a one-character flag (fast path below U+0100).
func (a *aff) runeFlag(r rune) flag {
	if r < 0x100 {
		if id := a.byteIDs[r]; id != 0 {
			return id
		}
		id := a.internFlag(string(r))
		a.byteIDs[r] = id
		return id
	}
	return a.internFlag(string(r))
}

// maxFlagsPerField bounds the flags of one field (Turkish words have up
// to ~4000).
const maxFlagsPerField = 8192

// parseFlags decodes a flag field (no alias resolution).
func (a *aff) parseFlags(s string) []flag {
	var out []flag
	switch a.flagMode {
	case flagLong:
		rs := []rune(s)
		for i := 0; i < len(rs); i += 2 {
			if i+1 >= len(rs) {
				out = append(out, a.internFlag(string(rs[i:i+1])))
				break
			}
			out = append(out, a.internFlag(string(rs[i:i+2])))
			if len(out) >= maxFlagsPerField {
				break
			}
		}
	case flagNum:
		out = make([]flag, 0, strings.Count(s, ",")+1)
		for len(s) > 0 && len(out) < maxFlagsPerField {
			p := s
			if i := strings.IndexByte(s, ','); i >= 0 {
				p, s = s[:i], s[i+1:]
			} else {
				s = ""
			}
			p = strings.TrimSpace(p)
			n := 0
			ok := p != "" && len(p) <= 5
			for i := 0; ok && i < len(p); i++ {
				c := p[i]
				if c < '0' || c > '9' {
					ok = false
				}
				n = n*10 + int(c-'0')
			}
			if !ok || n <= 0 || n > 65535 {
				continue
			}
			out = append(out, a.numFlag(n))
		}
	default: // short and UTF-8: one character per flag
		for _, r := range s {
			out = append(out, a.runeFlag(r))
			if len(out) >= maxFlagsPerField {
				break
			}
		}
	}
	return out
}

// flagsOf decodes a flag field, resolving AF aliases.
func (a *aff) flagsOf(s string) flagSet {
	if len(a.afAliases) > 0 && isDigits(s) {
		n, err := strconv.Atoi(s)
		if err == nil && n >= 1 && n <= len(a.afAliases) {
			return a.afAliases[n-1]
		}
		return nil
	}
	return sortFlags(a.parseFlags(s))
}

// oneFlag decodes a directive's single flag argument.
func (a *aff) oneFlag(s string) flag {
	fs := a.parseFlags(s)
	if len(fs) == 0 {
		return 0
	}
	return fs[0]
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// encodingFor maps a Hunspell SET name to a decoder (nil for UTF-8).
func encodingFor(name string) (encoding.Encoding, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "", "utf-8", "utf8":
		return nil, nil
	case "iso8859-1", "iso-8859-1":
		return charmap.ISO8859_1, nil
	case "microsoft-cp1251", "cp1251":
		return charmap.Windows1251, nil
	case "tis620-2533", "tis620", "tis-620":
		return charmap.Windows874, nil
	case "iscii-devanagari":
		return nil, ErrEncoding
	}
	if strings.HasPrefix(n, "iso8859-") {
		n = "iso-8859-" + n[len("iso8859-"):]
	}
	e, err := htmlindex.Get(n)
	if err != nil {
		return nil, ErrEncoding
	}
	return e, nil
}

// affEncoding returns the decoder for an .aff file: its SET directive,
// else ISO8859-1 as in Hunspell (unless the file is valid non-ASCII
// UTF-8, which a Latin-1 reading would garble).
func affEncoding(affData, dicData []byte) (encoding.Encoding, error) {
	set := sniffSet(affData)
	if set == "" {
		if utf8.Valid(affData) && (!isASCII(affData) || utf8.Valid(dicData)) {
			return nil, nil
		}
		return charmap.ISO8859_1, nil
	}
	return encodingFor(set)
}

func isASCII(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// sniffSet finds the SET directive in raw .aff bytes.
func sniffSet(b []byte) string {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		line := b
		if i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			b = nil
		}
		line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("\xef\xbb\xbf")))
		if bytes.HasPrefix(line, []byte("SET")) && len(line) > 3 && (line[3] == ' ' || line[3] == '\t') {
			f := strings.Fields(string(line))
			if len(f) >= 2 {
				return f[1]
			}
		}
	}
	return ""
}

// decodeText converts b to valid UTF-8 using enc (nil: UTF-8, invalid
// sequences replaced).
func decodeText(b []byte, enc encoding.Encoding) (string, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if enc == nil {
		return strings.ToValidUTF8(string(b), "\uFFFD"), nil
	}
	out, err := enc.NewDecoder().Bytes(b)
	if err != nil {
		return "", ErrEncoding
	}
	return strings.ToValidUTF8(string(out), "\uFFFD"), nil
}

// lineIter yields the lines of s without their terminators, skipping
// over-long lines.
func eachLine(s string, fn func(line string) bool) {
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		line := s
		if i >= 0 {
			line, s = s[:i], s[i+1:]
		} else {
			s = ""
		}
		line = strings.TrimRight(line, "\r")
		if len(line) > maxLineLen {
			continue
		}
		if !fn(line) {
			return
		}
	}
}

// parseAff parses decoded .aff text.
func parseAff(text string, lim Limits) (*aff, error) {
	a := &aff{
		flagIDs:         map[string]flag{},
		pfxByApp:        map[string][]*affix{},
		sfxByApp:        map[string][]*affix{},
		contFlag:        map[flag]bool{},
		declared:        map[flag]byte{},
		compoundMin:     3,
		compoundWordMax: -1,
		maxNgramSugs:    4,
		maxCpdSugs:      3,
		maxDiff:         -1,
		lim:             lim,
	}
	// FLAG must be known before any flag is decoded: pre-scan.
	eachLine(text, func(line string) bool {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "FLAG" {
			switch strings.ToLower(f[1]) {
			case "long":
				a.flagMode = flagLong
			case "num":
				a.flagMode = flagNum
			case "utf-8", "utf8":
				a.flagMode = flagUTF8
			}
			return false
		}
		return true
	})
	tableSeen := map[string]bool{}
	tableCount := map[string]int{}
	var errTooLarge bool
	// affix header state: count of entries still expected for a flag
	type hdr struct {
		cross bool
		left  int
	}
	pending := map[string]*hdr{} // key "P"+flagtoken / "S"+flagtoken
	breaksSet := false
	naffix := 0

	table := func(kw string, f []string) bool {
		// first line with a numeric argument is the header
		if !tableSeen[kw] {
			tableSeen[kw] = true
			if len(f) == 2 && isDigits(f[1]) {
				return false
			}
		}
		if tableCount[kw] >= lim.MaxTableLines {
			errTooLarge = true
			return false
		}
		tableCount[kw]++
		return true
	}

	eachLine(text, func(line string) bool {
		if errTooLarge {
			return false
		}
		line = strings.TrimPrefix(line, "\ufeff")
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			return true
		}
		kw := f[0]
		arg := ""
		if len(f) > 1 {
			arg = f[1]
		}
		switch kw {
		case "TRY":
			a.try = arg
		case "KEY":
			if arg != "" {
				a.keys = strings.Split(arg, "|")
			}
		case "WORDCHARS":
			a.wordChars = arg
		case "IGNORE":
			a.ignore = arg
		case "LANG":
			a.lang = arg
			l := strings.ToLower(arg)
			a.turkic = strings.HasPrefix(l, "tr") || strings.HasPrefix(l, "az") || strings.HasPrefix(l, "crh")
		case "KEEPCASE":
			a.keepCase = a.oneFlag(arg)
		case "FORBIDDENWORD":
			a.forbidden = a.oneFlag(arg)
		case "NOSUGGEST":
			a.noSuggest = a.oneFlag(arg)
		case "NEEDAFFIX", "PSEUDOROOT":
			a.needAffix = a.oneFlag(arg)
		case "ONLYINCOMPOUND":
			a.onlyInCompound = a.oneFlag(arg)
		case "CIRCUMFIX":
			a.circumfix = a.oneFlag(arg)
		case "FORCEUCASE":
			a.forceUCase = a.oneFlag(arg)
		case "WARN":
			a.warn = a.oneFlag(arg)
		case "FORBIDWARN":
			a.forbidWarn = true
		case "SUBSTANDARD":
			a.subStandard = a.oneFlag(arg)
		case "COMPOUNDFLAG":
			a.compoundFlag = a.oneFlag(arg)
		case "COMPOUNDBEGIN":
			a.compoundBegin = a.oneFlag(arg)
		case "COMPOUNDMIDDLE":
			a.compoundMiddle = a.oneFlag(arg)
		case "COMPOUNDEND", "COMPOUNDLAST":
			a.compoundEnd = a.oneFlag(arg)
		case "COMPOUNDROOT":
			a.compoundRoot = a.oneFlag(arg)
		case "COMPOUNDPERMITFLAG":
			a.compoundPermit = a.oneFlag(arg)
		case "COMPOUNDFORBIDFLAG":
			a.compoundForbid = a.oneFlag(arg)
		case "COMPOUNDMIN":
			if n, err := strconv.Atoi(arg); err == nil {
				a.compoundMin = max(1, min(n, 100))
			}
		case "COMPOUNDWORDMAX":
			if n, err := strconv.Atoi(arg); err == nil && n > 0 {
				a.compoundWordMax = min(n, 100)
			}
		case "CHECKCOMPOUNDDUP":
			a.checkDup = true
		case "CHECKCOMPOUNDREP":
			a.checkRep = true
		case "CHECKCOMPOUNDTRIPLE":
			a.checkTriple = true
		case "SIMPLIFIEDTRIPLE":
			a.simplTriple = true
		case "CHECKCOMPOUNDCASE":
			a.checkCase = true
		case "COMPOUNDMORESUFFIXES":
			a.moreSuffixes = true
		case "FULLSTRIP":
			a.fullStrip = true
		case "CHECKSHARPS":
			a.checkSharps = true
		case "COMPLEXPREFIXES":
			a.complexPrefixes = true
		case "MAXNGRAMSUGS":
			if n, err := strconv.Atoi(arg); err == nil {
				a.maxNgramSugs = max(0, min(n, 100))
			}
		case "MAXCPDSUGS":
			if n, err := strconv.Atoi(arg); err == nil {
				a.maxCpdSugs = max(0, min(n, 100))
			}
		case "NOSPLITSUGS":
			a.noSplitSugs = true
		case "ONLYMAXDIFF":
			a.onlyMaxDiff = true
		case "MAXDIFF":
			if n, err := strconv.Atoi(arg); err == nil {
				a.maxDiff = max(0, min(n, 10))
			}
		case "SUGSWITHDOTS":
			a.sugsWithDots = true
		case "BREAK":
			breaksSet = true
			if table(kw, f) && arg != "" {
				a.breaks = append(a.breaks, arg)
			}
		case "REP":
			if table(kw, f) && len(f) >= 3 {
				e := repEntry{from: f[1], to: f[2]}
				if strings.HasPrefix(e.from, "^") {
					e.start, e.from = true, e.from[1:]
				}
				if strings.HasSuffix(e.from, "$") {
					e.end, e.from = true, e.from[:len(e.from)-1]
				}
				e.from = strings.ReplaceAll(e.from, "_", " ")
				e.to = strings.ReplaceAll(e.to, "_", " ")
				if e.from != "" {
					a.reps = append(a.reps, e)
				}
			}
		case "MAP":
			if table(kw, f) && arg != "" {
				a.maps = append(a.maps, parseMapEntry(arg))
			}
		case "ICONV":
			if table(kw, f) && len(f) >= 3 {
				a.iconv.add(f[1], f[2])
			}
		case "OCONV":
			if table(kw, f) && len(f) >= 3 {
				a.oconv.add(f[1], f[2])
			}
		case "AF":
			if table(kw, f) {
				a.afAliases = append(a.afAliases, sortFlags(a.parseFlags(arg)))
			}
		case "AM", "PHONE", "COMPOUNDSYLLABLE", "SYLLABLENUM", "KEY_", "VERSION", "HOME", "NAME":
		case "COMPOUNDRULE":
			if table(kw, f) && arg != "" {
				if r := a.parseRule(arg); len(r) > 0 {
					a.cpdRules = append(a.cpdRules, r)
				}
			}
		case "CHECKCOMPOUNDPATTERN":
			if table(kw, f) && len(f) >= 3 {
				a.addCpdPattern(f[1:])
			}
		case "PFX", "SFX":
			if len(f) < 3 {
				return true
			}
			key := kw[:1] + f[1]
			h := pending[key]
			// header: "SFX F Y n" (also accepted mid-table, leniently)
			if len(f) >= 4 && (f[2] == "Y" || f[2] == "N") && isDigits(f[3]) && (h == nil || h.left == 0) {
				n, _ := strconv.Atoi(f[3])
				pending[key] = &hdr{cross: f[2] == "Y", left: n}
				fl := a.oneFlag(f[1])
				if fl != 0 {
					a.declared[fl] = kw[0]
				}
				return true
			}
			if h == nil {
				return true
			}
			if h.left > 0 {
				h.left--
			}
			if naffix >= lim.MaxAffixes {
				errTooLarge = true
				return false
			}
			naffix++
			a.addAffix(kw == "PFX", f, h.cross)
		}
		return true
	})
	if errTooLarge {
		return nil, ErrTooLarge
	}
	if !breaksSet {
		a.breaks = []string{"-", "^-", "-$"}
	}
	a.onlyUpcase = a.internFlag("\x00onlyupcase")
	a.finishAffixes()
	return a, nil
}

func parseMapEntry(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		if s[i] == '(' {
			j := strings.IndexByte(s[i:], ')')
			if j > 1 {
				out = append(out, s[i+1:i+j])
				i += j + 1
				continue
			}
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		out = append(out, s[i:i+n])
		i += n
	}
	return out
}

func (a *aff) parseRule(s string) []ruleItem {
	var out []ruleItem
	add := func(tok string) {
		if fl := a.oneFlag(tok); fl != 0 {
			out = append(out, ruleItem{f: fl})
		}
	}
	for i := 0; i < len(s) && len(out) < 64; {
		c := s[i]
		switch {
		case c == '*' || c == '?':
			if len(out) > 0 {
				out[len(out)-1].quant = c
			}
			i++
		case c == '(':
			j := strings.IndexByte(s[i:], ')')
			if j < 0 {
				return nil
			}
			add(s[i+1 : i+j])
			i += j + 1
		default:
			if a.flagMode == flagLong || a.flagMode == flagNum {
				// long/num flags must be parenthesized; accept two-char runs
				rs := []rune(s[i:])
				n := 1
				if a.flagMode == flagLong && len(rs) >= 2 {
					n = 2
				}
				add(string(rs[:n]))
				i += len(string(rs[:n]))
				continue
			}
			_, n := utf8.DecodeRuneInString(s[i:])
			add(s[i : i+n])
			i += n
		}
	}
	if a.ruleFlags == nil {
		a.ruleFlags = map[flag]bool{}
	}
	for _, it := range out {
		a.ruleFlags[it.f] = true
	}
	return out
}

func (a *aff) addCpdPattern(f []string) {
	p := cpdPattern{}
	split := func(s string) (string, flag) {
		if i := strings.IndexByte(s, '/'); i >= 0 {
			return s[:i], a.oneFlag(s[i+1:])
		}
		return s, 0
	}
	p.end, p.endF = split(f[0])
	p.begin, p.beginF = split(f[1])
	if p.end == "0" {
		p.end, p.endZero = "", true
	}
	if p.begin == "0" {
		p.begin = ""
	}
	if len(f) >= 3 && !strings.HasPrefix(f[2], "#") {
		p.repl = f[2]
	}
	if p.repl != "" {
		return // simplified compound forms are not supported
	}
	a.cpdPatterns = append(a.cpdPatterns, p)
}

func (a *aff) addAffix(pfx bool, f []string, cross bool) {
	if len(f) < 4 {
		return
	}
	e := &affix{flag: a.oneFlag(f[1]), pfx: pfx, cross: cross}
	if e.flag == 0 {
		return
	}
	e.strip = f[2]
	if e.strip == "0" {
		e.strip = ""
	}
	app := f[3]
	if i := strings.IndexByte(app, '/'); i >= 0 {
		e.cont = a.flagsOf(app[i+1:])
		app = app[:i]
	}
	if app == "0" {
		app = ""
	}
	if a.ignore != "" {
		app = removeChars(app, a.ignore)
	}
	e.app = app
	cond := "."
	if len(f) >= 5 {
		cond = f[4]
	}
	e.cond = parseCondition(cond)
	if pfx {
		a.pfxs = append(a.pfxs, e)
	} else {
		a.sfxs = append(a.sfxs, e)
	}
	for _, c := range e.cont {
		a.contFlag[c] = true
	}
	if len(e.cont) > 0 {
		a.hasCont = true
	}
}

func (a *aff) finishAffixes() {
	lens := func(list []*affix, by map[string][]*affix) []int {
		seen := map[int]bool{}
		var out []int
		for _, e := range list {
			by[e.app] = append(by[e.app], e)
			if !seen[len(e.app)] {
				seen[len(e.app)] = true
				out = append(out, len(e.app))
			}
		}
		for i := 1; i < len(out); i++ {
			for j := i; j > 0 && out[j] < out[j-1]; j-- {
				out[j], out[j-1] = out[j-1], out[j]
			}
		}
		return out
	}
	a.pfxLens = lens(a.pfxs, a.pfxByApp)
	a.sfxLens = lens(a.sfxs, a.sfxByApp)
}

func removeChars(s, chars string) string {
	if chars == "" || !strings.ContainsAny(s, chars) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(chars, r) {
			return -1
		}
		return r
	}, s)
}

var errPanic = errors.New("spell: malformed dictionary")
