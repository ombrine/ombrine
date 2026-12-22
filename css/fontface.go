package css

import (
	"math"
	"strings"
	"sync"
)

// makeFontFace decodes @font-face descriptors. A rule without a valid
// font-family or src is still returned (so CSSOM can see it) but has no
// sources and is ignored by font loading.
func (p *parser) makeFontFace(decls []Declaration) Rule {
	base := ""
	if p.sheet != nil {
		base = p.sheet.BaseURL
	}
	return buildFontFace(decls, base)
}

func buildFontFace(decls []Declaration, base string) *FontFaceRule {
	r := newFontFaceRule(base)
	r.Decls = decls
	for i := range decls {
		d := &decls[i]
		applyFontFaceDesc(r, asciiLower(d.Name), d.Value, base)
	}
	return r
}

func newFontFaceRule(base string) *FontFaceRule {
	return &FontFaceRule{WeightMin: 400, WeightMax: 400, StretchMin: 100, StretchMax: 100,
		Style: FontStyle{Kind: FontStyleKindNormal}, Display: "auto", BaseURL: base,
		SizeAdjust: 1, AscentOverride: -1, DescentOverride: -1, LineGapOverride: -1}
}

// applyFontFaceDesc decodes one descriptor into r; it reports whether the
// value was valid (invalid values leave r unchanged).
func applyFontFaceDesc(r *FontFaceRule, name string, value []ComponentValue, base string) bool {
	v := trimWS(value)
	cur := &vcur{v: v, base: base}
	switch name {
	case "font-family":
		if fams, ok := listP(fontFamilyItem)(cur); ok && cur.done() {
			if l := fams.([]string); len(l) == 1 {
				r.Family = l[0]
				return true
			}
		}
	case "src":
		srcs := parseFontSrc(v, base)
		r.Sources = srcs
		return len(srcs) > 0
	case "font-weight":
		lo, hi, ok := rangePair(cur, func(c *vcur) (float64, bool) {
			if k, ok := c.keyword("normal", "bold"); ok {
				if k == "bold" {
					return 700, true
				}
				return 400, true
			}
			if _, ok := c.keyword("auto"); ok {
				return 400, true
			}
			n, ok := parseNumberCV(c.peek())
			if !ok || n < 1 || n > 1000 {
				return 0, false
			}
			c.i++
			return n, true
		})
		if ok {
			r.WeightMin, r.WeightMax = lo, hi
			return true
		}
	case "font-stretch", "font-width":
		lo, hi, ok := rangePair(cur, func(c *vcur) (float64, bool) {
			if _, ok := c.keyword("auto"); ok {
				return 100, true
			}
			return fontStretchItem(c, false)
		})
		if ok {
			r.StretchMin, r.StretchMax = lo, hi
			return true
		}
	case "font-style":
		if _, ok := cur.keyword("auto"); ok && cur.done() {
			r.Style = FontStyle{Kind: FontStyleKindNormal}
			return true
		}
		if fs, ok := fontStyleItem(cur); ok {
			// "oblique a b" ranges: keep the first angle
			if !cur.done() && fs.Kind == FontStyleKindOblique {
				if _, ok := parseAngleCV(cur.peek(), false); ok {
					cur.i++
				}
			}
			if cur.done() {
				r.Style = fs
				return true
			}
		}
	case "unicode-range":
		if ur := parseUnicodeRanges(rawText(value)); len(ur) > 0 {
			r.UnicodeRange = ur
			return true
		}
	case "font-display":
		if k, ok := cur.keyword("auto", "block", "swap", "fallback", "optional"); ok && cur.done() {
			r.Display = k
			return true
		}
	case "font-feature-settings", "font-variation-settings":
		variation := name == "font-variation-settings"
		if f, ok := fontFeatureP(variation)(cur); ok && cur.done() {
			l := f.([]FontFeature)
			if len(l) > 64 {
				l = l[:64]
			}
			if variation {
				r.VariationSettings = l
			} else {
				r.FeatureSettings = l
			}
			return true
		}
	case "size-adjust":
		if c := cur.peek(); c != nil && c.Type == PercentageToken && c.Num >= 0 && !math.IsInf(c.Num, 0) {
			cur.i++
			if cur.done() {
				r.SizeAdjust = c.Num / 100
				return true
			}
		}
	case "ascent-override", "descent-override", "line-gap-override":
		// [ normal | <percentage [0,∞]> ]{1,2}: the second value is for
		// vertical text (unsupported), only the first is kept
		val, ok := 0.0, false
		for n := 0; n < 2 && !cur.done(); n++ {
			var x float64
			if _, k := cur.keyword("normal"); k {
				x = -1
			} else if c := cur.peek(); c != nil && c.Type == PercentageToken && c.Num >= 0 && !math.IsInf(c.Num, 0) {
				cur.i++
				x = c.Num / 100
			} else {
				return false
			}
			if n == 0 {
				val, ok = x, true
			}
		}
		if ok && cur.done() {
			switch name {
			case "ascent-override":
				r.AscentOverride = val
			case "descent-override":
				r.DescentOverride = val
			default:
				r.LineGapOverride = val
			}
			return true
		}
	}
	return false
}

