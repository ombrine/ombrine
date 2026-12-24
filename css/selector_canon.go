package css

import "strconv"

// canonSelectorTokens rewrites the arguments of :nth-child() and friends in
// a valid selector prelude to the canonical An+B form browsers serialize
// in selectorText ("+n + 7" is "n+7", "odd" is "2n+1", "1n+0" is "n").
// Tokens are copied only when something changes.
func canonSelectorTokens(v []ComponentValue, depth int) []ComponentValue {
	if depth > 32 {
		return v
	}
	var out []ComponentValue
	for i := range v {
		c := v[i]
		if c.Type != FunctionToken || len(c.Children) == 0 {
			continue
		}
		name := asciiLower(c.Value)
		var ch []ComponentValue
		switch name {
		case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type":
			a, b, rest, ok := parseANB(c.Children)
			if !ok {
				continue
			}
			ch = []ComponentValue{{Token: Token{Type: DelimToken, Value: anbString(a, b)}}}
			if rest = trimWS(rest); len(rest) > 0 {
				ch = append(ch, wsTok)
				ch = append(ch, canonSelectorTokens(rest, depth+1)...)
			}
		default:
			ch = canonSelectorTokens(c.Children, depth+1)
			if len(ch) > 0 && &ch[0] == &c.Children[0] {
				continue
			}
		}
		if out == nil {
			out = append([]ComponentValue(nil), v...)
		}
		c.Children = ch
		c.Value = name
		out[i] = c
	}
	if out == nil {
		return v
	}
	return out
}

// canonSelectorCommas normalizes the white space around the commas of
// selector lists (also inside :is(), :where(), ...) to ", " as browsers
// serialize selectorText. Tokens are copied only when something changes.
func canonSelectorCommas(v []ComponentValue, depth int) []ComponentValue {
	if depth > 32 {
		return v
	}
	var kids map[int][]ComponentValue // canonical children that changed
	changed := false
	for i := range v {
		c := &v[i]
		switch {
		case c.Type == CommaToken:
			ws := i+1 < len(v) && v[i+1].Type == WhitespaceToken
			if !ws || i+2 < len(v) && v[i+2].Type == WhitespaceToken || i > 0 && v[i-1].Type == WhitespaceToken {
				changed = true
			}
		case c.Type == FunctionToken && len(c.Children) > 0:
			if ch := canonSelectorCommas(c.Children, depth+1); &ch[0] != &c.Children[0] {
				if kids == nil {
					kids = map[int][]ComponentValue{}
				}
				kids[i] = ch
				changed = true
			}
		}
	}
	if !changed {
		return v
	}
	out := make([]ComponentValue, 0, len(v)+4)
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c.Type == CommaToken {
			for len(out) > 0 && out[len(out)-1].Type == WhitespaceToken {
				out = out[:len(out)-1]
			}
			out = append(out, c)
			for i+1 < len(v) && v[i+1].Type == WhitespaceToken {
				i++
			}
			if i+1 < len(v) {
				out = append(out, wsTok)
			}
			continue
		}
		if ch, ok := kids[i]; ok {
			c.Children = ch
		}
		out = append(out, c)
	}
	return out
}

// anbString serializes An+B (CSS Syntax 3 §6.2 "serialize <an+b>").
func anbString(a, b int) string {
	if a == 0 {
		return strconv.Itoa(b)
	}
	s := ""
	switch a {
	case 1:
		s = "n"
	case -1:
		s = "-n"
	default:
		s = strconv.Itoa(a) + "n"
	}
	if b > 0 {
		s += "+" + strconv.Itoa(b)
	} else if b < 0 {
		s += strconv.Itoa(b)
	}
	return s
}
