package contentblock

import (
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"golang.org/x/net/publicsuffix"
)

// netFilter is one compiled network rule (16 bytes).
type netFilter struct {
	patOff uint32 // pattern bytes in Engine.arena
	patLen uint16
	types  ReqType
	flags  uint16
	re     uint16 // fRegex: index into Engine.res
	dom    uint32 // 1 + offset of the domain list in Engine.domains; 0: none
}

// A domain list in Engine.domains is a header (nInclude<<32 | nExclude),
// the arena offset and length of its text as written (offset<<32 | len),
// then the sorted hashes of the included and of the excluded hosts.
const domHeader = 2

// netIndex finds the candidate filters of a request.
type netIndex struct {
	hostKeys []uint64 // sorted hashes of host-only patterns
	hostIDs  []uint32 // filter of each hostKeys entry
	tokKeys  []uint32 // open-addressing table of token hashes (0: empty slot)
	tokOff   []uint32 // len(tokKeys)+1: filters of slot i are tokIDs[tokOff[i]:tokOff[i+1]]
	tokIDs   []uint32
	noTok    []uint32 // filters without a usable token (checked for every request)
}

// Engine is a compiled, immutable filter set. Safe for concurrent use.
type Engine struct {
	arena   string      // pattern and selector bytes
	filters []netFilter // every network filter
	domains []uint64    // domain lists (domHeader)
	// idx: candidate indexes of the important, blocking and exception
	// filters, of the redirect rules and their exceptions, and of the
	// removeparam rules and their exceptions
	idx [nIdx]netIndex
	// aux: per-filter values of redirect and removeparam filters, sorted
	// by filter id: arena offset<<32 | length<<16 | (priority+auxPrioBias)
	// of the resource name or parameter
	auxIDs    []uint32
	auxVals   []uint64
	auxRes    []atomic.Pointer[regexp.Regexp] // removeparam regexes, by aux index
	auxReCost []atomic.Int32                  // compiled program size of each auxRes entry
	// listStart[i] is the first filter of list listName[i] (filters are
	// numbered in list order)
	listStart []uint32
	listName  []string
	// hasEntities: some domain list names an entity ("google.*")
	hasEntities bool
	// res holds the lazily compiled regex of each fRegex filter
	// (netFilter.re); reCost holds its compiled program size.
	res    []atomic.Pointer[regexp.Regexp]
	reCost []atomic.Int32

	cos cosmeticSet
	scr scriptletSet

	stats EngineStats
}

const (
	idxImportant = iota
	idxBlock
	idxException
	idxRedirect
	idxRedirectExc
	idxRemoveParam
	idxRemoveParamExc
	nIdx
)

const auxPrioBias = 2048

// EngineStats counts the rules of an engine.
type EngineStats struct {
	Network      int // network rules (all kinds)
	Exceptions   int // of which @@ exceptions
	HostOnly     int // of which bare host names
	NoToken      int // of which without an index token
	Cosmetic     int // cosmetic rules (selectors with their domains)
	GenericKeyed int // generic cosmetic rules keyed by class or id
	// GenericAttrKeyed: generic cosmetic rules keyed by an attribute
	// (href host, rare attribute name)
	GenericAttrKeyed int
	GenericOther     int // generic cosmetic rules always injected
	Specific         int // domain-specific cosmetic rules and exceptions
	Ignored          int // unsupported or invalid rules skipped
	Redirects        int // $redirect / $redirect-rule rules (and exceptions)
	RemoveParams     int // $removeparam rules (and exceptions)
	Scriptlets       int // scriptlet rules and exceptions
	ArenaBytes       int
	ApproxMemBytes   int
}

// Stats returns rule counts.
func (e *Engine) Stats() EngineStats { return e.stats }

// pattern returns f's pattern (a substring of the arena: no copy).
func (e *Engine) pattern(f *netFilter) string {
	return e.arena[f.patOff : f.patOff+uint32(f.patLen)]
}

// Request is a request to check.
type Request struct {
	URL        string  // absolute URL
	Type       ReqType // exactly one type bit
	SourceHost string  // host of the document making the request (lower case)
	ThirdParty bool    // the URL's site differs from the source document's
	// DocAllowed: the page is allowlisted by a $document exception (only
	// $important rules still block)
	DocAllowed bool
}

// Decision is the outcome of Check.
type Decision struct {
	Blocked bool
	// Filter is the pattern of the deciding rule ("" if none), for
	// diagnostics.
	Filter    string
	Important bool
	Exception bool // a blocking rule matched but an exception allowed it
	// Redirect names the built-in resource (LookupResource) a blocked
	// request is answered with instead of failing ("" none).
	Redirect string
	rule     uint32 // 1 + the deciding filter (RuleText, RuleList)
}

