package webapi

// Native content-blocker scriptlet runtime.
//
// Behaviour follows uBlock Origin's documented scriptlet semantics,
// implemented natively in Go without injecting JavaScript source text
// or calling eval. All hooks are gated on w.scr != nil so documents
// without scriptlets pay zero extra allocations, wrappers, or runtime
// overhead.
//
// Untrusted inputs (filter arguments, regexes, hostile page objects)
// are strictly bounded: scriptlets per document are capped at
// MaxScriptlets, regular expressions are length- and instruction-capped
// and compiled once per document with Go's linear-time regexp engine,
// JSON pruning bounds visited nodes and depth with cycle detection, and
// response text replacements cap output size.

import (
	"crypto/rand"
	"regexp"
	"regexp/syntax"
	"strings"
	"weak"

	"browser/js"
)

// MaxScriptlets is the maximum number of scriptlets installed per document.
const MaxScriptlets = 256

const (
	maxScriptletPatternLen = 2048
	maxScriptletRegexInsts = 1024
	maxScriptletChainDepth = 32
	maxScriptletNamedArgs  = 32
	maxReplaceOutputBytes  = 16 << 20
)

// maxReplaceMatches bounds the matches one regex replacement expands,
// maxReplaceGroups the capture groups of its pattern.
const (
	maxReplaceMatches = 1 << 16
	maxReplaceGroups  = 32
)

// replaceBounded replaces the first match of re in text (every match
// when all is set) by the template repl, like Regexp.ReplaceAllString,
// but gives up (ok false) before building an output longer than
// maxReplaceOutputBytes or expanding more than maxReplaceMatches
// matches: an empty-matching pattern with a long template full of $1
// references could otherwise ask for gigabytes.
func replaceBounded(re *regexp.Regexp, text, repl string, all bool) (string, bool) {
	n := 1
	if all {
		n = maxReplaceMatches + 1
	}
	if re.NumSubexp() > maxReplaceGroups {
		return text, false // each match would cost 2 ints per group
	}
	locs := re.FindAllStringSubmatchIndex(text, n)
	if len(locs) == 0 || len(locs) > maxReplaceMatches {
		return text, false
	}
	refs := strings.Count(repl, "$")
	var b []byte
	last := 0
	for _, loc := range locs {
		// worst case of this expansion: every $ names the longest group
		g := 0
		for i := 0; i+1 < len(loc); i += 2 {
			if loc[i] >= 0 && loc[i+1]-loc[i] > g {
				g = loc[i+1] - loc[i]
			}
		}
		if len(b)+(loc[0]-last)+len(repl)+refs*g+(len(text)-loc[1]) > maxReplaceOutputBytes {
			return text, false
		}
		b = append(b, text[last:loc[0]]...)
		b = re.ExpandString(b, repl, text, loc)
		last = loc[1]
	}
	b = append(b, text[last:]...)
	return string(b), true
}

// replaceBoundedLiteral replaces the first match of re in text (every match
// when all is set) with the literal string repl without interpreting $
// backreferences, bounding match count and output size.
func replaceBoundedLiteral(re *regexp.Regexp, text, repl string, all bool) (string, bool) {
	n := 1
	if all {
		n = maxReplaceMatches + 1
	}
	locs := re.FindAllStringIndex(text, n)
	if len(locs) == 0 || len(locs) > maxReplaceMatches {
		return text, false
	}
	var b []byte
	last := 0
	for _, loc := range locs {
		if len(b)+(loc[0]-last)+len(repl)+(len(text)-loc[1]) > maxReplaceOutputBytes {
			return text, false
		}
		b = append(b, text[last:loc[0]]...)
		b = append(b, repl...)
		last = loc[1]
	}
	b = append(b, text[last:]...)
	return string(b), true
}

// ScriptletCall is one content-blocker scriptlet selected for a document.
type ScriptletCall struct {
	Name    string
	Args    []string
	Trusted bool
}

// ScriptletStats summarizes the scriptlets processed for a Window.
type ScriptletStats struct {
	Applied           int
	Unknown           int
	Untrusted         int
	SkippedExecutable int
	SkippedDisallowed int
}

