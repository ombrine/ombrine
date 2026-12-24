package contentblock

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Scriptlet filtering (`example.com##+js(name, arg1, ...)` and
// `#@#+js(...)` exceptions), following uBlock Origin's documented
// scriptlet filter syntax and selection semantics. Scriptlets are
// executed natively by the browser's webapi package when JavaScript is
// enabled; this package parses, indexes, serializes and selects them.

// Scriptlet is one scriptlet call selected for a document.
type Scriptlet struct {
	Name    string   // canonical uBO name without ".js", aliases resolved
	Args    []string // arguments, unquoted/unescaped as uBO does
	Trusted bool     // rule came from a list allowed to use trusted-* scriptlets
}

// Bounds on scriptlet rules and per-document selection.
const (
	// MaxScriptletRuleLen bounds one scriptlet filter line (8 KiB).
	MaxScriptletRuleLen = 8192
	maxScriptletNameLen = 64
	maxScriptletArgs    = 16
	maxScriptletArgLen  = 4096
	// maxScriptletsPerList bounds scriptlet rules kept from one list
	// (real lists have ~2,400 at most; 8,192 gives headroom while
	// bounding hostile lists).
	maxScriptletsPerList = 8192
	maxScriptletsTotal   = 32768
	maxDocScriptlets     = 256
)

// scriptletRule is a parsed scriptlet filter or exception.
type scriptletRule struct {
	name             string   // canonical name without ".js" ("" for #@#+js())
	args             []string // unquoted/unescaped arguments
	exception        bool
	disableAll       bool // #@#+js()
	trusted          bool // came from a trusted list
	include, exclude []string
}

// scriptletSet is the compiled scriptlet part of an Engine.
type scriptletSet struct {
	disableAll  bool // global #@#+js() disables every scriptlet everywhere
	hasEntities bool // some scriptlet rule or exception names an entity ("google.*")

	// Unique scriptlet calls: name and arguments stored in Engine.arena.
	callNameOff  []uint32
	callNameLen  []uint16
	callArgStart []uint32 // len(callNameOff)+1 (empty when no calls)
	argOff       []uint32
	argLen       []uint16

	// Domain-specific rules and exceptions, sorted by host hash (same
	// layout as cosmeticSet.specKeys/specVals). A specVals entry holds a
	// rule index into ruleCall/ruleExc plus flags in the high bits.
	specKeys []uint64
	specVals []uint32
	ruleCall []uint32 // call ID for rule r (0 for disable-all rules)
	ruleExc  []uint32 // excluded domains (~domain): 0 none, else 1+offset in excl
	excl     []uint64
}

const (
	scrSpecException  uint32 = 1 << 31
	scrSpecDisableAll uint32 = 1 << 30
	scrSpecTrusted    uint32 = 1 << 29
	scrSpecIndex      uint32 = scrSpecTrusted - 1
)

func (ss *scriptletSet) memBytes() int {
	return len(ss.callNameOff)*6 + len(ss.callArgStart)*4 + len(ss.argOff)*6 +
		len(ss.specKeys)*12 + len(ss.ruleCall)*8 + len(ss.excl)*8
}

func (ss *scriptletSet) ruleExcludes(r uint32) []uint64 {
	off := ss.ruleExc[r]
	if off == 0 {
		return nil
	}
	n := ss.excl[off-1]
	return ss.excl[off : uint64(off)+n]
}

// scriptletAliases maps documented uBlock Origin scriptlet aliases
// (without ".js") to their current canonical names (without ".js").
var scriptletAliases = map[string]string{
	"abort-current-inline-script": "abort-current-script",
	"acis":                        "abort-current-script",
	"acs":                         "abort-current-script",
	"aopr":                        "abort-on-property-read",
	"aopw":                        "abort-on-property-write",
	"aost":                        "abort-on-stack-trace",
	"nano-setInterval-booster":    "adjust-setInterval",
	"nano-sib":                    "adjust-setInterval",
	"nano-setTimeout-booster":     "adjust-setTimeout",
	"nano-stb":                    "adjust-setTimeout",
	"window-close-if":             "close-window",
	"urlskip":                     "href-sanitizer",
	"prevent-eval-if":             "noeval-if",
	"addEventListener-defuser":    "prevent-addEventListener",
	"aeld":                        "prevent-addEventListener",
	"bab-defuser":                 "prevent-bab",
	"nobab":                       "prevent-bab",
	"no-fetch-if":                 "prevent-fetch",
	"refresh-defuser":             "prevent-refresh",
	"no-requestAnimationFrame-if": "prevent-requestAnimationFrame",
	"norafif":                     "prevent-requestAnimationFrame",
	"no-setInterval-if":           "prevent-setInterval",
	"nosiif":                      "prevent-setInterval",
	"setInterval-defuser":         "prevent-setInterval",
	"no-setTimeout-if":            "prevent-setTimeout",
	"nostif":                      "prevent-setTimeout",
	"setTimeout-defuser":          "prevent-setTimeout",
	"nowoif":                      "prevent-window-open",
	"no-window-open-if":           "prevent-window-open",
	"window.open-defuser":         "prevent-window-open",
	"no-xhr-if":                   "prevent-xhr",
	"ra":                          "remove-attr",
	"rc":                          "remove-class",
	"cookie-remover":              "remove-cookie",
	"rmnt":                        "remove-node-text",
	"set":                         "set-constant",
	"trusted-rpfr":                "trusted-replace-fetch-response",
	"trusted-rpnt":                "trusted-replace-node-text",
	"replace-node-text":           "trusted-replace-node-text",
	"rpnt":                        "trusted-replace-node-text",
	"trusted-rpot":                "trusted-replace-outbound-text",
	"trusted-set":                 "trusted-set-constant",
	"trusted-set-cookie-reload":   "trusted-set-cookie",
	"silent-noeval":               "noeval-silent",
	"fuckadblock.js-3.2.0":        "nofab",
	"popads.net":                  "popads",
	"prevent-popads-net":          "popads",
}

// canonicalScriptletName strips trailing ".js" suffixes (case-insensitively)
// and resolves documented uBO scriptlet aliases.
func canonicalScriptletName(raw string) string {
	for len(raw) >= 3 && strings.EqualFold(raw[len(raw)-3:], ".js") {
		raw = raw[:len(raw)-3]
	}
	if canon, ok := scriptletAliases[raw]; ok {
		return canon
	}
	return raw
}

// scriptletRequiresTrust reports whether a canonical scriptlet name is
// restricted to trusted filter lists (uBlock filters and My filters).
func scriptletRequiresTrust(canon string) bool {
	low := strings.ToLower(canon)
	if strings.HasPrefix(low, "trusted-") || low == "prevent-clipboard-write" {
		return true
	}
	if a, ok := scriptletAliases[low]; ok {
		al := strings.ToLower(a)
		if strings.HasPrefix(al, "trusted-") || al == "prevent-clipboard-write" {
			return true
		}
	}
	return false
}

// validScriptletName checks that a scriptlet name is non-empty, bounded,
// and printable ASCII without whitespace (rejecting non-ASCII whitespace
// such as U+00A0 that downstream trimmers would strip).
func validScriptletName(name string) bool {
	if name == "" || len(name) > maxScriptletNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

// isScriptletLine reports whether a trimmed filter line looks like a
// uBO scriptlet rule (`##+js(` or `#@#+js(`).
func isScriptletLine(s string) bool {
	i := strings.IndexByte(s, '#')
	if i < 0 {
		return false
	}
	rest := s[i:]
	var after string
	switch {
	case strings.HasPrefix(rest, "##"):
		after = strings.TrimSpace(rest[2:])
	case strings.HasPrefix(rest, "#@#"):
		after = strings.TrimSpace(rest[3:])
	default:
		return false
	}
	return strings.HasPrefix(after, "+js(")
}

// parseScriptlet parses the body of a `##+js(...)` or `#@#+js(...)`
// rule whose domains were already parsed into inc/exc.
func parseScriptlet(exception bool, inc, exc []string, sel string) (scriptletRule, bool) {
	if !strings.HasPrefix(sel, "+js(") || !strings.HasSuffix(sel, ")") {
		return scriptletRule{}, false
	}
	inner := sel[4 : len(sel)-1]
	// Generic non-exception scriptlet rules are always ignored (uBO).
	if !exception && len(inc) == 0 {
		return scriptletRule{}, false
	}
	// An exception with only negated domains has no target.
	if exception && len(inc) == 0 && len(exc) > 0 {
		return scriptletRule{}, false
	}
	// Empty +js(): disables all scriptlets on exception; invalid otherwise.
	if strings.TrimSpace(inner) == "" {
		if !exception {
			return scriptletRule{}, false
		}
		return scriptletRule{exception: true, disableAll: true, include: inc, exclude: exc}, true
	}
	rawName, nextIdx := nextScriptletArg(inner, 0)
	if !validScriptletName(rawName) {
		return scriptletRule{}, false
	}
	canon := canonicalScriptletName(rawName)
	if !validScriptletName(canon) {
		return scriptletRule{}, false
	}
	var args []string
	rest := inner[nextIdx:]
	for i := 0; i < len(rest); {
		if len(args) >= maxScriptletArgs {
			return scriptletRule{}, false
		}
		arg, next := nextScriptletArg(rest, i)
		if len(arg) > maxScriptletArgLen {
			return scriptletRule{}, false
		}
		args = append(args, arg)
		i = next
	}
	return scriptletRule{
		name:      canon,
		args:      args,
		exception: exception,
		include:   inc,
		exclude:   exc,
	}, true
}

// nextScriptletArg extracts one argument from s starting at beg, using
// uBO's comma-delimited quoting and backslash-escape rules, and returns
// the unquoted/unescaped argument and the index after the following
// comma (or len(s) at the end).
func nextScriptletArg(s string, beg int) (string, int) {
	n := len(s)
	// Skip leading whitespace.
	start := beg
	for start < n {
		r, sz := utf8.DecodeRuneInString(s[start:])
		if !unicode.IsSpace(r) {
			break
		}
		start += sz
	}
	if start >= n {
		return "", n
	}
	// Quoted argument: starts with ", ' or ` and closes at an unescaped
	// matching quote followed only by whitespace and ',' or EOF.
	if qc := s[start]; qc == '"' || qc == '\'' || qc == '`' {
		if end, escaped, ok := findUnescapedByte(s, start+1, qc); ok {
			after := end + 1
			for after < n {
				r, sz := utf8.DecodeRuneInString(s[after:])
				if !unicode.IsSpace(r) {
					break
				}
				after += sz
			}
			if after == n || s[after] == ',' {
				raw := s[start+1 : end]
				if escaped {
					raw = unescapeScriptletSep(raw, qc)
				}
				if after < n {
					after++ // consume ','
				}
				return raw, after
			}
		}
	}
	// Unquoted argument: ends at the next unescaped ',' or EOF, with
	// trailing whitespace stripped.
	end, escaped, found := findUnescapedByte(s, start, ',')
	next := end
	if found {
		next = end + 1
	} else {
		end = n
		next = n
	}
	// Trim trailing whitespace before the comma.
	stop := end
	for stop > start {
		r, sz := utf8.DecodeLastRuneInString(s[start:stop])
		if !unicode.IsSpace(r) {
			break
		}
		stop -= sz
	}
	raw := s[start:stop]
	if escaped {
		raw = unescapeScriptletSep(raw, ',')
	}
	return raw, next
}

// findUnescapedByte scans s[start:] for the first byte equal to target
// not preceded by an odd number of consecutive backslashes. escaped
// reports whether any escaped occurrence of target was skipped before
// the match (or before EOF).
func findUnescapedByte(s string, start int, target byte) (pos int, escaped bool, found bool) {
	for i := start; i < len(s); i++ {
		if s[i] != target {
			continue
		}
		bs := 0
		for j := i - 1; j >= start && s[j] == '\\'; j-- {
			bs++
		}
		if bs&1 == 0 {
			return i, escaped, true
		}
		escaped = true
	}
	return len(s), escaped, false
}

// unescapeScriptletSep removes one backslash from every odd run of
// backslashes immediately preceding sep in s. All other backslashes
// (such as regex escapes like \/, \?, \d) are left untouched.
func unescapeScriptletSep(s string, sep byte) string {
	var b strings.Builder
	b.Grow(len(s))
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] != sep {
			continue
		}
		bs := 0
		for j := i - 1; j >= start && s[j] == '\\'; j-- {
			bs++
		}
		if bs&1 == 1 {
			// Drop the single backslash immediately before sep.
			b.WriteString(s[start : i-1])
			b.WriteByte(sep)
			start = i + 1
		}
	}
	b.WriteString(s[start:])
	return b.String()
}