// reqCtx is a request prepared for matching.
type reqCtx struct {
	r          *Request
	url        string // lower-cased
	orig       string // as given (match-case rules)
	hostStart  int
	hostEnd    int
	host       string
	tokBuf     [maxURLTokens]uint32
	nTok       int        // tokBuf[:nTok] are the hashes of the URL's tokens
	tokAll     []uint32   // all of a long URL's distinct tokens (instead of tokBuf)
	srcHashes  [16]uint64 // hashes of SourceHost and its parent domains
	nSrc       int
	srcHashed  bool
	entHashes  [maxEntityLevels]uint64 // hashes of SourceHost's entity forms (entDone)
	nEnt       int
	entDone    bool
	hostHashes [16]uint64
	nHost      int
	budget     int // pattern verification work left (matchBudget)
	reBudget   int // regex matching work left (maxRegexWork)
}

// maxRegexWork bounds regex execution work (bytes * program instructions)
// spent on a single request across all matching regex rules.
const maxRegexWork = 32_000_000

// prepare fills c for r; false if the URL has no host.
// tokens returns the hashes of the URL's tokens. (Not a slice field of
// tokBuf: a self-reference would move every reqCtx to the heap.)
func (c *reqCtx) tokens() []uint32 {
	if c.tokAll != nil {
		return c.tokAll
	}
	return c.tokBuf[:c.nTok]
}

func (c *reqCtx) prepare(r *Request) bool {
	c.r = r
	c.budget = matchBudget
	c.reBudget = maxRegexWork
	c.orig = r.URL
	c.url = toLowerASCII(r.URL)
	hs, he, ok := hostSpan(c.url)
	if !ok {
		return false
	}
	if he > hs && c.url[he-1] == '.' {
		// "ads.example." is the same host as "ads.example"
		k := he
		for k > hs && c.url[k-1] == '.' {
			k--
		}
		c.url = c.url[:k] + c.url[he:]
		c.orig = c.orig[:k] + c.orig[he:]
		he = k
	}
	c.hostStart, c.hostEnd = hs, he
	c.host = c.url[hs:he]
	n, overflow := urlTokens(c.url, &c.tokBuf)
	c.nTok = n
	if overflow {
		c.tokAll = urlTokensAll(c.url) // a very long URL: every distinct token
	}
	c.nHost = hashSuffixes(c.host, &c.hostHashes)
	return true
}

// Check decides whether the request is blocked.
func (e *Engine) Check(r *Request) Decision {
	if e == nil || r.URL == "" {
		return Decision{}
	}
	var c reqCtx
	if !c.prepare(r) {
		return Decision{}
	}
	if id, ok := e.find(&c, idxImportant); ok {
		d := Decision{Blocked: true, Important: true, Filter: e.pattern(&e.filters[id]), rule: id + 1}
		e.redirectFor(&c, &d)
		return d
	}
	if r.DocAllowed {
		return Decision{}
	}
	id, ok := e.find(&c, idxBlock)
	if !ok {
		return Decision{}
	}
	if x, ok := e.findException(&c); ok {
		return Decision{Exception: true, Filter: e.pattern(&e.filters[x]), rule: x + 1}
	}
	d := Decision{Blocked: true, Filter: e.pattern(&e.filters[id]), rule: id + 1}
	e.redirectFor(&c, &d)
	return d
}

// findException returns the first exception allowing the request. The
// page-only exceptions ($elemhide, $generichide, $specifichide alone)
// are indexed as document exceptions for CheckPage but never let a
// blocked document through.
func (e *Engine) findException(c *reqCtx) (uint32, bool) {
	if c.r.Type != TypeDocument {
		return e.find(c, idxException)
	}
	var id uint32
	found := false
	e.each(c, idxException, func(x uint32, f *netFilter) bool {
		if f.flags&fPageOnly != 0 {
			return true
		}
		id, found = x, true
		return false
	})
	return id, found
}

// redirectFor picks the resource answering a blocked request: the
// matching $redirect-rule of highest priority whose resource suits the
// request type, unless a redirect exception cancels it.
func (e *Engine) redirectFor(c *reqCtx, d *Decision) {
	if len(e.auxIDs) == 0 || e.idx[idxRedirect].empty() {
		return
	}
	best, bestPrio := "", 0
	var buf [16]uint32
	for _, id := range e.matches(c, idxRedirect, buf[:0]) {
		name, prio, ok := e.aux(id)
		if !ok {
			continue
		}
		res, ok := lookupResource(name)
		if !ok || res.Types&c.r.Type == 0 {
			continue
		}
		if best == "" || prio > bestPrio {
			best, bestPrio = name, prio
		}
	}
	if best == "" {
		return
	}
	for _, id := range e.matches(c, idxRedirectExc, buf[:0]) {
		if name, _, ok := e.aux(id); ok && (name == "" || name == best) {
			return
		}
	}
	d.Redirect = best
}