// scriptletState holds all compiled scriptlet rules and active traps for
// one document realm. It is nil on windows with no scriptlets.
type scriptletState struct {
	stats ScriptletStats
	magic string // unique per-document token for abort-* ReferenceError suppression

	// Property traps shared across set-constant and abort-* scriptlets so
	// multiple rules sharing an intermediate prefix compose cleanly.
	traps map[propTrapKey]weak.Pointer[propTrap]

	// JSON pruning / editing rules (JSON.parse and Response.prototype.json).
	jsonPrune []*jsonPruneRule
	jsonEdit  []*jsonEditRule

	// Network interception rules.
	preventFetch   []*preventFetchRule
	jsonPruneFetch []*fetchPruneRule
	jsonEditFetch  []*jsonEditRule
	replaceFetch   []*replaceResponseRule
	preventXHR     []*preventXHRRule
	jsonPruneXHR   []*xhrPruneRule
	jsonEditXHR    []*jsonEditRule
	replaceXHR     []*replaceResponseRule

	// Timer, rAF, event, window.open, eval rules.
	noTimeout      []*timerFilterRule
	noInterval     []*timerFilterRule
	adjustTimeout  []*timerAdjustRule
	adjustInterval []*timerAdjustRule
	noRAF          []*rafFilterRule
	preventAEL     []*aelFilterRule
	preventOpen    []*openFilterRule
	noEval         []*scriptletMatcher

	// DOM / storage / cookie rules.
	domRules       []*domScriptletRule
	nodeTextRules  []*nodeTextRule
	hrefRules      []*hrefSanitizeRule
	clickRules     []*clickElemRule
	disableNewTab  bool
	preventRefresh bool
	domObsActive   bool
	domPassQueued  bool
	domMutating    bool
	rmDomObs       func()
	// watchAttrs holds the (lowercase) attributes whose changes schedule
	// a DOM pass, clickAttrs those of click rules, which matter only
	// while one of them is unfinished (watchesAttr)
	watchAttrs map[string]struct{}
	clickAttrs map[string]struct{}

	// chains counts chainProperty calls (one per rule); attached records
	// the (rule, object, property, depth) steps already set up, so that
	// storing the same object again does not stack more callbacks.
	chains   int
	attached map[attachKey]struct{}
	// fullTraps and fullAttach count the insertions each map refused at
	// its cap; a map is swept for dead entries only every so often, not
	// on each refusal (sweepDue)
	fullTraps, fullAttach int
}

// ScriptletStats returns the scriptlet counts for this window.
func (w *Window) ScriptletStats() ScriptletStats {
	if w == nil || w.scr == nil {
		return ScriptletStats{}
	}
	return w.scr.stats
}

// canonicalScriptletName normalizes a scriptlet name (trimming optional
// ".js" suffixes and resolving documented uBO aliases).
func canonicalScriptletName(raw string) string {
	name := strings.TrimSpace(raw)
	for len(name) >= 3 && strings.EqualFold(name[len(name)-3:], ".js") {
		name = name[:len(name)-3]
	}
	if alias, ok := scriptletAliases[name]; ok {
		return alias
	}
	return name
}