// scriptletCallKey returns a unique string key for (name, args).
func scriptletCallKey(name string, args []string) string {
	var b strings.Builder
	b.WriteString(name)
	for _, a := range args {
		b.WriteByte(0)
		b.WriteString(a)
	}
	return b.String()
}

// scriptletRuleKey returns a deduplication key for a scriptlet rule
// (ignoring trustedness so an identical rule from a trusted list can
// upgrade Trusted to true).
func scriptletRuleKey(r *scriptletRule) string {
	var b strings.Builder
	if r.exception {
		b.WriteByte('@')
	}
	if r.disableAll {
		b.WriteByte('*')
	}
	inc := append([]string(nil), r.include...)
	exc := append([]string(nil), r.exclude...)
	sort.Strings(inc)
	sort.Strings(exc)
	b.WriteString(strings.Join(inc, ","))
	b.WriteByte('~')
	b.WriteString(strings.Join(exc, ","))
	b.WriteByte('#')
	b.WriteString(r.name)
	for _, a := range r.args {
		b.WriteByte(0)
		b.WriteString(a)
	}
	return b.String()
}

// buildScriptlets compiles Builder.scr into e.scr.
func (b *Builder) buildScriptlets(e *Engine, intern func(string) uint32) {
	ss := &e.scr
	if len(b.scr) == 0 {
		return
	}
	// Global exceptions (#@#+js() or #@#+js(name, args) without domains).
	globalOff := map[string]bool{}
	for i := range b.scr {
		r := &b.scr[i]
		if !r.exception || len(r.include) != 0 || len(r.exclude) != 0 {
			continue
		}
		e.stats.Scriptlets++
		if r.disableAll {
			ss.disableAll = true
		} else {
			globalOff[scriptletCallKey(r.name, r.args)] = true
		}
	}
	if ss.disableAll {
		// Still count the remaining rules in stats so reporting matches
		// what the lists contributed, without indexing dead entries.
		for i := range b.scr {
			r := &b.scr[i]
			if r.exception && len(r.include) == 0 && len(r.exclude) == 0 {
				continue
			}
			e.stats.Scriptlets++
		}
		return
	}

	callIDs := map[string]uint32{}
	callID := func(name string, args []string) uint32 {
		k := scriptletCallKey(name, args)
		if id, ok := callIDs[k]; ok {
			return id
		}
		id := uint32(len(ss.callNameOff))
		if len(ss.callArgStart) == 0 {
			ss.callArgStart = append(ss.callArgStart, 0)
		}
		ss.callNameOff = append(ss.callNameOff, intern(name))
		ss.callNameLen = append(ss.callNameLen, uint16(len(name)))
		for _, a := range args {
			ss.argOff = append(ss.argOff, intern(a))
			ss.argLen = append(ss.argLen, uint16(len(a)))
		}
		ss.callArgStart = append(ss.callArgStart, uint32(len(ss.argOff)))
		callIDs[k] = id
		return id
	}

	exclMap := map[string]uint32{}
	addRule := func(cid uint32, exclude []string) uint32 {
		r := uint32(len(ss.ruleCall))
		ss.ruleCall = append(ss.ruleCall, cid)
		off := uint32(0)
		if len(exclude) > 0 {
			hs := make([]uint64, len(exclude))
			for i, d := range exclude {
				hs[i] = hash64(d)
				if strings.HasSuffix(d, ".*") {
					e.hasEntities, ss.hasEntities = true, true
				}
			}
			sortU64(hs)
			var k strings.Builder
			for _, h := range hs {
				writeU64(&k, h)
			}
			var ok bool
			if off, ok = exclMap[k.String()]; !ok {
				ss.excl = append(ss.excl, uint64(len(hs)))
				off = uint32(len(ss.excl))
				ss.excl = append(ss.excl, hs...)
				exclMap[k.String()] = off
			}
		}
		ss.ruleExc = append(ss.ruleExc, off)
		return r
	}

	type spec struct {
		host uint64
		val  uint32
	}
	var specs []spec
	for i := range b.scr {
		r := &b.scr[i]
		if r.exception && len(r.include) == 0 {
			continue // global exception handled above
		}
		e.stats.Scriptlets++
		switch {
		case r.exception && r.disableAll:
			// uBO ignores ~domain exclusions on exception rules, keep
			// r.exclude consistent with cosmeticSet if present.
			idx := addRule(0, r.exclude)
			for _, d := range r.include {
				specs = append(specs, spec{hash64(d), idx | scrSpecException | scrSpecDisableAll})
				if strings.HasSuffix(d, ".*") {
					e.hasEntities, ss.hasEntities = true, true
				}
			}
		case r.exception:
			cid := callID(r.name, r.args)
			idx := addRule(cid, r.exclude)
			for _, d := range r.include {
				specs = append(specs, spec{hash64(d), idx | scrSpecException})
				if strings.HasSuffix(d, ".*") {
					e.hasEntities, ss.hasEntities = true, true
				}
			}
		default:
			if globalOff[scriptletCallKey(r.name, r.args)] {
				continue
			}
			cid := callID(r.name, r.args)
			idx := addRule(cid, r.exclude)
			var flags uint32
			if r.trusted {
				flags = scrSpecTrusted
			}
			for _, d := range r.include {
				specs = append(specs, spec{hash64(d), idx | flags})
				if strings.HasSuffix(d, ".*") {
					e.hasEntities, ss.hasEntities = true, true
				}
			}
		}
	}
	sort.Slice(specs, func(i, j int) bool {
		if specs[i].host != specs[j].host {
			return specs[i].host < specs[j].host
		}
		return specs[i].val < specs[j].val
	})
	ss.specKeys = make([]uint64, len(specs))
	ss.specVals = make([]uint32, len(specs))
	for i, s := range specs {
		ss.specKeys[i], ss.specVals[i] = s.host, s.val
	}
}

