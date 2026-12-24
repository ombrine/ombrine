package contentblock

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Procedural cosmetic filters (uBlock Origin's extended syntax), a
// bounded subset:
//
//	example.com##div.card:has-text(Sponsored)     text content contains
//	example.com##.ad:has-text(/promot(ed|ion)/i)   ... or a regex (Go RE2)
//	example.com##span.label:upward(3)              the 3rd ancestor
//	example.com##span.label:upward(.card)          the closest .card ancestor
//	example.com##div:has(> a:has-text(Shop))       relative, nested
//	example.com##div:not(:has-text(News))          procedural :not
//	example.com##div:matches-css(position: fixed)  computed style
//	example.com##div:min-text-length(400)
//	example.com##.overlay:remove()                 hidden (see below)
//	example.com##body:style(overflow: auto !important)
//	example.com#?#div:-abp-has(.ad)                ABP spelling
//
// Plain CSS continues after an operator (":upward(2) > .x"). Aliases:
// :-abp-has / :if (:has), :if-not (:not), :-abp-contains / :contains
// (:has-text), :nth-ancestor (:upward). :watch-attr() is accepted and
// does nothing (documents are evaluated again after every mutation).
// Not supported, so the rule is dropped: :xpath(), :matches-css-before /
// -after, :matches-path, :matches-attr, :matches-prop, :matches-media,
// :others, :shadow, :remove-attr, :remove-class, :-abp-properties.
//
// Restrictions, for cost and safety: procedural rules must name the
// domains they apply to (never generic); :style() only follows a plain
// CSS selector and its declarations cannot load anything (no url(),
// image functions, bindings) — they go into the document's user-origin
// hiding sheet like other cosmetic rules; :remove() hides the element
// (display: none from the browser, as the element zapper) instead of
// changing the DOM, which the page could observe. Regexes are Go RE2
// (linear time) and capped in length and program size. Evaluation runs
// in the engine against the DOM, charged to a per-pass budget of nodes
// visited and text read (ProcBudget): a hostile page or list makes a
// pass stop early, never hang.

// procMarker prefixes a procedural rule's text in the engine's selector
// table (it can never start a CSS selector).
const procMarker = "\x01"

// isProcedural reports a procedural rule's stored text.
func isProcedural(sel string) bool { return len(sel) > 0 && sel[0] == procMarker[0] }

const (
	maxProcDepth = 4    // nested :has / :not
	maxProcSteps = 24   // steps of one rule, all levels
	maxProcArg   = 1024 // :has-text / :matches-css argument (regexes are also bounded by maxRegexInsts)
	// maxProcNodes bounds the elements one step of a rule keeps
	maxProcNodes = 10000
	// maxProcText bounds the text read for one element
	maxProcText = 64 << 10
	// maxDocProcs bounds the procedural rules one document evaluates
	maxDocProcs = 256
	// maxProcRulesPerList / maxProcRulesTotal bound procedural rules
	// kept from hostile lists (matching scriptlet caps).
	maxProcRulesPerList = 8192
	maxProcRulesTotal   = 32768
	// maxProcRegexRules / maxProcRegexCost bound regexes inside
	// procedural rules.
	maxProcRegexRules = 2000
	maxProcRegexCost  = 300_000
)

// ProcBudget bounds one evaluation pass over a document (every rule of
// it): elements visited, bytes of text read and, with a Deadline, time
// (CSS matching inside a step, :nth-child or :has, costs more than one
// visit: the deadline bounds what visits do not see).
type ProcBudget struct {
	Visits   int
	Text     int
	Deadline time.Time // zero: none
	polls    int
}

// maxProcTime bounds one pass (NewProcBudget).
const maxProcTime = 50 * time.Millisecond

// NewProcBudget returns the budget of one pass.
func NewProcBudget() *ProcBudget {
	return &ProcBudget{Visits: 400_000, Text: 8 << 20, Deadline: time.Now().Add(maxProcTime)}
}

// Exhausted reports a spent budget (the pass stopped early).
func (b *ProcBudget) Exhausted() bool {
	if b.Visits <= 0 || b.Text <= 0 {
		return true
	}
	if !b.Deadline.IsZero() {
		if b.polls++; b.polls&63 == 0 && time.Now().After(b.Deadline) {
			b.Visits = 0
			return true
		}
	}
	return false
}

// ProcEnv is what evaluation needs from the engine.
type ProcEnv struct {
	// Style returns an element's computed style (:matches-css); nil, or
	// a nil result, never matches.
	Style  func(n *dom.Node) *css.ComputedStyle
	Budget *ProcBudget
	// mc is the pass's selector matching context: its sibling-index and
	// :has() caches serve every rule, its Interrupt stops matching once
	// the budget is spent
	mc *css.MatchContext
}

// match reports whether n matches sl, charged to the budget.
func (env *ProcEnv) match(sl css.SelectorList, n *dom.Node) bool {
	env.Budget.Visits--
	el := style.Element(n)
	if el == nil || env.Budget.Exhausted() {
		return false
	}
	if env.mc == nil {
		env.mc = &css.MatchContext{Interrupt: env.Budget.Exhausted}
	}
	return sl.MatchesContext(el, env.mc)
}

type procKind uint8

const (
	opFilter     procKind = iota // keep elements matching sel
	opRel                        // elements related by comb matching sel
	opHasText                    // text content contains text / matches re
	opMinText                    // text content at least n bytes
	opMatchesCSS                 // computed prop equals text / matches re
	opUpN                        // n-th ancestor
	opUpSel                      // closest ancestor matching sel
	opHas                        // sub selects something relative to the element
	opNot                        // sub selects nothing from the element itself
)

type procStep struct {
	kind procKind
	comb byte // opRel: ' ', '>', '+', '~'
	sel  css.SelectorList
	n    int
	text string
	re   *regexp.Regexp
	prop string
	sub  []procStep
}

type procAction uint8

const (
	actHide procAction = iota
	actStyle
)

// Procedural is a compiled procedural cosmetic rule. Immutable; safe
// for concurrent use.
type Procedural struct {
	text   string
	query  css.SelectorList // the elements the steps start from
	steps  []procStep
	action procAction
	plain  string // actStyle: the selector
	decls  string // actStyle: the declarations
	reCost int    // sum of compiled regex program sizes in steps
}

// Text returns the rule's selector as written.
func (p *Procedural) Text() string { return p.text }

// IsStyle reports a :style() rule (applied as a style sheet, not by
// Select).
func (p *Procedural) IsStyle() bool { return p.action == actStyle }

// styleRule is a :style() rule as style sheet text.
func (p *Procedural) styleRule() string { return p.plain + "{" + p.decls + "}\n" }

// rawOp is an operator found by splitOps, with the plain CSS after it.
type rawOp struct {
	name, arg, cont string
	start           int // byte offset of the ':' in the selector
}

// procNames are the operators of the extended syntax: supported ones
// map to their canonical name, others to "".
var procNames = map[string]string{
	"has-text": "has-text", "-abp-contains": "has-text", "contains": "has-text",
	"upward": "upward", "nth-ancestor": "upward",
	"matches-css": "matches-css", "min-text-length": "min-text-length",
	"-abp-has": "has", "if": "has", "if-not": "not",
	"remove": "remove", "style": "style", "watch-attr": "watch-attr",
	"xpath": "", "matches-css-before": "", "matches-css-after": "", "matches-path": "",
	"matches-attr": "", "matches-prop": "", "matches-media": "", "others": "", "shadow": "",
	"spath": "", "remove-attr": "", "remove-class": "", "-abp-properties": "", "properties": "",
}

// textArg reports operators whose argument is text (quotes in it are
// not CSS strings: ":has-text(Don't miss)").
func textArg(name string) bool {
	switch name {
	case "has-text", "-abp-contains", "contains", "min-text-length":
		return true
	}
	return false
}

// hasProcMarker reports whether s uses an extended-syntax operator.
func hasProcMarker(s string) bool {
	low := strings.ToLower(s)
	for i := strings.IndexByte(low, ':'); i >= 0; {
		j := i + 1
		for j < len(low) && (low[j] >= 'a' && low[j] <= 'z' || low[j] == '-') {
			j++
		}
		if j < len(low) && low[j] == '(' {
			if _, ok := procNames[low[i+1:j]]; ok {
				return true
			}
		}
		k := strings.IndexByte(low[i+1:], ':')
		if k < 0 {
			break
		}
		i += 1 + k
	}
	return false
}

// argEnd returns the index of the ')' closing the '(' at s[open]
// (quoteAware: CSS strings may contain parentheses), -1 if none.
func argEnd(s string, open int, quoteAware bool) int {
	depth := 0
	var quote byte
	for i := open; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"', '\'':
			if quoteAware {
				quote = c
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitOps splits a selector into its plain CSS prefix and the
// extended-syntax operators (each with the plain CSS following it).
// :has() and :not() are operators only when their argument uses the
// extended syntax (otherwise they stay CSS). ok is false for unknown or
// unsupported operators and unbalanced text.
func splitOps(s string) (prefix string, ops []rawOp, ok bool) {
	depth := 0
	var quote byte
	last := -1 // end of the previous operator
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			i++
			continue
		case '"', '\'':
			quote = c
			continue
		case '(', '[':
			depth++
			continue
		case ')', ']':
			depth--
			if depth < 0 {
				return "", nil, false
			}
			continue
		case ':':
		default:
			continue
		}
		if depth != 0 {
			continue
		}
		j := i + 1
		for j < len(s) && (s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] == '-') {
			j++
		}
		if j >= len(s) || s[j] != '(' {
			continue
		}
		name := strings.ToLower(s[i+1 : j])
		canon, proc := procNames[name]
		e := argEnd(s, j, !textArg(name))
		if e < 0 {
			return "", nil, false
		}
		arg := s[j+1 : e]
		if !proc && (name == "has" || name == "not") && hasProcMarker(arg) {
			canon, proc = name, true
		}
		if !proc {
			i = e // a CSS pseudo-class with its argument
			continue
		}
		if canon == "" {
			return "", nil, false // an operator we do not implement
		}
		if last < 0 {
			prefix = s[:i]
		} else {
			ops[len(ops)-1].cont = s[last:i]
		}
		ops = append(ops, rawOp{name: canon, arg: arg, start: i})
		last = e + 1
		i = e
	}
	if quote != 0 || depth != 0 {
		return "", nil, false
	}
	if last < 0 {
		return s, nil, true
	}
	ops[len(ops)-1].cont = s[last:]
	return prefix, ops, true
}