var scriptletAliases = map[string]string{
	"set":                              "set-constant",
	"trusted-set":                      "trusted-set-constant",
	"nostif":                           "no-setTimeout-if",
	"prevent-setTimeout":               "no-setTimeout-if",
	"setTimeout-defuser":               "no-setTimeout-if",
	"nosiif":                           "no-setInterval-if",
	"prevent-setInterval":              "no-setInterval-if",
	"setInterval-defuser":              "no-setInterval-if",
	"nano-stb":                         "adjust-setTimeout",
	"nano-setTimeout-booster":          "adjust-setTimeout",
	"nano-sib":                         "adjust-setInterval",
	"nano-setInterval-booster":         "adjust-setInterval",
	"aopr":                             "abort-on-property-read",
	"aopw":                             "abort-on-property-write",
	"acs":                              "abort-current-script",
	"acis":                             "abort-current-script",
	"abort-current-inline-script":      "abort-current-script",
	"aost":                             "abort-on-stack-trace",
	"aeld":                             "prevent-addEventListener",
	"addEventListener-defuser":         "prevent-addEventListener",
	"no-addEventListener-if":           "prevent-addEventListener",
	"no-fetch-if":                      "prevent-fetch",
	"no-xhr-if":                        "prevent-xhr",
	"nowoif":                           "prevent-window-open",
	"no-window-open-if":                "prevent-window-open",
	"window.open-defuser":              "prevent-window-open",
	"prevent-eval-if":                  "noeval-if",
	"noeval":                           "noeval-if",
	"noeval-silent":                    "noeval-if",
	"silent-noeval":                    "noeval-if",
	"ra":                               "remove-attr",
	"rc":                               "remove-class",
	"rmnt":                             "remove-node-text",
	"rpnt":                             "trusted-replace-node-text",
	"trusted-rpnt":                     "trusted-replace-node-text",
	"trusted-rpfr":                     "trusted-replace-fetch-response",
	"norafif":                          "no-requestAnimationFrame-if",
	"no-raf-if":                        "no-requestAnimationFrame-if",
	"prevent-requestAnimationFrame":    "no-requestAnimationFrame-if",
	"remove-cookie":                    "cookie-remover",
	"set-cookie-reload":                "set-cookie",
	"trusted-set-cookie-reload":        "trusted-set-cookie",
	"urlskip":                          "href-sanitizer",
	"nobab":                            "prevent-bab",
	"bab-defuser":                      "prevent-bab",
	"refresh-defuser":                  "prevent-refresh",
	"fuckadblock.js-3.2.0":             "nofab",
	"popads.net":                       "popads",
	"prevent-popads-net":               "popads",
	"json-edit":                        "json-edit",
	"json-edit-fetch-response":         "json-edit-fetch-response",
	"json-edit-xhr-response":           "json-edit-xhr-response",
	"trusted-click-element":            "trusted-click-element",
	"trusted-replace-argument":         "trusted-replace-argument",
	"trusted-prevent-fetch":            "trusted-prevent-fetch",
	"json-prune-fetch-response":        "json-prune-fetch-response",
	"json-prune-xhr-response":          "json-prune-xhr-response",
	"trusted-replace-fetch-response":   "trusted-replace-fetch-response",
	"trusted-replace-xhr-response":     "trusted-replace-xhr-response",
	"set-local-storage-item":           "set-local-storage-item",
	"set-session-storage-item":         "set-session-storage-item",
	"trusted-set-local-storage-item":   "trusted-set-local-storage-item",
	"trusted-set-session-storage-item": "trusted-set-session-storage-item",
	"trusted-set-attr":                 "trusted-set-attr",
	"disable-newtab-links":             "disable-newtab-links",
	"window.name-defuser":              "window.name-defuser",
	"href-sanitizer":                   "href-sanitizer",
	"json-prune":                       "json-prune",
	"set-attr":                         "set-attr",
	"set-cookie":                       "set-cookie",
	"set-constant":                     "set-constant",
	"trusted-set-constant":             "trusted-set-constant",
	"trusted-set-cookie":               "trusted-set-cookie",
	"trusted-replace-node-text":        "trusted-replace-node-text",
	"cookie-remover":                   "cookie-remover",
	"abort-on-property-read":           "abort-on-property-read",
	"abort-on-property-write":          "abort-on-property-write",
	"abort-current-script":             "abort-current-script",
	"abort-on-stack-trace":             "abort-on-stack-trace",
	"no-setTimeout-if":                 "no-setTimeout-if",
	"no-setInterval-if":                "no-setInterval-if",
	"adjust-setTimeout":                "adjust-setTimeout",
	"adjust-setInterval":               "adjust-setInterval",
	"no-requestAnimationFrame-if":      "no-requestAnimationFrame-if",
	"prevent-addEventListener":         "prevent-addEventListener",
	"prevent-fetch":                    "prevent-fetch",
	"prevent-xhr":                      "prevent-xhr",
	"prevent-window-open":              "prevent-window-open",
	"noeval-if":                        "noeval-if",
	"remove-attr":                      "remove-attr",
	"remove-class":                     "remove-class",
	"remove-node-text":                 "remove-node-text",
	"replace-node-text":                "trusted-replace-node-text",
	"trusted-prune-inbound-object":     "trusted-prune-inbound-object",
	"trusted-prune-outbound-object":    "trusted-prune-outbound-object",
	"no-floc":                          "no-floc",
	"nowebrtc":                         "nowebrtc",
	"spoof-css":                        "spoof-css",
	"trusted-json-edit":                "trusted-json-edit",
}