// matches appends the filters of index k matching the request to out
// (at most 1024: lists have hundreds of $removeparam rules that may all
// apply; buckets are bounded by maxBucketRules).
func (e *Engine) matches(c *reqCtx, k int, out []uint32) []uint32 {
	const max = 1024
	ix := &e.idx[k]
	for i := 0; i < c.nHost && len(out) < max; i++ {
		h := c.hostHashes[i]
		for j := lowerBound(ix.hostKeys, h); j < len(ix.hostKeys) && ix.hostKeys[j] == h && len(out) < max; j++ {
			if f := &e.filters[ix.hostIDs[j]]; e.optionsMatch(f, c) && e.hostOnlyMatch(f, c) {
				out = append(out, ix.hostIDs[j])
			}
		}
	}
	if len(ix.tokKeys) > 0 {
		mask := uint32(len(ix.tokKeys) - 1)
		for _, t := range c.tokens() {
			for s := t & mask; len(out) < max; s = (s + 1) & mask {
				key := ix.tokKeys[s]
				if key == 0 {
					break
				}
				if key != t {
					continue
				}
				for _, id := range ix.tokIDs[ix.tokOff[s]:ix.tokOff[s+1]] {
					if f := &e.filters[id]; len(out) < max && e.optionsMatch(f, c) && e.patternMatch(id, f, c) {
						out = append(out, id)
					}
				}
				break
			}
		}
	}
	for _, id := range ix.noTok {
		if f := &e.filters[id]; len(out) < max && e.optionsMatch(f, c) && e.patternMatch(id, f, c) {
			out = append(out, id)
		}
	}
	return out
}

func (ix *netIndex) empty() bool {
	return len(ix.hostKeys) == 0 && len(ix.tokIDs) == 0 && len(ix.noTok) == 0
}

// aux returns the resource name or parameter of a redirect or
// removeparam filter and its priority.
func (e *Engine) aux(id uint32) (string, int, bool) {
	i := sort.Search(len(e.auxIDs), func(m int) bool { return e.auxIDs[m] >= id })
	if i >= len(e.auxIDs) || e.auxIDs[i] != id {
		return "", 0, false
	}
	v := e.auxVals[i]
	off, n := uint32(v>>32), uint32(v>>16)&0xFFFF
	return e.arena[off : off+n], int(v&0xFFFF) - auxPrioBias, true
}

// auxIndex returns the aux index of filter id (-1 if none).
func (e *Engine) auxIndex(id uint32) int {
	i := sort.Search(len(e.auxIDs), func(m int) bool { return e.auxIDs[m] >= id })
	if i >= len(e.auxIDs) || e.auxIDs[i] != id {
		return -1
	}
	return i
}

// find returns the first filter of index k matching the request.
func (e *Engine) find(c *reqCtx, k int) (uint32, bool) {
	ix := &e.idx[k]
	// host-only filters: one binary search per host suffix
	if len(ix.hostKeys) > 0 {
		for i := 0; i < c.nHost; i++ {
			h := c.hostHashes[i]
			for j := lowerBound(ix.hostKeys, h); j < len(ix.hostKeys) && ix.hostKeys[j] == h; j++ {
				f := &e.filters[ix.hostIDs[j]]
				if e.optionsMatch(f, c) && e.hostOnlyMatch(f, c) {
					return ix.hostIDs[j], true
				}
			}
		}
	}
	if len(ix.tokKeys) > 0 {
		mask := uint32(len(ix.tokKeys) - 1)
		for _, t := range c.tokens() {
			for s := t & mask; ; s = (s + 1) & mask {
				key := ix.tokKeys[s]
				if key == 0 {
					break
				}
				if key != t {
					continue
				}
				for _, id := range ix.tokIDs[ix.tokOff[s]:ix.tokOff[s+1]] {
					f := &e.filters[id]
					if e.optionsMatch(f, c) && e.patternMatch(id, f, c) {
						return id, true
					}
				}
				break
			}
		}
	}
	for _, id := range ix.noTok {
		f := &e.filters[id]
		if e.optionsMatch(f, c) && e.patternMatch(id, f, c) {
			return id, true
		}
	}
	return 0, false
}

// hostOnlyMatch confirms a host-only filter (the hash matched a suffix).
func (e *Engine) hostOnlyMatch(f *netFilter, c *reqCtx) bool {
	p := e.pattern(f)
	h := c.host
	return h == p || len(h) > len(p) && h[len(h)-len(p)-1] == '.' && h[len(h)-len(p):] == p
}

// optionsMatch checks type, party and domain options.
func (e *Engine) optionsMatch(f *netFilter, c *reqCtx) bool {
	if f.types&c.r.Type == 0 {
		return false
	}
	if f.flags&fThirdParty != 0 && !c.r.ThirdParty || f.flags&fFirstParty != 0 && c.r.ThirdParty {
		return false
	}
	if f.dom != 0 && !e.domainMatch(f.dom-1, c) {
		return false
	}
	return true
}

