package contentblock

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"browser/css"
	"browser/profile"
)

// User styles: the user's own CSS for a site ("Custom CSS for this site"
// in the site information popup, the "Site styles" section of
// about:settings), kept with "My filters" in
// <profile>/contentblock/user-styles.json (memory only in private
// windows, which start from the regular profile's copy). A style
// applies to every document of the site (profile.SiteKey: the
// registrable domain, so subdomains included) as a user-origin sheet
// next to the cosmetic hiding sheets, whether content blocking is on or
// not. Styles are plain CSS; there are no user scripts.

const (
	userStylesFile = "user-styles.json"
	// MaxUserStyleBytes bounds one site's style.
	MaxUserStyleBytes = 64 << 10
	// MaxUserStyleSites bounds the number of sites with a style.
	MaxUserStyleSites = 2000
	// maxUserStylesFile bounds the file (all styles, JSON-escaped).
	maxUserStylesFile = 8 << 20
	userStylesVersion = 1
)

// Errors of SetUserStyle.
var (
	ErrUserStyleTooLarge = errors.New("contentblock: the style is too large")
	ErrUserStyleSite     = errors.New("contentblock: not a valid site")
	ErrTooManyUserStyles = errors.New("contentblock: too many site styles")
)

// userStyleState is the Service's user styles (Service.styles). It has
// its own lock: pages read the generation at every layout.
type userStyleState struct {
	mu    sync.Mutex
	m     map[string]string
	gen   atomic.Uint64
	sheet map[string]*css.Stylesheet // parsed, by site (cleared on change)
}

type userStylesDoc struct {
	Version int               `json:"version"`
	Styles  map[string]string `json:"styles"`
}

// UserStyleSite returns the site key of a host, an address or a typed
// site ("www.example.co.uk" → "example.co.uk"), "" if invalid.
func UserStyleSite(s string) string { return profile.NormalizeSite(strings.TrimSpace(s)) }

// sanitizeUserStyles validates untrusted styles (the file, a backup):
// bad sites and over-long styles are dropped, the count bounded.
func sanitizeUserStyles(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(in), MaxUserStyleSites))
	for _, k := range keys {
		if len(out) >= MaxUserStyleSites {
			break
		}
		v := normalizeStyle(in[k])
		site := UserStyleSite(k)
		if site == "" || v == "" || len(v) > MaxUserStyleBytes || !utf8.ValidString(v) {
			continue
		}
		out[site] = v
	}
	return out
}

func normalizeStyle(t string) string {
	t = strings.ReplaceAll(t, "\r\n", "\n")
	t = strings.ReplaceAll(t, "\r", "\n")
	return strings.TrimSpace(t)
}

func (s *Service) loadUserStyles() {
	for _, dir := range []string{s.opts.Dir, s.opts.ReadOnlyDir} {
		if dir == "" {
			continue
		}
		if b, err := readFileMax(filepath.Join(dir, userStylesFile), maxUserStylesFile); err == nil {
			var d userStylesDoc
			if json.Unmarshal(b, &d) == nil && d.Version == userStylesVersion {
				s.styles.m = sanitizeUserStyles(d.Styles)
			}
		}
		return // a regular profile never reads another's styles
	}
}