// installScriptlets compiles and activates scriptlets for this window
// before any page script executes.
func (w *Window) installScriptlets(calls []ScriptletCall) {
	if len(calls) == 0 || w.scriptingDisabled() {
		return
	}
	if len(calls) > MaxScriptlets {
		calls = calls[:MaxScriptlets]
	}
	st := &scriptletState{
		magic: newScriptletMagic(),
	}
	w.scr = st

	for _, call := range calls {
		name := canonicalScriptletName(call.Name)
		if name == "" {
			continue
		}
		// Defense in depth: trusted-* scriptlets require Trusted == true.
		if strings.HasPrefix(name, "trusted-") && !call.Trusted {
			st.stats.Untrusted++
			continue
		}
		switch w.applyOneScriptlet(st, name, call.Args, call.Trusted) {
		case scriptletApplied:
			st.stats.Applied++
		case scriptletSkipped:
			// Already counted via skipExecutableScriptlet.
		default:
			st.stats.Unknown++
			if w.opts.OnUnknownScriptlet != nil {
				w.opts.OnUnknownScriptlet(name)
			}
		}
	}

	// Only wrap built-in JS functions when a rule actually needs them.
	if len(st.jsonPrune) > 0 || len(st.jsonEdit) > 0 {
		w.installJSONParseHook()
	}
	if len(st.noEval) > 0 {
		w.installNoEvalHook()
	}
	if len(st.domRules) > 0 || len(st.nodeTextRules) > 0 || len(st.hrefRules) > 0 || len(st.clickRules) > 0 || st.disableNewTab || st.preventRefresh {
		w.initScriptletDOMObserver()
	}
}

type scriptletInstallResult uint8

const (
	scriptletUnknown scriptletInstallResult = iota
	scriptletApplied
	scriptletSkipped
)

// skipExecutableScriptlet records that a scriptlet rule was skipped
// because its target or argument reached an executable sink.
func (w *Window) skipExecutableScriptlet(name string) {
	if w.scr != nil {
		w.scr.stats.SkippedExecutable++
	}
	if w.opts.OnSkippedScriptlet != nil {
		w.opts.OnSkippedScriptlet(name)
	}
}

// skipDisallowedScriptlet records that a scriptlet rule was skipped
// because its value or name was outside the allowed policy or used a
// forbidden backreference.
func (w *Window) skipDisallowedScriptlet(name string) {
	if w.scr != nil {
		w.scr.stats.SkippedDisallowed++
	}
	if w.opts.OnDisallowedScriptlet != nil {
		w.opts.OnDisallowedScriptlet(name)
	}
}