// domainMatch applies a domain= list to the source document's host: the
// most specific listed suffix decides; with no listed suffix the rule
// applies only if the list has no positive entries.
func (e *Engine) domainMatch(off uint32, c *reqCtx) bool {
	if !c.srcHashed {
		c.srcHashed = true
		c.nSrc = hashSuffixes(c.r.SourceHost, &c.srcHashes)
	}
	hdr := e.domains[off]
	nInc, nExc := int(hdr>>32), int(uint32(hdr))
	inc := e.domains[off+domHeader : off+domHeader+uint32(nInc)]
	exc := e.domains[off+domHeader+uint32(nInc) : off+domHeader+uint32(nInc+nExc)]
	for i := 0; i < c.nSrc; i++ {
		h := c.srcHashes[i]
		if containsSorted(exc, h) {
			return false
		}
		if containsSorted(inc, h) {
			return true
		}
	}
	if e.domains[off+1]&domEntities != 0 {
		// entities ("google.*"), after the host names: computed once per
		// request, only for lists that have some
		if !c.entDone {
			c.entDone = true
			c.nEnt = entityHashes(c.r.SourceHost, c.entHashes[:])
		}
		for i := 0; i < c.nEnt; i++ {
			h := c.entHashes[i]
			if containsSorted(exc, h) {
				return false
			}
			if containsSorted(inc, h) {
				return true
			}
		}
	}
	return nInc == 0
}

// domEntities flags (in the text word of a domain list) a list naming
// entities.
const domEntities = 1 << 31

func containsSorted(a []uint64, h uint64) bool {
	if len(a) <= 8 {
		for _, x := range a {
			if x == h {
				return true
			}
		}
		return false
	}
	i := lowerBound(a, h)
	return i < len(a) && a[i] == h
}

