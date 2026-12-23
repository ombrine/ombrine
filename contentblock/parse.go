package contentblock

import (
	"regexp"
	"regexp/syntax"
	"sort"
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
}

// cosRule is a parsed cosmetic filter.
type cosRule struct {
	selector         string
	exception        bool
	include, exclude []string
}

// lineKind is what parseLine found.
type lineKind int

const (
	lineSkip lineKind = iota // comment, empty or unsupported
	lineNet
	lineCos
)

// parseLine parses one trimmed filter line.
func parseLine(line string) (lineKind, netRule, cosRule) {
	if line == "" || len(line) > MaxLineLen {
		return lineSkip, netRule{}, cosRule{}
	}
	switch line[0] {
	case '!', '[':
		return lineSkip, netRule{}, cosRule{}
	case '#':
		// "# comment" (hosts files, uBO), but "##sel" / "#@#sel" are
		// generic cosmetic rules
		if !strings.HasPrefix(line, "##") && !strings.HasPrefix(line, "#@#") && !strings.HasPrefix(line, "#?#") &&
			!strings.HasPrefix(line, "#$#") && !strings.HasPrefix(line, "#%#") && !strings.HasPrefix(line, "#@") {
			return lineSkip, netRule{}, cosRule{}
		}
	}
	if k, c, ok := parseCosmetic(line); ok {
		return k, netRule{}, c
	}
	if r, ok := parseHostsLine(line); ok {
		return lineNet, r, cosRule{}
	}
	if strings.Contains(line, "$$") || strings.Contains(line, "$@$") {
		return lineSkip, netRule{}, cosRule{} // AdGuard HTML filtering
	}
	r, ok := parseNetwork(line)
	if !ok {
		return lineSkip, netRule{}, cosRule{}
	}
	return lineNet, r, cosRule{}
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
	if !validHostname(h) || !strings.Contains(h, ".") || h == "localhost.localdomain" {
		return netRule{}, true // a hosts line, but not one to block
	}
	return netRule{pattern: h, flags: fHostAnchor | fHostOnly, types: networkTypes}, true
}

// ---------------------------------------------------------------------------
// Cosmetic rules

// parseCosmetic recognizes cosmetic syntax. ok reports a cosmetic line
// (possibly unsupported: kind lineSkip).
func parseCosmetic(line string) (lineKind, cosRule, bool) {
	i := strings.IndexByte(line, '#')
	for i >= 0 {
		rest := line[i:]
		var sep string
		switch {
		case strings.HasPrefix(rest, "##"):
			sep = "##"
		case strings.HasPrefix(rest, "#@#"):
			sep = "#@#"
		case strings.HasPrefix(rest, "#?#"), strings.HasPrefix(rest, "#@?#"), strings.HasPrefix(rest, "#$#"),
			strings.HasPrefix(rest, "#@$#"), strings.HasPrefix(rest, "#%#"), strings.HasPrefix(rest, "#@%#"),
			strings.HasPrefix(rest, "#$?#"), strings.HasPrefix(rest, "#@$?#"):
			if cosmeticDomainsOK(line[:i]) {
				return lineSkip, cosRule{}, true // procedural, snippet, CSS injection, script
			}
		}
		if sep != "" && cosmeticDomainsOK(line[:i]) {
			sel := strings.TrimSpace(rest[len(sep):])
			c := cosRule{exception: sep == "#@#"}
			if !parseDomainList(line[:i], ',', &c.include, &c.exclude) {
				return lineSkip, cosRule{}, true
			}
			if !validCosmeticSelector(sel) {
				return lineSkip, cosRule{}, true
			}
			c.selector = sel
			return lineCos, c, true
		}
		j := strings.IndexByte(line[i+1:], '#')
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return lineSkip, cosRule{}, false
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
	if strings.ContainsAny(sel, "{};\n\r\x00") || strings.Contains(sel, "/*") || strings.HasSuffix(sel, "\\") {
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
	if len(line) > 1 && line[0] == '/' {
		if strings.HasSuffix(line, "/") && len(line) > 2 {
			return line, ""
		}
		if i := strings.LastIndex(line, "/$"); i > 0 {
			return line[:i+1], line[i+2:]
		}
	}
	i := strings.LastIndexByte(line, '$')
	if i < 0 {
		return line, ""
	}
	return line[:i], line[i+1:]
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
			r.badfilter = true
		case "domain", "from":
			if !hasValue || negated || !parseDomainList(value, '|', &r.include, &r.exclude) ||
				len(r.include)+len(r.exclude) == 0 {
				return false
			}
		case "elemhide", "ehide":
			r.flags |= fElemHide
		case "generichide", "ghide":
			r.flags |= fGenericHide
		case "specifichide", "shide":
			r.flags |= fSpecificHide
		default:
			// redirect=, redirect-rule=, removeparam, csp=, header=,
			// permissions=, method=, to=, denyallow=, strict1p,
			// genericblock, replace=, urltransform=, ... are not
			// implemented: the whole rule is ignored
			return false
		}
		if hasValue && name != "domain" && name != "from" {
			return false
		}
	}
	if r.flags&fThirdParty != 0 && r.flags&fFirstParty != 0 {
		return false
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
	}
	return true
}

// fPageOnly marks an exception that only carries page flags (stored in
// the high bit of the parse-time flags; never serialized on its own).
const fPageOnly uint16 = 1 << 15

// parseDomainList parses "a.com|~b.a.com" (sep '|') or "a.com,~b.com"
// (sep ','). Entities (example.*), regex entries and invalid hosts make
// the whole list (and the rule) unusable.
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
		if !validHostname(d) {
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
			if _, err := regexp.Compile(expr); err != nil {
				return false // JS-only syntax (lookaround, \uXXXX, backrefs)
			}
			r.flags |= fRegex
			r.pattern = body
			return true
		}
		// "/ads/" without regex syntax is the plain substring "/ads/"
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
	if p == "" && len(r.include) == 0 && r.flags&(fException|fPageOnly) == 0 {
		return false // matches every URL on every site: never intended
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
