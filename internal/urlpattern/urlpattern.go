// Package urlpattern implements the WHATWG URL Pattern Standard
// (https://urlpattern.spec.whatwg.org/): the pattern tokenizer and
// parser, the constructor string parser, URLPatternInit processing,
// canonicalization through the browser's URL parser (internal/whatwgurl),
// compilation of each component to an ECMAScript regular expression
// (js/regexp, "v" flag) and matching. It also implements the tentative
// URLPattern.compareComponent and URLPattern.prototype.generate.
//
// Inputs are untrusted: pattern lengths are capped (MaxPatternLength),
// parsing is linear, and every regular-expression execution runs under a
// step and backtrack-stack budget so a hostile pattern cannot hang the
// caller.
package urlpattern

import (
	"fmt"
	"unicode/utf16"

	"browser/internal/whatwgurl"
	"browser/js/regexp"
)

// MaxPatternLength bounds the length in bytes of a constructor string and
// of each component pattern.
const MaxPatternLength = 1 << 16

// execStepLimit and execStackLimit bound one regexp execution.
const (
	execStepLimit  = 10_000_000
	execStackLimit = 1 << 20
)

// Error is a URLPattern failure; the JS binding throws it as a TypeError.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// componentNames are the URL components in URL pattern order.
var componentNames = [8]string{"protocol", "username", "password", "hostname", "port", "pathname", "search", "hash"}

// ComponentNames returns the component names in URL pattern order.
func ComponentNames() [8]string { return componentNames }

// Component indices.
const (
	Protocol = iota
	Username
	Password
	Hostname
	Port
	Pathname
	Search
	Hash
)

// ComponentIndex returns the index of a component name, or -1.
func ComponentIndex(name string) int {
	for i, n := range componentNames {
		if n == name {
			return i
		}
	}
	return -1
}

type component struct {
	pattern   string
	re        *regexp.Regexp
	names     []string
	groups    []int // capture group index of each name
	hasRegexp bool
	parts     []part
	opts      options
	encode    encodeFn
}

// compileComponent implements "compile a component".
func compileComponent(input string, enc encodeFn, o options) (*component, error) {
	if len(input) > MaxPatternLength {
		return nil, errorf("pattern too long")
	}
	parts, err := parsePattern(input, o, enc)
	if err != nil {
		return nil, err
	}
	reSrc, names := generateRegexp(parts, o)
	re, err := regexp.Compile(utf16.Encode([]rune(reSrc)), regexp.Flags{UnicodeSets: true, IgnoreCase: o.ignoreCase})
	if err != nil {
		return nil, errorf("invalid regular expression in pattern: %v", err)
	}
	re.SetStepLimit(execStepLimit)
	re.SetStackLimit(execStackLimit)
	if o.interrupt != nil {
		re.SetInterrupt(o.interrupt)
	}
	// The name list belongs to the unnamed groups generateRegexp wraps
	// parts in. A regexp part may hold named groups ("(a(?<x>b))"; the
	// tokenizer rejects unnamed ones), which take capture indices too:
	// skip them, or later names would read the wrong group.
	var groups []int
	for i, gn := range re.GroupNames() {
		if i > 0 && gn == "" {
			groups = append(groups, i)
		}
	}
	if len(groups) != len(names) {
		return nil, errorf("invalid regular expression in pattern: unexpected capture groups")
	}
	c := &component{pattern: generatePatternString(parts, o), re: re, names: names, groups: groups, parts: parts, opts: o, encode: enc}
	for i := range parts {
		if parts[i].typ == partRegexp {
			c.hasRegexp = true
		}
	}
	return c, nil
}

// exec runs the component's regexp on s (RegExpBuiltinExec, non-global,
// from index 0). It returns the match and the UTF-16 input, or nil when
// there is no match or the execution budget ran out.
func (c *component) exec(s string) (*regexp.Match, []uint16) {
	u := utf16.Encode([]rune(s))
	m, err := c.re.ExecErr(u, 0)
	if err != nil {
		return nil, nil
	}
	return m, u
}