// parseProceduralRule parses a cosmetic rule's selector. It returns the
// plain CSS selector the rule amounts to (plain != "": an ordinary
// hiding rule) or the procedural rule.
func parseProceduralRule(sel string) (plain string, p *Procedural, ok bool) {
	sel = strings.TrimSpace(sel)
	if sel == "" || len(sel) > MaxSelectorLen || strings.ContainsAny(sel, "{}\n\r\f\x00") || strings.Contains(sel, "/*") {
		return "", nil, false
	}
	prefix, ops, ok := splitOps(sel)
	if !ok {
		return "", nil, false
	}
	// ABP spellings of plain CSS: ":-abp-has(.x)" is ":has(.x)"
	if len(ops) > 0 && allPlainHas(ops) {
		var b strings.Builder
		b.WriteString(prefix)
		for _, o := range ops {
			b.WriteString(":" + o.name + "(" + o.arg + ")" + o.cont)
		}
		if s := b.String(); validCosmeticSelector(s) {
			return s, nil, true
		}
		return "", nil, false
	}
	// ":remove()" at the end hides; with nothing else it is a plain rule
	if n := len(ops); n > 0 && ops[n-1].name == "remove" {
		if strings.TrimSpace(ops[n-1].arg) != "" || strings.TrimSpace(ops[n-1].cont) != "" {
			return "", nil, false
		}
		cut := ops[n-1].start
		ops = ops[:n-1]
		if len(ops) == 0 {
			if validCosmeticSelector(strings.TrimSpace(prefix)) {
				return strings.TrimSpace(prefix), nil, true
			}
			return "", nil, false
		}
		sel = strings.TrimSpace(sel[:cut]) // an offset in sel itself (not in a lowercased copy)
	}
	if len(ops) == 0 {
		if validCosmeticSelector(sel) {
			return sel, nil, true
		}
		return "", nil, false
	}
	p, ok = ParseProcedural(sel)
	if !ok {
		return "", nil, false
	}
	return "", p, true
}

