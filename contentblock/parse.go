package contentblock

import (
	"regexp/syntax"
	"sort"
	"strconv"
	"strings"
)

// Limits on filter list input.
const (
	MaxLineLen     = 4096     // longer lines are skipped
	MaxPatternLen  = 1024     // network patterns (after anchors) and regexes
	MaxSelectorLen = 1024     // cosmetic selectors
	MaxDomains     = 256      // entries of one domain= option or cosmetic domain list
	MaxRules       = 600_000  // network plus cosmetic rules of one engine
	MaxListBytes   = 16 << 20 // one filter list
	maxIfDepth     = 16       // nested !#if
)

// Network rule flags.
const (
	fException uint16 = 1 << iota
	fImportant
	fMatchCase
	fHostAnchor  // `||`: the pattern starts at a host label
	fLeftAnchor  // `|`: the pattern starts at the URL start
	fRightAnchor // trailing `|`: the pattern ends at the URL end
	fRegex
	fThirdParty
	fFirstParty
	fElemHide     // exception: no cosmetic filtering on the page
	fGenericHide  // exception: no generic cosmetic filtering on the page
	fSpecificHide // exception: no domain-specific cosmetic filtering
	fHostOnly     // pattern is a bare host name (`||host^`), indexed by host
	fRedirect     // $redirect-rule: names a resource for requests other rules block
	fRemoveParam  // $removeparam: strips query parameters
)

// pageFlags are the exception options that apply to the page URL rather
// than to requests.
const pageFlags = fElemHide | fGenericHide | fSpecificHide

// netRule is a parsed network filter.
type netRule struct {
	pattern          string // lower-case unless fMatchCase; anchors removed
	flags            uint16
	types            ReqType
	include, exclude []string // domain= hosts
	badfilter        bool
	// redirect is the resource of a $redirect / $redirect-rule rule (""
	// for an exception that cancels every redirect); redirectBlock marks
	// $redirect=, which also blocks (expandRule splits it).
	redirect      string
	redirectBlock bool
	prio          int    // $redirect=name:prio
	param         string // $removeparam value ("": every parameter)
	domText       string // the domain= option as written (rule text)
	splitPage     bool   // page-flag exception with type options (expandRule)
	reCost        int    // fRegex: compiled program size
	list          int    // index of the list in Builder.listNames
}

// cosRule is a parsed cosmetic filter.
type cosRule struct {
	selector         string
	exception        bool
	include, exclude []string
	reCost           int // procedural rules: total regex program size
}

// lineKind is what parseLine found.
type lineKind int

const (
	lineSkip lineKind = iota // comment, empty or unsupported
	lineNet
	lineCos
	lineScriptlet
)

// parseLine parses one trimmed filter line.
func parseLine(line string) (lineKind, netRule, cosRule) {
	k, nr, cr, _ := parseLineFull(line)
	return k, nr, cr
}

// parseLineFull parses one trimmed filter line, including scriptlets.
func parseLineFull(line string) (lineKind, netRule, cosRule, scriptletRule) {
	if line == "" || len(line) > MaxScriptletRuleLen {
		return lineSkip, netRule{}, cosRule{}, scriptletRule{}
	}
	switch line[0] {
	case '!', '[':
		return lineSkip, netRule{}, cosRule{}, scriptletRule{}
	case '#':
		// "# comment" (hosts files, uBO), but "##sel" / "#@#sel" are
		// generic cosmetic or scriptlet rules
		if !strings.HasPrefix(line, "##") && !strings.HasPrefix(line, "#@#") && !strings.HasPrefix(line, "#?#") &&
			!strings.HasPrefix(line, "#$#") && !strings.HasPrefix(line, "#%#") && !strings.HasPrefix(line, "#@") {
			return lineSkip, netRule{}, cosRule{}, scriptletRule{}
		}
	}
	if k, c, sr, ok := parseCosmetic(line); ok {
		return k, netRule{}, c, sr
	}
	if len(line) > MaxLineLen {
		return lineSkip, netRule{}, cosRule{}, scriptletRule{}
	}
	if r, ok := parseHostsLine(line); ok {
		if r.pattern == "" {
			return lineSkip, netRule{}, cosRule{}, scriptletRule{} // localhost and friends
		}
		return lineNet, r, cosRule{}, scriptletRule{}
	}
	if strings.Contains(line, "$$") || strings.Contains(line, "$@$") {
		return lineSkip, netRule{}, cosRule{}, scriptletRule{} // AdGuard HTML filtering
	}
	r, ok := parseNetwork(line)
	if !ok {
		return lineSkip, netRule{}, cosRule{}, scriptletRule{}
	}
	return lineNet, r, cosRule{}, scriptletRule{}
}