// ScriptletsFor returns the scriptlets to run in a document whose URL
// host is host (a frame uses its own host, as uBO does), after
// exceptions (#@#+js(...), #@#+js() which disables all, and host-level
// @@...$document; $elemhide/$generichide/$specifichide do not disable
// scriptlets, matching uBO). Deterministic order, de-duplicated, at
// most 256 entries; nil if none. Safe for concurrent use. Cheap when
// the host has no scriptlets (sorted-hash lookup, no allocation).
func (e *Engine) ScriptletsFor(host string) []Scriptlet {
	if e == nil || host == "" {
		return nil
	}
	ss := &e.scr
	if ss.disableAll || len(ss.specKeys) == 0 {
		return nil
	}
	for len(host) > 0 && host[len(host)-1] == '.' {
		host = host[:len(host)-1]
	}
	if host == "" {
		return nil
	}
	host = toLowerASCII(host)

	var keys [maxSuffixes + maxEntityLevels]uint64
	var sfx [maxSuffixes]string
	nk := hostSuffixes(host, sfx[:])
	for i := 0; i < nk; i++ {
		keys[i] = hash64(sfx[i])
	}
	if ss.hasEntities && ss.mayMatchEntity(host) {
		nk += entityHashes(host, keys[nk:])
	}

	type cand struct {
		rule    uint32
		call    uint32
		trusted bool
	}
	var candBuf [32]cand
	cands := candBuf[:0]
	var excBuf [16]uint32
	excCalls := excBuf[:0]
	disabledAll := false

	for ki := 0; ki < nk; ki++ {
		h := keys[ki]
		i := lowerBound(ss.specKeys, h)
		for ; i < len(ss.specKeys) && ss.specKeys[i] == h; i++ {
			v := ss.specVals[i]
			r := v & scrSpecIndex
			if ex := ss.ruleExcludes(r); len(ex) > 0 {
				skip := false
				for j := 0; j <= ki; j++ {
					if containsSorted(ex, keys[j]) {
						skip = true
						break
					}
				}
				if skip {
					continue
				}
			}
			switch {
			case v&scrSpecDisableAll != 0:
				disabledAll = true
			case v&scrSpecException != 0:
				excCalls = append(excCalls, ss.ruleCall[r])
			default:
				cands = append(cands, cand{rule: r, call: ss.ruleCall[r], trusted: v&scrSpecTrusted != 0})
			}
		}
	}
	if disabledAll || len(cands) == 0 {
		return nil
	}
	// Host-level @@...$document disables all scriptlets on this host
	// ($elemhide/$generichide/$specifichide do not, as in uBO).
	if !e.idx[idxException].empty() && e.CheckPage("https://"+host+"/", "", false).Document {
		return nil
	}

	// Deterministic order: ascending rule ID (list order, then line order).
	slices.SortFunc(cands, func(a, b cand) int {
		if a.rule != b.rule {
			if a.rule < b.rule {
				return -1
			}
			return 1
		}
		if a.trusted != b.trusted {
			if a.trusted {
				return -1
			}
			return 1
		}
		return 0
	})

	var excSet map[uint32]bool
	if len(excCalls) > 8 {
		excSet = make(map[uint32]bool, len(excCalls))
		for _, cid := range excCalls {
			excSet[cid] = true
		}
	}
	isExcepted := func(cid uint32) bool {
		if excSet != nil {
			return excSet[cid]
		}
		for _, x := range excCalls {
			if x == cid {
				return true
			}
		}
		return false
	}

	// Deduplicate calls while preserving deterministic order and
	// upgrading Trusted if any matching rule for the call is trusted.
	type selCall struct {
		call    uint32
		trusted bool
	}
	var chosenBuf [32]selCall
	chosen := chosenBuf[:0]
	var seen map[uint32]int
	if len(cands) > 16 {
		seen = make(map[uint32]int, min(len(cands), maxDocScriptlets))
	}
	totalArgs := 0
	for _, c := range cands {
		if isExcepted(c.call) {
			continue
		}
		dupIdx := -1
		if seen != nil {
			if idx, ok := seen[c.call]; ok {
				dupIdx = idx
			}
		} else {
			for idx, sc := range chosen {
				if sc.call == c.call {
					dupIdx = idx
					break
				}
			}
		}
		if dupIdx >= 0 {
			if c.trusted {
				chosen[dupIdx].trusted = true
			}
			continue
		}
		if len(chosen) >= maxDocScriptlets {
			continue
		}
		if seen != nil {
			seen[c.call] = len(chosen)
		}
		chosen = append(chosen, selCall{call: c.call, trusted: c.trusted})
		totalArgs += int(ss.callArgStart[c.call+1] - ss.callArgStart[c.call])
	}
	if len(chosen) == 0 {
		return nil
	}

	out := make([]Scriptlet, len(chosen))
	var argPool []string
	if totalArgs > 0 {
		argPool = make([]string, totalArgs)
	}
	pos := 0
	for i, sc := range chosen {
		cid := sc.call
		name := e.arena[ss.callNameOff[cid] : ss.callNameOff[cid]+uint32(ss.callNameLen[cid])]
		a0, a1 := ss.callArgStart[cid], ss.callArgStart[cid+1]
		var args []string
		if a1 > a0 {
			n := int(a1 - a0)
			args = argPool[pos : pos+n : pos+n]
			for j := 0; j < n; j++ {
				ai := a0 + uint32(j)
				args[j] = e.arena[ss.argOff[ai] : ss.argOff[ai]+uint32(ss.argLen[ai])]
			}
			pos += n
		}
		out[i] = Scriptlet{Name: name, Args: args, Trusted: sc.trusted}
	}
	return out
}

