package contentblock

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// "My filters": the user's own rules, in the same syntax as the lists,
// kept in <profile>/contentblock/my-filters.txt (memory only in private
// windows, which start from the regular profile's copy) and compiled
// with the lists. The settings page edits them (CheckRules marks the
// lines that are not used and why) and the element picker adds to them.

// UserListID is the list ID of the user's own rules (RuleList).
const UserListID = "user"

const (
	userFile = "my-filters.txt"
	// MaxUserRulesBytes bounds the user's rules.
	MaxUserRulesBytes = 1 << 20
	// MaxUserRuleLines bounds their lines.
	MaxUserRuleLines = 20000
)

// ErrUserRulesTooLarge is returned for rules over MaxUserRulesBytes or
// MaxUserRuleLines.
var ErrUserRulesTooLarge = errors.New("contentblock: too many filters")

func (s *Service) loadUserRules() {
	for _, dir := range []string{s.opts.Dir, s.opts.ReadOnlyDir} {
		if dir == "" {
			continue
		}
		if b, err := readFileMax(filepath.Join(dir, userFile), MaxUserRulesBytes); err == nil {
			s.user = normalizeRules(string(b))
		}
		return // a regular profile never reads another's rules
	}
}

// normalizeRules turns CR LF and CR into LF, trims trailing blanks of
// every line and the trailing blank lines.
func normalizeRules(t string) string {
	t = strings.ReplaceAll(t, "\r\n", "\n")
	t = strings.ReplaceAll(t, "\r", "\n")
	lines := strings.Split(t, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// UserRules returns the user's own rules.
func (s *Service) UserRules() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.user
}

// SetUserRules replaces the user's own rules, stores them (Dir) and
// compiles them in the background; pages pick them up as soon as the
// new engine is in place.
func (s *Service) SetUserRules(text string) error {
	text = normalizeRules(text)
	if len(text) > MaxUserRulesBytes || strings.Count(text, "\n") >= MaxUserRuleLines {
		return ErrUserRulesTooLarge
	}
	s.mu.Lock()
	if text == s.user {
		s.mu.Unlock()
		return nil
	}
	s.user = text
	dir := s.opts.Dir
	s.mu.Unlock()
	var err error
	if dir != "" {
		err = writeFileAtomic(filepath.Join(dir, userFile), []byte(text+"\n"))
	}
	s.goRebuild()
	return err
}

// AddUserRule appends one rule to the user's rules (unless present).
func (s *Service) AddUserRule(rule string) error {
	rule = strings.TrimSpace(rule)
	maxLen := MaxLineLen
	if isScriptletLine(rule) {
		maxLen = MaxScriptletRuleLen
	}
	if rule == "" || strings.ContainsAny(rule, "\r\n") || len(rule) > maxLen {
		return errors.New("contentblock: invalid filter")
	}
	cur := s.UserRules()
	for _, l := range strings.Split(cur, "\n") {
		if strings.TrimSpace(l) == rule {
			return nil
		}
	}
	if cur != "" {
		cur += "\n"
	}
	return s.SetUserRules(cur + rule)
}

// WaitRebuilt returns a channel closed after the next completed engine
// build (tests and tools).
func (s *Service) WaitRebuilt() <-chan struct{} { return s.waitBuilt() }

// RuleStatus classifies a line of filter text.
type RuleStatus uint8

const (
	RuleOK          RuleStatus = iota // used
	RuleComment                       // comment, header or empty line
	RuleUnsupported                   // valid syntax this blocker does not implement: skipped
	RuleError                         // invalid: skipped
)

// RuleIssue describes one line of filter text (CheckRules).
type RuleIssue struct {
	Line    int // 1-based
	Text    string
	Status  RuleStatus
	Message string // why an unused line is skipped
}

// CheckRules classifies every line of filter text (at most
// MaxUserRuleLines lines).
func CheckRules(text string) []RuleIssue {
	text = normalizeRules(text)
	if text == "" {
		return nil
	}
	lines := strings.SplitN(text, "\n", MaxUserRuleLines+1)
	if len(lines) > MaxUserRuleLines {
		lines = lines[:MaxUserRuleLines]
	}
	out := make([]RuleIssue, len(lines))
	for i, l := range lines {
		st, msg := CheckRule(l)
		out[i] = RuleIssue{Line: i + 1, Text: l, Status: st, Message: msg}
	}
	return out
}

// CheckRule classifies one line of filter text.
func CheckRule(line string) (RuleStatus, string) {
	s := strings.TrimSpace(line)
	switch {
	case s == "", s[0] == '!', s[0] == '[', s[0] == '#' && !strings.HasPrefix(s, "##") && !strings.HasPrefix(s, "#@") &&
		!strings.HasPrefix(s, "#?#") && !strings.HasPrefix(s, "#$") && !strings.HasPrefix(s, "#%#"): // as parseLine
		return RuleComment, ""
	case len(line) > MaxScriptletRuleLen, len(line) > MaxLineLen && !isScriptletLine(s):
		return RuleError, "line too long"
	}
	if kind, _, _ := parseLine(s); kind != lineSkip {
		return RuleOK, ""
	}
	if _, ok := parseHostsLine(s); ok {
		return RuleUnsupported, "this hosts-file line names no blockable host"
	}
	if _, _, _, ok := parseCosmetic(s); ok {
		return explainCosmetic(s)
	}
	if strings.Contains(s, "$$") || strings.Contains(s, "$@$") {
		return RuleUnsupported, "HTML filtering rules are not supported"
	}
	return explainNetwork(s)
}

// explainProcedural tells why a procedural cosmetic rule is skipped.
// Procedural rules are evaluated per document (budgeted, procedural.go),
// so they must name their sites: a generic one would run on every page.
func explainProcedural(sel string, named bool) (RuleStatus, string) {
	if plain, _, ok := parseProceduralRule(sel); ok {
		if plain == "" && !named {
			if len(sel) > 80 {
				sel = truncUTF8(sel, 80) + "…"
			}
			return RuleUnsupported, "procedural rules must name a site: example.com##" + sel
		}
		return RuleError, "invalid procedural filter"
	}
	if op := unimplementedProcOp(sel); op != "" {
		return RuleUnsupported, "procedural operator :" + op + "() is not supported"
	}
	return RuleError, "invalid procedural filter (supported: :has, :has-text, :upward, :matches-css, :min-text-length, :not, :remove, :style)"
}

// truncUTF8 cuts s to at most n bytes on a rune boundary.
func truncUTF8(s string, n int) string {
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// unimplementedProcOp returns the first extended operator in sel that
// we do not implement ("xpath"), "" if none.
func unimplementedProcOp(sel string) string {
	low := strings.ToLower(sel)
	for i := 0; i < len(low); i++ {
		if low[i] != ':' {
			continue
		}
		j := i + 1
		for j < len(low) && (low[j] >= 'a' && low[j] <= 'z' || low[j] == '-') {
			j++
		}
		if j < len(low) && low[j] == '(' {
			if canon, ok := procNames[low[i+1:j]]; ok && canon == "" {
				return low[i+1 : j]
			}
		}
	}
	return ""
}

// explainCosmetic tells why a cosmetic or scriptlet line is skipped.
func explainCosmetic(s string) (RuleStatus, string) {
	for _, m := range []string{"#$#", "#@$#", "#%#", "#@%#", "#$?#", "#@$?#"} {
		if strings.Contains(s, m) {
			return RuleUnsupported, "scriptlets and style injection are not supported"
		}
	}
	i, sep := -1, 0
	for _, m := range []string{"##", "#@#", "#?#", "#@?#"} {
		if j := strings.Index(s, m); j >= 0 && (i < 0 || j < i) {
			i, sep = j, len(m)
		}
	}
	if i < 0 {
		return RuleError, "invalid cosmetic filter"
	}
	if cosmeticDomainsAncestor(s[:i]) {
		return RuleUnsupported, "ancestor-scoped domain filters (>>) are not supported"
	}
	var inc, exc []string
	if !parseDomainList(cosmeticDomains(s[:i]), ',', &inc, &exc) {
		return RuleError, "invalid domain list before " + s[i:i+sep]
	}
	sel := strings.TrimSpace(s[i+sep:])
	if sel != "" && sel[0] == '+' {
		return explainScriptlet(s[i:i+sep], sel, inc, exc)
	}
	if sel != "" && sel[0] != '^' && len(sel) <= MaxSelectorLen &&
		(strings.Contains(s[i:i+sep], "?") || hasProcMarker(sel)) {
		return explainProcedural(sel, len(inc) > 0)
	}
	switch {
	case sel == "":
		return RuleError, "missing selector"
	case sel[0] == '^':
		return RuleUnsupported, "HTML filters are not supported"
	case len(sel) > MaxSelectorLen:
		return RuleError, "selector too long"
	}
	low := strings.ToLower(sel)
	for _, m := range proceduralMarkers {
		if strings.Contains(low, m) {
			return RuleUnsupported, "procedural operator " + strings.TrimSuffix(m, "(") + " is not supported"
		}
	}
	if strings.ContainsAny(sel, "{};") || strings.Contains(sel, "/*") {
		return RuleError, "a selector cannot contain { } ; or comments: only hiding is supported"
	}
	return RuleError, "invalid CSS selector"
}

// explainScriptlet tells why a +js(...) scriptlet line is skipped.
func explainScriptlet(sep, sel string, inc, exc []string) (RuleStatus, string) {
	if sep != "##" && sep != "#@#" {
		return RuleUnsupported, "scriptlets use ##+js(...) or #@#+js(...)"
	}
	if !strings.HasPrefix(sel, "+js(") || !strings.HasSuffix(sel, ")") {
		return RuleError, "invalid scriptlet syntax: expected +js(...)"
	}
	exception := sep == "#@#"
	if !exception && len(inc) == 0 {
		shown := sel
		if len(shown) > 80 {
			shown = truncUTF8(shown, 80) + "…"
		}
		return RuleUnsupported, "scriptlet rules must name a site: example.com##" + shown
	}
	if exception && len(inc) == 0 && len(exc) > 0 {
		return RuleError, "scriptlet exception cannot have only negated domains"
	}
	inner := sel[4 : len(sel)-1]
	if strings.TrimSpace(inner) == "" {
		return RuleError, "missing scriptlet name"
	}
	rawName, nextIdx := nextScriptletArg(inner, 0)
	if !validScriptletName(rawName) || !validScriptletName(canonicalScriptletName(rawName)) {
		return RuleError, "invalid scriptlet name"
	}
	rest := inner[nextIdx:]
	nArgs := 0
	for i := 0; i < len(rest); {
		nArgs++
		if nArgs > maxScriptletArgs {
			return RuleError, "too many scriptlet arguments"
		}
		arg, next := nextScriptletArg(rest, i)
		if len(arg) > maxScriptletArgLen {
			return RuleError, "scriptlet argument too long"
		}
		i = next
	}
	return RuleError, "invalid scriptlet filter"
}

// knownOptions are the network options parseOptions implements.
var knownOptions = map[string]bool{"third-party": true, "3p": true, "first-party": true, "1p": true,
	"match-case": true, "important": true, "badfilter": true, "domain": true, "from": true, "elemhide": true,
	"ehide": true, "generichide": true, "ghide": true, "specifichide": true, "shide": true, "redirect": true,
	"redirect-rule": true, "empty": true, "removeparam": true, "queryprune": true}

// explainNetwork tells why a network line is skipped.
func explainNetwork(s string) (RuleStatus, string) {
	line := strings.TrimPrefix(s, "@@")
	pattern, opts := splitOptions(line)
	if opts != "" {
		for _, o := range strings.Split(opts, ",") {
			o = strings.TrimSpace(o)
			if o == "" {
				return RuleError, "empty option"
			}
			name, value, _ := strings.Cut(o, "=")
			name = strings.TrimPrefix(strings.ToLower(name), "~")
			_, isType := typeOptions[name]
			switch {
			case name == "redirect" || name == "redirect-rule":
				res, _, _ := strings.Cut(value, ":")
				if _, ok := lookupResource(res); !ok && value != "" {
					return RuleUnsupported, "unknown redirect resource " + clip(res, 64)
				}
			case isType || ignoredTypeOptions[name]:
			case !knownOptions[name]:
				return RuleUnsupported, "option $" + clip(name, 40) + " is not supported"
			}
		}
		var r netRule
		if strings.HasPrefix(s, "@@") {
			r.flags |= fException
		}
		if !parseOptions(opts, &r) {
			return RuleError, "invalid or conflicting options"
		}
	}
	if len(pattern) > 2 && pattern[0] == '/' && pattern[len(pattern)-1] == '/' {
		if len(pattern) > MaxPatternLen+2 {
			return RuleError, "regular expression too long"
		}
		if regexCost(pattern[1:len(pattern)-1]) == 0 {
			return RuleUnsupported, "regular expression syntax not supported or too complex (lookaround, backreferences, \\u escapes)"
		}
	}
	if strings.Trim(pattern, "|*") == "" {
		return RuleError, "this rule would match every request"
	}
	if len(pattern) > MaxPatternLen {
		return RuleError, "pattern too long"
	}
	return RuleError, "invalid rule"
}

// CosmeticSelector returns the hosts and the selector of a plain
// cosmetic hiding rule ("example.com##.ad"), ok false for anything else
// (exceptions, procedural or unsafe selectors).
func CosmeticSelector(rule string) (domains, selector string, ok bool) {
	rule = strings.TrimSpace(rule)
	kind, _, c := parseLine(rule)
	if kind != lineCos || c.exception || isProcedural(c.selector) {
		return "", "", false // procedural rules (#?#, ##...:has-text) are evaluated, not injected
	}
	i := strings.Index(rule, "##")
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(rule[:i]), c.selector, true
}

// ValidSelector reports whether sel is usable in a cosmetic rule: plain
// CSS our parser accepts, nothing a style sheet could be injected with.
func ValidSelector(sel string) bool { return validCosmeticSelector(sel) }