// parseHostsLine accepts hosts-file lines ("0.0.0.0 ads.example") as
// `||ads.example^`.
func parseHostsLine(line string) (netRule, bool) {
	var rest string
	switch {
	case strings.HasPrefix(line, "0.0.0.0 "), strings.HasPrefix(line, "0.0.0.0\t"):
		rest = line[8:]
	case strings.HasPrefix(line, "127.0.0.1 "), strings.HasPrefix(line, "127.0.0.1\t"):
		rest = line[10:]
	default:
		return netRule{}, false
	}
	rest = strings.TrimSpace(rest)
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = strings.TrimSpace(rest[:i])
	}
	h := strings.ToLower(rest)
	if !validHostname(h) || !strings.Contains(h, ".") || h == "localhost.localdomain" || strings.Trim(h, "0123456789.") == "" {
		return netRule{}, true // a hosts line, but not one to block
	}
	return netRule{pattern: h, flags: fHostAnchor | fHostOnly, types: networkTypes}, true
}

// ---------------------------------------------------------------------------
// Cosmetic rules

// parseCosmetic recognizes cosmetic and scriptlet syntax. ok reports a
// cosmetic or scriptlet line (possibly unsupported: kind lineSkip).
func parseCosmetic(line string) (lineKind, cosRule, scriptletRule, bool) {
	i := strings.IndexByte(line, '#')
	for i >= 0 {
		rest := line[i:]
		var sep string
		switch {
		case strings.HasPrefix(rest, "##"):
			sep = "##"
		case strings.HasPrefix(rest, "#@#"):
			sep = "#@#"
		case strings.HasPrefix(rest, "#?#"):
			sep = "#?#" // ABP/AdGuard extended CSS (procedural.go)
		case strings.HasPrefix(rest, "#@?#"):
			sep = "#@?#"
		case strings.HasPrefix(rest, "#$#"), strings.HasPrefix(rest, "#@$#"), strings.HasPrefix(rest, "#%#"),
			strings.HasPrefix(rest, "#@%#"), strings.HasPrefix(rest, "#$?#"), strings.HasPrefix(rest, "#@$?#"):
			if cosmeticDomainsOK(line[:i]) {
				return lineSkip, cosRule{}, scriptletRule{}, true // snippet, CSS injection, script
			}
		}
		if sep != "" && cosmeticDomainsAncestor(line[:i]) {
			// uBO ancestor-domain syntax ("example.com>>##..."):
			// unsupported, skip rather than falling through to network parsing
			return lineSkip, cosRule{}, scriptletRule{}, true
		}
		if sep != "" && cosmeticDomainsOK(line[:i]) {
			sel := strings.TrimSpace(rest[len(sep):])
			c := cosRule{exception: sep == "#@#" || sep == "#@?#"}
			if !parseDomainList(cosmeticDomains(line[:i]), ',', &c.include, &c.exclude) {
				return lineSkip, cosRule{}, scriptletRule{}, true
			}
			if sel != "" && sel[0] == '+' {
				if (sep == "##" || sep == "#@#") && strings.HasPrefix(sel, "+js(") {
					if sr, ok := parseScriptlet(sep == "#@#", c.include, c.exclude, sel); ok {
						return lineScriptlet, cosRule{}, sr, true
					}
				}
				return lineSkip, cosRule{}, scriptletRule{}, true
			}
			if len(line) > MaxLineLen || sel == "" || sel[0] == '^' {
				return lineSkip, cosRule{}, scriptletRule{}, true // overlong cosmetic line or ##^ HTML filter
			}
			if !hasProcMarker(sel) && validCosmeticSelector(sel) {
				c.selector = sel
				return lineCos, c, scriptletRule{}, true
			}
			plain, p, ok := parseProceduralRule(sel)
			switch {
			case !ok:
				return lineSkip, cosRule{}, scriptletRule{}, true
			case plain != "":
				c.selector = plain
			case len(c.include) == 0:
				return lineSkip, cosRule{}, scriptletRule{}, true // procedural rules must name their sites
			default:
				c.selector = procMarker + p.Text()
				c.reCost = p.reCost
			}
			return lineCos, c, scriptletRule{}, true
		}
		j := strings.IndexByte(line[i+1:], '#')
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return lineSkip, cosRule{}, scriptletRule{}, false
}

// cosmeticDomainsAncestor reports an ancestor-scoped cosmetic domain
// prefix ("example.com>>", unsupported by this engine).
func cosmeticDomainsAncestor(s string) bool {
	if !strings.Contains(s, ">>") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_' || c == ',' || c == '~' || c == '*' || c == '>' || c >= 0x80:
		default:
			return false
		}
	}
	return true
}