// applyOneScriptlet installs a single scriptlet by canonical name.
func (w *Window) applyOneScriptlet(st *scriptletState, name string, args []string, trusted bool) scriptletInstallResult {
	switch name {
	case "set-constant":
		if !w.addSetConstant(st, args, false) {
			return scriptletSkipped
		}
	case "trusted-set-constant":
		if !w.addSetConstant(st, args, trusted) {
			return scriptletSkipped
		}
	case "abort-on-property-read":
		if !w.addAbortOnProperty(st, args, true, false) {
			return scriptletSkipped
		}
	case "abort-on-property-write":
		if !w.addAbortOnProperty(st, args, false, true) {
			return scriptletSkipped
		}
	case "abort-current-script":
		if !w.addAbortCurrentScript(st, args) {
			return scriptletSkipped
		}
	case "abort-on-stack-trace":
		if !w.addAbortOnStackTrace(st, args) {
			return scriptletSkipped
		}
	case "json-prune":
		w.addJSONPrune(st, args)
	case "json-edit":
		w.addJSONEdit(st, args, "parse")
	case "json-prune-fetch-response":
		w.addJSONPruneFetch(st, args)
	case "json-edit-fetch-response":
		w.addJSONEdit(st, args, "fetch")
	case "json-prune-xhr-response":
		w.addJSONPruneXHR(st, args)
	case "json-edit-xhr-response":
		w.addJSONEdit(st, args, "xhr")
	case "trusted-replace-fetch-response":
		if !w.addReplaceFetchResponse(st, args, trusted) {
			return scriptletSkipped
		}
	case "trusted-replace-xhr-response":
		if !w.addReplaceXHRResponse(st, args, trusted) {
			return scriptletSkipped
		}
	case "prevent-fetch":
		if !w.addPreventFetch(st, args, false) {
			return scriptletSkipped
		}
	case "trusted-prevent-fetch":
		if !w.addPreventFetch(st, args, trusted) {
			return scriptletSkipped
		}
	case "prevent-xhr":
		w.addPreventXHR(st, args)
	case "no-setTimeout-if":
		w.addTimerFilter(st, args, false)
	case "no-setInterval-if":
		w.addTimerFilter(st, args, true)
	case "adjust-setTimeout":
		w.addTimerAdjust(st, args, false)
	case "adjust-setInterval":
		w.addTimerAdjust(st, args, true)
	case "no-requestAnimationFrame-if":
		w.addRAFFilter(st, args)
	case "prevent-addEventListener":
		w.addPreventAEL(st, args)
	case "prevent-window-open":
		w.addPreventWindowOpen(st, args)
	case "noeval-if":
		w.addNoEvalIf(st, args)
	case "window.name-defuser":
		w.name = ""
	case "remove-attr":
		w.addRemoveAttr(st, args)
	case "remove-class":
		w.addRemoveClass(st, args)
	case "set-attr":
		if !w.addSetAttr(st, args, false) {
			return scriptletSkipped
		}
	case "trusted-set-attr":
		if !w.addSetAttr(st, args, trusted) {
			return scriptletSkipped
		}
	case "set-cookie":
		if !w.applySetCookie(args, false) {
			return scriptletSkipped
		}
	case "trusted-set-cookie":
		if !w.applySetCookie(args, trusted) {
			return scriptletSkipped
		}
	case "cookie-remover":
		w.applyRemoveCookie(args)
	case "set-local-storage-item":
		if !w.applySetStorage(args, false, false) {
			return scriptletSkipped
		}
	case "trusted-set-local-storage-item":
		if !w.applySetStorage(args, false, trusted) {
			return scriptletSkipped
		}
	case "set-session-storage-item":
		if !w.applySetStorage(args, true, false) {
			return scriptletSkipped
		}
	case "trusted-set-session-storage-item":
		if !w.applySetStorage(args, true, trusted) {
			return scriptletSkipped
		}
	case "remove-node-text":
		w.addRemoveNodeText(st, args)
	case "trusted-replace-node-text":
		if !w.addReplaceNodeText(st, args, trusted) {
			return scriptletSkipped
		}
	case "href-sanitizer":
		w.addHrefSanitizer(st, args)
	case "disable-newtab-links":
		st.disableNewTab = true
	case "trusted-click-element":
		w.addTrustedClickElement(st, args, trusted)
	case "nowebrtc":
		w.applyNoWebRTC()
	case "nofab":
		w.applyNoFAB()
	case "prevent-bab":
		w.applyPreventBAB(st)
	case "popads-dummy":
		w.applyPopAdsDummy(st)
	case "popads":
		w.applyPopAds(st)
	case "prevent-refresh":
		st.preventRefresh = true
	case "trusted-replace-argument":
		if !w.addTrustedReplaceArgument(st, args, trusted) {
			return scriptletSkipped
		}
	case "no-floc":
		// Disable document.interestCohort if present.
		w.addSetConstant(st, []string{"document.interestCohort", "undefined"}, false)
	default:
		return scriptletUnknown
	}
	return scriptletApplied
}

func newScriptletMagic() string {
	// random letters and digits only: a fixed prefix would let pages
	// fingerprint the blocker from the error message
	const alnum = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b [12]byte
	rand.Read(b[:])
	for i := range b {
		n := len(alnum)
		if i == 0 {
			n = 26 // starts with a letter
		}
		b[i] = alnum[int(b[i])%n]
	}
	return string(b[:])
}

// isScriptletAbortError reports whether err is a ReferenceError thrown by
// an abort-* scriptlet (which suppresses uncaught error reporting, matching
// uBO's window.onerror guard).
func (w *Window) isScriptletAbortError(err error) bool {
	if w.scr == nil || w.scr.magic == "" || err == nil {
		return false
	}
	e, ok := err.(*js.Exception)
	if !ok {
		return false
	}
	return strings.Contains(e.Error(), w.scr.magic)
}

