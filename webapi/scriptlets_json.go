package webapi

// JSON pruning and network fetch/XHR interception scriptlets:
//   - json-prune (JSON.parse and Response.prototype.json)
//   - json-prune-fetch-response
//   - json-prune-xhr-response
//   - trusted-replace-fetch-response (Trusted only)
//   - trusted-replace-xhr-response (Trusted only)
//   - prevent-fetch (no-fetch-if)
//   - prevent-xhr (no-xhr-if)

import (
	"regexp"
	"strings"

	"browser/js"
)

const (
	// maxPruneVisits bounds one rule's walk: every object entered and
	// every key or array element looked at costs one unit. Each unit is
	// cheap; the bound only has to stop hostile shapes, while large real
	// responses (feeds of a few thousand items) must be walked whole.
	maxPruneVisits = 200000
	maxPruneDepth  = 32
	maxPrunePaths  = 64
	maxPruneSegs   = 32
)

// pruneSegKind describes one segment of a uBO JSON prune path.
type pruneSegKind uint8

const (
	segKey         pruneSegKind = iota // literal property name or array index
	segWildcard                        // "*" or "[]" — descend into every key/element
	segRemoveArray                     // "[-]" — remove array elements matching remaining path
	segRemoveObj                       // "{-}" — remove object keys matching remaining path
)

type pruneSeg struct {
	kind       pruneSegKind
	key        string
	hasValCond bool
	valNegate  bool
	valMatch   *scriptletMatcher
}

type prunePath []pruneSeg

// parsePrunePaths parses a whitespace-separated list of dot-delimited
// JSON prune paths.
func parsePrunePaths(raw string) []prunePath {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	fields := strings.Fields(raw)
	out := make([]prunePath, 0, len(fields))
	for _, f := range fields {
		if len(out) >= maxPrunePaths {
			break
		}
		p := parseOnePrunePath(f)
		if len(p) > 0 {
			out = append(out, p)
		}
	}
	return out
}

func parseOnePrunePath(raw string) prunePath {
	if raw == "" {
		return nil
	}
	// Split on '.' while keeping /.../ regexes intact.
	parts := splitDotPath(raw)
	segs := make(prunePath, 0, len(parts))
	for _, p := range parts {
		if len(segs) >= maxPruneSegs {
			break
		}
		if p == "" {
			continue
		}
		// Handle suffix "[]" like "items[]" -> "items", "[]".
		if strings.HasSuffix(p, "[]") && len(p) > 2 {
			segs = append(segs, parsePruneSeg(p[:len(p)-2]))
			if len(segs) < maxPruneSegs {
				segs = append(segs, pruneSeg{kind: segWildcard})
			}
			continue
		}
		segs = append(segs, parsePruneSeg(p))
	}
	return segs
}

