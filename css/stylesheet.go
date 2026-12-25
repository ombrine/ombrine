package css

import (
	"strings"
	"sync"
	"sync/atomic"
)

// Origin is the cascade origin of a stylesheet.
type Origin uint8

const (
	OriginUA Origin = iota
	OriginUser
	OriginAuthor
)

func (o Origin) String() string {
	switch o {
	case OriginUA:
		return "user-agent"
	case OriginUser:
		return "user"
	}
	return "author"
}

// ComponentValue is a preserved token, a function (Type == FunctionToken,
// Value = name, Children = arguments) or a simple block (Type ==
// LeftParenToken/LeftBracketToken/LeftBraceToken, Children = contents).
type ComponentValue struct {
	Token
	Children []ComponentValue
}

// IsFunction reports whether cv is a function with the given name (ASCII
// case-insensitive).
func (cv *ComponentValue) IsFunction(name string) bool {
	return cv.Type == FunctionToken && strings.EqualFold(cv.Value, name)
}

// Declaration is a property declaration "name: value [!important]".
type Declaration struct {
	// Name is ASCII-lowercased, except custom property names (--x) which are
	// case-sensitive and kept as written.
	Name      string
	Value     []ComponentValue
	Important bool

	compiled []propDecl // cached parse result (nil = not compiled / invalid)
	valid    int8       // 0 unknown, 1 valid, -1 invalid
}

// ValueText returns the serialized value.
func (d *Declaration) ValueText() string { return SerializeValue(d.Value) }

// String serializes the declaration as "name: value[ !important]".
func (d *Declaration) String() string {
	var b strings.Builder
	writeIdent(&b, d.Name)
	b.WriteString(": ")
	b.WriteString(SerializeValue(d.Value))
	if d.Important {
		b.WriteString(" !important")
	}
	return b.String()
}

// RuleType distinguishes rule kinds (values follow CSSOM CSSRule.type where
// one exists).
type RuleType int

const (
	StyleRuleType          RuleType = 1
	ImportRuleType         RuleType = 3
	MediaRuleType          RuleType = 4
	FontFaceRuleType       RuleType = 5
	PageRuleType           RuleType = 6
	KeyframesRuleType      RuleType = 7
	KeyframeRuleType       RuleType = 8
	NamespaceRuleType      RuleType = 10
	CounterStyleRuleType   RuleType = 11
	SupportsRuleType       RuleType = 12
	LayerBlockRuleType     RuleType = 16
	LayerStatementRuleType RuleType = 17
	ContainerRuleType      RuleType = 18
	ScopeRuleType          RuleType = 19
	StartingStyleRuleType  RuleType = 20
	PropertyRuleType       RuleType = 21
	NestedDeclarationsType RuleType = 22
	PositionTryRuleType    RuleType = 23
	UnknownAtRuleType      RuleType = 100
)

// Rule is any CSS rule.
type Rule interface {
	Type() RuleType
	CSSText() string
}

// StyleRule is a qualified rule with a selector list.
type StyleRule struct {
	SelectorText string
	Selectors    SelectorList // resolved against parent rule for nesting
	// Decls holds the declarations of a rule that keeps them parsed. It
	// is nil for a rule that keeps their source text instead (lazyDecls:
	// rules of author and user sheets): read the declarations of any
	// rule with Declarations, and count them with NumDeclarations.
	Decls  []Declaration
	Rules  []Rule // nested rules (CSS Nesting)
	Parent *StyleRule
	parsed []propDecl
	lazy   lazyDecls
}

// lazyDecls defers compiling a rule's declarations to the first time the
// rule matches an element (most rules of a large sheet never match, and
// compiling is about 40% of parsing). base is the sheet's base URL.
//
// src, when not empty, is the source text of the declarations (n of
// them), kept in place of the rule's Decls: a declaration costs about 300
// bytes as component values, and a large sheet has several of them for
// each of its tens of thousands of rules, nearly all read only once (when
// compiled) or never. The text parses back to the same declarations
// (parseDeclRun; parser.setRuleDecls says when it is used). names holds
// the names of those declarations, each followed by a NUL, so that a
// reader of the names alone (EachDeclarationName) parses nothing; it is
// shared between the rules of a sheet with the same names.
type lazyDecls struct {
	pending atomic.Bool // parsed not compiled yet
	n       uint32
	base    string
	src     string
	names   string
}