// allPlainHas reports operators that are only ABP/uBO spellings of CSS
// :has() / :not() with plain arguments.
func allPlainHas(ops []rawOp) bool {
	for _, o := range ops {
		if (o.name != "has" && o.name != "not") || hasProcMarker(o.arg) {
			return false
		}
	}
	return true
}

// ParseProcedural compiles a procedural rule's selector (as written
// after "##"). ok is false if it is not a supported procedural rule.
func ParseProcedural(text string) (*Procedural, bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > MaxSelectorLen || strings.ContainsAny(text, "{}\n\r\f\x00") || strings.Contains(text, "/*") {
		return nil, false
	}
	prefix, ops, ok := splitOps(text)
	if !ok || len(ops) == 0 {
		return nil, false
	}
	prefix = strings.TrimSpace(prefix)
	p := &Procedural{text: text}
	// :style(): only after a plain selector
	if ops[len(ops)-1].name == "style" {
		o := ops[len(ops)-1]
		if len(ops) != 1 || strings.TrimSpace(o.cont) != "" || !validCosmeticSelector(prefix) {
			return nil, false
		}
		d, ok := validStyleDecls(o.arg)
		if !ok {
			return nil, false
		}
		p.action, p.plain, p.decls = actStyle, prefix, d
		return p, true
	}
	if n := len(prefix); n > 0 && strings.ContainsRune(">+~", rune(prefix[n-1])) {
		prefix += " *" // ".box > :has-text(x)": any element in that place
	}
	if prefix == "" || !validPlainPart(prefix) {
		return nil, false // a procedural rule starts from plain CSS
	}
	q, err := css.ParseSelector(prefix)
	if err != nil {
		return nil, false
	}
	p.query = q
	budget := maxProcSteps
	reCost := 0
	steps, ok := compileOps(ops, 0, &budget, &reCost)
	if !ok {
		return nil, false
	}
	p.steps = steps
	p.reCost = reCost
	return p, true
}