func splitDotPath(s string) []string {
	var out []string
	start := 0
	inRegex := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inRegex {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '/' {
				inRegex = false
			}
			continue
		}
		if c == '/' && i > 0 && (s[i-1] == '=' || s[i-1] == '!') {
			inRegex = true
			continue
		}
		if c == '.' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

func parsePruneSeg(p string) pruneSeg {
	switch p {
	case "*", "[]":
		return pruneSeg{kind: segWildcard}
	case "[-]":
		return pruneSeg{kind: segRemoveArray}
	case "{-}":
		return pruneSeg{kind: segRemoveObj}
	}
	// Optional value condition: "key==val" or "key!=val".
	if idx := strings.Index(p, "=="); idx > 0 {
		k := p[:idx]
		v := p[idx+2:]
		return pruneSeg{
			kind:       segKey,
			key:        k,
			hasValCond: true,
			valMatch:   compileExactOrRegex(v),
		}
	}
	if idx := strings.Index(p, "!="); idx > 0 {
		k := p[:idx]
		v := p[idx+2:]
		return pruneSeg{
			kind:       segKey,
			key:        k,
			hasValCond: true,
			valNegate:  true,
			valMatch:   compileExactOrRegex(v),
		}
	}
	return pruneSeg{kind: segKey, key: p}
}

func compileExactOrRegex(v string) *scriptletMatcher {
	if re, isRegex, ok := compileRegexLiteral(v); isRegex {
		if !ok {
			return &scriptletMatcher{invalid: true}
		}
		return &scriptletMatcher{re: re}
	}
	return &scriptletMatcher{literal: v}
}

func (s *pruneSeg) matchVal(rt *js.Runtime, v js.Value) bool {
	if !s.hasValCond {
		return true
	}
	str := jsValToMatchStr(rt, v)
	var hit bool
	if s.valMatch.re != nil {
		hit = s.valMatch.re.MatchString(str)
	} else {
		hit = str == s.valMatch.literal
	}
	if s.valNegate {
		return !hit
	}
	return hit
}

func jsValToMatchStr(rt *js.Runtime, v js.Value) string {
	switch {
	case v.IsUndefined():
		return "undefined"
	case v.IsNull():
		return "null"
	case v.IsBool():
		if v.BoolValue() {
			return "true"
		}
		return "false"
	case v.IsString():
		return v.StringValue()
	case v.IsNumber():
		return rt.ToGoString(v)
	default:
		return ""
	}
}

type jsonPruneRule struct {
	prunePaths  []prunePath
	needlePaths []prunePath
	stackRaw    string
	stackMatch  *scriptletMatcher
}

type pruneCtx struct {
	rt       *js.Runtime
	visits   int
	visited  map[*js.Object]bool
	modified bool
	cut      bool // the budget ran out (or a page object threw) somewhere
}

func (pc *pruneCtx) enter(o *js.Object) bool {
	if o == nil {
		return false
	}
	if pc.visits >= maxPruneVisits {
		pc.cut = true
		return false
	}
	pc.visits++
	if pc.visited[o] {
		return false
	}
	pc.visited[o] = true
	return true
}

func (pc *pruneCtx) leave(o *js.Object) {
	delete(pc.visited, o)
}

// step charges one unit of work (an array element or an object key) to
// the visit budget; false once it is spent. Holes and primitives count
// too, so a sparse array of length 2^32-1 cannot keep the loop going.
func (pc *pruneCtx) step() bool {
	if pc.visits >= maxPruneVisits {
		pc.cut = true
		return false
	}
	pc.visits++
	return true
}

// stop spends the whole budget: a page object threw or the script was
// interrupted, so the walk ends here.
func (pc *pruneCtx) stop() { pc.visits, pc.cut = maxPruneVisits, true }

// sub returns a context for a side walk (a needle or filter test) that
// shares this one's budget; absorb takes the budget back.
func (pc *pruneCtx) sub() *pruneCtx {
	return &pruneCtx{rt: pc.rt, visits: pc.visits, visited: make(map[*js.Object]bool, 8)}
}

func (pc *pruneCtx) absorb(s *pruneCtx) {
	pc.visits = s.visits
	pc.cut = pc.cut || s.cut
}

// ownKeys is o's enumerable own keys; an error (a throwing or
// interrupted proxy) ends the walk.
func (pc *pruneCtx) ownKeys(o *js.Object) []js.PropertyKey {
	keys, err := o.EnumerableOwnKeys(pc.rt)
	if err != nil {
		pc.stop()
		return nil
	}
	return keys
}

// arrayLen is o's length, or -1 when walking it would exceed the
// remaining budget (such arrays are left alone).
func (pc *pruneCtx) arrayLen(o *js.Object) int {
	n := o.Len()
	if n < 0 || n > maxPruneVisits-pc.visits {
		return -1
	}
	return n
}

// keptCap bounds the initial capacity of a filtered copy of an array.
func keptCap(n int) int { return min(n, 64) }

// applyPruneRule runs one jsonPruneRule on root and reports whether root
// was mutated.
func (w *Window) applyPruneRule(root js.Value, r *jsonPruneRule) bool {
	if !root.IsObject() || len(r.prunePaths) == 0 {
		return false
	}
	if r.stackMatch != nil && !w.matchStack(r.stackMatch, r.stackRaw) {
		return false
	}
	obj := root.Object()
	// Verify all required needle paths exist first.
	for _, np := range r.needlePaths {
		pc := &pruneCtx{rt: w.rt, visited: make(map[*js.Object]bool, 8)}
		if !pc.pathExists(obj, np, 0) {
			return false
		}
	}
	pc := &pruneCtx{rt: w.rt, visited: make(map[*js.Object]bool, 16)}
	for _, pp := range r.prunePaths {
		pc.pruneAt(obj, pp, 0)
		if pc.visits >= maxPruneVisits {
			break
		}
	}
	return pc.modified
}

// safeGetOwnProp reads an own property value safely without throwing or
// panicking on hostile objects.
func safeGetOwnProp(rt *js.Runtime, o *js.Object, key string) (js.Value, bool) {
	if o == nil {
		return js.Undefined, false
	}
	if v, ok := o.OwnDataValue(js.StrKey(key)); ok {
		return v, true
	}
	d, ok, err := o.GetOwnProperty(rt, js.StrKey(key))
	if err != nil || !ok {
		return js.Undefined, false
	}
	if d.HasValue {
		return d.Value, true
	}
	// Do not invoke untrusted getters during pruning; treat accessor as
	// present with undefined value unless plain data.
	return js.Undefined, true
}

// pathExists reports whether path matches at least one node under o.
func (pc *pruneCtx) pathExists(o *js.Object, path prunePath, depth int) bool {
	if o == nil || len(path) == 0 || depth > maxPruneDepth {
		return false
	}
	if !pc.enter(o) {
		return false
	}
	defer pc.leave(o)

	seg := path[0]
	rest := path[1:]

	switch seg.kind {
	case segKey:
		v, ok := safeGetOwnProp(pc.rt, o, seg.key)
		if !ok {
			return false
		}
		if len(rest) == 0 {
			return seg.matchVal(pc.rt, v)
		}
		if !v.IsObject() {
			return false
		}
		return pc.pathExists(v.Object(), rest, depth+1)

	case segWildcard, segRemoveArray, segRemoveObj:
		if o.IsArray() {
			n := pc.arrayLen(o)
			for i := 0; i < n && pc.step(); i++ {
				v, err := o.Index(pc.rt, i)
				if err != nil {
					pc.stop()
					return false
				}
				if len(rest) == 0 {
					return true
				}
				if v.IsObject() && pc.pathExists(v.Object(), rest, depth+1) {
					return true
				}
			}
			return false
		}
		keys, err := o.EnumerableOwnKeys(pc.rt)
		if err != nil {
			pc.stop()
			return false
		}
		for _, k := range keys {
			if !pc.step() {
				break
			}
			v, ok := safeGetOwnProp(pc.rt, o, k.String())
			if !ok {
				continue
			}
			if len(rest) == 0 {
				return true
			}
			if v.IsObject() && pc.pathExists(v.Object(), rest, depth+1) {
				return true
			}
		}
		return false
	}
	return false
}

// pruneAt walks o along path and deletes matching target keys/elements.
func (pc *pruneCtx) pruneAt(o *js.Object, path prunePath, depth int) {
	if o == nil || len(path) == 0 || depth > maxPruneDepth {
		return
	}
	if !pc.enter(o) {
		return
	}
	defer pc.leave(o)

	seg := path[0]
	rest := path[1:]

	switch seg.kind {
	case segKey:
		if len(rest) == 0 {
			v, ok := safeGetOwnProp(pc.rt, o, seg.key)
			if !ok || !seg.matchVal(pc.rt, v) {
				return
			}
			if deleted, err := o.Delete(pc.rt, seg.key); err == nil && deleted {
				pc.modified = true
			}
			return
		}
		v, ok := safeGetOwnProp(pc.rt, o, seg.key)
		if !ok || !v.IsObject() {
			return
		}
		pc.pruneAt(v.Object(), rest, depth+1)

	case segWildcard:
		if o.IsArray() {
			n := o.Len()
			if len(rest) == 0 {
				// Pruning all elements of array -> truncate length to 0.
				if n > 0 {
					_ = o.Set(pc.rt, "length", js.Number(0))
					pc.modified = true
				}
				return
			}
			n = pc.arrayLen(o)
			for i := 0; i < n && pc.step(); i++ {
				v, err := o.Index(pc.rt, i)
				if err != nil {
					pc.stop()
					return
				}
				if !v.IsObject() {
					continue
				}
				pc.pruneAt(v.Object(), rest, depth+1)
			}
			return
		}
		keys, err := o.EnumerableOwnKeys(pc.rt)
		if err != nil {
			pc.stop()
			return
		}
		for _, k := range keys {
			if !pc.step() {
				break
			}
			ks := k.String()
			if len(rest) == 0 {
				deleted, derr := o.Delete(pc.rt, ks)
				if derr != nil {
					pc.stop()
					return
				}
				if deleted {
					pc.modified = true
				}
				continue
			}
			v, ok := safeGetOwnProp(pc.rt, o, ks)
			if !ok || !v.IsObject() {
				continue
			}
			pc.pruneAt(v.Object(), rest, depth+1)
		}

	case segRemoveArray:
		if !o.IsArray() {
			return
		}
		// Arrays longer than the remaining budget are left alone, and a
		// walk cut short by the budget changes nothing: rewriting only
		// the visited prefix would drop the tail.
		n := pc.arrayLen(o)
		if n <= 0 {
			return
		}
		kept := make([]js.Value, 0, keptCap(n))
		removed := false
		for i := 0; i < n; i++ {
			if !pc.step() {
				return
			}
			v, err := o.Index(pc.rt, i)
			if err != nil {
				pc.stop()
				return
			}
			match := false
			if len(rest) == 0 {
				match = true
			} else if v.IsObject() {
				sub := pc.sub()
				match = sub.pathExists(v.Object(), rest, depth+1)
				pc.absorb(sub)
			}
			if match {
				removed = true
			} else {
				kept = append(kept, v)
			}
		}
		if pc.cut {
			return
		}
		if removed {
			for i, v := range kept {
				_ = o.Set(pc.rt, itoaSmall(i), v)
			}
			_ = o.Set(pc.rt, "length", js.Number(float64(len(kept))))
			pc.modified = true
		}

	case segRemoveObj:
		if o.IsArray() {
			return
		}
		keys, err := o.EnumerableOwnKeys(pc.rt)
		if err != nil {
			pc.stop()
			return
		}
		for _, k := range keys {
			if !pc.step() {
				break
			}
			ks := k.String()
			v, ok := safeGetOwnProp(pc.rt, o, ks)
			if !ok {
				continue
			}
			match := false
			if len(rest) == 0 {
				match = true
			} else if v.IsObject() {
				sub := pc.sub()
				match = sub.pathExists(v.Object(), rest, depth+1)
				pc.absorb(sub)
			}
			if match {
				if deleted, derr := o.Delete(pc.rt, ks); derr == nil && deleted {
					pc.modified = true
				}
			}
		}
	}
}

func itoaSmall(n int) string {
	if n >= 0 && n < 10 {
		return string(byte('0' + n))
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// ---------------------------------------------------------------------------
// json-prune

func (w *Window) addJSONPrune(st *scriptletState, args []string) {
	prunePaths := parsePrunePaths(argAt(args, 0))
	if len(prunePaths) == 0 {
		return
	}
	needlePaths := parsePrunePaths(argAt(args, 1))
	stackRaw := argAt(args, 2)
	if stackRaw == "" {
		if named := parseNamedArgs(args, 2); named != nil {
			stackRaw = named["stackToMatch"]
		}
	}
	var stackMatch *scriptletMatcher
	if stackRaw != "" {
		stackMatch = compilePattern(stackRaw, false)
	}
	st.jsonPrune = append(st.jsonPrune, &jsonPruneRule{
		prunePaths:  prunePaths,
		needlePaths: needlePaths,
		stackRaw:    stackRaw,
		stackMatch:  stackMatch,
	})
}

// installJSONParseHook wraps JSON.parse natively when json-prune rules exist.
func (w *Window) installJSONParseHook() {
	jsonVal, err := w.global.Get(w.rt, "JSON")
	if err != nil || !jsonVal.IsObject() {
		return
	}
	jsonObj := jsonVal.Object()
	origParse, err := jsonObj.Get(w.rt, "parse")
	if err != nil || !origParse.IsCallable() {
		return
	}
	wrapped := w.rt.NewFunction("parse", 2, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		v, err := rt.Call(origParse, this, args...)
		if err != nil {
			return js.Undefined, err
		}
		if w.scr != nil && v.IsObject() {
			w.applyJSONPruneAll(v)
		}
		return v, nil
	})
	jsonObj.DefineDataProperty("parse", wrapped.Value(), true, false, true)
}

// applyJSONPruneAll applies all json-prune and json-edit rules to v
// (called from wrapped JSON.parse and Response.prototype.json).
func (w *Window) applyJSONPruneAll(v js.Value) {
	if w.scr == nil || !v.IsObject() {
		return
	}
	for _, r := range w.scr.jsonPrune {
		w.applyPruneRule(v, r)
	}
	for _, r := range w.scr.jsonEdit {
		w.applyJSONEditRule(v, r)
	}
}

// ---------------------------------------------------------------------------
// fetch / XHR response pruning & replacement

type fetchPruneRule struct {
	prune      jsonPruneRule
	props      []propMatchCond
	stackRaw   string
	stackMatch *scriptletMatcher
}

type xhrPruneRule struct {
	prune      jsonPruneRule
	props      []propMatchCond
	stackRaw   string
	stackMatch *scriptletMatcher
}

type replaceResponseRule struct {
	name        string
	pattern     string
	re          *regexp.Regexp
	literal     string
	replaceAll  bool
	replacement string
	props       []propMatchCond
	includes    *scriptletMatcher
	trusted     bool
	skippedExec bool
}

func (w *Window) addJSONPruneFetch(st *scriptletState, args []string) {
	prunePaths := parsePrunePaths(argAt(args, 0))
	if len(prunePaths) == 0 {
		return
	}
	needlePaths := parsePrunePaths(argAt(args, 1))
	named := parseNamedArgs(args, 2)
	propsRaw := ""
	stackRaw := ""
	if named != nil {
		propsRaw = named["propsToMatch"]
		stackRaw = named["stackToMatch"]
	}
	if propsRaw == "" && len(args) == 3 {
		// Some rules pass propsToMatch as a 3rd positional arg.
		propsRaw = args[2]
	}
	var stackMatch *scriptletMatcher
	if stackRaw != "" {
		stackMatch = compilePattern(stackRaw, false)
	}
	st.jsonPruneFetch = append(st.jsonPruneFetch, &fetchPruneRule{
		prune: jsonPruneRule{
			prunePaths:  prunePaths,
			needlePaths: needlePaths,
		},
		props:      parsePropsToMatch(propsRaw),
		stackRaw:   stackRaw,
		stackMatch: stackMatch,
	})
}

func (w *Window) addJSONPruneXHR(st *scriptletState, args []string) {
	prunePaths := parsePrunePaths(argAt(args, 0))
	if len(prunePaths) == 0 {
		return
	}
	needlePaths := parsePrunePaths(argAt(args, 1))
	named := parseNamedArgs(args, 2)
	propsRaw := ""
	stackRaw := ""
	if named != nil {
		propsRaw = named["propsToMatch"]
		stackRaw = named["stackToMatch"]
	}
	if propsRaw == "" && len(args) == 3 {
		propsRaw = args[2]
	}
	var stackMatch *scriptletMatcher
	if stackRaw != "" {
		stackMatch = compilePattern(stackRaw, false)
	}
	st.jsonPruneXHR = append(st.jsonPruneXHR, &xhrPruneRule{
		prune: jsonPruneRule{
			prunePaths:  prunePaths,
			needlePaths: needlePaths,
		},
		props:      parsePropsToMatch(propsRaw),
		stackRaw:   stackRaw,
		stackMatch: stackMatch,
	})
}

func compileReplaceRule(args []string, trusted bool) *replaceResponseRule {
	if !trusted {
		return nil
	}
	pat := argAt(args, 0)
	repl := argAt(args, 1)
	if pat == "" {
		return nil
	}
	propsRaw := argAt(args, 2)
	named := parseNamedArgs(args, 3)
	if named != nil {
		if p, ok := named["propsToMatch"]; ok && propsRaw == "" {
			propsRaw = p
		}
	}
	// Also handle "propsToMatch" passed as arg 2, value as arg 3.
	if propsRaw == "propsToMatch" && len(args) >= 4 {
		propsRaw = args[3]
		named = parseNamedArgs(args, 4)
	}
	var includes *scriptletMatcher
	if named != nil && named["includes"] != "" {
		includes = compilePattern(named["includes"], false)
	}

	r := &replaceResponseRule{
		pattern:     pat,
		replacement: repl,
		props:       parsePropsToMatch(propsRaw),
		includes:    includes,
		trusted:     trusted,
	}
	if re, isRegex, ok := compileRegexLiteral(pat); isRegex {
		if !ok {
			return nil
		}
		r.re = re
		// Check for 'g' flag in regex literal.
		if last := strings.LastIndexByte(pat, '/'); last > 0 {
			r.replaceAll = strings.ContainsRune(pat[last+1:], 'g')
		}
	} else {
		if len(pat) > maxScriptletPatternLen {
			return nil
		}
		r.literal = pat
	}
	return r
}

func (w *Window) addReplaceFetchResponse(st *scriptletState, args []string, trusted bool) bool {
	if !trusted {
		return true
	}
	if argAt(args, 0) == "" {
		return true
	}
	if !isAllowedTextReplacement(argAt(args, 1)) {
		w.skipDisallowedScriptlet("trusted-replace-fetch-response")
		return false
	}
	if r := compileReplaceRule(args, trusted); r != nil {
		r.name = "trusted-replace-fetch-response"
		st.replaceFetch = append(st.replaceFetch, r)
	}
	return true
}

func (w *Window) addReplaceXHRResponse(st *scriptletState, args []string, trusted bool) bool {
	if !trusted {
		return true
	}
	if argAt(args, 0) == "" {
		return true
	}
	if !isAllowedTextReplacement(argAt(args, 1)) {
		w.skipDisallowedScriptlet("trusted-replace-xhr-response")
		return false
	}
	if r := compileReplaceRule(args, trusted); r != nil {
		r.name = "trusted-replace-xhr-response"
		st.replaceXHR = append(st.replaceXHR, r)
	}
	return true
}

// applyReplace applies r to text with strict output size bounding and
// literal replacement (no $ backreference expansion).
func (r *replaceResponseRule) apply(text string) (string, bool) {
	if !r.trusted {
		return text, false
	}
	if r.includes != nil && !r.includes.Match(text) {
		return text, false
	}
	if r.re != nil {
		if !r.re.MatchString(text) {
			return text, false
		}
		out, ok := replaceBoundedLiteral(r.re, text, r.replacement, r.replaceAll)
		if !ok {
			return text, false
		}
		return out, out != text
	}
	if r.literal == "" || !strings.Contains(text, r.literal) {
		return text, false
	}
	idx := strings.Index(text, r.literal)
	if len(text)-len(r.literal)+len(r.replacement) > maxReplaceOutputBytes {
		return text, false
	}
	out := text[:idx] + r.replacement + text[idx+len(r.literal):]
	return out, true
}

// fetchResponsePlan carries the matched fetch-response scriptlets for one
// in-flight fetch() call.
type fetchResponsePlan struct {
	prunes   []*jsonPruneRule
	edits    []*jsonEditRule
	replaces []*replaceResponseRule
}

// matchFetchResponseRules evaluates fetch-response scriptlets at fetch()
// invocation time so propsToMatch and stackToMatch see the call site.
func (w *Window) matchFetchResponseRules(r *request) *fetchResponsePlan {
	st := w.scr
	if st == nil || (len(st.jsonPruneFetch) == 0 && len(st.jsonEditFetch) == 0 && len(st.replaceFetch) == 0) {
		return nil
	}
	props := fetchReqProps(r)
	var plan *fetchResponsePlan
	for _, fr := range st.jsonPruneFetch {
		if !matchProps(fr.props, props) {
			continue
		}
		if fr.stackMatch != nil && !w.matchStack(fr.stackMatch, fr.stackRaw) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.prunes = append(plan.prunes, &fr.prune)
	}
	for _, er := range st.jsonEditFetch {
		if !matchProps(er.props, props) {
			continue
		}
		if er.stackMatch != nil && !w.matchStack(er.stackMatch, er.stackRaw) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.edits = append(plan.edits, er)
	}
	for _, rr := range st.replaceFetch {
		if !matchProps(rr.props, props) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.replaces = append(plan.replaces, rr)
	}
	return plan
}

// transformResponseBody runs matched replace, JSON-prune, and JSON-edit
// rules on raw response bytes, returning the transformed body.
// Text replacement rules are skipped on executable resources (JS, HTML,
// SVG, Wasm) so list arguments never become executable code.
func (w *Window) transformResponseBody(resp *netResponse, plan *fetchResponsePlan) []byte {
	if resp == nil {
		return nil
	}
	body := resp.body
	if plan == nil || len(body) == 0 || len(body) > maxReplaceOutputBytes {
		return body
	}
	text := decodeUTF8BOM(body)
	changed := false
	if len(plan.replaces) > 0 {
		if isExecutableResponse(resp) {
			for _, rr := range plan.replaces {
				if !rr.skippedExec {
					rr.skippedExec = true
					w.skipExecutableScriptlet(rr.name)
				}
			}
		} else {
			for _, rr := range plan.replaces {
				if next, ok := rr.apply(text); ok {
					text = next
					changed = true
				}
			}
		}
	}
	if len(plan.prunes) > 0 || len(plan.edits) > 0 {
		if v, err := w.rt.JSONParse(text); err == nil && v.IsObject() {
			pruned := false
			for _, pr := range plan.prunes {
				if w.applyPruneRule(v, pr) {
					pruned = true
				}
			}
			for _, er := range plan.edits {
				if w.applyJSONEditRule(v, er) {
					pruned = true
				}
			}
			if pruned {
				if s, serr := w.rt.JSONStringify(v); serr == nil && len(s) <= maxReplaceOutputBytes {
					text = s
					changed = true
				}
			}
		}
	}
	if !changed {
		return body
	}
	return []byte(text)
}

// matchXHRResponseRules evaluates XHR-response scriptlets at xhr.send() time.
func (w *Window) matchXHRResponseRules(x *xhr, body []byte) *fetchResponsePlan {
	st := w.scr
	if st == nil || (len(st.jsonPruneXHR) == 0 && len(st.jsonEditXHR) == 0 && len(st.replaceXHR) == 0) {
		return nil
	}
	props := xhrReqProps(x, body)
	var plan *fetchResponsePlan
	for _, xr := range st.jsonPruneXHR {
		if !matchProps(xr.props, props) {
			continue
		}
		if xr.stackMatch != nil && !w.matchStack(xr.stackMatch, xr.stackRaw) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.prunes = append(plan.prunes, &xr.prune)
	}
	for _, er := range st.jsonEditXHR {
		if !matchProps(er.props, props) {
			continue
		}
		if er.stackMatch != nil && !w.matchStack(er.stackMatch, er.stackRaw) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.edits = append(plan.edits, er)
	}
	for _, rr := range st.replaceXHR {
		if !matchProps(rr.props, props) {
			continue
		}
		if plan == nil {
			plan = &fetchResponsePlan{}
		}
		plan.replaces = append(plan.replaces, rr)
	}
	return plan
}

func fetchReqProps(r *request) map[string]string {
	bodyStr := ""
	if !r.body.null && len(r.body.data) > 0 {
		n := len(r.body.data)
		if n > 64<<10 {
			n = 64 << 10
		}
		bodyStr = string(r.body.data[:n])
	}
	return map[string]string{
		"url":            r.url,
		"method":         r.method,
		"mode":           r.mode,
		"credentials":    r.credentials,
		"cache":          r.cache,
		"redirect":       r.redirect,
		"referrer":       r.referrer,
		"referrerPolicy": r.refPolicy,
		"integrity":      r.integrity,
		"body":           bodyStr,
	}
}

func xhrReqProps(x *xhr, body []byte) map[string]string {
	bodyStr := ""
	if len(body) > 0 {
		n := len(body)
		if n > 64<<10 {
			n = 64 << 10
		}
		bodyStr = string(body[:n])
	}
	asyncStr := "true"
	if !x.async {
		asyncStr = "false"
	}
	return map[string]string{
		"url":    x.urlStr,
		"method": x.method,
		"async":  asyncStr,
		"body":   bodyStr,
	}
}

// ---------------------------------------------------------------------------
// prevent-fetch / prevent-xhr

type preventFetchRule struct {
	props        []propMatchCond
	responseBody string
	responseType string
	customBody   bool
	skippedExec  bool
}

type preventXHRRule struct {
	props        []propMatchCond
	responseBody string
}

func parseSyntheticBody(raw string) (string, bool) {
	switch raw {
	case "", "''", "emptyStr":
		return "", true
	case "emptyObj":
		return "{}", true
	case "emptyArr":
		return "[]", true
	case "true":
		return "true", true
	case "false":
		return "false", true
	default:
		return "", false
	}
}

func parseTrustedPreventFetchBody(raw string) (body string, custom bool, ok bool) {
	if s, matched := parseSyntheticBody(raw); matched {
		return s, false, true
	}
	if isScriptletVocabWord(raw) {
		return raw, true, true
	}
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') && isAllowedTrustedJSON(raw, false) {
		return raw, true, true
	}
	return "", false, false
}

func (w *Window) addPreventFetch(st *scriptletState, args []string, trusted bool) bool {
	propsRaw := argAt(args, 0)
	rawBody := argAt(args, 1)
	ruleName := "prevent-fetch"
	if trusted {
		ruleName = "trusted-prevent-fetch"
	}
	respBody := ""
	customBody := false
	if rawBody != "" && rawBody != "responseBody" && rawBody != "responseType" {
		if trusted {
			b, cust, ok := parseTrustedPreventFetchBody(rawBody)
			if !ok {
				w.skipDisallowedScriptlet(ruleName)
				return false
			}
			respBody, customBody = b, cust
		} else {
			if b, ok := parseSyntheticBody(rawBody); ok {
				respBody = b
			} else {
				w.skipDisallowedScriptlet(ruleName)
				return false
			}
		}
	}
	respType := "basic"
	for _, start := range []int{1, 2} {
		if named := parseNamedArgs(args, start); named != nil {
			if b, ok := named["responseBody"]; ok {
				if trusted {
					parsed, cust, valid := parseTrustedPreventFetchBody(b)
					if !valid {
						w.skipDisallowedScriptlet(ruleName)
						return false
					}
					respBody, customBody = parsed, cust
				} else {
					if parsed, valid := parseSyntheticBody(b); valid {
						respBody, customBody = parsed, false
					} else {
						w.skipDisallowedScriptlet(ruleName)
						return false
					}
				}
			}
			if t, ok := named["responseType"]; ok && t == "opaque" {
				respType = "opaque"
			}
		}
	}
	st.preventFetch = append(st.preventFetch, &preventFetchRule{
		props:        parsePropsToMatch(propsRaw),
		responseBody: respBody,
		responseType: respType,
		customBody:   customBody,
	})
	return true
}

func (w *Window) addPreventXHR(st *scriptletState, args []string) {
	propsRaw := argAt(args, 0)
	respBody, _ := parseSyntheticBody(argAt(args, 1))
	st.preventXHR = append(st.preventXHR, &preventXHRRule{
		props:        parsePropsToMatch(propsRaw),
		responseBody: respBody,
	})
}

// scriptletPreventFetch checks prevent-fetch rules for r. If prevented, it
// returns a synthetic 200 Response promise and true.
func (w *Window) scriptletPreventFetch(r *request) (js.Value, bool) {
	st := w.scr
	if st == nil || len(st.preventFetch) == 0 {
		return js.Undefined, false
	}
	props := fetchReqProps(r)
	for _, rule := range st.preventFetch {
		if matchProps(rule.props, props) {
			if rule.customBody && isExecutableFetchRequest(r) {
				if !rule.skippedExec {
					rule.skippedExec = true
					w.skipExecutableScriptlet("trusted-prevent-fetch")
				}
				continue
			}
			nr := &netResponse{
				typ:        rule.responseType,
				url:        r.url,
				status:     200,
				statusText: "OK",
				header:     &headers{list: []kvPair{{"content-type", "text/plain;charset=UTF-8"}}},
				body:       []byte(rule.responseBody),
			}
			if rule.responseType == "opaque" {
				nr.status = 0
				nr.statusText = ""
				nr.url = ""
				nr.body = nil
			}
			return w.ResolvedPromise(w.newResponseObject(nr, guardImmutable)), true
		}
	}
	return js.Undefined, false
}

// scriptletPreventXHR checks prevent-xhr rules for x. If prevented, it
// returns a synthetic 200 netResponse and true.
func (w *Window) scriptletPreventXHR(x *xhr, body []byte) (*netResponse, bool) {
	st := w.scr
	if st == nil || len(st.preventXHR) == 0 {
		return nil, false
	}
	props := xhrReqProps(x, body)
	for _, rule := range st.preventXHR {
		if matchProps(rule.props, props) {
			return &netResponse{
				typ:        "basic",
				url:        x.urlStr,
				status:     200,
				statusText: "OK",
				header:     &headers{list: []kvPair{{"content-type", "text/plain;charset=UTF-8"}}},
				body:       []byte(rule.responseBody),
			}, true
		}
	}
	return nil, false
}
