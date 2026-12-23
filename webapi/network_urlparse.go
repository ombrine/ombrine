package webapi

// WHATWG URL records for the URL API come from internal/whatwgurl, the
// browser's single URL parser (netload resolves loads with it too).

import (
	"browser/internal/whatwgurl"
)

// urlRec is a URL record.
type urlRec = whatwgurl.URL

// parseURL is the API URL parser; it never returns a record on failure.
func parseURL(input string, base *urlRec) (*urlRec, bool) {
	return whatwgurl.Parse(input, base)
}

// parseURLWithBase parses input against an optional base string.
func parseURLWithBase(input, base string, hasBase bool) (*urlRec, bool) {
	var b *urlRec
	if hasBase {
		var ok bool
		b, ok = parseURL(base, nil)
		if !ok {
			return nil, false
		}
	}
	return parseURL(input, b)
}

// pctDecode percent-decodes s.
func pctDecode(s string) []byte { return whatwgurl.PercentDecode(s) }

func inSpecialQuerySet(c rune) bool { return whatwgurl.SpecialQuerySet.Has(c) }
func inFormSet(c rune) bool         { return whatwgurl.FormSet.Has(c) }

// kvPair is a name-value pair (URLSearchParams, Headers, FormData).
type kvPair struct{ name, value string }

// parseURLEncoded implements the application/x-www-form-urlencoded parser.
func parseURLEncoded(s string) []kvPair {
	ps := whatwgurl.ParseForm(s)
	if len(ps) == 0 {
		return nil
	}
	out := make([]kvPair, len(ps))
	for i, p := range ps {
		out[i] = kvPair{p.Name, p.Value}
	}
	return out
}

// serializeURLEncoded implements the urlencoded serializer.
func serializeURLEncoded(list []kvPair) string {
	ps := make([]whatwgurl.Pair, len(list))
	for i, kv := range list {
		ps[i] = whatwgurl.Pair{Name: kv.name, Value: kv.value}
	}
	return whatwgurl.SerializeForm(ps)
}

// inUserinfoSet is the userinfo percent-encode set.
var inUserinfoSet = &whatwgurl.UserinfoSet

// pctEncodeString UTF-8 percent-encodes s with set.
func pctEncodeString(s string, set *whatwgurl.EncodeSet) string {
	return whatwgurl.PercentEncode(s, set)
}