// validPlainPart checks a plain CSS part of a procedural selector.
func validPlainPart(s string) bool {
	return len(s) <= MaxSelectorLen && balanced(s) && !strings.HasSuffix(s, "\\") && !hasProcMarker(s)
}

// compileOps compiles operators and the CSS after each.
func compileOps(ops []rawOp, depth int, budget, reCost *int) ([]procStep, bool) {
	var steps []procStep
	for _, o := range ops {
		if *budget--; *budget < 0 {
			return nil, false
		}
		st, ok := compileOp(o, depth, budget, reCost)
		if !ok {
			return nil, false
		}
		if st != nil {
			steps = append(steps, *st)
		}
		chain, ok := parseChain(o.cont, false)
		if !ok {
			return nil, false
		}
		*budget -= len(chain)
		steps = append(steps, chain...)
	}
	return steps, *budget >= 0
}

func compileOp(o rawOp, depth int, budget, reCost *int) (*procStep, bool) {
	arg := strings.TrimSpace(o.arg)
	switch o.name {
	case "has-text":
		st := &procStep{kind: opHasText}
		c, ok := textMatcher(arg, &st.text, &st.re)
		if !ok {
			return nil, false
		}
		*reCost += c
		return st, true
	case "min-text-length":
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > maxProcText {
			return nil, false
		}
		return &procStep{kind: opMinText, n: n}, true
	case "matches-css":
		prop, val, ok := strings.Cut(arg, ":")
		prop = strings.ToLower(strings.TrimSpace(prop))
		val = strings.TrimSpace(val)
		if !ok || prop == "" || val == "" || !css.IsKnownProperty(prop) {
			return nil, false
		}
		st := &procStep{kind: opMatchesCSS, prop: prop}
		c, ok := textMatcher(val, &st.text, &st.re)
		if !ok {
			return nil, false
		}
		*reCost += c
		return st, true
	case "upward":
		if n, err := strconv.Atoi(arg); err == nil {
			if n < 1 || n > 256 {
				return nil, false
			}
			return &procStep{kind: opUpN, n: n}, true
		}
		if arg == "" || !validPlainPart(arg) {
			return nil, false
		}
		sl, err := css.ParseSelector(arg)
		if err != nil {
			return nil, false
		}
		return &procStep{kind: opUpSel, sel: sl}, true
	case "has", "not":
		if depth+1 >= maxProcDepth || arg == "" {
			return nil, false
		}
		prefix, ops, ok := splitOps(arg)
		if !ok {
			return nil, false
		}
		var sub []procStep
		prefix = strings.TrimSpace(prefix)
		if o.name == "has" {
			// relative: "> .x", "+ .x", ".x" (descendants); empty: any
			// descendant the operators keep
			if prefix == "" {
				prefix = "*"
			}
			chain, ok := parseChain(prefix, true)
			if !ok || len(chain) == 0 {
				return nil, false
			}
			if *budget -= len(chain); *budget < 0 {
				return nil, false // the :has() argument's steps count too
			}
			sub = chain
		} else if prefix != "" {
			// :not: the element itself
			if !validPlainPart(prefix) {
				return nil, false
			}
			sl, err := css.ParseSelector(prefix)
			if err != nil {
				return nil, false
			}
			sub = []procStep{{kind: opFilter, sel: sl}}
		}
		more, ok := compileOps(ops, depth+1, budget, reCost)
		if !ok {
			return nil, false
		}
		sub = append(sub, more...)
		if len(sub) == 0 {
			return nil, false
		}
		kind := opHas
		if o.name == "not" {
			kind = opNot
		}
		return &procStep{kind: kind, sub: sub}, true
	case "watch-attr":
		return nil, true // evaluated again after every mutation anyway
	}
	return nil, false // remove/style anywhere but at the end
}