var specialSchemes = [...]string{"ftp", "file", "http", "https", "ws", "wss"}

// matchesSpecialScheme is "protocol component matches a special scheme".
func (c *component) matchesSpecialScheme() bool {
	for _, s := range specialSchemes {
		if m, _ := c.exec(s); m != nil {
			return true
		}
	}
	return false
}

// Pattern is a compiled URL pattern.
type Pattern struct {
	comps [8]*component
}

// Options are the URLPatternOptions.
type Options struct {
	IgnoreCase bool
	// Interrupt, if set, is polled while the pattern's regular
	// expressions run (at construction and when matching): returning
	// true stops them, and the match fails.
	Interrupt func() bool
}

// hostnameIsIPv6 is "hostname pattern is an IPv6 address".
func hostnameIsIPv6(s string) bool {
	r := []rune(s)
	if len(r) < 2 {
		return false
	}
	return r[0] == '[' || (r[0] == '{' || r[0] == '\\') && r[1] == '['
}

// NewFromString creates a pattern from a constructor string; baseURL is
// used when hasBase is set.
func NewFromString(input, baseURL string, hasBase bool, opts Options) (*Pattern, error) {
	if len(input) > MaxPatternLength {
		return nil, errorf("pattern too long")
	}
	init, err := parseConstructorString(input, opts.Interrupt)
	if err != nil {
		return nil, err
	}
	if !hasBase && !init.has("protocol") {
		return nil, errorf("relative constructor string without a base URL")
	}
	if hasBase {
		init["baseURL"] = baseURL
	}
	return create(init, opts)
}

// NewFromInit creates a pattern from a URLPatternInit.
func NewFromInit(init Init, opts Options) (*Pattern, error) {
	return create(init, opts)
}

// create implements "create" after the input has become an init.
func create(init Init, opts Options) (*Pattern, error) {
	for _, v := range init {
		if len(v) > MaxPatternLength {
			return nil, errorf("pattern too long")
		}
	}
	pi, err := processInit(init, typePattern, nil)
	if err != nil {
		return nil, err
	}
	for _, k := range componentNames {
		if !pi.has(k) {
			pi[k] = "*"
		}
	}
	if isDefaultPort(pi["protocol"], pi["port"]) {
		pi["port"] = ""
	}
	p := &Pattern{}
	def, host, path := defaultOptions, hostnameOptions, pathnameOptions
	def.interrupt, host.interrupt, path.interrupt = opts.Interrupt, opts.Interrupt, opts.Interrupt
	steps := []struct {
		idx int
		enc encodeFn
		o   options
	}{
		{Protocol, canonProtocol, def},
		{Username, canonUsername, def},
		{Password, canonPassword, def},
	}
	for _, s := range steps {
		if p.comps[s.idx], err = compileComponent(pi[componentNames[s.idx]], s.enc, s.o); err != nil {
			return nil, err
		}
	}
	hostEnc := canonHostname
	if hostnameIsIPv6(pi["hostname"]) {
		hostEnc = canonIPv6Hostname
	}
	if p.comps[Hostname], err = compileComponent(pi["hostname"], hostEnc, host); err != nil {
		return nil, err
	}
	if p.comps[Port], err = compileComponent(pi["port"], canonPort, def); err != nil {
		return nil, err
	}
	co := def
	co.ignoreCase = opts.IgnoreCase
	if p.comps[Protocol].matchesSpecialScheme() {
		po := path
		po.ignoreCase = opts.IgnoreCase
		p.comps[Pathname], err = compileComponent(pi["pathname"], canonPathname, po)
	} else {
		p.comps[Pathname], err = compileComponent(pi["pathname"], canonOpaquePathname, co)
	}
	if err != nil {
		return nil, err
	}
	if p.comps[Search], err = compileComponent(pi["search"], canonSearch, co); err != nil {
		return nil, err
	}
	if p.comps[Hash], err = compileComponent(pi["hash"], canonHash, co); err != nil {
		return nil, err
	}
	return p, nil
}

