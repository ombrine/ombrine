package css

import "strings"

// SupportsKind is the node type of a SupportsCondition.
type SupportsKind uint8

const (
	SupportsDecl SupportsKind = iota
	SupportsSelector
	SupportsNot
	SupportsAnd
	SupportsOr
	SupportsFalse // general-enclosed / unknown feature
	SupportsTrue
)

// SupportsCondition is a parsed @supports condition.
type SupportsCondition struct {
	Kind      SupportsKind
	Args      []*SupportsCondition
	Property  string
	Value     []ComponentValue
	Important bool
	Selector  []ComponentValue
}

// ParseSupportsCondition parses an @supports condition (CSS.supports(cond)).
func ParseSupportsCondition(s string) (*SupportsCondition, bool) {
	return parseSupportsCondition(trimWS(ParseComponentValues(s)))
}

func parseSupportsCondition(v []ComponentValue) (*SupportsCondition, bool) {
	sp := &mqParser{v: trimWS(v)}
	c, ok := supportsCond(sp, 0)
	if !ok || !sp.done() {
		return nil, false
	}
	return c, true
}

func supportsCond(sp *mqParser, depth int) (*SupportsCondition, bool) {
	if depth > 32 {
		return nil, false
	}
	c := sp.peek()
	if c == nil {
		return nil, false
	}
	if c.Type == IdentToken && strings.EqualFold(c.Value, "not") {
		sp.i++
		in, ok := supportsInParens(sp, depth)
		if !ok {
			return nil, false
		}
		return &SupportsCondition{Kind: SupportsNot, Args: []*SupportsCondition{in}}, true
	}
	first, ok := supportsInParens(sp, depth)
	if !ok {
		return nil, false
	}
	args := []*SupportsCondition{first}
	var kind SupportsKind
	for {
		c := sp.peek()
		if c == nil || c.Type != IdentToken {
			break
		}
		k := asciiLower(c.Value)
		if k != "and" && k != "or" {
			break
		}
		nk := SupportsAnd
		if k == "or" {
			nk = SupportsOr
		}
		if len(args) > 1 && nk != kind {
			return nil, false
		}
		// "and"/"or" must be followed by whitespace
		kind = nk
		sp.i++
		n, ok := supportsInParens(sp, depth)
		if !ok {
			return nil, false
		}
		args = append(args, n)
	}
	if len(args) == 1 {
		return first, true
	}
	return &SupportsCondition{Kind: kind, Args: args}, true
}

func supportsInParens(sp *mqParser, depth int) (*SupportsCondition, bool) {
	c := sp.peek()
	if c == nil {
		return nil, false
	}
	sp.i++
	switch c.Type {
	case FunctionToken:
		switch asciiLower(c.Value) {
		case "selector":
			return &SupportsCondition{Kind: SupportsSelector, Selector: trimWS(c.Children)}, true
		case "font-format":
			a := trimWS(c.Children)
			if len(a) == 1 && a[0].Type == IdentToken {
				switch asciiLower(a[0].Value) {
				case "truetype", "opentype", "woff", "woff2", "collection":
					return &SupportsCondition{Kind: SupportsTrue}, true
				}
			}
			return &SupportsCondition{Kind: SupportsFalse}, true
		case "font-tech":
			return &SupportsCondition{Kind: SupportsFalse}, true
		}
		return &SupportsCondition{Kind: SupportsFalse}, true
	case LeftParenToken:
		inner := trimWS(c.Children)
		sub := &mqParser{v: inner}
		if f := sub.peek(); f != nil && (f.Type == LeftParenToken || f.Type == FunctionToken || (f.Type == IdentToken && strings.EqualFold(f.Value, "not"))) {
			if cond, ok := supportsCond(sub, depth+1); ok && sub.done() {
				return cond, true
			}
			return &SupportsCondition{Kind: SupportsFalse}, true
		}
		// declaration
		p := &parser{toks: tokensOf(inner)}
		d, ok := p.consumeDeclaration(false)
		if ok && p.peek().Type == EOFToken {
			return &SupportsCondition{Kind: SupportsDecl, Property: d.Name, Value: d.Value, Important: d.Important}, true
		}
		return &SupportsCondition{Kind: SupportsFalse}, true
	}
	return nil, false
}

// tokensOf flattens component values back into tokens (for re-parsing).
func tokensOf(v []ComponentValue) []Token {
	var out []Token
	var walk func(v []ComponentValue)
	walk = func(v []ComponentValue) {
		for _, c := range v {
			out = append(out, c.Token)
			switch c.Type {
			case FunctionToken, LeftParenToken, LeftBracketToken, LeftBraceToken:
				walk(c.Children)
				out = append(out, Token{Type: mirror(c.Type)})
			}
		}
	}
	walk(v)
	return out
}

// Eval evaluates the condition against this engine's supported features.
func (c *SupportsCondition) Eval() bool {
	if c == nil {
		return false
	}
	switch c.Kind {
	case SupportsTrue:
		return true
	case SupportsFalse:
		return false
	case SupportsNot:
		return !c.Args[0].Eval()
	case SupportsAnd:
		for _, a := range c.Args {
			if !a.Eval() {
				return false
			}
		}
		return true
	case SupportsOr:
		for _, a := range c.Args {
			if a.Eval() {
				return true
			}
		}
		return false
	case SupportsSelector:
		_, err := parseSelectorList(c.Selector, nil, nil)
		if err != nil {
			return false
		}
		// selectors that parse but never match (unknown -webkit- pseudo
		// elements) are reported unsupported
		sels, _ := parseSelectorList(c.Selector, nil, nil)
		for _, s := range sels {
			if s.PseudoElement == PseudoUnsupported {
				return false
			}
		}
		return true
	case SupportsDecl:
		return SupportsDeclaration(c.Property, c.Value)
	}
	return false
}

// SupportsDeclaration reports whether "name: value" is a supported
// declaration (CSS.supports(name, value)).
func SupportsDeclaration(name string, value []ComponentValue) bool {
	if isCustomPropertyName(name) {
		return true
	}
	if pd := lookupProp(name); pd != nil && pd.unimplemented {
		return false // parsed but without effect (see unimplementedProps)
	}
	d := Declaration{Name: asciiLower(name), Value: trimWS(value)}
	d.compile()
	return d.valid > 0
}

// SupportsDeclarationText is SupportsDeclaration over strings.
func SupportsDeclarationText(name, value string) bool {
	return SupportsDeclaration(name, ParseComponentValues(value))
}