// lowerBound returns the first index i with a[i] >= h (a sorted).
func lowerBound(a []uint64, h uint64) int {
	lo, hi := 0, len(a)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if a[m] < h {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo
}

// maxEntityLevels bounds the entity forms of one host.
const maxEntityLevels = 8

// entityHashes stores the hashes of the entity forms of host
// ("www.google.co.uk": "www.google.*", "google.*") in out and returns
// their number.
func entityHashes(host string, out []uint64) int {
	if host == "" || len(host) > 253 || host[0] == '[' || strings.IndexByte(host, '.') < 0 {
		return 0
	}
	ps, _ := publicsuffix.PublicSuffix(host)
	if len(ps) >= len(host) || host[len(host)-len(ps)-1] != '.' {
		return 0
	}
	rest := host[:len(host)-len(ps)-1]
	var sfx [maxEntityLevels]string
	n := hostSuffixes(rest, sfx[:min(len(out), maxEntityLevels)])
	for i := 0; i < n; i++ {
		out[i] = hash64of2(sfx[i], ".*")
	}
	return n
}

// hash64of2 is hash64(a + b) without building the string.
func hash64of2(a, b string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(a); i++ {
		h ^= uint64(a[i])
		h *= 1099511628211
	}
	for i := 0; i < len(b); i++ {
		h ^= uint64(b[i])
		h *= 1099511628211
	}
	return h
}

// hashSuffixes stores the hashes of host and its parent domains
// (hostSuffixes).
func hashSuffixes(host string, out *[16]uint64) int {
	var sfx [maxSuffixes]string
	n := hostSuffixes(host, sfx[:])
	for i := 0; i < n; i++ {
		out[i] = hash64(sfx[i])
	}
	return n
}

// patternMatch matches the URL pattern of filter id.
func (e *Engine) patternMatch(id uint32, f *netFilter, c *reqCtx) bool {
	u := c.url
	if f.flags&fMatchCase != 0 {
		u = c.orig
	}
	if f.flags&fRegex != 0 {
		re, cost := e.regexWithCost(id, f)
		if re == nil {
			return false
		}
		work := int64(len(u)+1) * int64(cost)
		if work > int64(c.reBudget) {
			c.budget -= 64
			return false
		}
		c.reBudget -= int(work)
		return re.MatchString(u)
	}
	return matchPatternB(e.pattern(f), f.flags, u, c.hostStart, c.hostEnd, &c.budget)
}

// regexWithCost compiles filter id's regex on first use and returns it
// along with its compiled instruction count.
func (e *Engine) regexWithCost(id uint32, f *netFilter) (*regexp.Regexp, int) {
	if int(f.re) >= len(e.res) {
		return nil, 0
	}
	slot := &e.res[f.re]
	if re := slot.Load(); re != nil {
		return re, max(1, int(e.reCost[f.re].Load()))
	}
	expr := e.pattern(f)
	if len(expr) > MaxPatternLen {
		re := regexp.MustCompile(`a\A`)
		e.reCost[f.re].Store(1)
		slot.Store(re)
		return re, 1
	}
	if f.flags&fMatchCase == 0 {
		expr = "(?i)" + expr
	}
	cost := regexCost(expr)
	var re *regexp.Regexp
	if cost > 0 && cost <= maxRegexInsts {
		if compiled, err := regexp.Compile(expr); err == nil {
			re = compiled
		}
	}
	if re == nil {
		re = regexp.MustCompile(`a\A`) // never matches (a cache edited by hand)
		cost = 1
	}
	e.reCost[f.re].Store(int32(cost))
	slot.Store(re)
	return re, cost
}

// PageFlags are the exception options that apply to a page.
type PageFlags struct {
	Document     bool // @@...$document: nothing is blocked or hidden
	ElemHide     bool // no cosmetic filtering
	GenericHide  bool // no generic cosmetic filtering
	SpecificHide bool // no domain-specific cosmetic filtering
}

// CheckPage evaluates the page-level exceptions ($document, $elemhide,
// $generichide, $specifichide) for a document URL. parentHost is the
// host of the embedding document ("" for top-level documents).
func (e *Engine) CheckPage(docURL, parentHost string, thirdParty bool) PageFlags {
	var pf PageFlags
	if e == nil || docURL == "" {
		return pf
	}
	var c reqCtx
	r := &Request{URL: docURL, Type: TypeDocument, SourceHost: parentHost, ThirdParty: thirdParty}
	if !c.prepare(r) {
		return pf
	}
	if r.SourceHost == "" {
		r.SourceHost = c.host
	}
	// every matching exception contributes its flags
	e.each(&c, idxException, func(_ uint32, f *netFilter) bool {
		if f.flags&fPageOnly == 0 && f.types&TypeDocument != 0 {
			pf.Document = true
		}
		pf.ElemHide = pf.ElemHide || f.flags&fElemHide != 0
		pf.GenericHide = pf.GenericHide || f.flags&fGenericHide != 0
		pf.SpecificHide = pf.SpecificHide || f.flags&fSpecificHide != 0
		return !pf.Document
	})
	if pf.Document {
		pf.ElemHide = true
	}
	return pf
}

// each calls fn for every filter of index k matching the request until
// fn returns false.
func (e *Engine) each(c *reqCtx, k int, fn func(uint32, *netFilter) bool) {
	ix := &e.idx[k]
	for i := 0; i < c.nHost; i++ {
		h := c.hostHashes[i]
		for j := lowerBound(ix.hostKeys, h); j < len(ix.hostKeys) && ix.hostKeys[j] == h; j++ {
			f := &e.filters[ix.hostIDs[j]]
			if e.optionsMatch(f, c) && e.hostOnlyMatch(f, c) && !fn(ix.hostIDs[j], f) {
				return
			}
		}
	}
	if len(ix.tokKeys) > 0 {
		mask := uint32(len(ix.tokKeys) - 1)
		for _, t := range c.tokens() {
			for s := t & mask; ; s = (s + 1) & mask {
				key := ix.tokKeys[s]
				if key == 0 {
					break
				}
				if key != t {
					continue
				}
				for _, id := range ix.tokIDs[ix.tokOff[s]:ix.tokOff[s+1]] {
					f := &e.filters[id]
					if e.optionsMatch(f, c) && e.patternMatch(id, f, c) && !fn(id, f) {
						return
					}
				}
				break
			}
		}
	}
	for _, id := range ix.noTok {
		f := &e.filters[id]
		if e.optionsMatch(f, c) && e.patternMatch(id, f, c) && !fn(id, f) {
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Builder

// Builder compiles filter lists into an Engine.
type Builder struct {
	net    []netRule
	cos    []cosRule
	scr    []scriptletRule
	bad    map[string]bool
	seen   map[string]bool
	cosSet map[string]bool
	scrSet map[string]int
	rules  int
	stats  EngineStats
	lists  []ListStats
	// listNames are the IDs of the lists added, in order (netRule.list)
	listNames []string
	// regex rules accepted so far and their compiled size
	regexRules, regexCost         int
	procs                         int
	procRegexRules, procRegexCost int
}

// Bounds on what one engine accepts from hostile lists (see Build).
const (
	maxNoTokRules   = 1000
	maxBucketRules  = 1000
	maxRegexRules   = 2000
	maxRegexCost    = 300_000 // regexp program instructions, all regex rules
	maxRegexInsts   = 2000    // one regex rule
	maxGenericOther = 1000    // always-injected generic selectors
)

// ListStats counts what one list contributed.
type ListStats struct {
	ID         string
	Network    int
	Cosmetic   int
	Scriptlets int
	Ignored    int
	// Expires is the list's "! Expires:" header in hours (0: none).
	ExpiresHours int
	Title        string
	Truncated    bool // the list was larger than MaxListBytes or MaxRules
}

// NewBuilder returns an empty Builder.
func NewBuilder() *Builder {
	return &Builder{bad: map[string]bool{}, seen: map[string]bool{}, cosSet: map[string]bool{}, scrSet: map[string]int{}}
}

// AddList parses a filter list. It never fails: unsupported and invalid
// lines are counted as ignored.
func (b *Builder) AddList(id string, text []byte) ListStats {
	ls := ListStats{ID: id}
	list := len(b.listNames)
	b.listNames = append(b.listNames, id)
	trusted := isTrustedList(id)
	listScriptlets := 0
	listProcs := 0
	if len(text) > MaxListBytes {
		text = text[:MaxListBytes]
		ls.Truncated = true
	}
	var cond [maxIfDepth + 1]bool // cond[d]: lines at depth d are active
	cond[0] = true
	depth := 0
	overflow := 0 // !#if nesting beyond maxIfDepth (treated as inactive)
	for len(text) > 0 {
		var line []byte
		if i := indexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			line, text = text, nil
		}
		if len(line) > MaxScriptletRuleLen {
			ls.Ignored++
			continue
		}
		s := strings.TrimSpace(string(line))
		if strings.HasPrefix(s, "!") {
			switch {
			case strings.HasPrefix(s, "!#if "):
				if overflow > 0 || depth == maxIfDepth {
					overflow++
					continue
				}
				depth++
				cond[depth] = cond[depth-1] && evalCondition(strings.TrimSpace(s[5:]))
			case s == "!#else":
				if overflow == 0 && depth > 0 {
					cond[depth] = cond[depth-1] && !cond[depth]
				}
			case s == "!#endif":
				if overflow > 0 {
					overflow--
				} else if depth > 0 {
					depth--
				}
			default:
				parseHeader(s, &ls)
			}
			continue
		}
		if overflow > 0 || !cond[depth] {
			continue
		}
		if b.rules >= MaxRules {
			ls.Truncated = true
			break
		}
		kind, nr, cr, sr := parseLineFull(s)
		if kind == lineNet && nr.reCost > 0 {
			// regular expressions: bounded in number and compiled size
			// (each is compiled on first use and kept)
			if b.regexRules >= maxRegexRules || b.regexCost+nr.reCost > maxRegexCost {
				ls.Ignored++
				continue
			}
			b.regexRules++
			b.regexCost += nr.reCost
		}
		switch kind {
		case lineNet:
			added := false
			for _, r := range expandRule(nr) {
				k := ruleKey(&r)
				if r.badfilter {
					b.bad[k] = true
					continue
				}
				if b.seen[k] {
					continue
				}
				b.seen[k] = true
				r.list = list
				b.net = append(b.net, r)
				b.rules++
				added = true
			}
			if added {
				ls.Network++
			}
		case lineCos:
			if isProcedural(cr.selector) {
				if listProcs >= maxProcRulesPerList || b.procs >= maxProcRulesTotal {
					ls.Ignored++
					continue
				}
				if cr.reCost > 0 && (b.procRegexRules >= maxProcRegexRules || b.procRegexCost+cr.reCost > maxProcRegexCost) {
					ls.Ignored++
					continue
				}
			}
			k := cosKey(&cr)
			if b.cosSet[k] {
				continue
			}
			if isProcedural(cr.selector) {
				listProcs++
				b.procs++
				if cr.reCost > 0 {
					b.procRegexRules++
					b.procRegexCost += cr.reCost
				}
			}
			b.cosSet[k] = true
			b.cos = append(b.cos, cr)
			b.rules++
			ls.Cosmetic++
		case lineScriptlet:
			if !sr.exception && scriptletRequiresTrust(sr.name) && !trusted {
				ls.Ignored++
				continue
			}
			if !sr.exception {
				sr.trusted = trusted
			}
			k := scriptletRuleKey(&sr)
			if idx, ok := b.scrSet[k]; ok {
				if sr.trusted && !b.scr[idx].trusted {
					b.scr[idx].trusted = true
				}
				continue
			}
			if listScriptlets >= maxScriptletsPerList || len(b.scr) >= maxScriptletsTotal {
				ls.Ignored++
				continue
			}
			b.scrSet[k] = len(b.scr)
			b.scr = append(b.scr, sr)
			b.rules++
			listScriptlets++
			ls.Scriptlets++
		default:
			if s != "" && s[0] != '[' && s[0] != '#' || strings.HasPrefix(s, "##") || strings.HasPrefix(s, "#@#") {
				ls.Ignored++
			}
		}
	}
	b.stats.Ignored += ls.Ignored
	b.lists = append(b.lists, ls)
	return ls
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func cosKey(c *cosRule) string {
	var b strings.Builder
	if c.exception {
		b.WriteString("@")
	}
	b.WriteString(strings.Join(c.include, ","))
	b.WriteString("~")
	b.WriteString(strings.Join(c.exclude, ","))
	b.WriteString("#")
	b.WriteString(c.selector)
	return b.String()
}

// evalCondition evaluates a uBO "!#if" expression: tokens joined by
// "&&" / "||" with "!" negation and no parentheses. We are none of the
// environments uBO knows (env_chromium, cap_html_filtering, ...), so
// every token is false.
func evalCondition(expr string) bool {
	if strings.ContainsAny(expr, "()") || len(expr) > 256 {
		return false
	}
	or := false
	for _, alt := range strings.Split(expr, "||") {
		and := true
		for _, t := range strings.Split(alt, "&&") {
			t = strings.TrimSpace(t)
			v := false
			for strings.HasPrefix(t, "!") {
				v = !v
				t = strings.TrimSpace(t[1:])
			}
			if t == "" {
				return false
			}
			and = and && v
		}
		or = or || and
	}
	return or
}

// parseHeader reads "! Title:" and "! Expires:" comment headers.
func parseHeader(s string, ls *ListStats) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "!"))
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "title:") && ls.Title == "":
		t := strings.TrimSpace(s[6:])
		if len(t) > 128 {
			t = t[:128]
		}
		ls.Title = t
	case strings.HasPrefix(low, "expires:") && ls.ExpiresHours == 0:
		ls.ExpiresHours = parseExpires(low[8:])
	}
}