// eachName calls fn with the name of every declaration of decls(ds), in
// source order.
func (l *lazyDecls) eachName(ds []Declaration, fn func(name string)) {
	if ds == nil && l.src != "" && l.names != "" {
		for s := l.names; s != ""; {
			i := strings.IndexByte(s, 0)
			if i < 0 {
				break
			}
			fn(s[:i])
			s = s[i+1:]
		}
		return
	}
	ds = l.decls(ds)
	for i := range ds {
		fn(ds[i].Name)
	}
}

// decls returns the declarations: ds, the owner's Decls, or when that is
// nil the ones parsed from the kept source text (a new slice every call).
func (l *lazyDecls) decls(ds []Declaration) []Declaration {
	if ds == nil && l.src != "" {
		return parseDeclRun(l.src)
	}
	return ds
}

// count is len(l.decls(ds)) without parsing.
func (l *lazyDecls) count(ds []Declaration) int {
	if ds == nil && l.src != "" {
		return int(l.n)
	}
	return len(ds)
}

// lazyMu serializes lazy compiles (author sheets belong to one page, but
// a sheet must stay safe to read from several goroutines).
var lazyMu sync.Mutex

// compiledDecls returns the compiled declarations of ds (memoized in
// *parsed), compiling them first if l is pending.
func (l *lazyDecls) compiled(parsed *[]propDecl, ds []Declaration) []propDecl {
	if !l.pending.Load() {
		return *parsed
	}
	lazyMu.Lock()
	defer lazyMu.Unlock()
	if l.pending.Load() {
		*parsed = compileDeclsBase(l.decls(ds), l.base)
		l.pending.Store(false)
	}
	return *parsed
}

func (r *StyleRule) compiledDecls() []propDecl { return r.lazy.compiled(&r.parsed, r.Decls) }

// Declarations returns the declarations of the rule, in source order. The
// slice must not be modified; it may be a new one on every call (see
// Decls).
func (r *StyleRule) Declarations() []Declaration { return r.lazy.decls(r.Decls) }

// NumDeclarations is len(r.Declarations()), without building them.
func (r *StyleRule) NumDeclarations() int { return r.lazy.count(r.Decls) }

// EachDeclarationName calls fn with the property name of every declaration
// of the rule, in source order, without building the declarations: the
// reader for code that only needs to know which properties a rule sets.
func (r *StyleRule) EachDeclarationName(fn func(name string)) { r.lazy.eachName(r.Decls, fn) }

func (r *StyleRule) Type() RuleType { return StyleRuleType }
func (r *StyleRule) CSSText() string {
	var b strings.Builder
	b.WriteString(r.SelectorText)
	b.WriteString(" {")
	body := serializeDecls(r.Declarations())
	if body != "" {
		b.WriteString(" ")
		b.WriteString(body)
	}
	for _, c := range r.Rules {
		b.WriteString(" ")
		b.WriteString(c.CSSText())
	}
	b.WriteString(" }")
	return b.String()
}

// NestedDeclarationsRule holds declarations that follow nested rules inside
// a style rule; they apply with the parent's selectors.
type NestedDeclarationsRule struct {
	// Decls: as StyleRule.Decls (nil when the source text is kept; use
	// Declarations).
	Decls  []Declaration
	Parent *StyleRule
	parsed []propDecl
	lazy   lazyDecls
}

func (r *NestedDeclarationsRule) compiledDecls() []propDecl {
	return r.lazy.compiled(&r.parsed, r.Decls)
}

// Declarations returns the declarations of the rule (see
// StyleRule.Declarations).
func (r *NestedDeclarationsRule) Declarations() []Declaration { return r.lazy.decls(r.Decls) }

// NumDeclarations is len(r.Declarations()), without building them.
func (r *NestedDeclarationsRule) NumDeclarations() int { return r.lazy.count(r.Decls) }

// EachDeclarationName: as StyleRule.EachDeclarationName.
func (r *NestedDeclarationsRule) EachDeclarationName(fn func(name string)) {
	r.lazy.eachName(r.Decls, fn)
}