// cosmeticDomains drops "*" entries from a cosmetic rule's domain list
// ("*,~example.com##.ad" is a generic rule with an exclusion).
func cosmeticDomains(s string) string {
	if !strings.Contains(s, "*") {
		return s
	}
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		if strings.TrimSpace(p) != "*" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ",")
}

// cosmeticDomainsOK reports whether s can be the domain part of a
// cosmetic rule (otherwise the '#' belongs to a network pattern).
func cosmeticDomainsOK(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_' || c == ',' || c == '~' || c == '*' || c >= 0x80:
		default:
			return false
		}
	}
	return true
}

// proceduralMarkers are uBO/ABP/AdGuard extended selector operators: a
// rule using one is not plain CSS and is skipped.
var proceduralMarkers = []string{
	":has-text(", ":-abp-", ":xpath(", ":matches-css", ":upward(", ":remove(", ":style(", ":min-text-length(",
	":watch-attr(", ":others(", ":matches-path(", ":matches-attr(", ":matches-prop(", ":contains(", ":if(",
	":if-not(", ":nth-ancestor(", ":remove-attr(", ":remove-class(", ":matches-media(", ":shadow", ":spath(",
	":-ext-", ":properties(",
}

// validCosmeticSelector accepts plain CSS selectors that are safe to
// splice into a style sheet ("<sel> { display: none !important }"): no
// braces, comments, at-rules, unbalanced brackets or quotes, no
// procedural operators, and our CSS parser must accept them.
func validCosmeticSelector(sel string) bool {
	if sel == "" || len(sel) > MaxSelectorLen {
		return false
	}
	switch sel[0] {
	case '+', '^', '@': // +js(...) scriptlets, ^ HTML filters
		return false
	}
	if strings.ContainsAny(sel, "{};\n\r\f\x00") || strings.Contains(sel, "/*") || strings.HasSuffix(sel, "\\") {
		return false
	}
	low := strings.ToLower(sel)
	for _, m := range proceduralMarkers {
		if strings.Contains(low, m) {
			return false
		}
	}
	if !balanced(sel) {
		return false
	}
	return selectorParses(sel)
}