// argAt returns args[i] or "" when out of range.
func argAt(args []string, i int) string {
	if i < 0 || i >= len(args) {
		return ""
	}
	return args[i]
}

// parseNamedArgs extracts trailing key, value argument pairs starting at
// index start (matching uBO's extraArgs convention).
func parseNamedArgs(args []string, start int) map[string]string {
	if start >= len(args) {
		return nil
	}
	var out map[string]string
	n := 0
	for i := start; i+1 < len(args) && n < maxScriptletNamedArgs; i += 2 {
		k := strings.TrimSpace(args[i])
		if k == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string, 4)
		}
		out[k] = args[i+1]
		n++
	}
	return out
}

// ---------------------------------------------------------------------------
// Pattern matching (literal or /regex/flags with optional leading '!')

// scriptletMatcher is a precompiled uBO pattern matcher.
type scriptletMatcher struct {
	matchAll bool
	negate   bool
	literal  string
	re       *regexp.Regexp
	invalid  bool
}

// compilePattern compiles a uBO pattern argument:
//   - "" matches everything if defaultMatchAll is true, nothing otherwise
//   - leading "!" negates the match
//   - "/pattern/flags" compiles a linear-time Go regexp (flags i, m, s
//     mapped; g, u, v, d accepted and ignored)
//   - anything else performs a case-sensitive literal substring match.
func compilePattern(raw string, defaultMatchAll bool) *scriptletMatcher {
	if raw == "" {
		if defaultMatchAll {
			return &scriptletMatcher{matchAll: true}
		}
		return &scriptletMatcher{invalid: true}
	}
	negate := false
	s := raw
	if strings.HasPrefix(s, "!") && len(s) > 1 {
		negate = true
		s = s[1:]
	}
	if len(s) > maxScriptletPatternLen {
		return &scriptletMatcher{invalid: true}
	}
	if re, isRegex, ok := compileRegexLiteral(s); isRegex {
		if !ok {
			return &scriptletMatcher{invalid: true}
		}
		return &scriptletMatcher{negate: negate, re: re}
	}
	return &scriptletMatcher{negate: negate, literal: s}
}

// compileRegexLiteral parses /pattern/flags into a bounded Go regexp.
// isRegex is true when s had the /.../flags shape; ok is true if valid.
func compileRegexLiteral(s string) (re *regexp.Regexp, isRegex bool, ok bool) {
	if len(s) < 2 || s[0] != '/' {
		return nil, false, false
	}
	last := strings.LastIndexByte(s, '/')
	if last <= 0 {
		return nil, false, false
	}
	flags := s[last+1:]
	var goFlags strings.Builder
	for i := 0; i < len(flags); i++ {
		switch flags[i] {
		case 'i', 'm', 's':
			if !strings.ContainsRune(goFlags.String(), rune(flags[i])) {
				goFlags.WriteByte(flags[i])
			}
		case 'g', 'u', 'v', 'd', 'y':
			// accepted JS flags without Go inline equivalents
		default:
			// Not a valid regex flag sequence -> treat as literal string.
			return nil, false, false
		}
	}
	pat := unescapeRegexSlashes(s[1:last])
	if goFlags.Len() > 0 {
		pat = "(?" + goFlags.String() + ")" + pat
	}
	parsed, err := syntax.Parse(pat, syntax.Perl)
	if err != nil {
		return nil, true, false
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil || len(prog.Inst) > maxScriptletRegexInsts {
		return nil, true, false
	}
	compiled, err := regexp.Compile(pat)
	if err != nil {
		return nil, true, false
	}
	return compiled, true, true
}

// unescapeRegexSlashes converts \/ inside a /.../ literal to / while
// preserving other backslash escapes (including \\/).
func unescapeRegexSlashes(pat string) string {
	if !strings.Contains(pat, `\/`) {
		return pat
	}
	var b strings.Builder
	b.Grow(len(pat))
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\\' && i+1 < len(pat) {
			if pat[i+1] == '/' {
				b.WriteByte('/')
				i++
				continue
			}
			b.WriteByte(pat[i])
			b.WriteByte(pat[i+1])
			i++
			continue
		}
		b.WriteByte(pat[i])
	}
	return b.String()
}