// textMatcher parses a literal or a /regex/flags argument and returns
// its regex program size (0 for literals).
func textMatcher(arg string, text *string, re **regexp.Regexp) (int, bool) {
	if arg == "" || len(arg) > maxProcArg {
		return 0, false
	}
	if len(arg) >= 2 && arg[0] == '/' {
		i := strings.LastIndexByte(arg, '/')
		if i > 0 {
			body, flags := arg[1:i], arg[i+1:]
			expr := body
			switch flags {
			case "":
			case "i":
				expr = "(?i)" + body
			case "s", "is", "si", "m", "im", "mi":
				expr = "(?" + flags + ")" + body
			default:
				return 0, false
			}
			if body == "" {
				return 0, false
			}
			c := regexCost(expr)
			if c <= 0 || c > maxRegexInsts {
				return 0, false
			}
			r, err := regexp.Compile(expr)
			if err != nil {
				return 0, false // JS-only syntax (lookaround, backrefs)
			}
			*re = r
			return c, true
		}
	}
	// a quoted literal: the quotes go
	if len(arg) >= 2 && (arg[0] == '"' || arg[0] == '\'') && arg[len(arg)-1] == arg[0] {
		arg = arg[1 : len(arg)-1]
	}
	*text = arg
	return 0, arg != ""
}