// balanced checks (), [] and quote nesting without recursion.
func balanced(s string) bool {
	var stack [64]byte
	n := 0
	var quote byte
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
		case '"', '\'':
			quote = c
		case '(', '[':
			if n == len(stack) {
				return false
			}
			stack[n] = c
			n++
		case ')', ']':
			want := byte('(')
			if c == ']' {
				want = '['
			}
			if n == 0 || stack[n-1] != want {
				return false
			}
			n--
		}
	}
	return quote == 0 && n == 0
}

// ---------------------------------------------------------------------------
// Network rules

// parseNetwork parses a network filter line.
func parseNetwork(line string) (netRule, bool) {
	var r netRule
	if strings.HasPrefix(line, "@@") {
		r.flags |= fException
		line = line[2:]
	}
	pattern, opts := splitOptions(line)
	if strings.ContainsAny(pattern, " \t") && !(len(pattern) > 2 && pattern[0] == '/' && pattern[len(pattern)-1] == '/') {
		return netRule{}, false // prose (an error page), not a filter: uBO drops these too
	}
	r.types = 0
	if opts != "" || strings.HasSuffix(line, "$") {
		if !parseOptions(opts, &r) {
			return netRule{}, false
		}
	}
	if r.types == 0 {
		r.types = networkTypes
	}
	if r.flags&pageFlags != 0 && r.flags&fException == 0 {
		return netRule{}, false // $elemhide etc. only make sense on exceptions
	}
	if !normalizePattern(pattern, &r) {
		return netRule{}, false
	}
	return r, true
}

// splitOptions splits "pattern$options". A regex rule's options come
// after the last "/$".
func splitOptions(line string) (pattern, opts string) {
	if len(line) > 2 && line[0] == '/' {
		// a /regex/: its closing slash (escapes and [classes] skipped),
		// then the end of the line or "$options" (whose values may end
		// in '/' themselves: $removeparam=/^utm_/, $replace=/a/b/)
		if c := regexClose(line); c > 0 {
			switch {
			case c == len(line)-1:
				return line, ""
			case line[c+1] == '$':
				return line[:c+1], line[c+2:]
			}
		}
	}
	i := strings.LastIndexByte(line, '$')
	if i < 0 {
		return line, ""
	}
	return line[:i], line[i+1:]
}

// regexClose returns the index of the slash closing the regex that
// starts line ("/..."), -1 if none.
func regexClose(line string) int {
	inClass := false
	for i := 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				if i == 1 {
					return -1 // "//": not a regex
				}
				return i
			}
		}
	}
	return -1
}