func (r *NestedDeclarationsRule) Type() RuleType  { return NestedDeclarationsType }
func (r *NestedDeclarationsRule) CSSText() string { return serializeDecls(r.Declarations()) }

func serializeDecls(ds []Declaration) string {
	var parts []string
	for i := range ds {
		parts = append(parts, ds[i].String()+";")
	}
	return strings.Join(parts, " ")
}

// MediaRule is @media.
type MediaRule struct {
	Media MediaQueryList
	Rules []Rule
}

func (r *MediaRule) Type() RuleType { return MediaRuleType }
func (r *MediaRule) CSSText() string {
	return "@media " + r.Media.String() + " {" + rulesText(r.Rules) + "}"
}

func rulesText(rs []Rule) string {
	var b strings.Builder
	for _, c := range rs {
		b.WriteString("\n  ")
		b.WriteString(c.CSSText())
	}
	b.WriteString("\n")
	return b.String()
}

// SupportsRule is @supports.
type SupportsRule struct {
	ConditionText string
	Condition     *SupportsCondition
	Rules         []Rule
}

func (r *SupportsRule) Type() RuleType { return SupportsRuleType }
func (r *SupportsRule) CSSText() string {
	return "@supports " + r.ConditionText + " {" + rulesText(r.Rules) + "}"
}

// ImportRule is @import. The loader resolves URL (already absolute when a
// base URL was given) and stores the fetched sheet in Sheet.
type ImportRule struct {
	Href         string // as written
	URL          string // resolved against the sheet's base URL
	Media        MediaQueryList
	HasLayer     bool
	Layer        []string // nil with HasLayer => anonymous layer
	Supports     *SupportsCondition
	SupportsText string
	Sheet        *Stylesheet
}

func serializeLayerName(segs []string) string {
	var b strings.Builder
	for i, seg := range segs {
		if i > 0 {
			b.WriteByte('.')
		}
		writeIdent(&b, seg)
	}
	return b.String()
}

func (r *ImportRule) Type() RuleType { return ImportRuleType }
func (r *ImportRule) CSSText() string {
	s := "@import url(" + SerializeString(r.Href) + ")"
	if r.HasLayer {
		if r.Layer == nil {
			s += " layer"
		} else {
			s += " layer(" + serializeLayerName(r.Layer) + ")"
		}
	}
	if r.Supports != nil {
		s += " supports(" + r.SupportsText + ")"
	}
	if len(r.Media) > 0 {
		s += " " + r.Media.String()
	}
	return s + ";"
}

// FontFaceRule is @font-face with its descriptors decoded.
type FontFaceRule struct {
	Decls        []Declaration
	Family       string
	Sources      []FontSource
	WeightMin    float64 // default 400 (normal)
	WeightMax    float64
	Style        FontStyle
	StretchMin   float64 // percent, default 100
	StretchMax   float64
	UnicodeRange []UnicodeRange // empty = all
	Display      string
	BaseURL      string
	// FeatureSettings / VariationSettings are the font-feature-settings
	// and font-variation-settings descriptors (nil = normal).
	FeatureSettings   []FontFeature
	VariationSettings []FontFeature
	// SizeAdjust is the size-adjust multiplier (1 = 100%).
	SizeAdjust float64
	// AscentOverride, DescentOverride and LineGapOverride are fractions
	// of the (size-adjusted) font size; negative means normal (the
	// font's own metric).
	AscentOverride, DescentOverride, LineGapOverride float64
}

// FontSource is one src entry: either a URL (with format hints) or local().
type FontSource struct {
	URL    string // resolved
	Local  string // local() font name
	Format string // format() hint, lowercased
	Tech   []string
}

// UnicodeRange is an inclusive code point range.
type UnicodeRange struct{ Lo, Hi rune }

func (r *FontFaceRule) Type() RuleType { return FontFaceRuleType }
func (r *FontFaceRule) CSSText() string {
	return "@font-face { " + serializeDecls(r.Decls) + " }"
}

// Covers reports whether the face's unicode-range includes r.
func (r *FontFaceRule) Covers(c rune) bool {
	if len(r.UnicodeRange) == 0 {
		return true
	}
	for _, u := range r.UnicodeRange {
		if c >= u.Lo && c <= u.Hi {
			return true
		}
	}
	return false
}