// parseChain parses plain CSS in a procedural selector into steps: the
// compound selectors separated by combinators. relative: the text is a
// :has() argument (a leading compound relates to the element as a
// descendant); otherwise a leading compound filters the elements.
func parseChain(s string, relative bool) ([]procStep, bool) {
	if strings.TrimSpace(s) == "" {
		return nil, true
	}
	if !validPlainPart(s) || hasTopLevelComma(s) {
		return nil, false
	}
	var steps []procStep
	comb := byte(0) // 0: no combinator yet
	if relative {
		comb = ' '
	}
	flush := func(comp string) bool {
		sl, err := css.ParseSelector(comp)
		if err != nil {
			return false
		}
		if comb == 0 {
			steps = append(steps, procStep{kind: opFilter, sel: sl})
		} else {
			steps = append(steps, procStep{kind: opRel, comb: comb, sel: sl})
		}
		comb = 0
		return len(steps) <= maxProcSteps
	}
	depth := 0
	var quote byte
	start := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		if depth == 0 && (c == ' ' || c == '\t' || c == '>' || c == '+' || c == '~') {
			if start >= 0 {
				if !flush(s[start:i]) {
					return nil, false
				}
				start = -1
			}
			if c == ' ' || c == '\t' {
				if comb == 0 {
					comb = ' ' // descendants (also after leading whitespace)
				}
			} else {
				if comb != 0 && comb != ' ' {
					return nil, false // "> >"
				}
				comb = c
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"', '\'':
			quote = c
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		if !flush(s[start:]) {
			return nil, false
		}
	} else if comb != 0 && comb != ' ' {
		return nil, false // a trailing combinator
	}
	return steps, true
}

// styleForbidden are what :style() declarations may not contain: no
// loads, no bindings, nothing but plain values.
var styleForbidden = []string{"url(", "image(", "image-set(", "cross-fade(", "element(", "expression(",
	"-moz-binding", "behavior", "javascript:", "@", "\\", "<", "src(", "attr("}

// validStyleDecls checks :style() declarations: every one a known
// property with a value our parser accepts, nothing that loads.
func validStyleDecls(d string) (string, bool) {
	d = strings.TrimSpace(d)
	if d == "" || len(d) > 512 || strings.ContainsAny(d, "\\{}\n\r\f\x00") || !balanced(d) {
		return "", false // escapes could spell url( past the checks below
	}
	low := strings.ToLower(d)
	for _, f := range styleForbidden {
		if strings.Contains(low, f) {
			return "", false
		}
	}
	n := 0
	for _, part := range strings.Split(d, ";") {
		if strings.TrimSpace(part) != "" {
			n++
		}
	}
	decls := css.ParseDeclarations(d)
	if n == 0 || len(decls) != n {
		return "", false
	}
	for _, x := range decls {
		if !css.IsKnownProperty(x.Name) {
			return "", false
		}
	}
	return d, true
}

// ---------------------------------------------------------------------------
// Evaluation

// Select returns the elements of the document rooted at root that the
// rule hides (never the root element or body), charged to env.Budget.
func (p *Procedural) Select(root *dom.Node, env *ProcEnv) []*dom.Node {
	if p == nil || p.action != actHide || root == nil || env == nil || env.Budget == nil {
		return nil
	}
	b := env.Budget
	var nodes []*dom.Node
	root.Walk(func(n *dom.Node) bool {
		if b.Visits--; b.Visits < 0 || len(nodes) >= maxProcNodes {
			return false
		}
		if n.Type == dom.ElementNode && env.match(p.query, n) {
			nodes = append(nodes, n)
		}
		return true
	})
	nodes = applySteps(nodes, p.steps, env)
	out := nodes[:0]
	var html, body *dom.Node
	if d := root.OwnerDocument; d != nil {
		html, body = d.DocumentElement(), d.Body()
	}
	for _, n := range nodes {
		if n != html && n != body && n != root {
			out = append(out, n)
		}
	}
	return out
}

func applySteps(nodes []*dom.Node, steps []procStep, env *ProcEnv) []*dom.Node {
	for i := range steps {
		if len(nodes) == 0 || env.Budget.Exhausted() {
			return nil
		}
		nodes = applyStep(nodes, &steps[i], env)
	}
	return nodes
}

func applyStep(nodes []*dom.Node, st *procStep, env *ProcEnv) []*dom.Node {
	b := env.Budget
	var out []*dom.Node
	var seen map[*dom.Node]bool
	add := func(n *dom.Node) {
		if len(out) >= maxProcNodes {
			return
		}
		if seen == nil {
			seen = map[*dom.Node]bool{}
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range nodes {
		if b.Exhausted() || len(out) >= maxProcNodes {
			break
		}
		switch st.kind {
		case opFilter:
			if env.match(st.sel, n) {
				out = append(out, n)
			}
		case opRel:
			relate(n, st, env, add)
		case opHasText:
			b.Visits--
			t := boundedText(n, b)
			if st.re != nil && st.re.MatchString(t) || st.re == nil && strings.Contains(t, st.text) {
				out = append(out, n)
			}
		case opMinText:
			b.Visits--
			if len(boundedText(n, b)) >= st.n {
				out = append(out, n)
			}
		case opMatchesCSS:
			b.Visits -= 8
			if env.Style == nil {
				continue
			}
			cs := env.Style(n)
			if cs == nil {
				continue
			}
			v := strings.TrimSpace(cs.GetPropertyValue(st.prop))
			if st.re != nil && st.re.MatchString(v) || st.re == nil && v == st.text {
				out = append(out, n)
			}
		case opUpN:
			a := n
			for k := 0; k < st.n && a != nil; k++ {
				b.Visits--
				a = a.Parent
				if a != nil && a.Type != dom.ElementNode {
					a = nil
				}
			}
			if a != nil {
				add(a)
			}
		case opUpSel:
			for a := n.Parent; a != nil && a.Type == dom.ElementNode; a = a.Parent {
				if b.Visits--; b.Visits < 0 {
					break
				}
				if env.match(st.sel, a) {
					add(a)
					break
				}
			}
		case opHas:
			b.Visits--
			if len(applySteps([]*dom.Node{n}, st.sub, env)) > 0 {
				out = append(out, n)
			}
		case opNot:
			b.Visits--
			if !b.Exhausted() && len(applySteps([]*dom.Node{n}, st.sub, env)) == 0 && !b.Exhausted() {
				out = append(out, n)
			}
		}
	}
	return out
}

// relate adds the elements related to n by st.comb that match st.sel.
func relate(n *dom.Node, st *procStep, env *ProcEnv, add func(*dom.Node)) {
	b := env.Budget
	switch st.comb {
	case ' ':
		n.Descendants(func(x *dom.Node) bool {
			if b.Visits--; b.Visits < 0 {
				return false
			}
			if x.Type == dom.ElementNode && env.match(st.sel, x) {
				add(x)
			}
			return true
		})
	case '>':
		for x := n.FirstChild; x != nil; x = x.NextSibling {
			if b.Visits--; b.Visits < 0 {
				return
			}
			if x.Type == dom.ElementNode && env.match(st.sel, x) {
				add(x)
			}
		}
	case '+', '~':
		for x := n.NextSibling; x != nil; x = x.NextSibling {
			if b.Visits--; b.Visits < 0 {
				return
			}
			if x.Type != dom.ElementNode {
				continue
			}
			if env.match(st.sel, x) {
				add(x)
			}
			if st.comb == '+' {
				return
			}
		}
	}
}

// boundedText is n's text content (textContent), at most maxProcText
// bytes, charged to b.
func boundedText(n *dom.Node, b *ProcBudget) string {
	if n.FirstChild != nil && n.FirstChild == n.LastChild && n.FirstChild.IsText() {
		d := n.FirstChild.Data
		if len(d) > maxProcText {
			d = d[:maxProcText]
		}
		b.Visits--
		b.Text -= len(d)
		return d
	}
	var sb strings.Builder
	n.Descendants(func(x *dom.Node) bool {
		if b.Visits--; b.Visits < 0 || sb.Len() >= maxProcText {
			return false
		}
		if x.IsText() {
			d := x.Data
			if r := maxProcText - sb.Len(); len(d) > r {
				d = d[:r]
			}
			b.Text -= len(d)
			sb.WriteString(d)
		}
		return true
	})
	return sb.String()
}

// procedural returns the compiled rule of a stored procedural selector
// (cached per engine).
func (e *Engine) procedural(stored string) *Procedural {
	if v, ok := e.cos.procs.Load(stored); ok {
		return v.(*Procedural)
	}
	p, ok := ParseProcedural(stored[len(procMarker):])
	if !ok {
		return nil
	}
	v, _ := e.cos.procs.LoadOrStore(stored, p)
	return v.(*Procedural)
}

// addProcedural adds a stored procedural rule applying to the document.
func (c *Cosmetic) addProcedural(stored string) {
	if len(c.procs)+len(c.styles) >= maxDocProcs {
		return
	}
	p := c.e.procedural(stored)
	switch {
	case p == nil:
	case p.action == actStyle:
		c.styles = append(c.styles, p)
	default:
		c.procs = append(c.procs, p)
	}
}

// Procedurals returns the procedural rules the engine evaluates against
// the document (Procedural.Select), nil if none.
func (c *Cosmetic) Procedurals() []*Procedural {
	if c == nil {
		return nil
	}
	return c.procs
}
