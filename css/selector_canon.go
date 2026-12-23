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