// parseOptions parses the comma-separated options into r. false means
// the rule must be ignored.
func parseOptions(opts string, r *netRule) bool {
	var pos, neg ReqType
	sawIgnoredType := false
	for _, o := range strings.Split(opts, ",") {
		o = strings.TrimSpace(o)
		if o == "" {
			return false
		}
		name, value, hasValue := strings.Cut(o, "=")
		name = strings.ToLower(name)
		negated := strings.HasPrefix(name, "~")
		if negated {
			name = name[1:]
		}
		if t, ok := typeOptions[name]; ok && !hasValue {
			if negated {
				neg |= t
			} else {
				pos |= t
			}
			continue
		}
		if ignoredTypeOptions[name] && !hasValue {
			if !negated {
				sawIgnoredType = true
			}
			continue
		}
		switch name {
		case "third-party", "3p":
			if negated {
				r.flags |= fFirstParty
			} else {
				r.flags |= fThirdParty
			}
		case "first-party", "1p":
			if negated {
				r.flags |= fThirdParty
			} else {
				r.flags |= fFirstParty
			}
		case "match-case":
			if negated {
				return false
			}
			r.flags |= fMatchCase
		case "important":
			if negated {
				return false
			}
			r.flags |= fImportant
		case "badfilter":
			if negated {
				return false
			}
			r.badfilter = true
		case "domain", "from":
			if !hasValue || negated || !parseDomainList(value, '|', &r.include, &r.exclude) ||
				len(r.include)+len(r.exclude) == 0 || r.domText != "" {
				return false
			}
			r.domText = strings.ToLower(value)
		case "elemhide", "ehide", "generichide", "ghide", "specifichide", "shide":
			if negated {
				return false // "$~elemhide" means nothing: never the option itself
			}
			switch name[0] {
			case 'e':
				r.flags |= fElemHide
			case 'g':
				r.flags |= fGenericHide
			default:
				r.flags |= fSpecificHide
			}
		case "redirect", "redirect-rule":
			if negated || !parseRedirect(value, hasValue, name == "redirect", r) {
				return false
			}
		case "empty": // ABP: an empty response
			if negated || hasValue {
				return false
			}
			r.flags |= fRedirect
			r.redirect, r.redirectBlock = "noop.txt", true
		case "removeparam", "queryprune":
			if negated || !parseRemoveParam(value, hasValue, r) {
				return false
			}
		default:
			// csp=, header=, permissions=, method=, to=, denyallow=, strict1p,
			// genericblock, replace=, urltransform=, ... are not
			// implemented: the whole rule is ignored
			return false
		}
		if hasValue && !valueOption[name] {
			return false
		}
	}
	if r.flags&fThirdParty != 0 && r.flags&fFirstParty != 0 {
		return false
	}
	if r.flags&fRedirect != 0 && r.flags&fRemoveParam != 0 || r.flags&(fRedirect|fRemoveParam) != 0 && r.flags&pageFlags != 0 {
		return false
	}
	if r.flags&fRemoveParam != 0 && pos == 0 && neg == 0 {
		// a named parameter: navigations and subresources alike; every
		// parameter ("$removeparam" alone) only for the request types
		// the rule names, never documents unless it says $doc (uBO)
		r.types = networkTypes | TypeDocument
		return !sawIgnoredType && (r.param != "" || r.flags&fException != 0)
	}
	if r.flags&fRemoveParam != 0 && pos == 0 && r.param == "" && r.flags&fException == 0 {
		return false // "$removeparam,~script": no type named
	}
	switch {
	case pos != 0:
		r.types = pos &^ neg
		if r.types == 0 {
			return false
		}
	case neg != 0:
		r.types = networkTypes &^ neg
		if r.types == 0 {
			return false
		}
	case sawIgnoredType:
		return false // only popup/inline-script/...: nothing we can block
	}
	if r.flags&pageFlags != 0 && pos == 0 && neg == 0 {
		// $elemhide/$generichide/$specifichide alone: no request exception
		r.types = TypeDocument
		r.flags |= fPageOnly
	} else if r.flags&pageFlags != 0 {
		// with type options too ("$elemhide,script"): the page exception
		// and a request exception for those types (expandRule)
		r.splitPage = true
	}
	return true
}

// valueOption lists the options that take a value.
var valueOption = map[string]bool{"domain": true, "from": true, "redirect": true, "redirect-rule": true,
	"removeparam": true, "queryprune": true}

// parseRedirect parses "$redirect=name[:priority]" (block: $redirect,
// which also blocks) into r. Exceptions may leave the name out
// (`@@...$redirect-rule`: no redirect at all).
func parseRedirect(value string, hasValue, block bool, r *netRule) bool {
	r.flags |= fRedirect
	r.redirectBlock = block
	if !hasValue || value == "" {
		return r.flags&fException != 0 && !block
	}
	name, prio, hasPrio := strings.Cut(value, ":")
	if hasPrio {
		n, err := strconv.Atoi(prio)
		if err != nil || n < -1000 || n > 1000 {
			return false
		}
		r.prio = n
	}
	res, ok := lookupResource(name)
	if !ok {
		return false // unknown (or one we do not have): the rule is skipped
	}
	r.redirect = res.Name
	return true
}