// parseExpires parses "4 days (update frequency)" / "12 hours" into
// hours (0 if unparsable).
func parseExpires(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' && n < 100000 {
		n = n*10 + int(s[i]-'0')
		i++
	}
	if i == 0 || n <= 0 {
		return 0
	}
	unit := strings.TrimSpace(s[i:])
	switch {
	case strings.HasPrefix(unit, "d"):
		return min(n*24, 1<<20)
	case strings.HasPrefix(unit, "h"):
		return n
	}
	return 0
}

// Lists returns the per-list statistics of the lists added so far.
func (b *Builder) Lists() []ListStats { return append([]ListStats(nil), b.lists...) }

// Build compiles the rules added so far.
func (b *Builder) Build() *Engine {
	e := &Engine{}
	var arena strings.Builder
	internMap := map[string]uint32{}
	intern := func(s string) uint32 {
		if off, ok := internMap[s]; ok {
			return off
		}
		off := uint32(arena.Len())
		arena.WriteString(s)
		internMap[s] = off
		return off
	}
	domMap := map[string]uint32{}
	addDomains := func(inc, exc []string, text string) uint32 {
		if len(inc)+len(exc) == 0 {
			return 0
		}
		var ent uint64
		for _, d := range append(inc[:len(inc):len(inc)], exc...) {
			if strings.HasSuffix(d, ".*") {
				e.hasEntities, ent = true, domEntities
			}
		}
		hi := make([]uint64, len(inc))
		for i, d := range inc {
			hi[i] = hash64(d)
		}
		he := make([]uint64, len(exc))
		for i, d := range exc {
			he[i] = hash64(d)
		}
		sortU64(hi)
		sortU64(he)
		var key strings.Builder
		for _, h := range hi {
			writeU64(&key, h)
		}
		key.WriteByte('|')
		for _, h := range he {
			writeU64(&key, h)
		}
		if off, ok := domMap[key.String()]; ok {
			return off
		}
		off := uint32(len(e.domains))
		if len(text) > 0xFFFF {
			text = ""
		}
		e.domains = append(e.domains, uint64(len(hi))<<32|uint64(len(he)), uint64(intern(text))<<32|uint64(len(text))|ent)
		e.domains = append(e.domains, hi...)
		e.domains = append(e.domains, he...)
		domMap[key.String()] = off + 1
		return off + 1
	}

	// token frequencies, to index each rule by its rarest token
	freq := map[string]int{}
	var toks []string
	tokensOf := func(r *netRule) []string {
		toks = toks[:0]
		if r.flags&fRegex != 0 {
			return regexTokens(r.pattern, toks)
		}
		return patternTokens(r.pattern, r.flags, toks)
	}
	for i := range b.net {
		r := &b.net[i]
		if b.bad[ruleKey(r)] || r.flags&fHostOnly != 0 {
			continue
		}
		for _, t := range tokensOf(r) {
			freq[t]++
		}
	}
	type entry struct {
		key uint32
		id  uint32
	}
	var tokEntries [nIdx][]entry
	type hostEntry struct {
		key uint64
		id  uint32
	}
	var hostEntries [nIdx][]hostEntry
	nRegex := 0
	noTok := 0
	var bucket [nIdx]map[uint32]int
	for k := range bucket {
		bucket[k] = map[uint32]int{}
	}
	for i := range b.net {
		r := &b.net[i]
		if b.bad[ruleKey(r)] {
			continue
		}
		k := idxBlock
		switch {
		case r.flags&fRedirect != 0:
			k = idxRedirect
			if r.flags&fException != 0 {
				k = idxRedirectExc
			}
			e.stats.Redirects++
		case r.flags&fRemoveParam != 0:
			k = idxRemoveParam
			if r.flags&fException != 0 {
				k = idxRemoveParamExc
			}
			e.stats.RemoveParams++
		case r.flags&fException != 0:
			k = idxException
			e.stats.Exceptions++
		case r.flags&fImportant != 0:
			k = idxImportant
		}
		if r.flags&fRegex != 0 && nRegex > 0xFFFF {
			continue
		}
		// the candidate index slot, decided before the filter is added:
		// token-less rules (tried for every request) and crowded token
		// buckets are bounded (a hostile list must not make every request
		// slow; real lists stay far below: ~10 token-less rules, buckets
		// of at most a few dozen)
		best := ""
		if r.flags&fHostOnly == 0 {
			bestScore := 0
			for _, t := range tokensOf(r) {
				score := freq[t]
				if badTokens[t] {
					score += 1 << 20
				}
				if len(t) < 2 {
					score += 1 << 16
				}
				if best == "" || score < bestScore {
					best, bestScore = t, score
				}
			}
			if best == "" && noTok >= maxNoTokRules || best != "" && bucket[k][hash32(best)] >= maxBucketRules {
				b.stats.Ignored++
				continue
			}
		}
		id := uint32(len(e.filters))
		f := netFilter{patOff: intern(r.pattern), patLen: uint16(len(r.pattern)), types: r.types, flags: r.flags,
			dom: addDomains(r.include, r.exclude, r.domText)}
		if r.flags&fRegex != 0 {
			f.re = uint16(nRegex)
			nRegex++
		}
		if r.flags&(fRedirect|fRemoveParam) != 0 {
			v := r.redirect + r.param
			e.auxIDs = append(e.auxIDs, id)
			e.auxVals = append(e.auxVals, uint64(intern(v))<<32|uint64(len(v))<<16|uint64(r.prio+auxPrioBias))
		}
		if n := len(e.listStart); r.list < len(b.listNames) && (n == 0 || e.listName[n-1] != b.listNames[r.list]) {
			e.listStart = append(e.listStart, id)
			e.listName = append(e.listName, b.listNames[r.list])
		}
		e.filters = append(e.filters, f)
		e.stats.Network++
		if r.flags&fHostOnly != 0 {
			hostEntries[k] = append(hostEntries[k], hostEntry{hash64(r.pattern), id})
			e.stats.HostOnly++
			continue
		}
		if best == "" {
			e.idx[k].noTok = append(e.idx[k].noTok, id)
			e.stats.NoToken++
			noTok++
			continue
		}
		bucket[k][hash32(best)]++
		tokEntries[k] = append(tokEntries[k], entry{hash32(best), id})
	}
	for k := range e.idx {
		ix := &e.idx[k]
		he := hostEntries[k]
		sort.Slice(he, func(i, j int) bool {
			if he[i].key != he[j].key {
				return he[i].key < he[j].key
			}
			return he[i].id < he[j].id
		})
		ix.hostKeys = make([]uint64, len(he))
		ix.hostIDs = make([]uint32, len(he))
		for i, x := range he {
			ix.hostKeys[i], ix.hostIDs[i] = x.key, x.id
		}
		te := tokEntries[k]
		if len(te) == 0 {
			continue
		}
		// distinct keys -> table capacity (load <= 0.5)
		sort.Slice(te, func(i, j int) bool {
			if te[i].key != te[j].key {
				return te[i].key < te[j].key
			}
			return te[i].id < te[j].id
		})
		distinct := 0
		for i := range te {
			if i == 0 || te[i].key != te[i-1].key {
				distinct++
			}
		}
		capacity := 16
		for capacity < distinct*2 {
			capacity <<= 1
		}
		mask := uint32(capacity - 1)
		ix.tokKeys = make([]uint32, capacity)
		for i := range te {
			if i > 0 && te[i].key == te[i-1].key {
				continue
			}
			s := te[i].key & mask
			for ix.tokKeys[s] != 0 {
				s = (s + 1) & mask
			}
			ix.tokKeys[s] = te[i].key
		}
		// CSR in slot order
		counts := make([]uint32, capacity)
		slotOf := func(key uint32) uint32 {
			s := key & mask
			for ix.tokKeys[s] != key {
				s = (s + 1) & mask
			}
			return s
		}
		for i := range te {
			counts[slotOf(te[i].key)]++
		}
		ix.tokOff = make([]uint32, capacity+1)
		for s := 0; s < capacity; s++ {
			ix.tokOff[s+1] = ix.tokOff[s] + counts[s]
		}
		ix.tokIDs = make([]uint32, len(te))
		fill := append([]uint32(nil), ix.tokOff[:capacity]...)
		for i := range te {
			s := slotOf(te[i].key)
			ix.tokIDs[fill[s]] = te[i].id
			fill[s]++
		}
	}
	e.res = make([]atomic.Pointer[regexp.Regexp], nRegex)
	e.reCost = make([]atomic.Int32, nRegex)
	e.auxRes = make([]atomic.Pointer[regexp.Regexp], len(e.auxIDs))
	e.auxReCost = make([]atomic.Int32, len(e.auxIDs))
	b.buildCosmetic(e, intern)
	b.buildScriptlets(e, intern)
	e.arena = arena.String()
	e.stats.Ignored += b.stats.Ignored
	e.finishStats()
	return e
}

func (e *Engine) finishStats() {
	e.stats.ArenaBytes = len(e.arena)
	m := len(e.arena) + len(e.filters)*16 + len(e.domains)*8 + len(e.auxIDs)*12 + len(e.listStart)*4
	for k := range e.idx {
		ix := &e.idx[k]
		m += len(ix.hostKeys)*12 + len(ix.tokKeys)*8 + len(ix.tokIDs)*4 + len(ix.noTok)*4
	}
	m += e.cos.memBytes() + e.scr.memBytes()
	e.stats.ApproxMemBytes = m
}

func writeU64(b *strings.Builder, v uint64) {
	for i := 0; i < 8; i++ {
		b.WriteByte(byte(v >> (8 * i)))
	}
}

func sortU64(a []uint64) { sort.Slice(a, func(i, j int) bool { return a[i] < a[j] }) }
