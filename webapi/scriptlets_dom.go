package webapi

// DOM, cookie, storage, link, and text-node scriptlets:
//   - remove-attr (ra)
//   - remove-class (rc)
//   - set-attr / trusted-set-attr
//   - set-cookie / trusted-set-cookie / cookie-remover
//   - set-local-storage-item / trusted-set-local-storage-item
//   - set-session-storage-item / trusted-set-session-storage-item
//   - remove-node-text (rmnt) / trusted-replace-node-text (rpnt)
//   - href-sanitizer
//   - disable-newtab-links

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/internal/whatwgurl"
)

const (
	maxDOMScriptletNodes = 4096
	maxDOMScriptletDepth = 256
	maxDOMTokens         = 32
	domScriptletThrottle = 50 // ms
)

// ---------------------------------------------------------------------------
// DOM attribute / class rules (remove-attr, remove-class, set-attr)

type domRuleKind uint8

const (
	domRemoveAttr domRuleKind = iota
	domRemoveClass
	domSetAttr
)

type domScriptletRule struct {
	kind        domRuleKind
	name        string   // canonical scriptlet name for skip reporting
	tokens      []string // attribute names or class names
	selector    string   // CSS selector
	attr        string   // set-attr attribute name
	val         string   // set-attr literal value or "[otherAttr]"
	copyAttr    string   // non-empty if val was "[otherAttr]"
	asap        bool
	complete    bool
	stay        bool
	done        bool
	skippedExec bool
}

func parseDOMBehavior(raw string) (asap, complete, stay bool) {
	for _, tok := range strings.Fields(raw) {
		switch tok {
		case "asap":
			asap = true
		case "complete":
			complete = true
		case "stay":
			stay = true
		}
	}
	return asap, complete, stay
}

func splitPipeTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && len(out) < maxDOMTokens {
			out = append(out, p)
		}
	}
	return out
}

func (w *Window) addRemoveAttr(st *scriptletState, args []string) {
	tokens := splitPipeTokens(argAt(args, 0))
	if len(tokens) == 0 {
		return
	}
	sel := strings.TrimSpace(argAt(args, 1))
	if sel == "" {
		var parts []string
		for _, tok := range tokens {
			if validAttrToken(tok) {
				parts = append(parts, "["+tok+"]")
			}
		}
		sel = strings.Join(parts, ",")
	}
	if sel == "" {
		return
	}
	if _, err := css.ParseSelector(sel); err != nil {
		return
	}
	asap, complete, stay := parseDOMBehavior(argAt(args, 2))
	if stay || asap {
		st.watchSelectorAttrs(sel)
		for _, tok := range tokens {
			st.watchAttr(tok)
		}
	}
	st.domRules = append(st.domRules, &domScriptletRule{
		kind:     domRemoveAttr,
		tokens:   tokens,
		selector: sel,
		asap:     asap,
		complete: complete,
		stay:     stay,
	})
}

func (w *Window) addRemoveClass(st *scriptletState, args []string) {
	tokens := splitPipeTokens(argAt(args, 0))
	if len(tokens) == 0 {
		return
	}
	sel := strings.TrimSpace(argAt(args, 1))
	if sel == "" {
		var parts []string
		for _, tok := range tokens {
			if validAttrToken(tok) {
				parts = append(parts, "."+tok)
			}
		}
		sel = strings.Join(parts, ",")
	}
	if sel == "" {
		return
	}
	if _, err := css.ParseSelector(sel); err != nil {
		return
	}
	asap, complete, stay := parseDOMBehavior(argAt(args, 2))
	if stay || asap {
		st.watchSelectorAttrs(sel)
		st.watchAttr("class")
	}
	st.domRules = append(st.domRules, &domScriptletRule{
		kind:     domRemoveClass,
		tokens:   tokens,
		selector: sel,
		asap:     asap,
		complete: complete,
		stay:     stay,
	})
}

var safeSetAttrValues = map[string]bool{
	"":        true,
	"true":    true,
	"false":   true,
	"0":       true,
	"1":       true,
	"yes":     true,
	"no":      true,
	"on":      true,
	"off":     true,
	"accept":  true,
	"reject":  true,
	"allow":   true,
	"deny":    true,
	"open":    true,
	"close":   true,
	"hidden":  true,
	"visible": true,
	"none":    true,
	"auto":    true,
}