// FontFaceDescriptors lists the descriptors of the CSS Font Loading API
// FontFaceDescriptors dictionary with their CSS names and defaults (the
// values the FontFace attributes report when not given).
var FontFaceDescriptors = []struct{ Attr, Name, Default string }{
	{"style", "font-style", "normal"},
	{"weight", "font-weight", "normal"},
	{"stretch", "font-stretch", "normal"},
	{"unicodeRange", "unicode-range", "U+0-10FFFF"},
	{"featureSettings", "font-feature-settings", "normal"},
	{"variationSettings", "font-variation-settings", "normal"},
	{"display", "font-display", "auto"},
	{"ascentOverride", "ascent-override", "normal"},
	{"descentOverride", "descent-override", "normal"},
	{"lineGapOverride", "line-gap-override", "normal"},
	{"sizeAdjust", "size-adjust", "100%"},
}

// maxDescriptorInput bounds descriptor strings from script.
const maxDescriptorInput = 8192

// descriptorTokens tokenizes a descriptor value given by script; ok is
// false for values that could not be one declaration value (blocks,
// semicolons, !important, CSS-wide keywords, substitution functions).
func descriptorTokens(value string) ([]ComponentValue, bool) {
	if len(value) > maxDescriptorInput {
		return nil, false
	}
	for _, t := range Tokenize(value) {
		switch t.Type {
		case SemicolonToken, LeftBraceToken, RightBraceToken, BadStringToken, BadURLToken:
			return nil, false
		case DelimToken:
			if t.Delim('!') {
				return nil, false
			}
		case FunctionToken:
			switch asciiLower(t.Value) {
			case "var", "env", "attr":
				return nil, false
			}
		case IdentToken:
			switch asciiLower(t.Value) {
			case "inherit", "initial", "unset", "revert", "revert-layer", "default":
				return nil, false
			}
		}
	}
	return ParseComponentValues(value), true
}

// SetFontFaceDescriptor parses value as the @font-face descriptor name
// (e.g. "font-weight", "src") and stores it in r, also replacing the
// declaration in r.Decls. It reports whether the value was valid; invalid
// values leave r unchanged.
func SetFontFaceDescriptor(r *FontFaceRule, name, value string) bool {
	cv, ok := descriptorTokens(value)
	if !ok || r == nil {
		return false
	}
	name = asciiLower(name)
	if name == "font-family" {
		// FontFace family strings are family names, not CSS values
		fam := strings.TrimSpace(value)
		if len(fam) >= 2 && (fam[0] == '"' || fam[0] == '\'') && fam[len(fam)-1] == fam[0] {
			fam = fam[1 : len(fam)-1]
		}
		if fam == "" {
			return false
		}
		r.Family = fam
	} else {
		tmp := *r
		if !applyFontFaceDesc(&tmp, name, cv, r.BaseURL) {
			return false
		}
		decls := r.Decls
		*r = tmp
		r.Decls = decls
	}
	d := Declaration{Name: name, Value: trimWS(cv)}
	for i := range r.Decls {
		if r.Decls[i].Name == name {
			r.Decls[i] = d
			return true
		}
	}
	r.Decls = append(r.Decls, d)
	return true
}