// KeyframesRule is @keyframes.
type KeyframesRule struct {
	Name      string
	Keyframes []*Keyframe
}

// Keyframe is one keyframe block; Offsets are in [0,1].
type Keyframe struct {
	KeyText string
	Offsets []float64
	Decls   []Declaration
	parsed  []propDecl
}

func (r *KeyframesRule) Type() RuleType { return KeyframesRuleType }
func (r *KeyframesRule) CSSText() string {
	var b strings.Builder
	b.WriteString("@keyframes ")
	writeIdent(&b, r.Name)
	b.WriteString(" {")
	for _, k := range r.Keyframes {
		b.WriteString(" ")
		b.WriteString(k.CSSText())
	}
	b.WriteString(" }")
	return b.String()
}
func (k *Keyframe) Type() RuleType { return KeyframeRuleType }
func (k *Keyframe) CSSText() string {
	return k.KeyText + " { " + serializeDecls(k.Decls) + " }"
}

// PageRule is @page (margin boxes are ignored).
type PageRule struct {
	Selector string
	Decls    []Declaration
}

func (r *PageRule) Type() RuleType { return PageRuleType }
func (r *PageRule) CSSText() string {
	s := "@page "
	if r.Selector != "" {
		s += r.Selector + " "
	}
	return s + "{ " + serializeDecls(r.Decls) + " }"
}

// LayerBlockRule is "@layer name { ... }". Name nil means anonymous.
type LayerBlockRule struct {
	Name  []string
	Rules []Rule
}

func (r *LayerBlockRule) Type() RuleType { return LayerBlockRuleType }
func (r *LayerBlockRule) CSSText() string {
	s := "@layer "
	if r.Name != nil {
		s += serializeLayerName(r.Name) + " "
	}
	return s + "{" + rulesText(r.Rules) + "}"
}

// LayerStatementRule is "@layer a, b.c;".
type LayerStatementRule struct {
	Names [][]string
}

func (r *LayerStatementRule) Type() RuleType { return LayerStatementRuleType }
func (r *LayerStatementRule) CSSText() string {
	var parts []string
	for _, n := range r.Names {
		parts = append(parts, serializeLayerName(n))
	}
	return "@layer " + strings.Join(parts, ", ") + ";"
}

// ContainerRule is @container. The condition is evaluated by the
// Engine.ContainerQuery hook (layout-dependent); without one it never applies.
type ContainerRule struct {
	Name          string
	ConditionText string
	Condition     *MediaCondition // size features use media-feature syntax
	Rules         []Rule
}

func (r *ContainerRule) Type() RuleType { return ContainerRuleType }
func (r *ContainerRule) CSSText() string {
	s := "@container "
	if r.Name != "" {
		s += SerializeIdent(r.Name) + " "
	}
	return s + r.ConditionText + " {" + rulesText(r.Rules) + "}"
}

// ScopeRule is @scope (<root>) [to (<limit>)].
type ScopeRule struct {
	RootText, LimitText string
	Root, Limit         SelectorList // Root nil => parent element of the owner node (treated as :root)
	Rules               []Rule
}

func (r *ScopeRule) Type() RuleType { return ScopeRuleType }
func (r *ScopeRule) CSSText() string {
	s := "@scope"
	if r.RootText != "" {
		s += " (" + r.RootText + ")"
	}
	if r.LimitText != "" {
		s += " to (" + r.LimitText + ")"
	}
	return s + " {" + rulesText(r.Rules) + "}"
}

// StartingStyleRule is @starting-style (stored; not applied by the cascade).
type StartingStyleRule struct{ Rules []Rule }

func (r *StartingStyleRule) Type() RuleType { return StartingStyleRuleType }
func (r *StartingStyleRule) CSSText() string {
	return "@starting-style {" + rulesText(r.Rules) + "}"
}

// NamespaceRule is @namespace.
type NamespaceRule struct{ Prefix, URI string }

func (r *NamespaceRule) Type() RuleType { return NamespaceRuleType }
func (r *NamespaceRule) CSSText() string {
	s := "@namespace "
	if r.Prefix != "" {
		s += SerializeIdent(r.Prefix) + " "
	}
	return s + "url(" + SerializeString(r.URI) + ");"
}