// parseRemoveParam parses "$removeparam[=name|=/regex/[i]]" into r.
func parseRemoveParam(value string, hasValue bool, r *netRule) bool {
	r.flags |= fRemoveParam
	if !hasValue {
		return true
	}
	if value == "" || len(value) > 256 || strings.HasPrefix(value, "~") || strings.ContainsAny(value, "|$,") && value[0] != '/' {
		return false // "~name" (keep only) and odd values are not supported
	}
	if value[0] == '/' {
		body, flags := value, ""
		if i := strings.LastIndexByte(value, '/'); i > 0 {
			body, flags = value[1:i], value[i+1:]
		} else {
			return false
		}
		if body == "" || flags != "" && flags != "i" {
			return false
		}
		expr := body
		if flags == "i" {
			expr = "(?i)" + body
		}
		c := regexCost(expr)
		if c <= 0 || c > maxRegexInsts {
			return false
		}
		r.reCost += c
	}
	r.param = value
	return true
}

// regexCost returns the size of expr's compiled program (instructions),
// 0 if it does not compile or exceeds maxRegexInsts. Repeat expansion
// is bounded before Simplify so huge repeat chains (a{1000}a{1000}...)
// are rejected cheaply instead of allocating tens of megabytes first.
func regexCost(expr string) int {
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return 0
	}
	if regexExpandEst(re, maxRegexInsts*2, 0) > maxRegexInsts*2 {
		return 0
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil || len(prog.Inst) > maxRegexInsts {
		return 0
	}
	return len(prog.Inst)
}

// regexExpandEst estimates the expanded AST size of re before
// syntax.Regexp.Simplify, stopping as soon as it exceeds limit.
func regexExpandEst(re *syntax.Regexp, limit, depth int) int {
	if re == nil || depth > 256 {
		return limit + 1
	}
	switch re.Op {
	case syntax.OpLiteral:
		return max(1, len(re.Rune))
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return 1
		}
		return 1 + regexExpandEst(re.Sub[0], limit, depth+1)
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest:
		if len(re.Sub) == 0 {
			return 2
		}
		return 2 + regexExpandEst(re.Sub[0], limit, depth+1)
	case syntax.OpRepeat:
		if len(re.Sub) == 0 {
			return 1
		}
		mult := re.Max
		if mult < 0 {
			mult = re.Min + 1
		} else if mult == 0 {
			mult = 1
		}
		if mult > limit {
			return limit + 1
		}
		sub := regexExpandEst(re.Sub[0], limit, depth+1)
		if sub > limit || sub > limit/mult {
			return limit + 1
		}
		return mult * sub
	case syntax.OpConcat, syntax.OpAlternate:
		total := 0
		if re.Op == syntax.OpAlternate {
			total = len(re.Sub)
			if total > limit {
				return limit + 1
			}
		}
		for _, s := range re.Sub {
			total += regexExpandEst(s, limit-total, depth+1)
			if total > limit {
				return limit + 1
			}
		}
		return max(1, total)
	default:
		return 1
	}
}

// fPageOnly marks an exception that only carries page flags (stored in
// the high bit of the parse-time flags; never serialized on its own).
const fPageOnly uint16 = 1 << 15

// parseDomainList parses "a.com|~b.a.com" (sep '|') or "a.com,~b.com"
// (sep ','). Entities ("google.*": google under any public suffix) are
// kept as written; regex entries and invalid hosts make the whole list
// (and the rule) unusable.
func parseDomainList(s string, sep byte, include, exclude *[]string) bool {
	if s == "" {
		return true
	}
	n := 0
	for s != "" {
		var d string
		if i := strings.IndexByte(s, sep); i >= 0 {
			d, s = s[:i], s[i+1:]
		} else {
			d, s = s, ""
		}
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if n++; n > MaxDomains {
			return false
		}
		neg := false
		if d[0] == '~' {
			neg, d = true, d[1:]
		}
		d = strings.ToLower(d)
		if !validHostname(d) && !validEntity(d) {
			return false
		}
		if neg {
			*exclude = append(*exclude, d)
		} else {
			*include = append(*include, d)
		}
	}
	return true
}