func (w *Window) addSetAttr(st *scriptletState, args []string, trusted bool) bool {
	sel := strings.TrimSpace(argAt(args, 0))
	attr := strings.TrimSpace(argAt(args, 1))
	val := argAt(args, 2)
	if sel == "" || attr == "" {
		return true
	}
	if _, err := css.ParseSelector(sel); err != nil {
		return true
	}
	ruleName := "set-attr"
	if trusted {
		ruleName = "trusted-set-attr"
	}
	copyAttr := ""
	if len(val) > 2 && val[0] == '[' && val[len(val)-1] == ']' {
		copyAttr = val[1 : len(val)-1]
		if !validAttrToken(copyAttr) {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	}
	// Reject executable attribute sinks for both trusted and untrusted rules.
	if isAlwaysExecutableAttr(attr, val, copyAttr != "") {
		w.skipExecutableScriptlet(ruleName)
		return false
	}
	lowAttr, localAttr := attrNames(attr)
	if !trusted {
		// Untrusted set-attr never writes URL attributes even to benign values.
		if isURLAttrName(lowAttr, localAttr) {
			w.skipExecutableScriptlet(ruleName)
			return false
		}
	}
	// Attribute names created on the page must be identifier-like (no '=', ':', etc.).
	if !isScriptletIdentifierName(attr) {
		w.skipDisallowedScriptlet(ruleName)
		return false
	}
	if copyAttr == "" {
		isEmptyContainer := false
		switch val {
		case "''", "emptyStr":
			val = ""
		case "emptyObj":
			val = "{}"
			isEmptyContainer = true
		case "emptyArr":
			val = "[]"
			isEmptyContainer = true
		}
		if trusted {
			if !(isEmptyContainer || isScriptletVocabWord(val)) {
				w.skipDisallowedScriptlet(ruleName)
				return false
			}
		} else {
			if !safeSetAttrValues[strings.ToLower(val)] {
				if _, ok := isScriptletVocabInt(val); !ok {
					w.skipDisallowedScriptlet(ruleName)
					return false
				}
			}
		}
	}
	asap, complete, stay := parseDOMBehavior(argAt(args, 3))
	if stay || asap {
		st.watchSelectorAttrs(sel)
		st.watchAttr(attr)
		if copyAttr != "" {
			st.watchAttr(copyAttr)
		}
	}
	st.domRules = append(st.domRules, &domScriptletRule{
		kind:     domSetAttr,
		name:     ruleName,
		selector: sel,
		attr:     attr,
		val:      val,
		copyAttr: copyAttr,
		asap:     asap,
		complete: complete,
		stay:     stay,
	})
	return true
}

func validAttrToken(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == ':') {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// remove-node-text (rmnt) / trusted-replace-node-text (rpnt)

type nodeTextRule struct {
	nodeMatch   *scriptletMatcher // matched against lowercase tag name (or "#text")
	nodeExact   string            // non-empty for plain tag name
	condMatch   *scriptletMatcher
	replace     bool
	patRe       *regexp.Regexp
	patLit      string
	replaceAll  bool
	replacement string
	stay        bool
	skippedExec bool
}

func (w *Window) addRemoveNodeText(st *scriptletState, args []string) {
	nodeRaw := strings.TrimSpace(argAt(args, 0))
	condRaw := argAt(args, 1)
	if nodeRaw == "" {
		return
	}
	r := &nodeTextRule{
		condMatch: compilePattern(condRaw, true),
		stay:      true,
	}
	if re, isRegex, ok := compileRegexLiteral(nodeRaw); isRegex {
		if !ok {
			return
		}
		r.nodeMatch = &scriptletMatcher{re: re}
	} else {
		r.nodeExact = strings.ToLower(nodeRaw)
	}
	st.nodeTextRules = append(st.nodeTextRules, r)
}

func (w *Window) addReplaceNodeText(st *scriptletState, args []string, trusted bool) bool {
	if !trusted {
		return true
	}
	nodeRaw := strings.TrimSpace(argAt(args, 0))
	patRaw := argAt(args, 1)
	repl := argAt(args, 2)
	if nodeRaw == "" || patRaw == "" {
		return true
	}
	if !isAllowedTextReplacement(repl) {
		w.skipDisallowedScriptlet("trusted-replace-node-text")
		return false
	}
	condRaw := ""
	if named := parseNamedArgs(args, 3); named != nil {
		condRaw = named["condition"]
	}
	r := &nodeTextRule{
		condMatch:   compilePattern(condRaw, true),
		replace:     true,
		replacement: repl,
		stay:        true,
	}
	if re, isRegex, ok := compileRegexLiteral(nodeRaw); isRegex {
		if !ok {
			return true
		}
		r.nodeMatch = &scriptletMatcher{re: re}
	} else {
		r.nodeExact = strings.ToLower(nodeRaw)
	}
	if re, isRegex, ok := compileRegexLiteral(patRaw); isRegex {
		if !ok {
			return true
		}
		r.patRe = re
		if last := strings.LastIndexByte(patRaw, '/'); last > 0 {
			r.replaceAll = strings.ContainsRune(patRaw[last+1:], 'g')
		}
	} else {
		if len(patRaw) > maxScriptletPatternLen {
			return true
		}
		r.patLit = patRaw
	}
	st.nodeTextRules = append(st.nodeTextRules, r)
	return true
}

func (r *nodeTextRule) matchesNode(n *dom.Node) bool {
	if n == nil {
		return false
	}
	switch n.Type {
	case dom.ElementNode:
		return r.matchesName(strings.ToLower(n.LocalName))
	case dom.TextNode:
		if r.matchesName("#text") {
			return true
		}
		// The parser inserts a <script> before its text, and the
		// observer runs at insertion: the text node arriving in a
		// matching element is what must be edited before it runs.
		if p := n.ParentElement(); p != nil {
			return r.matchesName(strings.ToLower(p.LocalName))
		}
	}
	return false
}

func (r *nodeTextRule) matchesName(name string) bool {
	if r.nodeMatch != nil {
		return r.nodeMatch.Match(name)
	}
	return name == r.nodeExact
}

func nodeHasText(n *dom.Node) bool {
	if n == nil {
		return false
	}
	if n.Type == dom.TextNode {
		return n.Data != ""
	}
	return n.TextContent() != ""
}

func (w *Window) applyNodeTextRule(r *nodeTextRule, n *dom.Node) bool {
	if !r.matchesNode(n) {
		return false
	}
	// Policy: replace-node-text / trusted-replace-node-text never edits
	// executable scripts (classic, module, SVG, importmap, speculationrules).
	if r.replace && isExecutableScriptNode(n) {
		if nodeHasText(n) && !r.skippedExec {
			r.skippedExec = true
			w.skipExecutableScriptlet("trusted-replace-node-text")
		}
		return false
	}
	var text string
	if n.Type == dom.TextNode {
		text = n.Data
	} else {
		text = n.TextContent()
	}
	next, ok := r.transform(text)
	if !ok {
		return false
	}
	if r.replace && isStyleNode(n) && isDangerousStyleValue(next) {
		if !r.skippedExec {
			r.skippedExec = true
			w.skipExecutableScriptlet("trusted-replace-node-text")
		}
		return false
	}
	if n.Type == dom.TextNode {
		n.SetData(next) // records the mutation and bumps the version
	} else {
		n.SetTextContent(next)
	}
	return true
}

// transform is the rule's edit of text: "" for remove-node-text, the
// replacement for rpnt; ok false when the rule does not apply.
func (r *nodeTextRule) transform(text string) (string, bool) {
	if text == "" || !r.condMatch.Match(text) {
		return text, false
	}
	var next string
	if !r.replace {
		next = ""
	} else if r.patRe != nil {
		if !r.patRe.MatchString(text) {
			return text, false
		}
		var ok bool
		if next, ok = replaceBoundedLiteral(r.patRe, text, r.replacement, r.replaceAll); !ok {
			return text, false
		}
	} else {
		idx := strings.Index(text, r.patLit)
		if idx < 0 || len(text)-len(r.patLit)+len(r.replacement) > maxReplaceOutputBytes {
			return text, false
		}
		next = text[:idx] + r.replacement + text[idx+len(r.patLit):]
	}
	return next, next != text
}

// scriptletInlineScript applies remove-node-text rules naming "script"
// to the source of an inline classic or module script just before it
// runs (Window.ExecuteScript, ExecuteModule). replace-node-text rules
// are always skipped on executable scripts.
func (w *Window) scriptletInlineScript(src string) string {
	for _, r := range w.scr.nodeTextRules {
		if !r.matchesName("script") {
			continue
		}
		if r.replace {
			if src != "" && !r.skippedExec {
				r.skippedExec = true
				w.skipExecutableScriptlet("trusted-replace-node-text")
			}
			continue
		}
		if next, ok := r.transform(src); ok {
			src = next
		}
	}
	return src
}

// scriptletInlineHook reports whether the script element el that is
// about to run takes its source from its text, so that
// scriptletInlineScript runs on it: an HTML script with no src, an SVG
// script with no href (the engine runs no external SVG script).
func (w *Window) scriptletInlineHook(el *dom.Node) bool {
	if w.scr == nil || el == nil || len(w.scr.nodeTextRules) == 0 {
		return false
	}
	if el.Namespace == dom.NamespaceSVG {
		return el.GetAttr("href") == ""
	}
	return !el.HasAttribute("src")
}

// scriptletPendingScript reports a script element whose text the
// scriptletInlineScript hook clears when it runs (remove-node-text): an
// executable inline script that has not started yet.
func scriptletPendingScript(el *dom.Node) bool {
	if el == nil || el.Type != dom.ElementNode || el.LocalName != "script" || el.ScriptAlreadyStarted() {
		return false
	}
	switch el.Namespace {
	case dom.NamespaceHTML:
		return !el.HasAttribute("src") && scriptKind(el) != ""
	case dom.NamespaceSVG:
		return el.GetAttr("href") == ""
	}
	return false
}

// scriptletDeferredNode reports a pending script (scriptletPendingScript)
// or a text node in one: remove-node-text rules naming "script" leave it
// to the inline hook.
func scriptletDeferredNode(n *dom.Node) bool {
	if n == nil {
		return false
	}
	if n.Type == dom.TextNode {
		return scriptletPendingScript(n.ParentElement())
	}
	return scriptletPendingScript(n)
}

// applyNodeTextRules applies the node-text rules to n, except
// remove-node-text rules deferred to a pending script's hook; edited
// reports a change.
func (w *Window) applyNodeTextRules(n *dom.Node) (edited bool) {
	st := w.scr
	if st == nil {
		return false
	}
	deferred, known := false, false
	for _, nr := range st.nodeTextRules {
		if !nr.replace && nr.matchesName("script") {
			if !known {
				deferred, known = scriptletDeferredNode(n), true
			}
			if deferred {
				continue
			}
		}
		if w.applyNodeTextRule(nr, n) {
			edited = true
		}
	}
	return edited
}

// applyNodeTextTree applies the node-text rules to an inserted node and
// its descendants (a subtree inserted at once: innerHTML, a fragment),
// once each, as uBO handles inserted nodes; an edited node is not
// descended into (its text was replaced). At most maxDOMScriptletNodes
// nodes and maxDOMScriptletDepth levels.
func (w *Window) applyNodeTextTree(n *dom.Node) {
	budget := maxDOMScriptletNodes
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		if budget <= 0 || depth > maxDOMScriptletDepth {
			return
		}
		budget--
		if w.applyNodeTextRules(n) {
			return
		}
		if isExecutableScriptElement(n) {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(n, 0)
}

// ---------------------------------------------------------------------------
// href-sanitizer

type hrefSanitizeRule struct {
	selector string
	source   string // "text", "?param", or "[attr]"
}

func (w *Window) addHrefSanitizer(st *scriptletState, args []string) {
	sel := strings.TrimSpace(argAt(args, 0))
	if sel == "" {
		return
	}
	if _, err := css.ParseSelector(sel); err != nil {
		return
	}
	src := strings.TrimSpace(argAt(args, 1))
	if src == "" {
		src = "text"
	}
	st.watchSelectorAttrs(sel)
	st.watchAttr("href")
	if len(src) > 2 && src[0] == '[' && src[len(src)-1] == ']' {
		st.watchAttr(src[1 : len(src)-1])
	}
	st.hrefRules = append(st.hrefRules, &hrefSanitizeRule{
		selector: sel,
		source:   src,
	})
}

func (r *hrefSanitizeRule) applyToElement(el *dom.Node) {
	if el == nil || el.Type != dom.ElementNode {
		return
	}
	var candidate string
	switch {
	case r.source == "text":
		candidate = strings.TrimSpace(el.TextContent())
	case strings.HasPrefix(r.source, "?") && len(r.source) > 1:
		href := el.GetAttr("href")
		if href == "" {
			return
		}
		if u, err := url.Parse(href); err == nil {
			candidate = strings.TrimSpace(u.Query().Get(r.source[1:]))
		}
	case len(r.source) > 2 && r.source[0] == '[' && r.source[len(r.source)-1] == ']':
		candidate = strings.TrimSpace(el.GetAttr(r.source[1 : len(r.source)-1]))
	default:
		return
	}
	if !isSafeSanitizedURL(candidate) || isExecutableAttrSink(el, "href", candidate) {
		return
	}
	if el.GetAttr("href") != candidate {
		el.SetAttribute("href", candidate)
	}
}

func isSafeSanitizedURL(raw string) bool {
	if raw == "" || len(raw) > 4096 || isDangerousScriptletURL(raw) {
		return false
	}
	u, ok := whatwgurl.Parse(raw, nil)
	if !ok {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") || !u.HasHost || u.Host == "" {
		return false
	}
	nu, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(nu.Scheme)
	return (scheme == "http" || scheme == "https") && nu.Host != ""
}

// ---------------------------------------------------------------------------
// DOM observer & lifecycle execution

func (w *Window) initScriptletDOMObserver() {
	if w.doc == nil || w.scr == nil || w.scr.domObsActive {
		return
	}
	st := w.scr
	st.domObsActive = true
	st.rmDomObs = w.doc.AddObserver(func(m dom.MutationRecord) {
		if st.domMutating || w.closed {
			return
		}
		// Immediately process newly inserted nodes for remove-node-text
		// and disable-newtab-links so inline <script> text is cleared
		// before execution and new _blank links are neutralized at once.
		if m.Type == dom.MutationChildList && (len(st.nodeTextRules) > 0 || st.disableNewTab) {
			st.domMutating = true
			// a subtree built while detached (innerHTML, fragments) is
			// handled once, when it is connected (applyNodeTextTree)
			connected := m.Target != nil && m.Target.IsConnected()
			for _, n := range m.AddedNodes {
				if len(st.nodeTextRules) > 0 && connected {
					w.applyNodeTextTree(n)
				}
				if st.disableNewTab && n.Type == dom.ElementNode && (n.IsHTMLElement("a") || n.IsHTMLElement("area")) && n.GetAttr("target") == "_blank" {
					n.RemoveAttribute("target")
				}
			}
			st.domMutating = false
		} else if m.Type == dom.MutationCharacterData && len(st.nodeTextRules) > 0 && m.Target != nil {
			// text appended to a node already in the tree (a pending
			// script's text is handled when it runs: scriptletInlineScript)
			if m.Target.IsConnected() {
				st.domMutating = true
				w.applyNodeTextRules(m.Target)
				st.domMutating = false
			}
		} else if m.Type == dom.MutationAttributes && st.disableNewTab && m.AttributeName == "target" && m.Target != nil &&
			(m.Target.IsHTMLElement("a") || m.Target.IsHTMLElement("area")) && m.Target.GetAttr("target") == "_blank" {
			st.domMutating = true
			m.Target.RemoveAttribute("target")
			st.domMutating = false
		}
		// Schedule a bounded DOM pass if any rule watches mutations:
		// only for added nodes, so a page animating attributes does not
		// keep full-document passes running.
		watch := m.Type == dom.MutationChildList && len(m.AddedNodes) > 0 && st.hasMutationWatcher() ||
			m.Type == dom.MutationAttributes && st.watchesAttr(m.AttributeName)
		if watch && !st.domPassQueued {
			st.domPassQueued = true
			w.addTimer(domScriptletThrottle, false, func() {
				if w.scr != nil {
					w.scr.domPassQueued = false
					w.runScriptletDOMPass("mutation")
				}
			})
		}
	})
}

func (st *scriptletState) hasMutationWatcher() bool {
	if st.disableNewTab || st.preventRefresh || len(st.hrefRules) > 0 || len(st.nodeTextRules) > 0 || len(st.clickRules) > 0 {
		return true
	}
	for _, r := range st.domRules {
		if r.stay || r.asap {
			return true
		}
	}
	return false
}

// watchesAttr reports whether a change of attribute name can matter to
// a rule that keeps watching: an attribute href-sanitizer rules, click
// rules still to finish, or stay/asap remove-attr, remove-class and
// set-attr rules edit or test (watchAttrs, clickAttrs: computed when
// the rules are added). A page animating an attribute no rule watches,
// such as style, does not keep DOM passes running.
func (st *scriptletState) watchesAttr(name string) bool {
	name = strings.ToLower(name)
	if _, ok := st.watchAttrs[name]; ok {
		return true
	}
	if _, ok := st.clickAttrs[name]; ok {
		for _, r := range st.clickRules {
			if _, ok := r.attrs[name]; ok && !r.done {
				return true
			}
		}
	}
	return false
}

// watchAttr adds name to the attributes whose changes schedule a pass.
func (st *scriptletState) watchAttr(name string) {
	if name == "" {
		return
	}
	if st.watchAttrs == nil {
		st.watchAttrs = make(map[string]struct{}, 4)
	}
	st.watchAttrs[strings.ToLower(name)] = struct{}{}
}

// watchSelectorAttrs adds the attributes selector sel may test.
func (st *scriptletState) watchSelectorAttrs(sel string) {
	selectorAttrs(sel, func(name string) { st.watchAttr(name) })
}

// maxSelectorAttrs bounds the attribute names taken from one selector.
const maxSelectorAttrs = 64

// pseudoClassAttrs maps the pseudo-classes whose match depends on an
// attribute to that attribute.
var pseudoClassAttrs = map[string][]string{
	"checked":           {"checked", "selected"},
	"default":           {"checked", "selected"},
	"disabled":          {"disabled"},
	"enabled":           {"disabled"},
	"required":          {"required"},
	"optional":          {"required"},
	"read-only":         {"readonly", "contenteditable"},
	"read-write":        {"readonly", "contenteditable"},
	"link":              {"href"},
	"any-link":          {"href"},
	"visited":           {"href"},
	"open":              {"open"},
	"placeholder-shown": {"placeholder"},
	"lang":              {"lang"},
	"dir":               {"dir"},
}

// selectorAttrs calls add with each attribute name (lowercase) a
// selector may test: "class" for a class selector, "id" for an ID
// selector, the name in an attribute selector, and the attributes some
// pseudo-classes depend on. Quoted strings and escapes are skipped; at
// most maxSelectorAttrs names are reported.
func selectorAttrs(sel string, add func(string)) {
	n := 0
	emit := func(name string) {
		if name != "" && n < maxSelectorAttrs {
			n++
			add(strings.ToLower(name))
		}
	}
	ident := func(i int) int { // end of the identifier starting at i
		for i < len(sel) {
			c := sel[i]
			if c == '\\' {
				i += 2
				continue
			}
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80) {
				break
			}
			i++
		}
		if i > len(sel) {
			i = len(sel)
		}
		return i
	}
	skipQuoted := func(i int) int { // i at the opening quote; returns past the closing one
		q := sel[i]
		for i++; i < len(sel); i++ {
			if sel[i] == '\\' {
				i++
			} else if sel[i] == q {
				return i + 1
			}
		}
		return len(sel)
	}
	for i := 0; i < len(sel); {
		switch c := sel[i]; c {
		case '\\':
			i += 2
		case '"', '\'':
			i = skipQuoted(i)
		case '.':
			emit("class")
			i++
		case '#':
			emit("id")
			i++
		case ':':
			for i < len(sel) && sel[i] == ':' {
				i++
			}
			j := ident(i)
			for _, a := range pseudoClassAttrs[strings.ToLower(sel[i:j])] {
				emit(a)
			}
			i = j
		case '[':
			i++
			for i < len(sel) && (sel[i] == ' ' || sel[i] == '\t' || sel[i] == '\n') {
				i++
			}
			if i+1 < len(sel) && sel[i] == '*' && sel[i+1] == '|' {
				i += 2 // any namespace
			}
			j := ident(i)
			if j < len(sel) && sel[j] == '|' && (j+1 >= len(sel) || sel[j+1] != '=') {
				i = j + 1 // ns|attr
				j = ident(i)
			}
			emit(sel[i:j])
			// past the closing bracket, skipping quoted values
			for i = j; i < len(sel) && sel[i] != ']'; {
				switch sel[i] {
				case '"', '\'':
					i = skipQuoted(i)
				case '\\':
					i += 2
				default:
					i++
				}
			}
			i++
		default:
			i++
		}
	}
}

// onScriptletLifecycle runs DOM scriptlets at document lifecycle points.
func (w *Window) onScriptletLifecycle(name string) {
	if w.scr == nil || w.doc == nil {
		return
	}
	switch name {
	case "DOMContentLoaded", "load":
		w.runScriptletDOMPass(name)
	}
}

// runScriptletDOMPass applies DOM scriptlets in a single bounded pass.
func (w *Window) runScriptletDOMPass(phase string) {
	st := w.scr
	if st == nil || w.doc == nil || st.domMutating || w.closed {
		return
	}
	st.domMutating = true
	defer func() { st.domMutating = false }()

	root := &w.doc.Node

	for _, r := range st.domRules {
		if r.done && !r.stay {
			continue
		}
		switch phase {
		case "mutation":
			if !r.stay && !r.asap {
				continue
			}
		case "DOMContentLoaded":
			if r.complete {
				continue
			}
		case "load":
			// eligible
		}
		nodes, err := root.QuerySelectorAll(r.selector)
		if err != nil {
			continue
		}
		if len(nodes) > maxDOMScriptletNodes {
			nodes = nodes[:maxDOMScriptletNodes]
		}
		for _, el := range nodes {
			switch r.kind {
			case domRemoveAttr:
				for _, tok := range r.tokens {
					if el.HasAttribute(tok) {
						el.RemoveAttribute(tok)
					}
				}
			case domRemoveClass:
				removeClasses(el, r.tokens)
			case domSetAttr:
				val := r.val
				if r.copyAttr != "" {
					v, ok := el.GetAttribute(r.copyAttr)
					if !ok {
						continue
					}
					val = v
				}
				if isExecutableAttrSink(el, r.attr, val) {
					if !r.skippedExec {
						r.skippedExec = true
						w.skipExecutableScriptlet(r.name)
					}
					continue
				}
				if cur, ok := el.GetAttribute(r.attr); !ok || cur != val {
					el.SetAttribute(r.attr, val)
				}
			}
		}
		if phase == "DOMContentLoaded" || phase == "load" {
			r.done = true
		}
	}

	if len(st.hrefRules) > 0 {
		for _, hr := range st.hrefRules {
			nodes, err := root.QuerySelectorAll(hr.selector)
			if err != nil {
				continue
			}
			if len(nodes) > maxDOMScriptletNodes {
				nodes = nodes[:maxDOMScriptletNodes]
			}
			for _, el := range nodes {
				hr.applyToElement(el)
			}
		}
	}

	if st.disableNewTab {
		nodes, err := root.QuerySelectorAll(`a[target="_blank"], area[target="_blank"]`)
		if err == nil {
			if len(nodes) > maxDOMScriptletNodes {
				nodes = nodes[:maxDOMScriptletNodes]
			}
			for _, el := range nodes {
				el.RemoveAttribute("target")
			}
		}
	}

	// node-text rules are not re-run here: the observer applies them to
	// every inserted node and text change exactly once (a replacement
	// whose result still matches must not grow the text on each pass)

	if st.preventRefresh {
		w.runPreventRefresh()
	}

	if len(st.clickRules) > 0 && (phase == "DOMContentLoaded" || phase == "load" || phase == "mutation") {
		w.runClickRules()
	}
}

func removeClasses(el *dom.Node, tokens []string) {
	cls, ok := el.GetAttribute("class")
	if !ok || cls == "" {
		return
	}
	fields := strings.Fields(cls)
	if len(fields) == 0 {
		return
	}
	out := make([]string, 0, len(fields))
	changed := false
	for _, f := range fields {
		drop := false
		for _, tok := range tokens {
			if f == tok {
				drop = true
				break
			}
		}
		if drop {
			changed = true
		} else {
			out = append(out, f)
		}
	}
	if !changed {
		return
	}
	if len(out) == 0 {
		el.RemoveAttribute("class")
	} else {
		el.SetAttribute("class", strings.Join(out, " "))
	}
}

// ---------------------------------------------------------------------------
// set-cookie / trusted-set-cookie / cookie-remover

func validCookiePart(s string) bool {
	if len(s) > 4096 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == ';' {
			return false
		}
	}
	return true
}

func (w *Window) applySetCookie(args []string, trusted bool) bool {
	if w.doc == nil {
		return true
	}
	name := strings.TrimSpace(argAt(args, 0))
	rawVal := argAt(args, 1)
	if name == "" {
		return true
	}
	ruleName := "set-cookie"
	if trusted {
		ruleName = "trusted-set-cookie"
	}
	if !isScriptletAllowedName(name) {
		w.skipDisallowedScriptlet(ruleName)
		return false
	}
	var offsetExp, path, domain string
	var named map[string]string
	if trusted {
		// trusted-set-cookie(name, value, offsetExpiresSec?, path?, domain?, ...kv)
		offsetExp = strings.TrimSpace(argAt(args, 2))
		path = strings.TrimSpace(argAt(args, 3))
		domain = strings.TrimSpace(argAt(args, 4))
		named = parseNamedArgs(args, 3)
		if n2 := parseNamedArgs(args, 4); n2 != nil {
			if named == nil {
				named = n2
			} else {
				for k, v := range n2 {
					named[k] = v
				}
			}
		}
	} else {
		// set-cookie(name, value, path?): only the root path or none,
		// and no domain attribute, outside trusted lists
		path = strings.TrimSpace(argAt(args, 2))
		if path != "/" && path != "none" {
			path = ""
		}
		named = parseNamedArgs(args, 2)
	}
	if named != nil && named["dontOverwrite"] == "1" {
		if hasCookieNamed(w.getCookie(w.doc), name) {
			return true
		}
	}
	if rawVal == "$remove$" {
		line := name + "=; expires=Thu, 01 Jan 1970 00:00:00 GMT"
		if path != "none" {
			if path == "" {
				path = "/"
			}
			if validCookiePart(path) {
				line += "; path=" + path
			}
		}
		if domain != "" && validCookiePart(domain) {
			line += "; domain=" + domain
		}
		w.setCookie(w.doc, line)
		return true
	}

	val := rawVal
	isEmptyContainer := false
	switch val {
	case "''", "emptyStr":
		val = ""
	case "emptyObj":
		val = "{}"
		isEmptyContainer = true
	case "emptyArr":
		val = "[]"
		isEmptyContainer = true
	}
	if trusted {
		now := w.host.Now()
		switch {
		case isScriptletTimestampToken(val):
			val = expandScriptletTimestampToken(val, now)
		case isEmptyContainer || isScriptletVocabWord(val):
			// allowed as-is
		default:
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	} else {
		if !(isEmptyContainer || isScriptletVocabWord(val)) {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	}
	if !validCookiePart(val) {
		w.skipDisallowedScriptlet(ruleName)
		return false
	}
	line := name + "=" + val
	if path != "none" {
		if path == "" {
			path = "/"
		}
		if validCookiePart(path) {
			line += "; path=" + path
		}
	}
	if domain != "" && validCookiePart(domain) {
		line += "; domain=" + domain
	}
	if trusted {
		if offsetExp == "" && named != nil {
			offsetExp = named["offsetExpiresSec"]
		}
		if d, ok := parseCookieExpiryOffset(offsetExp); ok {
			t := w.host.Now().Add(d).UTC()
			line += "; expires=" + t.Format(time.RFC1123)
		}
	}
	w.setCookie(w.doc, line)
	return true
}

func hasCookieNamed(cookieHeader, name string) bool {
	if cookieHeader == "" {
		return false
	}
	for _, pair := range strings.Split(cookieHeader, ";") {
		pair = strings.TrimSpace(pair)
		if eq := strings.IndexByte(pair, '='); eq > 0 {
			if strings.TrimSpace(pair[:eq]) == name {
				return true
			}
		}
	}
	return false
}

func parseCookieExpiryOffset(raw string) (time.Duration, bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return 0, false
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Duration(sec) * time.Second, true
	}
	for _, unit := range []struct {
		sfx string
		dur time.Duration
	}{
		{"year", 365 * 24 * time.Hour},
		{"years", 365 * 24 * time.Hour},
		{"month", 30 * 24 * time.Hour},
		{"months", 30 * 24 * time.Hour},
		{"day", 24 * time.Hour},
		{"days", 24 * time.Hour},
		{"hour", time.Hour},
		{"hours", time.Hour},
		{"min", time.Minute},
		{"sec", time.Second},
	} {
		if strings.HasSuffix(raw, unit.sfx) {
			num := strings.TrimSpace(raw[:len(raw)-len(unit.sfx)])
			if n, err := strconv.ParseInt(num, 10, 64); err == nil && n > 0 && n <= 1000 {
				return time.Duration(n) * unit.dur, true
			}
		}
	}
	return 0, false
}

func (w *Window) applyRemoveCookie(args []string) {
	if w.doc == nil {
		return
	}
	m := compilePattern(argAt(args, 0), true)
	cur := w.getCookie(w.doc)
	if cur == "" {
		return
	}
	for _, pair := range strings.Split(cur, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		name := pair
		if eq := strings.IndexByte(pair, '='); eq >= 0 {
			name = strings.TrimSpace(pair[:eq])
		}
		if name == "" || !validCookiePart(name) {
			continue
		}
		if m.Match(name) {
			w.setCookie(w.doc, name+"=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/")
		}
	}
}

// ---------------------------------------------------------------------------
// set-local-storage-item / set-session-storage-item

func (w *Window) applySetStorage(args []string, session, trusted bool) bool {
	key := argAt(args, 0)
	rawVal := argAt(args, 1)
	if key == "" {
		return true
	}

	ruleName := "set-local-storage-item"
	if session {
		ruleName = "set-session-storage-item"
	}
	if trusted {
		ruleName = "trusted-" + ruleName
	}

	if rawVal == "$remove$" {
		if o := w.effOrigin(); o.IsOpaque() && !o.IsFile() {
			return true
		}
		s := w.host.Storage(session)
		if s == nil {
			return true
		}
		// Support /regex/ key matching for $remove$ (bounded to existing keys).
		if re, isRegex, ok := compileRegexLiteral(key); isRegex {
			if !ok {
				return true
			}
			n := s.Len()
			if n > maxDOMScriptletNodes {
				n = maxDOMScriptletNodes
			}
			var toDel []string
			for i := 0; i < n; i++ {
				if k, ok := s.Key(i); ok && re.MatchString(k) {
					toDel = append(toDel, k)
				}
			}
			for _, k := range toDel {
				s.Remove(k)
			}
			return true
		}
		s.Remove(key)
		return true
	}

	// Storage item names (for both trusted and non-trusted rules) must be
	// allowed names: vocabulary word, single integer, or identifier-like.
	if !isScriptletAllowedName(key) {
		w.skipDisallowedScriptlet(ruleName)
		return false
	}

	val := rawVal
	isEmptyContainer := false
	switch val {
	case "emptyObj":
		val = "{}"
		isEmptyContainer = true
	case "emptyArr":
		val = "[]"
		isEmptyContainer = true
	case "''", "emptyStr":
		val = ""
	}
	if trusted {
		now := w.host.Now()
		switch {
		case isScriptletTimestampToken(val):
			val = expandScriptletTimestampToken(val, now)
		case isEmptyContainer || isScriptletVocabWord(val):
			// allowed as-is
		default:
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	} else {
		if !(isEmptyContainer || isScriptletVocabWord(val)) {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	}
	if o := w.effOrigin(); o.IsOpaque() && !o.IsFile() {
		return true
	}
	s := w.host.Storage(session)
	if s == nil {
		return true
	}
	_ = s.Set(key, val)
	return true
}