// PropertyRule is @property (registered custom property).
type PropertyRule struct {
	Name         string
	Syntax       string
	Inherits     bool
	InitialValue []ComponentValue
	HasInitial   bool
}

func (r *PropertyRule) Type() RuleType { return PropertyRuleType }
func (r *PropertyRule) CSSText() string {
	s := "@property " + SerializeIdent(r.Name) + " { syntax: " + SerializeString(r.Syntax) + "; inherits: "
	if r.Inherits {
		s += "true"
	} else {
		s += "false"
	}
	s += ";"
	if r.HasInitial {
		s += " initial-value: " + SerializeValue(r.InitialValue) + ";"
	}
	return s + " }"
}

// CounterStyleRule is @counter-style (descriptors stored raw).
type CounterStyleRule struct {
	Name  string
	Decls []Declaration
}

func (r *CounterStyleRule) Type() RuleType { return CounterStyleRuleType }
func (r *CounterStyleRule) CSSText() string {
	return "@counter-style " + SerializeIdent(r.Name) + " { " + serializeDecls(r.Decls) + " }"
}

// UnknownAtRule preserves unrecognized at-rules.
type UnknownAtRule struct {
	Name     string
	Prelude  []ComponentValue
	Block    []ComponentValue
	HasBlock bool
}

func (r *UnknownAtRule) Type() RuleType { return UnknownAtRuleType }
func (r *UnknownAtRule) CSSText() string {
	s := "@" + SerializeIdent(r.Name)
	if p := SerializeValue(r.Prelude); p != "" {
		s += " " + p
	}
	if r.HasBlock {
		return s + " { " + SerializeValue(r.Block) + " }"
	}
	return s + ";"
}

// Stylesheet is a parsed style sheet.
type Stylesheet struct {
	Rules            []Rule
	BaseURL          string
	Origin           Origin
	Imports          []*ImportRule // in source order (also present in Rules)
	Namespaces       map[string]string
	DefaultNamespace string
	// Media restricts the whole sheet (e.g. <link media>); empty = all.
	Media    MediaQueryList
	Disabled bool
	// Errors counts recovered parse errors (diagnostics only).
	Errors int
}

// RegisterRule updates sheet metadata (Imports, Namespaces, DefaultNamespace)
// when a top-level rule parsed by ParseRule or ParseNestedRule is committed
// into Rules.
func (s *Stylesheet) RegisterRule(r Rule) {
	if s == nil || r == nil {
		return
	}
	switch r := r.(type) {
	case *ImportRule:
		s.Imports = append(s.Imports, r)
	case *NamespaceRule:
		if r.Prefix == "" {
			s.DefaultNamespace = r.URI
		} else {
			if s.Namespaces == nil {
				s.Namespaces = map[string]string{}
			}
			s.Namespaces[r.Prefix] = r.URI
		}
	}
}

// CSSText serializes the sheet.
func (s *Stylesheet) CSSText() string {
	var b strings.Builder
	for i, r := range s.Rules {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(r.CSSText())
	}
	return b.String()
}

// FontFaces returns all @font-face rules of the sheet (recursing into
// conditional rules whose conditions hold in env and into loaded imports).
func (s *Stylesheet) FontFaces(env *MediaEnv) []*FontFaceRule {
	var out []*FontFaceRule
	seen := map[*Stylesheet]bool{s: true} // imported sheets walked (cycles, shared DAGs)
	var walk func(rs []Rule, depth int)
	walk = func(rs []Rule, depth int) {
		if depth > maxRuleDepth {
			return
		}
		for _, r := range rs {
			switch r := r.(type) {
			case *FontFaceRule:
				out = append(out, r)
			case *MediaRule:
				if env == nil || r.Media.Matches(env) {
					walk(r.Rules, depth+1)
				}
			case *SupportsRule:
				if r.Condition.Eval() {
					walk(r.Rules, depth+1)
				}
			case *LayerBlockRule:
				walk(r.Rules, depth+1)
			case *ImportRule:
				if r.Sheet != nil && !seen[r.Sheet] && (env == nil || r.Media.Matches(env)) {
					seen[r.Sheet] = true
					walk(r.Sheet.Rules, depth+1)
				}
			}
		}
	}
	walk(s.Rules, 0)
	return out
}