// DescriptorText returns the serialized value of descriptor name as
// declared in the rule (ok=false when absent).
func (r *FontFaceRule) DescriptorText(name string) (string, bool) {
	if r == nil {
		return "", false
	}
	name = asciiLower(name)
	for i := len(r.Decls) - 1; i >= 0; i-- {
		if r.Decls[i].Name == name {
			return SerializeValue(trimWS(r.Decls[i].Value)), true
		}
	}
	return "", false
}

// Clone returns a copy of r that can be modified independently.
func (r *FontFaceRule) Clone() *FontFaceRule {
	c := *r
	c.Decls = append([]Declaration(nil), r.Decls...)
	c.Sources = append([]FontSource(nil), r.Sources...)
	c.UnicodeRange = append([]UnicodeRange(nil), r.UnicodeRange...)
	c.FeatureSettings = append([]FontFeature(nil), r.FeatureSettings...)
	c.VariationSettings = append([]FontFeature(nil), r.VariationSettings...)
	return &c
}

// NewFontFaceRule returns a face with the given family and initial
// descriptors (for FontFace objects created by script); descriptors are
// set with SetFontFaceDescriptor.
func NewFontFaceRule(family, base string) *FontFaceRule {
	r := newFontFaceRule(base)
	SetFontFaceDescriptor(r, "font-family", family)
	return r
}

// ParseFontSources parses a src descriptor value given as a string (the
// FontFace constructor); nil if it has no valid entry.
func ParseFontSources(value, base string) []FontSource {
	cv, ok := descriptorTokens(value)
	if !ok {
		return nil
	}
	return parseFontSrc(trimWS(cv), base)
}

// FontQuery is a parsed CSS font shorthand (document.fonts.load/check).
type FontQuery struct {
	Families []string
	Weight   float64
	Stretch  float64
	Style    FontStyle
	Size     float64
}

// ParseFontQuery parses a CSS font shorthand value as the CSS Font
// Loading API does (CSS-wide keywords and var() are syntax errors;
// relative sizes resolve against 16px).
func ParseFontQuery(value string) (FontQuery, bool) {
	if _, ok := descriptorTokens(value); !ok || strings.TrimSpace(value) == "" {
		return FontQuery{}, false
	}
	blk := ParseDeclarationBlock("font: " + value)
	if blk.Length() == 0 {
		return FontQuery{}, false
	}
	fontQueryMu.Lock()
	defer fontQueryMu.Unlock()
	if fontQueryEngine == nil {
		fontQueryEngine = NewEngine(nil)
	}
	cs := fontQueryEngine.Compute(queryElem{}, blk.Declarations(), InitialStyle(), PseudoNone)
	if cs == nil || len(cs.FontFamily) == 0 {
		return FontQuery{}, false
	}
	return FontQuery{Families: append([]string(nil), cs.FontFamily...), Weight: cs.FontWeight,
		Stretch: cs.FontStretch, Style: cs.FontStyle, Size: cs.FontSize}, true
}

var (
	fontQueryMu     sync.Mutex
	fontQueryEngine *Engine
)

// queryElem is a minimal Element for computing a font query.
type queryElem struct{}

func (queryElem) LocalName() string           { return "span" }
func (queryElem) Namespace() string           { return "http://www.w3.org/1999/xhtml" }
func (queryElem) ID() string                  { return "" }
func (queryElem) HasClass(string) bool        { return false }
func (queryElem) Attr(string) (string, bool)  { return "", false }
func (queryElem) Parent() Element             { return nil }
func (queryElem) PrevElementSibling() Element { return nil }
func (queryElem) NextElementSibling() Element { return nil }
func (queryElem) FirstElementChild() Element  { return nil }
func (queryElem) LastElementChild() Element   { return nil }
func (queryElem) IsRoot() bool                { return false }
func (queryElem) IsEmpty() bool               { return true }
func (queryElem) State(ElementState) bool     { return false }
func (queryElem) Lang() string                { return "" }