// mayMatchEntity reports whether any entity form of host could exist
// in ss.specKeys, avoiding publicsuffix.PublicSuffix (which allocates
// an error in netip.ParseAddr on non-IP hosts) on the common miss path.
// For hosts with more than 6 dots it returns true and falls back to
// entityHashes directly.
func (ss *scriptletSet) mayMatchEntity(host string) bool {
	if host == "" || len(host) > 253 || host[0] == '[' {
		return false
	}
	var dots [7]int
	nd := 0
	for i := 0; i < len(host); i++ {
		if host[i] == '.' {
			if nd == len(dots) {
				return true // > 6 dots: fall back to exact entityHashes
			}
			dots[nd] = i
			nd++
		}
	}
	if nd == 0 {
		return false
	}
	var sfx [maxEntityLevels]string
	for d := 0; d < nd; d++ {
		rest := host[:dots[d]]
		n := hostSuffixes(rest, sfx[:])
		for j := 0; j < n; j++ {
			h := hash64of2(sfx[j], ".*")
			i := lowerBound(ss.specKeys, h)
			if i < len(ss.specKeys) && ss.specKeys[i] == h {
				return true
			}
		}
	}
	return false
}

// validScriptlets verifies every offset, index and bound of e.scr
// after Decode.
func (e *Engine) validScriptlets() bool {
	ss := &e.scr
	nc := uint32(len(ss.callNameOff))
	if len(ss.callNameLen) != len(ss.callNameOff) || len(ss.callNameOff) > maxScriptletsTotal {
		return false
	}
	if len(ss.argLen) != len(ss.argOff) {
		return false
	}
	if nc == 0 {
		if len(ss.callArgStart) > 1 || (len(ss.callArgStart) == 1 && ss.callArgStart[0] != 0) || len(ss.argOff) != 0 {
			return false
		}
	} else {
		if len(ss.callArgStart) != int(nc)+1 || ss.callArgStart[0] != 0 || ss.callArgStart[nc] != uint32(len(ss.argOff)) {
			return false
		}
		for i := uint32(0); i < nc; i++ {
			if ss.callNameLen[i] == 0 || ss.callNameLen[i] > maxScriptletNameLen {
				return false
			}
			if uint64(ss.callNameOff[i])+uint64(ss.callNameLen[i]) > uint64(len(e.arena)) {
				return false
			}
			if !validScriptletName(e.arena[ss.callNameOff[i] : ss.callNameOff[i]+uint32(ss.callNameLen[i])]) {
				return false
			}
			a0, a1 := ss.callArgStart[i], ss.callArgStart[i+1]
			if a1 < a0 || a1-a0 > maxScriptletArgs {
				return false
			}
		}
	}
	for i := range ss.argOff {
		if ss.argLen[i] > maxScriptletArgLen || uint64(ss.argOff[i])+uint64(ss.argLen[i]) > uint64(len(e.arena)) {
			return false
		}
	}
	if len(ss.specKeys) != len(ss.specVals) || len(ss.ruleCall) != len(ss.ruleExc) || len(ss.ruleCall) > maxScriptletsTotal {
		return false
	}
	for i := 1; i < len(ss.specKeys); i++ {
		if ss.specKeys[i] < ss.specKeys[i-1] {
			return false
		}
	}
	for _, v := range ss.specVals {
		r := v & scrSpecIndex
		if r >= uint32(len(ss.ruleCall)) {
			return false
		}
		if v&scrSpecDisableAll != 0 {
			if v&scrSpecException == 0 || v&scrSpecTrusted != 0 {
				return false
			}
		} else {
			cid := ss.ruleCall[r]
			if cid >= nc {
				return false
			}
			if v&scrSpecException != 0 && v&scrSpecTrusted != 0 {
				return false
			}
			if v&scrSpecException == 0 && v&scrSpecTrusted == 0 {
				name := e.arena[ss.callNameOff[cid] : ss.callNameOff[cid]+uint32(ss.callNameLen[cid])]
				if scriptletRequiresTrust(canonicalScriptletName(name)) {
					return false
				}
			}
		}
	}
	for _, off := range ss.ruleExc {
		if off == 0 {
			continue
		}
		if uint64(off) > uint64(len(ss.excl)) || ss.excl[off-1] > uint64(len(ss.excl)) ||
			uint64(off)+ss.excl[off-1] > uint64(len(ss.excl)) {
			return false
		}
		ex := ss.excl[off : uint64(off)+ss.excl[off-1]]
		for i := 1; i < len(ex); i++ {
			if ex[i] < ex[i-1] {
				return false
			}
		}
	}
	return true
}