// Match reports whether text satisfies m.
func (m *scriptletMatcher) Match(text string) bool {
	if m == nil || m.invalid {
		return false
	}
	if m.matchAll {
		return true
	}
	var hit bool
	if m.re != nil {
		hit = m.re.MatchString(text)
	} else {
		hit = strings.Contains(text, m.literal)
	}
	if m.negate {
		return !hit
	}
	return hit
}

// ---------------------------------------------------------------------------
// propsToMatch parser (shared by fetch and XHR scriptlets)

type propMatchCond struct {
	prop    string // e.g. "url", "method", "body", "mode", ...
	matcher *scriptletMatcher
}

var knownReqProps = map[string]bool{
	"url":            true,
	"method":         true,
	"body":           true,
	"mode":           true,
	"credentials":    true,
	"cache":          true,
	"redirect":       true,
	"referrer":       true,
	"referrerPolicy": true,
	"integrity":      true,
	"keepalive":      true,
	"headers":        true,
	"async":          true,
	"user":           true,
	"password":       true,
}

// parsePropsToMatch parses a uBO propsToMatch string into ANDed conditions.
// An empty string returns nil (matches all requests).
func parsePropsToMatch(raw string) []propMatchCond {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	// Split on whitespace, keeping /.../ regexes with spaces intact.
	tokens := splitPropsTokens(raw)
	if len(tokens) == 0 {
		return nil
	}
	out := make([]propMatchCond, 0, len(tokens))
	for _, tok := range tokens {
		if len(out) >= 16 {
			break
		}
		negPrefix := false
		t := tok
		if strings.HasPrefix(t, "!") && len(t) > 1 {
			// Check if it is "!prop:val" vs "!pattern".
			rest := t[1:]
			if colon := strings.IndexByte(rest, ':'); colon > 0 && knownReqProps[rest[:colon]] {
				negPrefix = true
				t = rest
			}
		}
		prop := "url"
		val := t
		if colon := strings.IndexByte(t, ':'); colon > 0 && knownReqProps[t[:colon]] {
			prop = t[:colon]
			val = t[colon+1:]
		}
		m := compilePattern(val, true)
		if negPrefix {
			m.negate = !m.negate
		}
		out = append(out, propMatchCond{prop: prop, matcher: m})
	}
	return out
}

// splitPropsTokens splits whitespace-separated prop:pattern tokens while
// respecting /regex/ delimiters so spaces inside a regex are preserved.
func splitPropsTokens(s string) []string {
	var out []string
	i := 0
	n := len(s)
	for i < n && len(out) < 32 {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		inRegex := false
		for i < n {
			c := s[i]
			if inRegex {
				if c == '\\' && i+1 < n {
					i += 2
					continue
				}
				if c == '/' {
					inRegex = false
				}
				i++
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			if c == '/' && (i == start || s[i-1] == ':' || s[i-1] == '!') {
				inRegex = true
			}
			i++
		}
		if i > start {
			out = append(out, s[start:i])
		}
	}
	return out
}

// matchProps reports whether every condition in conds matches props.
func matchProps(conds []propMatchCond, props map[string]string) bool {
	for _, c := range conds {
		v := props[c.prop]
		if !c.matcher.Match(v) {
			return false
		}
	}
	return true
}

// captureJSStack returns the current JS call stack without executing any
// user code.
func (w *Window) captureJSStack() string {
	if exc, ok := w.rt.NewError(js.GenericError, "").(*js.Exception); ok {
		return exc.Stack
	}
	return ""
}

// matchStack reports whether the current JS call stack matches m.
// Supports the uBO "inlineScript" keyword.
func (w *Window) matchStack(m *scriptletMatcher, rawNeedle string) bool {
	if m == nil {
		return true
	}
	if rawNeedle == "inlineScript" || rawNeedle == "!inlineScript" {
		isInline := w.currentScript != nil && !w.currentScript.HasAttribute("src")
		if strings.HasPrefix(rawNeedle, "!") {
			return !isInline
		}
		return isInline
	}
	return m.Match(w.captureJSStack())
}

// closeScriptlets releases any DOM observer owned by the scriptlet runtime.
func (w *Window) closeScriptlets() {
	if w.scr != nil && w.scr.rmDomObs != nil {
		w.scr.rmDomObs()
		w.scr.rmDomObs = nil
	}
}