func rangePair(c *vcur, item func(*vcur) (float64, bool)) (float64, float64, bool) {
	lo, ok := item(c)
	if !ok {
		return 0, 0, false
	}
	hi := lo
	if !c.done() {
		if hi, ok = item(c); !ok {
			return 0, 0, false
		}
	}
	if !c.done() {
		return 0, 0, false
	}
	if hi < lo {
		lo, hi = hi, lo
	}
	return lo, hi, true
}

// parseFontSrc parses the src descriptor; invalid entries are skipped.
func parseFontSrc(v []ComponentValue, base string) []FontSource {
	var out []FontSource
	for _, part := range splitCommas(v) {
		part = trimWS(part)
		if len(part) == 0 {
			continue
		}
		c := &vcur{v: part, base: base}
		var src FontSource
		first := c.peek()
		switch {
		case first.IsFunction("local"):
			c.i++
			args := trimWS(first.Children)
			if len(args) == 1 && args[0].Type == StringToken {
				src.Local = args[0].Value
			} else {
				var names []string
				okNames := true
				for _, a := range args {
					switch a.Type {
					case IdentToken:
						names = append(names, a.Value)
					case WhitespaceToken:
					default:
						okNames = false
					}
				}
				if !okNames || len(names) == 0 {
					continue
				}
				src.Local = strings.Join(names, " ")
			}
		default:
			u, ok := urlItem(c)
			if !ok {
				continue
			}
			src.URL = u
		}
		valid := true
		for !c.done() {
			f := c.next()
			switch {
			case f.IsFunction("format"):
				args := trimWS(f.Children)
				if len(args) >= 1 && (args[0].Type == StringToken || args[0].Type == IdentToken) {
					src.Format = asciiLower(args[0].Value)
				} else {
					valid = false
				}
			case f.IsFunction("tech"):
				for _, a := range trimWS(f.Children) {
					if a.Type == IdentToken {
						src.Tech = append(src.Tech, asciiLower(a.Value))
					}
				}
			default:
				valid = false
			}
		}
		if !valid || (src.URL == "" && src.Local == "") {
			continue
		}
		out = append(out, src)
		if len(out) > 64 {
			break
		}
	}
	return out
}

// parseUnicodeRanges parses a unicode-range descriptor value.
func parseUnicodeRanges(s string) []UnicodeRange {
	t := NewTokenizerOpts(s, TokenizerOptions{UnicodeRange: true})
	var out []UnicodeRange
	expectComma := false
	for n := 0; n < 10000; n++ {
		tok := t.Next()
		switch tok.Type {
		case EOFToken:
			return out
		case WhitespaceToken:
		case CommaToken:
			if !expectComma {
				return nil
			}
			expectComma = false
		case UnicodeRangeToken:
			if expectComma || tok.RangeStart > tok.RangeEnd || tok.RangeEnd > 0x10FFFF {
				return nil
			}
			out = append(out, UnicodeRange{Lo: tok.RangeStart, Hi: tok.RangeEnd})
			expectComma = true
		default:
			return nil
		}
	}
	return out
}

// rawText concatenates token representations without the separating
// comments SerializeValue inserts (for re-tokenizing with other options).
func rawText(v []ComponentValue) string {
	var b strings.Builder
	var walk func(v []ComponentValue, depth int)
	walk = func(v []ComponentValue, depth int) {
		if depth > maxCVDepth {
			return
		}
		for i := range v {
			v[i].Token.write(&b)
			switch v[i].Type {
			case FunctionToken, LeftParenToken, LeftBracketToken, LeftBraceToken:
				walk(v[i].Children, depth+1)
				closer := Token{Type: mirror(v[i].Type)}
				closer.write(&b)
			}
		}
	}
	walk(v, 0)
	return b.String()
}