// saveUserStylesLocked writes the styles (Dir only) and bumps the
// generation; the caller holds s.styles.mu.
func (s *Service) saveUserStylesLocked() error {
	s.styles.gen.Add(1)
	s.styles.sheet = nil
	if s.opts.Dir == "" {
		return nil
	}
	m := s.styles.m
	if m == nil {
		m = map[string]string{}
	}
	b, err := json.MarshalIndent(userStylesDoc{Version: userStylesVersion, Styles: m}, "", " ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.opts.Dir, userStylesFile), b)
}

// notifyStyles tells the OnEngineChange listeners (open pages) that the
// user styles changed: they compare UserStylesGen at their next flush.
func (s *Service) notifyStyles() {
	s.gen.Add(1)
	s.lisMu.Lock()
	fns := make([]func() bool, 0, len(s.lis))
	ids := make([]uint64, 0, len(s.lis))
	for id, fn := range s.lis {
		fns, ids = append(fns, fn), append(ids, id)
	}
	s.lisMu.Unlock()
	for i, fn := range fns {
		if !fn() {
			s.lisMu.Lock()
			delete(s.lis, ids[i])
			s.lisMu.Unlock()
		}
	}
}

// shareUserStyles starts a private window's blocker from the regular
// one's styles when it could not read them from disk (a memory-only
// regular profile).
func (s *Service) shareUserStyles(reg *Service) {
	if reg == nil {
		return
	}
	m := reg.UserStyles()
	s.styles.mu.Lock()
	if len(s.styles.m) == 0 && len(m) > 0 {
		s.styles.m = m
	}
	s.styles.mu.Unlock()
}

// UserStyles returns a copy of all site styles.
func (s *Service) UserStyles() map[string]string {
	s.styles.mu.Lock()
	defer s.styles.mu.Unlock()
	out := make(map[string]string, len(s.styles.m))
	for k, v := range s.styles.m {
		out[k] = v
	}
	return out
}

// UserStyleSites returns the sites with a style, sorted.
func (s *Service) UserStyleSites() []string {
	s.styles.mu.Lock()
	defer s.styles.mu.Unlock()
	out := make([]string, 0, len(s.styles.m))
	for k := range s.styles.m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UserStyle returns the style of a site (any spelling UserStyleSite
// accepts).
func (s *Service) UserStyle(site string) string {
	site = UserStyleSite(site)
	s.styles.mu.Lock()
	defer s.styles.mu.Unlock()
	return s.styles.m[site]
}

// UserStylesGen changes whenever a style changes.
func (s *Service) UserStylesGen() uint64 { return s.styles.gen.Load() }

// SetUserStyle stores the style of a site ("" removes it), saves it
// (Dir) and tells open pages, which apply it at once. The text is kept
// even when it has CSS errors (CheckUserCSS reports them; the parser
// skips what it cannot use, as for any style sheet).
func (s *Service) SetUserStyle(site, text string) error {
	key := UserStyleSite(site)
	if key == "" {
		return ErrUserStyleSite
	}
	text = normalizeStyle(text)
	if len(text) > MaxUserStyleBytes || !utf8.ValidString(text) {
		return ErrUserStyleTooLarge
	}
	s.styles.mu.Lock()
	if s.styles.m[key] == text {
		s.styles.mu.Unlock()
		return nil
	}
	if text == "" {
		delete(s.styles.m, key)
	} else {
		if _, had := s.styles.m[key]; !had && len(s.styles.m) >= MaxUserStyleSites {
			s.styles.mu.Unlock()
			return ErrTooManyUserStyles
		}
		if s.styles.m == nil {
			s.styles.m = map[string]string{}
		}
		s.styles.m[key] = text
	}
	err := s.saveUserStylesLocked()
	s.styles.mu.Unlock()
	s.notifyStyles()
	return err
}

// ImportUserStyles adds styles (untrusted: validated and bounded), or
// with replace makes them the only ones, and returns how many were
// stored (profile backups).
func (s *Service) ImportUserStyles(styles map[string]string, replace bool) (int, error) {
	in := sanitizeUserStyles(styles)
	s.styles.mu.Lock()
	if replace || s.styles.m == nil {
		s.styles.m = make(map[string]string, len(in))
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	n := 0
	for _, k := range keys {
		if _, had := s.styles.m[k]; !had && len(s.styles.m) >= MaxUserStyleSites {
			continue
		}
		s.styles.m[k] = in[k]
		n++
	}
	err := s.saveUserStylesLocked()
	s.styles.mu.Unlock()
	s.notifyStyles()
	return n, err
}

// UserStyleSheet returns the parsed user style for a document host (nil
// if its site has none) and the styles' generation. Sheets are parsed
// once per change and shared: callers must not modify them.
func (s *Service) UserStyleSheet(host string) (*css.Stylesheet, uint64) {
	s.styles.mu.Lock()
	defer s.styles.mu.Unlock()
	gen := s.styles.gen.Load()
	if len(s.styles.m) == 0 {
		return nil, gen
	}
	site := UserStyleSite(host)
	text, ok := s.styles.m[site]
	if !ok {
		return nil, gen
	}
	if sh := s.styles.sheet[site]; sh != nil {
		return sh, gen
	}
	sh := css.ParseStylesheet(text, "", css.OriginUser)
	if s.styles.sheet == nil {
		s.styles.sheet = map[string]*css.Stylesheet{}
	}
	if len(s.styles.sheet) >= 64 {
		clear(s.styles.sheet)
	}
	s.styles.sheet[site] = sh
	return sh, gen
}

// ---------------------------------------------------------------------------
// Checking a user style (the editor shows the problems)

// CSSIssue is a problem found in a user style.
type CSSIssue struct {
	Line    int    // 1-based
	Text    string // the rule or declaration, shortened
	Message string
}

const maxCSSIssues = 100

// CheckUserCSS reports the parts of a style sheet the browser does not
// use: rules with syntax errors, unknown properties and invalid values,
// @import (not loaded for user styles). Bounded work: the text is at
// most MaxUserStyleBytes for stored styles.
func CheckUserCSS(text string) []CSSIssue {
	if len(text) > MaxUserStyleBytes {
		return []CSSIssue{{Line: 1, Message: "The style is larger than " + strconv.Itoa(MaxUserStyleBytes>>10) + " KiB."}}
	}
	var out []CSSIssue
	for _, ch := range splitTopLevel(text) {
		if len(out) >= maxCSSIssues {
			break
		}
		src := text[ch.start:ch.end]
		sh := css.ParseStylesheet(src, "", css.OriginUser)
		switch {
		case ch.unclosed:
			out = append(out, CSSIssue{Line: ch.line, Text: shorten(src), Message: "Missing closing brace: everything after this line is part of this rule."})
		case len(sh.Rules) == 0 || sh.Errors > 0:
			msg := "Syntax error: this rule is ignored."
			if len(sh.Rules) > 0 {
				msg = "Syntax error: part of this rule is ignored."
			}
			out = append(out, CSSIssue{Line: ch.line, Text: shorten(src), Message: msg})
		}
		cur := &cssCursor{src: src, line: ch.line}
		for _, r := range sh.Rules {
			out = checkRule(out, r, cur, 0)
		}
	}
	if len(out) > maxCSSIssues {
		out = out[:maxCSSIssues]
	}
	return out
}

// cssCursor walks a chunk's source in step with its parsed
// declarations (which come in source order) to find their lines.
type cssCursor struct {
	src  string
	pos  int
	line int // line of src[pos]
}

// lineOf advances to the next occurrence of name and returns its line.
// A name not found as written (escapes) stops the search: every later
// declaration gets the current line.
func (c *cssCursor) lineOf(name string) int {
	at := indexFold(c.src[c.pos:], name)
	if at < 0 {
		c.pos = len(c.src)
		return c.line
	}
	c.line += strings.Count(c.src[c.pos:c.pos+at], "\n")
	c.pos += at + len(name)
	return c.line
}

func checkRule(out []CSSIssue, r css.Rule, cur *cssCursor, depth int) []CSSIssue {
	if depth > 16 || len(out) >= maxCSSIssues {
		return out
	}
	switch r := r.(type) {
	case *css.StyleRule:
		decls := r.Declarations()
		for i := range decls {
			d := &decls[i]
			l := cur.lineOf(d.Name)
			switch {
			case !css.IsKnownProperty(d.Name):
				out = append(out, CSSIssue{Line: l, Text: shorten(d.Name + ": " + d.ValueText()), Message: "Unknown property “" + d.Name + "”."})
			case !css.SupportsDeclaration(d.Name, d.Value):
				out = append(out, CSSIssue{Line: l, Text: shorten(d.Name + ": " + d.ValueText()), Message: "Invalid or unsupported value for “" + d.Name + "”."})
			}
		}
		for _, n := range r.Rules {
			out = checkRule(out, n, cur, depth+1)
		}
	case *css.MediaRule:
		for _, n := range r.Rules {
			out = checkRule(out, n, cur, depth+1)
		}
	case *css.SupportsRule:
		for _, n := range r.Rules {
			out = checkRule(out, n, cur, depth+1)
		}
	case *css.LayerBlockRule:
		for _, n := range r.Rules {
			out = checkRule(out, n, cur, depth+1)
		}
	case *css.ImportRule:
		out = append(out, CSSIssue{Line: cur.line, Text: shorten(cur.src), Message: "@import is not loaded in site styles."})
	}
	return out
}

// indexFold finds sub in s ignoring ASCII case (the byte offsets of s
// are kept: property names are ASCII-lowercased by the parser).
func indexFold(s, sub string) int {
	if sub == "" || len(sub) > len(s) {
		return -1
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		j := 0
		for j < len(sub) && lowerASCIIByte(s[i+j]) == lowerASCIIByte(sub[j]) {
			j++
		}
		if j == len(sub) {
			return i
		}
	}
	return -1
}

func lowerASCIIByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func shorten(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:117]
		for len(s) > 0 && !utf8.RuneStart(s[len(s)-1]) {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0xC0 {
			s = s[:len(s)-1]
		}
		s += "…"
	}
	return s
}

type cssChunk struct {
	start, end int
	line       int
	unclosed   bool
}

// splitTopLevel splits a style sheet into its top-level rules: a chunk
// ends at the "}" closing its first block, or at a ";" outside blocks
// (at-statements). Comments and strings are skipped. Whitespace- and
// comment-only chunks are dropped.
func splitTopLevel(t string) []cssChunk {
	var out []cssChunk
	start, line, startLine := 0, 1, 1
	depth := 0
	emit := func(end int, unclosed bool) {
		if hasCSSContent(t[start:end]) {
			out = append(out, cssChunk{start: start, end: end, line: startLine, unclosed: unclosed})
		}
		start = end
		startLine = line
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch c {
		case '\n':
			line++
			if depth == 0 && !hasCSSContent(t[start:i]) {
				start, startLine = i+1, line
			}
		case '/':
			if i+1 < len(t) && t[i+1] == '*' {
				end := strings.Index(t[i+2:], "*/")
				if end < 0 {
					end = len(t) - i - 2
				}
				line += strings.Count(t[i:i+2+end], "\n")
				i += end + 3
				if i >= len(t) {
					i = len(t) - 1
				}
			}
		case '"', '\'':
			for i++; i < len(t) && t[i] != c && t[i] != '\n'; i++ {
				if t[i] == '\\' {
					i++
				}
			}
			if i < len(t) && t[i] == '\n' {
				line++
			}
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					emit(i+1, false)
				}
			} else {
				emit(i+1, false) // a stray brace: its own (bad) chunk
			}
		case ';':
			if depth == 0 {
				emit(i+1, false)
			}
		}
	}
	if start < len(t) {
		emit(len(t), depth > 0)
	}
	return out
}

// hasCSSContent reports whether s holds more than whitespace and
// comments.
func hasCSSContent(s string) bool {
	for {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "/*") {
			return s != ""
		}
		end := strings.Index(s[2:], "*/")
		if end < 0 {
			return false
		}
		s = s[end+4:]
	}
}
