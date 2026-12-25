package whatwgurl

import (
	"strings"
	"unicode/utf8"
)

// MaxFormPairs caps the number of pairs ParseForm decodes from a single
// x-www-form-urlencoded input (matching webapi URLSearchParams caps).
const MaxFormPairs = 1 << 20

// Pair is a name-value pair of application/x-www-form-urlencoded data.
type Pair struct{ Name, Value string }

// ParseForm implements the application/x-www-form-urlencoded parser.
func ParseForm(s string) []Pair {
	var out []Pair
	for len(s) > 0 && len(out) < MaxFormPairs {
		seq := s
		if i := strings.IndexByte(s, '&'); i >= 0 {
			seq, s = s[:i], s[i+1:]
		} else {
			s = ""
		}
		if seq == "" {
			continue
		}
		name, value := seq, ""
		if i := strings.IndexByte(seq, '='); i >= 0 {
			name, value = seq[:i], seq[i+1:]
		}
		out = append(out, Pair{formDecode(name), formDecode(value)})
	}
	return out
}

func formDecode(s string) string {
	if strings.IndexByte(s, '+') >= 0 {
		s = strings.ReplaceAll(s, "+", " ")
	}
	if strings.IndexByte(s, '%') < 0 {
		if utf8.ValidString(s) {
			return s
		}
		return DecodeUTF8([]byte(s))
	}
	return DecodeUTF8(PercentDecode(s))
}

// FormEncode encodes one name or value with the form set, space as '+'.
func FormEncode(s string) string {
	need := false
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 || FormSet.Has(rune(c)) {
			need = true
			break
		}
	}
	if !need {
		return s
	}
	b := make([]byte, 0, len(s)+8)
	for _, c := range s {
		if c == ' ' {
			b = append(b, '+')
			continue
		}
		b = appendPct(b, c, &FormSet)
	}
	return string(b)
}

// SerializeForm implements the application/x-www-form-urlencoded
// serializer (UTF-8).
func SerializeForm(list []Pair) string {
	var b strings.Builder
	for i, kv := range list {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(FormEncode(kv.Name))
		b.WriteByte('=')
		b.WriteString(FormEncode(kv.Value))
	}
	return b.String()
}