// validEntity reports a domain entity: "name.*" (name under any public
// suffix), name a valid host name.
func validEntity(d string) bool {
	return len(d) > 2 && strings.HasSuffix(d, ".*") && validHostname(d[:len(d)-2])
}

// expandRule returns the rules a parsed rule stands for: `$redirect=`
// is a blocking rule plus a `$redirect-rule=`; an exception with
// `$redirect=` cancels the redirect only (uBO).
func expandRule(r netRule) []netRule {
	if r.splitPage {
		pg := r
		pg.splitPage = false
		pg.types = TypeDocument
		pg.flags |= fPageOnly
		rq := r
		rq.splitPage = false
		rq.flags &^= pageFlags
		return []netRule{pg, rq}
	}
	if r.flags&fRedirect == 0 || !r.redirectBlock {
		return []netRule{r}
	}
	rr := r
	rr.redirectBlock = false
	if r.flags&fException != 0 {
		return []netRule{rr}
	}
	blk := r
	blk.flags &^= fRedirect
	blk.redirect, blk.redirectBlock, blk.prio = "", false, 0
	return []netRule{blk, rr}
}

// normalizePattern removes anchors and redundant wildcards, detects
// regexes and host-only patterns and lower-cases the pattern.
func normalizePattern(p string, r *netRule) bool {
	if len(p) > 2 && p[0] == '/' && p[len(p)-1] == '/' {
		body := p[1 : len(p)-1]
		if strings.ContainsAny(body, `\^$.*+?()[]{}|`) {
			if len(body) > MaxPatternLen {
				return false
			}
			expr := body
			if r.flags&fMatchCase == 0 {
				expr = "(?i)" + body
			}
			c := regexCost(expr)
			if c <= 0 || c > maxRegexInsts {
				return false // JS-only syntax or `.{1000}.{1000}…`: huge once compiled
			}
			r.reCost += c
			r.flags |= fRegex
			r.pattern = body
			return true
		}
		// "/ads/" is a regular expression in ABP and uBO syntax: without
		// regex syntax it matches the substring "ads" anywhere
		p = body
		if r.flags&fMatchCase == 0 {
			p = toLowerASCII(p)
		}
		if len(p) > MaxPatternLen || strings.ContainsAny(p, "*^|") {
			return false
		}
		r.pattern = p
		return true
	}
	switch {
	case strings.HasPrefix(p, "||"):
		r.flags |= fHostAnchor
		p = p[2:]
	case strings.HasPrefix(p, "|"):
		r.flags |= fLeftAnchor
		p = p[1:]
	}
	if strings.HasSuffix(p, "|") {
		r.flags |= fRightAnchor
		p = p[:len(p)-1]
	}
	for strings.Contains(p, "**") {
		p = strings.ReplaceAll(p, "**", "*")
	}
	if strings.HasPrefix(p, "*") {
		r.flags &^= fHostAnchor | fLeftAnchor
		p = p[1:]
	}
	if strings.HasSuffix(p, "*") {
		r.flags &^= fRightAnchor
		p = p[:len(p)-1]
	}
	if strings.ContainsAny(p, "|") || len(p) > MaxPatternLen {
		return false
	}
	if p == "" && len(r.include) == 0 && r.flags&(fException|fPageOnly|fRemoveParam) == 0 && r.types&^TypePing != 0 {
		return false // matches every URL on every site: never intended (but "*$ping": every beacon)
	}
	if r.flags&fMatchCase == 0 {
		p = toLowerASCII(p)
	}
	r.pattern = p
	if r.flags&fHostAnchor != 0 && r.flags&fRightAnchor == 0 {
		h := strings.TrimSuffix(p, "^")
		if len(h) < len(p) && validHostname(toLowerASCII(h)) && r.flags&fMatchCase == 0 {
			r.flags |= fHostOnly
			r.pattern = h
		}
	}
	return true
}