// PatternString returns the normalized pattern string of component i.
func (p *Pattern) PatternString(i int) string { return p.comps[i].pattern }

// HasRegExpGroups reports whether any component uses a custom regexp.
func (p *Pattern) HasRegExpGroups() bool {
	for _, c := range p.comps {
		if c.hasRegexp {
			return true
		}
	}
	return false
}

// Group is one entry of a component result's groups record.
type Group struct {
	Name    string
	Value   string
	Matched bool // false: the group did not participate (undefined)
}

// ComponentResult is a URLPatternComponentResult.
type ComponentResult struct {
	Input  string
	Groups []Group
}

// Input is a URLPatternInput: a URL string (IsInit false) or an init.
type Input struct {
	IsInit bool
	Str    string
	Init   Init
}

// Result is a URLPatternResult.
type Result struct {
	Inputs     []Input
	Components [8]ComponentResult
}

// Match implements "match". A nil result with a nil error is a failed
// match (null); an error is a TypeError.
func (p *Pattern) Match(input Input, baseURL string, hasBase bool) (*Result, error) {
	var vals [8]string
	res := &Result{Inputs: []Input{input}}
	if input.IsInit {
		if hasBase {
			return nil, errorf("baseURL must not be given with a URLPatternInit input")
		}
		for _, v := range input.Init {
			if len(v) > whatwgurl.MaxInput {
				return nil, nil // longer than any URL component can be
			}
		}
		var empty [8]string
		applied, err := processInit(input.Init, typeURL, &empty)
		if err != nil {
			return nil, nil
		}
		for i, k := range componentNames {
			vals[i] = applied[k]
		}
	} else {
		var base *whatwgurl.URL
		if hasBase {
			b, ok := whatwgurl.Parse(baseURL, nil)
			if !ok {
				return nil, nil
			}
			base = b
			res.Inputs = append(res.Inputs, Input{Str: baseURL})
		}
		u, ok := whatwgurl.Parse(input.Str, base)
		if !ok {
			return nil, nil
		}
		vals = urlValues(u)
	}
	return p.matchValues(vals, res), nil
}

// MatchURL matches a parsed URL record (input "is a URL").
func (p *Pattern) MatchURL(u *whatwgurl.URL) *Result {
	return p.matchValues(urlValues(u), &Result{Inputs: []Input{{Str: u.String()}}})
}

func urlValues(u *whatwgurl.URL) [8]string {
	var v [8]string
	v[Protocol] = u.Scheme
	v[Username] = u.Username
	v[Password] = u.Password
	v[Hostname] = u.Hostname()
	v[Port] = u.PortString()
	v[Pathname] = u.PathString()
	if u.HasQuery {
		v[Search] = u.Query
	}
	if u.HasFragment {
		v[Hash] = u.Fragment
	}
	return v
}

func (p *Pattern) matchValues(vals [8]string, res *Result) *Result {
	var ms [8]*regexp.Match
	var us [8][]uint16
	for i, c := range p.comps {
		m, u := c.exec(vals[i])
		if m == nil {
			return nil
		}
		ms[i], us[i] = m, u
	}
	for i, c := range p.comps {
		cr := ComponentResult{Input: vals[i], Groups: make([]Group, 0, len(c.names))}
		for j, name := range c.names {
			g := Group{Name: name}
			if k := c.groups[j]; k < len(ms[i].Indices) {
				if ix := ms[i].Indices[k]; ix[0] >= 0 {
					g.Value = string(utf16.Decode(us[i][ix[0]:ix[1]]))
					g.Matched = true
				}
			}
			cr.Groups = append(cr.Groups, g)
		}
		res.Components[i] = cr
	}
	return res
}

// Test reports whether input matches (match result is not null).
func (p *Pattern) Test(input Input, baseURL string, hasBase bool) (bool, error) {
	r, err := p.Match(input, baseURL, hasBase)
	return r != nil, err
}