// ruleKey is the normalized text of a rule (deduplication, badfilter).
func ruleKey(r *netRule) string {
	var b strings.Builder
	b.Grow(len(r.pattern) + 32)
	b.WriteByte(byte('a' + r.flags&0xF))
	b.WriteByte(byte('a' + (r.flags>>4)&0xF))
	b.WriteByte(byte('a' + (r.flags>>8)&0xF))
	b.WriteByte(byte('a' + (r.flags>>12)&0xF))
	b.WriteByte(byte('a' + r.types&0xF))
	b.WriteByte(byte('a' + (r.types>>4)&0xF))
	b.WriteByte(byte('a' + (r.types>>8)&0xF))
	b.WriteByte(byte('a' + (r.types>>12)&0xF))
	b.WriteString(r.pattern)
	if r.flags&(fRedirect|fRemoveParam) != 0 {
		b.WriteString("\x01")
		b.WriteString(r.redirect)
		b.WriteString(r.param)
		b.WriteString("\x01" + strconv.Itoa(r.prio)) // noop.js:10 is not noop.js:1
		if r.redirectBlock {
			b.WriteString("\x01b")
		}
	}
	if len(r.include)+len(r.exclude) > 0 {
		inc := append([]string(nil), r.include...)
		exc := append([]string(nil), r.exclude...)
		sort.Strings(inc)
		sort.Strings(exc)
		b.WriteString("\x00")
		b.WriteString(strings.Join(inc, "|"))
		b.WriteString("\x00")
		b.WriteString(strings.Join(exc, "|"))
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Tokens

// badTokens are tokens most URLs contain: a rule is indexed by one only
// when it has no other.
var badTokens = map[string]bool{
	"http": true, "https": true, "www": true, "com": true, "net": true, "org": true, "js": true,
	"html": true, "php": true, "png": true, "jpg": true, "gif": true, "css": true, "static": true,
	"cdn": true, "api": true, "min": true, "img": true, "images": true, "ws": true, "wss": true,
}

// patternTokens returns the tokens a matching URL must contain as whole
// tokens: [a-z0-9] runs of the (lower-cased) pattern not adjacent to a
// wildcard or an unanchored pattern end.
func patternTokens(p string, flags uint16, out []string) []string {
	if flags&fMatchCase != 0 {
		p = toLowerASCII(p)
	}
	for i := 0; i < len(p); {
		if !isTokenChar(p[i]) {
			i++
			continue
		}
		j := i
		for j < len(p) && isTokenChar(p[j]) {
			j++
		}
		startOK := i > 0 && p[i-1] != '*' || i == 0 && flags&(fHostAnchor|fLeftAnchor) != 0
		endOK := j < len(p) && p[j] != '*' || j == len(p) && flags&fRightAnchor != 0
		if startOK && endOK {
			out = append(out, p[i:j])
		}
		i = j
	}
	return out
}

// regexTokens returns tokens a regex match must contain: [a-z0-9] runs
// strictly inside a literal of the top-level concatenation (bounded by
// non-token characters of the same literal).
func regexTokens(body string, out []string) []string {
	re, err := syntax.Parse(body, syntax.Perl)
	if err != nil {
		return out
	}
	re = re.Simplify()
	var lits []*syntax.Regexp
	switch re.Op {
	case syntax.OpLiteral:
		lits = []*syntax.Regexp{re}
	case syntax.OpConcat:
		for _, s := range re.Sub {
			if s.Op == syntax.OpLiteral {
				lits = append(lits, s)
			}
		}
	}
	for _, l := range lits {
		s := strings.ToLower(string(l.Rune))
		for i := 0; i < len(s); {
			if !isTokenChar(s[i]) {
				i++
				continue
			}
			j := i
			for j < len(s) && isTokenChar(s[j]) {
				j++
			}
			if i > 0 && j < len(s) {
				out = append(out, s[i:j])
			}
			i = j
		}
	}
	return out
}
